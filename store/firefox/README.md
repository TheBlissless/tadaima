# Firefox XPIs

Mozilla-signed, **unlisted** builds of the store extensions. The dashboard
silently installs these into Firefox through the per-user
`ExtensionSettings` policy; the URLs below are referenced from
[`../catalog.json`](../catalog.json) and [`updates.json`](updates.json):

- `miruro.xpi` → addon id `miruro@tadaima`
- `reanime.xpi` → addon id `reanime@tadaima`

Filenames are stable on purpose — a new version replaces the file at the
same URL, and Firefox picks up the change on its own (via the policy's
`install_url` for policy installs, and via the manifest's `update_url` →
`updates.json` for manually installed copies).

## Submitting to AMO (per extension, once)

At [addons.mozilla.org/developers](https://addons.mozilla.org/developers/) →
**Submit a New Add-on**, AMO asks how to distribute the version. Pick
**"Selbständig / On your own"** (self-distribution):

- **Not "Auf dieser Website"** — that lists the add-on publicly and searchably
  on AMO, which we don't want.
- **Not "Für Unternehmen"** — that channel is for company-managed Firefox
  fleets. It signs the XPI the same way, but self-distribution is the
  standard channel for an app that deploys its own extensions, and it keeps
  manual sideloading a first-class path.
- The signed XPI you download at the end is identical either way; what
  matters is only that it is signed (policy installs refuse unsigned XPIs —
  verified: `ERROR_SIGNEDSTATE_REQUIRED`).

The "Selbständig" option recommends an `update_url` in the manifest — that is
already in place: each extension's manifest points at
`store/firefox/updates.json` in this repo, which lists the current version
and `update_link` per addon. This is what makes manually installed copies
self-update; policy installs additionally update through the
`install_url` in the ExtensionSettings policy.

## Releasing a new version

```powershell
# 0. Bump the version in THREE places:
#    - store\extensions\<id>\manifest.json              ("version")
#    - store\catalog.json                                (extension + presence versions)
#    - store\firefox\updates.json                         ("updates" entry version)

# 1. Build the XPI (manifest.json must sit at the archive ROOT):
tar.exe -a -c -f store\firefox\reanime.xpi -C store\extensions\reanime manifest.json background.js content.js iframe.js icons

# 2. Sign it (free) at https://addons.mozilla.org/developers/ :
#    Your add-on -> Upload a New Version (or Submit a New Add-on the first time)
#    -> "Selbständig" -> upload the XPI -> after validation, open the version
#    page and DOWNLOAD the SIGNED .xpi.
#    (Or: web-ext sign --api-key=... --api-secret=... --channel=unlisted
#     --source-dir store\extensions\reanime --artifacts-dir store\firefox)

# 3. Replace store\firefox\<id>.xpi with the signed file (keep the short name),
#    commit, push. Done - Firefox updates itself.
```

Notes:

- The upload must be signed because release Firefox refuses unsigned XPIs
  even for policy installs. Never push an unsigned build over a signed one
  on these URLs - every user's update check would fail until the next signed
  push.
- AMO names the download like `<id>-<version>.xpi` — rename it to the short
  stable name (`reanime.xpi` / `miruro.xpi`) before committing.
- Firefox only updates when the version increases: bump first, then sign,
  then replace the file.
- `powershell Compress-Archive` must NOT be used to build XPIs: Windows
  PowerShell 5.1 writes zip entries with backslashes, which AMO/Firefox
  reject. `tar.exe` (bsdtar, built into Windows 10+) uses forward slashes.
