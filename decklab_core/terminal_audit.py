"""Durable interactive input history isolated by stable registered board."""
from contextlib import closing
import os
from pathlib import Path
import re
import secrets
import sqlite3
import threading
import time


_APPLICATION_ID = 0x444C4941


def record_command(db, serial, command):
    command = str(command).strip()
    if (not command or len(command.encode('utf-8')) > 2048
            or any(ord(char) < 32 and char != '\t' for char in command)):
        return False
    now = time.time()
    db.execute('''INSERT INTO commands VALUES(?,?,?,?,1)
        ON CONFLICT(serial,command) DO UPDATE SET
        last_used=excluded.last_used, use_count=commands.use_count+1''', (serial, command, now, now))
    return True


class TerminalAudit:
    def __init__(self, registry):
        self.registry = Path(registry).resolve()
        self.directory = self.registry.parent / 'terminal-input-audits'
        self._writers = {}
        self._lock = threading.Lock()

    def _path(self, key):
        if not re.fullmatch(r'[0-9a-f]{32}', key):
            raise sqlite3.OperationalError('invalid terminal audit identity')
        path = self.directory / (key + '.sqlite3')
        if self.directory.is_symlink() or path.is_symlink():
            raise sqlite3.OperationalError('invalid terminal audit path')
        return path

    @staticmethod
    def _read_uri(path):
        return path.as_uri() + '?mode=ro'

    def _verify(self, db, key, schema='main'):
        if (db.execute('PRAGMA ' + schema + '.application_id').fetchone()[0] != _APPLICATION_ID
                or db.execute('PRAGMA ' + schema + '.user_version').fetchone()[0] != 1
                or db.execute('SELECT audit_key FROM ' + schema + '.identity').fetchall() != [(key,)]):
            raise sqlite3.OperationalError('terminal audit identity or version does not match')

    def provision(self):
        from .storage import _private_registry_files

        key = secrets.token_hex(16)
        path = self._path(key)
        self.directory.mkdir(mode=0o700, exist_ok=True)
        descriptor = os.open(path, os.O_CREAT | os.O_EXCL | os.O_WRONLY, 0o600)
        os.close(descriptor)
        _private_registry_files(str(path))
        with closing(sqlite3.connect(path)) as db:
            if db.execute('PRAGMA journal_mode=WAL').fetchone()[0] != 'wal':
                raise sqlite3.OperationalError('terminal audit requires WAL')
            db.execute('PRAGMA synchronous=FULL')
            with db:
                db.execute('BEGIN IMMEDIATE')
                db.execute('PRAGMA application_id={}'.format(_APPLICATION_ID))
                db.execute('PRAGMA user_version=1')
                db.execute('CREATE TABLE identity (audit_key TEXT NOT NULL PRIMARY KEY)')
                db.execute('INSERT INTO identity VALUES (?)', (key,))
                db.execute('CREATE TABLE input_audit (id INTEGER PRIMARY KEY, ts REAL NOT NULL, '
                           'actor TEXT NOT NULL, sid TEXT NOT NULL)')
                db.execute('CREATE TABLE commands (serial TEXT NOT NULL, command TEXT NOT NULL, '
                           'first_used REAL NOT NULL, last_used REAL NOT NULL, use_count INTEGER NOT NULL, '
                           'PRIMARY KEY(serial, command))')
        if os.name == 'posix':
            for directory in (self.directory, self.directory.parent):
                handle = os.open(directory, os.O_RDONLY | os.O_DIRECTORY)
                try:
                    os.fsync(handle)
                finally:
                    os.close(handle)
        return key

    def discard_unbound(self, key):
        self._path(key).unlink(missing_ok=True)

    def _writer(self, key):
        with self._lock:
            if key not in self._writers:
                path = self._path(key)
                db = sqlite3.connect(path.as_uri() + '?mode=rw', uri=True, check_same_thread=False)
                try:
                    self._verify(db, key)
                    db.execute('PRAGMA synchronous=FULL')
                except Exception:
                    db.close()
                    raise
                self._writers[key] = db, threading.Lock()
            return self._writers[key]

    def prepare(self, key):
        db, lock = self._writer(key)

        def record(sid, actor, commands):
            with lock, db:
                db.execute('INSERT INTO input_audit(ts,actor,sid) VALUES (?,?,?)', (time.time(), actor[:80], sid))
                for command in commands:
                    record_command(db, key, command)

        return record

    def record(self, key, sid, actor, commands):
        self.prepare(key)(sid, actor, commands)

    def commands(self, serial, key, limit):
        with closing(sqlite3.connect(self._read_uri(self.registry), uri=True)) as db:
            db.execute('ATTACH DATABASE ? AS audit', (self._read_uri(self._path(key)),))
            db.execute('BEGIN')
            if db.execute('SELECT audit_key FROM terminal_audit_routes WHERE serial=?',
                          (serial,)).fetchone() != (key,):
                raise sqlite3.OperationalError('terminal audit board identity changed')
            self._verify(db, key, 'audit')
            db.row_factory = sqlite3.Row
            return [dict(row) for row in db.execute('''
                SELECT command, MIN(first_used) AS first_used, MAX(last_used) AS last_used,
                       SUM(use_count) AS use_count
                FROM (SELECT command,first_used,last_used,use_count FROM main.commands WHERE serial=?
                      UNION ALL
                      SELECT command,first_used,last_used,use_count FROM audit.commands WHERE serial=?)
                GROUP BY command ORDER BY use_count DESC,last_used DESC LIMIT ?''', (serial, key, limit))]

    def events(self, serial, key, limit):
        with closing(sqlite3.connect(self._read_uri(self._path(key)), uri=True)) as db:
            self._verify(db, key)
            return [dict(id=-sequence, serial=serial, ts=when, actor=actor, action='session-send',
                         detail='request: sid=' + sid, audit_ref='{}:{}'.format(key, sequence))
                    for sequence, when, actor, sid in db.execute(
                        'SELECT id,ts,actor,sid FROM input_audit ORDER BY id DESC LIMIT ?', (limit,))]

    def close(self):
        with self._lock:
            for db, lock in self._writers.values():
                with lock:
                    db.close()
            self._writers.clear()
