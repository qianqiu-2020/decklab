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
function Run-Phase([string]$Phase, [bool]$Succeeds = $true) {
    $arguments = @('-NoProfile', '-NonInteractive', '-ExecutionPolicy', 'Bypass',
        '-File', ('"' + $script + '"'), '-Phase', $Phase, '-InstallDir', ('"' + $app + '"'),
        '-Scope', ('"' + $scope + '"'), '-ExpectedManifestSHA256', $incomingHash,
        '-IncomingManifest', ('"' + $incoming + '"'), '-FailureNote', ('"' + $note + '"'))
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
} finally {
    if (Test-Path -LiteralPath $fixture) { Remove-Item -LiteralPath $fixture -Recurse -Force }
}
