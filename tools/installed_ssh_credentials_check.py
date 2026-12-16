"""Check installed credential persistence with fake SSH and a separate fixture DB.

Run as the service account inside a disposable package-test container or VM.
The native package supplies its own isolated demo with simulated transports.
Only the 1.19.185 upgrade and rollback fixture loads that installation's own
Store and Device, with all transports mocked. No source runtime is needed.
Neither mode ever opens a real serial port or an SSH network connection.
"""
import argparse
from contextlib import ExitStack, closing
import json
import os
from pathlib import Path
import sqlite3
import stat
import sys
import threading
import time
from types import SimpleNamespace
from unittest import mock


SERIAL = 'DEMO-002'
OTHER_SERIAL = 'installation-ssh-fixture-two'
USER = 'fixture-user'
PASSWORD = "  synthetic-installation-only:$'password  "
DEFAULT_USER = 'fixture-default'
DEFAULT_PASSWORD = 'synthetic-default-only'


class FakeSession:
    def __init__(self, sid, ip, label, logdir, user=None, password=None):
        self.sid, self.ip = sid, ip
        self.cv = threading.Condition()
        self._stop = threading.Event()
        self.closed = False
        self.fd = None
        self.last_touch = time.monotonic()

    def ensure(self):
        return True

    def is_idle(self, now, ttl):
        return False

    def close(self):
        self.closed = True
        self._stop.set()
        if getattr(self, 'store', None) is not None:
            self.store.close_session(self.sid)


def private_files(database):
    if os.name == 'posix':
        for suffix in ('', '-wal', '-shm', '-journal'):
            path = Path(str(database) + suffix)
            if path.exists():
                assert stat.S_IMODE(path.stat().st_mode) == 0o600, 'credential database file is not private'
        backups = database.parent / 'backups'
        for path in backups.glob(database.name + '.*.sqlite3*'):
            if path.is_file():
                assert stat.S_IMODE(path.stat().st_mode) == 0o600, 'credential snapshot file is not private'


def snapshots(database):
    paths = list((database.parent / 'backups').glob(database.name + '.*.sqlite3'))
    assert len(paths) == 1, 'remembered credential snapshot is missing or ambiguous'
    with closing(sqlite3.connect(paths[0].as_uri() + '?mode=ro', uri=True)) as db:
        row = db.execute('SELECT ssh_user,ssh_password,revision FROM ssh_credentials WHERE serial=?',
                         (SERIAL,)).fetchone()
        assert row == (USER, PASSWORD, 1), 'retained snapshot does not contain the verified fixture credentials'
        private_files(database)


def purged(database):
    """After package removal, inspect retained data using only system SQLite."""
    private_files(database)
    with closing(sqlite3.connect(database.as_uri() + '?mode=ro', uri=True)) as db:
        row = db.execute('SELECT ssh_user,ssh_password,revision FROM ssh_credentials WHERE serial=?',
                         (SERIAL,)).fetchone()
        assert row == (USER, PASSWORD, 1), 'package purge changed the remembered fixture credentials'
    private_files(database)
    snapshots(database)
    print('PASS: package purge retains the private credential fixture', flush=True)


def previous_install(database, code_root, seed):
    # Only execute this older package's code when checking its side of the
    # 1.19.185 -> native -> 1.19.185 migration, never an ambient import.
    from importlib import import_module, util

    package = code_root / 'decklab_core'
    entry = package / '__init__.py'
    if (package.is_symlink() or entry.is_symlink() or not entry.is_file()
            or any(name == package.name or name.startswith(package.name + '.') for name in sys.modules)):
        raise ValueError('Expected an isolated previous installation')
    spec = util.spec_from_file_location(package.name, entry, submodule_search_locations=[str(package)])
    previous = util.module_from_spec(spec)
    sys.modules[package.name] = previous
    spec.loader.exec_module(previous)
    if previous.__version__ != '1.19.185':
        raise ValueError('Only the 1.19.185 migration fixture uses the previous credential store')
    device_module = import_module('.device', package.name)
    ProfileBook = import_module('.profiles', package.name).ProfileBook
    Store = import_module('.storage', package.name).Store
    profiles = ProfileBook({'profiles': {'fixture': {
        'ssh_user': DEFAULT_USER, 'ssh_password': DEFAULT_PASSWORD,
        'console_user': 'fixture-console', 'console_password': 'synthetic-console-only',
    }}, 'default': 'fixture'})
    if seed:
        assert not database.exists(), 'refusing to replace an existing credential fixture'
    else:
        assert database.is_file(), 'remembered credential fixture is missing'
        # Check package-owned permission policy before Store can tighten files.
        private_files(database)
        snapshots(database)
    store = Store(database)
    try:
        manager = SimpleNamespace(store=store, profiles=profiles)
        with ExitStack() as patches:
            for method in ('run_probe', '_write', 'configure_root_ssh'):
                patches.enter_context(mock.patch.object(device_module.Device, method,
                    side_effect=AssertionError('serial operations are forbidden in credential acceptance')))
            patches.enter_context(mock.patch.object(device_module.Device, 'preload'))
            patches.enter_context(mock.patch.object(device_module.Device, 'stable_dir', return_value='/unused'))
            patches.enter_context(mock.patch.object(device_module, 'write_serial',
                side_effect=AssertionError('serial writes are forbidden in credential acceptance')))
            patches.enter_context(mock.patch.object(device_module, 'SshSession', FakeSession))
            patches.enter_context(mock.patch.object(device_module.ssh_native, 'gateway', return_value=None))
            patches.enter_context(mock.patch('subprocess.Popen',
                side_effect=AssertionError('subprocesses are forbidden in credential acceptance')))
            patches.enter_context(mock.patch('socket.create_connection',
                side_effect=AssertionError('network connections are forbidden in credential acceptance')))
            authentication = patches.enter_context(mock.patch.object(device_module, 'check_password_login',
                                                                     return_value=(True, False, '')))

            def board(serial, port):
                info = {'serial': serial, 'hostname': serial, 'serial_source': 'verified-manual',
                        'identity_status': 'confirmed', 'ips': ['eth0 192.0.2.44/24']}
                record = store.bind(info, port, '/fixture-only-tty')
                device = device_module.Device(port, '/fixture-only-tty', manager=manager, record=record)
                store.bind(info, port, '/fixture-only-tty', connection_id=device.connection_id)
                return device

            # Separate helper processes use different USB locations for the same
            # stable serial. Never address the installed collector's real DB.
            device = board(SERIAL, 'fixture-usb-original' if seed else 'fixture-usb-moved')
            credentials = {'ssh_user': USER, 'ssh_password': PASSWORD} if seed else {}
            session, error = device.ssh_connect(**credentials)
            assert session is not None and not error, 'fixture SSH connection failed'
            assert session.ssh_credentials_saved, 'verified credentials were not remembered'
            assert authentication.call_args_list == [mock.call('192.0.2.44', USER, PASSWORD)], \
                'same-board connection did not use the remembered credentials'
            assert store.get_ssh_credentials(SERIAL) == {
                'ssh_user': USER, 'ssh_password': PASSWORD, 'revision': 1}, \
                'remembered credential contents changed'
            snapshot = device.snapshot()
            assert snapshot['ssh_settings'] == {'saved': True, 'user': USER}
            assert PASSWORD not in json.dumps(snapshot), 'public device data disclosed the password'
            assert PASSWORD not in json.dumps(store.boards()), 'public board data disclosed the password'
            device.close_session(session.sid)
            if seed:
                backup = import_module('.schema', package.name)._backup
                version = store.db.execute('PRAGMA user_version').fetchone()[0]
                backup(str(database), version, version + 1)
            private_files(database)
            snapshots(database)

            if not seed:
                # The same address/attachment must not reuse another board's
                # credentials. Agent verification also must not create settings.
                authentication.reset_mock()
                other = board(OTHER_SERIAL, 'fixture-usb-moved')
                other_session, error = other.ssh_connect(actor='installation-check-agent')
                assert other_session is not None and not error, 'second fixture board failed'
                assert authentication.call_args_list == [
                    mock.call('192.0.2.44', DEFAULT_USER, DEFAULT_PASSWORD)], \
                    'a different board reused remembered credentials'
                assert store.get_ssh_credentials(OTHER_SERIAL) is None, 'agent connection saved credentials'
                other.close_session(other_session.sid)
        print('PASS: installed credentials %s with fake SSH only; private data and board isolation verified' % (
            'saved by successful web connection' if seed else 'reused by stable identity after process restart'),
            flush=True)
    finally:
        store.close()
    private_files(database)


def copy_fixture(source, destination):
    destination.parent.mkdir(mode=0o700, exist_ok=True)
    destination.touch(mode=0o600, exist_ok=False)
    with closing(sqlite3.connect(source.as_uri() + '?mode=ro', uri=True)) as src, \
            closing(sqlite3.connect(destination)) as dst:
        src.backup(dst)


def native(database, gateway, seed):
    """Use the demo's public API to save, reuse and isolate a synthetic login."""
    import re
    import select
    import subprocess
    import tempfile
    from urllib.request import ProxyHandler, Request, build_opener

    if seed:
        assert not database.exists(), 'refusing to overwrite a credential fixture'
    else:
        purged(database)
    with tempfile.TemporaryDirectory() as folder:
        env = {'PATH': os.defpath, 'TMPDIR': folder, 'HOME': folder, 'DECKLAB_MCP_ENABLED': '0'}
        with subprocess.Popen([str(gateway), 'demo', '--port', '0'], env=env,
                              stdout=subprocess.PIPE) as demo:
            try:
                assert select.select([demo.stdout], [], [], 10)[0], 'demo did not start'
                match = re.match(rb'DeckLab DEMO: (http://127\.0\.0\.1:[0-9]+)/ ', demo.stdout.readline())
                assert match, 'invalid demo address'
                url = match[1].decode('ascii')
                opener = build_opener(ProxyHandler({}))

                def request(path, body=None, token=None):
                    data = json.dumps(body).encode() if body is not None else None
                    headers = {'Content-Type': 'application/json', 'Origin': url}
                    if token:
                        headers['Authorization'] = 'Bearer ' + token
                    with opener.open(Request(url + '/api/' + path, data, headers), timeout=10) as response:
                        result = json.load(response)
                    assert PASSWORD not in json.dumps(result), 'public API leaked a fixture password'
                    return result

                def boards():
                    return {d['serial']: d for d in request('devices')['devices']}

                def check_saved_login(serial, user):
                    # Live simulated boards expose the restore preference even before
                    # a key is provisioned. Keep this an exact public-field check.
                    assert boards()[serial]['ssh_settings'] == {
                        'saved': True, 'user': user, 'key_auto_restore': True,
                    }

                def connect(board, token=None, **fields):
                    target = {k: board[k] for k in ('key', 'serial', 'connection_id')}
                    args = dict(target, client_id='fixture', request_id=os.urandom(12).hex(), **fields)
                    if token:
                        return request('ssh-connect', args, token)
                    task = request('task-start', dict(args, kind='ssh-connect'))['task']
                    deadline = time.monotonic() + 8
                    while task['state'] in ('queued', 'running') and time.monotonic() < deadline:
                        time.sleep(.05)
                        task = request('task?id=' + task['id'])['task']
                    assert task['state'] == 'completed', 'simulated SSH connection failed'
                    return task['result']

                active, = Path(folder).glob('decklab-demo-*/registry.sqlite3')
                private_files(active)
                simulated = 'DEMO-001'
                primary = boards()[simulated]
                default_user = primary['ssh_settings']['user']
                assert default_user and default_user != USER
                grant = request('agent-share', {'scope': 'device', 'serial': simulated})
                second = connect(primary, grant['token'])
                assert second['sid'].startswith('ssh') and not second.get('ssh_credentials_saved')
                request('agent-revoke', {'id': grant['grant']['id']})
                select_rows = ('SELECT serial,ssh_user,ssh_password,revision FROM ssh_credentials '
                               'ORDER BY serial')
                insert = ('INSERT INTO ssh_credentials(serial,ssh_user,ssh_password,revision) '
                          'VALUES(?,?,?,?)')
                with closing(sqlite3.connect(active)) as db, db:
                    assert db.execute(select_rows).fetchall() == [], 'agent saved credentials'
                    if not seed:
                        # The demo always creates a new disposable registry. Load
                        # only the two retained fixture logins for this restart.
                        with closing(sqlite3.connect(database.as_uri() + '?mode=ro', uri=True)) as retained:
                            rows = retained.execute(select_rows).fetchall()
                        assert len(rows) == 2 and rows[1] == (SERIAL, USER, PASSWORD, 1)
                        db.executemany(insert, rows)
                # The demo deliberately discards supplied secrets. Verify the
                # real default-login write, then test a distinct migration row.
                answer = connect(primary, ssh_user=USER, ssh_password=PASSWORD) if seed else connect(primary)
                assert answer['sid'].startswith('ssh') and answer['ssh_credentials_saved'] is True
                check_saved_login(simulated, default_user)
                with closing(sqlite3.connect(active.as_uri() + '?mode=ro', uri=True)) as db:
                    saved = db.execute(select_rows).fetchall()
                assert saved[0][0:2] == (simulated, default_user) and saved[0][3] == 1
                assert saved[0][2] and saved[0][2] != PASSWORD
                if seed:
                    assert len(saved) == 1 and not boards()[SERIAL]['ssh_settings']['saved']
                    copy_fixture(active, database)
                    with closing(sqlite3.connect(database)) as db, db:
                        db.execute(insert, (SERIAL, USER, PASSWORD, 1))
                    copy_fixture(database, database.parent / 'backups' / (database.name + '.fixture.sqlite3'))
                else:
                    assert saved == rows
                    check_saved_login(SERIAL, USER)
                    assert connect(boards()[SERIAL])['ssh_credentials_saved'] is True
                    with closing(sqlite3.connect(active.as_uri() + '?mode=ro', uri=True)) as db:
                        assert db.execute(select_rows).fetchall() == rows
                private_files(active)
                purged(database)
            finally:
                demo.terminate()
                try:
                    demo.wait(timeout=6)
                except subprocess.TimeoutExpired:
                    demo.kill()
                    raise
            assert demo.returncode == 0 and not active.exists(), 'demo failed to clean up'
    print('PASS: native simulated SSH, verified credential persistence and board isolation', flush=True)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--database', required=True, type=Path)
    parser.add_argument('--code-root', default='/usr/lib/decklab', type=Path)
    parser.add_argument('--phase', required=True, choices=('seed', 'check', 'purged'))
    parser.add_argument('--native', action='store_true', help='exercise the installed Go demo')
    args = parser.parse_args()
    database = args.database.resolve()
    if database.name != 'ssh-credentials-fixture.sqlite3':
        parser.error('use a separate ssh-credentials-fixture.sqlite3, never a live collector database')
    if args.phase == 'purged':
        purged(database)
        return
    root = args.code_root.resolve()
    info = json.loads((root / 'installation.json').read_bytes())
    if info.get('web_runtime') == 'go-v1':
        native(database, root / 'decklab-mcp-gateway', args.phase == 'seed')
    elif not args.native and info.get('version') == '1.19.185':
        previous_install(database, root, args.phase == 'seed')
    else:
        parser.error('expected the native station or the 1.19.185 migration fixture')


if __name__ == '__main__':
    main()
