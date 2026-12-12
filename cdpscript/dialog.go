package cdpscript

import (
	"context"
	"fmt"
	"strings"

	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"
	"rsc.io/script"
)

type dialogAction struct {
	accept     bool
	promptText string
}

func (e *Engine) cmdDialog() script.Cmd {
	return simpleCmd("handle next JavaScript dialog", "accept|dismiss [prompt-text]", func(s *script.State, args []string) error {
		action, err := parseDialogArgs(args)
		if err != nil {
			return err
		}
		if err := e.ensureBrowser(s.Context()); err != nil {
			return err
		}
		if err := e.armDialog(action); err != nil {
			return err
		}
		if e.verbose {
			name := "dismiss"
			if action.accept {
				name = "accept"
			}
			fmt.Fprintf(e.stderr, "[dialog] armed %s\n", name)
		}
		return nil
	})
}

func parseDialogArgs(args []string) (*dialogAction, error) {
	if len(args) == 0 {
		return nil, fmt.Errorf("dialog requires accept or dismiss")
	}
	switch args[0] {
	case "accept":
		return &dialogAction{
			accept:     true,
			promptText: strings.Join(args[1:], " "),
		}, nil
	case "dismiss":
		if len(args) != 1 {
			return nil, fmt.Errorf("dialog dismiss does not accept prompt text")
		}
		return &dialogAction{}, nil
	default:
		return nil, fmt.Errorf("unknown dialog action %q", args[0])
	}
}

func (e *Engine) armDialog(action *dialogAction) error {
	if e.browser == nil || e.browser.Context() == nil {
		return fmt.Errorf("browser not initialized")
	}
	ctx := e.browser.Context()

	e.dialogMu.Lock()
	e.dialogAction = action
	needListen := !e.dialogListening
	e.dialogMu.Unlock()

	if needListen {
		if _, err := chromedp.Call(ctx, page.Enable, page.EnableParams{}); err != nil {
			return fmt.Errorf("enable dialog events: %w", err)
		}
		if err := chromedp.Listen(ctx, func(ev any) {
			e.handleDialogEvent(ctx, ev)
		}); err != nil {
			return fmt.Errorf("listen dialog events: %w", err)
		}
		e.dialogMu.Lock()
		e.dialogListening = true
		e.dialogMu.Unlock()
	}
	return nil
}

func (e *Engine) handleDialogEvent(ctx context.Context, ev any) {
	if _, ok := ev.(*page.EventJavascriptDialogOpening); !ok {
		return
	}

	e.dialogMu.Lock()
	action := e.dialogAction
	e.dialogAction = nil
	e.dialogMu.Unlock()
	if action == nil {
		return
	}

	// Dismissing the dialog has to happen off the listener goroutine: chromedp
	// dispatches events synchronously, so calling Run here would deadlock. Bound
	// the handler by the script timeout and track it so cleanup can wait for it
	// rather than leaving it to outlive the run.
	e.dialogWG.Add(1)
	go func() {
		defer e.dialogWG.Done()
		ctx, cancel := context.WithTimeout(ctx, e.scriptTimeout())
		defer cancel()

		params := page.HandleJavaScriptDialogParams{
			Accept:     action.accept,
			PromptText: action.promptText,
		}
		if _, err := chromedp.Call(ctx, page.HandleJavaScriptDialog, params); err != nil && e.verbose {
			fmt.Fprintf(e.stderr, "[dialog] handle: %v\n", err)
		}
	}()
}
