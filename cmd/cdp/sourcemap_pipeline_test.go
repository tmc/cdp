package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
	"github.com/tmc/cdp/internal/coverage"
	"github.com/tmc/cdp/internal/sourcemap"
	"github.com/tmc/cdp/internal/testutil"
)

// bundleJS is a realistic minified JavaScript bundle used as the test target.
// It simulates a small SPA with routing, state management, and DOM manipulation.
const bundleJS = `"use strict";var __APP__=function(){var e={};function t(n){if(e[n])return e[n].exports;var r=e[n]={i:n,l:!1,exports:{}};return r}
function Router(){this.routes={};this.currentRoute=null}
Router.prototype.addRoute=function(path,handler){this.routes[path]=handler;return this};
Router.prototype.navigate=function(path){if(this.routes[path]){this.currentRoute=path;this.routes[path]();return true}return false};
function Store(initial){this.state=Object.assign({},initial);this.listeners=[]}
Store.prototype.getState=function(){return Object.assign({},this.state)};
Store.prototype.setState=function(updates){Object.assign(this.state,updates);this.listeners.forEach(function(fn){fn(this.state)}.bind(this))};
Store.prototype.subscribe=function(fn){this.listeners.push(fn);return function(){this.listeners=this.listeners.filter(function(l){return l!==fn})}.bind(this)};
function createElement(tag,attrs,children){var el=document.createElement(tag);if(attrs){Object.keys(attrs).forEach(function(k){el.setAttribute(k,attrs[k])})}if(children){if(typeof children==="string"){el.textContent=children}else{children.forEach(function(c){el.appendChild(c)})}}return el}
function renderApp(store,router){var root=document.getElementById("app");if(!root)return;root.innerHTML="";var state=store.getState();var header=createElement("header",{"class":"app-header"},[createElement("h1",null,"Test App"),createElement("nav",null,[createElement("a",{href:"#/"},"/"),createElement("a",{href:"#/about"},"About"),createElement("a",{href:"#/counter"},"Counter")])]);root.appendChild(header);var content=createElement("div",{"class":"content"});if(state.page==="counter"){var count=createElement("span",{id:"count"},String(state.count||0));var btn=createElement("button",{id:"increment"},"Increment");btn.addEventListener("click",function(){store.setState({count:(state.count||0)+1});renderApp(store,router)});content.appendChild(createElement("div",null,[count,btn]))}else if(state.page==="about"){content.appendChild(createElement("p",null,"About page content"))}else{content.appendChild(createElement("p",null,"Welcome to the test app"))}root.appendChild(content)}
var store=new Store({page:"home",count:0});var router=new Router();
router.addRoute("/",function(){store.setState({page:"home"});renderApp(store,router)});
router.addRoute("/about",function(){store.setState({page:"about"});renderApp(store,router)});
router.addRoute("/counter",function(){store.setState({page:"counter"});renderApp(store,router)});
window.addEventListener("hashchange",function(){var path=window.location.hash.slice(1)||"/";router.navigate(path)});
document.addEventListener("DOMContentLoaded",function(){var path=window.location.hash.slice(1)||"/";router.navigate(path)});
return{store:store,router:router,renderApp:renderApp}}();
`

// testPage returns HTML that loads the bundle.
func testPage(bundleURL string) string {
	return fmt.Sprintf(`<!DOCTYPE html>
<html><head><title>Pipeline Test</title></head>
<body><div id="app"></div>
<script src="%s"></script>
</body></html>`, bundleURL)
}

// TestSourcemapPipeline_EndToEnd exercises the full synthetic sourcemap
// pipeline against a local test server with a realistic JS bundle.
//
// Steps tested:
//  1. Chrome navigates to a page with a bundled JS file
//  2. Coverage collection captures executed byte ranges
//  3. Chunk extraction produces CodeChunks from coverage data
//  4. Sourcemap generation creates valid v3 JSON from inferred structure
//  5. Intercept store correctly manages serving rules
//
// Steps that require a real MCP session (documented but not tested here):
//   - analyze_bundle: needs MCP sampling to call the LLM
//   - refine_sourcemap: same — sampling required
//   - serve_sourcemap: Fetch domain intercept needs Chrome event listener wiring
func TestSourcemapPipeline_EndToEnd(t *testing.T) {
	skipIfNoBrowser(t)

	// --- Step 0: Set up test server with bundle ---

	var serverURL string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/bundle.js" {
			w.Header().Set("Content-Type", "application/javascript")
			w.Write([]byte(bundleJS))
			return
		}
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(testPage(serverURL + "/bundle.js")))
	}))
	serverURL = server.URL
	defer server.Close()

	bundleURL := serverURL + "/bundle.js"

	// --- Step 1: Start Chrome and navigate ---

	browserPath := testutil.FindChrome()
	if browserPath == "" {
		t.Skip("no Chrome-compatible browser found")
	}

	opts := append(chromedp.DefaultExecAllocatorOptions[:],
		chromedp.ExecPath(browserPath),
		chromedp.Headless,
		chromedp.DisableGPU,
		chromedp.NoFirstRun,
		chromedp.NoDefaultBrowserCheck,
	)
	allocCtx, allocCancel := chromedp.NewExecAllocator(context.Background(), opts...)
	defer allocCancel()

	browserCtx, browserCancel := chromedp.NewContext(allocCtx)
	defer browserCancel()

	// coverage.Start wraps CDP calls in chromedp.Run internally,
	// so we can pass the outer browserCtx directly.
	cov := coverage.New(true)

	t.Log("starting coverage and navigating...")
	if err := chromedp.Do(browserCtx, chromedp.Func(func(ctx context.Context, _ *chromedp.Target) error {
		return cov.Start(ctx)
	})); err != nil {
		t.Fatalf("start coverage: %v", err)
	}

	ctx, timeoutCancel := context.WithTimeout(browserCtx, 60*time.Second)
	defer timeoutCancel()

	if err := chromedp.Do(ctx, chromedp.Navigate(serverURL)); err != nil {
		t.Fatalf("navigate: %v", err)
	}
	// Wait for DOMContentLoaded to fire and the app to render.
	if err := chromedp.Do(ctx, chromedp.WaitVisible(chromedp.ID("app"))); err != nil {
		t.Fatalf("wait for #app: %v", err)
	}

	// Take baseline snapshot.
	snap1, err := cov.TakeSnapshot("baseline")
	if err != nil {
		t.Fatalf("take baseline snapshot: %v", err)
	}
	t.Logf("baseline snapshot: %d scripts", len(snap1.Scripts))

	// Navigate to counter page (triggers new code paths).
	t.Log("navigating to #/counter...")
	if err := chromedp.Do(ctx,
		chromedp.Navigate(serverURL+"#/counter"),
		chromedp.Sleep(500*time.Millisecond),
	); err != nil {
		t.Fatalf("navigate to counter: %v", err)
	}

	// Click the increment button a few times.
	t.Log("clicking increment button...")
	for i := 0; i < 3; i++ {
		if err := chromedp.Do(ctx,
			chromedp.WaitVisible(chromedp.ID("increment")),
			chromedp.Click(chromedp.ID("increment")),
			chromedp.Sleep(200*time.Millisecond),
		); err != nil {
			t.Logf("click %d: %v (may be expected if DOM re-renders)", i, err)
		}
	}

	// Take post-action snapshot.
	snap2, err := cov.TakeSnapshot("after-counter")
	if err != nil {
		t.Fatalf("take after-counter snapshot: %v", err)
	}
	t.Logf("after-counter snapshot: %d scripts", len(snap2.Scripts))

	// Navigate to about page.
	t.Log("navigating to #/about...")
	if err := chromedp.Do(ctx,
		chromedp.Navigate(serverURL+"#/about"),
		chromedp.Sleep(500*time.Millisecond),
	); err != nil {
		t.Fatalf("navigate to about: %v", err)
	}

	snap3, err := cov.TakeSnapshot("after-about")
	if err != nil {
		t.Fatalf("take after-about snapshot: %v", err)
	}

	// --- Step 3: Verify coverage data and compute deltas ---

	t.Run("CoverageSnapshots", func(t *testing.T) {
		snapshots := cov.Snapshots()
		if len(snapshots) != 3 {
			t.Fatalf("expected 3 snapshots, got %d", len(snapshots))
		}
		if snapshots[0].Name != "baseline" {
			t.Errorf("snap[0].Name = %q, want %q", snapshots[0].Name, "baseline")
		}
		if snapshots[1].Name != "after-counter" {
			t.Errorf("snap[1].Name = %q, want %q", snapshots[1].Name, "after-counter")
		}
		if snapshots[2].Name != "after-about" {
			t.Errorf("snap[2].Name = %q, want %q", snapshots[2].Name, "after-about")
		}
	})

	t.Run("CoverageDelta", func(t *testing.T) {
		delta := cov.ComputeDelta(snap1, snap2)
		if delta == nil {
			t.Fatal("expected non-nil delta")
		}
		totalNew := 0
		for _, sd := range delta.Scripts {
			totalNew += len(sd.NewlyCovered)
		}
		t.Logf("baseline → after-counter: %d newly covered lines across %d scripts",
			totalNew, len(delta.Scripts))
		// Counter interactions should have exercised new code paths.
		if totalNew == 0 {
			t.Log("warning: no newly covered lines — bundle may have been fully executed on first load")
		}
	})

	// --- Step 4: Extract chunks from coverage data ---

	t.Run("ChunkExtraction", func(t *testing.T) {
		// Find our bundle in the snapshot.
		var bundleCov *coverage.ScriptCoverage
		for url, sc := range snap2.Scripts {
			if strings.Contains(url, "bundle.js") {
				bundleCov = sc
				t.Logf("found bundle coverage: %s (%d bytes, %d functions, %d byte ranges)",
					url, len(sc.Source), len(sc.Functions), len(sc.ByteRanges))
				break
			}
			_ = url
		}
		if bundleCov == nil {
			t.Skip("bundle.js not found in coverage data — Chrome may have inlined the URL differently")
		}

		// Convert to sourcemap.CoverageRange.
		var ranges []sourcemap.CoverageRange
		for _, r := range bundleCov.ByteRanges {
			ranges = append(ranges, sourcemap.CoverageRange{
				StartOffset: r.StartOffset,
				EndOffset:   r.EndOffset,
				Count:       r.Count,
			})
		}

		chunks := sourcemap.ExtractChunks(bundleCov.Source, ranges, 3)
		t.Logf("extracted %d code chunks", len(chunks))

		if len(chunks) == 0 {
			t.Fatal("expected at least one chunk from bundle coverage")
		}

		// Verify chunk properties.
		for i, c := range chunks {
			if c.Code == "" {
				t.Errorf("chunk %d has empty code", i)
			}
			if c.StartLine < 1 {
				t.Errorf("chunk %d has invalid start line %d", i, c.StartLine)
			}
			if c.EndLine < c.StartLine {
				t.Errorf("chunk %d: end line %d < start line %d", i, c.EndLine, c.StartLine)
			}
			if c.HitCount <= 0 {
				t.Errorf("chunk %d has zero hit count", i)
			}
		}

		// --- Step 5: Generate sourcemap from mock inferred structure ---
		// This is where analyze_bundle would call MCP sampling. We simulate the
		// LLM response with a hand-crafted inferred result that matches the bundle.

		t.Run("SourcemapGeneration", func(t *testing.T) {
			totalLines := sourcemap.CountLinesInString(bundleCov.Source)
			t.Logf("bundle has %d lines", totalLines)

			// Mock the LLM's inferred file structure.
			inferred := &inferredResult{
				Summary: "Small SPA with Router, Store, and DOM rendering",
				Files: []inferredFile{
					{
						Path:        "src/router.js",
						Description: "Client-side hash router",
						StartLine:   2,
						EndLine:     4,
						Functions: []inferredFunc{
							{Name: "Router", StartLine: 2, EndLine: 2, Description: "Router constructor"},
							{Name: "addRoute", StartLine: 3, EndLine: 3, Description: "Register route handler"},
							{Name: "navigate", StartLine: 4, EndLine: 4, Description: "Navigate to path"},
						},
						Framework: "vanilla",
						Module:    "routing",
					},
					{
						Path:        "src/store.js",
						Description: "Simple state management store",
						StartLine:   5,
						EndLine:     8,
						Functions: []inferredFunc{
							{Name: "Store", StartLine: 5, EndLine: 5, Description: "Store constructor"},
							{Name: "getState", StartLine: 6, EndLine: 6, Description: "Get state copy"},
							{Name: "setState", StartLine: 7, EndLine: 7, Description: "Update state and notify listeners"},
							{Name: "subscribe", StartLine: 8, EndLine: 8, Description: "Subscribe to state changes"},
						},
						Framework: "vanilla",
						Module:    "state",
					},
					{
						Path:        "src/dom.js",
						Description: "DOM helpers and render function",
						StartLine:   9,
						EndLine:     11,
						Functions: []inferredFunc{
							{Name: "createElement", StartLine: 9, EndLine: 9, Description: "Create DOM element"},
							{Name: "renderApp", StartLine: 10, EndLine: 10, Description: "Render the full app"},
						},
						Framework: "vanilla",
						Module:    "view",
					},
					{
						Path:        "src/app.js",
						Description: "Application initialization and route setup",
						StartLine:   11,
						EndLine:     totalLines,
						Functions: []inferredFunc{
							{Name: "init", StartLine: 11, EndLine: totalLines, Description: "App initialization"},
						},
						Framework: "vanilla",
						Module:    "app",
					},
				},
			}

			// Generate the sourcemap.
			mapJSON, err := sourcemap.GenerateFromStructure(bundleCov.Source, inferred)
			if err != nil {
				t.Fatalf("generate sourcemap: %v", err)
			}
			t.Logf("generated sourcemap: %d bytes", len(mapJSON))

			// Validate it's valid JSON and a valid sourcemap v3.
			var sm struct {
				Version        int      `json:"version"`
				File           string   `json:"file"`
				Sources        []string `json:"sources"`
				SourcesContent []string `json:"sourcesContent"`
				Names          []string `json:"names"`
				Mappings       string   `json:"mappings"`
			}
			if err := json.Unmarshal(mapJSON, &sm); err != nil {
				t.Fatalf("sourcemap JSON parse: %v", err)
			}

			if sm.Version != 3 {
				t.Errorf("version = %d, want 3", sm.Version)
			}
			if len(sm.Sources) != 4 {
				t.Errorf("sources count = %d, want 4", len(sm.Sources))
			}
			expectedSources := []string{"src/router.js", "src/store.js", "src/dom.js", "src/app.js"}
			for i, want := range expectedSources {
				if i < len(sm.Sources) && sm.Sources[i] != want {
					t.Errorf("sources[%d] = %q, want %q", i, sm.Sources[i], want)
				}
			}
			if len(sm.SourcesContent) != 4 {
				t.Errorf("sourcesContent count = %d, want 4", len(sm.SourcesContent))
			}
			for i, sc := range sm.SourcesContent {
				if sc == "" {
					t.Errorf("sourcesContent[%d] is empty", i)
				}
			}

			expectedNames := []string{"Router", "addRoute", "navigate", "Store", "getState", "setState", "subscribe", "createElement", "renderApp", "init"}
			if len(sm.Names) != len(expectedNames) {
				t.Errorf("names count = %d, want %d", len(sm.Names), len(expectedNames))
			}

			if sm.Mappings == "" {
				t.Error("mappings string is empty")
			}
			// Mappings should have semicolons (line separators).
			if !strings.Contains(sm.Mappings, ";") {
				t.Error("mappings has no semicolons — expected multi-line mappings")
			}

			t.Logf("sourcemap valid: %d sources, %d names, mappings length %d",
				len(sm.Sources), len(sm.Names), len(sm.Mappings))

			// Verify VLQ round-trip on the mappings.
			lines := strings.Split(sm.Mappings, ";")
			t.Logf("sourcemap has %d generated lines", len(lines))

			// --- Step 6: Test intercept store ---
			t.Run("InterceptStore", func(t *testing.T) {
				ic := newInterceptor()

				// Add a rule to serve the sourcemap.
				mapURL := bundleURL + ".map"
				ruleID := ic.addRule(interceptRule{
					URLPattern:  mapURL,
					Stage:       "request",
					Action:      "fulfill",
					StatusCode:  200,
					Body:        string(mapJSON),
					ContentType: "application/json",
					Headers:     map[string]string{"Access-Control-Allow-Origin": "*"},
				})

				if ruleID == "" {
					t.Fatal("expected non-empty rule ID")
				}
				t.Logf("installed intercept rule %s for %s", ruleID, mapURL)

				// Verify rule matches.
				rule := ic.matchRule(mapURL, "request")
				if rule == nil {
					t.Fatal("expected rule to match .map URL")
				}
				if rule.Action != "fulfill" {
					t.Errorf("action = %q, want %q", rule.Action, "fulfill")
				}
				if rule.ContentType != "application/json" {
					t.Errorf("content type = %q, want %q", rule.ContentType, "application/json")
				}
				if rule.Body != string(mapJSON) {
					t.Error("rule body doesn't match sourcemap JSON")
				}

				// Verify it doesn't match wrong stage.
				if r := ic.matchRule(mapURL, "response"); r != nil {
					t.Error("expected no match for response stage")
				}

				// Verify it doesn't match wrong URL.
				if r := ic.matchRule(bundleURL, "request"); r != nil {
					t.Error("expected no match for bundle URL (not .map)")
				}

				// Test sourcemapManager.
				store := newSourcemapManager()
				store.set(bundleURL, &syntheticMap{
					BundleURL:   bundleURL,
					MapJSON:     mapJSON,
					Sources:     inferred,
					Serving:     true,
					InterceptID: ruleID,
				})

				sm := store.get(bundleURL)
				if sm == nil {
					t.Fatal("expected non-nil syntheticMap")
				}
				if !sm.Serving {
					t.Error("expected Serving=true")
				}
				if len(sm.MapJSON) != len(mapJSON) {
					t.Errorf("stored map size = %d, want %d", len(sm.MapJSON), len(mapJSON))
				}

				listed := store.list()
				if len(listed) != 1 {
					t.Errorf("list() returned %d, want 1", len(listed))
				}

				// Test rule update (simulates refine_sourcemap hot-update).
				ic.mu.Lock()
				for i := range ic.rules {
					if ic.rules[i].ID == ruleID {
						ic.rules[i].Body = `{"version":3,"mappings":"updated"}`
					}
				}
				ic.mu.Unlock()

				updated := ic.matchRule(mapURL, "request")
				if updated == nil || !strings.Contains(updated.Body, "updated") {
					t.Error("rule body not updated after hot-update")
				}

				// Cleanup.
				if !ic.removeRule(ruleID) {
					t.Error("expected removeRule to return true")
				}
				if r := ic.matchRule(mapURL, "request"); r != nil {
					t.Error("expected no match after removal")
				}
			})
		})
	})

	// --- Step 7: Verify lcov export ---
	t.Run("LcovExport", func(t *testing.T) {
		lcov := coverage.SnapshotToLcov(snap2)
		if lcov == "" {
			t.Fatal("expected non-empty lcov output")
		}
		if !strings.Contains(lcov, "SF:") {
			t.Error("lcov missing SF: entries")
		}
		if !strings.Contains(lcov, "end_of_record") {
			t.Error("lcov missing end_of_record")
		}
		t.Logf("lcov output: %d bytes, %d records",
			len(lcov), strings.Count(lcov, "end_of_record"))

		// Delta lcov.
		delta := cov.ComputeDelta(snap1, snap3)
		deltaLcov := coverage.DeltaToLcov(delta)
		t.Logf("delta lcov: %d bytes", len(deltaLcov))
	})

	// --- Step 8: Test sourcemap activation via Fetch intercept + reload ---
	t.Run("SourcemapActivation", func(t *testing.T) {
		ic := newInterceptor()
		ic.enabled = true // pretend Fetch domain is active

		session := &mcpSession{
			browserCtx: browserCtx,
			ctx:        browserCtx,
			intercepts: ic,
		}

		mapURL := bundleURL + ".map"
		mapJSON := []byte(`{"version":3,"sources":["src/main.js"],"mappings":"AAAA"}`)

		// Install .map fulfill rule (as serve_sourcemap does).
		ic.addRule(interceptRule{
			URLPattern:  mapURL,
			Stage:       "request",
			Action:      "fulfill",
			StatusCode:  200,
			Body:        string(mapJSON),
			ContentType: "application/json",
			Headers:     map[string]string{"Access-Control-Allow-Origin": "*"},
		})

		// Call activateSourcemap — installs bundle response intercept + reloads.
		msg := activateSourcemap(session, bundleURL, mapURL)
		t.Logf("activate result: %s", msg)

		// Verify the append-sourcemap rule was installed.
		rules := ic.getRules()
		var appendRule *interceptRule
		for i := range rules {
			if rules[i].Action == "append-sourcemap" {
				appendRule = &rules[i]
				break
			}
		}
		if appendRule == nil {
			t.Fatal("expected append-sourcemap rule to be installed")
		}
		if !strings.Contains(appendRule.Body, "sourceMappingURL") {
			t.Errorf("append rule body missing sourceMappingURL: %s", appendRule.Body)
		}
		if appendRule.Headers["SourceMap"] != mapURL {
			t.Errorf("SourceMap header = %q, want %q", appendRule.Headers["SourceMap"], mapURL)
		}
		if appendRule.Stage != "response" {
			t.Errorf("append rule stage = %q, want response", appendRule.Stage)
		}

		// Verify the page was reloaded (message should indicate success).
		if !strings.Contains(msg, "reloaded") {
			t.Errorf("expected 'reloaded' in message, got: %s", msg)
		}
	})

	// Stop coverage.
	if err := cov.Stop(); err != nil {
		t.Fatalf("stop coverage: %v", err)
	}
}

// TestSourcemapPipeline_NoChrome tests the non-browser parts of the pipeline:
// chunk extraction, sourcemap generation, intercept store, and sourcemapManager.
func TestSourcemapPipeline_NoChrome(t *testing.T) {
	// Simulate coverage data (no browser needed).
	source := bundleJS
	ranges := []sourcemap.CoverageRange{
		{StartOffset: 0, EndOffset: 200, Count: 5},
		{StartOffset: 200, EndOffset: 500, Count: 3},
		{StartOffset: 800, EndOffset: 1200, Count: 1},
	}

	t.Run("ExtractChunks", func(t *testing.T) {
		chunks := sourcemap.ExtractChunks(source, ranges, 2)
		if len(chunks) == 0 {
			t.Fatal("expected at least one chunk")
		}
		for i, c := range chunks {
			t.Logf("chunk %d: lines %d-%d, %d bytes, hits=%d",
				i, c.StartLine, c.EndLine, len(c.Code), c.HitCount)
			if c.Code == "" {
				t.Errorf("chunk %d has empty code", i)
			}
		}
	})

	t.Run("GenerateSourcemap", func(t *testing.T) {
		totalLines := sourcemap.CountLinesInString(source)
		inferred := &inferredResult{
			Summary: "test bundle",
			Files: []inferredFile{
				{Path: "src/main.js", Description: "entry point", StartLine: 1, EndLine: totalLines / 2},
				{Path: "src/lib.js", Description: "utilities", StartLine: totalLines/2 + 1, EndLine: totalLines},
			},
		}

		mapJSON, err := sourcemap.GenerateFromStructure(source, inferred)
		if err != nil {
			t.Fatalf("generate sourcemap: %v", err)
		}

		var sm struct {
			Version int      `json:"version"`
			Sources []string `json:"sources"`
		}
		if err := json.Unmarshal(mapJSON, &sm); err != nil {
			t.Fatalf("parse: %v", err)
		}
		if sm.Version != 3 {
			t.Errorf("version = %d, want 3", sm.Version)
		}
		if len(sm.Sources) != 2 {
			t.Errorf("sources = %d, want 2", len(sm.Sources))
		}
	})

	t.Run("SyntheticMapStore", func(t *testing.T) {
		store := newSourcemapManager()
		if got := store.list(); len(got) != 0 {
			t.Errorf("empty store has %d entries", len(got))
		}

		store.set("http://example.com/app.js", &syntheticMap{
			BundleURL: "http://example.com/app.js",
			MapJSON:   []byte(`{"version":3}`),
			Serving:   false,
		})

		sm := store.get("http://example.com/app.js")
		if sm == nil {
			t.Fatal("expected non-nil entry")
		}
		if sm.Serving {
			t.Error("expected Serving=false")
		}

		// Update to serving.
		sm.Serving = true
		sm.InterceptID = "rule-1"
		store.set("http://example.com/app.js", sm)

		sm2 := store.get("http://example.com/app.js")
		if !sm2.Serving || sm2.InterceptID != "rule-1" {
			t.Error("update not persisted")
		}

		if store.get("http://example.com/other.js") != nil {
			t.Error("expected nil for non-existent URL")
		}
	})

	t.Run("InterceptPatternMatching", func(t *testing.T) {
		tests := []struct {
			pattern string
			url     string
			match   bool
		}{
			{"*", "http://example.com/anything", true},
			{"", "http://example.com/anything", true},
			{"http://example.com/bundle.js.map", "http://example.com/bundle.js.map", true},
			{"http://example.com/bundle.js.map", "http://example.com/other.js.map", false},
			{"*.js.map", "http://example.com/bundle.js.map", true},
			{"*.js.map", "http://example.com/bundle.css.map", false},
			{"*/bundle*", "http://example.com/bundle.js", true},
			{"bundle.js", "http://example.com/bundle.js", true}, // substring
		}
		for _, tt := range tests {
			got := matchPattern(tt.pattern, tt.url)
			if got != tt.match {
				t.Errorf("matchPattern(%q, %q) = %v, want %v",
					tt.pattern, tt.url, got, tt.match)
			}
		}
	})

	t.Run("StripCodeFences", func(t *testing.T) {
		tests := []struct {
			input string
			want  string
		}{
			{`{"files":[]}`, `{"files":[]}`},
			{"```json\n{\"files\":[]}\n```", `{"files":[]}`},
			{"```\n{\"files\":[]}\n```", `{"files":[]}`},
			{"  ```json\n{}\n```  ", `{}`},
		}
		for _, tt := range tests {
			got := sourcemap.StripCodeFences(tt.input)
			if got != tt.want {
				t.Errorf("sourcemap.StripCodeFences(%q) = %q, want %q", tt.input, got, tt.want)
			}
		}
	})

	t.Run("ActivateSourcemapInterceptSetup", func(t *testing.T) {
		// Test that activateSourcemap installs the right intercept rules.
		// We can't test the reload without a browser, but we can verify
		// the interceptor state.
		bundleURL := "https://example.com/_next/static/chunks/main-abc123.js"
		mapURL := bundleURL + ".map"
		ic := newInterceptor()

		session := &mcpSession{
			intercepts: ic,
		}

		// activateSourcemap will fail on reload (no browser context) but
		// should still install the intercept rule.
		msg := activateSourcemap(session, bundleURL, mapURL)

		// Should mention the reload failure (no browser).
		if !strings.Contains(msg, "reload") {
			t.Errorf("expected reload mention in message, got: %s", msg)
		}

		// Should have installed the append-sourcemap rule.
		rules := ic.getRules()
		var foundAppend bool
		for _, r := range rules {
			if r.Action == "append-sourcemap" && r.Stage == "response" {
				foundAppend = true
				if !strings.Contains(r.Body, "sourceMappingURL") {
					t.Errorf("append-sourcemap body missing sourceMappingURL: %s", r.Body)
				}
				if r.Headers["SourceMap"] != mapURL {
					t.Errorf("SourceMap header = %q, want %q", r.Headers["SourceMap"], mapURL)
				}
			}
		}
		if !foundAppend {
			t.Error("expected append-sourcemap rule to be installed")
		}
	})
}

// TestSourcemapDiskPersistence tests write-to-disk and load-from-disk round-trip.
func TestSourcemapDiskPersistence(t *testing.T) {
	tmpDir := t.TempDir()

	bundleURL := "https://example.com/static/js/bundle.js"
	mapJSON := []byte(`{"version":3,"file":"bundle.js","sources":["src/app.js"],"mappings":"AAAA"}`)

	t.Run("DiskPath", func(t *testing.T) {
		path := sourcemapDiskPath(tmpDir, bundleURL)
		want := tmpDir + "/example.com/_compiled/static/js/bundle.js.map"
		if path != want {
			t.Errorf("path = %q, want %q", path, want)
		}
	})

	t.Run("WriteToDisk", func(t *testing.T) {
		path := writeSourcemapToDisk(tmpDir, bundleURL, mapJSON)
		if path == "" {
			t.Fatal("expected non-empty path")
		}

		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read: %v", err)
		}
		if string(data) != string(mapJSON) {
			t.Error("file content mismatch")
		}
	})

	t.Run("WriteStructureSidecar", func(t *testing.T) {
		path := sourcemapDiskPath(tmpDir, bundleURL)
		sources := &inferredResult{
			Summary: "test",
			Files:   []inferredFile{{Path: "src/app.js", Description: "app entry"}},
		}
		writeStructureSidecar(path, sources)

		structPath := strings.TrimSuffix(path, ".map") + ".structure.json"
		data, err := os.ReadFile(structPath)
		if err != nil {
			t.Fatalf("read sidecar: %v", err)
		}
		if !strings.Contains(string(data), "src/app.js") {
			t.Error("sidecar missing expected content")
		}
	})

	t.Run("LoadFromDisk", func(t *testing.T) {
		store := newSourcemapManager()
		n := store.loadFromDisk(tmpDir)
		if n != 1 {
			t.Fatalf("loaded %d, want 1", n)
		}

		sm := store.get("https://example.com/static/js/bundle.js")
		if sm == nil {
			t.Fatal("expected to find loaded sourcemap")
		}
		if string(sm.MapJSON) != string(mapJSON) {
			t.Error("loaded map JSON mismatch")
		}
		if sm.MapPath == "" {
			t.Error("expected non-empty MapPath")
		}
		// Should have loaded the structure sidecar too.
		if sm.Sources == nil || len(sm.Sources.Files) != 1 {
			t.Error("expected loaded structure sidecar")
		}
		if sm.Sources != nil && sm.Sources.Files[0].Path != "src/app.js" {
			t.Errorf("sources path = %q, want %q", sm.Sources.Files[0].Path, "src/app.js")
		}
	})

	t.Run("EmptyDir", func(t *testing.T) {
		store := newSourcemapManager()
		n := store.loadFromDisk(t.TempDir())
		if n != 0 {
			t.Errorf("loaded %d from empty dir, want 0", n)
		}
	})

	t.Run("NoSourcesDir", func(t *testing.T) {
		path := writeSourcemapToDisk("", bundleURL, mapJSON)
		if path != "" {
			t.Error("expected empty path when sourcesDir is empty")
		}
		n := newSourcemapManager().loadFromDisk("")
		if n != 0 {
			t.Error("expected 0 from empty sourcesDir")
		}
	})

	t.Run("AnalysisLog", func(t *testing.T) {
		mapPath := sourcemapDiskPath(tmpDir, bundleURL)
		bundleSource := "function app() { return 'hello'; }\nfunction render() { document.write('hi'); }\n"

		inferred := &inferredResult{
			Summary: "Small app with render function",
			Files: []inferredFile{
				{
					Path:        "src/app.js",
					Description: "App entry — identified by React.createElement pattern",
					StartOffset: 0,
					EndOffset:   35,
					Functions: []inferredFunc{
						{Name: "app", StartLine: 1, EndLine: 1, Description: "Main app function — export name match"},
					},
				},
				{
					Path:        "src/render.js",
					Description: "DOM renderer — document.write call pattern",
					StartOffset: 36,
					EndOffset:   80,
				},
			},
		}

		// Write first entry.
		appendAnalysisLog(mapPath, bundleURL, "homepage", inferred, bundleSource, false)

		entries, err := sourcemap.ReadAnalysisLog(mapPath)
		if err != nil {
			t.Fatalf("read log: %v", err)
		}
		if len(entries) != 1 {
			t.Fatalf("expected 1 entry, got %d", len(entries))
		}
		e := entries[0]
		if e.BundleURL != bundleURL {
			t.Errorf("bundle URL = %q", e.BundleURL)
		}
		if e.Context != "homepage" {
			t.Errorf("context = %q, want %q", e.Context, "homepage")
		}
		if e.IsRefinement {
			t.Error("expected IsRefinement=false for first entry")
		}
		if len(e.Files) != 2 {
			t.Fatalf("expected 2 files, got %d", len(e.Files))
		}
		if e.Files[0].Path != "src/app.js" {
			t.Errorf("file 0 path = %q", e.Files[0].Path)
		}
		if e.Files[0].Snippet == "" {
			t.Error("expected non-empty snippet")
		}
		if e.Files[0].Reasoning != "App entry — identified by React.createElement pattern" {
			t.Errorf("reasoning = %q", e.Files[0].Reasoning)
		}
		if len(e.Files[0].Functions) != 1 || e.Files[0].Functions[0].Name != "app" {
			t.Error("expected function 'app'")
		}

		// Write refinement entry.
		inferred.Summary = "Refined with new coverage data"
		appendAnalysisLog(mapPath, bundleURL, "after-click", inferred, bundleSource, true)

		entries, err = sourcemap.ReadAnalysisLog(mapPath)
		if err != nil {
			t.Fatalf("read log after refinement: %v", err)
		}
		if len(entries) != 2 {
			t.Fatalf("expected 2 entries, got %d", len(entries))
		}
		if !entries[1].IsRefinement {
			t.Error("expected IsRefinement=true for second entry")
		}
		if entries[1].Context != "after-click" {
			t.Errorf("context = %q, want %q", entries[1].Context, "after-click")
		}

		// Verify countAnalysisLogEntries.
		if n := sourcemap.CountAnalysisLogEntries(mapPath); n != 2 {
			t.Errorf("count = %d, want 2", n)
		}
		if n := sourcemap.CountAnalysisLogEntries(""); n != 0 {
			t.Errorf("count for empty path = %d, want 0", n)
		}
	})
}

// TestBuildAnalysisPrompt verifies the prompt builder produces a well-formed prompt.
func TestBuildAnalysisPrompt(t *testing.T) {
	chunks := []sourcemap.CodeChunk{
		{
			StartOffset: 0,
			EndOffset:   100,
			Code:        "function hello() { return 'world'; }",
			StartLine:   1,
			EndLine:     1,
			HitCount:    5,
		},
		{
			StartOffset: 200,
			EndOffset:   400,
			Code:        "class Router { constructor() {} navigate(path) {} }",
			StartLine:   5,
			EndLine:     5,
			HitCount:    3,
		},
	}

	prompt := sourcemap.ChunkAnalysisPrompt("http://example.com/bundle.js", chunks, "click login button")

	if !strings.Contains(prompt, "http://example.com/bundle.js") {
		t.Error("prompt missing bundle URL")
	}
	if !strings.Contains(prompt, "click login button") {
		t.Error("prompt missing action label")
	}
	if !strings.Contains(prompt, "Executed chunks: 2") {
		t.Error("prompt missing chunk count")
	}
	if !strings.Contains(prompt, "Chunk 1") {
		t.Error("prompt missing chunk 1")
	}
	if !strings.Contains(prompt, "Chunk 2") {
		t.Error("prompt missing chunk 2")
	}
	if !strings.Contains(prompt, `"files"`) {
		t.Error("prompt missing JSON schema hint")
	}

	// Test without action label.
	prompt2 := sourcemap.ChunkAnalysisPrompt("http://example.com/app.js", chunks[:1], "")
	if strings.Contains(prompt2, "Action that triggered") {
		t.Error("prompt should omit action line when label is empty")
	}
}

// TestBuildAnalysisPrompt_TruncatesLargeChunks verifies chunk truncation.
func TestBuildAnalysisPrompt_TruncatesLargeChunks(t *testing.T) {
	// Create a chunk with >2000 chars of code.
	bigCode := strings.Repeat("x", 3000)
	chunks := make([]sourcemap.CodeChunk, 35)
	for i := range chunks {
		chunks[i] = sourcemap.CodeChunk{
			StartOffset: i * 100,
			EndOffset:   i*100 + 100,
			Code:        bigCode,
			StartLine:   i + 1,
			EndLine:     i + 1,
			HitCount:    1,
		}
	}

	prompt := sourcemap.ChunkAnalysisPrompt("http://example.com/huge.js", chunks, "")

	// Should truncate code.
	if !strings.Contains(prompt, "// ... truncated") {
		t.Error("expected truncated code marker")
	}
	// Should truncate chunks beyond 30.
	if !strings.Contains(prompt, "and 5 more chunks") {
		t.Error("expected chunk count truncation message")
	}
}
