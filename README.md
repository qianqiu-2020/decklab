# DeckLab

DeckLab is a development-board workbench for Windows and Ubuntu. Each workstation
manages its boards' serial, USB, network and power-control connections. The same
workstation handles access, reservations, tasks and execution records for people,
CI jobs and agents. Serial capture and background tasks continue when the browser closes.

[简体中文](README.zh-CN.md) · [Documentation](docs/index.md) · [Releases](https://github.com/qianqiu-2020/decklab/releases/latest)

## Install and open a board

Install one complete package on the computer physically connected to the boards.
Choose the [Windows x64 installer](https://github.com/qianqiu-2020/decklab/releases/latest/download/decklab-windows-x64-setup.exe)
or the [Ubuntu amd64 package](https://github.com/qianqiu-2020/decklab/releases/latest/download/decklab_latest_amd64.deb).
On Ubuntu, run `sudo apt install ./decklab_latest_amd64.deb`.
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

### Browser assistant, background tests and external MCP

```mermaid
flowchart LR
    Browser["Browser assistant"] -->|"Advances model and tool steps"| Web["Workstation Web · credential checks"]
    Cases["Graphical test library"] -->|"Submits a background job"| Web
    Client["External AI client"] -->|"Streamable HTTP /mcp"| Web
    Web -->|"Forwards /mcp"| Gateway["Go MCP gateway"]
    Gateway -->|"Tool adapter · original credential"| Station["Station hardware backend"]
    Web -->|"Assistant steps and test jobs"| Runner["AI execution service"]
    Runner -->|"HTTPS model requests"| Provider["Model provider"]
    Runner -->|"Tools authorized for the current turn"| Station
    Runner -->|"Chat, steps and original screenshots"| Archive["Workstation archive"]
```

The browser advances interactive chats. The workstation continues graphical
test jobs after the browser closes. Model keys are stored on the workstation.
External clients such as Codex can connect to the workstation's `/mcp` URL.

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

| Install DeckLab | File |
| --- | --- |
| Windows x64 | `decklab-VERSION-windows-x64-setup.exe` |
| Ubuntu amd64 | `decklab_VERSION_amd64.deb` |

The installer includes remote desktop, the browser assistant and background
graphical tests. Install optional board control drivers from **System Settings → Plugin Market**.
Use the separate resource center package when deploying a scheduler. Fixed
download links point to the versioned installers. Each release channel has its
own verified installers and updates. [Build and publish](docs/operations/release.md)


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
