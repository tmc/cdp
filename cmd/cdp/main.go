package main

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	_ "net/http/pprof" // registers /debug/pprof handlers on http.DefaultServeMux
	neturl "net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	goruntime "runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"errors"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/fetch"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/cdproto/target"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/remote"
	"github.com/tmc/cdp/internal/browser"
	"github.com/tmc/cdp/internal/browserprofile"
	"github.com/tmc/cdp/internal/cdpproxy"
	"github.com/tmc/cdp/internal/discovery"
	"github.com/tmc/cdp/internal/htmltomd"
	harrecorder "github.com/tmc/cdp/internal/recorder"
	"github.com/tmc/cdp/internal/scrub"
	"github.com/tmc/cdp/internal/sources"
	"github.com/tmc/macgo"
)

// stringSlice implements flag.Value for multiple string values.
type stringSlice []string

func (s *stringSlice) String() string {
	return strings.Join(*s, ",")
}

func (s *stringSlice) Set(value string) error {
	*s = append(*s, value)
	return nil
}

type cliRunMode struct {
	jsCount             int
	command             string
	urlExplicit         bool
	tabID               string
	remoteTab           string
	remoteHost          string
	connectExisting     bool
	listTabs            bool
	listBrowsers        bool
	listProfiles        bool
	shell               bool
	interactive         bool
	harFile             string
	harlStream          bool
	monitorAllTabs      bool
	extractSelector     string
	screenshotRequested bool
	renderRequested     bool
	waitForURLChange    bool
	monitorURLPattern   string
}

func (m cliRunMode) implicitShell() bool {
	if m.harlStream && m.jsCount == 0 && m.command == "" {
		return true
	}
	return m.jsCount == 0 &&
		m.command == "" &&
		!m.listTabs &&
		!m.listBrowsers &&
		!m.listProfiles &&
		m.harFile == "" &&
		m.extractSelector == "" &&
		!m.screenshotRequested &&
		!m.renderRequested &&
		!m.waitForURLChange &&
		m.monitorURLPattern == ""
}

func (m cliRunMode) harCaptureNeedsTarget() bool {
	return m.harFile != "" &&
		!m.urlExplicit &&
		m.tabID == "" &&
		m.remoteTab == "" &&
		m.remoteHost == "" &&
		!m.connectExisting &&
		!m.shell &&
		!m.interactive &&
		!m.harlStream &&
		!m.monitorAllTabs &&
		m.jsCount == 0 &&
		m.command == "" &&
		m.extractSelector == "" &&
		!m.screenshotRequested &&
		!m.renderRequested &&
		!m.waitForURLChange &&
		m.monitorURLPattern == ""
}

func appendHARLOutputOptions(opts []harrecorder.Option, outputDir, harlFile string) []harrecorder.Option {
	if outputDir == "" && harlFile != "-" {
		opts = append(opts, harrecorder.WithOutputFile(harlFile))
	}
	return opts
}

func shouldUseDefaultCaptureDir(outputDir string, saveSources, harlStream, harlFileExplicit bool) bool {
	return outputDir == "" && (saveSources || (harlStream && !harlFileExplicit))
}

func warnHARLStdout(outputDir, harlFile string) {
	if outputDir == "" && harlFile == "-" {
		fmt.Fprintln(os.Stderr, "cdp: warning: --harl-file - streams HARL NDJSON to stdout; use --harl-file output.har.jsonl to write a file")
	}
}

func printTextJSResults(results []interface{}) {
	for _, result := range results {
		switch v := result.(type) {
		case nil:
			fmt.Fprintln(os.Stdout, "null")
		case string:
			fmt.Fprintln(os.Stdout, v)
		case map[string]interface{}, []interface{}:
			data, err := json.Marshal(v)
			if err != nil {
				fmt.Fprintln(os.Stdout, v)
				continue
			}
			fmt.Fprintln(os.Stdout, string(data))
		default:
			fmt.Fprintln(os.Stdout, v)
		}
	}
}

func appendChromeWrapperEnv(opts []chromedp.ExecAllocatorOption, chromePath, userDataDir string) []chromedp.ExecAllocatorOption {
	if chromePath == "" || userDataDir == "" {
		return opts
	}
	if !usesChromeCanaryNoUpdateWrapper(chromePath) {
		return opts
	}
	if os.Getenv("CHROME_CANARY_NO_UPDATE_PROFILE") != "" {
		return opts
	}
	return append(opts, chromedp.Env("CHROME_CANARY_NO_UPDATE_PROFILE="+userDataDir))
}

func usesChromeCanaryNoUpdateWrapper(chromePath string) bool {
	return filepath.Base(chromePath) == "chrome-canary-no-update"
}

// Exit codes following Unix conventions
const (
	ExitSuccess         = 0 // Success
	ExitGeneralError    = 1 // General error
	ExitUsageError      = 2 // Command line usage error
	ExitBrowserError    = 3 // Browser launch/connection failed
	ExitNavigationError = 4 // Page navigation failed
	ExitTimeout         = 5 // Operation timed out
)

// Error types for machine-parseable error messages
const (
	ErrorTypeGeneral    = "general_error"
	ErrorTypeUsage      = "usage_error"
	ErrorTypeBrowser    = "browser_error"
	ErrorTypeNavigation = "navigation_error"
	ErrorTypeTimeout    = "timeout_error"
	ErrorTypeJavaScript = "javascript_error"
	ErrorTypeProfile    = "profile_error"
	ErrorTypeNetwork    = "network_error"
)

// CDPError represents a machine-parseable error with type and message.
type CDPError struct {
	Type    string `json:"type"`
	Message string `json:"message"`
	Code    int    `json:"code"`
}

// errorFormat is the -format value exitWithError uses; main sets it after flag parsing.
var errorFormat = "text"

// exitWithError prints an error message and exits with the specified code
// Uses consistent format: machine-parseable with type information.
func exitWithError(code int, errorType string, format string, args ...interface{}) {
	message := fmt.Sprintf(format, args...)

	if errorFormat == "json" {
		// Output structured JSON error
		err := CDPError{
			Type:    errorType,
			Message: message,
			Code:    code,
		}
		data, _ := json.MarshalIndent(err, "", "  ")
		fmt.Fprintf(os.Stderr, "%s\n", string(data))
	} else {
		// Output human-readable error to stderr with type prefix
		fmt.Fprintf(os.Stderr, "Error: [%s] %s\n", errorType, message)
	}
	os.Exit(code)
}

// filteredLogf filters out known unhandled chromedp events that are noisy but harmless.
func filteredLogf(format string, args ...interface{}) {
	msg := fmt.Sprintf(format, args...)
	// Filter out known unhandled events from chromedp that haven't been implemented yet
	if strings.Contains(msg, "TopLayerElementsUpdated") ||
		strings.Contains(msg, "unhandled node event") {
		return
	}
	log.Print(msg)
}

// filteredErrorf filters out noisy chromedp error messages.
func filteredErrorf(format string, args ...interface{}) {
	msg := fmt.Sprintf(format, args...)
	// Filter out noisy DOM event messages
	if strings.Contains(msg, "unhandled node event") ||
		strings.Contains(msg, "TopLayerElementsUpdated") {
		return
	}
	log.Printf(format, args...)
}

var aliases = map[string]string{
	// Shortcuts for common operations
	"goto":       `Page.navigate {"url":"$1"}`,
	"reload":     `Page.reload {}`,
	"title":      `Runtime.evaluate {"expression":"document.title"}`,
	"url":        `Runtime.evaluate {"expression":"window.location.href"}`,
	"html":       `Runtime.evaluate {"expression":"document.documentElement.outerHTML"}`,
	"cookies":    `Network.getAllCookies {}`,
	"screenshot": `Page.captureScreenshot {}`,
	"pdf":        `Page.printToPDF {}`,

	// Debugging
	"pause":  `Debugger.pause {}`,
	"resume": `Debugger.resume {}`,
	"step":   `Debugger.stepInto {}`,
	"next":   `Debugger.stepOver {}`,
	"out":    `Debugger.stepOut {}`,

	// DOM interaction
	"click": `Runtime.evaluate {"expression":"document.querySelector('$1').click()"}`,
	"focus": `Runtime.evaluate {"expression":"document.querySelector('$1').focus()"}`,
	"type":  `Input.insertText {"text":"$1"}`,

	// Device emulation
	"mobile":  `Emulation.setDeviceMetricsOverride {"width":375,"height":812,"deviceScaleFactor":3,"mobile":true}`,
	"desktop": `Emulation.clearDeviceMetricsOverride {}`,

	// Performance & coverage
	"metrics":        `Performance.getMetrics {}`,
	"coverage_start": `Profiler.startPreciseCoverage {"callCount":true,"detailed":true}`,
	"coverage_take":  `Profiler.takePreciseCoverage {}`,
	"coverage_stop":  `Profiler.stopPreciseCoverage {}`,

	// Playwright-style commands, dispatched to enhancedCommands by the @ prefix
	"wait":     `@wait $1`, // Custom command prefix @
	"waitfor":  `@waitfor $1`,
	"text":     `@text $1`,
	"hover":    `@hover $1`,
	"select":   `@select $1 $2`,
	"check":    `@check $1`,
	"uncheck":  `@uncheck $1`,
	"press":    `@press $1`,
	"fill":     `@fill $1 $2`,
	"clear":    `@clear $1`,
	"visible":  `@visible $1`,
	"hidden":   `@hidden $1`,
	"enabled":  `@enabled $1`,
	"disabled": `@disabled $1`,
	"count":    `@count $1`,
	"attr":     `@attr $1 $2`,
	"css":      `@css $1 $2`,

	// Network and security
	"headers":      `Network.getResponseHeaders {"requestId":"$1"}`,
	"block":        `Network.setBlockedURLs {"urls":["$1"]}`,
	"throttle":     `Network.emulateNetworkConditions {"offline":false,"downloadThroughput":$1,"uploadThroughput":$2,"latency":$3}`,
	"offline":      `Network.emulateNetworkConditions {"offline":true}`,
	"online":       `Network.emulateNetworkConditions {"offline":false}`,
	"clearcache":   `Network.clearBrowserCache {}`,
	"clearcookies": `Network.clearBrowserCookies {}`,
	"setcookie":    `Network.setCookie {"name":"$1","value":"$2","domain":"$3"}`,
	"deletecookie": `Network.deleteCookies {"name":"$1"}`,

	// Console and logging
	"console":       `Runtime.enable {}`,
	"log":           `Runtime.evaluate {"expression":"console.log('$1')"}`,
	"error":         `Runtime.evaluate {"expression":"console.error('$1')"}`,
	"warn":          `Runtime.evaluate {"expression":"console.warn('$1')"}`,
	"clear_console": `Runtime.evaluate {"expression":"console.clear()"}`,

	// Storage
	"localstorage":   `Runtime.evaluate {"expression":"JSON.stringify(localStorage)"}`,
	"sessionstorage": `Runtime.evaluate {"expression":"JSON.stringify(sessionStorage)"}`,
	"setlocal":       `Runtime.evaluate {"expression":"localStorage.setItem('$1', '$2')"}`,
	"setsession":     `Runtime.evaluate {"expression":"sessionStorage.setItem('$1', '$2')"}`,
	"clearlocal":     `Runtime.evaluate {"expression":"localStorage.clear()"}`,
	"clearsession":   `Runtime.evaluate {"expression":"sessionStorage.clear()"}`,

	// Page manipulation
	"scrollto":     `Runtime.evaluate {"expression":"window.scrollTo($1, $2)"}`,
	"scrollby":     `Runtime.evaluate {"expression":"window.scrollBy($1, $2)"}`,
	"scrolltop":    `Runtime.evaluate {"expression":"window.scrollTo(0, 0)"}`,
	"scrollbottom": `Runtime.evaluate {"expression":"window.scrollTo(0, document.body.scrollHeight)"}`,
	"zoomin":       `Emulation.setPageScaleFactor {"pageScaleFactor":$1}`,
	"zoomreset":    `Emulation.setPageScaleFactor {"pageScaleFactor":1}`,
	"darkmode":     `Emulation.setEmulatedMedia {"features":[{"name":"prefers-color-scheme","value":"dark"}]}`,
	"lightmode":    `Emulation.setEmulatedMedia {"features":[{"name":"prefers-color-scheme","value":"light"}]}`,

	// Viewport and display
	"viewport":   `Emulation.setDeviceMetricsOverride {"width":$1,"height":$2,"deviceScaleFactor":1,"mobile":false}`,
	"fullscreen": `Emulation.setDeviceMetricsOverride {"width":1920,"height":1080,"deviceScaleFactor":1,"mobile":false}`,
	"tablet":     `Emulation.setDeviceMetricsOverride {"width":768,"height":1024,"deviceScaleFactor":2,"mobile":true}`,

	// Profiling and timing
	"heap":         `HeapProfiler.takeHeapSnapshot {}`,
	"startcpu":     `Profiler.start {}`,
	"stopcpu":      `Profiler.stop {}`,
	"memory":       `Runtime.evaluate {"expression":"performance.memory"}`,
	"timing":       `Runtime.evaluate {"expression":"JSON.stringify(performance.timing)"}`,
	"paint":        `Runtime.evaluate {"expression":"JSON.stringify(performance.getEntriesByType('paint'))"}`,
	"route":        `@route $1 $2`,
	"waitrequest":  `@waitrequest $1`,
	"waitresponse": `@waitresponse $1`,
}

// BrowserCandidate represents a potential browser installation.
type BrowserCandidate struct {
	Name      string
	Path      string
	Version   string
	IsRunning bool
	ProcessID int
	DebugPort int
}

// ChromeTab represents a Chrome tab.
type ChromeTab struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	URL   string `json:"url"`
	Type  string `json:"type"`
}

// HAREntry represents a single HAR entry.
type HAREntry struct {
	StartedDateTime string                 `json:"startedDateTime"`
	Request         map[string]interface{} `json:"request"`
	Response        map[string]interface{} `json:"response"`
	Time            float64                `json:"time"`
}

// HARLog represents the HAR log structure.
type HARLog struct {
	Version string        `json:"version"`
	Creator interface{}   `json:"creator"`
	Pages   []interface{} `json:"pages"`
	Entries []HAREntry    `json:"entries"`
}

// HAR represents the top-level HAR structure.
type HAR struct {
	Log HARLog `json:"log"`
}

// NetworkRecorder records network events for HAR generation.
type NetworkRecorder struct {
	entries []HAREntry
	mu      sync.RWMutex
}

// AddEntry adds a new HAR entry to the recorder.
func (nr *NetworkRecorder) AddEntry(entry HAREntry) {
	nr.mu.Lock()
	defer nr.mu.Unlock()
	nr.entries = append(nr.entries, entry)
}

// GetEntries returns all recorded HAR entries.
func (nr *NetworkRecorder) GetEntries() []HAREntry {
	nr.mu.RLock()
	defer nr.mu.RUnlock()
	return append([]HAREntry(nil), nr.entries...)
}

// SaveHAR saves the recorded entries to a HAR file.
func (nr *NetworkRecorder) SaveHAR(filename string) error {
	entries := nr.GetEntries()
	har := HAR{
		Log: HARLog{
			Version: "1.2",
			Creator: map[string]interface{}{
				"name":    "CDP-Enhanced",
				"version": "1.0",
			},
			Pages:   []interface{}{},
			Entries: entries,
		},
	}

	data, err := json.MarshalIndent(har, "", "  ")
	if err != nil {
		return err
	}

	return os.WriteFile(filename, data, 0644)
}

func saveHAR(filename, mode string, enhanced *harrecorder.Recorder, simple *NetworkRecorder) error {
	if mode == "enhanced" && enhanced != nil {
		if err := enhanced.WriteHAR(filename); err != nil {
			return err
		}
		har, err := enhanced.HAR()
		if err != nil {
			return err
		}
		fmt.Printf("HAR file saved to: %s\n", filename)
		fmt.Printf("Recorded %d network requests\n", len(har.Log.Entries))
		return nil
	}
	if simple != nil {
		if err := simple.SaveHAR(filename); err != nil {
			return err
		}
		fmt.Printf("HAR file saved to: %s\n", filename)
		fmt.Printf("Recorded %d network requests\n", len(simple.GetEntries()))
	}
	return nil
}

// checkRunningChrome checks if Chrome is running on a specific port and returns browser info.
func checkRunningChrome(port int) (bool, string) {
	client := &http.Client{Timeout: 2 * time.Second}
	resp, err := client.Get(fmt.Sprintf("http://localhost:%d/json/version", port))
	if err != nil {
		return false, ""
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return false, ""
	}

	var info map[string]string
	if err := json.NewDecoder(resp.Body).Decode(&info); err != nil {
		return true, "Unknown"
	}

	browser := info["Browser"]
	if strings.Contains(browser, "Brave") {
		return true, "Brave"
	}
	if strings.Contains(browser, "Chrome") {
		return true, "Chrome"
	}
	return true, browser
}

// browserDisplayName returns a human-friendly name for the browser at path,
// so progress messages name the browser we actually launch (e.g. Brave)
// rather than always saying "Chrome". It falls back to "Chrome" when the path
// is empty or unrecognized.
func browserDisplayName(path string) string {
	p := strings.ToLower(path)
	switch {
	case p == "":
		return "Chrome"
	case strings.Contains(p, "brave"):
		return "Brave"
	case strings.Contains(p, "chromium"):
		return "Chromium"
	case strings.Contains(p, "edge"):
		return "Edge"
	case strings.Contains(p, "chrome"):
		return "Chrome"
	default:
		return "Chrome"
	}
}

// getChromeTabs gets list of available tabs from Chrome.
func getChromeTabs(port int) ([]ChromeTab, error) {
	return getChromeTabsFrom("localhost", port)
}

func getChromeTabsFrom(host string, port int) ([]ChromeTab, error) {
	if host == "" {
		host = "localhost"
	}
	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Get(fmt.Sprintf("http://%s:%d/json/list", host, port))
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	var tabs []ChromeTab
	if err := json.NewDecoder(resp.Body).Decode(&tabs); err != nil {
		return nil, err
	}

	return tabs, nil
}

// discoverBrowsers finds all available browser installations and running processes.
func discoverBrowsers(verbose bool) ([]BrowserCandidate, error) {
	var candidates []BrowserCandidate

	// Check for running browsers first
	runningBrowsers, err := findRunningBrowsers(verbose)
	if err != nil && verbose {
		log.Printf("Warning: failed to find running browsers: %v", err)
	}
	candidates = append(candidates, runningBrowsers...)

	// Check for installed browsers
	installedBrowsers, err := findInstalledBrowsers(verbose)
	if err != nil && verbose {
		log.Printf("Warning: failed to find installed browsers: %v", err)
	}
	candidates = append(candidates, installedBrowsers...)

	return candidates, nil
}

// isMainBrowserExecutable checks if the path is the main browser executable (not a helper process)
func isMainBrowserExecutable(path string) bool {
	// Skip helper processes - these are support processes, not the main browser
	if strings.Contains(path, "/Helpers/") {
		return false
	}
	if strings.Contains(path, "/Frameworks/") {
		return false
	}
	if strings.Contains(path, " Helper") {
		return false
	}
	// Main browser executables end with the browser name in MacOS
	// e.g., "/Applications/Brave Browser.app/Contents/MacOS/Brave Browser"
	//       "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome"
	return true
}

// findRunningBrowsers detects currently running browser processes.
func findRunningBrowsers(verbose bool) ([]BrowserCandidate, error) {
	var candidates []BrowserCandidate

	// Use ps -eo args= to avoid slow user/TTY/stat lookups from ps aux.
	cmd := exec.Command("ps", "-eo", "args=")
	output, err := cmd.Output()
	if err != nil {
		return candidates, err
	}

	lines := strings.Split(string(output), "\n")
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if strings.Contains(line, "Chrome") || strings.Contains(line, "Chromium") ||
			strings.Contains(line, "Brave") || strings.Contains(line, "Edge") {
			var browserName, browserPath string
			var debugPort int

			// Extract browser info
			if strings.Contains(line, "Google Chrome Canary") {
				browserName = "Chrome Canary"
				browserPath = extractExecutablePath(line, "Google Chrome Canary")
			} else if strings.Contains(line, "Google Chrome") {
				browserName = "Chrome"
				browserPath = extractExecutablePath(line, "Google Chrome")
			} else if strings.Contains(line, "Chromium") {
				browserName = "Chromium"
				browserPath = extractExecutablePath(line, "Chromium")
			} else if strings.Contains(line, "Brave") {
				browserName = "Brave"
				browserPath = extractExecutablePath(line, "Brave")
			}

			// Skip if we couldn't extract a path or if it's a helper process
			if browserPath == "" || !isMainBrowserExecutable(browserPath) {
				continue
			}

			// Extract debug port if present
			if strings.Contains(line, "--remote-debugging-port=") {
				portStr := extractFlag(line, "--remote-debugging-port=")
				if portStr != "" {
					fmt.Sscanf(portStr, "%d", &debugPort)
				}
			}

			if browserName != "" && browserPath != "" {
				candidate := BrowserCandidate{
					Name:      browserName,
					Path:      browserPath,
					IsRunning: true,
					DebugPort: debugPort,
				}

				// Avoid duplicates
				found := false
				for _, existing := range candidates {
					if existing.Path == candidate.Path && existing.DebugPort == candidate.DebugPort {
						found = true
						break
					}
				}

				if !found {
					candidates = append(candidates, candidate)
					if verbose {
						log.Printf("Found running browser: %s at %s (debug port: %d)",
							browserName, browserPath, debugPort)
					}
				}
			}
		}
	}

	return candidates, nil
}

// findInstalledBrowsers looks for browser installations on the system.
func findInstalledBrowsers(verbose bool) ([]BrowserCandidate, error) {
	var candidates []BrowserCandidate

	switch goruntime.GOOS {
	case "darwin":
		return findMacOSBrowsers(verbose)
	case "linux":
		return findLinuxBrowsers(verbose)
	case "windows":
		return findWindowsBrowsers(verbose)
	default:
		return candidates, fmt.Errorf("unsupported operating system: %s", goruntime.GOOS)
	}
}

// findMacOSBrowsers finds browser installations on macOS.
func findMacOSBrowsers(verbose bool) ([]BrowserCandidate, error) {
	var candidates []BrowserCandidate

	// macOS browser paths in order of preference
	browserPaths := []struct {
		name string
		path string
	}{
		{"Brave", "/Applications/Brave Browser.app/Contents/MacOS/Brave Browser"},
		{"Chrome Canary", "/Applications/Google Chrome Canary.app/Contents/MacOS/Google Chrome Canary"},
		{"Chrome", "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome"},
		{"Chrome Beta", "/Applications/Google Chrome Beta.app/Contents/MacOS/Google Chrome Beta"},
		{"Chrome Dev", "/Applications/Google Chrome Dev.app/Contents/MacOS/Google Chrome Dev"},
		{"Chromium", "/Applications/Chromium.app/Contents/MacOS/Chromium"},
		{"Edge", "/Applications/Microsoft Edge.app/Contents/MacOS/Microsoft Edge"},
		{"Edge Beta", "/Applications/Microsoft Edge Beta.app/Contents/MacOS/Microsoft Edge Beta"},
		{"Edge Dev", "/Applications/Microsoft Edge Dev.app/Contents/MacOS/Microsoft Edge Dev"},
		{"Vivaldi", "/Applications/Vivaldi.app/Contents/MacOS/Vivaldi"},
		{"Opera", "/Applications/Opera.app/Contents/MacOS/Opera"},
		{"Chrome for Testing", "/Users/" + os.Getenv("USER") + "/.cache/puppeteer/chrome/*/chrome-mac*/Google Chrome for Testing.app/Contents/MacOS/Google Chrome for Testing"},
	}

	for _, browser := range browserPaths {
		// Handle glob patterns for Chrome for Testing
		if strings.Contains(browser.path, "*") {
			matches, err := filepath.Glob(browser.path)
			if err == nil {
				for _, match := range matches {
					if _, err := os.Stat(match); err == nil {
						version := extractVersionFromPath(match)
						candidates = append(candidates, BrowserCandidate{
							Name:    browser.name,
							Path:    match,
							Version: version,
						})
						if verbose {
							log.Printf("Found browser: %s at %s (version: %s)", browser.name, match, version)
						}
					}
				}
			}
		} else {
			if _, err := os.Stat(browser.path); err == nil {
				version := getBrowserVersion(browser.path)
				candidates = append(candidates, BrowserCandidate{
					Name:    browser.name,
					Path:    browser.path,
					Version: version,
				})
				if verbose {
					log.Printf("Found browser: %s at %s (version: %s)", browser.name, browser.path, version)
				}
			}
		}
	}

	return candidates, nil
}

// findLinuxBrowsers finds browser installations on Linux.
func findLinuxBrowsers(verbose bool) ([]BrowserCandidate, error) {
	var candidates []BrowserCandidate

	// Common Linux browser commands
	browserCommands := []struct {
		name    string
		command string
	}{
		{"Brave", "brave-browser"},
		{"Chrome", "google-chrome"},
		{"Chrome Beta", "google-chrome-beta"},
		{"Chrome Dev", "google-chrome-unstable"},
		{"Chromium", "chromium"},
		{"Chromium Browser", "chromium-browser"},
		{"Edge", "microsoft-edge"},
		{"Edge Beta", "microsoft-edge-beta"},
		{"Edge Dev", "microsoft-edge-dev"},
		{"Vivaldi", "vivaldi"},
		{"Opera", "opera"},
	}

	for _, browser := range browserCommands {
		if path, err := exec.LookPath(browser.command); err == nil {
			version := getBrowserVersion(path)
			candidates = append(candidates, BrowserCandidate{
				Name:    browser.name,
				Path:    path,
				Version: version,
			})
			if verbose {
				log.Printf("Found browser: %s at %s (version: %s)", browser.name, path, version)
			}
		}
	}

	return candidates, nil
}

// findWindowsBrowsers finds browser installations on Windows.
func findWindowsBrowsers(verbose bool) ([]BrowserCandidate, error) {
	var candidates []BrowserCandidate

	// Common Windows browser paths
	programFiles := os.Getenv("PROGRAMFILES")
	programFilesX86 := os.Getenv("PROGRAMFILES(X86)")
	localAppData := os.Getenv("LOCALAPPDATA")

	browserPaths := []struct {
		name string
		path string
	}{
		{"Chrome", filepath.Join(programFiles, "Google", "Chrome", "Application", "chrome.exe")},
		{"Chrome", filepath.Join(programFilesX86, "Google", "Chrome", "Application", "chrome.exe")},
		{"Chrome", filepath.Join(localAppData, "Google", "Chrome", "Application", "chrome.exe")},
		{"Edge", filepath.Join(programFiles, "Microsoft", "Edge", "Application", "msedge.exe")},
		{"Edge", filepath.Join(programFilesX86, "Microsoft", "Edge", "Application", "msedge.exe")},
		{"Brave", filepath.Join(localAppData, "BraveSoftware", "Brave-Browser", "Application", "brave.exe")},
		{"Vivaldi", filepath.Join(localAppData, "Vivaldi", "Application", "vivaldi.exe")},
		{"Opera", filepath.Join(localAppData, "Programs", "Opera", "opera.exe")},
	}

	for _, browser := range browserPaths {
		if _, err := os.Stat(browser.path); err == nil {
			version := getBrowserVersion(browser.path)
			candidates = append(candidates, BrowserCandidate{
				Name:    browser.name,
				Path:    browser.path,
				Version: version,
			})
			if verbose {
				log.Printf("Found browser: %s at %s (version: %s)", browser.name, browser.path, version)
			}
		}
	}

	return candidates, nil
}

// extractExecutablePath extracts the full executable path from a process line.
func extractExecutablePath(processLine, browserName string) string {
	// Look for .app/Contents/MacOS/ pattern which is standard for macOS apps
	if strings.Contains(processLine, ".app/Contents/MacOS/") {
		start := strings.Index(processLine, "/Applications/")
		if start == -1 {
			// Try other common locations
			start = strings.Index(processLine, "/Users/")
		}
		if start != -1 {
			// Find the end of the executable path (before any flags like --)
			remainder := processLine[start:]
			// Look for MacOS/BrowserName pattern and extract until space after browser name
			macosIdx := strings.Index(remainder, "/MacOS/")
			if macosIdx != -1 {
				// Find end of path: look for common flag patterns or end of line
				afterMacOS := remainder[macosIdx+7:] // Skip "/MacOS/"
				// Find first occurrence of " -" (space followed by dash) which indicates a flag
				endIdx := strings.Index(afterMacOS, " -")
				if endIdx == -1 {
					// No flags, take whole remaining string
					return remainder
				}
				// Return path up to but not including the flag
				return remainder[:macosIdx+7+endIdx]
			}
			// Fallback: find first space
			end := strings.Index(remainder, " ")
			if end == -1 {
				return remainder
			}
			return remainder[:end]
		}
	}
	return ""
}

// extractFlag extracts a flag value from a command line.
func extractFlag(commandLine, flag string) string {
	index := strings.Index(commandLine, flag)
	if index == -1 {
		return ""
	}

	start := index + len(flag)
	end := strings.Index(commandLine[start:], " ")
	if end == -1 {
		return commandLine[start:]
	}

	return commandLine[start : start+end]
}

// extractVersionFromPath extracts version information from a path.
func extractVersionFromPath(path string) string {
	// Extract version from paths like "chrome/mac_arm-131.0.6778.204"
	parts := strings.Split(path, "/")
	for _, part := range parts {
		if strings.Contains(part, ".") && len(part) > 5 {
			// Looks like a version number
			return part
		}
	}
	return "unknown"
}

// splitAndTrim splits a string by separator and trims whitespace.
func splitAndTrim(s, sep string) []string {
	if s == "" {
		return nil
	}
	parts := make([]string, 0)
	for _, p := range strings.Split(s, sep) {
		if p = strings.TrimSpace(p); p != "" {
			parts = append(parts, p)
		}
	}
	return parts
}

// getBrowserVersion attempts to get the version of a browser executable.
func getBrowserVersion(browserPath string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, browserPath, "--version")
	output, err := cmd.Output()
	if err != nil {
		return "unknown"
	}

	version := strings.TrimSpace(string(output))
	// Extract just the version number
	parts := strings.Fields(version)
	if len(parts) > 0 {
		return parts[len(parts)-1]
	}

	return "unknown"
}

// selectBestBrowser chooses the best browser from available candidates.
func selectBestBrowser(candidates []BrowserCandidate, verbose bool) *BrowserCandidate {
	if len(candidates) == 0 {
		return nil
	}

	// Preference order
	preferenceOrder := []string{
		"Brave",
		"Chrome Canary",
		"Chrome Beta",
		"Chrome Dev",
		"Chrome",
		"Chromium",
		"Edge",
		"Vivaldi",
		"Opera",
	}

	// First, prefer running browsers with debug ports, following preference order
	for _, preferred := range preferenceOrder {
		for _, candidate := range candidates {
			if candidate.IsRunning && candidate.DebugPort > 0 && candidate.Name == preferred {
				if verbose {
					log.Printf("Selected running browser: %s (debug port: %d)", candidate.Name, candidate.DebugPort)
				}
				return &candidate
			}
		}
	}

	// Then prefer any running browser with debug port
	for _, candidate := range candidates {
		if candidate.IsRunning && candidate.DebugPort > 0 {
			if verbose {
				log.Printf("Selected running browser: %s (debug port: %d)", candidate.Name, candidate.DebugPort)
			}
			return &candidate
		}
	}

	// Then follow preference order for installed (non-running) browsers
	for _, preferred := range preferenceOrder {
		for _, candidate := range candidates {
			if candidate.Name == preferred {
				if verbose {
					log.Printf("Selected browser: %s at %s", candidate.Name, candidate.Path)
				}
				return &candidate
			}
		}
	}

	// Fallback to first available
	if verbose {
		log.Printf("Selected fallback browser: %s at %s", candidates[0].Name, candidates[0].Path)
	}
	return &candidates[0]
}

// setCustomHeaders enables network interception and sets custom HTTP headers
// This must be called before any navigation.
func setCustomHeaders(ctx context.Context, headers map[string]interface{}) error {
	if len(headers) == 0 {
		return nil // No headers to set
	}

	// Enable network events
	if _, err := chromedp.Call(ctx, network.Enable, network.EnableParams{}); err != nil {
		return err
	}

	// Convert interface{} map to network.Headers (which is map[string]string)
	headersMap := make(network.Headers)
	for k, v := range headers {
		headersMap[k] = fmt.Sprintf("%v", v)
	}

	// Set extra HTTP headers
	if _, err := chromedp.Call(ctx, network.SetExtraHTTPHeaders, network.SetExtraHTTPHeadersParams{Headers: headersMap}); err != nil {
		return err
	}

	return nil
}

// parseHeaders converts header strings to a map for network.SetExtraHTTPHeaders
// Each header string should be in format "Name: value".
func parseHeaders(headersList stringSlice) map[string]interface{} {
	headers := make(map[string]interface{})
	for _, headerStr := range headersList {
		parts := strings.SplitN(headerStr, ":", 2)
		if len(parts) == 2 {
			name := strings.TrimSpace(parts[0])
			value := strings.TrimSpace(parts[1])
			if name != "" {
				headers[name] = value
			}
		}
	}
	return headers
}

// enhancedCommands are the @-prefixed shell commands, run through the Page API.
var enhancedCommands = map[string]func(*browser.Page, []string) error{
	"wait": func(p *browser.Page, args []string) error {
		if len(args) < 1 {
			return errors.New("selector required")
		}
		return p.WaitForSelector(args[0])
	},
	"waitfor": func(p *browser.Page, args []string) error {
		if len(args) < 1 {
			return errors.New("milliseconds required")
		}
		var ms int
		fmt.Sscanf(args[0], "%d", &ms)
		time.Sleep(time.Duration(ms) * time.Millisecond)
		return nil
	},
	"text": func(p *browser.Page, args []string) error {
		if len(args) < 1 {
			return errors.New("selector required")
		}
		text, err := p.GetText(args[0])
		if err != nil {
			return err
		}
		fmt.Println("Text:", text)
		return nil
	},
	"hover": func(p *browser.Page, args []string) error {
		if len(args) < 1 {
			return errors.New("selector required")
		}
		return p.Hover(args[0])
	},
	"fill": func(p *browser.Page, args []string) error {
		if len(args) < 2 {
			return errors.New("selector and text required")
		}
		return p.Type(args[0], args[1])
	},
	"clear": func(p *browser.Page, args []string) error {
		if len(args) < 1 {
			return errors.New("selector required")
		}
		el, err := p.QuerySelector(args[0])
		if err != nil {
			return err
		}
		if el == nil {
			return errors.New("element not found")
		}
		return el.Clear()
	},
	"press": func(p *browser.Page, args []string) error {
		if len(args) < 1 {
			return errors.New("key required")
		}
		return p.Press(args[0])
	},
	"select": func(p *browser.Page, args []string) error {
		if len(args) < 2 {
			return errors.New("selector and value required")
		}
		return p.SelectOption(args[0], args[1])
	},
	"visible": func(p *browser.Page, args []string) error {
		if len(args) < 1 {
			return errors.New("selector required")
		}
		visible, err := p.ElementVisible(args[0])
		if err != nil {
			return err
		}
		fmt.Printf("Visible: %v\n", visible)
		return nil
	},
	"count": func(p *browser.Page, args []string) error {
		if len(args) < 1 {
			return errors.New("selector required")
		}
		elements, err := p.QuerySelectorAll(args[0])
		if err != nil {
			return err
		}
		fmt.Printf("Count: %d\n", len(elements))
		return nil
	},
	"attr": func(p *browser.Page, args []string) error {
		if len(args) < 2 {
			return errors.New("selector and attribute name required")
		}
		value, err := p.GetAttribute(args[0], args[1])
		if err != nil {
			return err
		}
		fmt.Printf("Attribute %s: %s\n", args[1], value)
		return nil
	},
}

// AllTabsMonitor handles monitoring network traffic from all browser tabs.
type AllTabsMonitor struct {
	cancel          context.CancelFunc
	pending         sync.WaitGroup
	ctx             context.Context
	attach          func(context.Context) error
	verbose         bool
	attachedTargets map[target.ID]context.CancelFunc
	mu              sync.Mutex
}

// NewAllTabsMonitor creates a new monitor for all tabs.
func NewAllTabsMonitor(ctx context.Context, recorder *harrecorder.Recorder, verbose bool) *AllTabsMonitor {
	return newAllTabsMonitor(ctx, verbose, func(targetCtx context.Context) error {
		if err := chromedp.Listen(targetCtx, recorder.HandleNetworkEvent(targetCtx)); err != nil {
			return err
		}
		_, err := chromedp.Call(targetCtx, network.Enable, network.EnableParams{})
		return err
	})
}

func newAllTabsMonitor(ctx context.Context, verbose bool, attach func(context.Context) error) *AllTabsMonitor {
	ctx, cancel := context.WithCancel(ctx)
	return &AllTabsMonitor{
		cancel:          cancel,
		ctx:             ctx,
		attach:          attach,
		verbose:         verbose,
		attachedTargets: make(map[target.ID]context.CancelFunc),
	}
}

// Start begins monitoring all tabs.
func (m *AllTabsMonitor) Start() error {
	// Enable target discovery to get notified of all targets
	if _, err := chromedp.CallBrowser(m.ctx, target.SetDiscoverTargets, target.SetDiscoverTargetsParams{Discover: true}); err != nil {
		return fmt.Errorf("enable target discovery: %w", err)
	}

	// Listen for new targets
	_ = chromedp.ListenBrowser(m.ctx, func(ev interface{}) {
		switch e := ev.(type) {
		case *target.EventTargetCreated:
			if e.TargetInfo.Type == "page" {
				if m.verbose {
					log.Printf("New tab created: %s - %s", e.TargetInfo.TargetID, e.TargetInfo.URL)
				}
				go m.attachTarget(e.TargetInfo.TargetID)
			}
		case *target.EventTargetDestroyed:
			m.mu.Lock()
			if cancel, ok := m.attachedTargets[e.TargetID]; ok {
				// Listeners run on the browser event loop. Cancellation waits
				// for protocol replies, so it must finish outside that loop.
				go cancel()
				delete(m.attachedTargets, e.TargetID)
				if m.verbose {
					log.Printf("Tab closed: %s", e.TargetID)
				}
			}
			m.mu.Unlock()
		}
	})

	// Get all current targets after installing the listener. A target created
	// during startup is observed by either this snapshot or the listener, and
	// attachToTarget suppresses duplicates.
	targets, err := chromedp.Targets(m.ctx)
	if err != nil {
		return fmt.Errorf("get targets: %w", err)
	}

	if m.verbose {
		log.Printf("All-tabs monitoring: found %d existing targets", len(targets))
	}

	for _, t := range targets {
		if t.Type == "page" {
			m.attachTarget(t.TargetID)
		}
	}

	return nil
}

func (m *AllTabsMonitor) attachTarget(targetID target.ID) {
	if err := m.attachToTarget(targetID); err != nil && m.verbose {
		log.Printf("Warning: failed to attach to target %s: %v", targetID, err)
	}
}

// attachToTarget attaches to a target and enables network monitoring.
func (m *AllTabsMonitor) attachToTarget(targetID target.ID) error {
	m.mu.Lock()
	if err := m.ctx.Err(); err != nil {
		m.mu.Unlock()
		return err
	}
	if _, exists := m.attachedTargets[targetID]; exists {
		m.mu.Unlock()
		return nil // Already attached
	}

	targetCtx, cancel := chromedp.NewContext(m.ctx, chromedp.WithTargetID(targetID), chromedp.WithDetachOnCancel())
	cancel = sync.OnceFunc(cancel)
	m.attachedTargets[targetID] = cancel
	m.pending.Add(1)
	m.mu.Unlock()
	defer m.pending.Done()

	if err := m.attach(targetCtx); err != nil {
		cancel()
		m.mu.Lock()
		delete(m.attachedTargets, targetID)
		m.mu.Unlock()
		return fmt.Errorf("attach to target: %w", err)
	}

	if m.verbose {
		log.Printf("Attached to target: %s", targetID)
	}

	return nil
}

// Stop stops monitoring all tabs.
func (m *AllTabsMonitor) Stop() {
	m.cancel()
	m.mu.Lock()
	targets := m.attachedTargets
	m.attachedTargets = make(map[target.ID]context.CancelFunc)
	m.mu.Unlock()
	for _, cancel := range targets {
		cancel()
	}
	m.pending.Wait()
}

func shouldStartMacgo(args []string) bool {
	if os.Getenv("CDP_MACGO_PERMISSIONS") != "" {
		return true
	}
	start := false
	for _, arg := range args {
		if arg == "--" {
			break
		}
		if arg == "-macos-permissions" || arg == "--macos-permissions" {
			start = true
			continue
		}
		for _, prefix := range []string{"-macos-permissions=", "--macos-permissions="} {
			if value, ok := strings.CutPrefix(arg, prefix); ok {
				enabled, err := strconv.ParseBool(value)
				if err == nil {
					start = enabled
				}
				break
			}
		}
	}
	return start
}

func remoteTargetID(tabID, remoteTab string, tabs []ChromeTab) (string, error) {
	if tabID != "" {
		return tabID, nil
	}
	if remoteTab == "" {
		return "", nil
	}
	for _, tab := range tabs {
		if tab.ID == remoteTab || tab.URL == remoteTab {
			return tab.ID, nil
		}
	}
	return "", fmt.Errorf("no remote tab matches %q", remoteTab)
}

func main() {
	processStart := time.Now()
	if shouldStartMacgo(os.Args[1:]) {
		macgo.Start(&macgo.Config{
			Permissions: []macgo.Permission{macgo.Microphone, macgo.Camera},
		})
	}
	// Handle subcommands before flag parsing
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "attach":
			cmd := newAttachCmd()
			if err := cmd.run(os.Args[2:]); err != nil {
				if errors.Is(err, flag.ErrHelp) {
					return
				}
				exitWithError(ExitUsageError, ErrorTypeUsage, "%v", err)
			}
			return
		case "run":
			cmd := newScriptCmd()
			if err := cmd.run(os.Args[2:]); err != nil {
				if errors.Is(err, flag.ErrHelp) {
					return
				}
				exitWithError(scriptExitCode(err), scriptErrorType(err), "%v", err)
			}
			return
		}
	}

	var (
		url          string
		headless     bool
		debugPort    int
		timeout      int
		verbose      bool
		quiet        bool
		remoteHost   string
		remotePort   int
		remoteTab    string
		listTabs     bool
		listBrowsers bool
		chromePath   string
		autoDiscover bool
		pprofListen  string

		// Capture and execution
		jsScripts         stringSlice // Support multiple --js flags
		tabID             string
		harFile           string
		harMode           string // HAR capture mode: simple, enhanced (default: enhanced)
		harlStream        bool   // Stream HAR entries as NDJSON
		harlFile          string // File to stream NDJSON to
		maxBodyBytes      int64
		interactive       bool
		background        bool
		command           string
		fullCapture       bool
		navigationTimeout int
		groupByPage       bool
		waitMode          string
		webrtcCapture     string
		keepOpen          bool
		showChromeFlags   bool
		outputDir         string // Directory to write domain-organized logs to

		// Profile management
		useProfile      string
		cookieDomains   string
		listProfiles    bool
		connectExisting bool

		// URL monitoring
		waitForURLChange  bool
		monitorURLPattern string

		// CSS selector extraction
		extractSelector string
		extractMode     string

		// Render as markdown
		renderSelector string

		// HTTP headers flag
		headers stringSlice

		// Window control
		shell          bool
		windowPosition string
		windowSize     string
		newWindow      bool
		proxy          string
		chromeFlags    string

		// CDP proxy
		cdpProxyEnabled     bool
		cdpProxyObserveSelf bool

		// All tabs monitoring
		monitorAllTabs bool

		// Console monitoring
		monitorConsole bool
		consoleStacks  bool

		// JS execution options
		waitReady    bool
		awaitPromise bool

		// Screenshot options
		screenshotSelector string

		// MCP server mode
		mcpMode        bool
		enableInspect  bool
		toolsDir       string
		apiPort        int
		loadExtensions string

		// Source capture
		saveSources bool

		// Secret scrubbing
		noScrub          bool
		macosPermissions bool
	)

	flag.StringVar(&url, "url", "about:blank", "URL to navigate to on start")
	flag.BoolVar(&headless, "headless", false, "Run Chrome in headless mode")
	// debugPort controls the Chrome --remote-debugging-port when launching a new browser.
	// It may be overridden to 0 (auto-assign) when using profiles to avoid port conflicts.
	// In CDP proxy mode, it also determines the proxy listen port.
	flag.IntVar(&debugPort, "debug-port", 9222, "Connect to Chrome on specific port (0 for auto)")
	flag.IntVar(&timeout, "timeout", 60, "Timeout in seconds (0 for no timeout)")
	flag.BoolVar(&verbose, "verbose", false, "Enable verbose logging")
	flag.BoolVar(&quiet, "quiet", false, "Suppress interactive startup progress")
	flag.StringVar(&remoteHost, "remote-host", "", "Connect to remote Chrome at this host")
	// remotePort is used when connecting to an already-running Chrome instance (via --remote-host
	// or auto-discovery). It is separate from debugPort, which applies when launching a new browser.
	flag.IntVar(&remotePort, "remote-port", 9222, "Remote Chrome debugging port")
	flag.StringVar(&remoteTab, "remote-tab", "", "Connect to specific tab ID or URL")
	flag.BoolVar(&listTabs, "list-tabs", false, "List available tabs on remote Chrome")
	flag.BoolVar(&listBrowsers, "list-browsers", false, "List all discovered browsers and exit")
	flag.StringVar(&chromePath, "chrome-path", "", "Path to specific Chrome executable")
	flag.BoolVar(&autoDiscover, "auto-discover", true, "Automatically discover and prefer running browsers")
	flag.StringVar(&pprofListen, "pprof-listen", "", "Serve net/http/pprof on this address (e.g. localhost:6060) for live profiling")

	// Capture and execution flags
	flag.Var(&jsScripts, "js", "JavaScript code to execute in console (can be used multiple times)")
	flag.StringVar(&tabID, "tab", "", "Target specific tab ID")
	flag.StringVar(&proxy, "proxy", "", "Proxy server URL")
	flag.StringVar(&chromeFlags, "chrome-flags", "", "Additional Chrome flags (space-separated)")
	flag.StringVar(&harFile, "har", "", "Save HAR file to this path")
	flag.StringVar(&harMode, "har-mode", "enhanced", "HAR capture mode: enhanced (headers, bodies, and POST data) or simple (faster, records less)")
	flag.BoolVar(&harlStream, "harl", false, "Stream HAR entries as NDJSON")
	flag.StringVar(&harlFile, "harl-file", "output.har.jsonl", "File to stream NDJSON to (use '-' for stdout)")
	flag.Int64Var(&maxBodyBytes, "max-body-bytes", 0, "Maximum response body bytes to keep in HAR/HARL (0 keeps full bodies)")
	flag.BoolVar(&interactive, "interactive", false, "Keep browser open for interaction")
	flag.BoolVar(&background, "background", false, "Launch browser in background without focusing window")
	flag.StringVar(&command, "command", "", "Execute a single CDP command")
	flag.BoolVar(&fullCapture, "full-capture", false, "Interactive mode with full request/response body capture")
	flag.IntVar(&navigationTimeout, "navigation-timeout", 30, "Maximum seconds to wait for interactive navigation (0 for no timeout)")
	flag.BoolVar(&groupByPage, "group-by-page", true, "Group capture output by navigated page domain")
	flag.StringVar(&waitMode, "wait", "domcontentloaded", "Interactive navigation wait: domcontentloaded, load, or networkidle")
	flag.StringVar(&webrtcCapture, "webrtc-capture", "sdp,datachannel", "WebRTC streams to capture under --full-capture: comma-separated sdp, datachannel, ice (or all/none)")
	flag.BoolVar(&keepOpen, "keep-open", false, "Leave a launched browser running after cdp exits")
	flag.BoolVar(&keepOpen, "no-quit", false, "Alias for --keep-open")
	flag.BoolVar(&showChromeFlags, "show-chrome-flags", false, "Print the Chrome command-line flags used at launch")
	flag.StringVar(&outputDir, "output-dir", "", "Directory to write domain-organized logs to (overrides --harl-file)")
	flag.BoolVar(&monitorAllTabs, "monitor-all-tabs", false, "Monitor network traffic from all browser tabs")
	flag.BoolVar(&monitorConsole, "console", false, "Monitor and display browser console messages (log, error, warn, exceptions)")
	flag.BoolVar(&consoleStacks, "console-stacks", false, "Show full stack traces for console errors and exceptions (compact single-line by default)")
	flag.BoolVar(&waitReady, "wait-ready", false, "Wait for page load and network idle before executing -js scripts")
	flag.BoolVar(&awaitPromise, "await", false, "Await Promise return values from -js scripts")
	flag.StringVar(&screenshotSelector, "screenshot", "", "Take a screenshot and exit: 'full', '<selector>', or 'full <file>' / '<selector> <file>'")

	// Window control flags
	flag.BoolVar(&shell, "shell", false, "Start in interactive shell mode (auto if no --url or --js)")
	flag.StringVar(&windowPosition, "window-position", "", "Set window position as 'x,y' (e.g., '100,100')")
	flag.StringVar(&windowSize, "window-size", "", "Set window size as 'width,height' (e.g., '1920,1080')")
	flag.BoolVar(&newWindow, "new-window", false, "Force open in new window (vs reusing existing)")

	// Profile management flags
	var profileDir string
	var outputFormat string
	flag.StringVar(&useProfile, "use-profile", "", "Copy the named Chrome profile (cookies, session) into a temp dir and launch against the copy; to attach to a running browser using that profile, use -remote-host")
	flag.StringVar(&profileDir, "profile-dir", "", "Custom profile directory (overrides default locations)")
	flag.StringVar(&cookieDomains, "cookie-domains", "", "Comma-separated list of domains to include cookies from (requires sqlite3 in PATH)")
	flag.BoolVar(&listProfiles, "list-profiles", false, "List available Chrome profiles and exit")
	flag.BoolVar(&connectExisting, "connect-existing", false, "Prefer connecting to existing Chrome sessions")

	// Output formatting flags
	flag.StringVar(&outputFormat, "format", "text", "Output format: text, json, or tsv (also controls error format)")

	// URL monitoring flags
	flag.BoolVar(&waitForURLChange, "wait-for-url-change", false, "Wait for URL to change and output the new URL")
	flag.StringVar(&monitorURLPattern, "monitor-url-pattern", "", "Monitor for URLs matching this pattern (regex)")

	// CSS selector extraction flags
	flag.StringVar(&extractSelector, "extract", "", "Extract content using CSS selector (e.g., 'p', 'h1', '.class', '#id')")
	flag.StringVar(&extractMode, "extract-mode", "text", "Extraction mode: text, html, attr:name, or count")
	flag.StringVar(&renderSelector, "render", "", "Render page as markdown (optional CSS selector, use 'body' for full page)")

	// Custom HTTP headers flags
	flag.Var(&headers, "H", "Custom HTTP header (can be used multiple times, e.g., -H 'Authorization: Bearer token')")
	flag.Var(&headers, "headers", "Custom HTTP header (long form, can be used multiple times)")

	// CDP proxy flags
	flag.BoolVar(&cdpProxyEnabled, "cdp-proxy", false, "Enable CDP proxy with observer UI at http://localhost:<debug-port>/_/")
	flag.BoolVar(&cdpProxyObserveSelf, "cdp-proxy-self", false, "Alias for -cdp-proxy-observe-self")
	flag.BoolVar(&cdpProxyObserveSelf, "cdp-proxy-observe-self", false, "Route cdp's own CDP traffic through the proxy (requires --cdp-proxy)")

	// MCP server mode
	flag.BoolVar(&mcpMode, "mcp", false, "Run as MCP server (stdio transport)")
	flag.BoolVar(&enableInspect, "enable-inspect", false, "Enable inspection/reversing tools in MCP mode (inspect_fingerprint, inspect_walk, inspect_ipc_*)")
	flag.StringVar(&toolsDir, "tools-dir", "", "Directory of .cdp tool definitions for MCP and shell")
	flag.IntVar(&apiPort, "api-port", 0, "Port for coverage API server (DevTools extension); 0 to disable")
	flag.StringVar(&loadExtensions, "load-extension", "", "Comma-separated paths to unpacked extensions to load at browser start")

	// Source capture
	flag.BoolVar(&saveSources, "save-sources", false, "Capture all JS/CSS sources (including sourcemapped originals) and write to disk")
	flag.BoolVar(&noScrub, "no-scrub", false, "Disable secret redaction in HAR and source output")
	flag.BoolVar(&macosPermissions, "macos-permissions", false, "On macOS, relaunch through an app bundle to request camera and microphone permissions")

	flag.Parse()
	if verbose {
		log.Printf("startup: flags parsed in %v", time.Since(processStart))
	}

	// Serve net/http/pprof for live profiling when requested. Runs in the
	// background so it does not block startup; failures are logged, not fatal.
	if pprofListen != "" {
		go func() {
			log.Printf("pprof: serving on http://%s/debug/pprof/", pprofListen)
			if err := http.ListenAndServe(pprofListen, nil); err != nil {
				log.Printf("pprof: listen on %s failed: %v", pprofListen, err)
			}
		}()
	}

	// MCP server mode — run as MCP server and exit
	if mcpMode {
		// Check if --debug-port was explicitly set on the command line.
		debugPortExplicit := false
		flag.Visit(func(f *flag.Flag) {
			if f.Name == "debug-port" {
				debugPortExplicit = true
			}
		})
		mcpCfg := mcpConfig{
			RemoteHost:        remoteHost,
			RemotePort:        remotePort,
			RemoteTab:         remoteTab,
			TabID:             tabID,
			Headless:          headless,
			Verbose:           verbose,
			OutputDir:         outputDir,
			URL:               url,
			DebugPort:         debugPort,
			DebugPortExplicit: debugPortExplicit,
			ConnectExisting:   connectExisting,
			ToolsDir:          toolsDir,
			SaveSources:       saveSources,
			NoScrub:           noScrub,
			APIPort:           apiPort,
			LoadExtensions:    loadExtensions,
			EnableInspect:     enableInspect,
			MaxBodyBytes:      maxBodyBytes,
		}
		if err := runMCP(mcpCfg); err != nil {
			exitWithError(ExitGeneralError, ErrorTypeGeneral, "MCP server: %v", err)
		}
		return
	}

	// Handle positional arguments as a command if -command is not set
	if command == "" && flag.NArg() > 0 {
		command = strings.Join(flag.Args(), " ")
	}

	// Check if certain flags were explicitly set (even with empty value)
	screenshotRequested := false
	renderRequested := false
	waitReadyExplicit := false
	urlExplicit := false
	harlFileExplicit := false
	flag.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "screenshot":
			screenshotRequested = true
		case "render":
			renderRequested = true
		case "wait-ready":
			waitReadyExplicit = true
		case "url":
			urlExplicit = true
		case "harl-file":
			harlFileExplicit = true
		}
	})
	if screenshotRequested && screenshotSelector == "" {
		screenshotSelector = "full"
	}
	if renderRequested && renderSelector == "" {
		renderSelector = "body"
	}
	// Default wait-ready to true when connecting to existing Chrome (SPA use case)
	if connectExisting && !waitReadyExplicit {
		waitReady = true
	}

	// When --connect-existing is used with an explicit --debug-port, connect
	// directly to that port instead of auto-discovering a different browser.
	debugPortExplicit := false
	flag.Visit(func(f *flag.Flag) {
		if f.Name == "debug-port" {
			debugPortExplicit = true
		}
	})
	if connectExisting && debugPortExplicit && remoteHost == "" {
		remoteHost = "localhost"
		remotePort = debugPort
		if verbose {
			log.Printf("--connect-existing with explicit --debug-port %d: connecting directly", debugPort)
		}
	}

	// Validate har-mode flag
	if harMode != "simple" && harMode != "enhanced" {
		exitWithError(ExitUsageError, ErrorTypeUsage, "Invalid --har-mode value: %s (must be 'simple' or 'enhanced')", harMode)
	}
	if waitMode != "domcontentloaded" && waitMode != "load" && waitMode != "networkidle" {
		exitWithError(ExitUsageError, ErrorTypeUsage, "Invalid --wait value: %s (must be domcontentloaded, load, or networkidle)", waitMode)
	}
	webrtcStreams, err := harrecorder.ParseWebRTCStreams(webrtcCapture)
	if err != nil {
		exitWithError(ExitUsageError, ErrorTypeUsage, "Invalid --webrtc-capture value: %v", err)
	}
	runMode := cliRunMode{
		jsCount:             len(jsScripts),
		command:             command,
		urlExplicit:         urlExplicit,
		tabID:               tabID,
		remoteTab:           remoteTab,
		remoteHost:          remoteHost,
		connectExisting:     connectExisting,
		listTabs:            listTabs,
		listBrowsers:        listBrowsers,
		listProfiles:        listProfiles,
		shell:               shell,
		interactive:         interactive,
		harFile:             harFile,
		harlStream:          harlStream,
		monitorAllTabs:      monitorAllTabs,
		extractSelector:     extractSelector,
		screenshotRequested: screenshotRequested,
		renderRequested:     renderRequested,
		waitForURLChange:    waitForURLChange,
		monitorURLPattern:   monitorURLPattern,
	}
	if runMode.harCaptureNeedsTarget() {
		exitWithError(ExitUsageError, ErrorTypeUsage, "--har requires --url for bounded capture; use --shell or --harl for interactive capture")
	}

	// Parse custom headers from flag values
	customHeaders := parseHeaders(headers)

	// Set global error format based on output format
	// Supports: text, json, or tsv (json format is machine-parseable)
	if outputFormat == "json" {
		errorFormat = "json"
	} else {
		errorFormat = "text"
	}

	// Handle stdin for --js flag (read JavaScript code from stdin)
	if len(jsScripts) > 0 && jsScripts[len(jsScripts)-1] == "-" {
		scanner := bufio.NewScanner(os.Stdin)
		var scriptLines []string
		for scanner.Scan() {
			scriptLines = append(scriptLines, scanner.Text())
		}
		if err := scanner.Err(); err != nil {
			exitWithError(ExitGeneralError, ErrorTypeGeneral, "Failed to read JavaScript from stdin: %v", err)
		}
		script := strings.Join(scriptLines, "\n")
		if script == "" {
			exitWithError(ExitUsageError, ErrorTypeUsage, "No JavaScript code provided via stdin")
		}
		// Replace the "-" placeholder with the actual script
		jsScripts[len(jsScripts)-1] = script
	}

	// Handle profile configuration and port conflicts.
	// Profiles launch a separate browser process, which would conflict with an existing
	// browser already listening on 9222. When the user hasn't explicitly chosen a port
	// (i.e., debugPort is still the default 9222), switch to 0 so the OS auto-assigns
	// a free port. Note: this cannot distinguish "user passed --debug-port 9222" from
	// "user omitted the flag" — both result in auto-assignment.
	if profileDir != "" || useProfile != "" {
		if debugPort == 9222 {
			debugPort = 0
			if verbose {
				log.Println("Using auto-assigned debug port for profile to avoid conflicts")
			}
		}
	}

	// Handle CDP proxy mode - deferred until after browser discovery
	var proxyInstance *cdpproxy.Proxy
	var proxyCancel context.CancelFunc
	var proxyListenPort int
	// Cleanup proxy on exit
	defer func() {
		if proxyCancel != nil {
			proxyCancel()
		}
		if proxyInstance != nil {
			proxyInstance.Close()
		}
	}()

	// Handle profile listing
	if listProfiles {
		pm, err := browserprofile.NewProfileManager(
			browserprofile.WithVerbose(verbose),
		)
		if err != nil {
			exitWithError(ExitGeneralError, ErrorTypeProfile, "Failed to create profile manager: %v", err)
		}

		profiles, err := pm.ListProfiles()
		if err != nil {
			exitWithError(ExitGeneralError, ErrorTypeProfile, "Failed to list profiles: %v", err)
		}

		// Handle different output formats
		if outputFormat == "json" {
			jsonData, err := json.MarshalIndent(profiles, "", "  ")
			if err != nil {
				exitWithError(ExitGeneralError, ErrorTypeGeneral, "Failed to marshal profiles to JSON: %v", err)
			}
			fmt.Println(string(jsonData))
		} else if outputFormat == "tsv" {
			// TSV format: just one profile name per line
			for _, profile := range profiles {
				fmt.Println(profile)
			}
		} else {
			// Default text format
			fmt.Println("Available Chrome profiles:")
			fmt.Println("==========================")
			for i, profile := range profiles {
				fmt.Printf("[%d] %s\n", i+1, profile)
			}

			if len(profiles) == 0 {
				fmt.Println("No Chrome profiles found.")
				fmt.Println("Suggestion: Create a Chrome profile first by opening Chrome and going to Settings > People")
			} else {
				fmt.Printf("\nUse with: cdp -use-profile \"%s\" -js \"document.title\"\n", profiles[0])
			}
		}
		return
	}

	if shouldUseDefaultCaptureDir(outputDir, saveSources, harlStream, harlFileExplicit) {
		var err error
		outputDir, err = os.MkdirTemp("", "cdp-capture-")
		if err != nil {
			exitWithError(ExitGeneralError, ErrorTypeGeneral, "create capture output directory: %v", err)
		}
		fmt.Fprintf(os.Stderr, "cdp: capture output: %s\n", outputDir)
	}
	if err := prepareCaptureDirs(outputDir, saveSources); err != nil {
		exitWithError(ExitGeneralError, ErrorTypeGeneral, "prepare capture directories: %v", err)
	}

	if requiresEnhancedMode(fullCapture, keepOpen, command) {
		handleEnhancedMode(command, fullCapture || keepOpen, fullCaptureConfig{
			Verbose:           verbose,
			Headless:          headless,
			ChromePath:        chromePath,
			ShowChromeFlags:   showChromeFlags,
			UseProfile:        useProfile,
			CookieDomains:     cookieDomains,
			DebugPort:         debugPort,
			DebugPortExplicit: debugPortExplicit,
			ConnectExisting:   connectExisting,
			RemoteHost:        remoteHost,
			RemotePort:        remotePort,
			TabID:             tabID,
			OutputDir:         outputDir,
			ToolsDir:          toolsDir,
			SaveSources:       saveSources,
			NoScrub:           noScrub,
			APIPort:           apiPort,
			HarlStream:        harlStream,
			HarlFile:          harlFile,
			MaxBodyBytes:      maxBodyBytes,
			NavigationTimeout: navigationTimeout,
			Timeout:           timeout,
			AutoDiscover:      autoDiscover,
			Progress:          newStartupProgress(os.Stderr, fullCapture && !quiet && stderrIsTerminal()),
			GroupByPage:       groupByPage,
			WaitMode:          waitMode,
			WebRTC:            webrtcStreams,
			KeepOpen:          keepOpen,
		})
		return
	}

	// Handle browser discovery and listing
	if listBrowsers {
		candidates, err := discoverBrowsers(verbose)
		if err != nil {
			exitWithError(ExitBrowserError, ErrorTypeBrowser, "Failed to discover browsers: %v", err)
		}

		// Handle different output formats
		if outputFormat == "json" {
			jsonData, err := json.MarshalIndent(candidates, "", "  ")
			if err != nil {
				exitWithError(ExitGeneralError, ErrorTypeGeneral, "Failed to marshal browsers to JSON: %v", err)
			}
			fmt.Println(string(jsonData))
		} else {
			// Default text format: one line per browser, tab-separated fields (name, path, version, status)
			// No decorative elements - pipe-friendly for Unix tools
			for _, candidate := range candidates {
				status := "Installed"
				if candidate.IsRunning {
					status = "Running"
					if candidate.DebugPort > 0 {
						status += fmt.Sprintf(" (port %d)", candidate.DebugPort)
					}
				}
				fmt.Printf("%s\t%s\t%s\t%s\n", candidate.Name, candidate.Path, candidate.Version, status)
			}
		}
		return
	}

	// Auto-discover browser if not explicitly specified
	var selectedBrowser *BrowserCandidate
	if autoDiscover && chromePath == "" && remoteHost == "" && !fullCapture && command == "" {
		candidates, err := discoverBrowsers(verbose)
		if err != nil && verbose {
			log.Printf("Warning: browser discovery failed: %v", err)
		}

		if len(candidates) > 0 {
			selectedBrowser = selectBestBrowser(candidates, verbose)

			// If we found a running browser with debug port, connect to it instead of
			// launching a new one. This takes priority over --debug-port since we're
			// reusing an existing process. Skipped when using profiles, which always
			// need their own browser instance.
			if selectedBrowser.IsRunning && selectedBrowser.DebugPort > 0 && profileDir == "" && useProfile == "" {
				remoteHost = "localhost"
				remotePort = selectedBrowser.DebugPort
				if verbose {
					log.Printf("Auto-connecting to running browser: %s (port %d)",
						selectedBrowser.Name, selectedBrowser.DebugPort)
				}
			} else if selectedBrowser.Path != "" {
				chromePath = selectedBrowser.Path
				if verbose {
					log.Printf("Auto-selected browser: %s at %s",
						selectedBrowser.Name, selectedBrowser.Path)
				}
			}
		}
	}

	// Handle CDP proxy mode - set up after browser discovery
	// proxyConnectViaRemote indicates that after browser launch, we should connect through the proxy
	var proxyConnectViaRemote bool
	var proxyTargetBrowserPort int

	if cdpProxyEnabled {
		// In proxy mode, debugPort serves double duty: it's the proxy listen port
		// (where external tools connect) AND informs where the browser listens.
		// The proxy sits between external tools and the browser:
		//   external tools -> proxy (proxyListenPort) -> browser (proxyTargetBrowserPort)
		// If debugPort is 0 (auto), default the proxy to the standard CDP port 9222.
		proxyListenPort = debugPort
		if proxyListenPort == 0 {
			proxyListenPort = 9222
		}

		if remoteHost != "" && remotePort > 0 {
			// An existing browser was discovered - proxy to it
			proxyTargetBrowserPort = remotePort
			// If browser is on same port as proxy listen port, the user needs to
			// either move the browser to a different port or use a different proxy port
			if proxyTargetBrowserPort == proxyListenPort {
				// Can't proxy to the same port - suggest solution
				log.Printf("Warning: Browser is on port %d, same as proxy listen port", proxyTargetBrowserPort)
				log.Printf("  Either: restart browser with --remote-debugging-port=%d", proxyListenPort+1)
				log.Printf("  Or: use --debug-port=%d to listen on a different proxy port", proxyTargetBrowserPort+100)
				// Use different proxy port as fallback
				proxyListenPort = proxyTargetBrowserPort + 100
				if verbose {
					log.Printf("Using proxy port %d instead", proxyListenPort)
				}
			}
			// Set remoteHost/remotePort to connect through proxy
			remoteHost = "localhost"
			remotePort = proxyListenPort
		} else {
			// No existing browser - will launch new one on internal port
			// Proxy listens on requested port (default 9222), browser on internal port
			proxyTargetBrowserPort = proxyListenPort + 1
			debugPort = proxyTargetBrowserPort
			// Only reconnect through proxy if --cdp-proxy-observe-self is set
			if cdpProxyObserveSelf {
				proxyConnectViaRemote = true
				if verbose {
					log.Printf("Will launch browser on port %d, proxy on %d, then connect through proxy", proxyTargetBrowserPort, proxyListenPort)
				}
			} else {
				if verbose {
					log.Printf("Launching browser on port %d, proxy on %d (cdp connects directly to browser)", proxyTargetBrowserPort, proxyListenPort)
				}
			}
		}

		// Create and start proxy
		var err error
		proxyInstance, err = cdpproxy.New(proxyListenPort, proxyTargetBrowserPort, verbose, "")
		if err != nil {
			exitWithError(ExitGeneralError, ErrorTypeGeneral, "Failed to create CDP proxy: %v", err)
		}

		proxyCtx, pCancel := context.WithCancel(context.Background())
		proxyCancel = pCancel

		go func() {
			if err := proxyInstance.Run(proxyCtx); err != nil && err != context.Canceled {
				log.Printf("CDP proxy error: %v", err)
			}
		}()

		// Give proxy time to start
		time.Sleep(100 * time.Millisecond)

		if verbose {
			log.Printf("CDP proxy enabled: listening on %d, forwarding to browser on %d", proxyListenPort, proxyTargetBrowserPort)
		}
		fmt.Printf("CDP Observer UI: http://localhost:%d/_/\n", proxyListenPort)
	}

	// Handle --list-tabs separately.
	// This scans a fixed set of common debug ports rather than using debugPort,
	// since the intent is to discover any running Chrome regardless of how it was launched.
	if listTabs {
		if remoteHost != "" {
			tabs, err := browser.ListTabs(remoteHost, remotePort)
			if err != nil {
				exitWithError(ExitBrowserError, ErrorTypeBrowser, "Failed to list tabs at %s:%d: %v", remoteHost, remotePort, err)
			}

			fmt.Printf("Available tabs on %s:%d:\n\n", remoteHost, remotePort)
			for i, tab := range tabs {
				fmt.Printf("[%d] %s\n", i, tab.Title)
				fmt.Printf("    URL: %s\n", tab.URL)
				fmt.Printf("    Type: %s\n", tab.Type)
				fmt.Printf("    ID: %s\n\n", tab.ID)
			}
			return
		}

		debugPorts := []int{9222, 9223, 9224, 9225}
		for _, port := range debugPorts {
			if ok, _ := checkRunningChrome(port); ok {
				tabs, err := getChromeTabs(port)
				if err != nil {
					log.Printf("Failed to get tabs on port %d: %v", port, err)
					continue
				}

				fmt.Printf("Available tabs on port %d:\n", port)
				for i, tab := range tabs {
					fmt.Printf("[%d] %s - %s\n", i, tab.Title, tab.URL)
					fmt.Printf("    ID: %s\n", tab.ID)
				}
				return
			}
		}

		exitWithError(ExitBrowserError, ErrorTypeBrowser, "No running Chrome found with debug port enabled")
	}

	// Set up context with timeout
	// For shell mode, use background context (no timeout) for long-running sessions
	// For non-interactive mode, use timeout context
	var ctx context.Context
	var cancel context.CancelFunc

	// Determine if we are in a mode that requires long-running session.
	isImplicitShell := runMode.implicitShell()

	if shell || isImplicitShell || timeout == 0 {
		// Shell mode, or explicit no timeout - no global timeout
		ctx, cancel = context.WithCancel(context.Background())
		if isImplicitShell {
			// Force shell mode to keep process alive
			shell = true
		}
	} else {
		// Non-interactive mode - use timeout
		ctx, cancel = context.WithTimeout(context.Background(), time.Duration(timeout)*time.Second)
	}
	defer cancel()

	// Handle Ctrl+C
	sigChan := make(chan os.Signal, 1)
	signal.Notify(sigChan, os.Interrupt, syscall.SIGTERM)
	go func() {
		<-sigChan
		log.Println("Signal received, shutting down...")
		cancel()
	}()

	var browserCtx context.Context
	var browserCancel context.CancelFunc
	var enhancedBrowser *browser.Browser
	var enhancedPage *browser.Page
	var enhancedRecorder *harrecorder.Recorder
	var recorder *NetworkRecorder

	// Validate extract flag compatibility
	if extractSelector != "" && len(jsScripts) > 0 {
		exitWithError(ExitUsageError, ErrorTypeUsage, "Cannot use both --extract and --js flags together")
	}

	// Auto-discovery prefers a running browser. When it is disabled, action
	// flags still need an executable to launch a fresh browser.
	hasBrowserAction := len(jsScripts) > 0 || harFile != "" || harlStream || extractSelector != "" || screenshotRequested || renderRequested
	if !autoDiscover && remoteHost == "" && chromePath == "" && hasBrowserAction {
		chromePath = discovery.FindBestBrowser()
		if chromePath == "" {
			exitWithError(ExitBrowserError, ErrorTypeBrowser, "No browser executable found")
		}
	}

	// Use enhanced browser API when connecting to remote Chrome or launching with profiles.
	if remoteHost != "" || useProfile != "" || profileDir != "" || chromePath != "" {
		// Handle direct tab connection for specific operations (only when connecting to remote)
		if remoteHost != "" && (len(jsScripts) > 0 || tabID != "" || harFile != "" || harlStream || extractSelector != "" || screenshotRequested || renderRequested) {
			// Get available tabs
			tabs, err := getChromeTabsFrom(remoteHost, remotePort)
			if err != nil {
				exitWithError(ExitBrowserError, ErrorTypeBrowser, "Failed to get tabs at %s:%d: %v", remoteHost, remotePort, err)
			}

			// Select the requested target. --tab takes precedence over the
			// older --remote-tab spelling when both are present.
			targetTabID, err := remoteTargetID(tabID, remoteTab, tabs)
			if err != nil {
				exitWithError(ExitBrowserError, ErrorTypeBrowser, "%v", err)
			}

			// Use the existing target instead of creating a new one
			var opts []chromedp.ContextOption
			opts = append(opts, chromedp.WithErrorf(filteredErrorf))
			if verbose {
				opts = append(opts, chromedp.WithLogf(filteredLogf))
			}

			if targetTabID != "" {
				opts = append(opts, chromedp.WithTargetID(target.ID(targetTabID)), chromedp.WithDetachOnCancel())
				// Use existing target without managing its lifecycle
				opts = append(opts, chromedp.WithBrowserOption(
					chromedp.WithBrowserDebugf(func(s string, i ...interface{}) {
						if verbose {
							log.Printf("Browser debug: "+s, i...)
						}
					}),
				))
			}

			browserCtx, browserCancel, err = newRemoteBrowserContext(ctx, fmt.Sprintf("ws://%s:%d", remoteHost, remotePort), opts...)
			if err != nil {
				exitWithError(ExitBrowserError, ErrorTypeBrowser, "Connect to remote browser at %s:%d: %v", remoteHost, remotePort, err)
			}
			defer browserCancel()

			// Set up console monitoring for remote tab operations
			if monitorConsole {
				startConsoleMonitor(browserCtx, verbose, consoleStacks)
			}

			// Set up HAR recording if requested
			var harlWriter *os.File
			if harlStream {
				warnHARLStdout(outputDir, harlFile)
				if harlFile == "-" {
					harlWriter = os.Stdout
				} else {
					f, err := os.OpenFile(harlFile, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0644)
					if err != nil {
						exitWithError(ExitGeneralError, ErrorTypeGeneral, "Failed to open HARL output file: %v", err)
					}
					harlWriter = f
					defer harlWriter.Close()
				}
			}

			if harFile != "" || harlStream || len(jsScripts) > 0 || extractSelector != "" || screenshotRequested {
				wantsNetworkCapture := harFile != "" || harlStream || monitorAllTabs
				if wantsNetworkCapture {
					if harMode == "enhanced" {
						// Use enhanced recorder with full capture
						var err error
						recOpts := []harrecorder.Option{
							harrecorder.WithVerbose(verbose),
							harrecorder.WithStreaming(harlStream),
							harrecorder.WithOutputDir(outputDir),
							harrecorder.WithMaxBodyBytes(maxBodyBytes),
						}
						recOpts = appendHARLOutputOptions(recOpts, outputDir, harlFile)
						if !noScrub {
							recOpts = append(recOpts, harrecorder.WithScrubber(scrub.New()))
						}
						enhancedRecorder, err = harrecorder.New(recOpts...)
						if err != nil {
							exitWithError(ExitGeneralError, ErrorTypeGeneral, "Failed to create enhanced recorder: %v", err)
						}
					} else {
						// Simple mode records into NetworkRecorder; domain writers are set up below.
						recorder = &NetworkRecorder{}
					}

					// Map for domain writers in simple mode
					simpleDomainWriters := make(map[string]*os.File)
					var simpleWritersMu sync.Mutex

					// Check if all-tabs monitoring is enabled
					if monitorAllTabs && harMode == "enhanced" {
						// Use AllTabsMonitor for monitoring all browser tabs
						allTabsMonitor := NewAllTabsMonitor(browserCtx, enhancedRecorder, verbose)
						if err := allTabsMonitor.Start(); err != nil {
							exitWithError(ExitGeneralError, ErrorTypeNetwork, "Failed to start all-tabs monitoring: %v", err)
						}
						defer allTabsMonitor.Stop()

						if harFile != "" {
							fmt.Printf("Recording network traffic from ALL TABS to: %s (enhanced mode)\n", harFile)
						} else {
							fmt.Println("Monitoring network traffic from ALL TABS")
						}
					} else {
						// Standard single-target monitoring
						// Enable network monitoring
						if _, err := chromedp.Call(browserCtx, network.Enable, network.EnableParams{}); err != nil {
							exitWithError(ExitGeneralError, ErrorTypeNetwork, "Failed to enable network monitoring: %v", err)
						}

						// Set up network event listeners based on mode
						if harMode == "enhanced" {
							_ = chromedp.Listen(browserCtx, enhancedRecorder.HandleNetworkEvent(browserCtx))

							// Enable Fetch domain interception for shell mode.
							if _, err := chromedp.Call(browserCtx, fetch.Enable, fetch.EnableParams{
								Patterns: []*fetch.RequestPattern{
									{URLPattern: "*", RequestStage: fetch.RequestStageResponse},
								},
							}); err != nil {
								if verbose {
									log.Printf("Warning: failed to enable Fetch domain: %v", err)
								}
							} else {
								_ = chromedp.Listen(browserCtx, enhancedRecorder.HandleFetchEvent(browserCtx))
								if verbose {
									log.Printf("Fetch domain interception enabled for response body capture")
								}
							}

							// Inject JS capture scripts for gRPC-Web streaming and
							// WebRTC DataChannel traffic.
							for name, script := range map[string]string{
								"fetch-capture":  harrecorder.FetchCaptureScript,
								"webrtc-capture": harrecorder.WebRTCCaptureScript,
							} {
								if _, err := chromedp.Call(browserCtx, page.AddScriptToEvaluateOnNewDocument, page.AddScriptToEvaluateOnNewDocumentParams{
									Source: script,
								}); err != nil {
									if verbose {
										log.Printf("Warning: failed to inject %s script: %v", name, err)
									}
								} else if verbose {
									log.Printf("Injected %s script for enhanced capture", name)
								}
							}

							// Route structured capture console messages to recorder.
							_ = chromedp.Listen(browserCtx, func(ev interface{}) {
								if ce, ok := ev.(*runtime.EventConsoleAPICalled); ok {
									enhancedRecorder.HandleConsoleCapture(ce)
								}
							})

							if harFile != "" {
								fmt.Printf("Recording network traffic to: %s (enhanced mode)\n", harFile)
							}
						} else {
							_ = chromedp.Listen(browserCtx, func(ev interface{}) {
								switch ev := ev.(type) {
								case *network.EventResponseReceived:
									if verbose {
										log.Printf("Response received: %s", ev.Response.URL)
									}

									// Create basic HAR entry
									entry := HAREntry{
										StartedDateTime: time.Now().Format(time.RFC3339),
										Request: map[string]interface{}{
											"method":  "GET", // Simplified
											"url":     ev.Response.URL,
											"headers": []interface{}{},
										},
										Response: map[string]interface{}{
											"status":     ev.Response.Status,
											"statusText": ev.Response.StatusText,
											"headers":    []interface{}{},
											"content": map[string]interface{}{
												"size":     0,
												"mimeType": ev.Response.MimeType,
											},
										},
										Time: 0, // Simplified
									}

									recorder.AddEntry(entry)

									// Stream entry as NDJSON if --harl is enabled
									if harlStream {
										jsonBytes, err := json.Marshal(entry)
										if err != nil {
											return
										}

										if outputDir != "" {
											// Simple mode domain organization
											uStr := entry.Request["url"].(string)
											u, err := neturl.Parse(uStr)
											if err == nil {
												hostname := u.Hostname()
												if hostname == "" {
													hostname = "unknown_domain"
												}

												simpleWritersMu.Lock()
												writer, ok := simpleDomainWriters[hostname]
												if !ok {
													if err := os.MkdirAll(outputDir, 0755); err == nil {
														fname := filepath.Join(outputDir, fmt.Sprintf("%s.jsonl", hostname))
														if f, err := os.OpenFile(fname, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0644); err == nil {
															writer = f
															simpleDomainWriters[hostname] = writer
														}
													}
												}
												simpleWritersMu.Unlock()

												if writer != nil {
													fmt.Fprintln(writer, string(jsonBytes))
												}
											}
										} else {
											fmt.Fprintln(harlWriter, string(jsonBytes))
										}
									}
								}
							})

							if harFile != "" {
								fmt.Printf("Recording network traffic to: %s\n", harFile)
							}
						}

						if harlStream {
							if verbose {
								if harlFile == "-" {
									log.Println("Streaming HAR entries as NDJSON to stdout")
								} else {
									log.Printf("Streaming HAR entries as NDJSON to %s", harlFile)
								}
							}
						}
					}
				}

				// Handle render as markdown if provided
				if renderSelector != "" {
					if err := setCustomHeaders(browserCtx, customHeaders); err != nil {
						exitWithError(ExitGeneralError, ErrorTypeNetwork, "Failed to set custom headers: %v", err)
					}

					var renderTasks []chromedp.Action[chromedp.Void]
					renderTasks = append(renderTasks, chromedp.Navigate(url))
					if waitReady {
						renderTasks = append(renderTasks, chromedp.WaitReady(chromedp.CSS("body")))
					}
					if err := chromedp.Do(browserCtx, renderTasks...); err != nil {
						exitWithError(ExitGeneralError, ErrorTypeGeneral, "Failed to render page: %v", err)
					}
					html, err := chromedp.Run(browserCtx, chromedp.OuterHTML(chromedp.CSS(renderSelector)))
					if err != nil {
						exitWithError(ExitGeneralError, ErrorTypeGeneral, "Failed to render page: %v", err)
					}

					markdown, err := htmltomd.Convert(html)
					if err != nil {
						exitWithError(ExitGeneralError, ErrorTypeGeneral, "Failed to convert HTML to markdown: %v", err)
					}
					fmt.Println(strings.TrimSpace(markdown))
					return
				}

				// Handle CSS selector extraction if provided
				if extractSelector != "" {
					// Set custom headers before navigation
					if err := setCustomHeaders(browserCtx, customHeaders); err != nil {
						exitWithError(ExitGeneralError, ErrorTypeNetwork, "Failed to set custom headers: %v", err)
					}

					extractionCode := buildExtractionScript(extractSelector, extractMode)
					var extractTasks []chromedp.Action[chromedp.Void]
					extractTasks = append(extractTasks, chromedp.Navigate(url))
					if waitReady {
						extractTasks = append(extractTasks, chromedp.WaitReady(chromedp.CSS("body")))
					}
					if err := chromedp.Do(browserCtx, extractTasks...); err != nil {
						exitWithError(ExitGeneralError, ErrorTypeGeneral, "Failed to extract content: %v", err)
					}
					result, err := chromedp.Run(browserCtx, chromedp.Evaluate[*runtime.RemoteObject](extractionCode))
					if err != nil {
						exitWithError(ExitGeneralError, ErrorTypeGeneral, "Failed to extract content: %v", err)
					}

					if result != nil && result.Value != nil {
						resultStr := string(result.Value)
						if outputFormat == "json" || (strings.HasPrefix(resultStr, "[") || strings.HasPrefix(resultStr, "{")) {
							var jsonData interface{}
							if err := json.Unmarshal([]byte(resultStr), &jsonData); err == nil {
								prettyJSON, _ := json.MarshalIndent(jsonData, "", "  ")
								fmt.Println(string(prettyJSON))
							} else {
								fmt.Println(resultStr)
							}
						} else {
							fmt.Println(resultStr)
						}
					}
					return
				}

				// Execute JavaScript if provided
				if len(jsScripts) > 0 {
					// Navigate to URL first if specified
					if url != "about:blank" {
						if err := setCustomHeaders(browserCtx, customHeaders); err != nil && verbose {
							log.Printf("Warning: Failed to set custom headers: %v", err)
						}
						if err := chromedp.Do(browserCtx, chromedp.Navigate(url)); err != nil {
							exitWithError(ExitNavigationError, ErrorTypeNavigation, "Failed to navigate to %s: %v", url, err)
						}
						// Wait for page load + network idle if requested
						if waitReady {
							const waitScript = `new Promise(resolve => {
								let lastActivity = Date.now();
								try {
									const observer = new PerformanceObserver(() => { lastActivity = Date.now(); });
									observer.observe({entryTypes: ['resource']});
									const poll = () => {
										if (document.readyState === 'complete' && Date.now() - lastActivity > 500) {
											observer.disconnect();
											resolve(true);
										} else {
											setTimeout(poll, 200);
										}
									};
									setTimeout(poll, 500);
								} catch(e) {
									setTimeout(() => resolve(true), 1000);
								}
							})`
							if err := chromedp.Do(browserCtx,
								chromedp.WaitReady(chromedp.CSS("body")),
								chromedp.Evaluate[chromedp.Void](waitScript, chromedp.EvalAwaitPromise),
							); err != nil && verbose {
								log.Printf("Warning: wait-ready failed: %v", err)
							}
						}
					}

					var results []interface{}
					results = make([]interface{}, len(jsScripts))

					// Build evaluate options
					var evalOpts []chromedp.EvaluateOption
					if awaitPromise {
						evalOpts = append(evalOpts, chromedp.EvalAwaitPromise)
					}

					// Execute scripts sequentially in the same browser context
					for scriptIdx, jsCode := range jsScripts {
						result, err := chromedp.Run(browserCtx, chromedp.Evaluate[*runtime.RemoteObject](jsCode, evalOpts...))
						if err != nil {
							// Provide improved error messages with context, including script index
							errorMsg := fmt.Sprintf("script %d: ", scriptIdx+1)
							if strings.Contains(err.Error(), "SyntaxError") {
								if strings.Contains(jsCode, ":contains(") {
									exitWithError(ExitGeneralError, ErrorTypeJavaScript, "%sJavaScript Syntax Error: :contains() is not valid CSS. Use Array.from(document.querySelectorAll('button')).filter(btn => btn.textContent.includes('text')) instead.\nOriginal error: %v", errorMsg, err)
								} else {
									exitWithError(ExitGeneralError, ErrorTypeJavaScript, "%sJavaScript Syntax Error in code '%s': %v", errorMsg, jsCode, err)
								}
							} else if strings.Contains(err.Error(), "not a valid selector") {
								exitWithError(ExitGeneralError, ErrorTypeJavaScript, "%sInvalid CSS Selector: Use standard CSS selectors or JavaScript filtering methods.\nOriginal error: %v", errorMsg, err)
							} else {
								exitWithError(ExitGeneralError, ErrorTypeJavaScript, "%sFailed to execute JavaScript '%s': %v", errorMsg, jsCode, err)
							}
						}

						// Extract result value
						var resultValue interface{}
						if result != nil && result.Value != nil {
							// Try to parse JSON values for proper type preservation
							var val interface{}
							if err := json.Unmarshal(result.Value, &val); err == nil {
								resultValue = val
							} else {
								resultValue = string(result.Value)
							}
						} else {
							resultValue = nil
						}
						results[scriptIdx] = resultValue
					}

					// Output results based on format
					if outputFormat == "json" {
						jsonData, err := json.MarshalIndent(results, "", "  ")
						if err != nil {
							exitWithError(ExitGeneralError, ErrorTypeGeneral, "Failed to marshal script results to JSON: %v", err)
						}
						fmt.Println(string(jsonData))
					} else {
						// Default text format: stdout is only result values.
						fmt.Fprintf(os.Stderr, "Executed %d JavaScript script(s) in Chrome on port %d\n", len(jsScripts), remotePort)
						if targetTabID != "" {
							fmt.Fprintf(os.Stderr, "Target tab ID: %s\n", targetTabID)
						}
						printTextJSResults(results)
					}

					// Take screenshot after JS execution if both -js and -screenshot are used
					if screenshotRequested {
						if err := handleScreenshotCommand(browserCtx, screenshotSelector, outputFormat); err != nil {
							exitWithError(ExitGeneralError, ErrorTypeGeneral, "Screenshot failed: %v", err)
						}
					}

					// Handle URL monitoring if requested
					if waitForURLChange || monitorURLPattern != "" {
						if err := monitorURLChanges(browserCtx, monitorURLPattern, verbose); err != nil {
							log.Printf("URL monitoring failed: %v", err)
						}
					}

					// Save HAR file if recording and exit.
					if harFile != "" {
						if err := saveHAR(harFile, harMode, enhancedRecorder, recorder); err != nil {
							log.Printf("Failed to save HAR file: %v", err)
						}
					}

					// Clean up gently without affecting the target
					if targetTabID != "" {
						// Don't cancel browser context for existing tabs
						return
					}

					return
				}

				// Screenshot-only path (no JS scripts)
				if screenshotRequested && len(jsScripts) == 0 {
					if url != "about:blank" {
						if err := setCustomHeaders(browserCtx, customHeaders); err != nil && verbose {
							log.Printf("Warning: Failed to set custom headers: %v", err)
						}
						if err := chromedp.Do(browserCtx, chromedp.Navigate(url)); err != nil {
							exitWithError(ExitNavigationError, ErrorTypeNavigation, "Failed to navigate to %s: %v", url, err)
						}
						if waitReady {
							const waitScript = `new Promise(resolve => {
								let lastActivity = Date.now();
								try {
									const observer = new PerformanceObserver(() => { lastActivity = Date.now(); });
									observer.observe({entryTypes: ['resource']});
									const poll = () => {
										if (document.readyState === 'complete' && Date.now() - lastActivity > 500) {
											observer.disconnect();
											resolve(true);
										} else {
											setTimeout(poll, 200);
										}
									};
									setTimeout(poll, 500);
								} catch(e) {
									setTimeout(() => resolve(true), 1000);
								}
							})`
							if err := chromedp.Do(browserCtx,
								chromedp.WaitReady(chromedp.CSS("body")),
								chromedp.Evaluate[chromedp.Void](waitScript, chromedp.EvalAwaitPromise),
							); err != nil && verbose {
								log.Printf("Warning: wait-ready failed: %v", err)
							}
						}
					}
					if err := handleScreenshotCommand(browserCtx, screenshotSelector, outputFormat); err != nil {
						exitWithError(ExitGeneralError, ErrorTypeGeneral, "Screenshot failed: %v", err)
					}
					return
				}

				// Navigate to URL if specified
				if url != "about:blank" {
					// Set custom headers before navigation
					if err := setCustomHeaders(browserCtx, customHeaders); err != nil && verbose {
						log.Printf("Warning: Failed to set custom headers: %v", err)
					}

					if err := chromedp.Do(browserCtx, chromedp.Navigate(url)); err != nil {
						if verbose {
							log.Printf("Failed to navigate to %s: %v", url, err)
						}
					}
				}

				// If HAR capture without JS, wait for user interaction OR fall through to shell
				if harFile != "" || harlStream {
					// When --harl is specified, we want interactive shell mode for browsing
					// When --har is specified without other commands, wait for signal
					if harFile != "" && !harlStream && len(jsScripts) == 0 {
						if verbose {
							fmt.Printf("Connected to Chrome on port %d\n", remotePort)
							if targetTabID != "" {
								fmt.Printf("Target tab ID: %s\n", targetTabID)
							}
							fmt.Println("Press Ctrl+C to stop recording...")
						}

						// Wait for signal or timeout
						select {
						case <-ctx.Done():
							if verbose {
								log.Println("Context cancelled...")
							}
						case <-sigChan:
							if verbose {
								log.Println("Signal received...")
							}
						}

						// Save HAR file if specified.
						if err := saveHAR(harFile, harMode, enhancedRecorder, recorder); err != nil {
							log.Printf("Failed to save HAR file: %v", err)
						}

						return
					}
					// For --harl mode, don't return - fall through to let the shell run
				}
			} else {
				// Use enhanced browser API for interactive mode
				// Create profile manager
				pm, err := browserprofile.NewProfileManager(
					browserprofile.WithVerbose(verbose),
				)
				if err != nil {
					exitWithError(ExitGeneralError, ErrorTypeGeneral, "%v", err)
				}

				// Set up browser options
				browserOpts := []browser.Option{
					browser.WithHeadless(headless),
					browser.WithVerbose(verbose),
					browser.WithTimeout(timeout),
				}

				if proxy != "" {
					browserOpts = append(browserOpts, browser.WithProxy(proxy))
				}
				if chromeFlags != "" {
					browserOpts = append(browserOpts, browser.WithChromeFlags(strings.Split(chromeFlags, " ")))
				}
				if chromePath != "" {
					browserOpts = append(browserOpts, browser.WithChromePath(chromePath))
				}

				if remoteHost != "" {
					browserOpts = append(browserOpts, browser.WithRemoteChrome(remoteHost, remotePort))
					if remoteTab != "" {
						browserOpts = append(browserOpts, browser.WithRemoteTab(remoteTab))
					}
				}

				if debugPort > 0 {
					browserOpts = append(browserOpts, browser.WithDebugPort(debugPort))
				}

				// Create browser
				enhancedBrowser, err = browser.New(ctx, pm, browserOpts...)
				if err != nil {
					exitWithError(ExitBrowserError, ErrorTypeBrowser, "Failed to create browser: %v", err)
				}
				defer enhancedBrowser.Close()

				// Launch browser
				if err := enhancedBrowser.Launch(ctx); err != nil {
					exitWithError(ExitBrowserError, ErrorTypeBrowser, "Failed to launch browser: %v", err)
				}

				// Get or create page
				if remoteTab != "" {
					// When we connect to a specific remote tab, the browser context
					// is already connected to that tab. Get a page wrapper for it.
					enhancedPage = enhancedBrowser.GetCurrentPage()
				} else {
					pages, err := enhancedBrowser.Pages()
					if err != nil || len(pages) == 0 {
						enhancedPage, err = enhancedBrowser.NewPage()
						if err != nil {
							exitWithError(ExitGeneralError, ErrorTypeGeneral, "Failed to create page: %v", err)
						}
					} else {
						enhancedPage = pages[0]
						for _, p := range pages[1:] {
							p.Detach()
						}
					}
				}

				// Navigate to initial URL
				if url != "about:blank" && enhancedPage != nil {
					if err := enhancedPage.Navigate(url); err != nil {
						log.Printf("Warning: Failed to navigate to %s: %v", url, err)
					}
				}

				browserCtx = enhancedPage.Context()
				browserCancel = func() {} // browser.Close() will handle cleanup

				if remoteHost != "" {
					fmt.Printf("Connected to remote Chrome at %s:%d\n", remoteHost, remotePort)
					if remoteTab != "" {
						fmt.Printf("Connected to tab: %s\n", remoteTab)
					}
				}

				if verbose {
					fmt.Println("Using enhanced browser API for remote Chrome connection")
				}
			}
		} else if remoteHost != "" {
			// Remote attach for plain shell mode (no operation flags). The
			// inner-if at the top of this block only fires when an operation
			// flag is set; without one, control would otherwise fall through
			// to the local-launch branch below and try to spawn Chrome,
			// ignoring --remote-host entirely.
			//
			// Always attach to the first existing page target instead of
			// issuing Target.createTarget, which Electron apps do not
			// support.
			tabs, err := browser.ListTabs(remoteHost, remotePort)
			if err != nil || len(tabs) == 0 {
				exitWithError(ExitBrowserError, ErrorTypeBrowser, "Failed to list remote targets at %s:%d: %v", remoteHost, remotePort, err)
			}
			var targetTab *browser.ChromeTab
			for i := range tabs {
				if tabs[i].Type == "page" {
					targetTab = &tabs[i]
					break
				}
			}
			if targetTab == nil {
				targetTab = &tabs[0]
			}
			ctxOpts := []chromedp.ContextOption{
				chromedp.WithErrorf(filteredErrorf),
				chromedp.WithTargetID(target.ID(targetTab.ID)),
				chromedp.WithDetachOnCancel(),
			}
			if verbose {
				ctxOpts = append(ctxOpts, chromedp.WithLogf(filteredLogf))
				log.Printf("Attached to remote target: %s (%s)", targetTab.Title, targetTab.ID)
			}
			browserCtx, browserCancel, err = newRemoteBrowserContext(ctx, fmt.Sprintf("ws://%s:%d", remoteHost, remotePort), ctxOpts...)
			if err != nil {
				exitWithError(ExitBrowserError, ErrorTypeBrowser, "Connect to remote browser at %s:%d: %v", remoteHost, remotePort, err)
			}
			defer browserCancel()
		} else {
			// Local Chrome instance with optional profile support
			var profileManager browserprofile.ProfileManager
			var err error

			// Set up profile management if requested
			if useProfile != "" {
				profileManager, err = browserprofile.NewProfileManager(
					browserprofile.WithVerbose(verbose),
				)
				if err != nil {
					exitWithError(ExitGeneralError, ErrorTypeProfile, "Failed to create profile manager: %v", err)
				}

				if err := profileManager.SetupWorkdir(); err != nil {
					exitWithError(ExitGeneralError, ErrorTypeProfile, "Failed to setup profile working directory: %v", err)
				}
				defer profileManager.Cleanup()

				// Parse cookie domains
				var cookieDomainsSlice []string
				if cookieDomains != "" {
					cookieDomainsSlice = splitAndTrim(cookieDomains, ",")
				}

				// Check for Brave session isolation needs
				sessionDetector := browser.NewSessionDetector(verbose)
				needsIsolation := sessionDetector.NeedsBraveSessionIsolation(ctx, chromePath, true)

				if needsIsolation {
					// Display warning about Brave session reuse
					fmt.Println(sessionDetector.ImportantWarning())

					// Use Brave session isolation instead of standard profile copy
					if err := profileManager.BraveSessionIsolation(useProfile, cookieDomainsSlice); err != nil {
						exitWithError(ExitGeneralError, ErrorTypeProfile, "Failed to create Brave isolated profile '%s': %v", useProfile, err)
					}

					// Wait for DevTools to be available if debug port is specified
					if debugPort > 0 {
						waitCtx, waitCancel := context.WithTimeout(ctx, 10*time.Second)
						if err := sessionDetector.WaitForDevTools(waitCtx, debugPort, 5*time.Second); err != nil {
							if verbose {
								log.Printf("Warning: DevTools verification timed out (non-fatal): %v", err)
							}
						}
						waitCancel()
					}

					if verbose {
						log.Printf("Brave session isolation created for profile '%s'", useProfile)
					}
				} else {
					// Standard profile copy
					if err := profileManager.CopyProfile(useProfile, cookieDomainsSlice); err != nil {
						exitWithError(ExitGeneralError, ErrorTypeProfile, "Failed to copy profile '%s': %v", useProfile, err)
					}
				}

				if len(cookieDomainsSlice) > 0 {
					fmt.Fprintf(os.Stderr, "Using profile '%s' (copy at %s) with cookies filtered for domains: %v\n", useProfile, profileManager.WorkDir(), cookieDomainsSlice)
				} else {
					fmt.Fprintf(os.Stderr, "Using profile '%s' (copy at %s)\n", useProfile, profileManager.WorkDir())
				}
			}

			opts := []chromedp.ExecAllocatorOption{
				chromedp.NoFirstRun,
				chromedp.NoDefaultBrowserCheck,
				browser.EnableOptimizationGuideOnDeviceModel(),

				// Add stability flags
				chromedp.Flag("disable-background-networking", true),
				chromedp.Flag("disable-background-timer-throttling", true),
				chromedp.Flag("disable-popup-blocking", true),
				chromedp.Flag("disable-sync", true),
				chromedp.Flag("enable-unsafe-extension-debugging", true),
				chromedp.Flag("remote-allow-origins", "*"),
			}
			if loadExtensions != "" {
				opts = append(opts, chromedp.Flag("load-extension", loadExtensions))
			}

			// Add background launch flags to prevent window focusing
			if background || interactive {
				opts = append(opts,
					chromedp.Flag("no-startup-window", true),
					chromedp.Flag("silent-launch", true),
				)
				if verbose {
					log.Println("Launching browser in background mode")
				}
			}

			// Add profile directory if using a profile
			if profileManager != nil {
				userDataDir := profileManager.WorkDir()
				opts = append(opts, chromedp.UserDataDir(userDataDir))
				opts = appendChromeWrapperEnv(opts, chromePath, userDataDir)
				if verbose {
					log.Printf("Using profile data from: %s", userDataDir)
				}
			} else if profileDir != "" {
				opts = append(opts, chromedp.UserDataDir(profileDir))
				opts = appendChromeWrapperEnv(opts, chromePath, profileDir)
				if verbose {
					log.Printf("Using custom profile directory: %s", profileDir)
				}
			} else {
				// Use default profile directory at ~/.cdp/profiles/default
				if usesChromeCanaryNoUpdateWrapper(chromePath) && os.Getenv("CHROME_CANARY_NO_UPDATE_PROFILE") == "" {
					defaultProfileDir, err := os.MkdirTemp("", "cdp-chrome-canary-*")
					if err != nil {
						exitWithError(ExitGeneralError, ErrorTypeGeneral, "Failed to create temporary Chrome profile: %v", err)
					}
					defer os.RemoveAll(defaultProfileDir)
					opts = append(opts, chromedp.UserDataDir(defaultProfileDir))
					opts = appendChromeWrapperEnv(opts, chromePath, defaultProfileDir)
					if verbose {
						log.Printf("Using temporary profile directory: %s", defaultProfileDir)
					}
				} else if homeDir, err := os.UserHomeDir(); err == nil {
					defaultProfileDir := filepath.Join(homeDir, ".cdp", "profiles", "default")
					if err := os.MkdirAll(defaultProfileDir, 0755); err == nil {
						opts = append(opts, chromedp.UserDataDir(defaultProfileDir))
						opts = appendChromeWrapperEnv(opts, chromePath, defaultProfileDir)
						if verbose {
							log.Printf("Using default profile directory: %s", defaultProfileDir)
						}
					}
				}
			}

			if headless {
				opts = append(opts, chromedp.Headless)
				if verbose {
					log.Println("Running Chrome in headless mode")
				}
			}

			if debugPort > 0 {
				opts = append(opts, remote.WebSocket, chromedp.Flag("remote-debugging-port", fmt.Sprintf("%d", debugPort)))
			}

			// Add Chrome path if specified or discovered
			if chromePath != "" {
				opts = append(opts, chromedp.ExecPath(chromePath))
				if verbose {
					log.Printf("Using Chrome at: %s", chromePath)
				}
			}

			// Add window positioning if specified
			if windowPosition != "" {
				opts = append(opts, chromedp.Flag("window-position", windowPosition))
				if verbose {
					log.Printf("Setting window position: %s", windowPosition)
				}
			}

			// Add window size if specified
			if windowSize != "" {
				opts = append(opts, chromedp.Flag("window-size", windowSize))
				if verbose {
					log.Printf("Setting window size: %s", windowSize)
				}
			}

			// Force new window if specified
			if newWindow {
				opts = append(opts, chromedp.Flag("new-window", true))
				if verbose {
					log.Println("Forcing new window")
				}
			}

			// Create Chrome allocator
			allocCtx, allocCancel := chromedp.NewExecAllocator(ctx, opts...)
			defer allocCancel()

			// Create Chrome browser context
			if verbose {
				browserCtx, browserCancel = chromedp.NewContext(allocCtx,
					chromedp.WithLogf(filteredLogf),
					chromedp.WithErrorf(filteredErrorf))
			} else {
				browserCtx, browserCancel = chromedp.NewContext(allocCtx,
					chromedp.WithErrorf(filteredErrorf))
			}

			// Initialize browser context when using profiles to ensure profile loads before navigation
			if profileManager != nil {
				if verbose {
					log.Println("Initializing browser with profile...")
				}
				// Ensure browser is fully started and profile is loaded before any navigation
				if err := chromedp.Do(browserCtx); err != nil {
					exitWithError(ExitBrowserError, ErrorTypeBrowser, "Failed to initialize browser with profile: %v", err)
				}
				if verbose {
					log.Println("Browser profile initialized successfully")
				}
			}

			// If CDP proxy is enabled, reconnect through the proxy after browser launch
			// This ensures all CDP traffic goes through the observer
			if proxyConnectViaRemote {
				// First, ensure browser is fully started
				if err := chromedp.Do(browserCtx); err != nil {
					exitWithError(ExitBrowserError, ErrorTypeBrowser, "Failed to start browser: %v", err)
				}

				// Wait for browser to be fully ready on its debug port
				time.Sleep(200 * time.Millisecond)

				// Verify browser is responding on target port
				browserURL := fmt.Sprintf("http://localhost:%d/json/version", proxyTargetBrowserPort)
				for i := 0; i < 10; i++ {
					resp, err := http.Get(browserURL)
					if err == nil {
						resp.Body.Close()
						break
					}
					time.Sleep(100 * time.Millisecond)
				}

				if verbose {
					log.Printf("Browser started on port %d, reconnecting through proxy on port %d", proxyTargetBrowserPort, proxyListenPort)
				}

				// Cancel the direct connection but don't close the browser
				// We'll reconnect through the proxy
				// Note: allocCancel would kill the browser, so we don't call it

				// Create new context connecting through the proxy
				proxyURL := fmt.Sprintf("ws://localhost:%d", proxyListenPort)
				var proxyOpts []chromedp.ContextOption
				proxyOpts = append(proxyOpts, chromedp.WithErrorf(filteredErrorf))
				if verbose {
					proxyOpts = append(proxyOpts, chromedp.WithLogf(filteredLogf))
				}

				browserCtx, browserCancel, err = newRemoteBrowserContext(ctx, proxyURL, proxyOpts...)
				if err != nil {
					exitWithError(ExitBrowserError, ErrorTypeBrowser, "Connect to browser through proxy: %v", err)
				}
				defer browserCancel()

				if verbose {
					log.Printf("Reconnected to browser through CDP proxy")
				}
			}

			// Set up HAR recording if requested (for new Chrome instances)
			var harlWriter *os.File
			if harlStream {
				warnHARLStdout(outputDir, harlFile)
				if harlFile == "-" {
					harlWriter = os.Stdout
				} else {
					f, err := os.OpenFile(harlFile, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0644)
					if err != nil {
						exitWithError(ExitGeneralError, ErrorTypeGeneral, "Failed to open HARL output file: %v", err)
					}
					harlWriter = f
					defer harlWriter.Close()
				}
			}

			if harFile != "" || harlStream {
				if harMode == "enhanced" {
					// Use enhanced recorder with full capture
					var err error
					recOpts := []harrecorder.Option{
						harrecorder.WithVerbose(verbose),
						harrecorder.WithStreaming(harlStream),
						harrecorder.WithOutputDir(outputDir),
						harrecorder.WithMaxBodyBytes(maxBodyBytes),
					}
					recOpts = appendHARLOutputOptions(recOpts, outputDir, harlFile)
					if !noScrub {
						recOpts = append(recOpts, harrecorder.WithScrubber(scrub.New()))
					}
					enhancedRecorder, err = harrecorder.New(recOpts...)
					if err != nil {
						exitWithError(ExitGeneralError, ErrorTypeGeneral, "Failed to create enhanced recorder: %v", err)
					}
				} else {
					recorder = &NetworkRecorder{}
				}

				// Enable network events BEFORE any navigation
				// network.Enable() and listener attachment must happen before
				// any navigation to ensure we capture the initial page request and all network events
				if verbose {
					log.Printf("Enabling network recording and attaching event listeners...")
				}

				// Enable network domain, then attach listeners using browserCtx.
				if _, err := chromedp.Call(browserCtx, network.Enable, network.EnableParams{}); err != nil {
					exitWithError(ExitGeneralError, ErrorTypeNetwork, "Failed to enable network monitoring: %v", err)
				}
				if harMode == "enhanced" {
					_ = chromedp.Listen(browserCtx, enhancedRecorder.HandleNetworkEvent(browserCtx))
				} else {
					_ = chromedp.Listen(browserCtx, func(ev interface{}) {
						switch ev := ev.(type) {
						case *network.EventResponseReceived:
							if verbose {
								log.Printf("Response received: %s", ev.Response.URL)
							}

							entry := HAREntry{
								StartedDateTime: time.Now().Format(time.RFC3339),
								Request: map[string]interface{}{
									"method":  "GET",
									"url":     ev.Response.URL,
									"headers": []interface{}{},
								},
								Response: map[string]interface{}{
									"status":     ev.Response.Status,
									"statusText": ev.Response.StatusText,
									"headers":    []interface{}{},
									"content": map[string]interface{}{
										"size":     0,
										"mimeType": ev.Response.MimeType,
									},
								},
								Time: 0,
							}

							recorder.AddEntry(entry)

							if harlStream {
								if jsonBytes, err := json.Marshal(entry); err == nil {
									fmt.Fprintln(harlWriter, string(jsonBytes))
								}
							}
						}
					})
				}
				if verbose {
					log.Printf("Network event listeners attached successfully")
				}

				// Enable Fetch domain interception to capture gRPC-Web and
				// other streaming fetch traffic that the Network domain misses.
				if harMode == "enhanced" {
					if _, err := chromedp.Call(browserCtx, fetch.Enable, fetch.EnableParams{
						Patterns: []*fetch.RequestPattern{
							{URLPattern: "*", RequestStage: fetch.RequestStageResponse},
						},
					}); err != nil {
						if verbose {
							log.Printf("Warning: failed to enable Fetch domain: %v", err)
						}
					} else {
						_ = chromedp.Listen(browserCtx, enhancedRecorder.HandleFetchEvent(browserCtx))
						if verbose {
							log.Printf("Fetch domain interception enabled for response body capture")
						}
					}

					// Inject JS capture scripts for gRPC-Web streaming and
					// WebRTC DataChannel traffic that CDP cannot observe natively.
					for name, script := range map[string]string{
						"fetch-capture":  harrecorder.FetchCaptureScript,
						"webrtc-capture": harrecorder.WebRTCCaptureScript,
					} {
						if _, err := chromedp.Call(browserCtx, page.AddScriptToEvaluateOnNewDocument, page.AddScriptToEvaluateOnNewDocumentParams{
							Source: script,
						}); err != nil {
							if verbose {
								log.Printf("Warning: failed to inject %s script: %v", name, err)
							}
						} else if verbose {
							log.Printf("Injected %s script for enhanced capture", name)
						}
					}

					// Route structured capture console messages to recorder.
					_ = chromedp.Listen(browserCtx, func(ev interface{}) {
						if ce, ok := ev.(*runtime.EventConsoleAPICalled); ok {
							enhancedRecorder.HandleConsoleCapture(ce)
						}
					})
				}

				if harFile != "" {
					if harMode == "enhanced" {
						fmt.Printf("Recording network traffic to: %s (enhanced mode)\n", harFile)
					} else {
						fmt.Printf("Recording network traffic to: %s\n", harFile)
					}
				}
				if harlStream {
					if verbose {
						if harlFile == "-" {
							log.Println("Streaming HAR entries as NDJSON to stdout")
						} else {
							log.Printf("Streaming HAR entries as NDJSON to %s", harlFile)
						}
					}
				}
			}

			// Handle render as markdown if provided (for new Chrome instances)
			if renderSelector != "" {
				if err := chromedp.Do(browserCtx); err != nil {
					exitWithError(ExitBrowserError, ErrorTypeBrowser, "Failed to start browser context: %v", err)
				}

				var renderTasks []chromedp.Action[chromedp.Void]
				renderTasks = append(renderTasks, chromedp.Navigate(url))
				if waitReady {
					renderTasks = append(renderTasks, chromedp.WaitReady(chromedp.CSS("body")))
				}
				if err := chromedp.Do(browserCtx, renderTasks...); err != nil {
					exitWithError(ExitGeneralError, ErrorTypeGeneral, "Failed to render page: %v", err)
				}
				html, err := chromedp.Run(browserCtx, chromedp.OuterHTML(chromedp.CSS(renderSelector)))
				if err != nil {
					exitWithError(ExitGeneralError, ErrorTypeGeneral, "Failed to render page: %v", err)
				}

				markdown, err := htmltomd.Convert(html)
				if err != nil {
					exitWithError(ExitGeneralError, ErrorTypeGeneral, "Failed to convert HTML to markdown: %v", err)
				}
				fmt.Println(strings.TrimSpace(markdown))
				return
			}

			// Handle CSS selector extraction if provided (for new Chrome instances)
			if extractSelector != "" {
				// Ensure browser is fully started before executing extraction
				if err := chromedp.Do(browserCtx); err != nil {
					exitWithError(ExitBrowserError, ErrorTypeBrowser, "Failed to start browser context: %v", err)
				}

				extractionCode := buildExtractionScript(extractSelector, extractMode)
				if err := chromedp.Do(browserCtx, chromedp.Navigate(url)); err != nil {
					exitWithError(ExitGeneralError, ErrorTypeGeneral, "Failed to extract content: %v", err)
				}
				result, err := chromedp.Run(browserCtx, chromedp.Evaluate[*runtime.RemoteObject](extractionCode))
				if err != nil {
					exitWithError(ExitGeneralError, ErrorTypeGeneral, "Failed to extract content: %v", err)
				}

				if result != nil && result.Value != nil {
					resultStr := string(result.Value)
					if outputFormat == "json" || (strings.HasPrefix(resultStr, "[") || strings.HasPrefix(resultStr, "{")) {
						var jsonData interface{}
						if err := json.Unmarshal([]byte(resultStr), &jsonData); err == nil {
							prettyJSON, _ := json.MarshalIndent(jsonData, "", "  ")
							fmt.Println(string(prettyJSON))
						} else {
							fmt.Println(resultStr)
						}
					} else {
						fmt.Println(resultStr)
					}
				}
				return
			}

			// Execute JavaScript and/or take screenshots (for new Chrome instances)
			if len(jsScripts) > 0 || screenshotRequested {
				// Ensure browser is fully started before executing JavaScript
				if err := chromedp.Do(browserCtx); err != nil {
					exitWithError(ExitBrowserError, ErrorTypeBrowser, "Failed to start browser context: %v", err)
				}

				var results []interface{}
				// Prepare results slice with space for all scripts
				results = make([]interface{}, len(jsScripts))

				// Build tasks for navigation and script execution
				var tasks []chromedp.Action[chromedp.Void]
				scriptResults := make([]*runtime.RemoteObject, len(jsScripts))

				// Set up console monitoring if requested
				if monitorConsole {
					_ = chromedp.Listen(browserCtx, consoleListener(verbose, consoleStacks))
					tasks = append(tasks, chromedp.Func(func(ctx context.Context, t *chromedp.Target) error {
						_, err := cdp.Call(ctx, t, runtime.Enable, cdp.Empty{})
						return err
					}))
				}

				// First action: navigate to URL
				tasks = append(tasks, chromedp.Navigate(url))

				// If -wait-ready, wait for page load + network idle before running JS
				if waitReady {
					tasks = append(tasks,
						// Wait for document.readyState === 'complete'
						chromedp.WaitReady(chromedp.CSS("body")),
						// Wait for network idle (no new requests for 500ms)
						chromedp.Func(func(ctx context.Context, t *chromedp.Target) error {
							const waitScript = `new Promise(resolve => {
								let timer;
								const check = () => {
									timer = setTimeout(() => {
										if (document.readyState === 'complete') {
											resolve(true);
										} else {
											check();
										}
									}, 500);
								};
								// Also observe for new resource loads via PerformanceObserver
								let lastActivity = Date.now();
								try {
									const observer = new PerformanceObserver(() => { lastActivity = Date.now(); });
									observer.observe({entryTypes: ['resource']});
									const poll = () => {
										if (Date.now() - lastActivity > 500) {
											observer.disconnect();
											resolve(true);
										} else {
											setTimeout(poll, 200);
										}
									};
									// Start polling after initial wait
									setTimeout(poll, 500);
								} catch(e) {
									// Fallback: just wait a fixed time
									setTimeout(() => resolve(true), 1000);
								}
							})`
							_, err := chromedp.Evaluate[bool](waitScript, chromedp.EvalAwaitPromise)(ctx, t)
							return err
						}),
					)
				}

				// Build evaluate actions for all scripts
				var evalOpts []chromedp.EvaluateOption
				if awaitPromise {
					evalOpts = append(evalOpts, chromedp.EvalAwaitPromise)
				}
				for i, jsCode := range jsScripts {
					idx := i
					code := jsCode
					tasks = append(tasks, chromedp.Func(func(ctx context.Context, t *chromedp.Target) error {
						res, err := chromedp.Evaluate[*runtime.RemoteObject](code, evalOpts...)(ctx, t)
						if err != nil {
							return err
						}
						scriptResults[idx] = res
						return nil
					}))
				}

				if err := chromedp.Do(browserCtx, tasks...); err != nil {
					// Provide improved error messages with context
					for scriptIdx, jsCode := range jsScripts {
						errorMsg := fmt.Sprintf("script %d: ", scriptIdx+1)
						if strings.Contains(err.Error(), "SyntaxError") {
							if strings.Contains(jsCode, ":contains(") {
								exitWithError(ExitGeneralError, ErrorTypeJavaScript, "%sJavaScript Syntax Error: :contains() is not valid CSS. Use Array.from(document.querySelectorAll('button')).filter(btn => btn.textContent.includes('text')) instead.\nOriginal error: %v", errorMsg, err)
							} else {
								exitWithError(ExitGeneralError, ErrorTypeJavaScript, "%sJavaScript Syntax Error in code '%s': %v", errorMsg, jsCode, err)
							}
						} else if strings.Contains(err.Error(), "not a valid selector") {
							exitWithError(ExitGeneralError, ErrorTypeJavaScript, "%sInvalid CSS Selector: Use standard CSS selectors or JavaScript filtering methods.\nOriginal error: %v", errorMsg, err)
						}
					}
					// If we couldn't identify which script failed, report the first one
					exitWithError(ExitGeneralError, ErrorTypeJavaScript, "Failed to execute JavaScript scripts: %v", err)
				}

				// Extract result values from all scripts
				for i, result := range scriptResults {
					var resultValue interface{}
					if result != nil && result.Value != nil {
						// Try to parse JSON values for proper type preservation
						var val interface{}
						if err := json.Unmarshal(result.Value, &val); err == nil {
							resultValue = val
						} else {
							resultValue = string(result.Value)
						}
					} else {
						resultValue = nil
					}
					results[i] = resultValue
				}

				// Output results based on format
				if len(jsScripts) > 0 {
					if outputFormat == "json" {
						jsonData, err := json.MarshalIndent(results, "", "  ")
						if err != nil {
							exitWithError(ExitGeneralError, ErrorTypeGeneral, "Failed to marshal script results to JSON: %v", err)
						}
						fmt.Println(string(jsonData))
					} else {
						// Default text format: stdout is only result values.
						fmt.Fprintf(os.Stderr, "Executed %d JavaScript script(s) in new Chrome instance\n", len(jsScripts))
						printTextJSResults(results)
					}
				}

				// Take screenshot if requested via -screenshot flag (local Chrome path)
				if screenshotRequested {
					if err := handleScreenshotCommand(browserCtx, screenshotSelector, outputFormat); err != nil {
						exitWithError(ExitGeneralError, ErrorTypeGeneral, "Screenshot failed: %v", err)
					}
				}

				// Save HAR file if recording and exit
				if harFile != "" {
					if harMode == "enhanced" && enhancedRecorder != nil {
						if err := enhancedRecorder.WriteHAR(harFile); err != nil {
							log.Printf("Failed to save HAR file: %v", err)
						} else {
							fmt.Printf("HAR file saved to: %s\n", harFile)
							// Get entry count from HAR
							har, _ := enhancedRecorder.HAR()
							if har != nil {
								fmt.Printf("Recorded %d network requests\n", len(har.Log.Entries))
							}
						}
					} else if recorder != nil {
						if err := recorder.SaveHAR(harFile); err != nil {
							log.Printf("Failed to save HAR file: %v", err)
						} else {
							fmt.Printf("HAR file saved to: %s\n", harFile)
							fmt.Printf("Recorded %d network requests\n", len(recorder.GetEntries()))
						}
					}
				}

				return
			}

			// If HAR capture without JS and NOT in shell mode, navigate and wait for user interaction
			if (harFile != "" || harlStream) && !shell {
				// Navigate only after network monitoring is active.
				// This ensures we capture all network events including the initial page request
				if verbose {
					log.Printf("Network monitoring is active, proceeding with navigation...")
				}

				if err := chromedp.Do(browserCtx, chromedp.Navigate(url)); err != nil {
					exitWithError(ExitNavigationError, ErrorTypeNavigation, "Failed to navigate to %s: %v", url, err)
				}

				fmt.Printf("Chrome launched and connected to %s\n", url)
				fmt.Println("Press Ctrl+C to stop recording and save HAR file...")

				// Wait for signal or timeout
				select {
				case <-ctx.Done():
					if verbose {
						log.Println("Context cancelled...")
					}
				case <-sigChan:
					if verbose {
						log.Println("Signal received...")
					}
				}

				// Save HAR file
				if harMode == "enhanced" && enhancedRecorder != nil {
					if err := enhancedRecorder.WriteHAR(harFile); err != nil {
						log.Printf("Failed to save HAR file: %v", err)
					} else {
						fmt.Printf("HAR file saved to: %s\n", harFile)
						har, _ := enhancedRecorder.HAR()
						if har != nil {
							fmt.Printf("Recorded %d network requests\n", len(har.Log.Entries))
						}
					}
				} else if recorder != nil {
					if err := recorder.SaveHAR(harFile); err != nil {
						log.Printf("Failed to save HAR file: %v", err)
					} else {
						fmt.Printf("HAR file saved to: %s\n", harFile)
						fmt.Printf("Recorded %d network requests\n", len(recorder.GetEntries()))
					}
				}

				return
			}

			// Navigate to the requested URL. For attach-mode (--remote-host),
			// skip navigation when --url was not given so we don't clobber
			// the existing target.
			if url != "about:blank" {
				if err := chromedp.Do(browserCtx, chromedp.Navigate(url)); err != nil {
					exitWithError(ExitBrowserError, ErrorTypeBrowser, "Error launching Chrome: %v", err)
				}
			}
		}
		defer browserCancel()

		// Set up source capture if requested. sourceCollector is hoisted to
		// the enclosing scope so the `tab` shell command can re-attach the
		// listener to the new target's session (chromedp listeners are bound
		// to a specific target session, so a tab switch leaves the original
		// listener stranded).
		var sourceCollector *sources.Collector
		if saveSources {
			sourcesDir := outputDir
			if sourcesDir == "" {
				sourcesDir = "."
			}
			sc := sources.New(sourcesDir, verbose)
			// Register the listener on browserCtx (long-lived) BEFORE
			// calling sc.Enable, so the initial scriptParsed burst that
			// Debugger.enable triggers is delivered. Registering it on
			// the chromedp.Func callback's ctx (which is canceled when the action
			// returns) would leave the listener immediately stale.
			_ = chromedp.Listen(browserCtx, sc.Listener(browserCtx))
			if err := chromedp.Do(browserCtx, chromedp.Func(func(ctx context.Context, _ *chromedp.Target) error {
				return sc.Enable(ctx)
			})); err != nil {
				log.Printf("Warning: failed to enable source capture in %s: %v", sourcesDir, err)
			} else {
				sourceCollector = sc
				defer func() {
					sc.Close() // drain background goroutine
					if err := chromedp.Do(browserCtx, chromedp.Func(func(ctx context.Context, _ *chromedp.Target) error {
						return sc.CaptureAll(ctx)
					})); err != nil && verbose {
						log.Printf("Warning: source capture errors: %v", err)
					}
					if err := sc.WriteToDisk(); err != nil {
						log.Printf("Warning: failed to write sources to %s: %v", sc.OutputDir(), err)
					}
				}()
			}
		}

		// Start console monitoring if requested
		if monitorConsole {
			startConsoleMonitor(browserCtx, verbose, consoleStacks)
			if verbose {
				log.Println("Console monitoring enabled")
			}
		}

		// Determine if we should run interactive shell mode
		// Enter shell if: --shell flag explicitly set, OR (no JS scripts AND no HAR file AND no HARL streaming)
		// Note: --harl streaming implies interactive browsing, so we should run shell
		shouldRunShell := shell || harlStream || (len(jsScripts) == 0 && harFile == "")

		if !shouldRunShell {
			// Direct execution mode already handled above
			return
		}

		// Interactive loop
		fmt.Println("Connected to Chrome. Type commands or 'help' for assistance.")
		fmt.Println("Examples: 'goto https://example.com', 'title', 'screenshot'")
		fmt.Println("Type 'exit' or press Ctrl+C to quit")

		scanner := bufio.NewScanner(os.Stdin)
		var contextStack []string
		var shellHistory []string

		// Create a channel to signal when scanner input is ready
		inputChan := make(chan string)
		go func() {
			for scanner.Scan() {
				inputChan <- scanner.Text()
			}
			close(inputChan)
		}()

		for {
			fmt.Print("cdp> ")

			// Wait for either input or context cancellation
			select {
			case <-ctx.Done():
				// Context was canceled (Ctrl+C)
				fmt.Println()
				goto cleanup
			case text, ok := <-inputChan:
				if !ok {
					// Scanner closed (EOF)
					goto cleanup
				}

				line := strings.TrimSpace(text)
				if line == "" {
					continue
				}

				if line == "exit" || line == "quit" {
					goto cleanup
				}

				// Handle 'hup' command - detach from browser without closing it
				if line == "hup" {
					// Get target info for reconnection.
					// Use debugPort if we launched the browser, otherwise fall back to
					// remotePort (the port of the browser we connected to via discovery).
					c := chromedp.FromContext(browserCtx)
					var targetID string
					var port int = debugPort
					if c != nil && c.Target != nil {
						targetID = string(c.Target.TargetID)
					}
					if port == 0 {
						port = remotePort
					}

					fmt.Println("\nDetaching from browser (browser will remain open)")
					fmt.Println("\nTo reconnect to this session:")
					if targetID != "" {
						fmt.Printf("  cdp --remote-port=%d --tab=%s\n", port, targetID)
					} else {
						fmt.Printf("  cdp --remote-port=%d\n", port)
					}
					fmt.Println("\nTo list available tabs:")
					fmt.Printf("  cdp --remote-port=%d --list-tabs\n", port)

					// Cancel only the cdp context, not the browser
					// Use os.Exit to avoid cleanup that would close the browser
					os.Exit(0)
				}

				if line == "help" {
					printHelp()
					continue
				}

				if line == "help aliases" {
					printAliases()
					continue
				}

				// Handle special commands
				parts := strings.SplitN(line, " ", 2)
				cmd := parts[0]

				// Handle console monitoring toggle
				if cmd == "console" {
					if !monitorConsole {
						monitorConsole = true
						startConsoleMonitor(browserCtx, verbose, consoleStacks)
						fmt.Println("Console monitoring enabled (errors, warnings, and logs will appear)")
					} else {
						fmt.Println("Console monitoring is already active")
					}
					continue
				}

				// Handle screenshot command
				if cmd == "screenshot" {
					args := ""
					if len(parts) > 1 {
						args = parts[1]
					}
					if err := handleScreenshotCommand(browserCtx, args, outputFormat); err != nil {
						fmt.Printf("Error: %v\n", err)
					}
					continue
				}

				// Handle sources command
				if cmd == "sources" {
					if err := handleSourcesCommand(browserCtx, parts); err != nil {
						fmt.Printf("Error: %v\n", err)
					}
					continue
				}

				// Handle jsfile command - execute JavaScript from a file
				if cmd == "jsfile" {
					if len(parts) < 2 {
						fmt.Println("Usage: jsfile <path>")
						continue
					}
					filePath := strings.TrimSpace(parts[1])
					scriptBytes, err := os.ReadFile(filePath)
					if err != nil {
						fmt.Printf("Error reading file: %v\n", err)
						continue
					}
					script := string(scriptBytes)
					result, err := chromedp.Run(browserCtx, chromedp.Evaluate[any](script))
					if err != nil {
						fmt.Printf("Error: %v\n", err)
						continue
					}
					if result != nil {
						resultJSON, _ := json.MarshalIndent(result, "", "  ")
						fmt.Printf("Result: %s\n", resultJSON)
					}
					continue
				}

				// Handle annotation commands if enhanced recorder is active
				if enhancedRecorder != nil {
					switch cmd {
					case "note":
						if len(parts) < 2 {
							fmt.Println("Usage: note <description>")
							continue
						}
						if verbose {
							fmt.Printf("\033[90m[verbose] Adding note annotation...\033[0m\n")
						}
						if err := enhancedRecorder.AddNote(browserCtx, parts[1]); err != nil {
							fmt.Printf("Error adding note: %v\n", err)
							if verbose {
								fmt.Printf("\033[90m[verbose] Note addition failed: %v\033[0m\n", err)
							}
						} else {
							fmt.Printf("✓ Note added: %s\n", parts[1])
							if verbose {
								fmt.Printf("\033[90m[verbose] Note annotation completed successfully\033[0m\n")
							}
						}
						continue
					case "screenshot":
						description := "Screenshot"
						if len(parts) >= 2 {
							description = parts[1]
						}
						if verbose {
							fmt.Printf("\033[90m[verbose] Capturing screenshot annotation...\033[0m\n")
						}
						if err := enhancedRecorder.AddScreenshot(browserCtx, description); err != nil {
							fmt.Printf("Error capturing screenshot: %v\n", err)
							if verbose {
								fmt.Printf("\033[90m[verbose] Screenshot capture failed: %v\033[0m\n", err)
							}
						} else {
							fmt.Printf("✓ Screenshot captured: %s\n", description)
							if verbose {
								fmt.Printf("\033[90m[verbose] Screenshot annotation completed successfully\033[0m\n")
							}
						}
						continue
					case "dom":
						description := "DOM Snapshot"
						if len(parts) >= 2 {
							description = parts[1]
						}
						if verbose {
							fmt.Printf("\033[90m[verbose] Capturing DOM snapshot annotation...\033[0m\n")
						}
						if err := enhancedRecorder.AddDOMSnapshot(browserCtx, description); err != nil {
							fmt.Printf("Error capturing DOM: %v\n", err)
							if verbose {
								fmt.Printf("\033[90m[verbose] DOM capture failed: %v\033[0m\n", err)
							}
						} else {
							fmt.Printf("✓ DOM snapshot captured: %s\n", description)
							if verbose {
								fmt.Printf("\033[90m[verbose] DOM snapshot annotation completed successfully\033[0m\n")
							}
						}
						continue
					}
				}

				// Track history
				shellHistory = append(shellHistory, line)

				// Handle history command
				if cmd == "history" || cmd == "hist" {
					for i, h := range shellHistory {
						fmt.Printf("  %d  %s\n", i+1, h)
					}
					continue
				}

				// Handle context command - show current output directory context
				if cmd == "context" {
					if outputDir == "" {
						fmt.Println("No --output-dir configured")
					} else {
						dir := outputDir
						if len(contextStack) > 0 {
							dir = filepath.Join(outputDir, filepath.Join(contextStack...))
						}
						fmt.Printf("Output directory: %s\n", dir)
						if len(contextStack) > 0 {
							fmt.Printf("Context stack: %s\n", strings.Join(contextStack, " > "))
						}
					}
					continue
				}

				// Handle push-context command
				if cmd == "push-context" || cmd == "push" {
					if len(parts) < 2 {
						fmt.Println("Usage: push-context <name>")
						continue
					}
					if outputDir == "" {
						fmt.Println("No --output-dir configured; context has no effect on output")
					}
					name := strings.TrimSpace(parts[1])
					if err := validPathSegment("context name", name); err != nil {
						fmt.Printf("Error: %v\n", err)
						continue
					}
					contextStack = append(contextStack, name)
					dir := filepath.Join(outputDir, filepath.Join(contextStack...))
					if outputDir != "" {
						if err := os.MkdirAll(dir, 0755); err != nil {
							fmt.Printf("Error creating context dir: %v\n", err)
							contextStack = contextStack[:len(contextStack)-1]
							continue
						}
						// Redirect recorder output to the new context directory
						if enhancedRecorder != nil {
							enhancedRecorder.SetOutputDir(dir)
						}
					}
					fmt.Printf("Pushed context: %s\n", name)
					fmt.Printf("Output directory: %s\n", dir)
					continue
				}

				// Handle pop-context command
				if cmd == "pop-context" || cmd == "pop" {
					if len(contextStack) == 0 {
						fmt.Println("Context stack is empty")
						continue
					}
					popped := contextStack[len(contextStack)-1]
					contextStack = contextStack[:len(contextStack)-1]
					dir := outputDir
					if len(contextStack) > 0 {
						dir = filepath.Join(outputDir, filepath.Join(contextStack...))
					}
					// Redirect recorder output back
					if enhancedRecorder != nil && outputDir != "" {
						enhancedRecorder.SetOutputDir(dir)
					}
					fmt.Printf("Popped context: %s\n", popped)
					fmt.Printf("Output directory: %s\n", dir)
					continue
				}

				// Handle tabs command - list browser tabs
				if cmd == "tabs" || cmd == "lt" {
					targets, err := chromedp.Targets(browserCtx)
					if err != nil {
						fmt.Printf("Error listing tabs: %v\n", err)
						continue
					}
					for i, t := range targets {
						if t.Type == "page" {
							marker := " "
							if t.TargetID == chromedp.FromContext(browserCtx).Target.TargetID {
								marker = "*"
							}
							fmt.Printf("%s [%d] %s - %s\n", marker, i, t.Title, t.URL)
						}
					}
					continue
				}

				// Handle newtab command
				if cmd == "newtab" || cmd == "nt" {
					url := "about:blank"
					if len(parts) > 1 {
						url = strings.TrimSpace(parts[1])
					}
					newCtx, _ := chromedp.NewContext(browserCtx)
					if err := chromedp.Do(newCtx, chromedp.Navigate(url)); err != nil {
						fmt.Printf("Error creating tab: %v\n", err)
					} else {
						browserCtx = newCtx
						fmt.Printf("New tab: %s\n", url)
					}
					continue
				}

				// Handle tab switch command
				if cmd == "tab" || cmd == "t" {
					if len(parts) < 2 {
						fmt.Println("Usage: tab <number|title-substring>")
						continue
					}
					selector := strings.TrimSpace(parts[1])
					targets, err := chromedp.Targets(browserCtx)
					if err != nil {
						fmt.Printf("Error listing tabs: %v\n", err)
						continue
					}
					var pages []*target.Info
					for _, t := range targets {
						if t.Type == "page" {
							pages = append(pages, t)
						}
					}
					var found *target.Info
					if idx, err := strconv.Atoi(selector); err == nil && idx >= 0 && idx < len(pages) {
						found = pages[idx]
					} else {
						for _, p := range pages {
							if strings.Contains(strings.ToLower(p.Title), strings.ToLower(selector)) ||
								strings.Contains(strings.ToLower(p.URL), strings.ToLower(selector)) {
								found = p
								break
							}
						}
					}
					if found == nil {
						fmt.Printf("No tab matching '%s'\n", selector)
					} else {
						newCtx, _ := chromedp.NewContext(browserCtx, chromedp.WithTargetID(found.TargetID), chromedp.WithDetachOnCancel())
						if err := chromedp.Do(newCtx); err != nil {
							fmt.Printf("Error switching to tab: %v\n", err)
						} else {
							browserCtx = newCtx
							fmt.Printf("Switched to: %s - %s\n", found.Title, found.URL)
							// Rebind source-capture listener to the new
							// target session and re-enable Debugger/CSS so
							// the new target's already-parsed scripts
							// replay onto our handler. Without this the
							// listener is stranded on the previous
							// target's session and tab N capture is silent.
							if sourceCollector != nil {
								_ = chromedp.Listen(newCtx, sourceCollector.Listener(newCtx))
								if err := sourceCollector.AttachToTarget(newCtx); err != nil && verbose {
									log.Printf("Warning: source capture re-attach: %v", err)
								}
							}
						}
					}
					continue
				}

				// Process command or alias
				var cmdToRun string

				if alias, ok := aliases[cmd]; ok {
					// It's an alias
					cmdToRun = alias

					// Check if it has parameters
					if strings.Contains(alias, "$1") && len(parts) > 1 {
						cmdToRun = strings.ReplaceAll(cmdToRun, "$1", parts[1])
					}

					fmt.Printf("Alias: %s\n", cmdToRun)
				} else {
					// Raw CDP command
					cmdToRun = line
				}

				// Execute command with enhanced page if available
				if enhancedPage != nil && strings.HasPrefix(cmdToRun, "@") {
					// Execute enhanced command
					if err := executeEnhancedCommand(enhancedPage, strings.TrimPrefix(cmdToRun, "@")); err != nil {
						fmt.Printf("Error: %v\n", err)
					}
				} else {
					// Execute standard CDP command
					if err := executeCommand(browserCtx, cmdToRun); err != nil {
						fmt.Printf("Error: %v\n", err)
					}
				}
			}
		}

	cleanup:

		if err := scanner.Err(); err != nil {
			exitWithError(ExitGeneralError, ErrorTypeGeneral, "Error reading input: %v", err)
		}

		// Save HAR file if recording was enabled
		if harFile != "" {
			if harMode == "enhanced" && enhancedRecorder != nil {
				if err := enhancedRecorder.WriteHAR(harFile); err != nil {
					log.Printf("Failed to save HAR file: %v", err)
				} else {
					fmt.Printf("HAR file saved to: %s\n", harFile)
					har, _ := enhancedRecorder.HAR()
					if har != nil {
						fmt.Printf("Recorded %d network requests\n", len(har.Log.Entries))
					}
				}
			} else if recorder != nil {
				if err := recorder.SaveHAR(harFile); err != nil {
					log.Printf("Failed to save HAR file: %v", err)
				} else {
					fmt.Printf("HAR file saved to: %s\n", harFile)
					fmt.Printf("Recorded %d network requests\n", len(recorder.GetEntries()))
				}
			}
		}

		fmt.Println("Exiting...")
	}
}

func executeCommand(ctx context.Context, command string) error {
	method, params, err := parseRawCDPCommand(command)
	if err != nil {
		return err
	}
	result, err := runRawCDP(ctx, method, params, "target")
	if err != nil {
		return err
	}
	data, err := json.MarshalIndent(result, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal CDP result: %w", err)
	}
	fmt.Println(string(data))
	return nil
}

func handleSourcesCommand(ctx context.Context, parts []string) error {
	// Parse flags
	saveDir := ""
	filterType := ""
	getURL := ""

	if len(parts) > 1 {
		args := strings.Fields(parts[1])
		for i := 0; i < len(args); i++ {
			switch args[i] {
			case "--save":
				if i+1 < len(args) {
					saveDir = args[i+1]
					i++
				}
			case "--type":
				if i+1 < len(args) {
					filterType = args[i+1]
					i++
				}
			case "--get":
				if i+1 < len(args) {
					getURL = args[i+1]
					i++
				}
			}
		}
	}

	// Use JavaScript to get all scripts and stylesheets from the DOM
	sourcesJS, err := chromedp.Run(ctx, chromedp.Evaluate[string](`
		(() => {
			const sources = [];

			// Get all script tags
			document.querySelectorAll('script[src]').forEach(script => {
				sources.push({
					type: 'JavaScript',
					url: script.src,
					inline: false,
					content: null
				});
			});

			// Get inline scripts (with content)
			document.querySelectorAll('script:not([src])').forEach((script, i) => {
				if (script.textContent.trim()) {
					sources.push({
						type: 'JavaScript',
						url: 'inline-script-' + i,
						inline: true,
						size: script.textContent.length,
						content: script.textContent
					});
				}
			});

			// Get all stylesheets
			document.querySelectorAll('link[rel="stylesheet"]').forEach(link => {
				sources.push({
					type: 'CSS',
					url: link.href,
					inline: false,
					content: null
				});
			});

			// Get inline styles (with content)
			document.querySelectorAll('style').forEach((style, i) => {
				if (style.textContent.trim()) {
					sources.push({
						type: 'CSS',
						url: 'inline-style-' + i,
						inline: true,
						size: style.textContent.length,
						content: style.textContent
					});
				}
			});

			return JSON.stringify(sources, null, 2);
		})()
	`))

	if err != nil {
		return fmt.Errorf("getting sources: %w", err)
	}

	var sources []struct {
		Type    string  `json:"type"`
		URL     string  `json:"url"`
		Inline  bool    `json:"inline"`
		Size    int     `json:"size"`
		Content *string `json:"content"` // Pointer to handle null
	}

	if err := json.Unmarshal([]byte(sourcesJS), &sources); err != nil {
		return fmt.Errorf("parsing sources: %w", err)
	}

	// Apply type filter if specified
	if filterType != "" {
		filtered := sources[:0]
		for _, src := range sources {
			match := false
			switch strings.ToLower(filterType) {
			case "js", "javascript":
				match = src.Type == "JavaScript"
			case "css":
				match = src.Type == "CSS"
			case "inline":
				match = src.Inline
			case "external":
				match = !src.Inline
			}
			if match {
				filtered = append(filtered, src)
			}
		}
		sources = filtered
	}

	// Handle --get flag for specific URL
	if getURL != "" {
		for _, src := range sources {
			if src.URL == getURL || strings.HasSuffix(src.URL, getURL) {
				if src.Inline && src.Content != nil {
					fmt.Printf("=== %s ===\n%s\n", src.URL, *src.Content)
				} else {
					fmt.Printf("Source URL: %s\n", src.URL)
					fmt.Println("Note: External sources need --save to fetch content")
				}
				return nil
			}
		}
		return fmt.Errorf("source not found: %s", getURL)
	}

	// Display sources
	fmt.Printf("\nFound %d sources", len(sources))
	if filterType != "" {
		fmt.Printf(" (filtered by: %s)", filterType)
	}
	fmt.Println(":")
	fmt.Println(strings.Repeat("─", 80))

	jsCount, cssCount := 0, 0
	for _, src := range sources {
		prefix := "  "
		if src.Type == "JavaScript" {
			prefix = "  [JS]  "
			jsCount++
		} else if src.Type == "CSS" {
			prefix = "  [CSS] "
			cssCount++
		}

		if src.Inline {
			fmt.Printf("%s%s (%d bytes, inline)\n", prefix, src.URL, src.Size)
		} else {
			fmt.Printf("%s%s\n", prefix, src.URL)
		}
	}

	fmt.Println(strings.Repeat("─", 80))
	fmt.Printf("Total: %d JavaScript, %d CSS\n", jsCount, cssCount)

	// Handle --save flag
	if saveDir != "" {
		fmt.Printf("\nSaving sources to %s...\n", saveDir)

		// Create directory
		if err := os.MkdirAll(saveDir, 0755); err != nil {
			return fmt.Errorf("creating directory: %w", err)
		}

		saved := 0
		for i, src := range sources {
			var filename string
			var content string

			if src.Inline {
				// Save inline content directly
				if src.Content == nil {
					continue
				}
				content = *src.Content
				ext := ".js"
				if src.Type == "CSS" {
					ext = ".css"
				}
				filename = fmt.Sprintf("%s/%s%s", saveDir, src.URL, ext)
			} else {
				// External sources are not fetched; report the URL and skip.
				fmt.Printf("  [%d/%d] Skipping external source: %s (use curl or wget to fetch)\n", i+1, len(sources), src.URL)
				continue
			}

			// Write file
			if err := os.WriteFile(filename, []byte(content), 0644); err != nil {
				fmt.Printf("  Error saving %s: %v\n", filename, err)
				continue
			}

			fmt.Printf("  ✓ Saved %s (%d bytes)\n", filename, len(content))
			saved++
		}

		fmt.Printf("\nSaved %d inline sources to %s\n", saved, saveDir)
		if saved < len(sources) {
			fmt.Println("\nNote: External sources were not fetched. To save them:")
			fmt.Println("  1. List external URLs: sources --type external")
			fmt.Println("  2. Use wget/curl to download them")
		}
	} else {
		fmt.Println("\nOptions:")
		fmt.Println("  sources --save /tmp/sources    - Save all inline sources")
		fmt.Println("  sources --type js              - Filter by type (js, css, inline, external)")
		fmt.Println("  sources --get <url>            - Display specific source content")
	}

	return nil
}

// consoleListener returns a chromedp event handler that prints console
// messages and exceptions to stderr. When showStacks is false, exceptions
// are rendered as a compact single line.
func consoleListener(verbose, showStacks bool) func(interface{}) {
	return func(ev interface{}) {
		switch ev := ev.(type) {
		case *runtime.EventConsoleAPICalled:
			var args []string
			for _, arg := range ev.Args {
				if arg.Value != nil {
					var val interface{}
					if err := json.Unmarshal(arg.Value, &val); err == nil {
						args = append(args, fmt.Sprintf("%v", val))
					} else {
						args = append(args, string(arg.Value))
					}
				} else if arg.Description != "" {
					args = append(args, arg.Description)
				} else if arg.ClassName != "" {
					args = append(args, arg.ClassName)
				}
			}
			msg := strings.Join(args, " ")
			switch ev.Type {
			case runtime.ConsoleAPICalledTypeError:
				fmt.Fprintf(os.Stderr, "\033[31m[console.error]\033[0m %s\n", msg)
			case runtime.ConsoleAPICalledTypeWarning:
				fmt.Fprintf(os.Stderr, "\033[33m[console.warn]\033[0m %s\n", msg)
			case runtime.ConsoleAPICalledTypeDebug:
				if verbose {
					fmt.Fprintf(os.Stderr, "\033[90m[console.debug]\033[0m %s\n", msg)
				}
			case runtime.ConsoleAPICalledTypeInfo:
				fmt.Fprintf(os.Stderr, "\033[34m[console.info]\033[0m %s\n", msg)
			default:
				fmt.Fprintf(os.Stderr, "[console.log] %s\n", msg)
			}

		case *runtime.EventExceptionThrown:
			details := ev.ExceptionDetails
			if showStacks {
				fmt.Fprintf(os.Stderr, "\033[31m[exception]\033[0m %s\n", details.Text)
				if details.Exception != nil && details.Exception.Description != "" {
					fmt.Fprintf(os.Stderr, "  %s\n", details.Exception.Description)
				}
				if details.StackTrace != nil {
					for _, frame := range details.StackTrace.CallFrames {
						name := frame.FunctionName
						if name == "" {
							name = "(anonymous)"
						}
						fmt.Fprintf(os.Stderr, "    at %s (%s:%d:%d)\n",
							name, frame.URL, frame.LineNumber, frame.ColumnNumber)
					}
				}
			} else {
				msg := details.Text
				if details.Exception != nil && details.Exception.Description != "" {
					desc := details.Exception.Description
					if idx := strings.IndexByte(desc, '\n'); idx >= 0 {
						desc = desc[:idx]
					}
					msg = desc
				}
				loc := ""
				if details.StackTrace != nil && len(details.StackTrace.CallFrames) > 0 {
					f := details.StackTrace.CallFrames[0]
					source := f.URL
					if idx := strings.LastIndex(source, "/"); idx >= 0 {
						source = source[idx+1:]
					}
					loc = fmt.Sprintf(" (%s:%d:%d)", source, f.LineNumber, f.ColumnNumber)
				}
				fmt.Fprintf(os.Stderr, "\033[31m[exception]\033[0m %s%s\n", msg, loc)
			}
		}
	}
}

// handleScreenshotCommand captures a screenshot and saves it to a file or
// prints it as JSON. args has the form "[--json] [selector] [filename]".
func handleScreenshotCommand(ctx context.Context, args string, outputFormat string) error {
	fields := strings.Fields(args)
	jsonOutput := outputFormat == "json"
	selector := ""
	filename := ""

	for i := 0; i < len(fields); i++ {
		switch {
		case fields[i] == "--json":
			jsonOutput = true
		case selector == "" && strings.HasPrefix(fields[i], "-"):
			// skip unknown flags
		case selector == "":
			selector = fields[i]
		case filename == "":
			filename = fields[i]
		}
	}

	// "full" is a convenience alias for full-page
	if selector == "full" {
		selector = ""
	}

	var buf []byte
	var err error
	if selector != "" {
		// Element screenshot via CSS selector
		buf, err = chromedp.Run(ctx, chromedp.Screenshot(chromedp.CSS(selector)))
		if err != nil {
			return fmt.Errorf("screenshot selector %q: %w", selector, err)
		}
	} else {
		// Full-page screenshot
		buf, err = chromedp.Run(ctx, chromedp.FullScreenshot(100))
		if err != nil {
			return fmt.Errorf("full screenshot: %w", err)
		}
	}

	if jsonOutput {
		result := struct {
			Type      string `json:"type"`
			MediaType string `json:"media_type"`
			Data      string `json:"data"`
		}{
			Type:      "image",
			MediaType: "image/png",
			Data:      base64.StdEncoding.EncodeToString(buf),
		}
		enc := json.NewEncoder(os.Stdout)
		return enc.Encode(result)
	}

	// Save to file
	if filename == "" {
		if selector != "" {
			filename = fmt.Sprintf("screenshot-element-%d.png", time.Now().Unix())
		} else {
			filename = fmt.Sprintf("screenshot-%d.png", time.Now().Unix())
		}
	}
	if err := os.WriteFile(filename, buf, 0644); err != nil {
		return fmt.Errorf("saving screenshot: %w", err)
	}
	fmt.Printf("Screenshot saved to: %s (%d bytes)\n", filename, len(buf))
	return nil
}

// startConsoleMonitor enables the Runtime domain and installs a listener for
// console API calls and uncaught exceptions.
func startConsoleMonitor(ctx context.Context, verbose, showStacks bool) {
	_ = chromedp.Listen(ctx, consoleListener(verbose, showStacks))
	if _, err := chromedp.Call(ctx, runtime.Enable, cdp.Empty{}); err != nil {
		if verbose {
			log.Printf("Warning: failed to enable Runtime domain for console monitoring: %v", err)
		}
	}
}

func printHelp() {
	fmt.Println("\nCDP - Chrome DevTools Protocol CLI")
	fmt.Println("\nCommand format:")
	fmt.Println("  Domain.method {\"param\":\"value\"}")
	fmt.Println("  Examples:")
	fmt.Println("    Page.navigate {\"url\":\"https://example.com\"}")
	fmt.Println("    Runtime.evaluate {\"expression\":\"document.title\"}")

	fmt.Println("\nCommon commands:")
	fmt.Println("  Page.navigate     - Navigate to a URL")
	fmt.Println("  Page.reload       - Reload the current page")
	fmt.Println("  Runtime.evaluate  - Evaluate JavaScript")
	fmt.Println("  DOM.getDocument   - Get the DOM document")
	fmt.Println("  Network.getAllCookies - Get all cookies")

	fmt.Println("\nAliases:")
	fmt.Println("  goto <url>        - Navigate to URL")
	fmt.Println("  title             - Get page title")
	fmt.Println("  html              - Get page HTML")
	fmt.Println("  screenshot        - Take full-page screenshot")
	fmt.Println("  Type 'help aliases' for a full list")

	fmt.Println("\nScreenshots:")
	fmt.Println("  screenshot                    - Full-page screenshot saved to file")
	fmt.Println("  screenshot <selector>         - Element screenshot (CSS selector)")
	fmt.Println("  screenshot <selector> <file>  - Save element screenshot to specific file")
	fmt.Println("  screenshot --json             - Full-page screenshot as base64 JSON")
	fmt.Println("  screenshot --json <selector>  - Element screenshot as base64 JSON")
	fmt.Println("  Use -format=json flag for JSON output by default")

	fmt.Println("\nAnnotation commands (--har-mode=enhanced only):")
	fmt.Println("  note <text>       - Add a text annotation to HAR file")
	fmt.Println("  dom <desc>        - Capture DOM snapshot (optional description)")
	fmt.Println("  Annotations are saved in HAR file's _annotations field")

	fmt.Println("\nSource extraction:")
	fmt.Println("  sources                      - List all JavaScript and CSS sources")
	fmt.Println("  sources --save <dir>         - Save all inline sources to directory")
	fmt.Println("  sources --type js|css|inline - Filter by source type")
	fmt.Println("  sources --get <url>          - Display specific source content")

	fmt.Println("\nConsole monitoring:")
	fmt.Println("  console           - Enable console monitoring (show console.log/error/warn)")
	fmt.Println("  Use -console flag to enable from startup")

	fmt.Println("\nTab management:")
	fmt.Println("  tabs / lt         - List open browser tabs")
	fmt.Println("  newtab / nt [url] - Open a new tab (default: about:blank)")
	fmt.Println("  tab / t <n|text>  - Switch to tab by index or title/URL substring")

	fmt.Println("\nOutput context:")
	fmt.Println("  context           - Show current output directory")

	fmt.Println("\nFile commands:")
	fmt.Println("  jsfile <path>     - Execute JavaScript from a file")

	fmt.Println("\nSession commands:")
	fmt.Println("  help              - Show this help")
	fmt.Println("  help aliases      - List all alias commands")
	fmt.Println("  hup               - Detach from browser (leave browser running)")
	fmt.Println("  exit / quit       - Exit the program (closes launched browser unless --keep-open)")

	fmt.Println("\nExit Codes:")
	fmt.Println("  0 - Success")
	fmt.Println("  1 - General error")
	fmt.Println("  2 - Command line usage error")
	fmt.Println("  3 - Browser launch/connection failed")
	fmt.Println("  4 - Page navigation failed")
	fmt.Println("  5 - Operation timed out")
}

func executeEnhancedCommand(page *browser.Page, command string) error {
	parts := strings.Fields(command)
	if len(parts) == 0 {
		return errors.New("empty command")
	}

	cmdName := parts[0]
	args := parts[1:]

	if handler, ok := enhancedCommands[cmdName]; ok {
		return handler(page, args)
	}

	return fmt.Errorf("unknown enhanced command: %s", cmdName)
}

func printAliases() {
	fmt.Println("\nAvailable Aliases:")

	categories := map[string][]string{
		"Navigation":       {"goto", "reload"},
		"Page Info":        {"title", "url", "html", "cookies"},
		"Media":            {"screenshot", "pdf"},
		"Interaction":      {"click", "focus", "type"},
		"Device Emulation": {"mobile", "desktop"},
		"Debugging":        {"pause", "resume", "step", "next", "out"},
		"Performance":      {"metrics", "coverage_start", "coverage_take", "coverage_stop"},
	}

	for category, cmds := range categories {
		fmt.Printf("\n%s:\n", category)
		for _, cmd := range cmds {
			if strings.Contains(aliases[cmd], "$1") {
				// Command takes parameters
				fmt.Printf("  %-15s -> %s\n", cmd+" <param>", aliases[cmd])
			} else {
				fmt.Printf("  %-15s -> %s\n", cmd, aliases[cmd])
			}
		}
	}
}

// requiresEnhancedMode reports whether the command needs the enhanced launcher.
func requiresEnhancedMode(fullCapture, keepOpen bool, command string) bool {
	// Keep-open relies on the enhanced launcher, which owns its browser process
	// separately from chromedp and can detach without terminating it.
	return fullCapture || keepOpen || command != ""
}

// isNonBrowserCommand checks if a command can run without browser setup.
func isNonBrowserCommand(cmdName string) bool {
	nonBrowserCommands := map[string]bool{
		"help":   true,
		"h":      true,
		"?":      true,
		"list":   true,
		"ls":     true,
		"search": true,
		"find":   true,
		"quick":  true,
		"qr":     true,
		"ref":    true,
	}
	return nonBrowserCommands[cmdName]
}

// handleEnhancedMode runs command, or the interactive shell when command is
// empty, on a browser from setupChromeForEnhanced.
func handleEnhancedMode(command string, interactive bool, cfg fullCaptureConfig) {
	started := time.Now()
	registry := NewCommandRegistry()
	help := NewHelpSystem(registry)

	// If no command specified, show help and optionally enter interactive mode
	if command == "" {
		if interactive {
			// Set up Chrome context for interactive mode
			chromeCtx, chromeCancel, launched, err := setupChromeForEnhanced(context.Background(), cfg)
			if err != nil {
				exitWithError(ExitBrowserError, ErrorTypeBrowser, "Failed to setup Chrome: %v", err)
			}
			if cfg.Verbose {
				log.Printf("startup: browser ready after %v", time.Since(started))
			}
			cfg.Progress.begin("Preparing capture")

			// Ensure we have a page target attached (needed for CDP domain commands
			// like debugger.Enable used by source capture).
			if err := chromedp.Do(chromeCtx, chromedp.Evaluate[chromedp.Void]("1")); err != nil {
				exitWithError(ExitBrowserError, ErrorTypeBrowser, "Failed to attach to browser: %v", err)
			}
			if _, err := chromedp.Call(chromeCtx, page.Enable, page.EnableParams{}); err != nil {
				exitWithError(ExitBrowserError, ErrorTypeBrowser, "Failed to enable page events: %v", err)
			}

			// Wire source collector if --save-sources is enabled.
			// Must be set up before InteractiveMode so defers run in correct order
			// (capture sources before cancelling browser context).
			var sc *sources.Collector
			if cfg.SaveSources {
				sourcesDir := cfg.OutputDir
				if sourcesDir == "" {
					sourcesDir = "."
				}
				sc = sources.New(sourcesDir, cfg.Verbose)
				sc.SetGroupByPage(cfg.GroupByPage)
				if !cfg.NoScrub {
					sc.SetScrubber(scrub.New())
				}
				// Register the listener on chromeCtx (long-lived) BEFORE
				// calling sc.Enable, so the initial scriptParsed burst
				// that Debugger.enable triggers is delivered.
				_ = chromedp.Listen(chromeCtx, sc.Listener(chromeCtx))
				if err := sc.Enable(chromeCtx); err != nil {
					chromeCancel()
					exitWithError(ExitGeneralError, ErrorTypeGeneral,
						"enable source capture in %s: %v", sourcesDir, err)
				}
				if cfg.Verbose {
					log.Printf("startup: source capture ready after %v", time.Since(started))
				}
			}

			if !cfg.KeepOpen {
				defer chromeCancel()
			}

			// Set up HARL streaming (network recording) if requested.
			var enhancedRec *harrecorder.Recorder
			var attachTrafficCapture func(context.Context)
			if cfg.HarlStream {
				warnHARLStdout(cfg.OutputDir, cfg.HarlFile)
				recOpts := []harrecorder.Option{
					harrecorder.WithVerbose(cfg.Verbose),
					harrecorder.WithStreaming(true),
					harrecorder.WithOutputDir(cfg.OutputDir),
					harrecorder.WithMaxBodyBytes(cfg.MaxBodyBytes),
					harrecorder.WithGroupByPage(cfg.GroupByPage),
					harrecorder.WithWebRTCStreams(cfg.WebRTC),
				}
				recOpts = appendHARLOutputOptions(recOpts, cfg.OutputDir, cfg.HarlFile)
				if !cfg.NoScrub {
					recOpts = append(recOpts, harrecorder.WithScrubber(scrub.New()))
				}
				var err error
				enhancedRec, err = harrecorder.New(recOpts...)
				if err != nil {
					exitWithError(ExitGeneralError, ErrorTypeGeneral, "Failed to create recorder: %v", err)
				}

				// attachTrafficCapture wires the recorder's network/fetch
				// listeners and JS capture scripts onto a tab context. It runs
				// for the initial tab and again on every tab switch so full
				// capture follows `tab`/`newtab`.
				attachTrafficCapture = func(ctx context.Context) {
					// Enable page events so frameNavigated updates the capture
					// group when this tab navigates.
					if _, err := chromedp.Call(ctx, page.Enable, page.EnableParams{}); err != nil && cfg.Verbose {
						log.Printf("Warning: failed to enable page events: %v", err)
					}
					if _, err := chromedp.Call(ctx, network.Enable, network.EnableParams{}); err != nil {
						log.Printf("Warning: failed to enable network monitoring: %v", err)
						return
					}
					_ = chromedp.Listen(ctx, enhancedRec.HandleNetworkEvent(ctx))

					// Enable Fetch domain interception for response body capture.
					if _, err := chromedp.Call(ctx, fetch.Enable, fetch.EnableParams{
						Patterns: []*fetch.RequestPattern{
							{URLPattern: "*", RequestStage: fetch.RequestStageResponse},
						},
					}); err != nil {
						if cfg.Verbose {
							log.Printf("Warning: failed to enable Fetch domain: %v", err)
						}
					} else {
						_ = chromedp.Listen(ctx, enhancedRec.HandleFetchEvent(ctx))
					}

					// Inject JS capture scripts for gRPC-Web streaming and WebRTC.
					// The WebRTC shim is only injected when at least one WebRTC
					// stream is selected, so it does not patch RTCPeerConnection
					// on pages when capture is off.
					captureScripts := map[string]string{
						"fetch-capture": harrecorder.FetchCaptureScript,
					}
					if cfg.WebRTC.Any() {
						captureScripts["webrtc-capture"] = harrecorder.WebRTCCaptureScript
					}
					for name, script := range captureScripts {
						if _, err := chromedp.Call(ctx, page.AddScriptToEvaluateOnNewDocument, page.AddScriptToEvaluateOnNewDocumentParams{
							Source: script,
						}); err != nil {
							if cfg.Verbose {
								log.Printf("Warning: failed to inject %s script: %v", name, err)
							}
						}
					}

					// Route structured capture console messages to recorder.
					_ = chromedp.Listen(ctx, func(ev interface{}) {
						if ce, ok := ev.(*runtime.EventConsoleAPICalled); ok {
							enhancedRec.HandleConsoleCapture(ce)
						}
					})
				}

				attachTrafficCapture(chromeCtx)
				if cfg.Verbose {
					if cfg.OutputDir != "" {
						log.Printf("Streaming HAR entries as NDJSON to %s/{page-domain}/{hostname}.jsonl", cfg.OutputDir)
					} else if cfg.HarlFile == "-" {
						log.Println("Streaming HAR entries as NDJSON to stdout")
					} else {
						log.Printf("Streaming HAR entries as NDJSON to %s", cfg.HarlFile)
					}
				}
			}
			if cfg.Verbose {
				log.Printf("startup: recorder ready after %v", time.Since(started))
			}
			if cfg.Verbose {
				log.Printf("startup: REPL initialized after %v", time.Since(started))
			}

			// Start interactive mode with reconnection support
			if cfg.KeepOpen {
				// Leave the allocator and its child process alive after exit.
				chromeCancel = nil
				launched = false
			}
			im := NewInteractiveMode(chromeCtx, chromeCancel, launched, cfg, cfg.ToolsDir)
			if sc != nil {
				im.SetSourceCollector(sc)
			}
			if enhancedRec != nil {
				im.SetRecorder(enhancedRec, cfg.OutputDir)
				if attachTrafficCapture != nil {
					im.SetAttachRecorder(attachTrafficCapture)
				}
				// Drain queued HARL writes after the REPL has flushed sources,
				// but before any browser teardown or keep-open detachment.
				defer enhancedRec.Close()
			}
			cfg.Progress.ready()

			if err := im.Run(); err != nil {
				exitWithError(ExitGeneralError, ErrorTypeGeneral, "Interactive mode error: %v", err)
			}
		} else {
			help.ShowHelp(nil)
		}
		return
	}

	// Parse command first
	parts := strings.Fields(command)
	if len(parts) == 0 {
		fmt.Println("No command specified")
		return
	}

	cmdName := parts[0]
	args := parts[1:]

	if isRawCDPCommandName(cmdName) && cfg.RemoteHost != "" && cfg.RemotePort > 0 && cfg.TabID != "" {
		method, params, err := parseRawCDPCommand(command)
		if err != nil {
			exitWithError(ExitGeneralError, ErrorTypeGeneral, "Command failed: %v", err)
		}
		wsURL := fmt.Sprintf("ws://%s:%d/devtools/page/%s", cfg.RemoteHost, cfg.RemotePort, cfg.TabID)
		if cfg.Verbose {
			log.Printf("Executing raw CDP command against %s", wsURL)
		}
		fmt.Fprintf(os.Stderr, "Attached to running browser at %s:%d (target: %s)\n", cfg.RemoteHost, cfg.RemotePort, cfg.TabID)
		ctx, cancel := context.Background(), context.CancelFunc(func() {})
		if cfg.Timeout > 0 {
			ctx, cancel = context.WithTimeout(ctx, time.Duration(cfg.Timeout)*time.Second)
		}
		result, err := runRawCDPWebSocket(ctx, wsURL, method, params)
		cancel()
		if err != nil {
			exitWithError(ExitGeneralError, ErrorTypeGeneral, "Command failed: %v", err)
		}
		data, err := json.MarshalIndent(result, "", "  ")
		if err != nil {
			exitWithError(ExitGeneralError, ErrorTypeGeneral, "Command failed: marshal CDP result: %v", err)
		}
		fmt.Println(string(data))
		return
	}

	// Check if this is a non-browser command (help, list, search)
	if isNonBrowserCommand(cmdName) {
		// Execute without setting up browser
		if cmdName == "help" {
			if len(args) > 0 {
				help.ShowHelp(args)
			} else {
				help.ShowHelp(nil)
			}
		} else if cmdName == "list" || cmdName == "ls" {
			help.ListCommands()
		} else if cmdName == "search" || cmdName == "find" {
			if len(args) > 0 {
				help.SearchCommands(strings.Join(args, " "))
			} else {
				fmt.Println("Usage: search <term>")
			}
		} else if cmdName == "quick" || cmdName == "qr" || cmdName == "ref" {
			help.ShowQuickReference()
		}
		return
	}

	// Execute single command that requires browser
	chromeCtx, chromeCancel, _, err := setupChromeForEnhanced(context.Background(), cfg)
	if err != nil {
		exitWithError(ExitBrowserError, ErrorTypeBrowser, "Failed to setup Chrome: %v", err)
	}
	defer chromeCancel()

	if isRawCDPCommandName(cmdName) {
		if err := executeCommand(chromeCtx, command); err != nil {
			exitWithError(ExitGeneralError, ErrorTypeGeneral, "Command failed: %v", err)
		}
		return
	}

	// Check for special commands
	switch cmdName {
	case "help", "h":
		help.ShowHelp(args)
		return
	case "list":
		help.ListCommands()
		return
	case "search":
		if len(args) > 0 {
			help.SearchCommands(strings.Join(args, " "))
		} else {
			fmt.Println("Usage: search <term>")
		}
		return
	}

	// Execute command
	if cmd, found := registry.GetCommand(cmdName); found {
		if cfg.Verbose {
			fmt.Printf("Executing: %s %v\n", cmdName, args)
		}
		if err := cmd.Handler(chromeCtx, args); err != nil {
			exitWithError(ExitGeneralError, ErrorTypeGeneral, "Command failed: %v", err)
		}
	} else {
		completions := help.GetCompletions(cmdName)
		if len(completions) > 0 {
			fmt.Printf("Unknown command '%s'. Did you mean:\n", cmdName)
			for _, c := range completions {
				fmt.Printf("  • %s\n", c)
			}
		} else {
			fmt.Printf("Unknown command: %s\n", cmdName)
			fmt.Println("Use 'help' to see available commands")
		}
	}
}

// fullCaptureConfig holds configuration for full-capture mode browser setup.
type fullCaptureConfig struct {
	Verbose           bool
	Headless          bool
	ChromePath        string
	ShowChromeFlags   bool
	UseProfile        string
	CookieDomains     string
	DebugPort         int
	DebugPortExplicit bool // true when --debug-port was explicitly set
	ConnectExisting   bool // true when --connect-existing was set
	AutoDiscover      bool
	RemoteHost        string
	RemotePort        int
	TabID             string
	OutputDir         string
	ToolsDir          string
	SaveSources       bool
	NoScrub           bool
	APIPort           int
	LoadExtensions    string
	HarlStream        bool   // stream HAR entries as NDJSON
	HarlFile          string // file to stream NDJSON to (use "-" for stdout)
	MaxBodyBytes      int64
	NavigationTimeout int
	Timeout           int // seconds for a raw -command over a target websocket; 0 means none
	Progress          *startupProgress
	GroupByPage       bool
	WaitMode          string
	WebRTC            harrecorder.WebRTCStreams
	KeepOpen          bool
}

type startupProgress struct {
	w       io.Writer
	enabled bool
	styled  bool
}

func newStartupProgress(w io.Writer, enabled bool) *startupProgress {
	return &startupProgress{w: w, enabled: enabled, styled: enabled}
}

func (p *startupProgress) line(message string) {
	if p == nil || !p.enabled {
		return
	}
	if p.styled {
		fmt.Fprintf(p.w, "\x1b[2m  %s\x1b[0m\n", message)
		return
	}
	fmt.Fprintf(p.w, "  %s\n", message)
}

func (p *startupProgress) status(message string, final bool) {
	if p == nil || !p.enabled {
		return
	}
	if p.styled {
		if final {
			fmt.Fprintf(p.w, "\r\x1b[2m  %s\x1b[0m\x1b[K\n", message)
			return
		}
		fmt.Fprintf(p.w, "\r\x1b[2m  %s\x1b[0m\x1b[K", message)
		return
	}
	fmt.Fprintf(p.w, "  %s\n", message)
}

func (p *startupProgress) begin(phase string) {
	if p == nil || !p.enabled {
		return
	}
	p.line(phase + "...")
}

func (p *startupProgress) ready() {
	if p == nil || !p.enabled {
		return
	}
	p.line("Ready.")
}

func stderrIsTerminal() bool {
	info, err := os.Stderr.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice != 0
}

func prepareCaptureDirs(outputDir string, saveSources bool) error {
	if outputDir != "" {
		if err := os.MkdirAll(outputDir, 0755); err != nil {
			return fmt.Errorf("create output directory %q: %w", outputDir, err)
		}
	}
	if saveSources {
		sourcesDir := "_sources"
		if outputDir != "" {
			sourcesDir = filepath.Join(outputDir, "_sources")
		}
		if err := os.MkdirAll(sourcesDir, 0755); err != nil {
			return fmt.Errorf("create sources directory %q: %w", sourcesDir, err)
		}
	}
	return nil
}

// resolveDebugPort checks if the desired port is available. If it's in use
// by an existing Chrome DevTools endpoint, it returns that port (the caller
// will connect to it via the remote path). If it's in use by something else,
// it tries the next ports until it finds a free one.
func resolveDebugPort(ctx context.Context, port int, verbose bool) int {
	client := &http.Client{Timeout: 500 * time.Millisecond}
	for attempt := 0; attempt < 10; attempt++ {
		if err := ctx.Err(); err != nil {
			return 0
		}
		candidate := port + attempt
		ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", candidate))
		if err == nil {
			// Port is free.
			ln.Close()
			if attempt > 0 && verbose {
				log.Printf("Port %d in use, using %d instead", port, candidate)
			}
			return candidate
		}
		// Port is in use — check if it's a Chrome DevTools endpoint.
		req, err := http.NewRequestWithContext(ctx, http.MethodGet,
			fmt.Sprintf("http://127.0.0.1:%d/json/version", candidate), nil)
		if err != nil {
			continue
		}
		resp, err := client.Do(req)
		if err == nil {
			resp.Body.Close()
			if verbose {
				log.Printf("Port %d has an existing Chrome DevTools endpoint", candidate)
			}
			// Return original port; the caller's remote-connect logic will handle it.
			return candidate
		}
		if verbose {
			log.Printf("Port %d in use by non-Chrome process, trying %d", candidate, candidate+1)
		}
	}
	// All ports exhausted; fall back to auto-assign.
	if verbose {
		log.Printf("Ports %d-%d all in use, falling back to auto-assign", port, port+9)
	}
	return 0
}

// resolveLaunchDebugPort returns a port for a browser that this process will
// launch. Unlike resolveDebugPort, it never reuses an existing DevTools
// endpoint: doing so would make a new browser appear ready when the endpoint
// belongs to an older browser.
func resolveLaunchDebugPort(ctx context.Context, port int, verbose bool) int {
	start := port
	for attempt := 0; attempt < 10; attempt++ {
		if err := ctx.Err(); err != nil {
			return 0
		}
		candidate := port + attempt
		ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", candidate))
		if err != nil {
			if verbose {
				log.Printf("Port %d in use, trying %d", candidate, candidate+1)
			}
			continue
		}
		ln.Close()
		if attempt > 0 && verbose {
			log.Printf("Port %d in use, using %d instead", port, candidate)
		}
		return candidate
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0
	}
	port = ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	if verbose {
		log.Printf("Ports %d-%d in use, using auto-selected port %d", start, start+9, port)
	}
	return port
}

// setupChromeForEnhanced returns a browser context for the enhanced launcher.
// It connects to a running browser with a debug port when one is found, and
// otherwise launches a new non-headless browser. launched reports whether this
// process started the browser and so should stop it on exit.
func setupChromeForEnhanced(ctx context.Context, cfg fullCaptureConfig) (context.Context, context.CancelFunc, bool, error) {
	started := time.Now()
	verbose := cfg.Verbose
	selectedPath := cfg.ChromePath
	// In enhanced mode, debugPort 0 means "use the standard port" (not auto-assign),
	// because enhanced mode needs a known port for reconnection.
	debugPort := cfg.DebugPort
	if debugPort == 0 {
		debugPort = 9222
	}

	// When --connect-existing is used with an explicit --debug-port, connect
	// directly to that port instead of auto-discovering a different browser.
	var remoteHost string
	var remotePort int
	if cfg.RemoteHost != "" && cfg.RemotePort > 0 {
		remoteHost = cfg.RemoteHost
		remotePort = cfg.RemotePort
		if verbose {
			log.Printf("connecting directly to %s:%d", remoteHost, remotePort)
		}
	} else if cfg.ConnectExisting && cfg.DebugPortExplicit {
		remoteHost = "localhost"
		remotePort = debugPort
		if verbose {
			log.Printf("--connect-existing with explicit --debug-port %d: connecting directly", debugPort)
		}
	} else if shouldDiscoverBrowser(cfg) {
		cfg.Progress.begin("Discovering browser")
		// Auto-discover browser — prefer connecting to a running instance with debug port.
		// When a running browser is found, its actual debug port overrides debugPort above,
		// since we're connecting to it rather than launching a new one.
		// A requested profile always needs its own browser instance, so don't reuse
		// a running one in that case.
		candidates, err := discoverBrowsers(verbose)
		if verbose {
			log.Printf("startup: browser discovery took %v", time.Since(started))
		}
		if err == nil && len(candidates) > 0 {
			best := selectBestBrowser(candidates, verbose)
			if best != nil {
				if best.IsRunning && best.DebugPort > 0 && cfg.UseProfile == "" {
					remoteHost = "localhost"
					remotePort = best.DebugPort
				} else if best.Path != "" {
					selectedPath = best.Path
				}
			}
		}
	}

	// Connect to a running browser with a debug port if available.
	if remoteHost != "" && remotePort > 0 {
		cfg.Progress.begin("Connecting (CDP)")
		remoteURL := fmt.Sprintf("ws://%s:%d", remoteHost, remotePort)
		if verbose {
			log.Printf("Connecting to running browser at %s", remoteURL)
		}
		allocCtx, allocCancel := remote.NewAllocator(ctx, remoteURL)

		if cfg.TabID != "" {
			allocCancel()
			remoteURL = fmt.Sprintf("ws://%s:%d/devtools/page/%s", remoteHost, remotePort, cfg.TabID)
			if verbose {
				log.Printf("Connecting directly to target at %s", remoteURL)
			}
			allocCtx, allocCancel = remote.NewAllocator(ctx, remoteURL)
			browserCtx, browserCancel := chromedp.NewContext(allocCtx,
				chromedp.WithErrorf(filteredErrorf),
			)
			if err := chromedp.Do(browserCtx, chromedp.Evaluate[chromedp.Void]("1")); err != nil {
				browserCancel()
				allocCancel()
				return nil, nil, false, fmt.Errorf("attach to target %s at %s:%d: %w", cfg.TabID, remoteHost, remotePort, err)
			}
			fmt.Fprintf(os.Stderr, "Attached to running browser at %s:%d (target: %s)\n", remoteHost, remotePort, cfg.TabID)
			cancel := func() {
				browserCancel()
				allocCancel()
			}
			return browserCtx, cancel, false, nil
		}

		// First try creating a new target (works for Chrome/Brave).
		browserCtx, browserCancel := chromedp.NewContext(allocCtx,
			chromedp.WithErrorf(filteredErrorf),
		)

		// Verify the connection works using the browser context directly.
		// Do NOT use context.WithTimeout derived from a chromedp context,
		// as cancelling such a derived context kills the browser target.
		// Use a minimal Evaluate instead of Navigate("about:blank") because
		// Electron apps may not support navigating away from their app:// URL.
		if err := chromedp.Do(browserCtx, chromedp.Evaluate[chromedp.Void]("1")); err != nil {
			browserCancel()
			allocCancel()
			if verbose {
				log.Printf("Remote connection failed: %v, trying existing target", err)
			}

			// Electron apps don't support Target.createTarget. Find the first
			// page target via /json/list and attach to it directly.
			tabs, listErr := browser.ListTabs(remoteHost, remotePort)
			if listErr == nil && len(tabs) > 0 {
				// Prefer "page" type targets.
				var targetTab *browser.ChromeTab
				for i := range tabs {
					if tabs[i].Type == "page" {
						targetTab = &tabs[i]
						break
					}
				}
				if targetTab == nil {
					targetTab = &tabs[0]
				}
				if verbose {
					log.Printf("Attaching to existing target: %s (%s)", targetTab.Title, targetTab.ID)
				}

				allocCtx2, allocCancel2 := remote.NewAllocator(ctx, fmt.Sprintf("ws://%s:%d", remoteHost, remotePort))
				browserCtx2, browserCancel2 := chromedp.NewContext(allocCtx2,
					chromedp.WithErrorf(filteredErrorf),
					chromedp.WithTargetID(target.ID(targetTab.ID)),
					chromedp.WithDetachOnCancel(),
				)
				if err := chromedp.Do(browserCtx2, chromedp.Evaluate[chromedp.Void]("1")); err != nil {
					browserCancel2()
					allocCancel2()
					if verbose {
						log.Printf("Target attach also failed: %v, launching new browser", err)
					}
				} else {
					fmt.Fprintf(os.Stderr, "Attached to running browser at localhost:%d (target: %s)\n", remotePort, targetTab.Title)
					cancel := func() {
						browserCancel2()
						allocCancel2()
					}
					return browserCtx2, cancel, false, nil
				}
			} else if verbose {
				log.Printf("Failed to list targets: %v, launching new browser", listErr)
			}
		} else {
			fmt.Fprintf(os.Stderr, "Attached to running browser at %s:%d\n", remoteHost, remotePort)
			cancel := func() {
				browserCancel()
				allocCancel()
			}
			return browserCtx, cancel, false, nil
		}
	}

	// Set up profile if requested.
	var profileCleanup func()
	var userDataDir string
	if cfg.UseProfile != "" {
		pm, err := browserprofile.NewProfileManager(
			browserprofile.WithVerbose(verbose),
		)
		if err != nil {
			return nil, nil, false, fmt.Errorf("create profile manager: %w", err)
		}
		if err := pm.SetupWorkdir(); err != nil {
			return nil, nil, false, fmt.Errorf("set up profile working directory: %w", err)
		}

		var cookieDomains []string
		if cfg.CookieDomains != "" {
			cookieDomains = splitAndTrim(cfg.CookieDomains, ",")
		}

		// Check for Brave session isolation needs.
		sessionDetector := browser.NewSessionDetector(verbose)
		if sessionDetector.NeedsBraveSessionIsolation(ctx, selectedPath, true) {
			if err := pm.BraveSessionIsolation(cfg.UseProfile, cookieDomains); err != nil {
				pm.Cleanup()
				return nil, nil, false, fmt.Errorf(fmt.Sprintf("failed to create Brave isolated profile '%s'", cfg.UseProfile)+": %w", err)
			}
		} else {
			if err := pm.CopyProfile(cfg.UseProfile, cookieDomains); err != nil {
				pm.Cleanup()
				return nil, nil, false, fmt.Errorf(fmt.Sprintf("failed to copy profile '%s'", cfg.UseProfile)+": %w", err)
			}
		}

		userDataDir = pm.WorkDir()
		profileCleanup = func() { pm.Cleanup() }

		if len(cookieDomains) > 0 {
			fmt.Fprintf(os.Stderr, "Using profile '%s' (copy at %s) with cookies filtered for domains: %v\n", cfg.UseProfile, userDataDir, cookieDomains)
		} else {
			fmt.Fprintf(os.Stderr, "Using profile '%s' (copy at %s)\n", cfg.UseProfile, userDataDir)
		}
	}

	cfg.Progress.begin("Starting " + browserDisplayName(selectedPath))

	// A keep-open launch must own its debug endpoint. Reusing an existing
	// DevTools endpoint would attach to an unrelated browser instead.
	if cfg.KeepOpen {
		debugPort = resolveLaunchDebugPort(ctx, debugPort, verbose)
	} else {
		debugPort = resolveDebugPort(ctx, debugPort, verbose)
	}
	if verbose {
		log.Printf("startup: debug port resolution took %v", time.Since(started))
	}

	// Launch new browser instance with minimal flags to avoid triggering
	// automation detection. We skip chromedp.DefaultExecAllocatorOptions
	// which includes --enable-automation, --disable-extensions, etc.
	opts := []chromedp.ExecAllocatorOption{
		chromedp.NoFirstRun,
		chromedp.NoDefaultBrowserCheck,
		remote.WebSocket,
		chromedp.Flag("remote-debugging-port", fmt.Sprintf("%d", debugPort)),
		browser.EnableOptimizationGuideOnDeviceModel(),
		// Keep a few stability flags that don't affect detection.
		chromedp.Flag("disable-background-networking", true),
		chromedp.Flag("disable-breakpad", true),
		chromedp.Flag("disable-dev-shm-usage", true),
		chromedp.Flag("disable-renderer-backgrounding", true),
		chromedp.Flag("metrics-recording-only", true),
		chromedp.Flag("enable-unsafe-extension-debugging", true),
	}
	if cfg.LoadExtensions != "" {
		opts = append(opts, chromedp.Flag("load-extension", cfg.LoadExtensions))
	}
	if selectedPath != "" {
		opts = append(opts, chromedp.ExecPath(selectedPath))
	}
	if userDataDir != "" {
		opts = append(opts, chromedp.UserDataDir(userDataDir))
	}

	if verbose {
		log.Printf("Launching new browser (path=%s, port=%d)", selectedPath, debugPort)
	}

	if cfg.Headless {
		opts = append(opts, chromedp.Headless)
		if verbose {
			log.Println("Running Chrome in headless mode")
		}
	}

	if cfg.ShowChromeFlags {
		opts = append(opts, chromedp.ModifyCmdFunc(func(cmd *exec.Cmd) {
			fmt.Fprintf(os.Stderr, "Chrome flags: %s\n", strings.Join(cmd.Args[1:], " "))
		}))
	}

	if cfg.KeepOpen {
		return launchKeepOpenChrome(ctx, selectedPath, debugPort, cfg, userDataDir, profileCleanup)
	}

	allocCtx, allocCancel := chromedp.NewExecAllocator(ctx, opts...)
	browserCtx, browserCancel := chromedp.NewContext(allocCtx,
		chromedp.WithErrorf(filteredErrorf),
	)
	cfg.Progress.begin("Connecting (CDP)")

	// Verify the browser starts by attaching to a target and evaluating a
	// trivial expression. This checks process/CDP readiness without waiting
	// for a page load; the user's navigation establishes page state later.
	// Use browserCtx directly — do NOT wrap in context.WithTimeout,
	// as cancelling a derived chromedp context kills the browser target.
	if err := runStartupAction(browserCtx, func() error {
		return chromedp.Do(browserCtx, chromedp.Evaluate[chromedp.Void]("1"))
	}); err != nil {
		browserCancel()
		allocCancel()
		if profileCleanup != nil {
			profileCleanup()
		}
		return nil, nil, false, fmt.Errorf("start browser: %w", err)
	}
	if verbose {
		log.Printf("startup: browser launch and CDP readiness took %v", time.Since(started))
	}

	fmt.Fprintf(os.Stderr, "Launched new browser on debug port %d\n", debugPort)

	cancel := func() {
		browserCancel()
		allocCancel()
		if profileCleanup != nil {
			profileCleanup()
		}
	}
	return browserCtx, cancel, true, nil
}

// newRemoteBrowserContext connects to a remote browser and initializes its CDP
// context before returning it.
func newRemoteBrowserContext(ctx context.Context, wsURL string, opts ...chromedp.ContextOption) (context.Context, context.CancelFunc, error) {
	allocCtx, allocCancel := remote.NewAllocator(ctx, wsURL)
	browserCtx, browserCancel := chromedp.NewContext(allocCtx, opts...)
	if err := chromedp.Do(browserCtx); err != nil {
		browserCancel()
		allocCancel()
		return nil, nil, fmt.Errorf("initialize remote browser: %w", err)
	}
	return browserCtx, func() {
		browserCancel()
		allocCancel()
	}, nil
}

// launchKeepOpenChrome starts a browser independently of chromedp's exec
// allocator. A remote allocator can disconnect when cdp exits without owning
// the browser process, which is the lifecycle required by --keep-open.
func launchKeepOpenChrome(ctx context.Context, chromePath string, debugPort int, cfg fullCaptureConfig, userDataDir string, profileCleanup func()) (context.Context, context.CancelFunc, bool, error) {
	if chromePath == "" {
		return nil, nil, false, errors.New("--keep-open requires a discovered or explicit Chrome executable")
	}
	if userDataDir == "" {
		var err error
		userDataDir, err = os.MkdirTemp("", "cdp-keep-open-")
		if err != nil {
			return nil, nil, false, fmt.Errorf("create keep-open profile: %w", err)
		}
	}

	args := []string{
		"--no-first-run",
		"--no-default-browser-check",
		"--remote-debugging-port=" + strconv.Itoa(debugPort),
		"--disable-background-networking",
		"--disable-breakpad",
		"--disable-dev-shm-usage",
		"--disable-renderer-backgrounding",
		"--metrics-recording-only",
		"--enable-unsafe-extension-debugging",
		"--user-data-dir=" + userDataDir,
		"about:blank",
	}
	if cfg.LoadExtensions != "" {
		args = append(args, "--load-extension="+cfg.LoadExtensions)
	}
	if cfg.Headless {
		args = append(args, "--headless")
	}
	if cfg.ShowChromeFlags {
		fmt.Fprintf(os.Stderr, "Chrome flags: %s\n", strings.Join(args, " "))
	}

	cmd := exec.Command(chromePath, args...)
	cmd.Stdout = io.Discard
	cmd.Stderr = io.Discard
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		if profileCleanup != nil {
			profileCleanup()
		}
		return nil, nil, false, fmt.Errorf("start keep-open browser: %w", err)
	}
	if err := waitForDebugEndpoint(ctx, debugPort); err != nil {
		return nil, nil, false, fmt.Errorf("wait for keep-open browser: %w", err)
	}

	remoteURL := fmt.Sprintf("ws://127.0.0.1:%d", debugPort)
	allocCtx, allocCancel := remote.NewAllocator(ctx, remoteURL)
	browserCtx, browserCancel := chromedp.NewContext(allocCtx,
		chromedp.WithErrorf(filteredErrorf),
	)
	cancel := func() {
		browserCancel()
		allocCancel()
	}
	if err := chromedp.Do(browserCtx); err != nil {
		cancel()
		return nil, nil, false, fmt.Errorf("connect keep-open browser: %w", err)
	}
	fmt.Fprintf(os.Stderr, "Launched new browser on debug port %d\n", debugPort)
	return browserCtx, cancel, true, nil
}

func waitForDebugEndpoint(ctx context.Context, port int) error {
	client := &http.Client{Timeout: 500 * time.Millisecond}
	deadline := time.NewTimer(60 * time.Second)
	defer deadline.Stop()
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		requestCtx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
		req, err := http.NewRequestWithContext(requestCtx, http.MethodGet, fmt.Sprintf("http://127.0.0.1:%d/json/version", port), nil)
		if err == nil {
			resp, requestErr := client.Do(req)
			if resp != nil {
				resp.Body.Close()
			}
			if requestErr == nil && resp != nil && resp.StatusCode == http.StatusOK {
				cancel()
				return nil
			}
		}
		cancel()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-deadline.C:
			return fmt.Errorf("debug endpoint did not become ready on port %d", port)
		case <-ticker.C:
		}
	}
}

func shouldDiscoverBrowser(cfg fullCaptureConfig) bool {
	if !cfg.AutoDiscover || cfg.ChromePath != "" {
		return false
	}
	if cfg.RemoteHost != "" && cfg.RemotePort > 0 {
		return false
	}
	return !(cfg.ConnectExisting && cfg.DebugPortExplicit)
}

func runStartupAction(ctx context.Context, action func() error) error {
	const timeout = 60 * time.Second
	done := make(chan error, 1)
	go func() {
		done <- action()
	}()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case err := <-done:
		return err
	case <-timer.C:
		return fmt.Errorf("startup action timed out after %s", timeout)
	case <-ctx.Done():
		return ctx.Err()
	}
}

// buildExtractionScript builds a JavaScript extraction script based on mode.
func buildExtractionScript(selector, mode string) string {
	// Handle attr:attrName mode
	if strings.HasPrefix(mode, "attr:") {
		attrName := strings.TrimPrefix(mode, "attr:")
		return fmt.Sprintf(`
const elements = document.querySelectorAll('%s');
if (elements.length === 0) {
  JSON.stringify({error: "No elements found"});
} else if (elements.length === 1) {
  JSON.stringify({attr: '%s', value: elements[0].getAttribute('%s')});
} else {
  JSON.stringify(Array.from(elements).map(el => ({attr: '%s', value: el.getAttribute('%s')})));
}
`, selector, attrName, attrName, attrName, attrName)
	}

	switch mode {
	case "html":
		return fmt.Sprintf(`
const elements = document.querySelectorAll('%s');
if (elements.length === 0) {
  JSON.stringify({error: "No elements found"});
} else if (elements.length === 1) {
  JSON.stringify({html: elements[0].outerHTML});
} else {
  JSON.stringify(Array.from(elements).map(el => ({html: el.outerHTML})));
}
`, selector)
	case "count":
		return fmt.Sprintf(`
const count = document.querySelectorAll('%s').length;
JSON.stringify({count: count, selector: '%s'});
`, selector, selector)
	default: // text mode
		return fmt.Sprintf(`
const elements = document.querySelectorAll('%s');
if (elements.length === 0) {
  JSON.stringify({error: "No elements found"});
} else if (elements.length === 1) {
  JSON.stringify({text: elements[0].textContent});
} else {
  JSON.stringify(Array.from(elements).map(el => ({text: el.textContent})));
}
`, selector)
	}
}

// monitorURLChanges monitors for URL changes and outputs matching URLs.
func monitorURLChanges(ctx context.Context, pattern string, verbose bool) error {
	var regex *regexp.Regexp
	var err error

	if pattern != "" {
		regex, err = regexp.Compile(pattern)
		if err != nil {
			return fmt.Errorf("invalid URL pattern: %v", err)
		}
	}

	// Get initial URL
	lastURL, err := chromedp.Run(ctx, chromedp.Location())
	if err != nil {
		return fmt.Errorf("get initial URL: %w", err)
	}

	if verbose {
		fmt.Printf("Monitoring URL changes (initial: %s)\n", lastURL)
		if pattern != "" {
			fmt.Printf("Looking for URLs matching pattern: %s\n", pattern)
		}
	}

	// Monitor for changes
	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
			currentURL, err := chromedp.Run(ctx, chromedp.Location())
			if err != nil {
				if verbose {
					log.Printf("Failed to get current URL: %v", err)
				}
				continue
			}

			if currentURL != lastURL {
				fmt.Printf("URL changed: %s\n", currentURL)

				// Check if URL matches pattern
				if regex != nil && regex.MatchString(currentURL) {
					fmt.Printf("✓ URL matches pattern: %s\n", currentURL)
					return nil // Stop monitoring on match
				}

				lastURL = currentURL
			}
		}
	}
}
