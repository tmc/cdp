# Documentation

Reference documentation for each command lives with the command, so that it
cannot drift from the flags it describes:

```bash
go doc ./cmd/cdp             # browser automation, capture, MCP, the shell
go doc ./cmd/chrome-to-har   # HAR and differential capture
go doc ./cmd/churl           # browser-backed fetching and mirroring
go doc ./cmd/chdb            # page debugging
go doc ./cmd/ndp             # Node.js and V8 debugging
go doc ./cmd/cdpscript       # running a script
go doc ./cmd/cdpscripttest   # running scripts as tests
go doc ./cdpscript           # the script command set
```

A test in each command checks that its documentation covers every flag and
subcommand it defines, so `go doc` is the complete list rather than a sample.

The guides here cover workflows that span more than one command, or that need
more explanation than a flag description holds.

## Guides

- [capturing-traffic.md](capturing-traffic.md): recording network traffic,
  including authenticated sessions and full request and response bodies
- [differential-capture.md](differential-capture.md): comparing two captures to
  find what changed between them
- [scripting.md](scripting.md): writing txtar scripts and running them as tests
- [testing.md](testing.md): the `go test` workflows in this repository
- [plugins.md](plugins.md): using `cdp` as an MCP server from Claude Code,
  Claude Desktop, and Codex
- [browser-observations.md](browser-observations.md): the `browser_observe` and
  `browser_act` MCP tools
- [electron-mcp.md](electron-mcp.md): driving Electron applications
- [churl-proxy.md](churl-proxy.md): running `churl` behind a proxy
- [known-issues.md](known-issues.md): current limitations, with workarounds

## Task recipes

The [skills/](../skills) directory holds task-shaped recipes — capturing
network traffic, taking screenshots, handling dialogs, working with iframes and
shadow DOM, emulating devices, and so on. They are written for agents but are
short and worth reading directly.
