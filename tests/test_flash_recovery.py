"""Unknown flasher cleanup pins artifacts and requires an explicit human receipt."""
from contextlib import contextmanager
from pathlib import Path
from concurrent.futures import ThreadPoolExecutor
import json
import os
import tempfile
import threading
import types
import unittest
from unittest.mock import patch

from decklab_core.board_maintenance import maintenance_for
from decklab_core.flash_store import FlashStore
from decklab_core.models import Board
from decklab_core.storage import Store
from decklab_core.tasks import TaskError, TaskStore
from decklab_core.transfer_artifacts import ArtifactPolicy, TransferArtifacts


class FlashRecoveryTests(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        root = Path(temporary.name)
        self.store = Store(str(root / 'registry.sqlite3'))
        self.addCleanup(self.store.close)
        record = self.store.bind({'serial': 'BOARD-A'}, '', '')
        self.manager = types.SimpleNamespace(store=self.store, boards={'BOARD-A': Board(record)})
        self.maintenance = maintenance_for(self.manager)
        self.tasks, self.flashes = TaskStore(self.store), FlashStore(self.store)
        self.spool = TransferArtifacts(self.store, root / 'spool',
            ArtifactPolicy(max_file=1024, max_total=2048, reserve_free=0, idle_seconds=1, ready_seconds=1))

    def reserved_task(self, state='failed'):
        with self.maintenance.admission('BOARD-A', ['flash:local:one']) as resources:
            task_id = self.tasks.create_board('flash', 'web', '', 'BOARD-A', 'request-original', 'a' * 64,
                {'attempt_id': 'attempt-original', 'recovery_required': True,
                 'write_result': 'unknown-or-partial'}, resources)
        if state != 'queued':
            self.tasks.update(task_id, state=state)
        self.maintenance.keep_recovery(task_id)
        return task_id

    def claimed_source(self, task_id):
        row = self.spool.create('upload', 'image.bin', 7, serial='BOARD-A')
        self.spool.append(row['id'], 0, b'payload', serial='BOARD-A')
        sealed = self.spool.seal(row['id'], serial='BOARD-A')
        self.spool.claim(row['id'], task_id, serial='BOARD-A')
        return sealed

    def confirm(self, task_id, **values):
        arguments = dict(actor='web', expected_attempt_id='attempt-original', reason='Checked original helper exited',
                         confirm_stopped=True, artifacts=self.spool)
        arguments.update(values)
        return self.maintenance.confirm_recovery(task_id, **arguments)

    def test_restart_does_not_release_claim_or_delete_image_while_execution_unknown(self):
        task_id = self.reserved_task('running')
        artifact = self.claimed_source(task_id)
        self.tasks.recover()
        self.spool.recover()
        self.spool.expire(artifact['updated'] + 100)
        self.assertEqual(self.tasks.get(task_id)['state'], 'interrupted')
        self.assertEqual(self.spool.get(artifact['id'])['state'], 'claimed')
        with self.spool.open(artifact['id'], task_id=task_id) as source:
            self.assertEqual(source.read(), b'payload')
        self.assertTrue(self.spool._path(artifact['id'], '.bin').exists())
        with self.assertRaises(TaskError):
            with self.maintenance.inspect_scope('BOARD-A', ['flash:local:one']):
                self.fail('unknown execution must keep exclusion')

    def test_periodic_expiry_preserves_task_attached_ready_source_with_recovery_hold(self):
        task_id = self.reserved_task()
        artifact = self.claimed_source(task_id)
        # A partial cleanup or older recovery may have returned a row to ready
        # while preserving its task reference. The durable hold still wins.
        self.spool._update(artifact['id'], state='ready')
        self.spool.expire(artifact['updated'] + 100)
        self.assertEqual(self.spool.get(artifact['id'])['state'], 'ready')
        self.assertTrue(self.spool._path(artifact['id'], '.bin').exists())
        with self.assertRaises(TaskError):
            self.spool.remove(artifact['id'])
        with self.assertRaises(TaskError):
            self.spool.fail(artifact['id'], task_id)
        self.assertTrue(self.spool._path(artifact['id'], '.bin').exists())

    def test_explicit_recovery_preserves_failed_write_result_and_is_idempotent(self):
        task_id = self.reserved_task()
        artifact = self.claimed_source(task_id)
        task = self.confirm(task_id)
        self.assertEqual(task['state'], 'failed')
        self.assertEqual(task['flash']['write_result'], 'unknown-or-partial')
        self.assertFalse(task['flash']['recovery_required'])
        self.assertTrue(task['flash']['recovery_confirmation']['process_stopped_confirmed'])
        self.assertEqual(self.maintenance.holds(), [])
        self.assertEqual(self.spool.get(artifact['id'])['state'], 'ready')
        self.assertIsNone(self.spool.get(artifact['id'])['task_id'])
        self.assertEqual(self.confirm(task_id)['id'], task_id)
        self.assertEqual(len([event for event in self.store.events('BOARD-A')
                              if event['action'] == 'flash-recovery-confirmed']), 1)
        # Now ordinary retention can expire the no-longer-owned source.
        self.spool.expire(self.spool.get(artifact['id'])['updated'] + 100)
        self.assertEqual(self.spool.get(artifact['id'])['state'], 'expired')

    def test_recovery_rejects_agent_stale_attempt_missing_reason_and_live_task(self):
        task_id = self.reserved_task()
        for values in ({'actor': 'agent'}, {'expected_attempt_id': 'another-attempt'},
                       {'reason': ''}, {'confirm_stopped': False}):
            with self.subTest(values=values), self.assertRaises(TaskError):
                self.confirm(task_id, **values)
        self.assertTrue(self.maintenance.holds())
        with self.store.lock, self.store.db:
            self.store.db.execute("UPDATE tasks SET state='running' WHERE id=?", (task_id,))
        with self.assertRaisesRegex(TaskError, 'still active'):
            self.confirm(task_id)

    def test_reader_cleanup_failure_keeps_every_recovery_resource(self):
        task_id = self.reserved_task()
        artifact = self.claimed_source(task_id)
        with self.spool.open(artifact['id'], task_id=task_id):
            with self.assertRaisesRegex(TaskError, 'reader is still active'):
                self.confirm(task_id)
            self.assertEqual(len(self.maintenance.holds()), 2)
            self.assertTrue(self.flashes.details(task_id)['recovery_required'])
        self.confirm(task_id)
        self.assertEqual(self.maintenance.holds(), [])

    def test_recovery_rolls_back_both_claims_holds_receipt_and_audit_together(self):
        task_id = self.reserved_task()
        sources = [self.claimed_source(task_id), self.claimed_source(task_id)]
        ids = [source['id'] for source in sources]
        original = self.tasks.get(task_id)
        holds = self.maintenance.holds()

        def audit_events():
            return [event for event in self.store.events('BOARD-A') if event['action'] == 'flash-recovery-confirmed']

        def unchanged():
            self.assertEqual(self.tasks.get(task_id), original)
            self.assertEqual(self.maintenance.holds(), holds)
            self.assertEqual([(self.spool.get(artifact_id)['state'], self.spool.get(artifact_id)['task_id'])
                              for artifact_id in ids], [('claimed', task_id), ('claimed', task_id)])
            self.assertFalse(audit_events())

        with self.spool.open(ids[1], task_id=task_id):
            with self.assertRaisesRegex(TaskError, 'reader is still active'):
                self.confirm(task_id)
            unchanged()
        with self.store.lock, self.store.db:
            self.store.db.execute("CREATE TRIGGER fixture_abort_audit BEFORE INSERT ON events "
                                  "WHEN NEW.action='flash-recovery-confirmed' "
                                  "BEGIN SELECT RAISE(ABORT,'fixture rollback'); END")
        with self.assertRaisesRegex(TaskError, 'task recovery registry unavailable') as failure:
            self.confirm(task_id)
        self.assertEqual(failure.exception.status, 503)
        unchanged()
        with self.store.lock, self.store.db:
            self.store.db.execute('DROP TRIGGER fixture_abort_audit')
        confirmed = self.confirm(task_id)
        self.assertEqual(self.confirm(task_id, reason='A second valid note'), confirmed)
        self.assertEqual(self.maintenance.holds(), [])
        for artifact_id in ids:
            artifact = self.spool.get(artifact_id)
            self.assertEqual((artifact['state'], artifact['task_id']), ('ready', None))
        self.assertEqual(len(audit_events()), 1)

    @unittest.skipUnless(os.environ.get('DECKLAB_TEST_PRE_RECOVERY_GATEWAY'), 'set gateway without recovery support')
    def test_old_worker_without_recovery_capability_can_release_existing_holds(self):
        from decklab_core import adb_native, task_recovery
        gateway = Path(os.environ['DECKLAB_TEST_PRE_RECOVERY_GATEWAY']).resolve()
        task_id = self.reserved_task()
        with (patch('decklab_core.native_binary.bundled_gateway', return_value=gateway),
              patch.object(task_recovery, '_source_recovery', wraps=task_recovery._source_recovery) as source):
            self.assertFalse(adb_native._worker.supports_task_recovery(gateway))
            recovered = self.confirm(task_id)
            source.assert_called_once()
        self.assertEqual(recovered['flash']['write_result'], 'unknown-or-partial')
        self.assertEqual(self.maintenance.holds(), [])

    def test_claim_set_change_before_registry_transaction_requires_a_fresh_confirmation(self):
        task_id = self.reserved_task()
        original = self.claimed_source(task_id)
        holds = self.maintenance.holds()
        acquire = self.spool.recovery_claim_locks

        @contextmanager
        def claim_during_lock_acquisition(ids):
            self.assertEqual(ids, [original['id']])
            self.claimed_source(task_id)
            with acquire(ids):
                yield

        with patch.object(self.spool, 'recovery_claim_locks', side_effect=claim_during_lock_acquisition):
            with self.assertRaisesRegex(TaskError, 'artifact claims changed'):
                self.confirm(task_id)
        self.assertEqual(self.maintenance.holds(), holds)
        self.assertTrue(self.flashes.details(task_id)['recovery_required'])
        self.assertEqual(self.spool.get(original['id'])['state'], 'claimed')
        self.confirm(task_id)
        self.assertEqual(self.maintenance.holds(), [])

    def test_failed_inspection_retains_existing_scope_without_worker_or_fake_uart(self):
        with self.maintenance.inspect_scope('BOARD-A', ['flash:local:one']):
            task = self.maintenance.retain_inspection_failure('BOARD-A', ['flash:local:one'],
                attempt_id='inspect-attempt', details={'binding_revision': 1})
            self.assertEqual(task['kind'], 'flash-inspect')
            self.assertEqual(task['state'], 'failed')
            self.assertEqual(task['targets'], [])
            self.assertEqual(task['board_targets'], ['BOARD-A'])
        self.assertTrue(all(row['state'] == 'recovery' for row in self.maintenance.holds()))
        with self.assertRaises(TaskError):
            self.maintenance.retain_inspection_failure('BOARD-A', attempt_id='outside-scope')
        recovered = self.confirm(task['id'], expected_attempt_id='inspect-attempt')
        self.assertEqual(recovered['flash']['write_result'], 'not-started')
        self.assertEqual(recovered['state'], 'failed')

    def test_inspection_recovery_keeps_workspace_private_in_public_task_details(self):
        private = '/private/flash/cache/plan-original'
        with self.maintenance.inspect_scope('BOARD-A', ['flash:local:one']):
            task = self.maintenance.retain_inspection_failure('BOARD-A', ['flash:local:one'],
                attempt_id='inspect-private', details={
                    'workspace': private, 'executor': {'cache_path': private + '/image.bin'},
                    'plan': {'files': [{'path': private + '/payload.bin'}],
                             'writes': [{'storage': 'emmc', 'partition': 'rootfs', 'size': 7}]}})
        self.assertNotIn(private, json.dumps(task))
        self.assertNotIn(private, json.dumps(self.tasks.list(target_serial='BOARD-A')))
        self.assertEqual(self.flashes.details(task['id'])['workspace'], private)
        self.assertEqual(self.flashes.public_details(task['id'])['plan']['writes'][0]['partition'], 'rootfs')
        self.assertTrue(task['flash']['recovery_required'])

    def test_unknown_preparation_pins_cache_pool_without_blocking_board_or_prepared_flash(self):
        task = self.maintenance.retain_preparation_failure('BOARD-A', attempt_id='prepare-original',
            details={'workspace': '/private/cache/original'})
        self.assertEqual(task['kind'], 'flash-inspect')
        self.assertEqual(task['state'], 'failed')
        self.assertEqual(task['board_targets'], ['BOARD-A'])
        self.assertEqual(task['targets'], [])
        self.assertEqual([row['resource'] for row in self.maintenance.holds()], ['flash-cache-pool:local'])
        self.assertEqual(self.maintenance.holds('BOARD-A'), [])
        self.assertNotIn('/private/cache/original', json.dumps(task))
        with self.maintenance.operation('BOARD-A'):
            self.maintenance.check('BOARD-A')
        with self.maintenance.admission('BOARD-A', ['flash:local:one']):
            pass  # A previously prepared write can still acquire its real resources.
        with self.assertRaisesRegex(TaskError, task['id']):
            self.maintenance.check_preparation()
        artifact = self.claimed_source(task['id'])
        self.spool.recover()
        self.assertEqual(self.spool.get(artifact['id'])['state'], 'claimed')
        self.confirm(task['id'], expected_attempt_id='prepare-original')
        self.maintenance.check_preparation()
        self.assertEqual(self.maintenance.holds(), [])

    def test_preparation_failure_registration_is_atomic_across_database_connections(self):
        second_store = Store(self.store.path)
        self.addCleanup(second_store.close)
        second = maintenance_for(types.SimpleNamespace(store=second_store, boards=self.manager.boards))
        gate = threading.Barrier(2)
        def attempt(arguments):
            coordinator, attempt_id = arguments
            gate.wait(2)
            try:
                task = coordinator.retain_preparation_failure('BOARD-A', attempt_id=attempt_id)
                return task['id']
            except TaskError as error:
                return error.status
        with ThreadPoolExecutor(max_workers=2) as workers:
            results = list(workers.map(attempt, [(self.maintenance, 'prepare-one'), (second, 'prepare-two')]))
        self.assertEqual(sum(isinstance(value, str) for value in results), 1)
        self.assertIn(423, results)
        self.assertEqual(len(self.tasks.list(target_serial='BOARD-A')), 1)
        self.assertEqual(len(self.maintenance.holds()), 1)


if __name__ == '__main__':
    unittest.main()


@unittest.skipUnless(os.environ.get('DECKLAB_TEST_NATIVE_GATEWAY'), 'set the native gateway under test')
class NativeProbeRecoveryTests(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.base = Path(temporary.name)
        self.gateway = Path(os.environ['DECKLAB_TEST_NATIVE_GATEWAY'])
        self.actor = 'shared-agent/' + 'a' * 16
        self.request = dict(task_id='a' * 24, actor=self.actor, target_id='b' * 24,
                            generation='c' * 24, serial='BOARD-A')
        with self.registry('python') as store:
            store.bind({'serial': 'BOARD-A'}, '', '')
            device = dict(port_path=[1, 2], usb_address=7, vendor_id=13852, product_id=4097)
            document = json.dumps(dict(device=device, endpoint='1.2', mode='loader'))
            with store.db:
                store.db.execute('INSERT INTO flash_targets VALUES(?,?,?,?,1,1)',
                                 ('b' * 24, 'c' * 24, 'BOARD-A', document))

    @contextmanager
    def registry(self, backend):
        from decklab_core.collector_runtime import station_lock, station_registry
        with patch.dict(os.environ, DECKLAB_REGISTRY_OWNER=backend, DECKLAB_BASE=str(self.base)), \
                station_lock(self.base) as guard, station_registry(guard, gateway=self.gateway) as (store, owner):
            if owner is not None:
                owner.claim_task_runtime()
            yield owner or store

    def test_bootrom_scan_cannot_authorize_a_serialless_probe(self):
        import hashlib
        from unittest.mock import Mock
        from decklab_core.flash_discovery import FlashDiscovery, _encoded
        from decklab_core.native_flash_probe import run_probe

        with self.registry('python') as store, store.db:
            doc = json.loads(store.db.execute('SELECT document FROM flash_targets').fetchone()[0])
            device = doc['device']
            doc['fingerprint'] = hashlib.sha256(_encoded(device).encode()).hexdigest()
            store.db.execute('UPDATE flash_targets SET document=?', (_encoded(doc),))

        def runner(task_id, actor, accept, run, failed):
            accept(dict(active=0, limit=4, closing=False))
            run(types.SimpleNamespace(check=lambda: None))

        serial = self.request['serial']
        candidate = dict(mode='loader', device=device, identity={'serialno': serial, 'eeprom-serial': serial},
                         strong_serial=True, serial_source='eeprom', serial=serial)
        with self.registry('go') as owner:
            tasks = types.SimpleNamespace(_lock=threading.RLock(), registry_owner=owner,
                                          native_board_ownership=types.SimpleNamespace(proof=lambda: None),
                                          run_native_flash_probe=runner)
            manager = types.SimpleNamespace(tasks=tasks, store=None, lock=threading.RLock(), board_registry={},
                                            boards={serial: types.SimpleNamespace(connection=None)}, console_links=Mock(),
                                            refresh_flash_presence=lambda: None)
            executor = types.SimpleNamespace(discover=lambda *a, **k: dict(devices=[candidate]))
            discovery = FlashDiscovery(manager, executor, argv=('fixture',))

            def inspect():
                return run_probe(discovery, self.request['target_id'], self.request['generation'], serial, 'web', '')

            self.assertTrue(inspect()['serial_evidence']['verified'])
            profile = dict(id='auto-spacemit-gpt-v1', chip_family='k3', bootrom_identity={'version-brom': 'K3-BROM'},
                           storages=[dict(id='active', layout_source='spacemit-gpt', size_getvar='__decklab_gpt_capacity')])
            candidate = dict(mode='bootrom', device=device, identity={}, supported=True, preparable=True, profile=profile)
            for _ in range(2):
                target, = discovery.refresh()['targets']
                self.assertEqual(target['mode'], 'bootrom')
                self.assertFalse(target['supported'])
                self.assertEqual(target['serial_evidence']['previous_source'], 'eeprom')
                with self.assertRaisesRegex(TaskError, 'did not verify'):
                    inspect()

        # A BootROM already bound by board control on this attachment can be probed again.
        with self.registry('python') as store, store.db:
            doc.update(mode='bootrom', serial_evidence=dict(serial=serial, target_generation=self.request['generation'],
                       source='board-binding', verified=False, attachment_proof='port-hold'))
            store.db.execute('UPDATE flash_targets SET document=?', (_encoded(doc),))
        with self.registry('go') as owner:
            tasks.registry_owner = owner
            discovery = FlashDiscovery(manager, executor, argv=('fixture',))
            discovery.refresh()
            self.assertTrue(inspect()['supported'])
            self.assertFalse(inspect()['serial_evidence']['verified'])

    def test_native_probe_python_confirmation_and_native_replay(self):
        from decklab_core.tasks import TaskManager

        attempt = self.request['task_id']
        with self.registry('go') as owner:
            owner.flash_probe('accept', **self.request)
            owner.flash_probe('issue', **self.request)
            owner.flash_probe('finish', **self.request, error='probe stopped', cleanup=False)
            self.assertFalse(owner.actor_stopped(self.actor))
        with self.registry('python') as store:
            runtime = types.SimpleNamespace(_lock=threading.RLock(), _active={}, store=TaskStore(store), registry_owner=None)
            manager = types.SimpleNamespace(store=store, tasks=runtime)
            maintenance = maintenance_for(manager)
            with store.db:
                store.db.execute("UPDATE tasks SET result=json_set(result,'$.extra',42) WHERE id=?", (attempt,))
            self.assertFalse(TaskManager.actor_stopped(runtime, self.actor))
            self.assertIs(runtime.store.get(attempt)['result']['cleanup_confirmed'], False)
            with self.assertRaises(TaskError):
                maintenance.confirm_recovery(attempt, 'web', 'd' * 24, 'stopped', True)
            with store.db:
                store.db.execute("""CREATE TRIGGER fail_release BEFORE DELETE ON flash_resource_holds
                                    BEGIN SELECT RAISE(ABORT, 'fixture rollback'); END""")
            with self.assertRaises(TaskError):
                maintenance.confirm_recovery(attempt, 'web', attempt, 'stopped', True)
            self.assertIs(runtime.store.get(attempt)['result']['cleanup_confirmed'], False)
            self.assertTrue(maintenance.holds())
            store.db.execute('DROP TRIGGER fail_release')
            task = maintenance.confirm_recovery(attempt, 'web', attempt, 'stopped', True)
            self.assertFalse(maintenance.holds())
            self.assertTrue(TaskManager.actor_stopped(runtime, self.actor))
            self.assertTrue(task['flash']['cleanup_confirmed'])
            self.assertIs(task['result']['cleanup_confirmed'], True)
            self.assertIs(task['result']['recovery_confirmation']['confirmed_stopped'], True)
            self.assertEqual((task['outcome'], task['result']['extra']), ('not-issued', 42))
            self.assertEqual(maintenance.confirm_recovery(attempt, 'web', attempt, 'again', True), task)
            # Replay a database recovered by the older Python owner.
            with store.db:
                store.db.execute("""UPDATE tasks SET result=json_remove(json_set(result,
                    '$.cleanup_confirmed',json('false')),'$.recovery_confirmation') WHERE id=?""", (attempt,))
            self.assertFalse(TaskManager.actor_stopped(runtime, self.actor))
            replay = maintenance.confirm_recovery(attempt, 'web', attempt, 'again', True)
            self.assertEqual(replay['result']['recovery_confirmation']['reason'], 'stopped')
            self.assertTrue(TaskManager.actor_stopped(runtime, self.actor))
            self.assertEqual(sum(e['action'] == 'flash-recovery-confirmed' for e in store.events('BOARD-A')), 1)
        with self.registry('go') as owner:
            self.assertTrue(owner.actor_stopped(self.actor))
            owner.flash_probe('recover', **dict(self.request, actor='web'), attempt_id=attempt, stopped=True,
                              reason='already stopped')
            self.assertTrue(owner.actor_stopped(self.actor))
            self.assertEqual(owner.query(actor='web', task_id=attempt)['task']['result'], replay['result'])
        # The same stale receipt can be replayed directly after switching back to Go.
        with self.registry('python') as store, store.db:
            store.db.execute("""UPDATE tasks SET result=json_remove(json_set(result,
                '$.cleanup_confirmed',json('false')),'$.recovery_confirmation') WHERE id=?""", (attempt,))
        with self.registry('go') as owner:
            self.assertFalse(owner.actor_stopped(self.actor))
            owner.flash_probe('recover', **dict(self.request, actor='web'), attempt_id=attempt, stopped=True,
                              reason='do not replace original reason')
            self.assertTrue(owner.actor_stopped(self.actor))
            result = owner.query(actor='web', task_id=attempt)['task']['result']
            self.assertEqual(result['recovery_confirmation']['reason'], 'stopped')
            self.assertEqual(result['extra'], 42)

    def test_native_failed_sequence_fits_python_metadata_and_recovery(self):
        from decklab_core.flash_store import encode_document
        from decklab_core.native_flash_sequence import _file_refs, parse_script, public_step

        name, artifact = 'é' * 120, 'a' * 24
        steps, script = parse_script('getvar:serialno' + ('\nstage ' + name) * 88, _file_refs({name: artifact}))
        self.assertEqual((len(steps), len(script.encode())), (89, 21751))
        source = dict(artifact_id=artifact, size=1, sha256='b' * 64)
        sequence = dict(name='review', revision='d' * 64, script=script, step_count=len(steps), sources=[source])
        with self.registry('python') as store, store.db:
            store.db.execute("""INSERT INTO transfer_artifacts VALUES(?, 'web', '', 'upload', ?, 1, 1, ?,
                                'ready', NULL, 1, 1)""", (artifact, name, source['sha256']))
        for cleanup in (True, False):
            attempt = ('d' if cleanup else 'e') * 24
            request = dict(self.request, actor='web', task_id=attempt)
            with self.registry('go') as owner:
                def read():
                    flash = owner.query(actor='web', task_id=attempt)['task']['flash']
                    flash.pop('request_id', None)
                    self.assertLessEqual(len(encode_document(flash)), 65536)
                    return flash

                owner.flash_probe('accept', **request, request_id='review-' + attempt,
                                  input_digest='e' * 64, fastboot_sequence=sequence)
                self.assertEqual(read()['fastboot_sequence']['script'], script)
                owner.flash_probe('issue', **request)
                self.assertEqual(read()['fastboot_sequence']['script'], script)
                for state in ('running', 'failed'):
                    event = public_step(dict(step=1, operation='command', state=state, command='getvar:serialno',
                                             error='é' * 256 if state == 'failed' else ''))
                    owner.flash_probe('sequence-event', **request, document=event)
                owner.flash_probe('finish', **request, error='protocol-failed', cleanup=cleanup)
                details = read()
                self.assertTrue(details['steps_truncated'])
                self.assertEqual(details['failure']['step'], 1)
                self.assertIs(details['failure']['write_started'], False)
                self.assertEqual(details['write_result'], 'not-started')
                self.assertEqual(details['fastboot_sequence']['step_count'], 89)
                self.assertEqual(details['fastboot_sequence']['sources'], [source])
                self.assertEqual(details.get('script_truncated', False),
                                 details['fastboot_sequence']['script'] != script)
            with self.registry('python') as store:
                events = store.db.execute('SELECT document FROM flash_events WHERE task_id=? ORDER BY cursor', (attempt,))
                self.assertEqual(json.loads(list(events)[-1][0])['error'], 'é' * 256)
                if not cleanup:
                    artifacts = TransferArtifacts(store, self.base / 'spool')
                    maintenance = maintenance_for(types.SimpleNamespace(store=store))
                    task = maintenance.confirm_recovery(attempt, 'web', attempt, 'é' * 1024, True, artifacts)
                    self.assertTrue(task['result']['cleanup_confirmed'])
                    encode_document(FlashStore(store).details(attempt))

    @unittest.skipUnless(os.environ.get('DECKLAB_TEST_V184_GATEWAY'), 'set the legacy registry under test')
    def test_sequence_classification_survives_legacy_recovery(self):
        from decklab_core.flash_store import encode_document
        from decklab_core.native_flash_sequence import _file_refs, parse_script, public_step, sequence_storage_writes

        name, artifact = 'é' * 120, 'a' * 24
        source = dict(artifact_id=artifact, size=1, sha256='b' * 64)
        with self.registry('python') as store, store.db:
            store.db.execute("""INSERT INTO transfer_artifacts VALUES(?, 'web', '', 'upload', ?, 1, 1, ?,
                                'ready', NULL, 1, 1)""", (artifact, name, source['sha256']))

        for index, (position, command, missing, ability, result) in enumerate((
            (89, 'erase:boot', False, 'possible', 'unknown'),
            (45, 'flash:boot', False, 'possible', 'unknown'),
            (89, 'getvar:product', False, 'none', 'not-started'),
            (89, 'vendor-check', False, 'unknown', 'unknown'),
            (89, 'erase:boot', True, 'possible', 'unknown'),
        )):
            attempt = str(index + 1) * 24
            request = dict(self.request, actor='web', task_id=attempt)
            lines = ['stage ' + name] * 88
            lines.insert(position - 1, command)
            lines.append('getvar:serialno')
            steps, script = parse_script('\n'.join(lines), _file_refs({name: artifact}))
            sequence = dict(name='review', revision='d' * 64, script=script, step_count=len(steps), sources=[source])

            def read():
                flash = owner.query(actor='web', task_id=attempt)['task']['flash']
                encode_document(flash)
                self.assertEqual(flash['write_result'], result)
                self.assertEqual(flash['fastboot_sequence']['step_count'], len(lines))
                return flash

            with self.registry('go') as owner:
                owner.flash_probe('accept', **request, request_id='review-' + attempt,
                                  input_digest='e' * 64, fastboot_sequence=sequence)
                owner.flash_probe('issue', **request)
                for number, step in enumerate(steps, 1):
                    if missing and number == position:
                        continue
                    event = public_step(dict(step=number, operation='command' if 'command' in step else 'download',
                                             state='failed' if number == len(steps) else 'completed', **step))
                    owner.flash_probe('sequence-event', **request, document=event)
                owner.flash_probe('finish', **request, error='protocol-failed', cleanup=False)
                details = read()
                self.assertEqual(details['storage_writes'], ability)
                self.assertTrue(details['script_truncated'])
                self.assertIs(details['failure'].get('write_started'),
                              None if missing or ability == 'unknown' else ability == 'possible')

            with patch.object(self, 'gateway', Path(os.environ['DECKLAB_TEST_V184_GATEWAY'])), self.registry('go') as owner:
                self.assertEqual(read()['fastboot_sequence'], details['fastboot_sequence'])
                with self.assertRaises(TaskError):
                    owner.flash_probe('recover', **request, attempt_id=attempt, stopped=False, reason='unchecked')
                owner.flash_probe('recover', **request, attempt_id=attempt, stopped=True, reason='&' * 2048)
                recovered = read()
                self.assertNotIn('storage_writes', recovered)
                saved = recovered['fastboot_sequence']['script']
                self.assertEqual(sequence_storage_writes(saved), ability)
                self.assertIn('# omitted', saved)
                self.assertEqual(saved.splitlines()[position - 1], command)

            with self.registry('go') as owner:
                self.assertEqual(read(), recovered)
                owner.flash_probe('recover', **request, attempt_id=attempt, stopped=True, reason='replay')
                self.assertEqual(read(), recovered)
            with self.registry('python') as store:
                events = store.db.execute('SELECT document FROM flash_events WHERE task_id=? ORDER BY cursor', (attempt,))
                self.assertEqual([json.loads(row[0]).get('command') for row in events],
                                 [step.get('command') for i, step in enumerate(steps, 1) if not missing or i != position])
