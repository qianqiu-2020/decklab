"""Run calibration HTTP through the Go owner and an emulated USB executor."""
from contextlib import closing, contextmanager
from dataclasses import replace
import hashlib
import json
import os
from pathlib import Path
import shutil
import sys
import tempfile
import threading
import time
import unittest
from unittest import mock

from decklab_core.collector_runtime import station_lock, station_registry
from decklab_core.flash_discovery import _encoded
from decklab_core.flash_runner import FlashRunnerError, flash_features
from decklab_core.storage import Store
from test_connection_access import api_request
from test_flash_discovery_integration import automatic_flashing, usb_candidate
from test_flash_tuning import CalibrateExecutor, TUNING, result


GATEWAY = os.environ.get('DECKLAB_TEST_NATIVE_GATEWAY')
SERIAL = 'K3-CALIBRATION-01'
SCOPE = {'target_id': 'a' * 24, 'target_generation': 'b' * 24, 'serial': SERIAL}


class Executor(CalibrateExecutor):
    def __init__(self, root):
        super().__init__(root)
        self.before_measure = None
        self.prepared_serial = SERIAL

    def nor_workspace(self, binding, check=lambda: None):
        check()
        cache = self.root / 'cache'
        cache.mkdir(exist_ok=True)
        workspace = tempfile.mkdtemp(prefix='plan-', dir=cache)
        return {'workspace': workspace, 'execution_profile': dict(binding.profile_data, ram_loader_protocol='spacemit-ram-v1')}

    @staticmethod
    def execution_binding(binding, profile, workspace, check=lambda: None):
        check()
        return replace(binding, profile_data=profile)

    def _owned_workspace(self, path):
        workspace = Path(path)
        if workspace.parent != self.root / 'cache' or not workspace.name.startswith('plan-'):
            raise AssertionError('only the isolated test workspace is allowed')
        return workspace

    def cleanup_plan(self, workspace):
        shutil.rmtree(self._owned_workspace(workspace))

    def prepare(self, binding, on_event=None, check=lambda: None, **identity):
        check()
        selected = self.candidates[0]
        final = dict(selected['device'], usb_address=selected['device']['usb_address'] + 1)
        profile = dict(selected['profile'], ram_loader_protocol='spacemit-ram-v1')
        profile.pop('bootrom_identity')
        selected.update(device=final, mode='loader', profile=profile, serial=self.prepared_serial,
                        identity={'serialno': self.prepared_serial, 'eeprom-serial': self.prepared_serial},
                        preparable=False, can_prepare_from_image=False)
        return {'final_device': final, 'final_identity': {'serialno': SERIAL, 'eeprom-serial': SERIAL}}

    def calibrate(self, binding, request, on_event=None, check=lambda: None, *, validate=None, configuration_binding=None):
        from decklab_core.flash_tuning import record

        self.calibrations.append(request)
        on_event({'event': 'progress', 'phase': 'calibrating', 'done': 3, 'total': 5})
        if self.before_measure is not None:
            self.before_measure(check)
        check()
        value = result(SERIAL)
        value['ok'] = True
        value['predicted']['write_measured'] = request['measure_write']
        validate(value)
        return dict(value, configuration=record(self.root, configuration_binding, value))


@unittest.skipUnless(GATEWAY and sys.platform in ('linux', 'win32'), 'requires a native Go station gateway')
class NativeFlashCalibrationTests(unittest.TestCase):
    @contextmanager
    def station(self, bootrom=False, registered=True):
        candidate = usb_candidate(serial=SERIAL, strong=True)
        candidate.update(mode='loader', serial_source='eeprom', profile={
            'id': 'auto-spacemit-gpt-v1', 'chip_family': 'k3', 'ram_loader_protocol': 'spacemit-ram-v1',
            'storages': [{'id': 'active', 'layout_source': 'spacemit-gpt', 'size_getvar': '__decklab_gpt_capacity',
                          'sector_size': 512, 'sparse': True, 'partitions': []}]})
        candidate['identity']['eeprom-serial'] = SERIAL
        if bootrom:
            candidate.update(mode='bootrom', preparable=True, can_prepare_from_image=True)
            candidate['profile'].pop('ram_loader_protocol')
            candidate['profile']['bootrom_identity'] = {'version-brom': 'K3-BROM'}
        device = candidate['device']
        document = dict(candidate, endpoint='1.4', fingerprint=hashlib.sha256(_encoded(device).encode()).hexdigest())

        @contextmanager
        def open_registry(base):
            if registered:
                with closing(Store(base / 'registry.sqlite3')) as store:
                    store.db.execute('INSERT INTO flash_targets VALUES (?,?,?,?,?,1)',
                                     (SCOPE['target_id'], SCOPE['target_generation'], SERIAL, json.dumps(document), time.time()))
                    store.db.commit()
            with station_lock(base) as guard, station_registry(guard) as registry:
                yield registry

        env = {key: value for key, value in os.environ.items() if not key.startswith(('DECKLAB_', 'SERIALD_'))}
        with mock.patch.dict(os.environ, {**env, 'DECKLAB_REGISTRY_OWNER': 'go'}, clear=True), \
                mock.patch('decklab_core.native_binary.bundled_gateway', return_value=Path(GATEWAY)), \
                mock.patch('decklab_core.native_flash_calibration.k3_dedicated_ram_loader_installed', return_value=bootrom), \
                automatic_flashing([(SERIAL, 'calibration-fixture')] if registered else (), open_registry=open_registry) as fixture:
            fixture.manager.flash_executor = fixture.executor = Executor(fixture.manager.artifacts.root.parent)
            fixture.executor.candidates = [candidate]
            yield fixture

    def api(self, fixture, path, payload=None, query=None, token=None):
        return api_request(fixture.url, path, token or fixture.token, payload, query)

    def terminal(self, fixture, task_id):
        for _ in range(100):
            code, reply = self.api(fixture, '/api/task', query={'id': task_id})
            self.assertEqual(code, 200, reply)
            if reply['task']['state'] not in ('running', 'queued'):
                return reply['task']
            time.sleep(0.05)
        self.fail('calibration did not reach a terminal state')

    def test_usb_only_download_matches_the_original_request_and_publishes_once(self):
        from contextlib import nullcontext
        from decklab_core.hardware import HardwareBook

        entity = 'button.board_2_fastboot_mode'
        slot = dict(serial=SERIAL, name='Fixture', area='', allow_agent=False, entities={'enter-download': entity})
        network = {'https://controller.example.test': {'secret_token': 'dummy', 'slots': {'fixture/2': slot}}}
        calls = []

        def controller(url, token, path, data):
            if path == '/api/states/' + entity:
                return {'entity_id': entity, 'state': 'idle'}
            self.assertEqual((path, data), ('/api/services/button/press', {'entity_id': entity}))
            calls.append(path)
            fixture.executor.candidates[0]['device']['usb_address'] += 1
            return []

        with self.station() as fixture, \
                mock.patch('decklab_core.ha_slots.inventory', return_value={'fixture/2': slot}), \
                mock.patch('decklab_core.ha_slots.home_assistant_session', side_effect=lambda *_: nullcontext()), \
                mock.patch('decklab_core.ha_slots.request', side_effect=controller):
            fixture.manager.hardware = HardwareBook({'home_assistant': network, 'boards': {}})
            payload = dict(serial=SERIAL, request_id='download-request-1', client_id='fixture-client')
            route = '/api/usb-download-resolve'
            code, reply = self.api(fixture, route, payload)
            self.assertEqual(code, 202, reply)
            self.assertEqual(reply['mode'], 'usb-only')
            task = self.terminal(fixture, reply['task']['id'])
            self.assertEqual((task['state'], task['outcome']), ('completed', 'observed'), task)
            self.assertTrue(task['result']['control']['acknowledged'])
            self.assertEqual(task['result']['control_result'], 'acknowledged')
            proof = task['result']['serial_evidence']
            self.assertTrue(proof['verified'])
            self.assertEqual((proof['serial'], proof['source']), (SERIAL, 'eeprom'))
            self.assertNotEqual(proof['target_generation'], SCOPE['target_generation'])
            self.assertEqual(proof['target_generation'], task['result']['flash_target']['target_generation'])
            code, replay = self.api(fixture, route, payload)
            self.assertEqual(code, 202, replay)
            self.assertEqual(replay['task']['id'], task['id'])
            self.assertEqual(calls, ['/api/services/button/press'])

    def test_first_native_probe_resolves_the_selected_usb_without_a_registered_board(self):
        for board_serial in (SERIAL, ''):
            with self.subTest(serial=board_serial), self.station(bootrom=not board_serial, registered=False) as fixture:
                if not board_serial:
                    candidate = fixture.executor.candidates[0]
                    candidate.update(strong_serial=False, serial='', identity={'version-brom': 'K3-BROM'})
                code, found = self.api(fixture, '/api/flash-discover')
                self.assertEqual(code, 200, found)
                target, = found['targets']
                self.assertEqual(target['serial'], '')
                scope = dict(target_id=target['target_id'], target_generation=target['target_generation'])
                self.assertEqual(self.api(fixture, '/api/flash-target', dict(scope, target_generation='c' * 24))[0], 409)
                code, inspected = self.api(fixture, '/api/flash-target', dict(scope, serial=''))
                self.assertEqual(code, 200, inspected)
                self.assertEqual(inspected['target']['target_generation'], scope['target_generation'])
                self.assertEqual(inspected['target']['serial'], board_serial)
                self.assertEqual(inspected['capabilities']['supported'], bool(board_serial))
                self.assertEqual(bool(fixture.manager.board_registry.get(SERIAL)), bool(board_serial))
                if board_serial:
                    self.assertIsNone(fixture.manager.boards[SERIAL].connection)
                self.assertFalse(fixture.executor.executions)

    def test_automatic_eeprom_read_reserves_expected_board_and_rejects_other_serial(self):
        with self.station() as fixture, \
                mock.patch('decklab_core.native_flash_identity.executor_capabilities', return_value={'eeprom_identity'}):
            fixture.executor.features = lambda argv: {**flash_features(()), 'eeprom_identity_supported': True}
            candidate = fixture.executor.candidates[0]
            candidate['device'] = dict(candidate['device'], usb_address=9)
            fixture.executor.candidates.append(dict(candidate, device=dict(candidate['device'], port_path=[1, 5])))
            with mock.patch('decklab_core.flash_discovery.download_ports',
                            side_effect=lambda path: [[1, int(path[-1])], [2, int(path[-1])]]):
                code, found = self.api(fixture, '/api/flash-discover')
            self.assertEqual(code, 200, found)
            targets = {tuple(target['usb']['port_path']): target for target in found['targets']}
            self.assertEqual(set(targets), {(1, 4), (1, 5)})
            target = targets[(1, 4)]
            self.assertEqual(target['serial'], '')
            self.assertEqual(target['last_verified_serial'], SERIAL)
            if sys.platform.startswith('linux'):
                self.assertEqual(target['usb_companion_path'], [2, 4])
                self.assertEqual(targets[(1, 5)]['usb_companion_path'], [2, 5])
            fixture.executor.candidates.pop()
            scope = {key: target[key] for key in ('target_id', 'target_generation')}
            reads = []
            for observed in ('DIFFERENT-BOARD-01', SERIAL):
                def read(binding, field, value, expected, check, on_event):
                    check()
                    holds = fixture.manager.tasks.registry_owner.flash_probe('holds', target_id=target['id'])
                    reads.append((field, [hold['task_id'] for hold in holds]))
                    return {'serial': observed, 'mac': '02:00:00:00:00:01', 'digest': 'a' * 64}

                fixture.executor.board_eeprom = read
                code, reply = self.api(fixture, '/api/flash-target', dict(scope, action='eeprom-read',
                    request_id='verify-board-' + observed, expected_serial=SERIAL))
                self.assertEqual(code, 202, reply)
                task = self.terminal(fixture, reply['task']['id'])
                self.assertEqual(reads[-1], (None, [task['id']]))
                self.assertEqual(task['flash']['expected_serial'], SERIAL)
                self.assertEqual(task['result']['write_result'], 'not-started')
                if observed == SERIAL:
                    self.assertEqual(task['state'], 'completed', task)
                    self.assertEqual(task['result']['serial'], SERIAL)
                else:
                    self.assertEqual(task['state'], 'failed', task)
                    self.assertIn('序列号与当前开发板不一致', task['error'])
                    self.assertNotIn('serial', task['result'])
                    self.assertIsNone(fixture.manager.board_registry.get(observed))
            self.assertFalse(fixture.executor.executions)

    def test_native_owner_default_replay_visibility_and_reset(self):
        route = '/api/flash-calibrate'
        with self.station() as fixture:
            code, capabilities = self.api(fixture, '/api/flash-capabilities', query=SCOPE)
            self.assertEqual(code, 200, capabilities)
            self.assertTrue(capabilities['calibrate_supported'])
            self.assertIsNone(capabilities['flash_configuration'])
            agent, _ = fixture.grants.issue('device', serial=SERIAL)
            body = dict(SCOPE, request_id='go-calibrate-read', system_storage='nvme:0')
            self.assertEqual(self.api(fixture, route, body, token=agent)[0], 403)
            self.assertEqual(self.api(fixture, route, dict(body, measure_write='yes'))[0], 400)
            self.assertEqual(self.api(fixture, route, dict(body, target_generation='c' * 24))[0], 409)
            self.assertEqual(fixture.executor.calibrations, [])
            code, reply = self.api(fixture, route, body)
            self.assertEqual(code, 202, reply)
            task_id = reply['task']['id']
            task = self.terminal(fixture, task_id)
            self.assertEqual(task['state'], 'completed', task)
            self.assertEqual(task['flash']['configuration']['tuning'], TUNING)
            self.assertEqual(task['result']['write_result'], 'not-started')
            self.assertEqual(self.api(fixture, route, body)[1]['task']['id'], task_id)
            self.assertEqual(self.api(fixture, route, dict(body, measure_write=True))[0], 409)
            self.assertEqual([req['measure_write'] for req in fixture.executor.calibrations], [False])
            code, capabilities = self.api(fixture, '/api/flash-capabilities', query=SCOPE)
            self.assertEqual(code, 200, capabilities)
            self.assertEqual(capabilities['flash_configuration']['scope'], 'port')
            code, cleared = self.api(fixture, route, dict(SCOPE, action='forget'))
            self.assertEqual((code, cleared.get('configuration')), (200, None), cleared)

    def test_uncertain_write_holds_usb_until_original_recovery(self):
        route = '/api/flash-calibrate'
        with self.station() as fixture:
            entered, released = threading.Event(), threading.Event()

            def fail(check):
                entered.set()
                try:
                    if not released.wait(5):
                        raise AssertionError('simulated executor was not released')
                    raise FlashRunnerError('simulated device lost disk read-back', cleanup_confirmed=True)
                finally:
                    released.set()

            fixture.executor.before_measure = fail
            body = dict(SCOPE, request_id='go-calibrate-write', measure_write=True, system_storage='nvme:0')
            code, reply = self.api(fixture, route, body)
            self.assertEqual(code, 202, reply)
            task_id = reply['task']['id']
            try:
                self.assertTrue(entered.wait(5))
                tasks = fixture.manager.tasks
                with mock.patch.object(tasks, 'max_active', 1):
                    code, repeated = self.api(fixture, route, body)
                    self.assertEqual((code, repeated['task']['id']), (202, task_id))
                    self.assertEqual(self.api(fixture, route, dict(body, measure_write=False))[0], 409)
                    self.assertEqual(self.api(fixture, route, dict(body, request_id='new-at-capacity'))[0], 429)
                with mock.patch.object(tasks, '_closing', True):
                    self.assertEqual(self.api(fixture, route, body)[1]['task']['id'], task_id)
                    self.assertEqual(self.api(fixture, route, dict(body, request_id='new-while-stopping'))[0], 503)
                self.assertEqual(len(fixture.executor.calibrations), 1)
                self.assertEqual(self.api(fixture, route, dict(body, request_id='new-during-measurement'))[0], 423)
                self.assertEqual(self.api(fixture, route, dict(SCOPE, action='forget'))[0], 423)
            finally:
                released.set()
            failed = self.terminal(fixture, task_id)
            self.assertEqual((failed['state'], failed['result']['write_result']), ('failed', 'partial-or-unknown'), failed)
            self.assertTrue(failed['flash']['recovery_required'])
            self.assertEqual(self.api(fixture, route, body)[1]['task']['id'], task_id)
            self.assertEqual(self.api(fixture, route, dict(body, request_id='new-after-uncertain'))[0], 423)
            recovery = dict(SCOPE, id=task_id, attempt_id=task_id, reason='checked USB helper has exited', confirm_stopped=True)
            self.assertEqual(self.api(fixture, '/api/flash-recovery', dict(recovery, attempt_id='c' * 24))[0], 409)
            code, recovered = self.api(fixture, '/api/flash-recovery', recovery)
            self.assertEqual(code, 200, recovered)
            self.assertEqual(recovered['task']['result']['write_result'], 'partial-or-unknown')
            self.assertFalse(recovered['task']['flash']['recovery_required'])
            fixture.executor.before_measure = None
            code, reply = self.api(fixture, route, dict(body, request_id='write-after-confirmed-recovery'))
            self.assertEqual(code, 202, reply)
            task = self.terminal(fixture, reply['task']['id'])
            self.assertEqual((task['state'], task['result']['verify_result']), ('completed', 'verified'), task)

    def test_bootrom_measures_only_after_the_new_generation_verifies_the_eeprom(self):
        route = '/api/flash-calibrate'
        for wrong_serial in (False, True):
            with self.subTest(wrong_serial=wrong_serial), self.station(bootrom=True) as fixture:
                if wrong_serial:
                    fixture.executor.prepared_serial = 'OTHER-USB-BOARD'
                body = dict(SCOPE, request_id='go-calibrate-bootrom', measure_write=True, system_storage='nvme:0')
                code, reply = self.api(fixture, route, body)
                self.assertEqual(code, 202, reply)
                task = self.terminal(fixture, reply['task']['id'])
                if wrong_serial:
                    self.assertEqual((task['state'], task['result']['write_result']), ('failed', 'not-started'), task)
                    self.assertEqual(fixture.executor.calibrations, [])
                else:
                    self.assertEqual((task['state'], task['result']['write_result']), ('completed', 'completed'), task)
                    self.assertTrue(task['flash']['prepared_loader_observed'])
                    self.assertNotEqual(task['result']['target_generation'], SCOPE['target_generation'])
                    request, = fixture.executor.calibrations
                    self.assertEqual(request['device']['usb_address'], 8)
                    self.assertNotIn('loader', request)
                    self.assertEqual(self.api(fixture, route, body)[1]['task']['id'], task['id'])
