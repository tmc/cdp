---
title: Known issues
description: Open bugs and current limitations across the cdp tools, with workarounds where they exist.
icon: triangle-exclamation
---

# Known issues

Open bugs across the repository. Most concern the MCP tools; the differential
capture entry concerns `chrome-to-har`.

## Resolved Issues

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

## Active Issues

### 0. Differential capture does not record or compare

**Symptom**: `chrome-to-har -diff-mode` prints "Created capture" and exits
without launching a browser or recording traffic. `-list-captures` shows the
capture stuck at `Status: recording / Entries: 0`. A later
`-baseline X -compare-with Y` fails with `loading baseline HAR: ... no such
file or directory` and writes no report. The recording step exits 0, so a
pipeline will not notice.

**Root cause**: `runDifferentialMode` creates the capture record and returns
without recording (`cmd/chrome-to-har/main.go`). `CompleteCapture`
(`internal/differential/controller.go`) is never called outside its own tests,
so no HAR is ever attached to a capture.

**Workaround**: capture each run to a normal HAR and diff the archives with
`jq`. See [Differential capture](/docs/differential-capture).

**Observed**: 2026-08-04, against this tree.

### 0b. churl recursion and mirroring flags do nothing

**Symptom**: `churl -r`, `-m`, `-l`, `-np`, and `-P` are accepted, and churl
exits 0, but no files are written — the page is printed to stdout as though
none of the flags were given.

```
churl -r -np -l 1 -P ./mirror http://localhost:8099/   # exit 0, ./mirror stays empty
```

**Root cause**: the options are parsed into fields that nothing reads;
`cmd/churl/main.go` declares `recursive bool` and never consults it.

**Workaround**: none for mirroring. For a single page, churl works as
documented; for a crawl, drive it from a shell loop over URLs you enumerate
yourself.

**Observed**: 2026-08-04, against this tree.

### 1. click can hang on elements that trigger navigation

**Symptom**: `click` on a link that navigates the page may hang if the navigation changes the DOM before chromedp's click action completes. The element becomes stale mid-action.

**Workaround**: Use `evaluate` with `document.querySelector('a').click()` for navigation-triggering clicks, or use `navigate` directly if the URL is known.

**Files**: `cmd/cdp/mcp_tools.go`

### 2. Coverage snapshot on minimal-JS pages returns empty

**Symptom**: `get_coverage` after `start_coverage` on server-rendered pages (e.g., Hacker News) returns 0 files because there's little/no JS to profile.

**Not a bug**: V8 coverage only tracks JavaScript execution.

**Observed**: 2026-04-05 on news.ycombinator.com.

### 3. extension_console/extension_evaluate fail for devtools-only extensions

**Symptom**: "no target found for extension" when calling `extension_console` or `extension_evaluate` on a DevTools panel extension (such as `extension/coverage`).

**Root cause**: DevTools-only extensions (with `devtools_page` but no `background` service worker) don't create CDP-visible targets. There's no `chrome-extension://` target to attach to.

**Workaround**: None currently. DevTools panel extensions run in the DevTools process, not as separate targets.

**Observed**: 2026-04-05, A998 extension test. Extension ID agmhhbefggjmejggmflmppmacnbmhnne.

## Next steps

- [Troubleshooting](/docs/troubleshooting) — symptoms that have a workaround today.
- [How cdp works](/docs/how-cdp-works) — which surfaces are settled and which
  are still moving.
- [Command reference](/docs/commands) — the documented behavior these deviate
  from.
