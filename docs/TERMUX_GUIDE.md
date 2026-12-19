# Termux & Android ARM64 Guide

KinoTab is designed specifically for Android phones running **Termux** or **PRoot-Distro**.

## Option A — Zero-Install Native Android Chrome (Recommended)

Uses the Chrome browser already installed on your phone: **0 MB extra browser download**, real mobile GPU rendering, real system fonts.

1. Open **Settings → Developer options → Wireless debugging**.
2. Tap **Pair device with pairing code** and run in Termux:
   ```bash
   adb pair <ip>:<pair_port>
   adb connect <ip>:<connect_port>
   adb devices
   ```
3. Make sure **Chrome** is open on your phone.
4. Run:
   ```bash
   kinotab doctor
   kinotab --engine adb open http://localhost:3000
   kinotab snap --annotate check.png
   kinotab burst --fps 14 --duration 1s --sheet
   kinotab close
   ```

## Option B — Local Termux Chromium

On native Termux (outside Ubuntu PRoot-Distro):
```bash
pkg install x11-repo && pkg install chromium
kinotab --engine system open http://localhost:3000
```

> Note: Inside Ubuntu PRoot-Distro, `/usr/bin/chromium-browser` is commonly a broken snap wrapper script. `kinotab doctor` detects and skips it automatically.

## Reclaiming Space After Sessions

```bash
kinotab close         # closes tab/browser and deletes ephemeral profile
kinotab clean --all   # wipes temp dirs, stale sockets, and captured media
```
