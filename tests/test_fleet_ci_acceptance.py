from contextlib import ExitStack, contextmanager
import http.client
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import json
from pathlib import Path
import socket
import tempfile
import threading
from types import SimpleNamespace
import unittest
from unittest.mock import patch

from decklab_core import web
from decklab_core.board_cases import save_case
from decklab_core.board_ownership import ownership_for
from decklab_core.devices import Manager
from decklab_core.fleet_node import FleetNode
from decklab_core.fleet_node_execution import FleetError
from decklab_core.hardware import HardwareBook
from decklab_core.httpd import BoundedThreadingTCPServer
from decklab_core.storage import Store
from decklab_core.task_actions import TaskActions
from decklab_fleet.store import FleetStore
from tools.fleet_ci_acceptance import CheckError, Client, Pipeline, until
from tools.test_fleet_station import center


SERIAL = 'CI-CASE-FIXTURE'
MODEL = 'Fixture board running a saved case'


@contextmanager
def serving_collector(manager):
    with BoundedThreadingTCPServer(('127.0.0.1', 0), web.Handler) as collector:
        collector.manager = manager
        worker = threading.Thread(target=collector.serve_forever, daemon=True)
        worker.start()
        try:
            yield lambda timeout: http.client.HTTPConnection(*collector.server_address, timeout=timeout)
        finally:
            collector.shutdown()
            worker.join(5)


@contextmanager
def center_with_interrupted_replies(port, lose, *, tls=None):
    """Forward each request and drop selected replies only after center commit."""
    exchanges = {}

    class Relay(BaseHTTPRequestHandler):
        def do_POST(self):
            body = self.rfile.read(int(self.headers['Content-Length']))
            request = json.loads(body)
            tool = request['params'].get('name')
            arguments = request['params'].get('arguments', {})
            upstream = http.client.HTTPConnection('127.0.0.1', port, timeout=4)
            try:
                headers = {name: self.headers[name] for name in (
                    'Authorization', 'Content-Type', 'Accept', 'MCP-Protocol-Version')}
                upstream.request('POST', '/mcp', body, headers)
                response = upstream.getresponse()
                data = response.read()
            finally:
                upstream.close()
            result = (json.loads(data).get('result') or {}).get('structuredContent')
            key = (tool, arguments.get('request_id'))
            attempts = exchanges.setdefault(key, [])
            attempts.append((body, response.status, result))
            if tool in lose and len(attempts) == 1 and result:
                if tool == 'request_allocation':
                    self.send_error(503)
                else:
                    self.connection.shutdown(socket.SHUT_RDWR)
                    self.close_connection = True
                return
            self.send_response(response.status)
            self.send_header('Content-Type', 'application/json')
            self.send_header('Content-Length', str(len(data)))
            self.end_headers()
            self.wfile.write(data)

        def log_message(self, *_):
            pass

    with ThreadingHTTPServer(('127.0.0.1', 0), Relay) as proxy:
        if tls:
            proxy.socket = tls.wrap_socket(proxy.socket, server_side=True)
        worker = threading.Thread(target=proxy.serve_forever, daemon=True)
        worker.start()
        try:
            yield proxy.server_address[1], exchanges
        finally:
            proxy.shutdown()
            worker.join(5)


class CICaseTests(unittest.TestCase):
    def test_center_ci_runs_a_saved_case_under_the_original_lease_and_observes_its_serial(self):
        with tempfile.TemporaryDirectory() as directory, ExitStack() as stack:
            base = Path(directory)
            store = Store(base / 'registry.sqlite3')
            stack.callback(store.close)
            store.bind({'serial': SERIAL, 'serial_source': 'device-tree', 'identity_status': 'confirmed',
                        'model': MODEL, 'ok': True}, 'fixture-port', '/fixture/tty', 'ci-board')
            hardware = HardwareBook({'board_tests': {SERIAL: {'usb_port': '2-1.2', 'uart': '/dev/ttyS0',
                                                              'cases': ['rtc-wake']}}})
            manager = Manager(store, hardware=hardware)
            stack.callback(manager.close)
            device = manager.resolve('ci-board')
            device.fd, device.present, device.history_loaded = 98765, True, True
            case = save_case(store, {'name': 'Read OS release', 'script': 'test -r /etc/os-release', 'timeout': 10})
            fake_payload = {'kind': 'board-test', 'serial': SERIAL, 'connection_id': device.connection_id,
                            'request_id': 'unallocated-ci', 'case': case['id'], 'case_revision': 1, 'rounds': 1}
            actions = TaskActions(manager)
            self.assertEqual(actions.start(fake_payload, device, 'fleet/ci/' + '0' * 32).status, 423)
            self.assertEqual(actions.start(fake_payload, device, 'agent').status, 403)

            target = base / 'center.sqlite3'
            registry = FleetStore(target)
            token = registry.project_token('ci')
            center_port = stack.enter_context(center(target))
            origin = 'http://127.0.0.1:%d' % center_port
            connection = stack.enter_context(serving_collector(manager))
            station = FleetNode(base / 'board-station', connection, interval=0.05)
            peer = FleetNode(base / 'private-station', connection, interval=0.05)
            stack.callback(station.close)
            stack.callback(peer.close)
            board_node = station.enroll(origin, registry.invite('ci', 'rack'), 'Fixture board station')
            peer_node = peer.enroll(origin, registry.invite('ci', 'personal'), 'Fixture independent peer')
            station.configure(paused=False, share_all=False, shared_serials=[SERIAL], revision=board_node['revision'])
            direct = Client(origin, token, allow_loopback=True)
            until(lambda: direct.tool('list_nodes')['nodes'], lambda rows: len(rows) == 2 and all(
                row['online'] for row in rows), 'both nodes', 5, 0.05)
            until(lambda: direct.tool('list_resources')['resources'], lambda rows: len(rows) == 1 and rows[0]['available'],
                  'selected resource', 5, 0.05)
            lose = {'request_allocation', 'start_task', 'read_terminal', 'release_allocation'}
            port, exchanges = stack.enter_context(center_with_interrupted_replies(center_port, lose))
            proxy_origin = 'http://127.0.0.1:%d' % port
            client = Client(proxy_origin, token, allow_loopback=True)
            invalid = Client(proxy_origin, 'x' * 32, allow_loopback=True)
            with self.assertRaisesRegex(CheckError, 'HTTP 401'):
                invalid.tool('list_nodes')
            self.assertEqual(len(exchanges[('list_nodes', None)]), 1)
            self.assertEqual(invalid.transport_retries, 0)

            executed = []
            observed = threading.Event()

            def run_case(operation, context):
                try:
                    context.check()
                    owner = ownership_for(manager).current(SERIAL)
                    local = actions.start(fake_payload, device, 'web')
                    executed.append((operation.custom['script'], owner['actor'], local.status))
                    output = f'DECKLAB-CASE {context.id} 1 RESULT {{"status":"passed"}}\n'.encode()
                    with device.cv:
                        device.buf.extend(f'DECKLAB-CASE {context.id} 1 ISSUED\n'.encode())
                        device.cv.notify_all()
                    if not observed.wait(3):
                        raise RuntimeError('CI did not read serial while case was running')
                    with device.cv:
                        device.buf.extend(output)
                        device.cv.notify_all()
                    context.mark_outcome('observed')
                    return {'case': operation.case, 'completed_rounds': 1}
                finally:
                    operation.maintenance.release(context.id, confirmed=True)

            options = SimpleNamespace(node=board_node['node_id'], peer=peer_node['node_id'], serial=SERIAL,
                                      connection=device.connection_id, model=MODEL, case=case['id'], revision=1,
                                      run_id='fixture-pipeline-1', timeout=5)
            report = {}

            def checkpoint(current):
                if current.get('live_serial_bytes', 0) > 0:
                    observed.set()

            with patch('decklab_core.board_cases.BoardCase.run', run_case), \
                    patch('decklab_core.platform_tools.adb_executable', return_value='/fixture/adb'), \
                    patch('decklab_core.board_cases.find_transport', return_value=('2-1.2', '82', {'uid': '0'})):
                Pipeline(client, options, report, checkpoint, interval=0.05).run()
            self.assertEqual(executed, [(case['script'], 'fleet/ci/' + report['allocation_id'], 423)])
            self.assertEqual(report['task_outcome'], 'observed')
            self.assertEqual(report['serial_marker'], 'matched')
            self.assertGreater(report['serial_bytes'], 0)
            self.assertGreater(report['live_serial_bytes'], 0)
            self.assertTrue(report['released'])
            self.assertEqual(len(direct.tool('list_allocations')['allocations']), 1)
            self.assertEqual(direct.tool('get_allocation', allocation_id=report['allocation_id'])['allocation']['state'],
                             'released')
            for (name, request_id), attempts in exchanges.items():
                if name not in lose:
                    continue
                with self.subTest(request_id=request_id):
                    self.assertEqual(len(attempts), 2)
                    first, repeated = attempts
                    self.assertEqual(first[0], repeated[0])
                    key = 'allocation' if name == 'request_allocation' else 'command'
                    self.assertEqual(first[2][key]['id'], repeated[2][key]['id'])
            self.assertEqual(report['transport_retries'], sum(1 for name, _ in exchanges if name in lose))
            self.assertIsNone(ownership_for(manager).current(SERIAL))
            self.assertEqual(manager.tasks.store.get(report['task_id'])['actor'], executed[0][1])
            revision = station.snapshot()['revision']
            transport = station.transport
            lost_reply = False

            def lose_first_retirement_reply(url, route, body, credential):
                nonlocal lost_reply
                reply = transport(url, route, body, credential)
                if route == '/api/fleet/unenroll' and not lost_reply:
                    lost_reply = True
                    raise FleetError('fixture lost retirement reply', 502)
                return reply

            with patch.object(station, 'transport', lose_first_retirement_reply):
                with self.assertRaisesRegex(FleetError, 'fixture lost retirement reply'):
                    station.unenroll(revision)
                self.assertTrue(station.snapshot()['enrolled'])
                self.assertEqual(station.snapshot()['revision'], revision)
                self.assertEqual(client.tool('list_resources')['resources'], [])
                retired = station.unenroll(revision)
            self.assertFalse(retired['enrolled'])
            self.assertEqual(retired['revision'], revision + 1)
            self.assertTrue(peer.snapshot()['enrolled'])
            self.assertEqual(manager.tasks.store.get(report['task_id'])['outcome'], 'observed')
