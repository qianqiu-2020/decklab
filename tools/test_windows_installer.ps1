#Requires -Version 5.1
# Run on a clean Windows builder. Protocol checks use an isolated demo and loopback desktop peers.
param([switch]$Station, [string]$ReceiptPath, [string]$PreviousSetup,
    [string]$BundleDirectory, [switch]$PreflightOnly, [string]$BuildPython, [switch]$SkipRetirementFixture,
    [switch]$SkipShortcutFixture, [switch]$CheckRollback, [string]$OppositeSetup)
$ErrorActionPreference = 'Stop'
if ($env:OS -ne 'Windows_NT') { throw 'Run this test on Windows.' }
if ($PreviousSetup -and $Station) { throw 'PreviousSetup needs a complete Windows installer.' }
if (($CheckRollback -or $OppositeSetup -or $SkipShortcutFixture) -and !$PreviousSetup) {
    throw 'The upgrade checks need a complete previous installer.'
}
$key = 'HKCU:\Software\Microsoft\Windows\CurrentVersion\Uninstall\{51AB737C-BCEF-4C09-98EE-47ACD6A2CBBA}_is1'
if (Test-Path $key) { throw 'Use a clean test account; an existing decklab installation is registered.' }
$root = (Resolve-Path (Join-Path $PSScriptRoot '..')).Path
$versionSource = Get-Content -LiteralPath (Join-Path $root 'tools\release_inputs\version.py') -Raw
if ($versionSource -notmatch "__version__\s*=\s*'([0-9]+\.[0-9]+\.[0-9]+)'") { throw 'Version missing.' }
$version = $Matches[1]
$previousVersion = $version
if ($PreviousSetup) {
    $PreviousSetup = (Resolve-Path -LiteralPath $PreviousSetup).Path
    if ((Split-Path -Leaf $PreviousSetup) -notmatch '^decklab-(\d+\.\d+\.\d+)-windows-x64-setup\.exe$' -or
        [version]$Matches[1] -ge [version]$version) { throw 'Pass a versioned installer for an earlier complete Windows release.' }
    $previousVersion = $Matches[1]
    if ($OppositeSetup) {
        $OppositeSetup = (Resolve-Path -LiteralPath $OppositeSetup).Path
        if ((Split-Path -Leaf $OppositeSetup) -cne (Split-Path -Leaf $PreviousSetup) -or
            (Get-FileHash -LiteralPath $OppositeSetup).Hash -eq (Get-FileHash -LiteralPath $PreviousSetup).Hash) {
            throw 'Provide the opposite edition of the same previous release.'
        }
    }
}
$desktopLink = Join-Path ([Environment]::GetFolderPath('DesktopDirectory')) 'DeckLab.lnk'
if (Test-Path -LiteralPath $desktopLink) { throw 'Use a clean test account; a DeckLab desktop shortcut already exists.' }
$startupLink = Join-Path ([Environment]::GetFolderPath('Startup')) 'DeckLab Tray.lnk'
if (Test-Path -LiteralPath $startupLink) { throw 'Use a clean test account; a DeckLab startup shortcut already exists.' }
# Installed content verification reads the gateway's linked modules with `go version -m`.
if (-not (Get-Command go.exe -CommandType Application -ErrorAction SilentlyContinue)) {
    throw 'Add the Go toolchain to PATH; installed content verification runs go version -m on the MCP gateway.'
}
$python = if ($BuildPython) { (Resolve-Path -LiteralPath $BuildPython).Path }
          elseif (Get-Command py.exe -CommandType Application -ErrorAction SilentlyContinue) { & py.exe -3.12 -c 'import sys; print(sys.executable)' }
          else { (Get-Command python.exe -CommandType Application | Select-Object -First 1).Source }
if (-not $python -or -not (Test-Path -LiteralPath $python -PathType Leaf)) { throw 'A build interpreter is required for installer acceptance.' }
if (!$Station) {
    if (-not (Get-Command openssl.exe -CommandType Application -ErrorAction SilentlyContinue)) {
        throw 'The independent HTTPS proxy requires OpenSSL on the test host.'
    }
}
if ($PreflightOnly) { return }
# Keep elapsed times out of the receipt and the success stream of Test-RunningUpgrade.
$installerStep = [Diagnostics.Stopwatch]::StartNew()
function Write-InstallerTiming([string]$Phase) {
    $ms = $installerStep.ElapsedMilliseconds
    $installerStep.Restart()
    Write-Host "CI_TIME installer $Phase $ms ms"
}

# CI runs this source-only fixture once alongside both installer profiles.
if (-not $SkipRetirementFixture) { & (Join-Path $PSScriptRoot 'test_windows_retirement.ps1') }

$prefix = if ($Station) { "decklab-$version-station" } else { "decklab-$version" }
$setup = Join-Path $root "dist\$prefix-windows-x64-setup.exe"
$target = Join-Path $env:TEMP ('decklab installer test ' + [guid]::NewGuid().ToString('N'))
$uninstaller = Join-Path $target 'unins000.exe'
function Run-Setup([string[]]$Options, [string]$Installer = $setup) {
    $process = Start-Process -FilePath $Installer -ArgumentList $Options -Wait -PassThru
    if ($process.ExitCode -ne 0) { throw "Setup failed: $($process.ExitCode)" }
}

function Confirm-InstalledBundle([string]$ExpectedManifest) {
    $manifest = Join-Path $target 'bundle-manifest.json'
    if ((Get-FileHash -LiteralPath $manifest).Hash -ne $ExpectedManifest) { throw 'Installed inventory changed.' }
    & $python -I -c 'import sys; sys.path.insert(0, sys.argv[1]); from tools.bundle_manifest import verify; verify(sys.argv[2], installed=True)' $root $target
    if ($LASTEXITCODE) { throw 'Installed files changed.' }
}

function Test-EditionConflict {
    $inventory = (Get-FileHash -LiteralPath (Join-Path $target 'bundle-manifest.json')).Hash
    $digest = (Get-FileHash -LiteralPath $OppositeSetup).Hash.ToLowerInvariant()
    $log = Join-Path $target 'data\edition-conflict.log'
    $options = @('/VERYSILENT', '/SUPPRESSMSGBOXES', '/NORESTART', '/SP-', '/MERGETASKS=!usbdriver',
        '/LANG=english', ('/DIR="' + $target + '"'), ('/LOG="' + $log + '"'))
    $process = Start-Process -FilePath $OppositeSetup -ArgumentList $options -Wait -PassThru
    if ($process.ExitCode -eq 0 -or
        !(Select-String -LiteralPath $log -SimpleMatch 'edition conflicts with this installer' -Quiet) -or
        (Get-FileHash -LiteralPath $OppositeSetup).Hash -ne $digest) {
        throw 'The previous installation did not reject the opposite edition as expected.'
    }
    Confirm-InstalledBundle $inventory
    return @{setup_sha256 = $digest; exit_code = $process.ExitCode; files_preserved = $true}
}

function Test-RunningUpgrade([string]$BeforeVersion = $version) {
    $startupEnabled = Test-Path -LiteralPath $startupLink
    $hostExe = Join-Path $target 'decklab.exe'
    $trayExe = Join-Path $target 'decklab-tray.exe'
    $gatewayExe = Join-Path $target 'decklab-mcp-gateway.exe'
    $stationReceipt = Join-Path $target 'data\station-processes.json'
    if ($CheckRollback) {
        $originalInventory = (Get-FileHash -LiteralPath (Join-Path $target 'bundle-manifest.json')).Hash
    }
    Add-Type -Path (Join-Path $root 'packaging\windows-process-launch.cs')
    $listener = [Net.Sockets.TcpListener]::new([Net.IPAddress]::Loopback, 0)
    $listener.Start()
    try { $port = $listener.LocalEndpoint.Port }
    finally { $listener.Stop() }
    $stationUrl = "http://127.0.0.1:$port"
    $ownerPassword = 'installed Windows fixture password'
    $ownerHeaders = @{Authorization = "Bearer $ownerPassword"}
    $expectedBind = '127.0.0.1'
    function Stop-RunningHost([Diagnostics.Process]$Supervisor) {
        $info = [Diagnostics.ProcessStartInfo]::new($hostExe, 'station-stop')
        $info.WorkingDirectory = $target
        $info.UseShellExecute = $false
        $info.CreateNoWindow = $true
        $stop = [Diagnostics.Process]::Start($info)
        try {
            if (!$stop.WaitForExit(55000)) { throw 'The station-stop command timed out.' }
            if ($stop.ExitCode -ne 0) { throw "The station-stop command failed with exit code $($stop.ExitCode)." }
            if (!$Supervisor.WaitForExit(30000)) { throw 'The supervisor remained active after station-stop.' }
            $final = Get-Content -LiteralPath $stationReceipt -Raw | ConvertFrom-Json
            if ($final.state -ne 'stopped' -or $final.supervisor_pid -ne $Supervisor.Id -or $final.shutdown_result -ne 'accepted') {
                throw 'The stopped station did not confirm the expected supervisor shutdown.'
            }
        } finally {
            $stop.Dispose()
        }
    }
    function Get-RunningHost([int]$PreviousPid, [string]$ExpectedVersion, [switch]$RequireTray) {
        for ($i = 0; $i -lt 60; $i++) {
            if ($PreviousPid -eq 0 -and $hostProcess.HasExited) {
                throw 'The first DeckLab process exited before setup completed.'
            }
            $health = $null
            $station = $null
            try {
                $health = Invoke-RestMethod "$stationUrl/healthz" -Headers $ownerHeaders -TimeoutSec 1
                $station = Get-Content -LiteralPath $stationReceipt -Raw | ConvertFrom-Json
            } catch {
                if ($PreviousPid -eq 0 -and [int]$_.Exception.Response.StatusCode -eq 428) {
                    $station = Get-Content -LiteralPath $stationReceipt -Raw | ConvertFrom-Json
                    if ($station.state -ne 'running') {
                        Start-Sleep -Milliseconds 500
                        continue
                    }
                    $setupPage = Invoke-WebRequest "$stationUrl/" -UseBasicParsing -TimeoutSec 5
                    $setupUri = $setupPage.BaseResponse.ResponseUri
                    if (!$setupUri) { $setupUri = $setupPage.BaseResponse.RequestMessage.RequestUri }
                    if ($setupUri.AbsolutePath -ne '/setup') { throw 'First launch did not present setup.' }
                    $null = Invoke-WebRequest "$stationUrl/setup" -UseBasicParsing -Method Post -TimeoutSec 5 `
                        -Headers @{Origin = $stationUrl} -ContentType 'application/x-www-form-urlencoded' `
                        -Body @{password = $ownerPassword; confirm = $ownerPassword}
                }
            }
            if ($health.version -eq $ExpectedVersion -and $station.state -eq 'running' -and $station.web_port -eq $port -and
                $station.bind -eq $expectedBind -and $station.web_pid -eq $health.pid -and
                $station.supervisor_pid -gt 0 -and $station.supervisor_pid -ne $PreviousPid) {
                $running = Get-Process -Id $station.supervisor_pid -ErrorAction SilentlyContinue
                $workers = @($station.web_pid, $station.backend_pid, $station.agent_pid)
                if ($running -and (Same-FilePath $running.Path $hostExe)) {
                    $launch = [DeckLab.Setup.ProcessLaunch]::Read($running)
                    if ($RequireTray -and $launch.CommandLine -notmatch "\sstation\s+--tray\s+--bind\s+127\.0\.0\.1\s+--port\s+$port\s+--no-browser\s*$") {
                        throw 'The tray host did not preserve the launch address, port and no-browser setting.'
                    }
                    $children = @(Get-Process -Name decklab -ErrorAction SilentlyContinue |
                        Where-Object {
                            $_.Id -in $workers -and (Same-FilePath $_.Path $hostExe) -and
                            ([DeckLab.Setup.ProcessLaunch]::Read($_)).ParentProcessId -eq $station.supervisor_pid
                        })
                    if ($launch.CommandLine -match '(?:^|\s)--no-browser(?:\s|$)' -and $children.Count -eq 3) {
                        return $station
                    }
                }
            }
            Start-Sleep -Milliseconds 500
        }
        throw "DeckLab did not start with its previous port and browser option on port $port."
    }

    $proxyDir = Join-Path $env:TEMP ('decklab-https-test-' + [guid]::NewGuid().ToString('N'))
    $tlsHelper = Join-Path $root 'tools\test_windows_upgrade_https.py'
    $stationCa = Join-Path $target 'data\web-tls\issuer.pem'
    $webSettings = Join-Path $target 'data\web-settings.json'
    $previousPassword = $env:DECKLAB_TEST_HTTPS_PASSWORD
    $proxy = $null
    try {
        if (Test-Path -LiteralPath $webSettings) { throw 'Running upgrade requires a fresh fixture configuration.' }
        New-Item -ItemType Directory -Path $proxyDir | Out-Null
        $proxyError = Join-Path $proxyDir 'proxy-errors.log'
        $proxy = Start-Process -FilePath $python -ArgumentList ('"' + $tlsHelper + '"'), ('"' + $proxyDir + '"'), ('"' + $stationCa + '"') `
            -RedirectStandardError $proxyError -PassThru -WindowStyle Hidden
        $portFile = Join-Path $proxyDir 'listening-port'
        for ($i = 0; $i -lt 60 -and !(Test-Path -LiteralPath $portFile); $i++) {
            if ($proxy.HasExited) {
                $detail = (Get-Content -LiteralPath $proxyError -Tail 12) -join [Environment]::NewLine
                throw "The independent HTTPS proxy exited during startup ($($proxy.ExitCode)). $detail"
            }
            Start-Sleep -Milliseconds 250
        }
        $httpsPort = [IO.File]::ReadAllText($portFile).Trim()
        $https = @{HTTPS_PORT = $httpsPort; HTTPS_CERT_MODE = 'self-signed'}
        if ([version]$BeforeVersion -ge [version]'1.19.169') {
            $https.HTTPS_LISTEN_ADDRESSES = '127.0.0.1'
        }
        @{version = 1; environment = $https} |
            ConvertTo-Json -Depth 4 | Set-Content -LiteralPath $webSettings -Encoding ASCII
        $env:DECKLAB_TEST_HTTPS_PASSWORD = $ownerPassword

        function Test-Https([string]$ExpectedVersion, [int]$WebPid) {
            if ($proxy.HasExited) { throw 'The independent HTTPS proxy stopped during the installer test.' }
            & $python $tlsHelper $proxyDir $stationCa --check $ExpectedVersion $WebPid | Write-Host
            if ($LASTEXITCODE -ne 0) { throw 'A trusted HTTPS endpoint did not reach the expected DeckLab host.' }
        }

        $hostProcess = Start-Process -FilePath $hostExe -WorkingDirectory $target -PassThru `
            -ArgumentList '--bind', '127.0.0.1', '--port', $port, '--no-browser'
        $before = Get-RunningHost 0 $BeforeVersion
        if ($before.supervisor_pid -ne $hostProcess.Id) { throw 'The running installation was not the test host.' }
        if ($https.ContainsKey('HTTPS_LISTEN_ADDRESSES')) {
            # First-time administrator setup requires loopback. Once configured,
            # verify that the saved LAN bind overrides the command line on restart.
            Stop-RunningHost $hostProcess
            $expectedBind = '0.0.0.0'
            $configuration = Get-Content -LiteralPath $webSettings -Encoding UTF8 -Raw | ConvertFrom-Json
            $configuration.environment | Add-Member -NotePropertyName BIND -NotePropertyValue $expectedBind -Force
            [IO.File]::WriteAllText($webSettings, ($configuration | ConvertTo-Json -Depth 20), [Text.UTF8Encoding]::new($false))
            $hasTray = Test-Path -LiteralPath $trayExe -PathType Leaf
            $entry = if ($hasTray) { $trayExe } else { $hostExe }
            $launcher = Start-Process -FilePath $entry -WorkingDirectory $target -PassThru `
                -ArgumentList '--bind', '127.0.0.1', '--port', $port, '--no-browser'
            $before = Get-RunningHost $before.supervisor_pid $BeforeVersion -RequireTray:$hasTray
            if ($hasTray) {
                if (!$launcher.WaitForExit(10000) -or $launcher.ExitCode -ne 0) {
                    throw 'GUI launcher did not hand over to the supervisor.'
                }
                $hostProcess = Get-Process -Id $before.supervisor_pid
            } else { $hostProcess = $launcher }
            if ($before.supervisor_pid -ne $hostProcess.Id) { throw 'The saved LAN bind was not applied to the prior host.' }
        }
        Test-Https $BeforeVersion $before.web_pid
        $tlsConfigHash = (Get-FileHash -LiteralPath $webSettings).Hash
        $caHash = (Get-FileHash -LiteralPath $stationCa).Hash
        $access = Invoke-RestMethod "$stationUrl/api/access" -Headers $ownerHeaders -TimeoutSec 20
        if (!$access.admin_signed_in -or !$access.managed_auth -or !$access.mcp_enabled) {
            throw 'The running installation did not require administrator authentication or start its MCP gateway.'
        }
        try {
            $null = Invoke-RestMethod "$stationUrl/api/access" -TimeoutSec 5
            throw 'Loopback obtained access without a credential.'
        } catch {
            if ([int]$_.Exception.Response.StatusCode -ne 401) { throw }
        }
        $log = Join-Path $target 'data\running-upgrade.log'
        $options = @('/VERYSILENT', '/SUPPRESSMSGBOXES', '/NORESTART', '/SP-', '/DECKLABUPDATE=1',
            '/LOGCLOSEAPPLICATIONS', '/MERGETASKS=!usbdriver', '/LANG=english', ('/DIR="' + $target + '"'), ('/LOG="' + $log + '"'))
        Write-InstallerTiming host-and-https
        # Only wait for Setup. Its restarted DeckLab process must stay running.
        $installer = Start-Process -FilePath $setup -ArgumentList $options -PassThru
        if (!$installer.WaitForExit(90000)) {
            Stop-Process -InputObject $installer -ErrorAction SilentlyContinue
            throw 'Automatic upgrade did not finish.'
        }
        if ($installer.ExitCode -ne 0) {
            Get-Content -LiteralPath $log -Tail 20 | Write-Host
            throw "Automatic upgrade failed: $($installer.ExitCode)"
        }
        Write-InstallerTiming live-upgrade
        $after = Get-RunningHost $before.supervisor_pid $version -RequireTray
        Test-Https $version $after.web_pid
        if ((Get-FileHash -LiteralPath $webSettings).Hash -ne $tlsConfigHash -or
            (Get-FileHash -LiteralPath $stationCa).Hash -ne $caHash) {
            throw 'The saved HTTPS configuration or local issuer changed during upgrade.'
        }
        if (!$hostProcess.HasExited) { throw 'The previous DeckLab host is still running.' }
        if ($after.run_id -eq $before.run_id) { throw 'The installer did not start a new station run.' }
        if (!(Select-String -LiteralPath $log -Pattern 'Previous DeckLab station and its workers stopped\.' -Quiet)) {
            throw 'The installer did not confirm the local station stopped before replacing files.'
        }
        if (Select-String -LiteralPath $log -Pattern 'RestartManager found an application using one of our files: decklab-mcp-gateway\.exe\s*$' -Quiet) {
            throw 'Restart Manager registered a gateway worker instead of letting the DeckLab host close it.'
        }
        if ((Get-Content -LiteralPath $sentinel -Raw).Trim() -ne 'logs and configuration must survive') {
            throw 'Automatic upgrade changed the runtime data.'
        }
        Write-Host "Automatic upgrade restarted the local station on port $port with --no-browser and retained runtime data."

        # Match an existing LAN launcher with explicit HTTPS addresses and no
        # saved HTTP bind. Both HTTPS routes must survive a cold restart.
        Write-InstallerTiming upgraded-https
        Stop-RunningHost (Get-Process -Id $after.supervisor_pid)
        $configuration = Get-Content -LiteralPath $webSettings -Raw | ConvertFrom-Json
        $configuration.environment.PSObject.Properties.Remove('BIND')
        $configuration.environment | Add-Member -NotePropertyName HTTPS_LISTEN_ADDRESSES -NotePropertyValue '127.0.0.1' -Force
        [IO.File]::WriteAllText($webSettings, ($configuration | ConvertTo-Json -Depth 20), [Text.UTF8Encoding]::new($false))
        $expectedBind = '0.0.0.0'
        $restartError = Join-Path $proxyDir 'lan-restart-error.log'
        $restarted = Start-Process -FilePath $hostExe -WorkingDirectory $target -PassThru `
            -ArgumentList '--bind', $expectedBind, '--port', $port, '--no-browser' `
            -RedirectStandardError $restartError
        try {
            $running = Get-RunningHost $after.supervisor_pid $version
        } catch {
            Get-Content -LiteralPath $restartError -Tail 16 | Write-Host
            throw
        }
        if ($running.supervisor_pid -ne $restarted.Id) { throw 'The restarted LAN fixture was not the running station.' }
        Test-Https $version $running.web_pid
        if ((Get-FileHash -LiteralPath $stationCa).Hash -ne $caHash) { throw 'The issuer changed during the LAN restart.' }
        Stop-RunningHost $restarted
        if ((Test-Path -LiteralPath $startupLink) -ne $startupEnabled) {
            throw 'Automatic upgrade changed the previous user startup preference.'
        }
        $runtimeReport = & $python (Join-Path $root 'tools/check_native_install.py') $target
        if ($LASTEXITCODE -ne 0) { throw 'Previous Python runtime remained in the upgraded installation.' }
        $result = @{
            previous_version = $BeforeVersion; version = $version
            startup_preference_preserved = $true
            https_same_port_before_and_after = $true; saved_tls_configuration_retained = $true
            verified_direct_and_proxy = $true; explicit_https_listen_address = $https.ContainsKey('HTTPS_LISTEN_ADDRESSES')
            https_restart_with_launch_bind = $true
            python_inventory = ($runtimeReport | ConvertFrom-Json)
        }
        Write-InstallerTiming restart-and-inventory
        # Keep this upgrade's data, issuer and independent proxy for the reverse trip.
        if ($CheckRollback) {
            Confirm-InstalledBundle (Get-FileHash -LiteralPath (Join-Path $bundle 'bundle-manifest.json')).Hash
            $settingsHash = (Get-FileHash -LiteralPath $webSettings).Hash
            if ((Get-FileHash -LiteralPath $PreviousSetup).Hash -ne $previousHash) { throw 'Baseline changed.' }
            Run-Setup -Installer $PreviousSetup -Options $baselineOptions
            Write-InstallerTiming rollback-install
            Confirm-InstalledBundle $originalInventory
            if ((Get-FileHash -LiteralPath $stationCa).Hash -ne $caHash -or
                (Get-FileHash -LiteralPath $webSettings).Hash -ne $settingsHash -or
                (Get-Content -LiteralPath $sentinel -Raw).Trim() -ne 'logs and configuration must survive') {
                throw 'Rollback changed the saved installation data.'
            }
            $restored = Start-Process -FilePath $hostExe -WorkingDirectory $target -PassThru -ArgumentList @(
                '--bind', $expectedBind, '--port', $port, '--no-browser')
            $back = Get-RunningHost $running.supervisor_pid $BeforeVersion
            if ($back.supervisor_pid -ne $restored.Id) { throw 'The previous host did not restart.' }
            Test-Https $BeforeVersion $back.web_pid
            $access = Invoke-RestMethod "$stationUrl/api/access" -Headers $ownerHeaders -TimeoutSec 5
            $health = Invoke-RestMethod "$stationUrl/api/health" -Headers $ownerHeaders -TimeoutSec 5
            if (!$access.admin_signed_in -or !$access.managed_auth -or !$health.ok -or
                $health.version -cne $BeforeVersion -or $health.pid -ne $back.backend_pid) {
                throw 'Previous login or collector did not recover.'
            }
            Stop-RunningHost $restored
            Write-InstallerTiming rollback-checks
            $result.rollback = @{version = $BeforeVersion; verified_installed_files = $true
                saved_login_tls_and_data = $true; verified_direct_and_proxy = $true; collector_verified = $true}
        }
        return $result
    } finally {
        $env:DECKLAB_TEST_HTTPS_PASSWORD = $previousPassword
        # A running station can still own the redirected log and the data locks.
        $workers = @(Get-Process -Name decklab,decklab-mcp-gateway -ErrorAction SilentlyContinue |
            Where-Object { $_.Path -and ((Same-FilePath $_.Path $hostExe) -or (Same-FilePath $_.Path $gatewayExe)) })
        $workers | Stop-Process -Force -ErrorAction SilentlyContinue
        foreach ($worker in $workers) { $null = $worker.WaitForExit(5000) }
        if ($proxy -and !$proxy.HasExited) {
            New-Item -ItemType File -Path (Join-Path $proxyDir 'stop-proxy') -Force | Out-Null
            if (!$proxy.WaitForExit(5000)) { & taskkill.exe /PID $proxy.Id /T /F | Out-Null }
        }
        if (Test-Path -LiteralPath $proxyDir) { Remove-Item -LiteralPath $proxyDir -Recurse -Force }
    }
}

$bundle = if ($BundleDirectory) { (Resolve-Path -LiteralPath $BundleDirectory).Path } else { Join-Path $root 'dist\decklab' }
$driverScript = Join-Path $bundle 'Install-decklab-USB-Driver.ps1'
$driverAvailable = $false
if (Test-Path -LiteralPath $driverScript) {
    $command = Join-Path $env:SystemRoot 'System32\WindowsPowerShell\v1.0\powershell.exe'
    $arguments = @('-NoProfile', '-NonInteractive', '-ExecutionPolicy', 'Bypass', '-File', ('"' + $driverScript + '"'), '-DetectOnly')
    $probe = Start-Process -FilePath $command -ArgumentList $arguments -Wait -PassThru
    if ($probe.ExitCode -notin @(0, 1)) { throw "USB driver detection did not run: $($probe.ExitCode)" }
    $driverAvailable = $probe.ExitCode -eq 0

    $syntax = [System.Management.Automation.Language.Parser]::ParseFile($driverScript, [ref]$null, [ref]$null)
    $detector = $syntax.Find({
        param($node)
        $node -is [System.Management.Automation.Language.FunctionDefinitionAst] -and $node.Name -eq 'Test-InstalledFlashDriver'
    }, $false)
    . ([scriptblock]::Create($detector.Extent.Text))
    $fixtureStore = Join-Path $env:TEMP ('decklab driver store ' + [guid]::NewGuid().ToString('N'))
    $fixturePackage = Join-Path $fixtureStore 'spacemit_usb.inf_amd64_fixture'
    $fixtureInf = Join-Path $fixturePackage 'spacemit_usb.inf'
    New-Item -ItemType Directory -Path $fixturePackage -Force | Out-Null
    try {
        if (Test-InstalledFlashDriver $fixtureStore) { throw 'An empty driver store matched.' }
        $driver = Get-Content -LiteralPath (Join-Path $bundle 'usb-driver\spacemit_usb.inf') -Raw
        $olderDriver = $driver -replace '(?m)^DriverVer[^\r\n]*', 'DriverVer = 01/01/2025,3.0.0.0'
        Set-Content -LiteralPath $fixtureInf -Value $olderDriver -Encoding ASCII
        if (-not (Test-InstalledFlashDriver $fixtureStore)) { throw 'An older compatible driver was not detected.' }
        Set-Content -LiteralPath $fixtureInf -Value ($olderDriver -replace 'PID_1001', 'PID_FFFF') -Encoding ASCII
        if (Test-InstalledFlashDriver $fixtureStore) { throw 'A driver missing a bootloader ID matched.' }
        Set-Content -LiteralPath $fixtureInf -Value ($olderDriver -replace 'AddService\s*=\s*WinUSB,', 'AddService = Other,') -Encoding ASCII
        if (Test-InstalledFlashDriver $fixtureStore) { throw 'A driver without the WinUSB service matched.' }
        Write-Host 'USB driver detection passed for empty, compatible older, partial and wrong-service stores.'
    } finally {
        Remove-Item -LiteralPath $fixtureStore -Recurse -Force
    }
}

try {
    # Simulate an existing unregistered portable directory, including user data.
    New-Item -ItemType Directory -Path $target | Out-Null
    Get-ChildItem -LiteralPath $bundle | Where-Object { $_.Name -ne 'data' } | ForEach-Object {
        Copy-Item -LiteralPath $_.FullName -Destination $target -Recurse
    }
    $retiredFiles = @()
    if (Test-Path -LiteralPath (Join-Path $bundle '_internal/terminal-worker/decklab-terminal-worker.exe')) {
        # Simulate files owned by an earlier installation without running its tools.
        $oldManifest = Join-Path $target 'bundle-manifest.json'
        $old = Get-Content -LiteralPath $oldManifest -Raw | ConvertFrom-Json
        foreach ($name in @($old.files.PSObject.Properties.Name)) {
            if ($name.StartsWith('_internal/terminal-worker/')) { $old.files.PSObject.Properties.Remove($name) }
        }
        Remove-Item -LiteralPath (Join-Path $target '_internal/terminal-worker') -Recurse
        $retiredFiles = @('_internal/runtime/node.exe', '_internal/runtime/LICENSE', '_internal/runtime/source.json',
                          '_internal/decklab_core/terminal_worker.js', '_internal/decklab_core/terminal_snapshot.js',
                          '_internal/client-downloads.json', '_internal/decklabctl.py',
                          '_internal/decklab_core/ramboot-root.sh', '_internal/decklab_core/ramboot-buildroot-init.sh')
        foreach ($name in $retiredFiles) {
            $path = Join-Path $target $name
            [void][IO.Directory]::CreateDirectory((Split-Path -Parent $path))
            Set-Content -LiteralPath $path -Value 'previous package file for installer verification' -Encoding ASCII
            $old.files | Add-Member -NotePropertyName $name -NotePropertyValue @{
                size=(Get-Item -LiteralPath $path).Length; sha256=(Get-FileHash -LiteralPath $path).Hash.ToLowerInvariant()
            }
        }
        $old | ConvertTo-Json -Depth 8 | Set-Content -LiteralPath $oldManifest -Encoding UTF8
    }
    $retiredHost = Join-Path $target 'seriald.exe'
    Move-Item -LiteralPath (Join-Path $target 'decklab.exe') -Destination $retiredHost
    New-Item -ItemType Directory -Path (Join-Path $target 'data') | Out-Null
    $sentinel = Join-Path $target 'data\preserve-me.txt'
    Set-Content -LiteralPath $sentinel -Value 'logs and configuration must survive' -Encoding ASCII
    $installLog = Join-Path $target 'data\install.log'
    $tasks = if ($driverAvailable) { 'desktopicon,usbdriver' } else { 'desktopicon' }
    Write-InstallerTiming fixtures
    Run-Setup -Options @('/VERYSILENT', '/SUPPRESSMSGBOXES', '/NORESTART', '/LANG=english', "/TASKS=$tasks", "/DIR=`"$target`"", "/LOG=`"$installLog`"")
    Write-InstallerTiming first-install
    if (Test-Path -LiteralPath $startupLink) { throw 'First install enabled startup without a request.' }
    if (Test-Path -LiteralPath $retiredHost) { throw 'Legacy host executable remained after the rename upgrade.' }
    foreach ($name in $retiredFiles) {
        if (Test-Path -LiteralPath (Join-Path $target $name)) { throw ('Previous package file was not retired: ' + $name) }
    }
    $installResult = Get-Content -LiteralPath $installLog -Raw
    if ($driverAvailable -and $installResult -notmatch 'Compatible USB flashing driver detected; skipping driver task\.') {
        throw 'Setup did not skip the driver task when the Windows driver was already installed.'
    }
    $languageFile = Join-Path $target 'data\ui-language.txt'
    if ((Get-Content -LiteralPath $languageFile -Raw).Trim() -ne 'en') { throw 'Installer did not save the English UI default.' }
    if (-not (Test-Path -LiteralPath $uninstaller)) { throw 'Uninstaller missing.' }
    $programFile = Join-Path $target 'README.md'
    Set-Content -LiteralPath $programFile -Value 'old program file' -Encoding ASCII
    # No /DIR: the second install must remember the directory from the first one.
    $registered = Get-ItemProperty -LiteralPath $key
    if (!$registered.InstallLocation -or $registered.InstallLocation.TrimEnd('\') -ne $target -or
        ($registered.'Inno Setup: App Path' -and $registered.'Inno Setup: App Path'.TrimEnd('\') -ne $target) -or
        ((Get-Item -LiteralPath $target -Force).Attributes -band [IO.FileAttributes]::ReparsePoint)) {
        throw 'Refusing automatic directory selection outside the temporary installation.'
    }
    Run-Setup -Options @('/VERYSILENT', '/SUPPRESSMSGBOXES', '/NORESTART', '/LANG=chinesesimplified', '/MERGETASKS=autostart')
    if ((Get-Content -LiteralPath $languageFile -Raw).Trim() -ne 'en') { throw 'Upgrade reset the existing UI language.' }
    if ((Get-ItemProperty $key).InstallLocation.TrimEnd('\') -ne $target) { throw 'Upgrade forgot the installation directory.' }
    if ((Get-Content -LiteralPath $sentinel -Raw).Trim() -ne 'logs and configuration must survive') { throw 'Upgrade damaged runtime data.' }
    $sourceReadme = Join-Path $bundle 'README.md'
    if ((Get-FileHash -LiteralPath $programFile).Hash -ne (Get-FileHash -LiteralPath $sourceReadme).Hash) { throw 'Upgrade did not replace old program files.' }
    Write-InstallerTiming reinstall
    & (Join-Path $target 'decklab.exe') --help | Out-Null
    if ($LASTEXITCODE -ne 0) { throw 'Installed host launcher failed.' }
    & (Join-Path $target 'platform-tools\adb.exe') version
    if ($LASTEXITCODE -ne 0) { throw 'Installed ADB failed to start.' }
    & (Join-Path $target 'platform-tools\fastboot.exe') --version
    if ($LASTEXITCODE -ne 0) { throw 'Installed Fastboot failed to start.' }
    foreach ($name in @('decklab-tray.exe', 'Start-decklab.cmd', 'Start-decklab-LAN-Open.cmd', 'Start-decklab-LAN.cmd')) {
        if (-not (Test-Path -LiteralPath (Join-Path $target $name))) { throw "Missing launcher: $name" }
    }
    $iconName = (Get-Content -LiteralPath (Join-Path $target 'app-icon-name.txt') -Raw).Trim()
    $iconPath = Join-Path $target $iconName
    $sourceIcon = Join-Path $root 'packaging\decklab.ico'
    if ((Get-FileHash -LiteralPath $iconPath).Hash -ne (Get-FileHash -LiteralPath $sourceIcon).Hash) { throw 'Installed shortcut icon is wrong.' }
    $shell = New-Object -ComObject WScript.Shell
    $files = New-Object -ComObject Scripting.FileSystemObject
    function Same-FilePath([string]$Actual, [string]$Expected) {
        if (-not $files.FileExists($Actual) -or -not $files.FileExists($Expected)) { return $false }
        return $files.GetFile($Actual).ShortPath -eq $files.GetFile($Expected).ShortPath
    }
    $group = Join-Path ([Environment]::GetFolderPath('Programs')) 'DeckLab'
    $shortcutFiles = @(Get-ChildItem -LiteralPath $group -Filter '*.lnk')
    $launchLinks = @($shortcutFiles | ForEach-Object {
        # Inspect identical bytes under an ASCII filename: WScript on some
        # Windows locales silently treats Unicode link names as new links.
        $inspectionPath = Join-Path $env:TEMP ('decklab-shortcut-' + [guid]::NewGuid().ToString('N') + '.lnk')
        Copy-Item -LiteralPath $_.FullName -Destination $inspectionPath
        try { $shortcut = $shell.CreateShortcut($inspectionPath) }
        finally { Remove-Item -LiteralPath $inspectionPath }
        Write-Host "Shortcut $($_.Name): target=$($shortcut.TargetPath); args=$($shortcut.Arguments); icon=$($shortcut.IconLocation)"
        if ($shortcut.TargetPath -like '*Start-decklab*.cmd' -or $shortcut.TargetPath -like '*decklab-tray.exe') { $shortcut }
    })
    if ($launchLinks.Count -ne 1 -or !(Same-FilePath $launchLinks[0].TargetPath "$target\decklab-tray.exe") -or
        $launchLinks[0].Arguments) {
        throw "Expected one start-menu shortcut to the tray launcher in $group."
    }
    if (-not (Test-Path -LiteralPath $desktopLink)) { throw 'Desktop shortcut is missing.' }
    $desktopShortcut = $shell.CreateShortcut($desktopLink)
    if (!(Same-FilePath $desktopShortcut.TargetPath "$target\decklab-tray.exe") -or $desktopShortcut.Arguments) {
        throw "Desktop shortcut must start the tray launcher. Found: $($desktopShortcut.TargetPath)"
    }
    $launchLinks += $desktopShortcut
    $startupShortcut = $shell.CreateShortcut($startupLink)
    if (!(Same-FilePath $startupShortcut.TargetPath "$target\decklab-tray.exe") -or $startupShortcut.Arguments -ne '--no-browser') {
        throw 'The optional user startup shortcut must open the tray without a browser.'
    }
    $launchLinks += $startupShortcut
    foreach ($shortcut in $launchLinks) {
        if ($shortcut.IconLocation -notmatch '^(.*),0$' -or -not (Same-FilePath $Matches[1] $iconPath)) {
            throw "Shortcut still references a program/default icon: $($shortcut.IconLocation)"
        }
    }
    if (!$SkipShortcutFixture) {
        & (Join-Path $PSScriptRoot 'test_windows_shortcuts.ps1') -InstallDir $target -Reinstall {
            param($tasks)
            Run-Setup -Options @('/VERYSILENT', '/SUPPRESSMSGBOXES', '/NORESTART', '/LANG=english',
                ('/DIR="' + $target + '"'), "/MERGETASKS=$tasks")
        }
    }
    Write-InstallerTiming launchers-and-shortcuts
    $receipt = if ($Station) { 'windows-station-install-verification.json' } else { 'windows-install-verification.json' }
    $verification = if ($ReceiptPath) { $ReceiptPath } else { Join-Path (Join-Path $root 'dist') $receipt }
    $extra = @()
    if ($Station) {
        $extra = @('--station-desktop', (Join-Path $root "dist\decklab-$version-desktop-windows-amd64.zip"))
        $titanx = Join-Path $root "dist\decklab-$version-titanx-windows-amd64.zip"
        $layout = Get-Content -LiteralPath (Join-Path $bundle 'installation.json') -Raw | ConvertFrom-Json
        if ($layout.titanx_component) {
            if (-not (Test-Path -LiteralPath $titanx -PathType Leaf)) { throw 'TitanX component archive is missing.' }
            $extra += @('--station-titanx', $titanx)
        }
    }
    # Keep the verifier's traceback readable: a separate UTF-8 file instead of the console stream.
    $verifyErrors = Join-Path $env:TEMP ('decklab-install-verify-' + [guid]::NewGuid().ToString('N') + '.log')
    $verifyArguments = @((Join-Path $root 'tools\verify_windows_install.py'), $target, $setup, $bundle, $verification) + $extra |
        ForEach-Object { '"' + $_ + '"' }
    $previousEncoding = $env:PYTHONIOENCODING
    $env:PYTHONIOENCODING = 'utf-8'
    try {
        $verifier = Start-Process -FilePath $python -ArgumentList $verifyArguments -NoNewWindow -Wait -PassThru `
            -RedirectStandardError $verifyErrors
    } finally {
        $env:PYTHONIOENCODING = $previousEncoding
    }
    if ($verifier.ExitCode -ne 0) {
        $detail = (Get-Content -LiteralPath $verifyErrors -Tail 20 -Encoding UTF8) -join [Environment]::NewLine
        throw "Installed distribution content verification failed ($($verifier.ExitCode)). $detail"
    }
    Remove-Item -LiteralPath $verifyErrors -ErrorAction SilentlyContinue
    Write-InstallerTiming installed-content
    if (!$Station) {
        $previousHash = $null
        if ($PreviousSetup) {
            $editionPath = Join-Path $target '_internal\release-edition.txt'
            $expectedEdition = (Get-Content -LiteralPath $editionPath -Raw).Trim()
            $removed = Start-Process -FilePath $uninstaller -ArgumentList '/VERYSILENT','/SUPPRESSMSGBOXES','/NORESTART' -Wait -PassThru
            if ($removed.ExitCode -ne 0) { throw 'The candidate must uninstall before installing the prior baseline.' }
            if (!(Test-Path -LiteralPath $sentinel)) { throw 'The candidate uninstall removed user data.' }
            if (Test-Path -LiteralPath $desktopLink) { throw 'The candidate left a desktop shortcut.' }
            if (Test-Path -LiteralPath $startupLink) { throw 'The candidate left a startup shortcut.' }
            Write-InstallerTiming uninstall-candidate
            $previousHash = (Get-FileHash -LiteralPath $PreviousSetup).Hash.ToLowerInvariant()
            $baselineOptions = @('/VERYSILENT', '/SUPPRESSMSGBOXES', '/NORESTART',
                '/SP-', '/MERGETASKS=!usbdriver', '/LANG=english', ('/DIR="' + $target + '"'))
            Run-Setup -Installer $PreviousSetup -Options $baselineOptions
            if ((Get-Content -LiteralPath $editionPath -Raw).Trim() -ne $expectedEdition) {
                throw 'The prior Windows installer is from a different release channel.'
            }
            Write-InstallerTiming install-baseline
            if ($OppositeSetup) { $conflict = Test-EditionConflict }
        }
        $upgrade = Test-RunningUpgrade $previousVersion
        if ($OppositeSetup) { $upgrade.edition_conflict = $conflict }
        $upgrade.shortcut_migration_fixture = !$SkipShortcutFixture
        if ($previousHash) {
            if ((Get-FileHash -LiteralPath $PreviousSetup).Hash.ToLowerInvariant() -ne $previousHash) {
                throw 'The prior Windows installer changed during the test.'
            }
            $upgrade.previous_setup_sha256 = $previousHash
        }
        $record = Get-Content -LiteralPath $verification -Raw | ConvertFrom-Json
        $record | Add-Member -NotePropertyName running_upgrade -NotePropertyValue $upgrade
        $recordJson = $record | ConvertTo-Json -Depth 30
        [IO.File]::WriteAllText((Resolve-Path -LiteralPath $verification).Path, $recordJson + "`n", [Text.UTF8Encoding]::new($false))
    }
    Write-InstallerTiming upgrade-receipt
    $process = Start-Process -FilePath $uninstaller -ArgumentList '/VERYSILENT','/SUPPRESSMSGBOXES','/NORESTART' -Wait -PassThru
    if ($process.ExitCode -ne 0) { throw 'Uninstall failed.' }
    if (-not (Test-Path -LiteralPath $sentinel)) { throw 'Uninstall removed user data.' }
    if (Test-Path -LiteralPath $desktopLink) { throw 'Uninstall left the DeckLab desktop shortcut.' }
    if (Test-Path -LiteralPath $startupLink) { throw 'Uninstall left the DeckLab startup shortcut.' }
    Write-InstallerTiming final-uninstall
    Write-Host 'Installer migration, remembered upgrade directory, runtime preservation, shortcut icons and uninstall passed.'
} finally {
    if (Test-Path -LiteralPath $uninstaller) {
        Start-Process -FilePath $uninstaller -ArgumentList '/VERYSILENT','/SUPPRESSMSGBOXES','/NORESTART' -Wait | Out-Null
    }
    if (Test-Path -LiteralPath $target) { Remove-Item -LiteralPath $target -Recurse -Force }
}
