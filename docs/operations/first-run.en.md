# Read your first serial log

[简体中文](first-run.md)

Install DeckLab on the computer connected to the board. This computer is the **workstation**. A single serial connection is enough to read logs. You can set up the rack, controller and network later.

## Open the workbench

| Workstation | First launch |
| --- | --- |
| [Windows x64](install-windows.md) | Run the full installer under your usual account. For serial logs you can skip the flashing driver and container software. Open **DeckLab** from Start or use its system tray icon if available. |
| Ubuntu amd64 | In the download directory, type `sudo apt install ./decklab_`, press Tab to complete the file name and check the version before installing. If the browser stays closed, open **DeckLab** from the application menu or run `decklab-open` as your usual user. |
| [Mac with Apple silicon](install-macos.md) | If a DMG is available, open it and double-click **Install DeckLab**. You can manage the station from the menu bar. For ZIP-only releases, extract `decklab-<version>-macos-arm64-complete.zip`, open `Install-DeckLab.command`, type `y` and press Return. You can close Terminal after installation. Both methods start the station when you sign in to this Mac account. |

**Trying DeckLab without installing it on your Mac?** Open `Start-DeckLab.command` in the extracted folder and leave Terminal open while collecting. Before installing the background service, wait for tasks to finish and press Control-C in that terminal. Both previews run in the foreground only. For flashing, use the USB preview or the complete package. Remote desktop requires the complete package.

On the workstation, open the [local setup page](http://127.0.0.1:8898/setup) if needed. Set and save an administrator password of 12–256 characters. This password controls the DeckLab website. The board, SSH and remote desktop use their own accounts.

If setup switches to a verified HTTPS domain, check the address. With one-time filling enabled, click **Sign in and continue** and save the password for that domain if your browser offers to. A browser can store passwords for the local address and the domain separately. Choose **Continue without saving** to skip this step.

**Using only a USB flashing cable?** If the board is in download mode, connect the USB data cable to its flashing port. On Windows, install the USB flashing driver first. In the setup guide or the device list, choose **Flash via USB only**. [Select the USB port and check the board serial](../modules/flashing.md) before flashing or creating media. For media creation, connect the SD card or supported USB drive to the board.

## Find your port

1. Connect the board’s **UART** or **Debug** port to the workstation, then power the board. A charge-only cable or a flashing port may carry no serial output.
2. In **View serial logs**, find the port, such as `COM8`, `/dev/ttyUSB0` or `/dev/cu.usbserial-1`. Leave the guide open while connecting the cable. If other ports are already present, choose **Show only new ports** to narrow the list.
3. Choose **Open serial**. Boot messages or a login prompt confirm the connection. You can read the output even before the board is identified. If you closed the guide, select the port in the device list.

| What you see | What to check |
| --- | --- |
| No ports | Open **USB topology**, clear **Show DeckLab branches only** and look for the hub and adapter. Check [Mac serial ports](install-macos.md#插上线后找不到串口) under `/dev/cu.*`, Ports in Windows Device Manager, or `/dev/ttyUSB*` and `/dev/ttyACM*` on Linux. If the adapter is missing, check the data cable and driver. |
| Busy or access denied | Close your own connection in any other serial program. Check port permissions on the workstation. DeckLab retries automatically. |
| No output, or garbled text | Check **History logs** and the board’s baud rate. A board that has finished booting may be quiet until its next normal start. |
| Another computer cannot open DeckLab | Use the workstation’s actual HTTPS address. The address `127.0.0.1` always points to the computer running the browser. Check the workstation’s network settings and firewall. |
| Forgotten password | Open **Forgot the administrator password?** on the login page. Follow the instructions for the workstation’s operating system. Keep the data directory. |

## Next steps

- To try the workbench without a board, run [the isolated demo](demo.md#check-an-installed-package). It has its own temporary devices and address.
- To use the graphical desktop, select an identified board and choose **Desktop**. Automatic detection tries USB ADB first. Without ADB, sign in to an idle Linux shell on the serial console and set up SSH for this board on a reachable network. The picture travels over the network.
- To try a test case, open **Case library → Local testing**. For team tests on a single board, open **Station setup** from that board’s case library. Only that board is selected by default.
- To manage multiple boards, open **Wiring guide** and match the boards to rack positions.
