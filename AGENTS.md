# Repository Guidelines

## Check the impact of a change

Start with the user's workflow. Trace the request from each affected entry point through authorization, task admission and execution to the result the user sees. Check what happens on refresh, reconnect, cancellation and a lost response. Query the original request before retrying an operation with an unknown outcome.

- For shared behavior, compare the Web UI, HTTP, MCP and CLI where supported. Keep tool descriptions, schemas, access tests, examples and the [flash guide](.claude/skills/decklab-flash/SKILL.md) in sync with the relevant handlers.
- When extending one platform or chip, run the same scenarios against its counterpart. For flashing, cover local and URL sources, system only, firmware only and both, including separate firmware archives where supported. Verify the selected disk, board serial, USB generation and per-medium receipts. Test old components with the capability absent.
- Use one set of cases for common behavior. Explain deliberate differences and test that unsupported choices fail safely. Keep simulated results, real-device observations and untested paths distinct.

## Project Structure & Module Organization

The native workstation lives in `native/mcp-gateway/`. The Go entry point dispatches collector, Web, agent, administration and CLI commands. Ubuntu installs it as `decklab-mcp-gateway` behind the command wrappers. Windows installs it as `decklab.exe`. The Web process handles HTTP and MCP with the same authorization and board operations. Keep task admission, reservations and receipts in the collector. See `internal/stationweb`, `internal/stationapi`, `internal/stationcore` and `internal/stationtask` in that module.

The remote desktop worker, graphical case runner and optional resource center live in `native/desktop-worker/`, `native/visual-runner/` and `native/fleet-center/`. Browser sources live in `frontend/src/`, mount points in `index.html` and styles and images in `static/`. Builds generate browser JavaScript from locked dependencies.

Web, collector and Agent processes run on the same host and ship together. Remote clients use the workbench URL or an independently deployed resource center. Keep Python out of the workstation runtime. Use `tools/` for development, packaging and verification, `tools/release_inputs/` for validated build inputs, `ramboot/` for the Linux RAM boot scripts and `packaging/` for installer files. The [documentation index](docs/index.md) and [architecture guide](docs/modules/architecture.md) describe the supported entry points.

## Build, Test, and Development Commands

Run `npm --prefix frontend ci` to install the locked frontend dependencies and `python3 tools/dev.py` for the source development loop. Use `python3 tools/demo_station.py --port 0` for an isolated Go fixture with simulated boards. For a packaged native demo, run `decklab-demo` on Ubuntu or `.\decklab.exe demo` from the Windows installation directory. Use the real collector only on an idle development host. Run the checks related to your changes before packaging.

- `python3 -m unittest discover -s tests` runs packaging, compatibility and integration tests. The packaged-station checks use the `DECKLAB_TEST_*` paths set in `.github/workflows/ci.yml`.
- `python3 tools/check_changes.py --list` previews targeted checks. Run without `--list` for quick feedback, then cover affected callers and integration paths using [the full checks](CONTRIBUTING.md#development-checks).
- `node tests/frontend.test.js` runs frontend tests. For flashing, also run `node tests/flashing.test.js` and `node tools/browser_smoke.js --fast-source-only`.
- `npm --prefix frontend run check` checks TypeScript. `node tests/share.test.js` and `node tools/demo_smoke.js --share-only` cover browser sharing and MCP access configuration.
- Run `go test -p=1 ./...` from the affected Go module. In `native/mcp-gateway/`, also run `go test -p=1 -timeout=15m -tags decklab_registry_slice -modfile=registry-slice.mod ./...` to exercise the native workstation build.
- Update `native/mcp-gateway/mcp-catalog.json` together with the Go handlers and access tests. `python3 tools/contract_snapshot.py` checks the tool and route inventory. Review every difference before refreshing `tests/contracts/station-contract.json`.
- `python3 tools/check_public_docs.py` checks public configuration and routes against their references.
- `node tools/demo_smoke.js` exercises the Web UI, API and simulated devices in Chromium.
- `bash -n rescue.sh` checks shell syntax without performing recovery.
- `git diff --check` catches whitespace errors before submitting.

See the [build guide](docs/development/complete-build.md) for Linux and Windows package commands, reviewed inputs and clean build procedures.

Put versioned local Debian packages directly in `dist/`. Keep inputs and diagnostic records separate. Use a dedicated temporary directory per run. When resuming, inspect existing containers, mounts and temporary paths before creating another fixture.

On success or failure, stop the test processes and remove the run's containers, mounts, virtual disks, extracted runtimes and extra installer copies. Verify cleanup. Keep the source revision, artifact checksums and a short verification record. Document any remaining dependency on a fixture or package for reproduction, an active test, release or rollback.

## Coding Style & Naming Conventions

Run `gofmt` on the Go files you change. Use four-space indentation in Python, `snake_case` functions and variables, `PascalCase` classes, and uppercase constants. Follow existing two-space indentation and `camelCase` functions in JavaScript. Preserve nearby formatting and explanatory comments. Avoid editing bundled `vendor/` files for application changes.

## Testing Guidelines

Python tests use `unittest` and `unittest.mock`, with files named `tests/test_*.py` and methods named `test_*`. Add focused regression coverage for changed behavior, especially reconnects, concurrency, protocol framing, and stale frontend callbacks. Use mocks and temporary directories. Tests must not write to real boards or perform USB recovery. No coverage percentage is configured. Run both suites for API/UI changes.

## Agent Observability

Agent features must let people and authorized review agents follow a run live and review it afterward. Preserve the run and step identifiers, selected device, model and tool status, action purpose, timing, errors, and execution receipts. Keep GUI screenshots at their original size and link actions to their source frame and observed result. Keep credentials and sensitive inputs out of the trace. Verify the live and archived paths for new agent features.

## Commit & Pull Request Guidelines

History uses concise, action-oriented Chinese subjects prefixed with `decklab:` or `FIXES:`. Follow those scopes where appropriate. PRs should describe the problem, resulting behavior, and validation commands/results; link relevant issues and include screenshots for visible UI changes.

## Public Branch

`main` is the public branch: every commit, file, commit message and author identity on it is published, and every push to any remote that carries `main` or its tags is a public release of that content. Private network addresses, internal domains and hostnames, credentials and tokens, and descriptions of internal repository or infrastructure layout must never enter the repository, including tests, docs, commit messages and binaries. Use placeholders (`example.test`, documentation address ranges, generated dummy credentials) instead. Once something reaches GitHub it can only be withdrawn by deleting the whole repository; force-pushing or rewriting history does not remove it from forks, caches or direct commit links. Every push must pass `tools/check_public_push.py`: run `sh tools/install_hooks.sh` once per clone, which installs a pre-push hook for all remotes, and never bypass it with `--no-verify`. If the scanner reports a hit, remove the content and rewrite the unpushed commits; add a `tools/public_push_allowlist.txt` entry only for reviewed placeholder or already-public values, and keep internal domain patterns in the local, uncommitted `.git/info/public-push-deny`.

## Branches & Releases

When integrating workspaces, run `git worktree list`, check status in each tree and compare its tip with `main` using `git log --left-right --cherry-pick --oneline main...HEAD` from that tree. Include detached checkouts. Inspect pending files separately, preserve unrelated work and verify the final candidate contains the intended changes. Recheck the tips before tagging.

Keep a single long-lived branch, `main`; GitHub `main` must always fast-forward to it and is never force-pushed. Do not create `release/*` or version-named branches (such as `decklab-1.17.40`). A release is an annotated `v<version>` tag on a `main` commit, following [the release guide](docs/operations/release.md). For isolated release acceptance use `git worktree add --detach` and remove the worktree once the release is published. Delete short-lived task branches after they merge. Push tags one by one, never with `--tags`; local archive tags stay local.

Both channels build from the same public commit. Keep private packaging inputs outside the repository. Follow [release acceptance](docs/operations/release-acceptance.md) for the affected paths. For a requested dual release, run `tools/publish_release.py` first without `--publish` to verify the pair. After publishing, use `tools/check_published_editions.py` and verify both channels' downloads against the candidate checksums. Report publication, workstation installation, board testing and center deployment separately. Each needs its own scope of authorization.

## Serial Safety & Configuration

Keep exactly one reader per port; writes use separate write-only descriptors. Configure termios only when opening the collector, never from writers. Do not start another collector against active devices. `DECKLAB_BASE` selects runtime storage; `DECKLAB_STATIC` selects static assets. Recovery helpers must remain root-owned and non-writable by the service account.

## Workstation Access for Agents

Use the existing workstation MCP endpoint or CLI through the running Web service. Installed clients use `decklabctl` on Ubuntu and `decklabctl.cmd` on Windows. Other clients can call the [HTTP API](docs/reference/http-api.md) directly. See the [agent access guide](docs/modules/agent-access.md) and [MCP tool reference](docs/modules/mcp.md). Select the workstation through `DECKLAB_URL` or `--url`. Start with `list_devices` or `devices` to verify the target's label, serial number, and current connection. Use `read` to inspect serial output and `exec` for an independently established SSH session. Coordinate before writing to a shared terminal. Match the result to the original task and verify its completion, exit code, and SSH session closure before retrying an uncertain command.

In the browser, keep the copied device instructions and the visible preview consistent. The device name guides the Agent's choice, and the server uses the token to enforce the granted scope. Workstation grants, collaborator delegation, and center allocation grants have separate authorization rules described in the [center guide](docs/modules/fleet.md).
