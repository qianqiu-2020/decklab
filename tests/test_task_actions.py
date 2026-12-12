"""Task adapters and HTTP use fake boards and real in-memory task persistence."""
import io
import json
from pathlib import Path
import tempfile
import threading
import unittest
from unittest import mock

from decklab_core.devices import Manager
from decklab_core.storage import Store
from decklab_core.task_actions import TaskActions
from decklab_core.tasks import RegistryUnavailable
from decklab_core.transactions import TransactionError
from decklab_core.results import response
from decklab_core import web
from decklab_core.agent_grants import attach_agent_grants


class TaskActionTests(unittest.TestCase):
    def setUp(self):
        self.store = Store(':memory:')
        self.addCleanup(self.store.close)
        self.store.bind({'serial': 'SN1', 'serial_source': 'device-tree'}, 'usb', 'fake', 'board')
        self.manager = Manager(self.store)
        self.addCleanup(self.manager.close)
        self.device = self.manager.resolve('board')
        self.device.fd, self.device.present = 98765, True
        self.actions = TaskActions(self.manager)

    def start(self, **kwargs):
        payload = dict(kind='identify', connection_id=self.device.connection_id,
                       client_id='page', key='board', serial='SN1', **kwargs)
        return self.actions.start(payload, self.device, 'web')

    def test_non_object_submission_does_not_create_a_task(self):
        for payload in (None, [], 'identify', 123):
            with self.subTest(payload=payload):
                result = self.actions.start(payload, self.device, 'web')
                self.assertEqual(result.status, 400)
                self.assertEqual(result.payload['code'], 'invalid-argument')
        self.assertEqual(self.manager.tasks.store.list(), [])

    def wait_task(self, task_id):
        with self.manager.tasks._lock:
            entry = self.manager.tasks._active.get(task_id)
        if entry:
            entry[1].join(2)
            self.assertFalse(entry[1].is_alive())

    def http(self, route, body=None, actor='web', headers=None):
        handler = web.Handler.__new__(web.Handler)
        raw = json.dumps(body).encode() if body is not None else b''
        handler.path, handler.headers = route, {'Content-Length': str(len(raw)), 'X-DeckLab-Actor': actor}
        if headers:
            handler.headers.update(headers)
        handler.rfile, handler.wfile = io.BytesIO(raw), io.BytesIO()
        handler.send_response, handler.send_header, handler.end_headers = mock.Mock(), mock.Mock(), mock.Mock()
        with mock.patch.object(web, 'MGR', self.manager):
            handler.do_GET() if body is None else handler.do_POST()
        return handler.send_response.call_args.args[0], json.loads(handler.wfile.getvalue())

    def test_mcp_owner_marker_reaches_task_through_control_and_collector(self):
        import hashlib
        from email.message import Message
        from types import SimpleNamespace

        import decklab_mcp
        from decklab_core.control_server import ControlHandler

        credential = 'fixture-owner'
        adapter = decklab_mcp.Adapter(decklab_mcp.Settings('http://example.test', credential))
        marker = adapter.client().client_id
        self.assertRegex(marker, r'^mcpc-[a-f0-9]{16}$')
        self.assertNotEqual(marker, adapter.client('other-fixture').client_id)
        with mock.patch.object(decklab_mcp, '_CALLER_KEY', b'rotated'):
            self.assertNotEqual(marker, adapter.client().client_id)

        def serve(request, timeout):
            if request.selector == '/api/devices':
                return io.BytesIO(json.dumps({'devices': [dict(key='board', serial='SN1',
                    connection_id=self.device.connection_id)]}).encode())
            self.assertEqual(request.selector, '/api/task-start')
            handler = ControlHandler.__new__(ControlHandler)
            handler.path, handler.command = request.selector, 'POST'
            handler.auth_token, handler.server = credential, SimpleNamespace()
            handler.rfile, handler.wfile = io.BytesIO(request.data), io.BytesIO()
            handler.headers = Message()
            for name, value in request.header_items():
                handler.headers[name] = value
            handler.headers['Content-Length'] = str(len(request.data))
            handler.send_response, handler.send_header, handler.end_headers = mock.Mock(), mock.Mock(), mock.Mock()
            upstream = mock.Mock()
            upstream.getresponse.return_value = mock.Mock(
                status=202, read=mock.Mock(side_effect=[b'{"ok":true}', b'']))
            with mock.patch.object(handler, '_collector_connection', return_value=upstream):
                handler.do_POST()
            self.assertEqual(handler.send_response.call_args.args[0], 202)
            sent = upstream.request.call_args.kwargs
            self.assertEqual(sent['headers']['X-DeckLab-Client-Id'], marker)
            self.assertNotIn('Authorization', sent['headers'])
            code, result = self.http(handler.path, json.loads(sent['body']), headers=sent['headers'])
            self.assertEqual(code, 202)
            return io.BytesIO(json.dumps(result).encode())

        owner = decklab_mcp.MCP_OWNER.set(True)
        self.addCleanup(decklab_mcp.MCP_OWNER.reset, owner)
        with mock.patch('decklabctl.urlopen', side_effect=serve), mock.patch.object(
                self.device, 'run_probe', return_value={'ok': True, 'serial': 'SN1'}):
            task = adapter.start_task('board', 'identify')['task']
            self.wait_task(task['id'])
        record = self.manager.tasks.store.get(task['id'])
        self.assertEqual((record['actor'], record['client_id']), ('web', marker))
        for secret in (credential, hashlib.sha256(credential.encode()).hexdigest()[:16]):
            self.assertNotIn(secret, json.dumps([task, record]))

    def test_http_start_and_query_result_keep_identity_and_exclude_probe_credentials(self):
        payload = {'kind': 'identify', 'key': 'board', 'serial': 'SN1',
                   'connection_id': self.device.connection_id, 'actor': 'web', 'client_id': 'page'}
        with mock.patch.object(self.device, 'run_probe', return_value={
                'ok': True, 'serial': 'SN1', 'hostname': 'fake', 'password': 'secret', 'EEPROM_HEX': 'raw'}):
            code, result = self.http('/api/task-start', payload)
            self.assertEqual(code, 202)
            self.wait_task(result['task']['id'])
            self.assertTrue(self.manager.tasks.close())
        task_id = result['task']['id']
        code, result = self.http('/api/task?id=' + task_id)
        self.assertEqual(code, 200)
        task = result['task']
        self.assertEqual(task['state'], 'completed')
        self.assertEqual(task['progress']['done'], 1)
        self.assertEqual(task['targets'][0]['serial'], 'SN1')
        self.assertNotIn('secret', json.dumps(task))
        self.assertNotIn('EEPROM_HEX', task['result'])

    def test_failed_identity_task_retains_only_human_confirmation_metadata(self):
        confirmation = {'nonce': 'one-time-confirmation', 'serial': 'SN1', 'label': 'board',
                        'connection_id': self.device.connection_id, 'last_dev': 'COM5',
                        'detected_at': 123.0, 'expires_at': 456.0, 'password': 'must-not-persist'}
        failure = {'ok': False, 'error': 'review archive ownership',
                   'code': 'identity-confirmation-required', 'identity_confirmation': confirmation,
                   'raw': 'private probe dump'}
        with mock.patch.object(self.device, 'run_probe', side_effect=lambda *, on_stage: (
                on_stage('applying-probe-result') or failure)):
            result = self.start()
            self.wait_task(result.payload['task']['id'])
        task = self.manager.tasks.store.get(result.payload['task']['id'])
        self.assertEqual(task['state'], 'failed')
        self.assertEqual(task['error'], failure['error'])
        self.assertEqual(task['result']['code'], 'identity-confirmation-required')
        self.assertEqual(task['progress']['phase'], 'applying-probe-result')
        self.assertEqual([stage['phase'] for stage in task['progress']['stages']],
                         ['checking-probe-settings', 'applying-probe-result'])
        self.assertEqual(task['result']['identity_confirmation'], {
            key: value for key, value in confirmation.items() if key != 'password'})
        self.assertNotIn('must-not-persist', json.dumps(task))
        self.assertNotIn('private probe dump', json.dumps(task))
        self.assertEqual(self.actions.query(task['id'], actor='agent').status, 404)

    def test_agent_probe_failure_does_not_expose_archive_confirmation(self):
        failure = {'ok': False, 'error': 'identity conflict',
                   'code': 'identity-confirmation-required',
                   'identity_confirmation': {'nonce': 'human-only', 'label': 'private archive'}}
        with mock.patch.object(self.device, 'run_probe', return_value=failure):
            code, response = self.http('/api/identify', {'key': 'board', 'actor': 'agent'})
            self.assertEqual(code, 502)
            self.assertNotIn('identity_confirmation', response)
            result = self.actions.start({'kind': 'identify', 'connection_id': self.device.connection_id},
                                        self.device, 'agent')
            self.wait_task(result.payload['task']['id'])
        task = self.manager.tasks.store.get(result.payload['task']['id'])
        self.assertEqual(task['state'], 'failed')
        self.assertIsNone(task['result'])
        self.assertNotIn('private archive', json.dumps(task))

    def test_go_legacy_identify_returns_original_task_for_unknown_receipt(self):
        owner = mock.Mock(supports_board=True)
        task_id = '1' * 24
        with mock.patch.object(self.manager.tasks, 'registry_owner', owner), \
                mock.patch('decklab_core.board_ownership.ownership_for', return_value=None), \
                mock.patch.object(TaskActions, 'start', return_value=response(202, {'task': {'id': task_id}})) as start, \
                mock.patch.object(self.manager.tasks.store, 'get', side_effect=RegistryUnavailable()):
            status, _ = self.http('/api/identify', {'key': 'board'}, actor='agent')
            self.assertEqual(status, 403)
            start.assert_not_called()
            status, result = self.http('/api/identify', {'key': 'board', 'actor': 'agent'})
        self.assertEqual(status, 503)
        self.assertEqual(result['code'], 'identify-outcome-unknown')
        self.assertEqual(result['task_id'], task_id)
        request, device, actor = start.call_args.args
        self.assertEqual((device, actor), (self.device, 'web'))
        self.assertEqual(request, {'key': 'board', 'kind': 'identify', 'actor': 'web', 'serial': 'SN1',
                                   'connection_id': self.device.connection_id, 'request_id': result['request_id']})

    def test_legacy_identify_returns_502_with_human_confirmation_in_either_registry(self):
        offer = {'code': 'identity-confirmation-required', 'identity_confirmation': {'nonce': 'fixture-nonce'}}
        failure = {'ok': False, 'error': 'review required', **offer}
        with mock.patch.object(self.device, 'run_probe', return_value=failure):
            status, legacy = self.http('/api/identify', {'key': 'board'})
        self.assertEqual(status, 502)
        self.assertEqual({field: legacy[field] for field in failure}, failure)
        self.assertEqual(legacy['device_key'], 'board')

        task = {'id': '2' * 24, 'state': 'failed', 'outcome': 'observed',
                'error': failure['error'], 'result': offer}
        with mock.patch.object(self.manager.tasks, 'registry_owner', mock.Mock(supports_board=True)), \
                mock.patch('decklab_core.board_ownership.ownership_for', return_value=None), \
                mock.patch.object(TaskActions, 'start', return_value=response(202, {'task': task})), \
                mock.patch.object(self.manager.tasks.store, 'get', return_value=task):
            status, native = self.http('/api/identify', {'key': 'board'})
        self.assertEqual(status, 502)
        self.assertEqual({field: native[field] for field in failure}, failure)
        self.assertEqual(native['device_key'], legacy['device_key'])
        self.assertEqual(native['task_id'], task['id'])

    def test_terminal_tasks_keep_the_submitting_tab_in_the_worker(self):
        for kind in ('adb-connect', 'ssh-connect'):
            for header, legacy, expected in (('tab-a', None, 'tab-a'), ('tab-b', 'old', 'tab-b'),
                                             (None, 'old', 'old'), (None, None, '')):
                with self.subTest(kind=kind, header=header, legacy=legacy):
                    seen = []
                    def connect(manager, device, payload, actor, **options):
                        seen.append((actor, device.transactions.client_id))
                        return response(200, {'ok': True, 'sid': 'fixture'})
                    body = dict(kind=kind, key='board', serial='SN1', connection_id=self.device.connection_id)
                    if legacy is not None:
                        body['client_id'] = legacy
                    headers = {'X-DeckLab-Client-Id': header} if header else {}
                    with mock.patch('decklab_core.actions.session_opener', return_value=connect):
                        code, result = self.http('/api/task-start', body, headers=headers)
                        self.assertEqual(code, 202)
                        task = result['task']['id']
                        self.wait_task(task)
                    self.assertEqual(seen, [('web', expected)])
                    self.assertEqual(self.manager.tasks.store.get(task)['state'], 'completed')

    def test_failed_ssh_task_retains_retry_account_but_no_credentials(self):
        failure = {'ok': False, 'error': 'SSH 认证失败，请填写用户和密码',
                   'code': 'ssh-authentication-failed', 'ssh_user': 'ubuntu',
                   'ssh_password': 'submitted-private-password', 'raw': 'private authentication output'}
        payload = {'kind': 'ssh-connect', 'key': 'board', 'serial': 'SN1',
                   'connection_id': self.device.connection_id, 'actor': 'web', 'client_id': 'page',
                   'ssh_user': 'ubuntu', 'ssh_password': 'submitted-private-password'}
        with mock.patch('decklab_core.task_actions.DeviceActions.execute',
                        return_value=response(502, failure)) as execute:
            code, result = self.http('/api/task-start', payload)
            self.assertEqual(code, 202)
            task_id = result['task']['id']
            self.wait_task(task_id)
        self.assertEqual(execute.call_args.args[1]['ssh_password'], 'submitted-private-password')
        code, result = self.http('/api/task?id=' + task_id)
        self.assertEqual(code, 200)
        task = result['task']
        self.assertEqual(task['state'], 'failed')
        self.assertEqual(task['result'], {'code': 'ssh-authentication-failed', 'ssh_user': 'ubuntu'})
        self.assertNotIn('submitted-private-password', json.dumps(task))
        self.assertNotIn('private authentication output', json.dumps(task))

    def test_other_ssh_failure_does_not_offer_a_credential_retry(self):
        with mock.patch('decklab_core.task_actions.DeviceActions.execute', return_value=response(502, {
                'ok': False, 'error': 'SSH 连接超时', 'ssh_user': 'ubuntu', 'ssh_password': 'private'})):
            result = self.actions.start({'kind': 'ssh-connect', 'key': 'board',
                'connection_id': self.device.connection_id}, self.device, 'web')
            self.wait_task(result.payload['task']['id'])
        task = self.manager.tasks.store.get(result.payload['task']['id'])
        self.assertEqual(task['state'], 'failed')
        self.assertIsNone(task['result'])

    def test_adb_recovery_reuses_one_request_and_requires_same_connection(self):
        connection = self.device.connection_id
        tasks = self.manager.tasks.store
        original = tasks.create('adb-connect', 'web', 'page', [{'serial': 'SN1', 'connection_id': connection}])
        boot = '12345678-1234-1234-1234-1234567890ab'
        tasks.update(original, state='failed', progress={
            'stages': [{'phase': 'adb-usb-transport-closed', 'endpoint': boot, 'at_ms': 1}]})
        payload = {'kind': 'adb-connect', 'serial': 'SN1', 'connection_id': connection,
                   'key': 'board', 'recover_from': original}
        self.assertEqual(self.actions.start(payload, self.device, 'agent').status, 403)
        with mock.patch('decklab_core.task_actions.DeviceActions.execute',
                        return_value=response(200, {'ok': True, 'sid': 'adb-new'})) as execute:
            first = self.actions.start(payload, self.device, 'web')
            self.assertEqual(first.status, 202)
            self.wait_task(first.payload['task']['id'])
            second = self.actions.start(payload, self.device, 'web')
        self.assertEqual(first.payload['task']['id'], second.payload['task']['id'])
        execute.assert_called_once()
        self.assertEqual(execute.call_args.args[0], 'adb-connect')
        self.assertEqual(execute.call_args.kwargs['recovery_boot'], boot)
        self.device.connection_id = 'another-connection'
        self.assertEqual(self.actions.start(dict(payload, connection_id=self.device.connection_id),
                                            self.device, 'web').status, 409)

    def test_ssh_network_failure_retains_selected_address_and_last_stage_without_credentials(self):
        self.store.bind({'serial': 'SN1', 'serial_source': 'device-tree'},
                        'usb', 'fake', connection_id=self.device.connection_id)
        self.device.probe_info = {'ips': ['docker0 172.17.0.1/16', 'eth0 192.0.2.23/24']}
        password = 'diagnostic-regression-password'
        with mock.patch('decklab_core.device.check_password_login',
                        return_value=(False, False, 'timeout ' + password)):
            result = self.actions.start({'kind': 'ssh-connect', 'connection_id': self.device.connection_id,
                                         'ssh_user': 'test', 'ssh_password': password}, self.device, 'web')
            task_id = result.payload['task']['id']
            self.wait_task(task_id)
        task = self.manager.tasks.store.get(task_id)
        self.assertEqual(task['state'], 'failed')
        self.assertEqual([step['phase'] for step in task['progress']['stages']],
                         ['checking-session-target', 'selecting-ssh-address', 'found-ssh-address',
                          'reading-ssh-settings', 'authenticating-ssh-explicit'])
        self.assertEqual(task['progress']['stages'][-1]['endpoint'], '192.0.2.23')
        self.assertNotIn(password, json.dumps(task))

    def test_ssh_task_saves_verified_credentials_separately_from_task_history(self):
        self.device.probe_info = {'ips': ['eth0 192.0.2.1/24']}
        self.store.bind({'serial': 'SN1', 'serial_source': 'device-tree'},
                        'usb', 'fake', connection_id=self.device.connection_id)
        password = 'verified-server-only-password'

        def session_factory(sid, ip, label, directory, **credentials):
            session = mock.Mock(sid=sid, ip=ip)
            session.ensure.return_value = True
            return session

        with mock.patch('decklab_core.device.SshSession', side_effect=session_factory), \
                mock.patch('decklab_core.device.check_password_login', return_value=(True, False, '')), \
                mock.patch.object(self.device, 'stable_dir', return_value='/unused'):
            code, result = self.http('/api/task-start', {
                'kind': 'ssh-connect', 'key': 'board', 'serial': 'SN1',
                'connection_id': self.device.connection_id, 'client_id': 'page',
                'ssh_user': 'ubuntu', 'ssh_password': password})
            self.assertEqual(code, 202)
            self.wait_task(result['task']['id'])
        code, result = self.http('/api/task?id=' + result['task']['id'])
        self.assertEqual(code, 200)
        task = result['task']
        self.assertEqual(task['state'], 'completed')
        self.assertIs(task['result']['ssh_credentials_saved'], True)
        self.assertEqual(task['result']['ssh_credentials_note'], '')
        self.assertNotIn(password, json.dumps(task))
        self.assertNotIn('ssh_password', task['result'])
        self.assertEqual(self.store.get_ssh_credentials('SN1')['ssh_password'], password)
        self.assertNotIn(password, json.dumps(self.store.get('SN1')))

    def test_confirmed_identify_task_passes_explicit_association_to_probe(self):
        association = {'nonce': 'one-time-confirmation', 'serial': 'SN1',
                       'reason': 'Verified board identity and archive ownership'}
        with mock.patch.object(self.device, 'run_probe', return_value={'ok': True, 'serial': 'SN1'}) as probe:
            result = self.start(association=association)
            self.wait_task(result.payload['task']['id'])
        self.assertEqual(result.status, 202)
        probe.assert_called_once_with(association=association, actor='web', on_stage=mock.ANY)
        task = self.manager.tasks.store.get(result.payload['task']['id'])
        self.assertEqual(task['state'], 'completed')
        self.assertEqual(task['result']['serial'], 'SN1')

    def test_invalid_or_agent_associations_are_rejected_before_task_creation(self):
        valid = {'nonce': 'one-time-confirmation', 'serial': 'SN1', 'reason': 'Verified ownership'}
        with mock.patch.object(self.device, 'run_probe') as probe:
            for association in (None, False, {}, dict(valid, reason=''), dict(valid, nonce=123),
                                dict(valid, extra='unknown'), dict(valid, reason='a' * 2049)):
                with self.subTest(association=association):
                    result = self.start(association=association)
                    self.assertEqual(result.status, 400)
            self.assertEqual(self.start(association=valid, init_boot_marker=True).status, 400)
            for association in (None, {}, valid):
                payload = {'kind': 'identify', 'connection_id': self.device.connection_id,
                           'association': association, 'actor': 'web'}
                result = self.actions.start(payload, self.device, 'agent')
                self.assertEqual(result.status, 403)
                code, _ = self.http('/api/identify', {'key': 'board', 'actor': 'agent',
                                                    'association': association})
                self.assertEqual(code, 403)
            probe.assert_not_called()
        self.assertEqual(self.manager.tasks.store.list(), [])

    def test_task_cancel_wakes_real_transaction_wait_and_preserves_client_scope(self):
        ready = threading.Event()
        scopes = []
        def probe(*, on_stage):
            with self.device.transactions.begin('probe', 10) as lease:
                scopes.append((lease.actor, lease.client_id))
                ready.set()
                with self.device.cv:
                    self.device.cv.wait_for(lease.is_set, timeout=2)
                lease.check()
        with mock.patch.object(self.device, 'run_probe', side_effect=probe):
            result = self.start()
            self.assertTrue(ready.wait(2))
            task_id = result.payload['task']['id']
            code, cancelled = self.http('/api/task-cancel', {'id': task_id, 'actor': 'web'})
            self.assertEqual(code, 200)
            self.assertTrue(cancelled['task']['cancel_requested'])
            self.assertTrue(self.manager.tasks.close())
        self.assertEqual(scopes, [('web', 'page')])
        self.assertEqual(self.manager.tasks.store.get(task_id)['state'], 'cancelled')
        self.assertIsNone(self.device.transactions.snapshot())

    def test_generation_change_between_leases_cannot_write_replacement_connection(self):
        def probe(*, on_stage):
            with self.device.transactions.begin('first', 1):
                pass
            self.device.connection_id = 'replacement'
            with self.device.transactions.begin('second', 1):
                self.fail('entered a lease on the replacement board')
        with mock.patch.object(self.device, 'run_probe', side_effect=probe):
            result = self.start()
            self.wait_task(result.payload['task']['id'])
            self.assertTrue(self.manager.tasks.close())
        task = self.manager.tasks.store.get(result.payload['task']['id'])
        self.assertEqual(task['state'], 'failed')
        self.assertIn('连接已变化', task['error'])

    def test_task_lookup_and_cancel_enforce_actor_and_all_target_scope(self):
        task_id = self.manager.tasks.store.create('identify', 'agent', '', [
            {'serial': 'SN1', 'connection_id': 'one'}, {'serial': 'SN2', 'connection_id': 'two'}])
        self.assertEqual(self.actions.query(task_id, 'other').status, 404)
        self.assertEqual(self.actions.query(task_id, 'agent', 'SN1').status, 404)
        self.assertEqual(self.actions.cancel(task_id, 'agent', 'SN1').status, 404)
        self.assertFalse(self.manager.tasks.store.get(task_id)['cancel_requested'])
        self.assertEqual(self.actions.query(actor='agent', serial='SN1').payload['tasks'], [])
        self.assertEqual(self.actions.query(task_id, 'web').status, 200)

    def test_connection_scope_cannot_read_or_cancel_different_or_mixed_targets(self):
        actor = 'shared-agent/connection'
        first = self.manager.tasks.store.create('identify', actor, '', [
            {'serial': '', 'connection_id': 'attachment-1'}])
        mixed = self.manager.tasks.store.create('file-copy', actor, '', [
            {'serial': '', 'connection_id': 'attachment-1'},
            {'serial': 'SN2', 'connection_id': 'attachment-2'}])
        self.assertEqual(self.actions.query(first, actor, connection_id='attachment-1').status, 200)
        self.assertEqual(self.actions.query(first, actor, connection_id='replacement').status, 404)
        self.assertEqual(self.actions.cancel(first, actor, connection_id='replacement').status, 404)
        self.assertEqual(self.actions.query(mixed, actor, connection_id='attachment-1').status, 404)
        self.assertEqual(self.actions.cancel(mixed, actor, connection_id='attachment-1').status, 404)
        self.assertFalse(self.manager.tasks.store.get(first)['cancel_requested'])

    def test_invalid_task_kind_connection_and_owned_input_are_rejected_before_recording(self):
        for payload in ({'kind': []}, {'kind': 'send'}, {'kind': 'identify', 'connection_id': 'old'}):
            result = self.actions.start(payload, self.device, 'web')
            self.assertIn(result.status, (400, 409))
        with self.device.transactions.actor_scope('agent'):
            self.device.transactions.claim('agent')
        result = self.start()
        self.assertEqual(result.status, 423)
        self.assertEqual(self.manager.tasks.store.list(), [])

    def test_task_context_cancel_does_not_poison_later_non_task_transaction(self):
        event = threading.Event(); event.set()
        with self.device.transactions.task_scope(event, self.device.connection_id, self.device.stop):
            with self.assertRaises(TransactionError):
                with self.device.transactions.begin('cancelled', 1):
                    pass
        with self.device.transactions.begin('ordinary', 1) as lease:
            lease.check()

    def test_revocation_cancels_active_tasks_without_depending_on_history_page(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        grants = attach_agent_grants(self.manager, Path(temporary.name) / 'agent-grants.sqlite3')
        self.addCleanup(grants.close)
        _, grant = grants.issue('device', 'SN1')
        ready = threading.Event()
        def probe(*, on_stage):
            with self.device.transactions.begin('probe', 10) as lease:
                ready.set()
                with self.device.cv:
                    self.device.cv.wait_for(lease.is_set, timeout=2)
                lease.check()
        actor = grant['actor']
        with mock.patch.object(self.device, 'run_probe', side_effect=probe):
            result = self.actions.start({'kind': 'identify', 'connection_id': self.device.connection_id},
                                        self.device, actor)
            self.assertTrue(ready.wait(2))
            with mock.patch.object(self.manager.tasks.store, 'list', side_effect=AssertionError('history page')):
                code, _ = self.http('/api/agent-revoke', {'actor': actor})
            self.assertEqual(code, 200)
            self.wait_task(result.payload['task']['id'])
        self.assertEqual(self.manager.tasks.store.get(result.payload['task']['id'])['state'], 'cancelled')

    def test_cancelled_ssh_task_closes_new_session_but_keeps_reused_session(self):
        for reused in (False, True):
            ready = threading.Event()
            session = mock.Mock(sid='task-ssh', ip='192.0.2.1', persistent=True, auto_configured=False)
            if reused:
                self.device.ssh_sessions[session.sid] = session
            def connect(**kwargs):
                self.device.ssh_sessions[session.sid] = session
                # Network connect can finish after cancellation without a serial lease.
                cancellation = self.device.transactions._local.task[0]
                ready.set()
                with self.device.cv:
                    self.device.cv.wait_for(cancellation.is_set, timeout=2)
                return session, ''
            with mock.patch.object(self.device, 'ssh_connect', side_effect=connect):
                result = self.actions.start({'kind': 'ssh-connect', 'connection_id': self.device.connection_id},
                                            self.device, 'web')
                self.assertTrue(ready.wait(2))
                task_id = result.payload['task']['id']
                self.actions.cancel(task_id)
                self.wait_task(task_id)
            self.assertEqual(self.manager.tasks.store.get(task_id)['state'], 'completed' if reused else 'cancelled')
            self.assertEqual(session.close.call_count, 0 if reused else 1)

    def test_http_missing_task_id_and_bad_pagination_are_rejected(self):
        self.assertEqual(self.http('/api/task')[0], 400)
        self.assertEqual(self.http('/api/tasks?limit=0')[0], 400)
        self.assertEqual(self.http('/api/tasks?offset=bad')[0], 400)
