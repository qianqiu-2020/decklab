# Rebuilding the Windows application

DeckLab builds the workstation host as `decklab.exe` from
`native/mcp-gateway/`. The host uses Go SSH and Gorilla WebSocket.
The terminal worker runs separately. The desktop worker implements VNC
in Go and calls FreeRDP for RDP. Python runs packaging tools and Node.js
builds browser assets. The installed host requires neither runtime.

## Requirements and checkout

Use Windows x64, PowerShell 5.1, Git, Python 3.12 with the `py` launcher,
Node.js, npm, Go 1.26.12 and Inno Setup 6. Pass `-Compiler` with the path
to `ISCC.exe` if automatic discovery fails. The desktop build needs a
Windows x64 C compiler for cgo. The release workflow uses MinGW-w64 GCC
with the `x86_64-w64-mingw32` target. The visual runner needs Rust 1.94.1
through rustup and the Visual Studio C++ build tools.

Work in a fresh checkout outside the running installation and its `data/`
directory. For a released installer, select its matching source tag before
preparing components.

```powershell
git clone -c core.autocrlf=false https://github.com/qianqiu-2020/decklab.git
cd decklab
```

## Build a complete installer

Use the reviewed Windows component archive URL and SHA-256 from the matching
release workflow. Set `DECKLAB_COMPONENTS_URL` and `DECKLAB_COMPONENTS_SHA256`
in the build environment as described in the [complete build guide](complete-build.md).
The terminal builder reads the pinned Git object from the xterm-go clone
and applies the patch from the DeckLab checkout. Use a new worker output
directory.

```powershell
py -3.12 tools/fetch_install_components.py --platform windows-amd64
git clone -c core.autocrlf=false https://github.com/gitpod-io/xterm-go.git build/xterm-go-input
py -3.12 tools/build_terminal_worker.py --platform windows-amd64 `
  --xterm-go build/xterm-go-input --output build/terminal-worker-windows
$components = "build/install-components/windows-amd64"
.\tools\build_windows.ps1 -FlashComponents "$components/manifest.json" `
  -TerminalWorker build/terminal-worker-windows -DesktopRuntime "$components/desktop-runtime"
```

`-DesktopRuntime` takes a verified FreeRDP SDK directory. To reuse a built
Go desktop worker, replace that option with `-DesktopWorker` and supply
the directory containing `decklab-mcp-worker.exe` and its schema 3
`runtime-manifest.json`. The desktop component from 1.19.185 is incompatible.
`-WithoutDesktop` builds a lightweight installer and still needs the desktop
input to create the standalone component ZIP.

`-VisualRunner` accepts a verified Windows visual runner directory.
`-NativeGateway` takes the path to a Windows executable built with
`tools/build_native_gateway.py --station-registry`. Keep its adjacent
`third-party/mcp-gateway/` directory intact.

## Outputs and verification

The default staging directory is `dist/decklab/`. Before compiling Setup,
the installer builder checks `bundle-manifest.json`, the executable digest,
the host and worker records and the [third-party inventory](../../THIRD_PARTY.md).
The Setup EXE and its SHA-256 file go into `dist/`. Run acceptance checks
in a separate test installation without access to production serial ports.

## Verify in-place upgrades

Run `tools/test_windows_retirement.ps1` on Windows for the installer transaction
checks. In a clean test account install the previous release, record the port
and save sample settings and logs. Upgrade with the new Setup EXE.

Setup checks the incoming manifest against its compiled digest and verifies
ownership and hashes before moving obsolete files into a recovery journal.
It discards the backup only after acceptance. If preflight fails, inspect
the reported file and compare both manifests before making changes. Preserve
local files and the journal. Review `packaging/windows-retirement-scope.json`
and `packaging/windows-upgrade-transaction.ps1` for the applicable rules.

Include a chained upgrade when checking older installations. Install 1.19.152,
upgrade to 1.19.183 and then install the candidate in the same directory.
The intermediate installer leaves `_internal/tools/device_agent_worker.py`
on disk but omits it from the new manifest. Only the reviewed SHA-256 values
at that exact path qualify for retirement. Verify that rollback restores the
original bytes. A modified file listed for retirement must stop setup before
any files move.

Test with older Python modules left outside the intermediate manifest, including
`_internal/seriald_mcp.py` and `_internal/serialctl.py`. The native host does
not load them. Setup leaves unlisted modules in place when the new package does
not use their paths. This includes an unrecognized copy of the old agent script.
Check that both upgrade and reinstall preserve their contents. In the old
`seriald_core` and `decklab_core` directories, Setup retires verified package
files and removes empty directories after acceptance. Never delete the entire
`_internal` tree. Check that a conflicting replacement, a redirected path or
an unrecognized runtime DLL still stops setup.

Set `$InstallDir` to the test installation root and verify its files.

```powershell
py -3.12 tools/bundle_manifest.py $InstallDir --verify --installed
```

This check excludes runtime data and the uninstaller. Check the port,
saved settings and logs separately.

## Test the upgrade from 1.19.185

Use a disposable Windows VM with an empty test account, no physical devices
and a clean snapshot. Add OpenSSL to the acceptance host's PATH for the
local HTTPS checks. Verify the earlier complete installer against its
published SHA-256 before running it. Point `$PreviousSetup` at the verified
`decklab-1.19.185-windows-x64-setup.exe` file.

```powershell
.\tools\test_windows_installer.ps1 -PreflightOnly -PreviousSetup $PreviousSetup
.\tools\test_windows_installer.ps1 -PreviousSetup $PreviousSetup
```

The script installs the previous version itself. Review the recorded version,
installer digest and HTTPS checks in `dist/windows-install-verification.json`.
Restore the VM snapshot before a separate downgrade test. Test the lightweight
installer separately with `-Station` in a clean VM.

## Rebuilding a historical installation

For a 1.19.185 build, use a separate checkout of the matching tag and its
[Windows build and Paramiko replacement instructions](https://github.com/qianqiu-2020/decklab/blob/v1.19.185/docs/development/windows-rebuild.md).
Keep the original corresponding sources and licenses with the distribution.
The [native dependency review](windows-native-notices.md) lists the evidence
for current packages and links the historical provider catalog.
