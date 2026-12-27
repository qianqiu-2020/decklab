# Log retention and diagnostics

Click the connection status in the page header to see the Web service and
collector separately, including log storage and write errors. On a device page,
open **Device → Device diagnostics** to see the current UART connection, receive
count and timestamps, log status, the most recent serial health check, and any
input owner. The details are loaded on demand from the current records. Opening
or refreshing the dialog does not send commands to the board.

Closing a browser tab leaves capture running. On Linux, restarting only
`decklab.service` leaves the serial reader in `decklab-collector.service`
running. A collector restart interrupts capture. Allow for this when
[upgrading Linux](install-linux.md) or [restarting a Windows station](install-windows.md).
On a [Mac](install-macos.md), the installed workstation runs while the user
is signed in. For a foreground session, keep its terminal open.
Check the daily archive after reconnecting. Keep a single reader on each port.

The serial continuity timeline shows capture start, interruption, pause,
collector shutdown, and archive write failure or recovery. A browser replay
gap belongs to the current browser view and indicates that it recovered the
terminal screen from a snapshot. Use the archive to check the corresponding
output. Task details can copy a redacted summary and separately read a raw
serial excerpt from the last five minutes of the task. The page reports when
the available excerpt is limited by archive scan or output size.

Enter a keyword and use the terminal search icon or the archive search icon.
Archive search shows newest matches first and counts the total pages in the
background. The initial range covers the past 24 hours in the collector's local
time. Change the start or end, or choose **All dates**. Matches are highlighted
in the results. Click a result to open that line and select its date and boot
in the adjacent archive list. Drag the edge of the desktop records pane to
change its width. Enter a page number to jump to it.

The terminal font setting also applies to log previews. Drag the position bar
in a log preview to see the content as you move. Small
archives scroll locally. A large archive reads preview pages and keeps up with
the latest selected position without downloading the entire log.

Log previews and archive search apply backspaces within each line so a
progress spinner shows its final status. Shared links keep the original
byte offsets. Download the log to see the original bytes, including each
progress update.

## Boot records

An uninterrupted boot can span several daily files. The archive normally
groups consecutive loader stages within 10 seconds and the first Linux
banner within 120 seconds. A ROM download or an explicit handoff to Linux
can extend the gap between successive stages to one hour. For Linux, the
handoff must occur within 10 seconds of the kernel banner. A new ROM banner
or a second Linux boot starts another record.

Search and **Boot records** use the earliest banner of the combined boot.
Existing links and byte cursors for a former segment still read from that
segment's banner. A mark on any segment protects every file in the combined
boot when **Keep marked logs** is enabled.

## Unidentified serial connections

Before a board serial is confirmed, each connection is stored separately under
`logs/_unprovisioned/<attachment-id>/<connection-id>/`. Replugging the same UART
or restarting capture starts a new connection; it does not delete the previous
files. The live terminal shows only the current capture.

The serial archive panel lists current and previous connections on that attachment
by their first log timestamp. Select a capture to browse its dates and boots,
search, open a read-only terminal tab, or download it. Identical daily filenames
in separate captures remain separate. These are attachment records, not proof
that the same board stayed connected. Confirming a serial promotes only the
current connection's logs through the existing identity workflow.

For a port without a board serial, links copied from daily and boot logs
include the capture ID (`connection`). After a reconnect, the link opens the
original line if the archive is still available and the reader can access it.
Switching between port and board management starts a new capture. While the
same port is online, a station-wide reader can still open a link to a previous
port capture, even after identifying a board. Copying the line again keeps the
original port and capture ID. The board's own archive remains separate.

Older links without a capture ID cannot select a previous connection across
modes. Select the original connection in the archive panel and copy the line
again. A temporary capture moved into a board archive during identification
is available from that board's log list.

`GET /api/logs` includes `connections` for an unidentified attachment. The optional
`archive_connection` selects a listed capture on `/api/logs`, `/api/log`,
`/api/boot-log` and `/api/boot-search`. Current-connection Agent grants keep their
original scope and cannot enumerate or read previous captures. Physical paths
are never accepted as capture identifiers.

## Retention

DeckLab preserves all archives by default. Set the number of days and choose
**Keep marked logs** in **System settings → Logs & files → Log retention**.
On macOS, use these Web settings for the installed service. The Linux
collector and Windows host also accept the following environment variables.

```sh
DECKLAB_LOG_RETENTION_DAYS=30
DECKLAB_LOG_RETENTION_KEEP_MARKED=1
DECKLAB_DISK_MIN_FREE_MB=1024
DECKLAB_DISK_MIN_FREE_PERCENT=5
```

Retention accepts 0–36500 days; `0` disables deletion. Enabled collectors check
at startup and at most once per hour. Keep marked logs defaults to `1` and
protects files and boot records with an alias. A marked boot protects every
daily archive it spans. Set the option to `0` to apply the age limit to
marked archives as well. Only recognized serial, SSH, or ADB daily `.log`
files with both a date and modification time older than the configured limit
are eligible. Undated/unknown files, current-day files, links and directories
are preserved. Active serial and SSH log handles are protected, including an
old-dated handle after a clock change. A running boot's indexed daily parts are
also retained, so cross-day boots keep their initial output. If its boot boundary
cannot be established, that active board's serial archives are kept conservatively.

Before each deletion the collector rechecks file identity and open writers under
the same lock order used by archive promotion. Directory enumeration occurs
outside writer locks. Failed deletion is counted and does not stop capture.
Retention removes files only: board identity, labels, command/session history and
database backups remain. Enable it only when removing old log files is desired;
deleted archives are not recoverable through the application.

For startup defaults on Ubuntu, edit `/etc/decklab/decklab.env`. After
active tasks finish, restart the collector and Web service together with
`sudo systemctl restart decklab-collector decklab`. On Windows, set the
environment in PowerShell before starting `.\decklab.exe` from that session.
For example, use `$env:DECKLAB_LOG_RETENTION_DAYS = '30'`. Settings already
saved through the Web interface take precedence over startup defaults.

## Disk status

The header warns when free space falls below either configured threshold; terminal
access remains usable. `0` disables an individual threshold. The limits default to
1024 MiB and 5%. An unavailable disk check has a separate structured reason.
`decklabctl health` includes `storage` and `retention` status: last run, removed file
count/bytes and error count. The defaults warn without automatically deleting logs.

Open today's serial log or the current boot from **History logs** to follow new
output. Scroll up or click a line to pause following. **Resume following** returns
to the latest output. Click a line to copy its link. The recipient uses their
existing DeckLab access to open the exact line in the archive.

## Share a diagnostic summary

Use the installed Go client on an authorized workstation. Set `DECKLAB_URL`
to the station address and supply an authorized `DECKLAB_TOKEN` through the
environment. On Windows, run `.\decklabctl.cmd` from the installation directory.
On macOS, use `./decklabctl` from the extracted `DeckLab` folder or from
`~/Applications/DeckLab Station` after installation.

```sh
decklabctl diagnostics > decklab-diagnostics.json
```

`GET /api/diagnostics` returns the same JSON. It uses an explicit field allowlist:
application and Go versions, platform, uptime, disk summary, retention statistics,
management status and board/session logging status. Board identifiers are hashed; no raw serials,
labels, USB/tty paths, hostnames, IP addresses, SSH titles, commands, raw error
messages, log contents, tokens or passwords are included. This summary is useful
for an issue report; detailed local health/log inspection remains separate.

Single-device agent grants cannot export platform diagnostics. Full-platform
agents and authorized human clients can; open mode follows its existing access
policy. The collector never reads raw log contents to build this export.
