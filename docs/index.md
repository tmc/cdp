---
title: cdp documentation
description: Drive Chrome from the command line to capture network traffic, extract rendered pages, and write browser automation that runs as tests.
icon: book-open
---

# cdp documentation

This repository is a family of command-line tools built on the Chrome DevTools
Protocol. They drive a real browser, so JavaScript runs, single-page
applications render, and authenticated sessions work.

## I want to…

| Goal | Start here |
| --- | --- |
| Install the tools and see one work | [Quickstart](/docs/quickstart) |
| Learn the idioms by building something small | [Tutorial: your first script](/docs/tutorial-first-script) |
| Understand how these tools fit together | [How cdp works](/docs/how-cdp-works) |
| Record network traffic, including behind a login | [Capture network traffic](/docs/capturing-traffic) |
| Find what changed between two page loads | [Differential capture](/docs/differential-capture) — not implemented; use the `jq` workaround there |
| Automate a browser task repeatably | [Write and run scripts](/docs/scripting) |
| Let an AI agent drive the browser | [Use cdp as an MCP server](/docs/plugins) |
| Debug an Electron application | [Electron debugging](/docs/electron-mcp) |
| Fetch through a proxy | [churl behind a proxy](/docs/churl-proxy) |
| Fix something that is going wrong | [Troubleshooting](/docs/troubleshooting) |
| Work on this repository | [Testing](/docs/testing) |
| Look up a flag or command | [Command reference](/docs/commands) |

## The tools

Commands you run directly. (`native-host` also ships, but Chrome starts it —
see [Command reference](/docs/commands).)

`chdb` and `ndp` have no guide here: they are documented by their own
`--help` and `go doc`, and no page on this site has verified their workflows.
Start with `chdb help` or `ndp help`.

| Command | Use it for |
| --- | --- |
| `cdp` | Interactive and agent-driven automation, capture, extraction, MCP |
| `chrome-to-har` | One-shot HAR capture (differential capture is accepted but does not work) |
| `churl` | Fetching a URL with JavaScript executed |
| `cdpscript` | Running a saved automation script |
| `cdpscripttest` | Running those scripts as tests |
| `chdb` | Debugging a page: breakpoints, DOM, heap, tracing |
| `ndp` | Debugging Node.js and V8 |

Every command documents its own flags, checked by a test that fails when a flag
is added without being documented:

```bash
go doc ./cmd/cdp
```

See [Command reference](/docs/commands) for the full list.

## Next steps

- [Quickstart](/docs/quickstart) — install and see a tool work.
- [Tutorial: your first script](/docs/tutorial-first-script) — the guided
  build, once the quickstart runs.
- [How cdp works](/docs/how-cdp-works) — the model behind the tools, and what
  is stable.
- [Troubleshooting](/docs/troubleshooting) — when a command misbehaves.

Already installed and looking for a specific task? Pick a row from the table
above.
