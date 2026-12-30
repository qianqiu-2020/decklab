# DeckLab

**Find the boot that failed last night, even if the serial port changed and nobody had a terminal open.**

DeckLab is a browser workbench for OS and BSP development. Use a Windows PC, an Ubuntu computer or a Mac with Apple silicon as your workstation. Find a board by name, follow its serial console, open SSH, compare boots, flash an image, or invite a colleague or AI agent to investigate.

[Download for Windows, Ubuntu or macOS](https://github.com/qianqiu-2020/decklab/releases/latest) · [macOS setup for Apple silicon](docs/operations/install-macos.md) · [Documentation](docs/index.md) · [简体中文](README.zh-CN.md)

## What gets easier with DeckLab

- **Keep track of the board when its port changes.** Reconnect USB and `COM5` might become `COM8`. Linux can renumber `/dev/ttyUSB0` too. The name and history follow the [verified board serial number](docs/modules/device-identity.md).
- **Find the boot that failed.** The workstation captures serial output even with all tabs closed. If SSH stops responding, compare the log from U-Boot through Linux against the last good boot or another board.
- **Debug together.** Send a colleague a scoped link to the live serial console. Hand over keyboard control when needed, or open separate SSH sessions to work independently.
- **Move files before networking works.** With a working serial shell, upload a patch, recover a log, or copy files between boards with integrity checks.
- **Reset a board and watch it come back.** A supported controller lets you reset remotely or enter download mode. With a flashing USB cable, supported boards can boot an image in RAM before you decide whether to write it to disk.
- **Give an AI agent access to the board.** An authorized MCP client can look up devices, search boot logs, and follow tasks. Review the selected board, actions, and results in your browser.

## Start with one serial cable

1. Set up the computer connected to the board.
   - [Windows x64](docs/operations/install-windows.md) · Run the full installer and open **DeckLab** from Start. Click the DeckLab icon in the system tray to reopen the workbench.
   - [Ubuntu amd64](docs/operations/install-linux.md) · Run `sudo apt install ./decklab_<version>_amd64.deb` with the downloaded filename. Open DeckLab from the **D** icon in the top bar or run `decklab-open`.
   - [Arch Linux x86_64](docs/operations/install-linux.md#arch-linux-x86_64) · Install the full native package with `sudo pacman -U ./<filename>.pkg.tar.zst` and run `decklab-open`.
   - [Mac with Apple silicon](docs/operations/install-macos.md) · Requires macOS 14 or later. Open the DMG and double-click **Install DeckLab**.
2. On that computer, set the administrator password in the [local workbench](http://127.0.0.1:8898/). Connect the board’s UART or Debug port and power the board. Choose **Open serial** in **View serial logs**. You can read output before identifying the board. [First-use checklist and troubleshooting](docs/operations/first-run.en.md)
3. Verify the board's identity and give it a memorable name. After the next reboot, open [History logs](docs/operations/log-operations.md#boot-records) to read the output or select **Compare boots** to see what changed.

**Only have a flashing cable?** Put the board in download mode, connect the USB data cable and choose **Flash via USB only** in setup or the device list. Select the physical USB port and verify the board serial before [flashing the board or creating boot or installation media](docs/modules/flashing.md).

**Using a custom controller, relay or meter?** In **System settings → Plugins → [Custom serial driver](docs/operations/serial-drivers.md)**, adapt an example to your device's protocol. Test commands with simulated replies before connecting hardware, then export your driver to share it.

One workstation is enough. The installer includes the web interface and CLI. Browsers and MCP clients can connect from other machines. For a shared lab, an optional [resource center](docs/modules/fleet.md) allocates boards across workstations for a set time.

## Ask an agent to investigate a failed boot

On the device page, open **AI access**. To let an agent read logs for just this board, set **Access scope** to **This board** and **Device permissions** to **Observer**. Select **Generate and copy for AI**, paste the previewed configuration into a trusted MCP client, and ask a question like this one.

> Compare the last two boots of this board. Find the first difference that could affect startup, quote the surrounding log lines, and suggest the next check. Do not reboot the board or write to it.

The default scope is **All boards**. The board name in the prompt guides the agent. The [grant scope and role](docs/modules/agent-access.md) enforce access. Keep the credentials in the copied configuration private.

### Follow long-running operations

A client that advertises [MCP Tasks](docs/development/mcp-tasks.md) can follow a flash, a test plan or a terminal wait on the same `/mcp` endpoint. The station keeps working if the client disconnects. Reconnect with the same grant and `taskId` to check the result before retrying a write. Other clients keep their existing tool responses. See [Codex and Claude Code settings](docs/development/mcp-task-clients.md#客户端配置示例).

## Explore further

[Serial and SSH](docs/modules/serial-and-ssh.md) · [Controller wiring](docs/modules/hardware-control.md) · [Flashing](docs/modules/flashing.md) · [RAM boot](docs/modules/ram-boot.md) · [ADB](docs/modules/adb.md) · [Remote desktop](docs/modules/remote-desktop.md)

[CLI](docs/modules/agent-access.md#使用命令行) · [HTTP API](docs/reference/http-api.md) · [MCP tools](docs/modules/mcp.md) · [Architecture](docs/modules/architecture.md) · [Contributing](CONTRIBUTING.md) · [License](LICENSE) · [Third-party notices](THIRD_PARTY.md)
