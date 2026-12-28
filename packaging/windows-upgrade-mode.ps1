# Inspect the running launcher before replacing package files. For local multi-process stations
# the installer requests a coordinated stop (+4). Tray launchers add 8.
param([Parameter(Mandatory=$true)][string]$InstallDir, [switch]$StopSplitStation)
$ErrorActionPreference = 'Stop'
$executables = @('decklab.exe','seriald.exe') | ForEach-Object { Join-Path $InstallDir $_ }
$session = (Get-Process -Id $PID).SessionId
$useCim = $true
try {
    $hostsFound = @(Get-CimInstance Win32_Process -Filter "Name='decklab.exe' OR Name='seriald.exe'" |
        Where-Object { $_.ExecutablePath -in $executables })
} catch [Microsoft.Management.Infrastructure.CimException] {
    # WMI in a standard account can be unavailable even for that account's own process.
    $useCim = $false
    $hostsFound = @(Get-Process -Name decklab,seriald -ErrorAction SilentlyContinue |
        Where-Object { $_.Path -in $executables })
}
# Restart Manager cannot close the console of an installation in another logon
# session. Report it before Setup tries to replace files held open by that host.
if (@($hostsFound | Where-Object SessionId -ne $session).Count -gt 0) { exit 4 }

if (!$useCim -and $hostsFound.Count -and !('DeckLab.Setup.ProcessLaunch' -as [type])) {
    Add-Type -Path (Join-Path $PSScriptRoot 'windows-process-launch.cs')
}

function Read-Launch($Process) {
    if ($useCim) { return $Process }
    $launch = [DeckLab.Setup.ProcessLaunch]::Read($Process)
    if ($launch) {
        [pscustomobject]@{ProcessId=$Process.Id; CommandLine=$launch.CommandLine; ParentProcessId=$launch.ParentProcessId;
                         CreationDate=$Process.StartTime; Name=$Process.ProcessName + '.exe'}
    }
}

function Stop-Station($Launch) {
    # Match the native host. An explicitly empty current value selects local data.
    $base = [Environment]::GetEnvironmentVariable('DECKLAB_BASE')
    if ($null -eq $base) { $base = [Environment]::GetEnvironmentVariable('SERIALD_BASE') }
    if ([string]::IsNullOrEmpty($base)) { $base = Join-Path $InstallDir 'data' }
    $settings = Join-Path $base 'web-settings.json'
    if (Test-Path -LiteralPath $settings) {
        $saved = Get-Content -LiteralPath $settings -Encoding UTF8 -Raw | ConvertFrom-Json
        if ($saved.environment.BASE) { $base = $saved.environment.BASE }
    }
    $receiptPath = Join-Path $base 'station-processes.json'
    $receipt = Get-Content -LiteralPath $receiptPath -Encoding UTF8 -Raw | ConvertFrom-Json
    if ($receipt.supervisor_pid -ne $Launch.pid -or $receipt.backend_pid -ne $Launch.backend -or
        $receipt.run_id -notmatch '^[a-f0-9]{32}$' -or
        $receipt.state -notin @('running','web-exited')) { return $false }

    # Keep the process handle even when station-stop exits before the next
    # PowerShell instruction. A missing exit code cannot confirm shutdown.
    $info = [Diagnostics.ProcessStartInfo]::new((Join-Path $InstallDir 'decklab.exe'), 'station-stop')
    $info.WorkingDirectory = $InstallDir
    $info.UseShellExecute = $false
    $info.CreateNoWindow = $true
    $shutdown = [Diagnostics.Process]::Start($info)
    try {
        if (!$shutdown.WaitForExit(55000) -or $shutdown.ExitCode -ne 0) { return $false }
    } finally { $shutdown.Dispose() }
    $stopped = Get-Content -LiteralPath $receiptPath -Encoding UTF8 -Raw | ConvertFrom-Json
    if ($stopped.run_id -ne $receipt.run_id -or $stopped.state -ne 'stopped') { return $false }

    $paths = @($executables) + (Join-Path $InstallDir 'decklab-mcp-gateway.exe')
    for ($attempt = 0; $attempt -lt 50; $attempt++) {
        $found = Get-Process -Name decklab,seriald,decklab-mcp-gateway -ErrorAction SilentlyContinue |
            Where-Object { $_.Path -in $paths }
        if (!$found) { return $true }
        Start-Sleep -Milliseconds 100
    }
    return $false
}

$processes = @($hostsFound | ForEach-Object { Read-Launch $_ })
$backends = @($processes | Where-Object {
    $_.CommandLine -match '^\s*(?:"[^"]+"|\S+)\s+station-child\s+backend\s*$'
})
$launches = @()
foreach ($proc in $processes) {
    $argsText = $proc.CommandLine -replace '^\s*(?:"[^"]+"|\S+)\s*', ''
    if ($argsText -notmatch '^(?:station\s+(?<tray>--tray\s+)?|--legacy-single-process\s+)?(?<quietFirst>--no-browser\s+)?--bind\s+(?<bind>127\.0\.0\.1|0\.0\.0\.0)(?:\s+--port\s+(?<port>\d{1,5}))?(?<quietLast>\s+--no-browser)?\s*$') { continue }
    $bind = $Matches['bind']
    $port = if ($Matches['port']) { [int]$Matches['port'] } else { 8898 }
    if ($port -lt 1 -or $port -gt 65535) { continue }
    if ($Matches['quietFirst'] -and $Matches['quietLast']) { continue }
    $quiet = $Matches['quietFirst'] -or $Matches['quietLast']
    $mode = if ($quiet) { 4 } else { 1 }
    if ($Matches['tray']) {
        # A tray supervisor outlives its short-lived GUI launcher. Accept the
        # exact native command line only and still require a coordinated stop.
        if ($proc.Name -ne 'decklab.exe' -or $Matches['quietFirst'] -or !$Matches['port']) { continue }
        if ($bind -eq '0.0.0.0') { $mode = if ($quiet) { 3 } else { 2 } }
        $mode += 8
    } elseif ($bind -eq '0.0.0.0') {
        if ($quiet) { continue }
        $parent = if ($useCim) { Get-CimInstance Win32_Process -Filter "ProcessId=$($proc.ParentProcessId)" }
                  else {
                      $parentProcess = Get-Process -Id $proc.ParentProcessId -ErrorAction SilentlyContinue
                      if ($parentProcess -and $parentProcess.ProcessName -eq 'powershell') { Read-Launch $parentProcess }
                  }
        if (!$parent -or $parent.Name -ne 'powershell.exe' -or $parent.CreationDate -gt $proc.CreationDate) { continue }
        $prefix = [regex]::Escape((Join-Path $InstallDir 'Start-')) + '(?:decklab|seriald)-LAN'
        if ($parent.CommandLine -notmatch ('(?i)\s-File\s+"?' + $prefix + '(-Open)?\.ps1"?(?:\s|$)')) { continue }
        $mode = if ($Matches[1]) { 3 } else { 2 }
    }
    $backend = $backends | Where-Object ParentProcessId -eq $proc.ProcessId | Select-Object -First 1
    $launches += [pscustomobject]@{mode=$mode; port=$port; pid=$proc.ProcessId; backend=$backend.ProcessId;
                                  split=([bool]$backend -or $argsText -match '^station\s+')}
}
if ($launches.Count -eq 1) {
    $launch = $launches[0]
    if ($StopSplitStation -and $launch.split) {
        try { if (!(Stop-Station $launch)) { exit 5 } }
        catch { exit 5 }
        exit (($launch.mode + 4) * 65536 + $launch.port)
    }
    exit ($launch.mode * 65536 + $launch.port)
}
if ($StopSplitStation -and $backends.Count) { exit 5 }
exit 0
