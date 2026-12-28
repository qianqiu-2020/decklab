#Requires -Version 5.1
# Called only from the disposable installation in test_windows_installer.ps1.
param([Parameter(Mandatory)][string]$InstallDir, [Parameter(Mandatory)][scriptblock]$Reinstall)
$ErrorActionPreference = 'Stop'
$desktop = Join-Path ([Environment]::GetFolderPath('DesktopDirectory')) 'DeckLab.lnk'
$programs = [Environment]::GetFolderPath('Programs')
$oldGroup = Join-Path $programs 'seriald'
$group = Join-Path $programs 'DeckLab'
$tray = Join-Path $InstallDir 'decklab-tray.exe'
$shell = New-Object -ComObject WScript.Shell
# WScript can return a long path when the CI worker uses an 8.3 TEMP.
# Use the same existing-file check as the caller, including for the test root.
function Same-ShortcutDirectory([string]$Actual, [string]$Expected) {
    if (-not $files.FolderExists($Actual) -or -not $files.FolderExists($Expected)) { return $false }
    return $files.GetFolder($Actual).ShortPath -eq $files.GetFolder($Expected).ShortPath
}
if (!(Same-ShortcutDirectory (Split-Path -Parent $InstallDir) $env:TEMP) -or
    (Split-Path -Leaf $InstallDir) -notmatch '^decklab installer test [0-9a-f]{32}$' -or
    !(Same-FilePath ($shell.CreateShortcut($desktop).TargetPath) $tray) -or (Test-Path -LiteralPath $oldGroup)) {
    throw 'Run the shortcut regression only with the clean installer fixture.'
}

$original = [IO.File]::ReadAllBytes($desktop)
$scratch = Join-Path $env:TEMP ('decklab-link-' + [guid]::NewGuid().ToString('N') + '.lnk')
$created = [Collections.Generic.List[string]]::new()
function Add-TestLink([string]$Path, [string]$Program, [string]$Arguments = '') {
    # WScript does not reliably handle non-ASCII link names on every system.
    [IO.File]::WriteAllBytes($scratch, $original)
    $link = $shell.CreateShortcut($scratch)
    $link.TargetPath = $Program
    $link.Arguments = $Arguments
    $link.Save()
    [IO.File]::Move($scratch, $Path)
    $created.Add($Path)
}

$modes = [ordered]@{
    'DeckLab - 本机访问.lnk' = 'Start-decklab.cmd'
    'DeckLab - 局域网有密码.lnk' = 'Start-decklab-LAN.cmd'
    'DeckLab - 局域网无密码.lnk' = 'Start-decklab-LAN-Open.cmd'
}
$custom = @{}
New-Item -ItemType Directory -Path $oldGroup | Out-Null
try {
    foreach ($name in $modes.Keys) {
        $file = Join-Path $InstallDir $modes[$name]
        Add-TestLink (Join-Path $oldGroup $name) $file
        $other = Join-Path $group $name
        if ($name -eq 'DeckLab - 本机访问.lnk') {
            Add-TestLink $other (Join-Path $env:TEMP $modes[$name])
        } else {
            Add-TestLink $other $file '-Port 9001'
        }
        $custom[$other] = (Get-FileHash -LiteralPath $other).Hash
    }
    Remove-Item -LiteralPath $desktop
    & $Reinstall '!usbdriver,!desktopicon'
    if (Test-Path -LiteralPath $desktop) { throw 'An unselected desktop shortcut was created.' }
    if (Get-ChildItem -LiteralPath $oldGroup -Force) { throw 'An obsolete mode shortcut was retained.' }

    # Old Setup left the original link behind even when desktopicon was off.
    Add-TestLink $desktop (Join-Path $InstallDir 'Start-decklab-LAN.cmd')
    & $Reinstall '!usbdriver'
    $link = $shell.CreateShortcut($desktop)
    if (!(Same-FilePath $link.TargetPath $tray) -or $link.Arguments -or
        !(Same-ShortcutDirectory $link.WorkingDirectory $InstallDir)) {
        throw 'Upgrade did not migrate an existing, unselected desktop shortcut.'
    }
    $link.TargetPath = Join-Path $InstallDir 'Start-decklab-LAN.cmd'
    $link.Arguments = '-Port 9001'
    $link.Save()
    $custom[$desktop] = (Get-FileHash -LiteralPath $desktop).Hash
    & $Reinstall 'desktopicon,!usbdriver'
    foreach ($path in $custom.Keys) {
        if ((Get-FileHash -LiteralPath $path).Hash -ne $custom[$path]) {
            throw "Setup replaced a customized shortcut: $path"
        }
    }
    Write-Host 'PASS desktop task preferences, legacy menu migration and custom shortcuts.'
} finally {
    foreach ($path in $created) {
        if (Test-Path -LiteralPath $path) { Remove-Item -LiteralPath $path }
    }
    if (Test-Path -LiteralPath $scratch) { Remove-Item -LiteralPath $scratch }
    if (!(Test-Path -LiteralPath $desktop)) { [IO.File]::WriteAllBytes($desktop, $original) }
    if (Test-Path -LiteralPath $oldGroup) { [IO.Directory]::Delete($oldGroup) }
}
