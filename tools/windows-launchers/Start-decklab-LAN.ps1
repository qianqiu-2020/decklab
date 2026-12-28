#Requires -Version 5.1
param(
    [ValidateRange(1, 65535)][int]$Port = 8898,
    [switch]$WaitOnError,
    [ValidateRange(1, 2147483647)][int]$WatchTrayPID
)

$ErrorActionPreference = 'Stop'
$root = Split-Path -Parent $MyInvocation.MyCommand.Path
$exe = Join-Path $root 'decklab.exe'
$profilePath = Join-Path $root 'lan-firewall.json'

# Match both listeners to the same Web process. The primary listener can be
# loopback-only even when HTTPS listens on a specific LAN interface.
function Test-DeckLabHTTPSListener($Listeners, [int]$Owner, [int]$HttpPort, [int]$HttpsPort) {
    if ($HttpsPort -lt 1 -or $HttpsPort -gt 65535 -or $HttpPort -eq $HttpsPort) { return $false }
    $own = @($Listeners | Where-Object { $_.OwningProcess -eq $Owner -and $_.State -eq 'Listen' })
    if ($own.LocalPort -notcontains $HttpPort) { return $false }
    foreach ($item in $own) {
        if ($item.LocalPort -ne $HttpsPort) { continue }
        $address = [Net.IPAddress]::Parse($item.LocalAddress)
        if ($address.IsIPv4MappedToIPv6) { $address = $address.MapToIPv4() }
        if (![Net.IPAddress]::IsLoopback($address)) { return $true }
    }
    return $false
}

function Test-DeckLabFirewallApproval($Checks, [int]$HttpsPort) {
    foreach ($check in $Checks) {
        if ($check.Profile -notin @('Private','Domain') -or $check.TCP -ne $HttpsPort -or
            $check.Status -notin @('Allowed','FirewallOff','Missing')) { return $false }
    }
    return $Checks.Status -contains 'Missing'
}

# Match the native launcher's adoptEnvironment and saved settings precedence.
# The command line already sets the HTTP bind and port for a LAN shortcut.
function Get-DeckLabFirewallSettings([Collections.IDictionary]$Variables, $Saved, [int]$HttpPort) {
    function Read-LaunchSetting([string]$Name) {
        if ($Variables.Contains("DECKLAB_$Name")) { return $Variables["DECKLAB_$Name"] }
        return $Variables["SERIALD_$Name"]
    }
    $base = Read-LaunchSetting 'BASE'
    $https = Read-LaunchSetting 'HTTPS_PORT'
    $dedicated = Read-LaunchSetting 'HTTPS_BIND'
    $hasPassword = [bool](Read-LaunchSetting 'AUTH_TOKEN')
    if (!$base) { $base = Join-Path $root 'data' }
    if ($Saved.BASE) { $base = $Saved.BASE }
    if ($Saved.PORT) { $HttpPort = [int]$Saved.PORT }
    if ($null -ne $Saved.HTTPS_PORT) { $https = $Saved.HTTPS_PORT }
    if ($null -ne $Saved.AUTH_TOKEN) { $hasPassword = [bool]$Saved.AUTH_TOKEN }
    if ([string]::IsNullOrEmpty($https)) { $https = 8443 }
    $local = $Saved.BIND -in @('127.0.0.1','::1','localhost') -and !$dedicated
    return [pscustomobject]@{Base=$base; HttpPort=$HttpPort; HttpsPort=[int]$https; HasPassword=$hasPassword; LocalOnly=$local}
}

# Only installations with an approved policy can run the IT helper.
function Check-DeckLabFirewall([Diagnostics.Process]$process, [switch]$RequireSupervisor) {
    if (!(Test-Path -LiteralPath $profilePath -PathType Leaf)) { return }
    $config = Get-DeckLabFirewallSettings ([Environment]::GetEnvironmentVariables()) $null $Port
    $settings = Join-Path $config.Base 'web-settings.json'
    # A person may spend longer than the listener startup timeout choosing a
    # password. Wait for the settings commit before starting that timeout.
    $modified = $null
    while (!$process.HasExited) {
        $file = Get-Item -LiteralPath $settings -ErrorAction SilentlyContinue
        if ($file -and $modified -ne $file.LastWriteTimeUtc) {
            $saved = (Get-Content -LiteralPath $settings -Raw -Encoding UTF8 | ConvertFrom-Json).environment
            $config = Get-DeckLabFirewallSettings ([Environment]::GetEnvironmentVariables()) $saved $Port
            $saved = $null
            $modified = $file.LastWriteTimeUtc
        }
        if ($config.LocalOnly -or $config.HttpsPort -lt 1 -or $config.HttpsPort -gt 65535) { return }
        if ($config.HasPassword) { break }
        if ($process.WaitForExit(1000)) { return }
    }
    $httpsPort = $config.HttpsPort
    $stationReceipt = Join-Path $config.Base 'station-processes.json'
    $timer = [Diagnostics.Stopwatch]::StartNew()
    while (!$process.HasExited -and $timer.Elapsed.TotalSeconds -lt 60) {
        try {
            $owner = $process.Id
            $listenerPort = $config.HttpPort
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
            if ($RequireSupervisor -and $owner -eq $process.Id) {
                Start-Sleep -Milliseconds 250
                continue
            }
            $connections = @(Get-NetTCPConnection -State Listen -OwningProcess $owner -ErrorAction SilentlyContinue)
            $listener = Test-DeckLabHTTPSListener $connections $owner $listenerPort $httpsPort
            if ($listener -and (Get-Process -Id $owner -ErrorAction Stop).Path -ne $exe) {
                throw 'Web listener belongs to another program.'
            }
            if ($listener) { break }
        } catch { $listener = $false }
        Start-Sleep -Milliseconds 250
    }
    if ($process.HasExited) { return }
    if (!$listener) { throw 'Could not verify the LAN HTTPS listener for the firewall check.' }
    $checks = @(& (Join-Path $root 'Get-decklab-LANFirewall.ps1') -Port $httpsPort -Program $exe)
    if (!$checks) { throw 'No active firewall profile could be checked.' }
    foreach ($check in $checks) {
        Write-Host "LAN firewall: $($check.Profile) TCP $($check.TCP) - $($check.Status)"
    }
    if ($checks.Status -contains 'Review' -or $checks.Profile -contains 'Public') {
        Write-Warning 'Public network or restricted firewall policy. Consult IT if HTTPS access fails.'
    } elseif (Test-DeckLabFirewallApproval $checks $httpsPort) {
        $profileData = Get-Content -LiteralPath $profilePath -Raw -Encoding UTF8 | ConvertFrom-Json
        if ($profileData.tool -notmatch '^[A-Za-z]:\\(?:[^\\":\r\n]+\\)*RunAsSpc\.exe$' -or
            $profileData.policy -notmatch '^[A-Za-z]:\\(?:[^\\":\r\n]+\\)*[^\\":\r\n]+\.spc$' -or
            !(Test-Path -LiteralPath $profileData.tool -PathType Leaf) -or
            !(Test-Path -LiteralPath $profileData.policy -PathType Leaf)) {
            throw 'IT firewall tool or policy is missing or invalid.'
        }
        if ($process.HasExited) { return }
        Write-Host "Starting the IT firewall tool for station HTTPS on TCP $httpsPort."
        $itStart = New-Object System.Diagnostics.ProcessStartInfo
        $itStart.FileName = $profileData.tool
        $itStart.WorkingDirectory = Split-Path $profileData.tool
        $itStart.Arguments = '/cryptfile:"' + $profileData.policy + '" /quiet'
        $itStart.UseShellExecute = $false
        $itStart.CreateNoWindow = $true
        foreach ($name in @($itStart.EnvironmentVariables.Keys)) {
            if ($name -match '^(DECKLAB|SERIALD)_') { $itStart.EnvironmentVariables.Remove($name) }
        }
        $helper = [System.Diagnostics.Process]::Start($itStart)
        try {
            if (!$helper.WaitForExit(10000)) { Write-Warning 'IT firewall tool is still running.' }
            elseif ($helper.ExitCode -ne 0) { Write-Warning "IT firewall tool exited with code $($helper.ExitCode)." }
        } finally { $helper.Dispose() }
    }
}

if ($MyInvocation.InvocationName -eq '.') { return }
if ($PSBoundParameters.ContainsKey('WatchTrayPID')) {
    # The GUI already started this supervisor. Never launch a second one,
    # even if its process or the matching station receipt disappeared.
    $supervisor = Get-Process -Id $WatchTrayPID -ErrorAction Stop
    try {
        if ($supervisor.HasExited -or $supervisor.Path -ne $exe -or
            $supervisor.SessionId -ne (Get-Process -Id $PID).SessionId) {
            throw 'Unexpected DeckLab tray supervisor.'
        }
        Check-DeckLabFirewall $supervisor -RequireSupervisor
    } finally { $supervisor.Dispose() }
    exit 0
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
