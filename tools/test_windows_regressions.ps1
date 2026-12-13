#Requires -Version 5.1
param([string]$Python = 'python', [switch]$PackagingOnly)

$ErrorActionPreference = 'Stop'
$root = (Resolve-Path (Join-Path $PSScriptRoot '..')).Path
Push-Location $root
try {
    & $Python -X utf8 tools/frontend_assets.py
    if ($LASTEXITCODE -ne 0) { throw 'Browser asset build failed.' }
    $suites = @('test_windows_native', 'test_windows_offline', 'test_bundle_manifest')
    if (-not $PackagingOnly) {
        $suites += @('test_windows_entrypoint', 'test_windows_build_env', 'test_windows_notices',
                     'test_windows_terminal_worker', 'test_native_install', 'test_native_release', 'test_install_components',
                     'test_desktop_runtime_package', 'test_modbus_driver_package', 'test_package_docs')
    }
    & $Python -X utf8 tools/run_windows_regressions.py @suites
    if ($LASTEXITCODE -ne 0) { throw 'Windows regression failed.' }
    if (Get-Command node -ErrorAction SilentlyContinue) {
        & node tests/frontend.test.js
        if ($LASTEXITCODE -ne 0) { throw 'Frontend regression tests failed.' }
        & node tests/image-store.test.js
        if ($LASTEXITCODE -ne 0) { throw 'Image store regression tests failed.' }
        & node tests/share.test.js
        if ($LASTEXITCODE -ne 0) { throw 'Agent share UI tests failed.' }
        & node tests/desktop.test.js
        if ($LASTEXITCODE -ne 0) { throw 'Desktop UI tests failed.' }
    } else {
        Write-Warning 'Node.js is unavailable; frontend regression tests were not run.'
    }
} finally { Pop-Location }
