package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"os/signal"
	"syscall"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/chromedp"
	"github.com/spf13/cobra"
)

var (
	networkFormat   string
	networkThrottle string
	networkBlock    string
)

var networkCmd = &cobra.Command{
	Use:   "network",
	Short: "Monitor network traffic",
	Long:  `Streams network events (requests and responses) to stdout.`,
	Run: func(cmd *cobra.Command, args []string) {
		ctx := createContext()
		tabID, _ := cmd.Flags().GetString("tab")

		if err := runNetworkMonitor(ctx, tabID); err != nil {
			log.Fatalf("Network monitor failed: %v", err)
		}
	},
}

func init() {
	networkCmd.Flags().String("tab", "", "Target tab ID")
	networkCmd.Flags().StringVarP(&networkFormat, "format", "f", "json", "Output format (json)")
	networkCmd.Flags().StringVar(&networkThrottle, "throttle", "", "Network throttle profile (offline, slow3g, fast3g)")
	networkCmd.Flags().StringVar(&networkBlock, "block", "", "URL pattern to block (e.g. '*.png')")
}

func runNetworkMonitor(ctx context.Context, tabID string) error {
	debugger := NewChromeDebugger(port, verbose)
	defer debugger.Close()

	if err := debugger.Connect(ctx, tabID); err != nil {
		return err
	}

	// Signalling channel
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, syscall.SIGINT, syscall.SIGTERM)

	// Enable Network domain
	if _, err := chromedp.Call(debugger.chromeCtx, network.Enable, network.EnableParams{}); err != nil {
		return fmt.Errorf("failed to enable network: %w", err)
	}

	var actions []chromedp.Action[chromedp.Void]

	// Apply Throttling
	if networkThrottle != "" {
		var offline bool
		var latency float64
		var downloadThroughput, uploadThroughput float64

		switch networkThrottle {
		case "offline":
			offline = true
			latency = 0
			downloadThroughput = 0
			uploadThroughput = 0
		case "slow3g":
			offline = false
			latency = 100
			downloadThroughput = 500 * 1024 / 8 // 500 kbps
			uploadThroughput = 500 * 1024 / 8
		case "fast3g":
			offline = false
			latency = 20
			downloadThroughput = 1.6 * 1024 * 1024 / 8 // 1.6 Mbps
			uploadThroughput = 750 * 1024 / 8          // 750 kbps
		default:
			log.Printf("Unknown throttle profile '%s', ignoring (use offline, slow3g, fast3g)", networkThrottle)
		}

		if networkThrottle == "offline" || latency > 0 {
			log.Printf("Applying throttle: %s", networkThrottle)
			actions = append(actions, chromedp.Func(func(ctx context.Context, t *chromedp.Target) error {
				_, err := cdp.Call(ctx, t, network.OverrideNetworkState, network.OverrideNetworkStateParams{
					Offline:            offline,
					Latency:            latency,
					DownloadThroughput: downloadThroughput,
					UploadThroughput:   uploadThroughput,
				})
				return err
			}))
		}
	}

	// Apply Blocking
	if networkBlock != "" {
		log.Printf("Blocking URLs matching: %s", networkBlock)
		actions = append(actions, chromedp.Func(func(ctx context.Context, t *chromedp.Target) error {
			_, err := cdp.Call(ctx, t, network.SetBlockedURLs, network.SetBlockedURLsParams{
				URLPatterns: []*network.BlockPattern{
					{URLPattern: networkBlock, Block: true},
				},
			})
			return err
		}))
	}

	if len(actions) > 0 {
		if err := chromedp.Do(debugger.chromeCtx, actions...); err != nil {
			return fmt.Errorf("failed to apply network conditions: %w", err)
		}
	}

	log.Println("Monitoring network traffic... Press Ctrl+C to stop.")

	// Event listener loop
	if err := chromedp.Listen(debugger.chromeCtx, func(ev any) {
		switch e := ev.(type) {
		case *network.EventRequestWillBeSent:
			printEvent("request", e)
		case *network.EventResponseReceived:
			printEvent("response", e)
		case *network.EventLoadingFailed:
			printEvent("failed", e)
		}
	}); err != nil {
		return fmt.Errorf("failed to listen for network events: %w", err)
	}

	// Wait for signal
	<-sigs
	log.Println("Stopping network monitor...")
	return nil
}

func printEvent(typeStr string, ev interface{}) {
	data := map[string]interface{}{
		"type":  typeStr,
		"event": ev,
	}
	enc := json.NewEncoder(os.Stdout)
	// One event per line, for streaming.
	if err := enc.Encode(data); err != nil {
		log.Printf("Failed to encode event: %v", err)
	}
}
