<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="assets/brand/lockup-dark.svg" />
    <img src="assets/brand/lockup-light.svg" width="380" alt="KinoTab" />
  </picture>
</p>

<p align="center">
  <strong>A 6.7 MB browser CLI &amp; MCP server for AI agents on Termux, Android, and Linux.</strong><br />
  Real pixels. 14 fps motion bursts in one filmstrip image. Zero Playwright. Zero <code>node_modules</code>.
</p>

<p align="center">
  <a href="LICENSE"><img alt="License: MIT" src="https://img.shields.io/badge/license-MIT-0F172A?style=flat-square" /></a>
  <img alt="Go 1.22+" src="https://img.shields.io/badge/go-1.22%2B-38BDF8?style=flat-square&logo=go&logoColor=white" />
  <img alt="Zero dependencies" src="https://img.shields.io/badge/deps-0-0F172A?style=flat-square" />
  <img alt="MCP stdio" src="https://img.shields.io/badge/MCP-stdio%20JSON--RPC-0F172A?style=flat-square" />
  <img alt="Termux & ARM64" src="https://img.shields.io/badge/Termux-ARM64-38BDF8?style=flat-square" />
</p>

---

Playwright wants 400+ MB of browser binaries, breaks on Android's Bionic libc, and chokes on Ubuntu PRoot's `/usr/bin/chromium-browser` snap stub. If you run coding agents on a phone inside Termux, they end up blind — guessing at CSS bugs instead of looking at the actual rendered UI.

**KinoTab fixes that with one static Go binary.** It speaks raw Chrome DevTools Protocol over a pure-Go WebSocket client, hooks straight into **your phone's native Chrome over ADB (0 MB extra install)** or a local Chromium binary, and gives agents everything they need to inspect and debug real UIs:

- **Compact `@e1..@eN` refs** instead of raw DOM dumps (fewer tokens per turn).
- **14 fps motion burst → one `filmstrip.png` contact sheet** with `+ms` timestamps so a vision model inspects a full second of animation in a single image call (plus honest `target_fps` vs `achieved_fps` in `frames.json`).
- **One-call `audit`** for console errors, failed requests (4xx/5xx), horizontal overflow + culprits, broken images, and mobile tap targets under `44×44 px`.
- **Raw pixel diffing (`diff`)** with magenta change highlights and exact bounding boxes.
- **Subtle adaptive corner watermark** stamped post-compositor (never touches DOM/CSS or diff purity), movable (`br|bl|tr|tl`) or disabled with `--no-watermark`.
- **Privacy-first by default:** ephemeral `0700` profiles, capped disk/media caches, orphan OOM reaper, `120s` idle daemon auto-shutdown, secret header/URL redaction, and `kinotab clean --all`.
- **Honest challenge-gate handling:** detects CAPTCHA / verification interstitials, stops immediately (exit code `4`), and hands off to your visible browser UI. KinoTab does not solve or bypass CAPTCHAs.

---

## Install & Run

### Build from source (Go 1.22+, zero external dependencies)

```bash
git clone https://github.com/ItzPhantomm/kinotab.git
cd kinotab
make build
./dist/kinotab doctor
```

Produces one stripped **6.7 MB** static binary (`CGO_ENABLED=0`).

### Connect your phone's native Chrome (0 MB browser install)

1. Open **Android Settings → Developer options → Wireless debugging → Pair device with pairing code**.
2. Pair and connect once:
   ```bash
   adb pair <ip>:<pair_port>
   adb connect <ip>:<connect_port>
   ```
3. Keep Chrome visible on screen (or in split screen with Termux) and run:
   ```bash
   ./dist/kinotab --engine adb --viewport phone open http://localhost:3000
   ./dist/kinotab audit
   ./dist/kinotab snap --annotate check.png
   ./dist/kinotab burst --fps 14 --duration 1s --sheet
   ./dist/kinotab close
   ```

Desktop / remote Chrome works the same way:

```bash
google-chrome --remote-debugging-port=9222
kinotab --engine attach open http://localhost:3000
```

Clean all temp profiles, sockets, and captures anytime:

```bash
kinotab clean --all
```

---

## Commands

| Command | What it does |
| :--- | :--- |
| `kinotab doctor` | Checks OS, RAM, disk, snap stubs, ADB, CDP, and `ffmpeg`/`img2webp` |
| `kinotab open <url>` | Navigates and prints compact `@e1..@eN` interactive refs |
| `kinotab snap [--full] [--annotate] [out.png]` | Captures PNG screenshot with optional `@eN` boxes |
| `kinotab burst [--fps 14] [--duration 1s] [--format webp\|gif\|mp4]` | Captures motion frames into `filmstrip.png` + `frames.json` |
| `kinotab click <@ref\|css>` / `fill` / `type` / `hover` / `press` / `scroll` | Drives page interactions (touch events on mobile viewports) |
| `kinotab audit` | Reports console errors, 4xx/5xx, horizontal overflow, broken images, small tap targets |
| `kinotab console` / `network` | Shows captured logs (auth/cookie headers and secret query params redacted) |
| `kinotab diff <before.png> <after.png> [diff.png]` | Pixel-diffs two screenshots and prints changed % + bounding box |
| `kinotab mcp [init claude\|cursor\|codex\|gemini]` | Runs stdio MCP server (8 tools) or prints config |
| `kinotab close` / `kinotab clean --all` | Tears down session and wipes ephemeral data |

Pass `--json` before any command for strict machine-readable output.

---

## MCP Setup

```bash
kinotab mcp init claude   # JSON config (Claude Code, Cursor, Gemini, generic MCP)
kinotab mcp init codex    # TOML config (Codex CLI)
```

Also ships a ready-to-drop agent skill at [`skills/kinotab/SKILL.md`](skills/kinotab/SKILL.md).

---

## Project Layout

```text
cmd/kinotab/main.go        # Minimal entrypoint
core/
  browser/                 # Session orchestration, actions, mobile touch clicks
  capture/                 # Screenshots, 14fps burst, filmstrip, watermark, pixel diff
  cdp/                     # Pure-Go RFC 6455 WebSocket + CDP JSON-RPC client
  cli/                     # CLI router, flags, human & JSON formatters
  config/                  # Defaults, viewport presets, exit codes
  daemon/                  # Loopback Unix-socket daemon (0600, 120s idle TTL)
  doctor/                  # Termux/PRoot probe, snap-stub detector, media checks
  engine/                  # auto | adb | attach | system drivers
  guard/                   # URL policy, secret redaction, challenge-gate detector
  inspector/               # @eN refs, console/network buffers, UI audit
  mcp/                     # Stdio JSON-RPC 2.0 MCP server (8 tools)
  privacy/                 # Ephemeral 0700 profiles, cache cap, OOM orphan reaper
assets/brand/              # Flat geometric SVGs (logo + dark/light lockups)
docs/                      # Architecture, Termux guide, MCP setup
scripts/                   # Universal installer + zero-dep npx wrapper
tests/                     # Unit tests, HTML fixtures, integration-tagged E2E test
```

See [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md), [docs/TERMUX_GUIDE.md](docs/TERMUX_GUIDE.md), and [docs/MCP_SETUP.md](docs/MCP_SETUP.md).

---

## License

[MIT](LICENSE)
