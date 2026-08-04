---
title: cdp
description: The live browser surface — attach to a running browser or launch one, then navigate, evaluate, extract, render, screenshot, or capture.
icon: terminal
---

# `cdp` — generalized browser scripting

`cdp` is the surface you reach for when the work is exploratory: you want to
look at a page, poke it, and see what comes back. It drives a browser it
launches, a browser you are already logged into, or a browser on another
machine, and it exposes the same actions three ways — as flags for one-shot
use, as an interactive shell, and as MCP tools an agent can call.

```bash
cdp -headless -url https://example.com -render body
```

```
# Example Domain

This domain is for use in documentation examples without needing permission. Avoid use in operations.

[Learn more](https://iana.org/domains/example)
```

## The three ways to drive it

**One-shot flags.** Give a `-url` and an action; cdp does it and exits.

```bash
cdp -headless -url https://example.com -js 'document.title'
cdp -headless -url https://example.com -extract h1
cdp -headless -url https://example.com -screenshot 'full shot.png'
```

**A shell.** With no `-url` and no `-js`, cdp starts interactive. This is the
mode for working out what a page needs before writing it down:

```bash
cdp -shell
```

**MCP.** `cdp --mcp` exposes the same operations as tools for an agent. See
[Use cdp as an MCP server](/docs/plugins).

## Where the browser comes from

By default cdp *discovers* a browser: if one is already listening on the debug
port it attaches to that, otherwise it launches its own. This is convenient and
occasionally surprising, because the two paths do not behave identically — see
[issue 0d](/docs/known-issues), where `-har` is dropped on the attach path.

```bash
cdp -remote-host localhost -remote-port 9222 --list-tabs   # what is out there
cdp -remote-host localhost -remote-port 9222 -tab <id> -js 'document.title'
cdp -use-profile Default -url https://app.example.com -shell  # copy of a logged-in profile
```

`-use-profile` copies a named Chrome profile into a temporary directory and
launches against the copy; it does not attach to a running browser using that
profile. To reach a live logged-in session, use `-remote-host`.

Do not reach for `-auto-discover=false` to force a launch: it currently makes
every action a silent no-op ([issue 0c](/docs/known-issues)). Pass
`-chrome-path` instead.

## Output shapes

`-render` converts a selector's HTML to Markdown, which is usually what you
want for reading. `-extract` returns structured data and is the one to script
against — note that it prints a JSON-encoded string, so a consumer unwraps it
once:

```bash
cdp -headless -url https://example.com -extract h1
```

```
"{\"text\":\"Example Domain\"}"
```

`-format json` wraps `-js` results in an array:

```bash
cdp -headless -url https://example.com -format json -js 'document.title'
```

```json
[
  "Example Domain"
]
```

`-screenshot` takes a *selector*, optionally followed by a filename — `'full
shot.png'`, not `shot.png`. A bare path is read as a selector and fails with a
DOM query error.

## When to use something else

- The work should run the same way twice → [`cdpscript`](/docs/scripting).
- The work should fail a build when it breaks → [`cdpscripttest`](/docs/cdpscripttest).
- You only want the bytes a page fetched → [`chrome-to-har`](/docs/capturing-traffic).
- You only want the rendered page → [`churl`](/docs/churl).

## Next steps

- [Quickstart](/docs/quickstart) — install and run the first command.
- [Capture network traffic](/docs/capturing-traffic) — recording what a page fetches.
- [Use cdp as an MCP server](/docs/plugins) — the agent-facing surface.
- [Command reference](/docs/commands) — `go doc ./cmd/cdp` for all 71 flags.
- [Known issues](/docs/known-issues) — what is broken today.
