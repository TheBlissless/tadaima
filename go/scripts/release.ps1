<#
.SYNOPSIS
  Builds and publishes a GitHub Release for TheBlissless/tadaima () with all assets.
  Requires GH_TOKEN or GITHUB_TOKEN (classic PAT with repo / contents:write).
.EXAMPLE
  $env:GH_TOKEN = 'ghp_...'; .\release.ps1 -Version 1.0.0
#>
param(
  [string]$Version = "0.0.5",
  [string]$Token = "",
  [switch]$Draft,
  [switch]$Prerelease,
  [switch]$SkipBuild
)

$ErrorActionPreference = "Stop"
[Net.ServicePointManager]::SecurityProtocol = [Net.SecurityProtocolType]::Tls12

if (-not $Token) { $Token = $env:GH_TOKEN }
if (-not $Token) { $Token = $env:GITHUB_TOKEN }
if (-not $Token) { throw "Set GH_TOKEN or pass -Token with a GitHub PAT (contents:write)." }

$goRoot = Split-Path -Parent $PSScriptRoot
$buildDir = Join-Path $goRoot "build"
if (-not $SkipBuild) {
  & (Join-Path $PSScriptRoot "build.ps1") -Version $Version
}

$headers = @{
  "Authorization" = "Bearer $Token"
  "Accept"        = "application/vnd.github+json"
  "User-Agent"    = "tadaima-release"
}
$repo = "TheBlissless/tadaima"
$tag = "v$Version"
$api = "https://api.github.com/repos/$repo"

try {
  $existing = Invoke-RestMethod -Uri "$api/releases/tags/$tag" -Headers $headers -Method Get
  Write-Host "==> Updating existing release $tag (id=$($existing.id))"
  $release = $existing
}
catch {
  if ($_.Exception.Response.StatusCode.value__ -ne 404) { throw }
  Write-Host "==> Creating release $tag"
  $body = @{
    tag_name         = $tag
    name             = "Tadaima v$Version (Go)"
    body             = "Per-user, no-admin Go Rich Presence host for Windows.`n`nAssets:`n- ``tadaima-go-setup.exe``: per-user installer`n- ``tadaima.exe``: standalone tray host`n- ``tadaima-go-windows-amd64.zip``: portable package / auto-updater archive`n`nOne small browser extension (installed once via the dashboard) turns every site presence from the built-in store on automatically - no per-site extensions, no store fees."
    draft            = [bool]$Draft
    prerelease       = [bool]$Prerelease
    generate_release_notes = $false
  } | ConvertTo-Json -Depth 4
  $release = Invoke-RestMethod -Uri "$api/releases" -Headers $headers -Method Post -Body $body -ContentType "application/json; charset=utf-8"
}

$assets = @("tadaima-go-setup.exe", "tadaima.exe", "tadaima-go-windows-amd64.zip")
foreach ($name in $assets) {
  $path = Join-Path $buildDir $name
  if (-not (Test-Path $path)) { throw "Missing release asset: $path" }

  # Delete an existing asset of the same name so re-publishing a version is safe.
  $old = $release.assets | Where-Object { $_.name -eq $name }
  foreach ($a in $old) {
    Invoke-RestMethod -Uri "$api/releases/assets/$($a.id)" -Headers $headers -Method Delete | Out-Null
  }

  $url = "https://uploads.github.com/repos/$repo/releases/$($release.id)/assets?name=$([Uri]::EscapeDataString($name))"
  Write-Host "==> Uploading $name ($((Get-Item $path).Length) bytes)"
  $upHeaders = $headers.Clone()
  $upHeaders["Content-Type"] = "application/octet-stream"
  Invoke-RestMethod -Uri $url -Headers $upHeaders -Method Post -InFile $path | Out-Null
}

Write-Host "==> Published: $($release.html_url)"
