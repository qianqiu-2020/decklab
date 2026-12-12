"""Check native and Python ownership against the same local runtime lock."""
from contextlib import contextmanager
import json
import os
from pathlib import Path
from queue import Queue
import subprocess
import sys
import tempfile
import threading
import time
from types import SimpleNamespace
import unittest
from unittest.mock import Mock, patch

from decklab_core.collector_lock import CollectorLock
from decklab_core.storage import Store


NATIVE_GATEWAY = os.environ.get('DECKLAB_TEST_NATIVE_GATEWAY')
APP = Path(__file__).resolve().parents[1]


class StationRegistrySelectionTests(unittest.TestCase):
    def test_identity_resource_conflict_keeps_the_registry_open(self):
        from decklab_core.native_registry_owner import NativeRegistryOwner
        from decklab_core.tasks import TaskError

        with tempfile.TemporaryDirectory() as directory:
            owner = NativeRegistryOwner('gateway', SimpleNamespace(path=Path(directory) / 'station.lock'), 17)
            owner._proc = Mock()
            blocker = 'a' * 24
            with patch.object(owner, '_attachment_loss', return_value=None), \
                    patch.object(owner, '_dispatch', side_effect=[
                        {'version':1, 'status':423, 'detail':'board operation or recovery hold is active', 'blocking_task_id':blocker},
                        {'version':1, 'status':423, 'detail':'execution lease requires recovery'},
                        {'version':1, 'status':200, 'identity':{'last_seen':1}},
                    ]), patch.object(owner, '_fail_channel') as abort:
                with self.assertRaises(TaskError) as rejected:
                    owner._call('board-identity', {'action':'bind-uart-identify'}, mutates=True)
                self.assertEqual(rejected.exception.status, 423)
                self.assertEqual(rejected.exception.blocking_task_id, blocker)
                self.assertEqual(rejected.exception.code, 'board-identity-blocked')
                with self.assertRaises(TaskError) as lease:
                    owner._call('board-identity', {'action':'bind-uart-identify'}, mutates=True)
                self.assertEqual(lease.exception.lease_block, 'lease-recovery')
                self.assertFalse(hasattr(lease.exception, 'blocking_task_id'))
                following = owner._call('board-identity', {'action':'touch'}, mutates=True)
                self.assertEqual(following['identity'], {'last_seen':1})
                abort.assert_not_called()

    def test_a_failed_port_history_update_fails_only_the_bind(self):
        # Go rolls the bind back and replies 500 when history bookkeeping
        # fails. The channel stays open and identification reports an error.
        from decklab_core.native_board_catalogue import NativeBoardCatalogue
        from decklab_core.native_registry_owner import NativeRegistryOwner, PORT_HISTORY_UPDATE_FAILED
        from decklab_core.storage import IdentityError
        from decklab_core.tasks import RegistryUnavailable, TaskError

        with tempfile.TemporaryDirectory() as directory:
            owner = NativeRegistryOwner('gateway', SimpleNamespace(path=Path(directory) / 'station.lock'), 17)
            owner._proc = Mock()
            failure = {'version': 1, 'status': 500, 'detail': PORT_HISTORY_UPDATE_FAILED}
            with patch.object(owner, '_attachment_loss', return_value=None), \
                    patch.object(owner, '_dispatch', side_effect=[
                        failure, failure, {'version': 1, 'status': 500, 'detail': 'other'},
                    ]), patch.object(owner, '_fail_channel') as abort, \
                    patch.object(owner, '_require_board_runtime'):
                with self.assertRaises(TaskError) as raised:
                    owner._call('board-identity', {'action': 'bind'}, mutates=True)
                self.assertEqual((raised.exception.status, str(raised.exception)), (500, PORT_HISTORY_UPDATE_FAILED))
                self.assertNotIsInstance(raised.exception, RegistryUnavailable)
                abort.assert_not_called()
                with self.assertRaises(IdentityError) as identity:
                    NativeBoardCatalogue(owner).bind({'serial': 'SN-EXAMPLE-1'}, 'PORT_A', '/dev/fixture')
                self.assertEqual(str(identity.exception), PORT_HISTORY_UPDATE_FAILED)
                abort.assert_not_called()
                # Any other 500 is still an unexpected reply and closes the channel.
                with self.assertRaises(RegistryUnavailable):
                    owner._call('board-identity', {'action': 'bind'}, mutates=True)
                abort.assert_called_once()

    def test_a_board_lease_refusal_names_the_task_holding_the_board(self):
        # reboot_to_bootrom returned 423 while a sequence task waited for USB,
        # without saying which task held the board.
        from decklab_core.native_board_tasks import NativeBoardOwnership
        from decklab_core.native_registry_owner import NativeRegistryOwner
        from decklab_core.transactions import TransactionError

        with tempfile.TemporaryDirectory() as directory:
            owner = NativeRegistryOwner('gateway', SimpleNamespace(path=Path(directory) / 'station.lock'), 17)
            owner._proc = Mock()
            blocker = 'b' * 24
            with patch.object(owner, '_attachment_loss', return_value=None), \
                    patch.object(owner, '_dispatch', return_value={
                        'version': 1, 'status': 423, 'detail': 'board operation or recovery hold is active',
                        'blocking_task_id': blocker}), patch.object(owner, '_fail_channel'), \
                    patch.object(owner, '_require_board_runtime'):
                ownership = NativeBoardOwnership(SimpleNamespace(agent_grants=None), owner)
                with self.assertRaises(TransactionError) as refused:
                    ownership._lease('check', 'BOARD-FIXTURE-1', 'web', '')
        self.assertEqual((refused.exception.status, refused.exception.blocking_task_id), (423, blocker))

    def test_enumeration_conflicts_name_the_blocker_for_every_admission_operation(self):
        from decklab_core.native_registry_owner import NativeRegistryOwner
        from decklab_core.tasks import TaskError

        blocker = 'c' * 24
        detail = 'station USB enumeration is in use by another identification or flash task'
        cases = (
            ('accept-board', {'actor': 'web'}),
            ('flash-probe', {'action': 'accept', 'target_id': 'a' * 24}),
            ('flash-prepare', {'action': 'ram-accept', 'task_id': 'b' * 24}),
            ('control-download', {'action': 'prepare', 'task_id': 'b' * 24}),
            ('flash-preview', {'action': 'accept', 'task_id': 'b' * 24}),
            ('flash-eeprom', {'action': 'accept', 'task_id': 'b' * 24, 'eeprom_operation': 'eeprom-read'}),
        )
        with tempfile.TemporaryDirectory() as directory:
            owner = NativeRegistryOwner('gateway', SimpleNamespace(path=Path(directory) / 'station.lock'), 17)
            owner._proc = Mock()
            with patch.object(owner, '_attachment_loss', return_value=None), \
                    patch.object(owner, '_dispatch', return_value={'version': 1, 'status': 423,
                                                                  'detail': detail, 'blocking_task_id': blocker}), \
                    patch.object(owner, '_fail_channel') as abort:
                for operation, params in cases:
                    with self.subTest(operation=operation):
                        with self.assertRaises(TaskError) as refused:
                            owner._call(operation, params, mutates=True)
                        self.assertEqual((refused.exception.status, str(refused.exception)),
                                         (423, detail))
                        self.assertEqual(refused.exception.blocking_task_id, blocker)
                abort.assert_not_called()

    def test_installation_default_can_be_overridden_and_demo_stays_python(self):
        from decklab_core.collector_runtime import station_lock

        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            installation = root / 'installation.json'
            with patch.dict(os.environ, clear=True), \
                    patch('decklab_core.collector_runtime.installation_root', return_value=root):
                self.assertFalse(station_lock(root).native_attachment)
                installation.write_text('{"profile":"complete"}', encoding='utf-8')
                self.assertFalse(station_lock(root).native_attachment)
                installation.write_text('{"profile":"station","registry_owner_default":"go"}', encoding='utf-8')
                self.assertTrue(station_lock(root).native_attachment)
                self.assertFalse(station_lock(root, demo=True).native_attachment)
                with patch.dict(os.environ, DECKLAB_REGISTRY_OWNER='python'):
                    self.assertFalse(station_lock(root).native_attachment)
                installation.write_text('null', encoding='utf-8')
                with self.assertRaisesRegex(RuntimeError, 'installation metadata'):
                    station_lock(root)

    def test_go_package_with_missing_gateway_fails_before_opening_a_python_registry(self):
        from decklab_core.collector_runtime import station_lock, station_registry

        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            (root / 'installation.json').write_text('{"registry_owner_default":"go"}', encoding='utf-8')
            with patch.dict(os.environ, clear=True), \
                    patch('decklab_core.collector_runtime.installation_root', return_value=root), \
                    patch('decklab_core.native_binary.bundled_gateway', return_value=None), station_lock(root) as guard:
                with self.assertRaisesRegex(RuntimeError, 'requires the installed native gateway'):
                    with station_registry(guard):
                        self.fail('Go package continued with a missing gateway')
            self.assertFalse((root / 'registry.sqlite3').exists())


@unittest.skipUnless(NATIVE_GATEWAY, 'set the native gateway under test')
class NativeRegistryOwnerTests(unittest.TestCase):
    def setUp(self):
        scratch = tempfile.TemporaryDirectory(prefix='decklab-native-owner-')
        self.addCleanup(scratch.cleanup)
        self.base = Path(scratch.name) / 'station'
        self.native = Path(NATIVE_GATEWAY).resolve(strict=True)
        self.env = {key: value for key, value in os.environ.items() if not key.startswith(('DECKLAB_', 'SERIALD_'))}
        self.env['DECKLAB_BASE'] = str(self.base)

    @unittest.skipUnless(sys.platform in ('linux', 'win32'), 'guarded registry requires Linux or Windows')
    def test_usb_route_is_selected_by_the_native_registry(self):
        from decklab_core.collector_runtime import station_lock, station_registry
        from decklab_core.native_usb_download import known_port
        from decklab_core.tasks import TaskError, TaskManager
        with patch.dict(os.environ, dict(self.env, DECKLAB_REGISTRY_OWNER='go'), clear=True), \
                station_lock(self.base) as guard, station_registry(guard, gateway=self.native) as (_, owner):
            self.assertIs(owner.ready['download_ports'], True)
            manager = SimpleNamespace(tasks=TaskManager(None, registry_owner=owner), hardware=None)
            with patch('decklab_core.flash_tasks._discovery') as discovery:
                discovery.return_value.refresh.return_value = {'available': True, 'targets': []}
                with self.assertRaises(TaskError) as caught:
                    known_port(manager, 'EXAMPLE-SERIAL')
            self.assertEqual(caught.exception.code, 'usb-download-no-known-port')
            self.assertTrue(owner.available())

    @unittest.skipUnless(sys.platform in ('linux', 'win32'), 'guarded registry requires Linux or Windows')
    def test_slot_refusal_names_the_original_failed_task_still_holding_recovery(self):
        from decklab_core.board_ownership import ownership_for
        from decklab_core.collector_runtime import station_lock, station_registry
        from decklab_core.native_slot_control import EchoConsole, start_download, TASK_KIND
        from decklab_core.tasks import TaskError, TaskManager

        slot = dict(slot_digest='a' * 64, controller='Fixture', slot_number=2)
        control = dict(provider='home-assistant', controller='Fixture', slot=2, observation='not-checked')
        with patch.dict(os.environ, dict(self.env, DECKLAB_REGISTRY_OWNER='go'), clear=True), \
                station_lock(self.base) as guard, station_registry(guard, gateway=self.native) as (_, owner):
            manager = SimpleNamespace(tasks=TaskManager(None, registry_owner=owner))
            ownership_for(manager)
            task_id, _ = owner.accept_board(kind=TASK_KIND, actor='web', client_id='owner-client', serial='',
                                            connection_id='b' * 24, request_id='first-slot-request',
                                            input_digest='c' * 64, slot_control=slot, active=0, limit=4)
            self.assertTrue(owner.transition('claim', task_id, '', tracks_outcome=True))
            self.assertTrue(owner.board_state(task_id, 'update', control=True, result={'control': control}))
            self.assertTrue(owner.board_state(task_id, 'issue', control=True))
            self.assertTrue(owner.board_state(task_id, 'fail', control=True, entered=True))
            original = owner.query(actor='web', task_id=task_id)['task']
            self.assertEqual((original['state'], original['outcome']), ('failed', 'unknown'))
            self.assertIs(original['result']['cleanup_confirmed'], False)

            # Only the admission and journal run. No controller or USB device is used.
            send = Mock()
            with patch('decklab_core.flash_tasks._discovery', return_value=Mock(argv=('fixture',))), \
                    patch('decklab_core.native_slot_control.executor_capabilities', return_value={'eeprom_identity'}), \
                    self.assertRaises(TaskError) as blocked:
                start_download(EchoConsole(manager), dict(slot, any_uart=True), 'owner-client', 'new-slot-request',
                               'd' * 64, Mock(), send, Mock(), connection='e' * 24)
            self.assertEqual(blocked.exception.status, 423)
            self.assertEqual(getattr(blocked.exception, 'blocking_task_id', None), task_id)
            self.assertTrue(str(blocked.exception).endswith(f'（阻塞任务：{task_id}）'))
            self.assertEqual(owner.query(actor='web', task_id=task_id)['task'], original)
            send.assert_not_called()

    @unittest.skipUnless(sys.platform in ('linux', 'win32'), 'guarded registry requires Linux or Windows')
    def test_shell_case_cleanup_through_the_native_owner(self):
        from decklab_core.board_cases import delete_case, library, save_case
        from decklab_core.collector_runtime import station_lock, station_registry
        from decklab_core.tasks import TaskError

        with patch.dict(os.environ, dict(self.env, DECKLAB_REGISTRY_OWNER='go'), clear=True):
            with station_lock(self.base) as guard, station_registry(guard, gateway=self.native) as (store, owner):
                owner.claim_task_runtime()
                draft = {'name': 'Temporary CI check', 'script': 'true', 'timeout': 5}
                first = save_case(store, draft, registry_owner=owner)
                case_id = first['id']
                current = save_case(store, dict(draft, id=case_id, revision=1), registry_owner=owner)
                deletion = {'action': 'delete', 'id': case_id, 'revision': current['revision']}
                with self.assertRaises(TaskError) as stale:
                    delete_case(store, dict(deletion, revision=1), registry_owner=owner)
                self.assertEqual(stale.exception.status, 409)
                self.assertEqual(delete_case(store, deletion, registry_owner=owner), {'id': case_id, 'revision': 2})
                self.assertNotIn(case_id, {item['id'] for item in library(store, registry_owner=owner)['cases']})

    @contextmanager
    def native_owner(self, expected):
        with subprocess.Popen([str(self.native), 'station-registry-owner', str(self.base)],
                              stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.PIPE,
                              env=self.env) as process:
            delivery = Queue()
            reader = threading.Thread(target=lambda: delivery.put(process.stdout.readline(512)), daemon=True)
            reader.start()
            try:
                reply = json.loads(delivery.get(timeout=5))
                reader.join(2)
                self.assertEqual(reply, {'version': 1, 'status': expected})
                yield process
            finally:
                process.stdin.close()
                try:
                    process.wait(timeout=5)
                except subprocess.TimeoutExpired:
                    process.kill()
                    process.wait()
                    self.fail('native owner kept running after stdin closed')
                reader.join(2)

    def test_python_owner_fences_native_and_go_owner_fences_old_python(self):
        python = CollectorLock(self.base)
        with python:
            inode = python.path.stat().st_ino
            with self.native_owner('busy') as refused:
                self.assertEqual(refused.wait(timeout=5), 0)
        with self.native_owner('acquired') as owner:
            self.assertIsNone(owner.poll())
            with self.assertRaisesRegex(RuntimeError, 'another collector'):
                with python:
                    self.fail('Python bypassed native registry ownership')
            with self.native_owner('busy') as refused:
                self.assertEqual(refused.wait(timeout=5), 0)
        self.assertEqual(owner.returncode, 0)
        with python:
            self.assertEqual(python.path.stat().st_ino, inode)

    def test_native_empty_directory_and_process_death_allow_python_takeover(self):
        self.assertFalse(self.base.exists())
        with self.native_owner('acquired') as owner:
            python = CollectorLock(self.base)
            inode = python.path.stat().st_ino
            if os.name == 'nt':
                self.assertEqual(python.path.stat().st_size, 1)
            with self.assertRaisesRegex(RuntimeError, 'another collector'):
                with python:
                    self.fail('Python bypassed native registry ownership')
            owner.kill()
            self.assertNotEqual(owner.wait(timeout=5), 0)
        deadline = time.monotonic() + 3
        while True:
            try:
                with python:
                    self.assertEqual(python.path.stat().st_ino, inode)
                    self.assertFalse((self.base / 'registry.sqlite3').exists())
                    return
            except RuntimeError:
                if time.monotonic() >= deadline:
                    raise
                time.sleep(.05)

    def test_existing_admin_apply_is_fenced_until_go_release(self):
        store = Store(self.base / 'registry.sqlite3')
        self.addCleanup(store.close)
        serial = 'FIXTURE-BOARD'
        store.bind({'serial': serial}, '', '', 'fixture')
        store.mark_conflict(serial)
        args = [sys.executable, '-B', '-m', 'decklab_core.admin', '--base', str(self.base),
                'resolve-conflict', '--serial', serial, '--reason', 'Verified original archive ownership', '--apply']
        with self.native_owner('acquired'):
            refused = subprocess.run(args, cwd=APP, env=self.env, capture_output=True, text=True, timeout=5)
            self.assertEqual(refused.returncode, 2)
            self.assertIn('another collector', refused.stderr)
            self.assertTrue(store.has_conflict(serial))
            self.assertEqual(store.events(serial), [])
        finished = subprocess.run(args, cwd=APP, env=self.env, capture_output=True, text=True, timeout=5, check=True)
        self.assertTrue(json.loads(finished.stdout)['resolved'])
        self.assertFalse(store.has_conflict(serial))
        self.assertEqual(store.events(serial)[0]['action'], 'identity-conflict-resolved')

    def test_existing_empty_lock_is_reused(self):
        path = CollectorLock(self.base).path
        self.base.mkdir()
        path.touch()
        inode = path.stat().st_ino
        with self.native_owner('acquired'):
            with self.assertRaisesRegex(RuntimeError, 'another collector'):
                with CollectorLock(self.base):
                    self.fail('Python bypassed migrated registry ownership')
        self.assertEqual(path.stat().st_ino, inode)
        if os.name == 'nt':
            self.assertEqual(path.read_bytes(), b'0')

    @unittest.skipUnless(sys.platform in ('linux', 'win32'), 'guarded registry requires Linux or Windows')
    def test_production_uses_original_database_without_a_fixture_marker(self):
        from contextlib import closing
        from decklab_core.collector_runtime import station_lock, station_registry
        from decklab_core.native_board_catalogue import NativeBoardCatalogue
        from decklab_core.native_registry_owner import production_registry_identity
        from decklab_core.tasks import TaskStore

        serial = 'FIXTURE-STATION'
        path = self.base / 'registry.sqlite3'
        with closing(Store(path)) as old:
            old.bind({'serial': serial}, '', '', 'before')
            old.open_session('ssh' + 'c' * 24, serial, 'web', 'Old connection', '192.0.2.22')
        original = production_registry_identity(path)
        self.assertFalse((self.base / '.task-request-hmac.key').exists())
        (self.base / 'installation.json').write_text('{"registry_owner_default":"go"}', encoding='utf-8')
        with patch.dict(os.environ, self.env, clear=True), \
                patch('decklab_core.collector_runtime.installation_root', return_value=self.base), \
                patch('decklab_core.native_binary.bundled_gateway', return_value=self.native):
            with station_lock(self.base) as guard, station_registry(guard) as (store, owner):
                self.assertIsNone(store)
                self.assertEqual(owner.ready['status'], 'ready')
                self.assertTrue(owner.available())
                self.assertEqual(owner.registry_identity, original)
                self.assertFalse((self.base / '.single-writer.fixture').exists())
                with self.assertRaises(RuntimeError):
                    with CollectorLock(self.base):
                        self.fail('a second collector acquired the registry')
                owner.claim_task_runtime()
                from decklab_core.native_desktop_tasks import NativeDesktopTaskStore
                digest = NativeDesktopTaskStore(owner).request_digest({'command': 'id'})
                self.assertEqual(NativeBoardCatalogue(owner).rename(serial, 'after')['label'], 'after')
        self.assertTrue(owner._closed)
        self.assertEqual(production_registry_identity(path), original)
        with closing(Store(path)) as old:
            self.assertEqual(old.get(serial)['label'], 'after')
            self.assertEqual(old.sessions(serial)[0]['status'], 'interrupted')
            self.assertEqual(TaskStore(old).request_digest({'command': 'id'}), digest)

    @unittest.skipUnless(sys.platform in ('linux', 'win32'), 'guarded registry requires Linux or Windows')
    def test_production_worker_reports_framing_failure_without_request_data(self):
        from decklab_core.collector_runtime import station_lock, station_registry
        from decklab_core.tasks import RegistryUnavailable

        with patch.dict(os.environ, dict(self.env, DECKLAB_REGISTRY_OWNER='go'), clear=True):
            with station_lock(self.base) as guard, station_registry(guard, gateway=self.native) as (_, owner):
                owner.claim_task_runtime()
                with self.assertRaises(RegistryUnavailable):
                    owner._call('board-directory', {'BadField': 'private-request-value'})
                self.assertEqual(owner.loss_reason(), 'reply-pipe-closed (worker exit 65, invalid-request-frame)')

    @unittest.skipUnless(sys.platform in ('linux', 'win32'), 'guarded registry requires Linux or Windows')
    def test_delayed_activation_after_eight_seconds(self):
        from decklab_core.collector_runtime import station_lock, station_registry
        from decklab_core.native_registry_owner import NativeRegistryOwner
        dispatch = NativeRegistryOwner._dispatch

        def delayed(owner, request, deadline):
            if request['operation'] == 'activate':
                time.sleep(8.25)
            return dispatch(owner, request, deadline)

        with patch.dict(os.environ, dict(self.env, DECKLAB_REGISTRY_OWNER='go'), clear=True), \
                patch.object(NativeRegistryOwner, '_dispatch', delayed), station_lock(self.base) as guard, \
                station_registry(guard, gateway=self.native) as (_, owner):
            self.assertEqual(owner.ready['status'], 'ready')
            self.assertTrue(owner.available())

    @unittest.skipUnless(sys.platform in ('linux', 'win32'), 'guarded registry requires Linux or Windows')
    def test_production_owner_advertises_usb_link_binding(self):
        # The collector sends live_console_ids and port_alias in the probe
        # finish only to an owner whose strict decoder accepts them.
        from decklab_core.collector_runtime import station_lock, station_registry
        from decklab_core.native_flash_probe import _binds_probe_echo

        with patch.dict(os.environ, dict(self.env, DECKLAB_REGISTRY_OWNER='go'), clear=True):
            with station_lock(self.base) as guard, station_registry(guard, gateway=self.native) as (_, owner):
                self.assertIs(owner.ready.get('probe_link_binding'), True)
                self.assertTrue(_binds_probe_echo(owner))
                # Slot identification without a preselected UART relies on the
                # same owner; it advertises that separately.
                self.assertIs(owner.ready.get('slot_any_uart'), True)

    @unittest.skipUnless(sys.platform in ('linux', 'win32'), 'guarded registry requires Linux or Windows')
    def test_production_indexes_existing_retirements_during_startup(self):
        from contextlib import closing
        from decklab_core.collector_runtime import station_lock, station_registry
        from decklab_core.tasks import TaskError

        serial, active, retired = 'FIXTURE-RETIRED', 'a' * 24, 'b' * 24
        index = "SELECT 1 FROM sqlite_master WHERE type='index' AND name='retired_serial_attachment'"
        for per_board_audit in ('0', '1'):
            path = self.base / per_board_audit / 'registry.sqlite3'
            env = dict(self.env, DECKLAB_REGISTRY_OWNER='go', DECKLAB_TERMINAL_AUDIT_PER_BOARD=per_board_audit)
            with self.subTest(per_board_audit=per_board_audit), patch.dict(os.environ, env, clear=True):
                with closing(Store(path)) as old:
                    old.bind({'serial': serial}, '', '', 'Fixture')
                    with old.db:
                        old.db.executemany('INSERT INTO connection_identities VALUES(?,?,1)',
                                           ((active, serial), (retired, serial)))
                        old.db.execute("INSERT INTO events(serial,ts,actor,action,detail) "
                                       "VALUES(?,1,'web','serial-attachment-retired',?)", (serial, retired))
                    self.assertIsNone(old.db.execute(index).fetchone())

                for _ in range(2):
                    with station_lock(path.parent) as guard, station_registry(guard, gateway=self.native) as (_, owner):
                        owner.claim_task_runtime()
                        target = dict(actor='web', serial=serial, client_id='fixture', uart_path='usb-fixture')
                        owner.board_lease('serial-write-access', connection_id=active, **target)
                        with self.assertRaises(TaskError) as denied:
                            owner.board_lease('serial-write-access', connection_id=retired, **target)
                        self.assertEqual(denied.exception.status, 409)
                    with closing(Store(path)) as old:
                        self.assertIsNotNone(old.db.execute(index).fetchone())
                        events = old.db.execute("SELECT detail FROM events WHERE action='serial-attachment-retired'")
                        self.assertEqual([row['detail'] for row in events], [retired])

    @unittest.skipUnless(sys.platform == 'linux', 'guarded symlink case uses Linux')
    def test_production_rejects_a_registry_symlink_before_initialization(self):
        from contextlib import closing
        from decklab_core.collector_runtime import station_lock, station_registry

        self.base.mkdir()
        outside = self.base.parent / 'another.sqlite3'
        with closing(Store(outside)) as old:
            old.bind({'serial': 'FIXTURE-OTHER'}, '', '', 'other')
        (self.base / 'registry.sqlite3').symlink_to(outside)
        original = outside.read_bytes()
        with patch.dict(os.environ, DECKLAB_REGISTRY_OWNER='go'), \
                patch('decklab_core.native_binary.bundled_gateway', return_value=self.native), \
                station_lock(self.base) as guard:
            with self.assertRaisesRegex(RuntimeError, 'regular local file'):
                with station_registry(guard):
                    self.fail('a symlink became the Go registry')
        self.assertEqual(outside.read_bytes(), original)

    @unittest.skipUnless(sys.platform in ('linux', 'win32'), 'guarded registry requires Linux or Windows')
    def test_production_desktop_quick_open_keeps_owner_session_and_attachment_scope(self):
        from decklab_core.collector_runtime import station_lock, station_registry
        from decklab_core.desktop import DesktopBook, DesktopSessions
        from decklab_core.web_settings import WebSettings
        from test_connection_access import api_request
        from test_desktop import Screen
        from test_flash_discovery_integration import automatic_flashing

        @contextmanager
        def open_registry(base):
            with station_lock(base) as guard, station_registry(guard) as registry:
                yield registry

        serial = 'FIXTURE-DESKTOP'
        with patch.dict(os.environ, {**self.env, 'DECKLAB_REGISTRY_OWNER': 'go'}, clear=True), \
                patch('decklab_core.native_binary.bundled_gateway', return_value=self.native), \
                automatic_flashing([(serial, 'graphics')], open_registry=open_registry) as f:
            self.assertTrue(f.manager.tasks.registry_owner.supports_desktop)
            self.assertIsNone(f.manager.store)
            device = f.manager.all_devices()[0]
            device.present = True
            device.board.attach(device)
            device.probe_info = {'ips': ['eth0 192.0.2.23/24']}
            settings = WebSettings(self.base / 'web-settings.json', {'DECKLAB_BASE': str(self.base)})
            desktop = f.manager.desktop = DesktopSessions(f.manager, provider_factory=lambda _: Screen(),
                                                           book=DesktopBook(), settings=settings)
            body = dict(key=device.key, serial=serial, connection_id=device.connection_id, client_id='fixture-web')
            agent_token, _ = f.grants.issue('device', serial=serial)
            secret = 'fixture-' + os.urandom(16).hex()
            response = dict(stage='initial', username='fixture-rdp', password=secret,
                            pin='a' * 64, port=3390, queries=['show-seat', 'grdctl', secret])
            reply = SimpleNamespace(stdout=json.dumps(response), returncode=0)
            open_route, stage_route = '/api/desktop/quick-open', '/api/desktop/login-stage'
            with patch('decklab_core.platform_tools.adb_executable', return_value='fixture-adb'), \
                    patch('decklab_core.board_cases.find_transport',
                          return_value=('2-3.2', '5', {'boot_id': 'fixture-boot'})), \
                    patch('decklab_core.board_cases.adb_command', return_value=reply) as adb:
                self.assertEqual(api_request(f.url, open_route, agent_token, body)[0], 403)
                self.assertEqual(api_request(f.url, open_route, f.token, dict(body, serial='FIXTURE-OTHER'))[0], 404)
                self.assertEqual(api_request(f.url, open_route, f.token, dict(body, connection_id='stale'))[0], 404)
                adb.assert_not_called()
                status, opened = api_request(f.url, open_route, f.token, body)
                self.assertEqual(status, 200, opened)
                self.assertEqual(opened['session']['login_stage'], 'initial')
                self.assertEqual(opened['session']['serial'], serial)
                self.assertNotIn(serial, desktop.book.boards)

                session = dict(body, sid=opened['session']['id'])
                self.assertEqual(api_request(f.url, stage_route, agent_token, session)[0], 403)
                self.assertEqual(api_request(f.url, stage_route, f.token, dict(session, client_id='other'))[0], 403)
                reply.stdout = json.dumps(dict(response, stage='login'))
                self.assertEqual(api_request(f.url, stage_route, f.token, session),
                                 (200, {'key': device.key, 'login_stage': 'login'}))
                device.connection_id = 'new-generation'
                self.assertEqual(api_request(f.url, stage_route, f.token, session)[0], 404)
                status, rejected = api_request(f.url, stage_route, f.token,
                                               dict(session, connection_id=device.connection_id))
                self.assertEqual(status, 409, rejected)
                self.assertEqual(adb.call_count, 2)

            status, history = api_request(f.url, '/api/activity', f.token, query={'key': device.key})
            self.assertEqual(status, 200, history)
            self.assertEqual([row['actor'] for row in history['events'] if row['action'] == 'desktop-adb'], ['web', 'web'])
            self.assertTrue(any(row['action'] == 'desktop-connection' and row['detail'].startswith('使用 USB 检查获得的桌面入口')
                                for row in history['events']))
            self.assertNotIn(secret, json.dumps((opened, history)))

    @unittest.skipUnless(sys.platform in ('linux', 'win32'), 'guarded registry requires Linux or Windows')
    def test_production_visual_broker_can_open_observe_input_and_close_its_reserved_desktop(self):
        from http.client import HTTPConnection

        from decklab_core.agent_grants import attach_agent_grants
        from decklab_core.collector_runtime import station_lock, station_registry
        from decklab_core.desktop import DesktopBook, DesktopSessions
        from decklab_core.device_agent import AgentError, DesktopTurn
        from decklab_core.visual_suites import collector_lease
        from test_connection_access import api_request
        from test_desktop import Screen
        from test_flash_discovery_integration import automatic_flashing

        @contextmanager
        def open_registry(base):
            with station_lock(base) as guard, station_registry(guard) as registry:
                yield registry

        serial = 'FIXTURE-RESERVED-DESKTOP'
        with patch.dict(os.environ, {**self.env, 'DECKLAB_REGISTRY_OWNER': 'go'}, clear=True), \
                patch('decklab_core.native_binary.bundled_gateway', return_value=self.native), \
                automatic_flashing([(serial, 'reserved-graphics')], open_registry=open_registry) as f, \
                tempfile.TemporaryFile() as port:
            self.assertTrue(f.manager.tasks.registry_owner.supports_desktop)
            self.assertIsNone(f.manager.store)
            device = f.manager.all_devices()[0]
            device.present = True
            device.board.attach(device)
            f.manager.board_registry.attach_connection(serial, device.connection_id)
            board = dict(key=device.key, serial=serial, connection_id=device.connection_id)
            settings = {'provider': 'helper', 'argv': [sys.executable], 'allow_agent': True,
                        'display': 'fixture-screen', 'display_kind': 'virtual'}
            screen = Screen()
            desktop = f.manager.desktop = DesktopSessions(f.manager, DesktopBook({'boards': {serial: settings}}),
                                                           provider_factory=lambda _: screen)
            attach_agent_grants(f.manager, f.grants)
            token, grant = f.grants.issue('device', serial=serial)

            def connect(timeout):
                return HTTPConnection(*f.control.RequestHandlerClass.collector_socket, timeout=timeout)

            with patch.object(device, 'fd', port.fileno()):
                claimed = collector_lease(connect, 'claim', board, grant)
                proof = claimed['execution_lease']
                tools = SimpleNamespace(key=device.key, connection_id=device.connection_id, connect=connect)
                turn = DesktopTurn(tools, 'interact', None, None, grant=grant, execution_lease=proof)
                for action in ('open', 'frame', 'input', 'close'):
                    for credential in (f.token, token):
                        status, _ = api_request(f.url, '/api/desktop/reserved-' + action, credential, board)
                        self.assertEqual(status, 404)
                stale = DesktopTurn(tools, 'interact', None, None, grant=grant,
                                    execution_lease=dict(proof, token='z' * 43))
                with self.assertRaises(AgentError) as rejected:
                    stale.open_reserved()
                self.assertEqual(rejected.exception.status, 423)
                self.assertFalse(desktop.sessions)

                turn.open_reserved()
                captured = turn.capture()
                self.assertEqual((captured['frame']['width'], captured['frame']['height']), (20, 12))
                move = {'frame_id': captured['frame']['id'], 'x': 2, 'y': 3}
                receipt = turn.input('click_desktop', move)
                self.assertEqual((receipt['state'], receipt['outcome']), ('completed', 'acknowledged'), receipt)
                input_data = dict(move, action='click', button='left')
                request = dict(input_data, sid=turn.session_id, request_id=receipt['request_id'])
                repeated = turn.request('/api/desktop/input', request, write=True)['task']
                self.assertEqual(repeated['id'], receipt['id'])
                self.assertEqual(screen.inputs, [{key: value for key, value in input_data.items() if key != 'frame_id'}])
                status, history = api_request(f.url, '/api/task', token, query={'id': receipt['id']})
                self.assertEqual(status, 200, history)
                self.assertEqual(history['task']['result']['session_id'], turn.session_id)
                self.assertEqual(history['task']['targets'][0]['connection_id'], board['connection_id'])

                _, other_grant = f.grants.issue('device', serial=serial)
                other_turn = DesktopTurn(tools, 'interact', None, None, grant=other_grant, execution_lease=proof)
                other_turn.session_id = turn.session_id
                self.assertTrue(other_turn.close())
                self.assertFalse(screen.closed, 'idempotent cleanup must ignore another actor’s session')

                with patch.object(device, 'present', False), patch.object(device, 'connection_id', 'different-attachment'):
                    with self.assertRaises(AgentError) as gone:
                        turn.capture()
                    self.assertEqual(gone.exception.status, 404)
                    self.assertTrue(turn.close())
                    self.assertTrue(turn.close(), 'closing the already removed reserved session is safe')
                self.assertTrue(screen.closed)
                self.assertFalse(desktop.sessions)
                self.assertTrue(collector_lease(connect, 'release', board, grant, proof)['ok'])

    @unittest.skipUnless(sys.platform in ('linux', 'win32'), 'guarded registry requires Linux or Windows')
    def test_production_desktop_settings_keep_owner_scope_and_reopen_with_saved_target(self):
        from urllib.parse import urlsplit

        from decklab_core.agent_grants import attach_agent_grants
        from decklab_core.collector_runtime import station_lock, station_registry
        from decklab_core.desktop import DesktopBook, DesktopSessions
        from decklab_core.desktop_setup import PORTS
        from decklab_core.web_settings import WebSettings
        from test_connection_access import api_request
        from test_desktop import Screen
        from test_flash_discovery_integration import automatic_flashing

        @contextmanager
        def open_registry(base):
            with station_lock(base) as guard, station_registry(guard) as registry:
                yield registry

        serial, other_serial = 'FIXTURE-DESKTOP-SETUP', 'FIXTURE-OTHER-DESKTOP'
        host, known, password = 'desktop.example.test', '192.0.2.25', 'fixture-desktop-password'
        other = {'provider': 'vnc', 'secret_url': 'vnc+plain://:@other.example.test:5900',
                 'display': 'other', 'display_kind': 'virtual'}
        with patch.dict(os.environ, {**self.env, 'DECKLAB_REGISTRY_OWNER': 'go'}, clear=True), \
                patch('decklab_core.native_binary.bundled_gateway', return_value=self.native), \
                automatic_flashing([(serial, 'setup-board'), (other_serial, 'other-board')],
                                   open_registry=open_registry) as f, tempfile.TemporaryDirectory() as directory:
            self.assertTrue(f.manager.tasks.registry_owner.supports_desktop)
            self.assertIsNone(f.manager.store)
            devices = {board.serial: board for board in f.manager.all_devices()}
            device = devices[serial]
            device.present = True
            device.board.attach(device)
            f.manager.board_registry.attach_connection(serial, device.connection_id)
            device.probe_info = dict(device.probe_info, ips=[f'eth0 {known}/24'])
            scope = {'key': device.key, 'serial': serial, 'client_id': 'browser-one'}
            manual = dict(scope, host=host, port=5905, provider='vnc')
            allowed = (host, 5905, 'vnc')
            path = Path(directory) / 'web-settings.json'
            settings = WebSettings(path, {'DECKLAB_BASE': directory})
            document = {'boards': {other_serial: other}}
            settings.save({'version': 1, 'documents': {'desktop': document}}, settings.snapshot()['revision'])
            screens = [Screen(), Screen()]
            provider = Mock(side_effect=screens)
            f.manager.desktop = DesktopSessions(f.manager, DesktopBook(document),
                                                provider_factory=provider, settings=settings)
            attach_agent_grants(f.manager, f.grants)
            agent_token, _ = f.grants.issue('device', serial=serial)
            connection_token, _ = f.grants.issue('connection', key=device.key, connection_id=device.connection_id)
            status, share = api_request(f.url, '/api/share-link', f.token, {})
            self.assertEqual(status, 200, share)
            browser_token = share['path'].rsplit('/', 1)[1]
            browser_cookie = {'Authorization': '', 'Cookie': 'decklab_share=' + browser_token}
            public_setup = '/api/desktop/sessions'
            discover, configure = '/api/desktop/discover', '/api/desktop/configure'

            def read(route, query):
                return api_request(f.url, route, f.token, query=query)

            def post(route, payload):
                return api_request(f.url, route, f.token, payload)

            status, initial = read(public_setup, scope)
            self.assertEqual(status, 200, initial)
            revision = initial['setup']['revision']
            change = dict(manual, revision=revision, password=password, allow_agent=False)
            original = path.read_bytes()
            with patch('decklab_core.desktop_setup.probe', return_value=dict(
                    host=host, port=5905, provider='vnc')) as network:
                status, found = post(discover, manual)
                self.assertEqual(status, 200, found)
                network.assert_called_once_with(*allowed)
                self.assertEqual(path.read_bytes(), original)
                network.reset_mock()
                for route, payload in ((discover, manual), (configure, change)):
                    self.assertEqual(api_request(f.url, route, '', payload, headers={'Authorization': ''})[0], 401)
                    for credential, headers in ((browser_token, {}), ('', browser_cookie), (agent_token, {})):
                        with self.subTest(route=route, access='cookie' if headers else 'bearer'):
                            self.assertEqual(api_request(f.url, route, credential, payload, headers=headers)[0], 403)
                self.assertEqual(post(discover, dict(manual, host='https://desktop.example.test'))[0], 400)
                network.assert_not_called()
                self.assertEqual(path.read_bytes(), original)

                with patch.object(f.control.RequestHandlerClass, 'trust_loopback', True):
                    self.assertEqual(api_request(f.url, discover, '', manual, headers={'Authorization': ''})[0], 401)
                authenticated = post(discover, manual)
                self.assertEqual(authenticated[0], 200, authenticated[1])
                network.assert_called_once_with(*allowed)
                candidate = authenticated[1]['candidates'][0]['id']
                self.assertEqual(post(configure, dict(change, candidate_id=candidate, port=5906))[0], 409)
                with patch.object(device, 'connection_id', 'replacement-connection'):
                    self.assertEqual(post(configure, dict(change, candidate_id=candidate))[0], 409)
                self.assertEqual(path.read_bytes(), original)
                status, saved = post(configure, dict(change, candidate_id=candidate))
                self.assertEqual(status, 200, saved)

            with patch('decklab_core.desktop_setup.probe', return_value=None) as automatic:
                other_scope = dict(scope, key=devices[other_serial].key, serial=other_serial)
                self.assertEqual(api_request(f.url, discover, agent_token, other_scope)[0], 404)
                self.assertEqual(api_request(f.url, discover, connection_token, scope)[0], 403)
                automatic.assert_not_called()
                status, observed = api_request(f.url, discover, agent_token, scope)
                self.assertEqual(status, 200, observed)
                self.assertEqual(observed['hosts'], [known])
                self.assertCountEqual([call.args for call in automatic.call_args_list],
                                      [(known, port, protocol) for protocol, port in PORTS])
                status, observed = api_request(f.url, discover, '', scope, headers=browser_cookie)
                self.assertEqual(status, 200, observed)
                self.assertEqual(observed['hosts'], [known])

            status, listed = read(public_setup, scope)
            self.assertEqual(status, 200, listed)
            current_revision = listed['setup']['revision']
            self.assertNotEqual(current_revision, revision)
            self.assertEqual(listed['setup'], saved['setup'])
            self.assertTrue(listed['setup']['connection']['password_saved'])
            self.assertNotIn(password, json.dumps((saved, listed)))
            self.assertNotIn('secret_url', json.dumps((saved, listed)))

            open_route, close_route = '/api/desktop/open', '/api/desktop/close'
            status, opened = post(open_route, scope)
            self.assertEqual(status, 200, opened)
            session = dict(scope, sid=opened['session']['id'])
            status, captured = read('/api/desktop/frame', session)
            self.assertEqual(status, 200, captured)
            self.assertEqual((captured['frame']['width'], captured['frame']['height']), (20, 12))
            saved_bytes = path.read_bytes()
            updated = dict(change, revision=current_revision, port=5906)
            self.assertEqual(post(configure, dict(updated, client_id='browser-two'))[0], 423)
            self.assertEqual(post(close_route, dict(session, client_id='browser-two'))[0], 403)
            self.assertEqual(path.read_bytes(), saved_bytes)
            self.assertFalse(screens[0].closed)
            self.assertEqual(post(close_route, session)[0], 200)
            self.assertTrue(screens[0].closed)
            self.assertEqual(post(configure, dict(updated, revision=revision))[0], 409)
            self.assertEqual(path.read_bytes(), saved_bytes)
            self.assertEqual(post(configure, updated)[0], 200)
            status, reopened = post(open_route, scope)
            self.assertEqual(status, 200, reopened)
            self.assertNotEqual(reopened['session']['id'], session['sid'])
            self.assertEqual([urlsplit(call.args[0]['secret_url']).port for call in provider.call_args_list],
                             [5905, 5906])
            self.assertEqual(settings.read()['documents']['desktop']['boards'][other_serial], other)
            self.assertEqual(post(close_route, dict(scope, sid=reopened['session']['id']))[0], 200)

    @unittest.skipUnless(sys.platform in ('linux', 'win32'), 'guarded registry requires Linux or Windows')
    def test_prepared_worker_does_not_recover_before_parent_accepts(self):
        from contextlib import closing
        from decklab_core.collector_runtime import station_lock, station_registry
        from decklab_core.native_registry_owner import NativeRegistryOwner
        from decklab_core.tasks import RegistryUnavailable

        serial = 'FIXTURE-PREPARED'
        path = self.base / 'registry.sqlite3'
        with closing(Store(path)) as old:
            old.bind({'serial': serial}, '', '', 'before')
            old.open_session('ssh' + 'a' * 24, serial, 'web', 'Open session', '192.0.2.23')
        checked = []
        validate = NativeRegistryOwner._valid_attachment

        def refuse(owner, reply, version, epoch, status):
            checked.append((status, validate(owner, reply, version, epoch, status)))
            return False

        with patch.dict(os.environ, DECKLAB_REGISTRY_OWNER='go'), \
                patch('decklab_core.native_binary.bundled_gateway', return_value=self.native), \
                patch.object(NativeRegistryOwner, '_valid_attachment', refuse), station_lock(self.base) as guard:
            with self.assertRaises(RegistryUnavailable):
                with station_registry(guard):
                    self.fail('a rejected registry prepare entered the serving phase')
        self.assertEqual(checked, [('prepared', True)])
        with closing(Store(path)) as old:
            self.assertIsNone(old.sessions(serial)[0]['ended'])

    @unittest.skipUnless(sys.platform in ('linux', 'win32'), 'guarded registry requires Linux or Windows')
    def test_browser_board_claim_does_not_rebind_during_uart_reconnection(self):
        from decklab_core.agent_grants import attach_agent_grants
        from decklab_core.board_maintenance import check_local_attachment
        from decklab_core.collector_runtime import station_lock, station_registry
        from test_connection_access import api_request
        from test_flash_discovery_integration import automatic_flashing

        @contextmanager
        def open_registry(base):
            with station_lock(base) as guard, station_registry(guard, gateway=self.native) as registry:
                yield registry

        serial = 'FIXTURE-LEASE-BINDING'
        for scoped in (False, True):
            with self.subTest(scoped=scoped), \
                    patch.dict(os.environ, {**self.env, 'DECKLAB_REGISTRY_OWNER': 'go'}, clear=True), \
                    automatic_flashing([(serial, 'lease-binding')], open_registry=open_registry) as fixture:
                device = fixture.manager.all_devices()[0]
                catalogue = fixture.manager.board_registry
                device.present = True
                device.board.attach(device)
                catalogue.attach_connection(serial, device.connection_id)
                attach_agent_grants(fixture.manager, fixture.grants)
                credential = fixture.grants.issue('device', serial=serial)[0] if scoped else fixture.token
                selected = {'key': device.key, 'serial': serial, 'connection_id': device.connection_id}
                requested = {**selected, 'scope': 'board'}

                def reconnect(manager, board_serial, actor, client):
                    check_local_attachment(manager, board_serial, actor, client)
                    device.connection_id = 'b' * 24
                    catalogue.attach_connection(serial, device.connection_id)

                with patch('decklab_core.native_board_tasks.check_local_attachment', side_effect=reconnect):
                    code, reply = api_request(fixture.url, '/api/input-claim', credential, requested)
                self.assertEqual((code, reply.get('code')), (409, 'stale-lease'),
                                 'stale binding must not mint a board lease')
                current = dict(selected, connection_id=device.connection_id)
                code, state = api_request(fixture.url, '/api/input-owner', credential, query=current)
                self.assertEqual((code, state['input_owner']), (200, None))
                # Old clients may omit the generation and start with the currently resolved board.
                requested.pop('connection_id')
                code, fresh = api_request(fixture.url, '/api/input-claim', credential, requested)
                self.assertEqual(code, 200)
                released = dict(current, scope='board', execution_lease=fresh['execution_lease'])
                self.assertEqual(api_request(fixture.url, '/api/input-release', credential, released)[0], 200)

    @unittest.skipUnless(sys.platform in ('linux', 'win32'), 'guarded registry requires Linux or Windows')
    def test_file_transfer_rechecks_the_original_lease_after_python_authorization(self):
        from decklab_core.agent_grants import attach_agent_grants
        from decklab_core.collector_runtime import station_lock, station_registry
        from test_connection_access import api_request
        from test_flash_discovery_integration import automatic_flashing

        @contextmanager
        def open_registry(base):
            with station_lock(base) as guard, station_registry(guard, gateway=self.native) as registry:
                yield registry

        serial = 'FIXTURE-TRANSFER-LEASE'
        with patch.dict(os.environ, {**self.env, 'DECKLAB_REGISTRY_OWNER': 'go'}, clear=True), \
                automatic_flashing([(serial, 'transfer-board')], open_registry=open_registry) as fixture:
            manager = fixture.manager
            device = manager.all_devices()[0]
            device.present = True
            device.board.attach(device)
            manager.board_registry.attach_connection(serial, device.connection_id)
            attach_agent_grants(manager, fixture.grants)
            token, grant = fixture.grants.issue('device', serial=serial)
            selected = {'key': device.key, 'serial': serial, 'connection_id': device.connection_id}
            code, state = api_request(fixture.url, '/api/input-claim', token, {**selected, 'scope': 'board'})
            self.assertEqual(code, 200, state)
            proof = state['execution_lease']
            store = manager.tasks.transfer_store
            self.assertIs(store.owner.ready.get('atomic_transfer_leases'), True)
            issue = store.issue
            checks = []

            def fence_before_dispatch(task_id, **params):
                checks.append(store.ownership.proof())
                store.owner.fence_board_actor('shared-agent/' + grant['id'])
                return issue(task_id, **params)

            request = {**selected, 'kind': 'file-download', 'path': '/tmp/lease-fixture',
                       'request_id': 'transfer-lease-fixture', 'execution_lease': proof}
            with patch.object(store, 'issue', side_effect=fence_before_dispatch), \
                    patch('decklab_core.transfer_tasks.TransferFile.run') as transport:
                status, accepted = api_request(fixture.url, '/api/task-start', token, request)
                self.assertEqual(status, 202, accepted)
                task_id = accepted['task']['id']
                deadline = time.monotonic() + 5
                while True:
                    code, reply = api_request(fixture.url, '/api/task', fixture.token, query={'id': task_id})
                    self.assertEqual(code, 200, reply)
                    task = reply['task']
                    if task['state'] == 'failed' or time.monotonic() >= deadline:
                        break
                    time.sleep(.01)
                transport.assert_not_called()
            self.assertEqual(checks, [proof])
            self.assertEqual((task['state'], task['outcome'], task['error']),
                             ('failed', 'not-issued', 'execution lease requires recovery'))
            self.assertNotIn('flash', task)
            self.assertNotIn(proof['token'], json.dumps(task))
            status, replay = api_request(fixture.url, '/api/task-start', token, request)
            self.assertEqual((status, replay['task']['id']), (202, task_id))

    @unittest.skipUnless(sys.platform in ('linux', 'win32'), 'guarded registry requires Linux or Windows')
    def test_production_inventory_projects_fastboot_identity_conflicts(self):
        from decklab_core.collector_runtime import station_lock, station_registry
        from test_connection_access import api_request
        from test_flash_discovery_integration import automatic_flashing

        @contextmanager
        def open_registry(base):
            with station_lock(base) as guard, station_registry(guard, gateway=self.native) as registry:
                yield registry

        target, peer = 'FIXTURE-CONFLICT', 'FIXTURE-CLEAR'
        known = [(target, 'duplicate'), (peer, 'unaffected')]
        paths = {target: '2-3', peer: '2-4'}

        def wiring(_manager, _device, snapshot):
            return {'flash': {'state': 'verified', 'path': paths[snapshot['serial']]}}

        for schema in (16, 17):
            overrides = {**self.env, 'DECKLAB_REGISTRY_OWNER': 'go',
                         'DECKLAB_TERMINAL_AUDIT_PER_BOARD': str(int(schema == 17))}
            with self.subTest(schema=schema), patch.dict(os.environ, overrides, clear=True), \
                    patch('decklab_core.board_links.uart_native.station_gateway', return_value=self.native), \
                    patch('decklab_core.usb_topology.device_wiring', side_effect=wiring), \
                    automatic_flashing(known, open_registry=open_registry) as fixture:
                self.assertIsNone(fixture.manager.store)
                self.assertEqual(fixture.manager.tasks.registry_owner.ready['schema'], schema)

                def fastboot_links():
                    status, result = api_request(fixture.url, '/api/devices', fixture.token)
                    self.assertEqual(status, 200, result)
                    return {row['serial']: row['links']['fastboot'] for row in result['devices']}

                before = fastboot_links()
                self.assertEqual(set(before), {target, peer})
                self.assertTrue(all(link['capabilities'] == ['flash'] for link in before.values()))
                catalogue = fixture.manager.board_registry
                catalogue.mark_conflict(target)
                self.assertTrue(catalogue.has_conflict(target))
                after = fastboot_links()
                self.assertEqual(after[peer], before[peer])
                self.assertEqual(after[target], dict(before[target], state='ambiguous', capabilities=[]))
                self.assertEqual(fixture.executor.discoveries, [])

    @unittest.skipUnless(sys.platform in ('linux', 'win32'), 'guarded registry requires Linux or Windows')
    def test_login_reads_legacy_flash_evidence_from_native_board_catalogue(self):
        from decklab_core.device import Device
        from decklab_core.native_board_catalogue import NativeBoardCatalogue
        from decklab_core.native_registry_owner import NativeRegistryOwner
        from decklab_core.profiles import BoardProfile, ProfileBook

        serial, other, empty = 'FIXTURE-OS', 'FIXTURE-PARTIAL', 'FIXTURE-UNWRITTEN'
        rows = [
            (serial, 'flash', 'completed', 10, 42, {'system_os': 'bianbu', 'write_result': 'completed'}),
            (serial, 'flash', 'completed', 10, 40.5, {'system_os': 'debian', 'write_result': 'completed'}),
            (serial, 'flash', 'failed', 13, 45, {'system_os': 'bianbu', 'write_result': 'not-started'}),
            (serial, 'flash', 'completed', 14, 46, {'system_os': 'bianbu'}),
            (serial, 'flash', 'completed', 15, 47, {'system_os': 3, 'write_result': 'completed'}),
            (serial, 'flash-stream', 'completed', 16, 48, {'system_os': 'bianbu', 'write_result': 'completed'}),
            (other, 'flash', 'completed', 17, 49, {'system_os': 'bianbu', 'write_result': 'completed'}),
            (other, 'flash', 'failed', 18, 50, {'system_os': '', 'write_result': 'unknown-or-partial'}),
        ]
        for schema in (16, 17):
            with self.subTest(schema=schema), tempfile.TemporaryDirectory() as directory:
                root = Path(directory)
                with patch.dict(os.environ, DECKLAB_TERMINAL_AUDIT_PER_BOARD='1' if schema == 17 else '0'):
                    store = Store(root / 'registry.sqlite3')
                    try:
                        self.assertEqual(store.db.execute('PRAGMA user_version').fetchone()[0], schema)
                        records = {key: store.bind({'serial': key}, '', '') for key in (serial, other, empty)}
                        with store.db:
                            for num, (board, kind, state, created, updated, details) in enumerate(rows, 1):
                                task_id = f'{num:024x}'
                                store.db.execute(
                                    'INSERT INTO tasks VALUES(?,?,?,?,?,?,?,?,?,?,?)',
                                    (task_id, kind, 'web', '', state, '{}', '{}', '', created, updated, 0))
                                store.db.execute('INSERT INTO task_board_targets VALUES(?,?)', (task_id, board))
                                store.db.execute('INSERT INTO flash_details VALUES(?,?,0)', (task_id, json.dumps(details)))
                        expected = [store.latest_flash_os(key) for key in records]
                        self.assertEqual(expected, [('debian', 40.5), ('', 50), ('', 0)])
                    finally:
                        store.close()
                (root / '.single-writer.fixture').write_text('decklab-native-registry-single-writer-v1\n')
                with CollectorLock(root, native_attachment=True) as guard, \
                        NativeRegistryOwner(self.native, guard, schema, runtime='station') as native:
                    native.claim_task_runtime()
                    catalogue = NativeBoardCatalogue(native)
                    self.assertEqual([catalogue.latest_flash_os(key) for key in records], expected)
                    manager = SimpleNamespace(store=None, board_registry=catalogue,
                                              profiles=ProfileBook(base=BoardProfile()))
                    device = Device('', '', manager, record=records[serial])
                    device.probe_info.update(os_id='bianbu', ts=40)
                    self.assertEqual(device.login_os_family(), 'debian')
                    device.probe_info['ts'] = 40.5
                    self.assertEqual(device.login_os_family(), 'bianbu')
                    self.assertEqual(Device('', '', manager, record=records[other]).login_os_family(), '')
                    self.assertEqual(Device('', '', manager).login_os_family(), '')

    @unittest.skipUnless(sys.platform in ('linux', 'win32'), 'guarded registry requires Linux or Windows')
    def test_physical_scan_registers_the_live_serial_generation_and_keeps_native_ownership(self):
        from decklab_core import devices, uart_native, windows_manager
        from decklab_core.board_ownership import ownership_for
        from decklab_core.hardware import HardwareBook
        from decklab_core.native_registry_owner import NativeRegistryOwner
        from decklab_core.profiles import ProfileBook
        from decklab_core.tasks import RegistryUnavailable
        from decklab_core.transactions import TransactionError

        serial = 'FIXTURE-BOARD'
        key = 'fixture-serial-port'
        for platform, manager_type, port_names in (
                ('linux', devices.Manager, ('/fixture/tty0', '/fixture/tty1')),
                ('win32', windows_manager.WindowsManager, ('COM3', 'COM4'))):
            for schema in (16, 17):
                with self.subTest(platform=platform, schema=schema), tempfile.TemporaryDirectory() as directory:
                    root = Path(directory)
                    database = root / 'registry.sqlite3'
                    initial = (port_names[0], (1, 2, 3))
                    replacement = (port_names[1], (1, 4, 3))
                    handoff = {'by_path': key, 'dev': initial[0], 'serial': serial, 'identity': list(initial[1])}
                    readers = []
                    active = threading.Event()
                    first_reader_may_exit = threading.Event()
                    discovered = {key: initial}
                    transport = Mock(side_effect=len)

                    def capture(device):
                        readers.append(device)
                        device.fd = SimpleNamespace(write=transport)
                        try:
                            active.set()
                            device.stop.wait()
                            if device.dev == initial[0]:
                                first_reader_may_exit.wait()
                        finally:
                            device.fd = None

                    def write_uart(_path, text, *, identity, cancel):
                        self.assertIsNotNone(identity)
                        self.assertFalse(cancel.is_set())
                        return transport(text) == len(text), ''

                    with patch.dict(os.environ, DECKLAB_TERMINAL_AUDIT_PER_BOARD='1' if schema == 17 else '0'):
                        store = Store(database)
                        try:
                            self.assertEqual(store.db.execute('PRAGMA user_version').fetchone()[0], schema)
                            store.bind({'serial': serial, 'serial_source': 'eeprom-onie'}, key, initial[0])
                        finally:
                            store.close()
                    (root / '.single-writer.fixture').write_text('decklab-native-registry-single-writer-v1\n')
                    with CollectorLock(root, native_attachment=True) as guard, \
                            NativeRegistryOwner(self.native, guard, schema, runtime='station') as native, \
                            patch.object(uart_native, 'bundled_gateway', return_value=self.native), \
                            patch.object(uart_native, '_worker', uart_native.UartDiscoveryWorker()) as discovery_worker, \
                            patch.object(uart_native, 'linux_snapshot', side_effect=lambda *_: discovered), \
                            patch.object(uart_native, 'native_windows_snapshot', side_effect=lambda: discovered), \
                            patch('decklab_core.device.LOG_ROOT', directory), patch.object(devices, 'LOG_ROOT', directory), \
                            patch('decklab_core.device.sys', SimpleNamespace(platform=platform)), \
                            patch('decklab_core.device.write_serial', side_effect=write_uart):
                        manager = manager_type(handoff=[handoff], profiles=ProfileBook(base=root),
                                               hardware=HardwareBook(), registry_owner=native)
                        try:
                            with patch.object(manager, '_capture', side_effect=capture):
                                with patch.object(manager.board_registry, 'attach_connection',
                                                  side_effect=RegistryUnavailable()):
                                    with self.assertRaises(RegistryUnavailable):
                                        manager.scan()
                                    self.assertNotIn(key, manager.devices)
                                    self.assertEqual(manager.handoff[key], handoff)
                                    self.assertFalse(active.is_set())
                                manager.scan()
                                self.assertTrue(active.wait(2))
                                original = manager.devices[key]
                                self.assertIs(original.manager, manager)
                                self.assertEqual(original.serial, serial)
                                ownership = ownership_for(manager)
                                proof = ownership.claim(serial, 'web', 'holder')['execution_lease']
                                with ownership.scope('web', 'observer'), original.transactions.actor_scope('web', 'observer'):
                                    self.assertFalse(original.send('restricted')[0])
                                    with self.assertRaises(TransactionError) as denied:
                                        original.transactions.claim('web', takeover=True)
                                    self.assertEqual(denied.exception.status, 423)
                                self.assertFalse(original._protocol_reply('automatic reply', original.connection_id))
                                transport.assert_not_called()
                                with ownership.scope('web', 'holder', proof), original.transactions.actor_scope('web', 'holder'):
                                    self.assertTrue(original.send('authorized')[0])
                                self.assertEqual(transport.call_count, 1)
                                task_id, replayed = native.accept_board(
                                    kind='serial-command', actor='web', client_id='holder', serial=serial,
                                    connection_id=original.connection_id, proof=proof, usb_port='', active=0, limit=4,
                                    closing=False, request_id='fixture-serial-command', input_digest='1' * 64)
                                self.assertFalse(replayed)
                                with ownership.scope('web', 'holder', proof), original.transactions.actor_scope('web', 'holder'):
                                    self.assertFalse(original.send('active task holds the board')[0])
                                self.assertFalse(original._protocol_reply('automatic reply during task', original.connection_id))
                                self.assertTrue(native.transition('cancel', task_id, 'web'))
                                ownership.release(serial, 'web', 'holder', proof)
                                with patch.object(native, 'board_lease', side_effect=RegistryUnavailable()):
                                    self.assertFalse(original.send('registry unavailable')[0])
                                self.assertEqual(transport.call_count, 1)

                                discovered[key] = replacement
                                active.clear()
                                manager.scan()
                                self.assertIs(manager.devices[key], original)
                                self.assertTrue(original.thread.is_alive())
                                self.assertTrue(original.stop.is_set())
                                self.assertFalse(active.is_set())
                                first_reader_may_exit.set()
                                original.thread.join(2)
                                manager.scan()
                                self.assertTrue(active.wait(2))
                                current = manager.devices[key]
                                self.assertEqual(readers, [original, current])
                                self.assertIs(current.manager, manager)
                                self.assertIs(current.board, original.board)
                                self.assertEqual(current.stable_dir(), original.stable_dir())
                                self.assertNotEqual(current.connection_id, original.connection_id)
                                with self.assertRaises(TransactionError) as stale:
                                    with current.transactions.begin('input', 5, expected_connection=original.connection_id):
                                        self.fail('the previous generation was allowed to write')
                                self.assertEqual(stale.exception.code, 'stale')
                                proof = ownership.claim(serial, 'web', 'next')['execution_lease']
                                self.assertFalse(current.send('new generation still requires ownership')[0])
                                ownership.release(serial, 'web', 'next', proof)
                                self.assertEqual(transport.call_count, 1)
                        finally:
                            first_reader_may_exit.set()
                            manager.close()
                            discovery_worker.close()
