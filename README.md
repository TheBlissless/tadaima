# Tadaima

A tiny, dependency-free native Discord Rich Presence **host** for Windows, written in **Go**.

Tadaima is site-agnostic: browser extensions watch their site, POST the activity to `http://127.0.0.1:3721/activity`, and Tadaima forwards it to Discord over the local IPC pipe. The built-in **Miruro** presence works with the [`miruro-rpc-extension`](miruro-rpc-extension) in this repo; other sites can be added later with their own extension plus a manifest - no app changes or rebuild.

## What is implemented (Go, v1)

- **Discord Rich Presence** over the real Discord named pipe (`\\?\pipe\discord-ipc-0..9`), with handshake, auto-reconnect, and clean clear on exit.
- **Loopback bridge** on `127.0.0.1:3721` (`POST /activity`, `GET /status`, `GET /healthz`) with CORS for browser extensions.
- **Per-user, no-admin** install to `%LOCALAPPDATA%\Programs\tadaima` + optional **Start with Windows** (HKCU Run key, no UAC, no service).
- **Windows tray icon** (own Win32 message window + `Shell_NotifyIconW`) with Enable/Disable, Start with Windows, Open log / Open folder, Check for updates, and Exit.
- **Full event-trace log** `tadaima.log` beside the executable: every function entry/exit, HTTP request/body, IPC frame, and config change. Rotates at 4 MiB with 2 backups; level configurable via `log_level` (`trace` by default).
- **Self-updater** checks GitHub Releases every 6 hours (or on demand), downloads the release zip, swaps `tadaima.exe` atomically, and restarts - no elevated permissions.
- **Plugin / store architecture** - built-in Miruro manifest plus `plugins/*.json` manifests and a hosted catalog (`presences/catalog.json`), installable from the dashboard. Ready for a built-in store of presences for other sites.
- **Single static executable** (`-trimpath -ldflags "-s -w -H=windowsgui"`), no runtime, no admin, no external Go dependencies.

## Install (recommended, per-user)

Download `tadaima-go-setup.exe` from the [latest release](https://github.com/TheBlissless/tadaima/releases/latest) and run it. It installs **per-user** to:

```
%LOCALAPPDATA%\Programs\tadaima
```

No administrator rights or UAC prompt. Creates Start Menu shortcuts and optional desktop shortcut, registers an uninstaller in Settings -> Apps, and can launch at sign-in via the tray option. If the old `mrpc` build is installed, the installer removes it (including its autostart entry).

For manual/portable use, extract `tadaima-go-windows-amd64.zip` anywhere and run `tadaima.exe`.

## Browser extension

Any extension can talk to Tadaima. Load the Miruro one from `miruro-rpc-extension/` via `chrome://extensions` -> **Load unpacked** (v1.0.0+). It builds the complete activity for every page state - watch (title, episode line, cover, elapsed/remaining timestamps), anime details, search, and browsing screens - and relays it through its background worker, because Chrome's Local Network Access policy blocks page fetches to `127.0.0.1`.

Open `http://127.0.0.1:3721/` for the local dashboard (status, enable/disable, update, store). To refresh after `tadaima.exe` is restarted, reload the Miruro tab or toggle the extension once.

### Multi-tab behavior (Miruro)

With several Miruro tabs open, only the **most recently opened/focused Miruro tab** drives the presence - the extension's background worker enforces this. When that tab is closed or navigates away, the next newest tab takes over immediately instead of the presence dropping or flickering between tabs.

### Can two presences show at the same time?

No. Discord renders **one** rich presence activity per user at a time - every `SET_ACTIVITY` overwrites the previous one, so two sites can't be displayed simultaneously. Multiple extensions can be connected to Tadaima at once; the host and extensions arbitrate which single activity is shown. Tadaima's per-plugin enable/disable and store architecture are there so any one of your installed site presences can take that slot.

## Config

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

## Build & release

```powershell
powershell -ExecutionPolicy Bypass -File .\go\scripts\build.ps1 -Version 1.0.0
```

Outputs in `go/build/`:

| File | Purpose |
|---|---|
| `tadaima.exe` | Standalone tray host |
| `tadaima-go-setup.exe` | Per-user NSIS installer |
| `tadaima-go-windows-amd64.zip` | Portable package / auto-updater asset |
| `miruro-rpc-extension.zip` | Miruro browser extension (load unpacked) |

A GitHub Actions workflow (`.github/workflows/release.yml`) builds and publishes these assets automatically when you push a `v*` tag (or run the workflow manually with a version).

## Repo layout

- `go/` - Go host (complete)
- `miruro-rpc-extension/` - Miruro browser extension
- `presences/` - presence manifest catalog
