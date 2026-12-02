import json
from pathlib import Path
import tempfile
import unittest
from unittest.mock import Mock, patch

from decklab_core import titanx_setup as setup
from decklab_core.team_cases import PlatformHTTPError
from decklab_core.titanx_enroll import enroll, pending_status
from decklab_core.web_settings import SettingsError


class SetupTest(unittest.TestCase):
    def setUp(self):
        folder = tempfile.TemporaryDirectory()
        self.addCleanup(folder.cleanup)
        self.root = Path(folder.name)
        self.gui = self.root / 'gui.json'
        for key, value in [('CONFIG', self.root / 'admin.json'), ('GUI_CONFIG', self.gui)]:
            patcher = patch.object(setup.worker, key, value)
            patcher.start()
            self.addCleanup(patcher.stop)
        self.config = {'node_id': 'station', 'broker': 'tcp://mqtt.example.test:1883',
                       'api_url': 'https://platform.example.test', 'api_token': 'dummy-token',
                       'lab_id': 3, 'project': 'K1', 'projects': {'2': 'K3'},
                       'web_origin': 'https://station.example.test', 'slots': {'1': 'ONE', '2': 'TWO'}}
        rows = [{'serial': serial, 'alive': online, 'info': {'identity_status': state}}
                for serial, online, state in [('ONE', True, 'confirmed'), ('TWO', False, 'confirmed'),
                                               ('UNKNOWN', True, 'provisional')]]
        self.connect = Mock()
        self.connect.return_value.getresponse.return_value = Mock(status=200, read=lambda n: json.dumps({'devices': rows}))
        self.nodes = []
        self.boards = []
        self.live = []
        self.writes = []
        def handle(path, body):
            if path == '/deviceNamespace/list':
                return [{'id': 3, 'name': 'Lab'}]
            if path == '/deviceNode/list':
                return self.nodes
            if path == '/deviceNode/listVO':
                return [dict(n, deviceBoards=self.boards) for n in self.nodes]
            if path == '/deviceBoard/unregistered':
                return self.live
            self.writes.append((path, body))
            if path == '/deviceNode/add':
                self.nodes.append(dict(body, id=9))
            elif path == '/deviceBoard/add':
                self.boards.append(body)
            else:
                self.fail(path)
        self.platform = Mock(request=handle)
        client = patch.object(setup.TeamCases, 'request', side_effect=handle)
        client.start()
        self.addCleanup(client.stop)

    def test_retry_reconciles_a_permission_denial_against_the_original_board(self):
        self.gui.write_text(json.dumps(self.config))
        self.nodes.append({'id': 9, 'namespaceId': 3, 'originNodeId': 'station'})
        self.live.append({'nodeId': 'station', 'deviceId': 'station:1', 'decklabSerial': 'ONE',
                          'decklabSlot': 1, 'remoteComserver': 100, 'remoteCom': 1})
        journal = self.root / 'titanx-enroll-pending.json'
        request = self.platform.request
        def rejected(path, body):
            if path == '/deviceBoard/add':
                raise PlatformHTTPError(403)
            return request(path, body)
        platform = Mock(request=Mock(side_effect=rejected))
        slots = self.config['slots']
        with self.assertRaises(PlatformHTTPError):
            enroll(self.config, slots, platform, journal)
        entry = journal.read_text()
        self.assertEqual(json.loads(entry)['serial'], 'ONE')
        self.assertIs(enroll(self.config, slots, platform, journal), False)
        self.assertEqual([call.args[0] for call in platform.request.call_args_list if call.args[0].endswith('/add')],
                         ['/deviceBoard/add'])

        with patch('decklab_core.config.BASE', self.root):
            status = setup.status(self.connect, check_platform=True)
            self.assertEqual(status['enrollment'], {'state': 'permission-denied', 'slot': '1', 'http_status': 403})
            self.assertEqual(status['reported_slots'], ['1'])
            payload = {'action': 'titanx-maintain', 'operation': 'retry', 'revision': status['revision']}
            self.live[0]['decklabSerial'] = 'OTHER'
            with self.assertRaisesRegex(SettingsError, '原槽位'):
                setup.update_station(payload, self.connect)
            self.assertEqual(journal.read_text(), entry)
            self.live[0]['decklabSerial'] = 'ONE'
            setup.update_station(payload, self.connect)
        self.assertFalse(journal.exists())
        self.assertEqual((self.root / 'titanx-enroll-last-rejected.json').read_text(), entry)
        self.assertFalse(enroll(setup.worker.read_config(), slots, self.platform, journal))
        self.assertEqual([path for path, _ in self.writes], ['/deviceBoard/add'])

    def test_unknown_registration_can_confirm_a_readback_after_policy_changes(self):
        self.gui.write_text(json.dumps(self.config))
        self.nodes.append({'id': 9, 'namespaceId': 3, 'originNodeId': 'station'})
        journal = self.root / 'titanx-enroll-pending.json'
        record = {'nodeId': 9, 'code': 'station:1', 'remoteComserver': 100, 'remoteCom': 1,
                  'name': 'old name', 'project': 'K1', 'noDispatch': False, 'autoRecoverDisabled': False}
        rollup = {'site': self.config['api_url'], 'path': '/deviceBoard/add', 'record': record}
        journal.write_text(json.dumps(rollup))  # A legacy journal with an unknown write outcome.
        slots = self.config['slots']
        with patch('decklab_core.config.BASE', self.root):
            status = setup.status(self.connect, check_platform=True)
            self.assertEqual(status['enrollment'], {'state': 'awaiting-readback', 'slot': '1'})
            setup.update_station({'action': 'titanx-maintain', 'operation': 'retry',
                                  'revision': status['revision']}, self.connect)
        self.assertTrue(journal.exists())
        self.assertFalse(enroll(self.config, slots, self.platform, journal))
        self.assertEqual(self.writes, [])
        self.boards.append(dict(record, decklabSerial='ONE', decklabSlot=1))
        self.assertFalse(enroll(dict(self.config, accept_dispatch=False, project='K3'), slots, self.platform, journal))
        self.assertIsNone(pending_status(self.config, slots, journal))
        self.assertEqual(self.writes, [])

    def test_batch_registration_and_readback(self):
        self.assertEqual([b['serial'] for b in setup.status(self.connect)['boards']], ['ONE', 'TWO'])
        setup.initialize(self.config, self.connect)
        self.assertEqual(self.gui.stat().st_mode & 0o777, 0o600)
        read = setup.worker.read_config()
        def advance():
            return enroll(read, read['slots'], self.platform, self.root/'pending')
        self.assertFalse(advance())
        for slot, serial in enumerate(['ONE', 'TWO'], 1):
            self.live.append({'nodeId':'station', 'deviceId':f'station:{slot}', 'decklabSerial':serial,
                              'decklabSlot':slot,'remoteComserver':100,'remoteCom':slot})
            self.assertFalse(advance())
            if slot == 1:
                self.assertFalse(advance())  # second board still offline
        self.assertTrue(advance())
        self.assertTrue(advance())
        self.assertEqual(len(self.nodes), 1)
        self.assertEqual(self.nodes[0]['namespaceId'], 3)
        self.assertEqual([(r['nodeId'], r['project'], r['remoteCom']) for r in self.boards],
                         [(9,'K1',1),(9,'K3',2)])
        self.assertEqual(len(self.writes), 3)
        result = setup.status(self.connect, True)
        self.assertEqual(result['registered'], ['ONE','TWO'])
        self.assertNotIn('dummy-token', json.dumps(result))
        with self.assertRaises(SettingsError):
            setup.initialize(dict(self.config, node_id='other'), self.connect)
        self.assertEqual(setup.worker.read_config(), read)

    def test_maintain_system_station_without_editing_its_file(self):
        base = dict(self.config, slots={'1':'ONE'}, projects={})
        self.worker_file = setup.worker.CONFIG
        self.worker_file.write_text(json.dumps(base))
        self.nodes.append({'id':9, 'originNodeId':'station', 'state':'online'})
        self.boards.append({'nodeId':9, 'code':'station:1', 'remoteComserver':100, 'remoteCom':1, 'state':'idle'})
        self.live.append({'nodeId':'another', 'remoteComserver':100, 'remoteCom':2})
        def status():
            return setup.status(self.connect, True)
        def change(action, **values):
            setup.update_station(dict(revision=status()['revision'], action=action, **values), self.connect)
        original = status()
        self.assertEqual(original['next_slot'], 3)
        self.assertEqual([b['serial'] for b in original['available_boards']], ['TWO'])
        add = dict(node_id='station', lab_id=3, slot=3, com=3, serial='TWO', project='K3')
        self.boards[0]['state'] = 'busy'
        with self.assertRaisesRegex(SettingsError, '正在使用'):
            change('titanx-add-board', **add)
        self.boards[0]['state'] = 'idle'
        change('titanx-add-board', **add)
        self.assertEqual(status()['slots'], {'1':'ONE','3':'TWO'})
        self.assertEqual(setup.worker.read_config()['projects']['3'], 'K3')
        with self.assertRaisesRegex(SettingsError, '刷新'):
            setup.update_station(dict(action='titanx-add-board', revision=original['revision'], **add), self.connect)
        for op, expected in [('pause',['1']), ('resume',[])]:
            change('titanx-maintain', operation=op, slot=1, serial='ONE')
            self.assertEqual(status()['paused_slots'], expected)
            self.assertEqual(status()['slots']['1'], 'ONE')
        change('titanx-maintain', operation='connection', connection={'api_token':'updated-test-key'})
        self.assertNotIn('updated-test-key', json.dumps(status()))
        self.assertEqual(setup.worker.read_config()['api_token'], 'updated-test-key')
        change('titanx-maintain', operation='retry')
        self.assertEqual(json.loads(self.worker_file.read_text()), base)
        self.assertEqual(setup.worker.additions_path().stat().st_mode & 0o777, 0o600)
        self.assertFalse(self.writes)

    def test_original_platform_reuses_node_and_checks_reported_usb(self):
        config = dict(self.config)
        del config['web_origin']
        self.nodes.append({'id': 9, 'namespaceId': 3, 'originNodeId': 'station', 'state': 'offline'})
        setup.initialize(config, self.connect)
        self.live.append({'nodeId': 'station', 'deviceId': 'station:1', 'serial': 'usb:2-1',
                          'remoteComserver': 100, 'remoteCom': 1})
        def advance(usb):
            return enroll(config, config['slots'], self.platform, self.root/'pending', lambda serial: usb)
        self.assertFalse(advance(None))
        with self.assertRaisesRegex(ValueError, 'USB path'):
            advance('usb:3-2')
        self.assertEqual(self.writes, [])
        self.assertFalse(advance('usb:2-1'))
        self.assertFalse(advance('usb:2-1'))
        self.assertEqual([path for path, body in self.writes], ['/deviceBoard/add'])
        self.assertFalse(any(key.startswith('decklab') for key in self.boards[0]))
        self.assertEqual(setup.status(self.connect, True)['registered'], ['ONE'])

    def test_existing_offline_board_can_keep_its_archive_code(self):
        self.nodes.append({'id': 9, 'namespaceId': 3, 'originNodeId': 'station', 'state': 'offline'})
        self.boards.append({'nodeId': 9, 'code': 'rack-board', 'deviceId': None,
                            'remoteComserver': 100, 'remoteCom': 1})
        setup.initialize(self.config, self.connect)
        self.assertEqual(setup.status(self.connect, True)['registered'], ['ONE'])
        self.assertEqual(self.writes, [])

    def test_stale_selection_and_foreign_lab_do_not_create(self):
        for change in [{'slots': {'1':'UNKNOWN'}}, {'lab_id': 2}, {'first_com':65535}]:
            with self.subTest(change=change), self.assertRaises(SettingsError):
                setup.initialize(dict(self.config, **change), self.connect)
            self.assertFalse(self.gui.exists())
        setup.worker.CONFIG.write_text('{}')
        with self.assertRaises(SettingsError):
            setup.initialize(self.config, self.connect)
        self.assertFalse(self.gui.exists())
