# Linux desktop worker

The complete Debian package and the optional `decklab-desktop` package include
the isolated RDP/VNC worker, its Python interpreter and desktop libraries.
The collector starts it using `mcp-runtime/decklab-mcp-worker --desktop-worker`.
This path also works with previously installed collectors. The station serves
Streamable HTTP MCP with its separate Go gateway.

Prepare the fixed component inputs described in the
[complete-build guide](../docs/development/complete-build.md), then run:

```sh
python3 tools/build_linux_mcp.py --arch amd64 \
  --desktop-runtime build/install-components/linux-amd64/desktop-runtime \
  --output build/linux-mcp/amd64/runtime
```

Build each architecture on its native runner. The default command creates an
Ubuntu 22.04 container, downloads hash-locked build inputs and freezes a
`decklab-mcp-worker` directory. Cross-architecture Docker execution additionally
needs host emulation; it is not required by the native CI jobs. Container network
access is needed during the build, and is not needed by package installation.
The output directory must not already exist.

For a prepared native Ubuntu 22.04 build runner with the Python 3.12 runtime and
development headers already installed (the default Docker builder prepares
these from deadsnakes; package installation never adds that source):

```sh
sudo apt-get install python3.12-venv python3.12-dev binutils ca-certificates
/usr/bin/python3.12 -m venv build/mcp-env
build/mcp-env/bin/python -m pip download --only-binary=:all: --require-hashes \
  -r packaging/linux-mcp-requirements.lock -d build/mcp-wheels
build/mcp-env/bin/python -m pip install --no-index --find-links build/mcp-wheels \
  --only-binary=:all: --require-hashes -r packaging/linux-mcp-requirements.lock
build/mcp-env/bin/python tools/build_linux_mcp.py --local --arch amd64 \
  --wheelhouse build/mcp-wheels \
  --desktop-runtime build/install-components/linux-amd64/desktop-runtime \
  --output build/linux-mcp/amd64/runtime
```

`--local` requires Ubuntu 22.04, CPython 3.12 and glibc 2.35. PyInstaller does
not bundle glibc, so freezing on a newer distribution would invalidate the
Ubuntu 22.04 compatibility baseline. See the
[PyInstaller Linux compatibility guidance](https://pyinstaller.org/en/stable/usage.html#making-gnu-linux-apps-forward-compatible).

`runtime-manifest.json` records the architecture, ELF machine, baseline,
Python version, desktop worker role, source hashes, requirements hash and every shipped
file's size and SHA-256. The build checks the modules embedded in the executable,
exercises the VNC framebuffer and RDP negotiation, and verifies the four board-side
Python scripts that the collector can send to a target. The manifest excludes itself. Internal library symlinks
are materialized before hashing. Verify an existing output offline with:

```sh
python3 tools/build_linux_mcp.py --verify --arch amd64 \
  --output build/linux-mcp/amd64/runtime
```

`third-party/inventory.json` records Python distribution notices and actual
Linux native providers. The build wheelhouse and the source artifact catalog
connect native extensions to pinned upstream wheel/source hashes. System
libraries are attributed using their build distribution's package copyright
files. Rust source notices are a conservative source dependency set, rather
than a claim that every source package is present in the executable. Missing
licenses, source graph entries or unmatched native binaries fail the build.

Release 1.14.0 builds and validates amd64 only. Historical ARM build code remains,
but does not establish current ARM desktop/runtime coverage. A RISC-V
source installation remains a separate supported development path. The builder
reserves native `--local --arch riscv64` for extending the reviewed inputs and
validating a native PyInstaller bootloader; it is not a claim that a prebuilt
RISC-V worker has been delivered. Adding an architecture requires its wheel
hashes, source notices and clean installation verification before release.
