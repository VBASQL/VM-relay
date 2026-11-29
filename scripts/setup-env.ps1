# Fills C:\ProgramData\vm-relay\.env for the TEST run, restarts the service and runs check.
# Run in an elevated PowerShell:  .\setup-env.ps1 [-Send]
param(
  [string]$ImapUser = '202',
  [string]$Mailbox  = '202',
  [string]$CertPath = '',          # optional: IP Office root cert (.pem) to copy in; omit to use the Windows store
  [switch]$Send                    # omit = dry run (SEND_ENABLED=false)
)
$ErrorActionPreference = 'Stop'
$envPath = Join-Path $env:ProgramData 'vm-relay\.env'
if (-not (Test-Path $envPath)) { throw "$envPath not found - run install.ps1 first." }

function ToPlain($s) { [Runtime.InteropServices.Marshal]::PtrToStringAuto([Runtime.InteropServices.Marshal]::SecureStringToBSTR($s)) }
$imapPw = ToPlain (Read-Host 'Voicemail code (IMAP password) for mailbox' -AsSecureString)
$uiPw   = ToPlain (Read-Host 'Choose a password for the vm-relay web UI' -AsSecureString)

$values = [ordered]@{
  IMAP_USER     = $ImapUser
  IMAP_PASSWORD = $imapPw
  MAILBOX_LABEL = $Mailbox
  API_URL       = 'https://mbql4pgg-9000.use.devtunnels.ms/api/v1/voicemails'
  API_TOKEN     = 'test-token'
  UI_PASSWORD   = $uiPw
  # 'system' = trust the Windows certificate store; a path = trust only that file.
  IMAP_CA_FILE  = $(if ($CertPath) { Join-Path $env:ProgramData 'vm-relay\ipo-root.pem' } else { 'system' })
  SEND_ENABLED  = $(if ($Send) { 'true' } else { 'false' })
}

# Read and write UTF-8 *without* a BOM: PowerShell 5.1's -Encoding UTF8 adds one,
# and its default read mangles non-ASCII characters in the comments.
$utf8 = New-Object System.Text.UTF8Encoding($false)
$lines = [IO.File]::ReadAllLines($envPath, $utf8)
foreach ($k in $values.Keys) {
  $found = $false
  $lines = $lines | ForEach-Object {
    if ($_ -match "^\s*$k\s*=") { $found = $true; "$k=$($values[$k])" } else { $_ }
  }
  if (-not $found) { $lines += "$k=$($values[$k])" }
}
# "KEY=   # note" parses as the value "# note"; drop comments after empty values.
$lines = $lines | ForEach-Object { $_ -replace '^(\s*[A-Za-z_][A-Za-z0-9_]*=)\s+#.*$', '$1' }
[IO.File]::WriteAllLines($envPath, [string[]]$lines, $utf8)
Write-Host "Updated $envPath (SEND_ENABLED=$($values.SEND_ENABLED))"

if ($CertPath) {
  Copy-Item -Path $CertPath -Destination (Join-Path $env:ProgramData 'vm-relay\ipo-root.pem') -Force
  Write-Host 'Copied certificate to ipo-root.pem'
}

Restart-Service vm-relay
Start-Sleep -Seconds 3
& (Join-Path $env:ProgramFiles 'vm-relay\vm-relay.exe') check --env $envPath
Write-Host 'UI: http://localhost:8765'
