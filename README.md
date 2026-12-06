# DeckLab

DeckLab is a development-board workbench for Windows and Ubuntu. Each workstation
manages its boards' serial, USB, network and power-control connections. The same
workstation handles access, reservations, tasks and execution records for people,
CI jobs and agents. Serial capture and background tasks continue when the browser closes.

[简体中文](README.zh-CN.md) · [Documentation](docs/index.md) · [Releases](https://github.com/qianqiu-2020/decklab/releases/latest)

## Install and open a board

Install one package on the computer physically connected to the boards. For a
new workstation, choose a `decklab-station` package when the [release page](https://github.com/qianqiu-2020/decklab/releases/latest)
offers one. The release also has direct links for the [Windows x64 full installer](https://github.com/qianqiu-2020/decklab/releases/latest/download/decklab-windows-x64-setup.exe)
and [Ubuntu amd64 full package](https://github.com/qianqiu-2020/decklab/releases/latest/download/decklab_latest_amd64.deb).
On Ubuntu, install the downloaded `.deb` with `sudo apt install ./decklab_latest_amd64.deb`
for the full package or `sudo apt install ./decklab-station_latest_amd64.deb` for the light package.
On Windows, run the installer and start DeckLab from the Start menu. Open
`http://127.0.0.1:8898/`. From another computer, use the authenticated LAN address
shown by DeckLab.

To connect an AI client, open **AI access** on the board page, choose the grant
scope and configure the client with the displayed Streamable HTTP `/mcp` URL
and Bearer token. A client on another computer needs an address it can reach.
[MCP setup and migration](docs/modules/mcp.md)

Connect a board's serial adapter to capture its console. Connect its USB flashing
cable as well if you need to load an image. The two links are independently
identified because they can appear at different times and serve different
purposes. The [device identity guide](docs/modules/device-identity.md) explains
how to confirm that both belong to the same board.

For existing installations, use the [Linux upgrade instructions](docs/operations/install-linux.md#upgrade-an-existing-installation)
or the [Windows upgrade instructions](docs/operations/install-windows.md#升级现有安装).

## How workstation interfaces call each other

### Browser, external MCP and built-in Hermes

```mermaid
flowchart TB
    Browser["Browser or script"] -->|"HTTP /api/..."| Web["Workstation Web · checks credentials"]
    Remote["External Hermes or another MCP client"] -->|"Streamable HTTP /mcp"| Web
    Web -->|"Forward /mcp over host loopback"| Gateway["Go MCP gateway"]
    Gateway -->|"Tool catalog and calls over process pipes"| Adapter["Tool adapter in the Web process"]
    Adapter -->|"Other calls use the original credential"| Web
    Adapter -->|"Device directory and capabilities"| Station
    Web -->|"Device APIs"| Station["Station hardware backend"]
    Web -->|"Start the device assistant or a graphical test"| Runner["Host agent execution service"]
    subgraph Container["Per-turn Hermes container"]
        Hermes["Built-in Hermes"] -->|"Streamable HTTP /mcp over container loopback"| Tools["MCP endpoint with per-turn tools"]
    end
    Runner -.->|"Starts container"| Hermes
    Tools -->|"Tool requests over container process pipes"| Runner
    Runner -->|"Device APIs within the turn's grant"| Station
```

The workstation publishes one `/mcp` URL. Built-in Hermes runs without network
access and connects to an endpoint on its own loopback interface. The host agent
execution service supplies the tools for the turn, forwards board operations and
records the results. Both paths use Streamable HTTP and reach the same hardware
backend through separate tool handlers. The diagram shows the current source's
pipe connection to the Go gateway. See the
[internal interfaces](docs/modules/architecture.md#这些内部接口分别做什么) for older gateways.

### How the hardware backend captures output and runs tasks

```mermaid
flowchart TB
    API["Web API or host agent execution service"] -->|"e.g. POST /api/task-start"| Station["Station hardware backend · manages connections and dispatch"]
    Station -->|"Reservations and task state over process pipes"| Core["Go workstation core · station-registry-service"]
    Core -->|"Reads and writes devices, reservations and tasks"| DB[("registry.sqlite3")]
    Station -->|"Manages each serial port"| Capture["Serial capture · one reader per port"]
    Station -->|"Selects the connection for each task"| Exec["Connection executors · sessions, flashing processes and board control drivers"]
    Exec -->|"Serial writes, ADB, Fastboot, SSH, RDP or VNC"| Board["Development board"]
    Exec -->|"Serial board control, Home Assistant or Redfish"| Controller["Board controller"]
    Controller -->|"Power, reset or download mode"| Board
    Board -->|"Continuous serial output"| Capture
    Capture -->|"Append by connection"| Logs[("Log archive")]
    Capture -->|"Feed by session"| Parser["Shared Go terminal parser · per-session queues"]
```

For an ADB command, the hardware backend sends `accept-board` to the Go
workstation core. The core checks the board, reservation and request identity,
then records the task. The hardware backend dispatches the command over ADB
and updates the same task with its output and exit code. Other serial ports
continue capturing output. Flashing runs in a separate process. Writes to the
same serial port follow its reservation and ordering rules. The shared terminal
parser, log storage and database can affect throughput under load.
See the [task sequence and process boundaries](docs/modules/architecture.md)
and [the board connection model](docs/development/board-links.md).

## Schedule boards across workstations

```mermaid
flowchart LR
    CI[CI or agent] -->|Request, execute, watch, release| Center[Optional resource scheduler<br/>Kubernetes or standalone]
    Win[Windows workstations] -->|Register, poll for work, report results| Center
    Linux[Ubuntu workstations] -->|Register, poll for work, report results| Center
    Win --> WBoards[Local boards]
    Linux --> LBoards[Local boards]
```

A workstation can run independently. In a shared lab, the scheduler allocates
boards by project. Each workstation checks its local reservations before
running a scheduled task and keeps the board credentials and original logs.
See [resource scheduling](docs/modules/fleet.md) and
[deployment with separate Web and hardware hosts](docs/modules/distributed-nodes.md).

## Which release files do I need?

```text
Install on Windows or Ubuntu
├── Light station package     Web, serial, ADB, SSH, flashing and HTTP MCP
│   └── Optional desktop add-on, same version and channel, for RDP and VNC
└── Full installer            Workstation and desktop in one download

Add features or deploy separately
├── Board control              ESPHome or Modbus driver for the workstation OS
├── AI features                Docker and the Hermes runtime, as needed
├── Resource scheduling        Standalone center package
└── Web-only distribution      Web ZIP and its compatibility JSON

Ubuntu 22.04 offline kit
└── Install script and manifest
    ├── Same-channel station and desktop packages
    ├── APT archive with system and Docker Engine dependencies
    └── Hermes image archive for local import
```

Stable download names point to the versioned installers. Checksum files and
installation verification records are for verifying releases. On Windows, the
[complete offline kit](docs/operations/install-windows.md#windows-x64-完整离线安装)
uses the full installer, the Hermes image and separately sourced WSL and Docker
Desktop installers. GitHub carries the community edition. An organization can
build its own edition from the reviewed public core with private inputs and
publish it on a separate update channel. [Build and publish](docs/operations/release.md)

### Recognize the files by name

`VERSION` stands for a release number such as `1.19.135`. Both `x64` and
`amd64` mean 64-bit x86. For a new workstation, pick one of the first two rows.

| Purpose | Windows x64 | Ubuntu amd64 |
| --- | --- | --- |
| Light workstation | `decklab-VERSION-station-windows-x64-setup.exe` | `decklab-station_VERSION_amd64.deb` |
| Full workstation with remote desktop | `decklab-VERSION-windows-x64-setup.exe` | `decklab_VERSION_amd64.deb` |
| Add remote desktop to a light workstation | `decklab-VERSION-desktop-windows-amd64.zip` | `decklab-desktop_VERSION_amd64.deb` |
| Update the Web layer separately | `decklab-VERSION-web-windows-amd64.zip` | `decklab-web-assets_VERSION_amd64.zip` |

The `desktop` add-on handles board display, keyboard and mouse over RDP or
VNC. The light workstation already provides the DeckLab Web page, terminals,
flashing and MCP. A `web` update can include DeckLab's HTML, scripts, styles
and Web service code. The Web ZIP needs its matching compatibility JSON.
[Remote desktop and protocols](docs/modules/remote-desktop.md)

Modbus is an industrial device protocol. DeckLab's `modbus-driver` sends
serial commands to a Modbus RTU relay to reset a board. Use
`esphome-board-driver` with the corresponding ESPHome serial controller.
Pick the driver by controller hardware and the archive by workstation OS.
[Install board-control drivers](docs/modules/hardware-control.md)

## Choose the operation

| I need to… | Where to start |
| --- | --- |
| Follow a boot, recover a console or compare two runs | [Serial sessions and archives](docs/modules/serial-and-ssh.md) |
| Write an image, select a disk or recover NOR | [Flashing](docs/modules/flashing.md) |
| Select an image from a shared repository | [Image store](docs/modules/image-store.md) |
| Open a board's graphical session | [Remote desktop](docs/modules/remote-desktop.md) |
| Run a test or give an agent access to one board | [Tasks](docs/modules/tasks.md) and [agent access](docs/modules/agent-access.md) |
| Put the browser service and hardware controller on different hosts | [Distributed nodes](docs/modules/distributed-nodes.md) |

## Try it or build it

Run `python3 decklab_demo.py` to open a hardware-free workspace at
`http://127.0.0.1:8899/`. It provides simulated boards and logs for exploring
the interface. [Demo guide](docs/operations/demo.md)

See the [architecture](docs/modules/architecture.md) for code ownership and the
[complete build guide](docs/development/complete-build.md) for Linux and Windows
build inputs. The [contribution guide](CONTRIBUTING.md) lists the checks for
application changes. Review the [license](LICENSE) and
[third-party notices](THIRD_PARTY.md) before redistributing packages.
