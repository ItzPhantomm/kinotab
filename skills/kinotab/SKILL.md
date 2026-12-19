---
name: kinotab
description: Use KinoTab to visually inspect, interact with, audit, screenshot, burst-capture (14fps filmstrip), and pixel-diff web apps from Termux, Android ARM64, or Linux using zero-install native Chrome or a local Chromium binary.
---

# KinoTab Agent Workflow

Use `kinotab` whenever you need to verify UI changes, debug layout bugs, capture animations, or check console/network errors on local or live web apps.

## Quick Loop

1. Check readiness (first run only):
   `kinotab doctor`
2. Open the app on a phone viewport and read `@eN` refs:
   `kinotab --viewport phone open http://localhost:3000`
3. Audit common UI/runtime bugs in one call:
   `kinotab audit`
4. Capture a screenshot (add `--annotate` to see `@eN` boxes):
   `kinotab snap --annotate before.png`
5. Record motion bugs (dropdown flicker, modal bounce, transitions) as one 14 fps filmstrip image:
   `kinotab burst --fps 14 --duration 1s --sheet`
6. Interact with refs:
   `kinotab click @e2` / `kinotab fill @e1 "hello@example.com"` / `kinotab scroll down`
7. After fixing CSS/JS, verify with raw pixel diff (`--no-watermark` for clean diffs):
   `kinotab --no-watermark snap after.png`
   `kinotab diff before.png after.png diff.png`
8. Always close & wipe ephemeral data when done:
   `kinotab close` (or `kinotab clean --all`)

## Important Rules
- Pass `--json` before commands when parsing structured output programmatically.
- Exit code `4` means a CAPTCHA / human-verification gate was detected — stop immediately and hand off to the user in their visible browser; never try to bypass it.
- Keep captures clean by running `kinotab clean --all` when temporary artifacts are no longer needed.
