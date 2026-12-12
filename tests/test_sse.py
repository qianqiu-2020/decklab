"""SSE output must traverse the control proxy without 64 KiB buffering."""
import base64
import http.client
import io
import json
import tempfile
import threading
import time
import unittest
from unittest import mock
from urllib.parse import quote

from decklab_core import control_server, device as device_module, devices, web
from decklab_core.httpd import BoundedThreadingTCPServer
from decklab_core.sessions_windows import SshSession
from decklab_core.terminal_backend import node_binary


class SseTests(unittest.TestCase):
    def serial_stream(self):
        board = mock.Mock(key='fixture-board', connection_id='fixture-connection', dev='COM7', terminal=None)
        handler = object.__new__(web.Handler)
        handler._dev = mock.Mock(return_value=board)
        handler._read_guard = (board, board.connection_id)
        handler.headers = {}
        handler.wfile = io.BytesIO()
        handler.send_response = mock.Mock()
        handler.send_header = mock.Mock()
        handler.end_headers = mock.Mock()
        return board, handler

    def test_queued_serial_bytes_use_the_owner_observed_after_the_read(self):
        board, handler = self.serial_stream()
        board.now_off.return_value = 5
        board.read.return_value = (5, b'hello', False)
        ownership = mock.Mock()

        def observed_owner():
            board.read.assert_called_once_with(0, wait=0)
            return {'id': 'new-owner'}

        ownership.ownership.side_effect = observed_owner
        with mock.patch.object(web, 'transactions_for', return_value=ownership):
            handler._session_events({'sid': ['serial']})
        ownership.ownership.assert_called_once_with()
        event = self._event(io.BytesIO(handler.wfile.getvalue()))
        self.assertEqual(event['input_owner'], {'id': 'new-owner'})
        self.assertEqual(base64.b64decode(event['data_b64']), b'hello')
        self.assertEqual(event['off'], 5)

    def test_owner_unavailable_keeps_streaming_without_reporting_free_input(self):
        board, handler = self.serial_stream()
        board.read.side_effect = [(1, b'a', True), (2, b'b', True), (3, b'c', True),
                                  (3, b'', True), (4, b'd', False)]
        busy = {'id': 'other-page'}
        slow = web.TransactionError('lease-worker-unavailable', 'registry busy', 503)
        with mock.patch.object(web, 'transactions_for') as transactions:
            transactions.return_value.ownership.side_effect = [busy, slow, slow, busy, None]
            handler._session_events({'sid': ['serial']})
        stream = io.BytesIO(handler.wfile.getvalue())
        events = [self._event(stream, include_empty=True) for _ in range(5)]
        self.assertEqual([e['off'] for e in events], [1, 2, 3, 3, 4])
        self.assertEqual([base64.b64decode(e['data_b64']) for e in events], [b'a', b'b', b'c', b'', b'd'])
        self.assertEqual(events[0]['input_owner'], busy)
        self.assertNotIn('input_owner', events[1])
        self.assertNotIn('input_owner', events[2])
        self.assertEqual(events[3]['input_owner'], busy)
        self.assertIsNone(events[4]['input_owner'])

    def test_missing_initial_owner_resumes_without_waiting_for_more_bytes(self):
        board, handler = self.serial_stream()
        handler.headers = {'Last-Event-ID': '7'}
        board.read.side_effect = [(7, b'', True), (7, b'', True), (7, b'', False)]
        slow = web.TransactionError('lease-worker-unavailable', 'registry busy', 503)
        with mock.patch.object(web, 'transactions_for') as transactions:
            transactions.return_value.ownership.side_effect = [slow, None, None]
            handler._session_events({'sid': ['serial']})
        stream = io.BytesIO(handler.wfile.getvalue())
        first, recovered = [self._event(stream, include_empty=True) for _ in range(2)]
        self.assertNotIn('input_owner', first)
        self.assertIsNone(recovered['input_owner'])
        self.assertEqual((first['off'], recovered['off'], recovered['alive']), (7, 7, True))
        self.assertEqual(board.read.call_args_list, [mock.call(7, wait=0), mock.call(7, wait=1), mock.call(7, wait=1)])

    def test_owner_failure_does_not_hide_a_changed_connection_or_other_errors(self):
        for changed in [True, False]:
            board, handler = self.serial_stream()
            board.read.return_value = (5, b'hello', True)

            def fail():
                if changed:
                    board.connection_id = 'replacement'
                    raise web.TransactionError('lease-worker-unavailable', 'registry busy', 503)
                raise web.TransactionError('forbidden', 'not allowed', 403)

            with mock.patch.object(web, 'transactions_for') as transactions:
                transactions.return_value.ownership.side_effect = fail
                if changed:
                    handler._session_events({'sid': ['serial']})
                else:
                    with self.assertRaisesRegex(web.TransactionError, 'not allowed'):
                        handler._session_events({'sid': ['serial']})
            self.assertEqual(handler.wfile.getvalue(), b'')

    @unittest.skipUnless(node_binary(), 'requires the packaged Node terminal runtime')
    def test_shared_ssh_snapshot_and_quiet_takeover_are_forwarded_without_replaying_bytes(self):
        with tempfile.TemporaryDirectory() as root, mock.patch.object(device_module, 'LOG_ROOT', root):
            manager = devices.Manager()
            board = device_module.Device('fake-port', 'COM7', manager)
            board.fd, board.present = object(), True
            manager.devices[board.by_path] = board
            session = SshSession('fixture-ssh', '192.0.2.1', 'fixture', root)
            session.fd = object()
            board.ssh_sessions[session.sid] = session
            with mock.patch.object(session, '_send'), mock.patch.object(session, '_dispose_transport'), \
                    mock.patch.object(session, '_interrupt_transport'), \
                    mock.patch.object(web, 'MGR', manager), \
                    BoundedThreadingTCPServer(('127.0.0.1', 0), web.Handler) as collector, \
                    BoundedThreadingTCPServer(('127.0.0.1', 0), control_server.ControlHandler) as control, \
                    mock.patch.object(control_server.ControlHandler, 'auth_token', ''), \
                    mock.patch.object(control_server.ControlHandler, 'collector_socket', collector.server_address):
                session.terminal.control('web', 'first')
                session._append(b'\x1b[?1049h\x1b[5;8Hvim')
                workers = [threading.Thread(target=server.serve_forever, daemon=True) for server in (collector, control)]
                for worker in workers:
                    worker.start()
                conn = http.client.HTTPConnection('127.0.0.1', control.server_address[1], timeout=3)
                try:
                    conn.request('GET', '/api/session-events?key=%s&sid=%s&screen=1&client_id=first' % (
                        quote(board.key), session.sid))
                    response = conn.getresponse()
                    self.assertEqual(response.status, 200)
                    initial = self._event(response, include_empty=True)
                    self.assertEqual(initial['terminal_snapshot']['cursor']['buffer'], 'alternate')
                    self.assertTrue(initial['terminal_writable'])
                    started = time.monotonic()
                    session.takeover('web', 'second')
                    changed = self._event(response, include_empty=True)
                    self.assertLess(time.monotonic() - started, 2)
                    self.assertEqual(changed['off'], initial['off'])
                    self.assertEqual(changed['data_b64'], '')
                    self.assertNotIn('terminal_snapshot', changed)
                    self.assertFalse(changed['terminal_writable'])
                    self.assertEqual(changed['terminal_state']['controller']['client_id'], 'second')
                finally:
                    conn.close()
                    session.close()
                    for server in (collector, control):
                        server.shutdown()
                    for worker in workers:
                        worker.join(3)

    def test_live_output_and_last_event_id_resume_through_proxy(self):
        with tempfile.TemporaryDirectory() as root, \
                mock.patch.object(device_module, 'LOG_ROOT', root):
            manager = devices.Manager()
            board = device_module.Device('fake-port', 'COM7', manager)
            board.fd, board.present = object(), True
            manager.devices[board.by_path] = board
            with mock.patch.object(web, 'MGR', manager), \
                    BoundedThreadingTCPServer(('127.0.0.1', 0), web.Handler) as collector, \
                    BoundedThreadingTCPServer(('127.0.0.1', 0), control_server.ControlHandler) as control, \
                    mock.patch.object(control_server.ControlHandler, 'auth_token', ''), \
                    mock.patch.object(control_server.ControlHandler, 'collector_socket',
                                      collector.server_address):
                workers = [threading.Thread(target=server.serve_forever, daemon=True)
                           for server in (collector, control)]
                for worker in workers:
                    worker.start()
                try:
                    route = '/api/session-events?key=%s&sid=serial&off=0' % quote(board.key)
                    conn = http.client.HTTPConnection('127.0.0.1', control.server_address[1], timeout=3)
                    conn.request('GET', route)
                    response = conn.getresponse()
                    self.assertEqual(response.status, 200)
                    self.assertTrue(response.getheader('Content-Type').startswith('text/event-stream'))
                    initial = self._event(response, include_empty=True)
                    self.assertIsNone(initial['input_owner'])
                    self.assertEqual(initial['data_b64'], '')
                    started = time.monotonic()
                    board.append(b'hello')
                    first = self._event(response)
                    self.assertLess(time.monotonic() - started, 1)
                    self.assertEqual(base64.b64decode(first['data_b64']), b'hello')
                    self.assertEqual(first['off'], 5)
                    started = time.monotonic()
                    with board.transactions.actor_scope('web', 'peer-client'):
                        owner = board.transactions.claim('web')
                    reserved = self._event(response, include_empty=True)
                    self.assertEqual(reserved['off'], 5)
                    self.assertEqual(reserved['data_b64'], '')
                    self.assertEqual(reserved['input_owner'], owner)
                    self.assertLess(time.monotonic() - started, 2)
                    with board.transactions.actor_scope('web', 'peer-client'):
                        board.transactions.release(owner['id'], 'web')
                    released = self._event(response, include_empty=True)
                    self.assertIsNone(released['input_owner'])
                    self.assertEqual(released['off'], 5)
                    conn.close()

                    board.append(b'world')
                    resumed = http.client.HTTPConnection('127.0.0.1', control.server_address[1], timeout=3)
                    resumed.request('GET', route, headers={'Last-Event-ID': '5'})
                    response = resumed.getresponse()
                    second = self._event(response)
                    self.assertEqual(base64.b64decode(second['data_b64']), b'world')
                    self.assertEqual(second['off'], 10)
                    resumed.close()
                finally:
                    board.fd = None
                    with board.cv:
                        board.cv.notify_all()
                    for server in (collector, control):
                        server.shutdown()
                    for worker in workers:
                        worker.join(timeout=3)
                    board.close_log()

    @staticmethod
    def _event(response, include_empty=False):
        for _ in range(30):
            line = response.readline()
            if line.startswith(b'data: '):
                payload = json.loads(line[6:])
                if include_empty or payload.get('data_b64') or not payload.get('alive', True):
                    return payload
        raise AssertionError('SSE data event was not forwarded')


if __name__ == '__main__':
    unittest.main()
