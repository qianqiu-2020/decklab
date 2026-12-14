#Requires -Version 5.1
param(
    [Parameter(Mandatory)][ValidateSet('Prepare','Rollback','Accept','Clean')][string]$Phase,
    [Parameter(Mandatory)][string]$InstallDir,
    [Parameter(Mandatory)][string]$Scope,
    [Parameter(Mandatory)][ValidatePattern('^[A-Fa-f0-9]{64}$')][string]$ExpectedManifestSHA256,
    [string]$IncomingManifest,
    [string]$FailureNote,
    [switch]$RetirePillowAvif,
    [switch]$NativeTerminalWorker,
    [switch]$NativeStation,
    [switch]$PreserveTitanX
)
$ErrorActionPreference = 'Stop'
Add-Type -Path (Join-Path $PSScriptRoot 'windows-transaction-file.cs')
$utf8 = New-Object Text.UTF8Encoding($false, $true)
$root = [IO.Path]::GetFullPath($InstallDir).TrimEnd('\')
$journal = Join-Path $root '.decklab-retirement-7f0a36e6'
$planFile = Join-Path $journal 'plan.json'
$commitFile = Join-Path $journal 'accepted.json'
$packageManifest = Join-Path $root 'bundle-manifest.json'
$legacyAgentWorker = '_internal/tools/device_agent_worker.py'
$pillowAvif = '_internal/PIL/_avif.cp312-win_amd64.pyd'
$nodeTerminalFiles = @('_internal/runtime/node.exe', '_internal/runtime/LICENSE', '_internal/runtime/source.json',
                       '_internal/decklab_core/terminal_worker.js', '_internal/decklab_core/terminal_snapshot.js')
$goTerminalFiles = @('decklab-terminal-worker.exe', 'source.json', 'Go-LICENSE', 'Go-PATENTS',
                     'xterm-go-LICENSE', 'xterm-headless-LICENSE', 'xterm-serialize-LICENSE') |
    ForEach-Object { '_internal/terminal-worker/' + $_ }
$terminalFiles = $nodeTerminalFiles + $goTerminalFiles
$retainedTerminalFiles = if ($NativeTerminalWorker) { $goTerminalFiles } else { $nodeTerminalFiles }

function Hash-Bytes([byte[]]$Data) {
    $provider = [Security.Cryptography.SHA256]::Create()
    try { return ([BitConverter]::ToString($provider.ComputeHash($Data))).Replace('-','').ToLowerInvariant() }
    finally { $provider.Dispose() }
}
function Read-Object([string]$Path) {
    $json = $utf8.GetString([MigrationFile]::Read($Path)).TrimStart([char]0xfeff)
    return ($json | ConvertFrom-Json)
}
function Assert-Dir([string]$Path) {
    $dir = Get-Item -LiteralPath $Path -Force
    while ($null -ne $dir) {
        if (!(($dir.Attributes -band [IO.FileAttributes]::Directory)) -or ($dir.Attributes -band [IO.FileAttributes]::ReparsePoint)) {
            throw "Redirected migration directory: $Path"
        }
        $dir = $dir.Parent
    }
}
function Exists([string]$Path) {
    try { $null = Get-Item -LiteralPath $Path -Force -ErrorAction Stop; return $true }
    catch [System.Management.Automation.ItemNotFoundException] { return $false }
}
function Save-New([string]$Path, $Value) {
    $data = $utf8.GetBytes(($Value | ConvertTo-Json -Depth 5 -Compress))
    [MigrationFile]::WriteNew($Path, $data)
}
function Remove-Record([string]$Path) {
    $data = [MigrationFile]::Read($Path)
    [MigrationFile]::Remove($Path, (Hash-Bytes $data))
}
function Slot([int]$Number) { return Join-Path $journal ('f{0:D4}' -f $Number) }

function Convert-Inventory([byte[]]$Data) {
    $inventory = $utf8.GetString($Data).TrimStart([char]0xfeff) | ConvertFrom-Json
    if ($inventory.schema -ne 1 -or $inventory.scope -cne 'complete-distribution-files' -or
        $null -eq $inventory.files) {
        throw 'Cannot establish package ownership from its manifest'
    }
    return $inventory.files
}

function Confirm-TitanX([string]$Folder, $PackageFiles, [Version]$InstalledVersion) {
    $directory = Join-Path $root $Folder
    if (!(Exists (Join-Path $directory 'edge.exe'))) { return }
    $manifest = Join-Path $directory 'component-manifest.json'
    $isLegacy = !(Exists $manifest)
    if ($isLegacy) {
        if ($Folder -cne 'titanx' -or (Read-Object (Join-Path $root 'installation.json')).titanx_worker -ne $true) {
            throw 'The installed TitanX worker has no component inventory'
        }
        $files = [ordered]@{}
        foreach ($file in $PackageFiles.PSObject.Properties) {
            if ($file.Name.StartsWith('titanx/', [StringComparison]::Ordinal)) {
                $files[$file.Name.Substring(7)] = $file.Value.sha256
            }
        }
        $component = @{schema=1; component='titanx'; platform='windows-amd64';
            version=$InstalledVersion.ToString(); edition='internal'; files=$files}
    } else {
        $component = Read-Object $manifest
        $files = [ordered]@{}
        foreach ($file in $component.files.PSObject.Properties) { $files[$file.Name] = $file.Value }
    }
    if ($component.schema -ne 1 -or $component.component -cne 'titanx' -or
        $component.platform -cne 'windows-amd64' -or $component.edition -cne 'internal' -or
        $component.version -cnotmatch '^\d+\.\d+\.\d+$' -or [Version]$component.version -gt $InstalledVersion -or
        !$files.Contains('edge.exe') -or $files.Count -gt 8192) {
        throw 'Invalid installed TitanX component inventory'
    }
    foreach ($name in $files.Keys) {
        if (($name -cne 'edge.exe' -and $name -cne 'shell/usr/libexec/decklab/titanx/case-cli' -and
             $name -cnotmatch '^shell/(?:usr/bin|etc|usr/share/licenses)/') -or
            $name -match '[\\:<>"|?*\x00-\x1f]|(?:^|/)(?:[. ]+|[^/]*[. ])(?:/|$)|//|/$' -or
            $files[$name] -cnotmatch '^[a-f0-9]{64}$') {
            throw 'Invalid installed TitanX component file'
        }
        [MigrationFile]::CheckRetained((Join-Path $directory $name), $files[$name])
    }
    if ($isLegacy) {
        Save-New $manifest $component
    }
}

Assert-Dir $root
$allow = Read-Object $Scope
if ($allow.schema -ne 1 -or $null -eq $allow.files) { throw 'Invalid installer retirement scope' }
$approved = New-Object 'System.Collections.Generic.Dictionary[string,string]' ([StringComparer]::Ordinal)
foreach ($entry in $allow.files.PSObject.Properties) {
    if (($entry.Name -cne $pillowAvif -and $entry.Name -cnotin $terminalFiles -and $entry.Name -cnotmatch '^(?:_internal/(?:decklab_[a-z0-9_]+|decklab_core/[A-Za-z0-9_]+|Cryptodome/(?:[A-Za-z0-9_]+/)*[A-Za-z0-9_]+)[.]pyi?|third-party/native-source/(?:[A-Za-z0-9_+.-]+/)*[A-Za-z0-9_+.-]+)$') -or
        $entry.Name -match '(?:^|/)[.]{1,2}(?:/|$)' -or
        (($entry.Name -ceq $pillowAvif -or $entry.Value -cne '') -and $entry.Value -cnotmatch '^[a-f0-9]{64}$')) {
        throw 'Invalid installer retirement member'
    }
    $approved.Add($entry.Name, [string]$entry.Value)
}
function Get-ApprovedFiles([string]$OldManifestSHA256) {
    $reviewed = if ($null -ne $allow.predecessors) {
        $allow.predecessors.PSObject.Properties[$OldManifestSHA256]
    }
    if ($null -eq $reviewed) { return ,$approved }
    $result = New-Object 'System.Collections.Generic.Dictionary[string,string]' ($approved, [StringComparer]::Ordinal)
    foreach ($entry in $reviewed.Value.PSObject.Properties) {
        if ($entry.Name -cnotmatch '^(?:_internal/(?:[A-Za-z0-9_+.-]+/)*[A-Za-z0-9_+.-]+|skills/decklab-board/SKILL(?:[.]zh-CN)?[.]md)$' -or
            $entry.Name -match '(?:^|/)[.]{1,2}(?:/|$)' -or $entry.Value -cnotmatch '^[a-f0-9]{64}$') {
            throw 'Invalid reviewed predecessor retirement member'
        }
        $result.Add($entry.Name, [string]$entry.Value)
    }
    return ,$result
}
# Never infer ownership from a suffix alone. The two reviewed agent worker
# versions can also survive an intervening upgrade that omitted their entry.
$hostFiles = @('decklab.exe', 'installation.json', '_internal/mcp-catalog.json',
               'third-party/mcp-gateway/inventory.json')
function Test-NativeRetirement([string]$Name, [string]$Digest) {
    if (!$NativeStation -or $Name -cnotmatch '^[A-Za-z0-9_+.-]+(?:/[A-Za-z0-9_+.-]+)*$' -or
        $Name -match '(?:^|/)[.]{1,2}(?:/|$)') { return $false }
    if ($Name -ceq $legacyAgentWorker) { return $Digest -cin $allow.legacy_agent_worker_sha256 }
    if ($Name -cmatch '^examples/(?:decklabctl|home_assistant_control|modbus_control_driver|platform_executor|check_station_https|render_station_ingress|ingress_controller_probe)[.]py$') { return $true }
    if ($Name -cin @('Start-decklab-Web.cmd', 'Start-decklab-Backend.cmd', '_internal/static/web-update.js',
                    '_internal/decklab_core/ramboot-root.sh', '_internal/decklab_core/ramboot-buildroot-init.sh',
                    'decklab-mcp-gateway.exe', '_internal/base_library.zip',
                    '_internal/decklab-app-sources.zip', '_internal/pycryptodomex-sources.zip',
                    '_internal/client-downloads.json', '_internal/decklabctl.py',
                    '_internal/serialctl.py', '_internal/seriald_mcp.py',
                    '_internal/pyproject.toml', '_internal/requirements-mcp.txt',
                    'third-party/Python-LICENSE.txt', 'third-party/README.txt',
                    'third-party/native-source.zip', 'third-party/native-source-index.html',
                    'desktop-component/component-manifest.json')) { return $true }
    if ($Name -cmatch '^third-party/(?:[a-z0-9_-]+/[0-9]{3}-[^/]+|sources/paramiko-source[.](?:tar[.]gz|zip)|(?:desktop-runtime|runtime-source|native|mcp-gateway)/.+)$') { return $true }
    if ($Name -cmatch '^(?:desktop-component/)?_internal/(?:desktop-worker|desktop-runtime|aardwolf|vncdotool|twisted|asysocks|asyauth|minikerberos|unicrypto)/.+$') { return $true }
    if ($Name -cmatch '^desktop-component/_internal/third-party/.+$') { return $true }
    if ($Name -cmatch '^_internal/(?:seriald_core|decklab_core|vendor/python|Cryptodome|PIL|certifi|bcrypt|cryptography|nacl|_cffi_backend|charset_normalizer|win32|pywin32_system32|zope|yaml|multidict|frozenlist|yarl|aiohttp|propcache|psutil|_tcl_data|_tk_data|setuptools|pydantic_core|rpds|mcp|mcp_types|uvicorn|[^/]+[.]dist-info)/.+$') { return $true }
    return ($Name -match '^_internal/(?:[^/]+[.]pyd|(?:python3[0-9]*|pyexpat|vcruntime140(?:_1)?|msvcp140|libcrypto-3(?:-x64)?|libssl-3(?:-x64)?|libffi-8|sqlite3|pywintypes[0-9]+|pythoncom[0-9]+|tcl86t|tk86t)[.]dll)$')
}
function Get-DesktopRetirement($Files) {
    $name = 'desktop-component/component-manifest.json'
    $file = Join-Path $root $name
    if (!$NativeStation -or $Files.PSObject.Properties[$name] -or !(Exists $file)) { return }
    $raw = [MigrationFile]::Read($file)
    $component = $utf8.GetString($raw) | ConvertFrom-Json
    if ($component.schema -ne 1 -or $component.component -cne 'desktop' -or $component.platform -cne 'windows-amd64' -or
        $component.edition -cnotin @('internal','community') -or $component.version -cnotmatch '^\d+\.\d+\.\d+$' -or
        !$component.files) { throw 'Unrecognized desktop component. Its files have been preserved.' }
    foreach ($entry in $component.files.PSObject.Properties) {
        $relative = 'desktop-component/' + $entry.Name
        if ($relative -ceq $name -or !(Test-NativeRetirement $relative) -or $entry.Value -cnotmatch '^[a-f0-9]{64}$') {
            throw ('Unrecognized desktop component member: ' + $entry.Name)
        }
        [pscustomobject]@{name=$relative; sha256=$entry.Value}
    }
    [pscustomobject]@{name=$name; sha256=(Hash-Bytes $raw)}
}

function Confirm-NativeOwnership($Rows, $IncomingFiles, $PreviousFiles) {
    $seen = New-Object 'System.Collections.Generic.HashSet[string]' ([StringComparer]::OrdinalIgnoreCase)
    foreach ($name in $hostFiles) {
        if (!$IncomingFiles.PSObject.Properties[$name]) { throw ('Incoming native package missing ' + $name) }
    }
    foreach ($row in $Rows) {
        if (!$seen.Add($row.name) -or $IncomingFiles.PSObject.Properties[$row.name]) {
            throw ('Conflicting previous file: ' + $row.name)
        }
    }
    # Do not follow junctions or scan the workstation data directory.
    $todo = New-Object 'System.Collections.Generic.Stack[string]'
    foreach ($name in @('_internal','desktop-component','decklab-mcp-gateway.exe')) {
        if (Exists (Join-Path $root $name)) { $todo.Push($name) }
    }
    while ($todo.Count) {
        $name = $todo.Pop()
        $item = Get-Item -LiteralPath (Join-Path $root $name) -Force
        if ($item.Attributes -band [IO.FileAttributes]::ReparsePoint) {
            throw ('Redirected application path preserved: ' + $name)
        }
        if ($item.PSIsContainer) {
            foreach ($child in $item.GetFileSystemInfos()) { $todo.Push($name + '/' + $child.Name) }
        } elseif ($name -match '^_internal/desktop-runtime/worker/' -and $IncomingFiles.PSObject.Properties[$name]) {
            # A matching destination name alone does not establish ownership.
            $prior = $PreviousFiles.PSObject.Properties[$name]
            if (!$prior -or $prior.Value.sha256 -cnotmatch '^[a-f0-9]{64}$') {
                throw ('Unrecognized desktop worker file preserved: ' + $name)
            }
            [MigrationFile]::CheckRetained($item.FullName, $prior.Value.sha256)
        } elseif (!$seen.Contains($name)) {
            # Older upgrades replaced the inventory but could leave unrelated
            # Python modules behind. The native host never loads these. Leave
            # them in place without treating the extension as proof of ownership.
            $module = $name -match '[.](?:pyd|pyc?|pyo|pyw|whl|pyz|egg)$'
            $incoming = $IncomingFiles.PSObject.Properties[$name]
            if ($module -and $incoming -and !$PreviousFiles.PSObject.Properties[$name]) {
                throw ('Unrecognized file at replacement path: ' + $name)
            }
            if (!$incoming -and (($module -and $PreviousFiles.PSObject.Properties[$name]) -or
                  $name -match '/python[0-9.]*[.]dll$|^(?:desktop-component/|_internal/desktop-worker/|_internal/desktop-runtime/|decklab-mcp-gateway[.]exe$)')) {
                throw ('Unrecognized previous runtime file preserved: ' + $name)
            }
        }
    }
}

function Read-Plan {
    Assert-Dir $journal
    $p = Read-Object $planFile
    if ($p.schema -ne 1 -or $p.owner -cne 'decklab-legacy-retirement-v1' -or $p.root -ine $root -or
        $p.old_manifest -cnotmatch '^[a-f0-9]{64}$' -or $p.new_manifest -cnotmatch '^[a-f0-9]{64}$' -or
        $null -eq $p.rows) {
        throw 'Unrecognized retirement journal; existing files were preserved'
    }
    $allowedFiles = Get-ApprovedFiles $p.old_manifest
    if ($p.rows.Count -gt 20000 -or (!$NativeStation -and $p.rows.Count -gt $allowedFiles.Count)) { throw 'Journal exceeds package-owned migration scope' }
    $seen = New-Object 'System.Collections.Generic.HashSet[string]' ([StringComparer]::OrdinalIgnoreCase)
    $names = New-Object 'System.Collections.Generic.HashSet[string]' ([StringComparer]::OrdinalIgnoreCase)
    [void]$names.Add('plan.json'); [void]$names.Add('accepted.json')
    for ($i=0; $i -lt $p.rows.Count; $i++) {
        $r = $p.rows[$i]
        $reviewed = $allowedFiles.ContainsKey([string]$r.name)
        if ((!$reviewed -and !(Test-NativeRetirement $r.name $r.sha256)) -or !$seen.Add($r.name) -or
            $r.sha256 -cnotmatch '^[a-f0-9]{64}$' -or
            ($reviewed -and $allowedFiles[$r.name] -ne '' -and $allowedFiles[$r.name] -cne $r.sha256)) {
            throw 'Journal exceeds package-owned migration scope'
        }
        [void]$names.Add(('f{0:D4}' -f $i))
    }
    foreach ($item in (Get-ChildItem -LiteralPath $journal -Force)) {
        if ($item.PSIsContainer -or ($item.Attributes -band [IO.FileAttributes]::ReparsePoint) -or !$names.Contains($item.Name)) {
            throw 'Unrecognized entry in retirement journal; preserved for inspection'
        }
    }
    return $p
}
function Get-OwnedFiles([byte[]]$Data, [string]$OldManifestSHA256, $IncomingFiles) {
    $oldFiles = Convert-Inventory $Data
    $allowedFiles = Get-ApprovedFiles $OldManifestSHA256
    Get-DesktopRetirement $oldFiles
    # 1.19.153 stopped shipping this file without removing existing copies.
    # Only supplement a Python bundle's inventory when the entry is absent.
    # Listed files still have to match their own manifest during preflight.
    if ($NativeStation -and $IncomingFiles -and $oldFiles.PSObject.Properties['_internal/base_library.zip'] -and
        !$oldFiles.PSObject.Properties[$legacyAgentWorker] -and !$IncomingFiles.PSObject.Properties[$legacyAgentWorker]) {
        $path = Join-Path $root $legacyAgentWorker
        if (Exists $path) {
            $digest = Hash-Bytes ([MigrationFile]::Read($path))
            if (Test-NativeRetirement $legacyAgentWorker $digest) {
                [pscustomobject]@{name=$legacyAgentWorker; sha256=$digest}
            }
        }
    }
    foreach ($entry in $oldFiles.PSObject.Properties) {
        $reviewed = $allowedFiles.ContainsKey($entry.Name)
        if ((!$reviewed -and !(Test-NativeRetirement $entry.Name $entry.Value.sha256)) -or $entry.Name -cin $retainedTerminalFiles -or
            ($null -ne $IncomingFiles -and $IncomingFiles.PSObject.Properties[$entry.Name])) { continue }
        $digest = [string]$entry.Value.sha256
        # Some packages still ship this codec. Retire only the known old payload when Setup omits it.
        if ($entry.Name -ceq $pillowAvif -and (!$RetirePillowAvif -or $allowedFiles[$entry.Name] -cne $digest)) {
            continue
        }
        if ($digest -cnotmatch '^[a-f0-9]{64}$' -or
            ($reviewed -and $allowedFiles[$entry.Name] -ne '' -and $allowedFiles[$entry.Name] -cne $digest)) {
            throw "Old package checksum outside reviewed scope: $($entry.Name)"
        }
        [pscustomobject]@{name=$entry.Name; sha256=$digest}
    }
}
function Restore($Plan) {
    $errors = @()
    for ($i=$Plan.rows.Count-1; $i -ge 0; $i--) {
        $row = $Plan.rows[$i]
        $from = Slot $i
        $to = Join-Path $root $row.name
        try {
            if (Exists $from) { [MigrationFile]::Move($from, $to, $row.sha256) }
            else { [MigrationFile]::Check($to, $row.sha256) }
        } catch { $errors += ($row.name + ': ' + $_.Exception.Message) }
    }
    if ($errors.Count) { throw ('Restore incomplete. Original bytes kept in the journal. ' + ($errors -join ' | ')) }
}
function Already-Accepted($Plan) {
    if (!(Exists $commitFile)) { return $false }
    $record = Read-Object $commitFile
    if ($record.manifest -cne $Plan.new_manifest -or $record.plan -cne (Hash-Bytes ([MigrationFile]::Read($planFile)))) {
        throw 'Unrecognized acceptance marker'
    }
    return $true
}
function Clean-Accepted($Plan) {
    if (!(Already-Accepted $Plan)) { throw 'Cannot discard an unaccepted backup' }
    # A durable marker certifies a prior commit; never infer acceptance from
    # the mere presence of a partly installed manifest.
    for ($i=0; $i -lt $Plan.rows.Count; $i++) {
        $path = Slot $i
        if (Exists $path) { [MigrationFile]::Remove($path, $Plan.rows[$i].sha256) }
    }
    if ($NativeStation) {
        # Remove only empty package directories after the durable commit.
        $parents = @{}
        foreach ($row in $Plan.rows) {
            $parent = [IO.Path]::GetDirectoryName((Join-Path $root $row.name))
            while ($parent -and $parent -ine $root) {
                $parents[$parent] = $true
                $parent = [IO.Path]::GetDirectoryName($parent)
            }
        }
        foreach ($folder in ($parents.Keys | Sort-Object -Descending)) {
            if (Exists $folder) {
                Assert-Dir $folder
                if (![IO.Directory]::GetFileSystemEntries($folder).Length) { [IO.Directory]::Delete($folder, $false) }
            }
        }
    }
    # Atomic directory rename makes a crash during final metadata removal
    # distinguishable from a transaction still awaiting commit/rollback.
    Close-Plan $Plan
}
function Close-Plan($Plan) {
    $closed = $journal + '.closed'
    if (Exists $closed) { Remove-Closed }
    [IO.Directory]::Move($journal, $closed)
    Remove-Closed
}
function Remove-Closed {
    $closed = $journal + '.closed'
    if (!(Exists $closed)) { return }
    Assert-Dir $closed
    foreach ($entry in (Get-ChildItem -LiteralPath $closed -Force)) {
        if ($entry.PSIsContainer -or ($entry.Attributes -band [IO.FileAttributes]::ReparsePoint) -or
            $entry.Name -cnotin @('accepted.json','plan.json')) {
            throw 'Closed journal has an unexpected entry'
        }
    }
    $planPath = Join-Path $closed 'plan.json'
    $markerPath = Join-Path $closed 'accepted.json'
    if (Exists $planPath) {
        $saved = Read-Object $planPath
        if ($saved.schema -ne 1 -or $saved.owner -cne 'decklab-legacy-retirement-v1' -or $saved.root -ine $root) {
            throw 'Closed journal ownership does not match'
        }
        if (Exists $markerPath) {
            $mark = Read-Object $markerPath
            if ($mark.plan -cne (Hash-Bytes ([MigrationFile]::Read($planPath))) -or $mark.manifest -cne $saved.new_manifest) {
                throw 'Closed journal marker does not match its plan'
            }
            Remove-Record $markerPath
        }
        Remove-Record $planPath
    } elseif (Exists $markerPath) { throw 'Closed journal has an unowned acceptance marker' }
    [IO.Directory]::Delete($closed, $false)
}
function Publish-Plan($Plan) {
    $tmp = $journal + '.new-' + [Guid]::NewGuid().ToString('N')
    $null = [IO.Directory]::CreateDirectory($tmp)
    try {
        Save-New (Join-Path $tmp 'plan.json') $Plan
        [IO.Directory]::Move($tmp, $journal)
    } finally {
        if ([IO.Directory]::Exists($tmp)) {
            $pending = Join-Path $tmp 'plan.json'
            if (Exists $pending) { Remove-Record $pending }
            [IO.Directory]::Delete($tmp, $false)
        }
    }
}
try {
    Remove-Closed
    $plan = $null
    if (Exists $journal) { $plan = Read-Plan }
    if ($Phase -eq 'Prepare') {
        if ($PreserveTitanX) {
            $edition = $utf8.GetString([MigrationFile]::Read((Join-Path $root '_internal/release-edition.txt'))).Trim()
            if ($edition -cne 'internal') { throw 'Only an internal station can carry forward TitanX' }
            $version = $utf8.GetString([MigrationFile]::Read((Join-Path $root 'package-version.txt'))).Trim()
            if ($version -cnotmatch '^\d+\.\d+\.\d+$') { throw 'Unrecognized installed version' }
            $inventory = Convert-Inventory ([MigrationFile]::Read($packageManifest))
            Confirm-TitanX 'titanx' $inventory ([Version]$version)
            Confirm-TitanX 'titanx-component' $inventory ([Version]$version)
        }
        if ($plan -and (Already-Accepted $plan)) { Clean-Accepted $plan; $plan = $null }
        if ($plan) {
            # Replay recovery even when the previous setup was killed, then
            # re-stage its old inventory if the installer already replaced it.
            Restore $plan
            if ($plan.new_manifest -ine $ExpectedManifestSHA256) {
                if ((Hash-Bytes ([MigrationFile]::Read($packageManifest))) -ne $plan.old_manifest) {
                    throw 'Resume the interrupted installer before changing versions'
                }
                Close-Plan $plan
                $plan = $null
            }
        }
        if (!$plan) {
            if (!(Exists $packageManifest)) { exit 0 }
            $oldBytes = [MigrationFile]::Read($packageManifest)
            $oldHash = Hash-Bytes $oldBytes
            $incomingFiles = $null
            if ($IncomingManifest) {
                $incomingBytes = [MigrationFile]::Read($IncomingManifest)
                if ((Hash-Bytes $incomingBytes) -ine $ExpectedManifestSHA256) {
                    throw 'Incoming inventory differs from the compiled manifest'
                }
                $incomingFiles = Convert-Inventory $incomingBytes
            } elseif ($null -ne $allow.predecessors -and $allow.predecessors.PSObject.Properties[$oldHash]) {
                throw 'Reviewed predecessor migration requires the incoming inventory'
            }
            $rows = @(Get-OwnedFiles $oldBytes $oldHash $incomingFiles | Sort-Object -Property name)
            if ($rows.Count -gt 20000) { throw 'Too many files in previous runtime' }
            if ($NativeStation) {
                if (!$incomingFiles) { throw 'Native retirement requires the incoming inventory' }
                Confirm-NativeOwnership $rows $incomingFiles (Convert-Inventory $oldBytes)
            }
            if (!$rows.Count) { exit 0 }
            # No file moves until every old member has passed read/write-delete
            # sharing, regular-file, ownership and checksum checks.
            foreach ($row in $rows) {
                try { [MigrationFile]::Check((Join-Path $root $row.name), $row.sha256) }
                catch { throw ('Cannot retire ' + $row.name + ': ' + $_.Exception.Message) }
            }
            $plan = [pscustomobject]@{schema=1; owner='decklab-legacy-retirement-v1'; root=$root
                old_manifest=$oldHash; new_manifest=$ExpectedManifestSHA256.ToLowerInvariant(); rows=$rows}
            Publish-Plan $plan
        }
        try {
            for ($i=0; $i -lt $plan.rows.Count; $i++) {
                $row = $plan.rows[$i]
                [MigrationFile]::Move((Join-Path $root $row.name), (Slot $i), $row.sha256)
            }
        } catch {
            $cause = $_.Exception.Message
            Restore $plan
            if ((Hash-Bytes ([MigrationFile]::Read($packageManifest))) -ceq $plan.old_manifest) { Close-Plan $plan }
            throw ('Retirement stopped before installation: ' + $cause)
        }
    } elseif ($null -eq $plan) { exit 0 }
    elseif ($Phase -eq 'Rollback') {
        if (Already-Accepted $plan) { Clean-Accepted $plan }
        else {
            Restore $plan
            if ((Exists $packageManifest) -and (Hash-Bytes ([MigrationFile]::Read($packageManifest))) -ceq $plan.old_manifest) {
                Close-Plan $plan
            }
        }
    } elseif ($Phase -eq 'Accept') {
        if ($plan.new_manifest -ine $ExpectedManifestSHA256 -or
            (Hash-Bytes ([MigrationFile]::Read($packageManifest))) -ine $ExpectedManifestSHA256) {
            throw 'New package manifest did not reach its compiled hash; keeping backups'
        }
        if (!(Already-Accepted $plan)) {
            $installed = Read-Object $packageManifest
            if ($NativeStation) {
                foreach ($name in $hostFiles) {
                    $member = $installed.files.PSObject.Properties[$name]
                    if (!$member) { throw ('Missing native replacement: ' + $name) }
                    [MigrationFile]::CheckRetained((Join-Path $root $name), $member.Value.sha256)
                }
            }
            $terminalReplacements = @()
            if ($NativeTerminalWorker -or @($plan.rows | Where-Object { $_.name -cin $terminalFiles }).Count) {
                $terminalReplacements = $retainedTerminalFiles
            }
            foreach ($replacement in (@('_internal/decklab-app-sources.zip','_internal/pycryptodomex-sources.zip',
                                         'third-party/native-source.zip','third-party/native-source-index.html') + $terminalReplacements)) {
                $entry = $installed.files.PSObject.Properties[$replacement]
                if ((!$entry -and $replacement -cin $terminalReplacements) -or
                    ($entry -and (Hash-Bytes ([MigrationFile]::Read((Join-Path $root $replacement)))) -cne $entry.Value.sha256)) {
                    throw ('Installed replacement differs from its compiled manifest: ' + $replacement)
                }
            }
            for ($i=0; $i -lt $plan.rows.Count; $i++) {
                $row=$plan.rows[$i]
                if (Exists (Join-Path $root $row.name)) { throw ('Retired path is occupied again: ' + $row.name) }
                [MigrationFile]::Check((Slot $i), $row.sha256)
            }
            # A partial marker must never be interpreted as a valid commit.
            Save-New $commitFile ([ordered]@{manifest=$plan.new_manifest; plan=(Hash-Bytes ([MigrationFile]::Read($planFile)))})
        }
    } elseif ($Phase -eq 'Clean') { Clean-Accepted $plan }
    exit 0
} catch {
    $message = $_.Exception.Message
    if ($FailureNote) {
        try { [IO.File]::WriteAllText($FailureNote, $message, (New-Object Text.UTF8Encoding($true))) } catch {}
    }
    [Console]::Error.WriteLine($message)
    exit 1
}
