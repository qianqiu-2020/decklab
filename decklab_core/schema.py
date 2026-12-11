"""Versioned SQLite upgrades with a committed pre-upgrade snapshot."""
import os
from pathlib import Path
import secrets
import sqlite3
import time


class SchemaError(RuntimeError):
    pass


def _registry_initial(db):
    # execute(), not executescript(): DDL must remain inside the upgrade transaction.
    for statement in (
        'CREATE TABLE IF NOT EXISTS boards (serial TEXT PRIMARY KEY, label TEXT NOT NULL UNIQUE, '
        'info TEXT NOT NULL, first_seen REAL NOT NULL, last_seen REAL NOT NULL, '
        'last_path TEXT NOT NULL, last_dev TEXT NOT NULL)',
        'CREATE TABLE IF NOT EXISTS sessions (sid TEXT PRIMARY KEY, '
        'serial TEXT NOT NULL REFERENCES boards(serial), actor TEXT NOT NULL, title TEXT NOT NULL, '
        'ip TEXT NOT NULL, started REAL NOT NULL, ended REAL, status TEXT NOT NULL)',
        'CREATE TABLE IF NOT EXISTS events (id INTEGER PRIMARY KEY, '
        'serial TEXT NOT NULL REFERENCES boards(serial), ts REAL NOT NULL, '
        'actor TEXT NOT NULL, action TEXT NOT NULL, detail TEXT NOT NULL)',
        'CREATE INDEX IF NOT EXISTS session_board ON sessions(serial, started DESC)',
        'CREATE INDEX IF NOT EXISTS event_board ON events(serial, id DESC)',
    ):
        db.execute(statement)


def _registry_history(db):
    columns = {row[1] for row in db.execute('PRAGMA table_info(sessions)')}
    for column in ('completed', 'exit_code'):
        if column not in columns:
            db.execute('ALTER TABLE sessions ADD COLUMN ' + column + ' INTEGER')
    db.execute('CREATE TABLE IF NOT EXISTS identity_conflicts '
               '(serial TEXT PRIMARY KEY, detected REAL NOT NULL)')
    db.execute('CREATE TABLE IF NOT EXISTS commands (serial TEXT NOT NULL REFERENCES boards(serial), '
               'command TEXT NOT NULL, first_used REAL NOT NULL, last_used REAL NOT NULL, '
               'use_count INTEGER NOT NULL, PRIMARY KEY(serial, command))')
    db.execute('CREATE INDEX IF NOT EXISTS command_board '
               'ON commands(serial, use_count DESC, last_used DESC)')


def _grants_initial(db):
    db.execute('CREATE TABLE IF NOT EXISTS grants (id TEXT PRIMARY KEY, token_hash TEXT UNIQUE NOT NULL, '
               'actor TEXT NOT NULL, scope TEXT NOT NULL, serial TEXT NOT NULL, '
               'created INTEGER NOT NULL, expires INTEGER, revoked INTEGER)')


def _grants_connections(db):
    columns = {row[1] for row in db.execute('PRAGMA table_info(grants)')}
    for name in ('key', 'connection_id'):
        if name not in columns:
            db.execute('ALTER TABLE grants ADD COLUMN ' + name + " TEXT NOT NULL DEFAULT ''")


def _grants_revocations(db):
    columns = {row[1] for row in db.execute('PRAGMA table_info(grants)')}
    for name in ('revocation_generation', 'backend_confirmed_generation'):
        if name not in columns:
            db.execute('ALTER TABLE grants ADD COLUMN ' + name + ' INTEGER NOT NULL DEFAULT 0')
    db.execute('UPDATE grants SET revocation_generation=1 WHERE revoked IS NOT NULL AND revocation_generation=0')
    db.execute('CREATE TABLE IF NOT EXISTS actor_revocations (actor TEXT PRIMARY KEY, '
               'generation INTEGER NOT NULL, updated REAL NOT NULL)')


def _grants_collaboration(db):
    db.execute('CREATE TABLE IF NOT EXISTS collaborators (id TEXT PRIMARY KEY, token_hash TEXT UNIQUE NOT NULL, '
               'name TEXT NOT NULL, role TEXT NOT NULL, delegate INTEGER NOT NULL, created INTEGER NOT NULL, '
               'expires INTEGER NOT NULL, revoked INTEGER)')
    columns = {row[1] for row in db.execute('PRAGMA table_info(grants)')}
    for name in ('name', 'issuer'):
        if name not in columns:
            db.execute('ALTER TABLE grants ADD COLUMN ' + name + " TEXT NOT NULL DEFAULT ''")


def _grants_roles(db):
    columns = {row[1] for row in db.execute('PRAGMA table_info(grants)')}
    if 'role' not in columns:
        db.execute("ALTER TABLE grants ADD COLUMN role TEXT NOT NULL DEFAULT ''")
        db.execute("UPDATE grants SET role=COALESCE((SELECT role FROM collaborators "
                   "WHERE collaborators.id=grants.issuer), 'observer') WHERE issuer<>''")


def _grants_admin_sessions(db):
    db.execute('CREATE TABLE IF NOT EXISTS administrator_sessions '
               '(token_hash TEXT PRIMARY KEY, password_proof TEXT NOT NULL, expires INTEGER NOT NULL)')


def _registry_tasks(db):
    db.execute('CREATE TABLE IF NOT EXISTS tasks (id TEXT PRIMARY KEY, kind TEXT NOT NULL, actor TEXT NOT NULL, '
               'client_id TEXT NOT NULL, state TEXT NOT NULL, progress TEXT NOT NULL, result TEXT, '
               'error TEXT NOT NULL, created REAL NOT NULL, updated REAL NOT NULL, '
               'cancel_requested INTEGER NOT NULL DEFAULT 0)')
    # Historical targets survive board identity corrections; they are not live bindings.
    db.execute('CREATE TABLE IF NOT EXISTS task_targets (task_id TEXT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE, '
               'serial TEXT NOT NULL, connection_id TEXT NOT NULL, '
               'PRIMARY KEY(task_id, serial, connection_id))')
    db.execute('CREATE INDEX IF NOT EXISTS task_history ON tasks(created DESC, id DESC)')
    db.execute('CREATE INDEX IF NOT EXISTS task_board ON task_targets(serial, task_id)')


def _registry_artifacts(db):
    db.execute('CREATE TABLE IF NOT EXISTS transfer_artifacts ('
               'id TEXT PRIMARY KEY, actor TEXT NOT NULL, serial TEXT NOT NULL, '
               'direction TEXT NOT NULL, name TEXT NOT NULL, size INTEGER NOT NULL, '
               'received INTEGER NOT NULL, sha256 TEXT NOT NULL, state TEXT NOT NULL, '
               'task_id TEXT REFERENCES tasks(id), created REAL NOT NULL, updated REAL NOT NULL)')
    db.execute('CREATE INDEX IF NOT EXISTS artifact_expiry ON transfer_artifacts(state,updated)')


def _registry_connections(db):
    db.execute('CREATE TABLE IF NOT EXISTS connection_identities ('
               'connection_id TEXT PRIMARY KEY, serial TEXT NOT NULL REFERENCES boards(serial), '
               'identified REAL NOT NULL)')
    db.execute('CREATE INDEX IF NOT EXISTS connection_board ON connection_identities(serial)')


def _registry_probe_settings(db):
    db.execute('CREATE TABLE IF NOT EXISTS probe_settings '
               '(port TEXT PRIMARY KEY, document TEXT NOT NULL)')


def _registry_ssh_credentials(db):
    # Keep secrets separate from the board records exposed through public APIs.
    # Explicit identity correction/promotion carries the same board's settings.
    db.execute('CREATE TABLE IF NOT EXISTS ssh_credentials '
               '(serial TEXT PRIMARY KEY REFERENCES boards(serial) ON UPDATE CASCADE, '
               'ssh_user TEXT NOT NULL, ssh_password TEXT NOT NULL, revision INTEGER NOT NULL)')


def _registry_flashing(db):
    db.execute('CREATE TABLE IF NOT EXISTS task_board_targets ('
               'task_id TEXT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE, '
               'serial TEXT NOT NULL REFERENCES boards(serial) ON UPDATE CASCADE, PRIMARY KEY(task_id,serial))')
    db.execute('CREATE INDEX IF NOT EXISTS task_board_identity ON task_board_targets(serial,task_id)')
    db.execute('CREATE TABLE IF NOT EXISTS flash_plans (id TEXT PRIMARY KEY, actor TEXT NOT NULL, '
               'serial TEXT NOT NULL REFERENCES boards(serial) ON UPDATE CASCADE, digest TEXT NOT NULL, '
               'document TEXT NOT NULL, created REAL NOT NULL)')
    db.execute('CREATE TABLE IF NOT EXISTS flash_requests (actor TEXT NOT NULL, request_id TEXT NOT NULL, '
               'input_digest TEXT NOT NULL, task_id TEXT NOT NULL REFERENCES tasks(id), '
               'PRIMARY KEY(actor,request_id))')
    db.execute('CREATE TABLE IF NOT EXISTS flash_details (task_id TEXT PRIMARY KEY REFERENCES tasks(id), '
               'document TEXT NOT NULL, next_event INTEGER NOT NULL DEFAULT 0)')
    db.execute('CREATE TABLE IF NOT EXISTS flash_events (task_id TEXT NOT NULL REFERENCES tasks(id), '
               'cursor INTEGER NOT NULL, document TEXT NOT NULL, PRIMARY KEY(task_id,cursor))')
    db.execute('CREATE TABLE IF NOT EXISTS flash_resource_holds (resource TEXT PRIMARY KEY, '
               'task_id TEXT NOT NULL REFERENCES tasks(id), state TEXT NOT NULL, updated REAL NOT NULL)')


def _registry_attachment_labels(db):
    # Port labels are human annotations, never hardware identity or archive keys.
    db.execute('CREATE TABLE IF NOT EXISTS attachment_labels '
               '(port TEXT PRIMARY KEY, label TEXT NOT NULL)')


def _registry_flash_targets(db):
    # USB download attachments can be used before a board exposes its identity.
    # Their generation is independent of every UART connection generation.
    db.execute('CREATE TABLE IF NOT EXISTS flash_targets ('
               'id TEXT PRIMARY KEY, generation TEXT NOT NULL, '
               'serial TEXT REFERENCES boards(serial) ON UPDATE CASCADE, '
               'document TEXT NOT NULL, seen REAL NOT NULL, present INTEGER NOT NULL)')
    db.execute('CREATE TABLE IF NOT EXISTS task_flash_targets ('
               'task_id TEXT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE, '
               'target_id TEXT NOT NULL REFERENCES flash_targets(id), generation TEXT NOT NULL, '
               'PRIMARY KEY(task_id,target_id))')
    db.execute('CREATE INDEX IF NOT EXISTS task_flash_endpoint ON task_flash_targets(target_id,task_id)')
    db.execute('ALTER TABLE flash_plans RENAME TO flash_plans_before_targets')
    db.execute('CREATE TABLE flash_plans (id TEXT PRIMARY KEY, actor TEXT NOT NULL, '
               'serial TEXT REFERENCES boards(serial) ON UPDATE CASCADE, digest TEXT NOT NULL, '
               'document TEXT NOT NULL, created REAL NOT NULL, '
               'target_id TEXT REFERENCES flash_targets(id), '
               'CHECK(serial IS NOT NULL OR target_id IS NOT NULL))')
    db.execute('INSERT INTO flash_plans(id,actor,serial,digest,document,created) '
               'SELECT id,actor,serial,digest,document,created FROM flash_plans_before_targets')
    db.execute('DROP TABLE flash_plans_before_targets')


def _registry_board_input_owners(db):
    db.execute('CREATE INDEX IF NOT EXISTS flash_request_task ON flash_requests(task_id)')
    db.execute('CREATE TABLE IF NOT EXISTS board_input_owners ('
               'serial TEXT PRIMARY KEY REFERENCES boards(serial) ON UPDATE CASCADE, '
               'id TEXT NOT NULL, actor TEXT NOT NULL, client_id TEXT NOT NULL, generation INTEGER NOT NULL, '
               'token_hash TEXT NOT NULL, state TEXT NOT NULL, expires REAL NOT NULL, updated REAL NOT NULL)')


def _registry_board_test_cases(db):
    db.execute('CREATE TABLE IF NOT EXISTS board_test_cases (id TEXT PRIMARY KEY, name TEXT NOT NULL, '
               'script TEXT NOT NULL, timeout INTEGER NOT NULL, revision INTEGER NOT NULL)')

def _registry_board_test_commands(db):
    if 'commands' not in {row[1] for row in db.execute('PRAGMA table_info(board_test_cases)')}:
        db.execute("ALTER TABLE board_test_cases ADD COLUMN commands TEXT NOT NULL DEFAULT '[]'")


def _registry_log_aliases(db):
    db.execute('CREATE TABLE IF NOT EXISTS log_aliases ('
               'serial TEXT NOT NULL REFERENCES boards(serial) ON UPDATE CASCADE ON DELETE CASCADE, '
               'kind TEXT NOT NULL, name TEXT NOT NULL, alias TEXT NOT NULL, '
               'PRIMARY KEY(serial, kind, name))')


def _registry_board_usage_history(db):
    db.execute('CREATE TABLE IF NOT EXISTS board_usage_history ('
               'serial TEXT NOT NULL REFERENCES boards(serial) ON UPDATE CASCADE ON DELETE CASCADE, '
               'sampled_at REAL NOT NULL, document TEXT NOT NULL, PRIMARY KEY(serial, sampled_at))')
    db.execute('CREATE INDEX IF NOT EXISTS board_usage_history_sampled ON board_usage_history(sampled_at)')


def _registry_fleet_claims(db):
    # Keep claim identities after release so an old delivery can never claim a new board.
    db.execute('CREATE TABLE IF NOT EXISTS fleet_claims (id TEXT PRIMARY KEY, serial TEXT NOT NULL, '
               'connection_id TEXT NOT NULL, actor TEXT NOT NULL, generation INTEGER NOT NULL)')


# Additive at the current schema version: a Web rollback can reopen the same
# registry and ignore this table instead of refusing a newer user_version.
PORT_INTERVALS_STATEMENTS = (
    "CREATE TABLE IF NOT EXISTS port_intervals("
    "id INTEGER PRIMARY KEY, port TEXT NOT NULL, alias TEXT NOT NULL DEFAULT '', "
    "serial TEXT NOT NULL REFERENCES boards(serial) ON UPDATE CASCADE, "
    "connection_id TEXT NOT NULL DEFAULT '', from_ts REAL NOT NULL, to_ts REAL, "
    "source TEXT NOT NULL, CHECK (to_ts IS NULL OR to_ts >= from_ts))",
    "CREATE UNIQUE INDEX IF NOT EXISTS port_intervals_open_port ON port_intervals(port) WHERE to_ts IS NULL",
    "CREATE UNIQUE INDEX IF NOT EXISTS port_intervals_open_serial ON port_intervals(serial) WHERE to_ts IS NULL",
    "CREATE INDEX IF NOT EXISTS port_intervals_serial_time ON port_intervals(serial, from_ts DESC)",
    "CREATE INDEX IF NOT EXISTS port_intervals_port_time ON port_intervals(port, from_ts DESC)",
)


def _registry_port_intervals(db):
    for statement in PORT_INTERVALS_STATEMENTS:
        db.execute(statement)


# The Go registry keeps the station-wide USB enumeration lock here, additive at
# the current schema version. Older releases never read this table, so a
# rollback does not count these rows as task resource holds.
STATION_USB_ENUMERATION_STATEMENT = (
    "CREATE TABLE IF NOT EXISTS station_usb_enumeration("
    "task_id TEXT PRIMARY KEY, mode TEXT NOT NULL CHECK (mode IN ('shared','exclusive')), "
    "created REAL NOT NULL)"
)


def _registry_station_usb_enumeration(db):
    db.execute(STATION_USB_ENUMERATION_STATEMENT)


def _registry_terminal_audit_routes(db):
    db.execute('CREATE TABLE IF NOT EXISTS terminal_audit_routes ('
               'serial TEXT PRIMARY KEY REFERENCES boards(serial) ON UPDATE CASCADE, '
               'audit_key TEXT NOT NULL UNIQUE)')


REGISTRY_MIGRATIONS = (_registry_initial, _registry_history, _registry_tasks, _registry_artifacts,
                       _registry_connections, _registry_probe_settings, _registry_ssh_credentials,
                       _registry_flashing, _registry_attachment_labels, _registry_flash_targets,
                       _registry_board_input_owners, _registry_board_test_cases, _registry_board_test_commands,
                       _registry_log_aliases, _registry_board_usage_history, _registry_fleet_claims)
TERMINAL_AUDIT_SCHEMA_VERSION = len(REGISTRY_MIGRATIONS) + 1
TERMINAL_AUDIT_POLICY_TABLE = 'terminal_audit_bootstrap'
GRANT_MIGRATIONS = (_grants_initial, _grants_connections, _grants_revocations, _grants_collaboration,
                    _grants_roles, _grants_admin_sessions)


def _grants_fleet_redemptions(db):
    # Keep this additive at the current schema version so a Web rollback can
    # reopen its grant database and ignore the separate fleet token prefix.
    db.execute('CREATE TABLE IF NOT EXISTS fleet_maintenance_redemptions '
               '(nonce TEXT PRIMARY KEY, grant_id TEXT NOT NULL UNIQUE, node_id TEXT NOT NULL, '
               'purpose TEXT NOT NULL, ticket_expires INTEGER NOT NULL)')
    db.execute('CREATE TABLE IF NOT EXISTS fleet_maintenance_allocations '
               '(grant_id TEXT PRIMARY KEY, allocation_id TEXT NOT NULL, resource_id TEXT NOT NULL, '
               'connection_id TEXT NOT NULL)')


_SCHEMAS = {
    'registry': (0x444C5247, REGISTRY_MIGRATIONS, {
        'boards': 'serial label info first_seen last_seen last_path last_dev',
        'sessions': 'sid serial actor title ip started ended status completed exit_code',
        'events': 'id serial ts actor action detail',
        'identity_conflicts': 'serial detected',
        'commands': 'serial command first_used last_used use_count',
        'tasks': 'id kind actor client_id state progress result error created updated cancel_requested',
        'task_targets': 'task_id serial connection_id',
        'transfer_artifacts': 'id actor serial direction name size received sha256 state task_id created updated',
        'connection_identities': 'connection_id serial identified',
        'probe_settings': 'port document',
        'ssh_credentials': 'serial ssh_user ssh_password revision',
        'task_board_targets': 'task_id serial',
        'flash_plans': 'id actor serial digest document created target_id',
        'flash_requests': 'actor request_id input_digest task_id',
        'flash_details': 'task_id document next_event',
        'flash_events': 'task_id cursor document',
        'flash_resource_holds': 'resource task_id state updated',
        'attachment_labels': 'port label',
        'flash_targets': 'id generation serial document seen present',
        'task_flash_targets': 'task_id target_id generation',
        'board_input_owners': 'serial id actor client_id generation token_hash state expires updated',
        'fleet_claims': 'id serial connection_id actor generation',
        'board_test_cases': 'id name script timeout revision commands',
        'log_aliases': 'serial kind name alias',
        'board_usage_history': 'serial sampled_at document',
        'port_intervals': 'id port alias serial connection_id from_ts to_ts source',
        'station_usb_enumeration': 'task_id mode created',
    }),
    'grants': (0x444C4147, GRANT_MIGRATIONS, {
        'grants': 'id token_hash actor scope serial created expires revoked key connection_id '
                  'revocation_generation backend_confirmed_generation name issuer role',
        'actor_revocations': 'actor generation updated',
        'collaborators': 'id token_hash name role delegate created expires revoked',
        'administrator_sessions': 'token_hash password_proof expires',
        'fleet_maintenance_redemptions': 'nonce grant_id node_id purpose ticket_expires',
        'fleet_maintenance_allocations': 'grant_id allocation_id resource_id connection_id',
    }),
}
_SCHEMAS['registry-terminal-audit'] = (_SCHEMAS['registry'][0],
    REGISTRY_MIGRATIONS + (_registry_terminal_audit_routes,),
    dict(_SCHEMAS['registry'][2], terminal_audit_routes='serial audit_key'))


def _backup(db_path, old_version, target_version):
    """A second reader sees committed WAL data while the upgrader holds its write lock."""
    source = Path(db_path).resolve()
    directory = source.parent / 'backups'
    directory.mkdir(exist_ok=True)
    name = '{}.v{}-to-v{}.{}.{}.sqlite3'.format(
        source.name, old_version, target_version, time.strftime('%Y%m%d-%H%M%S'), secrets.token_hex(6))
    final = directory / name
    temporary = directory / (name + '.tmp')
    fd = os.open(temporary, os.O_CREAT | os.O_EXCL | os.O_WRONLY, 0o600)
    os.close(fd)
    try:
        reader = sqlite3.connect(source.as_uri() + '?mode=ro', uri=True, timeout=10)
        try:
            destination = sqlite3.connect(str(temporary))
            try:
                reader.backup(destination)
                if destination.execute('PRAGMA quick_check').fetchone()[0] != 'ok':
                    raise SchemaError('pre-upgrade backup failed integrity check')
            finally:
                destination.close()
        finally:
            reader.close()
        # Windows _commit/FlushFileBuffers needs a writable handle. r+b keeps
        # the completed SQLite snapshot intact while making its sync portable.
        with temporary.open('r+b') as file:
            os.fsync(file.fileno())
        os.replace(temporary, final)
        return str(final)
    finally:
        temporary.unlink(missing_ok=True)


def uninitialized_registry(db, version):
    return (version == 0 and db.execute('PRAGMA application_id').fetchone()[0] == 0
            and db.execute('PRAGMA schema_version').fetchone()[0] == 0
            and db.execute('SELECT 1 FROM sqlite_master LIMIT 1').fetchone() is None)


def board_audit_bootstrapped(db):
    table = db.execute("SELECT 1 FROM sqlite_master WHERE type='table' AND name=?",
                       (TERMINAL_AUDIT_POLICY_TABLE,)).fetchone()
    if table is None:
        return False
    policies = db.execute('SELECT policy FROM ' + TERMINAL_AUDIT_POLICY_TABLE).fetchall()
    if len(policies) != 1 or policies[0][0] != 'per-board':
        raise SchemaError('invalid terminal audit bootstrap choice')
    return True


def initialize(db, path, kind, *, fresh_board_audit=False):
    """Adopt unversioned databases and migrate forward atomically; never downgrade."""
    application_id, migrations, expected = _SCHEMAS[kind]
    target = len(migrations)
    backup = None
    try:
        db.execute('BEGIN IMMEDIATE')
        version = db.execute('PRAGMA user_version').fetchone()[0]
        owner = db.execute('PRAGMA application_id').fetchone()[0]
        if owner not in (0, application_id):
            raise SchemaError('database belongs to a different application')
        if version > target:
            raise SchemaError('database schema {} is newer than supported {}; refusing downgrade'.format(version, target))
        tables = {row[0] for row in db.execute(
            "SELECT name FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%'")}
        if version == 0 and tables and (not tables.issubset(expected) or
                ('boards' if 'boards' in expected else 'grants') not in tables):
            raise SchemaError('unrecognized unversioned database layout')
        if fresh_board_audit and (kind != 'registry-terminal-audit' or not uninitialized_registry(db, version)):
            raise SchemaError('terminal audit default requires a new registry')
        if version < target and tables and path != ':memory:':
            backup = _backup(path, version, target)
        for index in range(version, target):
            migrations[index](db)
            db.execute('PRAGMA user_version={}'.format(index + 1))
        if kind == 'grants':
            _grants_fleet_redemptions(db)
        elif kind in ('registry', 'registry-terminal-audit'):
            _registry_port_intervals(db)
            _registry_station_usb_enumeration(db)
        for table, required in expected.items():
            columns = {row[1] for row in db.execute('PRAGMA table_info(' + table + ')')}
            if not set(required.split()).issubset(columns):
                raise SchemaError('incomplete {} schema: {}'.format(kind, table))
        if version < target and db.execute('PRAGMA foreign_key_check').fetchone() is not None:
            raise SchemaError('database contains invalid board references')
        if fresh_board_audit:
            db.execute('CREATE TABLE ' + TERMINAL_AUDIT_POLICY_TABLE +
                       " (policy TEXT PRIMARY KEY NOT NULL CHECK (policy='per-board'))")
            db.execute('INSERT INTO ' + TERMINAL_AUDIT_POLICY_TABLE + " VALUES ('per-board')")
        db.execute('PRAGMA application_id={}'.format(application_id))
        db.commit()
        return backup
    except Exception as error:
        db.rollback()
        suffix = '; pre-upgrade backup: ' + backup if backup else ''
        raise SchemaError('{} database upgrade failed: {}{}'.format(kind, error, suffix)) from error
