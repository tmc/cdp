package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/domstorage"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"
	"github.com/spf13/cobra"
)

var storageIsLocal bool

var storageCmd = &cobra.Command{
	Use:   "storage",
	Short: "Inspect LocalStorage or SessionStorage",
	Long:  `Lists items from LocalStorage (default) or SessionStorage for the current page origin.`,
	Run: func(cmd *cobra.Command, args []string) {
		ctx := createContext()
		tabID, _ := cmd.Flags().GetString("tab")

		if err := runStorage(ctx, tabID); err != nil {
			log.Fatalf("Storage inspection failed: %v", err)
		}
	},
}

func init() {
	storageCmd.Flags().String("tab", "", "Target tab ID")
	storageCmd.Flags().BoolVarP(&storageIsLocal, "local", "l", true, "Inspect LocalStorage (set to false for SessionStorage)")
}

func runStorage(ctx context.Context, tabID string) error {
	debugger := NewChromeDebugger(port, verbose)
	defer debugger.Close()

	if err := debugger.Connect(ctx, tabID); err != nil {
		return err
	}

	if _, err := chromedp.Call(debugger.chromeCtx, domstorage.Enable, cdp.Empty{}); err != nil {
		return err
	}

	treeRes, err := chromedp.Call(debugger.chromeCtx, page.GetResourceTree, cdp.Empty{})
	if err != nil {
		return fmt.Errorf("failed to get resource tree: %w", err)
	}
	origin := treeRes.FrameTree.Frame.SecurityOrigin

	storageID := &domstorage.StorageID{
		SecurityOrigin: origin,
		IsLocalStorage: storageIsLocal,
	}

	itemsRes, err := chromedp.Call(debugger.chromeCtx, domstorage.GetDOMStorageItems, domstorage.GetDOMStorageItemsParams{
		StorageID: storageID,
	})
	if err != nil {
		return err
	}
	items := itemsRes.Entries

	// Output as JSON
	output := make(map[string]string)
	for _, item := range items {
		if len(item) == 2 {
			output[item[0]] = item[1]
		}
	}

	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	if err := enc.Encode(output); err != nil {
		return fmt.Errorf("failed to encode items: %w", err)
	}

	return nil
}
