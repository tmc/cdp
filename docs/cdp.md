# CDP - Chrome DevTools Protocol CLI Tool

`cdp` is a command-line tool for driving Chrome using the Chrome DevTools Protocol (CDP). It provides a REPL (Read-Eval-Print Loop) interface to execute CDP commands directly, which is useful for browser automation, debugging, and exploring the CDP API.

## Installation

```bash
go install github.com/tmc/cdp/cmd/cdp@latest
```

Or build from source:

```bash
cd cdp
go build -o cdp ./cmd/cdp
```

## Basic Usage

```bash
# Start an interactive CDP session
cdp

# Start with a specific URL
cdp --url https://example.com

# Use in headless mode
cdp --headless

# Connect to an existing Chrome instance
cdp --remote-host localhost --remote-port 9222

# Show attachable targets or launch instructions
cdp attach

# Run a script file
cdp run script.txtar

# Save command output with shell redirection
cdp --headless --url https://example.com --js 'document.title' > results.txt
```

## Interactive Mode Commands

In interactive mode, CDP presents a `cdp>` prompt. You can enter CDP commands directly or use predefined aliases:

### Raw CDP Commands

CDP commands follow the format: `Domain.method {"param":"value"}`. For example:

```
cdp> Page.navigate {"url": "https://example.com"}
cdp> Runtime.evaluate {"expression": "document.title"}
cdp> Debugger.setBreakpoint {"location": {"scriptId": "123", "lineNumber": 42}}
```

### Aliases

CDP provides numerous aliases for common operations:

#### Navigation
- `goto https://example.com` - Navigate to URL
- `reload` - Reload current page
- `back` - Go back in history 
- `forward` - Go forward in history

#### DOM Interaction
- `click '#button'` - Click element matching CSS selector
- `focus '#input'` - Focus element matching CSS selector
- `type 'Hello'` - Insert text at current focus

#### Page Info
- `title` - Get page title
- `url` - Get current URL
- `cookies` - Get all cookies
- `html` - Get page HTML

#### Screenshots & PDF
- `screenshot` - Take a screenshot
- `pdf` - Generate PDF of current page

#### Device Emulation
- `mobile` - Emulate mobile device
- `desktop` - Emulate desktop device

#### Network Conditions
- `offline` - Simulate offline mode
- `online` - Restore normal connection
- `throttle <down> <up> <latency>` - Emulate network conditions

#### Debugging
- `pause` - Pause JavaScript execution
- `resume` - Resume execution
- `step` - Step into function call
- `next` - Step over function call
- `out` - Step out of current function

#### Coverage
- JavaScript coverage: `coverage_start`, `coverage_take`, `coverage_stop`

### Help Commands

- `help` - Show general help
- `help aliases` - Show all command aliases
- `help enhanced` - List enhanced commands (remote Chrome only)

## Script Mode

Repeatable CDP scripts use Go txtar archives. The archive must contain
`main.cdp`; the txtar comment header is for human-facing usage notes.

```text
# script.txtar
#
# Usage:
#   cdp run script.txtar

-- main.cdp --
goto https://example.com
click '#submit-button'
title
```

Run with:

```bash
cdp run script.txtar
cdpscript script.txtar
```

See `skills/writing-cdp-scripts/references/script-format.md` for the script-format reference.

## Output Format

CDP prints responses in pretty-formatted JSON. Event messages are prefixed with `<-- Event:` and special events like Debugger paused/resumed are highlighted.

To save command output to a file, use shell redirection:

```bash
cdp --headless --url https://example.com --js 'document.title' > results.txt
```

## Connecting and Profiles

### Connection to Existing Chrome Instance

Use `cdp attach` first. It probes live DevTools endpoints, prints attachable
page targets, and emits exact launch commands when no browser is listening:

```bash
cdp attach
cdp attach --port 9222 --format json
```

The text output includes commands such as:

```bash
cdp --remote-host localhost --remote-port 9222 --tab <target-id> --shell
```

If no target is found, launch Chrome or Brave with remote debugging enabled:

1. Launch Chrome or Brave with remote debugging enabled:
   ```
   chrome --remote-debugging-port=9222 --user-data-dir="$(mktemp -d)"
   ```

2. Connect CDP to this instance:
   ```
   cdp attach --port 9222
   ```

### Connecting through an authenticated WebSocket

The CLI's `--remote-host` and `--remote-port` accept a hostname and debugging
port for a reachable Chrome discovery endpoint. For example, `cdp --remote-host
127.0.0.1 --remote-port 9222 --list-tabs` uses Chrome's HTTP tab discovery.

Managed browsers can supply a complete browser-level `wss://` address,
including its path and query parameters. The
[Cloudbrowser connection guide](https://cloudbrowser.tv/docs/connections)
shows one example of this endpoint form. Keep the complete address in
`BROWSER_CDP_URL` and use an address-taking client such as the Go
`chromedp.NewRemoteAllocator` API. `chromedp.NoModifyURL` passes the supplied
address directly.

The probe below lists targets and looks for an already-open test tab titled
`CDP transport probe`. Use a dedicated browser you control and open a
synthetic page with that title first. Save the probe in a Go module that
depends on `github.com/chromedp/chromedp` and run it with the configured
environment. It outputs only whether the test tab was found.

```go
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/chromedp/chromedp"
)

func probe(endpoint string) error {
	if endpoint == "" {
		return errors.New("BROWSER_CDP_URL is required")
	}
	deadline, stop := context.WithTimeout(context.Background(), 10*time.Second)
	defer stop()
	allocator, release := chromedp.NewRemoteAllocator(deadline, endpoint, chromedp.NoModifyURL)
	defer release()
	browser, disconnect := chromedp.NewContext(allocator)
	defer disconnect()

	targets, err := chromedp.Targets(browser)
	if err != nil {
		return errors.New("could not list browser targets")
	}
	for _, target := range targets {
		if target.Type == "page" && target.Title == "CDP transport probe" {
			fmt.Println("test tab found")
			return nil
		}
	}
	return errors.New("test tab not found")
}

func main() {
	if err := probe(os.Getenv("BROWSER_CDP_URL")); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
```

### Using Chrome Profiles

To launch against a copy of an existing Chrome profile (cookies, saved logins, preferences, history, and site storage; extensions are not copied):

```
cdp --use-profile Default
```

### Custom Chrome Path

If Chrome is installed in a non-standard location:

```
cdp --chrome-path /path/to/chrome
```

## Common Use Cases

### Web Page Analysis

```
cdp --url https://example.com
cdp> html
cdp> cookies
```

### JavaScript Debugging

```
cdp --url https://example.com
cdp> Debugger.setBreakpointByUrl {"url": "https://example.com/script.js", "lineNumber": 123}
cdp> step
cdp> Runtime.evaluate {"expression": "someVariable"}
```

### Performance Testing

```
cdp --headless
cdp> goto https://example.com
cdp> Performance.enable {}
cdp> Performance.getMetrics {}
```

### Coverage Analysis

```
cdp> coverage_start
# Interact with page
cdp> coverage_take
```

### Web Scraping

```
cdp --headless
cdp> goto https://example.com
cdp> Runtime.evaluate {"expression": "Array.from(document.querySelectorAll('h1')).map(h => h.textContent)"}
```

## Example Script for Automated Screenshot

```text
# screenshot.txtar
# Usage:
#   cdp run --headless --output screenshots screenshot.txtar

-- main.cdp --
goto https://example.com
wait 1s
screenshot desktop.png
js window.scrollTo(0, document.body.scrollHeight)
screenshot scrolled.png
```

Run with:
```bash
cdp run --headless --output screenshots screenshot.txtar
```
