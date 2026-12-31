"""Check the native CLI against v1.19.187 and newer commands on a private HTTP fixture."""
import base64
import hashlib
import json
import os
from pathlib import Path
import re
import select
import subprocess
import sys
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
PROBE = dict(channel='probe', revision=HASH, generation='usb-1')
SESSION = 'a' * 24
CHANNEL_REQUESTS = {
    'channels': dict(action='list'),
    'channel-open': dict(action='open', request_id='open-0001', ttl=30, **PROBE),
    'channel-call': dict(action='call', request_id='call-0001', session_id=SESSION,
                         operation='sample', params={'samples': 5, 'trace': True}),
    'channel-request': dict(action='status', request_id='call-0001'),
    'channel-renew': dict(action='renew', request_id='renew-0001', session_id=SESSION, ttl=60),
    'channel-close': dict(action='close', request_id='close-0001', session_id=SESSION),
}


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
        if route == 'flash-discover':
            result['targets'] = [station.target]
        elif route == 'flash-capabilities' and 'target_id' in args:
            result.update(board_serial='SN1', removable_media_supported=True)
        elif route == 'flash-target' and not args.get('action'):
            result.update(station.target)
        elif 'target_id' in args and route in ('flash-target', 'task-start', 'flash-plan', 'image-download'):
            details = dict(request_serial=args.get('serial'))
            task = result['task'] = dict(id=TASK, kind='flash', request_id=args['request_id'], state='queued',
                                         flash=details, flash_targets=[station.target])
            if route == 'image-download':
                task.pop('flash')
                task.pop('flash_targets')
                task.update(kind=route, targets=[dict(connection_id='image-downloads', serial='SN1')])
            elif route == 'flash-target':
                details['operation'] = 'eeprom-read'
            elif route == 'flash-plan':
                task['kind'] = 'flash-preview'
                details['preview_intent'] = {k: args[k] for k in ('mode', 'verify', 'media_id',
                                                                    'artifact_id', 'target_storage')}
            elif args['kind'] == 'flash':
                details.update(plan_id=args['plan_id'], binding_revision=args['binding_revision'])
            else:
                details.update(operation='storage-inventory', storage_inventory_only=True, removable=True)
        elif route == 'devices':
            result['devices'] = BOARDS
        elif route == 'channels':
            if args['action'] == 'list':
                result['channels'] = [dict(id='probe', revision=HASH, generation='usb-1')]
            else:
                result.update(action='call' if args['action'] == 'status' else args['action'],
                              request_id=args['request_id'], state='completed', session_id=SESSION)
        elif route == 'capabilities':
            result.update(station.capabilities)
        elif route == 'input-owner':
            owner = dict(scope='channel', channel='adb', serial=BOARDS[0]['serial'],
                         connection_id=BOARDS[0]['connection_id'], generation=2, state='active')
            if 'channel' in args:
                result.update(channel=args['channel'], input_owner=owner if args['channel'] == 'adb' else None)
            else:
                result.update(input_owner=None, channel_owners={'adb': [owner]})
        elif route == 'logs':
            result['boots'] = [{'id': 'first'}]
        elif route.startswith('artifact-') and route != 'artifact-download':
            result['artifact'] = dict(id=ARTIFACT, size=len(FILE), sha256=HASH, received=station.received)
        elif route == 'task' and 'commands_after' in args:
            result['task'] = dict(id=TASK, kind='command-session', state='failed', outcome='unknown',
                                  result=dict(command_count=3, successful_commands=2, unknown_commands=1))
            result['command_page'] = dict(commands=[dict(id='3' * 24, request_id=REQUEST, index=3,
                                                         outcome='unknown', exit_code=None, cleanup_confirmed=False)],
                                          next_after=3, has_more=False)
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
        # Cover additions separately without rewriting the standalone snapshot.
        additions = {'input-owner', 'flash-targets', 'flash-probe', 'flash-identify', 'flash-disks', 'flash-download'}
        additions.update(CHANNEL_REQUESTS)
        if sys.platform in ('linux', 'darwin'):
            additions.add('pty')
        self.assertEqual(set(command_set) | additions, set(re.findall(r'^  ([a-z][a-z-]*) +', help_text, re.M)))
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

        self.check_usb_only(server, base[:2], env)
        self.check_channels(server, base[:2], env)
        for channel in ('', 'adb', 'serial'):
            with self.subTest(command='input-owner', channel=channel):
                server.calls = []
                options = ['--channel', channel] if channel else []
                raw = subprocess.check_output([GATEWAY, 'station-cli', *base, 'input-owner', *options],
                                              env=env, timeout=10, text=True)
                self.assertEqual([call[:2] for call in server.calls], [['GET', 'devices'], ['GET', 'input-owner']])
                expected = dict(key=BOARDS[0]['key'], serial=BOARDS[0]['serial'])
                if channel:
                    expected.update(scope='channel', channel=channel)
                self.assertEqual(server.calls[-1][2], expected)
                receipt = json.loads(raw)
                if channel:
                    self.assertEqual(receipt['channel'], channel)
                    self.assertEqual(receipt['input_owner'] is not None, channel == 'adb')
                else:
                    self.assertIsNone(receipt['input_owner'])
                    self.assertEqual(receipt['channel_owners']['adb'][0]['generation'], 2)

        with self.subTest(command='task command history'):
            server.calls = []
            out = subprocess.check_output([GATEWAY, 'station-cli', *base, 'task', TASK, '--commands-after', '2',
                                          '--commands-limit', '1'], env=env, timeout=10, text=True)
            self.assertEqual([call[:2] for call in server.calls], [['GET', 'devices'], ['GET', 'task']])
            query = server.calls[-1][2]
            self.assertEqual((query['id'], query['commands_after'], query['commands_limit']), (TASK, '2', '1'))
            page = json.loads(out)['command_page']
            self.assertEqual((page['next_after'], page['has_more']), (3, False))
            row = page['commands'][0]
            self.assertEqual((row['request_id'], row['outcome'], row['exit_code'], row['cleanup_confirmed']),
                             (REQUEST, 'unknown', None, False))

    def check_channels(self, server, base, env):
        client = 'cli-' + hashlib.sha256(b'agent').hexdigest()
        for command, request in CHANNEL_REQUESTS.items():
            with self.subTest(command=command):
                server.calls = []
                args = [GATEWAY, 'station-cli', *base, command]
                for key, value in request.items():
                    if key != 'action':
                        args.extend(['--' + key.replace('_', '-'), json.dumps(value) if key == 'params' else str(value)])
                receipt = json.loads(subprocess.check_output(args, env=env, timeout=10))
                self.assertEqual(server.calls, [['POST', 'channels', dict(request, actor='agent', client_id=client)]])
                if command == 'channels':
                    self.assertEqual(receipt['channels'], [dict(id='probe', revision=HASH, generation='usb-1')])
                else:
                    action = 'call' if command == 'channel-request' else request['action']
                    self.assertEqual((receipt['action'], receipt['request_id'], receipt['state'], receipt['session_id']),
                                     (action, request['request_id'], 'completed', SESSION))

    def check_usb_only(self, server, base, env):
        server.target = dict(target_id='3' * 24, generation='4' * 24)
        target = dict(target_id='3' * 24, target_generation='4' * 24)
        board = dict(target, serial='SN1')
        read = ['--target-id', target['target_id'], '--target-generation', target['target_generation']]
        verified = read + ['--serial', 'SN1', '--request-id', REQUEST]
        bound = verified + ['--binding-revision', '1']
        request = dict(board, request_id=REQUEST, actor='agent')
        url = 'https://example.test/image.zip'
        caps = ['GET', 'flash-capabilities', board]
        preview = dict(request, artifact_id=ARTIFACT, target_storage='usb:1', media_id=HASH,
                       verify='required', selections=[], binding_revision=1)
        cases = [
            ('flash-targets', [], [['GET', 'flash-discover', {}]]),
            ('flash-probe', read, [['POST', 'flash-target', dict(target, actor='agent')]]),
            ('flash-identify', read + ['--request-id', REQUEST],
             [['POST', 'flash-target', dict(target, request_id=REQUEST, action='eeprom-read', actor='agent')]]),
            ('flash-download', verified + ['--image-url', url, '--sha256', HASH],
             [caps, ['POST', 'image-download', dict(request, url=url, sha256=HASH)]]),
            ('flash-disks', bound + ['--removable'],
             [caps, ['POST', 'task-start', dict(request, kind='nor-backup', binding_revision=1,
                                                read_system=True, inventory_only=True, removable=True,
                                                include_versions=False)]]),
            ('flash-start', [TASK] + bound,
             [caps, ['POST', 'task-start', dict(request, plan_id=TASK, binding_revision=1, kind='flash')]]),
        ]
        for mode in ('boot-card', 'production-card'):
            cases.append(('flash-plan', bound + ['--mode', mode, '--artifact', ARTIFACT, '--target-storage', 'usb:1',
                                                '--media-id', HASH, '--verify', 'required'],
                          [caps, ['POST', 'flash-plan', dict(preview, mode=mode)]]))
        for command, args, expected in cases:
            with self.subTest(command=command, scope='usb', args=args):
                server.calls = []
                out = subprocess.run([GATEWAY, 'station-cli', *base, command, *args],
                                     env=env, capture_output=True, timeout=10, text=True)
                self.assertEqual(server.calls, expected)
                self.assertEqual(out.returncode, 0, (out.stdout + out.stderr)[:500])
                data = json.loads(out.stdout)
                if '--request-id' in args:
                    self.assertEqual((data['task']['id'], data['task']['request_id']), (TASK, REQUEST))

    @unittest.skipUnless(sys.platform in ('linux', 'darwin'), 'Unix pseudo-terminal')
    def test_pty_stream_keeps_the_selected_connection(self):
        for receipt, message in [('ok', 'disconnected'), ('partial', 'not fully confirmed'),
                                 ('lost', 'inspect the original session')]:
            with self.subTest(receipt=receipt):
                self.check_pty_stream(receipt, message)

    def check_pty_stream(self, receipt, message):
        class TerminalHandler(Handler):
            def do_GET(self):
                url = urlsplit(self.path)
                if url.path == '/api/devices':
                    return self.reply(dict(devices=BOARDS))
                if url.path != '/api/session':
                    return self.send_error(404)
                args = dict(parse_qsl(url.query))
                requests.append(args)
                # Offset zero starts with existing history. Only the bytes
                # following the first tail read should reach the new port.
                offset = int(args['off'])
                data = b'x' if args['window'] == 'tail' else b'\xff\x00hi' if offset == 1 else b''
                if received and receipt != 'ok':
                    # The failed sender cancels any outstanding long poll.
                    stopped.wait(2)
                    self.close_connection = True
                    return
                if not data:
                    stopped.wait(0.05)
                self.reply(dict(key=BOARDS[0]['key'], sid='serial', off=offset + len(data),
                                alive=not stopped.is_set(), data_b64=base64.b64encode(data).decode()))

            def do_POST(self):
                if self.path != '/api/session-send':
                    return self.send_error(404)
                data = json.loads(self.rfile.read(int(self.headers['Content-Length'])))
                requests.append(data)
                chunk = base64.b64decode(data['data_b64'], validate=True) if 'data_b64' in data else data['data'].encode()
                received.extend(chunk)
                if receipt == 'lost':
                    self.close_connection = True
                    return
                if receipt == 'partial':
                    return self.reply(dict(written=len(chunk) - 1))
                self.reply(dict(written=len(chunk)))
                if len(received) >= 3:
                    stopped.set()

            def reply(self, packet):
                body = json.dumps(dict(packet, ok=True)).encode()
                self.send_response(200)
                self.send_header('Content-Length', str(len(body)))
                self.end_headers()
                self.wfile.write(body)

        received, requests = bytearray(), []
        stopped = threading.Event()
        env = {k: v for k, v in os.environ.items() if not k.startswith(('DECKLAB_', 'SERIALD_'))}
        env['NO_PROXY'] = env['no_proxy'] = '127.0.0.1'
        with HTTPServer(('127.0.0.1', 0), TerminalHandler) as server:
            thread = threading.Thread(target=server.serve_forever, kwargs={'poll_interval': 0.02})
            thread.start()
            try:
                args = [GATEWAY, 'station-cli', '--url', 'http://127.0.0.1:%d' % server.server_port,
                        '--device', 'Port:LAB1', 'pty', '--write']
                with subprocess.Popen(args, env=env, stdout=subprocess.PIPE, stderr=subprocess.PIPE) as process:
                    try:
                        self.assertTrue(select.select([process.stdout], [], [], 5)[0])
                        line = process.stdout.readline()
                        if not line:
                            self.fail(process.communicate(timeout=5)[1].decode())
                        event = json.loads(line)
                        self.assertTrue(event['forward_input'])
                        path = event['path']
                        self.assertRegex(path, r'^/dev/ttys[0-9]+$' if sys.platform == 'darwin' else r'^/dev/pts/[0-9]+$')
                        fd = os.open(path, os.O_RDWR | os.O_NOCTTY | os.O_NONBLOCK)
                        try:
                            self.assertTrue(select.select([fd], [], [], 5)[0])
                            self.assertEqual(os.read(fd, 64), b'\xff\x00hi')
                        finally:
                            os.close(fd)
                        # Closing a local client must not end the stream.
                        fd = os.open(path, os.O_RDWR | os.O_NOCTTY | os.O_NONBLOCK)
                        try:
                            self.assertEqual(os.write(fd, b'\xff\x00\r'), 3)
                            stdout, stderr = process.communicate(timeout=5)
                            self.assertEqual((process.returncode, stdout), (1, b''))
                            self.assertIn(message, json.loads(stderr)['error'])
                            # devfs can give a concurrent PTY the same name immediately.
                            # Check for hangup on our original client, not the pathname.
                            poller = select.poll()
                            poller.register(fd, select.POLLHUP)
                            self.assertTrue(any(flags & select.POLLHUP for _, flags in poller.poll(1000)))
                            self.assertEqual(os.read(fd, 1), b'')
                        finally:
                            os.close(fd)
                    finally:
                        if process.poll() is None:
                            process.kill()
            finally:
                stopped.set()
                server.shutdown()
                thread.join(3)
        self.assertEqual(received, b'\xff\x00\r')
        for request in requests:
            self.assertEqual(request['sid'], 'serial')
            for key in ('key', 'serial', 'connection_id'):
                self.assertEqual(request[key], BOARDS[0][key])
