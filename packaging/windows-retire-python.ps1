# Retire only old manifest entries whose packaged sources were relocated.
param([Parameter(Mandatory=$true)][string]$InstallDir,
      [Parameter(Mandatory=$true)][string]$Inventory)
$ErrorActionPreference = 'Stop'
$manifest = Get-Content -Raw -LiteralPath $inventory | ConvertFrom-Json
if ($manifest.schema -ne 1 -or $manifest.scope -ne 'complete-distribution-files') {
    throw 'Unexpected previous package inventory'
}
foreach ($path in @($InstallDir, (Join-Path $InstallDir '_internal'), (Join-Path $InstallDir '_internal\decklab_core'), $inventory)) {
    if ((Get-Item -LiteralPath $path -Force).Attributes -band [IO.FileAttributes]::ReparsePoint) {
        throw 'Application inventory or directory has been redirected'
    }
}
$keep = @('_internal/decklab_core/board_case_target.py', '_internal/decklab_core/desktop_lxqt_target.py',
          '_internal/decklab_core/desktop_gnome_target.py', '_internal/decklab_core/onie_target.py',
          '_internal/decklab_core/ssh_pty.py', '_internal/decklabctl.py')
# Only source names in the newly installed archive qualify for Cryptodome retirement.
$archivePath = Join-Path $InstallDir '_internal/pycryptodomex-sources.zip'
if ((Get-Item -LiteralPath $archivePath -Force).Attributes -band [IO.FileAttributes]::ReparsePoint) {
    throw 'Cryptodome source archive has been redirected'
}
Add-Type -AssemblyName System.IO.Compression.FileSystem
$archive = [System.IO.Compression.ZipFile]::OpenRead($archivePath)
$cryptoNames = New-Object 'System.Collections.Generic.HashSet[string]'
try {
    foreach ($member in $archive.Entries) {
        if ($member.FullName -cnotmatch '^Cryptodome/(?:[A-Za-z0-9_]+/)*[A-Za-z0-9_]+[.]pyi?$' -or
            !$cryptoNames.Add('_internal/' + $member.FullName)) {
            throw 'Invalid member of Cryptodome source archive'
        }
    }
} finally { $archive.Dispose() }
$checkedDirs = New-Object 'System.Collections.Generic.HashSet[string]'
$rootPath = (Get-Item -LiteralPath $InstallDir -Force).FullName
$retired = foreach ($entry in $manifest.files.psobject.Properties) {
    $name = $entry.Name
    $retireApp = $name -cnotin $keep -and $name -cmatch '^_internal/(decklab_windows|decklab_demo|decklab_mcp|decklab_core/[a-zA-Z_][a-zA-Z0-9_]*)[.]py$'
    if (!$retireApp -and !$cryptoNames.Contains($name)) { continue }
    $path = Join-Path $InstallDir $name
    if (!(Test-Path -LiteralPath $path)) { continue }
    $parent = [IO.Path]::GetDirectoryName($path)
    while ($parent -ne $rootPath -and $checkedDirs.Add($parent)) {
        $dir = Get-Item -Force -LiteralPath $parent
        if (!$dir.PSIsContainer -or ($dir.Attributes -band [IO.FileAttributes]::ReparsePoint)) {
            throw "Previous packaged directory was redirected: $parent"
        }
        $parent = [IO.Path]::GetDirectoryName($dir.FullName)
    }
    $item = Get-Item -Force -LiteralPath $path
    if ($item.PSIsContainer -or ($item.Attributes -band [IO.FileAttributes]::ReparsePoint) -or
        $entry.Value.sha256 -cnotmatch '^[a-f0-9]{64}$' -or
        (Get-FileHash -LiteralPath $path).Hash -ne $entry.Value.sha256) {
        throw "Previous packaged source was modified or redirected: $name"
    }
    $path
}
foreach ($path in $retired) { Remove-Item -Force -LiteralPath $path }
