# Host and board configuration

## Web 的 HTTP 和 HTTPS 入口

HTTP 默认端口为 8898，HTTPS 默认端口为 8443。两者使用同一监听地址、设备、授权和历史记录。Debian 包和 Windows 局域网模式默认监听所有接口，包括回环、Wi-Fi、以太网及 Tailscale。系统支持时同时接受 IPv4 和 IPv6。接口出现或地址变更后，新地址即时可连。HTTPS 端口由反向代理提供时，代理负责监听和证书。

首次启动原生 HTTPS 时，控制机会在数据目录的 `web-tls/` 生成专属证书。用控制机的局域网 IP 或主机名打开 HTTPS。客户端首次使用时，从可信的控制机取得 `/DeckLab-Root-CA.cer`，核对证书指纹后导入受信任的根证书。升级保留此信任关系。首次通过新 IP 访问时，原生 HTTPS 会用同一根证书签发涵盖该 IP 的站点证书。

可通过「系统配置 → 访问与共享 → 高级访问设置」或环境变量 `DECKLAB_HTTPS_PORT` 指定内置 HTTPS 端口。使用外部代理时，将内置 HTTPS 端口设为 0，避免重启后两者争用端口。使用组织证书时，同时设置 `DECKLAB_HTTPS_CERT` 和 `DECKLAB_HTTPS_KEY` 为证书链和私钥的 PEM 文件路径，并允许 Web 服务账号读取。HTTPS 启动失败会在服务日志记录原因，HTTP 继续可用。

在「系统配置 → 访问与共享 → HTTPS 证书」选择证书来源，也可设置 `DECKLAB_HTTPS_CERT_MODE`。默认 `auto` 优先使用已有证书；内部安装包注册到随包配置的中心后，尝试由该中心签发。选择 `center-issued` 可向自行配置的中心申请，`provided` 使用已有证书，`self-signed` 由工位生成证书。中心签发成功后，工位在同一个端口更新证书。本机仍可用 HTTP 管理。

在「系统配置 → 访问与共享 → 网页登录 → 工位对外地址」可指定设备、日志行、MCP 和安装器共用的 HTTPS 地址，例如 `https://station.example.test`。保存并应用 Web 配置后生效。留空时优先使用中心证书的第一个地址，其次使用工位的局域网地址。同机的 MCP 客户端仍可选择「本机」。客户端需要能够访问该工位，并信任签发证书的根 CA。

## Web settings, export and import

Forgot the workstation administrator password? Follow the local reset instructions for
[Ubuntu](../operations/install-linux.md#忘记管理员密码), [Windows](../operations/install-windows.md#忘记管理员密码) or the [macOS](../operations/install-macos.md#忘记管理员密码).
The HTTP and HTTPS listeners use the same administrator password.

Open **系统配置 / System settings** using the primary Web credential. Choose
**Access & sharing**, **Serial & login**, **Flashing & wiring**, or **Logs & files**
for routine changes. **Device preferences** contains bulk labels and port probes.
**Advanced** contains service paths. The Web service and collector run on
the same workstation and share one settings document.
The settings and import forms never execute hardware commands, identify a board,
or change a board's password.

1. Edit fields or use **Import & export** to load a version-1 `decklab-settings`
   package as a draft. Embedded JSON documents take precedence over their file
   paths. Enter `{}` to clear a document's assignments.
2. Choose **保存配置 / Save settings**. Use **查看改动 / Review changes** to check
   the scope before saving. Validation and revision checks apply to every save.
   A field edit saves only the modified values, allowing other fields to continue
   using launch defaults or external configuration files.
3. For fields that require a restart, choose **重启并应用**. The page distinguishes saved and active revisions.
   Control-only changes preserve the collector. Collector changes close SSH
   sessions and briefly interrupt terminals; the existing process re-executes
   only after closing its serial readers. Active tasks, flash/recovery holds,
   concurrent writes, console operations and input reservations block activation.
   Release them and retry. Changed addresses/passwords require reopening with
   the new address/credential. Activation failures remain visible on GET.

Settings are stored privately in `<launch DECKLAB_BASE>/web-settings.json`
(mode 0600 on Unix). They override the launch environment and listener arguments
after restart. The original configuration anchor remains fixed even if Web
settings change `BASE`. Changing data directories does **not** migrate archives,
registry credentials or grants; retain the original launch directory for future
launches. Corrupt settings fail startup rather than silently dropping access
controls. Offline recovery: stop the service, preserve and repair the file or
move it aside, then restart with the original launch environment. Embedded JSON
is materialized privately under `<launch DECKLAB_BASE>/web-settings/<revision>/`
for existing loaders. Source configuration files and `/etc/decklab/decklab.env`
are not overwritten.

**导出分享配置** hides password fields and actor tokens as `{"$redacted":true}`.
Import preserves the target's existing value at that field; a hidden new field
without an existing value must be supplied. Review custom command strings and
positional helper arguments for credentials before sharing. **导出含密钥备份**
explicitly includes private values. Exports do not include board identity/history,
verified per-device SSH credentials or issued access grants; those remain in
existing registry/grant stores. This export is not a full service-data backup.

Device labels and port probe overrides have their own JSON section under
**Device preferences**. They remain in the existing registry. Choose **预览设备偏好**, then
**保存设备偏好** to apply them immediately, separately from restart-based host
settings. Export can optionally include them in the same package. Import stages
each section without saving it; an invalid device section stays editable and
does not prevent reviewing the host section. The complete package is at most
16 MiB; host and device API requests retain their separate 2 MiB / 1 MiB limits.

Device preference patches address registered boards by immutable serial and
ports by attachment path. Unknown boards must be identified first; import never
creates identities or links archives. Port `label` / `probe` set to `null` clears
that override; omission preserves it. Concurrent label changes, reconnections
or identity conflicts invalidate the preview. Busy or reserved devices and
flash recovery holds prevent applying affected settings. Changes and audit
entries commit in one SQLite transaction; label swaps do not move logs. Custom
probe commands are saved only and are never executed by import. Existing
verified SSH records retain their authentication-and-revision checks and are
managed through the device's SSH form; templates do not restore passwords as
already verified credentials.

The browser-preferences checkbox includes only language and personal device
order. They remain in the current browser's local storage; other browsers keep
their own preferences. No passwords/tokens are stored there. Device pages also retain their individual label, probe and verified SSH forms.


Most configuration is read when the Web service or collector starts. Linux packages use
`/etc/decklab/decklab.env`; Windows launchers inherit environment variables.
`DECKLAB_BASE` selects runtime storage.
`DECKLAB_STATIC` selects application assets. Keep development and installed
collectors on separate ports/data directories; never open the same serial port
from two collectors.

Full and station packages default to separate terminal audit writers for
each registered board when the collector initializes a fresh data directory.
The registry remembers that choice. Existing data directories retain their
audit mode. Set `DECKLAB_TERMINAL_AUDIT_PER_BOARD=1` to enable board audit
writes explicitly or `0` to write new audits to the registry instead.
Only `1` enables the override. To restore the recorded default, remove the
variable completely. An explicitly empty value disables per-board writes.
Command history continues to include existing board audits in either mode.
See [database upgrades](../operations/storage-upgrades.md) for the recovery set.

## Environment defaults

### Host paths, listening and authentication

The native Web process handles `/mcp` and the HTTP API together. Clients
supply their own credentials. Local access requires sign-in on installed
stations. `DECKLAB_TRUST_LOOPBACK` is a compatibility field (default `0`).
Setting it to `1` does not bypass authentication.

The installer uses two temporary variables. On Ubuntu,
`DECKLAB_SETUP_DESKTOP_USER` identifies the desktop session in which to
open the local setup page. On Windows, `DECKLAB_SETUP_RECEIPT` carries the
receipt digest used to verify a downloaded installer before removing it
after an update. Leave both unset in the service environment.

`DECKLAB_ARCHIVE_QUERY` carries a single search term for the standalone
archive scanner. It is not a persistent station setting.

| Variable | Default / behavior |
| --- | --- |
| `DECKLAB_BASE` | macOS uses `~/Library/Application Support/DeckLab`, Windows uses adjacent `data/` and installed Ubuntu uses `/data/decklab-data`. |
| `DECKLAB_STATIC` | Browser assets. Ubuntu uses `/usr/lib/decklab` and Windows uses `_internal` under the installation directory. Normally leave unchanged. |
| `DECKLAB_TERMINAL_GO_WORKER` | Empty uses the installed package’s default parser. Set an absolute path to a reviewed Go terminal worker before starting the collector to override it. See [terminal worker build and verification](../development/complete-build.md#原生-go-终端解析器). |
| `DECKLAB_PORT` | 8898; launch arguments apply until overridden by saved Web settings |
| `DECKLAB_BIND` | Web default `127.0.0.1`; Ubuntu and Windows LAN installations select `0.0.0.0` |
| `DECKLAB_SOCKET` | Linux and macOS default to `<base>/decklab.sock`. Ubuntu uses `/run/decklab/collector.sock`. Windows uses a loopback connection. |
| `DECKLAB_HANDOFF` | `<base>/collector-handoff.json`; short-lived same-host connection handoff |
| `DECKLAB_BY_PATH` | Linux `/dev/serial/by-path`. macOS filters USB callout nodes in `/dev` or follows selected serial links in a custom directory. Native Windows discovery uses SetupAPI. The settings page shows `Windows COM`. |
| `DECKLAB_NATIVE_ADB_COMMAND` | The collector uses the native worker for durable commands and file steps when both the worker and the selected ADB shell v2 transport support them. Set to `0` to select the ADB client. Set to `1` to require a compatible worker for durable commands. File steps and legacy shells can use the ADB client. The collector records the engine in the durable command receipt. |
| `DECKLAB_RESCUE_BIN` | Ubuntu defaults to `/usr/libexec/decklab/rescue.sh`. The older source default is `/usr/local/sbin/decklab-rescue.sh`. A custom executable requires an absolute path authorized in the service launch environment and matching privilege rules. The executable and parent directories must be root-owned, without symlinks or group/other write permission. Windows has no Linux recovery helper. |
| `DECKLAB_AUTH_TOKEN` | Primary Web credential. Installed stations without a configured administrator password require first-run setup on the local machine. Browser sign-in and API authentication remain required after setup. |
| `DECKLAB_AGENT_TOKENS_FILE` | Optional JSON actor/token map. Requires primary authentication. Linux, Windows and macOS read the Web process environment. A Mac background service does not inherit variables exported in a terminal. |
| `DECKLAB_DEVICE_AGENT_MODEL` | Optional model override for the device assistant, defaults to `deepseek-flash` |
| `DECKLAB_DEVICE_AGENT_URL` | Fallback HTTPS Chat Completions base address or full endpoint. Web settings take precedence |
| `DECKLAB_DEVICE_AGENT_KEY` | Fallback model credential used only when there is no saved `device-agent.json`. If that file is invalid or unreadable, the assistant stays disabled until the owner repairs or replaces the configuration. Keep it private to the service account (mode 0600 on Linux). |
| `DECKLAB_DEVICE_AGENT_HTTPS_PROXY` | Optional loopback HTTP CONNECT proxy for model requests, for example `http://127.0.0.1:3128`. DeckLab validates the model endpoint's HTTPS certificate through the tunnel |
| `DECKLAB_TITANX_API_URL` | Optional HTTPS origin for the personal TitanX setup form, such as `https://titanx.example.test`. Overrides the packaged default. No credentials, query or path |
| `DECKLAB_TITANX_BROKER` | Optional MQTT server and port for the personal setup form, such as `ssl://mqtt.example.test:8883`. Overrides the packaged default. Plain `tcp://` needs explicit confirmation in the form. Provide both TitanX credentials through [personal setup](../modules/titanx-workbench.md#接入个人设备) |
| `DECKLAB_TITANX_CASE_IMAGES` | Space-separated local Linux Docker image names allowed for optional container cases. Set in the Edge process environment. See [Docker case setup](../modules/titanx-workbench.md#按用例选择-docker-环境) |
| `DECKLAB_HTTPS_BIND` | Optional IP address for a dedicated, authenticated native HTTPS listener. Set the ordinary HTTP bind address to loopback and configure a Web owner credential. When unset, HTTPS uses the existing HTTP bind address and access policy. |
| `DECKLAB_HTTPS_LISTEN_ADDRESSES` | Comma-separated local IPs for native HTTPS while HTTP listens on all interfaces. Leave blank to use the HTTP bind address. Use separately from `DECKLAB_HTTPS_BIND`. With center-managed certificates, unavailable addresses are retried every 15 seconds while other listeners and certificate renewal continue. A fixed list never expands to other interfaces. |
| `DECKLAB_MCP_ENABLED` | Enabled by default. `0` disables `/mcp` while the Web API remains available. |
| `DECKLAB_MCP_ALLOWED_HOSTS` | Optional comma-separated public `hostname:port` authorities for MCP behind a proxy. Local hostnames, loopback and local LAN addresses are discovered automatically. A port wildcard such as `decklab.example.test:*` is allowed. Use an exact hostname |
| `DECKLAB_FLEET_CENTER_URL` | Resource center origin to prefill on an unenrolled workstation. HTTPS, or HTTP on loopback. A local deployment override replaces the packaged URL and CA together. Existing registrations keep their saved origin. |
| `DECKLAB_FLEET_CENTER_CA` | Optional path to a PEM certificate bundle for the exact HTTPS origin in `DECKLAB_FLEET_CENTER_URL`. This adds trust only to that center connection. |
| `DECKLAB_FIREWALL_PROGRAM` | Windows child process only. The read-only firewall check supplies the running Web executable path and overrides inherited values. Leave unset. |
| `DECKLAB_PUBLIC_ORIGIN` | Optional external HTTPS origin of this Web station, e.g. `https://station.example.test:9443`. Sharing uses its exact host and port. No path, credentials or query. |
| `DECKLAB_UI_LANGUAGE` | auto, en or zh-CN; auto follows the installer; browser choice takes precedence |
| `DECKLAB_SHARE_SECONDS` | 86400; new webpage share-link lifetime, 60–2592000 seconds |
| `DECKLAB_SCROLLBACK` | 262144; real-time per-stream cache bytes, 4096–16777216; byte cursors stay absolute |
| `DECKLAB_LOG_RETENTION_KEEP_MARKED` | `1` preserves archives with aliases and all files in a boot with an alias. `0` applies the retention age to marked archives |
| `DECKLAB_SSH_LIMIT` | 8; per-device SSH session limit, 1–128 |
| `DECKLAB_SSH_IDLE` | 1800; idle SSH expiry, 60–86400 seconds |

Set launch variables before starting the service. Saved Web settings take
precedence for editable fields. On Ubuntu, restart `decklab.service` for
listener or MCP changes and `decklab-collector.service` for hardware changes.
For a portable Mac station, stop with Control-C and relaunch `./decklab start`.
The installed Mac station uses the current user's fixed application data directory
and starts on login. Apply configuration in the Web UI. For a manual restart,
wait for idle, then run `./decklab service stop` and `./decklab service start` from
`~/Applications/DeckLab Station`. Socket paths must fit in 103 bytes, including
the filename. The collector cannot share the agent socket or its lock file.
On Windows, restart DeckLab after changing the launch environment. The
launcher manages separate Web, collector and agent processes. See
[installation](../operations/install-linux.md) and
[Windows launchers](../operations/install-windows.md).

The desktop worker runs independently of MCP. `DECKLAB_DESKTOP_WORKER`
selects its executable when no explicit path was supplied. Use a trusted
absolute path or leave it unset to use the installed worker. Ubuntu uses
`/usr/lib/decklab/desktop-worker/decklab-mcp-worker`. Windows uses
`_internal/desktop-worker/decklab-mcp-worker.exe` under the installation
directory. The Ubuntu `mcp-runtime/` directory and separate `mcp-worker.log`
belong to older installations such as 1.19.185. For native service logs and
source setup, see the [MCP guide](../modules/mcp.md#启动故障与日志).

### Serial and board defaults

| Variable | Default | Values / purpose |
| --- | --- | --- |
| `DECKLAB_BAUD` | 115200 | Integer 50–4000000; host adapter must support it |
| `DECKLAB_SERIAL_EXCLUDE_PORTS` | empty | Comma-separated exact names for ports the collector must skip, e.g. `COM1,COM8`, `/dev/ttyUSB0` or `/dev/cu.usbserial-1`. Full `/dev/serial/by-path/` paths are supported. Restart the collector to apply. |
| `DECKLAB_DATA_BITS` | 8 | 5, 6, 7, 8 |
| `DECKLAB_PARITY` | N | N, E, O |
| `DECKLAB_STOP_BITS` | 1 | 1, 2 |
| `DECKLAB_FLOW_CONTROL` | none | none, rtscts, xonxoff |
| `DECKLAB_NEWLINE` | auto | auto, cr, lf, crlf; generated shell command endings |
| `DECKLAB_SSH_USER` / `DECKLAB_SSH_PASSWORD` | root / development default | SSH credentials |
| `DECKLAB_CONSOLE_USER` / `DECKLAB_CONSOLE_PASSWORD` | SSH credentials | Serial fallback for an unknown OS or one without a serial login rule |
| `DECKLAB_PROBE` | linux | linux, custom or manual |
| `DECKLAB_PROBE_COMMAND` | empty | POSIX script when `DECKLAB_PROBE=custom`; at most 16 KiB |
| `DECKLAB_AUTO_CONFIGURE_SSH` | 1 for linux; 0 otherwise | Legacy serial root-provisioning permission; 0, 1, false, true. Normal SSH opens never change board credentials or policy |
| `DECKLAB_PROFILES` | unset | UTF-8 JSON profile file path; at most 64 KiB |

For serial identification, an explicit login in the selected board or port
profile takes priority over the station's `login_defaults` entry for the OS.
Without either, Bianbu and Debian use their respective built-in accounts.
The fallback profile and environment supply the remaining cases. A rejection
ends the login attempt. Set custom accounts for individual systems under
**System settings → Serial & login → Login defaults**.

A normal SSH connection first uses the verified station key for this board.
If key authentication or host verification fails, the connection stops.
Without a verified key, the service uses the account and password saved
for that board's serial. An authentication rejection opens credential entry.
Without saved credentials,
the service tries the profile password, then the built-in development defaults, without
repeating duplicate values. Only an explicit authentication rejection advances
that list; network failures and timeouts stop the attempt. Requests with an
explicit `ssh_user` or `ssh_password` use only those overridden credentials.

### Remembered SSH credentials

The primary station user can open **SSH settings → Passwordless SSH** on a
connected, identified board and select **Set up and verify** for an existing
Linux account. This writes one public key via USB ADB or the serial console.
It requires permission to modify that account's authorized keys. It leaves
SSH service policy and the existing password unchanged. The station verifies
the server key, boot ID and account over a new SSH connection before enabling
the identity. Authorized sessions and jobs can then use it without receiving
the private key. A reflash that changes the server keys requires verification
again. **Remove public key** removes only the matching entry and leaves
existing sessions connected.

The collector stores a separate Ed25519 seed and verified public host keys
per board serial under `<DECKLAB_BASE>/ssh-keys/`. These private files are
unencrypted. Protect the directory and backups like the registry. On Unix
the directory is mode 0700 and key files are mode 0600. On Windows, restrict
the service directory using its host ACLs.

After a web password connection succeeds, the server saves the verified account and
password for an identified device. This also remembers the working default
password on the first successful connection. Later connections reuse it after
service restart, replugging or a USB-port change, once the same device identity
has been restored. Labels, IP addresses and COM/tty numbers are not credential
keys. An unidentified connection can use SSH, but its credentials are not saved
for future connections; identify the board first for persistent reuse.

Use **SSH settings** to change the account or password. An existing account such
as `ubuntu` or `debian` can be used directly. The new pair replaces the saved
pair only after successful connection; failed authentication leaves the old
settings intact. The form shows the saved username and a blank password field;
the API never returns the stored password. Connection-generation and revision
checks prevent a late attempt from overwriting another device's or a newer
configuration. Cancellation and connection state are checked before saving;
cancellation after the database commit does not roll back saved settings. If
credential saving fails, the established SSH session remains available and the
response reports that the credentials were not saved. Reusing the saved pair
does not rewrite it.

Passwords are stored in the private `ssh_credentials` table of
`<DECKLAB_BASE>/registry.sqlite3`, separately from public device metadata and task
history. They are stored as plaintext so the service can authenticate again.
On Unix, the registry and its WAL/SHM files use owner-only permissions (0600);
Windows access follows the host directory's ACLs. Treat the registry and any
backups containing saved credentials as sensitive files. See
[database upgrades and recovery](../operations/storage-upgrades.md). Passwords are not kept in
browser storage or task records, and SSH settings do not change profile files or
serial-console login credentials. Agents can use server-saved credentials for
their permitted devices, but Agent connection attempts do not update them;
explicit Agent credential overrides apply only to that connection.

When authentication still fails, `ssh-authentication-failed` lets the web user
enter another SSH username and password. Normal SSH opens never reset root's
password or change sshd policy, regardless of `DECKLAB_AUTO_CONFIGURE_SSH`.
The separately requested `ssh-enable` operation may install/start the SSH service
from an already-root serial shell; it does not set root's password or enable
root password login. It requires authorization for that board change.

### Manual root SSH setup

For a Debian or Ubuntu board with OpenSSH already running and a usable root password, open its SSH settings and expand the root password login guide. Select the ADB setup button to preview a command for this board, then run it. An authorized USB ADB shell needs no board username or password. The command requires root or passwordless sudo. It checks the candidate sshd policy and reloads the service. It does not change the password. Once the task reports `SSH_CONFIG_OK=1`, connect in SSH settings to verify and save the account for this board.

If ADB is unavailable, use the serial terminal. Log in using the credentials supplied for the installed image, or use a sudo-capable account. Run the following steps individually, waiting for the prompt between them. In an existing root shell use `passwd root` only if a password needs setting, use an editor such as `vi` for the configuration, and omit `sudo` from the commands below.

Set the root password; sudo first asks for the current user's password, then
passwd asks twice for the new root password:

```sh
sudo passwd root
```

Edit the SSH server configuration:

```sh
sudoedit /etc/ssh/sshd_config
```

Set these directives at the beginning, before any `Include` line:

```text
PermitRootLogin yes
PasswordAuthentication yes
```

Check syntax before restarting, then inspect the effective global settings:

```sh
sudo /usr/sbin/sshd -t && sudo systemctl restart ssh
sudo /usr/sbin/sshd -T | grep -E '^(permitrootlogin|passwordauthentication) '
```

Both settings should report `yes`. Address-specific `Match` rules may also affect
the real client connection. Reconnect in the web UI with `root` and the password
you chose. See Ubuntu's [user management](https://ubuntu.com/server/docs/how-to/security/user-management/)
and [OpenSSH configuration](https://ubuntu.com/server/docs/how-to/security/openssh-server/)
for sudo prompts, directive precedence and service configuration.

### Console probe modes

`manual` provides raw terminal input/output and logging without shell login,
identity probes or the legacy root SSH provisioning workflow. Use it for firmware-only targets
and serial protocols that must not receive Linux commands. Such targets remain
unprovisioned until identified through a supported explicit workflow, but can
already be shared with an AI using a grant for that live connection.

The web **Probe settings** dialog is available before identification. Choose the
built-in Linux probe, a custom POSIX shell script, or manual mode. Saving does not
send anything to the board; use Identify to run a probe. A custom script may print
metadata such as `HOST=buildroot`, `MODEL=custom` and `IP=eth0 192.0.2.10/24` without
a serial. This returns metadata while leaving the connection unbound. Supplying
`SERIAL=` still requires a valid unique identity and the normal conflict checks.
Keep credentials out of probe scripts. Non-POSIX firmware uses the raw terminal.

Web preferences are stored in the registry by physical attachment and override
the profile's probe selection. Review them after replacing the target at that
port. They do not change baud, login credentials or hardware identity. Custom and
manual modes disable the legacy root SSH provisioning permission. Profile files can also specify
`probe: "custom"` with `probe_command` (at most 16 KiB); explicitly set
`auto_configure_ssh: false` for that mode.

Built-in probes use short POSIX shell input lines to accommodate BusyBox ash
interactive input limits. SSH status detection supports existing sshd/dropbear
processes when systemd is absent; this does not install or start a service on
Buildroot automatically.

## Per-board profiles

Early boot and kernel text fit the viewport. Firmware menu positioning retains
an 80-column layout and detected row count; a Linux boot banner restores text
mode. At an empty Linux shell prompt, the UI waits 400 ms before requesting
automatic size synchronization. The collector verifies the current byte offset,
input state, Linux profile and transaction/ownership state before writing setup.
No historical prompt or attachment alone triggers board input.

Idle-prompt recognition includes BusyBox ash path prompts such as `~ #`, `/ #`,
`/etc #` and `~/work $`, with a space or tab separating the path and prompt
character. Frontend and collector use the same conservative forms; login or
password prompts, U-Boot consoles and a prompt followed by typed input do not
trigger setup. The earlier user/host-only match could leave these BusyBox
prompts waiting indefinitely without sending the size command.

Terminal size setup is enabled only for the `linux` probe mode. `manual` and
`custom` modes continue to provide their existing terminal access without
sending Linux size-configuration commands. A setup request in either mode
returns HTTP 409 with `code=terminal-mode-disabled` and the message
`当前探测模式未启用 Linux 终端尺寸同步`; `not-idle` instead means an enabled Linux
terminal is waiting for a fresh idle prompt or matching output offset.

One viewer coordinates automatic sizing per connection; other viewers follow
the shared geometry. The actual input writer, explicit **Sync size**, or input ownership changes the
coordinator. Resize requests wait for the next idle prompt during a running
program. Geometry survives buffer eviction and resets on detected reboot. Replay starts
with the geometry at its first byte and applies subsequent changes in order.
Smaller viewing windows scale the same logical grid, including its bottom row;
they do not rewrite cursor coordinates or force their own row count.

Shell setup enables `echoctl`, UTF-8 editing in UTF-8 locales, and xterm-256color
only when board terminfo is available. It disables XON/XOFF only for profiles
without software flow control. Baud, parity and application raw modes stay intact.
APT keeps its source coordinates. At the first kernel banner, the viewer
resets the firmware screen, attributes and cursor/scroll modes. Serial
scrollback retains the last GNU GRUB menu with a starred boot entry, including
the selection colors, above the kernel output. Setup
sends the short resize command before environment configuration; automatic later
resizes omit the longer environment command. Captured bytes remain unchanged;
SSH negotiates dimensions through its own PTY.

BusyBox compatibility is checked with local BusyBox 1.30.1 `ash` and `stty` on an
isolated pseudo-terminal, including a 140-column, 42-row size change. This is
protocol regression coverage, not acceptance of a physical Buildroot board.

Built-in defaults follow the SpacemiT K3/Bianbu development workflow: 115200,
8N1, no flow control, console/SSH `root` with a development password, Linux probes
and the legacy root-provisioning permission enabled. Normal SSH opens still do
not modify credentials or sshd policy. Profiles are generic settings, not
automatic board-model detection or proof of support on other boards. The
example below explicitly disables the legacy root-provisioning permission for its Linux
profiles. The [hardware observations](device-identity-observations.md) list the
board and kernel combinations tested for identification. Check the
[identity selection rules](../modules/device-identity.md#自动选择规则) when a device appears under a new port.

Copy `examples/profiles.json` and replace its example serial
and physical port key. Omitted fields inherit environment defaults. Selection
uses board serial first, physical port key second, configured default last.
Labels and tty device names are not selectors. Linux keys are names under
`/dev/serial/by-path`; Windows uses USB location/interface keys and falls back
to COM names when topology is unavailable.

For the Ubuntu package, set the profile path in `/etc/decklab/decklab.env`
and restart the existing collector when idle. For example, after installing
a private copy of the profile file:

```ini
DECKLAB_PROFILES=/etc/decklab/profiles.json
DECKLAB_CONSOLE_PASSWORD=<board-password>
```

Windows PowerShell, before running an installed launcher:

```powershell
$env:DECKLAB_PROFILES = 'D:\DeckLab\profiles.json'
$env:DECKLAB_CONSOLE_PASSWORD = '<board-password>'
.\decklab.exe
```

Profiles can contain credentials; keep password files out of Git. The example
inherits passwords from the environment. Unknown fields, duplicate JSON keys
and invalid settings fail startup before opening devices. API snapshots expose
profile names and framing, never passwords.

Only the collector applies framing when opening a port. Identity binding may
select a different board profile; `settings_pending` reports that its framing
awaits reconnect. Assign a port profile when framing is needed before identity
discovery. Editing profiles requires a collector restart; restarting control/UI
does not reload them. The profile book snapshots environment defaults and the
configuration document at construction; later profile selection does not reread
environment variables or the JSON file. Linux accepts termios-supported speeds
and rejects other rates before opening a port; Windows delegates supported rates
to pySerial.

Optional archive retention and free-space warning thresholds are documented in
[log operations](../operations/log-operations.md). Retention defaults to disabled; diagnostics
can be exported with `decklabctl diagnostics` without board credentials or logs.

## Host transfer staging

The collector's artifact storage foundation reserves disk space and recovers
temporary files alongside its registry. Limits and temporary-file lifetimes are
documented in [TRANSFER_ARTIFACTS.md](../modules/file-transfer.md). Collector-owned upload/download tasks and
HTTP staging use these limits; browser and background CLI file transfers are integrated. These settings do not change agent grant expiry or serial/SSH log retention.

## Hardware helpers

Packages with the local flash executor automatically discover USB download
devices from the browser's flashing panel. Ordinary discovery does not require
`DECKLAB_FLASH` or a previous serial-console identification. A target without a
reliable board serial remains a separate USB target; its location is not a board
identity. Selecting a target reads supported live layout/capability information
before previewing writes. Reliable GPT and target partition sizes can enable
partition-only writes; full-disk writes additionally require independently
verified capacity, sector format and whole-disk capability. Missing information
is reported rather than guessed. Discovery never starts a write or resets a board.

Detected SpacemiT K1/K3 BootROM devices can prepare their temporary environment
from the standard package's fixed FSBL/U-Boot members, with no handwritten JSON.
Uploading or previewing a package does not load it; an explicit background task
performs the fixed steps, then reads the live layout for partition selection in
that same task. Missing loaders, incompatible chips or unchecked layouts stop
the flow. Special boards and nonstandard loader sequences still use advanced
administrator bindings below.

`DECKLAB_FLASH_EXECUTOR` optionally overrides automatic discovery's executable
with an administrator-owned absolute path. Without an override, installed Linux
packages use `/usr/libexec/decklab/decklab-flash`; source deployments can
place `decklab-flash` (or `decklab-flash.exe`) in the application source directory.
The complete Mac package and USB preview use `flash/decklab-flash` and its sibling
`libusb-1.0.dylib` in the extracted directory. Other layouts can select
the path explicitly. The browser
cannot supply this path. A missing executor is reported as unavailable.

`DECKLAB_FLASH` selects the optional administrator-owned JSON configuration for
advanced fixed board-level flashing. Each registered board
has a `binding_revision`, board profile, separate manual control/serial endpoint
descriptions, and a local executor with an absolute executable and fixed USB bus
and port path. The browser submits managed artifact IDs and plan IDs, never host
paths or executable arguments. Source deployments and packages without the
executor need it installed separately; an included executor does not imply that
board-specific temporary loaders are bundled.
Enter download mode manually for this flow. See the
[hardware extension guide](../modules/hardware-control.md) for the adapter contract and
capacity limits. Reload the collector to replace its cached binding configuration;
new plans must match the binding revision and contents.

`DECKLAB_HARDWARE` optionally selects a hardware configuration file (UTF-8
JSON with optional BOM, at most 512 KiB). It can include board controllers,
per-board commands and dedicated `serial_drivers` bindings. The station reads
the file only when no inline hardware document exists. Saving a driver in
the Web settings stores the whole hardware document inline and leaves the
external file untouched. To keep managing the wiring in that file, edit
the file directly and reload the collector. The settings API reports
[`hardware_external`](http-api.md) while the file is in use.
Loading the file does not issue any hardware commands or invoke `sudo`.
Agent access to custom serial drivers must be enabled per binding.
See [hardware extensions](../modules/hardware-control.md) for configuration, offline
power commands, cancellation and exclusive UART handoff.

`DECKLAB_CHANNEL_PLUGINS` selects an optional, private JSON file for the
collector. Use an absolute local path and a trusted executable for each driver.
The file has `version` set to `1` and a `channels` array with up to 128 entries
(512 KiB total). Set the same `resource` for protocols sharing a physical
probe. Review each driver's operations and conflicts before enabling
`allow_agent`, which defaults to false. Restart the collector when idle to
load changes. Leave the variable unset to disable extensions. The
[channel API](http-api.md#extension-channels) reports available bindings
and actions without exposing executable paths or arguments.

## Configuration review boundaries

The native settings and storage packages are under
`native/mcp-gateway/internal/`.

| Group | Implementation and verification |
| --- | --- |
| Paths, listeners and authentication | `stationsettings`, `stationweb`, `stationaccess` and `stationwindows`. Check startup, sharing and access scope. |
| Serial framing, credentials and profiles | `stationcore`, `stationuart` and `stationadb`. Check startup snapshots and credential overrides. |
| Retention and disk warnings | `stationcore` and `stationlog`. See [log operations](../operations/log-operations.md). |
| Transfer quotas and expiry | `stationartifact` and `stationtransfer`. See [transfer staging](../modules/file-transfer.md). |
| Board controllers | `stationboard` and `stationdriver`. See [hardware extensions](../modules/hardware-control.md). |
| Flash discovery and bindings | `stationusb`, `stationflash` and `stationtask`. Check device identity, reservations and task receipts. |

The configuration inventory checker verifies name coverage only. Platform
behavior requires its adapter tests and installation checks; Linux fixtures and
PowerShell parsing do not establish native Windows installation or COM behavior.

## Flash loaders and desktop sessions

`DECKLAB_FLASH_LOADERS` optionally names a local manifest for prebuilt
RAM-only FSBL/U-Boot files; the package default is `flash-loaders/manifest.json`.
The collector verifies the chip family and SHA-256 before staging either file.

Set `DECKLAB_IMAGE_RAPIDGZIP=1` to opt into faster first-time imports of local
single-member `.tar.gz` images. The default is `0` (pgzip). The Web setting
affects future imports. On Ubuntu amd64 and Windows x64, an installation with
`image_rapidgzip_supported=true` can use rapidgzip. On Apple silicon, a package
with `image_import_pipeline_supported=true` uses the same preference to read
back large files while pgzip extracts them. The Mac option requires normal
system memory pressure. One accelerated import can run at a time. Missing
components, custom executors and low memory retain the default path.
This option does not affect URL streaming or readback from the target disk.

Set `DECKLAB_FLASH_K3_USB_SPEED` to `auto` (default, request USB 3.0) or
`usb2` (skip the request) for K3 loading from BootROM. The saved Web setting
takes precedence and applies to subsequent loader preparation on the collector.
`DECKLAB_FLASH_USB2_PORTS` lists dot-separated USB paths, separated by commas,
that use USB 2.0 even when the station prefers USB 3.0.

On Apple silicon the collector passes an internal socket descriptor in
`DECKLAB_USB_METER_V1_FD` to the bundled flash executor. Leave it unset.
During a USB speed measurement the executor reports device identifiers and
byte counts only. Flashing also works with older executors that omit these
reports.

`DECKLAB_DESKTOP` selects the server-owned desktop configuration JSON. The Web `desktop` document uses the same schema and overrides that path; see [desktop sessions](../modules/remote-desktop.md). It binds native VNC/RDP or a fixed helper to a registered serial, with private connection credentials and optional original-console reservation.

## 组织镜像目录

Ubuntu 和 Windows 的内部安装包以及 macOS 内部完整包都可以预置组织镜像地址。工位优先使用网页已保存的设置，其次使用启动环境变量，最后使用安装包默认值。已保存的空值或显式设为空的环境变量会停用组织镜像。未保存过该项的工位升级后自动使用包内默认值。

在 Web 系统配置中填写组织 Nexus 根地址，或设置 `DECKLAB_IMAGE_INTERNAL_BROWSE`，DeckLab 会使用 `image` 仓库的浏览和下载路径。已有显式浏览和下载目录继续可用，自定义下载目录通过 `DECKLAB_IMAGE_INTERNAL_DOWNLOAD` 设置。地址须为无凭据、查询参数或片段的 HTTPS 地址。应用配置后由采集器读取；组织镜像允许自签证书。详见 [镜像商店](../modules/image-store.md)。
