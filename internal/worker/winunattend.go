//go:build !windows

package worker

import (
	"encoding/xml"
	"strings"
)

// The Windows image is installed unattended the way dockur/windows
// (https://github.com/dockur/windows, MIT licence, Copyright (c) the dockur
// authors) does it, which is how Omarchy's Windows VM gets Windows:
// Microsoft's own Windows 11 ISO, an answer file that picks Pro with
// Microsoft's generic installation key (it installs, it doesn't activate),
// partitions the disk, skips the TPM, Secure Boot and RAM checks through
// LabConfig, and goes through OOBE without questions.
// The answer file below is adapted from dockur's win11x64.xml;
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
          <Key>VK7JG-NPHTM-C97JM-9MPGT-3V66T</Key>
          <WillShowUI>OnError</WillShowUI>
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

// winSetupStep is one command that finishes the image over SSH, run by
// cmd.exe. They are separate plain commands, not one PowerShell script:
// Defender's script scanning (AMSI) took a script that turns off Windows
// Update, excludes a drive from scans and removes the autologon for
// malware and refused to run it.
type winSetupStep struct {
	What    string
	Command string
	Fatal   bool // the image is no use without it
}

// winSetupSteps install Git for Windows (with its bash on PATH, as on
// GitHub's runners) and long paths, the boot task that starts a job's own
// Takt worker from its join disc (as the takt account, whose password
// mustn't expire under it), and turn off what would run in the background
// of a job: sleep, Windows Update, indexing, scheduled defrag, and Defender
// scanning the job's checkout and caches.
func winSetupSteps(password string) []winSetupStep {
	return append([]winSetupStep{
		{"keeping the account's password from expiring", `net accounts /maxpwage:unlimited`, true},
		{"installing the boot task that starts a job's Takt worker", `copy /y C:\takt\setup\TAKTBOOT.CMD C:\takt\boot.cmd && schtasks /Create /TN TaktWorker /SC ONSTART /RU takt /RP "` + password + `" /RL HIGHEST /TR C:\takt\boot.cmd /F`, true},
	}, winBaseSteps...)
}

var winBaseSteps = []winSetupStep{
	{"installing Git for Windows", `start "" /wait C:\takt\setup\GIT.EXE /VERYSILENT /NORESTART /NOCANCEL /SP- /SUPPRESSMSGBOXES /o:PathOption=Cmd`, true},
	{"checking Git", `"C:\Program Files\Git\cmd\git.exe" --version`, true},
	{"putting Git and its bash on PATH", powershellCommand(`$p = [Environment]::GetEnvironmentVariable('Path', 'Machine'); foreach ($d in 'C:\Program Files\Git\cmd', 'C:\Program Files\Git\bin') { if (($p -split ';') -notcontains $d) { $p = "$p;$d" } }; [Environment]::SetEnvironmentVariable('Path', $p, 'Machine')`), true},
	{"configuring Git", `"C:\Program Files\Git\cmd\git.exe" config --system core.longpaths true && "C:\Program Files\Git\cmd\git.exe" config --system --add safe.directory *`, true},
	{"allowing long paths", `reg add HKLM\SYSTEM\CurrentControlSet\Control\FileSystem /v LongPathsEnabled /t REG_DWORD /d 1 /f`, true},
	{"turning off sleep", `powercfg /change standby-timeout-ac 0 && powercfg /change hibernate-timeout-ac 0 && powercfg /change monitor-timeout-ac 0 && powercfg /hibernate off`, true},
	{"turning off Windows Update", `reg add HKLM\SOFTWARE\Policies\Microsoft\Windows\WindowsUpdate\AU /v NoAutoUpdate /t REG_DWORD /d 1 /f && sc config wuauserv start= disabled`, false},
	{"turning off indexing", `sc config WSearch start= disabled`, false},
	{"turning off scheduled defrag", `schtasks /Change /TN "\Microsoft\Windows\Defrag\ScheduledDefrag" /Disable`, false},
	{"keeping Defender out of the checkout and caches", `powershell.exe -NoProfile -NonInteractive -Command "Add-MpPreference -ExclusionPath C:\w, C:\Users\takt"`, false},
	{"ending the automatic logon", `reg add "HKLM\SOFTWARE\Microsoft\Windows NT\CurrentVersion\Winlogon" /v AutoAdminLogon /t REG_SZ /d 0 /f && (reg delete "HKLM\SOFTWARE\Microsoft\Windows NT\CurrentVersion\Winlogon" /v DefaultPassword /f 2>nul & exit /b 0)`, false},
}

// winBootScript is C:\takt\boot.cmd, which the TaktWorker task runs at every
// boot: in a job's VM it finds the join disc (TAKTJOIN.JSON and the
// coordinator's TAKT.EXE), and runs that build as the VM's worker for its
// one job. A VM without the disc (the image's build, its test boot) has
// nothing to do.
const winBootScript = "@echo off\r\n" +
	"rem Takt: start this VM's worker for its job, from the join disc.\r\n" +
	"for /l %%i in (1,1,60) do (\r\n" +
	"  for %%d in (D E F G H I J K L) do (\r\n" +
	"    if exist %%d:\\TAKTJOIN.JSON (\r\n" +
	"      copy /y %%d:\\TAKT.EXE C:\\takt\\takt.exe >nul\r\n" +
	"      C:\\takt\\takt.exe worker ephemeral %%d:\\TAKTJOIN.JSON > C:\\takt\\worker.log 2>&1\r\n" +
	"      exit /b\r\n" +
	"    )\r\n" +
	"  )\r\n" +
	"  ping -n 3 127.0.0.1 >nul\r\n" +
	")\r\n"
