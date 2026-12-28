# Development checks with simulated boards

The native Go simulator runs the Web interface, MCP and a collector on
loopback. It uses a temporary registry and simulated devices. Stop it with
Ctrl+C to remove the temporary data. Use a separate client session without
production URLs or access tokens.

## Develop from source

Use the [build prerequisites](../development/complete-build.md) and run
these commands from the repository root.

```sh
npm --prefix frontend ci
python3 tools/demo_station.py --port 0
```

Open the address printed in the terminal. Python runs the development tool.
The station and simulated boards run in Go.

## Check an installed package

On a Mac with Apple silicon, install DeckLab from the DMG, then run
`"$HOME/Applications/DeckLab Station/decklab" demo` in Terminal.
On Ubuntu, run `decklab-demo`. On Windows, open PowerShell in the
installation directory and run `.\decklab.exe demo`. These commands use
the packaged program and browser resources. The default URL is
`http://127.0.0.1:8899/`. Add `--port 0` to select an available port.

- Select `demo-k1` or `demo-k3` and enter `uname -a` in the serial terminal.
  Open the same terminal in a second tab to check shared output.
- Browse the cross-day boot and compare the two boards. The newer K3 boot
  includes `mmc0: timeout`. Use `demo-offline` to check archived records.
- With MCP enabled, create a single-board grant and call `list_devices`
  with its token at the printed address followed by `/mcp`. Confirm only
  that board appears. Revoke the grant and check that access ends.
- To check the installed CLI on the default port, run
  `"$HOME/Applications/DeckLab Station/decklabctl" --url http://127.0.0.1:8899 devices` on macOS,
  `decklabctl --url http://127.0.0.1:8899 devices` on Ubuntu or
  `.\decklabctl.cmd --url http://127.0.0.1:8899 devices` on Windows.

The simulator implements a limited set of shell commands and keeps simulated
board files in memory. UART throughput, real SSH connectivity, USB recovery
and hardware compatibility require separate verification.
