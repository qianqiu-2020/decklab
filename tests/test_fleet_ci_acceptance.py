"""Recover committed CI operations against the real Go center.

The synthetic stations serve deterministic serial receipts. The separate
tools/test_fleet_station.py exercise covers the Go station and its lease.
"""
import base64
from contextlib import ExitStack, contextmanager
import hashlib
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

from tools.fleet_ci_acceptance import CAPABILITIES, CenterUnavailable, CheckError, Client, Pipeline, RejectedOperation, until
from tools.test_fleet_station import build_center_fixture, center, center_command, request


SERIAL = 'CI-CASE-FIXTURE'
MODEL = 'Fixture board running a saved case'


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

    def test_center_ci_recovers_saved_case_and_serial_receipts_under_the_original_lease(self):
        with tempfile.TemporaryDirectory() as directory, ExitStack() as stack:
            base = Path(directory)
            target = base / 'center.sqlite3'
            binary = build_center_fixture(base / 'center-runtime')
            token = center_command(binary, target, 'project-token', 'ci')
            board_invite = center_command(binary, target, 'invite', 'ci', '--pool', 'rack')
            peer_invite = center_command(binary, target, 'invite', 'ci', '--pool', 'personal')
            center_port = stack.enter_context(center(target, binary=binary))
            origin = 'http://127.0.0.1:%d' % center_port
            station_token, peer_token = 'a' * 40, 'b' * 40
            board_node = request(origin, '/api/fleet/enroll', {'name': 'CI', 'token': station_token}, board_invite)
            peer_node = request(origin, '/api/fleet/enroll', {'name': 'Peer', 'token': peer_token}, peer_invite)
            board = {'id': SERIAL, 'serial': SERIAL, 'connection_id': 'fixture-link', 'model': MODEL,
                     'capabilities': CAPABILITIES, 'available': True}

            def sync(receipts=(), *, peer=False):
                return request(origin, '/api/fleet/sync', {
                    'resources': [] if peer else [board], 'paused': False, 'receipts': list(receipts),
                }, peer_token if peer else station_token)['commands']

            self.assertEqual(sync(), [])
            self.assertEqual(sync(peer=True), [])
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

            options = SimpleNamespace(node=board_node['node_id'], peer=peer_node['node_id'], serial=SERIAL,
                                      connection=board['connection_id'], model=MODEL, case='fixture-case', revision=1,
                                      run_id='fixture-pipeline-1', timeout=5)
            report = {}
            reobserved_leases = []
            interrupted = set()
            task_id = '1' * 24
            prefix = f'DECKLAB-CASE {task_id} 1 ISSUED\n'.encode()
            complete = prefix + f'DECKLAB-CASE {task_id} 1 RESULT {{"status":"passed"}}\n'.encode()
            archive = b'2026-01-01 12:00:00  ' + complete
            started = {}
            original_tool = client.tool

            def checkpoint(current):
                if current.get('observation_retries', 0) > len(reobserved_leases):
                    lease = direct.tool('get_allocation', allocation_id=current['allocation_id'])['allocation']
                    reobserved_leases.append((lease['id'], lease['state'], lease['expires']))

            def respond(command):
                kind, args = command['kind'], command['args']
                self.assertEqual((command['serial'], command['connection_id']), (SERIAL, options.connection))
                if kind == 'claim':
                    self.assertTrue(board['available'])
                    board['available'] = False
                    return {}
                self.assertEqual(command['allocation_id'], report['allocation_id'])
                self.assertFalse(board['available'])
                if kind == 'terminal-open':
                    self.assertEqual(args['channel'], 'serial')
                    return {'session_id': 'serial'}
                if kind == 'task-start':
                    self.assertFalse(started, 'a lost reply started a second board task')
                    self.assertEqual(args, {'kind': 'board-test', 'params': {
                        'case': options.case, 'case_revision': options.revision, 'rounds': 1}})
                    started.update(task_id=task_id, request_id=command['command_id'])
                    return started
                if kind == 'task-get':
                    self.assertEqual(args['task_id'], task_id)
                    if not report.get('live_serial_bytes'):
                        return dict(started, state='running')
                    return dict(started, state='completed', outcome='observed',
                                result={'case': options.case, 'completed_rounds': 1})
                if kind == 'terminal-read':
                    self.assertEqual(args['session_id'], 'serial')
                    data = complete if report.get('live_serial_bytes') else prefix
                    return {'session_id': 'serial', 'off': len(data),
                            'data_b64': base64.b64encode(data[args['offset']:]).decode()}
                if kind == 'task-serial-log':
                    self.assertEqual(args['task_id'], task_id)
                    return {'task_id': task_id, 'offset': 0, 'data': archive.decode(), 'next': None,
                            'total_bytes': len(archive), 'limited': False}
                if kind == 'terminal-close':
                    self.assertEqual(args['session_id'], 'serial')
                    return {}
                self.assertEqual(kind, 'release')
                board['available'] = True
                return {}

            def tool(name, **args):
                reply = original_tool(name, **args)
                # Drive the mailbox synchronously, after the real HTTP operation
                # (including any interrupted response and retry) committed.
                if name == 'request_allocation' or ('command' in reply and name != 'get_operation'):
                    command, = sync()
                    kind = command['kind']
                    if kind in ('task-get', 'terminal-read') and kind not in interrupted:
                        interrupted.add(kind)
                        status, result = 'failed', {'code': 'collector-read-unavailable'}
                    else:
                        status, result = 'ok', respond(command)
                    self.assertEqual(sync([{'command_id': command['command_id'],
                                            'status': status, 'result': result}]), [])
                return reply

            with patch.object(client, 'tool', tool):
                Pipeline(client, options, report, checkpoint, interval=0.05).run()
            self.assertEqual(report['task_request'], started['request_id'])
            self.assertEqual(report['task_outcome'], 'observed')
            self.assertEqual(report['serial_marker'], 'matched')
            self.assertEqual(report['observation_retries'], 2)
            self.assertEqual(len(reobserved_leases), 2)
            self.assertEqual(reobserved_leases[0], reobserved_leases[1])
            self.assertEqual(reobserved_leases[0][:2], (report['allocation_id'], 'active'))
            self.assertEqual(interrupted, {'task-get', 'terminal-read'})
            self.assertEqual(report['live_serial_bytes'], len(prefix))
            self.assertEqual(report['serial_bytes'], len(complete))
            self.assertEqual(report['serial_sha256'], hashlib.sha256(complete).hexdigest())
            self.assertEqual(report['archive_sha256'], hashlib.sha256(archive).hexdigest())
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
            self.assertTrue(board['available'])
            # Replaying a lost retirement receipt is safe and leaves the peer online.
            for _ in range(2):
                retired = request(origin, '/api/fleet/unenroll', {'node_id': options.node}, station_token)
                self.assertEqual(retired['node_id'], options.node)
            self.assertEqual(direct.tool('list_resources')['resources'], [])
            self.assertEqual(sync(peer=True), [])
