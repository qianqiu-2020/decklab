#Requires -Version 5.1
# Installer-only. The verified byte array, never a re-opened path, is imported.
param([Parameter(Mandatory=$true)][string]$Certificate,
      [Parameter(Mandatory=$true)][ValidatePattern('^[0-9A-Fa-f]{64}$')][string]$Sha256,
      [switch]$CheckOnly)

$ErrorActionPreference = 'Stop'

function Test-StationCertificate([string]$Store, [string]$Location, [byte[]]$Der) {
    $certs = [Security.Cryptography.X509Certificates.X509Store]::new($Store, $Location)
    try {
        $certs.Open([Security.Cryptography.X509Certificates.OpenFlags]::ReadOnly)
        foreach ($candidate in $certs.Certificates) {
            if ([Linq.Enumerable]::SequenceEqual([byte[]]$candidate.RawData, $Der)) { return $true }
        }
        return $false
    } finally { $certs.Close() }
}

function Get-StationTrust([byte[]]$Der) {
    # Windows exposes policy and enterprise roots through these logical stores.
    # Explicit distrust wins even if the same certificate is in both stores.
    foreach ($name in @('Disallowed', 'Root')) {
        foreach ($scope in @('LocalMachine', 'CurrentUser')) {
            if (Test-StationCertificate $name $scope $Der) { return $name }
        }
    }
    return 'Missing'
}

function Add-StationCertificate([Security.Cryptography.X509Certificates.X509Certificate2]$Cert) {
    # Let Windows handle consent in the signed-in user's desktop.
    $store = [Security.Cryptography.X509Certificates.X509Store]::new('Root', 'CurrentUser')
    try {
        $store.Open([Security.Cryptography.X509Certificates.OpenFlags]::ReadWrite)
        $store.Add($Cert)
    } finally { $store.Close() }
}

function Install-StationRoot([byte[]]$Der, [bool]$Interactive) {
    $hash = [Security.Cryptography.SHA256]::Create()
    try { $actual = [BitConverter]::ToString($hash.ComputeHash($Der)).Replace('-', '') }
    finally { $hash.Dispose() }
    if ($actual -ine $Sha256) { return 1 }
    $cert = [Security.Cryptography.X509Certificates.X509Certificate2]::new($Der)
    if ($cert.HasPrivateKey -or $cert.NotBefore -gt [DateTime]::Now -or $cert.NotAfter -le [DateTime]::Now -or
        -not [Linq.Enumerable]::SequenceEqual([byte[]]$cert.RawData, $Der) -or
        -not $cert.Extensions['2.5.29.19'].CertificateAuthority) { return 1 }
    switch (Get-StationTrust $Der) {
        'Root' { return 0 }
        'Missing' {
            if (-not $Interactive) { return 2 }
            # Read back even if the dialog was dismissed or its result was
            # lost. Never retry or fall back to a machine-wide import.
            try { Add-StationCertificate $cert } catch { }
            if ((Get-StationTrust $Der) -eq 'Root') { return 0 }
        }
    }
    return 2
}

try {
    if ((Get-Item -LiteralPath $Certificate -Force).Length -gt 131072) { exit 1 }
    exit (Install-StationRoot ([IO.File]::ReadAllBytes($Certificate)) ([Environment]::UserInteractive -and -not $CheckOnly))
} catch { exit 3 }
