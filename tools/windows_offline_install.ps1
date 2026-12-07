param(
    [ValidateSet('Verify', 'InstallDeckLab', 'InstallWsl', 'InstallDocker', 'InstallRancherDesktop', 'LoadHermes')]
    [string]$Action = 'Verify',
    [string]$DeckLabPath
)
$ErrorActionPreference = 'Stop'
$Version = '@DECKLAB_VERSION@'
$Edition = '@DECKLAB_EDITION@'
$DeckLabExeSha256 = '@DECKLAB_EXE_SHA256@'
$Files = @{
# RELEASE_FILES
}

function Get-AssetSha256([string]$Path) {
    $sha = [Security.Cryptography.SHA256]::Create()
    try {
        $stream = [IO.File]::OpenRead($Path)
        try {
            [BitConverter]::ToString($sha.ComputeHash($stream)).Replace('-', '')
        } finally { $stream.Dispose() }
    } finally { $sha.Dispose() }
}

function Get-CheckedAsset([string]$Role) {
    $entry = $Files[$Role]
    if (-not $entry) { throw "This kit does not contain the $Role installer." }
    $path = Join-Path $PSScriptRoot $entry.Name
    $item = Get-Item -LiteralPath $path
    if ($item.PSIsContainer -or ($item.Attributes -band [IO.FileAttributes]::ReparsePoint) -or
        $item.Length -ne $entry.Size -or (Get-AssetSha256 $path) -ne $entry.Sha256) {
        throw "Windows offline kit asset differs from the checked release: $($entry.Name)"
    }
    $path
}

function Assert-Publisher([string]$Path, [string[]]$Names) {
    $signature = Get-AuthenticodeSignature -LiteralPath $Path
    if ($signature.Status -ne 'Valid' -or -not $signature.SignerCertificate -or -not $signature.TimeStamperCertificate) {
        throw "Windows could not validate the vendor Authenticode signature: $Path"
    }
    $name = $signature.SignerCertificate.GetNameInfo([Security.Cryptography.X509Certificates.X509NameType]::SimpleName, $false)
    if ($name -notin $Names) {
        throw "Unexpected Authenticode publisher: $name"
    }
}

$isAmd64 = ($env:PROCESSOR_ARCHITECTURE -eq 'AMD64' -and -not $env:PROCESSOR_ARCHITEW6432)
if (-not $isAmd64) {
    throw 'This kit requires native amd64 Windows PowerShell.'
}
if ($Action -in @('InstallDeckLab', 'InstallDocker', 'InstallRancherDesktop') -and (Get-Process -Id $PID).SessionId -eq 0) {
    throw 'Run this action from the signed-in Windows desktop. The installer needs a visible window.'
}

switch ($Action) {
    'Verify' {
        foreach ($role in ($Files.Keys | Sort-Object)) {
            $asset = Get-CheckedAsset $role
            if ($role -eq 'docker') { Assert-Publisher $asset @('Docker Inc', 'Docker Inc.') }
            if ($role -eq 'rancher') { Assert-Publisher $asset @('SUSE LLC') }
            if ($role -eq 'wsl') { Assert-Publisher $asset @('Microsoft Corporation') }
            Write-Output "$role OK"
        }
    }
    'InstallDeckLab' {
        $setup = Get-CheckedAsset 'setup'
        # The existing GUI installer checks the previous release edition and install directory.
        $result = Start-Process -FilePath $setup -Wait -PassThru
        if ($result.ExitCode -ne 0) { throw "DeckLab setup exit code $($result.ExitCode)" }
    }
    'InstallWsl' {
        $msi = Get-CheckedAsset 'wsl'
        Assert-Publisher $msi @('Microsoft Corporation')
        $result = Start-Process -FilePath (Join-Path $env:SystemRoot 'System32\msiexec.exe') -Wait -PassThru `
            -ArgumentList "/i `"$msi`" /norestart"
        if ($result.ExitCode -eq 3010) {
            Write-Output 'Restart Windows before continuing.'
        } elseif ($result.ExitCode -ne 0) {
            throw "WSL MSI exit code $($result.ExitCode)"
        }
    }
    'InstallDocker' {
        $dockerSetup = Get-CheckedAsset 'docker'
        Assert-Publisher $dockerSetup @('Docker Inc', 'Docker Inc.')
        & (Join-Path $env:SystemRoot 'System32\wsl.exe') --version
        if ($LASTEXITCODE -ne 0) { throw 'Install WSL and enable Virtual Machine Platform first.' }
        $result = Start-Process -FilePath $dockerSetup -Wait -PassThru -ArgumentList 'install', '--user', '--backend=wsl-2'
        if ($result.ExitCode -ne 0) { throw "Docker Desktop setup exit code $($result.ExitCode)" }
    }
    'InstallRancherDesktop' {
        $msi = Get-CheckedAsset 'rancher'
        Assert-Publisher $msi @('SUSE LLC')
        & (Join-Path $env:SystemRoot 'System32\wsl.exe') --version
        if ($LASTEXITCODE -ne 0) { throw 'Install WSL and enable Virtual Machine Platform first.' }
        $result = Start-Process -FilePath (Join-Path $env:SystemRoot 'System32\msiexec.exe') -Wait -PassThru `
            -ArgumentList "/i `"$msi`" WSLINSTALLED=1 /norestart"
        if ($result.ExitCode -eq 3010) {
            Write-Output 'Restart Windows before continuing.'
        } elseif ($result.ExitCode -ne 0) {
            throw "Rancher Desktop setup exit code $($result.ExitCode)"
        }
    }
    'LoadHermes' {
        if (-not $DeckLabPath) { throw 'Provide the path to the installed decklab.exe with -DeckLabPath.' }
        $installation = Get-Item -LiteralPath $DeckLabPath
        if ($installation.PSIsContainer -or ($installation.Attributes -band [IO.FileAttributes]::ReparsePoint) -or
            $installation.Name -ne 'decklab.exe') {
            throw 'Provide the path to the installed decklab.exe with -DeckLabPath.'
        }
        $releaseEdition = Join-Path $installation.DirectoryName '_internal\release-edition.txt'
        if ((Get-Content -LiteralPath $releaseEdition -Raw).Trim() -ne $Edition) {
            throw 'Use the DeckLab installation from the same release edition.'
        }
        $versionFile = Join-Path $installation.DirectoryName 'package-version.txt'
        if ((Get-Content -LiteralPath $versionFile -Raw).Trim() -ne $Version) {
            throw 'Use the DeckLab installation from the same version.'
        }
        if ((Get-AssetSha256 $installation.FullName) -ne $DeckLabExeSha256) {
            throw 'Installed decklab.exe differs from the complete setup verified for this kit. Install DeckLab from this kit first.'
        }
        $image = Get-CheckedAsset 'hermes'
        # Select the kit's local Linux daemon even if the shell normally uses a remote context.
        $previousContext = $env:DOCKER_CONTEXT
        $previousHost = $env:DOCKER_HOST
        $previousPath = $env:Path
        try {
            if ($Files.ContainsKey('rancher')) {
                $dockerPath = @(
                    if ($env:ProgramFiles) {
                        Join-Path $env:ProgramFiles 'Rancher Desktop\resources\resources\win32\bin\docker.exe'
                    }
                    if ($env:LOCALAPPDATA) {
                        Join-Path $env:LOCALAPPDATA 'Programs\Rancher Desktop\resources\resources\win32\bin\docker.exe'
                    }
                ) | Where-Object { Test-Path -LiteralPath $_ -PathType Leaf } | Select-Object -First 1
                if (-not $dockerPath) {
                    throw 'Install Rancher Desktop from this kit first.'
                }
                $rancherBin = [IO.Path]::GetDirectoryName($dockerPath)
                $env:DOCKER_CONTEXT = $null
                $env:DOCKER_HOST = 'npipe:////./pipe/docker_engine'
                $env:Path = "$rancherBin;$previousPath"
                $engine = & $dockerPath info --format '{{.OSType}}|{{.OperatingSystem}}'
                if ($LASTEXITCODE -ne 0 -or $engine -notlike 'linux|Rancher Desktop*') {
                    throw 'Start Rancher Desktop with the dockerd (moby) engine under this Windows account.'
                }
            } else {
                $env:DOCKER_CONTEXT = 'desktop-linux'
                $env:DOCKER_HOST = $null
                $docker = Get-Command docker.exe -CommandType Application -ErrorAction SilentlyContinue
                if ($docker) {
                    $dockerPath = $docker.Source
                } else {
                    $dockerPath = Join-Path $env:LOCALAPPDATA 'Programs\DockerDesktop\resources\bin\docker.exe'
                    if (-not (Test-Path -LiteralPath $dockerPath -PathType Leaf)) {
                        $dockerPath = Join-Path $env:ProgramFiles 'Docker\Docker\resources\bin\docker.exe'
                    }
                }
                $endpoint = & $dockerPath context inspect desktop-linux --format '{{.Endpoints.docker.Host}}'
                if ($LASTEXITCODE -ne 0 -or $endpoint -ne 'npipe:////./pipe/dockerDesktopLinuxEngine') {
                    throw 'Start Docker Desktop in Linux containers mode under this Windows account.'
                }
            }
            & $installation.FullName update --hermes-image $image --sha256 $Files.hermes.Sha256
            if ($LASTEXITCODE -ne 0) { throw "Hermes import exit code $LASTEXITCODE" }
        } finally {
            $env:DOCKER_CONTEXT = $previousContext
            $env:DOCKER_HOST = $previousHost
            $env:Path = $previousPath
        }
    }
}
