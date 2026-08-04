---
title: cdpscripttest
description: Run browser scripts under go test — as cdpscript archives through RunCDPScript, or as rsc.io/script fixtures through Test.
icon: flask
---

# `cdpscripttest` — Go-native browser testing

`cdpscripttest` is the testing surface. Its point is that a script you already
have becomes a test without being rewritten: the archive that reproduced a bug
from the shell is the archive that fails the build when the bug returns.

Browser-backed tests sit behind a build tag, so an ordinary `go test ./...`
needs no browser at all:

```bash
go test -tags cdp -p 1 ./cdpscripttest
```

`-p 1` matters — parallel packages contend for the browser and produce failures
that are about the machine, not the code.

## Running a cdpscript archive from a test

This is the path to use for `main.cdp` archives, the dialect `cdpscript` runs.
`RunCDPScript` executes them through the same runtime, so the test and the
command agree:

```go
func TestLogin(t *testing.T) {
	srv := httptest.NewServer(handler)
	defer srv.Close()

	err := cdpscripttest.RunCDPScript(t.Context(), "testdata/login.txtar",
		cdpscripttest.CDPScriptRunOptions{
			Headless: true,
			Env:      []string{"BASE_URL=" + srv.URL},
		})
	if err != nil {
		t.Fatal(err)
	}
}
```

`CDPScriptRunOptions` also carries `Args` (exposed as `ARG1..ARGN` and `ARGC`),
`OutputDir` for artifacts, `Timeout`, `Verbose`, and `TabID`/`Port` to attach to
an existing tab instead of launching one. See `go doc ./cdpscripttest
CDPScriptRunOptions`.

Passing a fixture server's address through `Env` is the normal way a script
reaches a page: there is no variable holding the archive's temporary directory,
so a script cannot `goto` a file embedded beside it.

## Running a directory of fixtures

`Test` discovers archives by glob and runs each as a parallel subtest with its
own tab and its own temporary working directory:

```go
e := cdpscripttest.NewEngine()
cdpscripttest.Test(t, e, allocCtx, srv.URL, "testdata/*.txt", nil)
```

`allocCtx` is a chromedp allocator context from `chromedp.NewExecAllocator`,
and `baseURL` is prepended to the paths in `navigate` commands.

## Two dialects, and the one that bites

`Test` and the `cdpscripttest` **command** run a different dialect from
`RunCDPScript`. Their scripts live in the txtar *comment* section and use
`navigate`, `title`, `eval`, `stdout`, `cmp`, and the `rtc-*` commands, with
`rsc.io/script` syntax: `!` expects failure, `?` allows it, `[cond]` guards a
line.

Handed a `main.cdp` archive, the `cdpscripttest` command finds an empty comment
section, runs nothing, and prints `ok`. A falsified assertion still passes. Use
`RunCDPScript` for those archives and keep the command for comment-section
fixtures. [Write and run scripts](/docs/scripting) shows the reproduction.

## Fixtures should not need the network

A test that depends on a third-party site fails for reasons that have nothing
to do with the code. Serve what the script needs from the test, and keep
workflows against real sites as explicitly live-only examples.

## Next steps

- [Tutorial: your first script](/docs/tutorial-first-script) — write a script, break it, run it as a test.
- [Write and run scripts](/docs/scripting) — the script format and the dialect split.
- [Testing](/docs/testing) — running this repository's own suite.
- `go doc ./cdpscripttest` — the command set, conditions, and every option.
