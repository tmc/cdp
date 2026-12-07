package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	"errors"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/debugger"
	"github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/chromedp"
)

// BreakpointType represents the type of breakpoint
type BreakpointType string

const (
	BreakpointTypeLine     BreakpointType = "line"
	BreakpointTypeFunction BreakpointType = "function"
	BreakpointTypeEvent    BreakpointType = "event"
	BreakpointTypeLog      BreakpointType = "log"
)

// Breakpoint represents a breakpoint with its properties
type Breakpoint struct {
	ID           string         `json:"id"`
	Type         BreakpointType `json:"type"`
	Location     string         `json:"location"`    // file:line or function name
	Condition    string         `json:"condition"`   // Conditional expression
	HitCount     int            `json:"hit_count"`   // Number of times hit
	LogMessage   string         `json:"log_message"` // For log points
	Enabled      bool           `json:"enabled"`
	ScriptID     cdp.ScriptID   `json:"script_id,omitempty"`
	LineNumber   int            `json:"line_number"`
	ColumnNumber int            `json:"column_number"`
	Resolved     bool           `json:"resolved"`
}

// BreakpointManager manages breakpoints across debugging sessions
type BreakpointManager struct {
	breakpoints map[string]*Breakpoint
	session     *Session
	verbose     bool
	mu          sync.RWMutex
}

// NewBreakpointManager creates a new breakpoint manager
func NewBreakpointManager(verbose bool) *BreakpointManager {
	return &BreakpointManager{
		breakpoints: make(map[string]*Breakpoint),
		verbose:     verbose,
	}
}

// SetSession associates the manager with a debug session
func (bm *BreakpointManager) SetSession(session *Session) {
	bm.session = session
}

// SetBreakpoint sets a breakpoint at the specified location
func (bm *BreakpointManager) SetBreakpoint(ctx context.Context, location string, condition string) error {
	if bm.session == nil {
		return errors.New("no active debug session")
	}

	// Parse location (file:line or function name)
	bp, err := bm.parseLocation(location)
	if err != nil {
		return fmt.Errorf("invalid breakpoint location: %w", err)
	}

	bp.Condition = condition
	bp.Enabled = true

	// Set the breakpoint based on type
	switch bp.Type {
	case BreakpointTypeLine:
		err = bm.setLineBreakpoint(ctx, bp)
	case BreakpointTypeFunction:
		err = bm.setFunctionBreakpoint(ctx, bp)
	default:
		err = fmt.Errorf("unsupported breakpoint type: %s", bp.Type)
	}

	if err != nil {
		return err
	}

	// Store breakpoint
	bm.mu.Lock()
	bm.breakpoints[bp.ID] = bp
	bm.mu.Unlock()

	if bm.verbose {
		log.Printf("Breakpoint set: %s at %s", bp.ID, bp.Location)
		if condition != "" {
			log.Printf("  Condition: %s", condition)
		}
	}

	fmt.Printf("Breakpoint %s set at %s\n", bp.ID, location)

	if err := bm.SaveBreakpoints(""); err != nil && bm.verbose {
		log.Printf("Warning: failed to persist breakpoints: %v", err)
	}

	return nil
}

// parseLocation parses a breakpoint location string
func (bm *BreakpointManager) parseLocation(location string) (*Breakpoint, error) {
	bp := &Breakpoint{
		Location: location,
	}

	// Check if it's a file:line format
	if strings.Contains(location, ":") {
		parts := strings.SplitN(location, ":", 2)
		if len(parts) == 2 {
			lineNum, err := strconv.Atoi(parts[1])
			if err == nil {
				bp.Type = BreakpointTypeLine
				bp.LineNumber = lineNum
				bp.ID = fmt.Sprintf("bp_%s_%d", filepath.Base(parts[0]), lineNum)
				return bp, nil
			}
		}
	}

	// Otherwise, treat it as a function name
	bp.Type = BreakpointTypeFunction
	bp.ID = fmt.Sprintf("bp_func_%s", location)

	return bp, nil
}

// setLineBreakpoint sets a breakpoint at a specific line
func (bm *BreakpointManager) setLineBreakpoint(ctx context.Context, bp *Breakpoint) error {
	// First, get all parsed scripts to find the right one
	scripts, err := bm.getScripts(bm.session.ChromeCtx)
	if err != nil {
		return err
	}

	// Find matching script
	var targetScript *debugger.EventScriptParsed
	locationParts := strings.Split(bp.Location, ":")
	fileName := locationParts[0]

	for _, script := range scripts {
		if strings.Contains(script.URL, fileName) ||
			filepath.Base(script.URL) == fileName {
			targetScript = script
			break
		}
	}

	if targetScript == nil {
		// Script not loaded yet, set pending breakpoint
		return bm.setPendingBreakpoint(bm.session.ChromeCtx, bp)
	}

	// Set breakpoint by URL
	params := debugger.SetBreakpointByURLParams{
		LineNumber: int64(bp.LineNumber),
		URL:        targetScript.URL,
	}

	if bp.Condition != "" {
		params.Condition = bp.Condition
	}

	if bp.ColumnNumber > 0 {
		params.ColumnNumber = new(int64(bp.ColumnNumber))
	}

	res, err := chromedp.Call(bm.session.ChromeCtx, debugger.SetBreakpointByURL, params)
	if err != nil {
		return err
	}

	bp.ID = string(res.BreakpointID)
	bp.ScriptID = targetScript.ScriptID
	bp.Resolved = true

	if len(res.Locations) > 0 {
		loc := res.Locations[0]
		bp.LineNumber = int(loc.LineNumber)
		bp.ColumnNumber = int(derefInt64(loc.ColumnNumber))
	}

	return nil
}

func derefInt64(p *int64) int64 {
	if p == nil {
		return 0
	}
	return *p
}

// setFunctionBreakpoint sets a breakpoint on a function
func (bm *BreakpointManager) setFunctionBreakpoint(ctx context.Context, bp *Breakpoint) error {
	// Use Runtime.evaluate to find the function
	expression := fmt.Sprintf(`
		(function() {
			if (typeof %s === 'function') {
				return true;
			}
			return false;
		})()
	`, bp.Location)

	evalRes, err := chromedp.Call(bm.session.ChromeCtx, runtime.Evaluate, runtime.EvaluateParams{
		Expression: expression,
	})
	if err != nil {
		return err
	}

	if evalRes.ExceptionDetails != nil {
		return fmt.Errorf("function %s not found", bp.Location)
	}

	if evalRes.Result != nil && evalRes.Result.Value != nil {
		// Function exists; set the breakpoint on its location.
		return bm.setFunctionBreakpointWorkaround(bm.session.ChromeCtx, bp)
	}

	return fmt.Errorf("function %s not found", bp.Location)
}

// setFunctionBreakpointWorkaround sets a function breakpoint using evaluation
func (bm *BreakpointManager) setFunctionBreakpointWorkaround(ctx context.Context, bp *Breakpoint) error {
	// Inject a wrapper around the function that triggers debugger
	expression := fmt.Sprintf(`
		(function() {
			const original = %s;
			if (typeof original !== 'function') {
				throw new Error('Not a function: %s');
			}

			%s = function(...args) {
				debugger; // Breakpoint here
				return original.apply(this, args);
			};

			return 'Function breakpoint set';
		})()
	`, bp.Location, bp.Location, bp.Location)

	evalRes, err := chromedp.Call(ctx, runtime.Evaluate, runtime.EvaluateParams{
		Expression: expression,
	})
	if err != nil {
		return err
	}

	if evalRes.ExceptionDetails != nil {
		return fmt.Errorf("failed to set function breakpoint: %v", evalRes.ExceptionDetails)
	}

	bp.Resolved = true
	return nil
}

// setPendingBreakpoint sets a breakpoint that will be resolved when the script loads
func (bm *BreakpointManager) setPendingBreakpoint(ctx context.Context, bp *Breakpoint) error {
	// Use setBreakpointByURL so the breakpoint binds when the script loads.
	locationParts := strings.Split(bp.Location, ":")
	fileName := locationParts[0]

	params := debugger.SetBreakpointByURLParams{
		LineNumber: int64(bp.LineNumber),
		URLRegex:   fmt.Sprintf(".*%s.*", fileName),
	}

	if bp.Condition != "" {
		params.Condition = bp.Condition
	}

	res, err := chromedp.Call(ctx, debugger.SetBreakpointByURL, params)
	if err != nil {
		return err
	}

	bp.ID = string(res.BreakpointID)
	bp.Resolved = len(res.Locations) > 0 // Will be resolved when script loads

	return nil
}

// RemoveBreakpoint removes a breakpoint
func (bm *BreakpointManager) RemoveBreakpoint(ctx context.Context, breakpointID string) error {
	if bm.session == nil {
		return errors.New("no active debug session")
	}

	bm.mu.RLock()
	bp, exists := bm.breakpoints[breakpointID]
	bm.mu.RUnlock()

	if !exists {
		return fmt.Errorf("breakpoint %s not found", breakpointID)
	}

	// Remove from debugger
	if _, err := chromedp.Call(bm.session.ChromeCtx, debugger.RemoveBreakpoint, debugger.RemoveBreakpointParams{
		BreakpointID: debugger.BreakpointID(bp.ID),
	}); err != nil {
		return err
	}

	// Remove from manager
	bm.mu.Lock()
	delete(bm.breakpoints, breakpointID)
	bm.mu.Unlock()

	fmt.Printf("Breakpoint %s removed\n", breakpointID)

	if err := bm.SaveBreakpoints(""); err != nil && bm.verbose {
		log.Printf("Warning: failed to persist breakpoints: %v", err)
	}

	return nil
}

// ListBreakpoints lists all breakpoints
func (bm *BreakpointManager) ListBreakpoints() []Breakpoint {
	bm.mu.RLock()
	defer bm.mu.RUnlock()

	var breakpoints []Breakpoint
	for _, bp := range bm.breakpoints {
		breakpoints = append(breakpoints, *bp)
	}

	return breakpoints
}

// GetBreakpoint retrieves a breakpoint by ID.
func (bm *BreakpointManager) GetBreakpoint(breakpointID string) (*Breakpoint, error) {
	bm.mu.RLock()
	defer bm.mu.RUnlock()

	bp, ok := bm.breakpoints[breakpointID]
	if !ok {
		return nil, fmt.Errorf("breakpoint %s not found", breakpointID)
	}

	return bp, nil
}

// SaveBreakpoints saves all known breakpoints to disk.
func (bm *BreakpointManager) SaveBreakpoints(filename string) error {
	if filename == "" {
		var err error
		filename, err = bm.breakpointFilename()
		if err != nil {
			return err
		}
	}

	bm.mu.RLock()
	breakpoints := make([]Breakpoint, 0, len(bm.breakpoints))
	for _, bp := range bm.breakpoints {
		breakpoints = append(breakpoints, *bp)
	}
	bm.mu.RUnlock()

	data, err := json.MarshalIndent(breakpoints, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal breakpoints: %w", err)
	}

	if err := os.MkdirAll(filepath.Dir(filename), 0700); err != nil {
		return fmt.Errorf("create breakpoint directory: %w", err)
	}
	if err := os.WriteFile(filename, data, 0600); err != nil {
		return fmt.Errorf("write breakpoints: %w", err)
	}

	return nil
}

// LoadBreakpoints loads persisted breakpoints into the manager.
func (bm *BreakpointManager) LoadBreakpoints(filename string) error {
	if filename == "" {
		var err error
		filename, err = bm.breakpointFilename()
		if err != nil {
			return err
		}
	}

	data, err := os.ReadFile(filename)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("read breakpoints: %w", err)
	}

	var breakpoints []Breakpoint
	if err := json.Unmarshal(data, &breakpoints); err != nil {
		return fmt.Errorf("unmarshal breakpoints: %w", err)
	}

	bm.mu.Lock()
	defer bm.mu.Unlock()

	bm.breakpoints = make(map[string]*Breakpoint, len(breakpoints))
	for i := range breakpoints {
		bp := breakpoints[i]
		bm.breakpoints[bp.ID] = &bp
	}

	return nil
}

func (bm *BreakpointManager) breakpointFilename() (string, error) {
	if bm.session == nil {
		return "", errors.New("no active debug session")
	}
	if bm.session.Target.Port == "" {
		return "", errors.New("debug session has no port")
	}
	return BreakpointFile(bm.session.Target.Port), nil
}

// getScripts retrieves all parsed scripts
func (bm *BreakpointManager) getScripts(ctx context.Context) ([]*debugger.EventScriptParsed, error) {
	// TODO: track Debugger.scriptParsed events. Until then this returns no scripts.
	return []*debugger.EventScriptParsed{}, nil
}
