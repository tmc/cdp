# CDP CLI Basics

The `cdp` CLI (`cmd/cdp`) provides Chrome DevTools Protocol interaction via an interactive REPL, one-shot flags, MCP server (`cdp --mcp`), or scripted automation (`cdp run` / `cdpscript`).

## Modes of Operation

### 1. Interactive REPL

Launch the interactive shell to type CDP commands directly:

```bash
# Launch or attach to a browser (add -headless for a headless launch)
cdp

# Connect to an already-running Chrome with remote debugging
cdp --remote-host localhost --remote-port 9222 --shell

# Verbose output for debugging
cdp -verbose
```

At the `cdp>` prompt, type commands like `goto`, `click`, `screenshot`, etc.

### 2. Script Mode (txtar)

Execute automation scripts bundled as txtar archives:

```bash
cdp run script.txtar
cdp run -v --output /tmp/artifacts script.txtar
cdp run --tab <tab-id> --port 9222 script.txtar
```

## Browser Connection

By default cdp attaches to a browser already listening on the debug port and
otherwise launches one, headed unless `-headless` is set. Pass
`-auto-discover=false` to always launch. To connect to a browser started with
`--remote-debugging-port`, use `--remote-host` and `--remote-port`, and add
`--tab <id>` to pick a tab (`cdp attach` prints the IDs).

Browser discovery order on macOS: Brave > Chrome Canary > Chrome > Chrome Beta > Chrome Dev > Chromium > Edge, then Edge Beta, Edge Dev, Vivaldi, Opera, and Chrome for Testing.

## Existing Browser Attach

Use `cdp attach` before guessing at tab IDs. It probes DevTools endpoints and prints exact commands for attachable page targets:

```bash
cdp attach
cdp attach -port 9222
cdp attach -host localhost -port 9222 -format json
```

The text output includes commands shaped like:

```bash
cdp --remote-host localhost --remote-port 9222 --tab <target-id> --shell
```

For one-shot inspection against a known tab, use the same host, port, and tab ID:

```bash
cdp --remote-host localhost --remote-port 9222 --tab <target-id> --await --format json --js 'document.title'
```

For txtar automation against an existing tab, use the script command's `--tab` and `--port` flags:

```bash
cdp run --tab <target-id> --port 9222 script.txtar
cdpscript --tab <target-id> --port 9222 script.txtar
```

`--remote-tab <id-or-url>` selects a tab by ID or URL and takes effect only with `--remote-host`; `--tab` wins when both are set. For agent workflows, prefer `cdp attach` output or the explicit `--remote-host --remote-port --tab` form so the target is visible and reproducible.

## Profiles And Auth State

There are two supported ways to work with logged-in browser state:

```bash
cdp --list-profiles
cdp --use-profile "Default" --url https://example.com --shell
cdp --use-profile "Default" --cookie-domains example.com --har /tmp/session.har --url https://example.com
```

`--use-profile` copies the named browser profile into a temporary working directory and launches Chrome/Brave against that copy. It is useful for reusing cookies without mutating the original profile, and `--cookie-domains` narrows copied cookies when that is enough.

`--use-profile` does not attach to an already-running browser using that profile. When the task depends on the exact live logged-in browser state, use `cdp attach` and the `--remote-host --remote-port --tab` command it prints.

## Interactive REPL Commands

The tables below cover the interactive `cdp>` REPL. Many commands here are
**REPL-only** or have different semantics in `cdpscript` (`cdp run` /
`cdpscript`). Notably:

- **REPL-only:** `eval`, `mobile`, `desktop`, `tablet`, `darkmode`, `lightmode`,
  `offline`, `online`, `cookies`, `setcookie`, `deletecookie`, `clearcookies`,
  `block`, `localStorage`, `setLocal`, `getLocal`, `clearLocal`,
  `sessionStorage`, `text`, `attr`, `clear`, `focus`, `submit`, `hover`.
- **Different meaning in REPL vs `cdpscript`:**
  - `source` prints full page HTML in the REPL; in `cdpscript`, `source <file>`
    includes another `.cdp` script.
  - `log <msg>` runs `console.log` in the page in the REPL; in `cdpscript`,
    `log <msg>` prints a script log line to stdout.

For the authoritative `cdpscript` command set, see
[writing-cdp-scripts/references/script-format.md](../../writing-cdp-scripts/references/script-format.md).

### Navigation (REPL & Script)
| Command | Aliases | Description |
|---------|---------|-------------|
| `goto <url>` | `go`, `nav` | Navigate to URL |
| `reload` | `refresh`, `r` | Reload page |
| `back` | `b` | Go back |
| `forward` | `f`, `fwd` | Go forward |
| `stop` | `s` | Stop loading |

### DOM Interaction (REPL)
| Command | Description |
|---------|-------------|
| `click <selector>` | Click an element |
| `fill <selector> <text>` | Fill input field |
| `type <selector> <text>` | Type into element |
| `hover <selector>` | Hover over element *(REPL-only)* |
| `press <key>` | Press keyboard key (Enter, Tab, etc.) |
| `clear <selector>` | Clear input field *(REPL-only)* |
| `focus <selector>` | Focus element *(REPL-only)* |
| `submit <selector>` | Submit a form *(REPL-only)* |

### Page Info (REPL)
| Command | Description |
|---------|-------------|
| `title` | Get page title |
| `url` | Get current URL |
| `html [selector]` | Get HTML content |
| `text <selector>` | Get text content *(REPL-only; use `extract` in scripts)* |
| `attr <selector> <attr>` | Get attribute value *(REPL-only)* |
| `source` | Get full page HTML *(REPL-only; in scripts `source` includes a `.cdp` file)* |
| `render [selector]` | Render page/element as markdown |

### JavaScript Execution (REPL)
| Command | Description |
|---------|-------------|
| `eval <code>` | Evaluate and print result *(REPL-only; aliases: `js`, `exec`)* |
| `jsfile <path>` | Execute JS from file |

### Output & Waiting (REPL)
| Command | Description |
|---------|-------------|
| `screenshot [file]` | Capture screenshot |
| `pdf [file]` | Save as PDF |
| `log <message>` | Call `console.log` in page *(in scripts, `log` prints to stdout)* |
| `wait <selector>` | Wait for element |
| `wait <duration>` | Wait for time (e.g., `2s`, `500ms`) |

### Emulation, Network & Storage (REPL-only)
| Category | Commands |
|----------|----------|
| Emulation | `mobile` (375x812), `desktop` (1920x1080), `tablet` (768x1024), `viewport <w> <h>`, `darkmode`, `lightmode`, `offline`, `online` |
| Network | `cookies`, `setcookie <name> <val>`, `deletecookie <name>`, `clearcookies`, `block <pattern>` |
| Storage | `localStorage`, `setLocal <key> <val>`, `getLocal <key>`, `clearLocal`, `sessionStorage` |

Note: `viewport <w> <h>` is also available in `cdpscript`; the other emulation,
network, and storage commands above are REPL-only.

## Help System

In interactive mode:
- `help` - Show all commands
- `help <command>` - Detailed help for a command
- `list` - List all commands
- `search <term>` - Search for commands

## REPL Examples

```
# Navigate and extract title
goto https://example.com
wait h1
title

# Fill a form
goto https://example.com/login
fill #username user@test.com
fill #password secret123
click button[type="submit"]
wait #dashboard

# Take mobile screenshot (REPL)
mobile
goto https://example.com
screenshot mobile-view.png
desktop
```
