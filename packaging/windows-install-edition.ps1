# Check the destination before Inno Setup closes or replaces a running host.
param([Parameter(Mandatory=$true)][string]$InstallDir,
      [Parameter(Mandatory=$true)][ValidateSet('community','internal')][string]$Edition)
$ErrorActionPreference = 'Stop'
$resources = Join-Path $InstallDir '_internal'
$marker = Join-Path $resources 'release-edition.txt'
$channel = Join-Path $resources 'update-channel.json'
$inventory = Join-Path $InstallDir 'bundle-manifest.json'
if (Test-Path -LiteralPath $marker) {
    if ((Get-Content -Raw -LiteralPath $marker).Trim() -cne $Edition) { exit 1 }
}
if (Test-Path -LiteralPath $inventory) {
    $manifest = Get-Content -Raw -LiteralPath $inventory | ConvertFrom-Json
    $files = $manifest.files.psobject.Properties.Name
    if ($manifest.schema -ne 1 -or $manifest.scope -ne 'complete-distribution-files' -or
        'decklab.exe' -notin $files) { exit 1 }
    # Legacy releases have no edition marker. The build inventory records
    # the original channel even if its installed file was removed.
    $internal = '_internal/update-channel.json' -in $files
    if (Test-Path -LiteralPath $channel) { $internal = $true }
    if ($internal -ne ($Edition -eq 'internal')) { exit 1 }
} elseif ((Test-Path -LiteralPath (Join-Path $resources 'base_library.zip')) -or
          (Get-ChildItem -LiteralPath $resources -Filter 'python*.dll' -File -ErrorAction SilentlyContinue)) {
    # Without the old manifest the retirement transaction cannot prove ownership.
    exit 1
} elseif (Test-Path -LiteralPath $channel) {
    if ($Edition -ne 'internal') { exit 1 }
} elseif (!(Test-Path -LiteralPath $marker)) {
    exit 1
}
exit 0
