"""POST /api/identify-batch: owner-only start of a batch identification.

The route only admits the request; native_batch_identify drives the slots
(tests/test_batch_identify.py). Polling and cancellation reuse /api/task and
/api/task-cancel.
"""
import hashlib
import json
import threading
import time
from types import SimpleNamespace
import unittest
from unittest import mock
from urllib.error import HTTPError
from urllib.request import Request, urlopen

from decklab_core import web
from decklab_core.control_slots import SlotScan
from decklab_core.native_batch_identify import BATCH_UNAVAILABLE
from decklab_core.native_mcp import ToolRegistry
from decklab_core.tasks import RegistryUnavailable, TaskError
import decklab_mcp as mcp
from test_connection_access import api_request, protected_connection

ROUTE = '/api/identify-batch'
PAYLOAD = {'scan': 'scan-example', 'slots': ['ctrl-example/0', 'ctrl-example/1'], 'revision': 'rev-example',
           'allow_agent': False, 'request_id': 'batch-request-0001'}
TASK = {'id': 'task-example', 'request_id': 'batch-request-0001', 'kind': 'hardware-enter-download',
        'state': 'queued', 'cancel_requested': False}


class FakeRegistry:
    supports_board = True
    supports_desktop = False
    ready = {'identify_batch': True}

    def identify_batch(self, action, **fields):  # pragma: no cover - the route never calls it directly
        raise AssertionError('the route must go through native_batch_identify.start')


def plain(response):
    """The status and body without the generic code that _json derives from the status."""
    status, body = response
    return status, {key: value for key, value in body.items() if key != 'code'}


OWNER_DOWNLOADS = {
    '/api/control-slots': dict(action='verify-slot', scan='scan', slot='example/1', revision='rev',
                               request_id='verify-owner', actor='web'),
    '/api/usb-download-resolve': dict(serial='SN-EXAMPLE-1', request_id='download-owner', actor='web'),
}


def post(url, cookie, payload, headers=None, route=ROUTE):
    request = Request(url + route, data=json.dumps(payload).encode(), headers={
        'Cookie': cookie, 'Content-Type': 'application/json', **(headers or {})})
    try:
        with urlopen(request, timeout=5) as response:
            return response.status, json.load(response)
    except HTTPError as response:
        with response:
            return response.code, json.load(response)


class IdentifyBatchRouteTests(unittest.TestCase):
    def enable(self, fixture, result=None, error=None, registry=None):
        fixture.manager.tasks.registry_owner = registry or FakeRegistry()
        # A real Go owner brings its board-ownership service; this fixture's
        # in-memory store has none, and the route takes no board lease.
        ownership = mock.patch('decklab_core.board_ownership.ownership_for', return_value=None)
        ownership.start()
        self.addCleanup(ownership.stop)
        start = mock.Mock(return_value=result or {'task': dict(TASK)}, side_effect=error)
        patcher = mock.patch('decklab_core.native_batch_identify.start', start)
        patcher.start()
        self.addCleanup(patcher.stop)
        return start

    def collector_request(self, fixture, headers, payload=PAYLOAD):
        host, port = fixture.control.RequestHandlerClass.collector_socket[:2]
        request = Request('http://%s:%d%s' % (host, port, ROUTE), data=json.dumps(payload).encode(),
                          headers={'Content-Type': 'application/json', **headers})
        try:
            with urlopen(request, timeout=5) as response:
                return response.status, json.load(response)
        except HTTPError as response:
            with response:
                return response.code, json.load(response)

    def test_owner_starts_a_batch_through_the_single_route(self):
        with protected_connection() as fixture:
            start = self.enable(fixture)
            status, result = api_request(fixture.url, ROUTE, fixture.owner_token, PAYLOAD)
            self.assertEqual(status, 200)
            self.assertEqual(result, {'task': TASK})
            start.assert_called_once_with(fixture.manager.control_slots, PAYLOAD)

    def test_control_slots_refuses_to_start_a_batch(self):
        # /api/control-slots is the wiring editor, not a second batch entry
        # point: it skips the owner check this route performs.
        with protected_connection() as fixture:
            start = self.enable(fixture)
            status, _ = api_request(fixture.url, '/api/control-slots', fixture.owner_token,
                                    dict(PAYLOAD, action='identify-batch'))
            self.assertNotEqual(status, 200)
            start.assert_not_called()

    def test_every_grant_scope_is_denied_before_the_collector(self):
        with protected_connection() as fixture:
            start = self.enable(fixture)
            tokens = [fixture.token, fixture.grant_store.issue('all')[0],
                      fixture.grant_store.issue('device', 'SN-EXAMPLE-1')[0],
                      fixture.grant_store.issue('device', 'SN-EXAMPLE-1', role='maintainer')[0]]
            for token in tokens:
                with self.subTest(token=token[:12]):
                    status, result = api_request(fixture.url, ROUTE, token, PAYLOAD)
                    self.assertEqual(status, 403)
                    self.assertEqual(set(result) - {'code'}, {'error'})
                    for route, payload in OWNER_DOWNLOADS.items():
                        self.assertEqual(api_request(fixture.url, route, token, payload)[0], 403, route)
            start.assert_not_called()

    def test_share_link_and_collaborator_are_denied_like_other_owner_routes(self):
        with protected_connection() as fixture:
            start = self.enable(fixture)
            status, share = api_request(fixture.url, '/api/share-link', fixture.owner_token, {})
            self.assertEqual(status, 200)
            share_token = share['path'].rsplit('/share/', 1)[1]
            collaborator, _ = fixture.grant_store.invite_collaborator('Operator', 'operator', False, 3600)
            for cookie in ('decklab_share=' + share_token, 'decklab_share=' + collaborator):
                with self.subTest(cookie=cookie[:20]):
                    for route, payload in OWNER_DOWNLOADS.items():
                        self.assertEqual(post(fixture.url, cookie, payload, {'Origin': fixture.url}, route)[0], 403)
                    denied = post(fixture.url, cookie, PAYLOAD, {'Origin': fixture.url})
                    self.assertEqual(denied[0], 403)
                    self.assertEqual(set(denied[1]) - {'code'}, {'error'})
                    # The same caller gets the same refusal from an existing owner route.
                    status, result = post(fixture.url, cookie, {'action': 'list'}, {'Origin': fixture.url})
                    self.assertEqual((status, result), denied)
                    status, result = post(fixture.url, cookie, PAYLOAD)
                    self.assertEqual(status, 403)
            start.assert_not_called()

    def test_collector_requires_the_owner_headers_of_a_current_control_plane(self):
        # An older control plane does not know this route and forwards share
        # or collaborator requests without X-DeckLab-Owner and X-DeckLab-Actor.
        with protected_connection() as fixture:
            start = self.enable(fixture)
            for headers in ({}, {'X-DeckLab-Actor': 'web'}, {'X-DeckLab-Owner': '1'},
                            {'X-DeckLab-Owner': '0', 'X-DeckLab-Actor': 'web'},
                            {'X-DeckLab-Owner': '1', 'X-DeckLab-Actor': 'agent/fixture'},
                            {'X-DeckLab-Owner': '1', 'X-DeckLab-Actor': 'web',
                             'X-DeckLab-Connection': fixture.device.connection_id}):
                with self.subTest(headers=headers):
                    self.assertEqual(plain(self.collector_request(fixture, headers)),
                                     (403, {'error': web.IDENTIFY_BATCH_DENIED}))
            self.assertEqual(plain(self.collector_request(fixture, {'X-DeckLab-Owner': '1', 'X-DeckLab-Actor': 'web'},
                                                          dict(PAYLOAD, actor='agent/fixture'))),
                             (403, {'error': web.IDENTIFY_BATCH_DENIED}))
            start.assert_not_called()
            status, _ = self.collector_request(fixture, {'X-DeckLab-Owner': '1', 'X-DeckLab-Actor': 'web'})
            self.assertEqual(status, 200)

    def test_python_registry_owner_returns_409(self):
        with protected_connection() as fixture:
            self.assertIsNone(fixture.manager.tasks.registry_owner)
            self.assertEqual(plain(api_request(fixture.url, ROUTE, fixture.owner_token, PAYLOAD)),
                             (409, {'error': BATCH_UNAVAILABLE}))

    def test_go_owner_without_the_batch_operation_returns_409(self):
        with protected_connection() as fixture:
            # A Go gateway older than the batch operation; the worker is never started.
            start = self.enable(fixture, registry=mock.Mock(spec=['supports_board', 'supports_desktop'],
                                                              supports_board=True, supports_desktop=False))
            self.assertEqual(plain(api_request(fixture.url, ROUTE, fixture.owner_token, PAYLOAD)),
                             (409, {'error': BATCH_UNAVAILABLE}))
            start.assert_not_called()

    def test_go_owner_without_the_ready_flag_returns_409(self):
        # An older Go gateway has the Python method but cannot decode the
        # operation; without the ready flag the route refuses before any reset.
        with protected_connection() as fixture:
            old = SimpleNamespace(supports_board=True, supports_desktop=False, identify_batch=mock.Mock(),
                                  ready={'slot_any_uart': True, 'probe_link_binding': True})
            start = self.enable(fixture, registry=old)
            self.assertEqual(plain(api_request(fixture.url, ROUTE, fixture.owner_token, PAYLOAD)),
                             (409, {'error': BATCH_UNAVAILABLE}))
            start.assert_not_called()

    def test_refusals_keep_their_status_and_blocking_task(self):
        error = TaskError('所选板卡仍被任务占用', 423)
        error.blocking_task_id = 'task-blocking'
        for raised, expected in ((TaskError('批量识别请求无效'), (400, {'error': '批量识别请求无效'})),
                                 (TaskError('接线清单已变化，请重新检测槽位', 409),
                                  (409, {'error': '接线清单已变化，请重新检测槽位'})),
                                 (error, (423, {'error': '所选板卡仍被任务占用', 'blocking_task_id': 'task-blocking'}))):
            with self.subTest(status=expected[0]), protected_connection() as fixture:
                self.enable(fixture, error=raised)
                self.assertEqual(plain(api_request(fixture.url, ROUTE, fixture.owner_token, PAYLOAD)), expected)

    def test_oversized_receipt_is_refused_with_413_not_truncated(self):
        # The Go owner refuses a slot receipt over 2 KiB, a diagnosis over
        # 4 KiB or a result over 48 KiB with 413; the route passes it on.
        with protected_connection() as fixture:
            self.enable(fixture, error=TaskError('identification batch result is too large', 413))
            self.assertEqual(plain(api_request(fixture.url, ROUTE, fixture.owner_token, PAYLOAD)),
                             (413, {'error': 'identification batch result is too large'}))

    def test_lost_registry_answer_is_reported_as_unavailable(self):
        with protected_connection() as fixture:
            self.enable(fixture, error=RegistryUnavailable())
            status, result = api_request(fixture.url, ROUTE, fixture.owner_token, PAYLOAD)
            self.assertEqual(status, 503)
            self.assertEqual(result['code'], 'registry-unavailable')


class BatchOwner:
    """The Go batch steps, with the accept refusal that matters here."""

    def __init__(self):
        self.supports_board = True
        self.supports_desktop = False
        self.ready = {'identify_batch': True}
        self.calls = []

    def identify_batch(self, action, **params):
        self.calls.append((action, params))
        if action == 'match':
            return {}
        if action == 'accept':
            if not params.get('client_id'):
                # Go's accept refuses an empty client id before storing anything.
                raise TaskError('invalid identification batch request', 400)
            return {'task_id': TASK['id'], 'replayed': False}
        raise AssertionError(action)

    def query(self, **fields):
        # Before the batch exists the MCP adapter looks up the request ID.
        raise TaskError('task not found', 404)

    def params(self, name):
        return [params for action, params in self.calls if action == name]


class FakeSlotService:
    """Only the wiring reads the MCP tool and native_batch_identify.start need."""

    def __init__(self, manager, revision):
        self.manager = manager
        self.lock = threading.RLock()
        self.in_use = set()
        self.revision = revision
        inventory = {'ctrl-example/0': {
            'number': 0, 'name': 'Fixture controller',
            'entities': {'enter-download': 'button.board_0_fastboot', 'reset': 'button.board_0_reset'}}}
        self.scans = {'scan-example': SlotScan(time.monotonic() + 60, revision, 'http://ha.example.test',
                                               'ctrl-example', 'token-example', False, inventory, {})}
        self.settings = SimpleNamespace(
            snapshot=lambda **_: {'revision': revision, 'configuration': {
                'documents': {'hardware': {'home_assistant': {}}}}},
            serial_controller_numbers=lambda: {})

    def execute(self, payload):
        action = payload.get('action')
        if action == 'list':
            return {'revision': self.revision, 'connections': ['http://ha.example.test'],
                    'controllers': [{'id': 'ctrl-example', 'origin': 'http://ha.example.test',
                                     'credential_saved': True}]}
        if action == 'discover':
            return {'revision': self.revision, 'scan': 'scan-example',
                    'slots': [{'key': 'ctrl-example/0', 'present': True}]}
        raise AssertionError('unexpected control-slots action ' + str(action))


class BatchToolRouteTests(unittest.TestCase):
    def test_mcp_tool_reaches_accept_with_a_client_id(self):
        self._check_batch_client(via_mcp=True)

    def test_http_without_a_client_header_uses_the_request_id(self):
        self._check_batch_client(via_mcp=False)

    def _check_batch_client(self, *, via_mcp):
        from decklab_core import native_batch_identify as batch
        with protected_connection() as fixture:
            owner = BatchOwner()
            fixture.manager.tasks.registry_owner = owner
            service = FakeSlotService(fixture.manager, 'r' * 64)
            fixture.manager.control_slots = service
            fixture.manager.hardware = SimpleNamespace(document={'home_assistant': {}})
            ownership = mock.patch('decklab_core.board_ownership.ownership_for', return_value=None)
            ownership.start()
            self.addCleanup(ownership.stop)
            started = []

            def start_owned(actor, client, accept, store, run, worker_name=''):
                started.append((actor, client))
                task_id, _ = accept(0, 4, False)
                return {'id': task_id, 'request_id': 'batch-request-0001',
                        'kind': 'hardware-enter-download', 'state': 'queued', 'cancel_requested': False,
                        'targets': [{'serial': '', 'connection_id': task_id}]}

            with mock.patch.object(fixture.manager.tasks, 'start_owned', side_effect=start_owned), \
                    mock.patch('decklab_core.flash_tasks._discovery',
                               return_value=SimpleNamespace(argv=('executor',))), \
                    mock.patch.object(batch, 'executor_capabilities', return_value=('eeprom_identity',)):
                if via_mcp:
                    adapter = mcp.Adapter(mcp.Settings(url=fixture.url))
                    result = ToolRegistry(adapter).call(
                        'identify_boards_at_control_slots',
                        {'controller': 'ctrl-example', 'slots': [0], 'request_id': 'batch-request-0001', 'restore_os': True},
                        'Bearer ' + fixture.owner_token, owner=True)
                    reply = result['structuredContent']
                    expected = adapter.client(fixture.owner_token).client_id
                    self.assertRegex(expected, r'^mcpc-[0-9a-f]{16}$')
                else:
                    code, reply = api_request(fixture.url, ROUTE, fixture.owner_token,
                                              dict(PAYLOAD, revision=service.revision, slots=['ctrl-example/0'],
                                                   restore_os=True))
                    self.assertEqual(code, 200, reply)
                    expected = 'batch-' + hashlib.sha256(b'batch-request-0001').hexdigest()[:24]
            self.assertEqual(reply['task']['request_id'], 'batch-request-0001')
            self.assertEqual(owner.params('accept')[0]['client_id'], expected)
            self.assertIs(owner.params('accept')[0]['restore_os'], True)
            self.assertEqual(started, [('web', expected)])


if __name__ == '__main__':
    unittest.main()
