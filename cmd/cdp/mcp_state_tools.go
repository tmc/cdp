package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/network"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/chromedp/chromedp"
)

// --- State save/load tools ---

// browserState represents a serializable browser state snapshot.
type browserState struct {
	Cookies        []*network.CookieParam `json:"cookies,omitempty"`
	LocalStorage   map[string]string      `json:"local_storage,omitempty"`
	SessionStorage map[string]string      `json:"session_storage,omitempty"`
	URL            string                 `json:"url,omitempty"`
}

type SaveStateInput struct {
	Path string `json:"path,omitempty"`
	Name string `json:"name,omitempty"`
}

type LoadStateInput struct {
	Path string `json:"path,omitempty"`
	Name string `json:"name,omitempty"`
}

func registerStateTools(server *mcp.Server, s *mcpSession) {
	addMCPTool(server, &mcp.Tool{
		Name:        "save_state",
		Description: "Save browser state (cookies, localStorage, sessionStorage, URL) to a JSON file. Provide a path or a name (saved to output dir).",
	}, func(ctx context.Context, req *mcp.CallToolRequest, input SaveStateInput) (*mcp.CallToolResult, any, error) {
		actx := s.activeCtx()
		state := browserState{}

		// Capture cookies.
		if cookieRes, err := chromedp.Call(actx, network.GetCookies, network.GetCookiesParams{}); err == nil {
			for _, c := range cookieRes.Cookies {
				state.Cookies = append(state.Cookies, cookieToCookieParam(c))
			}
		}

		// Capture localStorage.
		if ls, err := chromedp.Run(actx, chromedp.Evaluate[map[string]string](`(function() {
			var r = {};
			for (var i = 0; i < localStorage.length; i++) {
				var k = localStorage.key(i);
				r[k] = localStorage.getItem(k);
			}
			return r;
		})()`)); err == nil {
			state.LocalStorage = ls
		}

		// Capture sessionStorage.
		if ss, err := chromedp.Run(actx, chromedp.Evaluate[map[string]string](`(function() {
			var r = {};
			for (var i = 0; i < sessionStorage.length; i++) {
				var k = sessionStorage.key(i);
				r[k] = sessionStorage.getItem(k);
			}
			return r;
		})()`)); err == nil {
			state.SessionStorage = ss
		}

		// Capture current URL.
		if loc, err := chromedp.Run(actx, chromedp.Location()); err == nil {
			state.URL = loc
		}

		data, err := json.MarshalIndent(state, "", "  ")
		if err != nil {
			return nil, nil, fmt.Errorf("save_state: marshal: %w", err)
		}

		path := resolvePath(input.Path, input.Name, "state", ".json", s.outputDir)
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			return nil, nil, fmt.Errorf("save_state: create dir: %w", err)
		}
		if err := os.WriteFile(path, data, 0644); err != nil {
			return nil, nil, fmt.Errorf("save_state: write: %w", err)
		}

		return &mcp.CallToolResult{
			Content: []mcp.Content{&mcp.TextContent{Text: fmt.Sprintf("state saved to %s (%d cookies, %d localStorage, %d sessionStorage)", path, len(state.Cookies), len(state.LocalStorage), len(state.SessionStorage))}},
		}, nil, nil
	})

	addMCPTool(server, &mcp.Tool{
		Name:        "load_state",
		Description: "Load browser state (cookies, localStorage, sessionStorage) from a JSON file previously saved with save_state. Optionally navigate to the saved URL.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, input LoadStateInput) (*mcp.CallToolResult, any, error) {
		path := resolvePath(input.Path, input.Name, "state", ".json", s.outputDir)
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, nil, fmt.Errorf("load_state: read: %w", err)
		}

		var state browserState
		if err := json.Unmarshal(data, &state); err != nil {
			return nil, nil, fmt.Errorf("load_state: parse: %w", err)
		}

		actx := s.activeCtx()

		// Navigate to saved URL first (so storage operations target the right origin).
		if state.URL != "" {
			if err := chromedp.Do(actx, chromedp.Navigate(state.URL)); err != nil {
				return nil, nil, fmt.Errorf("load_state: navigate: %w", err)
			}
		}

		// Restore cookies.
		if len(state.Cookies) > 0 {
			if _, err := chromedp.Call(actx, network.SetCookies, network.SetCookiesParams{Cookies: state.Cookies}); err != nil {
				return nil, nil, fmt.Errorf("load_state: set cookies: %w", err)
			}
		}

		// Restore localStorage.
		for k, v := range state.LocalStorage {
			js := fmt.Sprintf(`localStorage.setItem(%q, %q)`, k, v)
			if err := chromedp.Do(actx, chromedp.Evaluate[chromedp.Void](js)); err != nil {
				return nil, nil, fmt.Errorf("load_state: set localStorage: %w", err)
			}
		}

		// Restore sessionStorage.
		for k, v := range state.SessionStorage {
			js := fmt.Sprintf(`sessionStorage.setItem(%q, %q)`, k, v)
			if err := chromedp.Do(actx, chromedp.Evaluate[chromedp.Void](js)); err != nil {
				return nil, nil, fmt.Errorf("load_state: set sessionStorage: %w", err)
			}
		}

		return &mcp.CallToolResult{
			Content: []mcp.Content{&mcp.TextContent{Text: fmt.Sprintf("state loaded from %s (%d cookies, %d localStorage, %d sessionStorage)", path, len(state.Cookies), len(state.LocalStorage), len(state.SessionStorage))}},
		}, nil, nil
	})
}

func cookieToCookieParam(c *network.Cookie) *network.CookieParam {
	p := &network.CookieParam{
		Name:     c.Name,
		Value:    c.Value,
		Domain:   c.Domain,
		Path:     c.Path,
		Secure:   c.Secure,
		HTTPOnly: c.HTTPOnly,
	}
	if c.SameSite != "" {
		p.SameSite = c.SameSite
	}
	if c.Expires > 0 {
		p.Expires = cdp.TimeSinceEpoch(c.Expires)
	}
	return p
}

func resolvePath(path, name, prefix, suffix, outputDir string) string {
	if path != "" {
		if !filepath.IsAbs(path) && outputDir != "" {
			return filepath.Join(outputDir, path)
		}
		return path
	}
	n := prefix
	if name != "" {
		n = name
	}
	if outputDir != "" {
		return filepath.Join(outputDir, n+suffix)
	}
	return n + suffix
}
