# cdp

[![Go Reference](https://pkg.go.dev/badge/github.com/tmc/cdp.svg)](https://pkg.go.dev/github.com/tmc/cdp)

`cdp` is a Go module (Go 1.26+) for Chrome DevTools Protocol automation. It includes a live browser CLI, an MCP server, a txtar script runner, and a Go test harness for repeatable browser workflows.

The browser-automation stack has three primary layers:

- `cmd/cdp`: live CDP operation, MCP tools, browser attach, screenshots, HAR, raw CDP, and page artifacts.
- `cdpscript`: executable txtar scripts that turn browser interactions into Unix-style tools.
- `cdpscripttest`: `rsc.io/script`-style browser fixtures for Go tests, including a bridge that runs real `cdpscript` archives.

Additional CLIs in this module: `chrome-to-har` (focused HAR and differential capture), `churl` (browser-backed fetch and page extraction), `chdb` (Chrome debugger), and `ndp` (Node/V8 debugger).

## Install

```bash
go install github.com/tmc/cdp/cmd/cdp@latest
go install github.com/tmc/cdp/cmd/cdpscript@latest
go install github.com/tmc/cdp/cmd/cdpscripttest@latest
go install github.com/tmc/cdp/cmd/chrome-to-har@latest
go install github.com/tmc/cdp/cmd/churl@latest
go install github.com/tmc/cdp/cmd/chdb@latest
go install github.com/tmc/cdp/cmd/ndp@latest
```

## Quick Start

Attach to a running browser and operate interactively or evaluate JS:

```bash
cdp attach --port 9222
cdp --remote-host localhost --remote-port 9222 --tab <target-id> --shell
cdp --remote-host localhost --remote-port 9222 --tab <target-id> --await --format json --js 'document.title'
```

The `--remote-host` and `--remote-port` flags use Chrome's HTTP discovery
endpoint. If a managed browser supplies a complete browser-level `wss://` URL,
pass it directly to chromedp's Go allocator. The
[Cloudbrowser connection guide](https://cloudbrowser.tv/docs/connections)
shows one example of this address. Keep the full URL in a secret environment
variable because its path or query can contain a credential.

For a read-only check against a test browser you control, use
`github.com/chromedp/chromedp/remote` and `github.com/chromedp/chromedp`.
Since chromedp v0.24.2, the allocator preserves a complete provider URL with
its own path or query.

```go
endpoint := os.Getenv("BROWSER_CDP_URL")
if endpoint == "" {
    return errors.New("BROWSER_CDP_URL is required")
}
deadline, stop := context.WithTimeout(ctx, 10*time.Second)
defer stop()
allocator, release := remote.NewAllocator(deadline, endpoint)
defer release()
browser, disconnect := chromedp.NewContext(allocator)
defer disconnect()
targets, err := chromedp.Targets(browser)
if err != nil {
    return errors.New("could not list browser targets")
}
fmt.Printf("browser targets: %d\n", len(targets))
```

Run a repeatable `cdpscript` txtar archive:

```bash
cdpscript script.txtar
cdpscript --tab <target-id> --port 9222 script.txtar
cdp run --tab <target-id> --port 9222 script.txtar
```

Test browser behavior from Go with `cdpscripttest.RunCDPScript` (runs the same runtime as `cdpscript` and `cdp run`):

```go
err := cdpscripttest.RunCDPScript(ctx, "testdata/login.txtar", cdpscripttest.CDPScriptRunOptions{
	Headless: true,
	Env:      []string{"BASE_URL=http://localhost:8080"},
})
```

Capture HARs, fetch JS-rendered pages, or attach to Node:

```bash
chrome-to-har --url https://example.com --output out.har
churl --output-format=text --wait-for ".loaded" https://example.com
ndp node attach 9229
```

## Reference

Use `go doc` and `<cmd> --help` as the authoritative reference for flags and APIs:

```bash
go doc github.com/tmc/cdp/cmd/cdp
go doc github.com/tmc/cdp/cdpscript
go doc github.com/tmc/cdp/cdpscripttest
cdp --help
```

## Stability and Compatibility

The module is pre-v1, so nothing carries a v1 compatibility promise yet. The three surfaces are not equally settled:

- **Script DSL** (`main.cdp` commands, exit codes): treated as a contract. Command names and argument order do not change meaning; renamed commands keep aliases and new behavior arrives as optional flags.
- **Go API** (`cdpscript`, `cdpscripttest`): stable in shape, not frozen. Exported options taking types from `internal/` may be removed outright; other deprecations are marked in godoc for at least one release.
- **MCP tool set** (`cdp --mcp`): least stable; tool names, schemas, and result shapes follow host needs and may change without notice. Pin a commit if you depend on a specific schema.

Test-harness helpers (screen recorder, WebRTC shim, screenshot-comparison thresholds) track browser behavior rather than a compatibility contract.

## Trust Model

`cdp` drives a real browser with the caller's user privileges — it is not a sandbox.

- **CLI and `.cdp` scripts**: `js`/`jsfile`/`eval` execute arbitrary JavaScript in the page, `goto` reaches any host-reachable URL (`file://`, localhost), and output paths are unconfined. A `.cdp` script is not a shell (`exec`/`rm`/`cp` are not registered).
- **Under `--mcp`**: the caller is an agent. `evaluate` and `raw_cdp` expose page JS and raw CDP, `upload_file` reads host paths, and `run_cdpscript` exposes the server's environment via `${NAME}`. Run `cdp --mcp` with an environment and working directory you would hand to the client.
- **Redaction**: captures redact headers, query params, bodies, WebSocket frames, and saved sources by default unless `--no-scrub` is set. Text over 512 KiB passes through unscrubbed, and scrubbing applies to captured artifacts rather than tool results (`get_cookies`, `save_state`).

Full statement: `go doc github.com/tmc/cdp/cmd/cdp` (section "Trust model").

## Documentation

- [docs/browser-observations.md](docs/browser-observations.md) — MCP observations, element refs, and actions
- [docs/plugins.md](docs/plugins.md) — Claude Code, Claude Desktop (MCPB), and Codex plugin setup
- [docs/testing.md](docs/testing.md) — test tiers, browser requirements, and fixture guidelines
- [docs/churl.md](docs/churl.md) — browser-backed fetch, anti-bot retries, remote Chrome, and proxies
- [docs/differential-capture.md](docs/differential-capture.md) — HAR baseline capture and diff reports
