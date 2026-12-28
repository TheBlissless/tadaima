# Generates BMP-backed .ico files (16, 32, 48 px) from the example extension's
# icon128.png. BMP frames (rather than PNG frames) work with every Win32 API,
# including CreateIconFromResourceEx used by the Go tray module.
param(
    [string]$Source = (Join-Path $PSScriptRoot '..\..\miruro-rpc-extension\icons\icon128.png'),
    [string]$OutDir = (Join-Path $PSScriptRoot '..\assets')
)

$ErrorActionPreference = 'Stop'
Add-Type -AssemblyName System.Drawing

New-Item -ItemType Directory -Force -Path $OutDir | Out-Null

function Write-Ico {
    param([System.Drawing.Bitmap]$Bmp, [int[]]$Sizes, [string]$Path, [bool]$Grayscale)

    $frames = @()
    foreach ($size in $Sizes) {
        $resized = New-Object System.Drawing.Bitmap($size, $size, [System.Drawing.Imaging.PixelFormat]::Format32bppArgb)
        $g = [System.Drawing.Graphics]::FromImage($resized)
        $g.InterpolationMode = [System.Drawing.Drawing2D.InterpolationMode]::HighQualityBicubic
        $g.SmoothingMode = [System.Drawing.Drawing2D.SmoothingMode]::HighQuality
        $g.PixelOffsetMode = [System.Drawing.Drawing2D.PixelOffsetMode]::HighQuality
        $g.DrawImage($Bmp, 0, 0, $size, $size)
        $g.Dispose()

        $data = $resized.LockBits(
            (New-Object System.Drawing.Rectangle(0, 0, $size, $size)),
            [System.Drawing.Imaging.ImageLockMode]::ReadOnly,
            [System.Drawing.Imaging.PixelFormat]::Format32bppArgb)
        $stride = $data.Stride
        $pixels = New-Object byte[] ($stride * $size)
        [System.Runtime.InteropServices.Marshal]::Copy($data.Scan0, $pixels, 0, $pixels.Length)
        $resized.UnlockBits($data)
        $resized.Dispose()

        # Bottom-up BGRA with optional grayscale conversion.
        $xor = New-Object byte[] ($size * $size * 4)
        for ($y = 0; $y -lt $size; $y++) {
            $srcRow = ($size - 1 - $y) * $stride
            $dstRow = $y * $size * 4
            for ($x = 0; $x -lt $size; $x++) {
                $b = $pixels[$srcRow + $x * 4 + 0]
                $g = $pixels[$srcRow + $x * 4 + 1]
                $r = $pixels[$srcRow + $x * 4 + 2]
                $a = $pixels[$srcRow + $x * 4 + 3]
                if ($Grayscale) {
                    $lum = [byte](0.299 * $r + 0.587 * $g + 0.114 * $b)
                    $b = $lum; $g = $lum; $r = $lum
                    $a = [byte]($a * 0.55)
                }
                $xor[$dstRow + $x * 4 + 0] = $b
                $xor[$dstRow + $x * 4 + 1] = $g
                $xor[$dstRow + $x * 4 + 2] = $r
                $xor[$dstRow + $x * 4 + 3] = $a
            }
        }

        $maskRow = [int][Math]::Ceiling($size / 32.0) * 4
        $andMask = New-Object byte[] ($maskRow * $size)

        $header = New-Object byte[] 40
        [BitConverter]::GetBytes([uint32]40).CopyTo($header, 0)
        [BitConverter]::GetBytes([int32]$size).CopyTo($header, 4)
        [BitConverter]::GetBytes([int32]($size * 2)).CopyTo($header, 8)
        [BitConverter]::GetBytes([uint16]1).CopyTo($header, 12)
        [BitConverter]::GetBytes([uint16]32).CopyTo($header, 14)
        [BitConverter]::GetBytes([uint32]0).CopyTo($header, 16)
        [BitConverter]::GetBytes([uint32]($xor.Length + $andMask.Length)).CopyTo($header, 20)

        $image = New-Object byte[] ($header.Length + $xor.Length + $andMask.Length)
        [Array]::Copy($header, 0, $image, 0, $header.Length)
        [Array]::Copy($xor, 0, $image, $header.Length, $xor.Length)
        [Array]::Copy($andMask, 0, $image, $header.Length + $xor.Length, $andMask.Length)
        $frames += ,@($size, $image)
    }

    $count = $frames.Count
    $offset = 6 + 16 * $count
    $dir = New-Object byte[] $offset
    [BitConverter]::GetBytes([uint16]0).CopyTo($dir, 0)
    [BitConverter]::GetBytes([uint16]1).CopyTo($dir, 2)
    [BitConverter]::GetBytes([uint16]$count).CopyTo($dir, 4)

    $body = New-Object System.IO.MemoryStream
    for ($i = 0; $i -lt $count; $i++) {
        $size = [byte]$frames[$i][0]
        $img = $frames[$i][1]
        $entryOffset = 6 + 16 * $i
        $dir[$entryOffset] = $size
        $dir[$entryOffset + 1] = $size
        [BitConverter]::GetBytes([uint16]1).CopyTo($dir, $entryOffset + 4)
        [BitConverter]::GetBytes([uint16]32).CopyTo($dir, $entryOffset + 6)
        [BitConverter]::GetBytes([uint32]$img.Length).CopyTo($dir, $entryOffset + 8)
        [BitConverter]::GetBytes([uint32]$offset).CopyTo($dir, $entryOffset + 12)
        $body.Write($img, 0, $img.Length)
        $offset += $img.Length
    }

    $fs = [System.IO.File]::Create($Path)
    $fs.Write($dir, 0, $dir.Length)
    $body.WriteTo($fs)
    $fs.Dispose()
    $body.Dispose()
    Write-Host "Wrote $Path"
}

$src = [System.Drawing.Bitmap]::FromFile($Source)
try {
    Write-Ico -Bmp $src -Sizes @(16, 32, 48) -Path (Join-Path $OutDir 'icon.ico') -Grayscale $false
    Write-Ico -Bmp $src -Sizes @(16, 32, 48) -Path (Join-Path $OutDir 'icon-disabled.ico') -Grayscale $true
} finally {
    $src.Dispose()
}
