---
title: Reports and artifacts
description: Per-script and combined Markdown reports pairing each script with its log and images, rendering them to HTML, and redacting the environment first.
icon: file-lines
---

# Reports and artifacts

A browser test that only reports pass or fail throws away most of what it saw.
`cdpscripttest` can emit a Markdown report pairing each script's source with its
command log and the artifacts it produced — which turns a failing run into
something a person, or an agent, can read without rerunning it.

```go
import (
	"github.com/tmc/cdp/cdpscripttest"
	"github.com/tmc/cdp/cdpscripttest/report"
)

scripts, err := cdpscripttest.ReportManifest(files)
if err != nil {
	t.Fatal(err)
}
w, err := report.NewWriter(report.Options{
	Dir:      reportDir,
	HTML:     true,
	Combined: true,
}, scripts)
if err != nil {
	t.Fatal(err)
}
defer w.Close()
```

The command log is what `Engine.Execute` writes to its `io.Writer`, so capture
it in a `strings.Builder` rather than discarding it.

## Combined and per-script reports

`report.NewWriter` takes the full script manifest up front and writes an
initial `index.md` (and `index.html` when `HTML: true`) listing every overview
script as pending. As each script finishes, call `Update`:

```go
err = w.Update(report.Script{
	Name:        name,
	Source:      archive.Comment,
	Log:         log,
	ArtifactDir: scriptArtifacts,
	Failed:      failed,
})
```

Each `Update` writes `<ArtifactDir>/report.md` (and `report.html` when
`HTML: true`) and refreshes the combined index, so a run that crashes halfway
still leaves a readable report covering what completed. `report.Writer` is not
safe for concurrent use — serialize `Update` calls when running parallel tests.
Add `# report:detail` to a script's leading comment block to give it its own
`report.md` while keeping it out of the combined index.

For Go tests, `-emit-cdp-report`, `-emit-cdp-report-html`, and
`-emit-cdp-report-combined` write reports into the active artifact tree. To
write a self-contained report tree with native HTML in a chosen directory, use:

```bash
go test -p 1 -parallel 1 -tags cdp ./cdpscripttest \
  -cdp-report-dir=./report \
  -emit-cdp-report-html \
  -emit-cdp-report-combined
```

This writes `index.md` and `index.html` at `./report`, with each fixture's
`report.md`, `report.html`, and artifacts in `./report/<fixture>/`.
`-cdp-report-dir` takes precedence over the usual artifact-root selection;
without it, `-emit-cdp-report-html` writes HTML alongside Markdown in whatever
artifact root is active.

## Rendering to HTML

`cdpscripttest/report` renders HTML directly with `html/template`. HTML pages
use relative links to the existing artifact tree, so no converter or asset-copy
step is required.

## What ends up in a report, and what to redact

`report.Writer` takes the script source and the execution log. It does not
serialize the environment, so a credential in `os.Environ()` does not land in a
report merely by being there.

The leak path is the **log**. Anything a script prints is captured, so a fixture
that runs `env`, echoes a variable, or evaluates JavaScript that returns a token
puts that value into the report — which then gets committed, rendered to HTML,
and attached to pull requests.

Two defenses, and you want both. Do not print secrets from a fixture. And when a
run's report will be shared, filter the environment you hand the runner so a
careless `env` cannot expose anything:

```go
func sanitize(env []string) []string {
	out := make([]string, 0, len(env))
	for _, kv := range env {
		k, v, ok := strings.Cut(kv, "=")
		if !ok {
			continue
		}
		if sensitive(k) {
			out = append(out, k+"=[redacted]")
			continue
		}
		out = append(out, k+"="+v)
	}
	return out
}
```

Treat a key as sensitive when it contains `TOKEN`, `SECRET`, `PASSWORD`,
`COOKIE`, or `PRIVATE_KEY`, or ends in `_KEY` or `_API`. That list is a floor,
not a guarantee — a key named `github_pat` passes all of those checks. Prefer an
allowlist when the report is published.

The same caution applies to captures: a HAR of an authenticated session contains
the headers that made it authenticated. See
[Capture network traffic](/docs/capturing-traffic).

## Coverage

Native fixture execution starts CDP coverage collection by default and writes
`coverage.json` into each script's artifact directory. That is why the file
appears next to your screenshots without anyone asking for it.

```bash
CDPSCRIPTTEST_COVERAGE=0 go test -tags cdp ./...   # also 'false', 'off'
```

Coverage only records JavaScript that executed, so a server-rendered page with
little script produces a near-empty file — expected, not a failure.

## Artifact layout

Screenshots, baselines, GIFs, and reports share one artifact directory per
script. Resolution order and the flat `CDPSCRIPTTEST_ARTIFACTS` layout are
covered in [Visual testing](/docs/cdpscripttest/visual).

Keep the artifact root out of the committed tree unless it holds baselines you
mean to keep. A run that clears its artifact root each time cannot accumulate
baselines — every comparison becomes a first run, and first runs always pass.

## Next steps

- [Visual testing](/docs/cdpscripttest/visual) — where baselines live.
- [Agentic workflows](/docs/cdpscripttest/agentic) — reports as agent-readable evidence.
