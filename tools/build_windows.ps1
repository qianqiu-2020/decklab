#Requires -Version 5.1
param([switch]$UseCurrentPython, [switch]$LocalFast, [switch]$FastCompression, [switch]$ValidateRuntime, [string]$ParamikoSource,
      [string]$FlashExecutor, [string]$FlashNotices, [string]$FlashLoaders,
      [string]$FlashDriver, [string]$FlashComponents, [string]$DesktopRuntime, [switch]$WithoutDesktop, [string]$NativeGateway,
      [string]$TerminalWorker, [string]$VisualRunner,
      [string]$LanFirewallTool, [string]$LanFirewallPolicy, [string]$TitanXTools,
      [string]$VisualCases, [string]$VisualFixtures, [string]$StationDefaults, [string]$LegacyComponents, [string]$FastbootExamples,
      [string]$StationDockerInstaller, [string]$NexusUpdateBase, [string]$NexusUpdateCA,
      [string]$FleetCenterURL, [string]$FleetCenterCA, [string]$Compiler, [switch]$CoreOnly, [string]$StagingRoot)

if ($WithoutDesktop -and $CoreOnly) { throw 'WithoutDesktop needs the station flashing bundle.' }
if ($NativeGateway) { $NativeGateway = (Resolve-Path -LiteralPath $NativeGateway).Path }
if (($LegacyComponents -or $FleetCenterURL -or $FleetCenterCA -or $NexusUpdateCA -or $VisualCases -or $VisualFixtures -or $StationDefaults -or $FastbootExamples -or $StationDockerInstaller -or $LanFirewallTool -or $LanFirewallPolicy -or $TitanXTools) -and !$NexusUpdateBase) {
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
if (-not $DesktopRuntime -and -not $CoreOnly) {
    $DesktopRuntime = Join-Path $root 'build\desktop-runtime\windows-amd64'
}
if ($DesktopRuntime -and -not (Test-Path -LiteralPath (Join-Path $DesktopRuntime 'runtime-manifest.json') -PathType Leaf)) {
    throw 'A prepared desktop SDK runtime-manifest.json is required before building.'
}
if ($DesktopRuntime) { $DesktopRuntime = (Resolve-Path -LiteralPath $DesktopRuntime).Path }
$desktopSnapshot = $null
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
if ($ParamikoSource) {
    $ParamikoSource = (Resolve-Path -LiteralPath $ParamikoSource).Path
    if (-not (Test-Path -LiteralPath $ParamikoSource -PathType Leaf) -or
        $ParamikoSource -notmatch '\.(tar\.gz|zip)$') {
        throw 'ParamikoSource must be a .tar.gz or .zip source archive.'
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
    if (-not $LocalFast) { & (Join-Path $PSScriptRoot 'test_windows_compiler_discovery.ps1') }
    $freezePaths = @()
    if ($StagingRoot) {
        $StagingRoot = (Resolve-Path -LiteralPath $StagingRoot).Path
        $bundle = Join-Path $StagingRoot 'decklab'
        $freezePaths = @('--distpath', $StagingRoot, '--workpath', (Join-Path $StagingRoot 'pyinstaller'),
            '--specpath', $StagingRoot)
    } else {
        $bundle = Join-Path $root 'dist\decklab'
    }
    if (Test-Path (Join-Path $bundle 'data')) {
        throw "The build bundle at $bundle contains runtime data. Choose a separate build directory."
    }
    # The environment and dist tree belong to one build at a time.
    $buildDir = [IO.Directory]::CreateDirectory((Join-Path $root 'build'))
    $buildLock = [IO.File]::Open((Join-Path $buildDir.FullName 'package.lock'), 'OpenOrCreate', 'ReadWrite', 'None')
    $prepareArgs = @('tools/prepare_windows_build.py', $root)
    if ($LocalFast) {
        $prepareArgs += '--local-fast'
        if ($ParamikoSource) { $prepareArgs += @('--paramiko-source', $ParamikoSource) }
    }
    if ($UseCurrentPython) { $cacheKey = & python @prepareArgs }
    else { $cacheKey = & py -3.12 @prepareArgs }
    if ($LASTEXITCODE -ne 0) { throw 'Python 3.12 is required (install it with the py launcher).' }
    Write-Phase 'Packaging environment ready'
    $python = Join-Path $root 'build\windows-venv\Scripts\python.exe'
    $pyinstaller = Join-Path $root 'build\windows-venv\Scripts\pyinstaller.exe'
    if (-not $CoreOnly) {
        & $python -c 'import sys; from tools.stage_platform_tools import checked_archive; checked_archive(sys.argv[1])' win
        if ($LASTEXITCODE -ne 0) { throw 'The pinned ADB and Fastboot archive is unavailable or invalid.' }
    }
    $desktopArguments = @()
    if ($DesktopRuntime) {
        $desktopSnapshot = Join-Path $root ('build\desktop-runtime-freeze-' + [Guid]::NewGuid().ToString('N'))
        & $python tools/package_desktop_runtime.py $DesktopRuntime --platform windows-amd64 --destination $desktopSnapshot | Out-Null
        if ($LASTEXITCODE -ne 0) { throw 'Prepared desktop SDK validation failed.' }
        $desktopManifestHash = (Get-FileHash -LiteralPath (Join-Path $desktopSnapshot 'runtime-manifest.json') -Algorithm SHA256).Hash
        $desktopArguments = @('--add-data', ($desktopSnapshot + ';desktop-runtime/freerdp'))
    }
    if ($ParamikoSource) {
        $sourceSuffix = if ($ParamikoSource.ToLowerInvariant().EndsWith('.tar.gz')) { '.tar.gz' } else { '.zip' }
        $sourceSnapshot = Join-Path $root ('build\windows-venv\paramiko-source' + $sourceSuffix)
        Copy-Item -LiteralPath $ParamikoSource -Destination $sourceSnapshot
        $ParamikoSource = $sourceSnapshot
    }

    & $python -c 'import sys; sys.exit(0 if sys.maxsize > 2**32 else 1)'
    if ($LASTEXITCODE -ne 0) { throw 'The Windows x64 package requires 64-bit Python.' }

    if ($cacheKey -ne 'cached') {
        & $python -m pip install --disable-pip-version-check --no-compile -r requirements-windows.txt
        if ($LASTEXITCODE -ne 0) { throw 'Dependency installation failed.' }
        if ($ParamikoSource) {
            & $python -m pip install --disable-pip-version-check --no-compile --no-deps --force-reinstall $ParamikoSource
            if ($LASTEXITCODE -ne 0) { throw 'Replacement Paramiko source installation failed.' }
        }
        if ($LocalFast) {
            Set-Content -LiteralPath (Join-Path $root 'build/windows-venv/decklab-dependencies.sha256') -Value $cacheKey -Encoding ASCII
        }
    } else { Write-Host 'Reusing local packaging dependencies.' }
    Write-Phase 'Packaging dependencies ready'
    $runtimeArguments = @('tools/windows_frozen_inputs.py', 'stage', $bundle)
    if ($TerminalWorker) {
        & $python -c 'import sys; from tools.build_terminal_worker import verify_worker; verify_worker(*sys.argv[1:])' $TerminalWorker windows-amd64
        if ($LASTEXITCODE -ne 0) { throw 'Verified Windows terminal worker input failed validation.' }
        $runtimeArguments += @('--terminal-worker', $TerminalWorker)
    } else {
        & $python tools/prepare_terminal_runtime.py
        if ($LASTEXITCODE -ne 0) { throw 'Verified terminal runtime preparation failed.' }
    }
    & $python tools/check_public_docs.py
    if ($LASTEXITCODE -ne 0) { throw 'Public API/configuration documentation inventory failed.' }
    if (-not $LocalFast) { & (Join-Path $PSScriptRoot 'test_windows_regressions.ps1') -Python $python }

    Write-Phase 'Source checks passed'
    $frozenRestored = $false
    if ($LocalFast) {
        $dependencyStamp = (Get-Content -LiteralPath (Join-Path $root 'build/windows-venv/decklab-dependencies.sha256') -Raw).Trim()
        $keyArgs = @('tools/windows_frozen_inputs.py', 'key', $bundle, '--key', $dependencyStamp)
        if ($desktopSnapshot) { $keyArgs += @('--desktop', $desktopSnapshot) }
        $frozenKey = (& $python @keyArgs).Trim()
        if ($LASTEXITCODE -ne 0) { throw 'Could not identify frozen runtime inputs.' }
        & $python tools/windows_frozen_inputs.py restore $bundle --key $frozenKey
        if ($LASTEXITCODE -notin @(0,2)) { throw 'Frozen runtime restore failed.' }
        $frozenRestored = $LASTEXITCODE -eq 0
    }
    if (-not $frozenRestored) {
        & $pyinstaller --noconfirm --clean --onedir --name decklab `
            --paths . --additional-hooks-dir tools/windows_hooks `
            --hidden-import decklabctl `
            --hidden-import decklab_mcp `
            --hidden-import decklab_core.backend_server `
            --exclude-module mcp `
            --exclude-module mcp_types `
            --exclude-module uvicorn `
            --exclude-module pydantic `
            --exclude-module pydantic_core `
            --exclude-module rpds `
            --exclude-module PIL.AvifImagePlugin `
            --exclude-module PIL._avif `
            --collect-all vncdotool `
            --collect-all aardwolf `
            --hidden-import unicrypto.backends.pycryptodomex `
            --collect-all Cryptodome `
            --hidden-import decklab_core.desktop_providers `
            --hidden-import decklab_core.desktop_freerdp `
            --icon (Join-Path $root 'packaging\decklab.ico') `
            @desktopArguments @freezePaths `
            tools/windows_entrypoint.py
        if ($LASTEXITCODE -ne 0) { throw 'PyInstaller build failed.' }
        & $python tools/windows_crypto_sources.py pack $bundle
        if ($LASTEXITCODE -ne 0) { throw 'Frozen Cryptodome archive verification failed.' }
        if ($DesktopRuntime) {
            & $python tools/package_desktop_runtime.py $bundle --platform windows-amd64 --prune-frozen-aliases | Out-Null
            if ($LASTEXITCODE -ne 0) { throw 'Frozen desktop SDK alias reconciliation failed.' }
            $packagedDesktop = Join-Path $bundle '_internal\desktop-runtime\freerdp'
            & $python tools/package_desktop_runtime.py $packagedDesktop --platform windows-amd64 | Out-Null
            if ($LASTEXITCODE -ne 0) { throw 'Frozen desktop SDK validation failed.' }
            if ((Get-FileHash -LiteralPath (Join-Path $packagedDesktop 'runtime-manifest.json') -Algorithm SHA256).Hash -ne $desktopManifestHash) {
                throw 'Desktop SDK changed while freezing.'
            }
        }
        if ($LocalFast) {
            & $python tools/windows_frozen_inputs.py save $bundle --key $frozenKey
            if ($LASTEXITCODE -ne 0) { throw 'Could not cache the frozen runtime.' }
        }
    }
    # The desktop worker sends PNG frames. Keep the unrelated AVIF codec out of both installers.
    $pillowModules = Join-Path $bundle '_internal\PIL'
    if ((Test-Path -LiteralPath $pillowModules -PathType Container) -and
        (Get-ChildItem -LiteralPath $pillowModules -Filter '_avif*.pyd' -File)) {
        throw 'The frozen Windows runtime unexpectedly contains the Pillow AVIF codec.'
    }
    & $python @runtimeArguments
    if ($LASTEXITCODE -ne 0) { throw 'Could not stage the current application resources.' }
    $updateChannel = Join-Path $bundle '_internal\update-channel.json'
    if ($NexusUpdateBase) {
        $updateArguments = @((Split-Path -Parent $updateChannel), $NexusUpdateBase)
        if ($NexusUpdateCA) { $updateArguments += (Resolve-Path -LiteralPath $NexusUpdateCA).ProviderPath }
        & $python -c 'import sys; from decklab_core.updates import write_packaged_update_channel; write_packaged_update_channel(*sys.argv[1:])' @updateArguments
        if ($LASTEXITCODE -ne 0) { throw 'Invalid private Nexus update configuration.' }
    } else {
        & $python -c 'import sys; from decklab_core.updates import write_packaged_update_channel; write_packaged_update_channel(sys.argv[1])' (Split-Path -Parent $updateChannel)
        if ($LASTEXITCODE -ne 0) { throw 'Could not set the community update channel.' }
    }
    $fleetArguments = @((Split-Path -Parent $updateChannel))
    if ($FleetCenterURL) { $fleetArguments += $FleetCenterURL }
    if ($FleetCenterCA) {
        if (!$FleetCenterURL) { throw 'FleetCenterCA requires FleetCenterURL.' }
        $fleetArguments += (Resolve-Path -LiteralPath $FleetCenterCA).ProviderPath
    }
    & $python -c 'import sys; from decklab_core.fleet_defaults import write_packaged_center; write_packaged_center(*sys.argv[1:])' @fleetArguments
    if ($LASTEXITCODE -ne 0) { throw 'Invalid resource center defaults.' }
    $edition = if ($NexusUpdateBase) { 'internal' } else { 'community' }
    $legacyArguments = @((Split-Path -Parent $updateChannel), $edition)
    if ($LegacyComponents) { $legacyArguments += (Resolve-Path -LiteralPath $LegacyComponents).Path }
    & $python -c 'import sys; from decklab_core.legacy_components import stage_legacy_components; stage_legacy_components(*sys.argv[1:])' @legacyArguments
    if ($LASTEXITCODE -ne 0) { throw 'Invalid legacy component configuration.' }
    $defaultsArguments = @((Split-Path -Parent $updateChannel))
    if ($StationDefaults) { $defaultsArguments += $StationDefaults }
    & $python -c 'import sys; from decklab_core.station_defaults import write_packaged_defaults; write_packaged_defaults(*sys.argv[1:])' @defaultsArguments
    if ($LASTEXITCODE -ne 0) { throw 'Invalid private station defaults.' }
    $exampleArguments = @((Split-Path -Parent $updateChannel))
    if ($FastbootExamples) { $exampleArguments += (Resolve-Path -LiteralPath $FastbootExamples).Path }
    & $python -c 'import sys; from decklab_core.fastboot_examples import stage_examples; stage_examples(*sys.argv[1:])' @exampleArguments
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
        & $python -c 'import sys; from pathlib import Path; from decklab_core.visual_suites import load_catalogue; assert load_catalogue(Path(sys.argv[1]), component_root=Path(sys.argv[1]).parent).get(''cases'')' $catalogue
        if ($LASTEXITCODE -ne 0) { throw 'The registered graphical case catalogue is invalid.' }
    }
    if ($VisualFixtures) {
        $fixtures = Join-Path $bundle '_internal\visual-fixtures'
        & $python -c 'import sys; from decklab_core.visual_fixtures import stage_samples; stage_samples(*sys.argv[1:])' $VisualFixtures $fixtures
        if ($LASTEXITCODE -ne 0) { throw 'The graphical case samples are invalid.' }
    }

    Write-Phase 'Runtime frozen and application resources staged'
    $version = (& $python -c 'from decklab_core.version import __version__; print(__version__)').Trim()
    if ($LASTEXITCODE -ne 0) { throw 'Could not read the bundle version.' }
    if ($DesktopRuntime) {
        $edition = (Get-Content -LiteralPath (Join-Path $bundle '_internal\release-edition.txt') -Raw).Trim()
        $desktopArchive = Join-Path $root "dist\decklab-$version-desktop-windows-amd64.zip"
        & $python tools/windows_desktop_component.py $bundle $desktopArchive --edition $edition
        if ($LASTEXITCODE -ne 0) { throw 'Desktop component packaging failed.' }
        if ($WithoutDesktop) {
            Remove-Item -LiteralPath (Join-Path $bundle 'desktop-component') -Recurse -Force
        }
    }
    $noticeArguments = @('tools/collect_windows_notices.py', (Join-Path $bundle 'third-party'), '--bundle', $bundle)
    if ($ParamikoSource) { $noticeArguments += @('--paramiko-source', $ParamikoSource) }
    & $python @noticeArguments
    if ($LASTEXITCODE -ne 0) { throw 'Third-party notice collection failed; refusing to publish incomplete packages.' }
    if (-not $CoreOnly) {
        $runnerArgs = @('tools/build_visual_runner.py', '--platform', 'windows-amd64', '--output', $bundle)
        if ($VisualRunner) { $runnerArgs += @('--reuse', $VisualRunner) }
        & $python @runnerArgs
        if ($LASTEXITCODE -ne 0) { throw 'Could not prepare the verified PraisonAI graphical case runner.' }
    }
    $gateway = Join-Path $bundle 'decklab-mcp-gateway.exe'
    $gatewayNotices = Join-Path $bundle 'third-party\mcp-gateway'
    if ($NativeGateway) {
        $preparedNotices = Join-Path (Split-Path -Parent $NativeGateway) 'third-party\mcp-gateway'
        & $python -c 'import sys; from tools.build_native_gateway import PACKAGE_STATION_REGISTRY, verify_gateway; verify_gateway(sys.argv[1], sys.argv[2], sys.argv[3], require_current_source=True, station_registry=PACKAGE_STATION_REGISTRY)' $NativeGateway windows-amd64 $preparedNotices
        if ($LASTEXITCODE -ne 0) { throw 'Cross-built MCP gateway validation failed.' }
        Copy-Item -LiteralPath $NativeGateway -Destination $gateway
        Copy-Item -Recurse -LiteralPath $preparedNotices -Destination $gatewayNotices
    } else {
        & $python tools/build_native_gateway.py --platform windows-amd64 --output $gateway --station-registry
        if ($LASTEXITCODE -ne 0) { throw 'MCP gateway build failed.' }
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
                       'Get-decklab-LANFirewall.ps1', 'Start-decklab-LAN-Open.cmd', 'Start-decklab-LAN-Open.ps1',
                       'decklabctl.cmd', 'decklab-admin.cmd', 'Start-decklab-Web.cmd', 'Start-decklab-Backend.cmd')) {
        Copy-Item -LiteralPath (Join-Path $launchers $name) -Destination $bundle
    }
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
    $terminalEngine = if ($TerminalWorker) { 'go' } else { 'node' }
    $installation | Add-Member -NotePropertyName terminal_engine -NotePropertyValue $terminalEngine
    if ($installation.profile -in @('station', 'complete')) {
        $installation | Add-Member -NotePropertyName process_model -NotePropertyValue 'split'
        $installation | Add-Member -NotePropertyName terminal_audit_default -NotePropertyValue 'per-board-fresh'
        $installation | Add-Member -NotePropertyName registry_owner_default -NotePropertyValue 'go'
        $installation | Add-Member -NotePropertyName web_runtime_mcp -NotePropertyValue $true
    }
    $installation | ConvertTo-Json -Depth 8 | Set-Content -LiteralPath $installationPath -Encoding ASCII
    Set-Content -LiteralPath (Join-Path $bundle 'package-version.txt') -Value $version -Encoding ASCII

    & (Join-Path $bundle 'decklab.exe') --help | Out-Null
    if ($LASTEXITCODE -ne 0) { throw 'Packaged host launcher failed.' }
    & (Join-Path $bundle 'decklab.exe') update-web --help | Out-Null
    if ($LASTEXITCODE -ne 0) { throw 'Packaged Web update launcher failed.' }
    if (-not $LocalFast -or $ValidateRuntime) {
        & (Join-Path $bundle 'decklab.exe') ctl --help | Out-Null
        if ($LASTEXITCODE -ne 0) { throw 'Packaged CLI launcher failed.' }
        & (Join-Path $bundle 'decklab.exe') admin resolve-conflict --help | Out-Null
        if ($LASTEXITCODE -ne 0) { throw 'Packaged offline administration launcher failed.' }
        & $python tools/test_windows_mcp.py --executable (Join-Path $bundle 'decklab.exe')
        if ($LASTEXITCODE -ne 0) { throw 'Packaged MCP worker protocol smoke failed.' }
        if ($DesktopRuntime -and -not $WithoutDesktop) {
            & $python tools/test_desktop_security.py --executable (Join-Path $bundle 'decklab.exe')
            if ($LASTEXITCODE -ne 0) { throw 'Packaged desktop transport security regression failed.' }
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

    # Cached build inputs are compatible with the standard release compression.
    & (Join-Path $PSScriptRoot 'build_windows_installer.ps1') -Compiler $Compiler -LocalFast:$FastCompression -BundleDirectory $bundle
    Write-Phase 'Windows installer complete'
} finally {
    if ($desktopSnapshot -and (Test-Path -LiteralPath $desktopSnapshot)) {
        Remove-Item -LiteralPath $desktopSnapshot -Recurse -Force
    }
    if ($buildLock) { $buildLock.Dispose() }
    Pop-Location
}
