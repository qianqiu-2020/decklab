from contextlib import ExitStack, contextmanager
import hashlib
import http.client
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import json
from pathlib import Path
import socket
import tempfile
import threading
import time
from types import SimpleNamespace
import unittest
from unittest.mock import patch
from urllib.parse import parse_qs, urlsplit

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
from tools.fleet_ci_acceptance import CenterUnavailable, CheckError, Client, Pipeline, RejectedOperation, until
from tools.test_fleet_station import build_center_fixture, center, center_command


SERIAL = 'CI-CASE-FIXTURE'
MODEL = 'Fixture board running a saved case'


@contextmanager
def serving_collector(manager, interrupted):
    class Handler(web.Handler):
        def _json(self, code, payload):
            path = urlsplit(self.path)
            args = parse_qs(path.query)
            observes_task = path.path == '/api/task' and 'id' in args
            observes_serial = path.path == '/api/session' and bool(payload.get('data_b64'))
            if (self.command == 'GET' and code == 200 and (observes_task or observes_serial)
                    and path.path not in interrupted):
                interrupted[path.path] = payload
                self.connection.shutdown(socket.SHUT_RDWR)
                self.close_connection = True
                return
            super()._json(code, payload)

    with BoundedThreadingTCPServer(('127.0.0.1', 0), Handler) as collector:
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
    def test_request_identity_survives_a_transport_outage_past_the_initial_retries(self):
        client = Client('http://127.0.0.1:8900', 'x' * 32, allow_loopback=True)
        recovered = {'structuredContent': {'allocation': {'id': 'original-allocation'}}}
        with patch.object(client, '_exchange', side_effect=[CenterUnavailable('offline')] * 5 + [recovered]) as exchange, \
                patch('tools.fleet_ci_acceptance.time.sleep') as sleep:
            result = client.tool('request_allocation', request_id='original-request', model=MODEL)
            self.assertEqual(result, recovered['structuredContent'])
            requests = [invocation.args for invocation in exchange.call_args_list]
            self.assertEqual({(identifier, request.data) for _, identifier, request in requests},
                             {(requests[0][1], requests[0][2].data)})
            self.assertGreater(sum(invocation.args[0] for invocation in sleep.call_args_list), 6)
            self.assertEqual(client.transport_retries, 5)

    def test_only_unavailable_failed_reads_receive_fresh_keys_within_retry_budget(self):
        report = {}
        pipeline = Pipeline(None, None, report, None)
        for status, code, count in [('failed', 'collector-read-unavailable', 5), ('unknown', 'stale-lease', 1),
                                    ('failed', 'handle-not-in-allocation', 1)]:
            with self.subTest(status=status, code=code), patch('tools.fleet_ci_acceptance.time.sleep'), \
                    patch.object(pipeline, 'operation', side_effect=RejectedOperation('read_terminal', status, code)) as call:
                with self.assertRaises(RejectedOperation):
                    pipeline.observe('read_terminal', 'serial-live', session_id='serial', offset=15)
                self.assertEqual(call.call_count, count)
                self.assertEqual([invocation.args[1] for invocation in call.call_args_list],
                                 ['serial-live'] + [f'serial-live-retry-{n}' for n in range(1, count)])
                self.assertTrue(all(invocation.kwargs['offset'] == 15 for invocation in call.call_args_list))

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
            binary = build_center_fixture(base / 'center-runtime')
            token = center_command(binary, target, 'project-token', 'ci')
            board_invite = center_command(binary, target, 'invite', 'ci', '--pool', 'rack')
            peer_invite = center_command(binary, target, 'invite', 'ci', '--pool', 'personal')
            center_port = stack.enter_context(center(target, binary=binary))
            origin = 'http://127.0.0.1:%d' % center_port
            interrupted = {}
            connection = stack.enter_context(serving_collector(manager, interrupted))
            station = FleetNode(base / 'board-station', connection, interval=0.05)
            peer = FleetNode(base / 'private-station', connection, interval=0.05)
            stack.callback(station.close)
            stack.callback(peer.close)
            board_node = station.enroll(origin, board_invite, 'Fixture board station')
            peer_node = peer.enroll(origin, peer_invite, 'Fixture independent peer')
            station.configure(paused=False, share_all=False, shared_serials=[SERIAL], revision=board_node['revision'])
            direct = Client(origin, token, allow_loopback=True)
            until(lambda: direct.tool('list_nodes')['nodes'], lambda rows: len(rows) == 2 and all(
                row['online'] for row in rows), 'both nodes', 5, 0.05)
            until(lambda: direct.tool('list_resources')['resources'], lambda rows: len(rows) == 1 and rows[0]['available'],
                  'selected resource', 5, 0.05)
            lose = {'request_allocation', 'start_task', 'read_terminal', 'read_task_serial_log', 'release_allocation'}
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
                    stamp = time.strftime('%Y-%m-%d %H:%M:%S')
                    archive = base / ('serial-' + stamp[:10].replace('-', '') + '.log')
                    archive.write_bytes(stamp.encode() + b'  ' + output)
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
            reobserved_leases = []

            def checkpoint(current):
                if current.get('observation_retries', 0) > len(reobserved_leases):
                    lease = direct.tool('get_allocation', allocation_id=current['allocation_id'])['allocation']
                    reobserved_leases.append((lease['id'], lease['state'], lease['expires']))
                if current.get('live_serial_bytes', 0) > 0:
                    observed.set()

            with patch('decklab_core.board_cases.BoardCase.run', run_case), \
                    patch.object(device, 'stable_dir', return_value=str(base)), \
                    patch('decklab_core.platform_tools.adb_executable', return_value='/fixture/adb'), \
                    patch('decklab_core.board_cases.find_transport', return_value=('2-1.2', '82', {'uid': '0'})):
                Pipeline(client, options, report, checkpoint, interval=0.05).run()
            self.assertEqual(executed, [(case['script'], 'fleet/ci/' + report['allocation_id'], 423)])
            self.assertEqual(report['task_outcome'], 'observed')
            self.assertEqual(report['serial_marker'], 'matched')
            self.assertEqual(report['observation_retries'], 2)
            self.assertEqual(len(reobserved_leases), 2)
            self.assertEqual(reobserved_leases[0], reobserved_leases[1])
            self.assertEqual(reobserved_leases[0][:2], (report['allocation_id'], 'active'))
            self.assertEqual(set(interrupted), {'/api/task', '/api/session'})
            self.assertEqual(interrupted['/api/task']['task']['id'], report['task_id'])
            prefix = f'DECKLAB-CASE {report["task_id"]} 1 ISSUED\n'.encode()
            complete = prefix + f'DECKLAB-CASE {report["task_id"]} 1 RESULT {{"status":"passed"}}\n'.encode()
            self.assertEqual(report['live_serial_bytes'], len(prefix))
            self.assertEqual(report['serial_bytes'], len(complete))
            self.assertEqual(report['serial_sha256'], hashlib.sha256(complete).hexdigest())
            archive, = base.glob('serial-*.log')
            self.assertEqual(report['archive_sha256'], hashlib.sha256(archive.read_bytes()).hexdigest())
            self.assertEqual(report['archive_marker'], 'matched')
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
            for tool, key in [('get_task', 'case-status-0'), ('read_terminal', 'serial-live-0')]:
                key = options.run_id + '-' + key
                original, _, first = exchanges[tool, key][0]
                replay, _, second = exchanges[tool, key + '-retry-1'][0]
                args = json.loads(original)['params']['arguments']
                self.assertEqual(json.loads(replay)['params']['arguments'],
                                 {**args, 'request_id': key + '-retry-1'})
                self.assertNotEqual(first['command']['id'], second['command']['id'])
                old = direct.tool('get_operation', allocation_id=report['allocation_id'],
                                  command_id=first['command']['id'])['command']
                self.assertEqual((old['status'], old['result']['code']), ('failed', 'collector-read-unavailable'))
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
