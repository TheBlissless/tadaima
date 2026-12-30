# Firefox XPIs

Mozilla-signed, **unlisted** builds of the store extensions. The dashboard
silently installs these into Firefox through the per-user
`ExtensionSettings` policy; the URLs below are referenced from
[`../catalog.json`](../catalog.json):

- `miruro.xpi` → addon id `miruro@tadaima`
- `reanime.xpi` → addon id `reanime@tadaima`

Filenames are stable on purpose — a new version replaces the file at the
same URL, and Firefox picks up the change on its own (it re-checks the
`install_url` and updates/re-installs when the XPI's internal version
changes).

## Releasing a new version

```powershell
# 1. Build the XPI (manifest.json must sit at the archive root):
tar.exe -a -c -f store\firefox\reanime.xpi -C store\extensions\reanime .

# 2. Sign it (free) at https://addons.mozilla.org/developers/ :
#    Manage My Submissions -> Submit a New Add-on -> On this site (unlisted)
#    Upload the XPI, download the SIGNED XPI, and replace the file here.
#    (Or: web-ext sign --api-key=... --api-secret=... --channel=unlisted
#     --source-dir store\extensions\reanime --artifacts-dir store\firefox)

# 3. Commit, push. Done — Firefox updates itself.
```

The upload must be signed because release Firefox refuses unsigned XPIs
even for policy installs (verified: `ERROR_SIGNEDSTATE_REQUIRED`). Bump the
`version` in `store/extensions/<id>/manifest.json` first — Firefox only
re-installs when the version changes.
