# Database upgrades

DeckLab 1.19.185 and the native station use the same SQLite application IDs
and schema versions. The registry uses version 16 or 17, depending on
terminal auditing. The grant database uses version 6. These numbers are
stored in `PRAGMA user_version` and are independent of the package version.
`PRAGMA application_id` distinguishes the two databases.

## Moving from 1.19.185

Keep the existing data directory and configuration when upgrading the package.
The Go collector or standalone backend opens `registry.sqlite3`. Both it
and the Web service open `agent-grants.sqlite3` in their own data directory.
On split nodes, preserve each host's files separately. Never point the old
and new collectors at the same devices or run them together.

Before switching versions, finish active tasks, stop the services and make
a private copy of the complete data directory. A same-schema upgrade does
not trigger a migration backup. To return to 1.19.185, stop the native
services and reinstall the matching previous package from the same channel.
There is no need to export a schema-16 copy for 1.19.185. Check the selected
role, board identities, grants and command history after either change.

## Automatic upgrade

On opening a database, DeckLab checks its identity and schema. Recognized
unversioned DeckLab databases are adopted. Older registries gain missing session
completion fields, command history and identity-conflict tables; existing rows,
labels, serials and grant hashes remain intact. Registry schema 3 adds durable
task history and historical connection targets. Schema 4 adds host-side transfer
artifact metadata and task ownership. Schema 5 adds proven connection-to-board
associations so pre-identification tasks can follow confirmed identity without
guessing the owner of historical connections. Existing task snapshots are retained;
connections without evidence are not backfilled. Registry schema 6 stores explicit
probe preferences by physical attachment, independently of board identity. Schema
7 adds private `ssh_credentials` records keyed by board serial: the verified SSH
username and password, plus a revision for safe updates. Existing boards start
without saved credentials; no password is guessed from history or copied from a
task record. Explicit board-identity migrations carry saved credentials to the
corrected serial. Grant schema 2 adds connection-bound grants; older grants retain
their existing scope. Registry schema 8 adds board-scoped flash tasks, requests,
plans and recovery resources; schema 9 adds attachment labels; schema 10 adds
USB download targets. Schema 11 adds persistent board input ownership, fencing
generations and token hashes. Grant schema 3 adds durable revocation generations,
backend acknowledgements and actor fences. Existing input ownership becomes
recovery on collector restart and is never silently reassigned. Registry schemas
12 and 13 add board tests and commands, 14 adds log aliases, 15 adds board
usage history and 16 adds fleet claims. Grant schemas 4, 5 and 6 add
collaboration, roles and administrator sessions respectively.

A packaged full or station collector initializes a fresh registry at
schema 17 with per-board auditing. Initialization records the choice in the
registry itself, so restarts use the same default. Retained registries and
archives do not qualify as fresh installations. A registry upgraded from
16 to 17 for per-board audit writes keeps schema 17 even if later writes
go to the main registry. Preserve any explicit audit setting and check
the destination of new writes after switching versions. Each audit
uses its own SQLite database under `terminal-input-audits/` in the data
directory. An existing audit keeps its file through a verified serial
correction. Earlier registry audit and command history remain available.

Discrete task request comparison uses a random private key in
`.task-request-hmac.key` beside `registry.sqlite3`. Preserve this private file
with private runtime backups and restores. Request records contain only an HMAC,
not credentials or an unkeyed password digest. If the key is missing while such
requests exist, new comparisons fail closed; do not delete the key to retry a task.
The automatic SQLite migration snapshot does not include this separate file.
Unix enforces owner-only permissions; Windows inherits the runtime directory ACL,
as with the credential-bearing registry. The task layer does not manage a separate Windows DACL.
New empty databases need no backup.

Before modifying an existing database, DeckLab creates a snapshot under:

```text
<data-directory>/backups/
  registry.sqlite3.v3-to-v4.<timestamp>.<random-id>.sqlite3
  agent-grants.sqlite3.v0-to-v1.<timestamp>.<random-id>.sqlite3
```

SQLite's backup API includes committed WAL contents. A completed backup passes
an integrity check and is published from a temporary file before migration
starts. Snapshot files are created with owner-only permissions on Unix; Windows
access follows directory ACLs. The registry and its WAL/SHM files are also
owner-only (0600) on Unix. Schema 7 registries and their later backups may contain
plaintext SSH passwords, alongside operational metadata; grant backups contain
token hashes. Treat the databases and backups as sensitive files. A backup made
before upgrading to schema 7 does not acquire credentials saved after that
upgrade. Backups are retained until explicitly removed; normal restarts at the
current schema do not make extra copies.

Migrations and version changes share one transaction. A failure rolls back the
database and stops startup with an error that names the completed backup, if one
exists. Backup failure also stops the upgrade. Concurrent startup attempts serialize
and recheck the version, avoiding duplicate migrations. A database from a newer
schema or another application is rejected without a downgrade attempt.

## Interface history at the current schema version

The registry records physical-port intervals in `port_intervals` (`port`,
`alias`, `serial`, `connection_id`, `from_ts`, `to_ts`, `source`) with partial
unique indexes for open intervals per port and per serial. This table is
additive. The 1.19.185 Python initializer and the native Go database opener
both create it with `IF NOT EXISTS` without changing `PRAGMA user_version`.

A release that supports the same registry schema but predates this feature
can reopen the registry. It ignores `port_intervals` and records no new
intervals. Reinstalling the newer build keeps the table and resumes recording. No extra backup is created for this additive change beyond the normal
pre-upgrade snapshot for an actual version migration, and no downgrade step is
required.

## USB enumeration lock at the current schema version

The Go registry keeps the station-wide USB enumeration lock in
`station_usb_enumeration` (`task_id`, `mode`, `created`). `mode` is `shared` or
`exclusive`. Like `port_intervals`, the table is additive. It does not change
`PRAGMA user_version`. Both the 1.19.185 initializer and the native
Go database opener create the table if it is missing.

The lock is deliberately not stored in `flash_resource_holds`. DeckLab 1.19.184
and earlier count every `flash_resource_holds` row of a task during recovery,
and they do not know lock rows. A separate table lets those releases recover a
registry written by a newer build. They ignore the table. When the newer build
starts again, its recovery deletes lock rows whose task is no longer queued or
running. It also deletes `flash_resource_holds` rows whose resource starts with
`usb-enum:`, which earlier development builds wrote.

## Recovery

A failed migration normally leaves the original database usable by its previous
application version. Keep the reported backup for diagnosis. To restore a snapshot:

1. Stop every process using the data directory. On Linux, stop the active
   Web unit (`decklab.service` or `decklab-web.service`), the agent runner
   (`decklab-agent-runner.service`) and the local collector or standalone
   backend (`decklab-collector.service` or `decklab-backend.service`).
   On Windows, exit the station and wait for its child processes to stop.
2. Preserve the current database and its `-wal`/`-shm` files together in a separate
   recovery directory before replacing anything.
3. Copy the matching backup to the original database filename, without carrying
   over the displaced database's WAL/SHM files. Preserve service ownership and access.
4. Start a compatible application version and verify boards, labels, grants and
   any saved SSH account settings.

Snapshots cover their database only, not serial/SSH log files or the other database.
If board terminal audits have been enabled, back up and restore the registry and
the entire `terminal-input-audits/` directory together. Stop the hardware backend
before copying the set. Include any `-wal` and `-shm` files with their original
databases. A registry schema snapshot alone does not restore board audit contents.
With board audit writes enabled, serial input reports that it was not sent
when its audit file cannot be opened. Recover the file with its key and data
intact before sending new input or reading command history for that board.
A commit failure after writing still reports that the input may have reached
the device.
Restoring an older snapshot loses metadata and SSH credential changes made after
that snapshot. A pre-schema-7 registry has no saved SSH credentials; configure
them again after a later upgrade if needed.
Application rollback must therefore consider both database versions; installing
an older executable does not automatically downgrade or restore data.

## Exporting a registry for a pre-audit release

When rolling back an installation that enabled per-board terminal audits,
stop the collector and run `decklab-admin --base <data-directory>
export-legacy-registry --output <new-private-directory>`. On Windows, use
`decklab-admin.cmd` or `decklab.exe admin` with the same arguments. The
default export creates a schema-16 copy with the committed terminal audits
and merged command history.

For DeckLab 1.19.50, add `--target-schema 13`. For DeckLab 1.19.109, add
`--target-schema 15`. The exporter also accepts a schema-16 registry when
per-board auditing is disabled. The copy retains log aliases, device resource
history, and fleet claim IDs for a later upgrade. Older releases use the data
their version supports. The exporter preserves the original registry and audit
files. Follow the recovery steps above to install the copy for the older release.

## Adding a migration

Append the revision in `native/mcp-gateway/internal/stationdb/schema.go`.
Preserve the order of released migrations and the optional schema-17 audit
route. Use the transaction in `database.go` and update the column contract.
Keep the source tools in `decklab_core/schema.py` compatible where they
read the same files. Test preservation, failed upgrades, snapshot contents,
reopening with compatible older builds and rejection of future schemas.
