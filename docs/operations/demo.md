# Try DeckLab without a board

## Develop from source

Install the frontend dependencies once, then start the development server.

```sh
npm --prefix frontend ci
python3 tools/dev.py
```

Open **http://127.0.0.1:8899/** after the first successful build, or pass
`--port` to run another local instance. If the initial sources contain a syntax
error, the watcher reports it in the terminal and starts the demo after a valid save.
Save TypeScript or HTML to refresh the browser. Saving a stylesheet
updates it in the open page. The TypeScript compiler keeps its project state
between edits, checks syntax and writes development assets to a temporary
directory. The station's browser entries are bundled together in one pass and
only changed files are written. The same watcher compiles the browser reload
client for development. The test, demo and packaging commands build the
browser scripts from the locked TypeScript sources. To build just the browser
scripts, run `python3 tools/frontend_assets.py` from the checkout.

Saving Python, including the MCP adapter and its station API client, restarts
the simulated backend on the same address. The open page
reloads when the service is ready. Demo sessions and temporary device state
reset on a backend restart. Use an installed package to verify the installer,
service registration, upgrades and rollbacks.

For native MCP gateway development, run `python3 tools/dev.py --native-gateway`.
The first Go build prepares a local development binary. Later Go saves rebuild
it using the standard Go cache and restart only the simulated backend after a
successful build. Invalid Go edits leave the previously built gateway available.
The watcher removes the retired binary after the old backend stops. Python and
frontend edits reuse the current gateway binary.

Run `python3 tools/dev.py --native-registry` to exercise the same Go registry
owner as an installed station. This mode also enables the native MCP gateway.
Check that `/api/health` reports `registry_owner: "go"` before testing owner-specific
routes. The boards, database, and logs are simulated and temporary in both modes.

## Run the demo

From a checkout, run:

```sh
python3 decklab_demo.py
```

Open **http://127.0.0.1:8899/**. A source checkout needs Python 3.10+, Node.js,
and npm to generate the browser assets. Windows source runs also need the normal
Windows Python dependencies. An installed package includes the browser assets.
Run `decklab.exe demo` on Windows or `python3 /usr/lib/decklab/decklab_demo.py`
on Ubuntu.
Use `--port 8900` to choose another port. Stop with Ctrl+C.

The demo always binds loopback and creates a new temporary data directory.
It ignores production configuration and removes its data on a clean exit.
No collector, serial adapter, real SSH server or privileged helper is required.
Board files exist only in memory; uploaded/downloaded paths do not address host
files. Unsupported commands show help and are never executed on the host.

## Test local Go gateway changes

```sh
python3 tools/dev_go.py
python3 decklab_demo.py --native-gateway build/dev/native/decklab-mcp-gateway
```

On Windows, use `decklab-mcp-gateway.exe` for the second command. The build uses
the Go toolchain and module versions in `native/mcp-gateway`, and keeps Go's usual
compiler cache. Rebuild after editing the gateway and restart the demo to load
it. Stop the demo first on Windows, where the running executable is locked.
The demo's boards and registry still use Python simulation. To test the real Go
registry with temporary data, point `DECKLAB_TEST_NATIVE_GATEWAY` at this binary
and run `python3 -m unittest discover -s tests -p test_native_registry_owner.py`.

## Explore the workflow

The simulated serial and SSH terminals echo keystrokes before Enter, handle
Backspace/Delete and Ctrl-C, and execute only the limited commands listed below.
Choose 中文 / English in the interface without reconnecting terminals.

- Select `demo-k1` or `demo-k3`; `demo-offline` illustrates historical devices.
- Open serial or SSH and enter `uname -a`, `pwd`, `echo hello`, `ls`,
  `cat /root/log.txt`, or `dmesg`. Enter `reboot` in serial to add a boot.
- Browse two archived boots, including one crossing midnight. Compare boards:
  the K3 demo's newer boot contains an `mmc0: timeout` difference.
- Download `/root/log.txt`, upload a local file to `/tmp/example.txt`, or copy
  between boards. Transfers use the application's normal chunking, compression,
  offset and SHA-256 checks against an in-memory board protocol adapter.
- Open the same terminal in two browser tabs to observe shared output.

With the MCP runtime installed on the demo host, open a simulated board's
**AI access** dialog, create a grant and configure the client on that host with
`http://127.0.0.1:8899/mcp` and the issued Bearer token. Call `list_devices`
to check the visible boards.

For command-line access to the same demo, use the reference CLI.

```sh
python3 decklabctl.py --url http://127.0.0.1:8899 devices
python3 decklabctl.py --url http://127.0.0.1:8899 --device demo-k1 exec --command 'uname -a'
python3 decklabctl.py --url http://127.0.0.1:8899 --device demo-k1 logs
python3 decklabctl.py --url http://127.0.0.1:8899 --device demo-k1 boot-log --latest
```

Demo timing is synthetic: it demonstrates interfaces and correctness, not UART
throughput, USB recovery or real hardware compatibility. Simulated commands are
intentionally limited; Linux shell scripting and package installation are not
emulated. Password provisioning and hardware recovery are unavailable.
