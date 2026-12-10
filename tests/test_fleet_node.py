"""Outbound work delivery with real collector routes, SQLite leases and an isolated fake serial writer."""
import base64
from contextlib import ExitStack, closing
from email.message import Message
from http.client import HTTPConnection
import io
import json
import os
from pathlib import Path
import secrets
import sys
import tempfile
import threading
import time
from concurrent.futures import ThreadPoolExecutor
from types import SimpleNamespace
import unittest
from unittest import mock
from urllib.parse import urlsplit

from decklab_core import web
from decklab_core.board_ownership import ownership_for
from decklab_core.devices import Manager
from decklab_core.fleet_node import FleetNode, center_origin
from decklab_core.fleet_node_execution import FleetError, StationExecutor
from decklab_core.results import response
from decklab_core.storage import Store


class Collector:
    def __init__(self, manager, devices):
        self.manager = manager
        self.devices = devices
        self.calls = []
        self.lose_after = ''
        self.strip_fleet_header = False

    def connection(self, timeout):
        def send(method, route, body, headers):
            path = urlsplit(route).path
            self.calls.append((path, method))
            if path == '/api/devices':
                result, status = json.dumps({'devices': self.devices}).encode(), 200
            else:
                handler = web.Handler.__new__(web.Handler)
                handler.server = SimpleNamespace(manager=self.manager)
                handler.headers = Message()
                for name, value in {**headers, 'Content-Length': str(len(body or b''))}.items():
                    handler.headers[name] = value
                if self.strip_fleet_header:
                    del handler.headers['X-DeckLab-Fleet']
                handler.path = route
                handler.rfile, handler.wfile = io.BytesIO(body or b''), io.BytesIO()
                handler.send_response = mock.Mock()
                handler.send_header, handler.end_headers = mock.Mock(), mock.Mock()
                if method == 'POST':
                    handler.do_POST()
                else:
                    handler.do_GET()
                status = handler.send_response.call_args.args[0]
                result = handler.wfile.getvalue()
            if path == self.lose_after:
                self.lose_after = ''
                raise TimeoutError()
            conn.getresponse = lambda: SimpleNamespace(status=status, read=io.BytesIO(result).read,
                getheader=lambda name: str(len(result)) if name == 'Content-Length' else None)
        conn = SimpleNamespace(request=send, close=lambda: None)
        return conn


class FleetNodeTests(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.base = Path(temp.name)
        self.store = Store(str(self.base / 'registry.sqlite3'))
        self.addCleanup(self.store.close)
        self.store.bind({'serial': 'FLEET-TEST', 'serial_source': 'eeprom-onie', 'identity_status': 'confirmed'},
                        'fake-usb', 'fake-tty', 'board')
        self.manager = Manager(self.store)
        self.addCleanup(self.manager.close)
        self.device = self.manager.resolve('board')
        self.device.fd, self.device.present = 98765, True
        self.sn, self.cid = self.device.serial, self.device.connection_id
        self.rows = [{'key': 'board', 'serial': self.sn, 'connection_id': self.cid, 'alive': True,
                      'info': {'identity_status': 'confirmed', 'model': 'Example A'}}]
        self.collector = Collector(self.manager, self.rows)
        self.enroll_calls = []
        def transport(url, route, token, body):
            self.enroll_calls.append((url, route, token, body))
            return {'node_id': 'f' * 32}
        self.node = FleetNode(self.base, self.collector.connection, transport=transport)
        self.addCleanup(self.node.close)
        self.node.start = lambda: self.node
        self.aid = secrets.token_hex(16)
        self.invite = secrets.token_urlsafe(32)

    def register(self):
        self.node.enroll('https://center.example.test', self.invite, 'Test station')
        self.node.configure(paused=False, share_all=False, shared_serials=[self.sn], revision=1)
        self.executor = StationExecutor(self.node._db, self.collector.connection, self.node._lock)

    def test_internal_bootstrap_keeps_the_original_registration_after_lost_response(self):
        path = self.base / 'fleet-bootstrap.json'
        path.write_text(json.dumps({'station_name': 'Test station', 'registration_code': self.invite}))
        path.chmod(0o600)
        origin = 'https://center.example.test'
        with mock.patch('decklab_core.fleet_node.packaged_internal', return_value=True), \
                mock.patch('decklab_core.fleet_node.deployment_center', return_value=(origin, None)):
            node = FleetNode(self.base, self.collector.connection, transport=mock.Mock(side_effect=[FleetError('reply lost', 502),
                {'node_id': 'a' * 32}]))
        self.addCleanup(node.close)
        node.start = lambda: node
        node._bootstrap()
        self.assertTrue(path.is_file())
        self.assertFalse(node.snapshot()['enrolled'])
        node._retry_bootstrap_at = 0
        node._bootstrap()
        self.assertFalse(path.exists())
        self.assertEqual(node.snapshot()['node_id'], 'a' * 32)
        first, retry = node.transport.call_args_list
        self.assertEqual(first, retry)
        self.assertEqual(first.args[:3], (origin, '/api/fleet/enroll', self.invite))
        self.assertNotIn('token', node.snapshot())
        self.assertFalse(node.snapshot()['share_all'])

    def test_self_enrollment_recovers_using_the_same_station_token(self):
        origin = 'https://center.example.test'
        transport = mock.Mock(side_effect=[FleetError('reply lost', 502), {'node_id': 'a' * 32}])
        with mock.patch('decklab_core.fleet_node.packaged_internal', return_value=True), \
                mock.patch('decklab_core.fleet_node.deployment_center', return_value=(origin, None)):
            node = FleetNode(self.base, self.collector.connection, transport=transport)
        self.addCleanup(node.close)
        node.start = lambda: node
        with self.assertRaises(FleetError):
            node.self_enroll('ZhangSan')
        result = node.self_enroll('zhangsan')
        first, retry = transport.call_args_list
        self.assertEqual(first, retry)
        self.assertEqual(first.args[:2], (origin, '/api/fleet/self-enroll'))
        self.assertEqual(first.args[3], {'name': 'zhangsan'})
        self.assertTrue(result['self_enrolled'])
        self.assertNotIn('token', result)

    def test_self_enrolled_station_corrects_its_name_at_the_center(self):
        origin = 'https://center.example.test'
        transport = mock.Mock(side_effect=[{'node_id': 'a' * 32}, FleetError('in use', 409, 'station-name-in-use'),
                                           {'name': 'temperature'}])
        with mock.patch('decklab_core.fleet_node.packaged_internal', return_value=True), \
                mock.patch('decklab_core.fleet_node.deployment_center', return_value=(origin, None)):
            node = FleetNode(self.base, self.collector.connection, transport=transport)
        self.addCleanup(node.close)
        node.start = lambda: node
        enrolled = node.self_enroll('tempreture')
        with self.assertRaises(FleetError) as stale:
            node.rename('temperature', enrolled['revision'] - 1)
        self.assertEqual(stale.exception.status, 409)
        with self.assertRaisesRegex(FleetError, '已被占用'):
            node.rename('lisi', enrolled['revision'])
        self.assertEqual(node.snapshot()['name'], 'tempreture')
        renamed = node.rename(' Temperature ', enrolled['revision'])
        self.assertEqual(transport.call_args.args[1:], ('/api/fleet/self-rename', transport.call_args.args[2], {'name': 'temperature'}))
        self.assertEqual((renamed['name'], renamed['revision']), ('temperature', enrolled['revision'] + 1))
        self.assertEqual(node.certificate_identity(), (origin, 'a' * 32))

    def test_only_self_enrolled_stations_rename(self):
        transport = mock.Mock(return_value={'node_id': 'a' * 32})
        node = FleetNode(self.base, self.collector.connection, transport=transport)
        self.addCleanup(node.close)
        node.start = lambda: node
        enrolled = node.enroll('https://center.example.test', self.invite, 'Firmware bench')
        with self.assertRaises(FleetError) as refused:
            node.rename('bench', enrolled['revision'])
        self.assertEqual(refused.exception.status, 409)
        self.assertEqual(transport.call_count, 1)

    def cmd(self, op, args=None):
        return {'command_id': secrets.token_hex(16), 'allocation_id': self.aid, 'resource_id': self.sn,
                'serial': self.sn, 'connection_id': self.cid, 'kind': op, 'args': args or {}}

    def send(self, cmd):
        return self.executor.process(cmd, self.node._config_locked)

    def claim(self, cap=None):
        return self.cmd('claim', {'ttl': 90, 'project': 'test', 'capabilities': cap or ['serial']})

    def test_web_cookie_and_agent_keep_the_original_lease_and_audit_actor(self):
        from cryptography.hazmat.primitives import serialization
        from cryptography.hazmat.primitives.asymmetric.ed25519 import Ed25519PrivateKey
        from decklab_core.agent_grants import AgentGrantStore
        from decklab_core.control_server import ControlHandler
        from decklab_core.fleet_maintenance import COOKIE
        from decklab_core.httpd import BoundedThreadingTCPServer
        from decklab_core.mcp_host import MCPHost
        from decklab_core.native_mcp import ToolRegistry
        from decklab_mcp import Adapter, Settings

        self.register()
        self.node.configure(paused=False, share_all=False, shared_serials=[self.sn],
                            maintenance_serials=[self.sn], revision=self.node.snapshot()['revision'])
        self.assertEqual(self.send(self.claim())['status'], 'ok')
        original = ownership_for(self.manager).current(self.sn)
        grant_store = AgentGrantStore(':memory:')
        self.addCleanup(grant_store.close)
        node = self.node
        confirmed = True
        station = 'https://station.example.test'
        signer = Ed25519PrivateKey.generate()
        encode = lambda data: base64.urlsafe_b64encode(data).rstrip(b'=').decode('ascii')

        def verify_lease(url, route, token, body):
            if route == '/api/fleet/maintenance-key':
                public = signer.public_key().public_bytes(serialization.Encoding.Raw, serialization.PublicFormat.Raw)
                return {'algorithm': 'Ed25519', 'public_key': encode(public)}
            self.assertEqual(route, '/api/fleet/maintenance-allocations/' + self.aid)
            if not confirmed:
                raise FleetError('分配正在释放', 409, 'maintenance-lease-inactive')
            return {'expires': int(original['expires'])}
        node.transport = verify_lease

        class Workbench(ControlHandler):
            auth_token = 'demo-workbench-owner'
            trust_loopback = False
            require_login = True
            def _tls_cookie(self):
                return True
            def _collector_connection(self, timeout):
                return collector.connection(timeout)

        collector = self.collector
        Workbench.grant_store = grant_store
        server = BoundedThreadingTCPServer(('127.0.0.1', 0), Workbench)
        server.fleet_node = node
        thread = threading.Thread(target=server.serve_forever, kwargs={'poll_interval': .01}, daemon=True)
        thread.start()
        self.addCleanup(server.server_close)
        self.addCleanup(thread.join, 5)
        self.addCleanup(server.shutdown)
        url = 'http://127.0.0.1:%d' % server.server_address[1]
        tools = ToolRegistry(Adapter(Settings(url)))
        gateway = os.environ.get('DECKLAB_TEST_NATIVE_GATEWAY')
        if gateway:
            with mock.patch('decklab_core.mcp_host.BASE', str(self.base)):
                host = MCPHost(url, demo_gateway=Path(gateway))
            self.addCleanup(host.close)
            self.assertTrue(host.start(), host.error)
            server.mcp_host = host

        def auth(purpose):
            now = int(time.time())
            claims = {'version': 2, 'issuer': node.snapshot()['center_url'], 'project': 'test',
                      'node_id': node.snapshot()['node_id'], 'resource_id': self.sn, 'serial': self.sn,
                      'connection_id': self.cid, 'station_origin': station, 'purpose': purpose,
                      'role': 'maintainer', 'nonce': encode(secrets.token_bytes(24)), 'issued': now,
                      'expires': now + 90, 'allocation_id': self.aid}
            message = 'decklab-fleet-v2.' + encode(json.dumps(claims).encode())
            ticket = message + '.' + encode(signer.sign(message.encode('ascii')))
            if purpose == 'web':
                with self.assertRaises(FleetError):
                    node.redeem_maintenance(ticket, 'mcp', station, grant_store)
            return node.redeem_maintenance(ticket, purpose, station, grant_store)

        browser_token, browser = auth('web')
        mcp_token, mcp = auth('mcp')
        self.assertNotEqual(browser['actor'], mcp['actor'])

        def send(token, purpose, key='board'):
            with closing(HTTPConnection(*server.server_address, timeout=3)) as client:
                headers = {'Content-Type': 'application/json'}
                if purpose == 'web':
                    headers.update(Cookie=f'{COOKIE}={token}', Origin='https://127.0.0.1:%d' % server.server_address[1])
                else:
                    headers['Authorization'] = 'Bearer ' + token
                client.request('POST', '/api/session-send', json.dumps({
                    'key': key, 'sid': 'serial', 'data': 'test input'}), headers)
                reply = client.getresponse()
                return reply.status, json.loads(reply.read())

        def mcp_send(token):
            arguments = {'device': 'board', 'sid': 'serial', 'data': 'agent input'}
            authorization = 'Bearer ' + token
            if not gateway:
                return tools.call('send_input', arguments, authorization, False)
            with closing(HTTPConnection(*server.server_address, timeout=5)) as client:
                client.request('POST', '/mcp', json.dumps({'jsonrpc': '2.0', 'id': 1, 'method': 'tools/call',
                    'params': {'name': 'send_input', 'arguments': arguments}}), {
                    'Accept': 'application/json, text/event-stream', 'Content-Type': 'application/json',
                    'MCP-Protocol-Version': '2025-11-25', 'Authorization': authorization})
                reply = client.getresponse()
                self.assertEqual(reply.status, 200)
                return json.loads(reply.read())['result']

        with (mock.patch.object(self.device, '_write', return_value=(True, '')) as effect,
              mock.patch.object(self.device, 'record_input') as audit):
            status, result = send(browser_token, 'web')
            self.assertEqual(status, 200, result)
            agent_result = mcp_send(mcp_token)
            self.assertTrue(agent_result['structuredContent']['ok'], agent_result)
            self.assertEqual(ownership_for(self.manager).current(self.sn), original)
            self.assertEqual([entry.args[1] for entry in audit.call_args_list], [browser['actor'], mcp['actor']])
            opened = self.send(self.cmd('terminal-open', {'channel': 'serial'}))
            self.assertEqual(opened['status'], 'ok', opened)
            sent = self.send(self.cmd('terminal-write', {'session_id': 'serial', 'text': 'forwarded input'}))
            self.assertEqual(sent['status'], 'ok', sent)
            self.assertEqual(audit.call_args.args[1], original['actor'])
            self.assertEqual(self.send(self.cmd('terminal-close', {'session_id': 'serial'}))['status'], 'ok')
            self.assertEqual(send(browser_token, 'web', 'different-board')[0], 409)
            confirmed = False
            status, result = send(mcp_token, 'mcp')
            self.assertEqual((status, result['code']), (409, 'maintenance-lease-inactive'))
            self.assertEqual(effect.call_count, 3)

    def test_reads_the_original_task_serial_archive_in_utf8_pages(self):
        from decklab_core.fleet_node_execution import TASK_LOG_PAGE_BYTES

        self.register()
        self.assertEqual(self.send(self.claim())['status'], 'ok')
        actor, = self.node._db.execute('SELECT actor FROM allocations WHERE id=?', (self.aid,)).fetchone()
        tasks = self.manager.tasks.store
        target = [{'serial': self.sn, 'connection_id': self.cid}]
        now = int(time.time())
        with mock.patch('decklab_core.tasks.time.time', return_value=now):
            task_id = tasks.create('identify', actor, '', target)
            other = tasks.create('identify', actor, '', target)
        with self.node._db:
            self.node._db.execute('INSERT INTO jobs VALUES(?,?)', (self.aid, task_id))
        args = {'task_id': task_id}
        self.assertEqual(self.send(self.cmd('task-serial-log', args))['result']['code'], 'task-not-finished')
        self.assertEqual(self.send(self.cmd('task-serial-log', {'task_id':other}))['status'], 'failed')
        with mock.patch('decklab_core.tasks.time.time', return_value=now + 5):
            tasks.update(task_id, 'completed')

        def line(at, data):
            return time.strftime('%Y-%m-%d %H:%M:%S', time.localtime(at)) + '  ' + data + '\n'

        capture = self.base / time.strftime('serial-%Y%m%d.log', time.localtime(now))
        expected = line(now + 1, 'x' * (TASK_LOG_PAGE_BYTES - 22) + '板卡归档')
        capture.write_text(line(now - 1, 'before') + expected + line(now + 6, 'after'), encoding='utf-8')
        with mock.patch.object(self.device, 'stable_dir', return_value=str(self.base)):
            first = self.send(self.cmd('task-serial-log', args))
            self.assertEqual(first['status'], 'ok', first)
            self.assertEqual(first['result']['next']['offset'], TASK_LOG_PAGE_BYTES - 1)
            following = {**args, 'cursor':first['result']['next']}
            second = self.send(self.cmd('task-serial-log', following))
            self.assertEqual(second['status'], 'ok', second)
            self.assertEqual(first['result']['data'] + second['result']['data'], expected)
            self.assertIsNone(second['result']['next'])
            capture.write_text(line(now + 2, 'changed'), encoding='utf-8')
            self.assertEqual(self.send(self.cmd('task-serial-log', following))['result']['code'], 'archive-changed')
            self.collector.lose_after = '/api/logs'
            failed = self.send(self.cmd('task-serial-log', args))
            self.assertEqual((failed['status'], failed['result']['code']), ('failed', 'collector-read-unavailable'))

    def test_unenroll_keeps_registration_until_exact_center_ack_and_preserves_receipts(self):
        self.register()
        prior = self.node.snapshot()
        secret = self.node._config_locked()['token']
        with self.node._db:
            self.node._db.execute("INSERT INTO commands(id,signature,allocation,kind,receipt) VALUES(?,?,?,?,?)",
                                  ('old-command', 'signature', 'old-allocation', 'release', '{}'))

        def rejected(*_):
            raise FleetError('old center', 404)

        self.node.transport = rejected
        with self.assertRaisesRegex(FleetError, '中心版本不支持'):
            self.node.unenroll(prior['revision'])
        self.assertEqual(self.node.snapshot(), prior)
        self.node.transport = lambda *_: {'node_id':'0' * 32, 'retired':True}
        with self.assertRaisesRegex(FleetError, '未确认退出'):
            self.node.unenroll(prior['revision'])
        self.assertEqual(self.node._config_locked()['token'], secret)

        sent = []

        def retired(origin, route, token, request):
            sent.append((origin, route, token, request))
            return {'node_id':prior['node_id'], 'retired':True}

        self.node.transport = retired
        state = self.node.unenroll(prior['revision'])
        self.assertEqual(sent, [('https://center.example.test', '/api/fleet/unenroll', secret,
                                 {'node_id':prior['node_id']})])
        self.assertFalse(state['enrolled'])
        self.assertEqual(state['shared_serials'], [])
        self.assertNotIn('token', self.node._config_locked())
        self.assertEqual(tuple(self.node._db.execute('SELECT receipt,pending FROM commands').fetchone()), ('{}', 0))

    def test_unenroll_retains_unsettled_local_allocation_without_center_request(self):
        self.register()
        prior = self.node.snapshot()
        grant = self.send(self.claim())
        self.assertEqual(grant['status'], 'ok')

        def touched(*_):
            self.fail('retirement sent while application still owned the board')

        self.node.transport = touched
        with self.assertRaisesRegex(FleetError, '查清原中心分配'):
            self.node.unenroll(prior['revision'])
        self.assertEqual(self.node.snapshot(), prior)
        self.assertIsNotNone(ownership_for(self.manager).current(self.sn))

    def test_idle_install_without_db_and_registration_retry_same_private_secret(self):
        self.assertFalse(self.node.start().snapshot()['enrolled'])
        self.assertFalse(self.node.path.exists())
        deliver = self.node.transport
        def lost(*args):
            deliver(*args)
            raise FleetError('unknown', 502)
        self.node.transport = lost
        with self.assertRaises(FleetError):
            self.node.enroll('https://center.example.test', self.invite, 'Test station')
        self.node.transport = deliver
        self.register()
        self.assertEqual(self.enroll_calls[0], self.enroll_calls[1])
        self.assertNotIn(self.invite, self.node.path.read_bytes().decode('ascii', 'ignore'))
        self.assertNotIn('token', self.node.snapshot())
        if os.name == 'posix':
            self.assertEqual(self.node.path.stat().st_mode & 0o777, 0o600)
        with self.assertRaises(FleetError) as stale:
            self.node.configure(paused=True, share_all=True, shared_serials=[], revision=1)
        self.assertEqual(stale.exception.status, 409)
        self.assertFalse(self.node.snapshot()['share_all'])

    def test_sync_acknowledges_the_revision_sent_before_a_concurrent_edit(self):
        self.register()
        received = []

        def sync_transport(url, route, token, payload):
            received.append(payload['paused'])
            if len(received) == 1:
                self.node.configure(paused=True, share_all=False, shared_serials=[self.sn], revision=2)
            return {'commands': []}

        self.node.transport = sync_transport
        self.node.sync()
        pending = self.node.snapshot()
        self.assertEqual(pending['revision'], 3)
        self.assertEqual(pending['synced_revision'], 2)
        self.assertTrue(pending['paused'])
        self.node.sync()
        self.assertEqual(self.node.snapshot()['synced_revision'], 3)
        self.assertEqual(received, [False, True])

    def test_old_center_still_accepts_sync_without_board_presence(self):
        self.register()
        received = []

        def sync_transport(_url, _route, _token, payload):
            resource, = payload['resources']
            received.append((resource.get('present'), resource['available']))
            if 'present' in resource:
                raise FleetError('Unsupported field', 400, 'invalid-fields')
            return {'commands': []}

        self.node.transport = sync_transport
        self.node.sync()
        self.node.sync()
        self.assertEqual(received, [(True, True), (None, True), (None, True)])

    def test_sync_reports_connected_busy_board_and_removes_it_after_disconnect(self):
        self.register()
        inventories = []

        def sync_transport(_url, _route, _token, payload):
            inventories.append(payload['resources'])
            return {'commands': []}

        self.node.transport = sync_transport
        self.rows[0].update(input_owner={'id': 'owner'})
        self.node.sync()
        self.rows[0].update(alive=False)
        self.node.sync()
        busy, = inventories[0]
        self.assertEqual((busy['serial'], busy['present'], busy['available']), (self.sn, True, False))
        self.assertEqual(inventories[1], [])

    def test_legacy_inventory_accepts_verified_usb_without_a_uart(self):
        self.register()
        self.rows[0].update(alive=False, input_owner=None, usb_wiring={'adb': {'state': 'verified'}})
        board, = self.executor.inventory(self.node.snapshot())
        self.assertTrue(board['present'])
        self.assertIn('adb', board['capabilities'])
        self.rows[0]['usb_wiring']['adb']['state'] = 'last_verified'
        self.assertEqual(self.executor.inventory(self.node.snapshot()), [])

    def test_unverified_and_duplicate_serials_stay_private(self):
        self.register()
        self.rows.append({**self.rows[0], 'serial': 'SECRET'})
        self.assertEqual([r['id'] for r in self.executor.inventory(self.node.snapshot())], [self.sn])
        self.rows.append(dict(self.rows[0]))
        self.assertEqual(self.executor.inventory(self.node.snapshot()), [])
        self.rows.pop()
        self.rows[0]['info']['identity_status'] = 'provisional'
        self.assertEqual(self.executor.inventory(self.node.snapshot()), [])

    def test_shared_link_capabilities_follow_the_operation_not_the_adapter_name(self):
        self.register()
        self.rows[0].update(alive=False, input_owner=None, links={
            'debug_lan': {'label': 'Debug LAN', 'state': 'connected', 'capabilities': ['ssh', 'host-shell']},
            'relay': {'state': 'configured', 'capabilities': ['hardware-reset']},
        })
        resource, = self.executor.inventory(self.node.snapshot())
        self.assertTrue(resource['available'])
        self.assertEqual(resource['capabilities'], ['hardware-reset', 'ssh', 'ssh-command'])
        self.assertEqual(self.collector.calls, [('/api/devices', 'GET')])
        for cap in ('host-shell', 'serial', 'flash'):
            with self.subTest(cap=cap):
                denied = self.send(self.claim([cap]))
                self.assertEqual(denied['result']['code'], 'not-issued')
        self.assertFalse(any(route == '/api/input-claim' for route, _ in self.collector.calls))
        self.assertEqual(self.send(self.claim(['ssh-command']))['status'], 'ok')

    def test_invalid_links_do_not_fall_back_to_legacy_grants(self):
        self.register()
        self.rows[0].update(input_owner=None, ssh_settings={'saved': True}, flash_connected=True)
        malformed = {
            'missing': {'capabilities': ['ssh']},
            'invalid_state': {'state': [], 'capabilities': ['serial']},
            'ambiguous': {'state': 'ambiguous', 'capabilities': ['flash']},
            'no_list': {'state': 'connected', 'capabilities': {'hardware-reset': True}},
            'invalid_caps': {'state': 'connected', 'capabilities': [None, ['flash'], {'ssh': True}]},
            'wrong_link': 'adb',
        }
        for links in (None, [], {}, malformed):
            with self.subTest(links=links):
                self.rows[0]['links'] = links
                self.collector.calls.clear()
                self.assertEqual(self.executor.inventory(self.node.snapshot()), [])
                self.assertEqual(self.collector.calls, [('/api/devices', 'GET')])
                self.assertEqual(self.send(self.claim(['serial']))['status'], 'failed')
                self.assertFalse(any(route == '/api/input-claim' for route, _ in self.collector.calls))

    def test_station_without_links_uses_legacy_hardware_and_flash_queries(self):
        self.register()
        self.rows[0].update(input_owner=None, ssh_settings={'saved': True},
                            usb_wiring={'adb': {'state': 'verified'}})
        resource, = self.executor.inventory(self.node.snapshot())
        self.assertTrue(resource['available'])
        expected = {'serial', 'board-test', 'identify', 'adb-command', 'ssh-command'}
        self.assertTrue(expected.issubset(resource['capabilities']))
        self.assertIn(('/api/hardware', 'GET'), self.collector.calls)
        self.assertIn(('/api/flash-capabilities', 'GET'), self.collector.calls)

    def test_replicas_compare_revision_under_the_same_config_lock(self):
        other = FleetNode(self.base, self.collector.connection, transport=self.node.transport)
        self.addCleanup(other.close)
        self.register()
        revision = other.snapshot()['revision']
        def edit(pair):
            instance, name = pair
            try:
                instance.configure(revision=revision, paused=False, share_all=False, shared_serials=[name])
                return 'saved'
            except FleetError as error:
                return error.status
        with ThreadPoolExecutor(2) as workers:
            results = list(workers.map(edit, [(other, 'A'), (self.node, 'B')]))
        self.assertCountEqual(results, ['saved', 409])
        self.assertEqual(self.node.snapshot()['revision'], revision + 1)
        self.assertEqual(self.node.snapshot()['shared_serials'], other.snapshot()['shared_serials'])

    def test_acknowledged_transcript_outbox_expires_but_keeps_command_identity(self):
        self.register()
        self.node.transport = lambda *args: {'commands': []}
        cmd = self.cmd('terminal-read', {'session_id': 'serial'})
        with mock.patch.object(self.executor, 'execute', return_value={'data_b64': 'YWJj'}):
            read = self.send(cmd)
        self.node.sync()
        with self.node._db:
            self.node._db.execute('UPDATE commands SET acknowledged=? WHERE id=?',
                                  (int(time.time()) - 901, cmd['command_id']))
        self.node.sync()
        expired = self.send(cmd)
        self.assertEqual(expired['command_id'], read['command_id'])
        self.assertEqual(expired['result'], {'expired': True})

    def test_real_collector_lease_is_atomic_and_recovery_visible_after_lost_receipt(self):
        self.register()
        claim = self.claim()
        self.collector.lose_after = '/api/input-claim'
        receipt = self.send(claim)
        self.assertEqual(receipt['status'], 'ok', receipt)
        self.assertNotIn('token', json.dumps(receipt))
        owner = ownership_for(self.manager).current(self.sn)
        self.assertTrue(owner['actor'].startswith('fleet/test/'))
        self.assertEqual(self.send(claim), receipt)
        self.assertEqual(self.collector.calls.count(('/api/input-claim', 'POST')), 1)
        # Failure after collector COMMIT but before persisting our receipt.
        with self.node._db:
            self.node._db.execute('UPDATE commands SET receipt=NULL WHERE id=?', (claim['command_id'],))
        self.assertEqual(self.send(claim), receipt)
        self.assertEqual(ownership_for(self.manager).current(self.sn), owner)
        self.assertEqual(self.collector.calls.count(('/api/input-claim', 'POST')), 1)
        self.assertEqual(self.send(self.cmd('release'))['status'], 'ok')
        self.assertIsNone(ownership_for(self.manager).current(self.sn))
        self.assertEqual(self.send(self.claim())['status'], 'unknown')
        self.assertIsNone(ownership_for(self.manager).current(self.sn))

    def test_unconfirmed_claim_keeps_original_center_allocation_after_connection_changes(self):
        from tools.test_fleet_station import build_center_fixture, center, center_command, request

        self.register()
        database = self.base / 'center.sqlite3'
        binary = os.environ.get('DECKLAB_TEST_GO_CENTER') or build_center_fixture(self.base / 'center-runtime')
        runtime = ExitStack()
        self.addCleanup(runtime.close)
        port = runtime.enter_context(center(database, binary=binary))
        origin = f'http://127.0.0.1:{port}'
        project_token = center_command(binary, database, 'project-token', 'test')

        def enroll(name, pool):
            token = secrets.token_urlsafe(32)
            invite = center_command(binary, database, 'invite', 'test', '--pool', pool)
            reply = request(origin, '/api/fleet/enroll', {'name': name, 'token': token}, invite)
            return token, reply['node_id']

        def sync(token, state):
            return request(origin, '/api/fleet/sync', state, token)

        token, node = enroll('Original', 'rack')
        peer_token, _ = enroll('Ready peer', 'personal')
        inventory = self.executor.inventory(self.node.snapshot())
        state = {'paused': False, 'resources': inventory, 'receipts': []}
        peer = {'paused': False, 'receipts': [], 'resources': [
            {**inventory[0], 'id': 'ready-peer', 'serial': 'ready-peer'}]}
        sync(token, state)
        allocation = request(origin, '/api/fleet/allocations', {'request_id': 'original-claim', 'capabilities': ['serial']},
                             project_token)
        [claim] = sync(token, state)['commands']
        self.assertEqual(self.send(claim)['status'], 'ok')
        original_owner = ownership_for(self.manager).current(self.sn)
        self.assertIsNotNone(original_owner)
        # Stop after the collector committed its lease, but before the publisher
        # could return a receipt. Re-enumerate the attachment in advertised inventory.
        with self.node._db:
            self.node._db.execute('UPDATE commands SET receipt=NULL WHERE id=?', (claim['command_id'],))
        self.rows[0]['connection_id'] = 'replacement-connection'
        state['resources'] = self.executor.inventory(self.node.snapshot())
        sync(peer_token, peer)
        self.assertEqual(sync(token, state)['commands'], [claim])
        receipt = self.send(claim)
        sync(token, {**state, 'receipts': [receipt]})
        result = request(origin, '/api/fleet/allocations/' + allocation['allocation']['id'], token=project_token)['allocation']
        self.assertEqual((result['state'], result['node_id']), ('recovery', node))
        self.assertEqual(receipt['status'], 'unknown')
        self.assertEqual(receipt['result']['code'], 'lease-recovery')
        self.assertFalse(sync(peer_token, peer)['commands'])
        self.assertEqual(self.collector.calls.count(('/api/input-claim', 'POST')), 1)
        self.assertEqual(ownership_for(self.manager).current(self.sn), original_owner)

    def test_collector_blocks_claim_proof_over_public_proxy(self):
        self.register()
        self.collector.strip_fleet_header = True
        self.assertEqual(self.send(self.claim())['status'], 'failed')
        self.assertIsNone(ownership_for(self.manager).current(self.sn))

    def test_stale_identity_or_local_busy_cannot_allocate(self):
        self.register()
        cmd = self.claim()
        cmd['connection_id'] = 'old'
        self.assertEqual(self.send(cmd)['status'], 'failed')
        first = ownership_for(self.manager).claim(self.sn, 'other')
        self.assertEqual(self.send(self.claim())['status'], 'busy')
        self.assertEqual(ownership_for(self.manager).current(self.sn)['id'], first['input_owner']['id'])
        self.assertIsNone(self.node._db.execute('SELECT 1 FROM allocations WHERE id=?', (self.aid,)).fetchone())

    def test_flash_import_preview_and_commit_once_on_allocation(self):
        from email.message import Message
        from decklab_core.flash_runner import FlashBook
        from test_flash_integration import FakeFlashExecutor

        self.register()
        self.manager.flash_executor = FakeFlashExecutor()
        self.manager.flash_book = FlashBook({'boards': {self.sn: {
            'binding_revision': 7, 'profile': 'fixture-board', 'profile_data': {},
            'console': {'provider': 'none'},
            'flash': {'argv': [sys.executable], 'endpoint': 'fixture-disk', 'allow_agent': True,
                      'device': {'port_path': [1, 4]}}}}})
        self.assertIn('flash', self.executor.inventory(self.node.snapshot())[0]['capabilities'])
        self.assertEqual(self.send(self.claim(['flash']))['status'], 'ok')
        def start(kind, **params):
            return self.cmd('task-start', {'kind': kind, 'params': params})
        def finish(cmd):
            submitted = self.send(cmd)
            self.assertEqual(submitted['status'], 'ok', submitted)
            tid = submitted['result']['task_id']
            deadline = time.monotonic() + 5
            while time.monotonic() < deadline:
                reply = self.send(self.cmd('task-get', {'task_id': tid}))
                self.assertEqual(reply['status'], 'ok', reply)
                task = reply['result']
                if task['state'] not in ('running', 'queued'):
                    self.assertEqual(task['state'], 'completed', task)
                    return task
                time.sleep(.01)
            self.fail('simulated task did not finish')

        disallowed = ('https://other.example.test/k3/test.bin',
                      'https://images.example.test/repository/image/k3/%252e%252e/secret.bin')
        conf = {'DECKLAB_IMAGE_INTERNAL_BROWSE': 'https://images.example.test'}
        with mock.patch.dict(os.environ, conf), mock.patch('decklab_core.image_download.ImageConnection') as transport:
            for url in disallowed:
                self.assertEqual(self.send(start('image-download', url=url))['status'], 'failed')
            transport.assert_not_called()
            url = 'https://images.example.test/repository/image/k3/fixture.bin'
            resp = transport.return_value.getresponse.return_value
            resp.status = 302
            resp.getheader.side_effect = lambda key, default=None: disallowed[0] if key == 'Location' else default
            redir = self.send(start('image-download', url=url))
            tid = redir['result']['task_id']
            for _ in range(500):
                rejected = self.send(self.cmd('task-get', {'task_id': tid}))['result']
                if rejected.get('state') == 'failed':
                    break
                time.sleep(.01)
            self.assertEqual(rejected.get('state'), 'failed')
            self.assertEqual(transport.call_count, 1)
            resp.status, resp.headers = 200, Message()
            resp.headers['Content-Length'] = '4'
            resp.getheader.side_effect = resp.headers.get
            resp.read.side_effect = io.BytesIO(b'data').read
            download = start('image-download', url=url)
            artifact = finish(download)['result']['artifact']['id']
            self.assertEqual(self.send(start('image-download', url=url))['result']['task_id'],
                             self.send(download)['result']['task_id'])
        caps = self.send(self.cmd('flash-capabilities'))['result']
        self.assertEqual(caps['artifacts'][0]['id'], artifact)
        self.assertEqual(caps['binding_revision'], 7)
        self.assertEqual(self.send(start('flash', plan_id='a' * 24, binding_revision=7))['status'], 'failed')
        plan = finish(start('flash-preview', artifact_id=artifact, mode='partitions',
                            selections=[{'storage': 'nvme', 'partition': 'rootfs'}]))['result']['plan']
        self.assertEqual(self.manager.flash_executor.executions, [])
        self.assertEqual(plan['writes'][0]['storage'], 'nvme')
        for injected in ({'target_id': 'a' * 24}, {'actor': 'web'}, {'connection_id': 'other'}):
            self.assertEqual(self.send(start('flash', plan_id=plan['id'], binding_revision=7, **injected))['status'], 'failed')
        self.assertEqual(self.send(start('flash', plan_id=plan['id'], binding_revision=8))['status'], 'failed')
        self.collector.lose_after = '/api/task-start'
        commit = start('flash', plan_id=plan['id'], binding_revision=7)
        self.assertEqual(finish(commit)['state'], 'completed')
        self.assertEqual(finish(commit)['state'], 'completed')
        self.assertEqual(len(self.manager.flash_executor.executions), 1)
        # Some loaders inspect storage after preparation, then wait for a
        # second selection on the same task and original board reservation.
        actor = ownership_for(self.manager).current(self.sn)['actor']
        image = self.manager.artifacts.create('upload', 'second.bin', 4, actor, self.sn)['id']
        self.manager.artifacts.append(image, 0, b'data', actor, self.sn)
        self.manager.artifacts.seal(image, actor, self.sn)
        plan = finish(start('flash-preview', artifact_id=image, mode='partitions'))['result']['plan']
        operation = start('flash', plan_id=plan['id'], binding_revision=7)
        tid = self.send(operation)['result']['task_id']
        for _ in range(200):
            current = self.send(self.cmd('task-get', {'task_id': tid}))['result']
            if current['progress'].get('phase') == 'awaiting-selection':
                break
            time.sleep(.01)
        layout = current['flash']['inspection']['layout_digest']
        args = {'task_id': tid, 'layout_digest': layout}
        selected = self.send(self.cmd('flash-selection', {**args, 'preview': True, 'selections': [
            {'storage': 'nvme', 'partition': 'rootfs', 'artifact_id': image}]}))
        self.assertEqual(selected['status'], 'ok', selected)
        self.assertEqual(len(self.manager.flash_executor.executions), 1)
        selection = self.cmd('flash-selection', {**args, 'preview': False, 'plan_id': selected['result']['plan']['id']})
        self.collector.lose_after = '/api/flash-selection'
        confirmed = self.send(selection)
        self.assertEqual(confirmed['status'], 'ok', confirmed)
        self.assertEqual(self.send(selection), confirmed)
        self.assertEqual(finish(operation)['state'], 'completed')
        self.assertEqual(len(self.manager.flash_executor.executions), 2)
        self.assertEqual(self.send(self.cmd('release'))['status'], 'ok')

    def test_session_input_not_repeated_after_crash_and_cannot_escape_board(self):
        self.register()
        self.assertEqual(self.send(self.claim())['status'], 'ok')
        self.assertEqual(self.send(self.cmd('terminal-open', {'channel': 'ssh'}))['status'], 'failed')
        receipt = self.send(self.cmd('terminal-open', {'channel': 'serial'}))
        self.assertEqual(receipt['result']['session_id'], 'serial', receipt)
        write = self.cmd('terminal-write', {'session_id': 'serial', 'text': 'whoami\n'})
        with mock.patch.object(self.device, '_write', return_value=(True, '')) as effect:
            one = self.send(write)
            self.assertEqual(one['status'], 'ok', one)
            self.assertEqual(self.send(write), one)
            self.assertEqual(effect.call_count, 1)
            with self.node._db:
                self.node._db.execute('UPDATE commands SET receipt=NULL WHERE id=?', (write['command_id'],))
            self.assertEqual(self.send(write)['status'], 'unknown')
            self.assertEqual(effect.call_count, 1)
        wrong = self.cmd('terminal-read', {'session_id': 'serial'})
        wrong['resource_id'] = 'other-board'
        self.assertEqual(self.send(wrong)['status'], 'failed')
        self.assertEqual(self.send(self.cmd('release'))['status'], 'busy')
        self.assertEqual(self.send(self.cmd('terminal-close', {'session_id': 'serial'}))['status'], 'ok')
        self.assertEqual(self.send(self.cmd('release'))['status'], 'busy')

    def test_network_terminal_recovers_original_session_after_collectors_reply_is_lost(self):
        self.register()
        self.assertEqual(self.send(self.claim(['adb', 'ssh']))['status'], 'ok')
        for channel in ('adb', 'ssh'):
            with self.subTest(channel=channel):
                command = self.cmd('terminal-open', {'channel': channel})
                command['valid_until'] = int(time.time()) + 30
                effect, finish = threading.Event(), threading.Event()
                sid = channel + '-original-session'

                def connect(*_args, **_kwargs):
                    effect.set()
                    self.assertTrue(finish.wait(4))
                    return response(200, {'ok': True, 'sid': sid})

                try:
                    with mock.patch.object(web.DeviceActions, 'execute', side_effect=connect) as open_session:
                        self.collector.lose_after = '/api/task-start'
                        self.assertIsNone(self.send(command))
                        self.assertTrue(effect.wait(2))
                        self.collector.lose_after = '/api/task'
                        self.assertIsNone(self.send(command))
                        self.collector.lose_after = '/api/input-owner'
                        self.assertIsNone(self.send(command))
                        self.assertIsNone(self.send(command))
                        self.assertIsNone(self.node._db.execute('SELECT receipt FROM commands WHERE id=?',
                            (command['command_id'],)).fetchone()[0])
                        self.assertEqual(self.node._db.execute('SELECT state FROM allocations WHERE id=?',
                            (self.aid,)).fetchone()[0], 'active')
                        finish.set()
                        for _ in range(100):
                            receipt = self.send(command)
                            if receipt is not None:
                                break
                            time.sleep(.01)
                        self.assertEqual(receipt['status'], 'ok', receipt)
                        self.assertEqual(receipt['result']['session_id'], sid)
                        self.assertEqual(self.send(command), receipt)
                        self.assertEqual(open_session.call_count, 1)
                finally:
                    finish.set()
        self.assertEqual(self.collector.calls.count(('/api/task-start', 'POST')), 2)
        self.assertNotIn(('/api/adb-connect', 'POST'), self.collector.calls)
        self.assertNotIn(('/api/ssh-connect', 'POST'), self.collector.calls)

    def test_pause_and_expired_delivery_never_claim(self):
        self.register()
        self.node.configure(revision=2, paused=True, share_all=True, shared_serials=[])
        self.assertEqual(self.send(self.claim())['status'], 'busy')
        cmd = self.claim()
        cmd['valid_until'] = int(time.time()) - 1
        self.assertEqual(self.send(cmd)['result']['code'], 'not-issued')
        self.assertEqual(self.collector.calls.count(('/api/input-claim', 'POST')), 0)

    def test_renewal_recovers_the_observed_expiry_without_a_second_post(self):
        self.register()
        self.assertEqual(self.send(self.claim())['status'], 'ok')
        before = ownership_for(self.manager).current(self.sn)['expires']
        renew = self.cmd('renew', {'ttl': 180})
        renew['valid_until'] = int(before)
        self.collector.lose_after = '/api/input-renew'
        self.assertIsNone(self.send(renew))
        observed = ownership_for(self.manager).current(self.sn)['expires']
        self.assertGreater(observed, before)
        # The same outbox survives a Web restart while the collector holds the lease.
        self.executor = StationExecutor(self.node._db, self.collector.connection, self.node._lock)
        self.collector.lose_after = '/api/input-owner'
        self.assertIsNone(self.send(renew))
        reply = self.send(renew)
        self.assertEqual((reply['status'], reply['result']['expires']), ('ok', observed))
        self.assertEqual(self.send(renew), reply)
        self.assertEqual(self.collector.calls.count(('/api/input-renew', 'POST')), 1)
        self.assertEqual(ownership_for(self.manager).current(self.sn)['expires'], observed)
        self.assertEqual(self.send(self.cmd('release'))['status'], 'ok')

    def test_renewal_with_no_observed_change_expires_without_retrying(self):
        self.register()
        self.assertEqual(self.send(self.claim())['status'], 'ok')
        renew = self.cmd('renew', {'ttl': 180})
        renew['valid_until'] = int(time.time()) + 5
        request = self.executor.request

        def disconnect(path, *args, **kwargs):
            if path == '/api/input-renew':
                raise FleetError('request connection lost before delivery', 502)
            return request(path, *args, **kwargs)

        with mock.patch.object(self.executor, 'request', side_effect=disconnect) as delivery:
            self.assertIsNone(self.send(renew))
            self.assertIsNone(self.send(renew))
            with mock.patch('decklab_core.fleet_node_execution.time.time', return_value=renew['valid_until']):
                reply = self.send(renew)
            self.assertEqual((reply['status'], reply['result']['code']), ('unknown', 'lease-recovery'))
            self.assertEqual(sum(call.args[0] == '/api/input-renew' for call in delivery.call_args_list), 1)

    def test_delayed_minimum_lease_expires_at_original_deadline(self):
        self.register()
        claim = self.claim()
        claim['args']['ttl'] = 30
        claim['valid_until'] = int(time.time()) + 17
        reply = self.send(claim)
        self.assertEqual(reply['status'], 'ok')
        self.assertEqual(ownership_for(self.manager).current(self.sn)['expires'], claim['valid_until'])

    def test_serial_offsets_start_at_open_and_survive_restarts(self):
        self.register()
        self.device.history_loaded = True
        self.device.buf.extend(b'before this allocation\n')
        self.assertEqual(self.send(self.claim())['status'], 'ok')
        self.assertEqual(self.send(self.cmd('terminal-open', {'channel': 'serial'}))['status'], 'ok')
        self.device.buf.extend(b'first\n')
        self.executor = StationExecutor(self.node._db, self.collector.connection, self.node._lock)
        self.assertEqual(self.send(self.cmd('terminal-open', {'channel': 'serial'}))['status'], 'ok')
        def read(offset=0):
            reply = self.send(self.cmd('terminal-read', {'session_id': 'serial', 'offset': offset}))
            self.assertEqual(reply['status'], 'ok', reply)
            data = reply['result']
            return base64.b64decode(data['data_b64']), data['off']
        self.assertEqual(read(), (b'first\n', 6))
        self.device.buf.extend(b'second\n')
        self.assertEqual(read(6), (b'second\n', 13))
        # On upgrade older rows have no visibility boundary. Their first read
        # starts a new cursor that subsequent calls preserve.
        with self.node._db:
            self.node._db.execute('UPDATE terminals SET start_offset=NULL')
        self.assertEqual(read(), (b'', 0))
        self.device.buf.extend(b'new\n')
        self.assertEqual(read(), (b'new\n', 4))

    def test_expiry_while_fetching_console_discards_read(self):
        self.register()
        self.assertEqual(self.send(self.claim())['status'], 'ok')
        self.assertEqual(self.send(self.cmd('terminal-open', {'channel': 'serial'}))['status'], 'ok')
        request = self.executor.request
        def expire_after_read(path, *args, **kwargs):
            result = request(path, *args, **kwargs)
            if path == '/api/session':
                with self.store.db:
                    self.store.db.execute('UPDATE board_input_owners SET expires=0 WHERE serial=?', (self.sn,))
            return result
        with mock.patch.object(self.executor, 'request', side_effect=expire_after_read):
            receipt = self.send(self.cmd('terminal-read', {'session_id': 'serial'}))
        self.assertEqual(receipt['result']['code'], 'stale-lease', receipt)
        self.assertNotIn('data_b64', receipt['result'])

    def test_origin_rejects_credentials_downgrade_and_embedded_paths(self):
        for bad in ('http://center.example.test', 'https://u:p@example.test', 'https://example.test/x', 'file:///tmp',
                    'https://example.test/?password=x', 'https://example.test/#fragment'):
            with self.subTest(bad=bad), self.assertRaises(FleetError):
                center_origin(bad)
        self.assertEqual(center_origin('http://127.0.0.1:8898/'), 'http://127.0.0.1:8898')
