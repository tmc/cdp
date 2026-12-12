package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/css"
	"github.com/chromedp/cdproto/dom"
	"github.com/chromedp/chromedp"
	"github.com/spf13/cobra"
)

var cssSelector string

var cssCmd = &cobra.Command{
	Use:   "css",
	Short: "Inspect computed styles",
	Long:  `Dumps computed styles for a specific node selected by CSS selector.`,
	Run: func(cmd *cobra.Command, args []string) {
		ctx := createContext()
		tabID, _ := cmd.Flags().GetString("tab")

		if cssSelector == "" {
			log.Fatal("Please specify --selector")
		}

		if err := runCSS(ctx, tabID); err != nil {
			log.Fatalf("CSS inspection failed: %v", err)
		}
	},
}

func init() {
	cssCmd.Flags().String("tab", "", "Target tab ID")
	cssCmd.Flags().StringVarP(&cssSelector, "selector", "s", "", "CSS selector (e.g. 'body', '#app')")
}

func runCSS(ctx context.Context, tabID string) error {
	debugger := NewChromeDebugger(port, verbose)
	defer debugger.Close()

	if err := debugger.Connect(ctx, tabID); err != nil {
		return err
	}

	// Enable DOM and CSS domains
	if _, err := chromedp.Call(debugger.chromeCtx, dom.Enable, dom.EnableParams{}); err != nil {
		return fmt.Errorf("failed to enable domains: %w", err)
	}
	if _, err := chromedp.Call(debugger.chromeCtx, css.Enable, cdp.Empty{}); err != nil {
		return fmt.Errorf("failed to enable domains: %w", err)
	}

	// Get document root
	docRes, err := chromedp.Call(debugger.chromeCtx, dom.GetDocument, dom.GetDocumentParams{})
	if err != nil {
		return fmt.Errorf("failed to get document: %w", err)
	}

	// Query selector
	qsRes, err := chromedp.Call(debugger.chromeCtx, dom.QuerySelector, dom.QuerySelectorParams{
		NodeID:   docRes.Root.NodeID,
		Selector: cssSelector,
	})
	if err != nil {
		return fmt.Errorf("failed to query selector '%s': %w", cssSelector, err)
	}
	if qsRes.NodeID == 0 {
		return fmt.Errorf("node not found for selector '%s'", cssSelector)
	}

	// Get computed style
	csRes, err := chromedp.Call(debugger.chromeCtx, css.GetComputedStyleForNode, css.GetComputedStyleForNodeParams{
		NodeID: qsRes.NodeID,
	})
	if err != nil {
		return fmt.Errorf("failed to get computed styles: %w", err)
	}
	computedStyles := csRes.ComputedStyle

	// Output
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	if err := enc.Encode(computedStyles); err != nil {
		return fmt.Errorf("failed to encode output: %w", err)
	}

	return nil
}
