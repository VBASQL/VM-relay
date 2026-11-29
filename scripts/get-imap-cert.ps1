# Reads the TLS certificate chain Voicemail Pro presents on IMAP (993), prints each
# certificate, and saves the top one as PEM for IMAP_CA_FILE.
#
# Trust-on-first-use: run this only from the office LAN, and compare the printed
# thumbprint with the certificate in IP Office Web Manager if you can.
#
# Usage:  .\get-imap-cert.ps1 [-ImapHost 10.10.47.201] [-Port 993] [-Out $env:TEMP\ipo-root.pem]
param(
  [string]$ImapHost = '10.10.47.201',
  [int]$Port        = 993,
  [string]$Out      = (Join-Path $env:TEMP 'ipo-root.pem')
)
$ErrorActionPreference = 'Stop'

# The callback accepts the certificate (we are only reading it) and copies the
# chain out before .NET disposes it.
$global:VmrChain = @()
$cb = [Net.Security.RemoteCertificateValidationCallback]{
  param($sender, $cert, $chain, $errors)
  $global:VmrChain = @($chain.ChainElements | ForEach-Object { New-Object Security.Cryptography.X509Certificates.X509Certificate2 (,$_.Certificate.RawData) })
  if ($global:VmrChain.Count -eq 0) { $global:VmrChain = @(New-Object Security.Cryptography.X509Certificates.X509Certificate2 (,$cert.GetRawCertData())) }
  $global:VmrErrors = $errors
  $true
}

$tcp = New-Object Net.Sockets.TcpClient($ImapHost, $Port)
try {
  $ssl = New-Object Net.Security.SslStream($tcp.GetStream(), $false, $cb)
  $ssl.AuthenticateAsClient($ImapHost)
} finally {
  $tcp.Close()
}

Write-Host "Chain presented by ${ImapHost}:$Port (Windows says: $global:VmrErrors)`n"
$i = 0
foreach ($c in $global:VmrChain) {
  $san = ($c.Extensions | Where-Object { $_.Oid.Value -eq '2.5.29.17' } | ForEach-Object { $_.Format($false) })
  Write-Host ("[{0}] Subject:    {1}" -f $i, $c.Subject)
  Write-Host ("    Issuer:     {0}" -f $c.Issuer)
  Write-Host ("    Names:      {0}" -f $(if ($san) { $san } else { '(none)' }))
  Write-Host ("    Valid:      {0:yyyy-MM-dd} to {1:yyyy-MM-dd}" -f $c.NotBefore, $c.NotAfter)
  Write-Host ("    Thumbprint: {0}`n" -f $c.Thumbprint)
  $i++
}

$top = $global:VmrChain[-1]
$pem = "-----BEGIN CERTIFICATE-----`r`n" +
       [Convert]::ToBase64String($top.RawData, 'InsertLineBreaks') +
       "`r`n-----END CERTIFICATE-----`r`n"
[IO.File]::WriteAllText($Out, $pem, (New-Object Text.ASCIIEncoding))

if ($top.Subject -eq $top.Issuer) {
  Write-Host "Saved the root certificate [$($global:VmrChain.Count - 1)] to $Out" -ForegroundColor Green
} else {
  Write-Host "Saved [$($global:VmrChain.Count - 1)] to $Out, but it is NOT a root (the server did not send its CA)." -ForegroundColor Yellow
  Write-Host "Get the root/CA certificate from IP Office Web Manager instead, if this one does not pass 'check'." -ForegroundColor Yellow
}
