# Differential Capture Mode

`chrome-to-har` differential capture mode records named HAR snapshots of a page and diffs them to surface added/removed/modified requests, resource size changes, performance deltas, and optional page state changes.

For the full flag list and defaults, run `chrome-to-har --help` or `go doc github.com/tmc/cdp/cmd/chrome-to-har`.

## Workflows

### Compare Two Versions (A/B or Pre/Post Deploy)

```bash
# Capture baseline
chrome-to-har --diff-mode --url https://app.example.com \
  --capture-name "pre-deploy" \
  --capture-labels "env=prod,deploy=before"

# Capture comparison
chrome-to-har --diff-mode --url https://app.example.com \
  --capture-name "post-deploy" \
  --capture-labels "env=prod,deploy=after"

# Generate diff report filtered by significance
chrome-to-har --baseline pre-deploy --compare-with post-deploy \
  --diff-output regression-report.html \
  --min-significance medium
```

### Manage Captures and Track State

```bash
# Include DOM/storage/viewport state tracking
chrome-to-har --diff-mode --url https://example.com \
  --capture-name "morning" --track-states

# Emit machine-readable JSON
chrome-to-har --baseline morning --compare-with evening \
  --diff-output diff.json --diff-format json

# List or remove stored captures
chrome-to-har --list-captures
chrome-to-har --delete-capture <capture-id>
```

Use `--diff-work-dir` to isolate capture storage per run or CI job, and `--verbose` when diagnosing empty or missing captures.

## Report Formats

Select with `--diff-format`:

- **`html`** (default): interactive summary with network, resource, and performance comparisons.
- **`json`**: structured diff payload for scripts and CI gates.
- **`text`**: concise terminal summary.
- **`csv`**: request-level tabular rows for spreadsheets or statistical analysis.

## Significance Levels

Filter noise with `--min-significance` (`low`, `medium`, `high`).

For a changed request:

- **High**: any status code change, or a size change over 50%.
- **Medium**: a time change over +100% or under -50%.
- **Low**: everything else.

For a changed resource:

- **High**: a size change over 25%.
- **Medium**: a load-time change over +50% or under -30%.
- **Low**: everything else.
