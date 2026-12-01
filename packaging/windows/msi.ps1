# Builds takt.wxs for native-packages' msi targets:
#   powershell -File packaging/windows/msi.ps1 <payload> <package> <version>
# native-packages passes the payload (takt.exe, takt-worker.exe, LICENSE,
# README.md), the exact package path to create, and the version. It needs
# WiX 5 on PATH (dotnet tool install wix --version 5.0.2).
param(
  [Parameter(Mandatory)] [string] $Payload,
  [Parameter(Mandatory)] [string] $Package,
  [Parameter(Mandatory)] [string] $Version
)
$ErrorActionPreference = 'Stop'

# Windows Installer versions are numbers only: 0.2.0-rc.1 installs as 0.2.0.
$numeric = ($Version -replace '^v', '') -replace '[-+].*$', ''
$arch = if ($env:NATIVE_PACKAGES_TARGET -like '*arm64*') { 'arm64' } else { 'x64' }

# WiX writes a .wixpdb beside the package; native-packages wants the
# package alone in its directory, so build elsewhere and move it in.
$work = Join-Path ([IO.Path]::GetTempPath()) ([IO.Path]::GetRandomFileName())
New-Item -ItemType Directory $work | Out-Null
try {
  wix build (Join-Path $PSScriptRoot 'takt.wxs') -arch $arch `
    -d "Version=$numeric" -d "Payload=$Payload" -o (Join-Path $work 'takt.msi')
  if ($LASTEXITCODE -ne 0) { throw "wix build failed with exit code $LASTEXITCODE" }
  Move-Item (Join-Path $work 'takt.msi') $Package
} finally {
  Remove-Item -Recurse -Force $work
}
