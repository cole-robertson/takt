# Takt for the whole Windows machine. `takt system script` prints this, and
# the coordinator's join installer runs it: an administrator (one User
# Account Control prompt) runs Install-TaktSystem once, and Takt's
# coordinator and worker become Windows services that start at boot, with
# no one logged on, as a local account of Takt's own (takt). That account
# owns Takt's state, caches and programs in %ProgramData%\takt and runs the
# jobs; the person who installed reaches the coordinator's socket and reads
# the worker's config. A per-user install of that person's moves in place.
# Uninstall-TaktSystem removes it all. takt.exe itself registers no service
# and writes no script: this does. It runs in Windows PowerShell 5.1 and
# later.

function Initialize-TaktLsa {
  if ('TaktLsa' -as [type]) { return }
  Add-Type -TypeDefinition @'
using System;
using System.Runtime.InteropServices;
public static class TaktLsa {
  [StructLayout(LayoutKind.Sequential)] struct LsaString { public ushort Length; public ushort MaximumLength; public IntPtr Buffer; }
  [StructLayout(LayoutKind.Sequential)] struct LsaAttributes { public int Length; public IntPtr RootDirectory; public IntPtr ObjectName; public int Attributes; public IntPtr SecurityDescriptor; public IntPtr SecurityQualityOfService; }
  [DllImport("advapi32.dll")] static extern uint LsaOpenPolicy(IntPtr system, ref LsaAttributes attrs, int access, out IntPtr policy);
  [DllImport("advapi32.dll")] static extern uint LsaAddAccountRights(IntPtr policy, byte[] sid, LsaString[] rights, int count);
  [DllImport("advapi32.dll")] static extern uint LsaRemoveAccountRights(IntPtr policy, byte[] sid, bool all, LsaString[] rights, int count);
  [DllImport("advapi32.dll")] static extern uint LsaClose(IntPtr policy);
  [DllImport("advapi32.dll")] static extern int LsaNtStatusToWinError(uint status);
  static IntPtr Open() {
    var attrs = new LsaAttributes(); IntPtr policy;
    uint st = LsaOpenPolicy(IntPtr.Zero, ref attrs, 0x000F0FFF, out policy);
    if (st != 0) throw new System.ComponentModel.Win32Exception(LsaNtStatusToWinError(st));
    return policy;
  }
  static byte[] Sid(string s) {
    var sid = new System.Security.Principal.SecurityIdentifier(s);
    var b = new byte[sid.BinaryLength]; sid.GetBinaryForm(b, 0); return b;
  }
  public static void Add(string sid, string right) {
    IntPtr policy = Open();
    var r = new LsaString(); r.Buffer = Marshal.StringToHGlobalUni(right);
    r.Length = (ushort)(right.Length * 2); r.MaximumLength = (ushort)(r.Length + 2);
    try {
      uint st = LsaAddAccountRights(policy, Sid(sid), new LsaString[] { r }, 1);
      if (st != 0) throw new System.ComponentModel.Win32Exception(LsaNtStatusToWinError(st));
    } finally { Marshal.FreeHGlobal(r.Buffer); LsaClose(policy); }
  }
  public static void RemoveAll(string sid) {
    IntPtr policy = Open();
    try { LsaRemoveAccountRights(policy, Sid(sid), true, null, 0); } finally { LsaClose(policy); }
  }
}
'@
}

# The folders of a system install (internal/paths SystemLayout).
function Get-TaktSystemLayout([string]$Account = '') {
  $root = Join-Path $env:ProgramData 'takt'
  if (-not $Account) {
    # The account an earlier install made, else takt.
    $Account = 'takt'
    $marker = Join-Path $root 'system.json'
    if (Test-Path $marker) { try { $a = (Get-Content -Raw $marker | ConvertFrom-Json).account; if ($a) { $Account = $a } } catch { } }
  }
  [pscustomobject]@{
    Account = $Account
    Root    = $root
    State   = Join-Path $root 'state'
    Cache   = Join-Path $root 'cache'
    Bin     = Join-Path $root 'bin'
    Run     = Join-Path $root 'run'
    Builds  = Join-Path $root 'builds'
    Marker  = Join-Path $root 'system.json'
  }
}

function Assert-TaktAdmin {
  $p = New-Object Security.Principal.WindowsPrincipal([Security.Principal.WindowsIdentity]::GetCurrent())
  if (-not $p.IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)) {
    throw 'takt: installing Takt for the whole machine needs an administrator once: run this in PowerShell as administrator (or install for yourself alone: the join line with -User, or takt setup --user)'
  }
}

function New-TaktPassword {
  $bytes = New-Object byte[] 30
  [Security.Cryptography.RandomNumberGenerator]::Create().GetBytes($bytes)
  # Every kind of character Windows' password rules may ask for.
  ([Convert]::ToBase64String($bytes) -replace '[+/=]', '') + 'Tk7!'
}

# Edit-TaktPath adds or removes dir in a PATH kept in the registry, keeping
# its kind (%VARS% stay unexpanded).
function Edit-TaktPath($key, [string]$dir, [switch]$Remove) {
  if (-not $key) { return }
  $p = [string]$key.GetValue('Path', '', 'DoNotExpandEnvironmentNames')
  $parts = @($p -split ';' | Where-Object { $_ -and $_.TrimEnd('\') -ne $dir.TrimEnd('\') })
  if (-not $Remove) { $parts += $dir }
  $new = $parts -join ';'
  if ($new -ne $p) { $key.SetValue('Path', $new, [Microsoft.Win32.RegistryValueKind]::ExpandString) }
  $key.Close()
}

# Test-TaktWSL says whether WSL is installed, without asking wsl.exe: on a
# Windows without WSL, wsl.exe is a stub that waits a minute for a key press
# to install it.
function Test-TaktWSL {
  if (Get-Service -Name 'WSLService', 'LxssManager' -ErrorAction SilentlyContinue) { return $true }
  return [bool]($env:ProgramFiles -and (Test-Path (Join-Path $env:ProgramFiles 'WSL\wsl.exe')))
}

# The coordinator's port, open to the fleet's other machines on private
# and domain networks, never public ones (a cafe's Wi-Fi), and its mDNS
# answers (UDP 5353), so the installer on another machine finds the
# fleet. Made before the coordinator first listens, so Windows never asks
# about it; uninstall removes both. On a network Windows calls Public it
# says how to make it Private, or to let the port in there too.
function Set-TaktFirewallRule([switch]$Remove) {
  if (-not (Get-Command New-NetFirewallRule -ErrorAction SilentlyContinue)) { return }
  Remove-NetFirewallRule -Name 'takt-coordinator' -ErrorAction SilentlyContinue
  Remove-NetFirewallRule -Name 'takt-discovery' -ErrorAction SilentlyContinue
  if ($Remove) { return }
  New-NetFirewallRule -Name 'takt-coordinator' -DisplayName 'Takt coordinator (TCP 7743)' -Description 'Lets the other machines of your Takt fleet reach its coordinator on this machine. Takt removes it when it is uninstalled.' -Direction Inbound -Protocol TCP -LocalPort 7743 -Profile Domain, Private -Action Allow | Out-Null
  New-NetFirewallRule -Name 'takt-discovery' -DisplayName 'Takt coordinator discovery (UDP 5353)' -Description 'Lets the installer on your other machines find this Takt coordinator (mDNS). Takt removes it when it is uninstalled.' -Direction Inbound -Protocol UDP -LocalPort 5353 -Profile Domain, Private -Action Allow | Out-Null
  Write-Host 'takt: opened TCP 7743 (and mDNS, UDP 5353, for finding it) in Windows Firewall for the fleet''s other machines, on private networks only (rule "Takt coordinator (TCP 7743)")'
  $public = @(Get-NetConnectionProfile -ErrorAction SilentlyContinue | Where-Object { $_.NetworkCategory -eq 'Public' })
  foreach ($n in $public) {
    Write-Host "takt: Windows calls the network `"$($n.Name)`" Public, so your other machines can't reach the coordinator on it. If it is your own network, make it private: Settings, Network & internet, its properties, Private network (or Set-NetConnectionProfile -InterfaceIndex $($n.InterfaceIndex) -NetworkCategory Private, as administrator). To let them in on public networks too: Set-NetFirewallRule -Name takt-coordinator, takt-discovery -Profile Any"
  }
}

# Invoke-TaktNative runs a program: what it writes to stderr is output, never
# an error that stops this script (Windows PowerShell 5.1 turns it into one
# under $ErrorActionPreference = 'Stop').
function Invoke-TaktNative([scriptblock]$block) {
  $saved = $ErrorActionPreference
  $ErrorActionPreference = 'Continue'
  try { & $block 2>&1 | ForEach-Object { if ($_ -is [Management.Automation.ErrorRecord]) { $_.Exception.Message } else { $_ } } }
  finally { $ErrorActionPreference = $saved }
}

# Add-TaktServiceAce adds to a service's SDDL an entry that lets $sid query,
# start, stop and restart it (and read its security), before the SACL;
# nothing when it has one already. '' when $sddl isn't one.
function Add-TaktServiceAce([string]$sddl, [string]$sid) {
  if ($sddl -notmatch '^D:') { return '' }
  $ace = "(A;;CCLCSWRPWPDTLOCRRC;;;$sid)"
  if ($sddl.Contains($ace)) { return $sddl }
  $i = $sddl.IndexOf('S:')
  if ($i -lt 0) { return $sddl + $ace }
  return $sddl.Substring(0, $i) + $ace + $sddl.Substring($i)
}

function Set-TaktAcl([string]$path, [string[]]$grants) {
  Invoke-TaktNative { & icacls.exe $path /inheritance:r /grant:r @grants /Q } | Out-Null
  if ($LASTEXITCODE -ne 0) { throw "takt: icacls $path failed (exit $LASTEXITCODE)" }
}

function Install-TaktSystem {
  param(
    [Parameter(Mandatory = $true)][string]$Source, # the folder with takt.exe and takt-worker.exe
    [Parameter(Mandatory = $true)][string]$Version,
    [string]$Person = '', # who uses Takt here (DOMAIN\name); who runs this when empty
    [switch]$Coordinator, # run the coordinator here too
    [switch]$WorkerOnly, # a worker of another machine's fleet: no coordinator here, whatever the per-user install left
    [string[]]$JoinArgs = @(), # takt worker join's arguments, from the join line
    [string]$Account = '' # the services' account: takt unless named
  )
  $ErrorActionPreference = 'Stop'
  Assert-TaktAdmin
  $L = Get-TaktSystemLayout $Account
  $me = [Security.Principal.WindowsIdentity]::GetCurrent()
  if (-not $Person) { $Person = $me.Name }
  $personSid = (New-Object Security.Principal.NTAccount $Person).Translate([Security.Principal.SecurityIdentifier]).Value
  $profileDir = (Get-CimInstance Win32_UserProfile -Filter "SID='$personSid'").LocalPath
  Write-Host "takt: installing takt $Version for the whole machine, for $Person"

  # 1. The account: a local user of Takt's own, with a password only the
  # service control manager is given, never written anywhere.
  $plain = New-TaktPassword
  $secure = ConvertTo-SecureString $plain -AsPlainText -Force
  $about = 'Takt: runs the jobs Takt sends this machine'
  $existing = Get-LocalUser -Name $L.Account -ErrorAction SilentlyContinue
  if ($existing -and $existing.Description -ne $about) {
    # Someone's own account by that name: never take it over.
    throw "takt: a local account $($L.Account) is here already, and Takt didn't make it; name another for Takt's services with -Account <name>"
  }
  if ($existing) {
    Set-LocalUser -Name $L.Account -Password $secure -PasswordNeverExpires $true -Description $about
  } else {
    New-LocalUser -Name $L.Account -Password $secure -PasswordNeverExpires -UserMayNotChangePassword -AccountNeverExpires -Description $about | Out-Null
    Write-Host "takt: made the account $($L.Account)"
  }
  $sid = (Get-LocalUser -Name $L.Account).SID.Value
  try { Add-LocalGroupMember -SID 'S-1-5-32-545' -Member $L.Account -ErrorAction Stop } catch { } # Users, as any account; never Administrators
  $hide = 'HKLM:\SOFTWARE\Microsoft\Windows NT\CurrentVersion\Winlogon\SpecialAccounts\UserList'
  New-Item -Path $hide -Force | Out-Null
  New-ItemProperty -Path $hide -Name $L.Account -Value 0 -PropertyType DWord -Force | Out-Null
  Initialize-TaktLsa
  [TaktLsa]::Add($sid, 'SeServiceLogonRight')

  # 2. Takt's services stop while their files move.
  foreach ($s in 'takt-worker', 'takt-coordinator') {
    if (Get-Service -Name $s -ErrorAction SilentlyContinue) { Stop-Service -Name $s -Force -ErrorAction SilentlyContinue }
  }

  # 3. The person's own install moves in: its Scheduled Tasks stop and go,
  # and its state (worker key, token, the coordinator's database), config,
  # caches and served builds move here.
  $notes = @()
  $hadCoordinator = $false
  $wslMoved = $false
  if ($profileDir) {
    $local = Join-Path $profileDir 'AppData\Local'
    $roaming = Join-Path $profileDir 'AppData\Roaming'
    $oldBin = Join-Path $local 'takt\bin'
    foreach ($t in 'takt-worker', 'takt-coordinator') {
      if (Get-ScheduledTask -TaskName $t -ErrorAction SilentlyContinue) {
        if ($t -eq 'takt-coordinator') { $hadCoordinator = $true }
        Stop-ScheduledTask -TaskName $t -ErrorAction SilentlyContinue
        Unregister-ScheduledTask -TaskName $t -Confirm:$false
        Write-Host "takt: removed $Person's Scheduled Task $t"
      }
    }
    # Its programs end: by their path, the old install's alone.
    $deadline = (Get-Date).AddSeconds(20)
    while ((Get-Date) -lt $deadline -and @(Get-Process -Name takt, takt-worker -ErrorAction SilentlyContinue | Where-Object { $_.Path -and $_.Path.StartsWith($oldBin, [StringComparison]::OrdinalIgnoreCase) }).Count -gt 0) { Start-Sleep -Milliseconds 500 }
    Get-Process -Name takt, takt-worker -ErrorAction SilentlyContinue | Where-Object { $_.Path -and $_.Path.StartsWith($oldBin, [StringComparison]::OrdinalIgnoreCase) } | Stop-Process -Force -ErrorAction SilentlyContinue
    Start-Sleep -Seconds 1
    New-Item -ItemType Directory -Force -Path $L.State | Out-Null
    $oldState = Join-Path $local 'takt\state'
    if (-not (Test-Path $oldState)) { $oldState = Join-Path $profileDir '.local\state\takt' }
    if ((Test-Path $oldState) -and -not (Test-Path (Join-Path $L.State 'worker.key')) -and -not (Test-Path (Join-Path $L.State 'takt.db'))) {
      if (Test-Path (Join-Path $oldState 'takt.db')) { $hadCoordinator = $true }
      Get-ChildItem -Force $oldState | Where-Object { $_.Name -ne 'coord.sock' } | ForEach-Object { Move-Item -Force $_.FullName (Join-Path $L.State $_.Name) }
      Remove-Item -Recurse -Force $oldState -ErrorAction SilentlyContinue
      Write-Host "takt: moved $oldState to $($L.State)"
    }
    $oldConfig = Join-Path $roaming 'takt\worker.json'
    if ((Test-Path $oldConfig) -and -not (Test-Path (Join-Path $L.State 'worker.json'))) {
      Move-Item -Force $oldConfig (Join-Path $L.State 'worker.json')
      Write-Host "takt: moved $oldConfig to $($L.State)"
    }
    $oldCache = Join-Path $local 'takt\cache'
    if (Test-Path $oldCache) {
      $empty = -not (Test-Path $L.Cache) -or -not (Get-ChildItem -Force $L.Cache -ErrorAction SilentlyContinue)
      if ($empty -and (Split-Path -Qualifier $oldCache) -eq (Split-Path -Qualifier $L.Cache)) {
        if (Test-Path $L.Cache) { Remove-Item -Force $L.Cache }
        Move-Item -Force $oldCache $L.Cache
        Write-Host "takt: moved $oldCache to $($L.Cache)"
      } else {
        $why = if ($empty) { "on another disk" } else { "$($L.Cache) has a cache already" }
        $notes += "$oldCache stays where it is ($why): Takt rebuilds what it needs in $($L.Cache); delete the old one when you like"
      }
    }
    $oldBuilds = Join-Path $profileDir '.local\share\takt\bin'
    if ((Test-Path $oldBuilds) -and -not (Test-Path $L.Builds)) {
      Move-Item -Force $oldBuilds $L.Builds
      Write-Host "takt: moved $oldBuilds to $($L.Builds)"
    }
    # Its Linux VM, the WSL distro takt-linux: its disk (ext4.vhdx, with
    # its Docker images and caches) moved with the cache; WSL registers
    # distros per user, so its registration leaves the person (without
    # wsl --unregister, which would delete the disk) and the account
    # registers the same disk below (wsl --import-in-place).
    $wslKeys = if ($personSid -eq $me.User.Value) { 'HKCU:\Software\Microsoft\Windows\CurrentVersion\Lxss' } else { "Registry::HKEY_USERS\$personSid\Software\Microsoft\Windows\CurrentVersion\Lxss" }
    if ((Test-TaktWSL) -and (Test-Path $wslKeys)) {
      foreach ($k in Get-ChildItem $wslKeys -ErrorAction SilentlyContinue) {
        if ((Get-ItemProperty $k.PSPath -ErrorAction SilentlyContinue).DistributionName -eq 'takt-linux') {
          if ($personSid -eq $me.User.Value) { Invoke-TaktNative { & wsl.exe --terminate takt-linux } | Out-Null; $global:LASTEXITCODE = 0 }
          Remove-Item -Recurse -Force $k.PSPath
          $wslMoved = $true
          Write-Host "takt: took WSL distro takt-linux from $Person (its disk moves with the cache)"
        }
      }
    }
    # The old folder leaves the person's PATH; its programs go.
    $envKey = if ($personSid -eq $me.User.Value) { [Microsoft.Win32.Registry]::CurrentUser.OpenSubKey('Environment', $true) } else { [Microsoft.Win32.Registry]::Users.OpenSubKey("$personSid\Environment", $true) }
    Edit-TaktPath $envKey $oldBin -Remove
    if ((Test-Path $oldBin) -and ($oldBin.TrimEnd('\') -ne $Source.TrimEnd('\'))) { Remove-Item -Recurse -Force $oldBin -ErrorAction SilentlyContinue }
  }

  # 4. The folders, each with its own access: SYSTEM and Administrators
  # everywhere; takt changes its state, caches, programs and builds; the
  # person reads the programs, opens the socket's folder and stages builds,
  # and of the state reads the worker's config alone.
  foreach ($d in $L.Root, $L.State, $L.Cache, $L.Bin, $L.Run, $L.Builds) { New-Item -ItemType Directory -Force -Path $d | Out-Null }
  $sys = '*S-1-5-18:(OI)(CI)F'; $admins = '*S-1-5-32-544:(OI)(CI)F'
  $taktAce = "*${sid}:(OI)(CI)M"; $personAce = "*${personSid}:(OI)(CI)M"
  Set-TaktAcl $L.Root @($sys, $admins, "*${sid}:(OI)(CI)RX", '*S-1-5-32-545:RX')
  Set-TaktAcl $L.State @($sys, $admins, $taktAce)
  Set-TaktAcl $L.Cache @($sys, $admins, $taktAce)
  Set-TaktAcl $L.Bin @($sys, $admins, $taktAce, '*S-1-5-32-545:(OI)(CI)RX')
  Set-TaktAcl $L.Builds @($sys, $admins, $taktAce, '*S-1-5-32-545:(OI)(CI)RX', $personAce)
  Set-TaktAcl $L.Run @($sys, $admins, $taktAce, $personAce)
  # What moved in keeps no access of its own: it inherits the folder's.
  foreach ($d in $L.State, $L.Cache, $L.Builds) {
    if (Get-ChildItem -Force $d -ErrorAction SilentlyContinue) { Invoke-TaktNative { & icacls.exe "$d\*" /reset /T /C /Q } | Out-Null }
    # And it is the account's: a moved file keeps its owner (the person),
    # which git, for one, refuses in a repository ("dubious ownership").
    Invoke-TaktNative { & icacls.exe $d /setowner "*$sid" /T /C /Q } | Out-Null
  }
  # The person's WSL distro, now the account's: the same disk registered
  # for it, so Linux jobs keep their Docker images and caches.
  $vhdx = Join-Path $L.Cache 'linux-vm\wsl\ext4.vhdx'
  if ($wslMoved -and (Test-Path $vhdx)) {
    $cred = New-Object Management.Automation.PSCredential(".\$($L.Account)", $secure)
    $code = -1
    try {
      $p = Start-Process -FilePath 'wsl.exe' -ArgumentList '--import-in-place', 'takt-linux', "`"$vhdx`"" -Credential $cred -LoadUserProfile -WindowStyle Hidden -Wait -PassThru -ErrorAction Stop
      $code = $p.ExitCode
    } catch { $code = -2 }
    if ($code -eq 0) {
      Write-Host "takt: WSL distro takt-linux is $($L.Account)'s now, with its Docker images and caches"
    } else {
      # The worker makes a fresh one as the account on its first Linux job.
      Move-Item -Force $vhdx "$vhdx.from-person" -ErrorAction SilentlyContinue
      $notes += "WSL didn't register takt-linux for $($L.Account) (exit $code): the worker makes a fresh one on its first Linux job; the old disk is $vhdx.from-person (delete it when you like)"
    }
  }

  # 5. The programs, owned by the folder's rules: the worker updates itself
  # with a new versioned build, never renaming over one that runs.
  # The build the per-user worker runs (versions\takt-<current>.exe) is the
  # newest: a takt.exe beside it may be older (its update left it behind).
  $fresh = @{ 'takt.exe' = (Join-Path $Source 'takt.exe') }
  $cur = Join-Path $Source 'current'
  if (Test-Path $cur) {
    $v = (Get-Content -Raw $cur).Trim()
    $vb = Join-Path $Source "versions\takt-$v.exe"
    if ($v -and (Test-Path $vb)) { $fresh['takt.exe'] = $vb; $Version = $v }
  }
  foreach ($n in 'takt.exe', 'takt-worker.exe') {
    $src = if ($fresh.ContainsKey($n)) { $fresh[$n] } else { Join-Path $Source $n }; $dst = Join-Path $L.Bin $n
    if (-not (Test-Path $src)) { throw "takt: $src is missing" }
    if ($src -ne $dst) {
      Copy-Item -Force $src "$dst.new"
      Remove-Item -Force "$dst.old" -ErrorAction SilentlyContinue
      try { Move-Item -Force "$dst.new" $dst } catch { Move-Item -Force $dst "$dst.old"; Move-Item -Force "$dst.new" $dst }
    }
  }
  $versions = Join-Path $L.Bin 'versions'
  New-Item -ItemType Directory -Force -Path $versions | Out-Null
  $build = Join-Path $versions "takt-$Version.exe"
  if (-not (Test-Path $build)) { Copy-Item (Join-Path $L.Bin 'takt.exe') "$build.download"; Move-Item -Force "$build.download" $build }
  [IO.File]::WriteAllText((Join-Path $L.Bin 'current'), "$Version`r`n", (New-Object Text.ASCIIEncoding))

  # 6. What every Takt process here reads first (internal/paths System).
  $j = { param($s) '"' + ($s -replace '\\', '\\' -replace '"', '\"') + '"' }
  $json = "{`n  `"account`": $(& $j $L.Account),`n  `"home`": $(& $j $L.Root),`n  `"state`": $(& $j $L.State),`n  `"cache`": $(& $j $L.Cache),`n  `"bin`": $(& $j $L.Bin),`n  `"run`": $(& $j $L.Run),`n  `"users`": [$(& $j $Person)]`n}`n"
  [IO.File]::WriteAllText($L.Marker, $json, (New-Object Text.UTF8Encoding $false))
  Invoke-TaktNative { & icacls.exe $L.Marker /grant '*S-1-5-32-545:R' /Q } | Out-Null

  # 7. takt on the machine's PATH.
  Edit-TaktPath ([Microsoft.Win32.Registry]::LocalMachine.OpenSubKey('SYSTEM\CurrentControlSet\Control\Session Manager\Environment', $true)) $L.Bin
  [Environment]::SetEnvironmentVariable('TAKT_PATH_CHANGED', $null, 'Machine') # tells Windows the environment changed
  if (-not (($env:Path -split ';') -contains $L.Bin)) { $env:Path = "$($L.Bin);$env:Path" }

  # 8. The services: at boot, as takt, started again when they fail. Not
  # delayed: the worker retries until the network is up, and a delayed start
  # keeps the machine out of the fleet for about 2 minutes after each boot.
  $svcExe = Join-Path $L.Bin 'takt-worker.exe'
  $runCoordinator = $Coordinator -or (-not $WorkerOnly -and ($hadCoordinator -or (Test-Path (Join-Path $L.State 'takt.db'))))
  $want = @(, @('takt-worker', 'worker service', 'Takt worker', 'Runs the jobs the Takt coordinator sends this machine. Its log: %ProgramData%\takt\state\worker.log. More: https://takt.now/how-it-works/'))
  if ($runCoordinator) { $want = @(, @('takt-coordinator', 'worker service coordinator', 'Takt coordinator', "Holds the Takt fleet's queue and decides where each job runs. More: https://takt.now/how-it-works/")) + $want }
  foreach ($w in $want) {
    $name = $w[0]; $binPath = "`"$svcExe`" $($w[1])"
    if (Get-Service -Name $name -ErrorAction SilentlyContinue) {
      $s = Get-CimInstance Win32_Service -Filter "Name='$name'"
      $r = Invoke-CimMethod -InputObject $s -MethodName Change -Arguments @{ PathName = $binPath; StartName = ".\$($L.Account)"; StartPassword = $plain }
      if ($r.ReturnValue -ne 0) { throw "takt: changing the service $name failed ($($r.ReturnValue))" }
    } else {
      $cred = New-Object Management.Automation.PSCredential(".\$($L.Account)", $secure)
      New-Service -Name $name -BinaryPathName $binPath -DisplayName $w[2] -Description $w[3] -StartupType Automatic -Credential $cred | Out-Null
    }
    Invoke-TaktNative { & sc.exe config $name start= auto } | Out-Null
    Invoke-TaktNative { & sc.exe failure $name reset= 86400 actions= restart/5000/restart/10000/restart/60000 } | Out-Null
    Invoke-TaktNative { & sc.exe failureflag $name 1 } | Out-Null
    # The person starts, stops and restarts it (a deploy does) without an
    # administrator: an entry of their own in the service's DACL.
    $sd = ((Invoke-TaktNative { & sc.exe sdshow $name }) -join '').Trim()
    $sd = Add-TaktServiceAce $sd $personSid
    if ($sd) { Invoke-TaktNative { & sc.exe sdset $name $sd } | Out-Null }
  }
  Remove-Variable plain, secure

  # 9. What this machine's jobs and VMs need, for the whole machine, before
  # either service starts: Git for Windows first, so the services find it
  # from their first job (they find it later too: gitship.FindGit).
  # Then start: the coordinator, this machine's worker joined to it (or to
  # the coordinator the join line names), then the worker.
  $exe = Join-Path $L.Bin 'takt.exe'
  $config = Join-Path $L.State 'worker.json'
  $prepared = $false
  if ($runCoordinator -or $JoinArgs.Count -gt 0 -or (Test-Path $config)) {
    Invoke-TaktNative { & $exe worker prepare-windows } | Write-Host
    $prepared = $true
  }
  if ($runCoordinator) {
    Set-TaktFirewallRule
    Start-Service -Name 'takt-coordinator'
    $sock = Join-Path $L.Run 'coord.sock'
    $deadline = (Get-Date).AddSeconds(60)
    while ((Get-Date) -lt $deadline -and -not (Test-Path $sock)) { Start-Sleep -Milliseconds 500 }
    if (-not (Test-Path $sock)) { throw "takt: the coordinator didn't start (see $(Join-Path $L.State 'coordinator.log'))" }
  }
  if ($JoinArgs.Count -gt 0) {
    Invoke-TaktNative { & $exe worker join @JoinArgs } | Write-Host
    if ($LASTEXITCODE -ne 0) { throw "takt: takt worker join failed (exit $LASTEXITCODE)" }
  } elseif ($runCoordinator -and -not (Test-Path $config)) {
    Invoke-TaktNative { & $exe system join-self } | Write-Host
    if ($LASTEXITCODE -ne 0) { throw "takt: this machine's worker didn't join its coordinator (exit $LASTEXITCODE)" }
  }
  if (Test-Path $config) {
    Invoke-TaktNative { & icacls.exe $config /grant "*${personSid}:R" /Q } | Out-Null # the person's takt reaches the coordinator with it
    if (-not $prepared) { Invoke-TaktNative { & $exe worker prepare-windows } | Write-Host }
    Start-Service -Name 'takt-worker'
  } else {
    $notes += 'the worker joins with the line takt join-command prints on the coordinator'
  }
  foreach ($s in Get-CimInstance Win32_Service | Where-Object { $_.Name -in 'takt-worker', 'takt-coordinator' }) {
    Write-Host "takt: service $($s.Name): $($s.State), as $($s.StartName), from boot"
  }
  foreach ($n in $notes) { Write-Host "takt: note: $n" }
  Write-Host "takt: Takt runs for the whole machine as $($L.Account), from boot with no one logged on; programs in $($L.Bin) (on the PATH of new windows)"
}

function Uninstall-TaktSystem {
  param(
    [switch]$KeepAccount, # keep the takt account
    [string[]]$AlsoRemove = @(), # the agent skills takt setup installed for the person
    # The takt.exe that runs this (takt uninstall): it waits for it, so it
    # is spared, and moved out of the folder that goes, to $SpareTo,
    # which it deletes once it ends (Windows moves a running program, but
    # won't delete it).
    [int]$Spare = 0,
    [string]$SpareTo = ''
  )
  $ErrorActionPreference = 'Continue'
  Assert-TaktAdmin
  $L = Get-TaktSystemLayout
  $about = 'Takt: runs the jobs Takt sends this machine'
  Set-Location $env:SystemRoot
  [Environment]::CurrentDirectory = $env:SystemRoot
  foreach ($s in 'takt-worker', 'takt-coordinator') {
    if (Get-Service -Name $s -ErrorAction SilentlyContinue) {
      Stop-Service -Name $s -Force -ErrorAction SilentlyContinue
      Invoke-TaktNative { & sc.exe delete $s } | Out-Null
      Write-Host "takt: removed the service $s"
    }
  }
  $ours = { @(Get-Process -Name takt, takt-worker -ErrorAction SilentlyContinue | Where-Object { $_.Path -and $_.Path.StartsWith($L.Root, [StringComparison]::OrdinalIgnoreCase) -and $_.Id -ne $PID -and $_.Id -ne $Spare }) }
  $deadline = (Get-Date).AddSeconds(20)
  while ((Get-Date) -lt $deadline -and (& $ours).Count -gt 0) { Start-Sleep -Milliseconds 500 }
  & $ours | ForEach-Object { Stop-Process -Id $_.Id -Force }
  if ($Spare -and $SpareTo) {
    $sp = Get-Process -Id $Spare -ErrorAction SilentlyContinue
    if ($sp -and $sp.Path -and $sp.Path.StartsWith($L.Root, [StringComparison]::OrdinalIgnoreCase)) { Move-Item -Force -LiteralPath $sp.Path -Destination $SpareTo -ErrorAction SilentlyContinue }
  }
  $user = Get-LocalUser -Name $L.Account -ErrorAction SilentlyContinue
  if ($user -and $user.Description -ne $about) { $user = $null } # not Takt's: it stays
  # The account's Linux VM (its WSL distro) goes as that account.
  if ($user -and (Test-TaktWSL)) {
    try {
      $plain = New-TaktPassword
      $secure = ConvertTo-SecureString $plain -AsPlainText -Force
      Set-LocalUser -Name $L.Account -Password $secure
      $cred = New-Object Management.Automation.PSCredential(".\$($L.Account)", $secure)
      # Its disk says it had one (wsl --unregister fails alike for a distro
      # that isn't there): a line for what went, none for what never was.
      $had = Test-Path (Join-Path $L.Cache 'linux-vm\wsl\ext4.vhdx')
      $p = Start-Process -FilePath 'wsl.exe' -ArgumentList '--unregister', 'takt-linux' -Credential $cred -LoadUserProfile -WindowStyle Hidden -Wait -PassThru -ErrorAction Stop
      if ($p.ExitCode -eq 0) {
        Write-Host "takt: removed $($L.Account)'s WSL distro takt-linux (Takt's Linux VM)"
      } elseif ($had) {
        Write-Host "takt: WSL didn't remove $($L.Account)'s distro takt-linux; its disk goes with $($L.Root)"
      }
    } catch {
      Write-Host "takt: couldn't ask WSL as $($L.Account) ($($_.Exception.Message)); its distro goes with the account's profile"
    }
  }
  if ((Get-Command Get-NetFirewallRule -ErrorAction SilentlyContinue) -and (Get-NetFirewallRule -Name 'takt-coordinator', 'takt-discovery' -ErrorAction SilentlyContinue)) {
    Set-TaktFirewallRule -Remove
    Write-Host 'takt: removed the Windows Firewall rules "Takt coordinator (TCP 7743)" and "Takt coordinator discovery (UDP 5353)"'
  }
  Edit-TaktPath ([Microsoft.Win32.Registry]::LocalMachine.OpenSubKey('SYSTEM\CurrentControlSet\Control\Session Manager\Environment', $true)) $L.Bin -Remove
  [Environment]::SetEnvironmentVariable('TAKT_PATH_CHANGED', $null, 'Machine')
  for ($i = 0; $i -lt 20 -and (Test-Path $L.Root); $i++) {
    Remove-Item -Recurse -Force $L.Root -ErrorAction SilentlyContinue
    if (Test-Path $L.Root) { Start-Sleep -Milliseconds 500 }
  }
  if (Test-Path $L.Root) { Write-Host "takt: $($L.Root) stays (in use): delete it once nothing runs from it" } else { Write-Host "takt: removed $($L.Root)" }
  foreach ($p in $AlsoRemove) { if ($p -and (Test-Path $p)) { Remove-Item -Recurse -Force $p; Write-Host "takt: removed $p" } }
  if ($user -and -not $KeepAccount) {
    $sid = $user.SID.Value
    Initialize-TaktLsa
    try { [TaktLsa]::RemoveAll($sid) } catch { }
    Remove-LocalUser -Name $L.Account
    Get-CimInstance Win32_UserProfile -Filter "SID='$sid'" -ErrorAction SilentlyContinue | Remove-CimInstance -ErrorAction SilentlyContinue
    Remove-ItemProperty -Path 'HKLM:\SOFTWARE\Microsoft\Windows NT\CurrentVersion\Winlogon\SpecialAccounts\UserList' -Name $L.Account -ErrorAction SilentlyContinue
    Write-Host "takt: removed the account $($L.Account)"
  }
  Write-Host 'takt: Windows features Takt turned on (the Hypervisor Platform, the Virtual Machine Platform, WSL), Git for Windows and QEMU stay, as other programs may use them; turn them off in Windows Features, or uninstall them in Settings, if nothing else needs them'
  Write-Host 'takt: Takt is gone from this machine. If it was a worker of another machine''s coordinator, takt remove <machine> there forgets it.'
}
