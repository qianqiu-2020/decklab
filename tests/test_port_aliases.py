"""Physical USB port aliases are station-wide metadata and stable port numbers."""
from concurrent.futures import ThreadPoolExecutor
import io
import json
from pathlib import Path
import tempfile
import threading
import unittest
from unittest import mock

from decklab_core.device import Device
from decklab_core.devices import Manager
from decklab_core.port_aliases import (FILE_NAME, MAX_ALIAS, MAX_PORTS, PortAliases, addressable_port,
                                       annotate_devices)
from decklab_core.storage import Store
from decklab_core.web import Handler
from decklab_core.web_settings import SettingsError, _atomic, _disk_lock

PORT_A = 'pci-0000:00:14.0-usb-0:2.3:1.0-port0'
PORT_B = 'pci-0000:00:14.0-usb-0:2.4:1.0-port0'
PORT_C = 'pci-0000:00:14.0-usb-0:2.5:1.0-port0'


class PortAliasTests(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.base = Path(temporary.name)
        self.aliases = PortAliases(self.base)

    def test_assign_rename_and_remove_one_port(self):
        empty = self.aliases.snapshot()
        self.assertEqual(empty['ports'], {})
        saved = self.aliases.set(PORT_A, '  A3 ')
        self.assertEqual(saved['ports'], {PORT_A: 'A3'})
        self.assertNotEqual(saved['revision'], empty['revision'])
        self.assertEqual(self.aliases.set(PORT_B, 'A10')['ports'], {PORT_A: 'A3', PORT_B: 'A10'})
        self.assertEqual(self.aliases.set(PORT_A, 'A2')['ports'][PORT_A], 'A2')
        self.assertEqual(self.aliases.set(PORT_A, '')['ports'], {PORT_B: 'A10'})
        self.assertEqual(PortAliases(self.base).snapshot(), self.aliases.snapshot())
        document = json.loads((self.base / FILE_NAME).read_text('utf-8'))
        self.assertEqual(document, {'version': 1, 'ports': {PORT_B: 'A10'}})
        # Removing an alias that was never assigned is not an error.
        self.assertEqual(self.aliases.set(PORT_A, '')['ports'], {PORT_B: 'A10'})

    def test_one_alias_names_one_port(self):
        self.aliases.set(PORT_A, 'Rack-1')
        with self.assertRaises(SettingsError) as raised:
            self.aliases.set(PORT_B, 'rack-1')
        self.assertEqual(raised.exception.status, 409)
        self.assertEqual(self.aliases.snapshot()['ports'], {PORT_A: 'Rack-1'})
        self.assertEqual(self.aliases.set(PORT_A, 'RACK-1')['ports'], {PORT_A: 'RACK-1'})

    def test_invalid_ports_and_aliases_change_nothing(self):
        self.aliases.set(PORT_A, 'A1')
        for port, alias in (('', 'A2'), ('bad\nport', 'A2'), ('x' * 2049, 'A2'), (None, 'A2'),
                            (PORT_B, 'x' * (MAX_ALIAS + 1)), (PORT_B, 'A\t2'), (PORT_B, 7)):
            with self.subTest(port=port, alias=alias), self.assertRaises(SettingsError):
                self.aliases.set(port, alias)
        self.assertEqual(self.aliases.snapshot()['ports'], {PORT_A: 'A1'})

    def test_damaged_file_is_reported_instead_of_replaced(self):
        (self.base / FILE_NAME).write_text('{"version": 1, "ports": {"p": ""}}', 'utf-8')
        with self.assertRaises(ValueError):
            self.aliases.snapshot()
        with self.assertRaises(ValueError):
            self.aliases.set(PORT_A, 'A1')
        self.assertIn('"p"', (self.base / FILE_NAME).read_text('utf-8'))

    def test_numbering_assigns_ordered_aliases_and_keeps_unselected_ports(self):
        self.aliases.set(PORT_C, 'Rack-1')
        saved = self.aliases.number([PORT_B, PORT_A])
        self.assertEqual(saved['ports'], {PORT_B: '0', PORT_A: '1', PORT_C: 'Rack-1'})
        self.assertEqual(PortAliases(self.base).snapshot(), saved)

    def test_standalone_numbering_accepts_revision_but_cannot_remove_ports(self):
        revision = self.aliases.set(PORT_C, 'Keep')['revision']
        saved = self.aliases.number([PORT_A], revision=revision)
        self.assertEqual(saved['ports'], {PORT_A: '0', PORT_C: 'Keep'})
        with self.assertRaises(SettingsError) as stale:
            self.aliases.number([PORT_B], revision=revision)
        self.assertEqual(stale.exception.status, 409)
        with self.assertRaises(SettingsError):
            self.aliases.number([PORT_B], [PORT_C], revision=saved['revision'])
        self.assertEqual(self.aliases.snapshot(), saved)

    def test_numbering_rejects_empty_duplicate_invalid_and_oversized_sets(self):
        self.aliases.set(PORT_A, 'A1')
        original = (self.base / FILE_NAME).read_bytes()
        oversized = ['port-%d' % index for index in range(MAX_PORTS + 1)]
        for ports in ([], [PORT_B, PORT_B], ['bad\nport'], oversized):
            with self.subTest(ports=ports[:2]), self.assertRaises(SettingsError):
                self.aliases.number(ports)
            self.assertEqual((self.base / FILE_NAME).read_bytes(), original)

    def test_numbering_conflict_with_an_unselected_port_changes_nothing(self):
        self.aliases.set(PORT_C, '0')
        original = (self.base / FILE_NAME).read_bytes()
        with self.assertRaises(SettingsError) as raised:
            self.aliases.number([PORT_A])
        self.assertEqual(raised.exception.status, 409)
        self.assertEqual((self.base / FILE_NAME).read_bytes(), original)

    def test_numbering_a_new_port_into_a_full_file_changes_nothing(self):
        full = {'port-%d' % index: 'A%d' % (index + 1) for index in range(MAX_PORTS)}
        (self.base / FILE_NAME).write_text(json.dumps({'version': 1, 'ports': full}), 'utf-8')
        original = (self.base / FILE_NAME).read_bytes()
        with self.assertRaises(SettingsError) as raised:
            self.aliases.number(['port-new'])
        self.assertEqual(raised.exception.status, 409)
        self.assertEqual((self.base / FILE_NAME).read_bytes(), original)
        # The file the station already has stays readable after the refusal.
        self.assertEqual(len(self.aliases.snapshot()['ports']), MAX_PORTS)

    def test_concurrent_writers_preserve_unselected_aliases(self):
        with ThreadPoolExecutor(max_workers=3) as pool:
            for i in range(6):
                writes = [pool.submit(self.aliases.set, PORT_B, 'B%d' % i),
                          pool.submit(self.aliases.set, PORT_C, 'C%d' % i),
                          pool.submit(self.aliases.number, [PORT_A])]
                for write in writes:
                    write.result()
                self.assertEqual(self.aliases.mapping(), {PORT_A: '0', PORT_B: 'B%d' % i, PORT_C: 'C%d' % i})

    def test_device_rows_carry_alias_and_stability(self):
        aliases = {PORT_A: 'A3', 'COM7': 'A4', PORT_B: 'A5'}
        rows = [{'by_path': PORT_A}, {'by_path': 'COM7'}, {'by_path': '', 'last_path': PORT_B}]
        self.assertIs(annotate_devices(rows, aliases), rows)
        self.assertEqual([(row['port_alias'], row['port_addressable']) for row in rows],
                         [('A3', True), ('A4', False), ('A5', True)])

    def test_addressable_port_recognizes_only_stable_keys(self):
        for port, expected in (('COM7', False), ('COM12', False), ('com3', False),
                               ('usb-2-1.2', True), (PORT_A, True), ('', False)):
            with self.subTest(port=port):
                self.assertIs(addressable_port(port), expected)


class CollectorRouteTests(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        root = Path(temporary.name)
        self.root = root
        for target, value in (('decklab_core.web.BASE', str(root)), ('decklab_core.device.LOG_ROOT', str(root / 'logs')),
                              ('decklab_core.devices.LOG_ROOT', str(root / 'logs'))):
            patch = mock.patch(target, value)
            patch.start()
            self.addCleanup(patch.stop)
        self.store = Store(root / 'registry.sqlite3')
        self.addCleanup(self.store.close)
        self.manager = Manager(self.store)
        self.addCleanup(self.manager.close)

    def request(self, document=None, actor=None, path='/api/port-aliases', headers=None):
        handler = Handler.__new__(Handler)
        handler.server = mock.Mock(manager=self.manager, spec=['manager'])
        handler.path = path
        body = json.dumps(document or {}).encode()
        handler.headers = {'Content-Length': str(len(body)), 'X-DeckLab-Owner': '1', **(headers or {})}
        if actor:
            handler.headers['X-DeckLab-Actor'] = actor
        handler.rfile, handler.wfile = io.BytesIO(body), io.BytesIO()
        handler.send_response, handler.send_header, handler.end_headers = mock.Mock(), mock.Mock(), mock.Mock()
        if document is None:
            handler.do_GET()
        else:
            handler.do_POST()
        return handler.send_response.call_args.args[0], json.loads(handler.wfile.getvalue())

    def test_owner_saves_and_reads_aliases(self):
        status, saved = self.request({'port': PORT_A, 'alias': 'A3'})
        self.assertEqual(status, 200, saved)
        self.assertEqual(saved['ports'], {PORT_A: 'A3'})
        self.assertEqual(self.request(), (200, saved))
        status, error = self.request({'port': PORT_B, 'alias': 'a3'})
        self.assertEqual(status, 409, error)
        self.assertEqual(self.request({'port': PORT_A, 'alias': ''})[1]['ports'], {})

    def test_agents_cannot_read_or_change_aliases(self):
        self.request({'port': PORT_A, 'alias': 'A3'})
        self.assertEqual(self.request(actor='agent-1')[0], 403)
        self.assertEqual(self.request({'port': PORT_A, 'alias': 'B1'}, actor='agent-1')[0], 403)
        self.assertEqual(self.request({'port': PORT_A, 'alias': 'B1', 'actor': 'agent-1'})[0], 403)
        self.assertEqual(self.request()[1]['ports'], {PORT_A: 'A3'})

    def test_owner_numbers_selected_ports_and_agent_cannot(self):
        status, saved = self.request({'action': 'number', 'ports': [PORT_B, PORT_A]})
        self.assertEqual(status, 200, saved)
        self.assertEqual(saved['ports'], {PORT_B: '0', PORT_A: '1'})
        self.assertEqual(self.request()[1]['ports'], saved['ports'])
        refused = self.request({'action': 'number', 'ports': [PORT_C]}, actor='agent-1')
        self.assertEqual(refused[0], 403)
        self.assertEqual(self.request()[1]['ports'], saved['ports'])

    def numbering(self):
        self.manager.devices[PORT_A] = mock.Mock(present=True, connection_id='live')
        self.manager.boards['previous'] = mock.Mock(connection=None, record={'last_path': PORT_B})
        self.addCleanup(self.manager.devices.clear)
        self.addCleanup(self.manager.boards.clear)
        self.request({'port': PORT_B, 'alias': '0'})
        _, saved = self.request({'port': PORT_C, 'alias': 'Keep'})
        self.assertTrue(saved['guarded'])
        return dict(action='number', ports=[PORT_A], connection_ids=['live'],
                    revision=saved['revision'], remove_ports=[PORT_B])

    def test_only_explicit_history_alias_is_removed_with_numbering(self):
        payload = self.numbering()
        for headers in ({'X-DeckLab-Owner': None}, {'X-DeckLab-Owner': '0'}, {'X-DeckLab-Connection': 'live'},
                        {'X-DeckLab-Grant-Generation': '1'}, {'X-DeckLab-Collaborator': 'member'}):
            self.assertEqual(self.request(headers=headers)[0], 403)
            self.assertEqual(self.request(payload, headers=headers)[0], 403)
            self.assertEqual(self.request({'port': PORT_C, 'alias': ''}, headers=headers)[0], 403)
        self.assertEqual(self.request(payload, actor='agent')[0], 403)
        self.assertEqual(self.request(dict(payload, actor='agent'))[0], 403)
        with mock.patch('decklab_core.port_aliases._atomic', wraps=_atomic) as write:
            status, reply = self.request(payload)
            self.assertEqual(status, 200, reply)
            write.assert_called_once()
        self.assertEqual(reply['ports'], {PORT_A: '0', PORT_C: 'Keep'})
        self.assertEqual(self.request()[1], reply)

    def test_degraded_registry_blocks_removal(self):
        payload = self.numbering()
        registry = mock.Mock(supports_board=False)
        registry.health.return_value = {'state': 'degraded'}
        with mock.patch.object(self.manager.tasks, 'registry_owner', registry):
            for edit in (payload, {'port': PORT_B, 'alias': ''}):
                status, failure = self.request(edit)
                self.assertEqual((status, failure.get('code')), (503, 'registry-unavailable'))
        self.assertEqual(self.request()[1]['ports'][PORT_B], '0')

    def test_bad_probe_settings_do_not_block_healthy_registry_alias_writes(self):
        device = Device(PORT_A, '/fake/tty', self.manager)
        device.present = True
        self.manager.devices[PORT_A] = device
        with self.store.lock, self.store.db:
            self.store.db.execute('INSERT INTO probe_settings(port,document) VALUES (?,?)', (PORT_A, '{}'))
        self.assertTrue(device.snapshot()['registry_degraded'])
        registry = mock.Mock(supports_board=False)
        registry.health.return_value = {'state': 'ok'}
        registry.available.return_value = True
        with mock.patch.object(self.manager.tasks, 'registry_owner', registry):
            revision = self.request({'port': PORT_A, 'alias': 'A1'})[1]['revision']
            status, reply = self.request(dict(port=PORT_A, alias='', revision=revision,
                                              connection_id=device.connection_id))
        self.assertEqual(status, 200, reply)
        self.assertEqual(reply['ports'], {})

    def test_alias_writes_recheck_registry_after_waiting_for_locks(self):
        numbering = self.numbering()
        remove = dict(port=PORT_B, alias='', connection_id='', revision=numbering['revision'])
        legacy_set = dict(port=PORT_C, alias='New')
        legacy_number = dict(action='number', ports=[PORT_B, PORT_A])
        path = self.root / FILE_NAME
        original = path.read_bytes()
        registry = mock.Mock(supports_board=False)
        waiting = threading.Event()

        def disk_lock(target):
            waiting.set()
            return _disk_lock(target)

        with (mock.patch.object(self.manager.tasks, 'registry_owner', registry),
              mock.patch('decklab_core.port_aliases._disk_lock', side_effect=disk_lock),
              ThreadPoolExecutor(max_workers=1) as pool):
            for payload in (remove, numbering, legacy_set, legacy_number):
                for unavailable in (False, True):
                    with self.subTest(payload=payload, unavailable=unavailable):
                        _atomic(path, original)
                        modified = path.stat().st_mtime_ns
                        registry.health.return_value = {'state': 'ok'}
                        registry.available.return_value = True
                        waiting.clear()
                        with _disk_lock(path):
                            request = pool.submit(self.request, payload)
                            self.assertTrue(waiting.wait(3))
                            if unavailable:
                                registry.available.return_value = False
                            else:
                                registry.health.return_value = {'state': 'degraded'}
                        status, failure = request.result(timeout=3)
                        self.assertEqual((status, failure.get('code')), (503, 'registry-unavailable'))
                        self.assertEqual((path.read_bytes(), path.stat().st_mtime_ns), (original, modified))
            registry.health.return_value = {'state': 'ok'}
            _atomic(path, original)
            modified = path.stat().st_mtime_ns
            registry.available.side_effect = lambda: waiting.set() or True
            waiting.clear()
            with self.manager.scan_lock:
                request = pool.submit(self.request, remove)
                self.assertTrue(waiting.wait(3))
                registry.health.return_value = {'state': 'degraded'}
            status, failure = request.result(timeout=3)
            self.assertEqual((status, failure.get('code')), (503, 'registry-unavailable'))
            self.assertEqual((path.read_bytes(), path.stat().st_mtime_ns), (original, modified))
            registry.health.return_value = {'state': 'ok'}
            self.assertEqual(self.request(remove)[0], 200)

    def test_invalid_or_stale_numbering_never_writes(self):
        payload = self.numbering()
        path = self.root / FILE_NAME
        original = path.read_bytes()
        for invalid in (None, PORT_B, ['bad\nport'], [PORT_B, PORT_B], [PORT_A],
                        [str(i) for i in range(MAX_PORTS + 1)]):
            self.assertEqual(self.request(dict(payload, remove_ports=invalid))[0], 400)
        for fields in ({'connection_ids': []}, {'revision': None}, {'ports': ['COM3']}):
            self.assertEqual(self.request(dict(payload, **fields))[0], 400)
        for fields in ({'remove_ports': []}, {'remove_ports': [PORT_C]}, {'connection_ids': ['old']}):
            self.assertEqual(self.request(dict(payload, **fields))[0], 409)
        self.manager.devices[PORT_B] = mock.Mock(present=True, connection_id='rewired')
        self.assertEqual(self.request(payload)[0], 409)
        remove = dict(port=PORT_B, alias='', connection_id='', revision=payload['revision'])
        self.assertEqual(self.request(remove)[0], 409)
        self.assertEqual(path.read_bytes(), original)
        del self.manager.devices[PORT_B]
        self.request({'port': 'new', 'alias': 'Other'})
        self.assertEqual(self.request(payload)[0], 409)
        self.request({'port': PORT_B, 'alias': 'Changed'})
        self.assertEqual(self.request(remove)[0], 409)
        self.assertEqual(self.request(payload)[0], 409)
        self.assertEqual(self.request()[1]['ports'], {PORT_B: 'Changed', PORT_C: 'Keep', 'new': 'Other'})
        remove['revision'] = self.request()[1]['revision']
        self.assertEqual(self.request(remove)[1]['ports'], {PORT_C: 'Keep', 'new': 'Other'})

    def test_device_list_annotates_rows_with_visible_aliases(self):
        (self.root / FILE_NAME).write_text(json.dumps({'version': 1, 'ports': {PORT_A: 'A3'}}), 'utf-8')
        device = mock.Mock()
        device.snapshot.return_value = {'key': 'board-a', 'serial': 'SN-EXAMPLE-1', 'by_path': PORT_A,
                                        'last_path': '', 'dev': '', 'connection_id': 'connection-1',
                                        'alive': True}
        with mock.patch.object(self.manager, 'all_devices', return_value=[device]), \
                mock.patch('decklab_core.usb_topology.device_wiring', return_value={}), \
                mock.patch('decklab_core.board_links.board_links_many', return_value=[{}]):
            status, payload = self.request(path='/api/devices')
        self.assertEqual(status, 200, payload)
        self.assertEqual(payload['devices'][0]['port_alias'], 'A3')
        self.assertIs(payload['devices'][0]['port_addressable'], True)

    def test_device_list_fails_open_when_aliases_are_unreadable(self):
        with mock.patch('decklab_core.port_aliases.PortAliases.mapping',
                        side_effect=ValueError('port alias file is damaged')):
            status, payload = self.request(path='/api/devices')
        self.assertEqual(status, 200, payload)
        self.assertEqual(payload['devices'], [])

    def test_scoping_a_real_payload_keeps_only_the_visible_alias(self):
        from decklab_core.station_queries import scoped_device_directory
        (self.root / FILE_NAME).write_text(json.dumps({'version': 1, 'ports': {
            PORT_A: 'A1', PORT_B: 'A2'}}), 'utf-8')
        devices = []
        for key, serial, port in (('board-a', 'SN-EXAMPLE-1', PORT_A), ('board-b', 'SN-EXAMPLE-2', PORT_B)):
            device = mock.Mock()
            device.snapshot.return_value = {'key': key, 'serial': serial, 'by_path': port,
                                            'last_path': '', 'dev': '', 'connection_id': 'connection-' + key,
                                            'alive': True}
            devices.append(device)
        with mock.patch.object(self.manager, 'all_devices', return_value=devices), \
                mock.patch('decklab_core.usb_topology.device_wiring', return_value={}), \
                mock.patch('decklab_core.board_links.board_links_many', return_value=[{}, {}]):
            status, payload = self.request(path='/api/devices')
        self.assertEqual(status, 200, payload)
        upstream = mock.Mock()
        upstream.read.return_value = json.dumps(payload).encode('utf-8')
        scoped = scoped_device_directory(upstream, {'scope': 'device', 'serial': 'SN-EXAMPLE-1'})
        self.assertEqual(scoped.status, 200, scoped.payload)
        self.assertEqual([row['key'] for row in scoped.payload['devices']], ['board-a'])
        self.assertEqual(scoped.payload['devices'][0]['port_alias'], 'A1')
        serialized = json.dumps(scoped.payload)
        for hidden in ('A2', PORT_B, 'SN-EXAMPLE-2'):
            self.assertNotIn(hidden, serialized)


if __name__ == '__main__':
    unittest.main()
