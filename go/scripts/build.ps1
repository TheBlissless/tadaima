<#
.SYNOPSIS
  Builds Tadaima (Go), the per-user NSIS installer, release zip and checksums.
.EXAMPLE
  .\build.ps1 -Version 1.0.0
#>
param(
  [string]$Version = "1.0.0",
  [switch]$SkipInstaller
)

$ErrorActionPreference = "Stop"
$goRoot = Split-Path -Parent $PSScriptRoot
$buildDir = Join-Path $goRoot "build"
$toolsDir = Join-Path $goRoot "tools"
New-Item -ItemType Directory -Force -Path $buildDir | Out-Null

function Find-Makensis([string]$ToolsDir) {
  $candidates = @(
    (Join-Path $ToolsDir "nsis\makensis.exe"),
    "$env:LOCALAPPDATA\tadaima-tools\nsis-3.11\makensis.exe",
    "C:\Program Files (x86)\NSIS\makensis.exe",
    "C:\Program Files\NSIS\makensis.exe"
  )
  foreach ($c in $candidates) {
    if ($c -and (Test-Path $c)) { return $c }
  }
  $cmd = Get-Command makensis.exe -ErrorAction SilentlyContinue
  if ($cmd) { return $cmd.Source }
  return $null
}

Push-Location $goRoot
try {
  Write-Host "==> Building Tadaima v$Version (windows/amd64, no dependencies)"
  $ldflags = "-s -w -H=windowsgui -X main.version=$Version"
  $exe = Join-Path $buildDir "tadaima.exe"
  if (Test-Path $exe) { Remove-Item $exe -Force }
  & go build -trimpath -ldflags $ldflags -o $exe ./cmd/tadaima
  if ($LASTEXITCODE -ne 0) { throw "go build failed" }
  Write-Host "    exe: $((Get-Item $exe).Length) bytes"

  $zipPath = Join-Path $buildDir "tadaima-go-windows-amd64.zip"
  $zipTmp = Join-Path $buildDir ".zipstage"
  New-Item -ItemType Directory -Force -Path $zipTmp | Out-Null
  Copy-Item $exe (Join-Path $zipTmp "tadaima.exe") -Force
  Copy-Item (Join-Path $goRoot "assets\icon.ico") (Join-Path $zipTmp "icon.ico") -Force
  Copy-Item (Join-Path $goRoot "assets\icon-disabled.ico") (Join-Path $zipTmp "icon-disabled.ico") -Force
  if (Test-Path $zipPath) { Remove-Item $zipPath -Force }
  Compress-Archive -Path (Join-Path $zipTmp "*") -DestinationPath $zipPath
  Remove-Item $zipTmp -Recurse -Force
  Write-Host "    zip: $((Get-Item $zipPath).Length) bytes"

  $extSrc = Join-Path (Split-Path -Parent $goRoot) "miruro-rpc-extension"
  $extZip = Join-Path $buildDir "miruro-rpc-extension.zip"
  $extTmp = Join-Path $buildDir ".extstage"
  if (Test-Path $extTmp) { Remove-Item $extTmp -Recurse -Force }
  New-Item -ItemType Directory -Force -Path (Join-Path $extTmp "miruro-rpc-extension") | Out-Null
  Copy-Item (Join-Path $extSrc "manifest.json") (Join-Path $extTmp "miruro-rpc-extension\manifest.json") -Force
  Copy-Item (Join-Path $extSrc "background.js") (Join-Path $extTmp "miruro-rpc-extension\background.js") -Force
  Copy-Item (Join-Path $extSrc "content.js") (Join-Path $extTmp "miruro-rpc-extension\content.js") -Force
  Copy-Item (Join-Path $extSrc "iframe.js") (Join-Path $extTmp "miruro-rpc-extension\iframe.js") -Force
  New-Item -ItemType Directory -Force -Path (Join-Path $extTmp "miruro-rpc-extension\icons") | Out-Null
  Copy-Item (Join-Path $extSrc "icons\*") (Join-Path $extTmp "miruro-rpc-extension\icons\") -Force
  if (Test-Path $extZip) { Remove-Item $extZip -Force }
  Compress-Archive -Path (Join-Path $extTmp "miruro-rpc-extension") -DestinationPath $extZip
  Remove-Item $extTmp -Recurse -Force
  Write-Host "    ext: $((Get-Item $extZip).Length) bytes"

  $installer = Join-Path $buildDir "tadaima-go-setup.exe"
  if (-not $SkipInstaller) {
    $makensis = Find-Makensis -ToolsDir $toolsDir
    if (-not $makensis) {
      Write-Host "==> Downloading portable NSIS 3.11..."
      New-Item -ItemType Directory -Force -Path $toolsDir | Out-Null
      $nsisZip = Join-Path $toolsDir "nsis-3.11.zip"
      $dl = "https://downloads.sourceforge.net/project/nsis/NSIS%203/3.11/nsis-3.11.zip"
      & curl.exe -fLsS --max-time 180 -o $nsisZip $dl
      if ($LASTEXITCODE -ne 0) { throw "NSIS download failed (curl exit $LASTEXITCODE)" }
      $sig = [System.IO.File]::ReadAllBytes($nsisZip)[0..1]
      if ($sig[0] -ne 0x50 -or $sig[1] -ne 0x4B) { throw "NSIS download is not a ZIP archive" }
      $extract = Join-Path $toolsDir "nsis-extract"
      if (Test-Path $extract) { Remove-Item $extract -Recurse -Force }
      Expand-Archive -Path $nsisZip -DestinationPath $extract -Force
      $found = Get-ChildItem -Path $extract -Filter "makensis.exe" -Recurse | Select-Object -First 1
      if (-not $found) { throw "makensis.exe not found in NSIS archive" }
      $nsisHome = $found.Directory.FullName
      $dest = Join-Path $toolsDir "nsis"
      if (Test-Path $dest) { Remove-Item $dest -Recurse -Force }
      Move-Item $nsisHome $dest
      Remove-Item $extract -Recurse -Force -ErrorAction SilentlyContinue
      $makensis = Join-Path $dest "makensis.exe"
      Write-Host "    NSIS: $makensis"
    }
    Write-Host "==> Building per-user installer"
    & $makensis "/DVERSION=$Version" "/DSRCDIR=$buildDir" "/DINSTALLER_OUT=$installer" (Join-Path $goRoot "installer\tadaima-go.nsi")
    if ($LASTEXITCODE -ne 0) { throw "makensis failed" }
    Write-Host "    setup: $((Get-Item $installer).Length) bytes"
  }
  $sums = Join-Path $buildDir "checksums.txt"
  if (Test-Path $sums) { Remove-Item $sums -Force }
  Write-Host "==> Done. Release artifacts in $buildDir"
  Get-ChildItem $buildDir -File | Select-Object Name,Length | Format-Table -Auto
}
finally {
  Pop-Location
}
