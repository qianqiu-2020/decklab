# Contributing to DeckLab

DeckLab is a shared development-board workbench for OS/BSP developers. Keep
installation and everyday operation simple. Read [the architecture guide](docs/modules/architecture.md) before
changing ownership or persistence rules. The [documentation index](docs/index.md)
lists current guides. Git history retains completed plans and old investigations.

## Where to make a change

- Build and update the workstation as a single package. The Go program in `native/mcp-gateway/` runs the Web service, collector and Agent execution service on one machine. `stationweb` authenticates HTTP and MCP requests. `stationapi` adapts tool calls to the same API. Keep board identity, write admission, leases and task receipts in `stationcore` and `stationtask`.
- The command wrappers use `stationcli`. For an API or tool change, check `native/mcp-gateway/mcp-catalog.json`, the server implementation and the [published references](docs/index.md) together. Regenerate `tests/contracts/station-contract.json` only after reviewing the differences.
- The optional [resource center](docs/modules/fleet.md) runs separately from the workstations it coordinates. Its Go module is `native/fleet-center/`. The terminal parser, desktop worker and graphical case runner have their own directories under `native/`.
- Edit TypeScript and Preact in `frontend/src/`. The build generates JavaScript from the dependency lock. Use `index.html` for mount points and `static/` for styles and images.
- Development and packaging scripts live under `tools/`. Python runs on the build machine. Installation and everyday workstation tasks use the packaged executables. See the [build guide](docs/development/complete-build.md) for toolchains and inputs.

## Development checks

### GitLab pipelines

Push a branch or open a merge request to check the API and documentation.
Frontend and native tests run in parallel when relevant sources change.
An open merge request uses its own pipeline to avoid duplicate branch jobs.
Browser builds and tests share the same source-checked bundle. Linux jobs can
restore compiled Go objects and module downloads by SHA-256. A missing cache
only slows the build. Tests run every time, including when objects are reused.

To refresh the cache after a Go or dependency update, a maintainer can run
a protected default-branch pipeline with `DECKLAB_PREPARE_GO=1`. Check the
successful `prepare-go` jobs' revision and `GO_SEED` lines, then update the
corresponding digest pins in `tools/ci/go.sha256` in a separate review.
Use `DECKLAB_PREPARE_GO=sdk` to refresh just the source-pinned Go archive.
Never use a digest supplied by an untrusted branch or a mutable download URL.

* **Try a branch.** Select **Play** on `internal-ubuntu` in the pipeline.
  This job produces both the Ubuntu and Arch Linux packages along with
  their SHA-256 checksums. **Run pipeline** on a branch starts the build
  automatically and runs all checks. The test version ends in
  `+local.g<commit>`. Artifacts expire after seven days.
  A Linux build checks the source inventories of the terminal, desktop
  and visual workers against the verified baseline package. It rebuilds
  changed workers in temporary directories. A missing inventory, incompatible
  runtime or failed build stops packaging. All bundles still go through
  the usual package verification. A visual worker change may require
  downloading the pinned Rust toolchain and locked Cargo dependencies.
* **Get a release.** For a protected `vX.Y.Z` tag, follow `internal-build`
  to the downstream pipeline and download the installer for your platform
  after verification. With no build project configured, `internal-release`
  retrieves the published installer for each platform and checks the tag,
  commit, installer name, size and SHA-256 against the release manifest.

To build on protected tags, set `DECKLAB_RELEASE_PROJECT` as a protected
project variable containing the downstream project path. Allow its job
tokens to read this repository. The trigger passes `DECKLAB_SOURCE_TAG`,
`DECKLAB_SOURCE_SHA` and `DECKLAB_BUILD_KIND` to the downstream `main`
branch. The downstream project must verify the tag and commit before
executing source code.

To rebuild an existing annotated tag, run a pipeline on protected `main`.
Set `DECKLAB_REHEARSAL_TAG` to the tag and `DECKLAB_REHEARSAL_SHA` to
its full commit ID from `git rev-parse 'vX.Y.Z^{commit}'`. Follow the
`rehearse-build` link to the installers. These builds use the same
verification as tag builds and pass `rehearsal` as the build kind.
Keep publishing disabled for rehearsals. Only the protected tag trigger
passes `tag`. Publishing still requires separate authorization.

Development packages build the gateway and browser assets from the checkout.
The last published internal package supplies reviewed tools, workers, defaults
and certificates. Development packages omit center registration defaults and
release batch pins. Changes to a pinned worker require a matching reviewed
build. The jobs need no publishing keys, private configuration checkout or
connected hardware.

For a container mirror, set `DECKLAB_CI_IMAGE_PREFIX` to the registry and
namespace with a trailing slash. Set `DECKLAB_INTERNAL_BASE` to the HTTPS
installer repository to enable packaging. Configure `GOPROXY`,
`npm_config_registry`, `HTTPS_PROXY` and `NO_PROXY` as needed. These five
settings can also be supplied as separate `NAME=value` lines in
`DECKLAB_CI_NETWORK`. Only use non-secret endpoints available to all project
branches. Runners can supply their CA bundle in `CI_SERVER_TLS_CA_FILE`.

### Local checks

Run `python3 tools/dev.py` and open http://127.0.0.1:8899/ for a live development session. The [simulated station](docs/operations/demo.md) uses the Go implementation with an isolated store.

For a quick first pass, run `python3 tools/check_changes.py`. Use `--list` to preview the selection or `--base <commit>` to include committed changes. It checks directly edited Go packages using the workstation build for the gateway, browser tests without Chromium, and matching Python test modules. Review any paths with no selected test. The full checks below also cover callers, other build modes, and integration behavior.

Run these checks from the repository root.

```sh
npm --prefix frontend run check
npm --prefix frontend run build
node tests/frontend.test.js
node tools/browser_smoke.js --extension-channels-only
node tools/settings_smoke.js --channels
node tests/share.test.js
node tests/package-update-browser.test.js linux
node tests/package-update-browser.test.js windows
node tests/package-update-browser.test.js darwin
go -C native/macusb test -count=1 ./...
go -C native/mcp-gateway test -p=1 ./...
python3 tools/ci_station.py connections
python3 tools/ci_station.py remaining
go -C native/fleet-center test -p=1 ./...
python3 -m unittest discover -s tests
python3 tools/check_public_docs.py
python3 tools/contract_snapshot.py
node tools/demo_smoke.js --require-mcp
node tools/demo_smoke.js --fleet-only
bash -n rescue.sh
git diff --check
```

For Apple silicon changes, run the Darwin cross-checks from the
`native_regression` job in `.github/workflows/ci.yml` as well. Linux
can exercise the simulated USB library and the browser fixtures. Use a
Mac for serial reconnects, background service changes and the
[packaged station checks](docs/development/complete-build.md#在-mac-上复测完整包).
Keep simulated and physical device results separate.

For packaged integrations, set the `DECKLAB_TEST_*` paths shown in `.github/workflows/ci.yml` to the executables and loader manifest from a temporary extraction of the package. Check skipped tests in the report.

`node tools/shared_terminal_smoke.js` runs real Vim on disposable local PTYs
with two differently sized browser tabs. It needs Linux and Vim, and never
discovers boards or opens hardware. It checks serial/SSH late joins, paste,
takeover, resize, redraw and alternate-screen exit.
Set `CHROME_BIN` if Chrome is not at `/usr/bin/google-chrome`. No test should
open a real serial port, execute recovery, or modify a board. Never start a
second collector on an active host.

`python3 tools/test_deb_container.py --image ubuntu:24.04` performs actual package
installation, same-version upgrade, conffile/data preservation, service-account
API/CLI startup, independent control restart and purge in a disposable Docker
container. Use `ubuntu:22.04` for the other supported baseline. It downloads the
image/dependencies, exposes no host devices/mounts/ports and removes only its own
container. It does not test systemd activation or privileged USB recovery.

For actual systemd lifecycle checks:

```sh
python3 tools/test_deb_vm.py --image /path/to/ubuntu-cloud.img --sha256 <provider-hash>
```

Obtain an Ubuntu 22.04/24.04
amd64 cloud image and matching SHA256SUMS from the official provider. The tool
requires QEMU, qemu-img, genisoimage and OpenSSH clients. It defaults to KVM.
`--accel tcg` selects software emulation. A temporary overlay, SSH key and
loopback-only SSH port isolate the guest; no physical devices or host directories
are shared. Actual package/service startup, unchanged/changed collector upgrade
decisions and purge are checked. The changed package is a temporary fixture,
not a release version. Image/dependency downloads and sufficient VM resources
are required. This is separate from the fast hardware-free regression suite.

To verify an upgrade from the supported baseline (1.19.148 or later), pass its
checksum-verified Debian package as `--upgrade-from` and the candidate as
`--package`. The guest downloads the
candidate's additional dependencies before disconnecting. Pass a second
candidate from the other channel as `--wrong-edition` to verify rejection and
preservation of the predecessor before the same-channel package upgrade.

Use four spaces and snake_case in Python, two spaces and camelCase in JavaScript.
Keep one serial reader per connection. Writers must not reconfigure termios.
Preserve connection generations and expected serial checks across asynchronous
operations. Add focused coverage for changed behavior, especially cancellation,
reconnection, stale callbacks, framing and archive ownership.

## Pull requests

For version tags, release drafts and dependency updates, follow the
[release guide](docs/operations/release.md).

Explain the problem, resulting behavior, and validation. Include screenshots for
UI changes and identify any schema/API migration. Link an issue when available.
Existing commit subjects use `decklab:` or `FIXES:` followed by an action. English
or Chinese descriptions are welcome. Never attach passwords, bearer tokens,
private board logs or workplace network details.

## Interface and assets

Keep the terminal central, retain archive lists while browsing, and avoid blocking
unrelated devices during transfers. Use semantic colors in `static/app.css`,
system UI fonts and a consistent monospace terminal font. Preserve xterm's scroll
layer, bottom-row space and full-screen firmware behavior. Check keyboard focus,
contrast, light/dark themes and narrow screens with the isolated browser fixtures.
Update only the needed Tabler symbols and preserve `static/icons-LICENSE.txt`.
Original logo sources and Windows icon handling are described in [the brand guide](docs/development/brand-assets.md).
UI translations live in `frontend/src/i18n.ts`. Add translations for new labels and
messages and mark user-provided text with `data-i18n-ignore`. Terminal output, log
contents, commands and board labels must retain their original bytes/text.
