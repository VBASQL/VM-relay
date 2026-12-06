<#
.SYNOPSIS
  Audit vm-relay deliveries for a time window (default: last night), read-only.

.DESCRIPTION
  Reads vm-relay's JSON logs (current and rotated .gz, kept 30 days) and reports:
    0. The PC itself, from the Windows event log: uptime, boots and shutdowns
       (clean, unexpected/power loss, Windows Update), sleep and wake, vm-relay
       service stops/crashes, network disconnects, and the idle-sleep setting
    1. Service starts/stops and gaps in the 30-second polling (service down or hung)
    2. Cycle errors (e.g. Avaya or PortaSwitch login/connection failures), grouped
    3. Every voicemail found in the window and whether/when it was delivered
    4. HTTP status of every delivery attempt (201, 200, 409, 5xx, network = 0 ...)
    5. Retries, give-ups, permanent failures, unreadable messages, alerts
    6. Delay from voicemail received -> picked up -> delivered, with slow ones listed
    7. An hour-by-hour table
    8. Load: vm-relay's CPU, memory, handles and threads (10-second sample),
       the PC's CPU, memory, disk and top processes, vm-relay's file sizes,
       cycle times and log volume, crashes and low-memory events, and a verdict
    9. Mailbox cross-check: every voicemail Voicemail Pro holds for the window
       (including ones already deleted but not yet purged) is matched against
       vm-relay's log, so a voicemail vm-relay never saw shows up as MISSING.
       Opens the mailbox with EXAMINE: nothing can change.

  Nothing is changed anywhere. Needs an elevated PowerShell (the .env and logs
  are locked to Administrators).

.EXAMPLE
  .\audit.ps1                                   # last night: yesterday 17:00 -> today 09:00
.EXAMPLE
  .\audit.ps1 -From '2026-12-05 18:00' -To '2026-12-06 08:00'
.EXAMPLE
  .\audit.ps1 -Hours 24 -NoMailbox              # last 24 h, logs only
#>
[CmdletBinding()]
param(
  [Nullable[datetime]]$From,
  [Nullable[datetime]]$To,
  [int]$Hours = 0,                 # alternative to -From/-To: the last N hours
  [int]$GapMinutes = 3,            # polling silence longer than this is reported
  [int]$SlowMinutes = 5,           # received -> delivered longer than this is listed
  [switch]$NoMailbox,              # skip the Voicemail Pro cross-check
  [switch]$NoLoad,                 # skip the live load sample (CPU, memory, disk, files)
  [switch]$NoPC,                   # skip reading this PC's Windows event log (section 0)
  [string]$LogDir  = (Join-Path $env:ProgramData 'vm-relay\logs'),
  [string]$EnvPath = (Join-Path $env:ProgramData 'vm-relay\.env')
)
Set-StrictMode -Version 2
$ErrorActionPreference = 'Stop'
$inv = [Globalization.CultureInfo]::InvariantCulture

# ---------- window ----------
$now = Get-Date
if ($Hours -gt 0) { $From = $now.AddHours(-$Hours); $To = $now }
if (-not $From) { $From = $now.Date.AddDays(-1).AddHours(17) }
if (-not $To)   { $To   = $now.Date.AddHours(9); if ($To -gt $now) { $To = $now } }
$wFrom = [datetimeoffset]$From; $wTo = [datetimeoffset]$To
function In-Window([datetimeoffset]$t) { $t -ge $wFrom -and $t -le $wTo }
function Fmt($t) { if ($null -eq $t) { '-' } else { ([datetimeoffset]$t).ToLocalTime().ToString('MM-dd HH:mm:ss') } }
function Dur([timespan]$d) { if ($d.TotalHours -ge 1) { '{0:0}h{1:00}m' -f [math]::Floor($d.TotalHours), $d.Minutes } elseif ($d.TotalMinutes -ge 1) { '{0:0}m{1:00}s' -f [math]::Floor($d.TotalMinutes), $d.Seconds } else { '{0:0}s' -f $d.TotalSeconds } }
function Section($t) { ''; ('=' * 78); " $t"; ('=' * 78) }
function Uid-Of([string]$id) { $i = $id.LastIndexOf(':'); if ($i -lt 0) { return '' } ; $id.Substring($i + 1) }

# ---------- read logs (current + rotated .gz) ----------
if (-not (Test-Path $LogDir)) { throw "Log folder $LogDir not found (run as Administrator on the vm-relay PC)." }
$files = @(Get-ChildItem $LogDir -Filter 'vm-relay*.log*' | Sort-Object LastWriteTime)   # @(): one file is still a list
$events = New-Object System.Collections.Generic.List[object]
$pad = [timespan]::FromDays(3)   # read 3 days either side: links messages across the edges and shows when polling last worked
foreach ($f in $files) {
  # Only rotated archives are skipped by age. The live log is always read: Windows
  # updates an open file's modified time lazily, so after a crash it can look days old.
  if ($f.Name -like '*.gz' -and $f.LastWriteTime -lt $From.AddDays(-2)) { continue }
  $lines = if ($f.Name -like '*.gz') {
    $fs = [IO.File]::OpenRead($f.FullName)
    try { $gz = New-Object IO.Compression.GZipStream($fs, [IO.Compression.CompressionMode]::Decompress)
          $sr = New-Object IO.StreamReader($gz); $txt = $sr.ReadToEnd(); $sr.Dispose(); $txt -split "`n" }
    finally { $fs.Dispose() }
  } else {
    # The service has the current log open; share-read it.
    $fs = New-Object IO.FileStream($f.FullName, 'Open', 'Read', 'ReadWrite')
    try { $sr = New-Object IO.StreamReader($fs); $txt = $sr.ReadToEnd(); $sr.Dispose(); $txt -split "`n" } finally { $fs.Dispose() }
  }
  foreach ($l in $lines) {
    if ($l -notmatch '^\s*\{') { continue }
    try { $e = $l | ConvertFrom-Json } catch { continue }
    if (-not ($e.PSObject.Properties.Name -contains 'time')) { continue }
    $t = [datetimeoffset]::Parse($e.time, $inv)
    if ($t -lt ($wFrom - $pad) -or $t -gt ($wTo + $pad)) { continue }
    $e | Add-Member -NotePropertyName T -NotePropertyValue $t -Force
    $events.Add($e)
  }
}
$events = @($events | Sort-Object T)
function Prop($e, $n) { if ($e.PSObject.Properties.Name -contains $n) { $e.$n } else { $null } }

"vm-relay delivery audit  (script version 2026-12-06.5)"
"Window : $(Fmt $wFrom)  ->  $(Fmt $wTo)   (local time)"
"Logs   : $($files.Count) file(s) in $LogDir, $($events.Count) log lines read around the window"
# ---------- 0. the PC itself (Windows event log) ----------
Section '0. The PC: uptime, restarts, sleep, power loss, service, network'
if ($NoPC) { '  Skipped (-NoPC).' } else {
try {
  $os = Get-CimInstance Win32_OperatingSystem
  $boot = $os.LastBootUpTime
  '  {0}: up since {1} ({2})' -f $env:COMPUTERNAME, $boot.ToString('MM-dd HH:mm:ss'), (Dur ((Get-Date) - $boot))
} catch { "  Uptime unavailable: $($_.Exception.Message)" }

# System-log events that explain a silent night. Ids: 6005 log started (boot), 6006 clean
# shutdown, 6008 unexpected shutdown, 1074 restart/shutdown requested (who/why),
# 41 Kernel-Power (rebooted without clean shutdown: power loss/crash), 42 entering sleep,
# 1 Power-Troubleshooter (woke from sleep), 7036 service state, 7031/7034 service crashed.
$pcIds = 6005, 6006, 6008, 1074, 41, 42, 1, 7031, 7034, 7036
try {
  $sys = @(Get-WinEvent -FilterHashtable @{ LogName = 'System'; Id = $pcIds; StartTime = $From; EndTime = $To } -ErrorAction SilentlyContinue |
    Where-Object {
      $ev = $_   # inside switch, $_ is the switch value, not the event
      if ($ev.Id -eq 1) { $ev.ProviderName -eq 'Microsoft-Windows-Power-Troubleshooter' }
      elseif ($ev.Id -in 41, 42) { $ev.ProviderName -eq 'Microsoft-Windows-Kernel-Power' }
      elseif ($ev.Id -in 7031, 7034, 7036) { [string]$ev.Message -match 'vm-relay' }
      else { $true } } | Sort-Object TimeCreated)
  if (-not $sys.Count) { '  No boots, shutdowns, sleep, power loss or vm-relay service changes in the window.' }
  foreach ($ev in $sys) {
    $what = switch ($ev.Id) {
      6005 { 'PC STARTED (boot)' }
      6006 { 'PC shut down cleanly' }
      6008 { 'UNEXPECTED SHUTDOWN (power loss or crash) before this boot' }
      1074 {
        $m = [string]$ev.Message
        $kind = if ($m -match 'restart') { 'RESTART' } else { 'SHUTDOWN' }
        if ($m -match 'MoUsoCoreWorker|UsoClient|TrustedInstaller|wuauclt|Windows Update') { "$kind BY WINDOWS UPDATE" }
        elseif ($m -match 'StartMenuExperienceHost|explorer\.exe') { "$kind from the Start menu (someone signed in)" }
        elseif ($m -match 'shutdown\.exe') { "$kind by a shutdown command or script" }
        else { "$kind requested: " + (($m -split "`r?`n")[0]) }
      }
      41   { 'REBOOTED WITHOUT CLEAN SHUTDOWN (power loss, crash or hard reset)' }
      42   { 'PC WENT TO SLEEP' }
      1    { 'PC woke from sleep' }
      7031 { 'vm-relay SERVICE CRASHED (Windows restarts it after 1 minute)' }
      7034 { 'vm-relay SERVICE CRASHED' }
      7036 { 'Service: ' + (($ev.Message -split "`r?`n")[0]) }
    }
    '  {0}  {1}' -f $ev.TimeCreated.ToString('MM-dd HH:mm:ss'), ($what.Substring(0, [Math]::Min(150, $what.Length)))
  }
} catch { "  System event log unavailable: $($_.Exception.Message)" }

# Network connected/disconnected (NetworkProfile operational log, if enabled).
try {
  # Each disconnect, with the next reconnect, so the outage length is visible.
  $net = @(Get-WinEvent -FilterHashtable @{ LogName = 'Microsoft-Windows-NetworkProfile/Operational'; Id = 10000, 10001; StartTime = $From; EndTime = $To } -ErrorAction SilentlyContinue | Sort-Object TimeCreated)
  $downs = @($net | Where-Object Id -eq 10001)
  if (-not $downs.Count) { '  No network disconnects recorded in the window.' }
  foreach ($dn in $downs) {
    $up = @($net | Where-Object { $_.Id -eq 10000 -and $_.TimeCreated -gt $dn.TimeCreated } | Select-Object -First 1)
    if ($up.Count) { '  {0}  NETWORK DISCONNECTED, back at {1} ({2})' -f $dn.TimeCreated.ToString('MM-dd HH:mm:ss'), $up[0].TimeCreated.ToString('HH:mm:ss'), (Dur ($up[0].TimeCreated - $dn.TimeCreated)) }
    else { '  {0}  NETWORK DISCONNECTED (no reconnect recorded in the window)' -f $dn.TimeCreated.ToString('MM-dd HH:mm:ss') }
  }
} catch { '  Network log unavailable.' }

# Sleep setting on mains power: if non-zero, the PC sleeps when idle and vm-relay stops.
try {
  $q = (powercfg /query SCHEME_CURRENT SUB_SLEEP STANDBYIDLE) -join "`n"
  if ($q -match 'Current AC Power Setting Index:\s*0x([0-9a-fA-F]+)') {
    $sec = [Convert]::ToInt32($matches[1], 16)
    if ($sec -eq 0) { '  Sleep when idle (plugged in): Never  - good for a relay PC.' }
    else { '  Sleep when idle (plugged in): after {0} min  <- THE PC CAN SLEEP AT NIGHT; set it to Never.' -f [math]::Round($sec / 60) }
  }
} catch { '  Sleep setting unavailable.' }
}  # end if -NoPC

if ($events.Count -eq 0) { ''; 'No vm-relay log lines in or near the window: the service did not run then (see section 0), or the window is older than 30 days.'; return }
$oldest = $events[0].T
if ($oldest -gt $wFrom) { "NOTE   : logs only start at $(Fmt $oldest); earlier parts of the window cannot be audited." }


# ---------- index ----------
$found = @{}; $skipped = @{}; $deliv = @{}; $attempts = New-Object System.Collections.Generic.List[object]
$problems = New-Object System.Collections.Generic.List[object]
foreach ($e in $events) {
  $id = Prop $e 'external_id'
  switch ($e.msg) {
    'new message found' {
      $rec = $null; $r = Prop $e 'received'; if ($r) { try { $rec = [datetimeoffset]::Parse($r, $inv) } catch {} }
      $found[$id] = [pscustomobject]@{ Id = $id; Uid = (Uid-Of $id); Source = (Prop $e 'source'); Mailbox = (Prop $e 'mailbox')
                                      Received = $rec; Found = $e.T; Dur = (Prop $e 'duration_s'); Caller = (Prop $e 'caller_number') }
    }
    'message skipped at cutover' { $skipped[$id] = $e.T }
    'delivered' {
      $attempts.Add([pscustomobject]@{ T = $e.T; Id = $id; Status = (Prop $e 'http_status'); Ms = (Prop $e 'duration_ms'); Attempt = (Prop $e 'attempt'); Outcome = 'delivered'; Err = '' })
      if (-not $deliv.ContainsKey($id)) { $deliv[$id] = $e.T }
    }
    'retry scheduled' { $attempts.Add([pscustomobject]@{ T = $e.T; Id = $id; Status = '(see error)'; Ms = $null; Attempt = (Prop $e 'attempt'); Outcome = 'retry'; Err = (Prop $e 'err') }) }
    'gave up'         { $attempts.Add([pscustomobject]@{ T = $e.T; Id = $id; Status = '(see error)'; Ms = $null; Attempt = (Prop $e 'attempt'); Outcome = 'GAVE UP'; Err = (Prop $e 'err') }) }
    'delivery failed' { $attempts.Add([pscustomobject]@{ T = $e.T; Id = $id; Status = (Prop $e 'http_status'); Ms = $null; Attempt = (Prop $e 'attempt'); Outcome = 'FAILED'; Err = (Prop $e 'err') }) }
  }
  if ($e.level -in 'ERROR', 'WARN' -and $e.msg -notin 'retry scheduled', 'gave up', 'delivery failed') { $problems.Add($e) }
}

# ---------- 1. service and polling ----------
Section '1. Service and polling (gaps = no cycle finished for longer than the limit)'
$starts = @($events | Where-Object { $_.msg -in 'service started', 'runner stopping' -and (In-Window $_.T) })
if ($starts.Count) { $starts | ForEach-Object { '  {0}  {1}{2}' -f (Fmt $_.T), $_.msg, $(if ($_.msg -eq 'service started') { "  (version $(Prop $_ 'version'))" } else { '' }) } }
else { '  No service start or stop in the window.' }
$beats = @($events | Where-Object { $_.msg -in 'cycle done', 'cycle failed' } | ForEach-Object { $_.T })
$inBeats = @($beats | Where-Object { In-Window $_ })
$failBeats = @($events | Where-Object { $_.msg -eq 'cycle failed' -and (In-Window $_.T) } | ForEach-Object { $_.T })
"  Cycles finished in window: $($inBeats.Count)   (about $([math]::Round(($wTo - $wFrom).TotalSeconds / 30)) expected at one per 30 s)"
$gaps = New-Object System.Collections.Generic.List[object]
$edge = @($beats | Where-Object { $_ -le $wFrom } | Select-Object -Last 1)
$prev = if ($edge.Count) { $edge[0] } else { $wFrom }
foreach ($t in ($inBeats + @($wTo))) {
  if (($t - $prev).TotalMinutes -gt $GapMinutes) { $gaps.Add([pscustomobject]@{ From = $prev; To = $t; Len = $t - $prev }) }
  $prev = $t
}
if ($gaps.Count) {
  '  GAPS:'
  foreach ($g in $gaps) {
    '    {0}  ->  {1}   silent {2}' -f (Fmt $g.From), (Fmt $g.To), (Dur $g.Len)
    # What vm-relay last wrote before going silent, and first wrote after: an abrupt stop
    # with no error means the process or the whole PC froze; errors would show here.
    $before = @($events | Where-Object { $_.T -le $g.From } | Select-Object -Last 4)
    $after  = @($events | Where-Object { $_.T -gt $g.From -and $_.T -le $g.To.AddMinutes(1) } | Select-Object -First 2)
    foreach ($x in $before) { '        last before : {0} [{1}] {2} {3}' -f (Fmt $x.T), $x.level, $x.msg, (Prop $x 'err') }
    foreach ($x in $after)  { '        first after : {0} [{1}] {2}' -f (Fmt $x.T), $x.level, $x.msg }
  }
}
else { "  No gaps longer than $GapMinutes min: vm-relay polled throughout the window." }

# ---------- 2. errors and warnings ----------
Section '2. Errors and warnings in the window (grouped)'
$probIn = @($problems | Where-Object { In-Window $_.T })
if (-not $probIn.Count) { '  None.' }
else {
  $probIn | Group-Object { $m = $_.msg; $err = Prop $_ 'err'; if ($err) { $m + ': ' + ($err -replace '\d{5,}', '#' -replace '\s+', ' ').Substring(0, [Math]::Min(160, ($err -replace '\d{5,}', '#' -replace '\s+', ' ').Length)) } else { $m + ' ' + (Prop $_ 'message') } } |
    Sort-Object Count -Descending | ForEach-Object {
      $g = @($_.Group); '  {0,4}x  {1} .. {2}  [{3}] {4}' -f $_.Count, (Fmt $g[0].T), (Fmt $g[-1].T), $g[0].level, $_.Name }
}

# ---------- 3. voicemails in the window ----------
Section '3. Voicemails received in the window'
$msgs = @($found.Values | Where-Object { ($_.Received -and (In-Window $_.Received)) -or (-not $_.Received -and (In-Window $_.Found)) } | Sort-Object Found)
$bySrc = $msgs | Group-Object Source
"  Found: $($msgs.Count)   " + (($bySrc | ForEach-Object { "$($_.Name)=$($_.Count)" }) -join '  ')
$notDel = @($msgs | Where-Object { -not $deliv.ContainsKey($_.Id) })
"  Delivered: $($msgs.Count - $notDel.Count)   Not delivered (yet): $($notDel.Count)"
if ($notDel.Count) {
  '  NOT DELIVERED:'
  $notDel | ForEach-Object {
    $last = @($attempts | Where-Object Id -eq $_.Id | Select-Object -Last 1)
    $why = if ($last.Count) { "$($last[0].Outcome) attempt $($last[0].Attempt): $($last[0].Err)" } else { 'no delivery attempt logged' }
    '    {0}  uid {1,-9} {2}  -> {3}' -f (Fmt $_.Found), $_.Uid, $_.Source, $why
  }
}

# ---------- 4. HTTP status of attempts ----------
Section '4. Delivery attempts in the window, by result'
$attIn = @($attempts | Where-Object { In-Window $_.T })
if (-not $attIn.Count) { '  No delivery attempts in the window.' }
else {
  $attIn | Group-Object { if ($_.Outcome -eq 'delivered') { "HTTP $($_.Status) delivered" } else { "$($_.Outcome)" } } | Sort-Object Count -Descending |
    ForEach-Object { '  {0,5}  {1}' -f $_.Count, $_.Name }
  $ok = @($attIn | Where-Object { $_.Outcome -eq 'delivered' -and $_.Ms })
  if ($ok.Count) { $ms = @($ok | ForEach-Object { [double]$_.Ms } | Sort-Object)
    '  API response time: median {0} ms, slowest {1} ms' -f $ms[[int][math]::Floor(($ms.Count - 1) / 2)], $ms[-1] }
  $multi = @($attIn | Where-Object { $_.Outcome -eq 'delivered' -and [int]$_.Attempt -gt 1 })
  if ($multi.Count) { "  Delivered only after retrying: $($multi.Count)" }
}

# ---------- 5. retries and failures ----------
Section '5. Retries, give-ups and permanent failures'
$bad = @($attIn | Where-Object { $_.Outcome -ne 'delivered' })
if (-not $bad.Count) { '  None: every attempt in the window succeeded first time.' }
else { $bad | ForEach-Object { '  {0}  {1,-8} attempt {2}  {3}  {4}' -f (Fmt $_.T), $_.Outcome, $_.Attempt, (Uid-Of $_.Id), $_.Err } }

# ---------- 6. delays ----------
Section "6. Delays (received -> picked up -> delivered); listed if over $SlowMinutes min"
$timed = @($msgs | Where-Object { $_.Received -and $deliv.ContainsKey($_.Id) } | ForEach-Object {
  [pscustomobject]@{ M = $_; Pick = ($_.Found - $_.Received); Total = ($deliv[$_.Id] - $_.Received) } })
if (-not $timed.Count) { '  No delivered voicemails with a received time in the window.' }
else {
  $tot = @($timed | ForEach-Object { $_.Total.TotalSeconds } | Sort-Object)
  '  Received -> delivered: fastest {0}, median {1}, slowest {2}' -f (Dur ([timespan]::FromSeconds($tot[0]))), (Dur ([timespan]::FromSeconds($tot[[int][math]::Floor(($tot.Count - 1) / 2)]))), (Dur ([timespan]::FromSeconds($tot[-1])))
  $slow = @($timed | Where-Object { $_.Total.TotalMinutes -gt $SlowMinutes })
  if ($slow.Count) {
    "  SLOW ($($slow.Count)):"
    $slow | ForEach-Object { '    uid {0,-9} received {1}  picked up +{2}  delivered +{3}' -f $_.M.Uid, (Fmt $_.M.Received), (Dur $_.Pick), (Dur $_.Total) }
  } else { "  None slower than $SlowMinutes min." }
}

# ---------- 7. hour by hour ----------
Section '7. Hour by hour (local time)'
'  Hour            received  delivered  retries/fails  cycles  failed cycles'
$h = [datetimeoffset]::new($wFrom.LocalDateTime.Date.AddHours($wFrom.LocalDateTime.Hour))
while ($h -lt $wTo) {
  $e2 = $h.AddHours(1)
  $rc = @($msgs | Where-Object { $t = if ($_.Received) { $_.Received } else { $_.Found }; $t -ge $h -and $t -lt $e2 }).Count
  $dc = @($deliv.Values | Where-Object { $_ -ge $h -and $_ -lt $e2 }).Count
  $fc = @($attIn | Where-Object { $_.Outcome -ne 'delivered' -and $_.T -ge $h -and $_.T -lt $e2 }).Count
  $cc = @($inBeats | Where-Object { $_ -ge $h -and $_ -lt $e2 }).Count
  $xc = @($failBeats | Where-Object { $_ -ge $h -and $_ -lt $e2 }).Count
  $note = @()
  if ($cc -lt 100 -and $e2 -le $wTo) { $note += 'fewer cycles than expected (~120)' }
  if ($xc -gt 0) { $note += 'mailbox or API errors: see section 2' }
  '  {0}   {1,8}  {2,9}  {3,13}  {4,6}  {5,13}{6}' -f $h.LocalDateTime.ToString('MM-dd HH:00'), $rc, $dc, $fc, $cc, $xc, $(if ($note) { '   <- ' + ($note -join '; ') } else { '' })
  $h = $e2
}

# ---------- 8. load: is vm-relay slowing the PC? ----------
Section '8. Load: is vm-relay slowing this PC?'
$suspect = New-Object System.Collections.Generic.List[string]

# From the logs: how long each cycle took, and how much was logged.
$cyc = @($events | Where-Object { $_.msg -eq 'cycle done' -and (In-Window $_.T) -and (Prop $_ 'duration_ms') -ne $null } |
  ForEach-Object { [pscustomobject]@{ T = $_.T; Ms = [double](Prop $_ 'duration_ms'); Sent = [int](Prop $_ 'sent') } })
if ($cyc.Count) {
  $ms = @($cyc | ForEach-Object Ms | Sort-Object)
  $p95 = $ms[[int][math]::Floor(0.95 * ($ms.Count - 1))]
  '  Cycle time (logs): median {0:N1} s, 95% under {1:N1} s, slowest {2:N1} s  ({3} cycles)' -f ($ms[[int][math]::Floor(($ms.Count - 1) / 2)] / 1000), ($p95 / 1000), ($ms[-1] / 1000), $ms.Count
  '  (A cycle that sends voicemails also waits between uploads for MAX_SENDS_PER_MINUTE; that wait is idle, not load.)'
  $quiet = @($cyc | Where-Object { $_.Sent -eq 0 } | ForEach-Object Ms | Sort-Object)
  if ($quiet.Count) {
    $q95 = $quiet[[int][math]::Floor(0.95 * ($quiet.Count - 1))]
    '  Cycles with nothing to send: median {0:N1} s, 95% under {1:N1} s' -f ($quiet[[int][math]::Floor(($quiet.Count - 1) / 2)] / 1000), ($q95 / 1000)
    if ($q95 -gt 10000) { $suspect.Add(('idle cycles are slow (95% under {0:N0} s): listing the mailbox or the database is slow' -f ($q95 / 1000))) }
  }
  $slowHours = @($cyc | Where-Object { $_.Sent -eq 0 } | Group-Object { $_.T.LocalDateTime.ToString('MM-dd HH:00') } | ForEach-Object {
    $m = @($_.Group | ForEach-Object Ms | Sort-Object); [pscustomobject]@{ Hour = $_.Name; Med = $m[[int][math]::Floor(($m.Count - 1) / 2)] } } |
    Where-Object { $_.Med -gt 5000 })
  if ($slowHours.Count) { '  Hours with slow idle cycles (median over 5 s): ' + (($slowHours | ForEach-Object { '{0} ({1:N0} s)' -f $_.Hour, ($_.Med / 1000) }) -join ', ') }
}
$perHour = @($events | Where-Object { In-Window $_.T } | Group-Object { $_.T.LocalDateTime.ToString('MM-dd HH:00') })
if ($perHour.Count) {
  $top = $perHour | Sort-Object Count -Descending | Select-Object -First 1
  '  Log volume: busiest hour {0} with {1} lines (normal is about 250-400 an hour)' -f $top.Name, $top.Count
  if ($top.Count -gt 5000) { $suspect.Add("log volume: $($top.Count) lines in one hour") }
}

if ($NoLoad) { '  Live load checks skipped (-NoLoad).' }
else {
  # Live: sample every process twice, 10 s apart.
  $cores = [Environment]::ProcessorCount
  $s1 = @{}; Get-Process | ForEach-Object { try { $s1[$_.Id] = $_.TotalProcessorTime.TotalMilliseconds } catch {} }
  Start-Sleep -Seconds 10
  $rows = foreach ($p in Get-Process) {
    # Protected system processes refuse some details even to an Administrator: keep what we get.
    $cpu = $null; $thr = $null; $st = $null
    try { if ($s1.ContainsKey($p.Id)) { $cpu = ($p.TotalProcessorTime.TotalMilliseconds - $s1[$p.Id]) / (10000 * $cores) * 100 } } catch {}
    try { $thr = $p.Threads.Count } catch {}
    try { $st = $p.StartTime } catch {}
    [pscustomobject]@{ Name = $p.ProcessName; Id = $p.Id; Cpu = $cpu; MemMB = [math]::Round($p.WorkingSet64 / 1MB); PrivMB = [math]::Round($p.PrivateMemorySize64 / 1MB); Handles = $p.HandleCount; Threads = $thr; Start = $st }
  }
  $totalCpu = ($rows | Where-Object { $_.Cpu -ne $null -and $_.Name -ne 'Idle' } | Measure-Object Cpu -Sum).Sum

  ''
  '  vm-relay right now (10-second sample):'
  $vm = @($rows | Where-Object { $_.Name -like 'vm-relay*' })
  if (-not $vm.Count) { '    vm-relay is NOT running.'; $suspect.Add('vm-relay not running (cannot be the load, but nothing is relayed)') }
  foreach ($p in $vm) {
    '    pid {0,-6} CPU {1,5:N1}%   memory {2,5} MB (private {3} MB)   handles {4}   threads {5}   running since {6}' -f $p.Id, $p.Cpu, $p.MemMB, $p.PrivMB, $p.Handles, $p.Threads, $(if ($p.Start) { $p.Start.ToString('MM-dd HH:mm') } else { '?' })
    if ($p.Cpu -gt 20)        { $suspect.Add(('vm-relay CPU {0:N0}%' -f $p.Cpu)) }
    if ($p.PrivMB -gt 500)    { $suspect.Add("vm-relay memory $($p.PrivMB) MB") }
    if ($p.Handles -gt 5000)  { $suspect.Add("vm-relay handles $($p.Handles) (possible leak)") }
    if ($p.Threads -gt 200)   { $suspect.Add("vm-relay threads $($p.Threads)") }
  }

  ''
  '  Whole PC:'
  try {
    $os = Get-CimInstance Win32_OperatingSystem
    $freeMB = [math]::Round($os.FreePhysicalMemory / 1KB); $totMB = [math]::Round($os.TotalVisibleMemorySize / 1KB)
    '    CPU used by all processes: {0:N0}% ({1} cores)    memory free: {2:N0} of {3:N0} MB ({4:N0}%)' -f $totalCpu, $cores, $freeMB, $totMB, (100 * $freeMB / $totMB)
    if ($freeMB / $totMB -lt 0.10) { $suspect.Add('PC memory under 10% free') }
  } catch { '    Memory unavailable.' }
  try {
    $dsk = Get-CimInstance Win32_PerfFormattedData_PerfDisk_PhysicalDisk -Filter "Name='_Total'"
    '    Disk: busy {0}%   queue {1}' -f $dsk.PercentDiskTime, $dsk.CurrentDiskQueueLength
    if ($dsk.CurrentDiskQueueLength -gt 4) { $suspect.Add("disk queue $($dsk.CurrentDiskQueueLength)") }
  } catch {}
  try { $c = Get-PSDrive C; '    C: free {0:N1} GB of {1:N1} GB' -f ($c.Free / 1GB), (($c.Free + $c.Used) / 1GB) } catch {}
  '    Top 6 by CPU:'
  $rows | Where-Object { $_.Cpu -ne $null -and $_.Name -ne 'Idle' } | Sort-Object Cpu -Descending | Select-Object -First 6 |
    ForEach-Object { '      {0,5:N1}%  {1,6} MB  {2}' -f $_.Cpu, $_.MemMB, $_.Name }
  '    Top 6 by memory:'
  $rows | Sort-Object MemMB -Descending | Select-Object -First 6 | ForEach-Object { '      {0,6} MB  {1,5:N1}%  {2}' -f $_.MemMB, $_.Cpu, $_.Name }

  ''
  '  vm-relay files:'
  $data = Join-Path $env:ProgramData 'vm-relay\data'
  foreach ($f in 'outbox.sqlite3', 'outbox.sqlite3-wal') {
    $p = Join-Path $data $f
    if (Test-Path $p) { $mb = (Get-Item $p).Length / 1MB; '    {0,-22} {1,8:N1} MB' -f $f, $mb
      if ($f -like '*-wal' -and $mb -gt 200) { $suspect.Add(('database write-ahead file {0:N0} MB' -f $mb)) } }
  }
  foreach ($dir in @(@{ N = 'audio'; P = (Join-Path $data 'audio') }, @{ N = 'logs'; P = $LogDir })) {
    if (Test-Path $dir.P) { $items = @(Get-ChildItem $dir.P -File -ErrorAction SilentlyContinue)
      '    {0,-22} {1,8:N1} MB in {2} files' -f ($dir.N + '\'), (($items | Measure-Object Length -Sum).Sum / 1MB), $items.Count }
  }

  # Windows: vm-relay crashes/hangs, low memory.
  try {
    $ap = @(Get-WinEvent -FilterHashtable @{ LogName = 'Application'; Id = 1000, 1002; StartTime = $From; EndTime = $To } -ErrorAction SilentlyContinue | Where-Object { [string]$_.Message -match 'vm-relay' })
    $lowmem = @(Get-WinEvent -FilterHashtable @{ LogName = 'System'; ProviderName = 'Microsoft-Windows-Resource-Exhaustion-Detector'; StartTime = $From; EndTime = $To } -ErrorAction SilentlyContinue)
    '    vm-relay crashes/hangs in the window: {0}    low-memory warnings: {1}' -f $ap.Count, $lowmem.Count
    if ($ap.Count) { $suspect.Add("vm-relay crashed/hung $($ap.Count)x") }
    if ($lowmem.Count) { $suspect.Add("Windows low-memory warnings $($lowmem.Count)x") }
  } catch {}
}

''
if ($suspect.Count) { '  VERDICT: check these:'; $suspect | ForEach-Object { "    - $_" } }
elseif ($NoLoad) { '  VERDICT: cycle timings and log volume look normal (live load not checked).' }
else { '  VERDICT: vm-relay is NOT loading this PC (CPU, memory, handles, cycle time and log volume all normal). If the PC is slow, look at the top processes above.' }

# ---------- 9. mailbox cross-check ----------
Section '9. Voicemail Pro cross-check (read-only): every voicemail in the mailbox vs vm-relay'
if ($NoMailbox) { '  Skipped (-NoMailbox).'; return }
if (-not (Test-Path $EnvPath)) { "  $EnvPath not found; skipped."; return }
$cfg = @{}
Get-Content $EnvPath | Where-Object { $_ -match '^\s*([A-Z_]+)\s*=(.*)$' } | ForEach-Object { $cfg[$matches[1]] = ($matches[2] -replace '\s+#.*$', '').Trim() }
$imapHost = $cfg['IMAP_HOST']; $port = if ($cfg['IMAP_PORT']) { [int]$cfg['IMAP_PORT'] } else { 993 }
$name = if ($cfg['IMAP_SERVER_NAME']) { $cfg['IMAP_SERVER_NAME'] } else { $imapHost }
$caFile = $cfg['IMAP_CA_FILE']
$script:ca = if ($caFile -and $caFile -ne 'system' -and (Test-Path $caFile)) { New-Object Security.Cryptography.X509Certificates.X509Certificate2 $caFile } else { $null }
$validate = [Net.Security.RemoteCertificateValidationCallback]{
  param($s, $cert, $chain, $errors)
  if ($errors -eq 'None') { return $true }
  if ($script:ca -and $errors -eq 'RemoteCertificateChainErrors') {
    $c = New-Object Security.Cryptography.X509Certificates.X509Chain
    $c.ChainPolicy.RevocationMode = 'NoCheck'; $c.ChainPolicy.VerificationFlags = 'AllowUnknownCertificateAuthority'
    [void]$c.ChainPolicy.ExtraStore.Add($script:ca)
    if ($c.Build([Security.Cryptography.X509Certificates.X509Certificate2]$cert)) { return ($c.ChainElements[$c.ChainElements.Count - 1].Certificate.Thumbprint -eq $script:ca.Thumbprint) }
  }
  return $false
}
$tcp = $null; $ssl = $null; $mail = @()
try {
  $tcp = New-Object Net.Sockets.TcpClient($imapHost, $port)
  $ssl = New-Object Net.Security.SslStream($tcp.GetStream(), $false, $validate)
  $ssl.AuthenticateAsClient($name)
  $script:r = New-Object IO.StreamReader($ssl)
  $script:w = New-Object IO.StreamWriter($ssl); $script:w.NewLine = "`r`n"; $script:w.AutoFlush = $true
  function Send-Imap($tag, $cmd) {
    $script:w.WriteLine("$tag $cmd"); $out = New-Object System.Collections.Generic.List[string]
    while ($null -ne ($l = $script:r.ReadLine())) { $out.Add($l); if ($l.StartsWith("$tag ")) { break } }
    if (-not $out[$out.Count - 1].StartsWith("$tag OK")) { throw "IMAP $($cmd.Split(' ')[0]) failed: $($out[$out.Count - 1])" }
    $out
  }
  function Format-ImapString($v) { '"' + ($v -replace '\\', '\\' -replace '"', '\"') + '"' }
  [void]$script:r.ReadLine()
  [void](Send-Imap a1 ('LOGIN ' + (Format-ImapString $cfg['IMAP_USER']) + ' ' + (Format-ImapString $cfg['IMAP_PASSWORD'])))
  [void](Send-Imap a2 'EXAMINE INBOX')
  foreach ($l in (Send-Imap a3 'UID FETCH 1:* (UID INTERNALDATE FLAGS)')) {
    if ($l -notmatch '^\* \d+ FETCH') { continue }
    if ($l -notmatch 'UID (\d+)') { continue }; $uid = $matches[1]
    if ($l -notmatch 'INTERNALDATE "([^"]+)"') { continue }
    $d = $matches[1].Trim() -replace '([+-]\d\d)(\d\d)$', '$1:$2'
    $t = [datetimeoffset]::ParseExact($d, 'd-MMM-yyyy HH:mm:ss zzz', $inv)
    $mail += [pscustomobject]@{ Uid = $uid; T = $t; Deleted = ($l -match '\\Deleted'); Seen = ($l -match '\\Seen') }
  }
  [void](Send-Imap a4 'LOGOUT')
} catch {
  "  Could not read the mailbox: $($_.Exception.Message)"; return
} finally {
  if ($ssl) { $ssl.Dispose() }; if ($tcp) { $tcp.Dispose() }
}
$label = $cfg['MAILBOX_LABEL']
$avayaIds = @{}
foreach ($k in @($found.Keys) + @($skipped.Keys)) { if ($k -like "avaya:*:${label}:*") { $avayaIds[(Uid-Of $k)] = $k } }
$inMail = @($mail | Where-Object { In-Window $_.T } | Sort-Object T)
$mailOld = if ($mail.Count) { ($mail | Sort-Object T | Select-Object -First 1).T } else { $null }
"  Mailbox $($cfg['IMAP_USER']) on $imapHost holds $($mail.Count) voicemail(s) (incl. deleted, not yet purged); oldest $(Fmt $mailOld)."
if ($mailOld -and $mailOld -gt $wFrom) { "  NOTE: voicemails before $(Fmt $mailOld) were already purged by Voicemail Pro and cannot be cross-checked." }
"  Received in the window: $($inMail.Count)   (deleted since: $(@($inMail | Where-Object Deleted).Count))"
$missing = @($inMail | Where-Object { -not $avayaIds.ContainsKey($_.Uid) })
if ($missing.Count) {
  "  MISSING from vm-relay's log ($($missing.Count)) - in Voicemail Pro but never picked up:"
  $missing | ForEach-Object { '    uid {0,-9} received {1}{2}' -f $_.Uid, (Fmt $_.T), $(if ($_.Deleted) { '  (deleted in Avaya)' } else { '' }) }
  '  (Very recent ones may simply be waiting for the next 30-second cycle.)'
} else { '  Every voicemail Voicemail Pro received in the window was picked up by vm-relay.' }
$notSent = @($inMail | Where-Object { $avayaIds.ContainsKey($_.Uid) -and -not $deliv.ContainsKey($avayaIds[$_.Uid]) -and -not $skipped.ContainsKey($avayaIds[$_.Uid]) })
if ($notSent.Count) { "  Picked up but not delivered: $($notSent.Count) (see section 3)." }
