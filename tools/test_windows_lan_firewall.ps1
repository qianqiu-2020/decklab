#Requires -Version 5.1
$ErrorActionPreference = 'Stop'
. (Join-Path $PSScriptRoot '..\native\mcp-gateway\internal\stationweb\firewall\Get-decklab-LANFirewall.ps1')
. (Join-Path $PSScriptRoot 'windows-launchers\Start-decklab-LAN.ps1')
$exe = 'C:\Example\decklab.exe'
$allow = @{Action=1; Protocol=6; Profiles=3; ApplicationName=$exe; InterfaceTypes='All';
           LocalAddresses='*'; RemoteAddresses='LocalSubnet'; LocalPorts='8897-8899'; RemotePorts='*'}
function Expect($Expected,$Rules,[int]$Port=8898) {
    $actual = Get-PortStatus $Rules $exe $Port 1 $true $false $false
    if ($actual -ne $Expected) { throw "Expected $Expected for $Port, got $actual" }
}
Expect Allowed @($allow)
# Detailed web guidance must not change the CLI check used by managed installers.
if ((Get-PortStatus @($allow) $exe 8898 1 $true $false $false -DescribeScope) -ne 'Subnet') { throw 'Missing local subnet hint' }
$any = $allow.Clone()
$any.RemoteAddresses = '*'
if ((Get-PortStatus @($allow,$any) $exe 8898 1 $true $false $false -DescribeScope) -ne 'Allowed') { throw 'Missed broader allow rule' }
Expect Missing @($allow) 8443
foreach ($change in @(@{ApplicationName='C:\Old\decklab.exe'},@{Profiles=4},@{Protocol=17})) {
    $other = $allow.Clone()
    foreach ($key in $change.Keys) { $other[$key] = $change[$key] }
    Expect Missing @($other)
}
$block = $allow.Clone()
$block.Action = 0
Expect Review @($allow,$block)
if ((Get-PortStatus @($allow,$block) $exe 8898 1 $true $false $false -DescribeScope) -ne 'Review') { throw 'Block must override subnet' }
$restricted = $allow.Clone()
$restricted.RemoteAddresses = '192.0.2.5'
Expect Review @($restricted)
if ((Get-PortStatus @() $exe 8898 1 $false $false $false) -ne 'FirewallOff') { throw 'Disabled profile' }
if ((Get-PortStatus @($allow) $exe 8898 1 $true $true $false) -ne 'Review') { throw 'Blocked profile' }
$http = [pscustomobject]@{OwningProcess=100; State='Listen'; LocalAddress='127.0.0.1'; LocalPort=8898}
$https = [pscustomobject]@{OwningProcess=100; State='Listen'; LocalAddress='192.0.2.5'; LocalPort=9443}
if (Test-DeckLabHTTPSListener @($http) 100 8898 9443) { throw 'Setup should wait for HTTPS' }
if (Test-DeckLabHTTPSListener @($https) 100 8898 9443) { throw 'Missing Web listener' }
if (Test-DeckLabHTTPSListener @($http,$https) 100 8898 8443) { throw 'Wrong HTTPS port' }
if (Test-DeckLabHTTPSListener @($http,$https) 100 8898 8898) { throw 'HTTP is not HTTPS' }
if (!(Test-DeckLabHTTPSListener @($http,$https) 100 8898 9443)) { throw 'Dedicated listener' }
foreach ($address in @('0.0.0.0','::','2001:db8::2')) {
    $https.LocalAddress = $address
    if (!(Test-DeckLabHTTPSListener @($http,$https) 100 8898 9443)) { throw 'LAN listener' }
}
$https.OwningProcess = 101
if (Test-DeckLabHTTPSListener @($http,$https) 100 8898 9443) { throw 'Wrong Web process' }
$https.OwningProcess = 100
foreach ($address in @('127.0.0.1','::1','::ffff:127.0.0.1')) {
    $https.LocalAddress = $address
    if (Test-DeckLabHTTPSListener @($http,$https) 100 8898 9443) { throw 'Loopback listener' }
}
$private = [pscustomobject]@{Profile='Private'; TCP=9443; Status='Missing'}
if (!(Test-DeckLabFirewallApproval @($private) 9443)) { throw 'Private LAN approval' }
if (Test-DeckLabFirewallApproval @($private) 8443) { throw 'Mismatched approval port' }
$legacy = @{SERIALD_BASE='legacy'; SERIALD_HTTPS_PORT='7443'; SERIALD_AUTH_TOKEN='legacy-fixture';
            SERIALD_HTTPS_BIND='192.0.2.9'; SERIALD_BIND='127.0.0.1'; SERIALD_PORT='7000'}
$config = Get-DeckLabFirewallSettings $legacy @{BIND='127.0.0.1'} 8898
if ($config.Base -ne 'legacy' -or $config.HttpsPort -ne 7443 -or !$config.HasPassword -or
    $config.LocalOnly -or $config.HttpPort -ne 8898) { throw 'Legacy environment or command-line precedence' }
$explicit = $legacy.Clone()
foreach ($key in 'BASE','AUTH_TOKEN','HTTPS_PORT','HTTPS_BIND') { $explicit["DECKLAB_$key"] = '' }
$config = Get-DeckLabFirewallSettings $explicit @{BIND='::1'} 8898
if ($config.Base -ne (Join-Path $root 'data') -or $config.HttpsPort -ne 8443 -or $config.HasPassword -or
    !$config.LocalOnly) { throw 'Explicit empty values must override legacy settings' }
$explicit.DECKLAB_HTTPS_PORT = '6543'
$explicit.DECKLAB_BASE = 'current'
$explicit.DECKLAB_AUTH_TOKEN = 'fixture'
$config = Get-DeckLabFirewallSettings $explicit @{PORT='9090'; HTTPS_PORT='0'; AUTH_TOKEN=''; BASE='saved'} 8898
if ($config.Base -ne 'saved' -or $config.HttpPort -ne 9090 -or $config.HttpsPort -ne 0 -or
    $config.HasPassword -or $config.LocalOnly) { throw 'Saved settings must win, including explicit disable' }
if ($config.PSObject.Properties.Name -contains 'AUTH_TOKEN') { throw 'Settings exposed a password' }
$physical = [pscustomobject]@{InterfaceIndex=5; NetworkCategory='Private'; IPv4Connectivity='Internet'; IPv6Connectivity='Subnet'}
$virtual = [pscustomobject]@{InterfaceIndex=16; NetworkCategory='Public'; IPv4Connectivity='Disconnected'; IPv6Connectivity='Internet'}
foreach ($families in @(@('Internet','Disconnected'),@('Disconnected','LocalNetwork'),@('NoTraffic','Subnet'))) {
    $virtual.IPv4Connectivity, $virtual.IPv6Connectivity = $families
    $mask = Get-DeckLabActiveProfiles 2 @($physical,$virtual)
    if ($mask -ne 6) { throw 'A virtual public network was hidden by the physical private network' }
}
if ((Get-DeckLabActiveProfiles 5 @($physical)) -ne 7) { throw 'Firewall profile mask was discarded' }
$virtual.IPv4Connectivity = $virtual.IPv6Connectivity = 'Disconnected'
if ((Get-DeckLabActiveProfiles 2 @($physical,$virtual)) -ne 2) { throw 'Both IP families disconnected' }
$virtual.NetworkCategory = 'DomainAuthenticated'
$virtual.IPv4Connectivity = 'NoTraffic'
if ((Get-DeckLabActiveProfiles 2 @($physical,$virtual)) -ne 3) { throw 'Domain profile missing' }
$virtual.NetworkCategory = 'Unknown'
foreach ($case in @(@{mask=2; connections=@($physical,$virtual)},@{mask=2; connections=@()},
                    @{mask=0; connections=@($physical)},@{mask=8; connections=@($physical)},
                    @{mask=2; connections=@(@{NetworkCategory='Private'; IPv4Connectivity='Subnet'})})) {
    $blocked = $false
    try { [void](Get-DeckLabActiveProfiles $case.mask $case.connections) } catch { $blocked = $true }
    if (!$blocked) { throw 'Ambiguous active network information allowed an automatic rule change' }
}
foreach ($case in @(@{Profile='Domain'; Status='Review'},@{Profile='Public'; Status='Missing'},
                    @{Profile='Public'; Status='Allowed'},@{Profile='Domain'; Status='Unknown'})) {
    $case.TCP = 9443
    if (Test-DeckLabFirewallApproval @($private,[pscustomobject]$case) 9443) { throw 'Unsafe profile' }
}
# Exercise the actual launcher's setup wait and PID/port selection without
# reading any host rules or starting the approved helper.
& {
    $root = Join-Path ([IO.Path]::GetTempPath()) ('decklab-fw-' + [guid]::NewGuid().ToString('N'))
    $data = Join-Path $root 'data'
    $exe = Join-Path $root 'decklab.exe'
    $profilePath = Join-Path $root 'lan-firewall.json'
    $before = @{}
    $process = [Diagnostics.Process]::GetCurrentProcess()
    try {
        foreach ($name in 'DECKLAB_BASE','SERIALD_BASE','DECKLAB_AUTH_TOKEN','SERIALD_AUTH_TOKEN',
            'DECKLAB_HTTPS_PORT','SERIALD_HTTPS_PORT','DECKLAB_HTTPS_BIND','SERIALD_HTTPS_BIND') {
            $before[$name] = [Environment]::GetEnvironmentVariable($name)
            [Environment]::SetEnvironmentVariable($name, $null)
        }
        [void][IO.Directory]::CreateDirectory($data)
        $settings = Join-Path $data 'web-settings.json'
        $observed = Join-Path $root 'checked.txt'
        $state = @{calls=0; polls=0}
        $checkedOwners = New-Object 'Collections.Generic.List[int]'
        function Get-NetTCPConnection {
            param($State, $OwningProcess)
            $checkedOwners.Add($OwningProcess)
            if ($OwningProcess -ne 200 -or $State -ne 'Listen') { throw 'Unexpected listener check' }
            [pscustomobject]@{OwningProcess=200; State='Listen'; LocalPort=9191; LocalAddress='127.0.0.1'}
            [pscustomobject]@{OwningProcess=200; State='Listen'; LocalPort=9443; LocalAddress='192.0.2.1'}
            [pscustomobject]@{OwningProcess=200; State='Listen'; LocalPort=9522; LocalAddress='0.0.0.0'}
        }
        function Get-Process { param($Id) if ($Id -eq 200) { [pscustomobject]@{Path=$exe} } }
        function Start-Sleep { throw 'No further polling expected in this fixture' }
        [IO.File]::WriteAllText((Join-Path $root 'Get-decklab-LANFirewall.ps1'), @'
param([int[]]$Port,[string]$Program)
[IO.File]::WriteAllText((Join-Path $PSScriptRoot 'checked.txt'),($Port -join ','))
[pscustomobject]@{Profile='Domain'; TCP=$Port[0]; Status='Allowed'}
'@)
        [IO.File]::WriteAllText((Join-Path $data 'station-processes.json'),
            (@{supervisor_pid=$process.Id; web_pid=200; web_port=9191; state='running'} | ConvertTo-Json))
        Check-DeckLabFirewall $process
        if (Test-Path -LiteralPath $observed) { throw 'Unmanaged installation checked the firewall' }
        [IO.File]::WriteAllText($profilePath, '{}')
        [IO.File]::WriteAllText($settings, '{"environment":{"HTTPS_PORT":"0"}}')
        Check-DeckLabFirewall $process
        if (Test-Path -LiteralPath $observed) { throw 'Disabled HTTPS checked the firewall' }
        [IO.File]::WriteAllText($settings, '{"environment":{"HTTPS_PORT":"9443"}}')
        $process | Add-Member -Force -MemberType ScriptMethod -Name WaitForExit -Value {
            param([int]$milliseconds)
            if (++$state.calls -gt 1 -or $milliseconds -ne 1000) { throw 'Unexpected setup wait' }
            [IO.File]::WriteAllText($settings, '{"environment":{"HTTPS_PORT":"9443","AUTH_TOKEN":"fixture"}}')
            [IO.File]::SetLastWriteTimeUtc($settings, [DateTime]::UtcNow.AddSeconds(2))
            return $false
        }
        Check-DeckLabFirewall $process
        if ($state.calls -ne 1 -or [IO.File]::ReadAllText($observed) -ne '9443') {
            throw 'Did not wait for setup and check only the configured HTTPS listener'
        }
        # A tray supervisor never listens itself. Wait for its own split
        # receipt instead of checking the prior run or the supervisor PID.
        $receipt = Join-Path $data 'station-processes.json'
        $ready = [IO.File]::ReadAllText($receipt)
        [IO.File]::Delete($observed)
        [IO.File]::WriteAllText($receipt, '{"supervisor_pid":-1,"web_pid":201,"web_port":9191,"state":"running"}')
        $checkedOwners.Clear()
        function Start-Sleep {
            if (++$state.polls -gt 1) { throw 'Receipt was not recognized.' }
            [IO.File]::WriteAllText($receipt, $ready)
        }
        Check-DeckLabFirewall $process -RequireSupervisor
        if ($state.polls -ne 1 -or ($checkedOwners -join ',') -ne '200' -or
            [IO.File]::ReadAllText($observed) -ne '9443') {
            throw 'Tray firewall check did not wait for the matching Web process.'
        }
    } finally {
        foreach ($name in $before.Keys) { [Environment]::SetEnvironmentVariable($name, $before[$name]) }
        $process.Dispose()
        if (Test-Path -LiteralPath $root) { Remove-Item -Recurse -Force -LiteralPath $root }
    }
}
Write-Output 'Windows LAN firewall rule checks passed'
