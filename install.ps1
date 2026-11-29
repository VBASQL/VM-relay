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
  if (Test-Path $ExePath) {
    Copy-Item -Path $ExePath -Destination $PrevPath -Force
    Log 'Kept previous binary as vm-relay.prev.exe'
  }
  Copy-Item -Path $exeTmp -Destination $ExePath -Force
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
    Write-Host "Optional tray icon (per-user): & '$ExePath' tray" -ForegroundColor DarkCyan
  }
}
finally {
  Remove-Item -Recurse -Force $tmp -ErrorAction SilentlyContinue
}
