"""Exercise the public center UI and MCP through the same durable project API."""
import asyncio
import http.client
import importlib.util
import json
from pathlib import Path
import tempfile
import threading
import unittest
import zipfile

from decklab_fleet.http import FleetHTTP
from decklab_fleet.store import FleetStore
from decklab_core.fleet_node import center_post
from decklab_core.version import __version__
from tools.build_fleet_center import build as build_center
from tools.frontend_assets import prepare_frontend


def setUpModule():
    prepare_frontend()


class FleetFrontendTests(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.store = FleetStore(Path(self.temp.name) / 'center.db')
        self.token = self.store.project_token('frontend-project')
        self.server = FleetHTTP(('127.0.0.1', 0), self.store)
        self.addCleanup(self.server.server_close)
        thread = threading.Thread(target=self.server.serve_forever, kwargs={'poll_interval': 0.01})
        thread.start()
        self.addCleanup(thread.join)
        self.addCleanup(self.server.shutdown)
        self.headers = {'Accept': 'application/json, text/event-stream', 'Content-Type': 'application/json',
                        'Authorization': 'Bearer ' + self.token}

    def request(self, method, path, body=None, headers=None):
        connection = http.client.HTTPConnection(*self.server.server_address, timeout=3)
        try:
            connection.request(method, path, body=json.dumps(body) if body is not None else None, headers=headers or {})
            response = connection.getresponse()
            return response.status, dict(response.getheaders()), response.read()
        finally:
            connection.close()

    def rpc(self, method, params, headers=None):
        request = {'jsonrpc': '2.0', 'method': method, 'params': params, 'id': 1}
        status, _, data = self.request('POST', '/mcp', request, self.headers if headers is None else headers)
        return status, json.loads(data)

    def tool(self, name, args, headers=None):
        status, result = self.rpc('tools/call', {'name': name, 'arguments': args}, headers)
        self.assertEqual(status, 200, result)
        return result['result']

    def test_public_ui_and_authenticated_resources(self):
        for route, content in [('/', '连接项目'), ('/ui/app.js', 'submit'), ('/ui/style.css', '.panel')]:
            status, headers, data = self.request('GET', route)
            self.assertEqual(status, 200)
            self.assertIn(content, data.decode())
            self.assertNotIn(self.token, data.decode())
            self.assertIn("frame-ancestors 'none'", headers['Content-Security-Policy'])
        denied = self.request('GET', '/api/fleet/resources')
        self.assertEqual(denied[0], 401)
        self.assertEqual(self.rpc('initialize', {}, {'Content-Type': 'application/json'})[0], 401)
        self.assertEqual(self.rpc('tools/list', {}, dict(self.headers, Origin='https://other.example.test'))[0], 403)

    def test_station_versions_follow_the_latest_sync_and_project_scope(self):
        origin = 'http://127.0.0.1:%d' % self.server.server_address[1]
        route = '/api/fleet/sync'
        heartbeat = {'resources': [], 'receipts': [], 'paused': False}
        old = 'legacy-station-token'.ljust(40, 'x')
        current = 'current-station-token'.ljust(40, 'x')
        foreign = 'foreign-station-token'.ljust(40, 'x')
        for project, name, token in (('frontend-project', 'Legacy', old), ('frontend-project', 'Current', current),
                                     ('other', 'Foreign', foreign)):
            invitation = self.store.invite(project, 'personal')
            self.store.enroll(invitation, {'token': token, 'name': name})
        old_headers = dict(self.headers, Authorization='Bearer ' + old)
        self.assertEqual(self.request('POST', route, heartbeat, old_headers)[0], 200)
        self.assertEqual(center_post(origin, route, current, heartbeat), {'commands': []})
        center_post(origin, route, foreign, heartbeat)

        def visible():
            status, _, data = self.request('GET', '/api/fleet/nodes', headers=self.headers)
            self.assertEqual(status, 200)
            self.assertEqual(json.loads(data), self.tool('list_nodes', {})['structuredContent'])
            return {row['name']: row.get('version') for row in json.loads(data)['nodes']}

        self.assertEqual(visible(), {'Legacy': None, 'Current': __version__})
        current_headers = dict(self.headers, Authorization='Bearer ' + current)
        malformed = dict(current_headers, **{'X-DeckLab-Station-Version': 'invalid-version'})
        self.assertEqual(self.request('POST', route, heartbeat, malformed)[0], 200)
        self.assertEqual(visible(), {'Legacy': None, 'Current': None})
        center_post(origin, route, current, heartbeat)
        self.assertEqual(visible(), {'Legacy': None, 'Current': __version__})
        self.assertEqual(self.request('POST', route, heartbeat, current_headers)[0], 200)
        self.assertEqual(visible(), {'Legacy': None, 'Current': None})

    def test_standalone_dashboard_carries_the_same_local_preact_and_license(self):
        output = Path(self.temp.name) / 'center.pyz'
        build_center(output)
        with zipfile.ZipFile(output) as archive:
            self.assertIn('decklab_fleet/mcp.py', archive.namelist())
            page = archive.read('decklab_fleet/ui/index.html')
            self.assertLess(page.index(b'src="/ui/preact.umd.js"'), page.index(b'src="/ui/app.js"'))
            status, _, script = self.request('GET', '/ui/app.js')
            self.assertEqual(status, 200)
            self.assertEqual(script, archive.read('decklab_fleet/ui/app.js'))
            for route, name in (('/ui/preact.umd.js', 'preact.umd.js'), ('/ui/preact-license.txt', 'LICENSE')):
                status, headers, content = self.request('GET', route)
                self.assertEqual(status, 200)
                self.assertEqual(content, archive.read('vendor/preact/' + name))
                self.assertEqual(headers['X-Content-Type-Options'], 'nosniff')
                self.assertIn("script-src 'self'", headers['Content-Security-Policy'])
                self.assertEqual(self.request('HEAD', route)[2], b'')
        self.assertEqual(self.request('GET', '/ui/source.json')[0], 404)

    def test_handshake_notifications_and_invalid_requests(self):
        status, body = self.rpc('initialize', {'protocolVersion': '2025-06-18'})
        self.assertEqual((status, body['result']['protocolVersion']), (200, '2025-06-18'))
        status, _, data = self.request('POST', '/mcp', {'jsonrpc': '2.0', 'method': 'notifications/initialized'},
                                       self.headers)
        self.assertEqual((status, data), (202, b''))
        self.assertEqual(self.request('GET', '/mcp', headers=self.headers)[0], 405)
        self.assertEqual(self.rpc('tools/list', {}, dict(self.headers, Accept='application/json'))[0], 406)
        for args in [{'allocation_id': 23}, {'allocation_id': 'unknown', 'token': 'wrong'}]:
            self.assertEqual(self.rpc('tools/call', {'name': 'get_allocation', 'arguments': args})[1]
                             ['error']['code'], -32602)

    def test_modern_requests_require_matching_operation_headers(self):
        meta = {'io.modelcontextprotocol/protocolVersion': '2026-07-28',
                'io.modelcontextprotocol/clientCapabilities': {},
                'io.modelcontextprotocol/clientInfo': {'name': 'tests', 'version': '1'}}
        headers = dict(self.headers, **{'MCP-Protocol-Version': '2026-07-28', 'Mcp-Method': 'server/discover'})
        status, data = self.rpc('server/discover', {'_meta': meta}, headers)
        self.assertEqual((status, data['result']['supportedVersions']), (200, ['2026-07-28']))
        args = {'_meta': meta, 'name': 'list_nodes', 'arguments': {}}
        status, data = self.rpc('tools/call', args, headers)
        self.assertEqual((status, data['error']['code']), (400, -32020))
        headers.update({'Mcp-Method': 'tools/call', 'Mcp-Name': 'list_nodes'})
        status, data = self.rpc('tools/call', args, headers)
        self.assertEqual((status, data['result']['structuredContent']), (200, {'nodes': []}))

    def test_rest_and_mcp_share_scope_allocation_and_receipts(self):
        listed = self.rpc('tools/list', {})[1]['result']['tools']
        self.assertIn('open_terminal', [item['name'] for item in listed])
        lease = self.tool('request_allocation', {'request_id': 'build-123', 'capabilities': ['serial']})
        aid = lease['structuredContent']['allocation']['id']
        status, _, data = self.request('GET', '/api/fleet/allocations/' + aid, headers=self.headers)
        self.assertEqual((status, json.loads(data)), (200, lease['structuredContent']))
        foreign = dict(self.headers, Authorization='Bearer ' + self.store.project_token('other'))
        self.assertTrue(self.tool('get_allocation', {'allocation_id': aid}, foreign)['isError'])
        obj = self.tool('release_allocation', {'allocation_id': aid, 'request_id': 'release-123'})
        cid = obj['structuredContent']['command']['id']
        commands = self.tool('list_operations', {'allocation_id': aid})['structuredContent']['commands']
        self.assertIn(cid, [command['id'] for command in commands])
        result = self.tool('get_operation', {'allocation_id': aid, 'command_id': cid})['structuredContent']
        self.assertEqual(result['command']['status'], 'ok')
        status, _, data = self.request('GET', f'/api/fleet/allocations/{aid}/commands/{cid}', headers=self.headers)
        self.assertEqual((status, json.loads(data)), (200, result))

    def test_flash_selection_uses_original_task_and_validates_shape(self):
        credential = 'e' * 48
        invite = self.store.invite('frontend-project', 'rack')
        self.store.enroll(invite, {'name': 'Rack', 'token': credential})
        device = {'id': 'demo', 'serial': 'demo', 'model': 'QA', 'capabilities': ['flash'],
                  'connection_id': 'uart', 'available': True}
        def sync(receipts=()):
            return self.store.sync(credential, {'resources': [device], 'paused': False, 'receipts': list(receipts)})['commands']
        sync()
        allocation = self.tool('request_allocation', {'capabilities': ['flash'], 'request_id': 'allocate-flash'})
        aid = allocation['structuredContent']['allocation']['id']
        claim, = sync()
        sync([{'command_id': claim['command_id'], 'status': 'ok', 'result': {}}])
        self.tool('start_task', {'kind': 'flash', 'request_id': 'original-task', 'allocation_id': aid})
        submitted, = sync()
        tid = '1' * 24
        sync([{'command_id': submitted['command_id'], 'status': 'ok', 'result': {'task_id': tid}}])
        args = {'allocation_id': aid, 'request_id': 'prepare-selection', 'task_id': tid,
                'layout_digest': '2' * 64, 'preview': True, 'selections': [{'storage': 'nvme:0', 'partition': 'boot'}]}
        preview = self.tool('select_flash', args)
        queued, = sync()
        self.assertEqual(queued['kind'], 'flash-selection')
        self.assertEqual(queued['command_id'], preview['structuredContent']['command']['id'])
        self.assertEqual(queued['args']['selections'], args['selections'])
        bad = {**args, 'preview': 'false'}
        self.assertEqual(self.rpc('tools/call', {'name':'select_flash', 'arguments':bad})[1]['error']['code'], -32602)

    def test_task_serial_archive_uses_the_same_web_and_mcp_receipt(self):
        credential = 'e' * 48
        self.store.enroll(self.store.invite('frontend-project', 'rack'), {'name':'Rack', 'token':credential})
        device = {'id':'demo', 'serial':'demo', 'model':'QA', 'capabilities':['serial', 'identify'],
                  'connection_id':'uart', 'available':True}

        def sync(receipts=()):
            return self.store.sync(credential, {'resources':[device], 'paused':False, 'receipts':list(receipts)})['commands']

        def finish(command, result):
            sync([{'command_id':command['command_id'], 'status':'ok', 'result':result}])

        sync()
        lease = self.tool('request_allocation', {'capabilities':['serial', 'identify'], 'request_id':'allocate-board'})
        aid = lease['structuredContent']['allocation']['id']
        claim, = sync()
        finish(claim, {})
        tid = 'a' * 24
        base = {'allocation_id':aid, 'request_id':'read-task-log', 'task_id':tid}
        self.assertEqual(self.rpc('tools/call', {'name':'read_task_serial_log', 'arguments':base}),
                         (403, {'error':'handle-not-in-allocation'}))
        self.tool('start_task', {'allocation_id':aid, 'request_id':'identify-board', 'kind':'identify'})
        submitted, = sync()
        finish(submitted, {'task_id':tid})
        self.assertTrue(self.tool('read_task_serial_log', base)['isError'])
        device['capabilities'].append('task-serial-log')
        sync()
        operation = self.tool('read_task_serial_log', base)['structuredContent']['command']
        queued, = sync()
        self.assertEqual((queued['command_id'], queued['kind'], queued['args']),
                         (operation['id'], 'task-serial-log', {'task_id':tid}))
        next_page = {'offset':12, 'revision':'1' * 64}
        finish(queued, {'task_id':tid, 'data':'log page one', 'next':next_page, 'limited':False})
        cid = operation['id']
        result = self.tool('get_operation', {'allocation_id':aid, 'command_id':cid})['structuredContent']
        path = f'/api/fleet/allocations/{aid}/commands'
        status, _, data = self.request('GET', path + '/' + cid, headers=self.headers)
        self.assertEqual((status, json.loads(data)), (200, result))
        status, _, data = self.request('POST', path, {'kind':'task-serial-log', 'request_id':'read-next-page',
                                                     'args':{'task_id':tid, 'cursor':next_page}}, self.headers)
        queued, = sync()
        self.assertEqual(status, 200)
        self.assertEqual(queued['command_id'], json.loads(data)['command']['id'])
        self.assertEqual(queued['args']['cursor'], next_page)
        foreign = dict(self.headers, Authorization='Bearer ' + self.store.project_token('other'))
        self.assertTrue(self.tool('read_task_serial_log', base, foreign)['isError'])
        previous = self.store.clock()
        self.store.clock = lambda: previous + 901
        expired = self.tool('get_operation', {'allocation_id':aid, 'command_id':cid})['structuredContent']
        self.assertEqual(expired['command']['result'], {'expired':True})

    @unittest.skipUnless(importlib.util.find_spec('mcp'), 'optional MCP SDK not installed')
    def test_official_client_lists_tools_and_calls_center(self):
        import httpx2
        from mcp import Client
        from mcp.client.streamable_http import streamable_http_client

        async def run():
            endpoint = 'http://%s:%d/mcp' % self.server.server_address
            async with httpx2.AsyncClient(headers={'Authorization': 'Bearer ' + self.token}) as http:
                async with Client(streamable_http_client(endpoint, http_client=http)) as client:
                    tools = await client.list_tools()
                    self.assertIn('request_allocation', [t.name for t in tools.tools])
                    result = await client.call_tool('list_resources', {})
                    self.assertFalse(result.is_error)
                    self.assertEqual(result.structured_content, {'resources': []})
        asyncio.run(run())
