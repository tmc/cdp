---
name: capturing-page-artifacts
description: Captures screenshots, PDFs, and visual diffs from pages driven by cdp MCP tools, scripts, or the interactive CLI. Use when the task involves screenshot workflows, viewport or full-page captures, annotated screenshots, action diffs, or PDF export.
---

# Capturing Page Artifacts

Use this skill when the output is visual: screenshots, PDFs, or visual diffs.

## Choosing a capture surface

| Surface | Default capture | Key options |
|---|---|---|
| MCP `screenshot` | Viewport only | `annotate` (numbered boxes + `@ref` metadata), `selector` (element only), `full_page`, `quality` (1–100 JPEG), `width`, `format` (`png`/`jpeg`/`webp`) |
| MCP `action_diff` | Before / after / diff | Executes `click`, `type`, or `navigate` and returns before/after/diff screenshots with change percentage |
| `cdpscript` `screenshot <file>` | Full scrollable page (`chromedp.FullScreenshot`) | PNG by default; JPEG quality 90 when filename ends in `.jpg`/`.jpeg`; relative paths land under `-o <dir>` |
| `cdpscript` `pdf <file>` | Print-layout PDF (`Page.printToPDF`) | Relative paths land under `-o <dir>` |
| REPL `screenshot` / `pdf` | Auto-named if file omitted | Aliases `snap`, `capture`; pair with REPL-only `mobile`, `desktop`, `darkmode`, `lightmode` |

## Script capture checklist

1. `wait` for the content you are capturing.
2. `assert` the page state before capturing it.
3. Run `js window.scrollTo(0, 0)` so captures start from a consistent scroll position.
4. Set dimensions explicitly with `viewport <w> <h>` when capturing mobile/tablet layouts in scripts (presets like `mobile` and `darkmode` are REPL-only).
5. Name files sequentially (`01-landing.png`, `02-dashboard.png`) and run with `-o <dir>` so artifacts land in one directory.

```text
-- main.cdp --
goto ${ARG1}
wait h1
assert text h1 Example Domain
viewport 375 812
js window.scrollTo(0, 0)
screenshot 01-mobile.png
pdf report.pdf
```

```bash
cdp run -o ./artifacts capture.txtar https://example.com
```

## Read next

- Embedding `capture screenshot` / `capture dom` into HAR annotations:
  [../capturing-network-traffic/SKILL.md](../capturing-network-traffic/SKILL.md)
- Script authoring and assertions:
  [../writing-cdp-scripts/SKILL.md](../writing-cdp-scripts/SKILL.md)
- Golden baseline comparisons (`screenshot-compare`, `--blur`):
  [../testing-with-cdpscripttest/SKILL.md](../testing-with-cdpscripttest/SKILL.md)
