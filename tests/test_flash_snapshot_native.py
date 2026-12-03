"""Run normal Fastboot discovery against the real planner with simulated USB."""
from concurrent.futures import ThreadPoolExecutor, TimeoutError as FutureTimeout
from contextlib import ExitStack
import copy
import json
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import threading
import unittest
from unittest.mock import patch

from decklab_core import adb_native
from decklab_core.flash_runner import LocalFlashExecutor
from decklab_core.flash_snapshot import _source_snapshot
import test_flash_discovery_integration as integration


ROOT = Path(__file__).resolve().parents[1]


@unittest.skipUnless(shutil.which('go'), 'requires the Go station gateway build')
class NativeFlashSnapshotTests(integration.FlashDiscoveryHTTPIntegrationTests):
    @classmethod
    def setUpClass(cls):
        directory = tempfile.TemporaryDirectory()
        cls.addClassCleanup(directory.cleanup)
        cls.gateway = Path(directory.name) / ('decklab-mcp-gateway.exe' if sys.platform == 'win32' else 'decklab-mcp-gateway')
        subprocess.run(['go', 'build', '-trimpath', '-o', str(cls.gateway), '.'],
                       cwd=ROOT / 'native/mcp-gateway', check=True)

    def setUp(self):
        worker = adb_native.StationAdbWorker()
        policy = adb_native.StationPolicyClient()
        self.addCleanup(worker.close)
        self.addCleanup(policy.close)
        stack = ExitStack()
        self.addCleanup(stack.close)
        stack.enter_context(patch.object(adb_native, '_worker', worker))
        stack.enter_context(patch.object(adb_native, '_policy', policy))
        stack.enter_context(patch('decklab_core.flash_snapshot.bundled_gateway', return_value=self.gateway))
        stack.enter_context(patch('decklab_core.flash_snapshot._source_snapshot',
                                  side_effect=AssertionError('unexpected source flash planner')))

    @staticmethod
    def registry_rows(fixture):
        with fixture.store.lock:
            return [tuple(row) for row in fixture.store.db.execute('SELECT * FROM flash_targets ORDER BY id')]

    def test_upgrade_preserves_unchanged_unicode_selector_then_rotates_after_detach(self):
        serial = 'FLASH-MOCK-01'
        with integration.automatic_flashing() as fixture:
            candidate = integration.usb_candidate(serial=serial, strong=True)
            candidate['device']['usb_serial'] = 'fixture-"<&>-中文-🧭'
            fixture.executor.candidates = [candidate]
            with (patch('decklab_core.flash_snapshot.bundled_gateway', return_value=None),
                  patch('decklab_core.flash_snapshot._source_snapshot', _source_snapshot)):
                initial = self.discover(fixture)[0]
                self.probe(fixture, initial)
            candidate['usb_link_speed'] = 5
            stable = self.discover(fixture)[0]
            self.assertEqual(self.scope(stable), self.scope(initial))
            self.assertEqual(stable['serial'], serial)
            self.assertTrue(stable['supported'])
            self.assertEqual(stable['usb_link_speed'], 5)

            fixture.executor.candidates = []
            self.assertEqual(self.discover(fixture), [])
            fixture.executor.candidates = [candidate]
            reconnected = self.discover(fixture)[0]
            self.assertEqual(reconnected['target_id'], initial['target_id'])
            self.assertNotEqual(reconnected['target_generation'], initial['target_generation'])
            self.assertFalse(reconnected['supported'])
            self.assertEqual(reconnected['serial'], '')
            code, result = self.request(fixture, '/api/flash-target', self.scope(initial))
            self.assertEqual(code, 409, result)
            self.assertEqual(fixture.executor.executions, [])

    def test_refresh_during_probe_cannot_apply_identity_to_replacement(self):
        with integration.automatic_flashing() as fixture, ThreadPoolExecutor(max_workers=2) as pool:
            choice = self.discover(fixture)[0]
            fixture.executor.candidates = [integration.usb_candidate(serial='ORIGINAL-MOCK', strong=True)]
            entered, release = threading.Event(), threading.Event()
            refresh_entered = threading.Event()
            discover = fixture.executor.discover
            refresh = fixture.manager.flash_discovery.refresh

            def delayed(*args, **kwargs):
                result = discover(*args, **kwargs)
                if kwargs.get('probe'):
                    entered.set()
                    if not release.wait(3):
                        raise RuntimeError('fixture did not release the probe')
                return result

            def observe_refresh():
                if entered.is_set():
                    refresh_entered.set()
                return refresh()

            with (patch.object(fixture.executor, 'discover', side_effect=delayed),
                  patch.object(fixture.manager.flash_discovery, 'refresh', side_effect=observe_refresh)):
                probe = pool.submit(self.request, fixture, '/api/flash-target', self.scope(choice))
                try:
                    self.assertTrue(entered.wait(3))
                    replacement = integration.usb_candidate(serial='REPLACEMENT-MOCK', strong=True)
                    replacement['device']['usb_address'] += 1
                    fixture.executor.candidates = [replacement]
                    next_snapshot = pool.submit(self.discover, fixture)
                    self.assertTrue(refresh_entered.wait(3))
                    with self.assertRaises(FutureTimeout):
                        next_snapshot.result(timeout=.1)
                finally:
                    release.set()
                probe_code, probed = probe.result(timeout=5)
                current = next_snapshot.result(timeout=5)[0]
            # The HTTP handler can return the original probe or reject that
            # generation if the overlapping refresh wins its final readback.
            if probe_code == 200:
                self.assertEqual(self.scope(probed['target']), self.scope(choice))
                self.assertEqual(probed['target']['serial'], 'ORIGINAL-MOCK')
            else:
                self.assertEqual(probe_code, 409, probed)
                self.assertIn('USB flash connection changed', probed['error'])
            self.assertEqual(current['target_id'], choice['target_id'])
            self.assertNotEqual(current['target_generation'], choice['target_generation'])
            self.assertEqual(current['serial'], '')
            self.assertFalse(current['supported'])
            self.assertEqual(len([call for call in fixture.executor.discoveries if call['probe']]), 1)
            code, result = self.request(fixture, '/api/flash-target', self.scope(choice))
            self.assertEqual(code, 409, result)
            self.assertEqual(len([call for call in fixture.executor.discoveries if call['probe']]), 1)
            self.assertEqual(fixture.executor.executions, [])

    def test_duplicate_snapshot_and_failed_absence_write_are_atomic(self):
        with integration.automatic_flashing() as fixture:
            first = integration.usb_candidate(serial='ATOMIC-MOCK', strong=True)
            second = integration.usb_candidate(port=(1, 5))
            fixture.executor.candidates = [first, second]
            old = self.discover(fixture)
            self.probe(fixture, next(row for row in old if row['usb']['port_path'] == [1, 4]))
            before = self.registry_rows(fixture)
            replacement = copy.deepcopy(first)
            replacement['device']['usb_address'] += 1
            new = integration.usb_candidate(port=(1, 6))
            fixture.executor.candidates = [replacement, new, copy.deepcopy(new)]
            code, result = self.request(fixture, '/api/flash-discover')
            self.assertEqual(code, 409, result)
            self.assertEqual(self.registry_rows(fixture), before)

            fixture.executor.candidates = [replacement, new]
            with fixture.store.lock, fixture.store.db:
                fixture.store.db.execute("CREATE TRIGGER fail_snapshot BEFORE UPDATE OF present ON flash_targets "
                    "WHEN OLD.present=1 AND NEW.present=0 BEGIN SELECT RAISE(ABORT,'fixture failure'); END")
            code, result = self.request(fixture, '/api/flash-discover')
            self.assertEqual(code, 502, result)
            self.assertEqual(self.registry_rows(fixture), before)
            with fixture.store.lock, fixture.store.db:
                fixture.store.db.execute('DROP TRIGGER fail_snapshot')
            new_snapshot = self.discover(fixture)
            self.assertEqual({tuple(row['usb']['port_path']) for row in new_snapshot}, {(1, 4), (1, 6)})
            self.assertEqual(fixture.executor.executions, [])

    def test_incompatible_native_plan_cannot_adopt_an_unobserved_target(self):
        with integration.automatic_flashing() as fixture:
            seen = self.discover(fixture)[0]
            before = self.registry_rows(fixture)
            fixture.executor.candidates = [integration.usb_candidate(port=(1, 5))]
            bad = {'attachments': [{'id': seen['target_id'], 'generation': 'd' * 24, 'reuse': False}]}
            with patch.object(adb_native, 'decide_flash_snapshot', return_value=bad):
                code, result = self.request(fixture, '/api/flash-discover')
                self.assertEqual(code, 502, result)
            self.assertEqual(self.registry_rows(fixture), before)
            with patch.object(adb_native, 'decide_flash_snapshot', side_effect=ConnectionError('fixture policy EOF')):
                code, result = self.request(fixture, '/api/flash-discover')
                self.assertEqual(code, 503, result)
            self.assertEqual(self.registry_rows(fixture), before)

    @unittest.skipUnless(sys.platform != 'win32', 'old worker simulator is an executable POSIX script')
    def test_worker_without_snapshot_capability_uses_existing_source_policy(self):
        with integration.automatic_flashing() as fixture, tempfile.TemporaryDirectory() as directory:
            old = Path(directory) / 'old-gateway'
            old.write_text('#!/usr/bin/env python3\nimport json,sys\n'
                           'print(json.dumps(dict(version=1,port=1,key="a"*64,adb_command=True)),flush=True)\n'
                           'sys.stdin.read()\n')
            old.chmod(0o700)
            with (patch('decklab_core.flash_snapshot.bundled_gateway', return_value=old),
                  patch('decklab_core.flash_snapshot._source_snapshot', _source_snapshot)):
                stored = self.discover(fixture)[0]
            current = self.discover(fixture)[0]
            self.assertEqual(self.scope(current), self.scope(stored))

    def test_normal_http_discovery_uses_read_only_subprocess_and_real_go(self):
        with integration.automatic_flashing() as fixture, tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            script = root / 'fake-flasher.py'
            stage = root / 'devices.json'
            trace = root / 'requests.jsonl'
            stage.write_text(json.dumps([integration.usb_candidate(serial='PROCESS-MOCK', strong=True)]))
            script.write_text(r'''
import json
from pathlib import Path
import sys

stage, trace, *arguments = sys.argv[1:]
if arguments == ['--capabilities']:
    print('{}')
else:
    assert len(arguments) == 3 and arguments[:2] == ['discover', '--request'], arguments
    request = json.loads(Path(arguments[2]).read_text())
    with Path(trace).open('a') as log:
        log.write(json.dumps(request) + '\n')
    devices = json.loads(Path(stage).read_text())
    if request['probe']:
        devices = [entry for entry in devices if entry['device'] == request['device']]
    print(json.dumps({'event': 'result', 'result': {'devices': devices}}))
''')
            fixture.manager.flash_executor = LocalFlashExecutor(root / 'private')
            fixture.manager.flash_discovery_argv = (sys.executable, str(script), str(stage), str(trace))
            candidate = self.discover(fixture)[0]
            self.assertFalse(candidate['supported'])
            self.probe(fixture, candidate)
            refreshed = self.discover(fixture)[0]
            self.assertEqual(self.scope(refreshed), self.scope(candidate))
            self.assertEqual(refreshed['serial'], 'PROCESS-MOCK')
            self.assertTrue(refreshed['supported'])
            calls = [json.loads(line) for line in trace.read_text().splitlines()]
            self.assertEqual([call['probe'] for call in calls], [False, False, True, False])
            self.assertEqual(calls[2]['device'], candidate['usb'])
