# Tadaima

A tiny, dependency-free native Discord Rich Presence **host** for Windows, written in **Go**.

Tadaima is site-agnostic and ships **empty**: browser extensions watch their site, POST the activity to `http://127.0.0.1:3721/activity`, and Tadaima forwards it to Discord over the local IPC pipe. All site support — Miruro, Re:ANIME, anything you add later — installs from the **extension store** ([`store/`](store)) via the dashboard, with no app changes or rebuild.

## What is implemented (Go, v0.0.2)

- **Discord Rich Presence** over the real Discord named pipe (`\\?\pipe\discord-ipc-0..9`), with handshake, auto-reconnect, and clean clear on exit.
- **Loopback bridge** on `127.0.0.1:3721` (`POST /activity`, `GET /status`, `GET /healthz`) with CORS for browser extensions.
- **Per-user, no-admin** install to `%LOCALAPPDATA%\Programs\tadaima` + optional **Start with Windows** (HKCU Run key, no UAC, no service).
- **Windows tray icon** (own Win32 message window + `Shell_NotifyIconW`) with Enable/Disable, Start with Windows, Open log / Open folder, Check for updates, and Exit.
- **Full event-trace log** `tadaima.log` beside the executable: every function entry/exit, HTTP request/body, IPC frame, and config change. Rotates at 4 MiB with 2 backups; level configurable via `log_level` (`trace` by default).
- **Self-updater** checks GitHub Releases every 6 hours (or on demand), downloads the release zip, swaps `tadaima.exe` atomically, and restarts - no elevated permissions.
- **Extension store** — the dashboard downloads extension packages from the GitHub-hosted catalog ([`store/catalog.json`](store/catalog.json)) into `extensions/<id>/`, installs their presence manifests, and manages them end-to-end (enable/disable, update, remove with browser self-uninstall). The app starts with zero presences; everything is user-installed.
- **Single static executable** (`-trimpath -ldflags "-s -w -H=windowsgui"`), no runtime, no admin, no external Go dependencies.

## Install (recommended, per-user)

Download `tadaima-go-setup.exe` from the [latest release](https://github.com/TheBlissless/tadaima/releases/latest) and run it. It installs **per-user** to:

```
%LOCALAPPDATA%\Programs\tadaima
```

No administrator rights or UAC prompt. Creates Start Menu shortcuts and optional desktop shortcut, registers an uninstaller in Settings -> Apps, and can launch at sign-in via the tray option. If the old `mrpc` build is installed, the installer removes it (including its autostart entry).

For manual/portable use, extract `tadaima-go-windows-amd64.zip` anywhere and run `tadaima.exe`.

## Browser extensions & the store

Every supported site is a small browser extension in the same style ([`store/extensions/miruro`](store/extensions/miruro), [`store/extensions/reanime`](store/extensions/reanime)). To add one:

1. Open the dashboard at `http://127.0.0.1:3721/` — or **left-click any Tadaima extension's toolbar icon**, which opens (or focuses) it.
2. In the **Store** section, click **Load Store Catalog**, then **Install** on an extension. The host downloads the package from this repo's `store/` directory into `extensions/<id>/`, installs its presence manifest, and — if the entry has a `firefox` section — writes the per-user Firefox policy that silently force-installs the add-on.
3. **Firefox:** nothing left to do. The extension appears the next time Firefox starts and keeps itself updated (see "Firefox silent installs" below). **Chrome:** load the folder once — open `chrome://extensions`, enable **Developer mode**, click **Load unpacked**, and pick the folder shown in the dashboard (Chrome deliberately provides no way to load an unpacked extension programmatically).
4. That's it. The dashboard's **Extensions & Presences** section now shows the extension with its state — toggle it on/off, open its folder, update it (Firefox updates itself; in Chrome press the extension's ⟳ icon on `chrome://extensions` once), or remove it. Removing deletes the local folder, the presence manifest and the Firefox policy, and the browser extension uninstalls itself on its next check (~a minute, or instantly while you're on the site).

Store extensions announce themselves to the host (dashboard shows **loaded in browser**), and the host ignores activities from disabled presences — so enable/disable is enforced in both places.

### Firefox silent installs

Firefox is the one browser that still allows fully automated, free extension installs, and Tadaima uses it:

- The extension code is **cross-browser**: each `manifest.json` declares both `background.service_worker` (Chrome) and `background.scripts` (Firefox event page; Chrome 121+ ignores it) plus a `browser_specific_settings.gecko.id`, so the same folder runs in both browsers.
- Installing from the dashboard writes the enterprise **ExtensionSettings** policy — `HKCU\Software\Policies\Mozilla\Firefox\ExtensionSettings` (REG_MULTI_SZ), exactly the value the official GPO/ADMX template writes, per-user, no admin rights. Entries look like:

```json
{"reanime@tadaima":{"installation_mode":"force_installed","install_url":"https://raw.githubusercontent.com/TheBlissless/tadaima/main/store/firefox/reanime.xpi"}}
```

- Firefox reads the policy on startup, downloads the XPI from `install_url`, installs it silently, and **re-checks the URL for updates and re-installs it if removed**. Only Mozilla-signed XPIs are accepted, which is why each release must be signed once (free, unlisted — see below). The host only ever touches its own entries in the value; anything else already in there (e.g. a corporate policy) is preserved verbatim, and removing the extension from the dashboard removes its policy entry first so Firefox stops re-installing it.

**Releasing an extension update (the only manual step, ~2 minutes):** the signed XPI must be rebuilt whenever an extension changes. When AMO asks how to distribute the version, pick **"Selbständig / On your own"** (self-distribution — see [`store/firefox/README.md`](store/firefox/README.md) for why, and for the full checklist):

1. Bump the version in three places: the extension's `manifest.json`, `store/catalog.json` (extension + presence versions), and `store/firefox/updates.json`.
2. Build the XPI (manifest.json must sit at the archive root; use `tar.exe`, not `Compress-Archive` which writes broken backslash zip entries):
   ```powershell
   tar.exe -a -c -f store\firefox\reanime.xpi -C store\extensions\reanime manifest.json background.js content.js iframe.js icons
   ```
3. Sign it (free) at [addons.mozilla.org](https://addons.mozilla.org/developers/): **Your add-on → Upload a New Version** (or *Submit a New Add-on* the first time) → **Selbständig** → upload the XPI → open the version page and download the **signed** XPI. Or automate it with [web-ext](https://github.com/mozilla/web-ext): `web-ext sign --api-key=… --api-secret=… --channel=unlisted --source-dir store\extensions\reanime --artifacts-dir store\firefox`.
4. Replace `store/firefox/<id>.xpi` with the signed file (keep the short name), commit and push. Firefox picks the new version up on its own — through the policy's `install_url` for dashboard installs, and through the manifest's `update_url` (`store/firefox/updates.json`) for manually installed copies.

### Why is the Chrome step still manual?

Chrome intentionally closed every programmatic path for installing local extensions:

- The Windows registry "external extensions" mechanism only accepts **Chrome Web Store** `update_url`s — local CRX paths and unpacked folders have been rejected since Chrome 33.
- The `--load-extension` command-line flag was **removed from branded Chrome builds in Chrome 137** (mid-2025); it now only works in Chromium-for-Testing builds.
- There is no `chrome.*` API for installing extensions, and web pages cannot open `chrome://` pages (which is why the dashboard asks an already-loaded extension to open `chrome://extensions` for it).

The only fully-automated alternative is publishing to the **Chrome Web Store** ($5 one-time; an *unlisted* extension installs with one "Add to Chrome" click from a link the dashboard can open). For Chrome users, the one-time **Load unpacked** click per extension is the free option — everything before and after it is automated by the dashboard.

### Multi-tab behavior

With several site tabs open, only the **most recently opened/focused tab** drives the presence - the extension's background worker enforces this. When that tab is closed or navigates away, the next newest tab takes over immediately instead of the presence dropping or flickering between tabs.

### Adding a site to the store

1. Create `store/extensions/<id>/` containing `manifest.json`, `background.js`, `content.js`, `iframe.js` and `icons/` — copy the Re:ANIME extension and adapt the site patterns and DOM scraping in `content.js`.
2. Add an entry to `store/catalog.json`:

```json
{
  "id": "example",
  "name": "Example",
  "version": "1.0.0",
  "description": "…",
  "hosts": ["example.com"],
  "path": "store/extensions/example",
  "firefox": {
    "addon_id": "example@tadaima",
    "install_url": "https://raw.githubusercontent.com/TheBlissless/tadaima/main/store/firefox/example.xpi"
  },
  "presence": {
    "id": "example",
    "name": "Example",
    "version": "1.0.0",
    "match": { "plugin": "example", "hosts": ["example.com"] },
    "defaults": { "large_image_key": "https://…/icon128.png", "large_image_text": "Example" }
  }
}
```

`path` is resolved against the catalog's `raw_base` (plain HTTPS file URLs, e.g. raw.githubusercontent.com). The host downloads `manifest.json` first and derives the full file list from it — no file lists to maintain. Push to the repo, press **Load Store Catalog** in the dashboard, install.

Currently in the store:

- **Miruro** — `miruro.tv / miruro.cx / miruro.online / miruro.to / miruro.bz`
- **Re:ANIME** — `reanime.cz` (primary), `reanime.bz / reanime.wtf / reanime.to` (official domains, index: `reindex.to`)

Both extensions show the site's icon as the **small Discord image** while watching (the anime cover stays the large image), and each starts at version 1.0.0.

## Config

`config.json` sits beside `tadaima.exe` and is created automatically on first run:

```json
{
  "client_id": "1577062623277490327",
  "enabled": true,
  "start_with_windows": true,
  "auto_update": true,
  "log_level": "trace",
  "catalog_url": "https://raw.githubusercontent.com/TheBlissless/tadaima/main/store/catalog.json",
  "bridge_port": 3721
}
```

Installed extensions are tracked in `extensions.json` beside it; extension folders live in `extensions/`. Removing an extension there (via the dashboard) tombstones it so the browser extension uninstalls itself.

## Build & release

```powershell
powershell -ExecutionPolicy Bypass -File .\go\scripts\build.ps1 -Version 0.0.2
```

Outputs in `go/build/`:

| File | Purpose |
|---|---|
| `tadaima.exe` | Standalone tray host |
| `tadaima-go-setup.exe` | Per-user NSIS installer |
| `tadaima-go-windows-amd64.zip` | Portable package / auto-updater asset |

Browser extensions are not release assets — they install through the dashboard's store.

A GitHub Actions workflow (`.github/workflows/release.yml`) builds and publishes these assets automatically when you push a `v*` tag (or run the workflow manually with a version). `go/scripts/release.ps1` does the same publish from a local machine with a GitHub PAT.

## Repo layout

- `go/` - Go host (complete)
- `store/` - extension store: `catalog.json` + one folder per site extension in `extensions/`
