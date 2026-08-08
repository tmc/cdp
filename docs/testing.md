---
title: Testing
description: Run the test suites in this repository, including browser-dependent and script fixture tests.
icon: vial
---

# Testing Guide

This repository uses ordinary `go test` workflows. Some packages run entirely in-process. Others require a local Chrome or Chromium binary and skip automatically when the browser is unavailable or when tests run in short mode.

## Quick Start

```bash
# Fast pass
go test -short ./...

# Full repository test run
go test -p 1 ./...

# Focus on the main browser-facing packages
go test -p 1 ./cmd/... ./internal/browser/...

# Browser script fixtures, which are behind a build tag
go test -tags cdp -p 1 ./cdpscripttest
```

Use `-p 1` for anything that drives a browser. Go runs different packages in
parallel by default, and several packages each launching Chrome will contend
for the same profile directories and ports. Failures that appear only under a
full-parallelism run are usually this, not a regression.

## Test Categories

### Pure Go tests

These do not require a local browser. They cover parsers, helpers, filtering, diff logic, and other in-process code.

```bash
go test -short ./...
```

### Browser-dependent tests

These launch or connect to Chrome and exercise real browser flows.

```bash
go test -p 1 ./cmd/churl/... ./internal/browser/...
go test -p 1 ./cmd/cdp/...
```

Browser-backed `cdpscripttest` fixtures are behind the `cdp` build tag:

```bash
go test -tags cdp -p 1 -parallel 1 ./cdpscripttest
```

If Chrome is not installed or discoverable, many of these tests call `testutil.SkipIfNoChrome(t)` and skip.

### Script fixtures

The `cdpscripttest` fixtures are txtar scripts rather than Go tests, and are
behind the `cdp` build tag so a default `go test ./...` does not need a
browser:

```bash
go test -tags cdp -p 1 ./cdpscripttest
```

See [scripting.md](/docs/scripting) for writing them, and for the `cdpscripttest`
command's `-i` and `-watch` modes, which are a faster way to debug a failing
fixture than `go test` is.

### Documentation tests

Each command has a test asserting that every flag it registers, or every
subcommand it defines, appears in its `doc.go`. These run in-process and need
no browser:

```bash
go test ./cmd/... -run TestDocCovers
```

If you add a flag, this is the test that will tell you to document it.

## Running Specific Tests

```bash
# List tests in a package
go test -list . ./cmd/churl

# Run one test
go test -run TestChurl_ShowHelp ./cmd/churl

# Run with verbose output
go test -v ./cmd/churl

# Run with coverage
go test -coverprofile=coverage.out ./...
go tool cover -html=coverage.out
```

## Chrome Test Helpers

Browser-facing tests share helpers in `internal/testutil/chrome.go`.

Useful helpers:

- `testutil.SkipIfNoChrome(t)`: skip in `-short` mode, when `CI` or `SKIP_BROWSER_TESTS` is set, or when no Chromium-based browser is found
- `testutil.MustStartChrome(t, ctx, headless)`: launch Chrome for a test and fail immediately on setup errors
- `testutil.TestServer(t, handler)`: start a local HTTP server for integration tests

Example:

```go
func TestWithChrome(t *testing.T) {
	testutil.SkipIfNoChrome(t)

	ctx := context.Background()
	chromeCtx, cancel := testutil.MustStartChrome(t, ctx, true)
	defer cancel()

	_ = chromeCtx
}
```

## Environment

Recognized environment variables include:

- `CHROME_EXECUTABLE_PATH`: explicit path to a Chrome or Chromium executable
- `CI`, `SKIP_BROWSER_TESTS`: skip browser-dependent tests

In practice, the most important control is whether Chrome is installed and discoverable.

## Common Failure Modes

### Chrome not found

Install Chrome, Chromium, or another supported Chromium-based browser, or set `CHROME_EXECUTABLE_PATH`.

```bash
export CHROME_EXECUTABLE_PATH="/path/to/chrome"
go test ./cmd/churl/...
```

### Slow or flaky browser startup

Increase the test timeout for broader package runs:

```bash
go test -timeout 30m ./...
```

### Need a fast pre-commit pass

Use short mode:

```bash
go test -short ./...
```

## Notes

- There is no repository `Makefile` or Docker-based test harness in the current tree.

This page is about running *this repository's* suite. To use `cdpscripttest`
from your own module — import path, what the dependency costs, and the
build-tag arrangement — see
[Adopting cdpscripttest](/docs/cdpscripttest/adopting).

## Next steps

- [cdpscripttest](/docs/cdpscripttest) — the testing package end to end.
- [cdpscript](/docs/scripting) — authoring the fixtures this runs.
- [Troubleshooting](/docs/troubleshooting) — parallelism and browser-discovery
  failures.
