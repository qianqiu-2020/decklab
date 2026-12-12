"""HTTPS client through the standalone Web and MCP entry to a simulated station."""
from contextlib import contextmanager, nullcontext
import json
import os
from pathlib import Path
import secrets
import ssl
import subprocess
from urllib.error import HTTPError
import sys
import tempfile
import threading
import unittest
from unittest import mock
from urllib.parse import urlencode
from urllib.request import Request, urlopen

from decklab_core import web
from decklab_core.hardware import HardwareBook
from decklab_core.web_tls import local_certificate
from tools.demo_native_web import web_process

BINARY = os.environ.get('DECKLAB_TEST_NATIVE_GATEWAY')


@contextmanager
def standalone(fixture):
    with tempfile.TemporaryDirectory(prefix='native-web-') as directory:
        root = Path(directory)
        cert, issuer = local_certificate(root / 'tls', ['127.0.0.1'])
        trust = ssl.create_default_context(cadata=issuer)
        password = secrets.token_urlsafe(32)
        settings = {'version': 1, 'environment': {'AUTH_TOKEN':password}, 'documents': {}}
        with (root / 'web-settings.json').open('x') as out:
            os.fchmod(out.fileno(), 0o600)
            json.dump(settings, out)
        with (fixture(root) if callable(fixture) else legacy(root, fixture)):
            with web_process(BINARY, root, tls=('--tls-cert', cert, '--tls-key', cert)) as (process, ready):
                url = 'https://127.0.0.1:%d' % ready['port']

                def request(path, payload=None, token=password):
                    data = None if payload is None else json.dumps(payload).encode()
                    req = Request(url + path, data, headers={
                        'Content-Type':'application/json', 'Authorization':'Bearer ' + token,
                        'Accept':'application/json, text/event-stream', 'MCP-Protocol-Version':'2025-11-25'})
                    with urlopen(req, timeout=25, context=trust) as resp:
                        return json.load(resp)

                def rpc(name, **args):
                    result = request('/mcp', {'jsonrpc':'2.0', 'id':1, 'method':'tools/call',
                                              'params':{'name':name, 'arguments':args}})
                    if 'error' in result:
                        raise AssertionError((name, result['error'].get('code')))
                    if result['result'].get('isError'):
                        raise AssertionError((name, result['result']['content'][0]['text'][:140]))
                    return result['result']['structuredContent']

                yield request, rpc
                if process.poll() is not None:
                    raise AssertionError('Web process stopped unexpectedly')


@contextmanager
def legacy(root, fixture):
    from decklab_core.httpd import BoundedThreadingUnixServer
    with BoundedThreadingUnixServer(str(root / 'decklab.sock'), web.Handler) as listener:
        listener.manager = fixture.manager
        worker = threading.Thread(target=listener.serve_forever, daemon=True)
        worker.start()
        try:
            yield
        finally:
            listener.shutdown()
            worker.join(5)


@unittest.skipUnless(BINARY and sys.platform == 'linux', 'requires native gateway and Unix sockets')
class NativeWebTests(unittest.TestCase):
    def test_private_collector_and_web_share_the_same_terminal_and_lease(self):
        from decklab_core import handoff
        from decklab_core.storage import Store
        import select

        @contextmanager
        def collector(root):
            directory = root / 'ports'
            directory.mkdir()
            key = 'fixture-uart'
            device = os.ttyname(slave)
            ident = os.stat(device)
            (directory / key).symlink_to(device)
            store = Store(root / 'registry.sqlite3')
            try:
                store.bind(dict(serial=serial, hostname='demo', serial_source='device-tree',
                                identity_status='confirmed'), key, device, label='fixture-a',
                           connection_id=secrets.token_hex(12))
            finally:
                store.close()
            path = root / 'collector-handoff.json'
            handoff.write(path, [dict(by_path=key, dev=device, serial=serial,
                                     identity=[ident.st_dev, ident.st_ino, ident.st_rdev])])
            env = {k:v for k, v in os.environ.items() if not k.startswith(('DECKLAB_', 'SERIALD_'))}
            with subprocess.Popen([BINARY, 'station-collector', '--base', root, '--by-path', directory],
                                  env=env, stdin=subprocess.DEVNULL, stdout=subprocess.PIPE) as collector:
                try:
                    self.assertTrue(json.loads(collector.stdout.readline(1024))['ready'])
                    self.assertEqual((root / 'decklab.sock').stat().st_mode & 0o777, 0o660)
                    yield
                finally:
                    collector.terminate()
                    try:
                        collector.wait(8)
                    except subprocess.TimeoutExpired:
                        collector.kill()
                        collector.wait()
            self.assertEqual(collector.returncode, 0)
            self.assertFalse((root / 'decklab.sock').exists())
            hint = handoff.consume(path)
            self.assertTrue(hint.eligible())
            self.assertEqual([entry['serial'] for entry in hint.connections], [serial])

        master, slave = os.openpty()
        self.addCleanup(os.close, master)
        self.addCleanup(os.close, slave)
        serial = 'BOARD-PTY'
        with standalone(collector) as (request, rpc):
            listing = request('/api/devices')
            self.assertFalse(listing['registry_degraded'])
            row, = listing['devices']
            self.assertEqual((row['key'], row['serial']), ('fixture-a', serial))
            connection = row['connection_id']
            via_mcp, = rpc('list_devices', compact=True)['devices']
            self.assertEqual(via_mcp['connection_id'], connection)
            self.assertEqual(rpc('list_terminal_sessions', device=serial)['sessions'][0]['sid'], 'serial')
            os.write(master, b'from PTY\r\n')
            packet = rpc('read_terminal', device=serial, connection_id=connection, wait_seconds=2)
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
            self.assertTrue(request('/api/session-send', send)['ok'])
            self.assertTrue(select.select([master], [], [], 1)[0])
            self.assertEqual(os.read(master, 1024), send['data'].encode())
            self.assertEqual(rpc('list_recorded_commands', device=serial)['commands'][0]['command'], 'echo demo')

    def test_download_single_dispatch_and_shared_history(self):
        from test_native_flash_calibration import NativeFlashCalibrationTests, SERIAL

        entity = 'button.board_2_fastboot_mode'
        slot = dict(serial=SERIAL, name='Fixture', area='', allow_agent=False, entities={'enter-download': entity})
        network = {'https://controller.example.test': {'secret_token':'dummy', 'slots':{'fixture/2':slot}}}
        presses = []

        def controller(url, token, path, data):
            if path == '/api/states/' + entity:
                return {'entity_id':entity, 'state':'idle'}
            self.assertEqual((path, data), ('/api/services/button/press', {'entity_id':entity}))
            presses.append(path)
            fixture.executor.candidates[0]['device']['usb_address'] += 1
            return []

        with NativeFlashCalibrationTests().station() as fixture, standalone(fixture) as (request, rpc), \
                mock.patch('decklab_core.ha_slots.inventory', return_value={'fixture/2':slot}), \
                mock.patch('decklab_core.ha_slots.home_assistant_session', side_effect=lambda *_: nullcontext()), \
                mock.patch('decklab_core.ha_slots.request', side_effect=controller):
            fixture.manager.hardware = HardwareBook({'home_assistant':network, 'boards':{}})
            arguments = dict(serial=SERIAL, request_id='native-web-download-1')
            result = rpc('enter_bound_board_download', **arguments)
            self.assertTrue(result['ok'] and result['entered'])
            task = request('/api/task?' + urlencode({**arguments, 'lookup_actor':'web'}))['task']
            self.assertEqual(task['id'], result['task_id'])
            self.assertRegex(task['client_id'], r'^mcpc-[0-9a-f]{16}$')
            self.assertTrue(task['result']['serial_evidence']['verified'])
            self.assertEqual(task['result']['serial_evidence']['target_generation'],
                             result['flash_target']['target_generation'])
            self.assertEqual(rpc('get_task', request_id=arguments['request_id'])['task'], task)
            self.assertEqual(rpc('get_task', task_id=task['id'])['task'], task)
            self.assertEqual([r['id'] for r in rpc('list_tasks')['tasks']].count(task['id']), 1)
            self.assertEqual(presses, ['/api/services/button/press'])

    def test_exact_scope_projection(self):
        from test_connection_access import protected_connection
        from tools.contract_snapshot import tool_catalog
        contract = tool_catalog()
        with protected_connection() as fixture, standalone(fixture) as (request, _):
            payload = {'jsonrpc':'2.0', 'id':1, 'method':'tools/list', 'params':{}}
            tools = {t['name'] for t in request('/mcp', payload)['result']['tools']}
            self.assertTrue({'list_devices','list_tasks','enter_bound_board_download'} <= tools)
            self.assertLessEqual(tools, {t['name'] for t in contract['tools']})
            for scope in ('all','device','connection'):
                for role in ('observer','operator','maintainer'):
                    with self.subTest(scope=scope, role=role):
                        options = {'scope':scope, 'role':role, 'serial':'demo', 'key':fixture.device.key,
                                   'connection_id':fixture.device.connection_id}
                        grant = request('/api/agent-share', options)
                        try:
                            scoped = request('/mcp', payload, grant['token'])['result']['tools']
                            hidden = set(contract['ownerTools']) | set(contract['toolExclusions'][scope+':'+role])
                            self.assertEqual({t['name'] for t in scoped}, tools-hidden)
                        finally:
                            request('/api/agent-revoke', {'id':grant['grant']['id']})
