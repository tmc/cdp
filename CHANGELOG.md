# Changelog

## v0.2.2 (2026-12-19)

No exported Go API changes relative to `v0.2.1` (verified with `apidiff`).

- Migrate `internal`, `cdpscript`, `cdpscripttest`, `churl`, `cmd/cdp`,
  `cmd/chdb`, `cmd/ndp`, and `cmd/chrome-to-har` to `chromedp` v0.24.3 and
  `cdproto` v0.161.1, dropping the `internal/chromedp` fork.
- Refresh the `cdpproto` snapshot and remove `chromedp` v0.24 migration
  leftovers.
- Replace `html-to-markdown` with an `x/net/html` GFM walker in
  `internal/htmltomd`.
- Speed up `cmd/cdp --list-browsers` by querying `ps -eo args=` instead of
  `ps aux` and bounding browser `--version` probes with a 3-second timeout.
- Remove a hardcoded local directory path in
  `cmd/churl/main_integration_test.go`.
