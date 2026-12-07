package browser

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/ioutil"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/chromedp/cdproto/target"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/remote"
)

// RemoteDebuggingInfo represents information about Chrome's remote debugging endpoint
type RemoteDebuggingInfo struct {
	Browser              string `json:"Browser"`
	ProtocolVersion      string `json:"Protocol-Version"`
	UserAgent            string `json:"User-Agent"`
	V8Version            string `json:"V8-Version"`
	WebKitVersion        string `json:"WebKit-Version"`
	WebSocketDebuggerURL string `json:"webSocketDebuggerUrl"`
}

// ChromeTab represents a Chrome tab/page
type ChromeTab struct {
	Description          string `json:"description"`
	DevtoolsFrontendURL  string `json:"devtoolsFrontendUrl"`
	ID                   string `json:"id"`
	Title                string `json:"title"`
	Type                 string `json:"type"`
	URL                  string `json:"url"`
	WebSocketDebuggerURL string `json:"webSocketDebuggerUrl"`
}

// GetRemoteDebuggingInfo retrieves Chrome's remote debugging information
func GetRemoteDebuggingInfo(host string, port int) (*RemoteDebuggingInfo, error) {
	url := fmt.Sprintf("http://%s:%d/json/version", host, port)

	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Get(url)
	if err != nil {
		return nil, fmt.Errorf(fmt.Sprintf("failed to connect to Chrome at %s:%d", host, port)+": %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("unexpected status code: %d", resp.StatusCode)
	}

	body, err := ioutil.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("reading response body: %w", err)
	}

	var info RemoteDebuggingInfo
	if err := json.Unmarshal(body, &info); err != nil {
		return nil, fmt.Errorf("parsing JSON response: %w", err)
	}

	return &info, nil
}

// ListTabs returns a list of all open tabs in Chrome
func ListTabs(host string, port int) ([]ChromeTab, error) {
	url := fmt.Sprintf("http://%s:%d/json", host, port)

	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Get(url)
	if err != nil {
		return nil, fmt.Errorf(fmt.Sprintf("failed to connect to Chrome at %s:%d", host, port)+": %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("unexpected status code: %d", resp.StatusCode)
	}

	body, err := ioutil.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("reading response body: %w", err)
	}

	var tabs []ChromeTab
	if err := json.Unmarshal(body, &tabs); err != nil {
		return nil, fmt.Errorf("parsing JSON response: %w", err)
	}

	return tabs, nil
}

// ConnectToTab connects to an existing Chrome tab by its ID
func (b *Browser) ConnectToTab(ctx context.Context, host string, port int, tabID string) error {
	// Find the tab
	tabs, err := ListTabs(host, port)
	if err != nil {
		return fmt.Errorf("listing tabs: %w", err)
	}

	var targetTab *ChromeTab
	for _, tab := range tabs {
		if tab.ID == tabID || tab.URL == tabID {
			targetTab = &tab
			break
		}
	}

	if targetTab == nil {
		return fmt.Errorf("tab not found: %s", tabID)
	}

	// Connect directly to the tab's WebSocket URL
	if targetTab.WebSocketDebuggerURL == "" {
		return fmt.Errorf("tab %s has no WebSocket URL (may already be attached)", tabID)
	}

	return b.ConnectToTabWebSocket(ctx, targetTab.WebSocketDebuggerURL)
}

// ConnectToExistingTab connects to an existing tab without creating a new one
func (b *Browser) ConnectToExistingTab(ctx context.Context, browserWSURL string, tabID string) error {
	// Create a remote allocator pointing to the browser
	allocCtx, allocCancel := remote.NewAllocator(ctx, browserWSURL)

	// Create the browser context with the specific target ID
	var browserCtx context.Context
	var browserCancel context.CancelFunc

	opts := []chromedp.ContextOption{
		chromedp.WithTargetID(target.ID(tabID)), chromedp.WithDetachOnCancel(),
	}

	opts = append(opts, chromedp.WithErrorf(filteredErrorf))
	if b.opts.Verbose {
		opts = append(opts, chromedp.WithLogf(log.Printf))
	}

	browserCtx, browserCancel = chromedp.NewContext(allocCtx, opts...)
	if err := chromedp.Do(browserCtx); err != nil {
		browserCancel()
		allocCancel()
		return fmt.Errorf("initialize existing tab connection: %w", err)
	}

	// Store context and cancel functions
	b.setRemoteContext(browserCtx, browserCancel, allocCancel)

	// Mark that we're attached to an existing tab (don't close on cleanup)
	b.attachedToTab = true

	return nil
}

// ConnectToTabWebSocket connects to a specific tab via its WebSocket URL.
// Uses chromedp.WithTargetID and chromedp.WithDetachOnCancel to attach to
// the existing tab instead of creating a new one.
func (b *Browser) ConnectToTabWebSocket(ctx context.Context, tabWSURL string) error {
	// Extract the target ID from the WebSocket URL
	// URL format: ws://localhost:9222/devtools/page/{targetID}
	parts := strings.Split(tabWSURL, "/")
	if len(parts) < 1 {
		return fmt.Errorf("invalid WebSocket URL: %s", tabWSURL)
	}
	tabID := parts[len(parts)-1]

	// Get the browser's WebSocket URL from /json/version
	// Parse host:port from the tab's WebSocket URL
	host := "localhost"
	port := 9222
	if strings.Contains(tabWSURL, "://") {
		urlParts := strings.Split(tabWSURL, "://")
		if len(urlParts) > 1 {
			hostPort := strings.Split(urlParts[1], "/")[0]
			colonIdx := strings.LastIndex(hostPort, ":")
			if colonIdx > 0 {
				host = hostPort[:colonIdx]
				fmt.Sscanf(hostPort[colonIdx+1:], "%d", &port)
			} else {
				host = hostPort
			}
		}
	}

	info, err := GetRemoteDebuggingInfo(host, port)
	if err != nil {
		return fmt.Errorf("getting remote debugging info: %w", err)
	}

	browserWSURL := info.WebSocketDebuggerURL
	if browserWSURL == "" {
		return fmt.Errorf("no browser WebSocket URL available")
	}

	if b.opts.Verbose {
		log.Printf("Browser WebSocket URL: %s", browserWSURL)
		log.Printf("Attaching to target ID: %s", tabID)
	}

	// Create a remote allocator pointing to the browser
	allocCtx, allocCancel := remote.NewAllocator(ctx, browserWSURL)

	if b.opts.Verbose {
		log.Printf("Created remote allocator")
	}

	// Attach directly to the existing target from the allocator with WithTargetID
	// and WithDetachOnCancel. Don't initialize a parent context first - that would
	// create a new tab.
	var tabCtx context.Context
	var tabCancel context.CancelFunc

	if b.opts.Verbose {
		tabCtx, tabCancel = chromedp.NewContext(allocCtx,
			chromedp.WithTargetID(target.ID(tabID)), chromedp.WithDetachOnCancel(),
			chromedp.WithLogf(log.Printf),
			chromedp.WithErrorf(filteredErrorf))
	} else {
		tabCtx, tabCancel = chromedp.NewContext(allocCtx,
			chromedp.WithTargetID(target.ID(tabID)), chromedp.WithDetachOnCancel(),
			chromedp.WithErrorf(filteredErrorf))
	}

	if b.opts.Verbose {
		log.Printf("Created tab context, running init...")
	}

	// Initialize the tab context
	if err := chromedp.Do(tabCtx); err != nil {
		tabCancel()
		allocCancel()
		return fmt.Errorf("initializing tab connection: %w", err)
	}

	if b.opts.Verbose {
		log.Printf("Connection to tab initialized successfully")
	}

	// Store context and cancel functions
	b.setRemoteContext(tabCtx, tabCancel, allocCancel)

	// Mark that we're attached to an existing tab
	b.attachedToTab = true

	return nil
}

// ConnectToWebSocket connects to a Chrome instance via WebSocket URL (creates new tab).
// It initializes the connection before returning.
func (b *Browser) ConnectToWebSocket(ctx context.Context, wsURL string) error {
	// Create a new context with the WebSocket URL
	allocCtx, allocCancel := remote.NewAllocator(ctx, wsURL)

	// Create the browser context
	var browserCtx context.Context
	var browserCancel context.CancelFunc

	if b.opts.Verbose {
		browserCtx, browserCancel = chromedp.NewContext(
			allocCtx,
			chromedp.WithLogf(log.Printf),
			chromedp.WithErrorf(filteredErrorf),
		)
	} else {
		browserCtx, browserCancel = chromedp.NewContext(allocCtx,
			chromedp.WithErrorf(filteredErrorf))
	}
	if err := chromedp.Do(browserCtx); err != nil {
		browserCancel()
		allocCancel()
		return fmt.Errorf("initialize websocket connection: %w", err)
	}

	// Store context and cancel functions
	b.ctx = browserCtx
	b.cancelFunc = sync.OnceFunc(func() {
		browserCancel()
		allocCancel()
	})

	return nil
}

// ConnectToRunningChrome connects to an already running Chrome instance (creates new tab)
func (b *Browser) ConnectToRunningChrome(ctx context.Context, host string, port int) error {
	// Get debugging info
	info, err := GetRemoteDebuggingInfo(host, port)
	if err != nil {
		return err
	}

	if info.WebSocketDebuggerURL == "" {
		return errors.New("Chrome instance does not have remote debugging enabled")
	}

	// Connect via WebSocket
	return b.ConnectToWebSocket(ctx, info.WebSocketDebuggerURL)
}

// ConnectToFirstTab connects to the first page tab in a running Chrome instance
// without creating a new blank tab. Falls back to ConnectToRunningChrome if no
// page tabs are found.
func (b *Browser) ConnectToFirstTab(ctx context.Context, host string, port int) error {
	tabs, err := ListTabs(host, port)
	if err != nil {
		// Fall back to creating a new tab if we can't list tabs
		return b.ConnectToRunningChrome(ctx, host, port)
	}

	// Find the first page-type tab
	for _, tab := range tabs {
		if tab.Type == "page" && tab.WebSocketDebuggerURL != "" {
			if b.opts.Verbose {
				log.Printf("Connecting to existing tab: %s (%s)", tab.Title, tab.URL)
			}
			return b.ConnectToTabWebSocket(ctx, tab.WebSocketDebuggerURL)
		}
	}

	// No page tabs found, fall back to creating a new tab
	if b.opts.Verbose {
		log.Printf("No existing page tabs found, creating new tab")
	}
	return b.ConnectToRunningChrome(ctx, host, port)
}

// setRemoteContext owns the attachment and allocator cleanup as one operation.
func (b *Browser) setRemoteContext(ctx context.Context, cancel, allocCancel context.CancelFunc) {
	b.ctx = ctx
	b.cancelFunc = sync.OnceFunc(func() {
		cancel()
		allocCancel()
	})
}
