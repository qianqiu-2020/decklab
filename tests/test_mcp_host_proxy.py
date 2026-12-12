"""Remote MCP authenticates at the control origin without rewriting tool payloads."""
import base64
from concurrent.futures import ThreadPoolExecutor
import io
import json
import os
import socket
from types import SimpleNamespace
import threading
import time
import unittest
from unittest import mock

from decklab_core import control_server as control
from decklab_core.agent_grants import AgentGrantStore


class MCPProxyTests(unittest.TestCase):
    def setUp(self):
        environment = mock.patch.dict(os.environ, {'DECKLAB_MCP_ALLOWED_HOSTS': ''})
        environment.start()
        self.addCleanup(environment.stop)
        self.grants = AgentGrantStore(':memory:')
        self.addCleanup(self.grants.close)
        self.token, self.grant = self.grants.issue('device', 'SN-ONLY')
        self.host = SimpleNamespace(
            target=('127.0.0.1', 23456),
            snapshot=lambda: {'mcp_enabled': True, 'mcp_url': '/mcp', 'mcp_error': ''})

    def handler(self, method='POST', path='/mcp', body=b'', headers=None):
        handler = control.ControlHandler.__new__(control.ControlHandler)
        handler.path, handler.command = path, method
        handler.headers = {'Host': 'localhost:8898', 'Authorization': 'Bearer ' + self.token,
                           'Content-Type': 'application/json', 'Content-Length': str(len(body))}
        if headers is not None:
            handler.headers = {'Host': 'localhost:8898', **headers}
        handler.auth_token, handler.grant_store = 'owner-secret', self.grants
        handler.trust_loopback = False
        handler.agent_tokens = {'configured-agent': 'named-agent-secret'}
        handler.client_address = ('127.0.0.1', 43210)
        handler.server = SimpleNamespace(mcp_host=self.host, server_address=('0.0.0.0', 8898))
        handler.rfile, handler.wfile = io.BytesIO(body), io.BytesIO()
        handler.send_response, handler.send_header, handler.end_headers = mock.Mock(), mock.Mock(), mock.Mock()
        return handler

    def test_listener_authorities_do_not_enumerate_interfaces_or_resolve_dns(self):
        server = SimpleNamespace(server_address=('127.0.0.1', 8898), https_port=8443)
        with mock.patch.object(control, 'lan_hosts', return_value=[]) as enumerate_lan, \
                mock.patch.object(control.socket, 'getfqdn', return_value='station.example.test') as fqdn, \
                mock.patch.object(control.socket, 'getaddrinfo', return_value=[]):
            for authority in ('127.0.0.1:8898', '[::1]:8443', 'localhost:8898'):
                self.assertTrue(control.public_mcp_host_allowed(server, authority))
            enumerate_lan.assert_not_called()
            fqdn.assert_not_called()
            for authority in ('localhost', 'localhost:8897', 'unlisted.example.test:8898'):
                self.assertFalse(control.public_mcp_host_allowed(server, authority))

    def run_handler(self, handler):
        getattr(handler, 'do_' + handler.command)()
        return handler.send_response.call_args.args[0], handler.wfile.getvalue()

    def reply(self, body=b'{"jsonrpc":"2.0","id":1,"result":{}}', status=200, headers=None):
        stream = io.BytesIO(body)
        fields = {'Content-Type': 'application/json', 'Content-Length': str(len(body))}
        fields.update(headers or {})
        return SimpleNamespace(status=status, length=None, read=stream.read, read1=stream.read1, close=stream.close,
                               getheader=lambda name, default=None: fields.get(name, default))

    def test_twenty_listens_never_connect_and_tools_list_still_works(self):
        self.host.requests = threading.BoundedSemaphore(16)
        stream = self.reply(headers={'Content-Type': 'text/event-stream'})
        stream.read = mock.Mock(side_effect=AssertionError('blocking read on endless stream'))
        stream.read1 = mock.Mock(return_value=b': heartbeat\n\n')
        with mock.patch.object(control.http.client, 'HTTPConnection') as upstream:
            # Simulate a Web-only update with a gateway that still invites subscriptions.
            upstream.return_value.getresponse.return_value = self.reply(
                b'{"jsonrpc":"2.0","id":1,"result":{"capabilities":{"tools":{"listChanged":true}}}}')
            _, data = self.run_handler(self.handler(body=b'{"jsonrpc":"2.0","id":1,"method":"server/discover"}'))
            self.assertTrue(json.loads(data)['result']['capabilities']['tools']['listChanged'])
            upstream.reset_mock()
            upstream.return_value.getresponse.return_value = stream
            for index in range(20):
                identifier = index if index % 2 else str(index)
                body = json.dumps({'jsonrpc': '2.0', 'method': 'subscriptions/listen', 'id': identifier}).encode()
                handler = self.handler(body=body)
                started = time.monotonic()
                status, data = self.run_handler(handler)
                self.assertLess(time.monotonic() - started, 1)
                self.assertEqual(status, 200)
                reply = json.loads(data)
                self.assertEqual(reply['id'], identifier)
                self.assertEqual(reply['error']['code'], -32601)
                self.assertEqual(reply['error']['data']['code'], 'subscriptions-unsupported')
            notification = self.handler(body=b'{"jsonrpc":"2.0","method":"subscriptions/listen"}')
            self.assertEqual(self.run_handler(notification), (202, b''))
            notification.send_header.assert_any_call('Content-Length', '0')
            upstream.assert_not_called()
            stream.read1.assert_not_called()
            upstream.return_value.getresponse.return_value = self.reply()
            self.assertEqual(self.run_handler(self.handler(body=b'{"method":"tools/list"}'))[0], 200)
            upstream.assert_called_once()
        for _ in range(16):
            self.assertTrue(self.host.requests.acquire(False))
            self.addCleanup(self.host.requests.release)

    def test_stream_and_timeouts_release_slot(self):
        self.host.requests = threading.BoundedSemaphore(1)
        for phase, expected, code in [('send', 503, 'unavailable'), ('headers', 504, 'gateway-timeout'),
                                      ('read', 504, 'gateway-timeout'), ('stream', 502, 'event-stream-unsupported')]:
            with self.subTest(phase=phase), mock.patch.object(control.http.client, 'HTTPConnection') as upstream, \
                    mock.patch.object(control, 'MCP_METADATA_DEADLINE', .05):
                conn = upstream.return_value
                response = self.reply()
                conn.getresponse.return_value = response
                if phase == 'send':
                    conn.request.side_effect = TimeoutError
                elif phase == 'headers':
                    conn.getresponse.side_effect = TimeoutError
                elif phase == 'read':
                    response.read1 = mock.Mock(side_effect=TimeoutError)
                else:
                    response = self.reply(headers={'Content-Type': 'Text/Event-Stream ; charset=utf-8'})
                    response.read1 = mock.Mock(side_effect=AssertionError('must not read stream'))
                    conn.getresponse.return_value = response
                status, data = self.run_handler(self.handler(body=b'[{"method":"subscriptions/listen"}]'))
                self.assertEqual((status, json.loads(data)['code']), (expected, code))
                conn.close.assert_called_once()
                self.assertTrue(self.host.requests.acquire(False))
                self.host.requests.release()

    def test_body_forwarding_and_deadline_at_header_wait(self):
        for body, budget in [(b'{"method":"tools/call"}', 3660), (b'{"method":"initialize"}', 60),
                             (b'{"method":"tools/list"}'.ljust(65536), 60), (b'[{"id":1}]', 60),
                             (b'{bad json', 60), (b'', 60)]:
            with self.subTest(budget=budget), mock.patch.object(control.http.client, 'HTTPConnection') as upstream, \
                    mock.patch.object(control, 'load_object', wraps=control.load_object) as parse:
                conn = upstream.return_value
                def headers():
                    self.assertAlmostEqual(conn.sock.settimeout.call_args.args[0], budget, delta=1)
                    return self.reply()
                conn.getresponse.side_effect = headers
                self.assertEqual(self.run_handler(self.handler(body=body))[0], 200)
                parse.assert_called_once()
                self.assertEqual(conn.request.call_args.kwargs['body'], body or None)
                self.assertEqual(upstream.call_args.kwargs['timeout'], 10)

    def test_gateway_response_framing_and_slot_release(self):
        self.host.requests = threading.BoundedSemaphore(1)
        ok = b'HTTP/1.1 200 OK\r\nConnection: close\r\n'
        fixed = ok + b'Content-Length: 99\r\n\r\n'
        chunked = ok + b'Transfer-Encoding: chunked\r\n\r\n'
        complete = b'{"id":1}'.ljust(65537)
        limit = 8 * 1024 ** 2
        cases = [
            ('partial', [fixed, b'{"id":1'], 503, 'unavailable'),
            ('missing', [fixed], 503, 'unavailable'),
            ('no headers', [], 503, 'unavailable'),
            ('short chunk', [chunked, b'8\r\n{}'], 503, 'unavailable'),
            ('oversized', [ok + b'Content-Length: %d\r\n\r\n' % (limit + 2), b'x' * (limit + 1)], 502, 'remote-failure'),
            ('segmented', [ok + b'Content-Length: 65537\r\n\r\n', complete[:4], complete[4:]], 200, complete),
            ('until EOF', [ok + b'\r\n{}'], 200, b'{}'),
            ('chunked', [chunked, b'1\r\n{\r\n1\r\n}\r\n0\r\n\r\n'], 200, b'{}'),
            ('empty', [ok + b'Content-Length: 0\r\n\r\n'], 200, b''),
            ('no content', [b'HTTP/1.1 204 No Content\r\n\r\n'], 204, b''),
        ]

        def respond(peer, parts):
            with peer, peer.makefile('rb') as request:
                peer.settimeout(3)
                while request.readline() not in (b'\r\n', b''):
                    pass
                self.assertEqual(request.read(2), b'{}')
                for part in parts:
                    peer.sendall(part)

        with ThreadPoolExecutor(max_workers=1) as pool:
            for name, parts, expected, value in cases:
                with self.subTest(name=name):
                    client, peer = socket.socketpair()
                    handler = self.handler(body=b'{}')
                    with client, mock.patch.object(control.http.client.HTTPConnection, 'connect',
                                                   lambda conn: setattr(conn, 'sock', client)):
                        sent = pool.submit(respond, peer, parts)
                        status, data = self.run_handler(handler)
                        sent.result()
                        self.assertEqual(client.fileno(), -1)
                    self.assertTrue(self.host.requests.acquire(False))
                    self.host.requests.release()
                    handler.send_response.assert_called_once_with(expected)
                    handler.send_header.assert_any_call('Content-Length', str(len(data)))
                    if status >= 400:
                        self.assertEqual(json.loads(data)['code'], value)
                        self.assertNotIn(b'{"id":1', data)
                    else:
                        self.assertEqual(data, value)

    def test_silent_body_and_dripping_responses_cannot_extend_deadline(self):
        body = b'HTTP/1.1 200 OK\r\nContent-Length: 99\r\n\r\na'
        chunk = b'HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\nConnection: close\r\n\r\n1;'
        for prefix, interval in ((b'HTTP/1.1 200 OK\r\nX: ', .015), (chunk, .015), (body, .015), (body, 1)):
            client, peer = socket.socketpair()
            with self.subTest(prefix=prefix, interval=interval), client, peer, mock.patch.object(control, 'MCP_METADATA_DEADLINE', .1), \
                    mock.patch.object(control.http.client.HTTPConnection, 'connect', lambda conn: setattr(conn, 'sock', client)):
                stop = threading.Event()
                def drip():
                    try:
                        peer.sendall(prefix)
                        for _ in range(100):
                            if stop.wait(interval):
                                break
                            peer.sendall(b'x')
                    except OSError:
                        pass
                worker = threading.Thread(target=drip)
                worker.start()
                try:
                    start = time.monotonic()
                    status, data = self.run_handler(self.handler(body=b'{}'))
                    self.assertEqual((status, json.loads(data)['code']), (504, 'gateway-timeout'))
                    self.assertLess(time.monotonic() - start, .9)
                finally:
                    stop.set()
                    worker.join()

    def test_only_current_revocable_grants_can_reach_plain_http_mcp(self):
        cookie_handler = self.handler()
        share = cookie_handler._new_share()
        credentials = ({}, {'Authorization': 'Bearer owner-secret'},
                       {'Authorization': 'Basic ' + base64.b64encode(b'decklab:owner-secret').decode()},
                       {'Authorization': 'Bearer named-agent-secret'},
                       {'Authorization': 'Bearer ' + share}, {'Cookie': 'decklab_share=' + share})
        for headers in credentials:
            for open_access in (False, True):
                with self.subTest(headers=list(headers), open_access=open_access):
                    handler = self.handler(headers=headers)
                    handler.auth_token = '' if open_access else 'owner-secret'
                    handler.trust_loopback = True
                    with mock.patch.object(control.http.client, 'HTTPConnection') as upstream:
                        status, body = self.run_handler(handler)
                    self.assertEqual(status, 401)
                    self.assertNotIn(b'owner-secret', body)
                    upstream.assert_not_called()

    def test_native_https_requires_an_explicit_configured_owner_bearer_for_owner_tools(self):
        for headers, expected in (
                ({'Authorization': 'Bearer owner-secret'}, 200),
                ({'Authorization': 'Bearer invalid', 'X-DeckLab-MCP-Owner': '1'}, 401),
                ({'Cookie': 'decklab_share=' + self.handler()._new_share()}, 401),
                ({}, 401)):
            with self.subTest(header_names=list(headers)):
                handler = self.handler(headers=headers)
                handler.connection = mock.Mock(spec=control.ssl.SSLSocket)
                handler.trust_loopback = True
                connection = mock.Mock()
                connection.getresponse.return_value = self.reply()
                with mock.patch.object(control.http.client, 'HTTPConnection', return_value=connection):
                    status, _ = self.run_handler(handler)
                self.assertEqual(status, expected)
                if expected == 200:
                    forwarded = connection.request.call_args.kwargs['headers']
                    self.assertEqual(forwarded['X-DeckLab-MCP-Owner'], '1')
                else:
                    connection.request.assert_not_called()

    def test_proxy_accepts_configured_https_origin_without_trusting_forwarded_host_or_tls(self):
        origin = 'https://station.example.test'
        with mock.patch.object(control, 'PUBLIC_ORIGIN', origin):
            for authority, source, expected in (
                    ('station.example.test', origin, 200), ('station.example.test:443', origin + ':443', 200),
                    ('station.example.test', 'http://station.example.test', 403),
                    ('station.example.test:9443', origin + ':9443', 403), ('other.example.test', origin, 403)):
                handler = self.handler()
                handler.headers.update({'Host': authority, 'Origin': source, 'X-Forwarded-Host': 'station.example.test'})
                with self.subTest(authority=authority, source=source), mock.patch.object(control.http.client, 'HTTPConnection') as peer:
                    peer.return_value.getresponse.return_value = self.reply()
                    self.assertEqual(self.run_handler(handler)[0], expected)
            handler = self.handler(headers={'Host': 'station.example.test', 'Authorization': 'Bearer owner-secret',
                                            'X-Forwarded-Proto': 'https'})
            self.assertEqual(self.run_handler(handler)[0], 401)

    def test_jsonrpc_body_and_grant_are_forwarded_without_api_actor_or_scope_rewriting(self):
        body = b'{"jsonrpc":"2.0","id":8,"method":"tools/call","params":{"name":"list_devices"}}'
        handler = self.handler(body=body)
        handler.headers.update({'Accept': 'application/json, text/event-stream',
            'MCP-Protocol-Version': '2025-06-18', 'Mcp-Session-Id': 'session-id',
            'X-DeckLab-Actor': 'web', 'Cookie': 'decklab_share=secret', 'X-Forwarded-For': 'remote',
            'X-DeckLab-MCP-Owner': '1', 'X-DeckLab-MCP-Grant-Scope': 'owner'})
        connection = mock.Mock()
        connection.getresponse.return_value = self.reply(headers={'MCP-Protocol-Version': '2025-06-18'})
        with mock.patch.object(control.http.client, 'HTTPConnection', return_value=connection) as factory:
            status, result = self.run_handler(handler)
        self.assertEqual(status, 200)
        self.assertEqual(json.loads(result)['id'], 1)
        self.assertEqual(factory.call_args.args[:2], self.host.target)
        request = connection.request.call_args
        self.assertEqual(request.args[:2], ('POST', '/mcp'))
        self.assertEqual(request.kwargs['body'], body)
        headers = {key.lower(): value for key, value in request.kwargs['headers'].items()}
        self.assertEqual(headers['authorization'], 'Bearer ' + self.token)
        self.assertEqual(headers['mcp-protocol-version'], '2025-06-18')
        self.assertEqual(headers['mcp-session-id'], 'session-id')
        self.assertNotIn('cookie', headers)
        self.assertNotIn('x-decklab-actor', headers)
        self.assertNotIn('x-decklab-mcp-owner', headers)
        self.assertEqual(headers['x-decklab-mcp-grant-scope'], self.grant['scope'])
        self.assertNotIn('x-forwarded-for', headers)
        connection.close.assert_called_once()

    def test_invalid_or_unbounded_request_never_reaches_the_sdk_process(self):
        cases = [({'Content-Length': '65537'}, b'', 413),
                 ({'Content-Length': '-1'}, b'', 413),
                 ({'Content-Length': 'invalid'}, b'', 400),
                 ({'Content-Length': '4'}, b'{}', 400),
                 ({'Transfer-Encoding': 'chunked'}, b'', 400)]
        for extra, body, expected in cases:
            with self.subTest(extra=extra):
                handler = self.handler(body=body)
                handler.headers.update(extra)
                with mock.patch.object(control.http.client, 'HTTPConnection') as upstream:
                    status, _ = self.run_handler(handler)
                self.assertEqual(status, expected)
                upstream.assert_not_called()
        handler = self.handler(path='/mcp?token=must-not-be-used')
        with mock.patch.object(control.http.client, 'HTTPConnection') as upstream:
            status, _ = self.run_handler(handler)
        self.assertEqual(status, 400)
        upstream.assert_not_called()

    def test_sdk_error_status_and_protocol_headers_reach_the_client(self):
        handler = self.handler(method='GET')
        connection = mock.Mock()
        connection.getresponse.return_value = self.reply(b'{"error":"unsupported"}', status=405,
            headers={'Allow': 'POST', 'Mcp-Session-Id': 'sdk-session',
                     'MCP-Protocol-Version': '2025-06-18'})
        with mock.patch.object(control.http.client, 'HTTPConnection', return_value=connection):
            status, body = self.run_handler(handler)
        self.assertEqual(status, 405)
        self.assertEqual(json.loads(body)['error'], 'unsupported')
        headers = {key.lower(): value for key, value in (call.args for call in handler.send_header.call_args_list)}
        self.assertEqual(headers['allow'], 'POST')
        self.assertEqual(headers['mcp-session-id'], 'sdk-session')
        self.assertEqual(headers['mcp-protocol-version'], '2025-06-18')

    def test_revoked_grant_is_rechecked_for_each_mcp_request(self):
        self.grants.revoke(self.grant['id'])
        handler = self.handler()
        with mock.patch.object(control.http.client, 'HTTPConnection') as upstream:
            status, _ = self.run_handler(handler)
        self.assertEqual(status, 401)
        upstream.assert_not_called()

    def test_browser_origin_must_match_public_host_and_is_not_forwarded_to_loopback_sdk(self):
        for origin in ('null', 'http://[broken', 'https://other.example', 'http://localhost.evil:8898',
                       'http://user@localhost:8898', 'http://localhost:8898/path'):
            with self.subTest(origin=origin):
                handler = self.handler()
                handler.headers.update({'Origin': origin})
                with mock.patch.object(control.http.client, 'HTTPConnection') as upstream:
                    status, _ = self.run_handler(handler)
                self.assertEqual(status, 403)
                upstream.assert_not_called()
        handler = self.handler()
        handler.headers.update({'Origin': 'http://localhost:8898'})
        connection = mock.Mock()
        connection.getresponse.return_value = self.reply()
        with mock.patch.object(control.http.client, 'HTTPConnection', return_value=connection):
            status, _ = self.run_handler(handler)
        self.assertEqual(status, 200)
        forwarded = {key.lower() for key in connection.request.call_args.kwargs['headers']}
        self.assertNotIn('origin', forwarded)

    def test_matching_forged_host_and_origin_are_denied_unless_the_proxy_host_is_explicitly_configured(self):
        handler = self.handler()
        handler.headers.update({'Host': 'attacker.example:8898', 'Origin': 'http://attacker.example:8898'})
        with mock.patch.object(control.http.client, 'HTTPConnection') as upstream:
            status, _ = self.run_handler(handler)
        self.assertEqual(status, 403)
        upstream.assert_not_called()
        handler = self.handler()
        handler.headers.update({'Host': 'decklab.example:443', 'Origin': 'https://decklab.example:443'})
        connection = mock.Mock()
        connection.getresponse.return_value = self.reply()
        with mock.patch.dict(os.environ, {'DECKLAB_MCP_ALLOWED_HOSTS': 'decklab.example:443'}), \
                mock.patch.object(control.http.client, 'HTTPConnection', return_value=connection):
            status, _ = self.run_handler(handler)
        self.assertEqual(status, 200)

    def test_missing_malformed_or_wildcard_hosts_are_never_public_mcp_authorities(self):
        for authority in ('', '*', '*.example:8898', 'user@localhost:8898', 'localhost:invalid'):
            with self.subTest(authority=authority):
                handler = self.handler()
                handler.headers['Host'] = authority
                with mock.patch.object(control.http.client, 'HTTPConnection') as upstream:
                    status, _ = self.run_handler(handler)
                self.assertEqual(status, 403)
                upstream.assert_not_called()
        for configured in ('*', '*:8898', '*.example:*'):
            with self.subTest(configured=configured):
                handler = self.handler()
                handler.headers['Host'] = 'attacker.example:8898'
                with mock.patch.dict(os.environ, {'DECKLAB_MCP_ALLOWED_HOSTS': configured}), \
                        mock.patch.object(control.http.client, 'HTTPConnection') as upstream:
                    status, _ = self.run_handler(handler)
                self.assertEqual(status, 403)
                upstream.assert_not_called()

    def test_mcp_concurrency_limit_preserves_workers_for_nested_protected_api_calls(self):
        self.host.requests = threading.BoundedSemaphore(1)
        self.assertTrue(self.host.requests.acquire(blocking=False))
        handler = self.handler()
        with mock.patch.object(control.http.client, 'HTTPConnection') as upstream:
            status, _ = self.run_handler(handler)
        self.assertEqual(status, 429)
        upstream.assert_not_called()
        self.host.requests.release()
        handler = self.handler()
        handler.headers['Content-Length'] = 'invalid'
        status, _ = self.run_handler(handler)
        self.assertEqual(status, 400)
        self.assertTrue(self.host.requests.acquire(blocking=False), 'failed request leaked an MCP concurrency slot')
        self.host.requests.release()

    def test_oversized_sdk_response_is_bounded_and_not_partially_forwarded(self):
        self.host.requests = threading.BoundedSemaphore(1)
        handler = self.handler()
        connection = mock.Mock()
        connection.getresponse.return_value = self.reply(b'x' * (8 * 1024 ** 2 + 1))
        with mock.patch.object(control.http.client, 'HTTPConnection', return_value=connection):
            status, body = self.run_handler(handler)
        self.assertEqual(status, 502)
        self.assertLess(len(body), 4096)
        self.assertTrue(self.host.requests.acquire(False))
        self.host.requests.release()
        connection.close.assert_called_once()

    def test_unavailable_server_component_is_explicit_and_does_not_fall_back_to_owner_access(self):
        self.host.target = None
        self.host.snapshot = lambda: {'mcp_enabled': False, 'mcp_url': '/mcp',
                                     'mcp_error': '服务端 MCP 组件未安装'}
        handler = self.handler()
        with mock.patch.object(control.http.client, 'HTTPConnection') as upstream:
            status, body = self.run_handler(handler)
        self.assertEqual(status, 503)
        self.assertIn('MCP', body.decode())
        upstream.assert_not_called()
        access = self.handler(method='GET', path='/api/access', headers={'Authorization': 'Bearer owner-secret'})
        with mock.patch.object(control, 'lan_hosts', return_value=[]):
            status, body = self.run_handler(access)
        self.assertEqual(status, 200)
        payload = json.loads(body)
        self.assertEqual(payload['mcp_url'], '/mcp')
        self.assertFalse(payload['mcp_enabled'])
        self.assertEqual(payload['mcp_error'], '服务端 MCP 组件未安装')


if __name__ == '__main__':
    unittest.main()
