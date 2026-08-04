---
title: Differential capture
description: Status of the differential capture mode — recording is a no-op and comparison fails, so the feature is not usable today.
icon: code-compare
---

# Differential capture

Differential capture is intended to record named captures and compare them, so
you can see what changed between two runs of the same page.

<Warning>
**This feature does not work today.** Recording a capture does not record
anything, and comparing two captures fails. Do not build on it. This page
documents the current state rather than the intended one; see
[Known issues](/docs/known-issues).
</Warning>

## What actually happens

`-diff-mode` registers a capture and returns without launching a browser or
recording traffic. (The `localhost:8099` fixture below is the demo server from
the [Quickstart](/docs/quickstart).)

```bash
chrome-to-har -headless -diff-mode -url http://localhost:8099/ -capture-name baseline
```

```
Differential mode enabled
Created capture: baseline (ID: 20260804-151559-439b8e79)
Capture will be completed by the normal HAR recording process
To compare with another capture, use: -compare-with <capture-id> -baseline 20260804-151559-439b8e79
```

The second line is aspirational: nothing completes the capture. `-list-captures`
shows it permanently unfinished:

```bash
chrome-to-har -list-captures
```

```
Available captures (7):
  ID: 20260804-151559-439b8e79
  Name: baseline
  URL: http://localhost:8099/
  Timestamp: 2026-08-04 15:15:59
  Status: recording
  Entries: 0
  Size: 0 B
  … 6 more, all in the same state
```

Because no HAR is ever written, comparison fails:

```bash
chrome-to-har -baseline 20260804-151559-439b8e79 \
	-compare-with 20260804-151559-acc9ac41 -diff-output r.txt -diff-format text
```

```
comparing captures: loading baseline HAR: reading HAR file:
open /var/…/chrome-to-har-diff/20260804-151559-439b8e79.har: no such file or directory
```

No report is written. Note that the process still exits 0 on the recording
step, so a pipeline that shells out to it will not notice.

In the source, `runDifferentialMode` creates the capture and returns `nil`
without recording (`cmd/chrome-to-har/main.go`), and `CompleteCapture`
(`internal/differential/controller.go`) has no caller outside its own tests.

## What to do instead

To compare two runs today, capture each one normally and diff the archives
yourself:

```bash
chrome-to-har -headless -url http://localhost:8099/ -wait-for '#done' -output before.har
# make the change
chrome-to-har -headless -url http://localhost:8099/ -wait-for '#done' -output after.har

diff <(jq -r '.log.entries[].request.url' before.har | sort) \
     <(jq -r '.log.entries[].request.url' after.har  | sort)
```

That answers the common question — which requests appeared or disappeared —
without the differential machinery.

For the flags that exist, see `go doc ./cmd/chrome-to-har`. They parse and are
accepted; they just do not produce a comparison.

## Next steps

- [Capture network traffic](/docs/capturing-traffic) — the single-capture
  workflow, which does work.
- [Known issues](/docs/known-issues) — this and other open bugs.
