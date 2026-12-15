#Requires -Version 5.1
param(
    [ValidateRange(1, 65535)][int]$Port = 8898,
    [switch]$WaitOnError
)

$ErrorActionPreference = 'Stop'
$root = Split-Path -Parent $MyInvocation.MyCommand.Path
$exe = Join-Path $root 'decklab.exe'
$profilePath = Join-Path $root 'lan-firewall.json'

# Only installations with a managed firewall profile need a second listener
# check. The station reports the actual address once the Web service is ready.
function Check-DeckLabFirewall([Diagnostics.Process]$process) {
    if (!(Test-Path -LiteralPath $profilePath -PathType Leaf)) { return }
    $data = Join-Path $root 'data'
    if ($env:DECKLAB_BASE) { $data = $env:DECKLAB_BASE }
    elseif ($env:SERIALD_BASE) { $data = $env:SERIALD_BASE }
    $settings = Join-Path $data 'web-settings.json'
    if (Test-Path -LiteralPath $settings -PathType Leaf) {
        $savedBase = (Get-Content -LiteralPath $settings -Raw -Encoding UTF8 | ConvertFrom-Json).environment.BASE
        if ($savedBase) { $data = $savedBase }
    }
    $stationReceipt = Join-Path $data 'station-processes.json'
    $timer = [Diagnostics.Stopwatch]::StartNew()
    while (!$process.HasExited -and $timer.Elapsed.TotalSeconds -lt 60) {
        try {
            $owner = $process.Id
            $listenerPort = $Port
            if (Test-Path -LiteralPath $stationReceipt -PathType Leaf) {
                $station = Get-Content -Raw -LiteralPath $stationReceipt -Encoding UTF8 | ConvertFrom-Json
                if ($station.supervisor_pid -eq $process.Id) {
                    if ($station.state -ne 'running' -or $station.web_pid -le 0) {
                        Start-Sleep -Milliseconds 250
                        continue
                    }
                    $owner = [int]$station.web_pid
                    $listenerPort = [int]$station.web_port
                }
            }
            $listener = Get-NetTCPConnection -LocalPort $listenerPort -State Listen -OwningProcess $owner -ErrorAction SilentlyContinue
            if ($listener) { break }
        } catch { }
        Start-Sleep -Milliseconds 250
    }
    if ($process.HasExited) { return }
    if (!$listener) { throw 'Could not verify the Web listener for the firewall check.' }
    if (!($listener.LocalAddress | Where-Object { $_ -in @('0.0.0.0','::') })) { return }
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
}

$exitCode = 1
try {
    if (!(Test-Path -LiteralPath $exe -PathType Leaf)) { throw "decklab.exe not found: $exe" }
    Write-Host 'Starting DeckLab...'
    # Keep the original handle so PowerShell can read even a fast exit.
    $startInfo = New-Object System.Diagnostics.ProcessStartInfo
    $startInfo.FileName = $exe
    $startInfo.WorkingDirectory = $root
    $startInfo.Arguments = "--bind 0.0.0.0 --port $Port"
    $startInfo.UseShellExecute = $false
    $process = [Diagnostics.Process]::Start($startInfo)
    try {
        try { Check-DeckLabFirewall $process }
        catch { Write-Warning 'Could not complete the optional DeckLab firewall check.' }
        $process.WaitForExit()
        $exitCode = $process.ExitCode
    } finally { $process.Dispose() }
} catch { [Console]::Error.WriteLine($_.Exception.Message) }
if ($exitCode -ne 0) {
    [Console]::Error.WriteLine("decklab exited with code $exitCode. Check the error above.")
    if ($WaitOnError -and ![Console]::IsInputRedirected) {
        [void](Read-Host 'Press Enter to close')
    }
}
exit $exitCode
