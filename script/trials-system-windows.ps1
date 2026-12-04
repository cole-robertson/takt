# The Windows system-install trial (script/trials windows-system), in a
# fresh Windows VM job, never on a real machine. As a person (a local user
# made for the trial) it installs Takt per user as today, runs a job and
# keeps the worker's name and key; then, as an administrator, it installs
# Takt for the whole machine, which moves that install in place, and checks
# the services run as their own account in session 0 (no one logged on),
# the worker comes back under the same name and key, a job runs, the person
# reaches the coordinator, a restart of the worker service works, and
# uninstall leaves nothing. A reboot can't be tried: the job's VM ends with
# it. Each check prints a TRIAL| line for script/trials' summary.
$ErrorActionPreference = 'Continue'
Set-Location $PSScriptRoot
if (-not (Test-Path 'C:\takt\boot.cmd')) { Write-Error 'trial: not in a Takt job VM; refusing'; exit 2 }
$EnvName = 'windows-system'
$port = 8767
$account = 'taktjobs' # the job VM's own user is called takt: the services get another name
$person = 'trialperson'
$dir = 'C:\trial-system'
Get-ChildItem env: | Where-Object { $_.Name -like 'TAKT_*' } | ForEach-Object { Remove-Item "env:$($_.Name)" }

function Rec($name, $status, $secs, $note) { Write-Host ("TRIAL|{0}|{1}|{2}|{3}|{4}" -f $EnvName, $name, $status, $secs, $note) }
function Step($name, [scriptblock]$block) {
  Write-Host "== $name"
  $sw = [Diagnostics.Stopwatch]::StartNew()
  $global:LASTEXITCODE = 0
  # A step that throws (the installer stops with an error) is a failed
  # step with what it printed, never the end of the trial.
  $st = @{ threw = $false }
  $out = & { try { & $block *>&1 } catch { $_; $st.threw = $true } } | ForEach-Object { if ($_ -is [Management.Automation.ErrorRecord]) { $_.Exception.Message } else { "$_" } } | Out-String -Width 4096
  $rc = $LASTEXITCODE
  if ($st.threw -and $rc -eq 0) { $rc = 1 }
  $sw.Stop()
  $secs = '{0:N1}' -f $sw.Elapsed.TotalSeconds
  ($out -split "`r?`n") | ForEach-Object { Write-Host "    | $_" }
  $flag = ($out -split "`r?`n" | Select-String -Pattern "warn|error|fail|couldn.t|can.t|cannot|not found|denied|unknown|panic|exception" | Where-Object { $_ -notmatch "ErrorAction|left out|--here jobs don't run" } | Select-Object -First 1)
  if ($rc -ne 0) { Rec $name 'FAIL' $secs "exit $rc $flag" }
  elseif ($flag) { Rec $name 'WARN' $secs "$flag" }
  else { Rec $name 'ok' $secs '' }
  $script:Out = $out
  $script:Rc = $rc
}
function Check($name, [bool]$ok, $note) { if ($ok) { Rec $name 'ok' 0 '' } else { Rec $name 'FAIL' 0 $note } }
function WaitFor($secs, [scriptblock]$cond) {
  for ($i = 0; $i -lt $secs; $i++) { if (& $cond) { return $true }; Start-Sleep 1 }
  return $false
}

$me = New-Object Security.Principal.WindowsPrincipal([Security.Principal.WindowsIdentity]::GetCurrent())
Check 'runs-as-administrator' ($me.IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)) 'the job runs without an administrator'
Write-Host "trial: as $([Security.Principal.WindowsIdentity]::GetCurrent().Name), session $((Get-Process -Id $PID).SessionId)"

# The release, over HTTP, as takt.now serves it.
Remove-Item -Recurse -Force $dir -ErrorAction SilentlyContinue
New-Item -ItemType Directory -Force -Path $dir | Out-Null
Copy-Item -Recurse dist, serve.exe $dir
& icacls.exe $dir /grant '*S-1-5-32-545:(OI)(CI)M' /Q | Out-Null
$serve = Start-Process -PassThru -WindowStyle Hidden -FilePath "$dir\serve.exe" -ArgumentList "`"$dir\dist`"", "127.0.0.1:$port"
Start-Sleep 2

# 1. The person, a local user of their own, with a per-user install.
$pw = ([Convert]::ToBase64String((1..24 | ForEach-Object { Get-Random -Maximum 256 }) -as [byte[]]) -replace '[+/=]', '') + 'Tr1!'
$securePw = ConvertTo-SecureString $pw -AsPlainText -Force
Remove-LocalUser -Name $person -ErrorAction SilentlyContinue
New-LocalUser -Name $person -Password $securePw -PasswordNeverExpires | Out-Null
Add-LocalGroupMember -SID 'S-1-5-32-545' -Member $person -ErrorAction SilentlyContinue
$personFull = "$env:COMPUTERNAME\$person"
# A Scheduled Task with a password logs on as a batch job, which Windows
# grants administrators alone by default: the person gets that right here,
# through the release's own script (Initialize-TaktLsa).
$zip = Get-ChildItem dist -Filter 'takt_*_windows_amd64.zip' | Select-Object -First 1
Expand-Archive -Force -Path $zip.FullName -DestinationPath "$dir\rel"
$relExe = (Get-ChildItem -Recurse "$dir\rel" -Filter takt.exe | Select-Object -First 1).FullName
(& $relExe system script) -join [Environment]::NewLine | Invoke-Expression
Initialize-TaktLsa
[TaktLsa]::Add((Get-LocalUser -Name $person).SID.Value, 'SeBatchLogonRight')

# runAs runs a script as the person (a Scheduled Task with their password:
# their own profile, session 0) and returns what it printed.
function RunAs($name, [string]$script, $timeout = 900) {
  $ps = "$dir\$name.ps1"; $log = "$dir\$name.log"
  # Every line of it, errors too, goes to the log; a failure says where.
  # A native program's stderr turns into errors in Windows PowerShell 5.1:
  # each one is said, none stops the script.
  $script = "`$ErrorActionPreference = 'Continue'`r`ntrap { Write-Host ('TRIAL-ERROR: ' + `$_ + ' ' + `$_.InvocationInfo.PositionMessage); continue }`r`n" + $script
  Set-Content -Path $ps -Value $script -Encoding UTF8
  Remove-Item $log -ErrorAction SilentlyContinue
  $action = New-ScheduledTaskAction -Execute 'powershell.exe' -Argument "-NoProfile -ExecutionPolicy Bypass -Command `"& '$ps' *>&1 | Out-String -Stream -Width 4096 | Out-File -Encoding UTF8 -FilePath '$log'`"" -WorkingDirectory $dir
  $settings = New-ScheduledTaskSettingsSet -ExecutionTimeLimit ([TimeSpan]::FromSeconds($timeout)) -AllowStartIfOnBatteries
  Register-ScheduledTask -TaskName "trial-$name" -Action $action -User $personFull -Password $pw -RunLevel Limited -Settings $settings -Force | Out-Null
  Start-ScheduledTask -TaskName "trial-$name"
  # Done once it has run (267011: not yet) and runs no more.
  $null = WaitFor $timeout { $i = Get-ScheduledTaskInfo -TaskName "trial-$name"; $i.LastTaskResult -ne 267011 -and (Get-ScheduledTask -TaskName "trial-$name").State -ne 'Running' }
  $result = (Get-ScheduledTaskInfo -TaskName "trial-$name").LastTaskResult
  Unregister-ScheduledTask -TaskName "trial-$name" -Confirm:$false
  $text = if (Test-Path $log) { Get-Content -Raw $log } else { '' }
  ($text -split "`r?`n") | ForEach-Object { Write-Host "    [$name] $_" }
  [pscustomobject]@{ Code = $result; Text = $text }
}

$perUser = @'
$ErrorActionPreference = 'Continue'
Get-ChildItem env: | Where-Object { $_.Name -like 'TAKT_*' } | ForEach-Object { Remove-Item "env:$($_.Name)" }
$env:TAKT_RELEASE_URL = 'http://127.0.0.1:PORT'; $env:TAKT_NO_WIZARD = '1' # takt setup --user below, as a per-user install had it
Invoke-RestMethod 'http://127.0.0.1:PORT/install.ps1' | Invoke-Expression
Remove-Item env:TAKT_RELEASE_URL, env:TAKT_NO_WIZARD
$bin = Join-Path $env:LOCALAPPDATA 'takt\bin'
$env:Path = "$bin;$env:Path"
$started = @()
$out = takt setup --user 2>&1 | Out-String -Width 4096; Write-Host $out
$line = ($out -split "`r?`n" | Where-Object { $_ -match '^\s+\$u = ' } | Select-Object -First 1)
if ($line) { Invoke-Expression $line.Trim() }
Write-Host "PERUSER|coordinator-line|$([bool]$line)"
$started += Start-Process -PassThru -WindowStyle Hidden -FilePath (Join-Path $bin 'takt-worker.exe') -ArgumentList 'worker', 'supervise', 'coordinator'
for ($i = 0; $i -lt 60; $i++) { & cmd.exe /c 'takt status >nul 2>nul'; if ($LASTEXITCODE -eq 0) { break }; Start-Sleep 1 }
$out = takt setup --user 2>&1 | Out-String -Width 4096; Write-Host $out
$line = ($out -split "`r?`n" | Where-Object { $_ -match "^\s+\`$u = .*'takt-worker'" } | Select-Object -First 1)
if ($line) { Invoke-Expression $line.Trim() }
$started += Start-Process -PassThru -WindowStyle Hidden -FilePath (Join-Path $bin 'takt-worker.exe') -ArgumentList 'worker', 'supervise'
for ($i = 0; $i -lt 90; $i++) { if ((takt machines 2>$null) -match '^\S+\s' -and -not ((takt machines 2>$null) -match 'offline')) { break }; Start-Sleep 1 }
takt machines
Write-Host ("PERUSER|machine|" + ((takt machines 2>$null | Select-Object -First 1) -split '\s+')[0])
$key = Join-Path $env:LOCALAPPDATA 'takt\state\worker.key'
if (Test-Path $key) { Write-Host ("PERUSER|key|" + (Get-FileHash -Algorithm SHA256 $key).Hash) }
$job = (& cmd.exe /c 'takt run --here --name per-user-job -- echo peruser-ok 2>&1') -join [Environment]::NewLine
Write-Host $job
if ($job -match 'peruser-ok') { Write-Host 'PERUSER|job|ok' }
foreach ($p in $started) { & taskkill.exe /F /T /PID $p.Id | Out-Null }
Write-Host 'PERUSER|done'
'@ -replace 'PORT', $port

Write-Host '== per-user install, as the person'
$r = RunAs 'peruser' $perUser
$machine = ([regex]::Match($r.Text, 'PERUSER\|machine\|(\S+)')).Groups[1].Value
$keyHash = ([regex]::Match($r.Text, 'PERUSER\|key\|(\S+)')).Groups[1].Value
Check 'peruser-install' ($machine -ne '' -and $keyHash -ne '') "no machine or key from the per-user install (task result $($r.Code))"
Check 'peruser-job' ($r.Text -match 'PERUSER\|job\|ok') "the per-user job's output didn't come back"
$profileDir = (Get-CimInstance Win32_UserProfile | Where-Object { $_.LocalPath -like "*\$person" } | Select-Object -First 1).LocalPath
$personBin = Join-Path $profileDir 'AppData\Local\takt\bin'
Check 'peruser-tasks' ([bool](Get-ScheduledTask -TaskName 'takt-worker' -ErrorAction SilentlyContinue)) 'the per-user Scheduled Task takt-worker is not there to migrate'
if (-not $machine -or -not (Test-Path "$personBin\takt.exe")) {
  Write-Host 'trial: the per-user install did not happen; the system install has nothing to move, so the trial stops here'
  Stop-Process -Id $serve.Id -Force -ErrorAction SilentlyContinue
  Remove-LocalUser -Name $person -ErrorAction SilentlyContinue
  exit 0
}

# 2. takt setup prints the administrator's line; the administrator runs it.
Step 'setup-prints-line' { & "$personBin\takt.exe" setup }
Check 'setup-line' ($Out -match 'Install-TaktSystem -(Coordinator|WorkerOnly) ') 'takt setup printed no Install-TaktSystem line'
$version = (& "$personBin\takt.exe" version).Trim()
Step 'system-install' {
  (& "$personBin\takt.exe" system script) -join [Environment]::NewLine | Invoke-Expression
  Install-TaktSystem -Coordinator -Source $personBin -Version $version -Person $personFull -Account $account
}
$env:Path = "$env:ProgramData\takt\bin;$env:Path"
$takt = "$env:ProgramData\takt\bin\takt.exe"

# 3. The services: as their own account, from boot, in session 0.
foreach ($s in 'takt-coordinator', 'takt-worker') {
  $svc = Get-CimInstance Win32_Service -Filter "Name='$s'"
  Check "$s-account" ($svc -and $svc.StartName -eq ".\$account") "runs as $($svc.StartName)"
  Check "$s-running" ($svc -and $svc.State -eq 'Running') "state $($svc.State)"
  Check "$s-boot" ($svc -and $svc.StartMode -eq 'Auto') "start mode $($svc.StartMode)"
  if ($svc -and $svc.ProcessId) {
    $sess = (Get-Process -Id $svc.ProcessId -ErrorAction SilentlyContinue).SessionId
    Write-Host "trial: $s is pid $($svc.ProcessId) in session $sess"
    Check "$s-session0" ($sess -eq 0) "session $sess"
  }
}
$adminMember = @(Get-LocalGroupMember -SID 'S-1-5-32-544' | Where-Object { $_.Name -like "*\$account" }).Count
Check 'account-not-admin' ($adminMember -eq 0) "$account is an administrator"
Check 'marker' (Test-Path "$env:ProgramData\takt\system.json") 'no system.json'
Check 'old-tasks-gone' (-not (Get-ScheduledTask -TaskName 'takt-worker' -ErrorAction SilentlyContinue) -and -not (Get-ScheduledTask -TaskName 'takt-coordinator' -ErrorAction SilentlyContinue)) 'a per-user Scheduled Task is still there'
$newKey = "$env:ProgramData\takt\state\worker.key"
Check 'same-key' ((Test-Path $newKey) -and (Get-FileHash -Algorithm SHA256 $newKey).Hash -eq $keyHash) 'the worker key changed or is missing'
$online = WaitFor 120 { $m = & $takt machines 2>$null | Out-String -Width 4096; $m -match "(?m)^$machine\s" -and $m -notmatch 'offline' }
Step 'machines' { & $takt machines }
Check 'same-machine-online' $online "$machine isn't online"
Step 'status' { & $takt status }

# 4. Jobs: a Windows job runs; --here says why it doesn't.
$proj = "$dir\proj"
New-Item -ItemType Directory -Force -Path $proj | Out-Null
Set-Location $proj
& git init -q 2>$null; Set-Content -Path hello.txt -Value 'hi'; & git add -A 2>$null; & git -c user.name=trial -c user.email=trial@example.invalid commit -qm trial 2>$null
Step 'system-job' { & $takt run --feature windows --name 'system job' -- echo system-ok }
Check 'system-job-output' ($Out -match 'system-ok') "the job's output didn't come back"
# It fails (exit 1) on purpose: what counts is that it says why.
$Out = (& cmd.exe /c "`"$takt`" run --here --name here-job -- echo here-ran 2>&1") -join "`n"
($Out -split "`n") | ForEach-Object { Write-Host "    | $_" }
Check 'here-refused-says-why' ($Out -match "--here jobs don't run" -and $Out -notmatch 'here-ran') '--here ran, or said nothing'
# The first job the installer suggests, from the home folder: it runs in a
# folder of Takt's own, as the account can't act as the person in theirs.
Set-Location $HOME
Step 'first-try-from-home' { & $takt run --name 'first try' -- echo first-try-ok }
Check 'first-try-output' ($Out -match 'first-try-ok' -and $Out -match "a folder of Takt's own") "takt run -- echo hello from the home folder didn't run"
Set-Location $dir

# The coordinator's firewall rules: private and domain networks only.
foreach ($rule in 'takt-coordinator', 'takt-discovery') {
  $fw = Get-NetFirewallRule -Name $rule -ErrorAction SilentlyContinue
  Check "firewall-$rule-private-only" ($fw -and "$($fw.Profile)" -match 'Private' -and "$($fw.Profile)" -notmatch 'Public|Any') "rule ${rule}: $($fw.Profile)"
}

# 5. The person reaches the coordinator over its socket.
$r = RunAs 'person-status' "`$env:Path = '$env:ProgramData\takt\bin;' + `$env:Path; Get-ChildItem env: | Where-Object { `$_.Name -like 'TAKT_*' } | ForEach-Object { Remove-Item `"env:`$(`$_.Name)`" }; takt status; Write-Host `"PERSON|status|`$LASTEXITCODE`"; takt machines" 120
Check 'person-reaches-coordinator' ($r.Text -match 'PERSON\|status\|0') "the person's takt status failed"
$r = RunAs 'person-state' "try { Get-ChildItem '$env:ProgramData\takt\state' -ErrorAction Stop | Out-Null; Write-Host 'PERSON|state|readable' } catch { Write-Host 'PERSON|state|denied' }" 60
Check 'person-cannot-read-state' ($r.Text -match 'PERSON\|state\|denied') "the person can list Takt's state"

# 6. A restart of the worker service.
Step 'restart-worker' { Restart-Service -Name 'takt-worker' -Force; (Get-Service takt-worker).Status }
Start-Sleep 5
$online = WaitFor 120 { $m = & $takt machines 2>$null | Out-String -Width 4096; $m -match "(?m)^$machine\s" -and $m -notmatch 'offline' }
Check 'online-after-restart' $online "$machine isn't back after the restart"

# 7. The join line, as a machine joins a coordinator: run again over this
# install (as an administrator, no prompt), it installs Takt for the whole
# machine once more and joins under a new name.
Step 'join-command' { & $takt join-command --windows }
$line = ($Out -split "`r?`n" | Where-Object { $_ -match 'Join-Takt -Token' } | Select-Object -First 1)
if ($line) {
  Step 'join-line' { Invoke-Expression ($line.Trim() + " -Name second -Account $account") }
  $online = WaitFor 120 { $m = & $takt machines 2>$null | Out-String -Width 4096; $m -match '(?m)^second\s' -and ($m -split "`n" | Where-Object { $_ -match '^second\s' }) -notmatch 'offline' }
  Step 'machines-after-join' { & $takt machines }
  Check 'joined-as-second' $online 'second is not online after the join line'
  $svc = Get-CimInstance Win32_Service -Filter "Name='takt-worker'"
  Check 'join-keeps-account' ($svc.StartName -eq ".\$account" -and $svc.State -eq 'Running') "takt-worker: $($svc.StartName), $($svc.State)"
} else { Rec 'join-line' 'FAIL' 0 'takt join-command printed no PowerShell line' }

# 8. Uninstall, then look for anything left. takt uninstall, run by an
# administrator, removes it itself: no line to paste, and the takt.exe it
# runs from (the install's own) leaves with the rest.
Set-Location $env:TEMP
Step 'uninstall' { & $takt uninstall }
Check 'uninstall-does-it-itself' ($Out -match 'Takt is gone from this machine' -and $Out -notmatch 'In PowerShell run as administrator') 'takt uninstall printed a line to run instead of removing Takt'
Start-Sleep 5
$left = @()
foreach ($s in 'takt-worker', 'takt-coordinator') { if (Get-Service -Name $s -ErrorAction SilentlyContinue) { $left += "service $s" } }
if (Get-LocalUser -Name $account -ErrorAction SilentlyContinue) { $left += "account $account" }
if (Test-Path "$env:ProgramData\takt") { $left += "$env:ProgramData\takt" }
$mp = [string](Get-ItemProperty 'HKLM:\SYSTEM\CurrentControlSet\Control\Session Manager\Environment').Path
if ($mp -match 'ProgramData\\takt') { $left += 'machine PATH' }
if (Get-NetFirewallRule -Name 'takt-coordinator', 'takt-discovery' -ErrorAction SilentlyContinue) { $left += 'firewall rules' }
if (@(Get-Process -Name takt, takt-worker -ErrorAction SilentlyContinue | Where-Object { $_.Path -like "$env:ProgramData\takt\*" }).Count -gt 0) { $left += 'processes' }
Check 'nothing-left' ($left.Count -eq 0) ($left -join ', ')

# 9. The one-line installer on a machine with nothing of Takt's, as an
# agent runs it (irm .../install.ps1 | iex with TAKT_COORDINATOR and
# TAKT_YES): its wizard installs Windows services for the whole machine.
$env:TAKT_RELEASE_URL = "http://127.0.0.1:$port"; $env:TAKT_COORDINATOR = '1'; $env:TAKT_YES = '1'; $env:TAKT_SYSTEM_ACCOUNT = $account
# A job VM is itself a worker of the fleet that runs this trial, with its
# config in %APPDATA%\takt, and the wizard rightly keeps a machine's own
# per-user install as it is, so the step runs only on a VM with nothing of
# Takt's.
if (Test-Path "$env:APPDATA\takt\worker.json") {
  Remove-Item env:TAKT_RELEASE_URL, env:TAKT_COORDINATOR, env:TAKT_YES, env:TAKT_SYSTEM_ACCOUNT
  Rec 'wizard' 'WARN' 0 "not run: this VM is a worker of the fleet that runs the trial ($env:APPDATA\takt\worker.json), so the wizard keeps its per-user install"
} else {
Step 'wizard-install' { Invoke-RestMethod "http://127.0.0.1:$port/install.ps1" | Invoke-Expression }
Remove-Item env:TAKT_RELEASE_URL, env:TAKT_COORDINATOR, env:TAKT_YES, env:TAKT_SYSTEM_ACCOUNT
Check 'wizard-explains-and-summary' ($Out -match 'for the whole machine' -and $Out -match 'the account \S+, from boot') 'no explanation or summary of the whole-machine install'
# The wizard checks a first job runs, as on Linux and macOS, and says "set
# up" only with Git for Windows there.
Check 'wizard-first-job' ($Out -match 'First job ran here') 'the wizard ran no first job, or it failed'
$hasGit = (Test-Path "$env:ProgramFiles\Git\cmd\git.exe") -or [bool](Get-Command git -ErrorAction SilentlyContinue)
Check 'wizard-set-up-only-with-git' (($Out -match 'Takt is set up on') -eq $hasGit) "git here: $hasGit, yet the summary says otherwise"
$svc = Get-CimInstance Win32_Service -Filter "Name='takt-worker'"
Check 'wizard-service-as-account' ($svc.StartName -eq ".\$account" -and $svc.State -eq 'Running') "takt-worker: $($svc.StartName), $($svc.State)"
$takt = "$env:ProgramData\takt\bin\takt.exe"
Check 'wizard-machine-online' (WaitFor 90 { ((& $takt status 2>$null | Out-String -Width 4096) -split "`n" | Where-Object { $_ -match '^  \S' -and $_ -notmatch 'offline|Here \(|queued|here ' }).Count -gt 0 }) 'no machine online after the wizard'
Set-Location $env:TEMP
Step 'wizard-uninstall' { & $takt uninstall }
Start-Sleep 5
Check 'wizard-nothing-left' (-not (Get-Service -Name takt-worker -ErrorAction SilentlyContinue) -and -not (Test-Path "$env:ProgramData\takt")) 'the wizard install left services or files'
# The installer's own copy of takt goes too, and leaves the person's PATH.
$up = [string]([Microsoft.Win32.Registry]::CurrentUser.OpenSubKey('Environment').GetValue('Path', '', 'DoNotExpandEnvironmentNames'))
Check 'wizard-installer-copy-gone' (-not (Test-Path "$env:LOCALAPPDATA\takt\bin") -and $up -notmatch 'AppData\\Local\\takt\\bin') "$env:LOCALAPPDATA\takt\bin, or it on the PATH, stays after uninstall"
# Its folder doesn't stay behind empty.
$left = if (Test-Path "$env:LOCALAPPDATA\takt") { @(Get-ChildItem -Recurse -File -Force "$env:LOCALAPPDATA\takt" -ErrorAction SilentlyContinue).Count } else { -1 }
Check 'wizard-local-folder-gone' ($left -ne 0) "$env:LOCALAPPDATA\takt stays after uninstall with no file in it"
if ($left -gt 0) { Write-Host "trial: $env:LOCALAPPDATA\takt keeps: $((Get-ChildItem -Recurse -File -Force "$env:LOCALAPPDATA\takt" | ForEach-Object { $_.FullName }) -join ', ')" }
}

Stop-Process -Id $serve.Id -Force -ErrorAction SilentlyContinue
Remove-LocalUser -Name $person -ErrorAction SilentlyContinue
Write-Host 'trial: a reboot test is not possible in a job VM (the job ends with it); the services are automatic and ran in session 0 with no one logged on'
exit 0
