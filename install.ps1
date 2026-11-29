# vm-relay installer / updater / rollback.
#
# Usage (PowerShell as Administrator):
#   irm https://raw.githubusercontent.com/vbasql/vm-relay/main/install.ps1 | iex
#   $env:VMR_VERSION='v1.0.0'; irm .../install.ps1 | iex   # pin / roll back
#
# What it does (01-Plan.md, 02-Build-Guide.md):
#   1. Downloads vm-relay.exe + checksums.txt from the GitHub Release and STOPS if
#      the SHA-256 does not match (before stopping the running service).
#   2. Installs to C:\Program Files\vm-relay\, keeping the previous as vm-relay.prev.exe.
#   3. First install only: creates C:\ProgramData\vm-relay\, copies .env.example to
#      .env locked to Administrators + SYSTEM, and shows free disk space.
#   4. Registers the auto-start, restart-on-failure service, then starts it.
#   5. Runs `vm-relay check`.
# Updates never touch .env, the outbox or the audio copies.

#Requires -Version 5
$ErrorActionPreference = 'Stop'
Set-StrictMode -Version Latest

$Org        = 'vbasql'
$Repo       = 'vm-relay'
$ServiceName= 'vm-relay'
$InstallDir = Join-Path $env:ProgramFiles 'vm-relay'
$DataDir    = Join-Path $env:ProgramData  'vm-relay'
$EnvPath    = Join-Path $DataDir '.env'
$ExePath    = Join-Path $InstallDir 'vm-relay.exe'
$PrevPath   = Join-Path $InstallDir 'vm-relay.prev.exe'
$LogPath    = Join-Path $InstallDir 'install.log'

function Log($msg) {
  $line = "{0}  {1}" -f (Get-Date -Format o), $msg
  Write-Host $line
  try { Add-Content -Path $LogPath -Value $line -ErrorAction SilentlyContinue } catch {}
}

# Fetch one release file. With VMR_LOCAL_DIR set (private repo / offline PC) the
# files are copied from that folder instead of downloaded.
function Get-Asset($name, $out) {
  if ($env:VMR_LOCAL_DIR) {
    Copy-Item -Path (Join-Path $env:VMR_LOCAL_DIR $name) -Destination $out -Force
  } else {
    Invoke-WebRequest -Uri "$base/$name" -OutFile $out -UseBasicParsing
  }
}

$TrayTask = 'vm-relay tray'

# Stops every running tray (any user) and waits until each has exited.
# Why wait: Terminate returns before the process is gone, and until it is, its
# vm-relay.exe stays locked and the binary swap fails.
function Stop-Tray {
  $trays = @(Get-CimInstance Win32_Process -Filter "Name='vm-relay.exe'" |
    Where-Object { $_.CommandLine -match '\stray(\s|$)' })
  foreach ($p in $trays) {
    Log "Stopping tray (pid $($p.ProcessId))"
    Invoke-CimMethod -InputObject $p -MethodName Terminate | Out-Null
  }
  if ($trays.Count -gt 0) {
    Wait-Process -Id ($trays | ForEach-Object { $_.ProcessId }) -Timeout 15 -ErrorAction SilentlyContinue
  }
}

# Copies a file, retrying for up to ~20 s while the destination is still locked
# (a just-stopped service or tray can hold the exe open for a moment).
function Copy-WithRetry($from, $to) {
  for ($i = 1; $i -le 10; $i++) {
    try {
      Copy-Item -Path $from -Destination $to -Force -ErrorAction Stop
      return
    } catch {
      if ($i -eq 10) { throw }
      Log "Binary is still in use, retrying ($i/10)"
      Start-Sleep -Seconds 2
    }
  }
}

# Registers the tray to start at every sign-in and keeps it running.
#
# Why a scheduled task for the Administrators group with highest privileges:
# the tray reads UI_PASSWORD from .env, which is locked to Administrators and
# SYSTEM, so it must run elevated. A task can do that at sign-in with no UAC
# prompt; a Startup-folder shortcut or Run key cannot.
# Keeping it running: the sign-in trigger repeats every 5 minutes and
# MultipleInstances=IgnoreNew skips the run while a tray is already up, so a
# crashed or quit tray is back within 5 minutes. (Task Scheduler's own
# "restart on failure" only covers a failed launch, not a later crash.)
function Register-Tray {
  $action    = New-ScheduledTaskAction -Execute $ExePath -Argument "tray --env `"$EnvPath`""
  $trigger   = New-ScheduledTaskTrigger -AtLogOn
  $trigger.Repetition = (New-ScheduledTaskTrigger -Once -At (Get-Date) `
                          -RepetitionInterval (New-TimeSpan -Minutes 5)).Repetition
  $principal = New-ScheduledTaskPrincipal -GroupId 'S-1-5-32-544' -RunLevel Highest   # BUILTIN\Administrators
  $settings  = New-ScheduledTaskSettingsSet -AllowStartIfOnBatteries -DontStopIfGoingOnBatteries `
                 -ExecutionTimeLimit ([TimeSpan]::Zero) -MultipleInstances IgnoreNew `
                 -RestartCount 999 -RestartInterval (New-TimeSpan -Minutes 1)
  Register-ScheduledTask -TaskName $TrayTask -Action $action -Trigger $trigger `
    -Principal $principal -Settings $settings -Force | Out-Null
  Log "Registered tray task '$TrayTask' (starts at sign-in; restarted within 5 min if it stops)"
  Start-ScheduledTask -TaskName $TrayTask
  Log 'Started the tray for signed-in administrators'
}

function Require-Admin {
  $id = [Security.Principal.WindowsIdentity]::GetCurrent()
  $p  = New-Object Security.Principal.WindowsPrincipal($id)
  if (-not $p.IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)) {
    throw 'This installer must be run in an elevated PowerShell (Run as Administrator).'
  }
}

function Get-DownloadBase {
  if ($env:VMR_VERSION) {
    Log "Installing pinned version $($env:VMR_VERSION)"
    return "https://github.com/$Org/$Repo/releases/download/$($env:VMR_VERSION)"
  }
  Log 'Installing the latest release'
  return "https://github.com/$Org/$Repo/releases/latest/download"
}

Require-Admin
New-Item -ItemType Directory -Force -Path $InstallDir | Out-Null
Log '=== vm-relay install starting ==='

# 1. Download to a temp dir and verify the checksum BEFORE touching the service.
$base = Get-DownloadBase
$tmp  = New-Item -ItemType Directory -Force -Path (Join-Path $env:TEMP ("vmr-" + [guid]::NewGuid()))
try {
  $exeTmp = Join-Path $tmp 'vm-relay.exe'
  $sumTmp = Join-Path $tmp 'checksums.txt'
  Log "Downloading from $base"
  [Net.ServicePointManager]::SecurityProtocol = [Net.SecurityProtocolType]::Tls12
  Get-Asset 'vm-relay.exe'  $exeTmp
  Get-Asset 'checksums.txt' $sumTmp
  # Required: a missing env.example means a broken release. Fail now, before the
  # service is touched, rather than creating an empty .env that can never start.
  $exampleTmp = Join-Path $tmp 'env.example'
  try { Get-Asset 'env.example' $exampleTmp }
  catch { throw "Release is missing env.example (required to create .env): $_" }

  $want = (Select-String -Path $sumTmp -Pattern 'vm-relay\.exe' | Select-Object -First 1).Line
  if (-not $want) { throw 'checksums.txt has no entry for vm-relay.exe' }
  $wantHash = ($want -split '\s+')[0].ToLower()
  $gotHash  = (Get-FileHash -Algorithm SHA256 -Path $exeTmp).Hash.ToLower()
  if ($wantHash -ne $gotHash) {
    throw "SHA-256 mismatch: expected $wantHash, got $gotHash. Aborting (service not touched)."
  }
  Log "Checksum OK ($gotHash)"

  $svc = Get-Service -Name $ServiceName -ErrorAction SilentlyContinue
  $firstInstall = -not (Test-Path $EnvPath)

  # 2. Stop, swap the binary (keep previous), restart.
  if ($svc -and $svc.Status -ne 'Stopped') {
    Log 'Stopping service'
    Stop-Service -Name $ServiceName -Force
  }
  # A running tray holds vm-relay.exe open, which would block the swap below.
  # Step 4b starts it again.
  Stop-Tray
  if (Test-Path $ExePath) {
    Copy-Item -Path $ExePath -Destination $PrevPath -Force
    Log 'Kept previous binary as vm-relay.prev.exe'
  }
  try {
    Copy-WithRetry $exeTmp $ExePath
  } catch {
    # Never leave the relay down: the old binary is still in place, start it.
    Log "Could not replace the binary: $($_.Exception.Message)"
    if ($svc) {
      Log 'Restarting the service on the previous version'
      Start-Service -Name $ServiceName
    }
    throw 'Update failed; the previous version is still running. Close anything using vm-relay.exe and run the installer again.'
  }
  Log "Installed binary to $ExePath"

  # 3. First install: data dir, locked .env, free-space note.
  if ($firstInstall) {
    New-Item -ItemType Directory -Force -Path $DataDir | Out-Null
    Copy-Item -Path $exampleTmp -Destination $EnvPath -Force
    # Lock .env to Administrators + SYSTEM only (it will hold secrets).
    icacls $EnvPath /inheritance:r /grant:r 'Administrators:F' 'SYSTEM:F' | Out-Null
    Log "Created $EnvPath (locked to Administrators and SYSTEM)"

    $free = (Get-PSDrive -Name ($DataDir.Substring(0,1))).Free
    Log ("Free disk on {0}: {1:N1} GB (set AUDIO_MAX_MB accordingly)" -f $DataDir.Substring(0,2), ($free/1GB))
  }

  # 4. Register (first install) and start.
  if (-not $svc) {
    Log 'Registering the Windows service (auto-start, restart on failure)'
    & $ExePath install --name $ServiceName --env $EnvPath
  }

  # 4b. Tray: registered before the service starts, because on a first install
  # the service cannot start until .env is filled in, and that stops this script.
  Register-Tray

  Log 'Starting service'
  Start-Service -Name $ServiceName

  # 5. Connectivity check (sends nothing).
  Log 'Running vm-relay check'
  try { & $ExePath check --env $EnvPath } catch { Log "check reported: $_" }

  Log '=== vm-relay install complete ==='
  if ($firstInstall) {
    Write-Host ''
    Write-Host 'Next steps:' -ForegroundColor Cyan
    Write-Host "  1. Edit $EnvPath (IMAP_PASSWORD, API_TOKEN, UI_PASSWORD, MAILBOX_LABEL)."
    Write-Host "  2. Copy the IP Office root certificate to $DataDir\ipo-root.pem."
    Write-Host "  3. Restart-Service $ServiceName, then run: & '$ExePath' check"
    Write-Host "  4. Open http://localhost:8765 and sign in with UI_PASSWORD."
    Write-Host "  5. When ready, set SEND_ENABLED=true and Restart-Service $ServiceName."
    Write-Host ''
    Write-Host "The tray icon starts at every sign-in (task '$TrayTask'); it shows once UI_PASSWORD is set." -ForegroundColor DarkCyan
  }
}
finally {
  Remove-Item -Recurse -Force $tmp -ErrorAction SilentlyContinue
}
