#Requires -Version 5.1
[CmdletBinding()]
param(
    [Parameter(Mandatory)][ValidateSet('Install', 'Rollback', 'Start', 'Stop', 'Status')][string]$Action,
    [Parameter(Mandatory)][ValidatePattern('^[0-9a-fA-F]{64}$')][string]$SignerSha256,
    [ValidateSet('community', 'internal')][string]$Edition,
    [string]$Stage,
    [string]$DataDirectory
)

$ErrorActionPreference = 'Stop'
$env:PSModulePath = [IO.Path]::Combine($PSHOME, 'Modules')
Set-StrictMode -Version 3
if (![Environment]::Is64BitProcess) { throw 'Use the 64-bit Windows PowerShell executable.' }

$admin = [Security.Principal.SecurityIdentifier]::new('S-1-5-32-544')
$system = [Security.Principal.SecurityIdentifier]::new('S-1-5-18')
$users = [Security.Principal.SecurityIdentifier]::new('S-1-5-32-545')
$trustedOwners = @($admin.Value, $system.Value, 'S-1-5-80-956008885-3418522649-1831038044-1853292631-2271478464')
$mutableRights = [int64]0x500D0156 # Generic all/write, owner/DACL/delete and file/directory write rights.
$programFiles = [Environment]::GetFolderPath([Environment+SpecialFolder]::ProgramFiles)
$root = Join-Path $programFiles 'DeckLabMachine'
$versions = Join-Path $root 'versions'
$staging = Join-Path $programFiles 'DeckLabMachineStaging'
$selectionPath = Join-Path $root 'active.json'
$lockPath = Join-Path $root 'operation.lock'
$idPattern = '^(community|internal)-[0-9]{1,6}\.[0-9]{1,6}\.[0-9]{1,6}-[0-9a-f]{16}$'

function Assert-ProtectedItem([string]$Path) {
    $item = Get-Item -LiteralPath $Path -Force
    if ($item.Attributes -band [IO.FileAttributes]::ReparsePoint) {
        throw "Reparse point in protected location: $Path"
    }
    $acl = Get-Acl -LiteralPath $Path
    if ($acl.GetOwner([Security.Principal.SecurityIdentifier]).Value -notin $trustedOwners) {
        throw "Untrusted owner on protected location: $Path"
    }
    foreach ($rule in $acl.GetAccessRules($true, $true, [Security.Principal.SecurityIdentifier])) {
        if ($rule.AccessControlType -eq 'Allow' -and
                $rule.IdentityReference.Value -notin $trustedOwners -and
                -not ($rule.PropagationFlags -band [Security.AccessControl.PropagationFlags]::InheritOnly) -and
                ([int64]$rule.FileSystemRights -band $mutableRights)) {
            throw "Write access on protected location: $Path"
        }
    }
}

function Assert-ProtectedPath([string]$Path, [string]$Anchor) {
    $full = [IO.Path]::GetFullPath($Path)
    $bound = $Anchor.TrimEnd('\')
    if ($full -ine $bound -and !$full.StartsWith($bound + '\', [StringComparison]::OrdinalIgnoreCase)) {
        throw "Path is outside the protected machine location: $Path"
    }
    do {
        Assert-ProtectedItem $full
        if ($full -ieq $bound) { break }
        $full = [IO.Path]::GetDirectoryName($full)
    } while ($full)
}

function Assert-Signer([string]$Path) {
    $signature = Get-AuthenticodeSignature -LiteralPath $Path
    if ($signature.Status -ne 'Valid' -or !$signature.SignerCertificate) {
        throw "Windows did not validate the Authenticode signature: $Path"
    }
    $hash = [Security.Cryptography.SHA256]::Create()
    try {
        $fingerprint = [BitConverter]::ToString($hash.ComputeHash($signature.SignerCertificate.RawData)).Replace('-', '')
        if ($fingerprint -ine $SignerSha256) { throw "Unexpected Authenticode publisher: $Path" }
    } finally { $hash.Dispose() }
}

function New-ProtectedSecurity([bool]$Directory) {
    if ($Directory) {
        $access = [Security.AccessControl.DirectorySecurity]::new()
        $inherit = [Security.AccessControl.InheritanceFlags]'ContainerInherit,ObjectInherit'
    } else {
        $access = [Security.AccessControl.FileSecurity]::new()
        $inherit = [Security.AccessControl.InheritanceFlags]::None
    }
    $access.SetOwner($admin)
    $access.SetAccessRuleProtection($true, $false)
    foreach ($principal in @($admin, $system, $users)) {
        $rights = if ($principal -eq $users) { 'ReadAndExecute' } else { 'FullControl' }
        $access.AddAccessRule([Security.AccessControl.FileSystemAccessRule]::new($principal, $rights, $inherit, 'None', 'Allow'))
    }
    return $access
}

function New-ProtectedDirectory([string]$Path) {
    [void][IO.Directory]::CreateDirectory($Path, (New-ProtectedSecurity $true))
    Assert-ProtectedItem $Path
}

function New-ProtectedFile([string]$Path) {
    $security = New-ProtectedSecurity $false
    return [IO.FileStream]::new($Path, [IO.FileMode]::CreateNew, [Security.AccessControl.FileSystemRights]::FullControl,
        [IO.FileShare]::None, 65536, [IO.FileOptions]::None, $security)
}

function Copy-ProtectedFile([string]$Source, [string]$Target) {
    Assert-ProtectedItem $Source
    $inputStream = [IO.File]::Open($Source, 'Open', 'Read', 'Read')
    try {
        $output = New-ProtectedFile $Target
        try { $inputStream.CopyTo($output) } finally { $output.Dispose() }
    } finally { $inputStream.Dispose() }
}

function Copy-ProtectedTree([string]$Source, [string]$Target) {
    Assert-ProtectedItem $Source
    New-ProtectedDirectory $Target
    foreach ($entry in Get-ChildItem -LiteralPath $Source -Force) {
        Assert-ProtectedItem $entry.FullName
        $destination = Join-Path $Target $entry.Name
        if ($entry.PSIsContainer) {
            Copy-ProtectedTree $entry.FullName $destination
        } else {
            Copy-ProtectedFile $entry.FullName $destination
        }
    }
}

function Read-Slot([string]$Directory, [bool]$VerifyFiles) {
    foreach ($item in @($Directory, "$Directory\payload", "$Directory\payload\app",
        "$Directory\payload.cat", "$Directory\payload\machine-release.json",
        "$Directory\payload\DeckLabMachineLauncher.exe", "$Directory\payload\app\decklab.exe",
        "$Directory\payload\app\package-version.txt", "$Directory\payload\app\_internal",
        "$Directory\payload\app\_internal\release-edition.txt")) {
        Assert-ProtectedItem $item
    }
    $catalog = Join-Path $Directory 'payload.cat'
    $payload = Join-Path $Directory 'payload'
    $launcher = Join-Path $payload 'DeckLabMachineLauncher.exe'
    Assert-Signer $catalog
    Assert-Signer $launcher
    if ($VerifyFiles -and (Test-FileCatalog -Path $payload -CatalogFilePath $catalog) -ne 'Valid') {
        throw 'Installed files do not match the signed package catalog.'
    }
    $metadata = Get-Content -LiteralPath "$payload\machine-release.json" -Raw -Encoding UTF8 | ConvertFrom-Json
    if ($metadata.schema -ne 1 -or $metadata.launcher_abi -ne 1 -or $metadata.platform -cne 'windows-amd64' -or
            $metadata.version -cnotmatch '^[0-9]{1,6}\.[0-9]{1,6}\.[0-9]{1,6}$' -or
            $metadata.edition -cnotin @('community', 'internal') -or $metadata.profile -cnotin @('station', 'complete') -or
            $metadata.data_schema -isnot [int] -or $metadata.data_schema -lt 1) {
        throw 'The signed release metadata is unsupported.'
    }
    if ((Get-Content -LiteralPath "$payload\app\package-version.txt" -Raw).Trim() -cne $metadata.version -or
            (Get-Content -LiteralPath "$payload\app\_internal\release-edition.txt" -Raw).Trim() -cne $metadata.edition) {
        throw 'Installed app version or edition does not match the signed release metadata.'
    }
    $digest = (Get-FileHash -LiteralPath $catalog -Algorithm SHA256).Hash.ToLowerInvariant()
    return @{ id = '{0}-{1}-{2}' -f $metadata.edition, $metadata.version, $digest.Substring(0,16)
              edition = $metadata.edition; version = $metadata.version; data_schema = $metadata.data_schema
              launcher = $launcher }
}

function Read-Selection {
    if (!(Test-Path -LiteralPath $selectionPath)) { return $null }
    Assert-ProtectedItem $selectionPath
    $selection = Get-Content -LiteralPath $selectionPath -Raw -Encoding UTF8 | ConvertFrom-Json
    if ($selection.schema -ne 1 -or $selection.current -cnotmatch $idPattern -or
            ($selection.previous -and $selection.previous -cnotmatch $idPattern)) {
        throw 'The protected activation record is invalid.'
    }
    return $selection
}

function Read-SelectedSlot([string]$Id, [bool]$VerifyFiles) {
    $slot = Read-Slot (Join-Path $versions $Id) $VerifyFiles
    if ($slot.id -cne $Id) { throw 'The installed package does not match the selected version.' }
    return $slot
}

function Set-Selection([string]$Current, [string]$Previous) {
    $suffix = [Guid]::NewGuid().ToString('N')
    $next = Join-Path $root ('.activation-' + $suffix)
    $backup = Join-Path $root ('.activation-backup-' + $suffix)
    $stream = New-ProtectedFile $next
    try {
        $record = [ordered]@{ schema = 1; current = $Current; previous = $Previous } | ConvertTo-Json -Compress
        $bytes = [Text.Encoding]::UTF8.GetBytes($record + "`n")
        $stream.Write($bytes, 0, $bytes.Length)
        $stream.Flush($true)
    } finally { $stream.Dispose() }
    if ([IO.File]::Exists($selectionPath)) {
        [IO.File]::Replace($next, $selectionPath, $backup)
        [IO.File]::Delete($backup)
    } else {
        [IO.File]::Move($next, $selectionPath)
    }
}

function Assert-StationStopped([bool]$All = $false) {
    $processes = Get-CimInstance Win32_Process -Filter "Name='decklab.exe' OR Name='DeckLabMachineLauncher.exe'"
    foreach ($process in $processes) {
        if ($All -or !$process.ExecutablePath -or $process.ExecutablePath.StartsWith($root + '\', [StringComparison]::OrdinalIgnoreCase)) {
            throw "The machine station is active or its process owner could not be verified (PID $($process.ProcessId)). Use the normal station stop procedure first."
        }
    }
}

Assert-ProtectedPath $PSCommandPath $programFiles
Assert-ProtectedPath $root $programFiles
Assert-Signer $PSCommandPath
$write = $Action -in @('Install', 'Rollback')
if ($write) {
    $principal = [Security.Principal.WindowsPrincipal]::new([Security.Principal.WindowsIdentity]::GetCurrent())
    if (!$principal.IsInRole($admin)) { throw 'A Windows administrator must change the machine installation.' }
    if (!(Test-Path -LiteralPath $versions)) { New-ProtectedDirectory $versions }
    if (!(Test-Path -LiteralPath $lockPath)) {
        try { (New-ProtectedFile $lockPath).Dispose() } catch [IO.IOException] {
            if (![IO.File]::Exists($lockPath)) { throw }
        }
    }
}
Assert-ProtectedItem $versions
Assert-ProtectedItem $lockPath
$operation = if ($write) { [IO.File]::Open($lockPath, 'Open', 'ReadWrite', 'None') }
             elseif ($Action -eq 'Start') { [IO.File]::Open($lockPath, 'Open', 'Read', 'None') }
             else { [IO.File]::Open($lockPath, 'Open', 'Read', 'Read') }
try {
    $selection = Read-Selection
    if ($Action -eq 'Status') { return $selection }
    if ($Action -in @('Start', 'Stop')) {
        if (!$selection -or !$DataDirectory -or $DataDirectory -notmatch '^[a-zA-Z]:\\') {
            throw 'Choose an installed version and pass the existing absolute DeckLab data directory.'
        }
        $slot = Read-SelectedSlot $selection.current $false
        if ($Action -eq 'Start') { Assert-StationStopped $true }
        $env:DECKLAB_BASE = [IO.Path]::GetFullPath($DataDirectory)
        $launch = @{ FilePath = $slot.launcher; WorkingDirectory = Split-Path -Parent $slot.launcher; PassThru = $true }
        if ($Action -eq 'Stop') { $launch.ArgumentList = '--stop' }
        $process = Start-Process @launch
        if (!$process.WaitForExit(55000) -or $process.ExitCode -ne 0) {
            throw "DeckLab $Action failed (launcher PID $($process.Id)). Check station-bootstrap.log under the selected data directory."
        }
        return @{ state = $(if ($Action -eq 'Start') { 'started' } else { 'stopped' }); version = $slot.version }
    }

    Assert-StationStopped
    $current = if ($selection) { Read-SelectedSlot $selection.current $false } else { $null }
    if ($Action -eq 'Rollback') {
        if (!$selection -or !$selection.previous) { throw 'There is no previous protected version.' }
        $previous = Read-SelectedSlot $selection.previous $true
        if ($previous.edition -cne $current.edition -or $previous.data_schema -ne $current.data_schema) {
            throw 'Whole-package rollback would cross an edition or data schema boundary.'
        }
        Set-Selection $previous.id $current.id
        return @{ state = 'selected'; version = $previous.version }
    }

    if (!$Stage -or !$Edition) { throw 'Pass the protected release staging directory and its edition to install.' }
    $Stage = [IO.Path]::GetFullPath($Stage)
    Assert-ProtectedPath $Stage $staging
    Assert-ProtectedPath $staging $programFiles
    $temporary = Join-Path $versions ('.stage-' + [Guid]::NewGuid().ToString('N'))
    New-ProtectedDirectory $temporary
    try {
        Copy-ProtectedFile (Join-Path $Stage 'payload.cat') (Join-Path $temporary 'payload.cat')
        Copy-ProtectedTree (Join-Path $Stage 'payload') (Join-Path $temporary 'payload')
        $candidate = Read-Slot $temporary $true
        if ($candidate.edition -cne $Edition -or ($current -and $candidate.edition -cne $current.edition)) {
            throw 'The signed package belongs to a different release edition.'
        }
        if ($current -and [Version]$candidate.version -le [Version]$current.version) {
            if ($candidate.id -ceq $current.id) { return @{ state = 'unchanged'; version = $current.version } }
            throw 'The upgrade must be newer than the active version.'
        }
        if ($current -and $candidate.data_schema -lt $current.data_schema) {
            throw 'The upgrade advertises an older data schema than the active package.'
        }
        $destination = Join-Path $versions $candidate.id
        if (Test-Path -LiteralPath $destination) {
            $null = Read-SelectedSlot $candidate.id $true
        } else {
            [IO.Directory]::Move($temporary, $destination)
        }
        $prior = if ($current) { $current.id } else { '' }
        Set-Selection $candidate.id $prior
        return @{ state = 'selected'; version = $candidate.version }
    } finally {
        if (Test-Path -LiteralPath $temporary) { Remove-Item -LiteralPath $temporary -Recurse -Force }
    }
} finally { $operation.Dispose() }
