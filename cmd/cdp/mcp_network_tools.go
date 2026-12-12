package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	cdpbrowser "github.com/chromedp/cdproto/browser"
	"github.com/chromedp/cdproto/network"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/chromedp/chromedp"
)

// networkEntry represents a captured network request/response pair.
type networkEntry struct {
	RequestID string            `json:"request_id"`
	URL       string            `json:"url"`
	Method    string            `json:"method"`
	Status    int64             `json:"status,omitempty"`
	MIMEType  string            `json:"mime_type,omitempty"`
	Headers   map[string]string `json:"headers,omitempty"`
	Timestamp string            `json:"timestamp"`
	Duration  float64           `json:"duration_ms,omitempty"`
	Size      float64           `json:"size,omitempty"`
	Finished  bool              `json:"finished"`
}

// networkCollector captures live network events via the CDP Network domain.
type networkCollector struct {
	mu         sync.Mutex
	entries    map[string]*networkEntry // keyed by request ID
	order      []string                 // request IDs in order
	maxEntries int
	running    bool
}

func newNetworkCollector() *networkCollector {
	return &networkCollector{
		entries:    make(map[string]*networkEntry),
		maxEntries: 2000,
	}
}

func (nc *networkCollector) handleEvent(ev any) {
	nc.mu.Lock()
	defer nc.mu.Unlock()

	switch e := ev.(type) {
	case *network.EventRequestWillBeSent:
		id := string(e.RequestID)
		ts := ""
		if e.Timestamp != 0 {
			ts = time.Unix(0, int64(float64(e.Timestamp)*float64(time.Second))).Format(time.RFC3339Nano)
		}
		headers := make(map[string]string)
		if e.Request.Headers != nil {
			for k, v := range e.Request.Headers {
				if s, ok := v.(string); ok {
					headers[k] = s
				}
			}
		}
		entry := &networkEntry{
			RequestID: id,
			URL:       e.Request.URL,
			Method:    e.Request.Method,
			Headers:   headers,
			Timestamp: ts,
		}
		nc.entries[id] = entry
		nc.order = append(nc.order, id)
		nc.evictOldest()

	case *network.EventResponseReceived:
		id := string(e.RequestID)
		entry, ok := nc.entries[id]
		if !ok {
			return
		}
		entry.Status = e.Response.Status
		entry.MIMEType = e.Response.MimeType

	case *network.EventLoadingFinished:
		id := string(e.RequestID)
		entry, ok := nc.entries[id]
		if !ok {
			return
		}
		entry.Finished = true
		entry.Size = e.EncodedDataLength
		if e.Timestamp != 0 {
			// Compute duration from request timestamp.
			if entry.Timestamp != "" {
				if start, err := time.Parse(time.RFC3339Nano, entry.Timestamp); err == nil {
					end := time.Unix(0, int64(float64(e.Timestamp)*float64(time.Second)))
					entry.Duration = float64(end.Sub(start).Milliseconds())
				}
			}
		}

	case *cdpbrowser.EventDownloadWillBegin:
		id := "download:" + e.GUID
		nc.entries[id] = &networkEntry{
			RequestID: id,
			URL:       e.URL,
			Method:    http.MethodGet,
			Timestamp: time.Now().Format(time.RFC3339Nano),
		}
		nc.order = append(nc.order, id)
		nc.evictOldest()

	case *cdpbrowser.EventDownloadProgress:
		id := "download:" + e.GUID
		entry, ok := nc.entries[id]
		if !ok {
			return
		}
		entry.Size = e.ReceivedBytes
		entry.Finished = e.State == cdpbrowser.DownloadProgressStateCompleted ||
			e.State == cdpbrowser.DownloadProgressStateCanceled
	}
}

func (nc *networkCollector) evictOldest() {
	if len(nc.order) <= nc.maxEntries {
		return
	}
	old := nc.order[0]
	nc.order = nc.order[1:]
	delete(nc.entries, old)
}

func (nc *networkCollector) getEntries(urlFilter string, limit int) []networkEntry {
	nc.mu.Lock()
	defer nc.mu.Unlock()
	var result []networkEntry
	for _, id := range nc.order {
		entry, ok := nc.entries[id]
		if !ok {
			continue
		}
		if urlFilter != "" && !strings.Contains(entry.URL, urlFilter) {
			continue
		}
		result = append(result, *entry)
	}
	if limit > 0 && len(result) > limit {
		result = result[len(result)-limit:]
	}
	return result
}

func (nc *networkCollector) clear() {
	nc.mu.Lock()
	defer nc.mu.Unlock()
	nc.entries = make(map[string]*networkEntry)
	nc.order = nil
}

// --- MCP tool registration ---

type StartNetworkLogInput struct{}

type GetNetworkLogInput struct {
	URL   string `json:"url,omitempty"`   // filter by URL substring
	Limit int    `json:"limit,omitempty"` // max entries to return
	Clear bool   `json:"clear,omitempty"` // clear log after reading
}

func registerNetworkTools(server *mcp.Server, s *mcpSession) {
	addMCPTool(server, &mcp.Tool{
		Name:        "start_network_log",
		Description: `Start live network request logging for all current and new browser tabs. Captures URL, method, status, headers, and timing, including requests started by links that open a new tab. Use get_network_log to read entries.`,
	}, func(ctx context.Context, req *mcp.CallToolRequest, input StartNetworkLogInput) (*mcp.CallToolResult, any, error) {
		s.mu.Lock()
		if s.networkLog != nil && s.networkLog.running {
			s.mu.Unlock()
			return &mcp.CallToolResult{
				Content: []mcp.Content{&mcp.TextContent{Text: "network log already active"}},
			}, nil, nil
		}

		nc := newNetworkCollector()
		s.networkLog = nc
		s.mu.Unlock()

		browserCtx, err := s.browserContext(ctx)
		if err != nil {
			return nil, nil, fmt.Errorf("start_network_log: %w", err)
		}

		monitor := newAllTabsMonitor(browserCtx, false, func(targetCtx context.Context) error {
			if err := chromedp.Listen(targetCtx, nc.handleEvent); err != nil {
				return err
			}
			_, err := chromedp.Call(targetCtx, network.Enable, network.EnableParams{})
			return err
		})
		_ = chromedp.ListenBrowser(browserCtx, nc.handleEvent)
		s.mu.Lock()
		outputDir := s.outputDir
		s.mu.Unlock()
		if outputDir == "" {
			s.mu.Lock()
			s.networkLog = nil
			s.mu.Unlock()
			return nil, nil, fmt.Errorf("start_network_log: output directory not configured")
		}
		downloadDir := filepath.Join(outputDir, "downloads")
		if err := os.MkdirAll(downloadDir, 0o755); err != nil {
			return nil, nil, fmt.Errorf("start_network_log: create download directory: %w", err)
		}
		if _, err := chromedp.CallBrowser(browserCtx, cdpbrowser.SetDownloadBehavior, cdpbrowser.SetDownloadBehaviorParams{
			Behavior:      cdpbrowser.SetDownloadBehaviorBehaviorAllow,
			DownloadPath:  downloadDir,
			EventsEnabled: new(true),
		}); err != nil {
			s.mu.Lock()
			s.networkLog = nil
			s.mu.Unlock()
			return nil, nil, fmt.Errorf("start_network_log: enable download events: %w", err)
		}
		if err := monitor.Start(); err != nil {
			monitor.Stop()
			s.mu.Lock()
			s.networkLog = nil
			s.mu.Unlock()
			return nil, nil, fmt.Errorf("start_network_log: %w", err)
		}

		nc.mu.Lock()
		nc.running = true
		nc.mu.Unlock()
		s.mu.Lock()
		s.networkLogMonitor = monitor
		s.mu.Unlock()

		return &mcp.CallToolResult{
			Content: []mcp.Content{&mcp.TextContent{Text: "network log started for all tabs"}},
		}, nil, nil
	})

	addMCPTool(server, &mcp.Tool{
		Name:        "get_network_log",
		Description: `Get captured network requests from start_network_log. Optional URL filter (substring match). Set clear=true to reset.`,
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
	}, func(ctx context.Context, req *mcp.CallToolRequest, input GetNetworkLogInput) (*mcp.CallToolResult, any, error) {
		s.mu.Lock()
		nc := s.networkLog
		s.mu.Unlock()

		if nc == nil {
			return &mcp.CallToolResult{
				Content: []mcp.Content{&mcp.TextContent{Text: "network log not started — call start_network_log first"}},
			}, nil, nil
		}

		entries := nc.getEntries(input.URL, input.Limit)
		if input.Clear {
			nc.clear()
		}

		if len(entries) == 0 {
			return &mcp.CallToolResult{
				Content: []mcp.Content{&mcp.TextContent{Text: "no network entries"}},
			}, nil, nil
		}

		data, err := json.Marshal(entries)
		if err != nil {
			return nil, nil, fmt.Errorf("get_network_log: marshal: %w", err)
		}
		return &mcp.CallToolResult{
			Content: []mcp.Content{&mcp.TextContent{Text: string(data)}},
		}, nil, nil
	})
}
