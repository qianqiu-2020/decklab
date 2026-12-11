# Database upgrades

DeckLab versions both SQLite databases with `PRAGMA user_version` and identifies
their purpose with `PRAGMA application_id`. The registry currently uses schema
version 16 by default; the agent-grant database uses version 3. These versions are independent
of the application release number.

## Automatic upgrade

When the collector opens `registry.sqlite3`, or the control service opens
`agent-grants.sqlite3`, it checks the schema before using the data. Existing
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
recovery on collector restart; it is never silently reassigned.

A packaged full or station collector initializes a fresh registry at
schema 17 with per-board auditing. Initialization records the choice in the
registry itself, so restarts use the same default. Retained registries and
archives keep their current audit mode when installing a new package.
For existing schema-16 data, turning on per-board auditing explicitly
upgrades the registry to schema 17. Setting the audit option to `0` writes
new audits to the main registry and keeps older board audits readable. Each audit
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
additive: it does not change `PRAGMA user_version`, is not appended to
`REGISTRY_MIGRATIONS`, and is created idempotently at the current version.
The Python owner creates it in `initialize()` after the migrations, and a
Go-owned station creates the same statements at recovery. Either side may run
first; the DDL is identical and uses `IF NOT EXISTS`.

Because the version does not change, installing an older DeckLab build and
reopening the same registry does not trigger the newer-schema refusal. The
older build ignores `port_intervals`; it does not record new intervals while it
runs. Reinstalling the newer build keeps the existing table and rows and resumes
recording. No extra backup is created for this additive change beyond the normal
pre-upgrade snapshot for an actual version migration, and no downgrade step is
required.

## USB enumeration lock at the current schema version

The Go registry keeps the station-wide USB enumeration lock in
`station_usb_enumeration` (`task_id`, `mode`, `created`). `mode` is `shared` or
`exclusive`. Like `port_intervals`, the table is additive. It does not change
`PRAGMA user_version`. The Python owner creates it in `initialize()`. A Go-owned
station creates the same statement at recovery.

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

1. Stop every process using the affected database: both Linux services, or the
   Windows host. Do not restore while the collector or control service is running.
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
`decklab-admin.cmd`. The default export creates a schema-16 copy with the
committed terminal audits and merged command history.

For DeckLab 1.19.50, add `--target-schema 13`. For DeckLab 1.19.109, add
`--target-schema 15`. The exporter also accepts a schema-16 registry when
per-board auditing is disabled. The copy retains log aliases, device resource
history, and fleet claim IDs for a later upgrade. Older releases use the data
their version supports. The exporter preserves the original registry and audit
files. Follow the recovery steps above to install the copy for the older release.

## Adding a migration

Append a migration to the appropriate tuple in `decklab_core/schema.py`; never
change an already released migration. Use `execute()` inside the supplied
transaction, not `executescript()` or an explicit commit. Update the expected
column contract, migration fixtures and this guide. Tests must cover preservation,
failure rollback, backup contents and rejection of future versions.
