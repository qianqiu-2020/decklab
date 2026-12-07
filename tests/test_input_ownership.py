"""Optional actor reservations coordinate fake serial writers and real waiters."""
import threading
import types
import io
import json
import os
from pathlib import Path
import select
import sys
import unittest
import tempfile
from unittest import mock

from decklab_core.device import Device
from decklab_core.actions import DeviceActions
from decklab_core.transactions import TransactionError
from decklab_core import web
from decklab_core.agent_grants import AgentGrantStore, attach_agent_grants


class InputOwnershipTests(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        patcher = mock.patch('decklab_core.device.LOG_ROOT', temporary.name)
        patcher.start()
        self.addCleanup(patcher.stop)
        self.device = Device('fake-usb', '/fake/tty')
        self.addCleanup(self.device.close_log)
        self.device.fd, self.device.present = 98765, True
        self.transactions = self.device.transactions
        self.manager = types.SimpleNamespace(store=mock.Mock())
        self.actions = DeviceActions(self.manager)

    def test_default_shared_input_and_reserved_owner_input(self):
        with mock.patch.object(self.device, '_write', return_value=(True, '')) as write:
            for actor in ('one', 'two'):
                result = self.actions.execute('session-send', {'data': 'x'}, self.device, actor)
                self.assertEqual(result.status, 200)
            owner = self.transactions.claim('one')
            denied = self.actions.execute('session-send', {'data': 'x'}, self.device, 'two')
            self.assertEqual((denied.status, denied.payload['code']), (423, 'input-owned'))
            self.assertEqual(self.actions.execute('session-send', {'data': 'x'}, self.device, 'one').status, 200)
            self.assertEqual(write.call_count, 3)
            self.transactions.release(owner['id'], 'one')
            self.assertEqual(self.actions.execute('session-send', {'data': 'x'}, self.device, 'two').status, 200)

    def test_native_web_uart_rechecks_the_same_board_path_and_lease_before_write(self):
        from decklab_core.board_ownership import ownership_for
        from decklab_core.tasks import TaskError

        registry = mock.Mock(supports_board=True)
        tasks = types.SimpleNamespace(registry_owner=registry, _lock=threading.RLock(),
                                      store=types.SimpleNamespace())
        self.device.manager = types.SimpleNamespace(store=None, tasks=tasks)
        self.device.board = types.SimpleNamespace(serial='fixture-board', archive_path='fixture-board')
        owner = ownership_for(self.device.manager)
        proof = {'id': 'a' * 32, 'generation': 3, 'token': 'b' * 40}
        connection = self.device.connection_id
        cancel = threading.Event()
        with owner.scope('web', 'page-1', proof), self.transactions.actor_scope(
                'web', 'page-1', web_serial_input=True), self.transactions.task_scope(cancel, connection, self.device.stop):
            self.transactions.check_owner('web', registry_wait_outside_maintenance=True)
            check = mock.call('serial-write-access', serial='fixture-board', actor='web', client_id='page-1',
                              proof=proof, connection_id=connection, uart_path=self.device.by_path)
            self.assertEqual(registry.board_lease.call_args_list, [check])
            registry.board_lease.side_effect = TaskError('board execution is owned by another client', 423)
            with self.assertRaises(TransactionError) as denied:
                self.transactions.check_owner('web', registry_wait_outside_maintenance=True, recheck_registry=True)
            self.assertEqual(denied.exception.status, 423)
            self.assertEqual(registry.board_lease.call_args_list, [check, check])
            cancel.set()
            with self.assertRaises(TransactionError) as stopped:
                self.transactions.check_owner('web', registry_wait_outside_maintenance=True, recheck_registry=True)
            self.assertEqual(stopped.exception.code, 'cancelled')
            self.assertEqual(registry.board_lease.call_count, 2)

    @unittest.skipUnless(sys.platform == 'linux', 'uses an isolated POSIX pseudo-terminal')
    def test_native_http_serial_checks_authority_after_open_through_each_write(self):
        import pty
        import tty
        from decklab_core.tasks import RegistryUnavailable, TaskError

        registry = mock.Mock(supports_board=True)
        tasks = types.SimpleNamespace(registry_owner=registry, _lock=threading.RLock(),
                                      store=types.SimpleNamespace())
        self.device.manager = types.SimpleNamespace(store=None, tasks=tasks)
        self.device.board = types.SimpleNamespace(serial='fixture-board', archive_path='fixture-board')
        actions = DeviceActions(self.device.manager)
        master, reader = pty.openpty()
        self.addCleanup(os.close, reader)
        self.addCleanup(os.close, master)
        tty.setraw(reader)
        self.device.fd = reader
        stat = os.fstat(reader)
        self.device.identity = stat.st_dev, stat.st_ino, stat.st_rdev
        folder = tempfile.TemporaryDirectory()
        self.addCleanup(folder.cleanup)
        (Path(folder.name) / self.device.by_path).symlink_to(os.ttyname(reader))
        request = {'sid': 'serial', 'data': 'ab', 'client_id': 'page-1'}
        wire_write = os.write
        wire_stat = os.fstat

        for scenario, expected, receipt in (('normal', b'ab', 200), ('denied', b'', 503),
                                            ('cancelled', b'', 503), ('partial', b'a', 503),
                                            ('audit-error', b'ab', 503)):
            with self.subTest(scenario=scenario):
                registry.reset_mock()
                order = []

                def authorize(action, **scope):
                    self.assertEqual(action, 'serial-write-access')
                    self.assertEqual(scope['connection_id'], self.device.connection_id)
                    self.assertEqual(scope['uart_path'], self.device.by_path)
                    self.assertEqual(scope['client_id'], 'page-1')
                    order.append('authority')
                    if scenario == 'denied' and order.count('authority') == 2:
                        raise TaskError('board operation or recovery hold is active', 423)
                    if scenario == 'cancelled' and order.count('authority') == 2:
                        self.transactions.cancel(self.transactions.current.id)
                    if scenario == 'partial' and order.count('authority') == 3:
                        raise TaskError('board operation or recovery hold is active', 423)

                def write(fd, data):
                    order.append('write')
                    return wire_write(fd, data[:1] if scenario == 'partial' else data)

                def verify_fd(fd):
                    actual = wire_stat(fd)
                    if actual.st_rdev == stat.st_rdev:
                        order.append('verified-fd')
                    return actual

                def audit(*args, **kwargs):
                    order.append('audit')
                    self.assertTrue(self.device.operation_lock.locked())
                    self.assertTrue(self.transactions.current.input_written)
                    self.assertEqual(kwargs, {'audit': 'ticket'})
                    if scenario == 'audit-error':
                        raise RegistryUnavailable()

                registry.board_lease.side_effect = authorize
                with (mock.patch('decklab_core.device.BY_PATH', folder.name),
                      mock.patch.object(self.device, 'prepare_input_audit', side_effect=lambda: order.append('prepare') or 'ticket'),
                      mock.patch.object(self.device, 'record_input', side_effect=audit),
                      mock.patch('decklab_core.transport.os.fstat', side_effect=verify_fd),
                      mock.patch('decklab_core.transport.os.write', side_effect=write)):
                    result = actions.execute('session-send', request, self.device, registry_wait_outside_maintenance=True)
                self.assertEqual(result.status, receipt, result.payload)
                self.assertEqual(order[:4], ['authority', 'prepare', 'verified-fd', 'authority'])
                self.assertEqual(order[4:], {'normal': ['write', 'audit'], 'denied': [], 'cancelled': [],
                                             'partial': ['write', 'authority'], 'audit-error': ['write', 'audit']}[scenario])
                if scenario == 'audit-error':
                    self.assertEqual(result.payload['code'], 'input-audit-unconfirmed')
                self.assertEqual(os.read(master, 2) if select.select([master], [], [], .05)[0] else b'', expected)

    @unittest.skipUnless(sys.platform == 'linux', 'uses an isolated POSIX pseudo-terminal')
    def test_pending_web_uart_checks_reservation_before_and_after_open(self):
        import pty
        import tty
        from decklab_core.tasks import TaskError

        registry = mock.Mock(supports_board=True)
        tasks = types.SimpleNamespace(registry_owner=registry, _lock=threading.RLock(),
                                      store=types.SimpleNamespace())
        self.device.manager = types.SimpleNamespace(store=None, tasks=tasks)
        actions = DeviceActions(self.device.manager)
        master, reader = pty.openpty()
        self.addCleanup(os.close, reader)
        self.addCleanup(os.close, master)
        tty.setraw(reader)
        self.device.fd = reader
        stat = os.fstat(reader)
        self.device.identity = stat.st_dev, stat.st_ino, stat.st_rdev
        request = {'sid': 'serial', 'data': 'x', 'client_id': 'page-1'}
        check = mock.call('serial-access', serial='', actor='service', client_id='', task_id='',
                          connection_id=self.device.connection_id, uart_path=self.device.by_path)
        held = TaskError('pending UART is reserved for slot identification', 423)
        with tempfile.TemporaryDirectory() as folder, mock.patch('decklab_core.device.BY_PATH', folder):
            (Path(folder) / self.device.by_path).symlink_to(os.ttyname(reader))
            for checks, status, expected in (([held], 423, b''), ([{}, held], 503, b''), ([{}, {}], 200, b'x')):
                with self.subTest(status=status):
                    registry.board_lease.reset_mock()
                    registry.board_lease.side_effect = checks
                    result = actions.execute('session-send', request, self.device, registry_wait_outside_maintenance=True)
                    self.assertEqual(result.status, status, result.payload)
                    self.assertEqual(registry.board_lease.call_args_list, [check] * len(checks))
                    self.assertEqual(os.read(master, 1) if select.select([master], [], [], .05)[0] else b'', expected)

    def test_probe_transfer_and_direct_command_cannot_bypass_reservation(self):
        self.transactions.claim('owner')
        with mock.patch.object(self.device, '_run_cmd_locked') as command:
            for action in ('probe', 'identify', 'ssh-enable', 'rescue', 'file-transfer/start'):
                self.assertEqual(self.actions.execute(action, {}, self.device, 'other').status, 423)
            with self.transactions.actor_scope('other'):
                self.assertFalse(self.device._run_cmd('uname', 1)[0])
        command.assert_not_called()
        self.assertIsNone(self.transactions.snapshot())

    def test_human_takeover_cancels_waiter_but_keeps_collector_open(self):
        self.transactions.claim('agent')
        entered = threading.Event()
        errors = []

        def wait():
            try:
                with self.transactions.begin('identify', 10, actor='agent'):
                    entered.set()
                    self.device._wait(0, 'never', 10)
            except TransactionError as error:
                errors.append(error.code)

        worker = threading.Thread(target=wait)
        worker.start()
        try:
            self.assertTrue(entered.wait(2))
            owner = self.transactions.claim('web', takeover=True)
            worker.join(timeout=0.5)
            self.assertFalse(worker.is_alive())
            self.assertEqual(errors, ['cancelled'])
            self.assertEqual(owner['actor'], 'web')
            self.assertEqual(self.device.fd, 98765)
            self.assertFalse(self.device.stop.is_set())
            with self.transactions.begin('input', 1, actor='web'):
                pass
        finally:
            self.device.stop.set()
            with self.device.cv:
                self.device.cv.notify_all()
            worker.join(timeout=2)

    def test_unprivileged_actor_cannot_takeover_and_stale_release_cannot_clear_new_owner(self):
        first = self.transactions.claim('one')
        with self.assertRaises(TransactionError) as denied:
            self.transactions.claim('two', takeover=True)
        self.assertEqual(denied.exception.status, 403)
        with self.assertRaises(TransactionError):
            self.transactions.release(first['id'], 'two')
        second = self.transactions.claim('web', takeover=True)
        with self.assertRaises(TransactionError) as stale:
            self.transactions.release(first['id'], 'one')
        self.assertEqual(stale.exception.status, 404)
        self.assertEqual(self.transactions.ownership()['id'], second['id'])

    def test_assistant_returns_serial_control_to_original_browser_with_a_new_id(self):
        with self.transactions.actor_scope('web', 'page-a'):
            first = self.transactions.claim('web')
        with self.assertRaises(TransactionError):
            self.transactions.claim('device-agent/fixture', takeover=True, expected_owner='stale')
        second = self.transactions.claim('device-agent/fixture', takeover=True, expected_owner=first['id'])
        self.assertEqual(second['return_controller'], {'actor':'web', 'client_id':'page-a'})
        returned = self.transactions.release(second['id'], 'device-agent/fixture')
        self.assertEqual((returned['actor'], returned['client_id']), ('web', 'page-a'))
        self.assertNotEqual(returned['id'], first['id'])
        self.assertNotIn('return_controller', returned)

    def test_connection_generation_invalidates_old_reservation(self):
        old = self.transactions.claim('one')
        self.device.connection_id = 'replacement'
        self.assertIsNone(self.transactions.ownership())
        with self.assertRaises(TransactionError):
            self.transactions.release(old['id'], 'one')
        with self.transactions.begin('input', 1, actor='two'):
            pass

    def test_repeat_claim_returns_same_id_during_owners_operation(self):
        owner = self.transactions.claim('agent')
        with self.transactions.begin('identify', 1, actor='agent'):
            self.assertEqual(self.transactions.claim('agent')['id'], owner['id'])

    def test_http_claim_and_agent_revocation_release_reservation(self):
        grants = AgentGrantStore(':memory:')
        self.addCleanup(grants.close)
        attach_agent_grants(self.manager, grants)
        self.device.manager = self.manager
        _, grant = grants.issue('all')
        actor = grant['actor']
        self.manager.resolve = lambda key: self.device
        self.manager.all_devices = lambda: [self.device]

        def post(action, payload):
            handler = web.Handler.__new__(web.Handler)
            body = json.dumps(payload).encode()
            handler.path, handler.headers = '/api/' + action, {'Content-Length': str(len(body))}
            handler.rfile, handler.wfile = io.BytesIO(body), io.BytesIO()
            handler.send_response, handler.send_header, handler.end_headers = mock.Mock(), mock.Mock(), mock.Mock()
            with mock.patch.object(web, 'MGR', self.manager):
                handler.do_POST()
            return handler.send_response.call_args.args[0], json.loads(handler.wfile.getvalue())

        status, result = post('input-claim', {'key': self.device.key, 'actor': actor})
        self.assertEqual(status, 200)
        self.assertEqual(result['input_owner']['actor'], actor)
        handler = web.Handler.__new__(web.Handler)
        handler.path, handler.headers = '/api/input-owner?scope=serial&key=' + self.device.key, {}
        handler.wfile = io.BytesIO()
        handler.send_response, handler.send_header, handler.end_headers = mock.Mock(), mock.Mock(), mock.Mock()
        with mock.patch.object(web, 'MGR', self.manager):
            handler.do_GET()
        self.assertEqual(handler.send_response.call_args.args[0], 200)
        self.assertEqual(json.loads(handler.wfile.getvalue())['input_owner']['id'], result['input_owner']['id'])
        status, _ = post('agent-revoke', {'actor': actor})
        self.assertEqual(status, 200)
        self.assertIsNone(self.transactions.ownership())
        _, second = grants.issue('all')
        actor = second['actor']
        self.transactions.claim(actor)
        release = self.transactions.release

        def intervening_takeover(ownership_id, actor):
            self.transactions.claim('web', takeover=True)
            release(ownership_id, actor)

        with mock.patch.object(self.transactions, 'release', side_effect=intervening_takeover):
            status, _ = post('agent-revoke', {'actor': actor})
        self.assertEqual(status, 200)
        self.assertEqual(self.transactions.ownership()['actor'], 'web')

    def test_ssh_remains_writable_and_serial_output_readable_for_spectator(self):
        self.transactions.claim('serial-owner')
        session = mock.Mock(actor='ssh-owner', takeovers=set())
        self.device.ssh_sessions['ssh1'] = session
        session.write.return_value = True
        self.device.append(b'boot output\n')
        self.assertEqual(self.device.read(0)[1], b'boot output\n')
        with mock.patch.object(self.device, 'record_input'):
            result = self.actions.execute('session-send', {'sid': 'ssh1', 'data': 'uname\r'},
                                          self.device, 'ssh-owner')
        self.assertEqual(result.status, 200)
        session.write.assert_called_once()

    def test_two_claimants_cannot_both_become_owner(self):
        barrier = threading.Barrier(2)
        results = []

        def claim(actor):
            barrier.wait(timeout=2)
            try:
                results.append(self.transactions.claim(actor)['actor'])
            except TransactionError:
                results.append(None)

        threads = [threading.Thread(target=claim, args=(actor,)) for actor in ('one', 'two')]
        for thread in threads:
            thread.start()
        for thread in threads:
            thread.join(timeout=2)
            self.assertFalse(thread.is_alive())
        self.assertEqual(sum(result is not None for result in results), 1)

    def test_two_human_clients_cannot_share_or_release_each_others_reservation(self):
        first = self.actions.execute('input-claim', {'client_id': 'browser-one'}, self.device, 'web')
        owner = first.payload['input_owner']
        repeat = self.actions.execute('input-claim', {'client_id': 'browser-one'}, self.device, 'web')
        self.assertEqual(repeat.payload['input_owner']['id'], owner['id'])
        with mock.patch.object(self.device, '_write', return_value=(True, '')) as write:
            denied = self.actions.execute('session-send', {'client_id': 'browser-two', 'data': 'x'}, self.device, 'web')
            self.assertEqual(denied.status, 423)
            self.assertEqual(self.actions.execute('session-send', {'client_id': 'browser-one', 'data': 'x'},
                                                  self.device, 'web').status, 200)
        write.assert_called_once()
        denied = self.actions.execute('input-release', {'client_id': 'browser-two', 'id': owner['id']}, self.device, 'web')
        self.assertEqual(denied.status, 403)
        self.assertEqual(self.transactions.ownership()['id'], owner['id'])

    def test_human_takeover_cancels_same_actor_different_client(self):
        with self.transactions.actor_scope('web', 'browser-one'):
            first = self.transactions.claim('web')
            with self.assertRaises(TransactionError) as cancelled:
                with self.transactions.begin('input', 1) as lease:
                    result = self.actions.execute('input-claim', {'client_id': 'browser-two', 'takeover': True},
                                                  self.device, 'web')
                    self.assertEqual(result.status, 200)
                    self.assertNotEqual(result.payload['input_owner']['id'], first['id'])
                    self.assertTrue(lease.cancelled.is_set())
        self.assertEqual(cancelled.exception.code, 'cancelled')

    def test_client_scope_is_restored_and_nonhuman_cannot_use_human_client_identity(self):
        with self.transactions.actor_scope('web', 'browser-one'):
            with self.transactions.actor_scope('web', 'browser-two'):
                self.assertEqual(self.transactions.client_id, 'browser-two')
            self.assertEqual(self.transactions.client_id, 'browser-one')
        self.assertEqual(self.transactions.client_id, '')
        result = self.actions.execute('input-claim', {'client_id': 'browser-one'}, self.device, 'shared-agent/test')
        self.assertEqual(result.payload['input_owner']['client_id'], '')
        self.assertEqual(result.payload['input_owner']['actor'], 'shared-agent/test')
        self.assertEqual(self.actions.execute('input-claim', {'client_id': []}, self.device, 'web').status, 400)

    def test_transfer_keeps_original_client_identity_for_background_commands(self):
        transfer = self.device.file_transfer
        self.actions.execute('input-claim', {'client_id': 'browser-one'}, self.device, 'web')
        seen = []

        def command(*args, **kwargs):
            seen.append(self.transactions.current.client_id)
            return True, 'SD_OK=1\nSD_GZIP=0\n'

        with mock.patch.object(self.device, '_run_cmd_locked', side_effect=command), \
                mock.patch.object(transfer, '_schedule_expiry'):
            result = self.actions.execute('file-transfer/start', {
                'direction': 'upload', 'path': '/tmp/file', 'size': 0,
                'connection_id': self.device.connection_id, 'client_id': 'browser-one'}, self.device, 'web')
            self.assertEqual(result.status, 200)
            transfer._run('test-background-command')
            self.assertEqual(seen, ['browser-one', 'browser-one'])
            self.actions.execute('file-transfer/abort', {'id': result.payload['id'],
                'connection_id': self.device.connection_id, 'client_id': 'browser-one'}, self.device, 'web')


if __name__ == '__main__':
    unittest.main()
