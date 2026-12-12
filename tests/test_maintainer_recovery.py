"""Board maintainers recover holds on their boards; center-allocation holds stay with the center.

The Web edge and collector run as in-process handlers with fake recovery
backends and a temporary registry. No board, USB device or station is used.
"""
import io
import json
import pathlib
import sys
import tempfile
import threading
import unittest
from types import SimpleNamespace
from unittest import mock

ROOT = pathlib.Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT))

from decklab_core import control_server as control
from decklab_core import maintainer_recovery as recovery
from decklab_core import web as collector
from decklab_core.agent_grants import AgentGrantStore
from decklab_core.results import response
from decklab_core.storage import Store
from decklab_core.tasks import TaskError, TaskManager

BOARD, OTHER = 'BOARD-FIXTURE-1', 'BOARD-FIXTURE-2'
TASK, FLEET_TASK = 'a' * 24, 'b' * 24
STRANDED = '9' * 24
FLEET_LEASE = 'c' * 32


class EdgeTests(unittest.TestCase):
    """The Web edge decides who is a maintainer and pins device grants to their board."""

    def setUp(self):
        self.store = AgentGrantStore(':memory:')
        self.addCleanup(self.store.close)

    def handler(self, route, method='POST', payload=None, headers=None):
        handler = control.ControlHandler.__new__(control.ControlHandler)
        handler.server = SimpleNamespace()
        handler.path = route
        handler.command, handler.auth_token, handler.grant_store, handler.require_login = method, 'owner', self.store, True
        body = json.dumps(payload or {}).encode() if method == 'POST' else b''
        handler.headers = {'Content-Type': 'application/json', 'Content-Length': str(len(body)), **(headers or {})}
        handler.rfile = io.BytesIO(body)
        handler.wfile = io.BytesIO()
        handler.send_response = mock.Mock()
        handler.send_header = mock.Mock()
        handler.end_headers = mock.Mock()
        handler.static_root = str(ROOT)
        return handler

    def forward(self, route, credential, payload=None, method='POST'):
        handler = self.handler(route, method, payload, credential)
        connection = mock.Mock()
        lookup = json.dumps({'task': {'id': TASK, 'kind': 'adb-command'}}).encode()
        reply = lookup if route.startswith('/api/task?') else b'{"ok":true}'
        connection.getresponse.return_value = mock.Mock(status=200, read=mock.Mock(side_effect=[reply, b'']))
        if route in ('/api/task-recovery', '/api/flash-recovery') and not handler._owner_authorized():
            connection.getresponse.side_effect = [mock.Mock(status=200, read=mock.Mock(side_effect=[lookup, b''])),
                                                  connection.getresponse.return_value]
        with mock.patch.object(handler, '_collector_connection', return_value=connection) as upstream:
            handler.do_POST() if method == 'POST' else handler.do_GET()
        status = handler.send_response.call_args.args[0]
        if not upstream.called:
            return status, None, None
        call = connection.request.call_args
        body = call.kwargs.get('body')
        return status, call.kwargs['headers'], json.loads(body) if body else None

    def member(self, role):
        token, _ = self.store.invite_collaborator(role, role, False, 3600)
        return {'Cookie': 'decklab_share=' + token}

    def grant(self, scope, role, serial=''):
        token, grant = self.store.issue(scope, serial, role=role)
        return {'Authorization': 'Bearer ' + token}, grant

    def test_only_maintainers_reach_recovery_routes_with_an_attributed_scope(self):
        routes = (('/api/task-recovery', {'id': TASK, 'expected_updated': 1.0,
                                          'process_stopped_confirmed': True, 'reason': 'stopped'}),
                  ('/api/input-release', {'key': 'board-key', 'scope': 'board', 'expected_generation': 3,
                                          'process_stopped_confirmed': True, 'reason': 'stopped'}),
                  ('/api/flash-recovery', {'key': 'board-key', 'id': TASK, 'attempt_id': TASK,
                                           'confirm_stopped': True, 'reason': 'stopped'}),
                  ('/api/image-prepare', {'action': 'recover', 'task_id': TASK, 'attempt_id': TASK,
                                          'confirm_stopped': True, 'reason': 'stopped'}))
        device, device_grant = self.grant('device', 'maintainer', BOARD)
        station, station_grant = self.grant('all', 'maintainer')
        maintainer = self.member('maintainer')
        for route, payload in routes:
            with self.subTest(route=route):
                status, headers, body = self.forward(route, device, payload)
                self.assertEqual(status, 200)
                self.assertEqual(json.loads(headers[recovery.RECOVERY_HEADER]),
                                 {'actor': device_grant['actor'], 'serial': BOARD})
                self.assertEqual((body['actor'], body['serial']), (device_grant['actor'], BOARD))
                status, headers, _ = self.forward(route, station, payload)
                self.assertEqual(json.loads(headers[recovery.RECOVERY_HEADER]),
                                 {'actor': station_grant['actor'], 'serial': ''})
                status, headers, body = self.forward(route, maintainer, payload)
                self.assertEqual(status, 200)
                principal = json.loads(headers[recovery.RECOVERY_HEADER])
                self.assertTrue(principal['actor'].startswith('collaborator/'))
                self.assertEqual((principal['serial'], body['actor']), ('', 'web'))
                status, headers, _ = self.forward(route, {'Authorization': 'Bearer owner'}, payload)
                self.assertEqual(status, 200)
                self.assertNotIn(recovery.RECOVERY_HEADER, headers)
                denied = [self.member('operator'), self.member('observer'),
                          self.grant('device', 'operator', BOARD)[0], self.grant('all', 'observer')[0]]
                for credential in denied:
                    status, forwarded, _ = self.forward(route, credential, payload)
                    self.assertEqual(status, 403, credential)
                    self.assertIsNone(forwarded)

    def test_connection_grants_and_injected_headers_gain_nothing(self):
        token, _ = self.store.issue('connection', key='pending', connection_id='attachment-1', role='maintainer')
        status, forwarded, _ = self.forward('/api/task-recovery', {'Authorization': 'Bearer ' + token},
                                            {'id': TASK, 'expected_updated': 1.0})
        self.assertEqual((status, forwarded), (403, None))
        operator, _ = self.grant('device', 'operator', BOARD)
        forged = {**operator, recovery.RECOVERY_HEADER: json.dumps({'actor': 'collaborator/' + '0' * 16, 'serial': ''})}
        status, headers, _ = self.forward('/api/input-release', forged,
                                          {'key': 'board-key', 'scope': 'board', 'execution_lease':
                                           {'id': 'd' * 32, 'generation': 1, 'token': 'x' * 43}})
        self.assertEqual(status, 200)
        self.assertNotIn(recovery.RECOVERY_HEADER, headers)

    def test_maintainers_may_read_a_task_on_their_board_for_review(self):
        device, grant = self.grant('device', 'maintainer', BOARD)
        status, headers, _ = self.forward('/api/task?id=' + TASK + '&serial=' + OTHER, device, method='GET')
        self.assertEqual(status, 200)
        self.assertEqual(json.loads(headers[recovery.RECOVERY_HEADER])['serial'], BOARD)
        query = control.urlparse(self.last_path(device)).query
        self.assertIn('serial=' + BOARD, query)
        self.assertNotIn(OTHER, query)
        operator, _ = self.grant('device', 'operator', BOARD)
        _, headers, _ = self.forward('/api/task?id=' + TASK, operator, method='GET')
        self.assertNotIn(recovery.RECOVERY_HEADER, headers)

    def last_path(self, credential):
        handler = self.handler('/api/task?id=' + TASK, 'GET', None, credential)
        connection = mock.Mock()
        connection.getresponse.return_value = mock.Mock(status=200, read=mock.Mock(side_effect=[b'{}', b'']))
        with mock.patch.object(handler, '_collector_connection', return_value=connection):
            handler.do_GET()
        return connection.request.call_args.args[1]


class CollectorTests(unittest.TestCase):
    """The collector checks scope and center holds, then runs the owner recovery."""

    def setUp(self):
        folder = tempfile.TemporaryDirectory()
        self.addCleanup(folder.cleanup)
        self.store = Store(str(pathlib.Path(folder.name) / 'registry.sqlite3'))
        self.addCleanup(self.store.db.close)
        with self.store.db:
            for serial in (BOARD, OTHER):
                self.store.db.execute('INSERT INTO boards VALUES(?,?,?,?,?,?,?)', (serial, serial, '{}', 0, 0, '', ''))
            self.store.db.execute("INSERT INTO fleet_claims VALUES(?,?,?,?,?)",
                                  (FLEET_LEASE, BOARD, 'conn-1', 'fleet/project/alloc', 1))
            self.store.db.execute("INSERT INTO tasks VALUES(?,?,?,?,?,?,?,?,?,?,?)",
                                  (FLEET_TASK, 'adb-command', 'shared-agent/' + '1' * 16, '', 'failed', '{}',
                                   json.dumps({'cleanup_confirmed': False}), '', 0, 1, 0))
            self.store.db.execute('INSERT INTO flash_details VALUES(?,?,?)',
                                  (FLEET_TASK, json.dumps({'board_lease_id': FLEET_LEASE}), 0))
        self.tasks = {
            TASK: {'id': TASK, 'kind': 'adb-command', 'actor': 'shared-agent/' + '2' * 16, 'board_targets': [BOARD],
                   'updated': 1.0, 'flash_targets': [{'target_id': 'e' * 24, 'generation': 'f' * 24}],
                   'flash': {'attempt_id': TASK}},
            FLEET_TASK: {'id': FLEET_TASK, 'kind': 'adb-command', 'actor': 'shared-agent/' + '1' * 16,
                         'board_targets': [BOARD], 'updated': 1.0},
            'd' * 24: {'id': 'd' * 24, 'kind': 'image-prepare', 'actor': 'web', 'board_targets': [OTHER], 'updated': 1.0},
            STRANDED: {'id': STRANDED, 'kind': 'image-prepare', 'actor': 'shared-agent/' + '2' * 16,
                       'state': 'running', 'board_targets': [BOARD], 'updated': 2.0},
        }
        store = SimpleNamespace(get=lambda task_id: dict(self.tasks[task_id]) if task_id in self.tasks
                                else (_ for _ in ()).throw(TaskError('task not found', 404)))
        self.registry = mock.Mock()
        self.tasks_runtime = SimpleNamespace(store=store, registry_owner=self.registry, _lock=threading.RLock(),
                                             _active=set())
        self.tasks_runtime.recover_native_operation = (
            lambda *args: TaskManager.recover_native_operation(self.tasks_runtime, *args) or self.tasks[args[0]])
        self.tasks_runtime.force_terminate = (
            lambda *args: TaskManager.force_terminate(self.tasks_runtime, *args) or self.tasks[args[0]])
        # The collector opens the same grant store as the Web edge; none of
        # these actors redeemed a center maintenance ticket.
        self.grants = AgentGrantStore(':memory:')
        self.addCleanup(self.grants.close)
        self.manager = SimpleNamespace(store=self.store, tasks=self.tasks_runtime, lock=threading.RLock(),
                                       agent_grants=self.grants)
        patcher = mock.patch.object(collector, 'MGR', self.manager)
        patcher.start()
        self.addCleanup(patcher.stop)

    def post(self, route, payload, principal=None, actor=None):
        handler = collector.Handler.__new__(collector.Handler)
        handler.path = route
        body = json.dumps(payload).encode()
        handler.headers = {'Content-Length': str(len(body))}
        if principal is not None:
            handler.headers[recovery.RECOVERY_HEADER] = recovery.header_value(principal)
        handler.rfile = io.BytesIO(body)
        handler.wfile = io.BytesIO()
        handler.send_response = mock.Mock()
        handler.send_header = mock.Mock()
        handler.end_headers = mock.Mock()
        handler._post_payload(route, dict(payload, actor=actor or (principal or {}).get('actor', 'web')))
        return handler.send_response.call_args.args[0], json.loads(handler.wfile.getvalue())

    def events(self):
        return [tuple(row) for row in self.store.db.execute(
            "SELECT serial,actor,detail FROM events WHERE action='maintainer-recovery' ORDER BY id")]

    def task_recovery(self, principal, task_id=TASK, reason='original process stopped'):
        actor = 'web' if principal['actor'].startswith('collaborator/') else principal['actor']
        return self.post('/api/task-recovery', {'id': task_id, 'expected_updated': 1.0,
                                                'process_stopped_confirmed': True, 'reason': reason},
                         principal, actor)

    def test_task_hold_on_an_authorized_board_recovers_as_owner_and_audits_the_maintainer(self):
        agent = {'actor': 'shared-agent/' + '3' * 16, 'serial': BOARD}
        status, reply = self.task_recovery(agent)
        self.assertEqual(status, 200, reply)
        self.assertEqual(reply['recovered_by'], agent['actor'])
        self.assertEqual(self.registry.recover_operation.call_args.kwargs['actor'], 'web')
        self.assertEqual(self.events(), [(BOARD, agent['actor'], 'task %s: original process stopped' % TASK)])
        member = {'actor': 'collaborator/' + '4' * 16, 'serial': ''}
        self.assertEqual(self.task_recovery(member)[0], 200)
        self.assertEqual(self.events()[-1][1], member['actor'])

    def test_unauthorized_board_center_hold_and_missing_reason_are_refused(self):
        status, reply = self.task_recovery({'actor': 'shared-agent/' + '3' * 16, 'serial': OTHER})
        self.assertEqual((status, reply['error']), (403, '只能恢复授权板卡上的占用'))
        status, reply = self.task_recovery({'actor': 'shared-agent/' + '3' * 16, 'serial': BOARD}, FLEET_TASK)
        self.assertEqual((status, reply['error']), (403, recovery.CENTER_HOLD))
        status, _ = self.task_recovery({'actor': 'shared-agent/' + '3' * 16, 'serial': BOARD}, reason=' ')
        self.assertEqual(status, 400)
        self.tasks[TASK]['actor'] = 'fleet/project/alloc'
        self.assertEqual(self.task_recovery({'actor': 'collaborator/' + '4' * 16, 'serial': ''})[0], 403)
        self.registry.recover_operation.assert_not_called()
        self.assertEqual(self.events(), [])

    def test_maintainer_reads_another_actor_task_only_while_it_awaits_recovery(self):
        agent = {'actor': 'shared-agent/' + '3' * 16, 'serial': BOARD}

        def read(principal, task):
            handler = collector.Handler.__new__(collector.Handler)
            handler.path = '/api/task?id=%s&serial=%s' % (TASK, principal['serial'] or BOARD)
            handler.headers = {'X-DeckLab-Actor': principal['actor'],
                               recovery.RECOVERY_HEADER: recovery.header_value(principal)}
            handler.wfile = io.BytesIO()
            handler.send_response, handler.send_header, handler.end_headers = mock.Mock(), mock.Mock(), mock.Mock()

            def query(task_id, actor, *args, **kwargs):
                if actor != 'web' and actor != task['actor']:
                    return response(404, {'error': 'task not found'})
                return response(200, {'task': task})
            with mock.patch.object(collector.TaskActions, 'query', side_effect=query):
                handler.do_GET()
            return handler.send_response.call_args.args[0]

        finished = dict(self.tasks[TASK], state='completed', result={'cleanup_confirmed': True})
        pending = dict(self.tasks[TASK], state='failed', result={'cleanup_confirmed': False})
        self.assertEqual(read(agent, finished), 404)
        self.assertEqual(read(agent, pending), 200)
        self.assertEqual(read(agent, dict(pending, board_targets=[OTHER])), 404)
        self.assertEqual(read(agent, dict(pending, result={'cleanup_confirmed': False,
                                                           'recovery_confirmation': {'confirmed_stopped': True}})), 404)

    def test_a_principal_must_match_the_request_actor(self):
        status, _ = self.post('/api/task-recovery', {'id': TASK, 'expected_updated': 1.0,
                                                     'process_stopped_confirmed': True, 'reason': 'stopped'},
                              {'actor': 'shared-agent/' + '3' * 16, 'serial': BOARD}, 'shared-agent/' + '5' * 16)
        self.assertEqual(status, 403)
        self.registry.recover_operation.assert_not_called()

    def test_board_lease_flash_case_and_image_holds_follow_the_same_rules(self):
        agent = {'actor': 'shared-agent/' + '3' * 16, 'serial': BOARD}
        ownership = mock.Mock()
        ownership.current.return_value = {'id': 'f' * 32, 'actor': 'shared-agent/' + '2' * 16, 'generation': 3}
        ownership.recover.return_value = {'ok': True, 'input_owner': None}
        device = SimpleNamespace(serial=BOARD)
        handler = collector.Handler.__new__(collector.Handler)
        handler.wfile = io.BytesIO()
        handler.headers = {recovery.RECOVERY_HEADER: recovery.header_value(agent)}
        handler.send_response, handler.send_header, handler.end_headers = mock.Mock(), mock.Mock(), mock.Mock()
        lease = {'scope': 'board', 'expected_generation': 3, 'process_stopped_confirmed': True, 'reason': 'lease stopped'}
        with mock.patch('decklab_core.board_ownership.ownership_for', return_value=ownership):
            handler._input_lease_post('/api/input-release', lease, device, agent['actor'])
            self.assertEqual(handler.send_response.call_args.args[0], 200)
            self.assertEqual(ownership.recover.call_args.args[:2], (BOARD, 'web'))
            ownership.current.return_value = {'id': FLEET_LEASE, 'actor': 'fleet/project/alloc', 'generation': 4}
            ownership.recover.reset_mock()
            handler._input_lease_post('/api/input-release', dict(lease, expected_generation=4), device, agent['actor'])
            self.assertEqual(handler.send_response.call_args.args[0], 403)
            ownership.recover.assert_not_called()

        flash = mock.Mock()
        flash.recovery.return_value = response(200, {'ok': True, 'task': self.tasks[TASK]})
        recover = {'id': TASK, 'attempt_id': TASK, 'confirm_stopped': True, 'reason': 'flash stopped',
                   'target_id': 'e' * 24, 'target_generation': 'f' * 24, 'serial': BOARD}
        with mock.patch.object(collector, 'FlashActions', return_value=flash):
            result = handler._flash_recovery(recover, None, agent['actor'], flash)
            self.assertEqual(result.status, 200, result.payload)
            self.assertEqual(flash.recovery.call_args.args[2], 'web')
            stale = handler._flash_recovery(dict(recover, target_generation='0' * 24), None, agent['actor'], flash)
            self.assertEqual(stale.status, 409)
            # Board case and team runs use the board route without a USB target.
            case = {key: recover[key] for key in ('id', 'attempt_id', 'confirm_stopped', 'reason', 'serial')}
            self.assertEqual(handler._flash_recovery(case, device, agent['actor'], flash).status, 200)
            other = dict(agent, serial=OTHER)
            handler.headers = {recovery.RECOVERY_HEADER: recovery.header_value(other)}
            self.assertEqual(handler._flash_recovery(case, device, other['actor'], flash).status, 403)
        self.assertEqual(flash.recovery.call_count, 2)

        image = mock.Mock()
        image.request.return_value = response(200, {'ok': True})
        payload = {'action': 'recover', 'task_id': 'd' * 24, 'attempt_id': 'x', 'confirm_stopped': True, 'reason': 'cache'}
        with mock.patch('decklab_core.image_preparation.for_manager', return_value=image):
            self.assertEqual(self.post('/api/image-prepare', payload, other)[0], 200)
            self.assertEqual(image.request.call_args.args[1], 'web')
            image.request.reset_mock()
            self.assertEqual(self.post('/api/image-prepare', payload, agent)[0], 403)
            image.request.assert_not_called()
        self.assertEqual([row[1] for row in self.events()], [agent['actor']] * 3 + [other['actor']])

    def test_a_refused_board_lease_reply_names_the_blocking_task(self):
        from decklab_core.transactions import TransactionError

        blocker = 'c' * 24
        ownership = mock.Mock()

        def refuse(*args, **kwargs):
            error = TransactionError('busy', 'board operation or recovery hold is active', 423)
            error.blocking_task_id = blocker
            raise error

        ownership.release.side_effect = refuse
        device = SimpleNamespace(serial=BOARD)
        handler = collector.Handler.__new__(collector.Handler)
        handler.wfile = io.BytesIO()
        handler.headers = {}
        handler.send_response, handler.send_header, handler.end_headers = mock.Mock(), mock.Mock(), mock.Mock()
        lease = {'scope': 'board',
                 'execution_lease': {'id': 'f' * 32, 'generation': 1, 'token': 't' * 32}}
        with mock.patch('decklab_core.board_ownership.ownership_for', return_value=ownership):
            handler._input_lease_post('/api/input-release', lease, device, 'web')
        self.assertEqual(handler.send_response.call_args.args[0], 423)
        body = json.loads(handler.wfile.getvalue())
        self.assertEqual((body['ok'], body['code'], body['blocking_task_id']), (False, 'busy', blocker))


class ToolExposureTests(unittest.TestCase):
    def test_recovery_tools_follow_the_maintainer_role(self):
        import decklab_mcp as mcp
        from decklab_core.collaboration import MAINTAINER_RECOVERY_TOOLS, ROLE_TOOLS
        self.assertTrue(MAINTAINER_RECOVERY_TOOLS <= ROLE_TOOLS['maintainer'])
        self.assertFalse(MAINTAINER_RECOVERY_TOOLS & (ROLE_TOOLS['operator'] | mcp.OWNER_TOOLS))
        for scope in ('device:maintainer', 'all:maintainer', 'owner'):
            self.assertFalse(MAINTAINER_RECOVERY_TOOLS & mcp.tool_exclusions(scope), scope)
        for scope in ('connection:maintainer', 'device:operator', 'all:observer', 'device'):
            self.assertTrue(MAINTAINER_RECOVERY_TOOLS <= mcp.tool_exclusions(scope), scope)




class NativeRegistryTests(unittest.TestCase):
    """Production collectors run with the Go registry and no local Store."""

    def manager(self, center_hold):
        owner = mock.Mock()
        owner.board_lease.return_value = {'input_owner': None, **({'center_hold': True} if center_hold else {})}
        journal = mock.Mock()
        return SimpleNamespace(store=None, terminal_registry=journal, tasks=SimpleNamespace(registry_owner=owner)), owner, journal

    def test_the_registry_answers_center_holds_and_the_audit_uses_the_native_journal(self):
        principal = {'actor': 'shared-agent/' + '1' * 16, 'serial': BOARD}
        task = {'id': TASK, 'actor': principal['actor'], 'board_targets': [BOARD]}
        manager, owner, journal = self.manager(False)
        self.assertEqual(recovery.authorize(manager, principal, [BOARD], task=task), [BOARD])
        owner.board_lease.assert_called_once_with('status', serial=BOARD, actor='web', client_id='',
                                                  center_hold=True, task_id=TASK)
        recovery.audit(manager, principal, [BOARD], 'flash-recovery', TASK, 'script stopped')
        journal.event.assert_called_once_with(BOARD, principal['actor'], 'maintainer-recovery',
                                              'flash-recovery %s: script stopped' % TASK)
        # A delegated task that ran under a center claim stays with the center
        # even after the center lease on the board was released.
        manager, owner, _ = self.manager(True)
        with self.assertRaisesRegex(TaskError, '中心'):
            recovery.authorize(manager, principal, [BOARD], task=task)
        # Work of a maintainer the center delegated through a ticket stays
        # with that maintainer; another maintainer of the board is refused.
        delegated = dict(task, actor='shared-agent/' + '2' * 16)
        manager, owner, _ = self.manager(False)
        manager.agent_grants = mock.Mock(center_actor=lambda actor: actor == delegated['actor'])
        with self.assertRaisesRegex(TaskError, '中心'):
            recovery.authorize(manager, principal, [BOARD], task=delegated)
        own = {'actor': delegated['actor'], 'serial': BOARD}
        self.assertEqual(recovery.authorize(manager, own, [BOARD], task=delegated), [BOARD])
        manager, owner, _ = self.manager(False)
        owner.board_lease.side_effect = TaskError('registry unavailable', 503)
        with self.assertRaises(TaskError) as unavailable:
            recovery.authorize(manager, principal, [BOARD], task=task)
        self.assertEqual(unavailable.exception.status, 503)


class ForceTerminationTests(unittest.TestCase):
    """An operator ends a task whose worker stopped without its final receipt."""

    setUp = CollectorTests.setUp
    post = CollectorTests.post
    task_recovery = CollectorTests.task_recovery
    events = CollectorTests.events

    def force(self, principal, task_id=STRANDED, reason='worker stopped without a receipt', **extra):
        actor = 'web' if principal is None or principal['actor'].startswith('collaborator/') else principal['actor']
        payload = {'id': task_id, 'expected_updated': 2.0, 'process_stopped_confirmed': True,
                   'reason': reason, 'force': True, 'actor': actor}
        payload.update(extra)
        return self.post('/api/task-recovery', payload, principal, actor)

    def test_maintainer_ends_a_stranded_task_in_scope(self):
        self.registry.recover_operation.reset_mock()
        agent = {'actor': 'shared-agent/' + '3' * 16, 'serial': BOARD}
        status, reply = self.force(agent)
        self.assertEqual(status, 200, reply)
        self.assertEqual(self.registry.recover_operation.call_args.kwargs,
                         {'task_id': STRANDED, 'actor': 'web', 'expected_updated': 2.0, 'stopped': True,
                          'reason': 'worker stopped without a receipt', 'worker_active': False, 'force': True})
        self.assertEqual(self.events(), [(BOARD, agent['actor'], 'task %s: worker stopped without a receipt' % STRANDED)])

    def test_a_live_worker_finished_task_and_bad_flag_are_refused(self):
        agent = {'actor': 'shared-agent/' + '3' * 16, 'serial': BOARD}
        self.tasks_runtime._active.add(STRANDED)
        self.addCleanup(self.tasks_runtime._active.discard, STRANDED)
        status, reply = self.force(agent)
        self.assertEqual((status, reply['error']), (409, 'task worker is still active; cancel it first'))
        self.registry.recover_operation.assert_not_called()
        self.tasks_runtime._active.discard(STRANDED)
        status, reply = self.force(agent, task_id=TASK)
        self.assertEqual((status, reply['error']), (409, 'task is already finished; confirm its recovery instead'))
        status, _ = self.force(agent, force='yes')
        self.assertEqual(status, 400)
        status, reply = self.force({'actor': 'shared-agent/' + '3' * 16, 'serial': OTHER})
        self.assertEqual(status, 403)
        self.registry.recover_operation.assert_not_called()


if __name__ == '__main__':
    unittest.main()
