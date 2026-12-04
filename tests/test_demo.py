"""Demo must exercise production APIs without hardware or command execution."""
import base64
import hashlib
import json
import os
from pathlib import Path
import queue
import re
import subprocess
import sys
import tempfile
import threading
import unittest
from unittest import mock
from urllib.request import Request, urlopen

from decklab_core.demo import DemoManager
from decklab_core.storage import Store
from decklab_core.file_transfer import BATCH_SIZE
import decklabctl


ROOT = Path(__file__).resolve().parents[1]


class DemoTests(unittest.TestCase):
    def setUp(self):
        self.temporary = tempfile.TemporaryDirectory()
        self.addCleanup(self.temporary.cleanup)
        for module in ('decklab_core.device', 'decklab_core.devices'):
            patcher = mock.patch(module + '.LOG_ROOT', self.temporary.name)
            patcher.start()
            self.addCleanup(patcher.stop)
        self.store = Store(':memory:')
        self.addCleanup(self.store.close)
        self.manager = DemoManager(self.store)
        self.addCleanup(self.manager.close)
        self.device = self.manager.resolve('demo-k1')

    def test_demo_never_discovers_opens_hardware_or_executes_host_commands(self):
        with mock.patch('decklab_core.devices.os.scandir', side_effect=AssertionError('discovery')), \
                mock.patch('decklab_core.devices.open_serial', side_effect=AssertionError('hardware')), \
                mock.patch('subprocess.Popen', side_effect=AssertionError('command execution')):
            self.assertEqual(self.manager.scan(), {})
            self.assertFalse(self.manager._matches(self.device))
            session, error = self.device.ssh_connect(actor='demo-agent')
            self.assertEqual(error, '')
            self.assertIs(self.device.ssh_connect(actor='demo-agent')[0], session)
            self.assertTrue(session.write('uname -a\r'))
            self.assertIn(b'6.18.0-demo', session.read(0)[1])
            self.assertTrue(session.write('touch /tmp/not-a-host-file\r'))
            self.assertIn(b'simulated shell', session.read(0)[1])
            session.close()
            self.assertFalse(session.write('echo closed\r'))

    def test_simulated_desktop_quick_open_does_not_find_real_adb(self):
        setup = self.manager.desktop.setup
        with mock.patch('decklab_core.desktop_setup.platform_tools.adb_executable',
                        side_effect=AssertionError('real adb lookup')):
            self.assertFalse(setup.quick_eligible(self.device, {}))
            self.assertEqual(setup.quick_config(self.device, {}, initial_setup=True), (None, ''))

    def test_agent_command_frame_and_boot_archives(self):
        frame = decklabctl.frame_command('echo hello-agent', 'abc123')
        self.assertTrue(self.device.send(frame)[0])
        raw = self.device.read(0)[1].decode().replace('\r\n', '\n')
        self.assertIn('__SD_AGENT_B_abc123__\nhello-agent\n', raw)
        self.assertIn('__SD_AGENT_E_abc123__:0\n', raw)
        boots = self.device.boot_epochs()
        self.assertEqual(len(boots), 2)
        self.assertTrue(any(boot['cross_day'] for boot in boots))

    def test_serial_and_ssh_echo_before_enter_and_handle_editing(self):
        session, _ = self.device.ssh_connect(actor='web')
        for stream in (self.device, session):
            with self.subTest(kind=stream.__class__.__name__):
                offset = stream.read(0)[0]
                self.assertTrue(stream._write('pwX')[0])
                offset, data, _ = stream.read(offset, wait=0)
                self.assertEqual(data, b'pwX')
                self.assertTrue(stream._write('\x7fd\r')[0])
                offset, data, _ = stream.read(offset, wait=0)
                self.assertEqual(data, ('\b \bd\r\n/root\r\n' + stream.prompt()).encode())
                self.assertTrue(stream._write('\n')[0])
                self.assertEqual(stream.read(offset, wait=0)[1], b'')
                self.assertTrue(stream._write('echo cancelled\x03')[0])
                offset, data, _ = stream.read(offset, wait=0)
                self.assertIn(b'^C\r\n', data)
                self.assertEqual(stream.input_pending, '')

    def test_upload_download_batch_checksum_and_abort(self):
        transfer = self.device.file_transfer
        connection = self.device.connection_id
        # Compressible and random data exercise gzip and line splitting.
        payload = b'demo\n' * 3000 + os.urandom(12000)
        state = transfer.start('upload', '/tmp/test file.bin', connection, size=len(payload))
        offset = 0
        while offset < len(payload):
            part = payload[offset:offset + BATCH_SIZE]
            result = transfer.batch(state['id'], connection, offset,
                                    base64.b64encode(part).decode())
            offset = result['offset']
        done = transfer.finish(state['id'], connection)
        self.assertEqual(done['sha256'], hashlib.sha256(payload).hexdigest())
        self.assertEqual(self.device.files['/tmp/test file.bin'], payload)
        state = transfer.start('download', '/tmp/test file.bin', connection)
        output = bytearray()
        while len(output) < len(payload):
            result = transfer.chunk(state['id'], connection, len(output))
            output.extend(base64.b64decode(result['data_b64']))
        transfer.finish(state['id'], connection)
        self.assertEqual(output, payload)
        state = transfer.start('upload', '/tmp/abort.bin', connection, size=5)
        temp = transfer.state['temp']
        transfer.abort(state['id'], connection)
        self.assertNotIn(temp, self.device.files)


class DemoHttpTests(unittest.TestCase):
    def test_launcher_http_cli_and_production_path_isolation(self):
        self.check_launcher()

    @unittest.skipUnless(os.environ.get('DECKLAB_TEST_NATIVE_GATEWAY'), 'set the native gateway under test')
    def test_native_launcher_http_cli_and_production_path_isolation(self):
        self.check_launcher(os.environ['DECKLAB_TEST_NATIVE_GATEWAY'])

    def check_launcher(self, native_gateway=None):
        with tempfile.TemporaryDirectory() as forbidden:
            env = dict(os.environ, DECKLAB_BASE=forbidden,
                       DECKLAB_PROFILES='/does/not/exist', DECKLAB_AUTH_TOKEN='production-token')
            args = [sys.executable, str(ROOT / 'decklab_demo.py'), '--port', '0']
            if native_gateway:
                args += ['--native-registry', '--native-gateway', native_gateway]
            process = subprocess.Popen(args,
                                       cwd=ROOT, env=env, stdout=subprocess.PIPE,
                                       stderr=subprocess.PIPE, text=True)
            try:
                lines = queue.Queue()
                threading.Thread(target=lambda: lines.put(process.stdout.readline()), daemon=True).start()
                line = lines.get(timeout=10)
                match = re.search(r'http://127.0.0.1:\d+/', line)
                self.assertIsNotNone(match, line)
                url = match.group(0).rstrip('/')

                def request(route, data=None):
                    encoded = json.dumps(data).encode() if data is not None else None
                    with urlopen(Request(url + route, data=encoded,
                                         headers={'Content-Type': 'application/json'}), timeout=5) as response:
                        return json.load(response)

                devices = request('/api/devices')['devices']
                self.assertEqual(request('/api/health')['registry_owner'], 'go' if native_gateway else 'python')
                self.assertTrue(request('/api/capabilities')['features']['operation_cancel'])
                diagnostics = request('/api/diagnostics')
                self.assertEqual(len(diagnostics['boards']), 3)
                self.assertNotIn('demo-k1', json.dumps(diagnostics))
                self.assertNotIn('192.0.2.10', json.dumps(diagnostics))
                self.assertEqual(len(devices), 3)
                self.assertEqual(sum(d['state'] == 'online' for d in devices), 2)
                with urlopen(url + '/', timeout=5) as response:
                    html = response.read()
                    self.assertIn(b'DeckLab', html)
                # Each page module must be exposed by the production static allowlist.
                for asset in re.findall(rb'<script src="(/static/[^\"]+)"', html):
                    route = asset.decode('utf-8')
                    with urlopen(url + route, timeout=5) as response:
                        self.assertEqual(response.read(), (ROOT / route.lstrip('/')).read_bytes())
                session = request('/api/ssh-connect', {'key': 'demo-k1', 'actor': 'demo-agent'})
                self.assertTrue(session['ok'])
                logs = request('/api/logs?key=demo-k1')
                self.assertEqual(len(logs['boots']), 2)
                cli = subprocess.run([sys.executable, str(ROOT / 'decklabctl.py'), '--url', url, 'devices'],
                                     capture_output=True, encoding='utf-8', timeout=10)
                self.assertEqual(cli.returncode, 0, cli.stderr)
                self.assertIn('demo-k1', cli.stdout)
                def run_cli(device, *arguments, actor='agent'):
                    result = subprocess.run([sys.executable, str(ROOT / 'decklabctl.py'),
                                             '--url', url, '--device', device, '--actor', actor, *arguments],
                                            capture_output=True, encoding='utf-8', timeout=15)
                    self.assertEqual(result.returncode, 0, result.stderr + result.stdout)
                    return result.stdout

                self.assertIn('hello-agent', run_cli('demo-k1', 'exec', '--command', 'echo hello-agent'))
                # On the Go owner, changing identification is a Web-owner operation.
                identify_actor = 'web' if native_gateway else 'agent'
                task = json.loads(run_cli('demo-k1', 'task-start', 'identify', actor=identify_actor))['task']
                # A real HTTP/CLI task can be discovered again by a separate client invocation.
                for _ in range(20):
                    record = json.loads(run_cli('demo-k1', 'task', task['id'], actor=identify_actor))['task']
                    if record['state'] not in ('queued', 'running'):
                        break
                self.assertEqual(record['state'], 'completed')
                self.assertEqual(record['result']['serial'], 'DEMO-001')
                copy_task = json.loads(run_cli('demo-k1', 'file-copy', '--remote', '/root/log.txt',
                        '--to-device', 'demo-k3', '--to-path', '/tmp/copied.log', '--background'))['task']
                # The submitting CLI exits; another invocation retrieves the collector-owned result.
                for _ in range(30):
                    copied = json.loads(run_cli('demo-k1', 'task', copy_task['id']))['task']
                    if copied['state'] not in ('queued', 'running'):
                        break
                self.assertEqual(copied['state'], 'completed', copied)
                self.assertEqual(len(copied['targets']), 2)
                with tempfile.TemporaryDirectory() as download:
                    destination = Path(download) / 'download.log'
                    run_cli('demo-k3', 'file-get', '--remote', '/tmp/copied.log',
                            '--local', str(destination))
                    self.assertEqual(destination.read_bytes(),
                                     (b'[    0.000000] Linux version 6.18.0-demo\n'
                                      b'[    1.234000] mmc0: initialized\n') * 512)
                staged_data = bytes(range(256)) * 700
                with tempfile.TemporaryDirectory() as staging:
                    source = Path(staging) / 'stage.bin'
                    source.write_bytes(staged_data)
                    foreground = json.loads(run_cli('demo-k1', 'file-put', '--local', str(source),
                        '--remote', '/tmp/foreground.bin'))
                    self.assertEqual(foreground['sha256'], hashlib.sha256(staged_data).hexdigest())
                    copy_result = json.loads(run_cli('demo-k1', 'file-copy', '--remote', '/tmp/foreground.bin',
                        '--to-device', 'demo-k3', '--to-path', '/tmp/foreground-copy.bin'))
                    self.assertEqual(copy_result['sha256'], foreground['sha256'])
                    local_copy = Path(staging) / 'foreground-copy.bin'
                    run_cli('demo-k3', 'file-get', '--remote', '/tmp/foreground-copy.bin', '--local', str(local_copy))
                    self.assertEqual(local_copy.read_bytes(), staged_data)
                    uploaded = json.loads(run_cli('demo-k1', 'file-put', '--local', str(source),
                        '--remote', '/tmp/background.bin', '--background'))['task']
                for _ in range(30):
                    record = json.loads(run_cli('demo-k1', 'task', uploaded['id']))['task']
                    if record['state'] not in ('queued', 'running'):
                        break
                self.assertEqual(record['state'], 'completed', record)
                downloaded = json.loads(run_cli('demo-k1', 'file-get', '--remote',
                    '/tmp/background.bin', '--background'))['task']
                for _ in range(30):
                    record = json.loads(run_cli('demo-k1', 'task', downloaded['id']))['task']
                    if record['state'] not in ('queued', 'running'):
                        break
                self.assertEqual(record['state'], 'completed', record)
                with urlopen(url + '/api/artifact-download?id=' + record['result']['artifact_id'], timeout=5) as response:
                    self.assertEqual(response.read(), staged_data)
                    self.assertEqual(response.headers['X-Checksum-SHA256'], hashlib.sha256(staged_data).hexdigest())
                with tempfile.TemporaryDirectory() as retrieved:
                    local = Path(retrieved) / 'background.bin'
                    fetched = json.loads(run_cli('demo-k1', 'file-fetch', downloaded['id'],
                        '--local', str(local)))
                    self.assertEqual(local.read_bytes(), staged_data)
                    self.assertEqual(fetched['sha256'], hashlib.sha256(staged_data).hexdigest())
                self.assertEqual(list(Path(forbidden).iterdir()), [])
            finally:
                process.terminate()
                try:
                    process.wait(timeout=10)
                except subprocess.TimeoutExpired:
                    process.kill()
                    process.wait(timeout=5)
                process.stdout.close()
                process.stderr.close()


if __name__ == '__main__':
    unittest.main()
