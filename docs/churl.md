---
title: churl
description: Fetch a URL through a real browser so JavaScript runs, then print the rendered HTML, text, or JSON — with an optional HAR alongside.
icon: download
---

# `churl` — fetch with a browser behind it

`churl` is shaped like `curl`, but every request runs in a real browser. That
is the whole point: a page that renders its content from JavaScript comes back
rendered, not as the empty shell `curl` would print.

```bash
churl https://example.com
```

```html
<html lang="en"><head><title>Example Domain</title>…
```

The default output is the rendered HTML — the DOM after scripts ran, not the
bytes the server sent.

## Output formats

```bash
churl --output-format=text https://example.com
churl --output-format=json https://example.com
churl --har capture.har https://example.com     # any format, plus a HAR
churl -o page.html https://example.com
```

`json` returns `url`, `title`, and `content`. `text` is the extracted text, and
it currently includes the contents of `<style>` elements — a page's CSS appears
as a line of text near the top. Pipe it through your own filter if that
matters.

`--har` works alongside any format and does write the file, unlike
`cdp -har` on its attach path ([issue 0d](/docs/known-issues)).

## Waiting for the page to settle

A rendered page is only worth reading once it has stopped changing. `churl`
waits for network idle by default, and takes two more explicit signals:

```bash
churl --wait-for '#app-root' https://app.example.com
churl --stable-timeout 60 https://slow.example.com
```

`--wait-for-challenge` is on by default and waits out anti-bot interstitials
such as Cloudflare's.

## Proxies

Full coverage is on its own page — including the `<-loopback>` behavior that
makes `localhost` URLs fail as soon as you set `--proxy`.

→ [churl behind a proxy](/docs/churl-proxy)

## Blocking, scripts, and WebSockets

`churl` can drop requests inside the browser (`--block-ads`,
`--block-tracking`, `--block-domain`, `--block-regex`), inject JavaScript
before or after load (`--script-before`, `--script-after`, and their
`--script-file-*` forms), and watch WebSocket traffic (`--ws-enabled`,
`--ws-send`, `--ws-wait-for`). These are documented flag-by-flag in `go doc
./cmd/churl`; no page here has verified their workflows end to end.

## What does not work

The wget-style recursion and mirroring flags — `-r`, `-m`, `-l`, `-np`, `-P`
and the rest — are parsed and ignored. `churl` exits 0 and writes nothing. Use
it for single-URL fetches and drive a crawl from a shell loop.
See [Known issues](/docs/known-issues).

## Exit status

- `0` success
- `2` usage error, such as an unknown flag
- `1` everything else, including every proxy and navigation failure

There is no finer failure classification; do not branch on a specific code
beyond these three. Verified against this tree: a proxy that refuses the
connection (`churl --proxy http://127.0.0.1:9 https://example.com`) exits `1`,
and an unknown flag exits `2`.

## When to use something else

- You want the traffic, not the page → [`chrome-to-har`](/docs/capturing-traffic).
- You want to click through something first → [`cdp`](/docs/cdp).
- You want it to run the same way tomorrow → [`cdpscript`](/docs/scripting).

## Next steps

- [churl behind a proxy](/docs/churl-proxy) — proxy, authentication, and bypass.
- [Capture network traffic](/docs/capturing-traffic) — when the HAR is the goal.
- [Command reference](/docs/commands) — `go doc ./cmd/churl` for all 83 flags.
