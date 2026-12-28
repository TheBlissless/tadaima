# Tadaima

A tiny, dependency-free native Discord Rich Presence **host** for Windows — built side by side in **Go**, **Rust**, and **C#** for comparison. The Go version is complete first.

Tadaima is site-agnostic: browser extensions watch their site, POST the activity to `http://127.0.0.1:3721/activity`, and Tadaima forwards it to Discord over the local IPC pipe. The built-in **Miruro** presence works with the unmodified [`miruro-rpc-extension`](miruro-rpc-extension) in this repo; other sites can be added later with their own extension plus a manifest — no app changes or rebuild.

## Features

- **Zero external Go modules** — pure standard library, single static ~7 MB executable, ~17 MB working set.
- **Tray icon** (colored when enabled, grayscale when disabled) with:
  - Enabled toggle, Start with Windows (HKCU Run, no admin), Auto-update
  - Presences submenu (per-plugin enable/disable)
  - Open Dashboard, Check for Updates, View Log, Exit
- **Dashboard** at `http://127.0.0.1:3721/` — live status, toggles, installed presences, store catalog, update controls, log path.
- **Full event-trace log** `tadaima.log` beside the executable: every function entry/exit, HTTP request/body, IPC frame, and config change. Rotates at 4 MiB with 2 backups; level configurable via `log_level` (`trace` by default).
- **Self-updater** checks GitHub Releases every 6 hours (or on demand), verifies the release zip with SHA-256 from `checksums.txt`, swaps `tadaima.exe` atomically, and restarts — no elevated permissions.
- **Plugin / store architecture** — built-in Miruro manifest plus `plugins/*.json` manifests and a hosted catalog (`presences/catalog.json`), installable from the dashboard with SHA-256 verification. Ready for a built-in store of presences for other sites.

## Install

Download `tadaima-go-setup.exe` from the [latest release](https://github.com/TheBlissless/tadaima/releases/latest) and run it. It installs **per-user** to:

```
%LOCALAPPDATA%\Programs\tadaima
```

No administrator rights or UAC prompt. Creates Start Menu shortcuts and optional desktop shortcut, registers an uninstaller in Settings → Apps, and can launch at sign-in via the tray option. If the predecessor `mrpc` build is installed, the installer removes it (including its autostart entry).

For manual/portable use, extract `tadaima-go-windows-amd64.zip` anywhere and run `tadaima.exe`.

Discord App ID: `1577062623277490327`.

## Browser extensions

Any extension can talk to Tadaima. Load the Miruro one from `miruro-rpc-extension/` via `chrome://extensions` → **Load unpacked** (v1.0.0+). It builds the complete activity for every page state — watch (title, episode line, cover, elapsed/remaining timestamps), anime details, search, and browsing screens — and relays it through its background worker, because Chrome's Local Network Access policy blocks page fetches to `127.0.0.1`.

Payload format:

- Normal activity JSON: `type` (0 Playing, 3 Watching), `details`, `state`, `largeImageKey`, `largeImageText`, `startTimestamp` / `endTimestamp` (milliseconds, converted for Discord), `statusDisplayType`.
- Clear presence: `{"clear":true}`.

Optional routing hints so future multi-site extensions select the right plugin: `X-Tadaima-Plugin` / `X-Tadaima-Origin` headers or `plugin` / `origin` JSON fields (the legacy `X-MRPC-*` headers are also accepted). When omitted, the built-in Miruro presence is used.

### Multiple tabs

With several Miruro tabs open, only the **most recently opened tab** drives the presence — the extension's background worker enforces this (Chrome tab IDs increase over time, so the highest live ID wins). When that tab is closed or navigates away, the next newest tab takes over immediately instead of the presence dropping or flickering between tabs.

### Can two activities show at once?

No. Discord renders **one** rich presence activity per user at a time — every `SET_ACTIVITY` overwrites the previous one, so two sites can't be displayed simultaneously. Multiple extensions can be connected to Tadaima at once; the host and extensions simply arbitrate which single activity is shown (even registering two Discord applications would only make them overwrite — i.e. flicker between — each other). Tadaima's per-plugin enable/disable and the store architecture are there so any one of your installed site presences can take that slot.

## Configuration

`config.json` sits beside `tadaima.exe` and is created automatically on first run:

```json
{
  "client_id": "1577062623277490327",
  "enabled": true,
  "start_with_windows": true,
  "auto_update": true,
  "log_level": "trace",
  "catalog_url": "https://raw.githubusercontent.com/TheBlissless/tadaima/main/presences/catalog.json",
  "bridge_port": 3721
}
```

`disabled_presences` is added when individual plugins are turned off from the tray or dashboard.

## Store / additional presences

Presence manifests are declarative JSON files dropped into `plugins/` or installed from the catalog in the dashboard. See [`presences/anilist.json`](presences/anilist.json) for the format and [`presences/catalog.json`](presences/catalog.json) for the catalog schema. Downloads require HTTPS and verify SHA-256 when provided.

## Build from source

Requires Go 1.26+ (Windows) and NSIS 3.11 (downloaded automatically if missing):

```powershell
powershell -ExecutionPolicy Bypass -File go\scripts\build.ps1 -Version 1.0.0
```

Outputs into `go/build/`:

| File | Purpose |
| --- | --- |
| `tadaima.exe` | Standalone GUI-less tray host (`-H=windowsgui -s -w`) |
| `tadaima-go-setup.exe` | Per-user NSIS installer |
| `tadaima-go-windows-amd64.zip` | Portable archive + auto-updater asset (`tadaima.exe`, icons) |
| `checksums.txt` | SHA-256 of the release assets |

## Status

| Language | Status |
| --- | --- |
| Go | Complete (this version) |
| Rust | Planned |
| C# | Planned (.NET SDK required to build) |
