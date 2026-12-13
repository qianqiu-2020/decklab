#Requires -Version 5.1
[CmdletBinding()]
param(
    [Parameter(Mandatory)][ValidatePattern('^[a-zA-Z0-9](?:[a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?$')]
    [string]$ExpectedVM,
    [string]$ExpectedModel
)

$ErrorActionPreference = 'Stop'
if (-not [Environment]::Is64BitProcess) {
    throw 'Use 64-bit PowerShell so both Windows uninstall registry views can be inspected.'
}

$computer = Get-CimInstance -ClassName Win32_ComputerSystem -ErrorAction Stop
$name = [string]$computer.Name
$manufacturer = ([string]$computer.Manufacturer).Trim()
$model = ([string]$computer.Model).Trim()
if ($name -ine $ExpectedVM) { throw 'Computer name differs from the explicitly selected benchmark VM.' }
if ($ExpectedModel -and $model -ine $ExpectedModel.Trim()) { throw 'VM model differs from the expected model.' }
# HypervisorPresent can also be true on a physical workstation running Hyper-V.
$isGuest = switch -Regex ($manufacturer) {
    '^Microsoft Corporation$' { $model -eq 'Virtual Machine'; break }
    '^VMware'                 { $model -match '^VMware(?: Virtual Platform|[0-9]+,[0-9]+)$'; break }
    '^(?:innotek|Oracle)'     { $model -eq 'VirtualBox'; break }
    '^(?:QEMU|Red Hat|Bochs)' { $model -match '^(?:Standard PC(?:$| \()|KVM(?:$| )|RHEV(?:$| )|Bochs(?:$| ))'; break }
    '^Xen'                    { $model -eq 'HVM domU'; break }
    '^Parallels'              { $model -match '^Parallels Virtual (?:Platform|Machine)'; break }
    default                   { $false }
}
if (-not $isGuest) { throw "Unsupported VM identity in Win32_ComputerSystem: $manufacturer / $model." }

$productName = '^(?:DeckLab|seriald(?:$|[\s_.(-]))'
$appId = '{51AB737C-BCEF-4C09-98EE-47ACD6A2CBBA}_is1'
$softwareRoots = @('HKCU:\Software', 'HKLM:\Software')
# Enumerate hive names only. User hives include local/domain and Entra accounts.
# The virtual _Classes sibling and system service hives are not user profiles.
$loadedUsers = (Get-Item -LiteralPath 'Registry::HKEY_USERS' -ErrorAction Stop).GetSubKeyNames()
foreach ($sid in $loadedUsers) {
    if ($sid -match '^S-1-(?:5-21|12-1)(?:-[0-9]+)+$') {
        $softwareRoots += "Registry::HKEY_USERS\$sid\Software"
    }
}
$baseKeys = foreach ($software in $softwareRoots) {
    $software
    "$software\WOW6432Node"
}
foreach ($baseKey in $baseKeys) {
    $uninstall = "$baseKey\Microsoft\Windows\CurrentVersion\Uninstall"
    if (-not (Test-Path -LiteralPath $uninstall)) { continue }
    foreach ($item in (Get-ChildItem -LiteralPath $uninstall -ErrorAction Stop)) {
        if ($item.PSChildName -eq $appId -or [string]$item.GetValue('DisplayName') -match $productName) {
            throw "Existing DeckLab uninstall registration at $uninstall\$($item.PSChildName)."
        }
    }
}

# Inspect actual executable and launcher names. The benchmark's own powershell.exe
# and checkout paths containing the word DeckLab are unrelated to a running host.
$program = '(?:decklab(?:-[a-z0-9_-]+)?|seriald)\.exe'
$launcher = 'Start-(?:decklab|seriald)(?:-[a-z0-9_-]+)?\.(?:cmd|ps1)'
$commandTarget = '(?:^|[\\/\s"''])' + "(?:$program|$launcher)" + '(?=$|[\s"''])'
foreach ($process in (Get-CimInstance -ClassName Win32_Process -Property Name -ErrorAction Stop)) {
    if ($process.Name -match "^$program$") { throw "Existing DeckLab process: $($process.Name)." }
}
foreach ($service in (Get-CimInstance -ClassName Win32_Service -Property Name,DisplayName,PathName -ErrorAction Stop)) {
    if ($service.Name -match $productName -or $service.DisplayName -match $productName -or
            $service.PathName -match $commandTarget) { throw "Existing DeckLab service: $($service.Name)." }
}
foreach ($task in (Get-ScheduledTask -ErrorAction Stop)) {
    if ($task.TaskName -match $productName -or $task.TaskPath -match '\\(?:DeckLab|seriald)\\') {
        throw "Existing DeckLab scheduled task: $($task.TaskPath)$($task.TaskName)."
    }
    foreach ($action in $task.Actions) {
        if ($action.Execute -match $commandTarget -or $action.Arguments -match $commandTarget) {
            throw "Existing DeckLab scheduled task action: $($task.TaskPath)$($task.TaskName)."
        }
    }
}

# Check current installation defaults and common locations from earlier versions.
$roots = @($env:ProgramFiles, ${env:ProgramFiles(x86)}, $env:ProgramData, $env:LOCALAPPDATA, $env:APPDATA)
if ($env:LOCALAPPDATA) { $roots += Join-Path $env:LOCALAPPDATA 'Programs' }
if ($env:USERPROFILE) {
    $roots += $env:USERPROFILE
    $roots += Join-Path $env:USERPROFILE 'Downloads'
    $roots += [Environment]::GetFolderPath('DesktopDirectory')
}
$disks = @(Get-CimInstance -ClassName Win32_LogicalDisk -Property DeviceID,DriveType,Size -Filter 'DriveType=2 OR DriveType=3' -ErrorAction Stop)
if (-not $disks) { throw 'No local volumes available for the installation check.' }
foreach ($disk in $disks) {
    # Empty removable drive letters have no mounted volume.
    if ($disk.DriveType -eq 2 -and -not $disk.Size) { continue }
    $base = "$($disk.DeviceID)\"
    $roots += $base
    foreach ($exe in 'decklab.exe', 'seriald.exe') {
        if (Test-Path -LiteralPath (Join-Path $base $exe)) { throw "Existing DeckLab executable at $base$exe." }
    }
}
foreach ($root in ($roots | Where-Object { $_ } | Sort-Object -Unique)) {
    foreach ($leaf in 'decklab-installed', 'seriald-installed', 'DeckLab', 'seriald') {
        $directory = Join-Path $root $leaf
        if (-not (Test-Path -LiteralPath $directory)) { continue }
        # A source tree alone is a valid place to keep developer tools on the VM.
        if ($leaf -in 'DeckLab', 'seriald' -and
            (Test-Path -LiteralPath (Join-Path $directory 'native\mcp-gateway\windows_station_windows.go') -PathType Leaf) -and
            (Test-Path -LiteralPath (Join-Path $directory 'packaging\decklab-windows.iss') -PathType Leaf) -and
            -not (Test-Path -LiteralPath (Join-Path $directory 'decklab.exe')) -and
            -not (Test-Path -LiteralPath (Join-Path $directory 'seriald.exe')) -and
            -not (Test-Path -LiteralPath (Join-Path $directory 'data'))) { continue }
        throw "Existing DeckLab installation or data directory: $directory."
    }
}
[ordered]@{ name = $name; manufacturer = $manufacturer; model = $model } | ConvertTo-Json -Compress
