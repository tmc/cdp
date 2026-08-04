---
title: Write and run scripts
description: Write txtar automation scripts, pass them arguments, run them as Go tests, and debug the ones that fail.
icon: file-code
---

# Writing and running scripts

New to scripts? Start with the [tutorial](/docs/tutorial-first-script), which builds
one from scratch. This page is the working reference for the workflow.


A script is a txtar archive containing a `main.cdp` file whose commands run in
order against a browser. The same archive runs three ways: from the command
line with `cdpscript`, as part of a `cdp` session with `cdp run`, and as a Go
test through the `cdpscripttest` package. That last one is the point — a script
that reproduces a bug becomes the regression test for it without being
rewritten.

For the command set and syntax, see `go doc ./cdpscript` and
[skills/writing-cdp-scripts/references/script-format.md](https://github.com/tmc/cdp/blob/main/skills/writing-cdp-scripts/references/script-format.md).
For the testing commands and conditions, see `go doc ./cdpscripttest`.

## Running a script

```bash
cdpscript script.txtar
cdpscript -o ./artifacts -headless script.txtar
```

Artifacts such as screenshots and PDFs go to `-o`, and the exit status
distinguishes a failed assertion (3) from a broken script (1) and a usage error
(2), so a shell caller can tell "the page was wrong" from "the script was
wrong".

Values containing spaces must be quoted, and URLs containing spaces must be
percent-encoded — arguments split on whitespace, and an unquoted URL is
truncated at the first space rather than rejected.

## Fixtures travel with the script

Because a txtar archive holds several files, a script can carry what it needs.
The extra files are written to a temporary directory that becomes the script's
working directory, so file-taking commands reach them by relative name:

```
-- main.cdp --
goto data:text/html,%3Ch1%3EX%3C/h1%3E
jsfile helper.js
assert text h1 'patched'

-- helper.js --
document.querySelector('h1').textContent = 'patched';
```

That covers filenames, not URLs: there is no variable holding the temporary
directory, so a script run by `cdpscript` cannot `goto` an embedded HTML file.

Under `cdpscripttest`, fixtures are served over HTTP and the base address is
available as `$FIXTURE_BASE_URL`:

```
-- main.cdp --
goto $FIXTURE_BASE_URL/interaction/pages/form-submit.html
wait '#signup-form'
fill '#name' Ada Lovelace
click '#submit'
wait '#result'
```

`$FIXTURE_BASE_URL` is set by the test harness. It is empty under a plain
`cdpscript` run, which turns the `goto` into an invalid URL — see
[Troubleshooting](/docs/troubleshooting).

A self-contained script needs no network, which is what makes it usable as a
test. Scripts that depend on a third-party site belong in the live examples,
not in the fixture suite.

## Arguments and environment

Scripts take positional arguments as `$ARG1`, `$ARG2`, and so on, with `$ARGC`
holding the count, and can read environment variables:

```
# usage: search.txtar <query>
-- main.cdp --
goto https://example.com/search?q=$ARG1
wait '#results'
```

## Control flow stays outside

The syntax comes from `rsc.io/script`: commands run in sequence, `!` expects
failure, `?` allows failure, and `[cond]` guards a command on a condition.

There are deliberately no loops or retries. Anything needing real control flow
belongs in the shell or the Go test that calls the script, rather than in a
second language embedded in the script format.

## Running scripts as tests

`cdpscripttest` runs a directory of scripts under `go test`:

```go
func TestInteraction(t *testing.T) {
	e := cdpscripttest.NewEngine()
	baseURL := startTestServer(t)
	cdpscripttest.Test(t, e, allocCtx, baseURL, "testdata/interaction/*.txtar", nil)
}
```

`$FIXTURE_BASE_URL` in a script points at that test server. To run a single
archive directly rather than a pattern, use `cdpscripttest.RunCDPScript`.

Browser fixtures are behind the `cdp` build tag so an ordinary `go test ./...`
does not need a browser:

```bash
go test -tags cdp -p 1 ./cdpscripttest
```

See [testing.md](/docs/testing) for why `-p 1` matters.

## Working on a script that fails

The `cdpscripttest` command runs scripts outside `go test`, with the tools you
want when something is wrong:

```bash
# Stop at the end of the script and poke at the page
cdpscripttest -i testdata/interaction/form-submit.txtar

# Watch it happen
cdpscripttest -headful testdata/interaction/form-submit.txtar

# Re-run on every edit
cdpscripttest -watch testdata/interaction/form-submit.txtar
```

`-i` leaves the page exactly as the script left it and drops you at a `cdp>`
prompt, which beats adding print statements. For screenshot comparisons,
`-update-golden` rewrites the baselines once you have confirmed the new
rendering is correct.

## Next steps

- [Tutorial: your first script](/docs/tutorial-first-script) — the guided version, if
  you skipped it.
- [Capture network traffic](/docs/capturing-traffic) — recording what the page
  requested while the script drove it.
- [Troubleshooting](/docs/troubleshooting) — the failures scripts hit most often.
- [Testing](/docs/testing) — running the fixture suite.
