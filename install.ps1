# Install Takt on Windows (amd64 or arm64).
# Usage:
#   irm https://takt.now/install.ps1 | iex
#   $env:TAKT_WORKER = "1"; $env:TAKT_PUBKEY = "ssh-ed25519 ..."; irm https://takt.now/install.ps1 | iex
#   $env:TAKT_FROM_DIR = "C:\path\to\dist"; .\install.ps1
$ErrorActionPreference = "Stop"

$Version = if ($env:TAKT_VERSION) { $env:TAKT_VERSION } else { "0.1.0" }
$Arch = switch ([System.Runtime.InteropServices.RuntimeInformation]::OSArchitecture) {
  "Arm64" { "arm64" }
  default { "amd64" }
}
$Archive = "takt_${Version}_windows_${Arch}.zip"
$InstallDir = if ($env:TAKT_INSTALL_DIR) { $env:TAKT_INSTALL_DIR } else { Join-Path $env:USERPROFILE ".local\bin" }
New-Item -ItemType Directory -Force -Path $InstallDir | Out-Null

$TmpDir = Join-Path ([System.IO.Path]::GetTempPath()) ("takt-install-" + [System.Guid]::NewGuid().ToString("N"))
New-Item -ItemType Directory -Force -Path $TmpDir | Out-Null

try {
  $ZipPath = Join-Path $TmpDir $Archive
  if ($env:TAKT_FROM_DIR) {
    $LocalZip = Join-Path $env:TAKT_FROM_DIR $Archive
    if (-not (Test-Path $LocalZip)) { throw "Missing $LocalZip" }
    Copy-Item $LocalZip $ZipPath
  } else {
    $BaseUrl = if ($env:TAKT_RELEASE_URL) { $env:TAKT_RELEASE_URL } else { "https://github.com/crmne/takt/releases/download/v${Version}" }
    Write-Host "Downloading ${BaseUrl}/${Archive}..."
    Invoke-WebRequest -Uri "${BaseUrl}/${Archive}" -OutFile $ZipPath
  }
  Expand-Archive -Path $ZipPath -DestinationPath $TmpDir -Force
  Copy-Item (Join-Path $TmpDir "takt.exe") (Join-Path $InstallDir "takt.exe") -Force
} finally {
  Remove-Item -Recurse -Force $TmpDir -ErrorAction SilentlyContinue
}

$UserPath = [Environment]::GetEnvironmentVariable("Path", "User")
if (-not ($UserPath -split ";" | Where-Object { $_ -eq $InstallDir })) {
  [Environment]::SetEnvironmentVariable("Path", "$InstallDir;$UserPath", "User")
  Write-Host "Added $InstallDir to user PATH."
}
Write-Host "Installed takt $Version to $(Join-Path $InstallDir 'takt.exe')"

if ($env:TAKT_WORKER -eq "1") {
  $sshd = Get-Service -Name sshd -ErrorAction SilentlyContinue
  if (-not $sshd) {
    Write-Host "Installing Windows OpenSSH Server..."
    try {
      Add-WindowsCapability -Online -Name OpenSSH.Server~~~~0.0.1.0 | Out-Null
    } catch {
      Write-Warning "Could not install OpenSSH.Server automatically (run elevated): $_"
    }
  }
  try {
    Start-Service sshd -ErrorAction SilentlyContinue
    Set-Service -Name sshd -StartupType Automatic -ErrorAction SilentlyContinue
  } catch {
    Write-Warning "Enable OpenSSH Server manually in an elevated PowerShell: Start-Service sshd; Set-Service -Name sshd -StartupType Automatic"
  }

  if ($env:TAKT_PUBKEY) {
    $sshDir = Join-Path $env:USERPROFILE ".ssh"
    New-Item -ItemType Directory -Force -Path $sshDir | Out-Null
    $authKeys = Join-Path $sshDir "authorized_keys"
    if (-not (Test-Path $authKeys) -or -not ((Get-Content $authKeys -Raw) -like "*$($env:TAKT_PUBKEY)*")) {
      Add-Content -Path $authKeys -Value $env:TAKT_PUBKEY
      Write-Host "Added coordinator public key to $authKeys"
    }
  }

  & (Join-Path $InstallDir "takt.exe") worker probe | Out-Null
  $hostShort = $env:COMPUTERNAME.ToLower()
  Write-Host ""
  Write-Host "Worker ready. Run this on your coordinator:"
  Write-Host "  takt add --name $hostShort $($env:USERNAME)@${hostShort}.local"
}
