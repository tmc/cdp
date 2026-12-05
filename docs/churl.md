# churl

`churl` fetches a URL with Chrome and writes the rendered result. Because it executes JavaScript in a real Chromium-based browser, single-page applications return their rendered DOM rather than an empty shell.

For the full flag list and defaults, run `churl --help` or `go doc github.com/tmc/cdp/cmd/churl`.

## Install

```bash
go install github.com/tmc/cdp/cmd/churl@latest
```

`churl` auto-detects Chrome, Chromium, Brave, Edge, Opera, or Vivaldi. Override with `--chrome-path` or `CHROME_EXECUTABLE_PATH`.

## Common Workflows

### Fetch, Extract, and Capture

```bash
# Rendered HTML to stdout or a file
churl https://example.com
churl -o page.html https://example.com

# Extracted text or structured JSON
churl --output-format=text https://example.com
churl --output-format=json https://example.com | jq -r '.title'

# Full network activity as HAR
churl --output-format=har https://example.com > capture.har
```

### Waiting for SPAs and Injecting Scripts

```bash
# Wait for a selector before extracting
churl --output-format=text --wait-for "[data-app-ready='true']" https://spa.example.com

# Disable network-idle wait for pages with continuous polling
churl --wait-network-idle=false --wait-for ".loaded" https://polling.example.com

# Inject JS before/after load
churl --script-before "window.DEBUG = true" \
  --script-file-after analyze.js \
  https://example.com
```

### Profiles, Headers, and Methods

```bash
# POST JSON with headers
churl -X POST -H "Content-Type: application/json" \
  -d '{"name":"alice"}' https://api.example.com/users

# Reuse cookies/storage from a local Chrome profile (copies the profile;
# changes made during the run are not written back)
churl --profile "Default" https://authenticated.example.com
```

## Anti-Bot Challenges

Some sites gate content behind an anti-bot interstitial such as Cloudflare's "Just a moment..." page. By default (`--wait-for-challenge=true`), `churl` detects these interstitials and waits (up to `--stable-timeout`) for the challenge to redirect to the real content.

Headless Chrome rarely passes these challenges. When a default headless run gets stuck on an interstitial, `churl` automatically relaunches a headed browser and retries — a real window solves the challenge, so the plain command still returns the real content:

```bash
# Detects the challenge and retries headed automatically
churl --output-format=text https://example.com/protected

# Skip the wait and headed retry; return the interstitial HTML immediately
churl --wait-for-challenge=false https://example.com/protected
```

If even a headed browser cannot clear the challenge, `churl` reports this on stderr and returns whatever the page currently shows. With `--remote-host`, `churl` cannot relaunch the browser, so it skips the headed retry.

## Remote Chrome

Connect to an existing browser started with `--remote-debugging-port=9222` (locally, over SSH, or in Docker):

```bash
churl --remote-host=server.example.com --remote-port=9222 https://example.com
churl --remote-host=server.example.com --list-tabs
churl --remote-host=server.example.com --remote-tab="CDC7F2B..." https://example.com
```

## Proxies

`churl` supports HTTP/HTTPS (`--proxy`) and SOCKS5 (`--socks5-proxy`) proxies via Chrome's native proxy flags, with optional `--proxy-user` authentication and `--proxy-bypass` host lists:

```bash
# HTTP proxy with bypass list
churl --proxy http://proxy.example.com:8080 \
  --proxy-bypass "localhost,127.0.0.1,*.internal.example" \
  https://example.com

# SOCKS5 proxy over an SSH dynamic tunnel (first run: ssh -D 8080 user@server)
churl --socks5-proxy socks5://localhost:8080 https://example.com

# Proxy with authentication
churl --proxy http://proxy.example.com:8080 \
  --proxy-user username:password \
  https://example.com
```

Use `--verbose` to inspect the active proxy server, auth status, and bypass list.

> **Credential caveat:** Passing credentials via `--proxy-user` or `-u` puts them in process argv, where they are visible in `ps` output on multi-user machines.

## Exit Codes

`churl` exits `0` on success and `1` on any error.
