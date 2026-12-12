package main

import (
	"context"
	"fmt"
	"log"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/device"
	"github.com/spf13/cobra"
)

var (
	emulateDeviceName string
	emulateWidth      int64
	emulateHeight     int64
	emulateUA         string
)

var emulateCmd = &cobra.Command{
	Use:   "emulate",
	Short: "Emulate a device or custom metrics",
	Long:  `Sets device metrics and User-Agent to emulate a specific device (e.g., "iPhone 12") or custom viewport.`,
	Run: func(cmd *cobra.Command, args []string) {
		ctx := createContext()
		tabID, _ := cmd.Flags().GetString("tab")

		if err := runEmulation(ctx, tabID); err != nil {
			log.Fatalf("Emulation failed: %v", err)
		}
	},
}

func init() {
	emulateCmd.Flags().String("tab", "", "Target tab ID")
	emulateCmd.Flags().StringVar(&emulateDeviceName, "device", "", "Device name to emulate (e.g., 'iPhone 12')")
	emulateCmd.Flags().Int64Var(&emulateWidth, "width", 0, "Custom width (if device not specified)")
	emulateCmd.Flags().Int64Var(&emulateHeight, "height", 0, "Custom height (if device not specified)")
	emulateCmd.Flags().StringVar(&emulateUA, "user-agent", "", "Custom User-Agent")
}

func runEmulation(ctx context.Context, tabID string) error {
	debugger := NewChromeDebugger(port, verbose)
	defer debugger.Close()

	if err := debugger.Connect(ctx, tabID); err != nil {
		return err
	}

	var actions []chromedp.Action[chromedp.Void]

	if emulateDeviceName != "" {

		d, ok := lookupDevice(emulateDeviceName)
		if !ok {
			return fmt.Errorf("unknown device: %s", emulateDeviceName)
		}
		info := d.Device()
		actions = append(actions, chromedp.Emulate(info))
		log.Printf("Emulating %s: %dx%d (UA: %s)", emulateDeviceName, info.Width, info.Height, info.UserAgent)

	} else {
		// Custom metrics
		if emulateWidth > 0 && emulateHeight > 0 {
			actions = append(actions, chromedp.Func(func(ctx context.Context, t *chromedp.Target) error {
				_, err := cdp.Call(ctx, t, emulation.SetDeviceMetricsOverride, emulation.SetDeviceMetricsOverrideParams{
					Width:             emulateWidth,
					Height:            emulateHeight,
					DeviceScaleFactor: 1.0,
					Mobile:            false,
				})
				return err
			}))
			log.Printf("Setting metrics: %dx%d", emulateWidth, emulateHeight)
		}
		if emulateUA != "" {
			actions = append(actions, chromedp.Func(func(ctx context.Context, t *chromedp.Target) error {
				_, err := cdp.Call(ctx, t, emulation.SetUserAgentOverride, emulation.SetUserAgentOverrideParams{
					UserAgent: emulateUA,
				})
				return err
			}))
			log.Printf("Setting User-Agent: %s", emulateUA)
		}
	}

	if len(actions) == 0 {
		return fmt.Errorf("please specify --device or --width/--height/--user-agent")
	}

	// Apply emulation
	if err := chromedp.Do(debugger.chromeCtx, actions...); err != nil {
		return fmt.Errorf("failed to set emulation: %w", err)
	}

	log.Println("Emulation applied successfully.")
	return nil
}

// lookupDevice returns the chromedp device preset with the given name.
func lookupDevice(name string) (chromedp.Device, bool) {
	switch name {
	case "iPhone 12":
		return device.IPhone12, true
	case "iPhone 12 Pro":
		return device.IPhone12Pro, true
	case "Pixel 5":
		return device.Pixel5, true
	case "iPad Pro":
		return device.IPadPro, true
	default:
		return nil, false
	}
}
