# The old installation may predate this installer. Inspect its running launcher
# before Restart Manager closes it. Return only a known mode and numeric port.
param([Parameter(Mandatory=$true)][string]$InstallDir)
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
        [pscustomobject]@{CommandLine=$launch.CommandLine; ParentProcessId=$launch.ParentProcessId;
                         CreationDate=$Process.StartTime; Name=$Process.ProcessName + '.exe'}
    }
}

$launches = @()
foreach ($process in $hostsFound) {
    $proc = Read-Launch $process
    if (!$proc) { continue }
    $argsText = $proc.CommandLine -replace '^\s*(?:"[^"]+"|\S+)\s*', ''
    if ($argsText -notmatch '^(?:station\s+|--legacy-single-process\s+)?(?<quietFirst>--no-browser\s+)?--bind\s+(?<bind>127\.0\.0\.1|0\.0\.0\.0)(?:\s+--port\s+(?<port>\d{1,5}))?(?<quietLast>\s+--no-browser)?\s*$') { continue }
    $bind = $Matches['bind']
    $port = if ($Matches['port']) { [int]$Matches['port'] } else { 8898 }
    if ($port -lt 1 -or $port -gt 65535) { continue }
    if ($Matches['quietFirst'] -and $Matches['quietLast']) { continue }
    $quiet = $Matches['quietFirst'] -or $Matches['quietLast']
    $mode = if ($quiet) { 4 } else { 1 }
    if ($bind -eq '0.0.0.0') {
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
    $launches += $mode * 65536 + $port
}
if ($launches.Count -eq 1) { exit $launches[0] }
exit 0
