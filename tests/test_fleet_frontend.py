"""Exercise the public center UI and MCP through the same durable project API."""
import asyncio
from contextlib import ExitStack, closing
import http.client
import importlib.util
import json
import os
from pathlib import Path
import sqlite3
import tempfile
import unittest

from tools.release_inputs.version import __version__
from tools.test_fleet_station import build_center_fixture, center, center_command, request


class FleetFrontendTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        folder = tempfile.TemporaryDirectory()
        cls.addClassCleanup(folder.cleanup)
        cls.binary = os.environ.get('DECKLAB_TEST_GO_CENTER') or build_center_fixture(folder.name)

    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.db = Path(self.temp.name) / 'center.db'
        self.token = self.project_token('frontend-project')
        runtime = ExitStack()
        self.addCleanup(runtime.close)
        self.port = runtime.enter_context(center(self.db, binary=self.binary))
        self.origin = f'http://127.0.0.1:{self.port}'
        self.headers = {'Accept': 'application/json, text/event-stream', 'Content-Type': 'application/json',
                        'Authorization': 'Bearer ' + self.token}

    def project_token(self, project):
        return center_command(self.binary, self.db, 'project-token', project)

    def enroll(self, name, token, *, project='frontend-project', pool='rack'):
        invite = center_command(self.binary, self.db, 'invite', project, '--pool', pool)
        return request(self.origin, '/api/fleet/enroll', {'name': name, 'token': token}, invite)

    def sync(self, token, device, receipts):
        return request(self.origin, '/api/fleet/sync',
                       {'resources': [device], 'paused': False, 'receipts': list(receipts)}, token)['commands']

    def request(self, method, path, body=None, headers=None):
        connection = http.client.HTTPConnection('127.0.0.1', self.port, timeout=3)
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
        for route, content in [('/', '查看工位'), ('/resources', '连接项目'), ('/ui/app.js', 'submit'), ('/ui/style.css', '.panel')]:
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
        route = '/api/fleet/sync'
        heartbeat = {'resources': [], 'receipts': [], 'paused': False}
        old = 'legacy-station-token'.ljust(40, 'x')
        current = 'current-station-token'.ljust(40, 'x')
        foreign = 'foreign-station-token'.ljust(40, 'x')
        for project, name, token in (('frontend-project', 'Legacy', old), ('frontend-project', 'Current', current),
                                     ('other', 'Foreign', foreign)):
            self.enroll(name, token, project=project, pool='personal')
        old_headers = dict(self.headers, Authorization='Bearer ' + old)
        self.assertEqual(self.request('POST', route, heartbeat, old_headers)[0], 200)

        def sync_version(token):
            headers = {**self.headers, 'Authorization': 'Bearer ' + token, 'X-DeckLab-Station-Version': __version__}
            status, _, data = self.request('POST', route, heartbeat, headers)
            self.assertEqual(status, 200)
            self.assertEqual(json.loads(data), {'commands': []})

        sync_version(current)
        sync_version(foreign)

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
        sync_version(current)
        self.assertEqual(visible(), {'Legacy': None, 'Current': __version__})
        self.assertEqual(self.request('POST', route, heartbeat, current_headers)[0], 200)
        self.assertEqual(visible(), {'Legacy': None, 'Current': None})

    def test_dashboard_serves_local_preact_and_license(self):
        for route, mount in (('/', b'id="station-directory"'), ('/resources', b'id="fleet-app"'), ('/connect', b'data-center-path="/mcp"')):
            status, _, page = self.request('GET', route)
            self.assertEqual(status, 200)
            self.assertIn(mount, page)
            self.assertIn(b'<a href="%s" aria-current="page">' % route.encode(), page)
            self.assertLess(page.index(b'src="/ui/preact.umd.js"'), page.index(b'src="/ui/app.js"'))
        for route, name in (('/ui/preact.umd.js', 'preact.umd.js'), ('/ui/preact-license.txt', 'LICENSE')):
            status, headers, content = self.request('GET', route)
            self.assertEqual(status, 200)
            vendor = Path(__file__).resolve().parents[1] / 'vendor' / 'preact'
            self.assertEqual(content, (vendor / name).read_bytes())
            self.assertEqual(headers['X-Content-Type-Options'], 'nosniff')
            self.assertIn("script-src 'self'", headers['Content-Security-Policy'])
            self.assertEqual(self.request('HEAD', route)[2], b'')
        self.assertEqual(self.request('GET', '/ui/source.json')[0], 404)

    def test_rest_and_mcp_share_scope_allocation_and_receipts(self):
        listed = self.rpc('tools/list', {})[1]['result']['tools']
        self.assertIn('open_terminal', [item['name'] for item in listed])
        lease = self.tool('request_allocation', {'request_id': 'build-123', 'capabilities': ['serial']})
        aid = lease['structuredContent']['allocation']['id']
        status, _, data = self.request('GET', '/api/fleet/allocations/' + aid, headers=self.headers)
        self.assertEqual((status, json.loads(data)), (200, lease['structuredContent']))
        foreign = dict(self.headers, Authorization='Bearer ' + self.project_token('other'))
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
        self.enroll('Rack', credential)
        device = {'id': 'demo', 'serial': 'demo', 'model': 'QA', 'capabilities': ['flash'],
                  'connection_id': 'uart', 'available': True}
        def sync(receipts=()):
            return self.sync(credential, device, receipts)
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
        self.assertTrue(self.tool('select_flash', bad)['isError'])

    def test_task_serial_archive_uses_the_same_web_and_mcp_receipt(self):
        credential = 'e' * 48
        self.enroll('Rack', credential)
        device = {'id':'demo', 'serial':'demo', 'model':'QA', 'capabilities':['serial', 'identify'],
                  'connection_id':'uart', 'available':True}

        def sync(receipts=()):
            return self.sync(credential, device, receipts)

        def finish(command, result):
            sync([{'command_id':command['command_id'], 'status':'ok', 'result':result}])

        sync()
        lease = self.tool('request_allocation', {'capabilities':['serial', 'identify'], 'request_id':'allocate-board'})
        aid = lease['structuredContent']['allocation']['id']
        claim, = sync()
        finish(claim, {})
        tid = 'a' * 24
        base = {'allocation_id':aid, 'request_id':'read-task-log', 'task_id':tid}
        denied = self.tool('read_task_serial_log', base)
        self.assertTrue(denied['isError'])
        self.assertEqual(denied['content'][0]['text'], 'handle-not-in-allocation')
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
        foreign = dict(self.headers, Authorization='Bearer ' + self.project_token('other'))
        self.assertTrue(self.tool('read_task_serial_log', base, foreign)['isError'])
        with closing(sqlite3.connect(self.db)) as db, db:
            db.execute('UPDATE commands SET created = created - 901 WHERE id = ?', (cid,))
        expired = self.tool('get_operation', {'allocation_id': aid, 'command_id': cid})['structuredContent']
        self.assertEqual(expired['command']['result'], {'expired': True})

    @unittest.skipUnless(importlib.util.find_spec('mcp'), 'optional MCP SDK not installed')
    def test_official_client_lists_tools_and_calls_center(self):
        import httpx2
        from mcp import Client
        from mcp.client.streamable_http import streamable_http_client

        async def run():
            endpoint = self.origin + '/mcp'
            async with httpx2.AsyncClient(headers={'Authorization': 'Bearer ' + self.token}) as http:
                async with Client(streamable_http_client(endpoint, http_client=http)) as client:
                    tools = await client.list_tools()
                    self.assertIn('request_allocation', [t.name for t in tools.tools])
                    result = await client.call_tool('list_resources', {})
                    self.assertFalse(result.is_error)
                    self.assertEqual(result.structured_content, {'resources': []})
        asyncio.run(run())
