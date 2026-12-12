"""Independent discovery trust-boundary checks with no USB or serial access."""
import copy
from pathlib import Path
import sys
import tempfile
import threading
import unittest
from unittest.mock import Mock, patch

from decklab_core.board_maintenance import maintenance_for
from decklab_core.devices import Manager
from decklab_core.flash_discovery import FlashDiscovery, _profile, _strong_serial
from decklab_core.native_control_download import VERIFY_SECONDS, ControlledDownload
from decklab_core.storage import Store
from decklab_core.tasks import TaskError, TaskStore
from test_flash_discovery_integration import FakeDiscoveryExecutor, usb_candidate


class ControlledDownloadObservationTests(unittest.TestCase):
    def test_controlled_download_keeps_the_instance_verified_by_adb(self):
        operation = ControlledDownload.__new__(ControlledDownload)
        operation.manager, operation.context, operation.device = Mock(), Mock(), Mock()
        operation.discovery, operation._scan, operation._call = Mock(), Mock(), Mock()
        operation.serial, operation.connection = 'fixture', 'original'
        operation.flash_source = operation.proof = None
        binding = {'serial': 'fixture', 'connection_id': 'original', 'usb_port': '2-1', 'usb_generation': 7}
        with patch('decklab_core.native_control_download.adb_binding', return_value=binding) as lookup, \
                patch('decklab_core.native_control_download.usb_device', return_value={'generation': 8}), \
                patch('decklab_core.native_control_download.download_ports', return_value=[[1]]):
            with self.assertRaisesRegex(TaskError, '实时 ADB USB 连接'):
                operation.prepare(Mock())
        lookup.assert_called_once_with(operation.manager, operation.device, require_unique=True)
        operation._call.assert_not_called()

    def test_verified_fastboot_source_requires_the_existing_usb_generation_and_eeprom_serial(self):
        operation = ControlledDownload.__new__(ControlledDownload)
        operation.serial = 'KNOWN-SERIAL-42'
        operation.discovery = Mock()
        target = {'mode': 'loader', 'target_id': 'target', 'target_generation': 'generation', 'serial': operation.serial,
                  'identity': {'serialno': operation.serial, 'eeprom-serial': operation.serial},
                  'usb': {'port_path': [3, 4, 1], 'usb_address': 7, 'vendor_id': 0x361c, 'product_id': 0x1001}}
        operation.discovery.current_for_board.return_value = target
        operation.discovery.public.return_value = target
        generation = (44, 7, 0x361c, 0x1001)
        with patch('decklab_core.native_control_download.sys.platform', 'linux'), \
                patch('decklab_core.native_control_download.usb_device', return_value={'generation': generation}) as usb, \
                patch('decklab_core.native_control_download.download_ports', return_value=[[3, 4, 1]]):
            operation.flash_source = operation.verified_flash_source()
            self.assertEqual(operation.flash_source, ([[3, 4, 1]], generation, 'target', 'generation'))
            operation.recheck_source()
            usb.return_value = {'generation': (80, 8, 0x361c, 0x1001)}
            with self.assertRaises(TaskError):
                operation.recheck_source()
            usb.return_value = {'generation': generation}
            target['identity']['eeprom-serial'] = 'OTHER-SERIAL-42'
            self.assertIsNone(operation.verified_flash_source())

    def test_windows_uses_the_verified_fastboot_enumeration_without_linux_sysfs(self):
        operation = ControlledDownload.__new__(ControlledDownload)
        operation.serial = 'KNOWN-SERIAL-42'
        operation.discovery = Mock()
        target = {'mode': 'loader', 'target_id': 'target', 'target_generation': 'first', 'serial': operation.serial,
                  'identity': {'serialno': operation.serial, 'eeprom-serial': operation.serial},
                  'usb': {'port_path': [1, 2, 1], 'usb_address': 7}}
        operation.discovery.current_for_board.return_value = target
        operation.discovery.public.return_value = target
        with patch('decklab_core.native_control_download.sys.platform', 'win32'), \
                patch('decklab_core.native_control_download.usb_device') as sysfs:
            operation.flash_source = operation.verified_flash_source()
            self.assertEqual(operation.flash_source, ([[1, 2, 1]], 'target', 'first'))
            target['target_generation'] = 'second'
            with self.assertRaises(TaskError):
                operation.recheck_source()
            sysfs.assert_not_called()

    def test_timeout_records_whether_the_original_adb_remains_enumerated(self):
        generation = (44, 7, 1, 2)
        for last_seen, expected in ((generation, 'original-adb-still-enumerated'),
                                    (None, 'no-matching-download-device')):
            with self.subTest(last_seen=last_seen):
                operation = ControlledDownload.__new__(ControlledDownload)
                operation.context = Mock()
                operation.owner = Mock()
                operation.device = Mock()
                operation.ports = [[2, 3]]
                operation.adb_port = '2-3'
                operation.adb_generation = generation
                operation.proof = None
                operation._scan = Mock()
                operation._call = Mock(return_value={'target': None})
                with patch('decklab_core.native_control_download.time.monotonic', side_effect=[0, VERIFY_SECONDS]), \
                        patch('decklab_core.native_control_download.usb_device',
                              return_value={'generation': last_seen}), self.assertRaises(TaskError):
                    operation.verify()
                operation._call.assert_called_with('stopped', usb_observation=expected)


class DiscoveryReviewTests(unittest.TestCase):
    def setUp(self):
        self.temporary = tempfile.TemporaryDirectory()
        self.addCleanup(self.temporary.cleanup)
        self.store = Store(':memory:')
        self.addCleanup(self.store.close)
        self.manager = Manager(self.store, artifact_dir=Path(self.temporary.name) / 'artifacts')
        self.addCleanup(self.manager.close)
        self.executor = FakeDiscoveryExecutor()
        self.discovery = FlashDiscovery(self.manager, self.executor, argv=(sys.executable,))

    def _controlled_download(self, serial, offered, after_discard):
        """Run verify with real identity checks and a journal that offers rows in order."""
        operation = ControlledDownload.__new__(ControlledDownload)
        operation.context, operation.owner, operation.device = Mock(), Mock(), Mock()
        operation.serial, operation.connection, operation.proof = serial, 'connection-1', None
        operation.discovery = self.discovery
        operation.ports, operation.adb_port, operation.adb_generation = [[3, 4, 1]], '3-4.1', None
        operation._scan = Mock()
        calls = []

        def journal(action, **parameters):
            calls.append((action, parameters))
            if action == 'candidate':
                return {'target': offered.pop(0) if offered else None, 'require_uart': False}
            if action == 'discard-candidate':
                self.executor.candidates = after_discard
            return {'changed': True}

        operation._call = journal
        return operation, calls

    @staticmethod
    def _row(target_id, generation, candidate):
        return {'id': target_id, 'generation': generation, 'serial': None,
                'document': {'device': candidate['device'], 'endpoint': '3.4.1', 'mode': candidate['mode']}}

    def test_controlled_download_waits_past_an_enumeration_that_does_not_prove_the_board(self):
        # The acceptance board was reset while SPL trained DDR. SPL enumerated
        # its own Fastboot gadget first and could not report the EEPROM serial.
        serial = 'KNOWN-SERIAL-42'
        spl = usb_candidate(port=(3, 4, 1))
        spl.update(mode='loader', chip='spacemit,k3')
        spl['device']['usb_address'] = 8
        bootrom = usb_candidate(port=(3, 4, 1))
        bootrom.update(mode='bootrom', preparable=True)
        bootrom['device']['usb_address'] = 9
        self.executor.candidates = [spl]
        first, second = self._row('a' * 24, 'b' * 24, spl), self._row('a' * 24, 'c' * 24, bootrom)
        operation, calls = self._controlled_download(serial, [first, None, second], [bootrom])
        operation.verify()
        self.assertEqual([action for action, _ in calls],
                         ['candidate', 'discard-candidate', 'candidate', 'candidate', 'publish'])
        self.assertEqual({key: calls[1][1][key] for key in ('target_id', 'generation')},
                         {'target_id': 'a' * 24, 'generation': 'b' * 24})
        published = calls[-1][1]
        self.assertEqual((published['target_id'], published['generation']), ('a' * 24, 'c' * 24))
        self.assertEqual(published['observation']['mode'], 'bootrom')
        self.assertFalse(published['strong_serial'])

    def test_controlled_download_still_fails_on_another_board_identity(self):
        serial = 'KNOWN-SERIAL-42'
        other = usb_candidate(port=(3, 4, 1), serial='OTHER-SERIAL-42', strong=True)
        other.update(mode='loader')
        other['identity']['eeprom-serial'] = 'OTHER-SERIAL-42'
        self.executor.candidates = [other]
        operation, calls = self._controlled_download(serial, [self._row('a' * 24, 'b' * 24, other)], [])
        with self.assertRaisesRegex(TaskError, 'did not verify the selected board serial'):
            operation.verify()
        self.assertEqual([action for action, _ in calls], ['candidate', 'stopped'])

    def test_current_flash_target_uses_the_active_board_registry(self):
        serial = 'KNOWN-SERIAL-42'
        source = {'present': True, 'supported': True, 'serial': serial, 'console_link': None,
                  'target_id': 'flash-target', 'target_generation': 'flash-generation'}
        registry = Mock()
        registry.has_conflict.return_value = False
        with patch.object(self.discovery, 'store', None), patch.object(self.manager, 'board_registry', registry), \
                patch.object(self.discovery, 'refresh', return_value={'available': True, 'targets': [source]}):
            self.assertEqual(self.discovery.current_for_board(serial), {
                'serial': serial, 'target_id': 'flash-target', 'target_generation': 'flash-generation'})
            registry.has_conflict.return_value = True
            self.assertIsNone(self.discovery.current_for_board(serial))

    @patch('decklab_core.usb_topology.usb_device', return_value={'generation': (1, 7, 0x361c, 0x1001), 'speed_mbps': 480})
    def test_snapshot_reuse_never_revalidates_a_cached_serial(self, _usb):
        serial = 'BOARD-EXAMPLE'
        candidate = usb_candidate(serial=serial, strong=True)
        candidate.update(mode='loader', serial_source='eeprom')
        candidate['identity']['eeprom-serial'] = serial
        self.executor.candidates = [candidate]
        target, = self.discovery.refresh()['targets']
        probe = self.discovery.probe(target['id'], target['generation'])
        self.assertTrue(probe['serial_evidence']['verified'])
        self.assertEqual(probe['serial_evidence']['source'], 'eeprom')
        for mode in ('bootrom', 'loader', 'loader'):
            candidate['mode'] = mode
            current, = self.discovery.refresh()['targets']
            self.assertEqual(current['generation'], target['generation'])
            if mode == 'bootrom':
                self.assertEqual(current['mode'], mode)
                self.assertFalse(current['supported'])
                self.assertFalse(current['identity'])
                row = self.discovery.get(target['id'], target['generation'])
                self.assertNotEqual(row['document'].get('mode'), 'bootrom')
            proof = current['serial_evidence']
            self.assertFalse(proof['verified'])
            self.assertEqual(proof['previous_source'], 'eeprom')
            self.assertNotIn('matched', proof.get('checks', {}).values())
            presence = self.manager._flash_presence[serial]
            self.assertEqual(presence['serial_evidence'], proof)
            self.assertEqual(presence['mode'], mode)
            self.assertEqual(presence['wiring']['mode'], mode)
        self.assertTrue(self.discovery.probe(target['id'], target['generation'])['serial_evidence']['verified'])
        self.assertFalse(self.discovery.refresh()['targets'][0]['serial_evidence']['verified'])

    def test_strong_flag_requires_matching_live_serial_and_rejects_factory_values(self):
        candidate = usb_candidate(serial='KNOWN-SERIAL-42', strong=True)
        self.assertEqual(_strong_serial(candidate), 'KNOWN-SERIAL-42')
        for serial in ('dfu-device', 'SpacemiT', 'fastboot', 'device', '0123456789abcdef', '00000000'):
            with self.subTest(serial=serial):
                self.assertEqual(_strong_serial(usb_candidate(serial=serial, strong=True)), '')
        for identity in ({}, {'serialno': 'OTHER-SERIAL-42'}):
            candidate['identity'] = identity
            self.assertEqual(_strong_serial(candidate), '')

    def test_automatic_profile_rejects_device_commands_and_unfixed_query_templates(self):
        original = usb_candidate()['profile']
        self.assertEqual(_profile(copy.deepcopy(original)), original)
        for field, value in (('select_oem', 'erase all'), ('verify_getvar', 'private'),
                             ('size_getvar', 'arbitrary-device-query'),
                             ('full_disk_target', 'mtd')):
            with self.subTest(field=field):
                profile = copy.deepcopy(original)
                profile['storages'][0][field] = value
                with self.assertRaises(TaskError):
                    _profile(profile)

    def test_live_ram_profile_accepts_only_the_fixed_download_environment(self):
        profile = {'id': 'auto-spacemit-gpt-v1', 'chip_family': 'k3',
            'identity': {'version-IC': 'spacemit,k3-pico'}, 'ram_loader_protocol': 'spacemit-ram-v1',
            'storages': [{'id': 'active', 'layout_source': 'spacemit-gpt',
                'size_getvar': '__decklab_gpt_capacity', 'sector_size': 512, 'partitions': [], 'sparse': False}]}
        self.assertEqual(_profile(copy.deepcopy(profile)), profile)
        for change in ({'ram_loader_protocol': 'arbitrary-oem'}, {'chip_family': 'k1'},
                       {'bootrom_identity': {'version-IC': 'SPA3609'}}, {'prepare': []}):
            with self.subTest(change=change), self.assertRaises(TaskError):
                _profile(dict(profile, **change))

    def test_parallel_refreshes_cannot_commit_old_enumeration_after_new_generation(self):
        entered, release, second = threading.Event(), threading.Event(), threading.Event()
        calls, failures = [], []
        def discover(argv, probe=False, **kwargs):
            calls.append(len(calls) + 1)
            candidate = usb_candidate()
            if len(calls) == 1:
                entered.set()
                if not release.wait(2):
                    raise AssertionError('first enumeration was not released')
            else:
                second.set()
                candidate['device']['usb_address'] = 8
            return {'devices': [candidate]}
        self.executor.discover = discover
        def refresh():
            try:
                self.discovery.refresh()
            except BaseException as error:
                failures.append(error)
        first = threading.Thread(target=refresh)
        later = threading.Thread(target=refresh)
        first.start()
        self.assertTrue(entered.wait(1))
        later.start()
        try:
            self.assertFalse(second.wait(.1), 'later enumeration must wait for the discovery transaction')
        finally:
            release.set()
            first.join(2)
            later.join(2)
        self.assertFalse(first.is_alive())
        self.assertFalse(later.is_alive())
        self.assertEqual(failures, [])
        rows = self.discovery._rows()
        self.assertEqual(len(rows), 1)
        target = self.discovery.get(rows[0]['id'])
        self.assertEqual(target['document']['device']['usb_address'], 8)

    def test_missing_usb_connection_address_never_yields_a_writable_binding(self):
        self.executor.candidates[0]['device'].pop('usb_address')
        target = self.discovery.refresh()['targets'][0]
        selected = self.discovery.probe(target['id'], target['generation'])
        self.assertFalse(selected['supported'])
        with self.assertRaises(TaskError):
            self.discovery.binding(target['id'], target['generation'])
        self.assertEqual(self.store.boards(), [])

    def test_duplicate_live_serial_persists_conflict_and_invalidates_previous_target(self):
        first = usb_candidate(serial='DUPLICATE-SERIAL-42', strong=True)
        other = usb_candidate(port=(1, 5), serial='DUPLICATE-SERIAL-42', strong=True)
        other['device']['usb_address'] = 8
        self.executor.candidates = [first, other]
        targets = self.discovery.refresh()['targets']
        a = next(target for target in targets if target['usb']['port_path'] == [1, 4])
        b = next(target for target in targets if target['usb']['port_path'] == [1, 5])
        self.assertTrue(self.discovery.probe(a['id'], a['generation'])['supported'])
        with self.assertRaisesRegex(TaskError, 'conflicting USB'):
            self.discovery.probe(b['id'], b['generation'])
        self.assertTrue(self.store.has_conflict('DUPLICATE-SERIAL-42'))
        self.assertFalse(self.discovery.public(self.discovery.get(a['id']))['supported'])
        with self.assertRaises(TaskError):
            self.discovery.binding(a['id'], a['generation'])

    def test_active_usb_task_blocks_selected_probe_before_any_device_query(self):
        target = self.discovery.refresh()['targets'][0]
        maintenance = maintenance_for(self.manager)
        resources = maintenance.target_resources(target['id'], '', ['flash-usb:local:1.4'])
        tasks = TaskStore(self.store)
        task_id = tasks.create_board('flash', 'web', '', '', 'independent-review-start', 'a' * 64,
            {'target_id': target['id']}, resources,
            target_id=target['id'], target_generation=target['generation'])
        try:
            with self.assertRaises(TaskError):
                self.discovery.probe(target['id'], target['generation'])
            self.assertFalse(any(call['probe'] for call in self.executor.discoveries))
        finally:
            maintenance.release(task_id, confirmed=True)
            tasks.update(task_id, state='cancelled', error='review fixture finished')

    def test_offline_recovery_targets_remain_listed_without_executor_or_successful_scan(self):
        target = self.discovery.refresh()['targets'][0]
        maintenance = maintenance_for(self.manager)
        tasks = TaskStore(self.store)
        task_id = tasks.create_board('flash', 'web', '', '', 'offline-recovery-review', 'b' * 64,
            {'target_id': target['id'], 'attempt_id': 'offline-attempt'},
            maintenance.target_resources(target['id'], resources=['flash-usb:local:1.4']),
            target_id=target['id'], target_generation=target['generation'])
        tasks.update(task_id, state='failed', error='fixture cleanup unknown')
        maintenance.keep_recovery(task_id)
        self.executor.candidates = []
        disconnected = self.discovery.refresh()
        self.assertEqual([value['id'] for value in disconnected['targets']], [target['id']])
        self.assertFalse(disconnected['targets'][0]['present'])
        self.assertFalse(disconnected['targets'][0]['supported'])
        self.discovery.argv = ()
        missing = self.discovery.refresh()
        self.assertFalse(missing['available'])
        self.assertEqual(missing['targets'][0]['id'], target['id'])
        self.discovery.argv = (sys.executable,)
        def fail(*args, **kwargs):
            raise OSError('fixture enumeration unavailable')
        self.executor.discover = fail
        unavailable = self.discovery.refresh()
        self.assertFalse(unavailable['available'])
        self.assertEqual(unavailable['targets'][0]['id'], target['id'])
        self.discovery.argv = ()
        maintenance.release(task_id, confirmed=True)
        self.assertEqual(self.discovery.refresh()['targets'], [])


class FlashProbeErrorContractTests(unittest.TestCase):
    def test_probe_response_keeps_the_blocking_task_id(self):
        from decklab_core import flash_tasks

        actions = flash_tasks.FlashActions.__new__(flash_tasks.FlashActions)
        actions.manager = Mock()
        actions.manager.store = None
        actions.sequence_owner = ''
        discovery = Mock(registry_owner=object())
        error = TaskError('station USB enumeration is in use by another identification or flash task', 423)
        error.blocking_task_id = 'c' * 24
        payload = {'target_id': 'a' * 24, 'target_generation': 'b' * 24}
        with patch.object(flash_tasks.FlashActions, '_device', return_value=None), \
                patch.object(flash_tasks, '_discovery', return_value=discovery), \
                patch('decklab_core.native_flash_probe.run_probe', side_effect=error):
            result = actions.probe(payload, actor='web')
        self.assertEqual(result.status, 423)
        self.assertEqual(result.payload['blocking_task_id'], 'c' * 24)

    def test_flash_failure_payload_keeps_the_blocking_task_id(self):
        from decklab_core.flash_tasks import _failure

        error = TaskError('station USB enumeration is in use by another identification or flash task', 423)
        error.blocking_task_id = 'c' * 24
        result = _failure(error)
        self.assertEqual(result.status, 423)
        self.assertEqual(result.payload['blocking_task_id'], 'c' * 24)


if __name__ == '__main__':
    unittest.main()
