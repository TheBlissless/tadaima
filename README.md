# Tadaima

A tiny, dependency-free native Discord Rich Presence **host** for Windows, written in **Go** — now with a **PreMiD-style architecture**: **one universal browser extension**, and per-site **presences** that install as data, not as browser extensions.

Tadaima ships **empty**. You load the small Tadaima extension into your browser **once** (one "Load unpacked" / "Load Temporary Add-on" click — no store, no fees), and after that every site presence — Miruro, Re:ANIME, anything added later — installs from the dashboard in one click and activates automatically. No new browser extensions, ever.

## What is implemented (Go, v0.0.4)

- **Discord Rich Presence** over the real Discord named pipe (`\\?\pipe\discord-ipc-0..9`), with handshake, auto-reconnect, and clean clear on exit.
- **Loopback bridge** on `127.0.0.1:3721` (`POST /activity`, `GET /status`, `GET /healthz`) with CORS for the extension.
- **Universal browser extension** ([`extension/`](extension)): registers presences for their sites, relays activities to the host, enforces tab arbitration, and refreshes itself when presences change (instant via the dashboard, within a minute via an alarm otherwise).
- **Presence store** — the dashboard downloads presence packages (`metadata.json` + `presence.js`) from the GitHub-hosted catalog ([`presences/catalog.json`](presences/catalog.json)), installs their manifests, and writes the scripts into the managed extension folder. Enable/disable, update, remove — all from the dashboard.
- **Per-user, no-admin** install to `%LOCALAPPDATA%\Programs\tadaima` + optional **Start with Windows** (HKCU Run key, no UAC, no service).
- **Windows tray icon** (own Win32 message window + `Shell_NotifyIconW`) with Enable/Disable, Start with Windows, per-presence toggles, Open log, Check for updates, and Exit.
- **Full event-trace log** `tadaima.log` beside the executable: every function entry/exit, HTTP request/body, IPC frame, and config change. Rotates at 4 MiB with 2 backups; level configurable via `log_level` (`trace` by default).
- **Self-updater** checks GitHub Releases every 6 hours (or on demand), downloads the release zip, swaps `tadaima.exe` atomically, and restarts — no elevated permissions.
- **Single static executable** (`-trimpath -ldflags "-s -w -H=windowsgui"`), no runtime, no admin, no external Go dependencies.

## Install (recommended, per-user)

Download `tadaima-go-setup.exe` from the [latest release](https://github.com/TheBlissless/tadaima/releases/latest) and run it. It installs **per-user** to:

```
%LOCALAPPDATA%\Programs\tadaima
```

No administrator rights or UAC prompt. Creates Start Menu shortcuts and optional desktop shortcut, registers an uninstaller in Settings -> Apps, and can launch at sign-in via the tray option. If the old `mrpc` build is installed, the installer removes it (including its autostart entry).

For manual/portable use, extract `tadaima-go-windows-amd64.zip` anywhere and run `tadaima.exe`.

## How it works (the PreMiD model)

Two pieces, cleanly separated:

1. **The universal Tadaima extension** — installed manually, once. Open the dashboard at `http://127.0.0.1:3721/` (or **left-click the extension's toolbar icon**, which opens or focuses it), press **Set up browser extension**, and load it:
   - **Chrome/Edge/Brave:** open `chrome://extensions`, enable **Developer mode**, click **Load unpacked**, pick the folder shown in the dashboard.
   - **Firefox:** open `about:debugging` → *This Firefox* → **Load Temporary Add-on…** → pick `manifest.json` in the same folder. (Firefox makes permanent, managed installs of unsigned add-ons impossible without AMO signing — a temporary add-on from the host-managed folder is the free way; it reloads with the browser and receives presence updates automatically while it runs.)

2. **Presences** — pure data. When you press **Install** in the dashboard, no browser extension is installed. The host downloads the site's `metadata.json` (name, hosts, Discord defaults) + `presence.js` (plain content-script code), registers the manifest in its presence engine, and writes the script as **files** into the managed extension folder (`browser-extension/tadaima-extension/presences/<id>/`). The extension reads `presences/index.json`, registers each script for its site's hosts via `chrome.scripting.registerContentScripts`, and injects into already-open tabs. Installing, updating, disabling or removing a presence takes effect **immediately** — no extension reload, no browser restart.

### Why files instead of dynamic code?

PreMiD's extension evaluates presence scripts at runtime. Modern browsers have closed every such path: `eval`/`new Function` in content scripts is blocked by extension CSP on both Chrome and Firefox, Chrome's `userScripts` API is gated behind a manual per-extension toggle (Chrome 138+) and doesn't exist in Firefox, and Firefox's legacy `browser.contentScripts.register` is unavailable in Manifest V3. Writing presence scripts as **plain files into the extension's folder** works everywhere — `chrome.scripting.registerContentScripts({js: [files]})` and `executeScript({files})` accept files added after load, auto-inject into new tabs, and never trip a single CSP rule. That is Tadaima's whole trick: the *host* owns the folder, so presences install like files into a program, while the browser treats them like static extension assets.

The extension also announces itself to the host (the dashboard shows **connected in browser**), the host ignores activities from unknown or disabled presences — enforcement on both ends — and page-to-localhost fetches are never needed: the extension's background worker relays activities, so Chrome's Local Network Access policy never interferes.

### Multi-tab behavior

With several site tabs open, only the **most recently opened/focused tab** drives the presence — the extension's background worker enforces this. When that tab is closed or navigates away, the next newest tab takes over immediately instead of the presence dropping or flickering between tabs.

### Adding a presence to the store

1. Create `presences/<id>/` with:
   - `metadata.json` — the presence manifest the host installs:
     ```json
     {
       "id": "example",
       "name": "Example",
       "version": "1.0.0",
       "match": { "plugin": "example", "hosts": ["example.com"] },
       "defaults": {
         "details": "Browsing Example",
         "large_image_key": "https://cdn.jsdelivr.net/gh/TheBlissless/tadaima@main/presences/example/icon128.png",
         "large_image_text": "Example"
       }
     }
     ```

     The presence template for every site (all screens are Watching activities with two text lines):

     | Screen | Title line | Text below | Big image | Small image |
     |---|---|---|---|---|
     | Homepage | site name | `Browsing homepage` | site icon | — |
     | Schedule | site name | `Browsing anime schedule` | site icon | — |
     | Other sections | site name | `Browsing <section>` | site icon | — |
     | Search | site name | `Searching "<query>"` | site icon | — |
     | Anime details | anime title | `Viewing anime details` | anime cover | site icon |
     | Watching | anime title | `ep9 - Episode Title` (`(Paused)` appended) | anime cover | site icon |
   - `presence.js` — plain content-script code. Copy [`presences/reanime/presence.js`](presences/reanime/presence.js) and adapt the URL routing and DOM scraping. It runs in the top frame, guards against double injection, sends `chrome.runtime.sendMessage({type: 'TADAIMA_ACTIVITY', plugin: 'example', body})` on every page change + heartbeat, and stops when the background replies `{stop: true}`.
   - `icon128.png` — the site mark (small Discord image while watching).
2. Add an entry to [`presences/catalog.json`](presences/catalog.json):
   ```json
   { "id": "example", "name": "Example", "version": "1.0.0",
     "description": "…", "hosts": ["example.com"],
     "path": "presences/example" }
   ```
   `path` resolves against the catalog's `raw_base` (plain HTTPS file URLs, e.g. raw.githubusercontent.com). Push to the repo, press **Load Store Catalog** in the dashboard, install.

Currently in the store:

- **Miruro** — `miruro.com / miruro.tv / miruro.cx / miruro.online / miruro.to / miruro.bz`
- **Re:ANIME** — `reanime.cz` (primary), `reanime.bz / reanime.wtf / reanime.to` (official domains, index: `reindex.to`)

Both at version 1.0.3, and the extension itself is versioned with the app (0.0.4). Every screen is a **Watching** activity with exactly two text lines — the site template:

| Screen | Title line | Text below | Big image | Small image |
|---|---|---|---|---|
| Homepage | site name | `Browsing homepage` | site icon | — |
| Schedule | site name | `Browsing anime schedule` | site icon | — |
| Other sections | site name | `Browsing trending`, `Browsing discover`, … | site icon | — |
| Search | site name | `Searching "…"` | site icon | — |
| Anime details | anime title | `Viewing anime details` | anime cover | site icon |
| Watching | anime title | `ep9 - Episode Title` (`(Paused)` appended) | anime cover | site icon |

> Note: the two per-site AMO submissions (`miruro@tadaima`, `reanime@tadaima`) from the earlier architecture are **obsolete** under this model — there is nothing to sign anymore, because nothing per-site is ever installed in the browser.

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

Old `catalog_url` values from previous store layouts are migrated automatically. Installed presences are tracked in `presences/presences.json`; their scripts live in `presences/<id>/` (host-side copies) and are mirrored into the managed extension folder `browser-extension/tadaima-extension/presences/`.

## Build & release

```powershell
powershell -ExecutionPolicy Bypass -File .\go\scripts\build.ps1 -Version 0.0.4
```

Outputs in `go/build/`:

| File | Purpose |
|---|---|
| `tadaima.exe` | Standalone tray host |
| `tadaima-go-setup.exe` | Per-user NSIS installer |
| `tadaima-go-windows-amd64.zip` | Portable package / auto-updater asset |

The browser extension and all presences are not release assets — the dashboard downloads them live from this repo, so store updates ship by pushing to `main` without a release.

A GitHub Actions workflow (`.github/workflows/release.yml`) builds and publishes these assets automatically when you push a `v*` tag (or run the workflow manually with a version). `go/scripts/release.ps1` does the same publish from a local machine with a GitHub PAT.

## Repo layout

- `go/` — Go host (tray app, bridge, presence engine, presence store)
- `extension/` — the universal Tadaima browser extension (cross-browser, one folder)
- `presences/` — the presence store: `catalog.json` + one folder per site (`metadata.json`, `presence.js`, `icon128.png`)
