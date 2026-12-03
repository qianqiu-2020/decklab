#Requires -Version 5.1
[CmdletBinding()]
param(
    [Parameter(Mandatory)][string]$Application,
    [Parameter(Mandatory)][string]$Launcher,
    [Parameter(Mandatory)][ValidatePattern('^[0-9a-fA-F]{40}$')][string]$CertificateThumbprint,
    [Parameter(Mandatory)][ValidateSet('station', 'complete')][string]$Profile,
    [Parameter(Mandatory)][ValidateRange(1, 2147483647)][int]$DataSchema,
    [Parameter(Mandatory)][string]$Output,
    [uri]$TimestampServer
)
$ErrorActionPreference = 'Stop'
$env:PSModulePath = [IO.Path]::Combine($PSHOME, 'Modules')
Set-StrictMode -Version 3

$application = (Resolve-Path -LiteralPath $Application).ProviderPath
$launcher = (Resolve-Path -LiteralPath $Launcher).ProviderPath
$destination = [IO.Path]::GetFullPath($Output)
if (Test-Path -LiteralPath $destination) { throw 'Machine delivery requires a new output directory.' }
if ($destination.StartsWith($application.TrimEnd('\') + '\', [StringComparison]::OrdinalIgnoreCase)) {
    throw 'Choose an output directory outside the application build.'
}
$certificate = Get-Item -LiteralPath "Cert:/CurrentUser/My/$CertificateThumbprint"
if (!$certificate.HasPrivateKey) { throw 'The selected code-signing certificate has no accessible signing key.' }
$version = (Get-Content -LiteralPath "$application/package-version.txt" -Raw).Trim()
$edition = (Get-Content -LiteralPath "$application/_internal/release-edition.txt" -Raw).Trim()
if ($version -cnotmatch '^[0-9]{1,6}\.[0-9]{1,6}\.[0-9]{1,6}$' -or $edition -cnotin @('community', 'internal')) {
    throw 'The station build is missing valid version or edition metadata.'
}
$installation = Get-Content -LiteralPath "$application/installation.json" -Raw -Encoding UTF8 | ConvertFrom-Json
if ($installation.profile -cne $Profile -or ($TimestampServer -and $TimestampServer.Scheme -cne 'https')) {
    throw 'The build profile must match the package and any timestamp server must use HTTPS.'
}
$manifest = Get-Content -LiteralPath "$application/bundle-manifest.json" -Raw -Encoding UTF8 | ConvertFrom-Json
if ($manifest.schema -ne 1 -or $manifest.scope -ne 'complete-distribution-files') {
    throw 'An exact distribution file manifest is required.'
}

function Sign-And-Check([string]$File) {
    $signing = @{ LiteralPath = $File; Certificate = $certificate; HashAlgorithm = 'SHA256' }
    if ($TimestampServer) { $signing.TimestampServer = $TimestampServer.AbsoluteUri }
    Set-AuthenticodeSignature @signing | Out-Null
    $signature = Get-AuthenticodeSignature -LiteralPath $File
    if ($signature.Status -ne 'Valid' -or !$signature.SignerCertificate -or
            $signature.SignerCertificate.Thumbprint -ine $CertificateThumbprint) {
        throw "Windows could not validate the expected publisher on $File"
    }
}

$parent = [IO.Path]::GetDirectoryName($destination)
[void][IO.Directory]::CreateDirectory($parent)
$staged = Join-Path $parent ('.decklab-machine-build-' + [Guid]::NewGuid().ToString('N'))
try {
    $payload = Join-Path $staged 'payload'
    $app = Join-Path $payload 'app'
    [void][IO.Directory]::CreateDirectory($app)
    foreach ($entry in $manifest.files.PSObject.Properties) {
        $name = $entry.Name
        $parts = $name.Split('/')
        if ($name -notmatch '^[^:\\]+$' -or ($parts -contains '..') -or ($parts -contains '') -or
                ($parts -contains '.') -or $parts[0] -in @('data', 'logs')) {
            throw "Unexpected package path: $name"
        }
        $source = Join-Path $application $name
        $path = $source
        do {
            if ((Get-Item -LiteralPath $path -Force).Attributes -band [IO.FileAttributes]::ReparsePoint) {
                throw "A packaged path is a reparse point: $name"
            }
            if ($path -ieq $application) { break }
            $path = [IO.Path]::GetDirectoryName($path)
        } while ($path)
        $target = Join-Path $app $name
        [void][IO.Directory]::CreateDirectory([IO.Path]::GetDirectoryName($target))
        [IO.File]::Copy($source, $target)
        if ((Get-FileHash -LiteralPath $target -Algorithm SHA256).Hash -ine $entry.Value.sha256 -or
                (Get-Item -LiteralPath $target).Length -ne $entry.Value.size) {
            throw "A packaged file does not match the distribution manifest: $name"
        }
    }
    foreach ($file in @("$app/decklab.exe", "$app/package-version.txt", "$app/_internal/release-edition.txt")) {
        if (!(Test-Path -LiteralPath $file -PathType Leaf)) { throw "Station manifest omits $file" }
    }
    $bootstrap = Join-Path $payload 'DeckLabMachineLauncher.exe'
    [IO.File]::Copy($launcher, $bootstrap)
    Sign-And-Check $bootstrap
    [ordered]@{ schema = 1; launcher_abi = 1; platform = 'windows-amd64'; edition = $edition;
                version = $version; profile = $Profile; data_schema = $DataSchema } |
        ConvertTo-Json -Compress | Set-Content -LiteralPath "$payload/machine-release.json" -Encoding ASCII

    $catalog = Join-Path $staged 'payload.cat'
    New-FileCatalog -Path $payload -CatalogFilePath $catalog -CatalogVersion 2.0 | Out-Null
    Sign-And-Check $catalog
    if ((Test-FileCatalog -Path $payload -CatalogFilePath $catalog) -ne 'Valid') {
        throw 'The newly signed machine catalog does not match its files.'
    }
    $manager = Join-Path $staged 'Manage-DeckLabMachine.ps1'
    [IO.File]::Copy((Join-Path $PSScriptRoot 'Manage-DeckLabMachine.ps1'), $manager)
    Sign-And-Check $manager

    $sha256 = [Security.Cryptography.SHA256]::Create()
    try {
        $publisher = [BitConverter]::ToString($sha256.ComputeHash($certificate.RawData)).Replace('-', '')
    } finally { $sha256.Dispose() }

    [IO.Directory]::Move($staged, $destination)
    [ordered]@{ version = $version; edition = $edition; publisher_sha256 = $publisher; path = $destination } |
        ConvertTo-Json -Compress
} finally {
    if (Test-Path -LiteralPath $staged) { Remove-Item -LiteralPath $staged -Recurse -Force }
}
