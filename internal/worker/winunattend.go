package worker

import (
	"encoding/xml"
	"strings"
)

// The Windows image is installed unattended the way dockur/windows
// (https://github.com/dockur/windows, MIT licence, Copyright (c) the dockur
// authors) does it: Microsoft's own Windows 11 Enterprise Evaluation ISO,
// an answer file that partitions the disk, skips the TPM, Secure Boot and
// RAM checks through LabConfig, and goes through OOBE without questions.
// The answer file below is adapted from dockur's win11x64-enterprise.xml;
// Takt adds the virtio storage driver, a local account for itself and a
// first-logon script that starts OpenSSH, over which the build finishes.

// winAnswerFile is autounattend.xml for a Windows image build: the account
// is "takt" with password, an administrator that logs on once by itself to
// run TAKTSETUP.PS1 from the answer disc.
func winAnswerFile(password string) string {
	return strings.NewReplacer("{{PASSWORD}}", xmlEscape(password), "{{DRIVERS}}", winDriverPaths()).Replace(winAnswerTemplate)
}

func xmlEscape(s string) string {
	var b strings.Builder
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}

// winDriverPaths points Setup at the virtio storage driver on the
// virtio-win disc, whichever letter Windows PE gives it.
func winDriverPaths() string {
	var b strings.Builder
	for i, letter := range []string{"D", "E", "F", "G", "H"} {
		b.WriteString(`
          <PathAndCredentials wcm:action="add" wcm:keyValue="` + string(rune('1'+i)) + `">
            <Path>` + letter + `:\viostor\w11\amd64</Path>
          </PathAndCredentials>`)
	}
	return b.String()
}

const winAnswerTemplate = `<?xml version="1.0" encoding="UTF-8"?>
<!-- Takt's Windows image: adapted from dockur/windows (MIT), see winunattend.go. -->
<unattend xmlns="urn:schemas-microsoft-com:unattend" xmlns:wcm="http://schemas.microsoft.com/WMIConfig/2002/State">
  <settings pass="windowsPE">
    <component name="Microsoft-Windows-International-Core-WinPE" processorArchitecture="amd64" publicKeyToken="31bf3856ad364e35" language="neutral" versionScope="nonSxS">
      <SetupUILanguage>
        <UILanguage>en-US</UILanguage>
      </SetupUILanguage>
      <InputLocale>0409:00000409</InputLocale>
      <SystemLocale>en-US</SystemLocale>
      <UILanguage>en-US</UILanguage>
      <UserLocale>en-US</UserLocale>
    </component>
    <component name="Microsoft-Windows-PnpCustomizationsWinPE" processorArchitecture="amd64" publicKeyToken="31bf3856ad364e35" language="neutral" versionScope="nonSxS">
      <DriverPaths>{{DRIVERS}}
      </DriverPaths>
    </component>
    <component name="Microsoft-Windows-Setup" processorArchitecture="amd64" publicKeyToken="31bf3856ad364e35" language="neutral" versionScope="nonSxS">
      <DiskConfiguration>
        <Disk wcm:action="add">
          <DiskID>0</DiskID>
          <WillWipeDisk>true</WillWipeDisk>
          <CreatePartitions>
            <CreatePartition wcm:action="add">
              <Order>1</Order>
              <Type>EFI</Type>
              <Size>128</Size>
            </CreatePartition>
            <CreatePartition wcm:action="add">
              <Order>2</Order>
              <Type>MSR</Type>
              <Size>128</Size>
            </CreatePartition>
            <CreatePartition wcm:action="add">
              <Order>3</Order>
              <Type>Primary</Type>
              <Extend>true</Extend>
            </CreatePartition>
          </CreatePartitions>
          <ModifyPartitions>
            <ModifyPartition wcm:action="add">
              <Order>1</Order>
              <PartitionID>1</PartitionID>
              <Label>System</Label>
              <Format>FAT32</Format>
            </ModifyPartition>
            <ModifyPartition wcm:action="add">
              <Order>2</Order>
              <PartitionID>2</PartitionID>
            </ModifyPartition>
            <ModifyPartition wcm:action="add">
              <Order>3</Order>
              <PartitionID>3</PartitionID>
              <Label>Windows</Label>
              <Letter>C</Letter>
              <Format>NTFS</Format>
            </ModifyPartition>
          </ModifyPartitions>
        </Disk>
      </DiskConfiguration>
      <ImageInstall>
        <OSImage>
          <InstallFrom>
            <MetaData wcm:action="add">
              <Key>/IMAGE/INDEX</Key>
              <Value>1</Value>
            </MetaData>
          </InstallFrom>
          <InstallTo>
            <DiskID>0</DiskID>
            <PartitionID>3</PartitionID>
          </InstallTo>
          <InstallToAvailablePartition>false</InstallToAvailablePartition>
        </OSImage>
      </ImageInstall>
      <DynamicUpdate>
        <Enable>false</Enable>
        <WillShowUI>Never</WillShowUI>
      </DynamicUpdate>
      <UpgradeData>
        <Upgrade>false</Upgrade>
        <WillShowUI>Never</WillShowUI>
      </UpgradeData>
      <UserData>
        <AcceptEula>true</AcceptEula>
        <FullName>Takt</FullName>
        <Organization>Takt</Organization>
        <ProductKey>
          <WillShowUI>Never</WillShowUI>
        </ProductKey>
      </UserData>
      <EnableFirewall>true</EnableFirewall>
      <Diagnostics>
        <OptIn>false</OptIn>
      </Diagnostics>
      <RunSynchronous>
        <RunSynchronousCommand wcm:action="add">
          <Order>1</Order>
          <Path>reg.exe add "HKLM\SYSTEM\Setup\LabConfig" /v BypassTPMCheck /t REG_DWORD /d 1 /f</Path>
        </RunSynchronousCommand>
        <RunSynchronousCommand wcm:action="add">
          <Order>2</Order>
          <Path>reg.exe add "HKLM\SYSTEM\Setup\LabConfig" /v BypassSecureBootCheck /t REG_DWORD /d 1 /f</Path>
        </RunSynchronousCommand>
        <RunSynchronousCommand wcm:action="add">
          <Order>3</Order>
          <Path>reg.exe add "HKLM\SYSTEM\Setup\LabConfig" /v BypassRAMCheck /t REG_DWORD /d 1 /f</Path>
        </RunSynchronousCommand>
        <RunSynchronousCommand wcm:action="add">
          <Order>4</Order>
          <Path>reg.exe add "HKLM\SYSTEM\Setup\MoSetup" /v AllowUpgradesWithUnsupportedTPMOrCPU /t REG_DWORD /d 1 /f</Path>
        </RunSynchronousCommand>
      </RunSynchronous>
    </component>
  </settings>
  <settings pass="offlineServicing">
    <component name="Microsoft-Windows-LUA-Settings" processorArchitecture="amd64" publicKeyToken="31bf3856ad364e35" language="neutral" versionScope="nonSxS">
      <EnableLUA>false</EnableLUA>
    </component>
    <component name="Microsoft-Windows-PnpCustomizationsNonWinPE" processorArchitecture="amd64" publicKeyToken="31bf3856ad364e35" language="neutral" versionScope="nonSxS">
      <DriverPaths>{{DRIVERS}}
      </DriverPaths>
    </component>
  </settings>
  <settings pass="specialize">
    <component name="Microsoft-Windows-Shell-Setup" processorArchitecture="amd64" publicKeyToken="31bf3856ad364e35" language="neutral" versionScope="nonSxS">
      <ComputerName>TAKT-WIN</ComputerName>
      <TimeZone>UTC</TimeZone>
    </component>
    <component name="Microsoft-Windows-ErrorReportingCore" processorArchitecture="amd64" publicKeyToken="31bf3856ad364e35" language="neutral" versionScope="nonSxS">
      <DisableWER>1</DisableWER>
    </component>
    <component name="Microsoft-Windows-SQMApi" processorArchitecture="amd64" publicKeyToken="31bf3856ad364e35" language="neutral" versionScope="nonSxS">
      <CEIPEnabled>0</CEIPEnabled>
    </component>
    <component name="Microsoft-Windows-SystemRestore-Main" processorArchitecture="amd64" publicKeyToken="31bf3856ad364e35" language="neutral" versionScope="nonSxS">
      <DisableSR>1</DisableSR>
    </component>
    <component name="Microsoft-Windows-International-Core" processorArchitecture="amd64" publicKeyToken="31bf3856ad364e35" language="neutral" versionScope="nonSxS">
      <InputLocale>0409:00000409</InputLocale>
      <SystemLocale>en-US</SystemLocale>
      <UILanguage>en-US</UILanguage>
      <UserLocale>en-US</UserLocale>
    </component>
    <component name="Microsoft-Windows-Deployment" processorArchitecture="amd64" publicKeyToken="31bf3856ad364e35" language="neutral" versionScope="nonSxS">
      <RunSynchronous>
        <RunSynchronousCommand wcm:action="add">
          <Order>1</Order>
          <Path>reg.exe add "HKLM\SOFTWARE\Microsoft\Windows\CurrentVersion\OOBE" /v BypassNRO /t REG_DWORD /d 1 /f</Path>
        </RunSynchronousCommand>
      </RunSynchronous>
    </component>
  </settings>
  <settings pass="oobeSystem">
    <component name="Microsoft-Windows-SecureStartup-FilterDriver" processorArchitecture="amd64" publicKeyToken="31bf3856ad364e35" language="neutral" versionScope="nonSxS">
      <PreventDeviceEncryption>true</PreventDeviceEncryption>
    </component>
    <component name="Microsoft-Windows-EnhancedStorage-Adm" processorArchitecture="amd64" publicKeyToken="31bf3856ad364e35" language="neutral" versionScope="nonSxS">
      <TCGSecurityActivationDisabled>1</TCGSecurityActivationDisabled>
    </component>
    <component name="Microsoft-Windows-Shell-Setup" processorArchitecture="amd64" publicKeyToken="31bf3856ad364e35" language="neutral" versionScope="nonSxS">
      <UserAccounts>
        <LocalAccounts>
          <LocalAccount wcm:action="add">
            <Name>takt</Name>
            <Group>Administrators</Group>
            <Password>
              <Value>{{PASSWORD}}</Value>
              <PlainText>true</PlainText>
            </Password>
          </LocalAccount>
        </LocalAccounts>
      </UserAccounts>
      <AutoLogon>
        <Username>takt</Username>
        <Enabled>true</Enabled>
        <LogonCount>1</LogonCount>
        <Password>
          <Value>{{PASSWORD}}</Value>
          <PlainText>true</PlainText>
        </Password>
      </AutoLogon>
      <OOBE>
        <HideEULAPage>true</HideEULAPage>
        <HideLocalAccountScreen>true</HideLocalAccountScreen>
        <HideOEMRegistrationScreen>true</HideOEMRegistrationScreen>
        <HideOnlineAccountScreens>true</HideOnlineAccountScreens>
        <HideWirelessSetupInOOBE>true</HideWirelessSetupInOOBE>
        <NetworkLocation>Work</NetworkLocation>
        <ProtectYourPC>3</ProtectYourPC>
        <SkipUserOOBE>true</SkipUserOOBE>
        <SkipMachineOOBE>true</SkipMachineOOBE>
      </OOBE>
      <FirstLogonCommands>
        <SynchronousCommand wcm:action="add">
          <Order>1</Order>
          <CommandLine>powershell.exe -NoProfile -ExecutionPolicy Bypass -Command "$f = Get-PSDrive -PSProvider FileSystem | ForEach-Object { Join-Path $_.Root 'TAKTSETUP.PS1' } | Where-Object { Test-Path $_ } | Select-Object -First 1; &amp; $f"</CommandLine>
          <Description>Start OpenSSH for Takt</Description>
        </SynchronousCommand>
      </FirstLogonCommands>
    </component>
  </settings>
</unattend>
`

// winFirstLogonScript runs once, at the first logon: it copies the answer
// disc to C:\takt\setup and starts OpenSSH with Takt's key, so the build
// finishes over SSH where the worker sees every step.
const winFirstLogonScript = `# Takt: first logon of a Windows image build.
$ErrorActionPreference = 'Stop'
$ProgressPreference = 'SilentlyContinue'
New-Item -ItemType Directory -Force -Path C:\takt\setup | Out-Null
Start-Transcript -Path C:\takt\firstlogon.log -Append | Out-Null
try {
  Copy-Item -Path (Join-Path (Split-Path -Parent $PSCommandPath) '*') -Destination C:\takt\setup -Force
  powercfg.exe /change standby-timeout-ac 0
  powercfg.exe /change hibernate-timeout-ac 0
  powercfg.exe /hibernate off
  $p = Start-Process msiexec.exe -ArgumentList '/i', 'C:\takt\setup\OPENSSH.MSI', '/qn', '/norestart' -Wait -PassThru
  if ($p.ExitCode -ne 0 -and $p.ExitCode -ne 3010) { throw "the OpenSSH installer exited with $($p.ExitCode)" }
  New-Item -ItemType Directory -Force -Path C:\ProgramData\ssh | Out-Null
  $keys = 'C:\ProgramData\ssh\administrators_authorized_keys'
  Get-Content C:\takt\setup\TAKT.PUB | Set-Content -Path $keys -Encoding ascii
  icacls.exe $keys /inheritance:r /grant '*S-1-5-32-544:F' /grant '*S-1-5-18:F' | Out-Null
  if (-not (Get-NetFirewallRule -Name takt-sshd -ErrorAction SilentlyContinue)) {
    New-NetFirewallRule -Name takt-sshd -DisplayName 'OpenSSH Server (Takt)' -Direction Inbound -Protocol TCP -LocalPort 22 -Action Allow | Out-Null
  }
  Set-Service -Name sshd -StartupType Automatic
  Restart-Service -Name sshd
  Set-Content -Path C:\takt\firstlogon.ok -Value 'ok'
} catch {
  $_ | Out-String | Set-Content -Path C:\takt\firstlogon.err
  throw
} finally {
  Stop-Transcript | Out-Null
}
`

// winProvisionScript finishes the image over SSH: Git for Windows (with
// its bash on PATH, as on GitHub's runners), long paths, and nothing that
// would run in the background of a job (sleep, Windows Update, indexing,
// scheduled defrag, Defender scanning C:).
const winProvisionScript = `# Takt: finish a Windows image build.
$ErrorActionPreference = 'Stop'
$ProgressPreference = 'SilentlyContinue'
function Say($m) { Write-Output "takt: $m" }
Say 'installing Git for Windows'
$p = Start-Process C:\takt\setup\GIT.EXE -ArgumentList '/VERYSILENT', '/NORESTART', '/NOCANCEL', '/SP-', '/SUPPRESSMSGBOXES', '/o:PathOption=Cmd' -Wait -PassThru
if ($p.ExitCode -ne 0) { throw "the Git installer exited with $($p.ExitCode)" }
$path = [Environment]::GetEnvironmentVariable('Path', 'Machine')
foreach ($d in 'C:\Program Files\Git\cmd', 'C:\Program Files\Git\bin') {
  if (($path -split ';') -notcontains $d) { $path = "$path;$d" }
}
[Environment]::SetEnvironmentVariable('Path', $path, 'Machine')
& 'C:\Program Files\Git\cmd\git.exe' config --system core.longpaths true
& 'C:\Program Files\Git\cmd\git.exe' config --system --add safe.directory '*'
Set-ItemProperty -Path 'HKLM:\SYSTEM\CurrentControlSet\Control\FileSystem' -Name LongPathsEnabled -Value 1 -Type DWord
Say 'turning off sleep, Windows Update, indexing and scans of C:\'
powercfg.exe /change standby-timeout-ac 0
powercfg.exe /change monitor-timeout-ac 0
powercfg.exe /hibernate off
$wu = 'HKLM:\SOFTWARE\Policies\Microsoft\Windows\WindowsUpdate\AU'
New-Item -Path $wu -Force | Out-Null
Set-ItemProperty -Path $wu -Name NoAutoUpdate -Value 1 -Type DWord
foreach ($s in 'wuauserv', 'WSearch', 'SysMain') {
  Stop-Service -Name $s -Force -ErrorAction SilentlyContinue
  Set-Service -Name $s -StartupType Disabled -ErrorAction SilentlyContinue
}
try { Add-MpPreference -ExclusionPath 'C:\' } catch { Say "Defender still scans C:\ ($_)" }
# PowerShell 5.1 turns a native command's redirected stderr into an error,
# which stops the script, so schtasks' output stays as it is.
schtasks.exe /Change /TN '\Microsoft\Windows\Defrag\ScheduledDefrag' /Disable
$wl = 'HKLM:\SOFTWARE\Microsoft\Windows NT\CurrentVersion\Winlogon'
Set-ItemProperty -Path $wl -Name AutoAdminLogon -Value '0'
Remove-ItemProperty -Path $wl -Name DefaultPassword -ErrorAction SilentlyContinue
Say 'done'
`
