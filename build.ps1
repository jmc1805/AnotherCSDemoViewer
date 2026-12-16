# build.ps1 - Windows equivalent of build.sh. Keep the two in lockstep
# (same Go targets, same order).
#
#   powershell -ExecutionPolicy Bypass -File build.ps1 [options]
#
# Builds every Go binary the app is made of into bin\.
param(
    [switch]$Help
)
$ErrorActionPreference = 'Stop'
Set-Location $PSScriptRoot

function Show-Usage {
    Write-Host @"
Usage: build.ps1 [options]

Builds the app into bin\:
  server.exe      the web app, for a browser tab   (run.bat starts it)
  desktop.exe     the same app in its own window
  parser.exe      reads a .dem into match data     (run by the server on upload)
  overwatch.exe   the trust analysis's 2nd pass    (run by the server)
  assetindex.exe  tints + indexes extracted icons  (run by tools\assets\extract_ui_assets.*)

For a packaged release (dist\, installer) use: go run ./tools/release/builddesktop

Options:
  -Help   Show this help and exit.
"@
}

if ($Help) { Show-Usage; exit 0 }

function Invoke-Checked {
    param([string]$Label, [scriptblock]$Cmd)
    & $Cmd
    if ($LASTEXITCODE -ne 0) { throw "$Label failed (exit $LASTEXITCODE)" }
}

Write-Host "Downloading dependencies..."
Invoke-Checked 'go mod download' { go mod download }
New-Item -ItemType Directory -Force -Path (Join-Path $PSScriptRoot 'bin') | Out-Null
foreach ($name in @('server', 'desktop', 'parser', 'overwatch', 'assetindex')) {
    Write-Host "Building $name..."
    Invoke-Checked "go build $name" { go build -o "bin/$name.exe" "./cmd/$name" }
}

Write-Host "Done. Start the app with run.bat (browser) or bin\desktop.exe (window)."
