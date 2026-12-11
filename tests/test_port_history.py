"""Port-history storage, reads, and route authorization on fake attachments."""
import ast
import json
from pathlib import Path
import re
import sqlite3
import tempfile
import unittest
from unittest import mock
from urllib.error import HTTPError
from urllib.parse import urlencode
from urllib.request import Request, urlopen

from decklab_core import schema, web
from decklab_core.native_registry_owner import NativeRegistryOwner
from decklab_core.port_history import HISTORY_DENIED, HISTORY_UNAVAILABLE
from decklab_core.tasks import RegistryUnavailable, TaskError
from test_connection_access import api_request, protected_connection

ROOT = Path(__file__).resolve().parents[1]
GO_SOURCE = ROOT / 'native' / 'mcp-gateway' / 'internal' / 'stationtask' / 'port_history.go'
PYTHON_SOURCE = ROOT / 'decklab_core' / 'schema.py'


def cookie_request(url, route, cookie, query=None):
    if query:
        route += '?' + urlencode(query)
    request = Request(url + route, headers={'Cookie': cookie})
    try:
        with urlopen(request, timeout=5) as response:
            return response.status, json.load(response)
    except HTTPError as response:
        with response:
            return response.code, json.load(response)


class FakeRegistry:
    supports_board = True

    def __init__(self, intervals=None):
        self.calls = []
        self.intervals = intervals or []

    def port_history(self, port='', serial='', limit=200):
        self.calls.append({'port': port, 'serial': serial, 'limit': limit})
        return list(self.intervals)


class PortHistoryRouteTests(unittest.TestCase):
    def enable(self, fixture, intervals=None):
        registry = FakeRegistry(intervals)
        fixture.manager.tasks.registry_owner = registry
        return registry

    def bind_console_board(self, fixture):
        device = fixture.device
        device.record = fixture.manager.store.bind(
            {'serial': 'SN-EXAMPLE-A', 'serial_source': 'device-tree'},
            device.by_path, device.dev, 'fixture-label')
        device.board.attach(device)
        fixture.manager.boards[device.serial] = device.board
        return device

    def request(self, fixture, query, token=None, headers=None):
        return api_request(fixture.url, '/api/port-history', token or fixture.owner_token,
                           query=query, headers=headers)

    def test_owner_queries_by_port_serial_and_case_insensitive_alias(self):
        with protected_connection() as fixture:
            registry = self.enable(fixture, [{'port': 'PORT_A', 'alias': 'A3', 'serial': 'SN-EXAMPLE-A',
                                              'connection_id': 'c1', 'from': 1.0, 'to': None,
                                              'source': 'bind'}])
            for query, expected in [
                ({'port': 'PORT_A'}, {'port': 'PORT_A', 'serial': '', 'limit': 200}),
                ({'serial': 'SN-EXAMPLE-A'}, {'port': '', 'serial': 'SN-EXAMPLE-A', 'limit': 200}),
            ]:
                status, result = self.request(fixture, query)
                self.assertEqual(status, 200)
                self.assertEqual(result['intervals'][0]['serial'], 'SN-EXAMPLE-A')
                self.assertEqual(registry.calls[-1], expected)

            with tempfile.TemporaryDirectory() as directory:
                Path(directory, 'port-aliases.json').write_text(
                    json.dumps({'version': 1, 'ports': {'PORT_A': 'A3'}}), encoding='utf-8')
                with mock.patch.object(web, 'BASE', directory):
                    status, result = self.request(fixture, {'alias': 'a3'})
                    self.assertEqual(status, 200)
                    self.assertEqual(result['intervals'][0]['alias'], 'A3')
                    self.assertEqual(registry.calls[-1], {'port': 'PORT_A', 'serial': '', 'limit': 200})
                    calls = len(registry.calls)
                    status, result = self.request(fixture, {'alias': 'missing'})
                    self.assertEqual((status, result), (200, {'intervals': []}))
                    self.assertEqual(len(registry.calls), calls)

    def test_owner_limit_and_selector_validation(self):
        with protected_connection() as fixture:
            registry = self.enable(fixture)
            status, result = self.request(fixture, {'serial': 'SN-EXAMPLE-A', 'limit': '17'})
            self.assertEqual(status, 200)
            self.assertEqual(registry.calls[-1]['limit'], 17)
            for query in ({}, {'port': 'PORT_A', 'serial': 'SN-EXAMPLE-A'},
                          {'serial': ''}, {'serial': 'SN-EXAMPLE-A', 'limit': '0'},
                          {'serial': 'SN-EXAMPLE-A', 'limit': '501'},
                          {'serial': 'SN-EXAMPLE-A', 'limit': 'x'}):
                with self.subTest(query=query):
                    self.assertEqual(self.request(fixture, query)[0], 400)

    def test_role_bearing_device_grant_reaches_the_port_history_gate(self):
        with protected_connection() as fixture:
            registry = self.enable(fixture, [{'port': 'PORT_A', 'alias': 'A3', 'serial': 'SN-EXAMPLE-A',
                                              'connection_id': 'c1', 'from': 1.0, 'to': None,
                                              'source': 'bind'}])
            for role in ('observer', 'operator', 'maintainer'):
                with self.subTest(role=role):
                    token, _ = fixture.grant_store.issue('device', 'SN-EXAMPLE-A', role=role)
                    status, result = self.request(fixture, {'serial': 'SN-EXAMPLE-A'}, token)
                    self.assertEqual(status, 200)
                    self.assertEqual(result['intervals'][0]['serial'], 'SN-EXAMPLE-A')
                    calls = len(registry.calls)
                    for query in ({'serial': 'SN-EXAMPLE-B'}, {'port': 'PORT_A'}, {'alias': 'A3'},
                                  {}):
                        with self.subTest(role=role, query=query):
                            status, result = self.request(fixture, query, token)
                            self.assertEqual(status, 403)
                            self.assertEqual(result['error'], HISTORY_DENIED)
                    self.assertEqual(len(registry.calls), calls)

    def test_owner_with_a_share_or_collaborator_cookie_still_reaches_the_registry(self):
        with protected_connection() as fixture:
            registry = self.enable(fixture, [{'port': 'PORT_A', 'alias': 'A3', 'serial': 'SN-EXAMPLE-A',
                                              'connection_id': 'c1', 'from': 1.0, 'to': None,
                                              'source': 'bind'}])
            status, share = api_request(fixture.url, '/api/share-link', fixture.owner_token, {})
            self.assertEqual(status, 200)
            share_token = share['path'].rsplit('/share/', 1)[1]
            collaborator, _ = fixture.grant_store.invite_collaborator('Observer', 'observer', False, 3600)
            for cookie in ('decklab_share=' + share_token, 'decklab_share=' + collaborator):
                with self.subTest(cookie=cookie):
                    status, result = self.request(fixture, {'serial': 'SN-EXAMPLE-A'},
                                                  headers={'Cookie': cookie})
                    self.assertEqual(status, 200)
                    self.assertEqual(result['intervals'][0]['serial'], 'SN-EXAMPLE-A')
            self.assertEqual(len(registry.calls), 2)

    def test_device_grant_queries_only_its_own_serial_with_one_denial_message(self):
        with protected_connection() as fixture:
            registry = self.enable(fixture)
            token, _ = fixture.grant_store.issue('device', 'SN-EXAMPLE-A')
            status, _ = self.request(fixture, {'serial': 'SN-EXAMPLE-A'}, token)
            self.assertEqual(status, 200)
            calls = len(registry.calls)
            for query in ({'serial': 'SN-EXAMPLE-B'}, {'port': 'PORT_A'}, {'alias': 'A3'},
                          {'serial': 'SN-EXAMPLE-A', 'port': 'PORT_A'},
                          {'serial': 'SN-EXAMPLE-A', 'alias': 'A3'}, {}):
                with self.subTest(query=query):
                    status, result = self.request(fixture, query, token)
                    self.assertEqual(status, 403)
                    self.assertEqual(result['error'], HISTORY_DENIED)
            self.assertEqual(len(registry.calls), calls)

    def test_connection_grant_queries_only_its_live_board_serial(self):
        with protected_connection() as fixture:
            registry = self.enable(fixture)
            self.bind_console_board(fixture)
            status, _ = self.request(fixture, {'serial': 'SN-EXAMPLE-A'}, fixture.token)
            self.assertEqual(status, 200)
            calls = len(registry.calls)
            for query in ({'serial': 'SN-EXAMPLE-B'}, {'port': 'PORT_A'}, {'alias': 'A3'}, {}):
                with self.subTest(query=query):
                    status, result = self.request(fixture, query, fixture.token)
                    self.assertEqual(status, 403)
                    self.assertEqual(result['error'], HISTORY_DENIED)
            self.assertEqual(len(registry.calls), calls)

    def collector_request(self, fixture, query, headers):
        """Call the collector directly, as a control plane would forward it."""
        host, port = fixture.control.RequestHandlerClass.collector_socket[:2]
        request = Request('http://%s:%d/api/port-history?%s' % (host, port, urlencode(query)), headers=headers)
        try:
            with urlopen(request, timeout=5) as response:
                return response.status, json.load(response)
        except HTTPError as response:
            with response:
                return response.code, json.load(response)

    def test_collector_denies_a_request_without_the_owner_header(self):
        # An older control plane does not know this route. It forwards a
        # share-link or collaborator request without X-DeckLab-Owner and
        # X-DeckLab-Actor, and the collector must not treat that as primary.
        with protected_connection() as fixture:
            registry = self.enable(fixture)
            self.bind_console_board(fixture)
            for headers in ({}, {'X-DeckLab-Actor': 'web'}, {'X-DeckLab-Owner': ''},
                            {'X-DeckLab-Owner': 'yes'},
                            {'X-DeckLab-Actor': 'agent/fixture', 'X-DeckLab-Grant-Generation': '0'},
                            {'X-DeckLab-Connection': fixture.device.connection_id},
                            {'X-DeckLab-Owner': '0'},
                            {'X-DeckLab-Owner': '1', 'X-DeckLab-Actor': 'agent/fixture'},
                            {'X-DeckLab-Owner': '1', 'X-DeckLab-Connection': fixture.device.connection_id}):
                for query in ({'serial': 'SN-EXAMPLE-A'}, {'port': 'PORT_A'}):
                    with self.subTest(headers=headers, query=query):
                        status, result = self.collector_request(fixture, query, headers)
                        self.assertEqual((status, result['error']), (403, HISTORY_DENIED))
            self.assertEqual(registry.calls, [])

    def test_collector_accepts_the_headers_the_current_control_plane_sends(self):
        with protected_connection() as fixture:
            registry = self.enable(fixture)
            self.bind_console_board(fixture)
            cases = (
                ({'X-DeckLab-Owner': '1', 'X-DeckLab-Actor': 'web'}, {'port': 'PORT_A'}),
                ({'X-DeckLab-Owner': '0', 'X-DeckLab-Actor': 'agent/fixture'}, {'serial': 'SN-EXAMPLE-A'}),
                ({'X-DeckLab-Owner': '0', 'X-DeckLab-Actor': 'agent/fixture',
                  'X-DeckLab-Connection': fixture.device.connection_id}, {'serial': 'SN-EXAMPLE-A'}),
            )
            for headers, query in cases:
                with self.subTest(headers=headers):
                    status, _ = self.collector_request(fixture, query, headers)
                    self.assertEqual(status, 200)
            self.assertEqual(len(registry.calls), len(cases))

    def test_control_plane_always_forwards_the_owner_header(self):
        # The collector now requires the header; record what the control
        # plane forwards for the owner and for each kind of grant.
        seen = []
        original = web.Handler._port_history

        def record(handler, query):
            seen.append((handler.headers.get('X-DeckLab-Owner'), handler.headers.get('X-DeckLab-Actor')))
            return original(handler, query)

        with protected_connection() as fixture, mock.patch.object(web.Handler, '_port_history', record):
            self.enable(fixture)
            self.bind_console_board(fixture)
            device_token, _ = fixture.grant_store.issue('device', 'SN-EXAMPLE-A')
            for token, query in ((None, {'port': 'PORT_A'}), (device_token, {'serial': 'SN-EXAMPLE-A'}),
                                 (fixture.token, {'serial': 'SN-EXAMPLE-A'})):
                status, _ = self.request(fixture, query, token)
                self.assertEqual(status, 200)
        self.assertEqual([owner for owner, _ in seen], ['1', '0', '0'])
        self.assertEqual(seen[0][1], 'web')
        self.assertTrue(all(actor and actor != 'web' for _, actor in seen[1:]))

    def test_all_scope_grant_share_link_and_collaborator_are_denied(self):
        with protected_connection() as fixture:
            registry = self.enable(fixture)
            all_token, _ = fixture.grant_store.issue('all')
            for query in ({'serial': 'SN-EXAMPLE-A'}, {'port': 'PORT_A'}, {'alias': 'A3'}):
                with self.subTest(scope='all', query=query):
                    status, result = self.request(fixture, query, all_token)
                    self.assertEqual(status, 403)
                    self.assertEqual(result['error'], HISTORY_DENIED)
            self.assertEqual(registry.calls, [])

            status, share = api_request(fixture.url, '/api/share-link', fixture.owner_token, {})
            self.assertEqual(status, 200)
            token = share['path'].rsplit('/share/', 1)[1]
            status, result = cookie_request(fixture.url, '/api/port-history',
                                            'decklab_share=' + token, {'serial': 'SN-EXAMPLE-A'})
            self.assertEqual(status, 403)
            self.assertEqual(result['error'], HISTORY_DENIED)

            collaborator, _ = fixture.grant_store.invite_collaborator('Observer', 'observer', False, 3600)
            status, result = cookie_request(fixture.url, '/api/port-history',
                                            'decklab_share=' + collaborator, {'serial': 'SN-EXAMPLE-A'})
            self.assertEqual(status, 403)
            self.assertEqual(result['error'], HISTORY_DENIED)
            self.assertEqual(registry.calls, [])

    def test_python_registry_owner_returns_409(self):
        with protected_connection() as fixture:
            self.assertIsNone(fixture.manager.tasks.registry_owner)
            status, result = self.request(fixture, {'serial': 'SN-EXAMPLE-A'})
            self.assertEqual(status, 409)
            self.assertEqual(result['error'], HISTORY_UNAVAILABLE)

    def test_unsupported_go_backend_returns_409(self):
        with protected_connection() as fixture:
            registry = self.enable(fixture)
            registry.port_history = mock.Mock(side_effect=RegistryUnavailable())
            status, result = self.request(fixture, {'serial': 'SN-EXAMPLE-A'})
            self.assertEqual(status, 409)
            self.assertEqual(result['error'], HISTORY_UNAVAILABLE)


class NativeRegistryPortHistoryTests(unittest.TestCase):
    def test_wrapper_validates_reply_shape_and_parameters(self):
        owner = object.__new__(NativeRegistryOwner)
        owner._runtime_taken = True
        with mock.patch.object(NativeRegistryOwner, 'supports_board', new_callable=mock.PropertyMock,
                               return_value=True), \
                mock.patch.object(NativeRegistryOwner, '_call', return_value={'port_history': {'intervals': [
                    {'port': 'PORT_A', 'alias': 'A3', 'serial': 'SN-EXAMPLE-A', 'connection_id': 'c1',
                     'from': 1.0, 'to': None, 'source': 'bind'}]}}):
            self.assertEqual(owner.port_history(port='PORT_A'),
                             [{'port': 'PORT_A', 'alias': 'A3', 'serial': 'SN-EXAMPLE-A',
                               'connection_id': 'c1', 'from': 1.0, 'to': None, 'source': 'bind'}])
            with self.assertRaises(TaskError):
                owner.port_history()
            with self.assertRaises(TaskError):
                owner.port_history(port='PORT_A', serial='SN-EXAMPLE-A')
            with self.assertRaises(TaskError):
                owner.port_history(port='PORT_A', limit=501)
        with mock.patch.object(NativeRegistryOwner, 'supports_board', new_callable=mock.PropertyMock,
                               return_value=True), \
                mock.patch.object(NativeRegistryOwner, '_call',
                                  return_value={'port_history': {'intervals': [{'port': 1}]}}):
            with self.assertRaises(RegistryUnavailable):
                owner.port_history(port='PORT_A')


def go_statements():
    text = GO_SOURCE.read_text(encoding='utf-8')
    match = re.search(r'const portIntervalsSchema = `(.*?)`', text, re.S)
    if not match:
        raise AssertionError('portIntervalsSchema is missing')
    return [' '.join(statement.split()) for statement in match.group(1).split(';\n') if statement.strip()]


def python_statements():
    tree = ast.parse(PYTHON_SOURCE.read_text(encoding='utf-8'))
    for node in ast.walk(tree):
        if isinstance(node, ast.Assign) and any(
                isinstance(target, ast.Name) and target.id == 'PORT_INTERVALS_STATEMENTS'
                for target in node.targets):
            return [' '.join(value.value.split()) for value in node.value.elts]
    raise AssertionError('PORT_INTERVALS_STATEMENTS is missing')


class PortIntervalSchemaTests(unittest.TestCase):
    def test_python_and_go_ddl_are_identical(self):
        self.assertEqual(python_statements(), go_statements())

    def test_additive_table_does_not_change_user_version(self):
        for kind, version in (('registry', 16), ('registry-terminal-audit', 17)):
            with self.subTest(kind=kind):
                db = sqlite3.connect(':memory:')
                self.addCleanup(db.close)
                schema.initialize(db, ':memory:', kind)
                self.assertEqual(db.execute('PRAGMA user_version').fetchone()[0], version)
                self.assertIsNotNone(db.execute(
                    "SELECT 1 FROM sqlite_master WHERE type='table' AND name='port_intervals'").fetchone())
                db.execute('DROP TABLE port_intervals')
                schema.initialize(db, ':memory:', kind)
                self.assertEqual(db.execute('PRAGMA user_version').fetchone()[0], version)
                self.assertIsNotNone(db.execute(
                    "SELECT 1 FROM sqlite_master WHERE type='table' AND name='port_intervals'").fetchone())

    def test_initialize_is_called_without_a_registry_migration(self):
        text = PYTHON_SOURCE.read_text(encoding='utf-8')
        migrations = re.search(r'REGISTRY_MIGRATIONS = \((.*?)\)\n', text, re.S).group(1)
        self.assertNotIn('_registry_port_intervals', migrations)
        self.assertIn('_registry_port_intervals(db)', text)

    def test_go_readers_still_accept_the_current_schema_versions(self):
        stationtask = ROOT / 'native' / 'mcp-gateway' / 'internal' / 'stationtask'
        stationentry = ROOT / 'native' / 'mcp-gateway' / 'internal' / 'stationentry'
        self.assertIn('version != 16 && version != 17',
                      (stationtask / 'journal.go').read_text(encoding='utf-8'))
        self.assertIn('attach.Schema != 16 && attach.Schema != 17',
                      (stationentry / 'registry_slice.go').read_text(encoding='utf-8'))


class StationUSBEnumerationSchemaTests(unittest.TestCase):
    """The enumeration lock lives in its own additive table, not in flash_resource_holds."""
    GO_LOCK = ROOT / 'native' / 'mcp-gateway' / 'internal' / 'stationtask' / 'enumeration_lock.go'

    def test_python_and_go_ddl_are_identical(self):
        match = re.search(r'const stationUSBEnumerationSchema = `(.*?)`',
                          self.GO_LOCK.read_text(encoding='utf-8'), re.S)
        self.assertIsNotNone(match)
        self.assertEqual(schema.STATION_USB_ENUMERATION_STATEMENT, match.group(1))

    def test_additive_table_does_not_change_user_version(self):
        for kind, version in (('registry', 16), ('registry-terminal-audit', 17)):
            with self.subTest(kind=kind):
                db = sqlite3.connect(':memory:')
                self.addCleanup(db.close)
                schema.initialize(db, ':memory:', kind)
                self.assertEqual(db.execute('PRAGMA user_version').fetchone()[0], version)
                db.execute("INSERT INTO station_usb_enumeration VALUES('fixture-task','exclusive',1)")
                with self.assertRaises(sqlite3.IntegrityError):
                    db.execute("INSERT INTO station_usb_enumeration VALUES('other-task','both',1)")
                db.commit()
                schema.initialize(db, ':memory:', kind)
                self.assertEqual(db.execute('PRAGMA user_version').fetchone()[0], version)
                self.assertEqual(db.execute('SELECT task_id,mode FROM station_usb_enumeration').fetchall(),
                                 [('fixture-task', 'exclusive')])
                db.execute('DROP TABLE station_usb_enumeration')
                db.commit()
                schema.initialize(db, ':memory:', kind)
                self.assertEqual(db.execute('PRAGMA user_version').fetchone()[0], version)

    def test_lock_never_writes_flash_resource_holds(self):
        # v1.19.184 counts every flash_resource_holds row of a task during
        # recovery. The lock must not write there, and the only remaining
        # mention is the startup sweep of rows that earlier builds left.
        source = self.GO_LOCK.read_text(encoding='utf-8')
        self.assertNotIn('INSERT INTO flash_resource_holds', source)
        stationtask = self.GO_LOCK.parent
        mentions = [path.name for path in stationtask.glob('*.go')
                    if not path.name.endswith('_test.go') and 'usb-enum:' in path.read_text(encoding='utf-8')]
        self.assertEqual(mentions, ['enumeration_lock.go'])
        self.assertEqual(source.count("usb-enum:"), 1)
        self.assertIn("DELETE FROM flash_resource_holds WHERE resource LIKE 'usb-enum:%'", source)



class WebComponentCompatibilityTests(unittest.TestCase):
    def test_control_plane_keeps_its_own_denial_text(self):
        # A Web component update replaces control_server.py on an older station
        # whose collector modules do not include port_history.py.
        from decklab_core import control_server
        from decklab_core.web_assets import WEB_RUNTIME_MODULES
        self.assertEqual(control_server.PORT_HISTORY_DENIED, HISTORY_DENIED)
        for name in sorted(WEB_RUNTIME_MODULES):
            tree = ast.parse((ROOT / name).read_text(encoding='utf-8'))
            imported = {node.module or '' for node in ast.walk(tree) if isinstance(node, ast.ImportFrom)}
            imported |= {alias.name for node in ast.walk(tree) if isinstance(node, ast.Import) for alias in node.names}
            with self.subTest(module=name):
                self.assertFalse({'port_history', 'decklab_core.port_history'} & imported)

if __name__ == '__main__':
    unittest.main()
