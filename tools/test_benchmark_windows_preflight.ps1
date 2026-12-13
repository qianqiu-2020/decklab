#Requires -Version 5.1
# All machine, registry, task, process and path queries below use fixtures.
$ErrorActionPreference = 'Stop'
$scriptUnderTest = Join-Path $PSScriptRoot 'benchmark_windows_preflight.ps1'

$global:decklabBenchmarkVmFixture = @{}
function Reset-Fixture {
    $global:decklabBenchmarkVmFixture.computer = [pscustomobject]@{ Name = 'EXAMPLE-VM'; Manufacturer = 'QEMU'; Model = 'Standard PC (Q35 + ICH9, 2009)' }
    $global:decklabBenchmarkVmFixture.disks = @([pscustomobject]@{ DeviceID='C:'; DriveType=3; Size=100 },
                      [pscustomobject]@{ DeviceID='D:'; DriveType=3; Size=100 })
    $global:decklabBenchmarkVmFixture.services = @()
    $global:decklabBenchmarkVmFixture.processes = @([pscustomobject]@{ Name='powershell.exe' })
    $global:decklabBenchmarkVmFixture.actions = @([pscustomobject]@{ Execute='powershell.exe'; Arguments='-File C:\build\decklab\tools\benchmark_windows_preflight.ps1' })
    $global:decklabBenchmarkVmFixture.tasks = @([pscustomobject]@{ TaskName='Measurement'; TaskPath='\'; Actions=$global:decklabBenchmarkVmFixture.actions })
    $global:decklabBenchmarkVmFixture.paths = @{}
    $global:decklabBenchmarkVmFixture.registry = @{}
    $global:decklabBenchmarkVmFixture.users = @('S-1-5-21-1-2-3-1001', 'S-1-12-1-10-20-30-40', 'S-1-5-18', 'S-1-5-21-1-2-3-1001_Classes')
    $global:decklabBenchmarkVmFixture.inventoryFailure = $false
}
function Get-CimInstance($ClassName, $Property, $Filter, $ErrorAction) {
    switch ($ClassName) {
        'Win32_ComputerSystem' { $global:decklabBenchmarkVmFixture.computer }
        'Win32_LogicalDisk' { $global:decklabBenchmarkVmFixture.disks }
        'Win32_Service' { $global:decklabBenchmarkVmFixture.services }
        'Win32_Process' { if ($global:decklabBenchmarkVmFixture.inventoryFailure) { throw 'Cannot read process inventory' }; $global:decklabBenchmarkVmFixture.processes }
        default { throw "Unexpected CIM class $ClassName" }
    }
}
function Get-ScheduledTask($ErrorAction) { $global:decklabBenchmarkVmFixture.tasks }
function Join-Path($Path, $ChildPath) { return (([string]$Path).TrimEnd('\') + '\' + $ChildPath) }
function Test-Path($LiteralPath, $PathType) {
    return ($global:decklabBenchmarkVmFixture.paths.ContainsKey($LiteralPath) -or $global:decklabBenchmarkVmFixture.registry.ContainsKey($LiteralPath))
}
function Get-Item($LiteralPath, $ErrorAction) {
    if ($LiteralPath -ne 'Registry::HKEY_USERS') { throw 'Unexpected registry hive enumeration' }
    $entry = [pscustomobject]@{}
    Add-Member -InputObject $entry -MemberType ScriptMethod -Name GetSubKeyNames -Value { $global:decklabBenchmarkVmFixture.users }
    return $entry
}
function Get-ChildItem($LiteralPath, $ErrorAction) {
    if (-not $global:decklabBenchmarkVmFixture.registry.ContainsKey($LiteralPath)) { throw 'Unexpected registry lookup' }
    return $global:decklabBenchmarkVmFixture.registry[$LiteralPath]
}
function Registry-Item($Name,$DisplayName) {
    $entry = [pscustomobject]@{ PSChildName=$Name; DisplayName=$DisplayName }
    Add-Member -InputObject $entry -MemberType ScriptMethod -Name GetValue -Value { param($key) $this.$key }
    return $entry
}
function Assert-Rejection($Message, $ExpectedName='EXAMPLE-VM', $ExpectedModel) {
    $failure = ''
    try { & $scriptUnderTest -ExpectedVM $ExpectedName -ExpectedModel $ExpectedModel | Out-Null }
    catch { $failure = $_.Exception.Message }
    if ($failure -notmatch $Message) { throw "Expected rejection matching '$Message'; received '$failure'." }
}

Reset-Fixture
$global:decklabBenchmarkVmFixture.paths['D:\DeckLab'] = $true
$global:decklabBenchmarkVmFixture.paths['D:\DeckLab\native\mcp-gateway\windows_station_windows.go'] = $true
$global:decklabBenchmarkVmFixture.paths['D:\DeckLab\packaging\decklab-windows.iss'] = $true
$result = & $scriptUnderTest -ExpectedVM 'example-vm' -ExpectedModel $global:decklabBenchmarkVmFixture.computer.Model | ConvertFrom-Json
if ($result.name -ne 'EXAMPLE-VM' -or $result.manufacturer -ne 'QEMU' -or $result.model -ne $global:decklabBenchmarkVmFixture.computer.Model) {
    throw 'Clean fixture did not produce the expected identity.'
}
Assert-Rejection 'Computer name' 'OTHER-VM'
Assert-Rejection 'expected model' 'EXAMPLE-VM' 'Virtual Machine'
$global:decklabBenchmarkVmFixture.computer.Manufacturer = 'Microsoft Corporation'; $global:decklabBenchmarkVmFixture.computer.Model = 'Surface'
Assert-Rejection 'Unsupported VM identity'
$global:decklabBenchmarkVmFixture.computer.Model = 'Virtual Machine'
& $scriptUnderTest -ExpectedVM 'EXAMPLE-VM' | Out-Null
foreach ($item in 'decklab.exe', 'seriald.exe', 'data') {
    $path = "D:\DeckLab\$item"
    $global:decklabBenchmarkVmFixture.paths[$path] = $true
    Assert-Rejection 'directory'
    $global:decklabBenchmarkVmFixture.paths.Remove($path)
}
Reset-Fixture
foreach ($path in 'C:\DeckLab-installed', 'D:\seriald-installed', 'D:\DeckLab', 'D:\seriald.exe') {
    $global:decklabBenchmarkVmFixture.paths[$path] = $true
    Assert-Rejection '(directory|executable)'
    $global:decklabBenchmarkVmFixture.paths.Clear()
}
foreach ($view in 'HKCU:\Software', 'HKLM:\Software', 'HKCU:\Software\WOW6432Node', 'HKLM:\Software\WOW6432Node',
        'Registry::HKEY_USERS\S-1-5-21-1-2-3-1001\Software', 'Registry::HKEY_USERS\S-1-12-1-10-20-30-40\Software\WOW6432Node') {
    $key = "$view\Microsoft\Windows\CurrentVersion\Uninstall"
    $global:decklabBenchmarkVmFixture.registry[$key] = @(Registry-Item '{51AB737C-BCEF-4C09-98EE-47ACD6A2CBBA}_is1' '')
    Assert-Rejection 'uninstall registration'
    $global:decklabBenchmarkVmFixture.registry[$key] = @(Registry-Item 'MigratedApp' 'DeckLab 1.2')
    Assert-Rejection 'uninstall registration'
    $global:decklabBenchmarkVmFixture.registry.Clear()
}
$global:decklabBenchmarkVmFixture.processes += [pscustomobject]@{ Name='decklab-collector.exe' }
Assert-Rejection 'DeckLab process'
Reset-Fixture
$global:decklabBenchmarkVmFixture.services = @([pscustomobject]@{ Name='Fixture'; DisplayName='Worker'; PathName='"C:\Program Files\Station\seriald.exe" backend' })
Assert-Rejection 'DeckLab service'
Reset-Fixture
$global:decklabBenchmarkVmFixture.tasks[0].TaskName = 'DeckLab daily'
Assert-Rejection 'scheduled task'
$global:decklabBenchmarkVmFixture.tasks[0].TaskName = 'Other'
$global:decklabBenchmarkVmFixture.tasks[0].Actions[0].Arguments = '-File "C:\Programs\Station\Start-decklab-LAN.ps1"'
Assert-Rejection 'scheduled task action'
Reset-Fixture
$global:decklabBenchmarkVmFixture.inventoryFailure = $true
Assert-Rejection 'Cannot read process inventory'
Remove-Variable -Name decklabBenchmarkVmFixture -Scope Global
Write-Host 'Windows installer preflight fixtures passed.'
