#Requires -Version 5.1
param([ValidateRange(1, 65535)][int]$Port = 8898)

$ErrorActionPreference = 'Stop'
$root = Split-Path -Parent $MyInvocation.MyCommand.Path
$exe = Join-Path $root 'decklab.exe'
if (-not (Test-Path $exe)) { throw "decklab.exe not found: $exe" }

$data = Join-Path $root 'data'
New-Item -ItemType Directory -Path $data -Force | Out-Null
Write-Host "DeckLab LAN: HTTP port $Port on all network interfaces"
Write-Host "Open http://127.0.0.1:$Port/ to set the administrator password on first use, or sign in."
# Keep the original process handle so Windows PowerShell can read its exit code.
$startInfo = New-Object System.Diagnostics.ProcessStartInfo
$startInfo.FileName = $exe
$startInfo.WorkingDirectory = $root
$startInfo.Arguments = "--bind 0.0.0.0 --port $Port"
$startInfo.UseShellExecute = $false
$process = [System.Diagnostics.Process]::Start($startInfo)
try {
    $ready = $false
    $owner = $process.Id
    $stationReceipt = Join-Path $data 'station-processes.json'
    for ($attempt = 0; $attempt -lt 40; $attempt++) {
        try {
            if ($process.HasExited) { break }
            $owner = $process.Id
            if (Test-Path -LiteralPath $stationReceipt -PathType Leaf) {
                $station = Get-Content -Raw -LiteralPath $stationReceipt -Encoding UTF8 | ConvertFrom-Json
                if ($station.supervisor_pid -eq $process.Id -and $station.state -eq 'running' -and
                        $station.web_port -eq $Port -and $station.web_pid -gt 0) {
                    $owner = [int]$station.web_pid
                }
            }
            $listener = Get-NetTCPConnection -LocalPort $Port -State Listen -OwningProcess $owner -ErrorAction SilentlyContinue
            if (!$listener) { Start-Sleep -Milliseconds 250; continue }
            $ready = $true
            break
            if ($process.HasExited) { break }
            Start-Sleep -Milliseconds 250
        } catch { if ($process.HasExited) { break }; Start-Sleep -Milliseconds 250 }
    }
    if ($ready) {
        $profilePath = Join-Path $root 'lan-firewall.json'
        if (($listener.LocalAddress | Where-Object { $_ -in @('0.0.0.0','::') }) -and
            (Test-Path -LiteralPath $profilePath -PathType Leaf)) {
            try {
                $ports = @(Get-NetTCPConnection -State Listen -OwningProcess $owner |
                    Where-Object { $_.LocalAddress -in @('0.0.0.0','::') } | Select-Object -ExpandProperty LocalPort)
                if (!$ports) { throw 'No LAN listeners found during the firewall check.' }
                $checks = @(& (Join-Path $root 'Get-decklab-LANFirewall.ps1') -Port $ports -Program $exe)
                if (!$checks) { throw 'No active firewall profile could be checked.' }
                foreach ($check in $checks) {
                    Write-Host "LAN firewall: $($check.Profile) TCP $($check.TCP) - $($check.Status)"
                }
                if ($checks.Status -contains 'Review') {
                    Write-Warning 'A restricted rule or block policy applies. Use the IT shortcut if LAN access fails.'
                } elseif ($checks.Status -contains 'Missing') {
                    $profileData = Get-Content -LiteralPath $profilePath -Raw -Encoding UTF8 | ConvertFrom-Json
                    if ($profileData.tool -notmatch '^[A-Za-z]:\\(?:[^\\":\r\n]+\\)*RunAsSpc\.exe$' -or
                        $profileData.policy -notmatch '^[A-Za-z]:\\(?:[^\\":\r\n]+\\)*[^\\":\r\n]+\.spc$' -or
                        !(Test-Path -LiteralPath $profileData.tool -PathType Leaf) -or
                        !(Test-Path -LiteralPath $profileData.policy -PathType Leaf)) {
                        throw 'IT firewall tool or policy is missing or invalid.'
                    }
                    Write-Host 'Starting the IT firewall tool for password-protected LAN access.'
                    $itStart = New-Object System.Diagnostics.ProcessStartInfo
                    $itStart.FileName = $profileData.tool
                    $itStart.WorkingDirectory = Split-Path $profileData.tool
                    $itStart.Arguments = '/cryptfile:"' + $profileData.policy + '" /quiet'
                    $itStart.UseShellExecute = $false
                    $itStart.EnvironmentVariables.Remove('DECKLAB_AUTH_TOKEN')
                    $helper = [System.Diagnostics.Process]::Start($itStart)
                    try {
                        if (!$helper.WaitForExit(10000)) { Write-Warning 'IT firewall tool is still running.' }
                        elseif ($helper.ExitCode -ne 0) { Write-Warning "IT firewall tool exited with code $($helper.ExitCode)." }
                    } finally { $helper.Dispose() }
                }
            } catch { Write-Warning "LAN firewall setup: $($_.Exception.Message)" }
        }
    } else { Write-Warning 'The listener is not ready yet. Check DeckLab startup output.' }
} catch { Write-Warning 'Could not check the DeckLab listener.' }
$process.WaitForExit()
$exitCode = $process.ExitCode
$process.Dispose()
if ($exitCode -ne 0) { throw "decklab exited with code $exitCode" }
