#Requires -Version 5.1
# Exercise the installer transaction without touching a registered installation.
$ErrorActionPreference = 'Stop'
$packaging = Join-Path (Split-Path -Parent $PSScriptRoot) 'packaging'
$script = Join-Path $packaging 'windows-upgrade-transaction.ps1'
$fixture = Join-Path $env:TEMP ('decklab-retirement-test-' + [Guid]::NewGuid().ToString('N'))
$app = Join-Path $fixture 'app'
$installed = Join-Path $app 'bundle-manifest.json'
$incoming = Join-Path $fixture 'incoming.json'
$scope = Join-Path $fixture 'scope.json'
$journal = Join-Path $app '.decklab-retirement-7f0a36e6'
$note = Join-Path $fixture 'failure.txt'
$utf8 = New-Object Text.UTF8Encoding($false)

function Write-Json([string]$Path, $Value) {
    [IO.File]::WriteAllText($Path, ($Value | ConvertTo-Json -Depth 6), $utf8)
}
function Digest([string]$Path) {
    return (Get-FileHash -LiteralPath $Path -Algorithm SHA256).Hash.ToLowerInvariant()
}
function Run-Phase([string]$Phase, [bool]$Succeeds = $true, [switch]$PreserveTitanX, [switch]$NativeStation) {
    $arguments = @('-NoProfile', '-NonInteractive', '-ExecutionPolicy', 'Bypass',
        '-File', ('"' + $script + '"'), '-Phase', $Phase, '-InstallDir', ('"' + $app + '"'),
        '-Scope', ('"' + $scope + '"'), '-ExpectedManifestSHA256', $incomingHash,
        '-IncomingManifest', ('"' + $incoming + '"'), '-FailureNote', ('"' + $note + '"'))
    if ($NativeStation) { $arguments += '-NativeStation' }
    if ($PreserveTitanX) { $arguments += '-PreserveTitanX' }
    $hostExecutable = Join-Path $env:SystemRoot 'System32\WindowsPowerShell\v1.0\powershell.exe'
    $process = Start-Process -FilePath $hostExecutable -ArgumentList $arguments -Wait -PassThru
    if (($process.ExitCode -eq 0) -ne $Succeeds) {
        throw ('Unexpected ' + $Phase + ' result: ' + (Get-Content -LiteralPath $note -Raw -ErrorAction SilentlyContinue))
    }
}
function Assert-File([string]$Relative, [string]$Contents) {
    if ([IO.File]::ReadAllText((Join-Path $app $Relative)) -cne $Contents) {
        throw ('Changed file: ' + $Relative)
    }
}

try {
    New-Item -ItemType Directory -Path (Join-Path $app '_internal'), (Join-Path $app 'data') -Force | Out-Null
    $retire = '_internal/retire.pyd'
    $retain = '_internal/retain.pyd'
    $extra = '_internal/user.keep'
    $data = 'data/settings.ini'
    $files = [ordered]@{}
    foreach ($name in @($retire, $retain, $extra, $data)) {
        $path = Join-Path $app $name
        [IO.File]::WriteAllText($path, $name)
        if ($name -ne $data) { $files[$name] = @{sha256=(Digest $path)} }
    }
    $inventory = [ordered]@{schema=1; scope='complete-distribution-files'; files=$files}
    Write-Json $installed $inventory
    $previousBytes = [IO.File]::ReadAllBytes($installed)
    $previousHash = Digest $installed
    Write-Json $incoming @{schema=1; scope='complete-distribution-files'; files=@{$retain=$files[$retain]}}
    $incomingHash = Digest $incoming
    Write-Json $scope @{schema=1; files=@{}; predecessors=@{$previousHash=@{
        $retire=$files[$retire].sha256; $retain=$files[$retain].sha256}}}

    [IO.File]::AppendAllText($installed, ' ')
    Run-Phase Prepare
    Assert-File $retire $retire
    if (Test-Path -LiteralPath $journal) { throw 'Unknown predecessor created a retirement journal.' }
    [IO.File]::WriteAllBytes($installed, $previousBytes)

    $incomingBytes = [IO.File]::ReadAllBytes($incoming)
    [IO.File]::AppendAllText($incoming, ' ')
    Run-Phase Prepare $false
    Assert-File $retire $retire
    if (Test-Path -LiteralPath $journal) { throw 'Unverified incoming inventory created a retirement journal.' }
    [IO.File]::WriteAllBytes($incoming, $incomingBytes)

    $retiredPath = Join-Path $app $retire
    [IO.File]::WriteAllText($retiredPath, 'locally modified')
    Run-Phase Prepare $false
    Assert-File $retire 'locally modified'
    if (Test-Path -LiteralPath $journal) { throw 'Failed preflight created a retirement journal.' }
    [IO.File]::WriteAllText($retiredPath, $retire)

    Run-Phase Prepare
    if (Test-Path -LiteralPath $retiredPath) { throw 'Obsolete runtime payload was not staged.' }
    Assert-File $retain $retain
    Assert-File $extra $extra
    Assert-File $data $data
    Copy-Item -LiteralPath $incoming -Destination $installed -Force
    Run-Phase Rollback
    Assert-File $retire $retire
    [IO.File]::WriteAllBytes($installed, $previousBytes)
    Run-Phase Rollback
    if (Test-Path -LiteralPath $journal) { throw 'Restored retirement journal remained.' }

    Run-Phase Prepare
    Copy-Item -LiteralPath $incoming -Destination $installed -Force
    Run-Phase Accept
    Run-Phase Clean
    if ((Test-Path -LiteralPath $retiredPath) -or (Test-Path -LiteralPath $journal)) {
        throw 'Accepted migration retained an obsolete file or journal.'
    }
    Assert-File $retain $retain
    Assert-File $extra $extra
    Assert-File $data $data
    Write-Output 'Retirement checked both inventory identities, retained paths, modified files, rollback and acceptance.'

    New-Item -ItemType Directory -Path (Join-Path $app 'titanx') | Out-Null
    $edge = Join-Path $app 'titanx/edge.exe'
    $component = Join-Path $app 'titanx/component-manifest.json'
    [IO.File]::WriteAllText((Join-Path $app '_internal/release-edition.txt'), 'internal')
    [IO.File]::WriteAllText((Join-Path $app 'package-version.txt'), '1.19.152')
    Write-Json (Join-Path $app 'installation.json') @{profile='complete';titanx_worker=$true}
    [IO.File]::WriteAllText($edge, 'released worker')
    $expectedEdge = Digest $edge
    $files['titanx/edge.exe'] = @{sha256=$expectedEdge}
    Write-Json $installed $inventory
    [IO.File]::WriteAllText($edge, 'modified worker')
    Run-Phase Prepare $false -PreserveTitanX
    if (Test-Path -LiteralPath $component) { throw 'An unverified TitanX worker was retained.' }
    [IO.File]::WriteAllText($edge, 'released worker')
    $reader = [IO.File]::Open($edge, 'Open', 'Read', 'Read')
    try { Run-Phase Prepare -PreserveTitanX }
    finally { $reader.Dispose() }
    $record = Get-Content -LiteralPath $component -Raw | ConvertFrom-Json
    if ($record.version -cne '1.19.152' -or $record.files.'edge.exe' -cne $expectedEdge) {
        throw 'The migration did not retain the original TitanX version and digest.'
    }
    Copy-Item -LiteralPath $incoming -Destination $installed -Force
    [IO.File]::WriteAllText((Join-Path $app 'package-version.txt'), '1.19.153')
    Write-Json (Join-Path $app 'installation.json') @{profile='complete'}
    Run-Phase Prepare -PreserveTitanX
    Assert-File 'titanx/edge.exe' 'released worker'
    Assert-File $data $data
    Write-Output 'TitanX preflight refused a changed worker and retained the verified original across repeated upgrades.'

    # Use a separate synthetic full inventory and a side-loaded desktop component.
    $client = '_internal/client-downloads.json'
    $oldNames = @($client, '_internal/python312.dll', '_internal/base_library.zip', '_internal/decklabctl.py',
        '_internal/decklab-app-sources.zip', '_internal/vendor/python/websocket.whl',
        '_internal/Cryptodome/Cipher/_AES.pyd', '_internal/seriald_core/old/owned.js',
        '_internal/decklab_core/obsolete/owned.py', 'decklab-mcp-gateway.exe', 'examples/decklabctl.py')
    $old = @{$retain=$files[$retain]}
    foreach ($name in $oldNames) {
        $path = Join-Path $app $name
        [void][IO.Directory]::CreateDirectory((Split-Path -Parent $path))
        [IO.File]::WriteAllText($path, $name)
        $old[$name] = @{sha256=(Digest $path)}
    }
    $addon = 'desktop-component/_internal/aardwolf/rdp-sources.zip'
    $addonPath = Join-Path $app $addon
    [void][IO.Directory]::CreateDirectory((Split-Path -Parent $addonPath))
    [IO.File]::WriteAllText($addonPath, $addon)
    Write-Json (Join-Path $app 'desktop-component/component-manifest.json') @{
        schema=1; component='desktop'; platform='windows-amd64'; version='1.19.153'; edition='internal'
        files=@{'_internal/aardwolf/rdp-sources.zip'=(Digest $addonPath)}
    }
    Write-Json $installed @{schema=1; scope='complete-distribution-files'; files=$old}
    $hostFiles = @{$retain=$files[$retain]}
    foreach ($name in @('decklab.exe','installation.json','_internal/mcp-catalog.json','third-party/mcp-gateway/inventory.json')) {
        $path = Join-Path $app $name
        [void][IO.Directory]::CreateDirectory((Split-Path -Parent $path))
        [IO.File]::WriteAllText($path, $name)
        $hostFiles[$name] = @{sha256=(Digest $path)}
    }
    Write-Json $incoming @{schema=1; scope='complete-distribution-files'; files=$hostFiles}
    $incomingHash = Digest $incoming
    # Older bundles shipped the worker. An intervening upgrade replaced the
    # manifest but left the file in place. Exercise both upgrade paths.
    $worker = '_internal/tools/device_agent_worker.py'
    $workerPath = Join-Path $app $worker
    [void][IO.Directory]::CreateDirectory((Split-Path -Parent $workerPath))
    [IO.File]::WriteAllText($workerPath, 'first worker')
    $firstWorker = Digest $workerPath
    [IO.File]::WriteAllText($workerPath, 'second worker')
    $secondWorker = Digest $workerPath
    Write-Json $scope @{schema=1; files=@{}; legacy_agent_worker_sha256=@($firstWorker, $secondWorker)}
    $old[$worker] = @{sha256=$firstWorker}
    Write-Json $installed @{schema=1; scope='complete-distribution-files'; files=$old}
    Run-Phase Prepare $false -NativeStation
    Assert-File $worker 'second worker'
    [IO.File]::WriteAllText($workerPath, 'first worker')
    Run-Phase Prepare -NativeStation
    if (Test-Path -LiteralPath $workerPath) { throw 'Manifest worker was not staged.' }
    Run-Phase Rollback -NativeStation
    Assert-File $worker 'first worker'
    $old.Remove($worker)
    Write-Json $installed @{schema=1; scope='complete-distribution-files'; files=$old}
    [IO.File]::WriteAllText($workerPath, 'custom worker')
    Run-Phase Prepare -NativeStation
    Run-Phase Rollback -NativeStation
    Assert-File $worker 'custom worker'
    [IO.File]::WriteAllText($workerPath, 'second worker')
    # Seriald -> DeckLab -> native. The middle installer replaced the
    # manifest. Unlisted modules are neither owned nor loaded by DeckLab.
    $orphans = @('_internal/seriald_mcp.py', '_internal/serialctl.py', '_internal/_zoneinfo.pyd',
        '_internal/seriald_core/local.py', '_internal/tools/unknown.py',
        '_internal/Cryptodome/Cipher/local.py', '_internal/cache/old.pyc')
    foreach ($item in $orphans) {
        $file = Join-Path $app $item
        [void][IO.Directory]::CreateDirectory([IO.Path]::GetDirectoryName($file))
        [IO.File]::WriteAllText($file, $item)
    }
    $collision = $orphans[0]
    $hostFiles[$collision] = @{sha256=(Digest (Join-Path $app $collision))}
    Write-Json $incoming @{schema=1; scope='complete-distribution-files'; files=$hostFiles}
    $incomingHash = Digest $incoming
    Run-Phase Prepare $false -NativeStation
    $hostFiles.Remove($collision)
    Write-Json $incoming @{schema=1; scope='complete-distribution-files'; files=$hostFiles}
    $incomingHash = Digest $incoming
    $unknownRuntime = Join-Path $app '_internal/python311.dll'
    [IO.File]::WriteAllText($unknownRuntime, 'not ours')
    Run-Phase Prepare $false -NativeStation
    Assert-File '_internal/python311.dll' 'not ours'
    Remove-Item -LiteralPath $unknownRuntime
    foreach ($item in $orphans) { Assert-File $item $item }
    Assert-File $worker 'second worker'
    [IO.File]::WriteAllText($addonPath, 'customized')
    Run-Phase Prepare $false -NativeStation
    Assert-File $addon 'customized'
    [IO.File]::WriteAllText($addonPath, $addon)
    $clientPath = Join-Path $app $client
    [IO.File]::WriteAllText($clientPath, 'customized')
    Run-Phase Prepare $false -NativeStation
    Assert-File $client 'customized'
    [IO.File]::WriteAllText($clientPath, $client)
    Run-Phase Prepare -NativeStation
    if (Test-Path -LiteralPath $clientPath) { throw 'Old client resource not staged' }
    if (Test-Path -LiteralPath $workerPath) { throw 'Legacy worker was not staged.' }
    Run-Phase Rollback -NativeStation
    Assert-File $worker 'second worker'
    foreach ($item in $orphans) { Assert-File $item $item }
    foreach ($name in ($oldNames + $addon)) { Assert-File $name $name }
    Run-Phase Prepare -NativeStation
    Copy-Item -LiteralPath $incoming -Destination $installed -Force
    $exe = Join-Path $app 'decklab.exe'
    [IO.File]::WriteAllText($exe, 'incomplete replacement')
    Run-Phase Accept $false -NativeStation
    [IO.File]::WriteAllText($exe, 'decklab.exe')
    Run-Phase Accept -NativeStation
    Run-Phase Clean -NativeStation
    foreach ($name in ($oldNames + $worker + $addon + 'desktop-component')) {
        if (Test-Path -LiteralPath (Join-Path $app $name)) { throw ('Runtime file survived: ' + $name) }
    }
    foreach ($folder in @('_internal/seriald_core/old', '_internal/decklab_core')) {
        if (Test-Path -LiteralPath (Join-Path $app $folder)) { throw ('Empty legacy directory survived: ' + $folder) }
    }
    # Reinstalling over the native manifest must leave the same files alone.
    Run-Phase Prepare -NativeStation
    foreach ($item in $orphans) { Assert-File $item $item }
    Assert-File $data $data
    Assert-File $extra $extra
    Write-Output 'Native transition preserved unknown content and verified the replacement before cleanup.'

    # A native worker is installed entirely below the 1.19.185 removal root.
    # Reject an unowned collision and a modified prior worker before moving it.
    $worker = '_internal/desktop-runtime/worker/decklab-mcp-worker.exe'
    $workerPath = Join-Path $app $worker
    [void][IO.Directory]::CreateDirectory((Split-Path -Parent $workerPath))
    [IO.File]::WriteAllText($workerPath, $worker)
    $complete = $hostFiles.Clone()
    $complete[$worker] = @{sha256=(Digest $workerPath)}
    $movie = '_internal/desktop-runtime/visual-fixtures/release-av.mp4'
    $moviePath = Join-Path $app $movie
    [void][IO.Directory]::CreateDirectory((Split-Path -Parent $moviePath))
    [IO.File]::WriteAllText($moviePath, $movie)
    $complete[$movie] = @{sha256=(Digest $moviePath)}
    Write-Json $incoming @{schema=1; scope='complete-distribution-files'; files=$complete}
    $incomingHash = Digest $incoming
    Run-Phase Prepare $false -NativeStation
    Assert-File $worker $worker
    Copy-Item -LiteralPath $incoming -Destination $installed -Force
    [IO.File]::WriteAllText($workerPath, 'changed')
    Run-Phase Prepare $false -NativeStation
    Assert-File $worker 'changed'
    [IO.File]::WriteAllText($workerPath, $worker)
    Run-Phase Prepare -NativeStation
    Write-Json $incoming @{schema=1; scope='complete-distribution-files'; files=$hostFiles}
    $incomingHash = Digest $incoming
    $unowned = '_internal/desktop-runtime/worker/keep.log'
    [IO.File]::WriteAllText((Join-Path $app $unowned), $unowned)
    Run-Phase Prepare $false -NativeStation
    Assert-File $worker $worker
    Assert-File $unowned $unowned
    Remove-Item -LiteralPath (Join-Path $app $unowned)
    Run-Phase Prepare -NativeStation
    Run-Phase Rollback -NativeStation
    Assert-File $worker $worker
    Assert-File $movie $movie
    Run-Phase Prepare -NativeStation
    Copy-Item -LiteralPath $incoming -Destination $installed -Force
    Run-Phase Accept -NativeStation
    Run-Phase Clean -NativeStation
    if (Test-Path -LiteralPath $workerPath) { throw 'Bundled desktop worker survived thin installation.' }
    if (Test-Path -LiteralPath $moviePath) { throw 'Bundled video survived downgrade.' }
    Assert-File $data $data
    Assert-File $extra $extra
} finally {
    if (Test-Path -LiteralPath $fixture) { Remove-Item -LiteralPath $fixture -Recurse -Force }
}
