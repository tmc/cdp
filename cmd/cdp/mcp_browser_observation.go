package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/chromedp/cdproto/accessibility"
	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/dom"
	"github.com/chromedp/cdproto/input"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/chromedp"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type browserObservationSessionKey struct{}

func withObservationSession(ctx context.Context, sess cdp.Session) context.Context {
	return context.WithValue(ctx, browserObservationSessionKey{}, sess)
}

func observationSession(ctx context.Context) (cdp.Session, error) {
	if sess, ok := ctx.Value(browserObservationSessionKey{}).(cdp.Session); ok && sess != nil {
		return sess, nil
	}
	c := chromedp.FromContext(ctx)
	if c == nil || c.Target == nil {
		return nil, fmt.Errorf("browser target unavailable")
	}
	return c.Target, nil
}

type browserObserveInput struct {
	FrameID string `json:"frame_id,omitempty"`
}

type browserObserveOutput struct {
	world            runtime.ExecutionContextID
	StateID          string `json:"state_id"`
	TargetID         string `json:"target_id"`
	FrameID          string `json:"frame_id"`
	LoaderID         string `json:"loader_id"`
	DocBackendNodeID int64  `json:"doc_backend_node_id"`
	URL              string `json:"url"`
	Tree             string `json:"tree"`
}

type expectClause struct {
	Selector string `json:"selector"`
	Text     string `json:"text"`
}

type browserActInput struct {
	StateID   string        `json:"state_id"`
	TargetID  string        `json:"target_id"`
	Action    string        `json:"action"`
	Ref       string        `json:"ref,omitempty"`
	URL       string        `json:"url,omitempty"`
	Text      string        `json:"text,omitempty"`
	Expect    *expectClause `json:"expect,omitempty"`
	TimeoutMS int           `json:"timeout_ms,omitempty"`
}

type browserActOutput struct {
	Execution     string                `json:"execution"`
	Observation   string                `json:"observation"`
	Postcondition string                `json:"postcondition"`
	FreshState    *browserObserveOutput `json:"fresh_state,omitempty"`
	ErrorText     string                `json:"error_text,omitempty"`
}

type browserObservation struct {
	output browserObserveOutput
	ctx    context.Context
	refs   *refRegistry
}

func registerBrowserObservationTools(server *mcp.Server, s *mcpSession) {
	addMCPTool(server, &mcp.Tool{
		Name:        "browser_observe",
		Description: "Observe the active browser target. Returns a state_id, exact target/document identity, and a tree with @refs. Replaces the previous observation. Use browser_act with this state_id and target_id. Optional frame_id selects an exact frame in this target; otherwise uses the selected frame or root.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in browserObserveInput) (*mcp.CallToolResult, browserObserveOutput, error) {
		var out browserObserveOutput
		err := s.withBrowserObservation(ctx, 30*time.Second, func(ctx, actx context.Context) error {
			state, err := s.captureBrowserObservation(ctx, actx, cdp.FrameID(in.FrameID))
			if err != nil {
				return err
			}
			s.observation = state
			out = state.output
			return nil
		})
		return nil, out, err
	})
	addMCPTool(server, &mcp.Tool{
		Name:        "browser_act",
		Description: "Click, type, or navigate using a browser_observe state_id and target_id. Click/type require an @ref; navigate requires an absolute url and targets the observed frame. Consumes that state before attempting the action; stale nodes are never recovered by name. Returns independent execution, observation and postcondition results and, when captured, a fresh_state. expect compares exact textContent of one CSS match immediately after capture. Never automatically replay an uncertain action. Timeout is milliseconds, default 30000, maximum 60000.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in browserActInput) (*mcp.CallToolResult, browserActOutput, error) {
		out := newBrowserActOutput(in)
		if in.TimeoutMS < 0 || in.TimeoutMS > 60000 {
			out.ErrorText = "timeout_ms must be between 0 and 60000"
			return nil, out, nil
		}
		timeout := 30 * time.Second
		if in.TimeoutMS != 0 {
			timeout = time.Duration(in.TimeoutMS) * time.Millisecond
		}
		err := s.withBrowserObservation(ctx, timeout, func(ctx, actx context.Context) error {
			out = s.actOnBrowserObservation(ctx, actx, in)
			return nil
		})
		if err != nil {
			out.ErrorText = err.Error()
		}
		return nil, out, nil
	})
}

// withBrowserObservation serializes this observation/action pair. Other tool
// calls and page scripts are not excluded; every operation pins its target.
func (s *mcpSession) withBrowserObservation(ctx context.Context, timeout time.Duration, f func(context.Context, context.Context) error) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	s.mu.Lock()
	if s.observationGate == nil {
		s.observationGate = make(chan struct{}, 1)
	}
	gate := s.observationGate
	s.mu.Unlock()
	select {
	case gate <- struct{}{}:
		defer func() { <-gate }()
	case <-ctx.Done():
		return ctx.Err()
	}
	actx, err := s.activeContext(ctx)
	if err != nil {
		return err
	}
	runCtx, stop := requestToolCtx(ctx, actx, timeout)
	defer stop()
	return chromedp.Do(runCtx, chromedp.Func(func(ctx context.Context, _ *chromedp.Target) error {
		return f(ctx, actx)
	}))
}

func browserDocument(ctx context.Context, frameID cdp.FrameID) (browserObserveOutput, error) {
	var out browserObserveOutput
	c := chromedp.FromContext(ctx)
	if c == nil || c.Target == nil {
		return out, fmt.Errorf("browser target unavailable")
	}
	sess, err := observationSession(ctx)
	if err != nil {
		return out, err
	}
	out.TargetID = string(c.Target.TargetID)
	treeRes, err := cdp.Call(ctx, sess, page.GetFrameTree, cdp.Empty{})
	if err != nil {
		return out, err
	}
	tree := treeRes.FrameTree
	frame := findBrowserFrame(tree, frameID)
	if frame == nil {
		return out, fmt.Errorf("browser frame %q unavailable", frameID)
	}
	worldRes, err := cdp.Call(ctx, sess, page.CreateIsolatedWorld, page.CreateIsolatedWorldParams{
		FrameID:   frame.ID,
		WorldName: "cdp-browser-observation",
	})
	if err != nil {
		return out, fmt.Errorf("frame execution world: %w", err)
	}
	world := worldRes.ExecutionContextID
	out.world = world
	// GetDocument resets the protocol's frontend node bindings, invalidating
	// chromedp's cached tree. Describe the document through a runtime handle
	// instead so observation does not break later selector queries.
	evalRes, err := cdp.Call(ctx, sess, runtime.Evaluate, runtime.EvaluateParams{
		Expression: "document",
		ContextID:  world,
	})
	if err != nil {
		return out, err
	}
	if evalRes.ExceptionDetails != nil || evalRes.Result == nil || evalRes.Result.ObjectID == "" {
		return out, fmt.Errorf("browser document object unavailable")
	}
	object := evalRes.Result
	defer func() {
		_, _ = cdp.Call(ctx, sess, runtime.ReleaseObject, runtime.ReleaseObjectParams{ObjectID: object.ObjectID})
	}()
	rootRes, err := cdp.Call(ctx, sess, dom.DescribeNode, dom.DescribeNodeParams{ObjectID: object.ObjectID})
	if err != nil {
		return out, err
	}
	root := rootRes.Node
	if tree == nil || tree.Frame == nil || root == nil || root.BackendNodeID == 0 {
		return out, fmt.Errorf("browser document unavailable")
	}
	out.FrameID = string(frame.ID)
	out.LoaderID = string(frame.LoaderID)
	out.DocBackendNodeID = int64(root.BackendNodeID)
	out.URL = frame.URL + frame.URLFragment
	return out, nil
}

func sameBrowserDocument(a, b browserObserveOutput) bool {
	return a.TargetID == b.TargetID && a.FrameID == b.FrameID &&
		a.LoaderID == b.LoaderID && a.DocBackendNodeID == b.DocBackendNodeID && a.URL == b.URL
}

// findBrowserFrame uses an empty ID only to select the root. An explicit ID
// never falls back to another frame.
func findBrowserFrame(tree *page.FrameTree, id cdp.FrameID) *cdp.Frame {
	if tree == nil || tree.Frame == nil {
		return nil
	}
	if id == "" || tree.Frame.ID == id {
		return tree.Frame
	}
	for _, child := range tree.ChildFrames {
		if frame := findBrowserFrame(child, id); frame != nil {
			return frame
		}
	}
	return nil
}

func (s *mcpSession) captureBrowserObservation(ctx, actx context.Context, frames ...cdp.FrameID) (*browserObservation, error) {
	s.mu.Lock()
	frame, current := s.activeFrameID, s.ctx
	s.mu.Unlock()
	if len(frames) != 0 && frames[0] != "" {
		frame = frames[0]
	}
	if current != actx {
		return nil, fmt.Errorf("active target changed during observation")
	}
	before, err := browserDocument(ctx, frame)
	if err != nil {
		return nil, err
	}
	sess, err := observationSession(ctx)
	if err != nil {
		return nil, err
	}
	refs := newRefRegistry()
	if _, err := cdp.Call(ctx, sess, accessibility.Enable, cdp.Empty{}); err != nil {
		return nil, fmt.Errorf("accessibility observation: %w", err)
	}
	axRes, err := cdp.Call(ctx, sess, accessibility.GetFullAXTree, accessibility.GetFullAXTreeParams{
		FrameID: cdp.FrameID(before.FrameID),
	})
	if err != nil {
		return nil, fmt.Errorf("accessibility observation: %w", err)
	}
	tree := formatAXSnapshot(axRes.Nodes, refs)
	after, err := browserDocument(ctx, cdp.FrameID(before.FrameID))
	if err != nil {
		return nil, err
	}
	if !sameBrowserDocument(before, after) {
		return nil, fmt.Errorf("document changed during observation; observe again")
	}
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return nil, fmt.Errorf("observation id: %w", err)
	}
	after.StateID = hex.EncodeToString(id[:])
	after.Tree = tree
	return &browserObservation{output: after, ctx: actx, refs: refs}, nil
}

func newBrowserActOutput(in browserActInput) browserActOutput {
	out := browserActOutput{Execution: "not_dispatched", Observation: "unavailable", Postcondition: "not_requested"}
	if in.Expect != nil {
		out.Postcondition = "unknown"
	}
	return out
}

func (s *mcpSession) actOnBrowserObservation(ctx, actx context.Context, in browserActInput) browserActOutput {
	out := newBrowserActOutput(in)
	state := s.observation
	if state == nil || in.StateID == "" || state.output.StateID != in.StateID {
		out.ErrorText = "unknown or consumed state_id; call browser_observe"
		return out
	}
	// A failed attempt cannot leave a reusable action handle behind.
	s.observation = nil
	entry, err := s.validateBrowserAction(ctx, actx, state, in)
	if err != nil {
		out.ErrorText = err.Error()
		return out
	}
	baseSess, err := observationSession(ctx)
	if err != nil {
		out.ErrorText = err.Error()
		return out
	}
	tracker := &browserActionExecutor{Session: baseSess}
	navigationAck := false
	switch in.Action {
	case "navigate":
		navigationAck, err = navigateObservedBrowserFrame(ctx, tracker, cdp.FrameID(state.output.FrameID), in.URL)
	case "click":
		err = clickObservedBrowserNode(ctx, tracker, entry.BackendNodeID, cdp.FrameID(state.output.FrameID), state.output.world)
	case "type":
		_, err = cdp.Call(ctx, tracker, page.BringToFront, cdp.Empty{})
		if err == nil {
			_, err = cdp.Call(ctx, tracker, dom.Focus, dom.FocusParams{BackendNodeID: entry.BackendNodeID})
		}
		if err == nil {
			err = observedBrowserNodeFocused(ctx, tracker, entry.BackendNodeID, state.output.world)
		}
		if err == nil {
			err = chromedp.Do(ctx, chromedp.KeyEvent(in.Text))
		}
	}
	if tracker.attempted {
		out.Execution = "dispatched_unknown"
	}
	if err != nil {
		out.ErrorText = err.Error()
	}
	if err == nil || navigationAck {
		out.Execution = "completed"
	}
	fresh, err := s.captureBrowserObservation(ctx, actx, cdp.FrameID(state.output.FrameID))
	if err != nil {
		if out.ErrorText != "" {
			out.ErrorText += "; "
		}
		out.ErrorText += fmt.Sprintf("post-action observation: %v", err)
		return out
	}
	s.observation = fresh
	out.Observation = "captured"
	out.FreshState = &fresh.output
	if in.Expect != nil {
		met, err := browserTextMatches(ctx, in.Expect, cdp.BackendNodeID(fresh.output.DocBackendNodeID), fresh.output.world)
		if err != nil {
			if out.ErrorText != "" {
				out.ErrorText += "; "
			}
			out.ErrorText += fmt.Sprintf("postcondition: %v", err)
		} else if met {
			out.Postcondition = "met"
		} else {
			out.Postcondition = "unmet"
		}
	}
	return out
}

func observedBrowserNodeFocused(ctx context.Context, sess cdp.Session, nodeID cdp.BackendNodeID, world runtime.ExecutionContextID) error {
	nodeRes, err := cdp.Call(ctx, sess, dom.ResolveNode, dom.ResolveNodeParams{
		BackendNodeID:      nodeID,
		ExecutionContextID: world,
	})
	if err != nil {
		return err
	}
	defer func() {
		_, _ = cdp.Call(ctx, sess, runtime.ReleaseObject, runtime.ReleaseObjectParams{ObjectID: nodeRes.Object.ObjectID})
	}()
	callRes, err := cdp.Call(ctx, sess, runtime.CallFunctionOn, runtime.CallFunctionOnParams{
		FunctionDeclaration: `function() { if (!this.isConnected) return false; for (let n = this; ; ) { const root = n.getRootNode(); if (root.activeElement !== n) return false; if (!root.host) return true; n = root.host; } }`,
		ObjectID:            nodeRes.Object.ObjectID,
		ReturnByValue:       new(true),
	})
	if err != nil {
		return err
	}
	if callRes.ExceptionDetails != nil || callRes.Result == nil || string(callRes.Result.Value) != "true" {
		return fmt.Errorf("focus moved away from the observation node")
	}
	return nil
}

func clickObservedBrowserNode(ctx context.Context, sess cdp.Session, nodeID cdp.BackendNodeID, frameID cdp.FrameID, world runtime.ExecutionContextID) error {
	if _, err := cdp.Call(ctx, sess, page.BringToFront, cdp.Empty{}); err != nil {
		return err
	}
	if _, err := cdp.Call(ctx, sess, dom.ScrollIntoViewIfNeeded, dom.ScrollIntoViewIfNeededParams{BackendNodeID: nodeID}); err != nil {
		return fmt.Errorf("scroll into view: %w", err)
	}
	quadRes, err := cdp.Call(ctx, sess, dom.GetContentQuads, dom.GetContentQuadsParams{BackendNodeID: nodeID})
	if err != nil {
		return err
	}
	quads := quadRes.Quads
	if len(quads) == 0 || len(quads[0]) != 8 {
		return fmt.Errorf("observation node has no clickable quad")
	}
	q := quads[0]
	x, y := (q[0]+q[2]+q[4]+q[6])/4, (q[1]+q[3]+q[5]+q[7])/4
	locRes, err := cdp.Call(ctx, sess, dom.GetNodeForLocation, dom.GetNodeForLocationParams{X: int64(x), Y: int64(y)})
	if err != nil {
		return err
	}
	hit, frame := locRes.BackendNodeID, locRes.FrameID
	if frame != frameID {
		return fmt.Errorf("click point belongs to another frame")
	}
	if hit != nodeID {
		nodeRes, err := cdp.Call(ctx, sess, dom.ResolveNode, dom.ResolveNodeParams{
			BackendNodeID:      nodeID,
			ExecutionContextID: world,
		})
		if err != nil {
			return err
		}
		defer func() {
			_, _ = cdp.Call(ctx, sess, runtime.ReleaseObject, runtime.ReleaseObjectParams{ObjectID: nodeRes.Object.ObjectID})
		}()
		otherRes, err := cdp.Call(ctx, sess, dom.ResolveNode, dom.ResolveNodeParams{
			BackendNodeID:      hit,
			ExecutionContextID: world,
		})
		if err != nil {
			return err
		}
		defer func() {
			_, _ = cdp.Call(ctx, sess, runtime.ReleaseObject, runtime.ReleaseObjectParams{ObjectID: otherRes.Object.ObjectID})
		}()
		// Follow the composed ancestry so a label inside a shadow tree can
		// still belong to the observed control, but an overlay cannot.
		callRes, err := cdp.Call(ctx, sess, runtime.CallFunctionOn, runtime.CallFunctionOnParams{
			FunctionDeclaration: `function(hit) { for (let n = hit; n; n = n.parentNode || (n.getRootNode && n.getRootNode().host)) { if (n === this) return this.isConnected; } return false; }`,
			ObjectID:            nodeRes.Object.ObjectID,
			Arguments:           []*runtime.CallArgument{{ObjectID: otherRes.Object.ObjectID}},
			ReturnByValue:       new(true),
		})
		if err != nil {
			return err
		}
		if callRes.ExceptionDetails != nil || callRes.Result == nil || string(callRes.Result.Value) != "true" {
			return fmt.Errorf("observation node is covered at its click point")
		}
	}
	if _, err := cdp.Call(ctx, sess, input.DispatchMouseEvent, input.DispatchMouseEventParams{
		Type: chromedp.MouseMoved,
		X:    x,
		Y:    y,
	}); err != nil {
		return err
	}
	if _, err := cdp.Call(ctx, sess, input.DispatchMouseEvent, input.DispatchMouseEventParams{
		Type:       chromedp.MousePressed,
		X:          x,
		Y:          y,
		Button:     input.MouseButtonLeft,
		ClickCount: 1,
	}); err != nil {
		return err
	}
	_, err = cdp.Call(ctx, sess, input.DispatchMouseEvent, input.DispatchMouseEventParams{
		Type:       chromedp.MouseReleased,
		X:          x,
		Y:          y,
		Button:     input.MouseButtonLeft,
		ClickCount: 1,
	})
	return err
}

func (s *mcpSession) validateBrowserAction(ctx, actx context.Context, state *browserObservation, in browserActInput) (refEntry, error) {
	var empty refEntry
	if state.ctx != actx || state.output.TargetID != in.TargetID {
		return empty, fmt.Errorf("observation belongs to a different target")
	}
	if in.Action != "click" && in.Action != "type" && in.Action != "navigate" {
		return empty, fmt.Errorf("action must be click, type, or navigate")
	}
	if in.Action == "type" && in.Text == "" {
		return empty, fmt.Errorf("type requires non-empty text")
	}
	var entry refEntry
	if in.Action == "navigate" {
		parsed, err := url.Parse(in.URL)
		if err != nil || parsed == nil || !parsed.IsAbs() {
			return empty, fmt.Errorf("navigate requires an absolute url")
		}
	} else {
		n, err := strconv.Atoi(strings.TrimPrefix(in.Ref, "@"))
		if err != nil || n <= 0 || fmt.Sprintf("@%d", n) != in.Ref {
			return empty, fmt.Errorf("invalid observation ref %q", in.Ref)
		}
		var ok bool
		entry, ok = state.refs.get(n)
		if !ok {
			return empty, fmt.Errorf("ref %q is absent from this observation", in.Ref)
		}
	}
	current, err := browserDocument(ctx, cdp.FrameID(state.output.FrameID))
	if err != nil {
		return empty, err
	}
	if !sameBrowserDocument(state.output, current) {
		return empty, fmt.Errorf("observation document is stale; call browser_observe")
	}
	if in.Action != "navigate" {
		if err := browserNodeConnected(ctx, entry.BackendNodeID, cdp.BackendNodeID(current.DocBackendNodeID), current.world); err != nil {
			return empty, err
		}
	}
	if in.Expect != nil {
		if in.Expect.Selector == "" {
			return empty, fmt.Errorf("expect requires a selector")
		}
		if _, err := browserTextMatches(ctx, in.Expect, cdp.BackendNodeID(current.DocBackendNodeID), current.world); err != nil {
			return empty, fmt.Errorf("invalid expect: %w", err)
		}
	}
	return entry, ctx.Err()
}

func browserNodeConnected(ctx context.Context, nodeID, documentID cdp.BackendNodeID, world runtime.ExecutionContextID) error {
	sess, err := observationSession(ctx)
	if err != nil {
		return err
	}
	nodeRes, err := cdp.Call(ctx, sess, dom.ResolveNode, dom.ResolveNodeParams{
		BackendNodeID:      nodeID,
		ExecutionContextID: world,
	})
	if err != nil {
		return fmt.Errorf("stale observation node: %w", err)
	}
	defer func() {
		_, _ = cdp.Call(ctx, sess, runtime.ReleaseObject, runtime.ReleaseObjectParams{ObjectID: nodeRes.Object.ObjectID})
	}()
	docRes, err := cdp.Call(ctx, sess, dom.ResolveNode, dom.ResolveNodeParams{
		BackendNodeID:      documentID,
		ExecutionContextID: world,
	})
	if err != nil {
		return err
	}
	defer func() {
		_, _ = cdp.Call(ctx, sess, runtime.ReleaseObject, runtime.ReleaseObjectParams{ObjectID: docRes.Object.ObjectID})
	}()
	callRes, err := cdp.Call(ctx, sess, runtime.CallFunctionOn, runtime.CallFunctionOnParams{
		FunctionDeclaration: `function(doc) { return this.isConnected && this.ownerDocument === doc; }`,
		ObjectID:            nodeRes.Object.ObjectID,
		Arguments:           []*runtime.CallArgument{{ObjectID: docRes.Object.ObjectID}},
		ReturnByValue:       new(true),
	})
	if err != nil {
		return err
	}
	if callRes.ExceptionDetails != nil || callRes.Result == nil || string(callRes.Result.Value) != "true" {
		return fmt.Errorf("observation node is detached or belongs to another document")
	}
	return nil
}

// browserActionExecutor records the boundary at which an action-related side
// effect is attempted. An error after this boundary cannot imply no dispatch.
type browserActionExecutor struct {
	cdp.Session
	attempted bool
}

func (e *browserActionExecutor) Call(ctx context.Context, method string, params, result any) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if strings.HasPrefix(method, "Input.") || method == "DOM.scrollIntoViewIfNeeded" || method == "DOM.focus" || method == "Page.bringToFront" || method == "Page.navigate" {
		e.attempted = true
	}
	return e.Session.Call(ctx, method, params, result)
}

func browserTextMatches(ctx context.Context, expect *expectClause, documentID cdp.BackendNodeID, world runtime.ExecutionContextID) (bool, error) {
	sess, err := observationSession(ctx)
	if err != nil {
		return false, err
	}
	selector, _ := json.Marshal(expect.Selector)
	want, _ := json.Marshal(expect.Text)
	docRes, err := cdp.Call(ctx, sess, dom.ResolveNode, dom.ResolveNodeParams{
		BackendNodeID:      documentID,
		ExecutionContextID: world,
	})
	if err != nil {
		return false, err
	}
	defer func() {
		_, _ = cdp.Call(ctx, sess, runtime.ReleaseObject, runtime.ReleaseObjectParams{ObjectID: docRes.Object.ObjectID})
	}()
	expr := fmt.Sprintf(`function() { if (this !== document) throw new Error('stale document'); const nodes = this.querySelectorAll(%s); return nodes.length === 1 && nodes[0].textContent === %s; }`, selector, want)
	callRes, err := cdp.Call(ctx, sess, runtime.CallFunctionOn, runtime.CallFunctionOnParams{
		FunctionDeclaration: expr,
		ObjectID:            docRes.Object.ObjectID,
		ReturnByValue:       new(true),
	})
	if err != nil {
		return false, err
	}
	if callRes.ExceptionDetails != nil {
		return false, fmt.Errorf("text comparison: %s", callRes.ExceptionDetails.Text)
	}
	if callRes.Result == nil || callRes.Result.Type != runtime.RemoteObjectTypeBoolean {
		return false, fmt.Errorf("text comparison returned no boolean")
	}
	return string(callRes.Result.Value) == "true", nil
}

// navigateObservedBrowserFrame returns whether navigation was acknowledged,
// independently of the bounded wait for that loader's DOMContentLoaded event.
// The listener records events before dispatch, including events preceding the
// command response. Its callback never blocks the protocol reader.
func navigateObservedBrowserFrame(ctx context.Context, sess cdp.Session, frame cdp.FrameID, url string) (bool, error) {
	if _, err := cdp.Call(ctx, sess, page.SetLifecycleEventsEnabled, page.SetLifecycleEventsEnabledParams{Enabled: true}); err != nil {
		return false, err
	}
	listenCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	var mu sync.Mutex
	ready := make(map[cdp.LoaderID]bool)
	wake := make(chan struct{}, 1)
	_ = chromedp.Listen(listenCtx, func(event any) {
		e, ok := event.(*page.EventLifecycleEvent)
		if !ok || e.FrameID != frame || e.Name != "DOMContentLoaded" {
			return
		}
		mu.Lock()
		ready[e.LoaderID] = true
		mu.Unlock()
		select {
		case wake <- struct{}{}:
		default:
		}
	})
	navRes, err := cdp.Call(ctx, sess, page.Navigate, page.NavigateParams{
		URL:     url,
		FrameID: frame,
	})
	if err != nil {
		return false, err
	}
	if navRes.ErrorText != "" {
		return false, fmt.Errorf("navigation: %s", navRes.ErrorText)
	}
	if navRes.FrameID != frame {
		return false, fmt.Errorf("navigation acknowledged another frame")
	}
	if navRes.IsDownload {
		return true, fmt.Errorf("navigation started a download; no new document")
	}
	loader := navRes.LoaderID
	if loader == "" {
		return true, nil
	}
	for {
		if err := ctx.Err(); err != nil {
			return true, fmt.Errorf("navigation readiness: %w", err)
		}
		mu.Lock()
		loaded := ready[loader]
		mu.Unlock()
		if loaded {
			return true, nil
		}
		select {
		case <-ctx.Done():
			return true, fmt.Errorf("navigation readiness: %w", ctx.Err())
		case <-wake:
		}
	}
}
