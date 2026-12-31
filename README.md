# DeckLab

**Connect a board to one computer so your team and AI tools can debug it together.**

DeckLab manages the connections to your development boards. Plug a serial adapter, a flashing cable and a debug probe into separate USB ports and [group them under one device](docs/modules/device-identity.md#把多条通路放在同一台设备下). Track a board by its verified serial number or use port mode to keep a fixed test position when you swap boards. Open the USB topology by device to see which cable does what.

Start with a single serial cable to watch live logs. Add ESP32 controls, ADB, SSH, remote desktop or [a custom driver](docs/development/channel-drivers.md) as needed. Invite a colleague to debug from the browser or give an AI client scoped access through MCP to select an image, flash a board and check its boot log.

[Download for Windows, Ubuntu, Arch Linux or macOS](https://github.com/qianqiu-2020/decklab/releases/latest) · [macOS setup for Apple silicon](docs/operations/install-macos.md) · [Documentation](docs/index.md) · [简体中文](README.zh-CN.md)

![Browsers and AI clients connect to the workstation. The workstation connects to the board over serial, USB, ESP32 button controls and the network.](docs/assets/decklab-system-en.png)

## What gets easier with DeckLab

- **Debug together.** Send a colleague a scoped link to the live serial console. Hand over keyboard control when needed, or open separate SSH sessions to work independently.
- **Give an AI agent access to the board.** An authorized MCP client can look up devices, search serial logs, and follow tasks. Review the selected board, actions, and results in your browser.
- **Reset a board and watch it come back.** A supported controller lets you reset remotely or enter download mode. With a flashing USB cable, supported boards can boot an image in RAM before you decide whether to write it to disk.
- **Keep track of the board when its port changes.** Reconnect USB and `COM5` might become `COM8`. Linux can renumber `/dev/ttyUSB0` too. The name and history follow the [verified board serial number](docs/modules/device-identity.md).
- **Move files before networking works.** With a working serial shell, upload a patch, recover a log, or copy files between boards with integrity checks.
- **Keep the log when you close the browser.** The workstation keeps collecting serial output. Search by time or keyword, mark the evidence and share it with a teammate.

## Start with one serial cable

1. Set up the computer connected to the board.
   - [Windows x64](docs/operations/install-windows.md) · Run the full installer and open **DeckLab** from Start. Click the DeckLab icon in the system tray to reopen the workbench.
   - [Ubuntu amd64](docs/operations/install-linux.md) · Run `sudo apt install ./decklab_<version>_amd64.deb` with the downloaded filename. Open DeckLab from the **D** icon in the top bar or run `decklab-open`.
   - [Arch Linux x86_64](docs/operations/install-linux.md#arch-linux-x86_64) · Install the full native package with `sudo pacman -U ./<filename>.pkg.tar.zst` and run `decklab-open`.
   - [Mac with Apple silicon](docs/operations/install-macos.md) · Requires macOS 14 or later. Open the DMG and double-click **Install DeckLab**.
2. On that computer, set the administrator password in the [local workbench](http://127.0.0.1:8898/). With the board powered off, connect its UART or Debug port using the [pin guide](docs/operations/first-run.en.md#find-your-port). In **View serial logs**, choose the new port and select **Open serial**, then power on the board. You can read output before identifying the board. [First-use checklist and troubleshooting](docs/operations/first-run.en.md)
3. Verify the board's identity and give it a memorable name. Open [History logs](docs/operations/log-operations.md#boot-records), find an error and share the line with an authorized teammate.

**Adding ESP32 controls?** [Choose a control port](docs/modules/hardware-control.md#先认清-esp32-专用控制线) first. Before mounting a K3 Pico-ITX or K1 MUSE Pi Pro, ask a hardware technician to bring out two leads from each of the two buttons. Each lead needs a male pin and a label identifying its solder pad. On CoM260, use J14 directly.

Open **System settings → Flashing & wiring → Setup wizard**. Follow the wiring diagram for your board, then verify its serial number under **Identify**. Skip rack assembly if you have no rack.

**Only have a flashing cable?** Put the board in download mode, connect the USB data cable and choose **Flash via USB only** in setup or the device list. Select the physical USB port and verify the board serial before [flashing the board or creating boot or installation media](docs/modules/flashing.md).

**Using a custom controller, relay or meter?** In **System settings → Plugins → [Custom serial driver](docs/operations/serial-drivers.md)**, adapt an example to your device's protocol. Test commands with simulated replies before connecting hardware, then export your driver to share it.

One workstation is enough. The installer includes the web interface and CLI. Browsers and MCP clients can connect from other machines. For a shared lab, an optional [resource center](docs/modules/fleet.md) allocates boards across workstations for a set time.

## Ask AI to flash the latest image

This example uses a K3 with a paired flashing USB port and a connected serial console. Back up the SSD first and make sure the board can restart.

1. Select the device and open **AI access**. Set **Access scope** to **This board**. Choose **Maintainer** for flashing or **Observer** to read logs. Use a workstation address the client can reach.
2. Select **Generate and copy for AI**. Paste the entire prompt into a private chat in a trusted client that supports remote MCP. Ask it to add the connection, keep existing services and list the board serials it can see. For an existing connection, use **Copy device task instructions**.
3. Check the serial number, then send this request.

> Flash only this K3’s system SSD with the latest stable Bianbu Minimal image from the store, wait for my confirmation before writing, then check the boot over serial.

Review the image filename, disk ID, capacity and write scope. Stop if there is no matching stable release or the target is ambiguous. Check both the flash record and the new boot log afterward.

The default scope is **All boards**. The board name in the prompt guides the agent. The [grant scope and role](docs/modules/agent-access.md) enforce access. Keep the credentials in the copied configuration private.

### Follow long-running operations

A client that advertises [MCP Tasks](docs/development/mcp-tasks.md) can follow a flash, a test plan or a terminal wait on the same `/mcp` endpoint. The station keeps working if the client disconnects. Reconnect with the same grant and `taskId` to check the result before retrying a write. Other clients keep their existing tool responses. See [Codex and Claude Code settings](docs/development/mcp-task-clients.md#客户端配置示例).

## Explore further

[Serial and SSH](docs/modules/serial-and-ssh.md) · [Controller wiring](docs/modules/hardware-control.md) · [Flashing](docs/modules/flashing.md) · [RAM boot](docs/modules/ram-boot.md) · [ADB](docs/modules/adb.md) · [Remote desktop](docs/modules/remote-desktop.md)

[CLI](docs/modules/agent-access.md#使用命令行) · [HTTP API](docs/reference/http-api.md) · [MCP tools](docs/modules/mcp.md) · [Architecture](docs/modules/architecture.md) · [Contributing](CONTRIBUTING.md) · [License](LICENSE) · [Third-party notices](THIRD_PARTY.md)
