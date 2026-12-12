"""HTTP 行为只调用 Handler 方法和内存流,不监听端口也不接触真实串口。"""
import base64
from datetime import datetime, timedelta
import importlib.util
import io
import json
import pathlib
import sys
import tempfile
import threading
from types import SimpleNamespace
import unittest
from unittest import mock

from decklab_core import __version__

ROOT = pathlib.Path(__file__).resolve().parents[1]
from decklab_core import web as sd
from decklab_core.devices import Manager
from decklab_core import control_server as control
from decklab_core.agent_grants import AgentGrantStore, attach_agent_grants
from decklab_core import transport as tr
from decklab_core.models import Board
from tools.frontend_assets import prepare_frontend


def setUpModule():
    prepare_frontend()


class HandlerTests(unittest.TestCase):
    def setUp(self):
        self.manager = Manager()
        self.manager.store = mock.Mock()
        self.manager.store.log_aliases.return_value = {}
        self.device = mock.Mock(key='board-key', serial='SN1', dev='/fake/ttyUSB0', terminal=None, manager=self.manager)
        self.device.sessions_lock = threading.RLock()
        self.device.file_transfer.active = False
        board = Board({'serial': 'SN1', 'label': 'board-key', 'info': {}})
        board.connection = self.device
        self.manager.boards['SN1'] = board
        patcher = mock.patch.object(sd, 'MGR', self.manager)
        patcher.start()
        self.addCleanup(patcher.stop)

    def handler(self, path, body=b'', headers=None):
        handler = sd.Handler.__new__(sd.Handler)
        handler.path = path
        handler.headers = headers if headers is not None else {'Content-Length': str(len(body))}
        handler.rfile = io.BytesIO(body)
        handler.wfile = io.BytesIO()
        handler.send_response = mock.Mock()
        handler.send_header = mock.Mock()
        handler.end_headers = mock.Mock()
        return handler

    def result(self, handler):
        return handler.send_response.call_args.args[0], json.loads(handler.wfile.getvalue())

    def control_handler(self, path):
        handler = control.ControlHandler.__new__(control.ControlHandler)
        handler.server = SimpleNamespace()
        handler.path = path
        handler.headers = {}
        handler.rfile = io.BytesIO()
        handler.wfile = io.BytesIO()
        handler.send_response = mock.Mock()
        handler.send_header = mock.Mock()
        handler.end_headers = mock.Mock()
        handler.static_root = str(ROOT)
        return handler

    def test_control_json_disconnected_client(self):
        handler = self.control_handler('/api/access')
        handler.wfile = mock.Mock()
        handler.wfile.write.side_effect = ConnectionAbortedError(10053, 'aborted')
        handler._json(200, {})
        self.assertTrue(handler.close_connection)
        handler.wfile.write.side_effect = OSError('unrelated error')
        with self.assertRaisesRegex(OSError, 'unrelated error'):
            handler._json(200, {})

    def test_management_sign_in_challenges_browser_shares(self):
        handler = self.control_handler('/manage')
        handler.auth_token = 'fixture-admin-password'
        handler.headers = {'Cookie': 'decklab_share=' + handler._new_share()}
        handler.do_GET()
        self.assertEqual(self.result(handler)[0], 401)
        handler.send_header.assert_any_call('WWW-Authenticate', 'Basic realm="decklab", charset="UTF-8"')

        handler.wfile = io.BytesIO()
        handler.headers['Authorization'] = 'Bearer ' + handler.auth_token
        handler.do_GET()
        handler.send_response.assert_called_with(303)
        handler.send_header.assert_any_call('Location', '/?manage=1')

    def test_copy_access_password_requires_same_origin_loopback_and_owner(self):
        origin = 'http://127.0.0.1:8898'
        for peer, request_origin, auth, status in (
                ('127.0.0.1', origin, True, 200),
                ('192.0.2.10', origin, True, 403),
                ('127.0.0.1', 'http://example.test', True, 403),
                ('127.0.0.1', None, True, 403),
                ('127.0.0.1', origin, False, 403)):
            with self.subTest(peer=peer, request_origin=request_origin, auth=auth):
                handler = self.control_handler('/api/access-password')
                handler.auth_token = 'fixture-admin-password'
                handler.trust_loopback = False
                handler.client_address = (peer, 54000)
                handler.connection = mock.Mock(getsockname=lambda: ('127.0.0.1', 8898))
                handler.headers.update({'Host': '127.0.0.1:8898', 'Content-Type': 'application/json',
                                        'Content-Length': '2'})
                if request_origin is not None:
                    handler.headers['Origin'] = request_origin
                if auth:
                    handler.headers['Authorization'] = 'Bearer ' + handler.auth_token
                else:
                    handler.headers['Cookie'] = 'decklab_share=' + handler._new_share()
                handler.rfile = io.BytesIO(b'{}')
                handler.do_POST()
                actual, response = self.result(handler)
                self.assertEqual(actual, status)
                if status == 200:
                    self.assertEqual(response, {'password': handler.auth_token})
                    handler.send_header.assert_any_call('Cache-Control', 'no-store')
                else:
                    self.assertNotIn(handler.auth_token, json.dumps(response))

    def test_remote_open_access_plugin_market_points_to_password_setup(self):
        for write in (False, True):
            handler = self.control_handler('/api/plugins/board-control')
            handler.auth_token = ''
            handler._direct_loopback_origin = mock.Mock(return_value=None)
            handler._tailscale_owner_authorized = mock.Mock(return_value=False)
            handler._collector_connection = mock.Mock()
            handler._board_driver_components(write=write)
            status, result = self.result(handler)
            self.assertEqual(status, 403)
            self.assertEqual(result['code'], 'owner-password-required')
            handler._collector_connection.assert_not_called()

    def test_remote_open_access_visual_case_does_not_forward_as_owner(self):
        handler = self.control_handler('/api/visual-case-run')
        handler.auth_token = ''
        handler.headers['X-DeckLab-Runner-Owner'] = '1'
        handler._direct_loopback_origin = mock.Mock(return_value=None)
        handler._tailscale_owner_authorized = mock.Mock(return_value=False)
        with mock.patch('decklab_core.control_server.UnixHTTPConnection') as connect:
            handler._agent_execution_proxy(write=True)
        connect.assert_not_called()
        status, result = self.result(handler)
        self.assertEqual(status, 403)
        self.assertEqual(result['code'], 'owner-password-required')
        self.assertIn('运行图形用例', result['error'])

    def test_web_update_over_station_without_board_plugins_returns_unavailable(self):
        with mock.patch.dict(sys.modules, {'decklab_core.driver_components': None}):
            handler = self.handler('/api/plugins/board-control')
            handler.do_GET()
            status, result = self.result(handler)
            self.assertEqual(status, 200)
            self.assertEqual((result['available'], result['plugins']), (False, []))
            self.assertIn('升级工位安装包', result['unavailable_reason'])
            handler.wfile.seek(0)
            handler.wfile.truncate()
            handler.do_POST()
            self.assertEqual(self.result(handler), (409, {'error': result['unavailable_reason'], 'code': 'conflict'}))

    def test_web_update_keeps_plugin_installation_for_previous_local_collector(self):
        route = '/api/plugins/board-control'
        installer = {'id': 'modbus-driver', 'state': 'installing'}
        body = json.dumps({'id': installer['id']}).encode()
        handler = self.control_handler(route)
        handler._private_web_authorized = mock.Mock(return_value=True)
        handler.headers = {'Content-Type': 'application/json', 'Content-Length': str(len(body))}
        handler.rfile = io.BytesIO(body)
        connection = mock.Mock()
        handler._collector_connection = mock.Mock(return_value=connection)
        connection.getresponse.return_value = SimpleNamespace(
            status=404, read=io.BytesIO(b'{"error":"not found","code":"not-found"}').read)
        with mock.patch('decklab_core.driver_components.install', return_value=installer) as install:
            handler._board_driver_components(write=True)
        self.assertEqual(self.result(handler), (202, installer))
        connection.request.assert_called_once_with('GET', route)
        install.assert_called_once()
        self.assertEqual(install.call_args.args[1], installer['id'])

    def test_web_update_over_station_without_agent_steps_returns_not_found(self):
        handler = self.control_handler('/api/device-agent/step')
        handler._private_web_authorized = mock.Mock(return_value=True)
        payload = json.dumps({'request_id': 'f' * 32, 'token': 'a' * 32, 'step': 0, 'method': 'model'}).encode()
        handler.headers = {'Content-Type': 'application/json', 'Content-Length': str(len(payload))}
        handler.rfile = io.BytesIO(payload)
        with mock.patch.dict(sys.modules, {'decklab_core.agent_turn': None}):
            handler._device_agent_step()
        self.assertEqual(self.result(handler), (404, {'error': '当前工位的设备助手尚未提供分步执行', 'code': 'not-found'}))

    def test_visual_history_preserves_remote_runner_state_on_both_platforms(self):
        run_id = 'a' * 32
        with tempfile.TemporaryDirectory() as directory, mock.patch.object(control, 'BASE', directory):
            archive = pathlib.Path(directory) / 'visual-runs' / run_id / 'run.json'
            archive.parent.mkdir(parents=True)
            archive.write_text(json.dumps({'run_id': run_id, 'principal': 'web', 'board': {'serial': 'SN1'},
                'title': 'Desktop', 'stage': 'desktop', 'created': 1, 'state': 'running',
                'cases': [{'id': 'CAPTURE', 'title': 'Capture screen'}], 'results': []}), encoding='utf-8')
            for socket, link, expected in (
                (None, None, 'interrupted'),
                (pathlib.Path(directory) / 'not-listening.sock', None, 'running'),
                (None, mock.sentinel.windows_runner_link, 'running'),
            ):
                with self.subTest(socket=bool(socket), link=bool(link)):
                    handler = self.control_handler('/api/visual-case-run?serial=SN1')
                    handler.agent_socket = socket
                    handler.server.local_agent_link = link
                    handler.grant_store = mock.sentinel.grant_store
                    handler._require_auth = mock.Mock(return_value=False)
                    handler._private_web_authorized = mock.Mock(return_value=True)
                    handler._agent_grant = mock.Mock(return_value=None)
                    handler._agent_execution_proxy = mock.Mock(side_effect=AssertionError('history is a local archive read'))
                    handler.do_GET()
                    status, result = self.result(handler)
                    self.assertEqual(status, 200)
                    self.assertEqual([(row['run_id'], row['state']) for row in result['runs']], [(run_id, expected)])
                    handler._agent_execution_proxy.assert_not_called()

    def test_web_visual_archive_works_with_the_previous_runner_api(self):
        from decklab_core.visual_suites import VisualSuites

        run_id = 'b' * 32
        frame = {'id': 'fixture-frame', 'width': 1, 'height': 1}
        png = base64.b64decode(
            'iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+a31sAAAAASUVORK5CYII=')
        with tempfile.TemporaryDirectory() as directory:
            store = VisualSuites(directory)
            folder = store.root / run_id
            folder.mkdir(parents=True)
            store._write(folder, {
                'run_id': run_id, 'principal': 'web', 'state': 'completed', 'board': {'serial': 'SN1'},
                'case_turns': {}, 'results': [{'id': 'CAPTURE', 'screenshot': frame}],
                'cases': [{'id':'CAPTURE', 'title':'Capture', 'steps':'Inspect', 'assertion':'Visible',
                           'session':'desktop'}]})
            (folder / 'CAPTURE.png').write_bytes(png)
            # Cross-version Web reads must use the original runner method signatures.
            legacy = SimpleNamespace(_read=store._read, replay=store.replay, screenshot=store.screenshot)
            routes = ((f'/api/visual-case-run?run_id={run_id}', 'state', 'completed'),
                      (f'/api/visual-case-replay?run_id={run_id}&case_id=CAPTURE', 'run_state', 'completed'),
                      (f'/api/visual-case-replay?run_id={run_id}&case_id=CAPTURE&recorded=1&frame_id=fixture-frame',
                       'png_base64', base64.b64encode(png).decode('ascii')))
            with mock.patch('decklab_core.visual_suites.visual_suites', return_value=legacy):
                for path, field, expected in routes:
                    with self.subTest(path=path):
                        handler = self.control_handler(path)
                        handler.agent_socket = str(pathlib.Path(directory) / 'not-listening.sock')
                        handler.grant_store = mock.sentinel.grant_store
                        handler._require_auth = mock.Mock(return_value=False)
                        handler._private_web_authorized = mock.Mock(return_value=True)
                        handler._agent_grant = mock.Mock(return_value=None)
                        handler._agent_execution_proxy = mock.Mock(side_effect=AssertionError('archive is local'))
                        handler.do_GET()
                        status, result = self.result(handler)
                        self.assertEqual((status, result[field]), (200, expected))
                        self.assertNotIn('principal', result)
                        self.assertNotIn('case_turns', result)
                        handler._agent_execution_proxy.assert_not_called()

    def test_board_usage_history_requires_matching_board_and_accepts_offline_archives(self):
        self.device.present = False
        route = '/api/board-usage-history?key=board-key'
        payload = {'start': 1, 'end': 2, 'usage': {}}
        with mock.patch.object(self.manager.board_usage, 'history_window', return_value=payload) as history:
            handler = self.handler(route + '&serial=SN1&range=week')
            handler.do_GET()
            self.assertEqual(self.result(handler), (200, dict(payload, key='board-key')))
            history.assert_called_once_with('SN1', 'week', end=None)
        for query, headers, status in (
                ('&serial=SN2&range=week', {}, 404),
                ('&range=arbitrary', {}, 400),
                ('&end=invalid', {}, 400),
                ('&end=inf', {}, 400),
                ('&range=week', {'X-DeckLab-Connection': 'scoped'}, 403)):
            handler = self.handler(route + query, headers=headers)
            handler.do_GET()
            self.assertEqual(self.result(handler)[0], status)

    def test_boot_search_validates_query_and_pagination(self):
        self.device.label = 'board-key'
        for query in ('q=', 'q=' + 'x' * 201, 'q=panic&offset=-1', 'q=panic&limit=51', 'q=panic&count=2',
                      'q=panic&since=2026-09-31T08:00', 'q=panic&until=2026-09-20T08:00Z',
                      'q=panic&since=2026-09-20T09:00&until=2026-09-20T08:00'):
            handler = self.handler('/api/boot-search?key=board-key&' + query)
            handler.do_GET()
            self.assertEqual(self.result(handler)[0], 400)
        handler = self.handler('/api/boot-search?key=board-key&q=panic&offset=20')
        self.device.boot_epochs.return_value = []
        with mock.patch.object(sd, 'search_epochs', return_value={'results': [], 'more': False}) as search:
            handler.do_GET()
        self.assertEqual(self.result(handler)[0], 200)
        self.assertEqual(self.result(handler)[1]['serial'], 'SN1')
        search.assert_called_once_with(self.device.stable_dir.return_value, [], 'panic', 20, 20)

    def test_boot_search_forwards_inclusive_local_times_with_a_direct_offset(self):
        self.device.label = 'board-key'
        self.device.boot_epochs.return_value = []
        handler = self.handler('/api/boot-search?key=board-key&q=panic&offset=120&count=1'
                               '&since=2026-09-20T08%3A00&until=2026-09-20T09%3A00%3A34')
        payload = {'results': [], 'more': False, 'total': 36}
        with mock.patch.object(sd, 'search_epochs', return_value=payload) as search:
            handler.do_GET()
        self.assertEqual(self.result(handler)[0], 200)
        search.assert_called_once_with(self.device.stable_dir.return_value, [], 'panic', 120, 20,
                                       since='2026-09-20 08:00:00', until='2026-09-20 09:00:34', count_all=True)

    def test_recent_boot_search_uses_collector_time_and_returns_effective_bounds(self):
        self.device.label = 'board-key'
        self.device.boot_epochs.return_value = []
        before = datetime.now().replace(microsecond=0)
        handler = self.handler('/api/boot-search?key=board-key&q=panic&recent=1')
        with mock.patch.object(sd, 'search_epochs', return_value={'results': [], 'total': 0}) as search:
            handler.do_GET()
        status, data = self.result(handler)
        self.assertEqual(status, 200)
        since, until = (datetime.fromisoformat(data['bounds'][name]) for name in ('since', 'until'))
        self.assertLessEqual(before, until)
        self.assertLessEqual(until, datetime.now())
        self.assertEqual(until - since, timedelta(days=1))
        self.assertEqual(search.call_args.kwargs, {'since': since.isoformat(sep=' '), 'until': until.isoformat(sep=' ')})

    def test_boot_compare_reads_two_archived_epochs(self):
        boot = {'id': 'boot-one', 'size': 16, 'started': '2026-09-20 08:00:00',
                'parts': [{'file': 'serial.log', 'start': 0, 'end': 16}]}
        self.device.boot_epochs.return_value = [boot]
        self.device.stable_dir.return_value = '/fake/archive'
        path = ('/api/boot-compare?left_key=board-key&left_serial=SN1&left_id=boot-one'
                '&right_key=board-key&right_serial=SN1&right_id=boot-one')
        with mock.patch.object(sd, 'read_epoch', side_effect=[b'U-Boot\nready\n', b'U-Boot\nerror\n']) as reader:
            handler = self.handler(path)
            handler.do_GET()
        code, result = self.result(handler)
        self.assertEqual(code, 200)
        self.assertEqual(result['counts']['changed'], 1)
        self.assertEqual(len(result['clues']), 1)
        self.assertEqual(reader.call_count, 2)

    def test_boot_compare_rejects_stale_identity(self):
        handler = self.handler('/api/boot-compare?left_key=board-key&left_serial=OLD&left_id=x')
        handler.do_GET()
        self.assertEqual(self.result(handler)[0], 404)

    def test_boot_compare_can_use_an_offline_second_board(self):
        other = mock.Mock(key='other', serial='SN2', present=False)
        board = Board({'serial': 'SN2', 'label': 'other', 'info': {}})
        board.connection = other
        self.manager.boards['SN2'] = board
        boot = {'id': 'boot-one', 'size': 16, 'parts': []}
        self.device.boot_epochs.return_value = [boot]
        other.boot_epochs.return_value = [boot]
        with mock.patch.object(sd, 'read_epoch', side_effect=[b'U-Boot\nready\n', b'U-Boot\nfailed\n']):
            handler = self.handler('/api/boot-compare?left_key=board-key&left_serial=SN1&left_id=boot-one'
                                   '&right_key=other&right_serial=SN2&right_id=boot-one')
            handler.do_GET()
        code, result = self.result(handler)
        self.assertEqual(code, 200)
        self.assertEqual(result['right']['serial'], 'SN2')
        self.assertEqual(result['clues'][0]['text'], 'failed')

    def test_root_page_serves_exact_local_html_bytes(self):
        expected = (ROOT / 'index.html').read_bytes()
        handler = self.control_handler('/')
        handler.do_GET()
        handler.send_response.assert_called_once_with(200)
        self.assertEqual(handler.wfile.getvalue(), expected)
        headers = {call.args[0].lower(): call.args[1] for call in handler.send_header.call_args_list}
        self.assertTrue(headers['content-type'].startswith('text/html'))
        self.assertEqual(headers['content-length'], str(len(expected)))

    def test_index_html_follows_the_same_path_as_root(self):
        # 交给 SimpleHTTPRequestHandler 会漏掉 Cache-Control,浏览器整页启发式缓存,
        # 服务换了新页面用户还是旧的(踩过:新按钮在页面上不存在)。
        expected = (ROOT / 'index.html').read_bytes()
        handler = self.control_handler('/index.html')
        handler.do_GET()
        handler.send_response.assert_called_once_with(200)
        self.assertEqual(handler.wfile.getvalue(), expected)

    def test_workbench_bundle_includes_terminal_shell_highlighting(self):
        handler = self.control_handler('/static/app.js')
        handler._require_auth = mock.Mock(return_value=False)
        handler.do_GET()
        handler.send_response.assert_called_once_with(200)
        self.assertEqual(handler.wfile.getvalue(), (ROOT / 'static/app.js').read_bytes())
        self.assertIn(b'src/browser-modules/terminal-text/shell-highlight.ts', handler.wfile.getvalue())

    def test_page_responses_forbid_heuristic_caching(self):
        # end_headers 里的判断按 self.path 走,两个入口都必须带上 no-cache。
        for path in ('/', '', '/index.html', '/static/app.js', '/static/flashing.js',
                     '/static/board-tests.js', '/static/ui-common.js', '/static/icons.svg', '/static/decklab.svg',
                     '/static/decklab.png'):
            handler = self.control_handler(path)
            # self.handler() 把 end_headers 换成了 Mock,这里要显式调类上的真实现。
            with mock.patch.object(control.http.server.BaseHTTPRequestHandler, 'end_headers') as parent:
                control.ControlHandler.end_headers(handler)
            sent = dict(call.args for call in handler.send_header.call_args_list)
            self.assertEqual(sent.get('Cache-Control'), 'no-cache, must-revalidate', path)
            parent.assert_called_once_with()

    def test_control_proxy_rejects_unbounded_or_chunked_bodies_locally(self):
        cases = [({'Content-Length': '65537'}, 413),
                 ({'Content-Length': 'bad'}, 400),
                 ({'Content-Length': '0', 'Transfer-Encoding': 'chunked'}, 400),
                 ({'Content-Length': '5'}, 400)]
        for headers, expected in cases:
            with self.subTest(headers=headers):
                handler = self.control_handler('/api/identify')
                handler.command = 'POST'
                handler.headers = headers
                handler._proxy()
                self.assertEqual(handler.send_response.call_args.args[0], expected)

    def test_artifact_proxy_pins_actor_scope_and_only_expands_append_body_limit(self):
        with tempfile.TemporaryDirectory() as folder:
            store = AgentGrantStore(str(pathlib.Path(folder) / 'grants.sqlite3'))
            self.addCleanup(store.close)
            token, grant = store.issue('device', 'SN1')
            reply = mock.Mock(status=200)
            reply.getheader.return_value = None
            connection = mock.Mock()
            connection.getresponse.return_value = reply
            for route in ('/api/artifact', '/api/artifact-download'):
                handler = self.control_handler(route + '?id=opaque&key=A&serial=SN2')
                handler.command, handler.auth_token, handler.grant_store = 'GET', 'owner', store
                handler.headers = {'Authorization': 'Bearer ' + token, 'X-DeckLab-Actor': 'web'}
                reply.read.side_effect = [b'{}', b'']
                with mock.patch.object(control, 'UnixHTTPConnection', return_value=connection):
                    handler.do_GET()
                forwarded = connection.request.call_args
                self.assertIn('serial=SN1', forwarded.args[1])
                self.assertEqual(forwarded.kwargs['headers']['X-DeckLab-Actor'], grant['actor'])
            body = json.dumps({'id': 'opaque', 'key': 'A', 'serial': 'SN2',
                               'offset': 0, 'actor': 'web', 'data_b64': 'x' * 100000}).encode()
            append = self.control_handler('/api/artifact-append')
            append.command, append.auth_token, append.grant_store = 'POST', 'owner', store
            append.headers = {'Authorization': 'Bearer ' + token, 'Content-Length': str(len(body))}
            append.rfile = io.BytesIO(body)
            reply.read.side_effect = [b'{}', b'']
            with mock.patch.object(control, 'UnixHTTPConnection', return_value=connection):
                append.do_POST()
            self.assertEqual(append.send_response.call_args.args[0], 200)
            forwarded = json.loads(connection.request.call_args.kwargs['body'])
            self.assertEqual((forwarded['serial'], forwarded['actor']), ('SN1', grant['actor']))
            too_large = self.control_handler('/api/artifact-seal')
            too_large.command, too_large.headers = 'POST', {'Content-Length': '65537'}
            too_large._proxy()
            self.assertEqual(too_large.send_response.call_args.args[0], 413)

    def test_revoked_artifact_download_stops_forwarding_and_preserves_checksum_header(self):
        with tempfile.TemporaryDirectory() as folder:
            store = AgentGrantStore(str(pathlib.Path(folder) / 'grants.sqlite3'))
            self.addCleanup(store.close)
            token, grant = store.issue('all')
            handler = self.control_handler('/api/artifact-download?id=opaque')
            handler.command, handler.auth_token, handler.grant_store = 'GET', 'owner', store
            handler.headers = {'Authorization': 'Bearer ' + token}
            reply = mock.Mock(status=200)
            reply.getheader.side_effect = lambda name: {'X-Checksum-SHA256': 'digest', 'Content-Length': '6'}.get(name)
            count = 0
            def read(size):
                nonlocal count
                count += 1
                if count == 1:
                    return b'abc'
                store.revoke(grant['id'])
                return b'def'
            reply.read.side_effect = read
            connection = mock.Mock()
            connection.getresponse.return_value = reply
            with mock.patch.object(control, 'UnixHTTPConnection', return_value=connection):
                handler.do_GET()
            self.assertEqual(handler.wfile.getvalue(), b'abc')
            self.assertTrue(handler.close_connection)
            headers = dict(call.args for call in handler.send_header.call_args_list)
            self.assertEqual(headers['X-Checksum-SHA256'], 'digest')

    def test_optional_control_token_supports_browser_basic_and_cli_bearer(self):
        import base64 as b64
        for authorization in ('Bearer secret',
                              'Basic ' + b64.b64encode(b'decklab:secret').decode()):
            with self.subTest(authorization=authorization):
                handler = self.control_handler('/healthz')
                handler.auth_token = 'secret'
                handler.headers = {'Authorization': authorization}
                handler.do_GET()
                self.assertEqual(handler.send_response.call_args.args[0], 200)
        denied = self.control_handler('/healthz')
        denied.auth_token = 'secret'
        denied.do_GET()
        self.assertEqual(denied.send_response.call_args.args[0], 401)
        headers = dict(call.args for call in denied.send_header.call_args_list)
        self.assertIn('Basic realm="decklab"', headers['WWW-Authenticate'])

    def test_connection_grant_exposes_only_live_attachment_even_after_identity_key_changes(self):
        store = AgentGrantStore(':memory:')
        self.addCleanup(store.close)
        token, grant = store.issue('connection', key='unprovisioned-usb', connection_id='attachment-1')
        handler = self.control_handler('/api/devices')
        handler.command, handler.auth_token, handler.grant_store = 'GET', 'owner', store
        handler.headers = {'Authorization': 'Bearer ' + token}
        reply = mock.Mock(status=200)
        reply.read.return_value = json.dumps({'devices': [
            {'key': 'new-board-label', 'serial': 'SN1', 'connection_id': 'attachment-1', 'alive': True},
            {'key': 'unprovisioned-usb', 'serial': '', 'connection_id': 'replacement', 'alive': True},
            {'key': 'offline', 'serial': '', 'connection_id': 'attachment-1', 'alive': False}],
            'storage': {'secret': 'host details'}}).encode()
        connection = mock.Mock()
        connection.getresponse.return_value = reply
        with mock.patch.object(control, 'UnixHTTPConnection', return_value=connection):
            handler.do_GET()
        self.assertEqual(self.result(handler)[1]['devices'][0]['key'], 'new-board-label')
        self.assertEqual(len(self.result(handler)[1]['devices']), 1)
        self.assertNotIn('storage', self.result(handler)[1])
        self.assertEqual(connection.request.call_args.kwargs['headers']['X-DeckLab-Connection'], 'attachment-1')
        self.assertEqual(connection.request.call_args.kwargs['headers']['X-DeckLab-Actor'], grant['actor'])

    def test_scoped_device_list_omits_unrelated_controller_usb_warnings(self):
        store = AgentGrantStore(':memory:')
        self.addCleanup(store.close)
        token, _ = store.issue('device', serial='SN1')
        handler = self.control_handler('/api/devices')
        handler.command, handler.auth_token, handler.grant_store = 'GET', 'owner', store
        handler.headers = {'Authorization': 'Bearer ' + token}
        connection = mock.Mock()
        reply = connection.getresponse.return_value
        reply.status = 200
        reply.read.return_value = json.dumps({'devices': [{'serial': 'SN1'}], 'usb_serial_warnings': [
            {'port': '2-1', 'chip': 'CH340', 'brltty_rule': True}]}).encode()
        with mock.patch.object(control, 'UnixHTTPConnection', return_value=connection):
            handler.do_GET()
        status, data = self.result(handler)
        self.assertEqual(status, 200)
        self.assertNotIn('usb_serial_warnings', data)

    def test_scoped_device_list_exposes_only_visible_port_aliases(self):
        store = AgentGrantStore(':memory:')
        self.addCleanup(store.close)
        token, _ = store.issue('device', serial='SN1')
        handler = self.control_handler('/api/devices')
        handler.command, handler.auth_token, handler.grant_store = 'GET', 'owner', store
        handler.headers = {'Authorization': 'Bearer ' + token}
        connection = mock.Mock()
        reply = connection.getresponse.return_value
        reply.status = 200
        reply.read.return_value = json.dumps({'devices': [
            {'key': 'a', 'serial': 'SN1', 'by_path': 'usb-0:1.1', 'port_alias': 'A1', 'port_addressable': True},
            {'key': 'b', 'serial': 'SN2', 'by_path': 'usb-0:2.1', 'port_alias': 'A2', 'port_addressable': True}],
            'server_time': 1, 'storage': {'available': True}}).encode()
        with mock.patch.object(control, 'UnixHTTPConnection', return_value=connection):
            handler.do_GET()
        status, data = self.result(handler)
        self.assertEqual(status, 200, data)
        self.assertEqual([row['key'] for row in data['devices']], ['a'])
        self.assertEqual(data['devices'][0]['port_alias'], 'A1')
        serialized = json.dumps(data)
        for hidden in ('A2', 'usb-0:2.1', 'SN2'):
            self.assertNotIn(hidden, serialized)

    def test_connection_scope_exposes_alias_only_for_live_attachment(self):
        store = AgentGrantStore(':memory:')
        self.addCleanup(store.close)
        token, _ = store.issue('connection', key='live', connection_id='attachment-1')
        handler = self.control_handler('/api/devices')
        handler.command, handler.auth_token, handler.grant_store = 'GET', 'owner', store
        handler.headers = {'Authorization': 'Bearer ' + token}
        connection = mock.Mock()
        reply = connection.getresponse.return_value
        reply.status = 200
        reply.read.return_value = json.dumps({'devices': [
            {'key': 'live', 'connection_id': 'attachment-1', 'alive': True,
             'by_path': 'usb-0:1.1', 'port_alias': 'A1', 'port_addressable': True},
            {'key': 'offline', 'connection_id': 'attachment-1', 'alive': False,
             'by_path': 'usb-0:1.2', 'port_alias': 'A2', 'port_addressable': True},
            {'key': 'other', 'connection_id': 'attachment-2', 'alive': True,
             'by_path': 'usb-0:1.3', 'port_alias': 'A3', 'port_addressable': True}],
            'server_time': 2}).encode()
        with mock.patch.object(control, 'UnixHTTPConnection', return_value=connection):
            handler.do_GET()
        status, data = self.result(handler)
        self.assertEqual(status, 200, data)
        self.assertEqual([row['key'] for row in data['devices']], ['live'])
        self.assertEqual(data['devices'][0]['port_alias'], 'A1')
        serialized = json.dumps(data)
        for hidden in ('A2', 'A3', 'usb-0:1.2', 'usb-0:1.3'):
            self.assertNotIn(hidden, serialized)

    def test_connection_grant_pins_reads_and_writes_against_forged_target_fields(self):
        store = AgentGrantStore(':memory:')
        self.addCleanup(store.close)
        token, grant = store.issue('connection', key='pending', connection_id='attachment-1')
        reply = mock.Mock(status=200)
        reply.getheader.return_value = None
        connection = mock.Mock()
        connection.getresponse.return_value = reply
        for route, payload in (('/api/session?key=other&serial=OTHER&connection_id=replacement', None),
                ('/api/session-send', {'key': 'other', 'sid': 'serial', 'serial': 'OTHER',
                                       'connection_id': 'replacement', 'actor': 'web', 'data': 'help\r'})):
            with self.subTest(route=route):
                handler = self.control_handler(route)
                handler.command, handler.auth_token, handler.grant_store = 'POST' if payload else 'GET', 'owner', store
                raw = json.dumps(payload).encode() if payload else b''
                handler.headers = {'Authorization': 'Bearer ' + token, 'Content-Length': str(len(raw)),
                                   'X-DeckLab-Connection': 'replacement', 'X-DeckLab-Actor': 'web'}
                handler.rfile = io.BytesIO(raw)
                reply.read.side_effect = [b'{}', b'']
                with mock.patch.object(control, 'UnixHTTPConnection', return_value=connection):
                    handler.do_POST() if payload else handler.do_GET()
                forwarded = connection.request.call_args
                self.assertEqual(forwarded.kwargs['headers']['X-DeckLab-Connection'], 'attachment-1')
                self.assertEqual(forwarded.kwargs['headers']['X-DeckLab-Actor'], grant['actor'])
                if payload:
                    target = json.loads(forwarded.kwargs['body'])
                    self.assertEqual(target['connection_id'], 'attachment-1')
                    self.assertEqual(target['actor'], grant['actor'])
                    self.assertNotIn('serial', target)
                else:
                    self.assertIn('connection_id=attachment-1', forwarded.args[1])
                    self.assertNotIn('replacement', forwarded.args[1])
                    self.assertNotIn('serial=', forwarded.args[1])

    def test_connection_grant_is_issued_only_for_current_live_selection(self):
        store = AgentGrantStore(':memory:')
        self.addCleanup(store.close)
        for alive, expected in ((True, 200), (False, 409)):
            handler = self.control_handler('/api/agent-share')
            handler.command, handler.auth_token, handler.grant_store = 'POST', 'owner', store
            raw = json.dumps({'scope': 'connection', 'key': 'pending', 'connection_id': 'attachment-1'}).encode()
            handler.headers = {'Authorization': 'Bearer owner', 'Content-Length': str(len(raw))}
            handler.rfile = io.BytesIO(raw)
            reply = mock.Mock(status=200)
            reply.read.return_value = json.dumps({'devices': [
                {'key': 'pending', 'connection_id': 'attachment-1', 'alive': alive}]}).encode()
            connection = mock.Mock()
            connection.getresponse.return_value = reply
            with mock.patch.object(control, 'UnixHTTPConnection', return_value=connection):
                handler.do_POST()
            self.assertEqual(self.result(handler)[0], expected)
            if alive:
                issued = self.result(handler)[1]
                self.assertEqual(store.lookup(issued['token'])['connection_id'], 'attachment-1')

    def test_collector_refuses_stale_or_offline_connection_before_any_input(self):
        self.device.connection_id = 'replacement'
        self.device.present = True
        self.device.fd = 1
        self.device.stop.is_set.return_value = False
        body = json.dumps({'key': 'board-key', 'connection_id': 'attachment-1', 'data': 'help\r'}).encode()
        for current, alive in (('replacement', True), ('attachment-1', False)):
            with self.subTest(current=current, alive=alive):
                self.device.connection_id, self.device.fd = current, 1 if alive else None
                handler = self.handler('/api/send', body, {'Content-Length': str(len(body)),
                                       'X-DeckLab-Connection': 'attachment-1'})
                handler.do_POST()
                self.assertEqual(self.result(handler)[0], 404)
                self.device.send.assert_not_called()

    def test_unidentified_current_connection_accepts_raw_terminal_input_without_probe(self):
        self.device.serial = ''
        self.device.connection_id, self.device.present, self.device.fd = 'attachment-1', True, 1
        self.device.stop.is_set.return_value = False
        self.device.send.return_value = (True, '')
        body = json.dumps({'key': 'board-key', 'connection_id': 'attachment-1', 'data': 'help\r'}).encode()
        handler = self.handler('/api/send', body, {'Content-Length': str(len(body)),
                               'X-DeckLab-Connection': 'attachment-1', 'X-DeckLab-Actor': 'shared-agent/test'})
        handler.do_POST()
        self.assertEqual(self.result(handler)[0], 200)
        self.device.send.assert_called_once_with('help\r')
        self.device.run_probe.assert_not_called()

    def test_generation_change_during_terminal_read_does_not_expose_replacement_bytes(self):
        self.device.connection_id = 'attachment-1'
        def replacement(*args, **kwargs):
            self.device.connection_id = 'replacement'
            return 18, b'replacement-secret', True
        self.device.read.side_effect = replacement
        handler = self.handler('/api/session?key=board-key&connection_id=attachment-1&sid=serial')
        handler.do_GET()
        self.assertEqual(self.result(handler)[0], 404)
        self.assertNotIn(b'replacement-secret', handler.wfile.getvalue())

    def test_generation_change_during_boot_log_read_does_not_expose_replacement_archive(self):
        self.device.connection_id = 'attachment-1'
        self.device.log_files.return_value = []
        self.device.boot_epochs.return_value = [{'id': 'boot', 'size': 18, 'parts': []}]
        def replacement(*args):
            self.device.connection_id = 'replacement'
            return b'replacement-secret'
        handler = self.handler('/api/boot-log?key=board-key&connection_id=attachment-1&id=boot')
        with mock.patch.object(sd, 'read_epoch', side_effect=replacement):
            handler.do_GET()
        self.assertEqual(self.result(handler)[0], 404)
        self.assertNotIn(b'replacement-secret', handler.wfile.getvalue())

    def test_generation_change_while_opening_download_sends_no_file_bytes(self):
        self.device.connection_id = 'attachment-1'
        self.device.log_files.return_value = [{'name': 'serial.log'}]
        with tempfile.TemporaryDirectory() as directory:
            path = pathlib.Path(directory, 'serial.log')
            path.write_bytes(b'replacement-secret')
            self.device.stable_dir.return_value = directory
            def replacement(*args):
                self.device.connection_id = 'replacement'
                return path.open('rb')
            handler = self.handler('/api/log?key=board-key&connection_id=attachment-1&file=serial.log&download=1')
            with mock.patch.object(sd, 'open_archive', side_effect=replacement):
                handler.do_GET()
            self.assertEqual(self.result(handler)[0], 404)
            self.assertNotIn(b'replacement-secret', handler.wfile.getvalue())

    def test_generation_change_inside_sse_read_emits_no_replacement_event(self):
        self.device.connection_id = 'attachment-1'
        self.device.now_off.return_value = 18
        def replacement(*args, **kwargs):
            self.device.connection_id = 'replacement'
            return 18, b'replacement-secret', True
        self.device.read.side_effect = replacement
        handler = self.handler('/api/session-events?key=board-key&connection_id=attachment-1&sid=serial')
        handler.do_GET()
        self.assertEqual(handler.send_response.call_args.args[0], 200)
        self.device.read.assert_called_once_with(0, wait=0)
        self.assertEqual(handler.wfile.getvalue(), b'')

    def test_agent_credentials_cannot_read_or_write_managed_probe_settings(self):
        store = AgentGrantStore(':memory:')
        self.addCleanup(store.close)
        token, _ = store.issue('connection', key='pending', connection_id='attachment-1')
        for credential in (token, 'named-agent-token'):
            for method in ('GET', 'POST'):
                handler = self.control_handler('/api/probe-settings?key=pending')
                handler.command, handler.auth_token, handler.grant_store = method, 'owner', store
                handler.agent_tokens = {'agent': 'named-agent-token'}
                handler.headers = {'Authorization': 'Bearer ' + credential}
                with mock.patch.object(control, 'UnixHTTPConnection') as upstream:
                    handler.do_POST() if method == 'POST' else handler.do_GET()
                self.assertEqual(self.result(handler)[0], 403)
                upstream.assert_not_called()

    def test_only_primary_access_can_forward_port_alias_changes(self):
        for method in ('GET', 'POST'):
            for owner in (False, True):
                handler = self.control_handler('/api/port-aliases')
                handler.auth_token, handler.command = 'fixture-owner', method
                credential = handler.auth_token if owner else handler._new_share()
                handler.headers = {'Authorization': 'Bearer ' + credential, 'X-DeckLab-Owner': '1'}
                if method == 'POST':
                    raw = json.dumps({'port': 'usb-a', 'alias': ''}).encode()
                    handler.rfile = io.BytesIO(raw)
                    handler.headers.update({'Content-Length': str(len(raw)), 'Content-Type': 'application/json'})
                upstream = mock.Mock()
                upstream.getresponse.return_value = mock.Mock(
                    status=200, read=mock.Mock(side_effect=[b'{"ok":true}', b'']))
                with mock.patch.object(handler, '_collector_connection', return_value=upstream):
                    handler.do_POST() if method == 'POST' else handler.do_GET()
                self.assertEqual(handler.send_response.call_args.args[0], 200 if owner else 403)
                if owner:
                    self.assertEqual(upstream.request.call_args.kwargs['headers']['X-DeckLab-Owner'], '1')
                else:
                    upstream.request.assert_not_called()

    def test_named_agent_token_overrides_untrusted_actor_before_proxy(self):
        token = 't' * 40
        handler = self.control_handler('/api/session-send')
        handler.auth_token = 'owner-secret'
        handler.agent_tokens = {'claude-code': token}
        handler.command = 'POST'
        body = json.dumps({'sid': 'ssh1', 'actor': 'web', 'data': 'pwd\r'}).encode()
        handler.headers = {'Authorization': 'Bearer ' + token,
                           'Content-Type': 'application/json', 'Content-Length': str(len(body))}
        handler.rfile = io.BytesIO(body)
        connection = mock.Mock()
        connection.getresponse.return_value.status = 200
        connection.getresponse.return_value.getheader.return_value = None
        connection.getresponse.return_value.read.return_value = b''
        with mock.patch.object(control, 'UnixHTTPConnection', return_value=connection):
            handler.do_POST()
        forwarded = json.loads(connection.request.call_args.kwargs['body'])
        self.assertEqual(forwarded['actor'], 'claude-code')
        self.assertEqual(connection.request.call_args.kwargs['headers']['Content-Length'],
                         str(len(connection.request.call_args.kwargs['body'])))

    def test_agent_credentials_cannot_confirm_archive_association_even_with_web_actor(self):
        with tempfile.TemporaryDirectory() as folder:
            store = AgentGrantStore(str(pathlib.Path(folder) / 'grants.sqlite3'))
            self.addCleanup(store.close)
            all_token, _ = store.issue('all')
            device_token, _ = store.issue('device', 'SN1')
            for token in ('named-agent-token', all_token, device_token):
                for route in ('/api/identify', '/api/task-start'):
                    for association in (None, {}, {'nonce': 'challenge', 'serial': 'SN1', 'reason': 'verified'}):
                        with self.subTest(token_type=token[:10], route=route, association=association):
                            handler = self.control_handler(route)
                            handler.auth_token, handler.grant_store = 'owner', store
                            handler.agent_tokens = {'agent': 'named-agent-token'}
                            payload = {'key': 'board-key', 'kind': 'identify', 'actor': 'web',
                                       'association': association}
                            body = json.dumps(payload).encode()
                            handler.command = 'POST'
                            handler.headers = {'Authorization': 'Bearer ' + token,
                                               'Content-Length': str(len(body))}
                            handler.rfile = io.BytesIO(body)
                            with mock.patch.object(control, 'UnixHTTPConnection') as connection:
                                handler.do_POST()
                                connection.assert_not_called()
                            self.assertEqual(self.result(handler)[0], 403)

    def test_scoped_agent_grant_filters_devices_and_pins_post_to_serial(self):
        with tempfile.TemporaryDirectory() as folder:
            store = AgentGrantStore(str(pathlib.Path(folder) / 'grants.sqlite3'))
            self.addCleanup(store.close)
            token, grant = store.issue('device', 'SN1')
            headers = {'Authorization': 'Bearer ' + token}
            handler = self.control_handler('/api/devices')
            handler.auth_token, handler.grant_store, handler.headers = 'owner', store, headers
            handler.command = 'GET'
            reply = mock.Mock(status=200)
            reply.read.return_value = json.dumps({'devices': [
                {'key': 'A', 'serial': 'SN1'}, {'key': 'B', 'serial': 'SN2'}]}).encode()
            connection = mock.Mock()
            connection.getresponse.return_value = reply
            with mock.patch.object(control, 'UnixHTTPConnection', return_value=connection):
                handler.do_GET()
            self.assertEqual([item['key'] for item in self.result(handler)[1]['devices']], ['A'])

            body = json.dumps({'key': 'B', 'actor': 'web', 'data': 'pwd\r'}).encode()
            handler = self.control_handler('/api/session-send')
            handler.auth_token, handler.grant_store = 'owner', store
            handler.headers = dict(headers, **{'Content-Length': str(len(body))})
            handler.headers['X-DeckLab-Client-Id'] = 'mcpc-' + 'a' * 16
            handler.rfile, handler.command = io.BytesIO(body), 'POST'
            reply = mock.Mock(status=200)
            reply.getheader.return_value = None
            reply.read.return_value = b''
            connection.getresponse.return_value = reply
            with mock.patch.object(control, 'UnixHTTPConnection', return_value=connection):
                handler.do_POST()
            self.assertNotIn('X-DeckLab-Client-Id', connection.request.call_args.kwargs['headers'])
            forwarded = json.loads(connection.request.call_args.kwargs['body'])
            self.assertTrue(forwarded['actor'].startswith('shared-agent/'))
            self.assertEqual((forwarded['serial'], forwarded['actor']), ('SN1', grant['actor']))

            log = self.control_handler('/api/logs?key=A&serial=SN2')
            log.auth_token, log.grant_store, log.headers = 'owner', store, headers
            log.command = 'GET'
            with mock.patch.object(control, 'UnixHTTPConnection', return_value=connection):
                log.do_GET()
            forwarded_path = connection.request.call_args.args[1]
            self.assertIn('serial=SN1', forwarded_path)
            self.assertNotIn('SN2', forwarded_path)

            compare = self.control_handler('/api/boot-compare?left_serial=SN2&right_serial=SN1')
            compare.auth_token, compare.grant_store, compare.headers = 'owner', store, headers
            compare.command = 'GET'
            compare.do_GET()
            self.assertEqual(self.result(compare)[0], 403)

            denied = self.control_handler('/api/health')
            denied.auth_token, denied.grant_store, denied.headers = 'owner', store, headers
            denied.command = 'GET'
            denied.do_GET()
            self.assertEqual(self.result(denied)[0], 403)

            diagnostics = self.control_handler('/api/diagnostics')
            diagnostics.auth_token, diagnostics.grant_store, diagnostics.headers = 'owner', store, headers
            diagnostics.command = 'GET'
            diagnostics.do_GET()
            self.assertEqual(self.result(diagnostics)[0], 403)

            task_query = self.control_handler('/api/task?key=A&serial=SN2&id=task-id&actor=web')
            task_query.auth_token, task_query.grant_store = 'owner', store
            task_query.headers = dict(headers, **{'X-DeckLab-Actor': 'web'})
            task_query.command = 'GET'
            with mock.patch.object(control, 'UnixHTTPConnection', return_value=connection):
                task_query.do_GET()
            forwarded = connection.request.call_args
            self.assertIn('serial=SN1', forwarded.args[1])
            self.assertEqual(forwarded.kwargs['headers']['X-DeckLab-Actor'], grant['actor'])
            body = json.dumps({'key': 'A', 'kind': 'ssh-enable'}).encode()
            privileged = self.control_handler('/api/task-start')
            privileged.auth_token, privileged.grant_store = 'owner', store
            privileged.headers = dict(headers, **{'Content-Length': str(len(body))})
            privileged.rfile, privileged.command = io.BytesIO(body), 'POST'
            privileged.do_POST()
            self.assertEqual(self.result(privileged)[0], 403)

            body = json.dumps({'key': 'A', 'kind': 'file-copy', 'to_key': 'B'}).encode()
            scoped_copy = self.control_handler('/api/task-start')
            scoped_copy.auth_token, scoped_copy.grant_store = 'owner', store
            scoped_copy.headers = dict(headers, **{'Content-Length': str(len(body))})
            scoped_copy.rfile, scoped_copy.command = io.BytesIO(body), 'POST'
            with mock.patch.object(control, 'UnixHTTPConnection') as upstream:
                scoped_copy.do_POST()
            self.assertEqual(self.result(scoped_copy)[0], 403)
            upstream.assert_not_called()

            features = self.control_handler('/api/capabilities')
            features.auth_token, features.grant_store, features.headers = 'owner', store, headers
            features.command = 'GET'
            reply.read.side_effect = [b'{"api_version":1}', b'']
            with mock.patch.object(control, 'UnixHTTPConnection', return_value=connection):
                features.do_GET()
            self.assertEqual(connection.request.call_args.args[1], '/api/capabilities')
            self.assertEqual(self.result(features)[0], 200)

    def test_revoked_agent_token_cannot_reuse_open_mode_bypass(self):
        with tempfile.TemporaryDirectory() as folder:
            store = AgentGrantStore(str(pathlib.Path(folder) / 'grants.sqlite3'))
            self.addCleanup(store.close)
            token, grant = store.issue('all')
            handler = self.control_handler('/api/devices')
            handler.auth_token, handler.grant_store = '', store
            handler.headers = {'Authorization': 'Bearer ' + token}
            self.assertTrue(handler._authorized())
            store.revoke(grant['id'])
            self.assertFalse(handler._authorized())
            self.assertFalse(handler._owner_authorized())
            handler.auth_token = 'owner-secret'
            handler.trust_loopback = True
            handler.client_address = ('127.0.0.1', 12345)
            self.assertFalse(handler._authorized())

    def test_shared_browser_can_delegate_agent_access_and_revoke_it(self):
        with tempfile.TemporaryDirectory() as folder:
            store = AgentGrantStore(str(pathlib.Path(folder) / 'grants.sqlite3'))
            self.addCleanup(store.close)
            owner = self.control_handler('/api/access')
            owner.auth_token = 'secret'
            share = owner._new_share()
            headers = {'Cookie': 'decklab_share=' + share}
            access = self.control_handler('/api/access')
            access.auth_token, access.grant_store, access.headers = 'secret', store, headers
            access.do_GET()
            self.assertTrue(self.result(access)[1]['agent_share_enabled'])
            self.assertFalse(self.result(access)[1]['share_enabled'])
            issue = self.control_handler('/api/agent-share')
            issue.auth_token, issue.grant_store = 'secret', store
            raw = json.dumps({'scope': 'device', 'serial': 'SN1'}).encode()
            issue.headers = dict(headers, **{'Content-Length': str(len(raw))})
            issue.rfile = io.BytesIO(raw)
            issue.do_POST()
            status, grant = self.result(issue)
            self.assertEqual(status, 200)
            self.assertEqual(store.lookup(grant['token'])['serial'], 'SN1')
            listing = self.control_handler('/api/agent-grants')
            listing.auth_token, listing.grant_store, listing.headers = 'secret', store, headers
            listing.do_GET()
            self.assertEqual(self.result(listing)[1]['grants'][0]['id'], grant['grant']['id'])
            revoke = self.control_handler('/api/agent-revoke')
            revoke.auth_token, revoke.grant_store = 'secret', store
            raw = json.dumps({'id': grant['grant']['id']}).encode()
            revoke.headers = dict(headers, **{'Content-Length': str(len(raw))})
            revoke.rfile = io.BytesIO(raw)
            with mock.patch.object(revoke, '_close_revoked_sessions', return_value=0):
                revoke.do_POST()
            self.assertEqual(self.result(revoke)[0], 200)
            self.assertIsNone(store.lookup(grant['token']))
            expired = self.control_handler('/api/access')
            expired.auth_token, expired.grant_store, expired.headers = 'secret', store, headers
            with mock.patch.object(control.time, 'time', return_value=10**12):
                self.assertFalse(expired._agent_share_authorized())

    def test_shared_agent_cannot_mint_or_revoke_grants_or_rename_board(self):
        with tempfile.TemporaryDirectory() as folder:
            store = AgentGrantStore(str(pathlib.Path(folder) / 'grants.sqlite3'))
            self.addCleanup(store.close)
            token, _ = store.issue('all')
            headers = {'Authorization': 'Bearer ' + token}
            for route, body in (('/api/agent-share', {'scope': 'all'}),
                                ('/api/agent-revoke', {'id': '0123456789abcdef'}),
                                ('/api/label', {'key': 'board-key', 'label': 'new'})):
                with self.subTest(route=route):
                    handler = self.control_handler(route)
                    handler.auth_token, handler.grant_store = 'owner', store
                    raw = json.dumps(body).encode()
                    handler.headers = dict(headers, **{'Content-Length': str(len(raw))})
                    handler.rfile, handler.command = io.BytesIO(raw), 'POST'
                    handler.do_POST()
                    self.assertEqual(self.result(handler)[0], 403)

    def test_revoking_grant_closes_matching_live_ssh_sessions(self):
        grants = AgentGrantStore(':memory:')
        self.addCleanup(grants.close)
        attach_agent_grants(self.manager, grants)
        _, grant = grants.issue('all')
        actor = grant['actor']
        matching = mock.Mock(actor=actor, _thread=None)
        other = mock.Mock(actor='another-agent')
        self.device.sessions_lock = threading.RLock()
        self.device.ssh_sessions = {'ssh1': matching, 'ssh2': other}
        self.device.close_session.return_value = True
        body = json.dumps({'actor': actor}).encode()
        handler = self.handler('/api/agent-revoke', body)
        handler.do_POST()
        self.assertEqual(self.result(handler)[1]['closed_sessions'], 1)
        self.device.close_session.assert_called_once_with('ssh1')

    def test_cli_is_self_hosted_and_legacy_agent_files_are_not_published(self):
        handler = self.control_handler('/decklabctl.py')
        handler.auth_token = 'owner-secret'
        handler.do_GET()
        self.assertEqual(handler.send_response.call_args.args[0], 200)
        self.assertIn('charset=utf-8', dict(call.args for call in handler.send_header.call_args_list)['Content-type'])
        self.assertEqual(handler.wfile.getvalue(), (ROOT / 'decklabctl.py').read_bytes())
        for route in ('/skills/decklab-board/SKILL.md', '/skills/seriald-board/SKILL.md',
                      '/decklab_mcp.py', '/requirements-mcp.txt', '/pyproject.toml', '/private.py'):
            with self.subTest(route=route):
                handler = self.control_handler(route)
                handler.auth_token = 'owner-secret'
                handler.do_GET()
                self.assertEqual(self.result(handler)[0], 401)
                handler = self.control_handler(route)
                handler.auth_token = ''
                handler.do_GET()
                self.assertEqual(self.result(handler)[0], 404)

    def test_revocation_between_authentication_and_proxy_never_drops_agent_scope(self):
        store = AgentGrantStore(':memory:')
        self.addCleanup(store.close)
        token, grant = store.issue('connection', key='pending', connection_id='attachment-1')
        handler = self.control_handler('/api/devices')
        handler.command, handler.auth_token, handler.grant_store = 'GET', 'owner', store
        handler.headers = {'Authorization': 'Bearer ' + token}
        self.assertTrue(handler._authorized())
        store.revoke(grant['id'])
        with mock.patch.object(control, 'UnixHTTPConnection') as upstream:
            handler._proxy()
        self.assertEqual(self.result(handler)[0], 401)
        upstream.assert_not_called()

    def test_protected_lan_requires_authentication_on_local_and_remote_addresses(self):
        local = self.control_handler('/healthz')
        local.auth_token = 'secret'
        local.trust_loopback = True
        local.client_address = ('127.0.0.1', 12345)
        local.headers = {'Host': 'localhost:8898'}
        local.connection = mock.Mock()
        local.connection.getsockname.return_value = ('127.0.0.1', 8898)
        local.do_GET()
        self.assertEqual(local.send_response.call_args.args[0], 401)
        for override in ({'Forwarded': 'for=192.0.2.10'}, {'X-Forwarded-Host': 'other.example.test'},
                         {'Sec-Fetch-Site': 'cross-site'},
                         {'Host': 'station.example.test'}, {'Origin': 'https://other.example.test'},
                         {'Host': 'localhost:9999'}):
            local.headers = {'Host': 'localhost:8898', **override}
            self.assertFalse(local._owner_authorized())

        remote = self.control_handler('/healthz')
        remote.auth_token = 'secret'
        remote.trust_loopback = True
        remote.client_address = ('192.0.2.10', 12345)
        remote.do_GET()
        self.assertEqual(remote.send_response.call_args.args[0], 401)
        self.assertEqual(self.result(remote)[1]['code'], 'unauthorized')

    def test_managed_browser_setup_login_and_logout_use_one_identity(self):
        from decklab_core.web_settings import WebSettings
        from urllib.parse import urlencode

        with tempfile.TemporaryDirectory() as directory, mock.patch.object(control.ControlHandler, 'auth_token', ''):
            settings = WebSettings(pathlib.Path(directory) / 'web-settings.json', {'DECKLAB_BIND':'0.0.0.0'})
            store = AgentGrantStore(':memory:')
            self.addCleanup(store.close)
            password = 'test password set by installer'

            def request(route, *, peer='127.0.0.1', host='127.0.0.1:8898', data=None, cookie='', origin=None):
                handler = self.control_handler(route)
                handler.require_login, handler.settings, handler.grant_store = True, settings, store
                handler.server.server_address = ('0.0.0.0',8898)
                handler.command = 'GET' if data is None else 'POST'
                handler.client_address = (peer, 54000)
                local = '127.0.0.1' if host.startswith('127.0.0.1:') else '192.0.2.20'
                handler.connection = mock.Mock(getsockname=lambda: (local, 8898))
                handler.headers = {'Host':host, 'Cookie':cookie}
                if data is None:
                    handler.do_GET()
                else:
                    body = urlencode(data).encode()
                    handler.headers.update({'Origin':origin or 'http://' + host,
                                            'Content-Type':'application/x-www-form-urlencoded', 'Content-Length':str(len(body))})
                    handler.rfile = io.BytesIO(body)
                    handler.do_POST()
                return handler, handler.send_response.call_args.args[0], dict(call.args for call in handler.send_header.call_args_list)

            _, status, headers = request('/')
            self.assertEqual((status, headers['Location']), (303, '/setup'))
            _, status, _ = request('/api/devices')
            self.assertEqual(status, 428)
            remote = {'peer':'192.0.2.100', 'host':'192.0.2.20:8898'}
            form = {'password':password, 'confirm':password}
            self.assertEqual(request('/setup', data=form, **remote)[1], 403)
            self.assertEqual(request('/setup', data=form, origin='http://example.test')[1], 403)
            _, status, headers = request('/setup', data=form)
            self.assertEqual(status, 303)
            self.assertEqual(headers['Location'], '/?setup=workstation')
            self.assertIn('HttpOnly; SameSite=Strict', headers['Set-Cookie'])
            self.assertEqual(settings.effective()['environment']['AUTH_TOKEN'], password)
            self.assertEqual(request('/setup', data=form)[1], 403)
            _, status, headers = request('/login', data={'password':password}, **remote)
            self.assertEqual(status, 303)
            session = headers['Set-Cookie'].split(';', 1)[0]
            _, status, _ = request('/api/collaborators', cookie=session, **remote)
            self.assertEqual(status, 200)
            # The onboarding step survives sign-in on the HTTPS entry.
            _, status, headers = request('/?setup=wiring', **remote)
            self.assertEqual((status, headers['Location']), (303, '/login?setup=wiring'))
            handler, status, _ = request('/login?setup=wiring', **remote)
            self.assertIn(b'action="/login?setup=wiring"', handler.wfile.write.call_args.args[0]
                          if isinstance(handler.wfile, mock.Mock) else handler.wfile.getvalue())
            _, status, headers = request('/login?setup=wiring', data={'password':password}, **remote)
            self.assertEqual((status, headers['Location']), (303, '/?setup=wiring'))
            _, status, headers = request('/?setup=//example.test', **remote)
            self.assertEqual((status, headers['Location']), (303, '/login'))
            _, status, _ = request('/api/collaborators', **remote)
            self.assertEqual(status, 401)
            _, status, _ = request('/logout', cookie=session, data={}, **remote)
            self.assertEqual(status, 303)
            self.assertEqual(request('/api/collaborators', cookie=session, **remote)[1], 401)

    def test_share_link_grants_expiring_browser_cookie_but_cannot_create_more_links(self):
        owner = self.control_handler('/api/share-link')
        owner.auth_token = 'secret'
        owner.headers = {'Authorization': 'Bearer secret'}
        owner.do_POST()
        self.assertEqual(owner.send_response.call_args.args[0], 200)
        path = json.loads(owner.wfile.getvalue())['path']

        guest = self.control_handler(path)
        guest.auth_token = 'secret'
        guest.do_GET()
        self.assertEqual(guest.send_response.call_args.args[0], 303)
        cookie = dict(call.args for call in guest.send_header.call_args_list)['Set-Cookie']
        self.assertIn('HttpOnly', cookie)

        page = self.control_handler('/healthz')
        page.auth_token = 'secret'
        page.headers = {'Cookie': cookie.split(';', 1)[0]}
        page.do_GET()
        self.assertEqual(page.send_response.call_args.args[0], 200)

        agent = self.control_handler('/healthz')
        agent.auth_token = 'secret'
        agent.headers = {'Authorization': 'Bearer ' + path.rsplit('/', 1)[-1]}
        agent.do_GET()
        self.assertEqual(agent.send_response.call_args.args[0], 200)

        denied = self.control_handler('/api/share-link')
        denied.auth_token = 'secret'
        denied.headers = page.headers
        denied.do_POST()
        self.assertEqual(denied.send_response.call_args.args[0], 403)

        with mock.patch.object(control.time, 'time', return_value=control.time.time() + 90000):
            expired = self.control_handler('/healthz')
            expired.auth_token = 'secret'
            expired.headers = page.headers
            expired.do_GET()
        self.assertEqual(expired.send_response.call_args.args[0], 401)

    def test_web_share_can_read_flash_identity_but_cannot_modify_it_or_run_sequences(self):
        with tempfile.TemporaryDirectory() as folder:
            store = AgentGrantStore(str(pathlib.Path(folder) / 'grants.sqlite3'))
            self.addCleanup(store.close)
            token, _ = store.issue('device', 'SN1')
            owner = self.control_handler('/api/flash-target')
            owner.auth_token = 'owner-secret'
            share = owner._new_share()
            share_headers = {'Cookie': 'decklab_share=' + share}
            bearer = {'Authorization': 'Bearer ' + token}
            cases = [
                (share_headers, 'eeprom-read', 202),
                (share_headers, 'eeprom-save', 403),
                (share_headers, 'sequence-run', 403),
                ({'Authorization': 'Bearer ' + share}, 'eeprom-read', 403),
                (bearer, 'eeprom-read', 403),
                (dict(share_headers, **bearer), 'eeprom-read', 403),
                ({}, 'eeprom-read', 401),
                ({'Authorization': 'Bearer owner-secret'}, 'eeprom-save', 202),
            ]
            for headers, action, expected in cases:
                with self.subTest(action=action, expected=expected, headers=list(headers)):
                    handler = self.control_handler('/api/flash-target')
                    handler.auth_token, handler.grant_store, handler.command = owner.auth_token, store, 'POST'
                    payload = {'action': action, 'target_id': 'physical-target',
                               'target_generation': 'original-generation', 'request_id': 'flash-request'}
                    body = json.dumps(payload).encode()
                    handler.headers = dict(headers, **{'Content-Length': str(len(body))})
                    handler.rfile = io.BytesIO(body)
                    connection = mock.Mock()
                    connection.getresponse.return_value = mock.Mock(
                        status=202, read=mock.Mock(side_effect=[b'{"ok":true}', b'']))
                    with mock.patch.object(handler, '_collector_connection', return_value=connection) as upstream:
                        handler.do_POST()
                    self.assertEqual(self.result(handler)[0], expected)
                    if expected == 202:
                        self.assertEqual(json.loads(connection.request.call_args.kwargs['body']), payload)
                    else:
                        upstream.assert_not_called()

    def test_web_share_open_and_input_use_the_same_server_derived_adb_creator(self):
        owner = self.control_handler('/api/task-start')
        owner.auth_token = 'owner-secret'
        share = owner._new_share()
        client_id = 'browser-client-one'

        def request(route, payload, expected, *, cross_site=False, tab=None):
            handler = self.control_handler(route)
            handler.auth_token, handler.command = owner.auth_token, 'POST'
            data = json.dumps(payload).encode()
            handler.rfile = io.BytesIO(data)
            handler.headers = {'Cookie': 'decklab_share=' + share, 'Content-Length': str(len(data)),
                               'X-DeckLab-ADB-Share-Creator': 'forged-creator'}
            if tab is not None:
                handler.headers['X-DeckLab-Client-Id'] = tab
            if cross_site:
                handler.headers['Sec-Fetch-Site'] = 'cross-site'
            conn = mock.Mock()
            conn.getresponse.return_value = mock.Mock(
                status=200, read=mock.Mock(side_effect=[b'{"ok":true}', b'']))
            with mock.patch.object(handler, '_collector_connection', return_value=conn) as upstream:
                handler.do_POST()
            self.assertEqual(self.result(handler)[0], expected)
            if expected != 200:
                upstream.assert_not_called()
                return None
            sent = conn.request.call_args.kwargs
            self.assertEqual(sent['body'], data)
            self.assertEqual(sent['headers'].get('X-DeckLab-Client-Id'), tab)
            return sent['headers']['X-DeckLab-ADB-Share-Creator']

        opened = request('/api/task-start', {'kind': 'adb-connect'}, 200, tab=client_id)
        self.assertRegex(opened, r'^[0-9a-f]{16}$')
        self.assertEqual(request('/api/session-send', {'sid': 'adb-test', 'client_id': client_id}, 200), opened)
        self.assertNotEqual(request('/api/session-close', {'sid': 'adb-test'}, 200, tab='other-page'), opened)
        request('/api/session-send', {'sid': 'adb-test'}, 400, tab='two, values')
        request('/api/task-start', {'kind': 'adb-connect', 'client_id': None}, 400)
        request('/api/task-start', {'kind': 'adb-connect', 'client_id': client_id, 'recover_from': 'old'}, 403)
        request('/api/task-start', {'kind': 'adb-connect', 'client_id': client_id}, 403, cross_site=True)
        request('/api/session-takeover', {'sid': 'adb-test', 'client_id': client_id}, 403)

    def test_collector_checks_the_original_adb_share_creator(self):
        payload = {'sid': 'adb-test', 'client_id': 'browser-client-one', 'data': 'test'}
        creator = '1234567890abcdef'
        for stored, expected in ((creator, 200), ('0000000000000000', 403), (None, 403)):
            with self.subTest(stored=stored):
                handler = self.handler('/api/session-send', headers={'X-DeckLab-ADB-Share-Creator': creator})
                self.device.get_session.return_value = SimpleNamespace(share_creator=stored)
                with mock.patch.object(sd.DeviceActions, 'execute',
                                       return_value=SimpleNamespace(status=200, payload={'ok': True})) as execute:
                    handler._device_post('/api/session-send', payload, self.device, 'web')
                self.assertEqual(self.result(handler)[0], expected)
                self.assertEqual(execute.call_count, int(expected == 200))

    def test_named_collaboration_applies_permissions_to_all_web_channels(self):
        store = AgentGrantStore(':memory:')
        self.addCleanup(store.close)
        observer, _ = store.invite_collaborator('观察员', 'observer', False, 3600)
        operator, operator_row = store.invite_collaborator('操作者', 'operator', False, 3600)
        maintainer, _ = store.invite_collaborator('维护者', 'maintainer', True, 3600)

        def request(credential, path, payload=None, authorization=None):
            handler = self.control_handler(path)
            handler.auth_token, handler.grant_store = 'owner-secret', store
            handler.command = 'GET' if payload is None else 'POST'
            data = b'' if payload is None else json.dumps(payload).encode()
            handler.headers = {'Cookie':'decklab_share=' + credential, 'Content-Length':str(len(data)),
                               'Content-Type':'application/json', 'X-DeckLab-Collaborator':'forged'}
            if authorization:
                handler.headers['Authorization'] = authorization
            handler.rfile = io.BytesIO(data)
            conn = mock.Mock()
            conn.getresponse.return_value = mock.Mock(status=200, read=mock.Mock(side_effect=[b'{"ok":true}', b'']))
            with mock.patch.object(handler, '_collector_connection', return_value=conn) as upstream:
                (handler.do_GET if payload is None else handler.do_POST)()
            return self.result(handler), conn.request.call_args, upstream.called

        for path, payload in (
                ('/api/session-send', {'sid':'serial', 'data':'test'}),
                ('/api/task-start', {'kind':'adb-connect'}),
                ('/api/task-start', {'kind':'ssh-connect'}),
                ('/api/desktop/quick-open', {}),
                ('/api/task-start', {'kind':'hardware-reset'}),
                ('/api/task-start', {'kind':'file-upload', 'channel':'adb'})):
            with self.subTest(path=path, payload=payload):
                result, _, forwarded = request(observer, path, payload)
                self.assertEqual(result[0], 403)
                self.assertFalse(forwarded)
                result, upstream, forwarded = request(operator, path, {**payload, 'actor':'forged'})
                self.assertEqual(result[0], 200)
                self.assertTrue(forwarded)
                creator = json.loads(upstream.kwargs['headers']['X-DeckLab-Collaborator'])
                self.assertEqual(creator, {'id':operator_row['id'], 'name':'操作者'})
                self.assertEqual(json.loads(upstream.kwargs['body'])['actor'], 'web')
        self.assertEqual(request(observer, '/api/session?sid=serial')[0][0], 200)
        self.assertEqual(request(operator, '/api/task-start', {'kind':'ram-boot'})[0][0], 403)
        self.assertEqual(request(maintainer, '/api/task-start', {'kind':'ram-boot'})[0][0], 200)
        self.assertEqual(request(maintainer, '/api/flash-target', {'action':'eeprom-save'})[0][0], 403)
        self.assertEqual(request(maintainer, '/api/settings')[0][0], 403)
        self.assertEqual(request(operator, '/api/task-start', {'kind':'ssh-connect'}, 'Bearer invalid')[0][0], 401)
        self.assertEqual(request(operator, '/api/task-start', {'kind':'ssh-connect'}, 'Bearer ' + operator)[0][0], 401)
        store.change_collaborator(operator_row['id'], revoke=True)
        self.assertEqual(request(operator, '/api/session?sid=serial')[0][0], 401)

    def test_operator_issues_agent_and_http_operations_use_the_same_role(self):
        store = AgentGrantStore(':memory:')
        self.addCleanup(store.close)
        invitation, issuer = store.invite_collaborator('Operator', 'operator', True, 3600)

        def post(route, payload, authentication):
            handler = self.control_handler(route)
            handler.command, handler.auth_token, handler.grant_store, handler.require_login = 'POST', 'owner', store, True
            body = json.dumps(payload).encode()
            handler.headers = {'Content-Type':'application/json', 'Content-Length':str(len(body)), **authentication}
            handler.rfile = io.BytesIO(body)
            connection = mock.Mock()
            connection.getresponse.return_value = mock.Mock(status=200, read=mock.Mock(side_effect=[b'{"ok":true}', b'']))
            with mock.patch.object(handler, '_collector_connection', return_value=connection) as upstream:
                handler.do_POST()
            return self.result(handler), upstream.called

        browser = {'Cookie':'decklab_share=' + invitation}
        (status, issued), _ = post('/api/agent-share', {'scope':'all','name':'Operator Agent'}, browser)
        self.assertEqual((status, issued['grant']['role'], issued['grant']['issuer']), (200,'operator',issuer['id']))
        self.assertEqual(post('/api/agent-share', {'scope':'all','role':'maintainer'}, browser)[0][0], 403)
        agent = {'Authorization':'Bearer ' + issued['token']}
        for credential in (browser, agent):
            self.assertEqual(post('/api/task-start', {'kind':'adb-connect'}, credential), ((200, {'ok':True}), True))
            denied, forwarded = post('/api/task-start', {'kind':'ram-boot'}, credential)
            self.assertEqual(denied[0], 403)
            self.assertFalse(forwarded)
        self.assertEqual(post('/api/agent-share', {'scope':'all'}, agent)[0][0], 403)
        read_only, _ = store.issue('all', issuer=issuer['id'], role='observer')
        denied, forwarded = post('/api/session-send', {'sid':'serial','data':'pwd'}, {'Authorization':'Bearer ' + read_only})
        self.assertEqual(denied[0], 403)
        self.assertFalse(forwarded)

    def test_admin_can_issue_named_invitation_and_browser_accepts_it(self):
        store = AgentGrantStore(':memory:')
        self.addCleanup(store.close)
        owner = self.control_handler('/api/collaborators')
        owner.auth_token, owner.grant_store, owner.command = 'owner-secret', store, 'POST'
        payload = json.dumps({'action':'invite', 'name':'同事甲', 'role':'operator', 'ttl':3600}).encode()
        owner.headers = {'Authorization':'Bearer owner-secret', 'Content-Length':str(len(payload))}
        owner.rfile = io.BytesIO(payload)
        owner.do_POST()
        status, invitation = self.result(owner)
        self.assertEqual(status, 201)
        self.assertEqual(invitation['member']['name'], '同事甲')
        self.assertNotIn(invitation['path'].rsplit('/', 1)[-1], repr(store.collaborators()))

        browser = self.control_handler(invitation['path'])
        browser.auth_token, browser.grant_store, browser.command = owner.auth_token, store, 'GET'
        browser.do_GET()
        self.assertEqual(browser.send_response.call_args.args[0], 303)
        cookies = [call.args[1] for call in browser.send_header.call_args_list if call.args[0] == 'Set-Cookie']
        self.assertEqual(len(cookies), 1)
        self.assertIn('HttpOnly', cookies[0])
        self.assertTrue(cookies[0].startswith('decklab_share=member-'))

    def test_health_reports_running_version_and_device_states(self):
        devices = [mock.Mock(serial='SN1', present=True),
                   mock.Mock(serial='', present=True),
                   mock.Mock(serial='SN2', present=False)]
        for device in devices:
            device.sessions_lock = threading.RLock()
        handler = self.handler('/api/health')
        with mock.patch.object(self.manager, 'all_devices', return_value=devices), \
                mock.patch.object(sd.shutil, 'disk_usage',
                                  return_value=mock.Mock(total=1000, free=600)):
            handler.do_GET()
        status, payload = self.result(handler)
        self.assertEqual(status, 200)
        self.assertEqual(payload['version'], __version__)
        self.assertEqual((payload['devices'], payload['online'], payload['pending'], payload['offline']),
                         (3, 1, 1, 1))
        self.assertTrue(payload['logging_ok'])

    def test_health_exposes_serial_and_ssh_log_failures(self):
        session = mock.Mock(sid='ssh1', log_error='ssh disk full')
        self.device.log_error = 'serial disk full'
        self.device.ssh_sessions = {'ssh1': session}
        handler = self.handler('/api/health')
        with mock.patch.object(self.manager, 'all_devices', return_value=[self.device]), \
                mock.patch.object(sd.shutil, 'disk_usage',
                                  return_value=mock.Mock(total=1000, free=0)):
            handler.do_GET()
        _, payload = self.result(handler)
        self.assertFalse(payload['logging_ok'])
        self.assertEqual([x['kind'] for x in payload['log_errors']], ['serial', 'ssh'])

    def test_health_reports_unavailable_disk_and_snapshots_sessions_under_lock(self):
        class SessionDirectory(dict):
            def values(inner):
                self.assertTrue(self.device.sessions_lock._is_owned())
                return super().values()
        self.device.log_error = ''
        self.device.ssh_sessions = SessionDirectory(
            ssh1=mock.Mock(sid='ssh1', log_error='disk unavailable'))
        handler = self.handler('/api/health')
        with mock.patch.object(sd.shutil, 'disk_usage', side_effect=OSError('missing mount')):
            handler.do_GET()
        status, payload = self.result(handler)
        self.assertEqual(status, 200)
        self.assertEqual(payload['storage'],
                         {'available': False, 'warning': True, 'reason': 'unavailable'})
        self.assertEqual((payload['disk_total'], payload['disk_free']), (0, 0))
        self.assertFalse(payload['logging_ok'])
        self.assertEqual(payload['log_errors'][0]['sid'], 'ssh1')

    def test_logs_list_uses_serial_archive_without_rewriting_files(self):
        self.device.log_files.return_value = [{'name': 'serial-20260919.log', 'size': 123}]
        self.device.boot_epochs.return_value = []
        self.device.stable_dir.return_value = str(ROOT / 'logs' / 'SN1')
        self.device.label = 'riscv-118'
        handler = self.handler('/api/logs?key=board-key')
        with mock.patch.object(sd.os, 'replace') as replace:
            handler.do_GET()
        status, payload = self.result(handler)
        self.assertEqual(status, 200)
        self.assertEqual(payload['serial'], 'SN1')
        self.assertEqual(payload['archive'], 'SN1')
        self.assertEqual(payload['files'][0]['size'], 123)
        replace.assert_not_called()

    def test_log_download_streams_original_bytes_with_attachment_name(self):
        with tempfile.TemporaryDirectory() as folder:
            path = pathlib.Path(folder) / 'serial-20260921.log'
            original = b'raw\x00serial\xfflog\n'
            path.write_bytes(original)
            self.device.log_files.return_value = [{'name': path.name, 'kind': 'serial'}]
            self.device.stable_dir.return_value = folder
            handler = self.handler('/api/log?key=board-key&file=' + path.name + '&download=1')
            handler.do_GET()
            self.assertEqual(handler.send_response.call_args.args[0], 200)
            self.assertEqual(handler.wfile.getvalue(), original)
            headers = dict(call.args for call in handler.send_header.call_args_list)
            self.assertIn('attachment', headers['Content-Disposition'])
            self.assertEqual(headers['Content-Length'], str(len(original)))

    def test_file_transfer_routes_pin_connection_and_do_not_audit_chunk_content(self):
        self.device.connection_id = 'attachment-1'
        self.device.file_transfer.start.return_value = {
            'id': 'abc', 'direction': 'upload', 'path': '/tmp/file',
            'size': 3, 'chunk_size': 2048, 'offset': 0}
        start = {'key': 'board-key', 'serial': 'SN1', 'connection_id': 'attachment-1',
                 'direction': 'upload', 'path': '/tmp/file', 'size': 3}
        handler = self.handler('/api/file-transfer/start', json.dumps(start).encode())
        handler.do_POST()
        self.assertEqual(self.result(handler)[0], 200)
        self.device.file_transfer.start.assert_called_once_with(
            'upload', '/tmp/file', 'attachment-1', actor='web', size=3, overwrite=False)
        self.manager.store.event.assert_called_once()
        self.manager.store.event.reset_mock()

        self.device.file_transfer.chunk.return_value = {'id': 'abc', 'offset': 3, 'bytes': 3}
        chunk = {'key': 'board-key', 'serial': 'SN1', 'connection_id': 'attachment-1',
                 'id': 'abc', 'offset': 0, 'data_b64': base64.b64encode(b'abc').decode()}
        handler = self.handler('/api/file-transfer/chunk', json.dumps(chunk).encode())
        handler.do_POST()
        self.assertEqual(self.result(handler)[0], 200)
        self.manager.store.event.assert_not_called()
        self.device.file_transfer.chunk.assert_called_once_with('abc', 'attachment-1', 0, 'YWJj')

    def test_human_takeover_of_agent_ssh_is_validated_and_audited(self):
        session = mock.Mock(actor='agent', takeovers=set())
        session.write.return_value = True
        self.device.get_session.return_value = session
        body = json.dumps({'key': 'board-key', 'serial': 'SN1', 'sid': 'ssh-agent',
                           'actor': 'web'}).encode()
        handler = self.handler('/api/session-takeover', body)
        handler.do_POST()
        status, payload = self.result(handler)
        self.assertEqual(status, 200)
        self.assertTrue(payload['ok'])
        self.assertIn('web', session.takeovers)
        self.manager.store.event.assert_called_once_with('SN1', 'web', 'session-takeover', 'ssh-agent')

    def test_agent_ssh_rejects_other_actor_until_explicit_takeover(self):
        session = mock.Mock(actor='agent', takeovers=set())
        session.write.return_value = True
        self.device.get_session.return_value = session
        base = {'key': 'board-key', 'serial': 'SN1', 'sid': 'ssh-agent', 'actor': 'web'}
        for route in ('/api/session-send', '/api/session-close', '/api/session-resize'):
            body = dict(base, data='pwd\r')
            if route == '/api/session-resize':
                body.update(cols=100, rows=30)
            handler = self.handler(route, json.dumps(body).encode())
            handler.do_POST()
            self.assertEqual(self.result(handler)[0], 403)
        session.write.assert_not_called()
        session.resize.assert_not_called()
        self.device.close_session.assert_not_called()

        takeover = self.handler('/api/session-takeover', json.dumps(base).encode())
        takeover.do_POST()
        self.assertEqual(self.result(takeover)[0], 200)
        send = self.handler('/api/session-send', json.dumps(dict(base, data='pwd\r')).encode())
        send.do_POST()
        self.assertEqual(self.result(send)[0], 200)
        session.write.assert_called_once_with('pwd\r')

    def test_invalid_offsets_are_rejected_without_reading_device(self):
        for route in ('serial', 'session'):
            for offset in ('-1', 'invalid', '1.5'):
                with self.subTest(route=route, offset=offset):
                    handler = self.handler('/api/%s?key=board-key&off=%s' % (route, offset))
                    handler.do_GET()
                    status, payload = self.result(handler)
                    self.assertEqual(status, 400)
                    self.assertEqual(payload['key'], 'board-key')
        self.device.read.assert_not_called()
        self.device.get_session.assert_not_called()

    def test_json_body_must_be_object(self):
        for value in ([], None, True, 'text', 12):
            with self.subTest(value=value):
                handler = self.handler('/api/send', json.dumps(value).encode())
                handler.do_POST()
                status, payload = self.result(handler)
                self.assertEqual(status, 400)
                self.assertEqual(payload['error'], 'JSON object required')
        self.device.send.assert_not_called()

    def test_invalid_json_values_fail_before_console_or_session_access(self):
        for raw in (b'{"key":"board-key","cols":Infinity,"rows":24}',
                    b'{"key":"board-key","data":"\\ud800"}',
                    b'{"key":"board-key","key":"other","data":"reboot"}',
                    b'{"key":"board-key","nested":' + b'[' * 2000 + b'0' + b']' * 2000 + b'}'):
            with self.subTest(raw=raw[:80]):
                handler = self.handler('/api/session-resize', raw)
                handler.do_POST()
                status, payload = self.result(handler)
                self.assertEqual(status, 400)
                self.assertEqual(payload['code'], 'invalid-argument')
        self.device.send.assert_not_called()
        self.device.get_session.assert_not_called()

    def test_control_share_json_uses_the_same_value_validation(self):
        for raw in (b'{"scope":"all","scope":"device"}', b'{"serial":"\\ud800"}',
                    b'{"ttl":NaN}', b'{"nested":' + b'[' * 100 + b'0' + b']' * 100 + b'}'):
            handler = self.control_handler('/api/agent-share')
            handler.headers = {'Content-Length': str(len(raw))}
            handler.rfile = io.BytesIO(raw)
            with self.subTest(raw=raw[:80]), self.assertRaises(ValueError):
                handler._small_json_body()

    def test_agent_proxy_rejects_invalid_json_before_contacting_collector(self):
        for raw in (b'{"kind":"identify","kind":"ssh-connect"}',
                    b'{"path":"\\ud800"}', b'{"size":1e999}'):
            handler = self.control_handler('/api/task-start')
            handler.command = 'POST'
            handler.headers = {'Content-Length': str(len(raw))}
            handler.rfile = io.BytesIO(raw)
            with self.subTest(raw=raw), \
                    mock.patch.object(handler, '_agent_grant', return_value={
                        'scope': 'all', 'actor': 'shared-agent/test'}), \
                    mock.patch.object(control, 'UnixHTTPConnection') as collector:
                handler._proxy()
                self.assertEqual(self.result(handler)[0], 400)
                collector.assert_not_called()

    def test_team_case_grants_do_not_allow_local_cases_or_connection_only_dispatch(self):
        for scope, source in [('device', 'local'), ('connection', 'titanx')]:
            raw = json.dumps({'kind': 'board-test', 'source': source, 'key': 'test'}).encode()
            handler = self.control_handler('/api/task-start')
            handler.command = 'POST'
            handler.headers = {'Content-Length': str(len(raw))}
            handler.rfile = io.BytesIO(raw)
            with self.subTest(scope=scope, source=source), mock.patch.object(handler, '_owner_authorized', return_value=False), \
                    mock.patch.object(handler, '_agent_grant', return_value={'scope': scope, 'actor': 'shared-agent/test'}), \
                    mock.patch.object(control, 'UnixHTTPConnection') as collector:
                handler._proxy()
                self.assertEqual(self.result(handler)[0], 403)
                collector.assert_not_called()

    def test_invalid_lengths_fail_before_body_read(self):
        for length, expected in (('-1', 413), ('65537', 413), ('invalid', 400)):
            with self.subTest(length=length):
                handler = self.handler('/api/send', headers={'Content-Length': length})
                handler.rfile = mock.Mock()
                handler.do_POST()
                status, _ = self.result(handler)
                self.assertEqual(status, expected)
                handler.rfile.read.assert_not_called()

    def test_request_timeout_has_explicit_response(self):
        handler = self.handler('/api/send', headers={'Content-Length': '20'})
        handler.rfile = mock.Mock()
        handler.rfile.read.side_effect = TimeoutError('slow body')
        handler.do_POST()
        status, payload = self.result(handler)
        self.assertEqual(status, 408)
        self.assertIn('timed out', payload['error'])
        self.device.send.assert_not_called()

    def test_incomplete_body_and_transfer_encoding_are_rejected(self):
        handler = self.handler('/api/send', b'{}', {'Content-Length': '20'})
        handler.do_POST()
        self.assertEqual(self.result(handler)[0], 400)
        handler = self.handler('/api/send', headers={'Content-Length': '20',
                                                    'Transfer-Encoding': 'chunked'})
        handler.rfile = mock.Mock()
        handler.do_POST()
        self.assertEqual(self.result(handler)[0], 400)
        handler.rfile.read.assert_not_called()

    def test_raw_serial_bytes_and_device_binding_are_preserved(self):
        # 故意停在汉字中间:JSON 文本可替换,但终端使用的 base64 必须逐字节不变。
        data = '中'.encode()[:2]
        self.device.read.return_value = (2, data, True)
        for path, sid in (('/api/serial?key=board-key&off=0', None),
                          ('/api/session?key=board-key&sid=serial&off=0', 'serial')):
            with self.subTest(path=path):
                handler = self.handler(path)
                handler.do_GET()
                status, payload = self.result(handler)
                self.assertEqual(status, 200)
                self.assertEqual(payload['key'], 'board-key')
                self.assertEqual(payload.get('sid'), sid)
                self.assertEqual(payload['off'], 2)
                self.assertEqual(base64.b64decode(payload['data_b64']), data)

    def test_serial_terminal_poll_returns_current_input_owner_even_without_new_output(self):
        self.device.read.return_value = (5, b'', True)
        peer = {'id': 'peer', 'actor': 'web', 'client_id': 'other-page'}
        with mock.patch.object(sd, 'transactions_for') as transactions:
            transactions.return_value.ownership.side_effect = [peer, None]
            for owner in (peer, None):
                handler = self.handler('/api/session?key=board-key&sid=serial&screen=1&off=5')
                handler.do_GET()
                status, payload = self.result(handler)
                self.assertEqual(status, 200)
                self.assertEqual(payload['input_owner'], owner)
                self.assertEqual((payload['off'], payload['data_b64']), (5, ''))
            raw = self.handler('/api/session?key=board-key&sid=serial&off=5')
            raw.do_GET()
            self.assertNotIn('input_owner', self.result(raw)[1])
            self.assertEqual(transactions.call_count, 2)

    def test_ssh_response_is_bound_to_requested_device_and_session(self):
        other = mock.Mock(key='other-key', serial='SN2', dev='/fake/ttyUSB1')
        board = Board({'serial': 'SN2', 'label': 'other-key', 'info': {}})
        board.connection = other
        self.manager.boards['SN2'] = board
        session = mock.Mock(ip='192.0.2.20')
        session.read.return_value = (4, b'\x80\xe4\xb8\xad', True)
        other.get_session.return_value = session
        handler = self.handler('/api/session?key=other-key&sid=ssh1&off=0')
        handler.do_GET()
        status, payload = self.result(handler)
        self.assertEqual(status, 200)
        self.assertEqual(payload['key'], 'other-key')
        self.assertEqual(payload['sid'], 'ssh1')
        self.assertEqual(payload['ip'], '192.0.2.20')
        self.assertEqual(base64.b64decode(payload['data_b64']), b'\x80\xe4\xb8\xad')
        self.device.get_session.assert_not_called()
        other.get_session.assert_called_once_with('ssh1')

    def test_action_response_keeps_original_device_binding(self):
        self.device.send.return_value = (True, '')
        handler = self.handler('/api/send', json.dumps({'key': 'board-key', 'data': 'x'}).encode())
        handler.do_POST()
        status, payload = self.result(handler)
        self.assertEqual(status, 200)
        self.assertEqual(payload['key'], 'board-key')
        self.device.send.assert_called_once_with('x')

    def test_native_registry_admits_direct_serial_input(self):
        self.manager.tasks = SimpleNamespace(registry_owner=SimpleNamespace(supports_board=True, supports_desktop=False))
        payload = {'key': 'board-key', 'data': 'uname\r'}
        handler = self.handler('/api/send', json.dumps(payload).encode())
        with (mock.patch('decklab_core.board_ownership.ownership_for', return_value=None),
              mock.patch.object(handler, '_device_post') as dispatch):
            handler.do_POST()
        dispatch.assert_called_once_with('/api/send', payload, self.device, 'web')

    def test_native_manual_probe_audits_the_carriage_return(self):
        self.manager.tasks = SimpleNamespace(registry_owner=SimpleNamespace(supports_board=True, supports_desktop=False))
        self.manager.store = None
        self.device.probed = 0
        self.device.send.return_value = (True, '')
        self.device.prepare_input_audit.side_effect = [OSError(), 'audit-reference']
        payload = {'key': 'board-key', 'data': 'not probe input'}
        with mock.patch('decklab_core.board_ownership.ownership_for', return_value=mock.MagicMock()):
            refused = self.handler('/api/probe', json.dumps(payload).encode())
            refused.do_POST()
            status, result = self.result(refused)
            self.assertEqual((status, result['code']), (503, 'input-audit-unavailable'))
            self.device.send.assert_not_called()
            completed = self.handler('/api/probe', json.dumps(payload).encode())
            completed.do_POST()
            status, result = self.result(completed)
            self.assertEqual((status, result['ok']), (200, True))
        self.device.send.assert_called_once_with('\r')
        self.device.record_input.assert_called_once_with('serial', 'web', '\r', audit='audit-reference')
        self.assertEqual(self.device.probed, 1)

    def test_rescue_step_success_requires_new_capture_bytes_to_confirm_recovery(self):
        self.device.operation_lock = threading.Lock()
        self.device.write_lock = threading.Lock()
        self.device.present = True
        self.device.fd = 42
        for output in (False, True):
            with self.subTest(new_output=output):
                self.device.bytes = 100
                def rescue_step(*args):
                    if output:
                        self.device.bytes += 5
                    return True, 'mock helper completed'
                handler = self.handler('/api/rescue', json.dumps({
                    'key': 'board-key', 'mode': 'rebind'}).encode())
                with mock.patch.object(sd, 'try_rescue', side_effect=rescue_step), \
                        mock.patch.object(self.manager, '_matches', return_value=True):
                    handler.do_POST()
                status, payload = self.result(handler)
                self.assertEqual(status, 200)
                self.assertTrue(payload['ok'])
                self.assertEqual(payload['recovered'], output)
                self.assertFalse(payload['requires_setup'])

    def test_busy_console_prevents_rescue_helper_invocation(self):
        self.device.operation_lock = threading.Lock()
        self.device.operation_lock.acquire()
        handler = self.handler('/api/rescue', json.dumps({'key': 'board-key', 'mode': 'rebind'}).encode())
        try:
            with mock.patch.object(sd, 'try_rescue') as rescue, \
                    mock.patch.object(self.manager, '_matches') as matches:
                handler.do_POST()
        finally:
            self.device.operation_lock.release()
        status, payload = self.result(handler)
        self.assertEqual(status, 409)
        self.assertEqual(payload['key'], 'board-key')
        self.assertFalse(payload['ok'])
        rescue.assert_not_called()
        matches.assert_not_called()

    def test_removed_soft_recovery_cannot_trigger_usb_rebind(self):
        handler = self.handler('/api/rescue', json.dumps({'key': 'board-key', 'mode': 'soft'}).encode())
        with mock.patch.object(sd, 'try_rescue') as rescue:
            handler.do_POST()
        status, payload = self.result(handler)
        self.assertEqual(status, 400)
        self.assertEqual(payload['error'], 'mode must be rebind')
        rescue.assert_not_called()


class RootRescueTests(unittest.TestCase):
    def test_any_failed_step_makes_entire_root_rebind_fail(self):
        for failed_suffix in ('usb/unbind', 'usb/bind'):
            with self.subTest(step=failed_suffix):
                file_mock = mock.mock_open()

                def open_file(path, mode):
                    if path.endswith(failed_suffix):
                        raise OSError('simulated sysfs failure')
                    return file_mock(path, mode)

                with mock.patch.object(tr, 'usb_path_of', return_value='3-4.2'), \
                        mock.patch.object(tr.os, 'geteuid', return_value=0), \
                        mock.patch.object(tr, 'open', side_effect=open_file, create=True) as open_mock, \
                        mock.patch.object(tr.time, 'sleep'):
                    ok, note = tr.try_rescue('/fake/ttyUSB0', 'rebind')
                self.assertFalse(ok)
                self.assertIn('失败', note)
                self.assertEqual(open_mock.call_count, 2)

    def test_all_successful_root_steps_report_success(self):
        with mock.patch.object(tr, 'usb_path_of', return_value='3-4.2'), \
                mock.patch.object(tr.os, 'geteuid', return_value=0), \
                mock.patch.object(tr, 'open', mock.mock_open(), create=True) as open_mock, \
                mock.patch.object(tr.time, 'sleep'):
            ok, _ = tr.try_rescue('/fake/ttyUSB0', 'rebind')
        self.assertTrue(ok)
        self.assertEqual(open_mock.call_count, 2)
        self.assertEqual([call.args[0] for call in open_mock.call_args_list],
                         ['/sys/bus/usb/drivers/usb/unbind', '/sys/bus/usb/drivers/usb/bind'])

    def test_invalid_root_path_is_rejected_before_sysfs_access(self):
        with mock.patch.object(tr, 'usb_path_of', return_value='3-4/../../evil'), \
                mock.patch.object(tr, 'open', mock.mock_open(), create=True) as open_mock:
            ok, _ = tr.try_rescue('/fake/ttyUSB0', 'rebind')
        self.assertFalse(ok)
        open_mock.assert_not_called()


if __name__ == '__main__':
    unittest.main()
