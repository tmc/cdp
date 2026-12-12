package main

import (
	"context"
	"fmt"
	"strings"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/dom"
	"github.com/chromedp/cdproto/input"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/chromedp/chromedp"
)

// --- Keyboard/input tools ---

type PressKeyInput struct {
	Key       string `json:"key"`
	Modifiers string `json:"modifiers,omitempty"`
	Timeout   int    `json:"timeout,omitempty"`
}

type HoverInput struct {
	Selector string `json:"selector"`
	Timeout  int    `json:"timeout,omitempty"`
}

type FocusInput struct {
	Selector string `json:"selector"`
	Timeout  int    `json:"timeout,omitempty"`
}

// keyDefinitions maps common key names to their CDP key properties.
var keyDefinitions = map[string]struct {
	Key     string
	Code    string
	KeyCode int64
}{
	"enter":      {"Enter", "Enter", 13},
	"tab":        {"Tab", "Tab", 9},
	"escape":     {"Escape", "Escape", 27},
	"backspace":  {"Backspace", "Backspace", 8},
	"delete":     {"Delete", "Delete", 46},
	"space":      {" ", "Space", 32},
	"arrowup":    {"ArrowUp", "ArrowUp", 38},
	"arrowdown":  {"ArrowDown", "ArrowDown", 40},
	"arrowleft":  {"ArrowLeft", "ArrowLeft", 37},
	"arrowright": {"ArrowRight", "ArrowRight", 39},
	"home":       {"Home", "Home", 36},
	"end":        {"End", "End", 35},
	"pageup":     {"PageUp", "PageUp", 33},
	"pagedown":   {"PageDown", "PageDown", 34},
	"f1":         {"F1", "F1", 112},
	"f2":         {"F2", "F2", 113},
	"f3":         {"F3", "F3", 114},
	"f4":         {"F4", "F4", 115},
	"f5":         {"F5", "F5", 116},
	"f6":         {"F6", "F6", 117},
	"f7":         {"F7", "F7", 118},
	"f8":         {"F8", "F8", 119},
	"f9":         {"F9", "F9", 120},
	"f10":        {"F10", "F10", 121},
	"f11":        {"F11", "F11", 122},
	"f12":        {"F12", "F12", 123},
}

type DragInput struct {
	Source  string `json:"source"`
	Target  string `json:"target"`
	Steps   int    `json:"steps,omitempty"`
	Timeout int    `json:"timeout,omitempty"`
}

type FillFormInput struct {
	Fields []FormField `json:"fields"`
	Submit bool        `json:"submit,omitempty"`
}

type FormField struct {
	Selector string `json:"selector"`
	Value    string `json:"value"`
	Type     string `json:"type,omitempty"`
}

func registerInputTools(server *mcp.Server, s *mcpSession) {
	addMCPTool(server, &mcp.Tool{
		Name:        "press_key",
		Description: "Press a keyboard key. Supports: Enter, Tab, Escape, Backspace, Delete, Space, ArrowUp/Down/Left/Right, Home, End, PageUp/PageDown, F1-F12, or any single character. Modifiers: ctrl, alt, shift, meta (comma-separated). Timeout in seconds (default 30).",
	}, func(ctx context.Context, req *mcp.CallToolRequest, input PressKeyInput) (*mcp.CallToolResult, any, error) {
		actx, cancel := interactionCtx(ctx, s.activeCtx(), input.Timeout)
		defer cancel()
		if err := chromedp.Do(actx, chromedp.Func(func(ctx context.Context, _ *chromedp.Target) error {
			return pressKey(ctx, input.Key, input.Modifiers)
		})); err != nil {
			return nil, nil, fmt.Errorf("press_key: %w", err)
		}
		return &mcp.CallToolResult{
			Content: []mcp.Content{&mcp.TextContent{Text: "pressed " + input.Key}},
		}, nil, nil
	})

	addMCPTool(server, &mcp.Tool{
		Name:        "hover",
		Description: "Hover over an element by CSS selector or @ref. Triggers mouseover events. Timeout in seconds (default 30).",
	}, func(ctx context.Context, req *mcp.CallToolRequest, inp HoverInput) (*mcp.CallToolResult, any, error) {
		actx, cancel := interactionCtx(ctx, s.activeCtx(), inp.Timeout)
		defer cancel()
		backendID, err := resolveRef(s.refs, inp.Selector)
		if err != nil {
			return nil, nil, fmt.Errorf("hover: %w", err)
		}

		if backendID != 0 {
			if err := chromedp.Do(actx, chromedp.Func(func(ctx context.Context, _ *chromedp.Target) error {
				return hoverByBackendNodeID(ctx, backendID)
			})); err != nil {
				return nil, nil, fmt.Errorf("hover: %w", err)
			}
		} else {
			if err := hoverBySelector(actx, inp.Selector); err != nil {
				return nil, nil, fmt.Errorf("hover: %w", err)
			}
		}
		return &mcp.CallToolResult{
			Content: []mcp.Content{&mcp.TextContent{Text: "hovered " + inp.Selector}},
		}, nil, nil
	})

	addMCPTool(server, &mcp.Tool{
		Name:        "focus",
		Description: "Focus an element by CSS selector or @ref. Timeout in seconds (default 30).",
	}, func(ctx context.Context, req *mcp.CallToolRequest, inp FocusInput) (*mcp.CallToolResult, any, error) {
		actx, cancel := interactionCtx(ctx, s.activeCtx(), inp.Timeout)
		defer cancel()
		backendID, err := resolveRef(s.refs, inp.Selector)
		if err != nil {
			return nil, nil, fmt.Errorf("focus: %w", err)
		}

		if backendID != 0 {
			if _, err := chromedp.Call(actx, dom.Focus, dom.FocusParams{BackendNodeID: backendID}); err != nil {
				return nil, nil, fmt.Errorf("focus: %w", err)
			}
		} else {
			if err := chromedp.Do(actx, chromedp.Focus(chromedp.CSS(inp.Selector))); err != nil {
				return nil, nil, fmt.Errorf("focus: %w", err)
			}
		}
		return &mcp.CallToolResult{
			Content: []mcp.Content{&mcp.TextContent{Text: "focused " + inp.Selector}},
		}, nil, nil
	})

	addMCPTool(server, &mcp.Tool{
		Name:        "drag",
		Description: "Drag from one element to another. Source and target are CSS selectors or @ref. Steps controls intermediate mouse move events (default 10). Timeout in seconds (default 30).",
	}, func(ctx context.Context, req *mcp.CallToolRequest, inp DragInput) (*mcp.CallToolResult, any, error) {
		steps := inp.Steps
		if steps <= 0 {
			steps = 10
		}
		actx, cancel := interactionCtx(ctx, s.activeCtx(), inp.Timeout)
		defer cancel()

		// Get center coordinates of source and target elements.
		srcX, srcY, err := elementCenter(actx, s.refs, inp.Source)
		if err != nil {
			return nil, nil, fmt.Errorf("drag: source: %w", err)
		}
		tgtX, tgtY, err := elementCenter(actx, s.refs, inp.Target)
		if err != nil {
			return nil, nil, fmt.Errorf("drag: target: %w", err)
		}

		if err := chromedp.Do(actx, chromedp.Func(func(ctx context.Context, _ *chromedp.Target) error {
			// Press at source.
			if _, err := chromedp.Call(ctx, input.DispatchMouseEvent, input.DispatchMouseEventParams{
				Type:       chromedp.MousePressed,
				X:          srcX,
				Y:          srcY,
				Button:     input.MouseButtonLeft,
				ClickCount: 1,
			}); err != nil {
				return fmt.Errorf("mouse down: %w", err)
			}
			// Move in steps.
			for i := 1; i <= steps; i++ {
				frac := float64(i) / float64(steps)
				x := srcX + (tgtX-srcX)*frac
				y := srcY + (tgtY-srcY)*frac
				if _, err := chromedp.Call(ctx, input.DispatchMouseEvent, input.DispatchMouseEventParams{
					Type:   chromedp.MouseMoved,
					X:      x,
					Y:      y,
					Button: input.MouseButtonLeft,
				}); err != nil {
					return fmt.Errorf("mouse move step %d: %w", i, err)
				}
			}
			// Release at target.
			_, err := chromedp.Call(ctx, input.DispatchMouseEvent, input.DispatchMouseEventParams{
				Type:       chromedp.MouseReleased,
				X:          tgtX,
				Y:          tgtY,
				Button:     input.MouseButtonLeft,
				ClickCount: 1,
			})
			return err
		})); err != nil {
			return nil, nil, fmt.Errorf("drag: %w", err)
		}
		return &mcp.CallToolResult{
			Content: []mcp.Content{&mcp.TextContent{Text: fmt.Sprintf("dragged %s → %s (%d steps)", inp.Source, inp.Target, steps)}},
		}, nil, nil
	})

	addMCPTool(server, &mcp.Tool{
		Name:        "fill_form",
		Description: `Fill multiple form fields at once. Each field specifies a CSS selector, value, and optional type (text, select, checkbox, radio). Set submit=true to submit the form after filling.`,
	}, func(ctx context.Context, req *mcp.CallToolRequest, inp FillFormInput) (*mcp.CallToolResult, any, error) {
		actx := s.activeCtx()
		for i, f := range inp.Fields {
			fieldType := f.Type
			if fieldType == "" {
				fieldType = "text"
			}
			switch fieldType {
			case "text", "textarea", "password", "email", "number", "tel", "url", "search":
				// Clear then type.
				js := fmt.Sprintf(`(function(){
					var el = document.querySelector(%q);
					if (!el) throw new Error("not found: %s");
					el.focus(); el.value = ''; el.dispatchEvent(new Event('input', {bubbles:true}));
				})()`, f.Selector, f.Selector)
				if err := chromedp.Do(actx, chromedp.Evaluate[chromedp.Void](js)); err != nil {
					return nil, nil, fmt.Errorf("fill_form: field %d clear: %w", i, err)
				}
				if err := chromedp.Do(actx, chromedp.SendKeys(chromedp.CSS(f.Selector), f.Value)); err != nil {
					return nil, nil, fmt.Errorf("fill_form: field %d type: %w", i, err)
				}
			case "select":
				if err := chromedp.Do(actx, chromedp.SetValue(chromedp.CSS(f.Selector), f.Value)); err != nil {
					return nil, nil, fmt.Errorf("fill_form: field %d select: %w", i, err)
				}
				// Trigger change event.
				js := fmt.Sprintf(`document.querySelector(%q).dispatchEvent(new Event('change', {bubbles:true}))`, f.Selector)
				_ = chromedp.Do(actx, chromedp.Evaluate[chromedp.Void](js))
			case "checkbox":
				js := fmt.Sprintf(`(function(){
					var el = document.querySelector(%q);
					if (!el) throw new Error("not found: %s");
					var want = %q === 'true' || %q === '1';
					if (el.checked !== want) el.click();
				})()`, f.Selector, f.Selector, f.Value, f.Value)
				if err := chromedp.Do(actx, chromedp.Evaluate[chromedp.Void](js)); err != nil {
					return nil, nil, fmt.Errorf("fill_form: field %d checkbox: %w", i, err)
				}
			case "radio":
				js := fmt.Sprintf(`(function(){
					var el = document.querySelector(%q);
					if (!el) throw new Error("not found: %s");
					el.click();
				})()`, f.Selector, f.Selector)
				if err := chromedp.Do(actx, chromedp.Evaluate[chromedp.Void](js)); err != nil {
					return nil, nil, fmt.Errorf("fill_form: field %d radio: %w", i, err)
				}
			default:
				return nil, nil, fmt.Errorf("fill_form: field %d: unknown type %q", i, fieldType)
			}
		}

		if inp.Submit {
			js := `(function(){
				var form = document.querySelector('form');
				if (form) { form.submit(); return 'submitted'; }
				return 'no form found';
			})()`
			if _, err := chromedp.Run(actx, chromedp.Evaluate[string](js)); err != nil {
				return nil, nil, fmt.Errorf("fill_form: submit: %w", err)
			}
		}

		return &mcp.CallToolResult{
			Content: []mcp.Content{&mcp.TextContent{Text: fmt.Sprintf("filled %d field(s)", len(inp.Fields))}},
		}, nil, nil
	})
}

// elementCenter returns the center coordinates of an element by selector or @ref.
func elementCenter(ctx context.Context, refs *refRegistry, selector string) (float64, float64, error) {
	backendID, err := resolveRef(refs, selector)
	if err != nil {
		return 0, 0, err
	}
	if backendID != 0 {
		if _, err := chromedp.Call(ctx, dom.ScrollIntoViewIfNeeded, dom.ScrollIntoViewIfNeededParams{BackendNodeID: backendID}); err != nil {
			return 0, 0, fmt.Errorf("scroll: %w", err)
		}
		quadRes, err := chromedp.Call(ctx, dom.GetContentQuads, dom.GetContentQuadsParams{BackendNodeID: backendID})
		if err != nil {
			return 0, 0, fmt.Errorf("get quads: %w", err)
		}
		quads := quadRes.Quads
		if len(quads) == 0 {
			return 0, 0, fmt.Errorf("element has no visible quads")
		}
		q := quads[0]
		x := (q[0] + q[2] + q[4] + q[6]) / 4
		y := (q[1] + q[3] + q[5] + q[7]) / 4
		return x, y, nil
	}

	// CSS selector path.
	js := fmt.Sprintf(`(function() {
		var el = document.querySelector(%q);
		if (!el) return null;
		el.scrollIntoView({block:'center'});
		var r = el.getBoundingClientRect();
		return {x: r.x + r.width/2, y: r.y + r.height/2};
	})()`, selector)
	result, err := chromedp.Run(ctx, chromedp.Evaluate[map[string]any](js))
	if err != nil {
		return 0, 0, fmt.Errorf("evaluate: %w", err)
	}
	if result == nil {
		return 0, 0, fmt.Errorf("element not found: %s", selector)
	}
	x, _ := result["x"].(float64)
	y, _ := result["y"].(float64)
	return x, y, nil
}

func pressKey(ctx context.Context, key, modifiers string) error {
	mod := int64(parseModifiers(modifiers))

	// Look up named keys.
	kd, ok := keyDefinitions[strings.ToLower(key)]
	if ok {
		down := input.DispatchKeyEventParams{
			Type:                  input.DispatchKeyEventTypeKeyDown,
			Key:                   kd.Key,
			Code:                  kd.Code,
			WindowsVirtualKeyCode: kd.KeyCode,
			NativeVirtualKeyCode:  kd.KeyCode,
			Modifiers:             mod,
		}
		if kd.Key == "Enter" {
			// Chrome runs default actions such as implicit form
			// submission only for key events that carry text.
			down.Text = "\r"
		}
		if _, err := chromedp.Call(ctx, input.DispatchKeyEvent, down); err != nil {
			return fmt.Errorf("key down: %w", err)
		}
		up := input.DispatchKeyEventParams{
			Type:                  input.DispatchKeyEventTypeKeyUp,
			Key:                   kd.Key,
			Code:                  kd.Code,
			WindowsVirtualKeyCode: kd.KeyCode,
			NativeVirtualKeyCode:  kd.KeyCode,
			Modifiers:             mod,
		}
		_, err := chromedp.Call(ctx, input.DispatchKeyEvent, up)
		return err
	}

	// Single character — send keyDown + char + keyUp.
	if len(key) == 1 {
		char := key
		code := "Key" + strings.ToUpper(char)
		keyCode := int64(strings.ToUpper(char)[0])

		if _, err := chromedp.Call(ctx, input.DispatchKeyEvent, input.DispatchKeyEventParams{
			Type:                  input.DispatchKeyEventTypeKeyDown,
			Key:                   char,
			Code:                  code,
			WindowsVirtualKeyCode: keyCode,
			Modifiers:             mod,
		}); err != nil {
			return err
		}
		if _, err := chromedp.Call(ctx, input.DispatchKeyEvent, input.DispatchKeyEventParams{
			Type:      input.DispatchKeyEventTypeChar,
			Key:       char,
			Text:      char,
			Modifiers: mod,
		}); err != nil {
			return err
		}
		_, err := chromedp.Call(ctx, input.DispatchKeyEvent, input.DispatchKeyEventParams{
			Type:                  input.DispatchKeyEventTypeKeyUp,
			Key:                   char,
			Code:                  code,
			WindowsVirtualKeyCode: keyCode,
			Modifiers:             mod,
		})
		return err
	}

	return fmt.Errorf("unknown key: %s", key)
}

func parseModifiers(s string) chromedp.Modifier {
	var mod chromedp.Modifier
	for _, part := range strings.Split(s, ",") {
		switch strings.TrimSpace(strings.ToLower(part)) {
		case "alt":
			mod |= chromedp.ModifierAlt
		case "ctrl", "control":
			mod |= chromedp.ModifierCtrl
		case "meta", "cmd", "command":
			mod |= chromedp.ModifierMeta
		case "shift":
			mod |= chromedp.ModifierShift
		}
	}
	return mod
}

func hoverByBackendNodeID(ctx context.Context, backendID cdp.BackendNodeID) error {
	if _, err := chromedp.Call(ctx, dom.ScrollIntoViewIfNeeded, dom.ScrollIntoViewIfNeededParams{BackendNodeID: backendID}); err != nil {
		return fmt.Errorf("scroll: %w", err)
	}
	quadRes, err := chromedp.Call(ctx, dom.GetContentQuads, dom.GetContentQuadsParams{BackendNodeID: backendID})
	if err != nil {
		return fmt.Errorf("get quads: %w", err)
	}
	quads := quadRes.Quads
	if len(quads) == 0 {
		return fmt.Errorf("element has no visible quads")
	}
	q := quads[0]
	x := (q[0] + q[2] + q[4] + q[6]) / 4
	y := (q[1] + q[3] + q[5] + q[7]) / 4
	_, err = chromedp.Call(ctx, input.DispatchMouseEvent, input.DispatchMouseEventParams{
		Type: chromedp.MouseMoved,
		X:    x,
		Y:    y,
	})
	return err
}

func hoverBySelector(ctx context.Context, selector string) error {
	// Use JS to get element center, then dispatch mouseMoved.
	js := fmt.Sprintf(`(function() {
		var el = document.querySelector(%q);
		if (!el) return null;
		var r = el.getBoundingClientRect();
		return {x: r.x + r.width/2, y: r.y + r.height/2};
	})()`, selector)
	result, err := chromedp.Run(ctx, chromedp.Evaluate[map[string]any](js))
	if err != nil {
		return fmt.Errorf("evaluate: %w", err)
	}
	if result == nil {
		return fmt.Errorf("element not found: %s", selector)
	}
	x, _ := result["x"].(float64)
	y, _ := result["y"].(float64)
	_, err = chromedp.Call(ctx, input.DispatchMouseEvent, input.DispatchMouseEventParams{
		Type: chromedp.MouseMoved,
		X:    x,
		Y:    y,
	})
	return err
}
