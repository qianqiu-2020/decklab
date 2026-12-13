# Windows native dependency attribution

Use the [Windows build guide](windows-rebuild.md) to rebuild the matching
source revision. The [third-party inventory](../../THIRD_PARTY.md) describes
the upstream components and their licenses.

## Inspect a current installer

Start from the staged `dist/decklab/` tree or a clean installation. Check
`bundle-manifest.json` against a trusted installer and source revision.
The file `third-party/inventory.json` lists relative paths and SHA-256
digests for the component records and notice files. The full bundle
manifest also covers the executables and browser code.

| Component | Evidence relative to the installation root |
| --- | --- |
| Go workstation | `third-party/mcp-gateway/inventory.json` and the module notices beside it |
| Terminal | `_internal/terminal-worker/source.json`, Go and xterm licenses in the same directory |
| Graphical case runner | `third-party/visual-runner/source.json` and `third-party/visual-runner/licenses.zip` |
| Browser | Original licenses retained in `_internal/vendor/` |
| Flash and Android tools | `flash-third-party/` and `platform-tools/` |

The complete installer places its Go desktop worker under
`_internal/desktop-runtime/worker/`. Inspect `runtime-manifest.json`,
`third-party/` and the FreeRDP SDK under `_internal/desktop-runtime/freerdp/`
relative to that worker directory. For the lightweight installer, review
the separately supplied desktop archive and its component manifest.

The builder reads back the staged inventory before compiling Setup.
Hash checks detect changed or missing files. Review license coverage
separately for every new provider and retain required source materials.

## Historical Windows packages

Keep the original licenses, notice archives and corresponding source files
when redistributing an older package. Version 1.19.185 used a frozen Python
host. Its [provider review](https://github.com/qianqiu-2020/decklab/blob/v1.19.185/docs/development/windows-native-notices.md)
records the historical OpenSSL, Rust, libffi and CPython attribution work.
The [wheel observations](https://github.com/qianqiu-2020/decklab/blob/v1.19.185/docs/development/windows-wheel-observation.json)
identify the binaries and observed hashes. Match each installer to its own
manifest and original notices before drawing conclusions from these records.
