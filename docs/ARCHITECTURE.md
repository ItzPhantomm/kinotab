# Architecture

KinoTab is organized into focused, zero-dependency Go packages under `core/` with a minimal CLI entrypoint at `cmd/kinotab/main.go`.

## Data Flow

1. **CLI (`core/cli`) or MCP (`core/mcp`)** parses user or agent intent and applies typed defaults from `core/config`.
2. **Warm Daemon (`core/daemon`)** listens on a `0600` loopback Unix domain socket (`daemon.sock`) so sequential CLI calls share one active tab without cold-starting a browser every command. Idle timeout (`120s` default) tears down sessions automatically.
3. **Privacy & Guard (`core/privacy`, `core/guard`)** reap orphaned session profiles from prior OOM kills, allocate isolated `0700` temp dirs, cap caches, redact sensitive headers/query params, enforce URL policy, and detect CAPTCHA / challenge gates without bypassing them.
4. **Engine (`core/engine`) & CDP (`core/cdp`)** connect via a pure-Go RFC 6455 WebSocket client to either:
   - `attach` (existing `http://` or `ws://` DevTools endpoint),
   - `adb` (native Android Chrome via `adb forward tcp:9222 localabstract:chrome_devtools_remote`), or
   - `system` (verified non-stub local Chromium binary with lean memory/cache flags).
5. **Inspector (`core/inspector`)** builds compact `@e1..@eN` interactive element refs, tracks bounded console/network logs, and runs single-call UI audits.
6. **Capture (`core/capture`)** performs PNG screenshots, post-compositor `@eN` annotations, luminance-adaptive corner watermarking, raw-buffer pixel diffing, and 14 fps `Page.startScreencast` burst capture with contact-sheet filmstrip generation and optional `img2webp`/`ffmpeg` export.

## Exit Codes

| Code | Meaning |
| ---: | :--- |
| `0` | Success |
| `1` | Runtime error |
| `2` | CLI usage / invalid flag |
| `3` | No usable browser engine detected |
| `4` | Challenge / CAPTCHA gate detected (human handoff required) |
| `5` | Timeout |
