---
name: debugging-page-javascript
description: Executes JavaScript in browser pages, captures console output and page errors, and debugs page-side behavior with cdp MCP tools, scripts, or the CLI. Use when the task involves console diagnostics, page evaluation, JS coverage, raw CDP inspection, or debugging page-side state.
---

# Debugging Page JavaScript

Use this skill when the task is about browser-side JavaScript behavior, console
diagnostics, or page errors rather than navigation alone.

## Choosing a surface

| Surface | Tools / Commands | Notes |
|---|---|---|
| MCP (`cdp --mcp`) | `evaluate`, `get_console`, `get_errors`, `start_coverage`, `raw_cdp` | Prefer `get_console` and `get_errors` for load-time errors; `start_coverage` only records JS executed *after* it is called; `raw_cdp` is the escape hatch for protocol-level diagnosis |
| `cdpscript` (`cdp run` / `cdpscript`) | `js <code>`, `jsfile <path>` | `js` **discards** its return value; `jsfile` **prints** non-null return values to stdout and exits `1` if it throws |
| CLI / REPL | `cdp --console`, `cdp --js`, REPL `eval` / `console` / `metrics` / `timing` | `cdp --console` captures console output from page load; in the REPL `eval` prints the result and `console` sends `Runtime.enable` |

## Key gotchas in scripts

- **`js` discards, `jsfile` prints:** use `js` for side effects (e.g. `js window.scrollTo(0, 0)`) and `jsfile` when you need structured output or want to fail the script by throwing an `Error`.
- **`goto` clears injected collectors:** anything installed via `js` or `jsfile` only runs in the current document — it misses load-time errors/requests and is discarded on the next `goto`. For load-time errors, use `cdp --console` or MCP `get_console`/`get_errors`; for network requests, use `tag`/`har` or MCP `get_network_log`.

```text
-- main.cdp --
goto ${ARG1}
wait body
jsfile check-images.js

-- check-images.js --
(function() {
  var broken = Array.from(document.querySelectorAll('img'))
    .filter(img => !img.complete || img.naturalWidth === 0)
    .map(img => img.src);
  if (broken.length > 0) {
    throw new Error('broken images: ' + broken.join(', '));
  }
  return 'all images loaded';
})();
```

## Read next

- CLI attach, flags, and REPL commands:
  [../operating-cdp-cli/SKILL.md](../operating-cdp-cli/SKILL.md)
- Script authoring and exit codes:
  [../writing-cdp-scripts/SKILL.md](../writing-cdp-scripts/SKILL.md)
- Network request capture (`tag`/`har`, `get_network_log`):
  [../capturing-network-traffic/SKILL.md](../capturing-network-traffic/SKILL.md)
