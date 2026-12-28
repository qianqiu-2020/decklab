"""HTTPS client through the local Web and MCP entry to a simulated station."""
from contextlib import closing, contextmanager
import hashlib
import hmac
import json
import os
from pathlib import Path
import secrets
import shutil
import signal
import socket
import sqlite3
import ssl
import subprocess
import sys
import tarfile
import tempfile
import threading
import time
import unittest
from urllib.error import HTTPError
from urllib.parse import urlencode
from urllib.request import Request, urlopen

from tools.contract_snapshot import tool_catalog

ROOT = Path(__file__).resolve().parents[1]
BINARY = os.environ.get('DECKLAB_TEST_NATIVE_GATEWAY')


@contextmanager
def web_process(gateway, base, *, tls=()):
    root = Path(base)
    catalog = root / 'catalog.json'
    catalog.write_text(json.dumps(tool_catalog(), ensure_ascii=False), encoding='utf-8')
    argv = [gateway, 'station-web', '--port', '0', '--base', root, '--static', ROOT,
            '--catalog', catalog, *tls]
    env = {k: v for k, v in os.environ.items() if not k.startswith(('DECKLAB_', 'SERIALD_'))}
    with subprocess.Popen(argv, env=env, stdin=subprocess.DEVNULL, stdout=subprocess.PIPE) as proc:
        try:
            event = json.loads(proc.stdout.readline(4096))
            yield proc, event
        finally:
            if proc.poll() is None:
                proc.terminate()
                try:
                    proc.wait(6)
                except subprocess.TimeoutExpired:
                    proc.kill()
                    proc.wait()


def web_certificate(root):
    cert, key = root / 'cert.pem', root / 'key.pem'
    subprocess.run(['openssl', 'req', '-new', '-x509', '-newkey', 'rsa:2048', '-nodes',
                    '-days', '2', '-subj', '/CN=localhost', '-addext', 'subjectAltName=IP:127.0.0.1',
                    '-keyout', key, '-out', cert], check=True, capture_output=True)
    return cert, key


def standalone_settings(root):
    cert, key = web_certificate(root)
    password = secrets.token_urlsafe(32)
    settings = {'version': 1, 'environment': {'AUTH_TOKEN': password}, 'documents': {}}
    with (root / 'web-settings.json').open('x') as out:
        os.fchmod(out.fileno(), 0o600)
        json.dump(settings, out)
    return cert, key, password


def station_request(ready, trust, password):
    url = 'https://127.0.0.1:%d' % ready['port']

    def request(path, payload=None, token=password, *, byte_range=None, headers=None):
        data = None if payload is None else json.dumps(payload).encode()
        req = Request(url + path, data, headers={
            'Content-Type': 'application/json', 'Authorization': 'Bearer ' + token,
            'Accept': 'application/json, text/event-stream', 'MCP-Protocol-Version': '2025-11-25',
            **(headers or {})})
        if byte_range:
            req.add_header('Range', byte_range)
        with urlopen(req, timeout=25, context=trust) as resp:
            if resp.headers.get_content_type() == 'application/octet-stream':
                return resp.status, resp.headers, resp.read()
            return json.load(resp)

    return request


def task_rpc(request, method, *, form=False, expected_error=None, **params):
    version = '2026-07-28'
    capabilities = {'extensions': {'io.modelcontextprotocol/tasks': {}}}
    if form:
        capabilities['elicitation'] = {'form': {}}
    meta = {'io.modelcontextprotocol/protocolVersion': version,
            'io.modelcontextprotocol/clientInfo': {'name': 'fixture', 'version': '1'},
            'io.modelcontextprotocol/clientCapabilities': capabilities}
    payload = dict(jsonrpc='2.0', id=1, method=method, params=dict(params, _meta=meta))
    headers = {'MCP-Protocol-Version': version, 'Mcp-Method': method,
               'Mcp-Name': params.get('name') or params['taskId']}
    try:
        packet = request('/mcp', payload, headers=headers)
    except HTTPError as response:
        with response:
            if expected_error is None:
                raise
            packet = json.load(response)
    if expected_error is not None:
        if packet.get('error', {}).get('code') != expected_error:
            raise AssertionError((method, packet.get('error', {}).get('code')))
        return packet['error']
    if 'error' in packet:
        raise AssertionError((method, packet['error'].get('code')))
    return packet['result']


@contextmanager
def standalone(fixture):
    with tempfile.TemporaryDirectory(prefix='native-web-') as directory:
        root = Path(directory)
        cert, key, password = standalone_settings(root)
        trust = ssl.create_default_context(cafile=str(cert))
        with fixture(root):
            with web_process(BINARY, root, tls=('--tls-cert', cert, '--tls-key', key)) as (process, ready):
                request = station_request(ready, trust, password)

                def rpc(name, /, *, _bearer=password, **args):
                    result = request('/mcp', {'jsonrpc':'2.0', 'id':1, 'method':'tools/call',
                                              'params':{'name':name, 'arguments':args}}, _bearer)
                    if 'error' in result:
                        raise AssertionError((name, result['error'].get('code')))
                    if result['result'].get('isError'):
                        raise AssertionError((name, result['result']['content'][0]['text'][:140]))
                    return result['result']['structuredContent']

                yield request, rpc
                if process.poll() is not None:
                    raise AssertionError('Web process stopped unexpectedly')


def k3_ram_archive():
    """Build the small synthetic K3 archive shared with TestRAMBootAPI."""
    import gzip
    import io
    import zipfile

    with tempfile.TemporaryDirectory() as folder:
        base = Path(folder)
        tree = base / 'tree'
        version = '6.12.0'
        for name in ('boot','usr/lib/systemd','usr/lib/linux-image-'+version+'/spacemit'):
            (tree / name).mkdir(parents=True)
        (tree / 'usr/lib/os-release').write_text('ID=debian\n')
        (tree / 'usr/lib/systemd/systemd').write_bytes(b'\x7fELF\x02\x01'+bytes(12)+b'\xf3\0')
        (tree / 'boot' / ('Image-'+version)).write_bytes(bytes(48)+b'RISCV\0\0\0RSC\x05'+bytes(64))
        (tree / 'boot' / ('config-'+version)).write_text(''.join('CONFIG_'+k+'=y\n' for k in (
            'BLK_DEV_LOOP','EXT4_FS','BLK_DEV_INITRD','OVERLAY_FS')))
        init = base / 'initrd'
        (init / 'scripts').mkdir(parents=True)
        (init / 'init').touch()
        (init / 'scripts/local').touch()
        archive = subprocess.run(['cpio','--quiet','-o','-H','newc'], cwd=init, check=True,
                                 input=b'init\nscripts\nscripts/local\n', capture_output=True).stdout
        (tree / 'boot' / ('initrd.img-'+version)).write_bytes(gzip.compress(archive, mtime=0))
        dtb = tree / 'usr/lib' / ('linux-image-'+version) / 'spacemit' / 'test.dtb'
        subprocess.run(['dtc','-I','dts','-O','dtb','-o',dtb], check=True, capture_output=True,
            input=b'/dts-v1/; / { model = "SpacemiT K3 Pico-ITX"; compatible = "spacemit,k3-pico-itx"; mmc { }; };')
        image = base / 'rootfs.ext4'
        subprocess.run(['mke2fs','-t','ext4','-d',tree,'-q',image,'16M'], check=True, capture_output=True)
        zipped = io.BytesIO()
        with zipfile.ZipFile(zipped, 'w', zipfile.ZIP_DEFLATED) as out:
            out.write(image, image.name)
        return zipped.getvalue()


def seed_board(root, serial, key, device, label):
    # The native collector upgrades the original unversioned registry on open.
    path = root / 'registry.sqlite3'
    with closing(sqlite3.connect(path)) as db, db:
        db.execute('CREATE TABLE boards (serial TEXT PRIMARY KEY, label TEXT NOT NULL UNIQUE, '
                   'info TEXT NOT NULL, first_seen REAL NOT NULL, last_seen REAL NOT NULL, '
                   'last_path TEXT NOT NULL, last_dev TEXT NOT NULL)')
        info = dict(serial=serial, hostname='demo', serial_source='device-tree', identity_status='confirmed')
        db.execute('INSERT INTO boards VALUES (?, ?, ?, 1, 1, ?, ?)',
                   (serial, label, json.dumps(info), key, device))
    path.chmod(0o600)


def serial_pty():
    # Keep the slave alive across collector restarts without competing with
    # the collector for input. The simulated board uses only the master.
    master, slave = os.openpty()
    try:
        keeper = os.open(os.ttyname(slave), os.O_WRONLY | os.O_NOCTTY)
    except OSError:
        os.close(master)
        raise
    finally:
        os.close(slave)
    return master, keeper


def seed_terminal(test, root, serial, key, terminal, label):
    master, slave = terminal
    directory = root / 'ports'
    directory.mkdir()
    device = os.ttyname(slave)
    (directory / key).symlink_to(device)
    seed_board(root, serial, key, device, label)
    if sys.platform == 'darwin':
        # Private PTYs have no IOKit instance. Identify through the real Web
        # entry once, never on restart or when a replacement port appears.
        test.pending_pty = master, device, key, serial
        return directory
    info = os.stat(device)
    entry = dict(by_path=key, dev=device, serial=serial, identity=[info.st_dev, info.st_ino, info.st_rdev])
    hint = dict(version=1, created=time.time(), monotonic=time.monotonic(), connections=[entry],
                boot_id=Path('/proc/sys/kernel/random/boot_id').read_text().strip())
    with (root / 'collector-handoff.json').open('x') as out:
        os.fchmod(out.fileno(), 0o600)
        json.dump(hint, out)
    return directory


def registry(root):
    path = root / 'registry.sqlite3'
    # After a clean stop, Apple's SQLite cannot open a read-only WAL
    # database without its sidecars. Never ignore an outstanding WAL.
    mode = '?mode=ro'
    if sys.platform == 'darwin' and not (root / 'registry.sqlite3-wal').exists():
        mode += '&immutable=1'
    return closing(sqlite3.connect(path.as_uri() + mode, uri=True))


@contextmanager
def native_process(test, root, directory, *extra, crash=False):
    env = {k:v for k, v in os.environ.items() if not k.startswith(('DECKLAB_', 'SERIALD_'))}
    # Do not invoke a system adb from a developer's PATH during discovery.
    helpers = test.platform_tools or root / 'fixture-tools'
    helpers.mkdir(exist_ok=True)
    adb = helpers / 'adb'
    adb.write_text('#!/bin/sh\n[ "$*" = "devices -l" ] || exit 1\necho "List of devices attached"\n')
    adb.chmod(0o700)
    fastboot = helpers / 'fastboot'
    fastboot.write_text('#!/bin/sh\nexit 1\n')
    fastboot.chmod(0o700)
    env['PATH'] = str(helpers) + os.pathsep + env.get('PATH', os.defpath)
    with subprocess.Popen([test.collector, 'station-collector', '--base', root, '--by-path', directory, *extra],
                          env=env, stdin=subprocess.DEVNULL, stdout=subprocess.PIPE) as collector:
        try:
            test.assertTrue(json.loads(collector.stdout.readline(1024))['ready'])
            test.assertEqual((root / 'decklab.sock').stat().st_mode & 0o777, 0o660)
            if test.pending_pty:
                test.identify_pty(root, *test.pending_pty)
                test.pending_pty = None
            yield
        finally:
            if crash:
                collector.kill()
            else:
                collector.terminate()
            try:
                collector.wait(8)
            except subprocess.TimeoutExpired:
                collector.kill()
                collector.wait()
    test.assertEqual(collector.returncode, -signal.SIGKILL if crash else 0)
    if not crash:
        test.assertFalse((root / 'decklab.sock').exists())


@unittest.skipUnless(BINARY and sys.platform in ('linux', 'darwin'), 'requires native gateway and Unix sockets')
class NativeWebTests(unittest.TestCase):
    collector = BINARY
    platform_tools = None
    pending_pty = None
    setup_task_id = None
    start_offset = None

    @classmethod
    def setUpClass(cls):
        if sys.platform != 'darwin':
            return
        # The Mac collector always uses the adjacent tools, ignoring PATH.
        # Only copy the tested binary and helpers, never settings or real adb.
        scratch = tempfile.TemporaryDirectory(prefix='dl-web-', dir='/tmp')
        cls.addClassCleanup(scratch.cleanup)
        dst = Path(scratch.name)
        src = Path(BINARY).resolve(strict=True)
        cls.collector = shutil.copy(src, dst / 'decklab')
        cls.platform_tools = dst / 'platform-tools'
        for name in ('terminal-worker', 'ramboot'):
            if (src.parent / name).is_dir():
                shutil.copytree(src.parent / name, dst / name)

    def identify_pty(self, root, master, device, key, serial):
        from tools.check_macos import identify_fixture, retry

        cert = root / 'cert.pem'
        password = json.loads((root / 'web-settings.json').read_text())['environment']['AUTH_TOKEN']
        trust = ssl.create_default_context(cafile=str(cert))
        with web_process(BINARY, root, tls=('--tls-cert', cert, '--tls-key', root / 'key.pem')) as (_, ready):
            api = station_request(ready, trust, password)
            row, = retry(lambda: [r for r in api('/api/devices')['devices'] if r['alive'] and r['by_path'] == key],
                         bool, 'Missing private PTY')
            self.assertEqual((row['dev'], row.get('serial')), (device, ''))
            self.setup_task_id = identify_fixture(api, master, dict(row, client_id='fixture-setup'), serial=serial)
            # Leave the peer with no visible prompt, as on the inherited Linux
            # port. Keep the identification transcript but start reads after it.
            board, = [r for r in api('/api/devices')['devices'] if r['alive'] and r.get('serial') == serial]
            self.assertEqual(board['connection_id'], row['connection_id'])
            path = '/api/session?' + urlencode(dict(key=board['key'], connection_id=row['connection_id'], wait=0))
            os.write(master, b'\r\nfixture waiting\r\n')
            packet = retry(lambda: api(path), lambda r: r['data'].endswith('fixture waiting\r\n'), 'Missing PTY output')
            self.start_offset = packet['off']

    def assert_no_new_tasks(self, tasks):
        if self.setup_task_id:
            self.assertEqual([task['id'] for task in tasks], [self.setup_task_id])
        else:
            self.assertEqual(tasks, [])

    def test_offline_password_reset_and_browser_sessions(self):
        from http.client import HTTPSConnection
        import select
        import termios

        with tempfile.TemporaryDirectory(prefix='native-password-') as directory:
            root = Path(directory)
            cert, key = web_certificate(root)
            trust = ssl.create_default_context(cafile=str(cert))
            tls = ('--tls-cert', cert, '--tls-key', key)
            original, replacement = (secrets.token_urlsafe(32) for _ in range(2))
            path = root / 'web-settings.json'
            settings = {'version': 1, 'environment': {'AUTH_TOKEN': original, 'UI_LANGUAGE': 'en'}, 'documents': {}}
            with path.open('x') as out:
                os.fchmod(out.fileno(), 0o600)
                json.dump(settings, out)
            command = [BINARY, 'station-admin', '--base', root, 'reset-password', '--apply']
            env = {k: v for k, v in os.environ.items() if not k.startswith(('DECKLAB_', 'SERIALD_'))}

            def request(route, status, *, password=None, cookie=None, bearer=None):
                headers = {'Origin': 'https://127.0.0.1:%d' % ready['port']}
                body = None
                if password is not None:
                    headers['Content-Type'] = 'application/x-www-form-urlencoded'
                    body = urlencode({'password': password})
                if cookie:
                    headers['Cookie'] = cookie
                if bearer:
                    headers['Authorization'] = 'Bearer ' + bearer
                with closing(HTTPSConnection('127.0.0.1', ready['port'], timeout=5, context=trust)) as client:
                    client.request('POST' if body else 'GET', route, body, headers)
                    response = client.getresponse()
                    self.assertEqual(response.status, status)
                    data = response.read()
                    self.assertFalse(any(value.encode() in data for value in (original, replacement)))
                    if route == '/login' and status != 303:
                        self.assertIn(b'<html lang="en">', data)
                        self.assertIn(b'Forgot the administrator password?', data)
                        self.assertIn(b'./decklab admin' if sys.platform == 'darwin' else
                                      b'sudo -u decklab decklab-admin', data)
                        self.assertIn(b'reset-password --apply', data)
                        self.assertEqual(data.count(b'<form '), 1)
                    return response.getheader('Set-Cookie', '').split(';')[0]

            with web_process(BINARY, root, tls=tls) as (_, ready):
                request('/login', 200)
                cookie = request('/login', 303, password=original)
                self.assertTrue(cookie)
                request('/api/access', 200, cookie=cookie)
                request('/setup', 403, password=replacement)
                busy = subprocess.run(command, env=env, stdin=subprocess.DEVNULL, capture_output=True, timeout=5)
                self.assertNotEqual(busy.returncode, 0)
                self.assertIn('正在运行'.encode(), busy.stderr)
            piped = subprocess.run(command, env=env, input=(replacement + '\n').encode(), capture_output=True, timeout=5)
            self.assertNotEqual(piped.returncode, 0)
            self.assertTrue(json.loads(path.read_bytes()) == settings)

            master, slave = os.openpty()
            self.addCleanup(os.close, master)
            self.addCleanup(os.close, slave)
            with subprocess.Popen(command, env=env, stdin=slave, stdout=subprocess.PIPE, stderr=subprocess.PIPE) as proc:
                try:
                    for _ in range(2):
                        self.assertTrue(select.select([proc.stderr], [], [], 5)[0])
                        prompt = os.read(proc.stderr.fileno(), 4096)
                        deadline = time.monotonic() + 5
                        while termios.tcgetattr(slave)[3] & termios.ECHO:
                            self.assertLess(time.monotonic(), deadline)
                            time.sleep(0.01)
                        self.assertFalse(any(value.encode() in prompt for value in (original, replacement)))
                        os.write(master, (replacement + '\n').encode())
                    stdout, stderr = proc.communicate(timeout=5)
                    self.assertEqual(proc.returncode, 0)
                    self.assertTrue(json.loads(stdout)['applied'])
                    self.assertFalse(any(value.encode() in stdout + stderr for value in (original, replacement)))
                    self.assertFalse(select.select([master], [], [], 0)[0])
                    self.assertTrue(termios.tcgetattr(slave)[3] & termios.ECHO)
                finally:
                    if proc.poll() is None:
                        proc.kill()
            settings['environment']['AUTH_TOKEN'] = replacement
            self.assertTrue(json.loads(path.read_bytes()) == settings)
            with web_process(BINARY, root, tls=tls) as (_, ready):
                request('/api/access', 401, cookie=cookie)
                request('/api/access', 401, bearer=original)
                request('/login', 401, password=original)
                request('/api/access', 200, bearer=replacement)
                request('/api/access', 200, cookie=request('/login', 303, password=replacement))

    def test_direct_https_negotiates_http2_and_keeps_http1(self):
        with tempfile.TemporaryDirectory(prefix='native-web-') as directory:
            root = Path(directory)
            cert, key = web_certificate(root)
            with web_process(BINARY, root, tls=('--tls-cert', cert, '--tls-key', key)) as (_, ready):
                for protocols, expected in [(['h2', 'http/1.1'], 'h2'), (['http/1.1'], 'http/1.1'), ([], None)]:
                    with self.subTest(protocols=protocols):
                        trust = ssl.create_default_context(cafile=str(cert))
                        if protocols:
                            trust.set_alpn_protocols(protocols)
                        with socket.create_connection(('127.0.0.1', ready['port']), timeout=5) as conn:
                            with trust.wrap_socket(conn, server_hostname='127.0.0.1') as secure:
                                self.assertEqual(secure.selected_alpn_protocol(), expected)

    def test_mcp_serial_identification_respects_grant_and_receipt(self):
        import re
        import select

        terminals = [serial_pty() for _ in range(2)]
        for pair in terminals:
            for fd in pair:
                self.addCleanup(os.close, fd)

        @contextmanager
        def collector(root):
            directory = seed_terminal(self, root, 'BOARD-A', 'fixture-a', terminals[0], 'first')
            (directory / 'fixture-b').symlink_to(os.ttyname(terminals[1][1]))
            with native_process(self, root, directory):
                yield

        def read_until(fd, suffix):
            wire = bytearray()
            while not wire.endswith(suffix):
                self.assertTrue(select.select([fd], [], [], 6)[0])
                wire.extend(os.read(fd, 4096))
                self.assertLess(len(wire), 16384)
            return bytes(wire)

        with standalone(collector) as (request, rpc):
            rows = {r['by_path']: r for r in request('/api/devices')['devices']}
            targets = [dict(device=rows[path]['key'], connection_id=rows[path]['connection_id'],
                            request_id=secrets.token_hex(12)) for path in ('fixture-a', 'fixture-b')]
            token = request('/api/agent-share', dict(scope='all', role='maintainer'))['token']
            operator = request('/api/agent-share', dict(scope='all', role='operator'))['token']
            device = request('/api/agent-share', dict(scope='device', role='maintainer', serial='BOARD-A'))['token']
            selection = {k: targets[0][k] for k in ('device', 'connection_id')}
            for reader in (token, device):
                probe = rpc('get_probe_settings', _bearer=reader, **selection)
                self.assertIn('console_login_source', probe)
                self.assertNotIn('command', probe)
                self.assertNotIn('password', probe)
            with self.assertRaises(AssertionError):
                rpc('set_probe_settings', _bearer=device, mode='manual', **selection)
            with self.assertRaises(AssertionError):
                rpc('start_task', _bearer=device, kind='identify', login_os='debian', **targets[0])
            with self.assertRaises(AssertionError):
                rpc('set_probe_settings', _bearer=token, mode='custom', command='echo fixture', **selection)
            for mode in ('manual', 'linux'):
                self.assertEqual(rpc('set_probe_settings', _bearer=token, mode=mode, **selection)['mode'], mode)
            denied = rpc('start_task', kind='identify', _bearer=operator, targets=targets)
            self.assertEqual([r['status'] for r in denied['results']], [403, 403])
            for extra in (dict(kind='hardware-reset'), dict(kind='identify', resolve_flash_target=True)):
                with self.assertRaises(AssertionError):
                    rpc('start_task', _bearer=token, targets=targets, **extra)
            self.assert_no_new_tasks(request('/api/tasks')['tasks'])
            self.assertFalse(select.select([pair[0] for pair in terminals], [], [], .05)[0])
            defaults = {k: v['default'] for tool in tool_catalog()['tools'] if tool['name'] == 'start_task'
                        for k, v in tool['inputSchema']['properties'].items() if 'default' in v}
            # Only the pending port uses an explicit hint. An existing shell
            # must still be probed directly, without any login exchange.
            targets[1]['login_os'] = 'debian'
            batch = rpc('start_task', _bearer=token, kind='identify', targets=targets, **defaults)
            self.assertEqual(batch['ok_count'], 2, batch)
            for fd, _ in terminals:
                self.assertEqual(read_until(fd, b'\r'), b'\r')
                os.write(fd, b'\r\nroot@fixture:~# ')
            for (fd, _), serial in zip(terminals, (b'BOARD-A', b'BOARD-B')):
                wire = read_until(fd, b'"$__decklab_command"\r')
                nonce = re.search(rb"'__SD_CHECK_' '([0-9a-f]{24}__)'", wire)[1]
                payload = b''.join(line.split(b"'", 1)[1][:-1] for line in wire.split(b'\r')[:-2])
                self.assertIn(nonce, payload)
                self.assertNotIn(b'BOOT_MARKER_STATUS=', payload)
                os.write(fd, b'\r\n__SD_CHECK_' + nonce + b':' + payload + b'\r\n# ')
                read_until(fd, b'unset __decklab_command\r')
                os.write(fd, b'\r\n__SD_B_' + nonce + b'\r\nHOST=fixture\r\nSERIAL=' + serial +
                         b'\r\nMODEL=fixture\r\nSSHD=inactive\r\n__SD_E_' + nonce + b'\r\n# ')
            for item, target in zip(batch['results'], targets):
                final = rpc('get_task', _bearer=token, request_id=target['request_id'],
                            wait_seconds=5, until='terminal')['task']
                self.assertEqual(final['id'], item['task']['id'])
                self.assertEqual(final['state'], 'completed', final.get('error'))
                self.assertEqual(final['targets'][0]['connection_id'], target['connection_id'])
                self.assertTrue(final['actor'].startswith('shared-agent/'))
            observed = rpc('list_devices', _bearer=token)['devices']
            self.assertEqual({row['serial'] for row in observed if row['alive']}, {'BOARD-A', 'BOARD-B'})

    def test_saved_shell_case_on_two_managed_ports(self):
        self._run_two_port_cases('web')

    def test_mcp_maintainer_runs_parallel_port_cases(self):
        self._run_two_port_cases('all')

    def test_mcp_port_maintainer_cannot_follow_other_connections(self):
        self._run_two_port_cases('connection')

    def _run_two_port_cases(self, scope):
        import re
        import select

        terminals = [serial_pty() for _ in range(2)]
        for pair in terminals:
            for fd in pair:
                self.addCleanup(os.close, fd)

        @contextmanager
        def collector(root):
            directory = seed_terminal(self, root, 'BOARD-A', 'fixture-a', terminals[0], 'first')
            (directory / 'COM17').symlink_to(os.ttyname(terminals[1][1]))
            with native_process(self, root, directory):
                yield

        with standalone(collector) as (request, rpc):
            definition = dict(name='Console version', timeout=10, commands=[dict(command='echo hello', expected='hello')])
            if scope != 'web':
                bearer = request('/api/agent-share', dict(scope='all', role='maintainer'))['token']
                case = rpc('save_local_test_case', _bearer=bearer, **definition)['case']
                cases = rpc('list_local_test_cases', _bearer=bearer)['cases']
                self.assertEqual(next(c for c in cases if c['id'] == case['id'])['commands'], definition['commands'])
            else:
                case = request('/api/board-test-cases', definition)['case']
            rows = {d['by_path']: d for d in request('/api/devices')['devices']}
            jobs = []
            for (fd, _), path in zip(terminals, ('fixture-a', 'COM17')):
                row = rows[path]
                if scope == 'web':
                    mode = request('/api/switch-mode', dict(client_id='fixture-tab', key=row['key'], serial=row['serial'],
                                   connection_id=row['connection_id'], by_path=path, management_mode='port'))
                else:
                    mode = rpc('prepare_device_replacement', _bearer=bearer, device=row['key'], confirmed=True,
                               connection_id=row['connection_id'], management_mode='port')
                jobs.append(dict(key=mode['device_key'], connection_id=mode['connection_id'], serial='',
                                 kind='serial-command', request_id=secrets.token_hex(12), serial_case=case['id'],
                                 revision=case['revision'], client_id='fixture-tab'))
                os.write(fd, b'\r\n# ')
            for job in jobs:
                query = dict(key=job['key'], serial='', connection_id=job['connection_id'],
                             sid='serial', window='tail', max_bytes=2048, wait=0)
                for _ in range(50):
                    if request('/api/session?' + urlencode(query)).get('data_b64'):
                        break
                    time.sleep(.02)
            if scope == 'web':
                tasks = [request('/api/task-start', job)['task'] for job in jobs]
            else:
                targets = [dict(device=j['key'], connection_id=j['connection_id'], request_id=j['request_id'])
                           for j in jobs]
                run = dict(case_id=case['id'], case_revision=case['revision'], channel='serial')
                if scope == 'connection':
                    bearer = request('/api/agent-share', dict(scope=scope, role='maintainer', key=jobs[0]['key'],
                                     connection_id=jobs[0]['connection_id']))['token']
                catalog = rpc('list_local_test_cases', _bearer=bearer, device=jobs[0]['key'],
                              connection_id=jobs[0]['connection_id'])
                self.assertEqual(catalog['channel'], 'serial')
                self.assertEqual([c['id'] for c in catalog['cases']], [case['id']])
                if scope == 'connection':
                    self.assertNotIn('commands', catalog['cases'][0])
                    with self.assertRaises(AssertionError):
                        rpc('delete_local_test_case', _bearer=bearer, case_id=case['id'], revision=case['revision'])
                batch = rpc('run_local_test_case', _bearer=bearer, targets=targets, **run)
                self.assertEqual(batch['ok_count'], 1 if scope == 'connection' else 2, batch)
                self.assertEqual([r['request_id'] for r in batch['results']], [j['request_id'] for j in jobs])
                tasks = [r['task'] for r in batch['results'] if r['ok']]
                if scope == 'connection':
                    self.assertFalse(batch['ok'])
                    self.assertNotIn('task', batch['results'][1])
                    self.assertFalse(select.select([terminals[1][0]], [], [], .05)[0])
                    tasks.append(rpc('run_local_test_case', **run, **targets[1])['task'])
            self.assertNotEqual(tasks[0]['id'], tasks[1]['id'])
            for fd, _ in terminals:
                wire = bytearray()
                while not wire.endswith(b'}\r'):
                    self.assertTrue(select.select([fd], [], [], 3)[0])
                    wire.extend(os.read(fd, 4096))
                frame = re.search(rb"__SD_B_' '([0-9a-f]{24})__", wire)[1]
                rc = re.search(rb"__DECKLAB_SERIAL_RC_' '([0-9a-f]{24})__", wire)[1]
                os.write(fd, b'__SD_B_' + frame + b'__\r\nhello\r\n__DECKLAB_SERIAL_RC_' + rc +
                         b'__:0\r\n\r\n__SD_E_' + frame + b'__\r\n# ')
            for i, (job, task) in enumerate(zip(jobs, tasks)):
                query = {k: job[k] for k in ('request_id', 'serial', 'key', 'connection_id')}
                if scope != 'web':
                    # Request IDs belong to the submitting actor. The station owner
                    # reviews delegated work using its collector-assigned task ID.
                    query = {'id': task['id']}
                for _ in range(50):
                    stored = request('/api/task?' + urlencode(query))['task']
                    if stored['state'] not in ('queued', 'running'):
                        break
                    time.sleep(.03)
                self.assertEqual((stored['id'], stored['state']), (task['id'], 'completed'))
                self.assertEqual(stored['targets'], [dict(serial='', connection_id=job['connection_id'])])
                report = stored['result']['serial_receipt']['local_case']
                self.assertEqual((report['id'], report['revision']), (case['id'], case['revision']))
                self.assertTrue(report['steps'][0]['expected_matched'])
                if scope == 'web':
                    self.assertEqual(request('/api/task-start', job)['task']['id'], task['id'])
                elif scope == 'all' or i == 0:
                    self.assertTrue(stored['actor'].startswith('shared-agent/'))
                    again = rpc('get_task', _bearer=bearer, request_id=job['request_id'])
                    self.assertEqual(again['task']['id'], task['id'])
                    self.assertEqual(rpc('run_local_test_case', _bearer=bearer, **run, **targets[i])['task']['id'],
                                     task['id'])
            self.assertFalse(select.select([pair[0] for pair in terminals], [], [], .05)[0])
            if scope == 'all':
                rpc('delete_local_test_case', _bearer=bearer, case_id=case['id'], revision=case['revision'])
                self.assertNotIn(case['id'], [c['id'] for c in rpc('list_local_test_cases', _bearer=bearer)['cases']])

    def test_mixed_modes_and_pinned_terminal_input_through_web_and_mcp(self):
        import select

        board, slave = serial_pty()
        port, other = serial_pty()
        for fd in (board, slave, port, other):
            self.addCleanup(os.close, fd)

        @contextmanager
        def collector(root):
            directory = seed_terminal(self, root, 'BOARD-A', 'fixture-a', (board, slave), 'first')
            (directory / 'COM17').symlink_to(os.ttyname(other))
            with native_process(self, root, directory):
                yield

        def check_input(fd, line):
            data = bytearray()
            expected = line.encode()
            while len(data) < len(expected):
                self.assertTrue(select.select([fd], [], [], 2)[0])
                part = os.read(fd, 1024)
                self.assertTrue(part)
                data.extend(part)
            self.assertEqual(data, expected)

        with standalone(collector) as (request, rpc):
            rows = {d['by_path']: d for d in request('/api/devices')['devices']}
            original = rows['COM17']
            self.assertEqual(original['management_mode'], 'board')
            change = dict(actor='web', client_id='fixture-tab', key=original['key'], by_path='COM17',
                          connection_id=original['connection_id'], serial='')
            port_mode = request('/api/switch-mode', dict(change, management_mode='port'))
            current = dict(change, key=port_mode['device_key'], connection_id=port_mode['connection_id'])
            aliases = request('/api/port-aliases')
            request('/api/port-aliases', dict(port='COM17', alias='DUT6', revision=aliases['revision'],
                                              connection_id=current['connection_id']))
            row, = rpc('list_devices', device='port:DUT6', compact=True)['devices']
            self.assertEqual((row['management_mode'], row['serial'], row['connection_id']),
                             ('port', '', current['connection_id']))
            live = {d['by_path']: d for d in request('/api/devices')['devices']}
            self.assertEqual(live['fixture-a']['connection_id'], rows['fixture-a']['connection_id'])
            for key in ('fixture-a', 'COM17'):
                d = live[key]
                receipt = request('/api/session-send', dict(client_id='fixture-tab', sid='serial', data='date\r',
                                  key=d['key'], serial=d['serial'], connection_id=d['connection_id']))
                self.assertEqual(receipt['written'], 5)
            check_input(board, 'date\r')
            check_input(port, 'date\r')
            reply = rpc('send_input', device='port:DUT6', data='uptime', enter=True, connection_id=row['connection_id'])
            self.assertEqual(reply['resolved_device']['connection_id'], row['connection_id'])
            check_input(port, 'uptime\r')
            targets = [dict(device='port:DUT6', connection_id=row['connection_id']),
                       dict(device='BOARD-A', connection_id=live['fixture-a']['connection_id'])]
            with self.assertRaisesRegex(AssertionError, r'targets\[1\]\.connection_id'):
                rpc('send_input', data='must-not-send', targets=[targets[0], {'device': 'BOARD-A'}])
            with self.assertRaisesRegex(AssertionError, 'device is required'):
                rpc('send_input', data='must-not-send')
            with self.assertRaises(AssertionError):
                rpc('send_input', data='must-not-send', targets=targets, device='BOARD-A')
            self.assertFalse(select.select([board, port], [], [], .05)[0])
            batch = rpc('send_input', data='echo 测试', enter=True, targets=targets)
            self.assertEqual((batch['ok'], batch['ok_count'], batch['failed_count']), (True, 2, 0))
            self.assertEqual(batch['results'][0]['resolved_device']['connection_id'], row['connection_id'])
            for fd in (board, port):
                check_input(fd, 'echo 测试\r')
            swapped = request('/api/switch-mode', current)
            self.assertEqual(swapped['device_key'], current['key'])
            self.assertNotEqual(swapped['connection_id'], current['connection_id'])
            batch = rpc('send_input', data='date', enter=True, targets=targets)
            self.assertEqual((batch['ok'], batch['ok_count'], batch['failed_count']), (False, 1, 1))
            self.assertFalse(batch['results'][0]['ok'])
            self.assertTrue(batch['results'][1]['ok'])
            check_input(board, 'date\r')
            with self.assertRaises(HTTPError) as stale:
                request('/api/session-send', dict(current, sid='serial', data='old\r'))
            with stale.exception as response:
                self.assertIn(response.code, (404, 409))
            for fields in ({}, {'connection_id': row['connection_id']}):
                args = dict(device='port:DUT6', data='old', enter=True, **fields)
                result = request('/mcp', dict(jsonrpc='2.0', id=2, method='tools/call',
                                             params=dict(name='send_input', arguments=args)))['result']
                self.assertTrue(result.get('isError'))
            self.assertFalse(select.select([board, port], [], [], 0.1)[0])

    def test_brief_reconnect_restores_board_but_never_follows_a_switch(self):
        import select

        path, serial = 'fixture-uart', 'BOARD-PTY'
        ports = []
        for _ in range(3):
            master, slave = serial_pty()
            self.addCleanup(os.close, slave)
            output = os.fdopen(master, 'wb', buffering=0)
            self.addCleanup(output.close)
            ports.append((output, slave))

        @contextmanager
        def collector(root):
            nonlocal directory
            directory = seed_terminal(self, root, serial, path, (ports[0][0].fileno(), ports[0][1]), 'fixture-a')
            with native_process(self, root, directory):
                yield

        def reconnect(index, old):
            ports[index][0].close()
            (directory / path).unlink()
            time.sleep(0.35)
            (directory / path).symlink_to(os.ttyname(ports[index + 1][1]))
            deadline = time.monotonic() + 3
            while time.monotonic() < deadline:
                rows = request('/api/devices')['devices']
                for row in rows:
                    if row['alive'] and row['by_path'] == path and row['connection_id'] != old:
                        return row
                time.sleep(0.03)
            self.fail('replacement UART not discovered')

        directory = None
        with standalone(collector) as (request, rpc):
            old, = request('/api/devices')['devices']
            row = reconnect(0, old['connection_id'])
            self.assertEqual((row['key'], row['serial'], row['state']), ('fixture-a', serial, 'online'))
            self.assertNotIn('port_candidate', row)
            event, = row['capture_events']
            self.assertTrue(0 < event['reconnect_ms'] <= 2000)
            self.assertGreater(event['disconnected_at'], 0)
            connection = row['connection_id']
            via_mcp, = rpc('list_devices', compact=True)['devices']
            self.assertEqual((via_mcp['serial'], via_mcp['connection_id']), (serial, connection))
            target = dict(key=row['key'], serial=serial, client_id='fixture-tab')
            with self.assertRaises(HTTPError) as stale:
                request('/api/session-send', dict(target, connection_id=old['connection_id'], sid='serial', data='old\r'))
            with stale.exception as response:
                self.assertIn(response.code, (404, 409))
            stale_input = dict(device=serial, connection_id=old['connection_id'], data='old', enter=True)
            result = request('/mcp', dict(jsonrpc='2.0', id=2, method='tools/call',
                                          params=dict(name='send_input', arguments=stale_input)))['result']
            self.assertTrue(result['isError'])
            self.assertFalse(select.select([ports[1][0]], [], [], 0.1)[0])
            ports[1][0].write(b'resumed\r\n')
            packet = rpc('read_terminal', device=serial, connection_id=connection, wait_seconds=2)
            self.assertEqual(packet['data'], 'resumed\r\n')
            request('/api/switch-mode', dict(target, connection_id=connection))
            devices = request('/api/devices')['devices']
            switched, = [r for r in devices if r['alive']]
            archived, = [r for r in devices if r['serial'] == serial]
            self.assertEqual(archived['last_dev'], os.ttyname(ports[1][1]))
            self.assertFalse(switched['serial'])
            pending = reconnect(1, switched['connection_id'])
            self.assertEqual((pending['state'], pending['serial']), ('pending', ''))
            self.assertNotIn('port_candidate', pending)
            self.assertFalse(select.select([ports[2][0]], [], [], 0.1)[0])
            self.assert_no_new_tasks(request('/api/tasks')['tasks'])

    def test_mcp_tasks_restore_after_web_restart(self):
        import re
        import select

        master, slave = serial_pty()
        self.addCleanup(os.close, master)
        self.addCleanup(os.close, slave)
        serial = 'BOARD-MCP'
        request_id = secrets.token_hex(12)

        def rpc(web, method, **params):
            return task_rpc(station_request(web, trust, password), method, **params)

        def call(web, name, **arguments):
            result = rpc(web, 'tools/call', name=name, arguments=arguments)
            self.assertFalse(result.get('isError'), result)
            return result

        def wait(web, task_id, state):
            for _ in range(150):
                snapshot = rpc(web, 'tasks/get', taskId=task_id)
                if snapshot['status'] != 'working':
                    break
                time.sleep(.04)
            self.assertEqual(snapshot['status'], state, snapshot)
            return snapshot

        with tempfile.TemporaryDirectory(prefix='native-tasks-') as folder:
            root = Path(folder)
            cert, key, password = standalone_settings(root)
            tls = ('--tls-cert', cert, '--tls-key', key)
            trust = ssl.create_default_context(cafile=str(cert))
            ports = seed_terminal(self, root, serial, 'fixture-mcp', (master, slave), 'mcp')
            with native_process(self, root, ports):
                with web_process(BINARY, root, tls=tls) as (_, web):
                    row, = call(web, 'list_devices')['structuredContent']['devices']
                    target = dict(device=serial, connection_id=row['connection_id'])
                    call(web, 'claim_board', device=serial, channel='serial', ttl=60)
                    args = dict(target, channel='serial', command='echo done', timeout=30, request_id=request_id)
                    created = call(web, 'execute_session_command', **args)
                    self.assertEqual((created['resultType'], created['status']), ('task', 'working'))
                    task_id = created['taskId']
                    self.assertTrue(select.select([master], [], [], 3)[0])
                    self.assertEqual(os.read(master, 4096), b'\r')
                    os.write(master, b'root@fixture:~# ')
                    self.assertTrue(select.select([master], [], [], 3)[0])
                    wire = os.read(master, 4096)
                    frame = re.search(rb"__SD_B_' '([0-9a-f]{24})__", wire)[1]
                    rc = re.search(rb"__DECKLAB_SERIAL_RC_' '([0-9a-f]{24})__", wire)[1]
                    self.assertEqual(rpc(web, 'tasks/get', taskId=task_id)['status'], 'working')
                # Only the collector is alive when the simulated board responds.
                os.write(master, b'__SD_B_' + frame + b'__\r\ndone\r\n__DECKLAB_SERIAL_RC_' + rc +
                         b'__:0\r\n\r\n__SD_E_' + frame + b'__\r\n# ')
                with web_process(BINARY, root, tls=tls) as (process, web):
                    final = wait(web, task_id, 'completed')['result']
                    self.assertFalse(final.get('isError'), final)
                    task = final['structuredContent']['task']
                    receipt = call(web, 'get_task', request_id=request_id)['structuredContent']['task']
                    self.assertEqual(task['id'], receipt['id'])
                    self.assertEqual(receipt['result']['serial_receipt']['stdout'], 'done')
                    self.assertEqual(call(web, 'execute_session_command', **args)['taskId'], task_id)
                    self.assertFalse(select.select([master], [], [], .1)[0])
                    # The persisted Task must never double as proof of the old input lease.
                    release = rpc(web, 'tools/call', name='release_board',
                                  arguments=dict(device=serial, channel='serial'))
                    self.assertTrue(release['isError'])
                    self.assertIn('lease-proof-unavailable', release['content'][0]['text'])
                    offset = call(web, 'read_terminal', **target)['structuredContent']['off']
                    watch = call(web, 'read_terminal', offset=offset, wait_seconds=5, **target)['taskId']
                    pending = rpc(web, 'tasks/get', taskId=watch)
                    self.assertEqual(pending['status'], 'working', pending)
                    rpc(web, 'tasks/cancel', taskId=watch)
                    wait(web, watch, 'cancelled')
                    # Crash a Web-only worker. Never recreate the read on recovery.
                    lost = call(web, 'read_terminal', offset=offset, wait_seconds=5, **target)['taskId']
                    self.assertEqual(rpc(web, 'tasks/get', taskId=lost)['status'], 'working')
                    process.kill()
                    process.wait(5)
                with web_process(BINARY, root, tls=tls) as (_, web):
                    failed = wait(web, lost, 'failed')
                    self.assertEqual(failed['error']['code'], -32603)
                    self.assertEqual(rpc(web, 'tasks/get', taskId=lost), failed)
                    wait(web, watch, 'cancelled')
                    self.assertEqual(rpc(web, 'tasks/get', taskId=task_id)['result'], final)

    def test_mcp_tasks_interrupted_collector_does_not_replay(self):
        import select

        master, slave = serial_pty()
        self.addCleanup(os.close, master)
        self.addCleanup(os.close, slave)
        serial = 'BOARD-INTERRUPTED'
        with tempfile.TemporaryDirectory(prefix='interrupted-tasks-') as folder:
            root = Path(folder)
            cert, key, password = standalone_settings(root)
            tls = ('--tls-cert', cert, '--tls-key', key)
            trust = ssl.create_default_context(cafile=str(cert))
            ports = seed_terminal(self, root, serial, 'fixture-interrupted', (master, slave), 'interrupted')
            with native_process(self, root, ports, crash=True), web_process(BINARY, root, tls=tls) as (_, ready):
                request = station_request(ready, trust, password)
                row, = request('/api/devices')['devices']
                task_rpc(request, 'tools/call', name='claim_board',
                         arguments=dict(device=serial, channel='serial', ttl=60))
                args = dict(device=serial, connection_id=row['connection_id'], channel='serial',
                            command='echo interrupted', timeout=30, request_id=secrets.token_hex(12))
                creation = dict(name='execute_session_command', arguments=args)
                task_id = task_rpc(request, 'tools/call', **creation)['taskId']
                self.assertTrue(select.select([master], [], [], 3)[0])
                self.assertEqual(os.read(master, 4096), b'\r')
                os.write(master, b'root@fixture:~# ')
                self.assertTrue(select.select([master], [], [], 3)[0])
                self.assertIn(b'__DECKLAB_SERIAL_RC_', os.read(master, 4096))
                self.assertEqual(task_rpc(request, 'tasks/get', taskId=task_id)['status'], 'working')
                # No exit receipt. First stop Web, then kill only this temporary collector.
            with native_process(self, root, ports), web_process(BINARY, root, tls=tls) as (_, ready):
                request = station_request(ready, trust, password)
                state = task_rpc(request, 'tasks/get', taskId=task_id)
                self.assertEqual(state['status'], 'completed', state)
                self.assertTrue(state['result']['isError'])
                task = state['result']['structuredContent']['task']
                self.assertEqual((task['state'], task['outcome']), ('interrupted', 'unknown'))
                self.assertEqual(task_rpc(request, 'tools/call', **creation)['taskId'], task_id)
                self.assertEqual(task_rpc(request, 'tasks/get', taskId=task_id), state)
                self.assertFalse(select.select([master], [], [], .2)[0])

    def test_private_collector_and_web_share_the_same_terminal_and_lease(self):
        import re
        import select

        document = dict(kind='serial-command', command="printf '测试 🔎' > /dev/null && echo done",
                        timeout=3, titanx=None)
        request_id = secrets.token_hex(12)

        @contextmanager
        def collector(root):
            directory = seed_terminal(self, root, serial, 'fixture-uart', (master, slave), 'fixture-a')
            with native_process(self, root, directory):
                yield
            raw = json.dumps(document, sort_keys=True, separators=(',', ':')).encode()
            digest = hmac.new((root / '.task-request-hmac.key').read_bytes(), raw, hashlib.sha256).hexdigest()
            with registry(root) as db:
                persisted, = db.execute('SELECT input_digest FROM flash_requests WHERE request_id=?',
                                        (request_id,)).fetchone()
            self.assertTrue(secrets.compare_digest(digest, persisted))
            hint = json.loads((root / 'collector-handoff.json').read_text())
            self.assertEqual(hint['version'], 1)
            if sys.platform == 'darwin':
                boot = subprocess.check_output(['/usr/sbin/sysctl', '-n', 'kern.bootsessionuuid'], text=True).strip()
                clock = time.clock_gettime(time.CLOCK_MONOTONIC)
                expected = []  # No physical IOKit instance for this private PTY.
            else:
                boot = Path('/proc/sys/kernel/random/boot_id').read_text().strip()
                clock = time.monotonic()
                expected = [serial]
            self.assertEqual(hint['boot_id'], boot)
            self.assertTrue(0 <= clock - hint['monotonic'] <= 120)
            self.assertTrue(0 <= time.time() - hint['created'] <= 120)
            self.assertEqual([entry['serial'] for entry in hint['connections']], expected)

        master, slave = serial_pty()
        self.addCleanup(os.close, master)
        self.addCleanup(os.close, slave)
        serial = 'BOARD-PTY'
        with standalone(collector) as (request, rpc):
            for route in ('/decklabctl.py', '/serialctl.py', '/client-downloads.json'):
                with self.subTest(route=route):
                    with self.assertRaises(HTTPError) as removed:
                        request(route)
                    with removed.exception as response:
                        self.assertEqual(response.code, 404)
            listing = request('/api/devices')
            self.assertFalse(listing['registry_degraded'])
            row, = listing['devices']
            self.assertEqual((row['key'], row['serial']), ('fixture-a', serial))
            connection = row['connection_id']
            via_mcp, = rpc('list_devices', compact=True)['devices']
            self.assertEqual(via_mcp['connection_id'], connection)
            self.assertEqual(rpc('list_terminal_sessions', device=serial)['sessions'][0]['sid'], 'serial')
            position = {} if self.start_offset is None else {'offset': self.start_offset}
            os.write(master, b'from PTY\r\n')
            packet = rpc('read_terminal', device=serial, connection_id=connection, wait_seconds=2, **position)
            self.assertEqual(packet['data'], 'from PTY\r\n')
            direct = request('/api/session?' + urlencode(dict(key=row['key'], connection_id=connection, wait=0)))
            self.assertEqual(packet['off'], direct['off'])
            lease = rpc('claim_board', device=serial, ttl=60)['input_owner']
            self.assertEqual(request('/api/input-owner?serial=' + serial)['input_owner']['id'], lease['id'])
            send = dict(key=row['key'], connection_id=connection, sid='serial', data='echo demo\r', client_id='tab-a')
            with self.assertRaises(HTTPError) as rejection:
                request('/api/session-send', send)
            self.assertEqual(rejection.exception.code, 423)
            rejection.exception.close()
            self.assertFalse(select.select([master], [], [], 0)[0])
            self.assertIsNone(rpc('release_board', device=serial)['input_owner'])
            for channel in ('serial', 'adb'):
                receipt = rpc('claim_board', device=serial, channel=channel, ttl=60)
                self.assertNotIn('execution_lease', receipt)
                self.assertEqual(receipt['input_owner']['connection_id'], connection)
                self.assertEqual(receipt['input_owner']['channel'], channel)
            owners = rpc('get_input_owner', device=serial)
            self.assertIsNone(owners['input_owner'])
            self.assertEqual(set(owners['channel_owners']), {'serial', 'adb'})
            self.assertEqual(len(owners['channel_owners']['serial']), 1)
            for kind in ('adb', 'ssh'):
                sibling_ids = []
                for label in ('monitor', 'worker'):
                    params = dict(device=serial, channel=kind, session_name=label)
                    selected = rpc('claim_board', ttl=60, **params)['input_owner']
                    self.assertEqual(selected['session_name'], label)
                    self.assertEqual(rpc('get_input_owner', **params)['input_owner']['id'], selected['id'])
                    sibling_ids.append(selected['id'])
                peers = rpc('get_input_owner', device=serial)['channel_owners'][kind]
                self.assertEqual([o['id'] for o in peers[-2:]], sibling_ids)
                self.assertNotEqual(peers[-2]['generation'], peers[-1]['generation'])
                self.assertIsNone(rpc('release_board', **params)['input_owner'])
                params['session_name'] = 'monitor'
                self.assertEqual(rpc('renew_board', **params)['input_owner']['id'], sibling_ids[0])
                self.assertIsNone(rpc('release_board', **params)['input_owner'])
            with self.assertRaises(HTTPError) as rejection:
                request('/api/session-send', send)
            self.assertEqual(rejection.exception.code, 423)
            rejection.exception.close()
            self.assertFalse(select.select([master], [], [], 0)[0])
            self.assertIsNone(rpc('release_board', device=serial, channel='serial')['input_owner'])
            renewed = rpc('renew_board', device=serial, channel='adb')['input_owner']
            self.assertEqual(renewed['id'], owners['channel_owners']['adb'][0]['id'])
            self.assertTrue(request('/api/session-send', send)['ok'])
            self.assertTrue(select.select([master], [], [], 1)[0])
            self.assertEqual(os.read(master, 1024), send['data'].encode())
            self.assertIsNone(rpc('release_board', device=serial, channel='adb')['input_owner'])
            self.assertEqual(rpc('list_recorded_commands', device=serial)['commands'][0]['command'], 'echo demo')
            target = dict(serial=serial, connection_id=connection, client_id='tab-a')
            proof = request('/api/input-claim', dict(target, scope='board'))['execution_lease']
            document.update(serial=serial, connection_id=connection)
            params = dict(document, client_id='tab-a', execution_lease=proof, request_id=request_id)
            del params['titanx']
            task = request('/api/task-start', params)['task']
            self.assertTrue(select.select([master], [], [], 2)[0])
            self.assertEqual(os.read(master, 4096), b'\r')
            os.write(master, b'root@fixture:~# ')
            self.assertTrue(select.select([master], [], [], 2)[0])
            wire = os.read(master, 4096)
            frame = re.search(rb"__SD_B_' '([0-9a-f]{24})__", wire)[1]
            rc = re.search(rb"__DECKLAB_SERIAL_RC_' '([0-9a-f]{24})__", wire)[1]
            os.write(master, b'__SD_B_' + frame + b'__\r\ndone\r\n__DECKLAB_SERIAL_RC_' + rc +
                     b'__:0\r\n\r\n__SD_E_' + frame + b'__\r\n# ')
            for _ in range(30):
                current = rpc('get_task', request_id=request_id)['task']
                if current['state'] == 'completed':
                    break
                time.sleep(.03)
            self.assertEqual((task['id'], 'completed'), (current['id'], current['state']))
            self.assertEqual(current['result']['serial_receipt']['stdout'], 'done')
            self.assertEqual(request('/api/task-start', params)['task']['id'], task['id'])
            self.assertFalse(select.select([master], [], [], .05)[0])

    def test_mcp_and_web_transfer_on_one_collector(self):
        self._mcp_serial_transfer(False)

    def test_mcp_maintainer_serial_transfer(self):
        self._mcp_serial_transfer(True)

    def _mcp_serial_transfer(self, maintainer):
        import base64
        import select

        # The PTY peer runs Linux board shell commands locally. Adapt just
        # the GNU command forms needed by this peer on a stock macOS host.
        board_env = None
        if sys.platform == 'darwin':
            helpers = tempfile.TemporaryDirectory()
            self.addCleanup(helpers.cleanup)
            board_env = dict(os.environ, PATH=helpers.name + ':/usr/bin:/bin')
            for tool, body in (
                    ('sha256sum', 'exec /usr/bin/shasum -a 256 "$@"'),
                    ('ln', '[ "$#" = 4 ] && [ "$1" = -Tn ] && [ "$2" = -- ] && exec /bin/link "$3" "$4"'),
                    ('wc', '[ "$#" = 1 ] && [ "$1" = -c ] && n=$(/usr/bin/wc -c) && echo "$((n))"')):
                path = Path(helpers.name) / tool
                path.write_text('#!/bin/sh\n' + body + '\n')
                path.chmod(0o700)
        serial, key = 'BOARD-COPY', 'fixture-transfer'
        master, slave = serial_pty()
        self.addCleanup(os.close, master)
        self.addCleanup(os.close, slave)

        @contextmanager
        def collector(root):
            directory = seed_terminal(self, root, serial, key, (master, slave), 'fixture-file')
            with native_process(self, root, directory):
                yield

        def respond():
            # The simulated board only executes the generated transfer helper.
            # No real serial endpoint is opened.
            wire = bytearray()
            while not wire.endswith(b'unset __decklab_transfer __decklab_transfer_nl\r'):
                self.assertTrue(select.select([master], [], [], 3)[0], 'missing serial transfer frame')
                wire.extend(os.read(master, 4096))
                if wire == b'\r':
                    os.write(master, b'\r\nroot@fixture:~# ')
                    wire.clear()
                self.assertLess(len(wire), 65536)
            self.assertTrue(wire.startswith(b"__decklab_transfer=''"))
            output = subprocess.run(['/bin/sh', '-c', wire.replace(b'\r', b'\n').decode()],
                                    env=board_env, check=True, timeout=3, stdout=subprocess.PIPE).stdout
            os.write(master, output + b'root@fixture:~# ')

        def complete(request_id, task):
            for _ in range(60):
                row = request('/api/task?id=' + task['id'])['task']
                if row['state'] not in ('queued', 'running'):
                    break
                time.sleep(.025)
            self.assertEqual(row['state'], 'completed', row.get('error'))
            self.assertEqual(row['outcome'], 'verified')
            current = rpc('get_task', request_id=request_id)['task']
            self.assertEqual((current['id'], current['result']), (row['id'], row['result']))
            return row['result']

        with tempfile.TemporaryDirectory() as board, standalone(collector) as (request, owner):
            rpc = owner
            if maintainer:
                from functools import partial
                grant = request('/api/agent-share', dict(scope='all', role='maintainer'))
                rpc = partial(owner, _bearer=grant['token'])
            row, = request('/api/devices')['devices']
            target = dict(device=serial, connection_id=row['connection_id'])
            content = bytes(range(256)) * 4
            digest = hashlib.sha256(content).hexdigest()
            aid = rpc('create_file_artifact', **target, name='input.bin', size=len(content))['artifact']['id']
            arg = dict(artifact_id=aid, data_b64=base64.b64encode(content).decode(), offset=0)
            rpc('append_artifact', **arg)
            self.assertEqual(request('/api/artifact?id=' + aid)['artifact']['received'], len(content))
            self.assertEqual(rpc('seal_artifact', artifact_id=aid)['artifact']['sha256'], digest)
            dest = Path(board) / '测试数据.bin'
            upload = dict(**target, path=str(dest), artifact_id=aid, request_id=secrets.token_hex(12))
            task = rpc('upload_file', **upload)['task']
            for _ in range(3):
                respond()
            self.assertEqual(complete(upload['request_id'], task)['sha256'], digest)
            self.assertEqual(dest.read_bytes(), content)
            self.assertEqual(rpc('upload_file', **upload)['task']['id'], task['id'])
            self.assertFalse(select.select([master], [], [], .05)[0])
            rid = secrets.token_hex(12)
            task = rpc('download_file', **target, path=str(dest), request_id=rid)['task']
            for _ in range(3):
                respond()
            aid = complete(rid, task)['artifact_id']
            self.assertEqual(rpc('get_artifact', artifact_id=aid)['download_path'],
                             '/api/artifact-download?id=' + aid)
            reply = rpc('read_download_artifact', artifact_id=aid, offset=80, limit=330)
            self.assertEqual((reply['next_offset'], reply['more'], reply['sha256']), (410, True, digest))
            self.assertEqual(base64.b64decode(reply['data_b64']), content[80:410])
            local = secrets.token_hex(32)
            params = dict(artifact_id=aid, token_sha256=hashlib.sha256(local.encode()).hexdigest())
            if maintainer:
                # An owner may not mint a delegated ticket for another actor's download.
                with self.assertRaises(AssertionError):
                    owner('prepare_direct_download', **params)
            with self.assertRaises(AssertionError):
                rpc('prepare_direct_upload', **params)
            direct = rpc('prepare_direct_download', **params)
            self.assertNotIn(local, json.dumps(direct))
            self.assertNotIn('data_b64', direct)
            self.assertEqual((direct['size'], direct['sha256']), (len(content), digest))
            self.assertLessEqual(direct['expires_at'], time.time() + 900)
            self.assertGreater(direct['expires_at'], time.time())
            path = '/api/artifact-download?id=' + aid
            self.assertEqual(direct['download_path'], path)
            token = direct['token_prefix'] + local
            for other in ('/api/devices', '/api/artifact?id=' + aid, path + '&id=' + aid,
                          '/api/artifact-download?id=' + '0' * 24):
                with self.assertRaises(HTTPError) as rejected:
                    request(other, token=token)
                self.assertEqual(rejected.exception.code, 401)
                rejected.exception.close()
            status, headers, chunk = request(path, token=token, byte_range='bytes=80-409')
            self.assertEqual((status, chunk), (206, content[80:410]))
            self.assertEqual(headers['Content-Range'], f'bytes 80-409/{len(content)}')
            status, headers, data = request(path, token=token)
            self.assertEqual((status, data, headers['X-Checksum-SHA256']), (200, content, digest))
            if maintainer:
                request('/api/agent-revoke', {'id':grant['grant']['id']})
            else:
                self.assertTrue(rpc('delete_artifact', artifact_id=aid)['ok'])
            with self.assertRaises(HTTPError) as rejected:
                request(path, token=token)
            self.assertEqual(rejected.exception.code, 401)
            rejected.exception.close()

    def test_mcp_direct_upload_with_proxy_held_grant(self):
        import base64
        import select

        master, slave = serial_pty()
        self.addCleanup(os.close, master)
        self.addCleanup(os.close, slave)
        serial = 'BOARD-UPLOAD'

        @contextmanager
        def collector(root):
            ports = seed_terminal(self, root, serial, 'fixture-upload', (master, slave), 'upload')
            with native_process(self, root, ports):
                yield

        with standalone(collector) as (request, owner):
            row, = request('/api/devices')['devices']
            target = dict(device=serial, connection_id=row['connection_id'])
            grant = request('/api/agent-share', {'scope':'device', 'role':'operator',
                            'serial':serial, 'key':row['key'], 'connection_id':row['connection_id']})

            def proxy(tool, **arguments):
                payload = {'jsonrpc':'2.0', 'id':1, 'method':'tools/call',
                           'params':{'name':tool, 'arguments':arguments}}
                result = request('/mcp', payload, grant['token'])['result']
                self.assertNotIn(grant['token'], json.dumps(result))
                self.assertFalse(result.get('isError'), str(result['content'])[:160])
                return result['structuredContent']

            def authorize(client, artifact):
                local = secrets.token_hex(32)
                result = client('prepare_direct_upload', artifact_id=artifact,
                                token_sha256=hashlib.sha256(local.encode()).hexdigest())
                self.assertNotIn(local, json.dumps(result))
                self.assertEqual(result['artifact_id'], artifact)
                self.assertLessEqual(result['expires_at'], time.time() + 900)
                self.assertGreater(result['expires_at'], time.time())
                return result['token_prefix'] + local

            def refused(path, body, ticket, status):
                with self.assertRaises(HTTPError) as rejected:
                    request(path, body, ticket)
                self.assertEqual(rejected.exception.code, status)
                rejected.exception.close()

            data = bytes(range(256)) * 8368
            staged = proxy('create_file_artifact', **target, name='fixture.bin', size=len(data))
            aid = staged['artifact']['id']
            direct = staged['direct_upload']
            step = direct['chunk_bytes']
            self.assertEqual(step, 1 << 20)
            append, seal = direct['append_path'], direct['seal_path']
            other = owner('create_file_artifact', **target, name='other.bin', size=1)['artifact']['id']
            token = authorize(proxy, aid)
            prepare = '/api/artifact-upload-token'
            challenge = hashlib.sha256(secrets.token_hex(32).encode()).hexdigest()
            with self.assertRaises(HTTPError) as foreign:
                request(prepare, {'id':aid, 'token_sha256':challenge})
            self.assertEqual(foreign.exception.code, 404)
            foreign.exception.close()
            refused(prepare, {'id':other, 'token_sha256':challenge}, grant['token'], 404)
            refused(prepare, {'id':aid, 'token_sha256':'bad'}, grant['token'], 400)
            refused(prepare, {'id':aid, 'token_sha256':challenge}, token, 401)
            refused('/api/devices', None, token, 401)
            refused('/api/artifact-delete', {'id':aid}, token, 401)
            refused(seal, {'id':other}, token, 403)
            refused(seal, {'id':aid, 'prepare_image':True}, token, 403)
            refused(append, {'id':aid, 'offset':0, 'data_b64':'YQ==', 'actor':'web'}, token, 403)
            refused(append, {'id':aid, 'offset':1, 'data_b64':'YQ=='}, token, 409)
            for offset in range(0, len(data), step):
                chunk = data[offset:offset + step]
                body = {'id':aid, 'offset':offset, 'data_b64':base64.b64encode(chunk).decode()}
                receipt = request(append, body, token)['artifact']
                self.assertEqual((receipt['id'], receipt['received']), (aid, offset + len(chunk)))
                if offset == 0:
                    # A caller that lost the append reply checks the original
                    # artifact before proceeding. Rotation retires the old ticket.
                    self.assertEqual(proxy('get_artifact', artifact_id=aid)['artifact']['received'], step)
                    fresh = authorize(proxy, aid)
                    refused(append, body, token, 401)
                    token = fresh
            sealed = request(seal, {'id':aid}, token)['artifact']
            self.assertEqual((sealed['received'], sealed['sha256']), (len(data), hashlib.sha256(data).hexdigest()))
            refused(seal, {'id':aid}, token, 401)
            self.assertEqual(proxy('get_artifact', artifact_id=aid)['artifact']['state'], 'ready')
            refused(prepare, {'id':aid, 'token_sha256':challenge}, grant['token'], 409)
            unused = proxy('create_file_artifact', **target, name='unused.bin', size=1)['artifact']['id']
            discarded = authorize(proxy, unused)
            self.assertTrue(proxy('delete_artifact', artifact_id=unused)['ok'])
            refused(append, {'id':unused, 'offset':0, 'data_b64':'YQ=='}, discarded, 401)
            remaining = proxy('create_file_artifact', **target, name='next.bin', size=1)['artifact']['id']
            token = authorize(proxy, remaining)
            request('/api/agent-revoke', {'id':grant['grant']['id']})
            refused(append, {'id':remaining, 'offset':0, 'data_b64':'YQ=='}, token, 401)
            self.assertEqual(owner('get_artifact', artifact_id=remaining)['artifact']['received'], 0)
            owner_token = authorize(owner, other)
            request(append, {'id':other, 'offset':0, 'data_b64':'YQ=='}, owner_token)
            owner('seal_artifact', artifact_id=other)
            refused(seal, {'id':other}, owner_token, 401)
            self.assertFalse(select.select([master], [], [], .05)[0])

    def test_native_settings_switch_and_legacy_readback(self):
        import select
        master, slave = serial_pty()
        self.addCleanup(os.close, master)
        self.addCleanup(os.close, slave)
        serial, key = 'BOARD-META', 'fixture-uart'

        @contextmanager
        def collector(root):
            directory = seed_terminal(self, root, serial, key, (master, slave), 'fixture-a')
            with native_process(self, root, directory):
                yield
            self.assertEqual(json.loads((root / 'port-aliases.json').read_text())['ports'], {key:'调试 0'})
            with registry(root) as db:
                probe, = db.execute('SELECT document FROM probe_settings WHERE port=?', (key,)).fetchone()
                self.assertEqual(json.loads(probe)['mode'], 'manual')
                row = db.execute('SELECT label FROM boards WHERE serial=?', (serial,)).fetchone()
                self.assertEqual(row[0], 'label-after')

        with standalone(collector) as (request, rpc):
            row, = request('/api/devices')['devices']
            connection = row['connection_id']
            aliases = request('/api/port-aliases')
            request('/api/port-aliases', dict(port=key, alias='调试 0', revision=aliases['revision'],
                                              connection_id=connection))
            self.assertEqual(request('/api/port-history?' + urlencode(dict(alias='调试 0')))['intervals'],
                             request('/api/port-history?port=' + key)['intervals'])
            wiring = rpc('list_control_slots', serial=serial)
            self.assertEqual(wiring, request('/api/control-slots', dict(action='list', serial=serial)))
            self.assertEqual(wiring['boards'][0]['serial'], serial)
            self.assertEqual(wiring['serial_controllers'], [])
            self.assertEqual(wiring['pending_uarts'], [])
            access = rpc('get_workbench_access')
            self.assertTrue(access['workbench_actions']['web_sharing'])
            self.assertNotIn('lan_hosts', access)
            link = rpc('create_web_share_link', device=serial)
            self.assertTrue(link['path'].endswith('#device=' + serial))
            for scope in ('all', 'connection', 'device'):
                fields = {} if scope == 'all' else dict(device=serial)
                if scope == 'connection':
                    fields['connection_id'] = connection
                issued = rpc('create_agent_grant', scope=scope, **fields)
                ident = issued['grant']['id']
                try:
                    grants = rpc('list_agent_grants')['grants']
                    self.assertTrue(any(g['id'] == ident for g in grants))
                    self.assertNotIn(issued['token'], json.dumps(grants))
                    query = dict(jsonrpc='2.0', id=3, method='tools/call',
                                 params=dict(name='get_workbench_access', arguments={}))
                    result = request('/mcp', query, issued['token'])['result']['structuredContent']
                    self.assertEqual(result['grant_scope'], scope)
                    self.assertFalse(result['workbench_actions']['agent_grant_management'])
                finally:
                    rpc('revoke_agent_grant', grant_id=ident)
                with self.assertRaises(HTTPError) as revoked:
                    request('/mcp', query, issued['token'])
                self.assertEqual(revoked.exception.code, 401)
                revoked.exception.close()
            rpc('rename_device', device=serial, connection_id=connection, label='renamed')
            self.assertEqual(request('/api/devices')['devices'][0]['label'], 'renamed')
            rpc('set_probe_settings', device=serial, connection_id=connection, mode='manual')
            self.assertEqual(rpc('get_probe_settings', device=serial, connection_id=connection)['mode'], 'manual')
            before = request('/api/device-preferences')
            self.assertEqual(rpc('get_device_preferences'), before)
            snapshot = [before['configuration'], before['connections'], []]
            revision = hashlib.sha256(json.dumps(snapshot, sort_keys=True, ensure_ascii=False).encode()).hexdigest()
            self.assertEqual(before['revision'], revision)
            patch = dict(version=1, boards={serial:dict(label='label-after')},
                         ports={key:dict(probe=dict(mode='manual'))})
            for action in ('preview', 'save'):
                edit = rpc('change_device_preferences', action=action, configuration=patch,
                           revision=revision) if action == 'preview' else request(
                               '/api/device-preferences', dict(action=action, configuration=patch,
                                                              revision=revision, client_id='tab'))
                self.assertEqual(edit['preview'], action == 'preview')
            self.assertEqual(request('/api/probe-settings?serial=' + serial)['mode'], 'manual')
            reply = rpc('prepare_device_replacement', device=serial, connection_id=connection, confirmed=True)
            self.assertNotEqual(reply['connection_id'], connection)
            with self.assertRaises(HTTPError) as failure:
                request('/api/port-aliases', dict(port=key, alias='different', connection_id=connection,
                                                  revision=request('/api/port-aliases')['revision']))
            self.assertEqual(failure.exception.code, 409)
            failure.exception.close()
            os.write(master, b'board login: ')
            self.assertFalse(select.select([master], [], [], .35)[0])
            rows = rpc('list_devices', compact=False)['devices']
            self.assertTrue(any(dev.get('serial') == serial and dev.get('state') == 'offline' for dev in rows))

    def test_archives_match_legacy_byte_ranges_and_search(self):
        self.maxDiff = None
        serial = 'BOARD-LOG'
        day1, day2 = 'serial-20260101.log', 'serial-20260102.log'
        archive = None

        @contextmanager
        def collector(root):
            directory = root / 'ports'
            directory.mkdir()
            base = root / 'logs'
            nonlocal archive
            archive = base / serial
            archive.mkdir(parents=True)
            (archive / day1).write_text('2026-01-01 23:59:57  sys: 0xaa\n'
                                        '2026-01-01 23:59:58  U-Boot SPL 2024.04\n'
                                        '2026-01-01 23:59:59  U-Boot 2024.04\n')
            (archive / day2).write_text('2026-01-02 00:00:01  [0.10] Linux version 6.6\n'
                                        '2026-01-02 00:00:02  \x1b[32m启动成功\x1b[0m\n'
                                        '2026-01-02 00:00:03  # uname -a\n'
                                        '2026-01-02 00:00:04  # uname -a\n'
                                        '2026-01-02 00:00:05  # token=sample\n'
                                        '2026-01-02 00:01:00  [0.5] Linux version 6.6\n'
                                        '2026-01-02 00:01:01  启动未完成 failed\n'
                                        '2026-01-02 00:01:02  # dmesg\n')
            (archive / ('a'*12 + '-ssh-20260102.log')).write_text(
                '2026-01-02 00:01:05  # uptime\n2026-01-02 00:01:06  Linux version 9\n')
            (archive / 'other.log').symlink_to(archive / day1)
            seed_board(root, serial, 'demo', '/dev/fixture', 'archive-board')
            with native_process(self, root, directory):
                yield

        with standalone(collector) as (request, rpc):
            def check(action, **query):
                if action != 'boot-compare':
                    query.update(serial=serial)
                return request('/api/' + action + '?' + urlencode(query))

            raw1, raw2 = [(archive / name).read_bytes() for name in (day1, day2)]
            split = raw2.index(b'2026-01-02 00:01:00')
            boot = raw1 + raw2[:split]
            listing = check('logs')
            early, late = reversed(listing['boots'])
            first, second = early['id'], late['id']
            self.assertTrue(early['cross_day'])
            for row, name, off, data in ((early, day1, 0, boot), (late, day2, split, raw2[split:])):
                ident = 'boot-' + hashlib.sha256(f'{name}:{off}'.encode()).hexdigest()[:16]
                self.assertEqual((row['id'], row['start_file'], row['start_off'], row['size']),
                                 (ident, name, off, len(data)))
                self.assertEqual(check('boot-log', id=ident)['data'].encode(), data)

            preview = check('boot-log', id=first, view='preview', complete='auto')
            self.assertTrue(preview['complete'])
            self.assertEqual(preview['range'], dict(start=0, end=len(boot), size=len(boot)))
            offset = 0
            lines = boot.splitlines(keepends=True)
            self.assertEqual(len(preview['lines']), len(lines))
            for row, content in zip(preview['lines'], lines):
                self.assertEqual(row['archive_off'], offset)
                self.assertEqual(row['text'], content.decode().rstrip().replace('\x1b[32m', '').replace('\x1b[0m', ''))
                offset += len(content)
            seek = check('boot-log', id=first, view='preview', seek='150')
            self.assertEqual(seek['range']['start'], boot.rfind(b'\n', 0, 150) + 1)
            tail = check('boot-log', id=first, view='preview', tail='1')
            self.assertEqual((tail['file'], tail['range']['end'], tail['current']), (day2, len(boot), False))
            self.assertEqual(check('log', file=day2, view='preview', off='32')['range']['start'], 32)
            self.assertEqual(check('log', file=day2, view='lines', off='122')['focus'],
                             raw2.rfind(b'\n', 0, 122) + 1)
            self.assertEqual(check('log', file=day2, full='1')['data'].encode(), raw2)
            history = check('commands', view='history')['commands']
            self.assertEqual([(r['command'], r['repeat_count']) for r in history],
                             [('uptime', 1), ('dmesg', 1), ('uname -a', 2)])
            frequent = check('commands', view='frequent')['commands']
            self.assertEqual({r['command']:r['use_count'] for r in frequent},
                             {'uptime':1, 'dmesg':1, 'uname -a':2})
            page = check('boot-search', q='启动', limit='1')
            self.assertTrue(page['more'])
            self.assertEqual([hit['id'] for hit in page['results']], [second])
            older = check('boot-search', q='启动', limit='1', offset='1', anchor_file=page['anchor']['file'],
                          anchor_off=str(page['anchor']['file_off']))
            self.assertFalse(older['more'])
            self.assertEqual([hit['id'] for hit in older['results']], [first])
            bounded = check('boot-search', q='LINUX', since='2026-01-02T00:00:05', count='1')
            self.assertEqual(bounded['total'], 1)
            comparison = check('boot-compare', left_key='archive-board', left_serial=serial, left_id=first,
                               right_key='archive-board', right_serial=serial, right_id=second)
            self.assertEqual([comparison[side]['boot']['id'] for side in ('left', 'right')], [first, second])
            self.assertFalse(comparison['truncated'])
            with (archive / day2).open('a') as out:
                out.write('2026-01-02 00:02:00  Linux version 6.7')
                out.flush()
                self.assertEqual(len(check('logs')['boots']), 2)
                out.write('\n')
            self.assertEqual(len(check('logs')['boots']), 3)
            request('/api/log-alias', dict(serial=serial, kind='boot', name=first, alias='cold boot'))
            self.assertEqual(request('/api/logs?serial=' + serial)['boots'][-1]['alias'], 'cold boot')
            with self.assertRaises(HTTPError) as rejection:
                request('/api/log?file=other.log&serial=' + serial)
            self.assertEqual(rejection.exception.code, 404)
            rejection.exception.close()

    @unittest.skipUnless(os.environ.get('DECKLAB_TEST_FLASH_EXECUTOR'), 'requires host-only preparation helper')
    def test_image_workspaces_share_original_ids_and_tables(self):
        src = None
        default, alternative = 'partition_universal.json', 'partition_alternate.json'

        @contextmanager
        def collector(root):
            nonlocal src
            ports = root / 'empty-ports'
            ports.mkdir()
            src = root / 'example'
            src.mkdir()
            (src / 'fastboot.yaml').write_text("version: 1.0\nsupport: [k3]\nactions:\n - multi_flash:\n     relate_partition: ['partition_{size1}.json']\n")
            (src / 'rootfs.ext4').write_bytes(b'filesystem fixture')
            (src / 'note.txt').write_text('version 1')
            (src / 'README').write_text('镜像说明\n', encoding='utf-8')
            (src / 'blob').write_bytes(b'data\0block')
            for name, offset in [(default, '1M'), (alternative, '2M')]:
                (src / name).write_text(json.dumps(dict(format='gpt', partitions=[
                    dict(name='rootfs', offset=offset, size='-', image='rootfs.ext4')])))
            wrapper = root / 'offline'
            executor = os.environ['DECKLAB_TEST_FLASH_EXECUTOR']
            wrapper.write_text("#!/usr/bin/python3\nimport os, sys\n"
                               "if sys.argv[1] not in ('prepare-directory', 'prepare-image'): sys.exit(2)\n"
                               f"os.execv({executor!r}, [{executor!r}, *sys.argv[1:]])\n")
            wrapper.chmod(0o700)
            with native_process(self, root, ports, '--flash-executor', wrapper):
                yield

        with standalone(collector) as (request, rpc):
            def wait(row):
                for _ in range(100):
                    receipt = request('/api/task?id=' + row['id'])['task']
                    if receipt['state'] not in ('queued', 'running'):
                        break
                    time.sleep(.04)
                self.assertEqual(receipt['state'], 'completed', receipt.get('error'))
                return receipt['result']

            directory = rpc('list_controller_image_sources', directory=str(src.parent))
            self.assertIn(str(src), {v['path'] for v in directory['directories']})
            rid = secrets.token_hex(12)
            task = rpc('import_controller_image', path=str(src), request_id=rid)['task']
            imported = wait(task)
            info = wait(imported['preparation_task'])['preparation']
            self.assertEqual(info['layout_version'], 2)
            self.assertNotIn('root_path', info)
            self.assertEqual(request('/api/image-workspace', dict(action='import-status',
                              path=str(src), request_id=rid))['task']['id'], task['id'])
            file = imported['artifact']['id']
            listing = rpc('list_image_workspace', artifact_id=file)
            old = [dict(name=p.name, size=p.stat().st_size, modified_ns=p.stat().st_mtime_ns)
                   for p in sorted(src.iterdir())]
            self.assertEqual(listing['revision'], hashlib.sha256(json.dumps(old, sort_keys=True).encode()).hexdigest())
            args = dict(artifact_id=file, revision=listing['revision'])
            original = (src / default).read_text()
            self.assertEqual(rpc('read_image_workspace_text', **args, path=default)['text'], original)
            self.assertEqual(rpc('read_image_workspace_text', **args, path='README')['text'], '镜像说明\n')
            with self.assertRaisesRegex(AssertionError, 'UTF-8'):
                rpc('read_image_workspace_text', **args, path='blob')
            read = dict(id=file, revision=args['revision'], action='read')
            self.assertEqual(request('/api/image-workspace', dict(**read, path='README'))['text'], '镜像说明\n')
            with self.assertRaises(HTTPError) as blocked:
                request('/api/image-workspace', dict(**read, path='blob'))
            self.assertEqual(blocked.exception.code, 415)
            changed = rpc('select_image_partition_table', **args, source_artifact_id=file,
                          table=alternative, destination=default, request_id=secrets.token_hex(12))
            fork = wait(changed['task'])
            self.assertEqual(wait(fork['preparation_task'])['preparation']['table_choice']['original_id'], file)
            self.assertEqual((src / default).read_text(), original)
            self.assertEqual(request('/api/image-workspace', dict(id=fork['artifact']['id'],
                              action='read', path=default))['text'], (src / alternative).read_text())
            staged = rpc('stage_image_workspace_file', name='note.txt', size=3)['artifact']['id']
            request('/api/artifact-append', dict(id=staged, offset=0, data_b64='bmV3'))
            rpc('seal_artifact', artifact_id=staged)
            update = dict(**args, action='replace', path='note.txt', replacement_id=staged,
                          request_id=secrets.token_hex(12))
            edited = rpc('edit_image_workspace', **update)['task']
            check = wait(edited)
            wait(check['preparation_task'])
            self.assertEqual((src / 'note.txt').read_text(), 'new')
            same = {k: v for k, v in update.items() if k != 'artifact_id'}
            self.assertEqual(request('/api/image-workspace', dict(id=file, lookup_only=True,
                                     **same))['task']['id'], edited['id'])

            # The same archive is available to Web and MCP without a second
            # copy. A RAM-only request must not launch workspace preparation.
            path = src.parent / 'original.tar.gz'
            with tarfile.open(path, 'w:gz') as archive:
                for member in src.iterdir():
                    archive.add(member, arcname=member.name)
            digest = hashlib.sha256(path.read_bytes()).hexdigest()
            prepared = src.parent / 'flashing' / 'images' / digest / f'prepared-{digest}.json'
            for ram in (True, False):
                rid = secrets.token_hex(12)
                args = dict(path=str(path), request_id=rid, archive_only=ram)
                task = rpc('import_controller_image', **args)['task']
                result = wait(task)
                self.assertEqual(request('/api/image-workspace', dict(action='import-status',
                                 **args))['task']['id'], task['id'])
                artifact = result['artifact']
                self.assertEqual(artifact['sha256'], digest)
                self.assertNotIn(str(path), json.dumps(result))
                prefix = src.parent / 'transfers' / artifact['id']
                for suffix in ('.part', '.bin'):
                    self.assertFalse(prefix.with_suffix(suffix).exists())
                if ram:
                    self.assertIsNone(result['preparation_task'])
                    self.assertFalse(prepared.exists())
                    continue
                self.assertEqual(wait(result['preparation_task'])['preparation']['layout_version'], 2)
                self.assertEqual(json.loads(prepared.read_text())['source_path'], str(path))
                cached = rpc('prepare_cached_image', artifact_id=artifact['id'],
                             request_id=secrets.token_hex(12))
                self.assertEqual(wait(cached['task'])['preparation']['layout_version'], 2)
            self.assertEqual(hashlib.sha256(path.read_bytes()).hexdigest(), digest)

    @contextmanager
    def wired_station(self, *, usb_only=False):
        from http.server import BaseHTTPRequestHandler, HTTPServer

        serial, key = 'BOARD-ACTION', 'fixture-uart'
        entity = 'button.fixture_board_0_reset'
        download = 'button.fixture_board_0_fastboot_mode'
        base = None
        if not usb_only:
            master, slave = serial_pty()
            self.addCleanup(os.close, master)
            self.addCleanup(os.close, slave)
        presses = []
        secret = secrets.token_hex(16)

        class Controller(BaseHTTPRequestHandler):
            def log_message(self, *args):
                pass

            def do_GET(self):
                if self.headers.get('Authorization') != 'Bearer ' + secret or self.path not in ('/api/states/' + entity, '/api/states/' + download):
                    self.send_error(404)
                    return
                self.send_response(200)
                self.end_headers()
                self.wfile.write(json.dumps(dict(entity_id=self.path.split('/')[-1], state='idle')).encode())

            def do_POST(self):
                presses.append((self.path, json.loads(self.rfile.read(int(self.headers['Content-Length'])))))
                if presses[-1][1]['entity_id'] == download:
                    (base / 'pressed').touch()
                self.send_response(200)
                self.end_headers()
                self.wfile.write(b'[]')

        srv = HTTPServer(('127.0.0.1', 0), Controller)
        self.addCleanup(srv.server_close)
        thread = threading.Thread(target=srv.serve_forever, daemon=True)
        thread.start()
        self.addCleanup(thread.join, 4)
        self.addCleanup(srv.shutdown)
        origin = 'http://127.0.0.1:%d' % srv.server_port
        slot = dict(serial=serial, name='控制器 🚀', area='台架', allow_agent=False, entities={'reset': entity, 'enter-download': download})
        doc = dict(home_assistant={origin:dict(slots={'station/0':slot}, secret_token=secret)})

        @contextmanager
        def collector(root):
            if usb_only:
                directory = root / 'ports'
                directory.mkdir()
                seed_board(root, serial, key, '/dev/fixture', 'fixture-action')
                (root / 'usb-only').touch()
            else:
                directory = seed_terminal(self, root, serial, key, (master, slave), 'fixture-action')
            path = root / 'web-settings.json'
            settings = json.loads(path.read_text())
            settings['documents']['hardware'] = doc
            # A Web configuration saved by an earlier station includes both
            # paths even when the user kept the packaged defaults.
            settings['environment'].update(FLASH_EXECUTOR='', FLASH_LOADERS='')
            path.write_text(json.dumps(settings))
            nonlocal base
            base = root
            executor = root / 'fake-usb'
            executor.write_text('#!' + sys.executable + '\n' + """
import json
from pathlib import Path
import sys
root = Path(__file__).parent
if sys.argv[1] == '--capabilities':
    print('{}')
    sys.exit()
assert sys.argv[2] == '--request'
q = json.loads(Path(sys.argv[3]).read_text())
if sys.argv[1] == 'stream-flash':
    assert q['source_url'] == 'https://images.example.test/k3/test.tar'
    assert q['reset_after'] is False and q['system_storage'] == 'nvme:0'
    with (root / 'streams').open('a') as f:
        f.write('1')
    result = dict(ok=True, write_result='completed', system_disk='nvme:0', verify_result='archive-sha256')
    print(json.dumps(dict(event='result', result=result)))
    sys.exit()
if sys.argv[1] == 'snapshot-nor':
    import hashlib
    task = q['task_id']
    path = Path(q['workspace']) / ('nor-' + task + '-' + task + '-before.bin')
    raw = bytes(8 << 20)
    path.write_bytes(raw)
    offset, parts = 0, []
    for name, size in zip(('bootinfo','fsbl','env','esos','opensbi','uboot'), (128,512,64,1024,384,4096)):
        size *= 1024
        parts.append(dict(name=name, offset=offset, size=size, sha256=hashlib.sha256(raw[offset:offset+size]).hexdigest()))
        offset += size
    target = dict(id='active', capacity_source='spacemit-ram-v1', size=len(raw), verify=True, partitions=parts)
    snapshot = dict(path=str(path), layout_digest='b'*64, partitions=parts, size=len(raw), sha256=hashlib.sha256(raw).hexdigest())
    print(json.dumps(dict(event='result', result=dict(ok=True, snapshot=snapshot, inspection=dict(layout_digest='b'*64, storages=[target])))))
    sys.exit()
if sys.argv[1] == 'nor-read-profile':
    print(json.dumps(dict(event='result', result=q['profile'])))
    sys.exit()
if sys.argv[1] == 'prepare-image':
    import hashlib
    file = q['artifact']
    assert hashlib.sha256(Path(file['path']).read_bytes()).hexdigest() == file['sha256']
    report = Path(q['workspace']) / ('prepared-' + file['sha256'] + '.json')
    report.write_text(json.dumps(dict(artifact_sha256=file['sha256'], files=[file])))
    print(json.dumps(dict(event='result',result=dict(receipt_path=str(report)))))
    sys.exit()
if sys.argv[1] == 'image-plan':
    assert q['mode'] == 'full' and q['verify'] in ('none', 'required')
    print(json.dumps(dict(event='result',result=dict(plan=dict(mode='full',artifact=q['artifact'],verify=q['verify'])))))
    sys.exit()
if sys.argv[1] == 'check-plan':
    with (root / 'previews').open('a') as record:
        record.write('1')
    plan = q['plan']
    plan.update(ready=True, layout_digest='b'*64, write_layout=False,
                writes=[dict(kind='disk', storage='nvme:0', size=6, path=q['artifact']['path'],sha256=q['artifact']['sha256'])])
    print(json.dumps(dict(event='result', result=dict(plan=plan, requires_prepare=False))))
    sys.exit()
if sys.argv[1] == 'execute':
    import time
    assert q['board_serial'] == 'BOARD-ACTION' and q['task_id'] == q['attempt_id']
    assert q['plan']['ready'] and q['plan']['writes'][0]['storage'] == 'nvme:0'
    with (root / 'executions').open('a') as record:
        record.write('1')
    print(json.dumps(dict(event='progress',phase='writing',done=6,total=6)),flush=True)
    for _ in range(400):
        if not (root / 'hold-write').exists():
            break
        time.sleep(.025)
    verified = 'not-requested'
    if q['plan']['verify'] == 'required':
        print(json.dumps(dict(event='progress',phase='verifying',done=1,total=6)),flush=True)
        signal = Path(sys.argv[3]+'.skip-verification')
        if (root / 'ask-stop').exists():
            for _ in range(300):
                if signal.exists():
                    break
                time.sleep(.02)
        verified = 'skipped' if signal.exists() else 'verified'
    print(json.dumps(dict(event='result', result=dict(ok=True, write_result='completed', written_bytes=6,
                                                       verify_result=verified, boot_result='not-requested'))))
    sys.exit()
if sys.argv[1] == 'boot-priority':
    assert q['boot_priority'] == {'expected':'SSD', 'value':'MMC'}
    with (root / 'changes').open('a') as record:
        record.write('1')
    print(json.dumps(dict(event='result', result=dict(ok=True, value='MMC', changed=True,
                      priority_source='eeprom:MMC', verify_result='verified', effective='next-boot'))))
    sys.exit()
if sys.argv[1] == 'storage-inventory':
    assert q['board_serial'] == 'BOARD-ACTION' and q['mode'] == 'partitions'
    with (root / 'inventories').open('a') as record:
        record.write('1')
    storage = dict(id='nvme:0', size=64 << 30, sector_size=512, partitions=[], capacity_verified=True)
    print(json.dumps(dict(event='result', result=dict(ok=True, storages=[storage], priority_source='eeprom:SSD',
                      default_storage='nvme:0', boot_priority_editable=True))))
    sys.exit()
assert sys.argv[1] == 'discover'
devices = []
usb_only = (root / 'usb-only').exists()
pressed = (root / 'pressed').exists()
if usb_only or pressed:
    dev = dict(device=dict(port_path=[1,2,3], vendor_id=0x361c, product_id=0x1001, usb_address=11 if pressed else 10),
               mode='loader', usb_link_speed=3)
    if q.get('probe'):
        if not usb_only:
            (root / 'echo').write_text(q['link_token'])
        sn = 'BOARD-ACTION'
        dev.update(identity={'serialno':sn,'eeprom-serial':sn,'version-bootloader':'U-Boot 2025'},
                   serial=sn, serial_source='eeprom', strong_serial=True, supported=True,
                   link_sent=not usb_only and not (root / 'inventories').exists(),
                   inspection=dict(storages=[dict(verify=True)]),
                   profile=dict(id='auto-spacemit-gpt-v1', chip_family='k3', ram_loader_protocol='spacemit-ram-v1', storages=[
                       dict(id='active', layout_source='spacemit-gpt', size_getvar='__decklab_gpt_capacity')]))
    devices.append(dev)
print(json.dumps(dict(event='result', result=dict(devices=devices))))
""")
            executor.chmod(0o700)

            def console():
                while not stopped.wait(.005):
                    echo = root / 'echo'
                    if echo.exists() and (nonce := echo.read_text()):
                        os.write(master, ('decklab-link-' + nonce + '\nU-Boot 2025.01\n').encode())
                        return

            stopped = threading.Event()
            reader = threading.Thread(target=console, daemon=True)
            with native_process(self, root, directory, '--bundled-flash-executor', executor):
                if usb_only:
                    yield
                    return
                reader.start()
                try:
                    yield
                finally:
                    stopped.set()
                    reader.join(2)

        with standalone(collector) as (request, rpc):
            device, = request('/api/devices')['devices']
            wiring = request('/api/hardware?serial=' + serial)['wiring']
            binding = json.dumps([origin, 'station/0', slot], sort_keys=True).encode()
            self.assertEqual(wiring, dict(name=slot['name'], number=0, revision=hashlib.sha256(binding).hexdigest()))
            yield request, rpc, serial, device, wiring, presses, entity, download, base

    def test_mcp_tasks_storage_selection(self):
        # All USB, UART and control endpoints are the fixture's local scripts.
        with self.wired_station() as (request, rpc, serial, device, wiring, presses, _, _, base):
            target = rpc('reboot_to_bootrom', device=serial, request_id=secrets.token_hex(12),
                         wait_seconds=6)['flash_target']
            caps = rpc('flash_capabilities', target=target)
            args = dict(target=target, binding_revision=caps['binding_revision'], request_id=secrets.token_hex(12),
                        temporary_snapshot=True, read_system=False)
            creation = dict(name='read_device_storage', arguments=args)
            created = task_rpc(request, 'tools/call', form=True, **creation)
            self.assertEqual(created['resultType'], 'task', created)
            task_id = created['taskId']

            def query(method='tasks/get', **params):
                return task_rpc(request, method, form=True, taskId=task_id, **params)

            def observe(status, phase=''):
                for _ in range(150):
                    state = query()
                    if state['status'] == status and phase in state.get('statusMessage', ''):
                        return state
                    if state['status'] in ('completed', 'failed', 'cancelled'):
                        break
                    time.sleep(.04)
                self.fail((status, phase, state['status'], state.get('statusMessage')))

            prompt = observe('input_required')
            key, = prompt['inputRequests']
            self.assertEqual(prompt['inputRequests'][key]['method'], 'elicitation/create')
            receipt = rpc('get_task', request_id=args['request_id'])['task']
            workspace = receipt['id']
            image = rpc('create_flash_artifact', target=target, task_id=workspace,
                        name='prepared.img', size=6)['artifact']['id']
            request('/api/artifact-append', dict(id=image, offset=0, data_b64='YWJjZGVm'))
            rpc('seal_artifact', artifact_id=image)
            plan = rpc('preview_flash_selection', target=target, task_id=workspace,
                       layout_digest=receipt['flash']['nor_before']['layout_digest'], artifact_id=image,
                       selections=[], mode='full', verify='required')['plan']
            self.assertIn(key, observe('input_required')['inputRequests'])
            self.assertFalse((base / 'executions').exists())
            answer = {key: dict(action='accept', content=dict(plan_id=plan['plan_id'], approved=True))}
            marker = base / 'hold-write'
            marker.touch()
            try:
                for _ in range(2):
                    self.assertEqual(query('tasks/update', inputResponses=answer)['resultType'], 'complete')
                progress = observe('working', '写入')
                self.assertNotIn('result', progress)
                refused = query('tasks/cancel', expected_error=-32603)
                self.assertEqual(refused['data']['code'], 'unsafe-task-cancel')
                self.assertEqual(query()['status'], 'working')
                with self.assertRaises(HTTPError) as denied:
                    request('/api/task-start', dict(kind='hardware-reset', serial=serial,
                            connection_id=device['connection_id'], request_id=secrets.token_hex(12),
                            wiring_revision=wiring['revision']))
                with denied.exception as response:
                    self.assertEqual(response.code, 423)
                self.assertEqual(len(presses), 1)
            finally:
                marker.unlink()
            final = observe('completed')['result']
            self.assertFalse(final.get('isError'), final)
            self.assertEqual(final['structuredContent']['task']['id'], workspace)
            original = rpc('get_task', task_id=workspace)['task']
            self.assertEqual(original['result']['plan_digest'], plan['digest'])
            self.assertEqual(original['result']['verify_result'], 'verified')
            self.assertEqual(task_rpc(request, 'tools/call', form=True, **creation)['taskId'], task_id)
            self.assertEqual((base / 'executions').read_text(), '1')

            # A fresh workspace must not accept the previous plan's answer.
            args['request_id'] = secrets.token_hex(12)
            task_id = task_rpc(request, 'tools/call', form=True, **creation)['taskId']
            new_key, = observe('input_required')['inputRequests']
            self.assertNotEqual(key, new_key)
            query('tasks/update', inputResponses=answer)
            self.assertIn(new_key, observe('input_required')['inputRequests'])
            query('tasks/update', inputResponses={new_key: dict(action='decline')})
            observe('cancelled')
            self.assertEqual((base / 'executions').read_text(), '1')

    def test_serial_meter_via_web_and_mcp(self):
        import select

        board, meter = serial_pty(), serial_pty()
        for pair in (board, meter):
            for fd in pair:
                self.addCleanup(os.close, fd)
        serial, key = 'BOARD-METER', 'fixture-board'
        profile = (ROOT / 'examples/serial-drivers/meter.json').read_text()
        port = os.ttyname(meter[1])

        @contextmanager
        def collector(root):
            directory = seed_terminal(self, root, serial, key, board, 'fixture-meter')
            path = root / 'web-settings.json'
            settings = json.loads(path.read_text())
            binding = dict(profile=json.loads(profile), serial=serial, port=port,
                           slot=3, unit=1, enabled=True, allow_agent=True)
            settings['documents']['hardware'] = dict(serial_drivers=[binding])
            path.write_text(json.dumps(settings))
            with native_process(self, root, directory):
                yield

        with standalone(collector) as (request, rpc):
            token = request('/api/agent-share', dict(scope='device', role='operator', serial=serial))['token']
            observer = request('/api/agent-share', dict(scope='device', role='observer', serial=serial))['token']
            board_row, = rpc('list_devices', _bearer=token)['devices']
            pin = dict(device=serial, connection_id=board_row['connection_id'])
            sample = dict(profile_json=profile, slot=3, unit=1, action_id='read-voltage', reply_hex=b'3.300\n'.hex())
            simulated = request('/api/plugins/serial-preview', sample)
            self.assertTrue(simulated['matched'])
            self.assertEqual(simulated['reading'], dict(value='3.300', unit='V'))
            with self.assertRaises(HTTPError) as denied:
                request('/api/plugins/serial-preview', sample, token)
            self.assertEqual(denied.exception.code, 403)
            self.assertNotIn('serial_drivers', rpc('hardware_actions', _bearer=observer, **pin))
            hardware = rpc('hardware_actions', _bearer=token, **pin)
            driver, = hardware['serial_drivers']
            self.assertEqual(driver['actions'][0]['id'], sample['action_id'])
            self.assertNotIn(port, json.dumps(hardware))
            self.assertNotIn('MEAS:', json.dumps(hardware))
            payload = dict(pin, kind='hardware-driver', driver_action=sample['action_id'],
                           wiring_revision=driver['revision'], request_id=secrets.token_hex(12))
            for change in [dict(wiring_revision='0' * 64), dict(driver_action='reset'), dict(send_hex='00'),
                           dict(connection_id='stale'), dict(request_id='')]:
                with self.assertRaises(AssertionError):
                    rpc('start_task', _bearer=token, **dict(payload, **change))
            self.assert_no_new_tasks(request('/api/tasks')['tasks'])
            self.assertFalse(select.select([meter[0]], [], [], 0)[0])
            issued = rpc('start_task', _bearer=token, **payload)['task']
            self.assertTrue(select.select([meter[0]], [], [], 3)[0])
            self.assertEqual(os.read(meter[0], 1024), b'MEAS:VOLT:DC?\n')
            os.write(meter[0], b'3.300\n')
            task = rpc('get_task', _bearer=token, device=serial, request_id=payload['request_id'],
                       compact=True, until='terminal', wait_seconds=6)
            self.assertEqual((task['id'], task['state'], task['outcome']), (issued['id'], 'completed', 'acknowledged'))
            self.assertEqual(task['result']['reading'], simulated['reading'])
            original = rpc('get_task', _bearer=token, device=serial, task_id=issued['id'], compact=False)['task']
            self.assertEqual(original['result']['reading'], task['result']['reading'])
            lookup = '/api/task?request_id=' + payload['request_id']
            self.assertEqual(request(lookup, token=token)['task']['id'], issued['id'])
            control = task['result']['control']
            self.assertEqual((control['driver'], control['driver_action']), (driver['id'], sample['action_id']))
            self.assertEqual(rpc('start_task', _bearer=token, **payload)['task']['id'], issued['id'])
            self.assertFalse(select.select([meter[0]], [], [], 0.1)[0])

            # The command can already have reached the instrument when a
            # client cancels. No reading or automatic resend is justified.
            payload['request_id'] = secrets.token_hex(12)
            pending = rpc('start_task', _bearer=token, **payload)['task']
            self.assertTrue(select.select([meter[0]], [], [], 3)[0])
            self.assertEqual(os.read(meter[0], 1024), b'MEAS:VOLT:DC?\n')
            rpc('cancel_task', _bearer=token, device=serial, task_id=pending['id'])
            stopped = rpc('get_task', _bearer=token, device=serial, request_id=payload['request_id'],
                          compact=True, until='terminal', wait_seconds=6)
            self.assertEqual((stopped['id'], stopped['state'], stopped['outcome']), (pending['id'], 'cancelled', 'unknown'))
            self.assertNotIn('reading', stopped.get('result', {}))
            self.assertFalse(select.select([meter[0]], [], [], 0)[0])

    def test_native_board_control_on_reviewed_wiring(self):
        with self.wired_station() as (request, rpc, serial, device, wiring, presses, entity, download, base):
            payload = dict(kind='hardware-reset', connection_id=device['connection_id'],
                           request_id=secrets.token_hex(12), device=serial, wiring_revision=wiring['revision'])
            issued = rpc('start_task', **payload)['task']
            for _ in range(80):
                task = request('/api/task?id=' + issued['id'])['task']
                if task['state'] in ('completed','failed','cancelled'):
                    break
                time.sleep(.05)
            self.assertEqual((task['state'], task['outcome']), ('completed','acknowledged'))
            self.assertEqual(rpc('start_task', **payload)['task']['id'], issued['id'])
            self.assertEqual(presses, [('/api/services/button/press', dict(entity_id=entity))])
            args = dict(device=serial, request_id=secrets.token_hex(12), wait_seconds=6)
            result = rpc('reboot_to_bootrom', **args)
            self.assertTrue(result['ok'], result)
            self.assertEqual(result['flash_target']['serial'], serial)
            task = request('/api/task?id=' + result['task_id'])['task']
            self.assertEqual(task['result']['flash_target'], result['flash_target'])
            self.assertEqual(rpc('reboot_to_bootrom', **args)['task_id'], result['task_id'])
            self.assertEqual(rpc('get_board_stage', device=serial)['stage'], 'uboot-download')
            target = result['flash_target']
            caps = rpc('flash_capabilities', target=target)
            self.assertTrue(caps['storage_inventory_supported'])
            inspection = dict(target=target, request_id=secrets.token_hex(12), binding_revision=caps['binding_revision'])
            inventory = rpc('inspect_flash_disks', **inspection)['task']
            for _ in range(80):
                status = request('/api/task?id=' + inventory['id'])['task']
                if status['state'] in ('completed','failed','cancelled'):
                    break
                time.sleep(.05)
            self.assertEqual(status['state'], 'completed', status.get('error'))
            self.assertEqual(status['flash']['storage_inventory']['storages'][0]['size'], 64 << 30)
            self.assertEqual(rpc('inspect_flash_disks', **inspection)['task']['id'], inventory['id'])
            self.assertEqual(rpc('get_task', task_id=inventory['id'])['task'], status)
            self.assertEqual((base / 'inventories').read_text(), '1')
            priority = dict(target=target, task_id=status['id'], expected='SSD', value='MMC',
                            request_id=secrets.token_hex(12))
            accepted = rpc('set_boot_priority', **priority)
            self.assertEqual(accepted['change']['request_id'], priority['request_id'])
            for _ in range(80):
                result = request('/api/task?id=' + accepted['task']['id'])['task']
                if result['state'] in ('completed','failed','cancelled'):
                    break
                time.sleep(.05)
            self.assertEqual((result['state'], result['outcome']), ('completed','verified'))
            self.assertEqual(rpc('set_boot_priority', **priority)['task']['id'], result['id'])
            self.assertEqual((base / 'changes').read_text(), '1')
            image = rpc('create_flash_artifact',target=target,name='fixture.img',size=6)['artifact']['id']
            request('/api/artifact-append',dict(id=image,offset=0,data_b64='YWJjZGVm'))
            rpc('seal_artifact',artifact_id=image)
            prepare_id = secrets.token_hex(12)
            prep = rpc('prepare_cached_image', artifact_id=image, request_id=prepare_id)['task']
            for _ in range(80):
                done = request('/api/task?id=' + prep['id'])['task']
                if done['state'] not in ('queued', 'running'):
                    break
                time.sleep(.05)
            self.assertEqual(done['state'], 'completed', done.get('error'))
            self.assertEqual(done['targets'][0]['connection_id'], 'image-prepare:' + image)
            self.assertNotIn('path', done['result']['artifact'])
            self.assertEqual(request('/api/image-prepare', dict(id=image, request_id=prepare_id))['task']['id'],
                             prep['id'])
            def preview_full(**options):
                preview = dict(target=target, request_id=secrets.token_hex(12), artifact_id=image,
                               mode='full', binding_revision=caps['binding_revision'], **options)
                planned = rpc('preview_flash', **preview)['task']
                for _ in range(80):
                    receipt = request('/api/task?id=' + planned['id'])['task']
                    if receipt['state'] in ('completed', 'failed', 'cancelled'):
                        break
                    time.sleep(.05)
                self.assertEqual(receipt['state'], 'completed', receipt.get('error'))
                plan = receipt['result']['plan']
                self.assertEqual(plan['target_generation'], target['target_generation'])
                self.assertNotIn('path', plan['writes'][0])
                self.assertEqual(rpc('preview_flash', **preview)['task']['id'], planned['id'])
                return plan

            def run_plan(plan, expected):
                skip = expected == 'skipped'
                execute = dict(target=target,plan_id=plan['plan_id'],binding_revision=plan['binding_revision'],
                               request_id=secrets.token_hex(12))
                if skip:
                    (base / 'ask-stop').touch()
                started = rpc('start_flash',**execute)['task']
                signalled = False
                for _ in range(100):
                    job = request('/api/task?id=' + started['id'])['task']
                    if job['state'] in ('completed','failed','cancelled'):
                        break
                    if skip and not signalled and job['progress'].get('phase') == 'verifying':
                        stop = rpc('skip_flash_verification',target=target,task_id=job['id'],confirm_skip=True)
                        self.assertTrue(stop['task']['flash']['verify_skip_requested'])
                        signalled = True
                    time.sleep(.05)
                self.assertEqual(job['state'],'completed',job.get('error'))
                self.assertEqual(job['result']['plan_digest'],plan['digest'])
                self.assertEqual(job['result']['verify_result'], expected)
                if expected == 'not-requested':
                    self.assertEqual(job['outcome'], 'acknowledged')
                self.assertEqual(rpc('start_flash',**execute)['task']['id'],job['id'])

            default = preview_full()
            self.assertEqual(default['verify'], 'none')
            run_plan(default, 'not-requested')
            checked = preview_full(verify='required')
            self.assertEqual(checked['verify'], 'required')
            run_plan(checked, 'verified')
            run_plan(checked, 'skipped')
            self.assertEqual((base / 'previews').read_text(), '11')
            self.assertEqual((base / 'executions').read_text(),'111')
            self.assertFalse(list((base/'flashing'/'requests').glob('*.skip-verification')))
            (base / 'ask-stop').unlink()
            inspect = dict(target=target, binding_revision=caps['binding_revision'], request_id=secrets.token_hex(12),
                           temporary_snapshot=True, read_system=False)
            workspace = rpc('read_device_storage', **inspect)['task']['id']
            for _ in range(100):
                active = request('/api/task?id=' + workspace)['task']
                if active['progress'].get('phase') == 'awaiting-selection' or active['state'] == 'failed':
                    break
                time.sleep(.05)
            self.assertEqual(active['progress'].get('phase'), 'awaiting-selection', active.get('error'))
            before = active['flash']['nor_before']
            self.assertEqual(before['artifact']['size'], 8 << 20)
            self.assertEqual(rpc('read_device_storage', **inspect)['task']['id'],workspace)
            prepared = rpc('create_flash_artifact', target=target, task_id=workspace, name='prepared.img', size=6)['artifact']['id']
            request('/api/artifact-append',dict(id=prepared, offset=0, data_b64='YWJjZGVm'))
            rpc('seal_artifact',artifact_id=prepared)
            selection = dict(target=target, task_id=workspace, layout_digest=before['layout_digest'])
            selected = rpc('preview_flash_selection', **selection, artifact_id=prepared, selections=[],
                           mode='full', verify='required')['plan']
            self.assertEqual((base / 'executions').read_text(),'111')
            confirm = dict(**selection, request_id=secrets.token_hex(12), plan_id=selected['plan_id'], retain_backup=True)
            self.assertEqual(rpc('confirm_flash_selection', **confirm)['task']['id'],workspace)
            for _ in range(100):
                closed = request('/api/task?id=' + workspace)['task']
                if closed['state'] in ('completed','failed','cancelled'):
                    break
                time.sleep(.05)
            self.assertEqual(closed['state'],'completed',closed.get('error'))
            self.assertEqual(closed['result']['plan_digest'],selected['digest'])
            self.assertEqual(rpc('confirm_flash_selection', **confirm)['task']['id'],workspace)
            self.assertEqual((base / 'executions').read_text(),'1111')
            stream = dict(target=target, url='https://images.example.test/k3/test.tar', reset_after=False,
                          request_id=secrets.token_hex(12))
            wrong = dict(stream, request_id=secrets.token_hex(12), system_storage='usb:0')
            response = request('/mcp', {'jsonrpc': '2.0', 'id': 1, 'method': 'tools/call',
                                        'params': {'name': 'stream_flash', 'arguments': wrong}})['result']
            self.assertTrue(response['isError'])
            detail = response['structuredContent']
            self.assertEqual((detail['code'], detail['status'], detail['available']),
                             ('storage-not-found', 409, ['nvme:0']))
            self.assertEqual(detail['message'], 'storage usb:0 not found; available: nvme:0')
            self.assertIn('inspect_flash_disks', detail['hint'])
            self.assertIn('usb:0', response['content'][0]['text'])
            self.assertFalse((base / 'streams').exists())
            streaming = rpc('stream_flash', **stream)['task']
            for _ in range(80):
                status = request('/api/task?id=' + streaming['id'])['task']
                if status['state'] in ('completed', 'cancelled', 'failed'):
                    break
                time.sleep(.05)
            self.assertEqual(status['state'], 'completed', status.get('error'))
            self.assertEqual(status['flash']['verify_result'], 'archive-sha256')
            self.assertEqual(status['flash']['system_disk'], 'nvme:0')
            self.assertEqual(rpc('stream_flash', **stream)['task']['id'], streaming['id'])
            self.assertEqual(rpc('get_task', task_id=streaming['id'])['task'], status)
            self.assertEqual((base / 'streams').read_text(), '1')
            library = rpc('list_downloaded_images')
            self.assertEqual({row['id'] for row in library['artifacts']},
                             {row['id'] for row in request('/api/image-library')['artifacts']})
            self.assertEqual(rpc('list_downloaded_images', history=True),
                             request('/api/image-library?history=1'))
            self.assertEqual([x[1]['entity_id'] for x in presses], [entity, download])

    def test_download_single_dispatch_and_shared_history(self):
        with self.wired_station(usb_only=True) as (request, rpc, serial, _, _, presses, _, download, _):
            # Establish the physical port via the native probe before the controller re-enumerates it.
            row, = rpc('list_flash_targets')['targets']
            target = dict(target_id=row['id'], target_generation=row['generation'])
            self.assertEqual(rpc('probe_flash_target', target=target)['target']['serial'], serial)
            arguments = dict(serial=serial, request_id='native-web-download-1')
            result = rpc('enter_bound_board_download', **arguments)
            self.assertTrue(result['ok'] and result['entered'], result)
            self.assertEqual(rpc('enter_bound_board_download', **arguments)['task_id'], result['task_id'])
            task = request('/api/task?' + urlencode({**arguments, 'lookup_actor':'web'}))['task']
            self.assertEqual(task['id'], result['task_id'])
            self.assertRegex(task['client_id'], r'^mcpc-[0-9a-f]{16}$')
            self.assertTrue(task['result']['serial_evidence']['verified'])
            self.assertEqual(task['result']['serial_evidence']['target_generation'],
                             result['flash_target']['target_generation'])
            self.assertEqual(rpc('get_task', request_id=arguments['request_id'])['task'], task)
            self.assertEqual(rpc('get_task', task_id=task['id'])['task'], task)
            self.assertEqual([r['id'] for r in rpc('list_tasks')['tasks']].count(task['id']), 1)
            self.assertEqual(presses, [('/api/services/button/press', dict(entity_id=download))])

    @unittest.skipUnless(os.environ.get('DECKLAB_TEST_RAM_MANIFEST'), 'requires installed RAM preparation tools')
    def test_native_ram_upload_and_handoff(self):
        import base64

        fixture = None
        if sys.platform == 'darwin':
            fixture = os.environ.get('DECKLAB_TEST_K3_RAM_ARCHIVE')
            if fixture:
                # This test uploads a single chunk, never a distribution image.
                self.assertLessEqual(Path(fixture).stat().st_size, 1 << 20, 'use the synthetic k3_ram_archive()')
            elif not all(shutil.which(t) for t in ('cpio', 'dtc', 'mke2fs')):
                self.skipTest('set DECKLAB_TEST_K3_RAM_ARCHIVE to k3_ram_archive() or install cpio, dtc and mke2fs')

        @contextmanager
        def collector(root):
            nonlocal base
            base = root
            directory = root / 'empty'
            directory.mkdir()
            executor = root / 'ram-usb'
            executor.write_text('#!' + sys.executable + '\n' + """
import json, hashlib, sys
from pathlib import Path
op = sys.argv[1]
if op == '--capabilities':
    print(json.dumps(dict(ram_boot=True)))
    sys.exit()
assert sys.argv[2] == '--request'
q = json.loads(Path(sys.argv[3]).read_text())
sn = 'SAMPLE-RAM'
if op == 'discover':
    dev = dict(device=dict(port_path=[1,2,3], vendor_id=0x361c, product_id=0x1001, usb_address=11),
               mode='loader', usb_link_speed=3)
    if q.get('probe'):
        dev.update(identity={'serialno':sn,'eeprom-serial':sn}, serial=sn, serial_source='eeprom',
                   strong_serial=True, supported=True, inspection=dict(storages=[dict(verify=True)]),
                   profile=dict(id='auto-spacemit-gpt-v1', chip_family='k3', ram_loader_protocol='spacemit-ram-v1',
                                storages=[dict(id='active', layout_source='spacemit-gpt', size_getvar='__decklab_gpt_capacity')]))
    result = dict(devices=[dev])
elif op == 'ram-boot':
    assert q['board_serial'] == q['ram_boot']['serial'] == sn
    if 'files' not in q['ram_boot']:
        result = dict(model='SpacemiT K3 Pico-ITX', serial=sn, ram_bytes=8<<30)
    else:
        files = q['ram_boot']['files']
        assert set(files) == {'initrd.img','board.dtb','Image'}
        for name, info in files.items():
            path = Path(info['path'])
            assert path.parent == Path(q['workspace']) and path.name == name
            assert path.stat().st_size == info['size'] and hashlib.sha256(path.read_bytes()).hexdigest() == info['sha256']
        with Path(__file__).with_name('dispatches').open('a') as out:
            out.write('x')
        print(json.dumps(dict(event='phase',phase='ramboot-handoff')))
        result = dict(handoff='acknowledged')
else:
    raise RuntimeError('unexpected operation')
print(json.dumps(dict(event='result',result=result)))
""")
            executor.chmod(0o700)
            with native_process(self, root, directory, '--flash-executor', executor,
                                '--flash-loaders', os.environ['DECKLAB_TEST_RAM_MANIFEST']):
                yield

        base = None
        with standalone(collector) as (request, rpc):
            archive = Path(fixture).read_bytes() if fixture else k3_ram_archive()
            row, = rpc('list_flash_targets')['targets']
            target = dict(target_id=row['id'],target_generation=row['generation'])
            rpc('probe_flash_target',target=target)
            caps = rpc('flash_capabilities',target=target)
            self.assertTrue(caps['ram_boot_supported'], caps.get('ram_boot_reason'))
            for content, state in ((b'invalid archive','failed'),(archive,'completed')):
                artifact = rpc('create_flash_artifact',target=target,name='sample.zip',size=len(content))['artifact']['id']
                request('/api/artifact-append', dict(id=artifact,offset=0,data_b64=base64.b64encode(content).decode()))
                rpc('seal_artifact',artifact_id=artifact)
                args = dict(target=target,artifact_id=artifact,request_id=secrets.token_hex(12),binding_revision=1)
                row = rpc('boot_ram',**args)['task']
                for _ in range(200):
                    task = request('/api/task?id='+row['id'])['task']
                    if task['state'] in ('completed','failed','cancelled'):
                        break
                    time.sleep(.05)
                self.assertEqual(task['state'],state,task.get('error'))
                self.assertEqual(rpc('boot_ram',**args)['task']['id'],row['id'])
                self.assertEqual(rpc('get_task',task_id=row['id'])['task'],task)
                self.assertEqual(task['result']['write_result'],'not-started')
                if state == 'failed':
                    self.assertFalse((base / 'dispatches').exists())
                else:
                    self.assertEqual(task['result']['handoff'],'acknowledged')
                    self.assertEqual((base / 'dispatches').read_text(),'x')
                    self.assertEqual(task['result']['ram_boot']['disabled_device_tree_nodes'], ['/mmc'])

    def test_native_usb_scope_and_replay(self):

        @contextmanager
        def collector(root):
            directory = root / 'no-serial'
            directory.mkdir()
            executor = root / 'executor'
            executor.write_text('#!' + sys.executable + '\n' + """
import json
from pathlib import Path
import sys
op = sys.argv[1]
if op == '--capabilities':
    print(json.dumps(dict(custom_fastboot_sequence=True, eeprom_identity=True)))
    sys.exit()
assert sys.argv[2] == '--request'
q = json.loads(Path(sys.argv[3]).read_text())
sn = 'SAMPLE-01'
if op == 'discover':
    dev = dict(device=dict(port_path=[1,2,3], vendor_id=0x361c, product_id=0x1001, usb_address=11),
               mode='loader', usb_link_speed=3)
    if q.get('probe'):
        dev.update(identity={'serialno':sn,'eeprom-serial':sn,'version-bootloader':'U-Boot 2025'},
                   serial=sn, serial_source='eeprom', strong_serial=True, supported=True,
                   inspection=dict(storages=[dict(verify=True)]),
                   profile=dict(id='auto-spacemit-gpt-v1', chip_family='k3', storages=[
                       dict(id='active', layout_source='spacemit-gpt', size_getvar='__decklab_gpt_capacity')]))
    result = dict(devices=[dev])
elif op == 'fastboot-sequence':
    assert q['steps'] == [{'command':'getvar:version'}]
    with Path(__file__).with_name('seq-count').open('a') as out:
        out.write('x')
    print(json.dumps(dict(event='sequence-step', result=dict(state='completed', operation='command',
                       command='getvar:version', reply='1', step=1, elapsed_ms=5))))
    result = dict(steps_completed=1)
elif op == 'eeprom-identity':
    assert 'field' not in q
    result = dict(ok=True, serial=sn, mac='02:00:00:00:00:13', digest='a'*64)
else:
    sys.exit(1)
print(json.dumps(dict(event='result', result=result)))
""")
            executor.chmod(0o700)
            with native_process(self, root, directory, '--flash-executor', executor):
                yield
                self.assertEqual((root / 'seq-count').read_text(), 'x')

        with standalone(collector) as (request, rpc):
            row, = rpc('list_flash_targets')['targets']
            target = dict(target_id=row['id'], target_generation=row['generation'])
            grant = request('/api/agent-share', dict(scope='all', role='maintainer'))
            try:
                query = '/api/flash-capabilities?' + urlencode(target)
                agent = grant['token']
                before = request(query, token=agent)
                self.assertTrue(before['eeprom_identity_supported'])
                self.assertFalse(before['eeprom_identity_write_supported'])
                self.assertFalse(before['can_upload'])
                with self.assertRaises(HTTPError) as error:
                    request('/api/flash-capabilities?target_id=' + row['id'], token=agent)
                self.assertEqual(error.exception.code, 403)
                read_id = secrets.token_hex(12)
                read = rpc('read_board_eeprom', target=target, request_id=read_id, _bearer=agent)['task']
                for _ in range(50):
                    current = rpc('get_task', request_id=read_id, _bearer=agent)['task']
                    if current['state'] not in ('queued', 'running'):
                        break
                    time.sleep(.05)
                self.assertEqual(current['id'], read['id'])
                self.assertEqual(current['state'], 'completed', current.get('error'))
                self.assertEqual(current['result']['serial'], 'SAMPLE-01')
                self.assertTrue(current['flash']['unbound_identity_read'])
                self.assertNotEqual(current['actor'], 'web')
                self.assertEqual(rpc('probe_flash_target', target=target, _bearer=agent)['target']['serial'], 'SAMPLE-01')
                with self.assertRaises(HTTPError) as error:
                    request('/api/flash-target', dict(target, action='eeprom-read',
                                                      request_id=secrets.token_hex(12)), token=agent)
                self.assertEqual(error.exception.code, 403)
                caps = request(query, token=grant['token'])
                self.assertEqual(caps['board_serial'], 'SAMPLE-01')
                self.assertFalse(caps['eeprom_identity_write_supported'])
                with self.assertRaises(HTTPError) as error:
                    request(query + '&serial=OTHER', token=grant['token'])
                self.assertEqual(error.exception.code, 403)
            finally:
                request('/api/agent-revoke', {'id':grant['grant']['id']})
            self.assertEqual(rpc('flash_capabilities', target=target)['board_serial'], 'SAMPLE-01')
            upload = rpc('create_flash_artifact', target=target, name='payload.bin', size=3)
            self.assertEqual(upload['direct_upload']['chunk_bytes'], 1 << 20)
            artifact = upload['artifact']['id']
            chunks = dict(id=artifact, offset=0, data_b64='YWJj')
            request(upload['direct_upload']['append_path'], chunks)
            sealed = rpc('seal_artifact', artifact_id=artifact)['artifact']
            self.assertEqual(sealed['sha256'], hashlib.sha256(b'abc').hexdigest())
            self.assertEqual(request('/api/artifact?id=' + artifact)['artifact'], sealed)
            fresh = rpc('create_flash_artifact', target=target, name='direct.bin', size=3)['artifact']['id']
            secret = secrets.token_hex(32)
            ticket = rpc('prepare_direct_upload', artifact_id=fresh,
                         token_sha256=hashlib.sha256(secret.encode()).hexdigest())
            auth = ticket['token_prefix'] + secret
            request(ticket['direct_upload']['append_path'], dict(chunks, id=fresh), auth)
            result = request(ticket['direct_upload']['seal_path'], {'id':fresh}, auth)
            self.assertEqual(result['artifact']['sha256'], sealed['sha256'])
            self.assertTrue(rpc('delete_artifact', artifact_id=fresh)['ok'])
            with self.assertRaises(HTTPError) as stale:
                request('/api/artifact-create', dict(target, name='bad.bin', size=3,
                                                     target_generation=secrets.token_hex(12)))
            self.assertEqual(stale.exception.code, 409)
            rpc('delete_artifact', artifact_id=artifact)
            preset = rpc('save_fastboot_sequence', name='检查版本', script='getvar version')['preset']
            raw = {k:v for k,v in preset.items() if k != 'revision'}
            sha = hashlib.sha256(json.dumps(raw, sort_keys=True, ensure_ascii=False,
                                            separators=(',',':')).encode()).hexdigest()
            self.assertEqual(preset['revision'], sha)
            self.assertEqual(request('/api/flash-target', {'action':'sequence-list'})['presets'], [preset])
            args = dict(target=target, preset_id=preset['id'], revision=sha,
                        request_id=secrets.token_hex(12), wait_seconds=4)
            run = rpc('run_fastboot_sequence', **args)
            self.assertTrue(run['ok'], run)
            self.assertEqual(run['steps'][0]['reply'], '1')
            self.assertEqual(rpc('run_fastboot_sequence', **args)['task_id'], run['task_id'])
            events = rpc('get_flash_events', task_id=run['task_id'], target=target)
            self.assertEqual(request('/api/flash-events?id='+run['task_id'])['events'], events['events'])
            read = rpc('read_board_eeprom', target=target, request_id=secrets.token_hex(12))['task']
            for _ in range(50):
                item = request('/api/task?id=' + read['id'])['task']
                if item['state'] not in ('queued', 'running'):
                    break
                time.sleep(.05)
            self.assertEqual(item['state'], 'completed', item.get('error'))
            self.assertEqual(rpc('get_task', task_id=read['id'])['task'], item)
            rpc('delete_fastboot_sequence', preset_id=preset['id'], revision=sha)
            self.assertEqual(rpc('list_fastboot_sequences')['presets'], [])

    def test_os_login_defaults_through_mcp_settings(self):
        master, slave = serial_pty()
        self.addCleanup(os.close, master)
        self.addCleanup(os.close, slave)

        def collector(root):
            ports = seed_terminal(self, root, 'BOARD-LOGIN', 'fixture-login', (master, slave), 'login-board')
            return native_process(self, root, ports)

        with standalone(collector) as (request, rpc):
            initial = rpc('get_station_settings')
            accounts = {os_id: {'console_user': 'fixture-' + os_id, 'console_password': secrets.token_hex(16)}
                        for os_id in ('bianbu', 'debian')}
            edits = dict(revision=initial['revision'],
                         configuration={'version': 1, 'documents': {'profiles': {'login_defaults': accounts}}})
            preview = rpc('preview_station_settings', **edits)
            self.assertEqual(rpc('get_station_settings')['revision'], initial['revision'])
            saved = rpc('save_station_settings', **edits)
            current = rpc('get_station_settings')
            self.assertNotEqual(current['revision'], initial['revision'])
            defaults = current['configuration']['documents']['profiles']['login_defaults']
            for system, account in accounts.items():
                self.assertEqual(defaults[system]['console_user'], account['console_user'])
                self.assertNotIn(account['console_password'], json.dumps([preview, saved, current]))
            grant = request('/api/agent-share', dict(scope='all', role='maintainer'))
            with self.assertRaises(AssertionError):
                rpc('get_station_settings', _bearer=grant['token'])

    def test_exact_scope_projection(self):
        master, slave = serial_pty()
        self.addCleanup(os.close, master)
        self.addCleanup(os.close, slave)
        serial = 'BOARD-SCOPE'

        def collector(root):
            ports = seed_terminal(self, root, serial, 'fixture-scope', (master, slave), 'scope-board')
            return native_process(self, root, ports)

        contract = tool_catalog()
        with standalone(collector) as (request, rpc):
            row, = request('/api/devices')['devices']
            self.assertEqual(row['serial'], serial)
            payload = {'jsonrpc':'2.0', 'id':1, 'method':'tools/list', 'params':{}}
            tools = {t['name'] for t in request('/mcp', payload)['result']['tools']}
            self.assertTrue({'list_devices','list_tasks','enter_bound_board_download','prepare_direct_upload'} <= tools)
            authoring = {'get_team_test_case_authoring', 'create_team_test_case', 'update_team_test_case',
                         'submit_team_test_case_review', 'self_review_team_test_case',
                         'submit_team_test_case_script'}
            self.assertTrue(authoring <= tools)
            # Diagnostics issued by the built-in agent are specific to its
            # scoped grant. They are intentionally absent from the owner view.
            catalog = {t['name'] for t in contract['tools']}
            self.assertEqual(tools, catalog - set(contract['toolExclusions']['owner']))
            guide_uri = 'decklab://guides/flash'
            guide_text = contract['flashPrompt']['text']

            def check_flash_guide(enabled, *credentials):
                def call(method, **params):
                    return request('/mcp', dict(payload, method=method, params=params), *credentials)

                init = call('initialize', protocolVersion='2025-11-25', capabilities={},
                            clientInfo={'name':'guide-test','version':'1'})['result']
                for feature in ('prompts', 'resources'):
                    self.assertEqual(feature in init['capabilities'], enabled)
                    if enabled:
                        self.assertEqual(init['capabilities'][feature], {})
                self.assertNotIn(guide_text, init['instructions'])
                self.assertEqual(guide_uri in init['instructions'], enabled)
                resources = call('resources/list')['result']['resources']
                self.assertEqual([r['uri'] for r in resources], [guide_uri] if enabled else [])
                self.assertEqual(call('resources/templates/list')['result']['resourceTemplates'], [])
                resource = call('resources/read', uri=guide_uri)
                prompts = call('prompts/list')['result']['prompts']
                self.assertEqual([p['name'] for p in prompts], ['decklab-flash'] if enabled else [])
                reply = call('prompts/get', name='decklab-flash')
                if enabled:
                    entry, = resources
                    self.assertEqual(entry['name'], 'decklab-flash')
                    self.assertEqual(entry['mimeType'], 'text/markdown')
                    self.assertEqual(entry['size'], len(guide_text.encode('utf-8')))
                    self.assertNotIn('text', entry)
                    content, = resource['result']['contents']
                    self.assertEqual(content, {'uri':guide_uri, 'mimeType':'text/markdown', 'text':guide_text})
                    message, = reply['result']['messages']
                    self.assertEqual(message['role'], 'user')
                    self.assertEqual(message['content'], {'type':'text', 'text':content['text']})
                    self.assertIn('error', call('prompts/get', name='decklab-flash', arguments={'disk':'usb:0'}))
                else:
                    self.assertIn('error', resource)
                    self.assertIn('error', reply)

            check_flash_guide(True)

            # Opt in at the MCP client boundary. The next call from a
            # text-only client on the same credential must be unaffected.
            status = {'name': 'list_tasks', 'arguments': {'device': serial, 'status_only': True}}
            only = dict(status, _meta={'io.decklab/structuredOnly': True})
            brief = request('/mcp', dict(payload, method='tools/call', params=only))['result']
            plain = request('/mcp', dict(payload, method='tools/call', params=status))['result']
            self.assertEqual(brief['content'], [])
            self.assert_no_new_tasks(brief['structuredContent']['tasks'])
            self.assertEqual(brief['structuredContent'], plain['structuredContent'])
            self.assertEqual(json.loads(plain['content'][0]['text']), plain['structuredContent'])

            for uri in ('decklab://guides/other', guide_uri + '?disk=usb:0'):
                self.assertIn('error', request('/mcp', dict(payload, method='resources/read', params={'uri':uri})))
            matrix = {}
            station_only = {'get_titanx_station', 'add_titanx_board', 'set_titanx_board_participation',
                            'set_probe_settings', 'prepare_device_replacement'}
            retired = {'list_team_test_groups', 'list_team_test_group_members',
                       'inspect_team_test_failure', 'retry_team_test_case', 'list_titanx_labs',
                       'configure_titanx_station', 'retry_titanx_registration', 'initialize_titanx_station'}
            self.assertTrue(retired.isdisjoint(catalog))
            management = authoring | {'save_local_test_case', 'delete_local_test_case', 'save_visual_case'}
            for scope in ('all','device','connection'):
                for role in ('observer','operator','maintainer'):
                    with self.subTest(scope=scope, role=role):
                        options = {'scope':scope, 'role':role, 'serial':serial, 'key':row['key'],
                                   'connection_id':row['connection_id']}
                        grant = request('/api/agent-share', options)
                        try:
                            scoped = request('/mcp', payload, grant['token'])['result']['tools']
                            hidden = set(contract['ownerTools']) | set(contract['toolExclusions'][scope+':'+role])
                            names = {t['name'] for t in scoped}
                            matrix[scope, role] = names
                            manager = role == 'maintainer' and scope in ('all', 'device')
                            if manager:
                                self.assertTrue(management <= names)
                            else:
                                self.assertTrue(management.isdisjoint(names))
                            self.assertEqual(names, catalog - hidden)
                            info = rpc('get_workbench_access', _bearer=grant['token'])
                            self.assertEqual((info['grant_scope'], info['grant_role']), (scope, role))
                            self.assertIs(info['workbench_actions']['case_library_admin'], manager)
                            self.assertTrue({'create_agent_grant', 'save_station_settings', 'save_board_eeprom',
                                             'configure_titanx_station'}.isdisjoint(names))
                            if (scope, role) == ('all', 'maintainer'):
                                self.assertTrue(station_only <= names)
                            else:
                                self.assertTrue(station_only.isdisjoint(names))
                            if role == 'maintainer':
                                self.assertTrue({'list_local_test_cases', 'run_local_test_case'} <= names)
                                self.assertEqual('get_probe_settings' in names, scope != 'connection')
                                if manager:
                                    self.assertIn('cases', rpc('list_local_test_cases', _bearer=grant['token']))
                                else:
                                    with self.assertRaises(AssertionError):
                                        rpc('list_local_test_cases', _bearer=grant['token'])
                                    with self.assertRaises(AssertionError):
                                        rpc('list_team_test_cases', _bearer=grant['token'])
                            else:
                                self.assertTrue({'get_probe_settings', 'list_local_test_cases',
                                                 'run_local_test_case'}.isdisjoint(names))
                            enabled = 'start_flash' in names
                            self.assertEqual(any(guide_uri in t['description'] for t in scoped), enabled)
                            check_flash_guide(enabled, grant['token'])
                            can_delegate = role != 'observer' and scope != 'connection'
                            for direction in ('upload', 'download'):
                                self.assertEqual('prepare_direct_' + direction in names, can_delegate)
                                if not can_delegate:
                                    with self.assertRaises(HTTPError) as refused:
                                        request('/api/artifact-' + direction + '-token', {}, grant['token'])
                                    self.assertEqual(refused.exception.code, 403)
                                    refused.exception.close()
                        finally:
                            request('/api/agent-revoke', {'id':grant['grant']['id']})
                        if enabled:
                            with self.assertRaises(HTTPError) as revoked:
                                request('/mcp', dict(payload, method='resources/read', params={'uri':guide_uri}),
                                        grant['token'])
                            self.assertEqual(revoked.exception.code, 401)
                            revoked.exception.close()
            self.assertLess(matrix['device', 'maintainer'], matrix['all', 'maintainer'])
            self.assertLess(matrix['connection', 'maintainer'], matrix['all', 'maintainer'])
            self.assert_no_new_tasks(request('/api/tasks')['tasks'])
