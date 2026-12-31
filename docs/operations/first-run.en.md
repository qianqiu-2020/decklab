# Read your first serial log

[简体中文](first-run.md)

Install DeckLab on the computer connected to the board. This computer is the **workstation**. A single serial connection is enough to read logs. You can set up the rack, controller and network later.

## Open the workbench

Choose the package for the workstation on the [release page](https://github.com/qianqiu-2020/decklab/releases/latest) or use your organization’s download page. Run Linux installation commands from the download directory using the actual filename.

| Workstation | First launch |
| --- | --- |
| [Windows x64](install-windows.md) | Run the full installer under your usual account. For serial logs you can skip the flashing driver and container software. Open **DeckLab** from Start or click the DeckLab icon in the system tray. |
| Ubuntu amd64 | In the download directory, type `sudo apt install ./decklab_`, press Tab to complete the file name and check the version before installing. If the browser stays closed, open **DeckLab** from the application menu or run `decklab-open` as your usual user. |
| [Arch Linux x86_64](install-linux.md#arch-linux-x86_64) | Install the full `.pkg.tar.zst` package with `sudo pacman -U ./<filename>.pkg.tar.zst`. Run `decklab-open` or open [local setup](http://127.0.0.1:8898/setup). |
| [Mac with Apple silicon](install-macos.md) | Open the DMG, double-click **Install DeckLab** and choose **Install and Start**. Use the menu bar to manage the station. It starts when you sign in to this Mac account. |

Opening DeckLab from the tray, menu bar or desktop shortcut checks for an existing tab at the same address in the same browser profile. If the browser blocks switching tabs, select your original DeckLab tab. To open a second workbench, paste the station address into a new tab.

**Upgrading on Windows?** Setup switches the old default **DeckLab** desktop shortcut to the tray launcher. If you have no desktop shortcut, select **Create a desktop shortcut** to add one. After a successful upgrade, Setup removes the old access-mode entries for this installation from Start. It keeps shortcuts with custom arguments or a different target. You can also open `decklab-tray.exe` in the installation folder.

**Upgrading an internal Mac station from 1.19.215 or 1.19.216?** Open the new internal DMG once and choose **Update and Start**. After that you can update from DeckLab. Community users continue to update from a DMG. See [running without installation](install-macos.md#从-dmg-取出命令行工具) for a temporary station.

On the workstation, open the [local setup page](http://127.0.0.1:8898/setup) if needed. Set and save an administrator password of 12–256 characters. This password controls the DeckLab website. The board, SSH and remote desktop use their own accounts.

If setup switches to a verified HTTPS domain, check the address. With one-time filling enabled, click **Sign in and continue** and save the password for that domain if your browser offers to. A browser can store passwords for the local address and the domain separately. Choose **Continue without saving** to skip this step.

**Using only a USB flashing cable?** If the board is in download mode, connect the USB data cable to its flashing port. On Windows, install the USB flashing driver first. In the setup guide or the device list, choose **Flash via USB only**. [Select the USB port and check the board serial](../modules/flashing.md) before flashing or creating media. For media creation, connect the SD card or supported USB drive to the board.

Before sharing a Windows workstation, check **Windows Firewall** in the collaboration dialog. Test the workstation home page from the other computer. Local serial viewing needs no inbound firewall exception.

## Choose a path in the setup guide

- **Read one board’s logs.** Stay on **Access** and follow the steps below. If you only have a flashing cable, select **Flash via USB only**.
- **Set up a rack.** In **Overview**, choose the boards from the bottom layer up and leave unused layers empty. Use **Build rack** to download the print files and follow the [assembly illustrations](../modules/hardware-control.md#选择整架或补打单件). Skip straight to **Wiring** if the rack is ready.
- **Prepare the button leads.** For ESP32 control of a K3 Pico-ITX or K1 MUSE Pi Pro, ask your hardware team to bring out four labeled male pins before mounting the board. Use Download and Power on Board0, or Download and Reset on Board1–3. CoM260 has pins on J14. Skip this step for serial logs alone.
- **Pair an ESP32.** Connect one board at a time. Under **Identify**, select its serial port, controller and actual slot. Confirm it is safe to restart that board before entering download mode. Check the serial number and flashing USB port, then save the pairing.
- **Work with a colleague or AI.** Check the workstation address from the other computer before sending an invitation or pasting the connection prompt into a trusted AI client.

To return to the guide, open **System settings → Flashing & wiring → Setup wizard**.

## Find your port

The [pin diagram](../assets/uart-sockets.png) marks the supplied adapter’s female sockets on the board pins. White receives board TX, green sends to board RX and black connects ground. For other adapters, follow their signal labels.

1. Power off the board. Locate **UART** or **Debug** and check the signal voltage in the board manual. Connect board TX to adapter RX, RX to TX and GND to GND. Leave the supply wire disconnected and insulated. Plug the adapter into the workstation.
2. In **View serial logs**, find the port, such as `COM8`, `/dev/ttyUSB0` or `/dev/cu.usbserial-1`. Leave the guide open while connecting the cable. If other ports are already present, choose **Show only new ports** to narrow the list.
3. Choose **Open serial**, then power on the board. Boot messages or a login prompt confirm the connection. You can read the output even before the board is identified. If you closed the guide, select the port in the device list.

| What you see | What to check |
| --- | --- |
| No ports | Open **USB topology**, clear **Show DeckLab branches only** and look for the hub and adapter. Check [Mac serial ports](install-macos.md#插上线后找不到串口) under `/dev/cu.*`, Ports in Windows Device Manager, or `/dev/ttyUSB*` and `/dev/ttyACM*` on Linux. If the adapter is missing, check the data cable and driver. |
| Busy or access denied | Close your own connection in any other serial program. Check port permissions on the workstation. DeckLab retries automatically. |
| No new output | Check **History logs**. If a normal power-on produces no messages, switch the board off before checking that TX and RX cross and the ground lead is secure. |
| Logs appear but typing fails | Leave the read-only history view. Check your permissions and the input owner, then check adapter TX to board RX. |
| Garbled output | Check the baud rate and ground connection. |
| Another computer cannot open DeckLab | Use the workstation’s actual HTTPS address. The address `127.0.0.1` always points to the computer running the browser. Check the workstation’s network settings and firewall. |
| Forgotten password | Open **Forgot the administrator password?** on the login page. Follow the instructions for the workstation’s operating system. Keep the data directory. |

## Next steps

- To try the workbench without a board, run [the isolated demo](demo.md#check-an-installed-package). It has its own temporary devices and address.
- To use the graphical desktop, select an identified board and choose **Desktop**. Automatic detection tries USB ADB first. Without ADB, sign in to an idle Linux shell on the serial console and set up SSH for this board on a reachable network. The picture travels over the network.
- To try a test case, open **Case library → Local testing**. For team tests on a single board, open **Station setup** from that board’s case library. Only that board is selected by default.
- To manage multiple boards, open **Wiring guide** and match the boards to rack positions.
