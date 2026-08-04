---
title: Known issues
description: Open bugs and current limitations across the cdp tools, with workarounds where they exist.
icon: triangle-exclamation
---

# Known issues

Open bugs across the repository: the MCP tools, plus two features that are
accepted but do nothing — `chrome-to-har`'s differential capture and `churl`'s
recursion and mirroring.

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

**Symptom**: `chrome-to-har -diff-mode` records nothing, and a later
`-compare-with` writes no report. The recording step still exits 0, so a
pipeline will not notice.

**Details and workaround**: [Differential capture](/docs/differential-capture)
— reproduction, root cause, and a manual `jq` diff.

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

### 0c. `-auto-discover=false` makes cdp do nothing

**Symptom**: with `-auto-discover=false` and no `-chrome-path` or
`-remote-host`, every `cdp` action is a silent no-op. It prints nothing, writes
nothing, and exits 0.

```
cdp -headless -auto-discover=false -url https://example.com -js 'document.title'   # exit 0, no output
cdp -headless -auto-discover=false -url https://example.com -render body           # exit 0, no output
cdp -headless -auto-discover=false -url https://example.com -extract h1            # exit 0, no output
```

The same commands without the flag work.

**Root cause**: the block implementing `-js`, `-render`, `-extract`, and `-har`
is guarded by `remoteHost != "" || useProfile != "" || profileDir != "" ||
chromePath != ""` (`cmd/cdp/main.go:1954`). Auto-discovery is what normally
fills in `chromePath` or `remoteHost` (`main.go:1761`); disabling it leaves all
four empty, so the guard is false and control falls through to a bare return.

**Workaround**: pass `-chrome-path` explicitly instead of disabling discovery.

**Observed**: 2026-08-04, against this tree, both with and without a browser
listening on 9222 — the flag disables the action path regardless.

### 0d. `-har` is discarded when cdp attaches to a running browser

**Symptom**: `cdp -url … -har out.har` prints `Recording network traffic to:
out.har (enhanced mode)`, exits 0, and writes no file — but only when
auto-discovery found a browser already listening on the debug port. With no
browser running, cdp launches its own and the same command works, printing
`HAR file saved to:` and `Recorded N network requests`.

Since auto-discovery is on by default, whether a capture is kept depends on
whether a debuggable browser happened to be running.

**Root cause**: on the attach path the save is guarded by `recorder != nil`
(`cmd/cdp/main.go:2497`), but `-har-mode` defaults to `enhanced`, which
populates `enhancedRecorder` and leaves `recorder` nil. Nothing checks
`enhancedRecorder` there, so the function returns without writing.

**Workaround**: pass `-har-mode simple`. That selects the recorder the save
actually checks, and it writes the file on both paths:

```
cdp -url https://example.com -har out.har -har-mode simple -timeout 10
→ HAR file saved to: out.har  /  Recorded 1 network requests
```

Verified on both paths: attaching to a browser confirmed listening on 9222,
and launching one. Simple mode records less per entry than enhanced — 576 bytes
against roughly 3.4 KB for the same page — so when the HAR is the deliverable
rather than a sanity check, use `chrome-to-har`.

**Observed**: 2026-08-04, against this tree.

### 1. click can hang on elements that trigger navigation

**Symptom**: `click` on a link that navigates the page may hang if the navigation changes the DOM before chromedp's click action completes. The element becomes stale mid-action.

**Workaround**: Use `evaluate` with `document.querySelector('a').click()` for navigation-triggering clicks, or use `navigate` directly if the URL is known.

**Files**: the `click` tool in `cmd/cdp/mcp_tools.go`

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
