"""Export a schema-16 registry with all committed board terminal audits."""

from contextlib import closing
import os
from pathlib import Path
import sqlite3
from tempfile import TemporaryDirectory

from .collector_lock import CollectorLock
from .storage import _private_registry_files
from .terminal_audit import TerminalAudit


def _copy_board_audit(destination, audit, serial, key):
    with closing(sqlite3.connect(audit._read_uri(audit._path(key)), uri=True)) as source:
        source.execute('BEGIN')
        audit._verify(source, key)
        if source.execute('PRAGMA quick_check').fetchone() != ('ok',):
            raise ValueError('板卡审计库未通过完整性检查')
        records = source.execute('SELECT ts,actor,sid FROM input_audit ORDER BY id')
        events = destination.executemany('INSERT INTO events(serial,ts,actor,action,detail) VALUES(?,?,?,?,?)',
                                         ((serial, at, actor, 'session-send', 'request: sid=' + sid)
                                          for at, actor, sid in records)).rowcount
        commands = destination.executemany('''
            INSERT INTO commands(serial,command,first_used,last_used,use_count) VALUES(?,?,?,?,?)
            ON CONFLICT(serial,command) DO UPDATE SET
              first_used=MIN(commands.first_used,excluded.first_used),
              last_used=MAX(commands.last_used,excluded.last_used),
              use_count=commands.use_count+excluded.use_count
        ''', ((serial, *row) for row in source.execute(
            'SELECT command,first_used,last_used,use_count FROM commands WHERE serial=?', (key,)))).rowcount
    return events, commands


def export_legacy_registry(base, directory):
    """Publish a new rollback copy while preserving the source registry and audit files."""
    base = Path(base).resolve(strict=True)
    source_path = base / 'registry.sqlite3'
    if not source_path.is_file() or source_path.is_symlink():
        raise ValueError('找不到工位原始 registry.sqlite3')
    directory = Path(directory).resolve()
    audit = TerminalAudit(source_path)
    with CollectorLock(base), closing(sqlite3.connect(audit._read_uri(source_path), uri=True)) as source:
        if (source.execute('PRAGMA application_id').fetchone() != (0x444C5247,)
                or source.execute('PRAGMA user_version').fetchone() != (17,)):
            raise ValueError('仅可导出已使用分板终端审计的 schema 17 注册表')
        directory.mkdir(mode=0o700)
        with TemporaryDirectory(prefix='.registry-export-', dir=directory) as staging:
            staged = Path(staging) / source_path.name
            _private_registry_files(str(staged))
            with closing(sqlite3.connect(staged)) as destination:
                source.backup(destination)
                destination.execute('PRAGMA journal_mode=DELETE')
                destination.execute('PRAGMA synchronous=FULL')
                routes = destination.execute(
                    'SELECT serial,audit_key FROM terminal_audit_routes ORDER BY serial').fetchall()
                events, commands = 0, 0
                with destination:
                    destination.execute('BEGIN IMMEDIATE')
                    for serial, key in routes:
                        event_count, command_count = _copy_board_audit(destination, audit, serial, key)
                        events += event_count
                        commands += command_count
                    destination.execute('DROP TABLE terminal_audit_routes')
                    destination.execute('PRAGMA user_version=16')
                    if (destination.execute('PRAGMA quick_check').fetchone() != ('ok',)
                            or destination.execute('PRAGMA foreign_key_check').fetchone() is not None):
                        raise ValueError('回退副本未通过完整性检查')
            exported = directory / source_path.name
            with staged.open('r+b') as stream:
                os.fsync(stream.fileno())
            os.replace(staged, exported)
    return {'path': str(exported), 'schema': 16, 'audited_boards': len(routes),
            'terminal_events': events, 'command_rows': commands}
