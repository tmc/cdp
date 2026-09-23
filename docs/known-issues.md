---
title: Known issues
description: Open bugs and current limitations across the cdp tools, with workarounds where they exist.
icon: triangle-exclamation
---

# Known issues

Open bugs and limitations in the MCP tools, and the issues fixed since they were
reported.

## Resolved Issues

### Many MCP tools failed with "invalid context"

A cdproto command's `Do` needs a context that carries an executor, which only
`chromedp.Run` attaches. The emulation tools, `handle_dialog`, `upload_file`
and `scroll` by @ref, `stop_trace`, `get_cookies`, `set_cookie`,
`load_state`, `screenshot` with `annotate`, and cdpscript's `cookie` command
called `Do` on the tab context and failed. `save_state` ignored the error and
saved no cookies, and `page_snapshot` fell back to its JavaScript snapshot,
whose @refs cannot drive `focus`, `upload_file`, or `scroll`. Request
intercepts never continued a paused request, so every matching load hung.

Each call now runs through `chromedp.Run`.

**Files**: `cmd/cdp/mcp_*_tools.go`, `cdpscript/engine.go`,
`cmd/cdp/mcp_executor_tools_test.go` (`TestToolsRunAsBrowserActions`)

### click hung on elements that trigger navigation

Not reproducible: `click` on a link, a slow link, a form submit button, a
button that assigns `location`, and a button that replaces the DOM each
returned without hanging, as did a second click during a navigation. The hangs observed earlier
coincided with test runs killing every headless browser on the machine.
The same check found `hover`, `focus` and drag by @ref, and `press_key Enter`
broken; they are fixed.

**Files**: `cmd/cdp/mcp_input_tools.go`, `cmd/cdp/mcp_click_navigate_test.go`
(`TestInteractionNavigates`)

### Coverage on minimal-JS pages returned an unexplained empty result

V8 precise coverage records only JavaScript that runs after `start_coverage`,
and skips scripts with no URL or a `data:` URL. A server-rendered page with
little script returned zero files and no explanation. The tool descriptions
now say this, and an empty `get_coverage` result carries a note: reload or
interact with the page after `start_coverage`.

**Files**: `cmd/cdp/mcp_source_tools.go`

### click/type_text/hover/focus/press_key timeout units ambiguous

Resolved by `interactionCtx`: timeout values from 1 through 60 are seconds;
values greater than 60 are treated as milliseconds. This preserves the
documented seconds API while handling common agent inputs such as `5000` for
5 seconds.

**Observed**: 2026-04-05. `click(selector: "a[href='/explore']", timeout: 5000)` hung for 6+ minutes on github.com.

**Files**: `cmd/cdp/mcp_tools.go`, `cmd/cdp/mcp_click_test.go`

### Extensions domain pipe requirement for list/install/uninstall

CDP Extensions-domain methods still require `--remote-debugging-pipe` and
`--enable-unsafe-extension-debugging`, but the MCP extension tools no longer
depend on that path for the common operations. `list_extensions`,
`install_extension`, and `uninstall_extension` now fall back through
`chrome.developerPrivate` or service-worker targets when the Extensions domain
is unavailable over a remote-debugging port.

**Files**: `cmd/cdp/mcp_extension_tools.go`

### `-auto-discover=false` made cdp do nothing

With `-auto-discover=false` and no `-chrome-path` or `-remote-host`, every
action was a silent no-op: auto-discovery was what normally filled in
`chromePath` or `remoteHost`, and the block implementing `-js`, `-render`,
`-extract`, and `-har` was guarded on one of them being set.

cdp now resolves an installed executable through `discovery.FindBestBrowser`
and launches it fresh, and exits 3 with `No browser executable found` when
there is none. Verified: `cdp -headless -auto-discover=false -url
https://example.com -js 'document.title'` prints `Example Domain`.

**Files**: `cmd/cdp/main.go`, `cmd/cdp/main_test.go`
(`TestCDP_AutoDiscoverDisabledRunsAction`)

### `-har` was discarded when cdp attached to a running browser

`cdp -url … -har out.har` printed `Recording network traffic to:`, exited 0,
and wrote no file whenever auto-discovery found a browser already listening on
the debug port. The save was guarded on `recorder != nil`, but `-har-mode`
defaults to `enhanced`, which populates `enhancedRecorder` and leaves
`recorder` nil.

Both modes now save on both paths. Verified against a browser confirmed
listening: the default enhanced mode writes the file and reports `Recorded 1
network requests`.

**Files**: `cmd/cdp/main.go` (`saveHAR`), `cmd/cdp/main_test.go`
(`TestCDP_RemoteEnhancedHARWritesFile`)

### Differential capture did not record or compare

`-diff-mode` registered a capture and returned without launching a browser, so
nothing completed it and `-compare-with` had no HAR to read. The recording step
exited 0 throughout, so a pipeline never noticed.

Recording now goes through the normal HAR path into the differential working
directory and calls `CompleteCapture`. Verified: two captures of the same page
into one `-diff-work-dir` both reached `Status: completed` with `Entries: 1`,
and the comparison wrote a report — `0 added, 0 removed, 1 modified requests`.

**Files**: `cmd/chrome-to-har/main.go`, `internal/differential/controller.go`
(`TestCaptureDifferentialCompletesCapture`)

### churl accepted mirroring flags and ignored them

`churl -r`, `-m`, `-l`, `-np`, and `-P` parsed into fields nothing read, so
churl printed a single page and exited 0 while the mirror directory stayed
empty.

churl now defines none of those flags: it fetches one page per run and an
attempt to mirror fails as a usage error, exiting 2. Verified: `churl -r
https://example.com` prints `flag provided but not defined: -r` and exits 2.

**Files**: `cmd/churl/main.go`, `cmd/churl/main_test.go`
(`TestChurl_MirrorFlagsRejected`)

## Active Issues

### 1. A dialog opened by a click handler blocks the click

**Symptom**: `click` on an element whose handler calls `alert`, `confirm`, or
`prompt` does not return until its timeout, because the page is paused on the
dialog.

**Workaround**: open the dialog asynchronously and answer it with
`handle_dialog`: `evaluate` with
`setTimeout(() => document.querySelector('#btn').click(), 0)`, then
`handle_dialog`.

**Files**: the `click` tool in `cmd/cdp/mcp_input_tools.go`

### 2. extension_console/extension_evaluate fail for DevTools-only extensions

**Symptom**: `extension_console` and `extension_evaluate` fail on an
extension that has a `devtools_page` but no background service worker, such
as `extension/coverage`. The error names this case.

**Root cause**: such an extension has a CDP target only as the
`chrome-extension://<id>/devtools.html` frame, which exists only while a
DevTools window is open. An idle MV3 service worker likewise has no target
until it wakes.

**Workaround**: run a headed browser with DevTools open, for example with
`--auto-open-devtools-for-tabs`. There is no workaround in headless mode.

**Files**: `cmd/cdp/mcp_extension_tools.go`

