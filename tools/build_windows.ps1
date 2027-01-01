#Requires -Version 5.1
param([switch]$UseCurrentPython, [switch]$LocalFast, [switch]$FastCompression, [switch]$ValidateRuntime, [string]$DesktopWorker,
      [string]$FlashExecutor, [string]$FlashNotices, [string]$FlashLoaders,
      [string]$FlashDriver, [string]$FlashComponents, [string]$DesktopRuntime, [switch]$WithoutDesktop, [string]$NativeGateway,
      [string]$TerminalWorker, [string]$VisualRunner,
      [string]$LanFirewallTool, [string]$LanFirewallPolicy, [string]$TitanXTools,
      [string]$VisualCases, [string]$ReleaseBatch, [string]$VisualFixtures, [string]$StationDefaults, [string]$LegacyComponents, [string]$FastbootExamples,
      [string]$StationDockerInstaller, [string]$NexusUpdateBase, [string]$NexusUpdateCA,
      [string]$FleetCenterURL, [string]$FleetCenterCA, [string]$StationRootCA, [string]$Compiler, [switch]$CoreOnly, [string]$StagingRoot,
      [switch]$DeferProtocolChecks)

if ($ReleaseBatch -and !$VisualCases) { throw 'A batch requires the original registered release catalogue.' }
if ($WithoutDesktop -and $CoreOnly) { throw 'WithoutDesktop needs the station flashing bundle.' }
if ($NativeGateway) { $NativeGateway = (Resolve-Path -LiteralPath $NativeGateway).Path }
if (($StationRootCA -or $LegacyComponents -or $FleetCenterURL -or $FleetCenterCA -or $NexusUpdateCA -or $VisualCases -or $VisualFixtures -or $StationDefaults -or $FastbootExamples -or $StationDockerInstaller -or $LanFirewallTool -or $LanFirewallPolicy -or $TitanXTools) -and !$NexusUpdateBase) {
    throw 'Organization defaults, host tools, test cases, media and private CA require an internal release channel.'
}

$ErrorActionPreference = 'Stop'
if ($env:OS -ne 'Windows_NT') {
    throw 'Windows installers must be built on Windows.'
}

$root = (Resolve-Path (Join-Path $PSScriptRoot '..')).Path
. (Join-Path $PSScriptRoot 'windows_installer_compiler.ps1')
$Compiler = Find-InnoSetupCompiler -ExplicitPath $Compiler
if (-not $Compiler) { throw 'Install Inno Setup 6 or pass -Compiler with the local path to ISCC.exe.' }
$pythonCommand = if ($UseCurrentPython) { 'python.exe' } else { 'py.exe' }
foreach ($command in @($pythonCommand, 'node.exe', 'npm.cmd', 'go.exe')) {
    if (-not (Get-Command $command -CommandType Application -ErrorAction SilentlyContinue)) {
        throw "Windows build prerequisite $command is missing from PATH. Add your installed toolchain before building."
    }
}
Push-Location (Join-Path $root 'native\mcp-gateway')
try {
    # Capture Go's output instead of letting go.exe inherit this script's stdout and stderr.
    # Go 1.25.0 through 1.26.8 changes the completion mode of an inherited overlapped pipe,
    # after which large writes to that pipe from this script can block forever
    # (golang/go#80979). go.mod requires a fixed release; this check names it early.
    $goVersion = cmd.exe /d /c 'go env GOVERSION 2>&1'
    if ($LASTEXITCODE -ne 0) { throw "The Go toolchain required by native\mcp-gateway\go.mod is unavailable: $goVersion" }
    Write-Host $goVersion
} finally {
    Pop-Location
}
if (-not $TerminalWorker) { $TerminalWorker = Join-Path $root 'build\terminal-worker\windows-amd64' }
if ($TerminalWorker) {
    if (-not (Test-Path -LiteralPath $TerminalWorker -PathType Container)) {
        throw 'TerminalWorker must be the directory of a verified Windows terminal worker bundle.'
    }
    $TerminalWorker = (Resolve-Path -LiteralPath $TerminalWorker).Path
}
if ($StationDefaults) { $StationDefaults = (Resolve-Path -LiteralPath $StationDefaults).Path }
if ($StationDockerInstaller -and (!$StationDefaults -or
    $StationDockerInstaller -notmatch '^\\\\[^\\]+\\[^\\]+\\.+\.bat$' -or
    $StationDockerInstaller -match '[\x00-\x1f"&|<>%!^()]' -or
    ($StationDockerInstaller -split '\\') -match '^\.{1,2}$')) {
    throw 'The private Docker installer must be an explicit UNC path to a .bat file.'
}
if ($DesktopWorker -and $DesktopRuntime) { throw 'Supply DesktopWorker or DesktopRuntime, not both.' }
if ($DesktopWorker) { $DesktopWorker = (Resolve-Path -LiteralPath $DesktopWorker).Path }
if (-not $DesktopRuntime -and -not $DesktopWorker -and -not $CoreOnly) {
    $DesktopRuntime = Join-Path $root 'build\desktop-runtime\windows-amd64'
}
if ($DesktopRuntime -and -not (Test-Path -LiteralPath (Join-Path $DesktopRuntime 'runtime-manifest.json') -PathType Leaf)) {
    throw 'A prepared desktop SDK runtime-manifest.json is required before building.'
}
if ($DesktopRuntime) { $DesktopRuntime = (Resolve-Path -LiteralPath $DesktopRuntime).Path }
$temporaryBundle = $null
if ($CoreOnly -and ($FlashExecutor -or $FlashNotices -or $FlashLoaders -or $FlashDriver -or $FlashComponents)) {
    throw 'CoreOnly cannot be combined with flashing components.'
}
if ($CoreOnly -and $VisualRunner) { throw 'CoreOnly cannot include a graphical case runner.' }
if ($VisualRunner) { $VisualRunner = (Resolve-Path -LiteralPath $VisualRunner).Path }
if (-not $CoreOnly) {
    if ($FlashExecutor -or $FlashNotices -or $FlashLoaders -or $FlashDriver) {
        if (-not ($FlashExecutor -and $FlashNotices -and $FlashLoaders -and $FlashDriver) -or $FlashComponents) {
            throw 'Complete installation requires executor, notices, RAM materials and USB driver together.'
        }
    } else {
        if (-not $FlashComponents) { $FlashComponents = Join-Path $root 'build\install-components\windows-amd64\manifest.json' }
        if (-not (Test-Path -LiteralPath $FlashComponents -PathType Leaf)) {
            throw 'Complete standalone installation requires the reviewed component manifest in build\install-components\windows-amd64. CoreOnly is an explicit compatibility/CI build without flashing.'
        }
    }
}
if ($TitanXTools) {
    if ($CoreOnly) { throw 'TitanX needs the complete Windows installation, including ADB.' }
    $TitanXTools = (Resolve-Path -LiteralPath $TitanXTools).Path
}
$elapsed = [Diagnostics.Stopwatch]::StartNew()
function Write-Phase([string]$Name) {
    Write-Host ('Build time {0:N2}s: {1}' -f $elapsed.Elapsed.TotalSeconds, $Name)
}
Push-Location $root
try {
    if ($LanFirewallTool -or $LanFirewallPolicy) {
        if ($LanFirewallTool -notmatch '^[A-Za-z]:\\(?:[^\\":\r\n]+\\)*RunAsSpc\.exe$' -or
            $LanFirewallPolicy -notmatch '^[A-Za-z]:\\(?:[^\\":\r\n]+\\)*[^\\":\r\n]+\.spc$') {
            throw 'Supply absolute local paths to RunAsSpc.exe and the approved firewall .spc file.'
        }
    }
    if (-not $StagingRoot) { $StagingRoot = [IO.Directory]::CreateDirectory((Join-Path $root 'dist')).FullName }
    $StagingRoot = (Resolve-Path -LiteralPath $StagingRoot).Path
    $destination = Join-Path $StagingRoot 'decklab'
    if (Test-Path -LiteralPath (Join-Path $destination 'data')) {
        throw 'Build destination contains runtime data. Choose a separate build directory.'
    }
    $buildDir = [IO.Directory]::CreateDirectory((Join-Path $root 'build'))
    $buildLock = [IO.File]::Open((Join-Path $buildDir.FullName 'package.lock'), 'OpenOrCreate', 'ReadWrite', 'None')
    $temporaryBundle = Join-Path $StagingRoot ('.decklab-' + [Guid]::NewGuid().ToString('N'))
    $bundle = $temporaryBundle
    # The build interpreter never supplies runtime files to the installer.
    if ($UseCurrentPython) { $python = (Get-Command python.exe -CommandType Application | Select-Object -First 1).Source }
    else {
        $python = & py.exe -3.12 -c 'import sys; print(sys.executable)'
        if ($LASTEXITCODE -ne 0) { throw 'Install Python 3.12 for the packaging tools or use -UseCurrentPython.' }
    }
    $edition = if ($NexusUpdateBase) { 'internal' } else { 'community' }
    # The release workflows test the common source once for both editions.
    # Keep standalone community builds self-checking without enabling LocalFast
    # for a release, which would relax the required organization defaults.
    if ($edition -eq 'community' -and !$LocalFast) {
        & (Join-Path $PSScriptRoot 'test_windows_compiler_discovery.ps1')
        & $python tools/check_public_docs.py
        if ($LASTEXITCODE -ne 0) { throw 'Public API/configuration documentation inventory failed.' }
        & (Join-Path $PSScriptRoot 'test_windows_regressions.ps1') -Python $python -PackagingOnly
        Write-Phase 'Source checks passed'
    } else {
        Write-Phase 'Build prerequisites ready (source checks run separately)'
    }
    $version = (& $python -c 'from tools.release_inputs.version import __version__; print(__version__)').Trim()
    if ($LASTEXITCODE -ne 0) { throw 'Could not read the bundle version.' }
    $profile = if ($CoreOnly) { 'core' } elseif ($WithoutDesktop) { 'station' } else { 'complete' }
    $stageArgs = @('tools/stage_windows_native.py', 'stage', $bundle, '--profile', $profile,
                   '--edition', $edition, '--terminal-worker', $TerminalWorker)
    if ($NativeGateway) { $stageArgs += @('--gateway', $NativeGateway) }
    if ($VisualRunner) { $stageArgs += @('--visual-runner', $VisualRunner) }
    if ($DesktopWorker) { $stageArgs += @('--desktop-worker', $DesktopWorker) }
    if ($DesktopRuntime) { $stageArgs += @('--desktop-runtime', $DesktopRuntime) }
    if (-not $CoreOnly) {
        $stageArgs += @('--desktop-archive', (Join-Path $root "dist\decklab-$version-desktop-windows-amd64.zip"))
    }
    & $python @stageArgs
    if ($LASTEXITCODE -ne 0) { throw 'Could not prepare the Windows native host and workers.' }
    Write-Phase 'Go workstation and selected components staged'
    $updateChannel = Join-Path $bundle '_internal\update-channel.json'
    if ($NexusUpdateBase) {
        $updateArguments = @((Split-Path -Parent $updateChannel), $NexusUpdateBase)
        if ($NexusUpdateCA) { $updateArguments += (Resolve-Path -LiteralPath $NexusUpdateCA).ProviderPath }
        & $python -c 'import sys; from tools.release_inputs.updates import write_packaged_update_channel; write_packaged_update_channel(*sys.argv[1:])' @updateArguments
        if ($LASTEXITCODE -ne 0) { throw 'Invalid private Nexus update configuration.' }
    } else {
        & $python -c 'import sys; from tools.release_inputs.updates import write_packaged_update_channel; write_packaged_update_channel(sys.argv[1])' (Split-Path -Parent $updateChannel)
        if ($LASTEXITCODE -ne 0) { throw 'Could not set the community update channel.' }
    }
    $fleetArguments = @((Split-Path -Parent $updateChannel))
    if ($FleetCenterURL) { $fleetArguments += $FleetCenterURL }
    if ($FleetCenterCA) {
        if (!$FleetCenterURL) { throw 'FleetCenterCA requires FleetCenterURL.' }
        $fleetArguments += (Resolve-Path -LiteralPath $FleetCenterCA).ProviderPath
    }
    & $python -c 'import sys; from tools.release_inputs.fleet_defaults import write_packaged_center; write_packaged_center(*sys.argv[1:])' @fleetArguments
    if ($LASTEXITCODE -ne 0) { throw 'Invalid resource center defaults.' }
    $stationCAArguments = @((Split-Path -Parent $updateChannel))
    if ($StationRootCA) { $stationCAArguments += (Resolve-Path -LiteralPath $StationRootCA).ProviderPath }
    & $python -c 'import sys; from tools.release_inputs.station_ca import stage; stage(*sys.argv[1:])' @stationCAArguments
    if ($LASTEXITCODE -ne 0) { throw 'Invalid organization root CA.' }
    $legacyArguments = @((Split-Path -Parent $updateChannel), $edition)
    if ($LegacyComponents) { $legacyArguments += (Resolve-Path -LiteralPath $LegacyComponents).Path }
    & $python -c 'import sys; from tools.release_inputs.legacy_components import stage_legacy_components; stage_legacy_components(*sys.argv[1:])' @legacyArguments
    if ($LASTEXITCODE -ne 0) { throw 'Invalid legacy component configuration.' }
    $requireTitanX = [int]($edition -eq 'internal' -and !$CoreOnly -and !$LocalFast)
    $defaultsArguments = @($requireTitanX, (Split-Path -Parent $updateChannel))
    if ($StationDefaults) { $defaultsArguments += $StationDefaults }
    & $python -c 'import sys; from tools.release_inputs.station_defaults import write_packaged_defaults; write_packaged_defaults(*sys.argv[2:], require_titanx=bool(int(sys.argv[1])))' @defaultsArguments
    if ($LASTEXITCODE -ne 0) { throw 'Invalid private station defaults.' }
    $exampleArguments = @((Split-Path -Parent $updateChannel))
    if ($FastbootExamples) { $exampleArguments += (Resolve-Path -LiteralPath $FastbootExamples).Path }
    & $python -c 'import sys; from tools.release_inputs.fastboot_examples import stage_examples; stage_examples(*sys.argv[1:])' @exampleArguments
    if ($LASTEXITCODE -ne 0) { throw 'Invalid bundled Fastboot examples.' }
    $dockerInstallerTarget = Join-Path $bundle '_internal\station-docker-installer.txt'
    if ($StationDockerInstaller) {
        [IO.File]::WriteAllText($dockerInstallerTarget, $StationDockerInstaller, (New-Object Text.UTF8Encoding($false)))
    } elseif (Test-Path -LiteralPath $dockerInstallerTarget) {
        Remove-Item -LiteralPath $dockerInstallerTarget
    }
    if ($VisualCases) {
        $catalogue = Join-Path $bundle '_internal\visual-cases.json'
        Copy-Item -LiteralPath $VisualCases -Destination $catalogue
        & $python -c 'import sys; from pathlib import Path; from tools.release_inputs.visual_suites import load_catalogue; assert load_catalogue(Path(sys.argv[1]), component_root=Path(sys.argv[1]).parent).get(''cases'')' $catalogue
        if ($LASTEXITCODE -ne 0) { throw 'The registered graphical case catalogue is invalid.' }
    }
    $batchArguments = @((Split-Path -Parent $updateChannel))
    if ($ReleaseBatch) { $batchArguments += (Resolve-Path -LiteralPath $ReleaseBatch).Path }
    & $python -c 'import sys; from tools.release_inputs.selftest import stage_batch; stage_batch(*sys.argv[1:])' @batchArguments
    if ($LASTEXITCODE -ne 0) { throw 'Invalid bundled release batch.' }
    if ($VisualFixtures) {
        $fixtures = Join-Path $bundle '_internal\visual-fixtures'
        & $python -c 'import sys; from tools.release_inputs.visual_fixtures import stage_samples; stage_samples(*sys.argv[1:], windows=True)' $VisualFixtures $fixtures
        if ($LASTEXITCODE -ne 0) { throw 'The graphical case samples are invalid.' }
    }

    if (-not $CoreOnly) {
        $componentArguments = @('tools/install_components.py', '--platform', 'windows-amd64', '--windows-bundle', $bundle)
        if ($FlashComponents) { $componentArguments += @('--manifest', $FlashComponents) }
        else { $componentArguments += @('--executor', $FlashExecutor, '--notices', $FlashNotices, '--loaders', $FlashLoaders, '--driver', $FlashDriver) }
        & $python @componentArguments
        if ($LASTEXITCODE -ne 0) { throw 'Complete standalone installation inputs failed validation.' }
        & $python tools/stage_platform_tools.py win (Join-Path $bundle 'platform-tools')
        if ($LASTEXITCODE -ne 0) { throw 'ADB and Fastboot inputs failed validation.' }
    } else {
        Set-Content -LiteralPath (Join-Path $bundle 'installation.json') -Value '{"profile":"core"}' -Encoding ASCII
    }
    if ($TitanXTools) {
        if ($WithoutDesktop) {
            & $python tools/build_windows_titanx.py $TitanXTools (Join-Path $root 'dist') --version $version
            if ($LASTEXITCODE -ne 0) { throw 'Optional TitanX package failed validation.' }
        } else {
            & $python tools/stage_titanx_tools.py $TitanXTools $bundle
            if ($LASTEXITCODE -ne 0) { throw 'TitanX Windows tools failed validation.' }
            $installationPath = Join-Path $bundle 'installation.json'
            $installation = Get-Content -LiteralPath $installationPath -Raw | ConvertFrom-Json
            $installation | Add-Member -NotePropertyName titanx_worker -NotePropertyValue $true
            $installation | ConvertTo-Json -Depth 8 | Set-Content -LiteralPath $installationPath -Encoding ASCII
        }
    }

    $launchers = Join-Path $root 'tools\windows-launchers'
    foreach ($name in @('Start-decklab.cmd', 'Start-decklab-LAN.cmd', 'Start-decklab-LAN.ps1',
                       'Start-decklab-LAN-Open.cmd', 'Start-decklab-LAN-Open.ps1',
                       'decklabctl.cmd', 'decklab-admin.cmd')) {
        Copy-Item -LiteralPath (Join-Path $launchers $name) -Destination $bundle
    }
    Copy-Item -LiteralPath (Join-Path $root 'native\mcp-gateway\internal\stationweb\firewall\Get-decklab-LANFirewall.ps1') -Destination $bundle
    $lanProfile = Join-Path $bundle 'lan-firewall.json'
    if ($LanFirewallTool) {
        @{tool=$LanFirewallTool; policy=$LanFirewallPolicy} | ConvertTo-Json |
            Set-Content -LiteralPath $lanProfile -Encoding UTF8
    } elseif (Test-Path -LiteralPath $lanProfile) { Remove-Item -LiteralPath $lanProfile }
    & $python tools/package_docs.py $bundle --platform windows
    if ($LASTEXITCODE -ne 0) { throw 'Installed documentation links failed validation.' }
    $installationPath = Join-Path $bundle 'installation.json'
    $installation = Get-Content -LiteralPath $installationPath -Raw | ConvertFrom-Json
    if ($WithoutDesktop) {
        foreach ($name in @('titanx', 'titanx-component')) {
            if (Test-Path -LiteralPath (Join-Path $bundle $name)) { throw 'Lightweight Windows bundle contains a TitanX runtime.' }
        }
        $installation.profile = 'station'
        if ($TitanXTools) { $installation | Add-Member -NotePropertyName titanx_component -NotePropertyValue $true }
    }
    $installation | ConvertTo-Json -Depth 8 | Set-Content -LiteralPath $installationPath -Encoding ASCII
    & $python tools/stage_windows_native.py finalize $bundle
    if ($LASTEXITCODE -ne 0) { throw 'Native Windows metadata and notice collection failed.' }

    & (Join-Path $bundle 'decklab.exe') --help | Out-Null
    if ($LASTEXITCODE -ne 0) { throw 'Packaged host launcher failed.' }
    if (-not $LocalFast -or $ValidateRuntime) {
        & (Join-Path $bundle 'decklab.exe') ctl --help | Out-Null
        if ($LASTEXITCODE -ne 0) { throw 'Packaged CLI launcher failed.' }
        & (Join-Path $bundle 'decklab.exe') admin resolve-conflict --help | Out-Null
        if ($LASTEXITCODE -ne 0) { throw 'Packaged offline administration launcher failed.' }
        if ($DeferProtocolChecks) {
            Write-Host 'MCP and desktop protocol checks pending installation verification.'
        } else {
            & $python tools/test_windows_mcp.py --executable (Join-Path $bundle 'decklab.exe')
            if ($LASTEXITCODE -ne 0) { throw 'Packaged MCP worker protocol smoke failed.' }
            if ($profile -eq 'complete') {
                & $python tools/test_desktop_security.py --executable (Join-Path $bundle 'decklab.exe')
                if ($LASTEXITCODE -ne 0) { throw 'Packaged desktop transport security regression failed.' }
            }
        }
    }

    Write-Phase 'Selected packaged runtime checks passed'
    # A content-specific ICO path makes shortcuts independent of the EXE icon cache.
    $iconSource = Join-Path $root 'packaging\decklab.ico'
    $iconHash = (Get-FileHash -LiteralPath $iconSource -Algorithm SHA256).Hash.ToLowerInvariant()
    $iconName = 'app-icon-' + $iconHash.Substring(0, 12) + '.ico'
    Copy-Item -LiteralPath $iconSource -Destination (Join-Path $bundle $iconName)
    Set-Content -LiteralPath (Join-Path $bundle 'app-icon-name.txt') -Value $iconName -Encoding ASCII

    $exeHash = (Get-FileHash -LiteralPath (Join-Path $bundle 'decklab.exe') -Algorithm SHA256).Hash
    Set-Content -LiteralPath (Join-Path $bundle 'decklab.exe.sha256') -Value $exeHash -Encoding ASCII

    & $python tools/bundle_manifest.py $bundle
    if ($LASTEXITCODE -ne 0) { throw 'Complete bundle inventory failed.' }

    # Verify the finished inventory once, before replacing the last good staging tree.
    & (Join-Path $PSScriptRoot 'build_windows_installer.ps1') -Compiler $Compiler -LocalFast:$FastCompression -BundleDirectory $bundle -PublishTo $destination -BuildPython $python
    $temporaryBundle = $null
    Write-Phase 'Windows installer complete'
} finally {
    if ($temporaryBundle -and (Test-Path -LiteralPath $temporaryBundle)) {
        Remove-Item -LiteralPath $temporaryBundle -Recurse -Force
    }
    if ($buildLock) { $buildLock.Dispose() }
    Pop-Location
}
