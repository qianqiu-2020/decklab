"""Check the native CLI against v1.19.187 requests and receipts on a private HTTP fixture."""
import base64
import hashlib
import json
import os
from pathlib import Path
import re
import subprocess
import tempfile
import threading
import unittest
from http.server import BaseHTTPRequestHandler, HTTPServer
from urllib.parse import parse_qsl, urlsplit

CONTRACT = Path(__file__).parent / 'contracts/cli-v187.json'
GATEWAY = os.environ.get('DECKLAB_TEST_NATIVE_GATEWAY')
REQUEST = 'original_0001'
TASK = '1' * 24
ARTIFACT = '2' * 24
FILE = b'station\x00' * 132000
HASH = hashlib.sha256(FILE).hexdigest()
OFFSET = 2 ** 53 + 33
BOARDS = [dict(key='usb-' + n, serial='SN' + n, connection_id='connection-' + n,
               port_alias='lab' + n, alive=True, by_path='stable-' + n) for n in '12']


class Handler(BaseHTTPRequestHandler):
    def log_message(self, *_):
        pass

    def do_GET(self):
        station = self.server
        url = urlsplit(self.path)
        route = url.path.rsplit('/', 1)[-1]
        args = dict(parse_qsl(url.query, keep_blank_values=True))
        if self.command == 'POST':
            args = json.loads(self.rfile.read(int(self.headers['Content-Length'])))
        if route == 'session-send' and args.get('sid') == 'ssh12':
            station.nonce = re.search(r"__SD_AGENT_B_' ([0-9a-f]{24})__", args['data'])[1]
            args['data'] = args['data'].replace(station.nonce, 'nonce')
        if route == 'task-start':
            station.kind = args['kind']
            station.request_id = args.get('request_id')
            if station.request_id and station.request_id != REQUEST:
                args = dict(args, request_id='<generated>')
        if route == 'artifact-append':
            chunk = base64.b64decode(args.pop('data_b64'), validate=True)
            args['sha256'] = hashlib.sha256(chunk).hexdigest()
            station.received += len(chunk)
        station.calls.append([self.command, route, args])
        result = {'ok': True}
        if route == 'devices':
            result['devices'] = BOARDS
        elif route == 'capabilities':
            result.update(station.capabilities)
        elif route == 'logs':
            result['boots'] = [{'id': 'first'}]
        elif route.startswith('artifact-') and route != 'artifact-download':
            result['artifact'] = dict(id=ARTIFACT, size=len(FILE), sha256=HASH, received=station.received)
        elif route in ('task-start', 'task'):
            req = station.request_id or args.get('request_id') or REQUEST
            result['task'] = dict(id=TASK, kind=station.kind, request_id=req, state='completed',
                                  result=dict(size=len(FILE), sha256=HASH, artifact_id=ARTIFACT, channel='ssh'))
        elif route == 'ssh-connect':
            result['sid'] = 'ssh12'
        elif route == 'session':
            sid = args['sid']
            data = b'hello world'
            if sid == 'ssh12':
                data = b'echo # ' if not station.nonce else (
                    '\r\n__SD_AGENT_B_{0}__\r\nhello\r\n__SD_AGENT_E_{0}__:0\r\n'.format(station.nonce)).encode()
            result.update(key=BOARDS[0]['key'], sid=sid, off=int(args['off']) + len(data),
                          alive=True, data_b64=base64.b64encode(data).decode())
        if route == 'artifact-download':
            data = FILE
        else:
            data = json.dumps(result).encode()
        self.send_response(200)
        self.send_header('Content-Length', str(len(data)))
        if route == 'artifact-download':
            self.send_header('X-Checksum-SHA256', HASH)
        self.end_headers()
        self.wfile.write(data)

    do_POST = do_GET


@unittest.skipUnless(GATEWAY, 'requires the native station gateway')
class ClientParity(unittest.TestCase):
    def test_all_command_requests_and_receipts(self):
        with tempfile.TemporaryDirectory() as tmp, HTTPServer(('127.0.0.1', 0), Handler) as server:
            thread = threading.Thread(target=server.serve_forever, kwargs={'poll_interval': 0.02})
            thread.start()
            try:
                self.compare(server, Path(tmp))
            finally:
                server.shutdown()
                thread.join(3)
                self.assertFalse(thread.is_alive())

    def compare(self, server, root):
        source, dest = root / 'sample', root / 'saved'
        source.write_bytes(FILE)
        args = {
            'flash-upload': ['--local', str(source)],
            'flash-plan': ['--mode', 'partitions', '--partition', 'disk', 'boot', ARTIFACT,
                           '--partition', 'disk', 'rootfs', ARTIFACT],
            'flash-start': ['plan', '--request-id', REQUEST, '--binding-revision', '4'],
            'flash-events': [TASK, '--after', str(OFFSET)],
            'flash-selection': [TASK, '--layout-digest', HASH, '--partition', 'disk', 'boot', ARTIFACT],
            'flash-continue': [TASK, '--layout-digest', HASH, '--plan-id', 'plan', '--request-id', REQUEST],
            'flash-recovery': [TASK, '--attempt-id', REQUEST, '--reason', 'simulated', '--confirm-stopped'],
            'task': [TASK], 'task-request': [REQUEST], 'task-cancel': [TASK],
            'task-start': ['hardware-reset', '--request-id', REQUEST],
            'adb-command': ['true', '--timeout', '3', '--request-id', REQUEST],
            'operation-cancel': ['cancel-id'], 'input-release': ['release-id'],
            'read': ['--off', str(OFFSET), '--tail', '3'], 'send': ['--text', '你好', '--enter'],
            'exec': ['--command', "printf '%s' hello"], 'identify': ['--init-boot-marker'],
            'adb-close': ['--sid', 'adbab'], 'ssh-close': ['--sid', 'ssh12'],
            'boot-log': ['--latest'], 'boot-search': ['--query', 'words', '--offset', '2'],
            'boot-compare': ['--baseline-device', 'port:lab2', '--baseline-id', 'old', '--target-id', 'new'],
            'log': ['--file', 'test', '--off', str(OFFSET)], 'rename': ['--label', 'other'],
            'file-fetch': [TASK, '--local', str(dest)], 'file-put': ['--local', str(source), '--remote', '/sample',
                                                                    '--channel', 'ssh', '--background'],
            'file-get': ['--remote', '/sample', '--channel', 'adb', '--local', str(dest)],
            'file-copy': ['--remote', '/sample', '--to-device', 'port:lab2', '--to-path', '/copy',
                          '--overwrite', '--source-channel', 'serial', '--destination-channel', 'ssh']
        }
        base = ['--url', 'http://127.0.0.1:%d' % server.server_port, '--device', 'Port:LAB1']
        # This is the last standalone client's wire contract. Only normalize ephemeral paths and nonces.
        command_set = json.loads(CONTRACT.read_text(encoding='utf-8').replace('"<temp>/saved"', json.dumps(str(dest))))
        server.capabilities = command_set['capabilities']['result']
        env = {k: v for k, v in os.environ.items() if not k.startswith(('DECKLAB_', 'SERIALD_'))}
        env['NO_PROXY'] = env['no_proxy'] = '127.0.0.1'
        help_text = subprocess.check_output([GATEWAY, 'station-cli', '--help'], text=True, env=env)
        self.assertEqual(set(command_set), set(re.findall(r'^  ([a-z][a-z-]*) +', help_text, re.M)))
        for command in command_set:
            with self.subTest(command=command):
                request = base + [command] + args.get(command, [])
                server.received, server.calls, server.nonce = 0, [], ''
                server.kind, server.request_id = 'file-download', ''
                out = subprocess.run([GATEWAY, 'station-cli', *request], env=env, capture_output=True,
                                     timeout=10, text=True, encoding='utf-8')
                self.assertEqual(out.returncode, 0, command + ': ' + out.stdout[:360])
                self.assertEqual(dict(result=json.loads(out.stdout), calls=server.calls), command_set[command])
                if command in ('file-fetch', 'file-get'):
                    self.assertEqual(dest.read_bytes(), FILE)
                    dest.unlink()
