# Third-party components

DeckLab's Apache-2.0 license applies to application code and original branding.
It does not replace the licenses of the following components.

| Component | Files / distribution | License and attribution |
| --- | --- | --- |
| Preact 10.29.8 | `vendor/preact/` | MIT. The unmodified browser bundle and original license come from the pinned npm release. Archive integrity and file hashes are in `vendor/preact/source.json`. https://github.com/preactjs/preact |
| xterm.js and fit addon | `vendor/xterm.js`, `vendor/xterm.css`, `vendor/addon-fit.js` | MIT. xterm.js authors, Christopher Jeffrey. Full notice retained in `vendor/xterm.css`. The browser viewport skips queued scroll callbacks after disposal. https://github.com/xtermjs/xterm.js |
| xterm headless 5.5.0 and serialize addon 0.13.0 | `vendor/terminal/` | MIT. Exact upstream notices and package integrity in the adjacent LICENSE/source files. Same xterm version as the browser. |
| xterm-go | Go terminal worker built from `native/terminal-worker/` | MIT. The build reads commit `dae5128cb6b377a559b07d4a2d9eb1321f05e390` from the [upstream Git repository](https://github.com/gitpod-io/xterm-go) and applies the checked-in patch. The worker includes the original Go, xterm.js and xterm-go notices and SHA-256 digests. |
| markdown-it 15.0.3 | `vendor/markdown-it/` | MIT. The unmodified browser bundle includes entities, linkify-it, mdurl, punycode.js and uc.micro. The upstream notices, including the Node URL parser notice, and artifact hashes are in `vendor/markdown-it/notices/`. |
| Ace 1.44.0 | `vendor/ace/` | BSD-3-Clause. Unmodified no-conflict browser build with JSON and YAML modes. Full license and pinned npm archive and file digests are adjacent. https://github.com/ajaxorg/ace-builds |
| noVNC 1.7.0 Display and Keyboard | `vendor/novnc/` | MPL-2.0. Unmodified entry points and their complete relative ES-module dependency closure. Original notices include `LICENSE.txt`, `docs/LICENSE.MPL-2.0`, `AUTHORS`. Fixed upstream commit, archive and individual file hashes are in `vendor/novnc/source.json`. https://github.com/novnc/noVNC |
| Gorilla WebSocket 1.5.3 | Desktop streams and Home Assistant discovery | BSD-2-Clause. The Go module locks record the version and checksums. https://github.com/gorilla/websocket |
| Go SSH | Workstation SSH sessions and commands | BSD-3-Clause. See `golang.org/x/crypto/ssh` in the `golang.org/x/crypto` module. https://github.com/golang/crypto |
| PraisonAI and praisonai-derive 0.2.0 | Rust visual case runner | MIT. The builder includes the reviewed upstream license from `packaging/third-party/praisonai-0.2.0/LICENSE`. |
| Tabler Icons | Selected SVG symbols in `static/icons.svg` | MIT. See `static/icons-LICENSE.txt`. https://github.com/tabler/tabler-icons |
| Inno Setup Chinese translation | `packaging/inno-languages/` | Upstream license and translator credits retained alongside the resource. |
| Inno Setup | Windows installer build tool | https://github.com/jrsoftware/issrc |
| FreeRDP 3.33.1 and WinPR | Desktop worker libraries under `_internal/desktop-runtime/freerdp/` | Apache-2.0. Unmodified protocol core. https://github.com/FreeRDP/FreeRDP |
| OpenSSL 3.5.9 | Statically linked into the private FreeRDP runtime | Apache-2.0. https://github.com/openssl/openssl |
| OpenH264 2.6.0 | Statically linked into the private FreeRDP runtime | BSD-2-Clause. Original license and notices retained. https://github.com/cisco/openh264 |

## Installed notices and file inventories

In 1.19.187 the workstation host and terminal worker are Go
executables. Python and Node.js run build tools. The Windows installer no
longer bundles a CPython interpreter, PyInstaller bootloader or Node.js runtime.

For Windows, `third-party/inventory.json` maps selected notice and resource
paths to SHA-256 digests. The component records provide more detail.

* `third-party/mcp-gateway/inventory.json` records the Go host build and its
  module notices. The workstation build uses `registry-slice.mod` and
  `registry-slice.sum` in `native/mcp-gateway/`.
* `_internal/terminal-worker/source.json` records the xterm-go revision and
  file digests. The worker parses streams supplied by the collector.
* Where the visual runner is included, `third-party/visual-runner/source.json`
  records the target, build inputs, binary digest and Rust dependencies.
  The corresponding notices are in `third-party/visual-runner/licenses.zip`.

Windows `bundle-manifest.json` records relative paths, sizes and SHA-256
digests for the staged files. Review embedded libraries and their licenses
separately. Verify the installer against a trusted release checksum before use.
See the [Windows rebuild guide](docs/development/windows-rebuild.md).

## Continuous desktop assets and protocol IO

The browser uses noVNC Display, Keyboard and their required source modules.
The selection excludes the noVNC application and RFB client. The original
source headers and MPL-2.0 license remain applicable.

The isolated Go desktop worker implements VNC in `native/desktop-worker/`.
For RDP it calls FreeRDP through a C bridge. The Go workstation uses Gorilla
WebSocket for desktop traffic. The browser needs no RDP client.

In complete installations the worker lives under `_internal/desktop-runtime/worker/`
on Windows and `/usr/lib/decklab/desktop-worker/` on Linux. Its schema 3
`runtime-manifest.json` records the executable, Go toolchain, source hashes
and file inventory. The FreeRDP SDK inside the worker directory has its own
`_internal/desktop-runtime/freerdp/runtime-manifest.json` and component notices.
The reviewed archive versions, URLs and SHA-256 digests are in
`packaging/third-party/freerdp-sources.json`. The worker builder validates
the SDK before packaging it.

The noVNC 1.7.0 archive is fixed to commit
`63107bd06d9e1f6136ff21aeda8cd62cbf0d433e`, downloaded from
https://codeload.github.com/novnc/noVNC/tar.gz/63107bd06d9e1f6136ff21aeda8cd62cbf0d433e,
with SHA-256
`06dac239be3973ed79a00e357a68aab996e6ed2fd496ee2cc6e6a34020344ac9`.
The selected files are source code and are shipped without transformation.

## Historical Python and Node.js distributions

These references support review and rebuilding of earlier releases, including
the frozen Windows host in 1.19.185. Check the manifest of the release under
review to determine which components it shipped.

| Component | Historical files / distribution | License and attribution |
| --- | --- | --- |
| PyInstaller bootloader | Windows executable | GPL with bootloader exception. https://pyinstaller.org/en/stable/license.html |
| pySerial | Windows executable dependency | BSD-3-Clause. https://github.com/pyserial/pyserial |
| Paramiko | Windows executable dependency | LGPL-2.1. https://github.com/paramiko/paramiko |
| Node.js | System package on Ubuntu. `_internal/runtime/` in Windows bundles | Windows Node 22.23.3 archive pinned by SHA-256. Original LICENSE includes upstream dependency notices. Source and executable/license digests are in `runtime/source.json`. https://nodejs.org/ |
| wsproto 1.3.2 | `vendor/python/wsproto-1.3.2-py3-none-any.whl` | MIT. The official wheel is unchanged. Original notice is retained in the wheel and copied to `vendor/python/wsproto-LICENSE`. https://github.com/python-hyper/wsproto |
| h11 0.16.0 | `vendor/python/h11-0.16.0-py3-none-any.whl` | MIT. The official wheel is unchanged. Original notice is retained in the wheel and copied to `vendor/python/h11-LICENSE`. https://github.com/python-hyper/h11 |

The frozen Windows build recorded installed Python distributions and copied
licenses in `third-party/inventory.json`. It included build tools as well as
runtime dependencies. The collector used the reviewed pySerial 3.5 notice in
`packaging/third-party/pyserial-3.5/` from
https://github.com/pyserial/pyserial/blob/v3.5/LICENSE.txt.

The [native dependency review](docs/development/windows-native-notices.md)
records the frozen OpenSSL providers and the CPython 3.12.10 baseline for
Expat, zlib 1.3.1 and XZ 5.2.5 notices under `third-party/runtime-source/`.
For Rust and libffi source notices open `third-party/native-source-index.html`
and select the adjacent `native-source.zip`. The historical
[rebuild instructions](docs/development/windows-rebuild.md) cover replacing
Paramiko using its corresponding source archive.

For legacy Node builds, `tools/prepare_terminal_runtime.py` verified the
Windows Node archive. `tools/prepare_terminal_assets.py` used esbuild 0.25.11
and integrity-pinned npm packages to target Ubuntu 22.04's Node 12.
The asset records retain upstream and transformed hashes and compiler options.

Earlier WebSocket handlers loaded the following wheels through Python's
ZIP importer. The loader verified both wheel hashes before import.

| Official PyPI wheel | SHA-256 |
| --- | --- |
| https://pypi.org/project/wsproto/1.3.2/#files | `61eea322cdf56e8cc904bd3ad7573359a242ba65688716b0710a5eb12beab584` |
| https://pypi.org/project/h11/0.16.0/#files | `63cf8bbe7522de3bf65932fda1d9c2772064ffb3dae62d55932da54b31cb6c86` |

`vendor/python/websocket-sources.json` records download URLs, versions and
license locations. These vendored application resources were separate
from the MCP native-dependency inventory and from the packaging interpreter's
installed-distribution inventory. Their historical locations were
`/usr/lib/decklab/vendor/python/` on Linux and `_internal/vendor/python/` on Windows.

## ADB and Fastboot

Complete amd64/x64 installers include the ADB and Fastboot components from
Android SDK Platform Tools 37.0.3, including the ADB WinUSB support DLLs on
Windows. The corresponding upstream NOTICE and revision metadata accompany
these files in `platform-tools/`. Build inputs and digests are pinned in
`tools/stage_platform_tools.py`.

## Binary flashing component

The goflash flashing executor is a separate, non-open-source component. This
release includes its executable under separate redistribution authorization. No
goflash source is included. DeckLab's Apache-2.0 license does not apply to that
component or grant additional rights to its source or binaries. Its component
notices and dependency licenses remain in the distribution.

The K1 and K3 flash and RAM startup loader directories contain their build records,
the U-Boot GPL-2.0 license in `flash-loaders/COPYING.txt`, and written offers in
`SOURCE-OFFER.txt` for the exact corresponding U-Boot and SPL sources. Any third
party may request those sources free of charge through DeckLab Issues for at least
three years after distribution of their copy. OpenSBI and the USB driver retain
their own license and attribution.
