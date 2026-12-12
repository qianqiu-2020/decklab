"""One-click download of a board with no serial console, with mocked owner and controller."""
from types import SimpleNamespace
import threading
import unittest
from unittest.mock import Mock, patch

from decklab_core.tasks import RegistryUnavailable, TaskCancelled, TaskError

TASK = 'a' * 24
CHILD = 'b' * 24
SERIAL = 'SN-EXAMPLE-1'
REQUEST = 'usb-download-fixture'


def _row(target_id, mode, address=10, serial=None):
    return {'id': target_id, 'generation': 'g' * 24, 'serial': serial, 'seen': 1.0, 'present': True,
            'document': {'device': {'port_path': [1, 2, 3], 'usb_address': address}, 'mode': mode,
                         'endpoint': '1.2.3'}}


def _presence(target_id, serial, endpoint='1.2.3', mode='loader'):
    row = _row(target_id, mode)
    return {'id': target_id, 'generation': row['generation'], 'serial': serial, 'seen': 1.0, 'present': True,
            'document': {'device': row['document']['device'], 'mode': mode, 'endpoint': endpoint}}


class FakeCommand:
    provider = 'home-assistant'

    def __init__(self, behavior='ack', needs_console=False, cleanup_failure=False):
        self.behavior, self.needs_console = behavior, needs_console
        self.cleanup_failure = cleanup_failure

    def bind(self, target):
        if self.needs_console and not (target.dev and target.by_path):
            raise TaskError('configured helper requires a current serial attachment', 409)
        return self

    def run(self, check, cleanup_failed=None, outcome=None, **params):
        outcome('issued')
        if self.behavior == 'offline':
            raise TaskError('槽位实体不可用，请检查控制器连接', 409)
        if self.behavior == 'lost':
            outcome('unknown')
            raise TaskError('控制器回执无效，操作结果未知', 502)
        outcome('acknowledged')
        if self.cleanup_failure and cleanup_failed is not None:
            cleanup_failed()
        return {}


class ExternalCommand(FakeCommand):
    """An external driver acknowledges with its own receipt and exit status."""
    provider = 'external'

    def __init__(self):
        super().__init__()
        self.driver = SimpleNamespace(id='driver-1')
        self.slot = 0

    def run(self, check, cleanup_failed=None, outcome=None, **params):
        outcome('issued')
        outcome('acknowledged')
        return {'exit_code': 0, 'duration_ms': 12, 'driver_receipt_id': 'r' * 24}


class FakeOwner:
    supports_board = True

    def __init__(self, *, ready=True, candidates=(), rows=(), replay=None, refuse=None):
        self.ready = {'usb_only_download': True} if ready else {}
        self.candidates = list(candidates)
        self.rows = list(rows)
        self.replay = replay
        self.refuse = refuse or {}
        self.calls = []
        self.published = None
        self.stopped = []

    def control_download(self, action, **params):
        self.calls.append((action, params))
        if action in self.refuse:
            raise self.refuse[action]
        if action == 'candidate':
            row = self.candidates.pop(0) if self.candidates else None
            return {'target': row, 'require_uart': True}
        if action == 'publish':
            if params.get('strong_serial') is not True:
                raise TaskError('download target identity does not match the original board', 409)
            self.published = params
            return {'flash_target': {'serial': SERIAL, 'target_id': params['target_id'],
                                     'target_generation': params['generation']}}
        if action == 'stopped':
            self.stopped.append(params)
        return {'changed': True}

    def flash_observation(self, action, **params):
        if action != 'presence':
            raise AssertionError(action)
        return self.rows

    def match_board_request(self, actor, request_id, digest, *, kind=None):
        return self.replay


class FakeStore:
    def __init__(self):
        self.records = {}
        self.started = []

    def request_digest(self, document):
        return 'd' * 64

    def get(self, task_id):
        return self.records.get(task_id, {'id': task_id, 'state': 'running', 'result': {}})

    def start_board(self, kind, actor, client, serial, run, **params):
        self.started.append({'kind': kind, 'actor': actor, 'client': client, 'serial': serial, 'run': run, **params})
        return {'id': TASK, 'kind': kind, 'state': 'running', 'actor': actor}


class FakeHardware:
    def __init__(self, command, wiring=True):
        self._command, self._wiring = command, wiring
        self.document = {}
        self.serial_controller_routes = {}

    def command(self, serial, action, actor):
        if self._command is None:
            raise TaskError('hardware action is not configured for this board', 404)
        return self._command

    def wiring(self, serial):
        return {'name': 'controller', 'number': 0} if self._wiring else None


def manager(owner, *, console=None, command=FakeCommand(), wiring=True, board=True, conflict=False,
            devices=None):
    store = FakeStore()
    result = SimpleNamespace(
        lock=threading.RLock(),
        boards={SERIAL: SimpleNamespace(connection=console)},
        devices={} if devices is None else devices,
        board_registry=SimpleNamespace(
            get=lambda serial: {'serial': serial} if board and serial == SERIAL else None,
            has_conflict=lambda serial: conflict),
        hardware=FakeHardware(command, wiring),
        tasks=SimpleNamespace(registry_owner=owner, store=store, start_board=store.start_board))
    return result


class Context:
    def __init__(self, cancelled=False):
        self.id = TASK
        self.cancelled = threading.Event()
        if cancelled:
            self.cancelled.set()
        self.stages, self.updates, self.issued_count, self.progress_calls = [], [], 0, []
        self.cleanup_failures = []
        self.store = SimpleNamespace(update=self.update)

    def check(self):
        if self.cancelled.is_set():
            raise TaskCancelled('task cancelled')

    def stage(self, phase, endpoint=None, *, done=0, total=0):
        self.stages.append(phase)

    def issued(self, result=None):
        self.issued_count += 1

    def mark_outcome(self, value):
        self.updates.append(('outcome', value))

    def retain_cleanup_failure(self, serial):
        self.cleanup_failures.append(serial)

    def update(self, task_id, **document):
        self.updates.append(document)
        return True

    def progress(self, done, total, phase='', **details):
        self.progress_calls.append((done, total, phase))


class FakeDiscovery:
    def __init__(self, available=True):
        self.available = available
        self.refreshes = 0
        self.argv = ('executor',)
        self.executor = SimpleNamespace()

    def refresh(self):
        self.refreshes += 1
        return {'available': self.available, 'targets': []}


class FakeReader:
    """Stand-in for native_flash_identity.EEPROMTask during a worker test."""

    world = None

    def __init__(self, discovery, binding, actor, *, expected_serial=None):
        self.discovery, self.binding, self.actor = discovery, binding, actor
        self.generation = binding.target_generation
        self.task_id = CHILD
        self.accept = None

    def call(self, action, **params):
        if action == 'accept':
            self.accept = params

    def run(self, context):
        if FakeReader.world.serial_failure is not None:
            FakeReader.world.store.records[self.task_id] = {
                'id': self.task_id, 'state': 'failed', 'error': FakeReader.world.serial_failure, 'result': {}}
            return
        FakeReader.world.store.records[self.task_id] = {
            'id': self.task_id, 'state': 'completed',
            'result': {'serial': FakeReader.world.serial, 'target_generation': self.generation}}


class USBWorkerWorld:
    def __init__(self, candidates, *, serial=SERIAL, serial_failure=None, command=None):
        self.owner = FakeOwner(candidates=candidates)
        self.manager = manager(self.owner, **({} if command is None else {'command': command}))
        self.manager.boards = {}
        self.discovery = FakeDiscovery()
        self.context = Context()
        self.serial, self.serial_failure = serial, serial_failure
        FakeReader.world = self

    @property
    def store(self):
        return self.manager.tasks.store

    def run(self):
        from decklab_core import native_usb_download as usb
        with patch('decklab_core.flash_tasks._discovery', return_value=self.discovery), \
                patch.object(usb, '_evidence', return_value=({'mode': 'loader', 'identity': {}}, True)), \
                patch.object(usb, 'EEPROMTask', FakeReader):
            worker = usb.USBOnlyDownload(self.manager, SERIAL, [[1, 2, 3]], '1.2.3', 'client-1')
            return worker.run(self.context)


class USBOnlyResolveTests(unittest.TestCase):
    def test_capability_flag_is_required_before_any_start(self):
        from decklab_core import native_usb_download as usb
        with self.assertRaises(TaskError) as caught:
            usb.resolve(manager(FakeOwner(ready=False)), {'serial': SERIAL, 'request_id': REQUEST,
                                                          'client_id': 'client-1', 'actor': 'web'})
        self.assertEqual((caught.exception.status, str(caught.exception)), (409, usb.USB_ONLY_UNAVAILABLE))

    def test_online_console_keeps_the_existing_controlled_download(self):
        from decklab_core import native_usb_download as usb
        console = SimpleNamespace(present=True, fd=object(), stop=threading.Event())
        world = manager(FakeOwner(), console=console)
        result = usb.resolve(world, {'serial': SERIAL, 'request_id': REQUEST,
                                     'client_id': 'client-1', 'actor': 'web'})
        self.assertEqual(result, {'status': 200, 'payload': {'ok': True, 'available': True,
                                                             'mode': 'console', 'serial': SERIAL}})
        self.assertEqual(world.tasks.store.started, [])

    def test_a_present_device_without_an_open_reader_is_not_an_online_console(self):
        from decklab_core import native_usb_download as usb
        console = SimpleNamespace(present=True, fd=None, stop=threading.Event())
        world = manager(FakeOwner(rows=[_presence('c' * 24, SERIAL)]), console=console)
        result = usb.resolve(world, {'serial': SERIAL, 'request_id': REQUEST,
                                     'client_id': 'client-1', 'actor': 'web'})
        self.assertEqual(result['payload']['mode'], 'usb-only')
        self.assertEqual(len(world.tasks.store.started), 1)

    def test_missing_known_port_names_the_next_step(self):
        from decklab_core import native_usb_download as usb
        world = manager(FakeOwner())
        world.hardware.serial_controller_routes[SERIAL] = SimpleNamespace(slot=0)
        with self.assertRaises(TaskError) as caught:
            usb.resolve(world, {'serial': SERIAL, 'request_id': REQUEST, 'client_id': 'client-1', 'actor': 'web'})
        self.assertEqual(caught.exception.status, 409)
        self.assertEqual(caught.exception.code, 'usb-download-no-known-port')
        self.assertIn('日志串口', str(caught.exception))
        self.assertIn('ESPHome 槽位 0', str(caught.exception))
        self.assertIn('待识别串口', str(caught.exception))
        self.assertIn('USB 串口接线', str(caught.exception))
        self.assertNotIn('批量识别', str(caught.exception))
        self.assertIn('已核实', str(caught.exception))

    def test_port_verified_for_another_board_is_not_known(self):
        from decklab_core import native_usb_download as usb
        owner = FakeOwner(rows=[_presence('c' * 24, 'SN-EXAMPLE-2')])
        with self.assertRaises(TaskError) as caught:
            usb.resolve(manager(owner), {'serial': SERIAL, 'request_id': REQUEST,
                                         'client_id': 'client-1', 'actor': 'web'})
        self.assertIn('已核实', str(caught.exception))

    def test_several_known_ports_are_refused_instead_of_guessed(self):
        from decklab_core import native_usb_download as usb
        owner = FakeOwner(rows=[_presence('c' * 24, SERIAL), _presence('e' * 24, SERIAL, '1.2.4')])
        with self.assertRaises(TaskError) as caught:
            usb.resolve(manager(owner), {'serial': SERIAL, 'request_id': REQUEST,
                                         'client_id': 'client-1', 'actor': 'web'})
        self.assertEqual((caught.exception.status, caught.exception.code), (409, 'usb-download-multiple-ports'))
        self.assertIn('多个', str(caught.exception))

    def test_native_selector_reads_only_the_boards_ports_after_scan(self):
        from decklab_core import native_usb_download as usb
        owner = FakeOwner()
        owner.ready['download_ports'] = True
        world = manager(owner)
        for live, ports, code in [(True, [[1, 2, 3]], ''), (False, [], 'usb-download-no-known-port'),
                                  (True, [[1, 2, 3], [1, 4]], 'usb-download-multiple-ports')]:
            with self.subTest(live=live, ports=ports), patch('decklab_core.flash_tasks._discovery') as discover:
                scan = discover.return_value.refresh
                scan.return_value = {'available': True}
                if not live:
                    scan.side_effect = TaskError('scan unavailable')

                def select(action, **params):
                    scan.assert_called_once_with()
                    self.assertEqual((action, params), ('download-ports', {'board_serial': SERIAL, 'live_scan': live}))
                    return ports

                owner.flash_observation = select
                if not code:
                    self.assertEqual(usb.known_port(world, SERIAL), ('1.2.3', [1, 2, 3]))
                else:
                    with self.assertRaises(TaskError) as failed:
                        usb.known_port(world, SERIAL)
                    self.assertEqual(failed.exception.code, code)

    def test_a_present_reenumeration_hint_is_the_known_port(self):
        from decklab_core import native_usb_download as usb
        world = manager(FakeOwner())
        discovery = SimpleNamespace(refresh=lambda: {'available': True, 'targets': [
            {'present': True, 'serial': '', 'last_verified_serial': SERIAL, 'usb': {'port_path': [1, 2, 4]}}]})
        with patch('decklab_core.flash_tasks._discovery', return_value=discovery):
            self.assertEqual(usb.known_port(world, SERIAL), ('1.2.4', [1, 2, 4]))

    def test_python_registry_mode_has_no_usb_only_entry(self):
        from decklab_core import native_usb_download as usb
        world = manager(FakeOwner())
        world.tasks.registry_owner = None
        with self.assertRaises(TaskError) as caught:
            usb.resolve(world, {'serial': SERIAL, 'request_id': REQUEST, 'client_id': 'client-1', 'actor': 'web'})
        self.assertEqual((caught.exception.status, str(caught.exception)), (409, usb.USB_ONLY_UNAVAILABLE))

    def test_busy_board_is_refused_by_admission_before_any_command(self):
        from decklab_core import web
        response = {}

        def reply(code, payload):
            response.update(code=code, payload=payload)
            return response

        world = manager(FakeOwner(rows=[_presence('c' * 24, SERIAL)]))
        world.tasks.start_board = Mock(side_effect=TaskError('board task is still active', 423))
        handler = SimpleNamespace(
            headers=SimpleNamespace(get=lambda name, default=None: {
                'X-DeckLab-Owner': '1', 'X-DeckLab-Actor': 'web'}.get(name, default)),
            manager=world, _json=reply)
        web.Handler._usb_download_resolve(handler, {'serial': SERIAL, 'request_id': REQUEST, 'client_id': 'client-1'})
        self.assertEqual((response['code'], response['payload']['available']), (423, False))
        self.assertNotIn('code', response['payload'])

    def test_controller_reasons_are_chinese_one_fact_sentences(self):
        from decklab_core import native_usb_download as usb
        rows = [_presence('c' * 24, SERIAL)]
        cases = [
            (dict(command=None), '没有配置'),
            (dict(command=FakeCommand(), wiring=False), '槽位控制器'),
            (dict(command=FakeCommand(needs_console=True)), '在线串口'),
        ]
        for options, fragment in cases:
            with self.subTest(fragment=fragment):
                with self.assertRaises(TaskError) as caught:
                    usb.resolve(manager(FakeOwner(rows=rows), **options),
                                {'serial': SERIAL, 'request_id': REQUEST, 'client_id': 'client-1', 'actor': 'web'})
                self.assertEqual(caught.exception.status, 409)
                self.assertIn(fragment, str(caught.exception))

    def test_saved_network_download_and_serial_fallback_keep_their_authorized_routes(self):
        from decklab_core import native_usb_download as usb
        from decklab_core.hardware import HardwareBook
        origin = 'https://b.example.test'
        slot = dict(serial=SERIAL, area='', name='B', allow_agent=False,
                    entities={'enter-download': 'button.board_2_fastboot_mode'})
        network = {origin: {'secret_token': 'dummy', 'slots': {'B/2': slot}}}
        control = dict(provider='esphome-board', controller_key='ctrl', controller_identity='example',
                       slot=2, allow_agent=False)
        payload = dict(serial=SERIAL, request_id=REQUEST, client_id='client-1')
        for dual in (False, True):
            boards = {SERIAL: {'control': control}} if dual else {}
            book = HardwareBook({'home_assistant': network, 'boards': boards})
            for console in (None, SimpleNamespace(present=True, fd=None, stop=threading.Event()),
                            SimpleNamespace(present=True, fd=1, stop=threading.Event())):
                with self.subTest(dual=dual, console=console), patch('decklab_core.flash_tasks._discovery',
                                                                   return_value=FakeDiscovery()):
                    world = manager(FakeOwner(rows=[_presence('c' * 24, SERIAL)]), console=console)
                    world.hardware = book
                    reply = usb.resolve(world, payload)
                    if console and console.fd:
                        self.assertEqual(reply['payload']['mode'], 'console')
                        self.assertFalse(world.tasks.store.started)
                        continue
                    self.assertEqual(reply['status'], 202)
                    receipt, command, bound = world.tasks.store.started[0]['run'].__self__.receipt()
                    if dual:
                        self.assertEqual(receipt['provider'], 'esphome-board')
                        command = command.fallback_for('web')
                    else:
                        self.assertIs(bound, command)
                        self.assertEqual(receipt, dict(provider='home-assistant', controller='B',
                                                       slot=2, observation='not-checked'))
                    self.assertEqual((command.url, command.key), (origin, 'B/2'))
        slot['entities'] = {'reset': 'button.board_2_reset'}
        world.hardware = HardwareBook({'home_assistant': network})
        world.boards[SERIAL].connection = None
        with self.assertRaisesRegex(TaskError, '没有配置进入下载'):
            usb.resolve(world, payload)
        self.assertFalse(world.tasks.store.started)

    def test_offline_serial_controller_is_refused_before_the_command(self):
        from decklab_core import native_usb_download as usb
        from decklab_core.esphome_control import SerialControllerAction
        rows = [_presence('c' * 24, SERIAL)]
        command = SerialControllerAction('controller-key', 'controller-identity', 0, 'enter-download', False)
        world = manager(FakeOwner(rows=rows), command=command, devices={})
        with self.assertRaises(TaskError) as caught:
            usb.resolve(world, {'serial': SERIAL, 'request_id': REQUEST, 'client_id': 'client-1', 'actor': 'web'})
        self.assertIn('控制器未连接', str(caught.exception))

    def test_usb_only_start_names_the_board_and_the_known_port(self):
        from decklab_core import native_usb_download as usb
        world = manager(FakeOwner(rows=[_presence('c' * 24, SERIAL)]))
        result = usb.resolve(world, {'serial': SERIAL, 'request_id': REQUEST,
                                     'client_id': 'client-1', 'actor': 'web'})
        self.assertEqual(result['status'], 202)
        self.assertEqual((result['payload']['mode'], result['payload']['task']['id']), ('usb-only', TASK))
        started = world.tasks.store.started[0]
        self.assertEqual((started['kind'], started['connection_id'], started['offline']), ('hardware-enter-download', '', False))
        self.assertTrue(started['resolve_flash_target'] and started['download_usb_only'] and started['tracks_outcome'])

    def test_a_resolved_download_prepares_the_known_port_as_one_selector(self):
        """resolve() must hand the worker Go's [][]int port shape, not a flat list."""
        from decklab_core import native_usb_download as usb
        owner = FakeOwner(rows=[_presence('c' * 24, SERIAL)], candidates=[_row('2' * 24, 'loader')])
        world = manager(owner)
        result = usb.resolve(world, {'serial': SERIAL, 'request_id': REQUEST,
                                     'client_id': 'client-1', 'actor': 'web'})
        self.assertEqual(result['payload']['mode'], 'usb-only')
        run = world.tasks.store.started[0]['run']
        context = Context()
        with patch('decklab_core.flash_tasks._discovery', return_value=FakeDiscovery()), \
                patch.object(usb, '_evidence', return_value=({'mode': 'loader', 'identity': {}}, True)):
            run(context)
        self.assertNotIn(('outcome', 'acknowledged'), context.updates)
        ack, = [value for value in context.updates if isinstance(value, dict) and value.get('outcome') == 'acknowledged']
        self.assertTrue(ack['result']['control']['acknowledged'])
        self.assertEqual(ack['result']['control_result'], 'acknowledged')
        prepare = owner.calls[0]
        self.assertEqual((prepare[0], prepare[1]['ports'], prepare[1]['usb_only']),
                         ('prepare', [[1, 2, 3]], True))

    def test_replay_returns_the_original_task_without_starting_another(self):
        from decklab_core import native_usb_download as usb
        owner = FakeOwner(rows=[_presence('c' * 24, SERIAL)], replay=TASK)
        world = manager(owner)
        world.tasks.store.records[TASK] = {'id': TASK, 'state': 'running'}
        result = usb.resolve(world, {'serial': SERIAL, 'request_id': REQUEST,
                                      'client_id': 'client-1', 'actor': 'web'})
        self.assertEqual(result['status'], 202)
        self.assertEqual(world.tasks.store.started, [])

    def test_unregistered_board_and_identity_conflict_are_refused(self):
        from decklab_core import native_usb_download as usb
        for options, status in ((dict(board=False), 404), (dict(conflict=True), 409)):
            with self.subTest(status=status):
                with self.assertRaises(TaskError) as caught:
                    usb.resolve(manager(FakeOwner(), **options),
                                {'serial': SERIAL, 'request_id': REQUEST, 'client_id': 'client-1', 'actor': 'web'})
                self.assertEqual(caught.exception.status, status)

    def test_only_the_owner_actor_is_accepted(self):
        from decklab_core import native_usb_download as usb
        with self.assertRaises(TaskError) as caught:
            usb.resolve(manager(FakeOwner()), {'serial': SERIAL, 'request_id': REQUEST,
                                               'client_id': 'client-1', 'actor': 'shared-agent/0123456789abcdef'})
        self.assertEqual(caught.exception.status, 403)


class USBOnlyWorkerTests(unittest.TestCase):
    def test_bootrom_is_read_as_a_child_then_the_loader_is_published(self):
        from decklab_core import native_usb_download as usb
        bootrom = _row('1' * 24, 'bootrom')
        loader = _row('2' * 24, 'loader')
        world = USBWorkerWorld([bootrom, loader])
        worker = None
        with patch('decklab_core.flash_tasks._discovery', return_value=world.discovery), \
                patch.object(usb, '_evidence', return_value=({'mode': 'loader', 'identity': {}}, True)), \
                patch.object(usb, 'EEPROMTask', FakeReader):
            worker = usb.USBOnlyDownload(world.manager, SERIAL, [[1, 2, 3]], '1.2.3', 'client-1')
            worker.run(world.context)
        actions = [action for action, _ in world.owner.calls]
        self.assertEqual(actions, ['prepare', 'candidate', 'discard-candidate', 'candidate', 'publish'])
        prepare = world.owner.calls[0][1]
        self.assertEqual((prepare['serial'], prepare['connection_id'], prepare['ports'], prepare['usb_only']),
                         (SERIAL, '', [[1, 2, 3]], True))
        reader = world.store.records[CHILD]
        self.assertEqual(reader['state'], 'completed')
        self.assertEqual(world.owner.published['strong_serial'], True)
        self.assertIn('board-usb-identity-verified', world.context.stages)

    def test_a_controller_cleanup_failure_keeps_the_board_hold(self):
        from decklab_core import native_usb_download as usb
        world = USBWorkerWorld([_row('2' * 24, 'loader')], command=FakeCommand(cleanup_failure=True))
        with patch('decklab_core.flash_tasks._discovery', return_value=world.discovery), \
                patch.object(usb, '_evidence', return_value=({'mode': 'loader', 'identity': {}}, True)):
            usb.USBOnlyDownload(world.manager, SERIAL, [[1, 2, 3]], '1.2.3', 'client-1').run(world.context)
        self.assertEqual(world.context.cleanup_failures, [SERIAL],
                         'an unconfirmed controller cleanup must retain the board hold')

    def test_an_external_driver_receipt_and_timing_reach_the_task_result(self):
        from decklab_core import native_usb_download as usb
        world = USBWorkerWorld([_row('2' * 24, 'loader')], command=ExternalCommand())
        with patch('decklab_core.flash_tasks._discovery', return_value=world.discovery), \
                patch.object(usb, '_evidence', return_value=({'mode': 'loader', 'identity': {}}, True)):
            result = usb.USBOnlyDownload(world.manager, SERIAL, [[1, 2, 3]], '1.2.3', 'client-1').run(world.context)
        self.assertEqual((result['exit_code'], result['duration_ms'], result['control']['driver_receipt_id']),
                         (0, 12, 'r' * 24))

    def test_reader_accept_is_a_child_with_a_deterministic_request_id(self):
        from decklab_core import native_usb_download as usb
        bootrom = _row('1' * 24, 'bootrom')
        loader = _row('2' * 24, 'loader')
        world = USBWorkerWorld([bootrom, loader])
        accepted = {}
        original = FakeReader.call

        def call(reader, action, **params):
            if action == 'accept':
                accepted.update(params)
            return original(reader, action, **params)

        with patch('decklab_core.flash_tasks._discovery', return_value=world.discovery), \
                patch.object(usb, '_evidence', return_value=({'mode': 'loader', 'identity': {}}, True)), \
                patch.object(usb, 'EEPROMTask', FakeReader), \
                patch.object(FakeReader, 'call', call):
            usb.USBOnlyDownload(world.manager, SERIAL, [[1, 2, 3]], '1.2.3', 'client-1').run(world.context)
        self.assertEqual(accepted['parent_task_id'], TASK)
        self.assertEqual(accepted['request_id'], usb.reader_request(TASK))
        self.assertEqual(accepted['client_id'], 'client-1')
        self.assertEqual(accepted['target_id'], bootrom['id'])

    def test_a_reader_serial_for_another_board_is_never_published(self):
        from decklab_core import native_usb_download as usb
        bootrom = _row('1' * 24, 'bootrom')
        world = USBWorkerWorld([bootrom], serial='SN-EXAMPLE-2')
        with patch('decklab_core.flash_tasks._discovery', return_value=world.discovery), \
                patch.object(usb, 'EEPROMTask', FakeReader):
            with self.assertRaises(TaskError) as caught:
                usb.USBOnlyDownload(world.manager, SERIAL, [[1, 2, 3]], '1.2.3', 'client-1').run(world.context)
        self.assertIn('序列号', str(caught.exception))
        self.assertIsNone(world.owner.published)
        self.assertTrue(world.owner.stopped)

    def test_no_new_enumeration_records_the_observation_and_stops(self):
        from decklab_core import native_usb_download as usb
        world = USBWorkerWorld([])
        with patch('decklab_core.flash_tasks._discovery', return_value=world.discovery), \
                patch.object(usb, 'VERIFY_SECONDS', 0), \
                patch.object(usb, 'EEPROMTask', FakeReader):
            with self.assertRaises(TaskError) as caught:
                usb.USBOnlyDownload(world.manager, SERIAL, [[1, 2, 3]], '1.2.3', 'client-1').run(world.context)
        self.assertIn('没有出现新的下载设备', str(caught.exception))
        self.assertEqual(world.owner.stopped[0]['usb_observation'], 'no-matching-download-device')

    def test_ambiguous_candidates_stop_without_publishing(self):
        from decklab_core import native_usb_download as usb
        world = USBWorkerWorld([], )
        world.owner.refuse['candidate'] = TaskError('multiple new USB targets match the controlled download', 409)
        with patch('decklab_core.flash_tasks._discovery', return_value=world.discovery), \
                patch.object(usb, 'EEPROMTask', FakeReader):
            with self.assertRaises(TaskError) as caught:
                usb.USBOnlyDownload(world.manager, SERIAL, [[1, 2, 3]], '1.2.3', 'client-1').run(world.context)
        self.assertEqual(caught.exception.status, 409)
        self.assertIsNone(world.owner.published)
        self.assertTrue(world.owner.stopped)

    def test_cancellation_stops_the_task_and_releases_the_candidate(self):
        from decklab_core import native_usb_download as usb
        world = USBWorkerWorld([_row('1' * 24, 'loader')])
        world.context = Context(cancelled=True)
        with patch('decklab_core.flash_tasks._discovery', return_value=world.discovery), \
                patch.object(usb, 'EEPROMTask', FakeReader):
            with self.assertRaises(TaskCancelled):
                usb.USBOnlyDownload(world.manager, SERIAL, [[1, 2, 3]], '1.2.3', 'client-1').run(world.context)
        self.assertTrue(world.owner.stopped)

    def test_controller_unknown_outcome_is_not_retried(self):
        from decklab_core import native_usb_download as usb
        world = USBWorkerWorld([])
        world.manager.hardware._command = FakeCommand('lost')
        with patch('decklab_core.flash_tasks._discovery', return_value=world.discovery), \
                patch.object(usb, 'EEPROMTask', FakeReader):
            with self.assertRaises(TaskError) as caught:
                usb.USBOnlyDownload(world.manager, SERIAL, [[1, 2, 3]], '1.2.3', 'client-1').run(world.context)
        self.assertIn('未知', str(caught.exception))
        self.assertEqual([action for action, _ in world.owner.calls].count('candidate'), 0)
        self.assertTrue(world.owner.stopped)


class USBOnlyRouteTests(unittest.TestCase):
    def _handler(self, owner, *, owner_header='1', actor_header='web', connection=None):
        from decklab_core import web
        response = {}

        def reply(code, payload):
            response.update(code=code, payload=payload)
            return response

        handler = SimpleNamespace(
            headers=SimpleNamespace(get=lambda name, default=None: {
                'X-DeckLab-Owner': owner_header, 'X-DeckLab-Actor': actor_header,
                'X-DeckLab-Connection': connection}.get(name, default),
                                    get_all=lambda name: [connection] if connection and name == 'X-DeckLab-Connection' else []),
            manager=manager(owner), _json=reply)
        return handler, response

    def _resolve(self, handler, payload):
        from decklab_core import web
        return web.Handler._usb_download_resolve(handler, payload)

    def test_port_conflicts_reach_the_browser_before_any_command_or_task(self):
        multiple = [_presence('c' * 24, SERIAL), _presence('e' * 24, SERIAL, '1.2.4')]
        for rows, expected in [([], 'usb-download-no-known-port'), (multiple, 'usb-download-multiple-ports')]:
            with self.subTest(expected=expected):
                handler, response = self._handler(FakeOwner(rows=rows))
                handler.manager.hardware.command = Mock(side_effect=AssertionError)
                self._resolve(handler, {'serial': SERIAL, 'request_id': REQUEST, 'client_id': 'client-1'})
                result = response['payload']
                self.assertEqual((response['code'], result['code']), (409, expected))
                self.assertEqual(result['reason'], result['error'])
                self.assertFalse(handler.manager.tasks.store.started)

    def test_only_an_active_network_binding_points_to_batch_identification(self):
        handler, response = self._handler(FakeOwner())
        hardware = handler.manager.hardware
        hardware.serial_controller_routes[SERIAL] = SimpleNamespace(slot=0)
        row = {'serial': SERIAL}
        hardware.document = {'home_assistant': {'https://example.test': {'slots': {'A/3': row}}}}
        for route in ('dual', 'network', 'suspended'):
            if route == 'network':
                hardware.serial_controller_routes.clear()
            if route == 'suspended':
                row['suspended_on'] = 'example-port'
            self._resolve(handler, {'serial': SERIAL, 'request_id': REQUEST, 'client_id': 'client-1'})
            reason = response['payload']['reason']
            self.assertIn('接上日志串口', reason)
            self.assertEqual('USB 串口接线' in reason, route == 'dual')
            self.assertEqual('Home Assistant 槽位 3' in reason, route == 'network')
            self.assertEqual('批量识别' in reason, route == 'network')

    def test_non_owner_request_is_refused_before_the_worker(self):
        handler, response = self._handler(FakeOwner(), owner_header='0',
                                          actor_header='shared-agent/0123456789abcdef')
        self._resolve(handler, {'serial': SERIAL, 'request_id': REQUEST, 'client_id': 'client-1'})
        self.assertEqual((response['code'], response['payload']['error']), (403, '只有主访问身份可以一键进入下载模式'))

    def test_missing_capability_answers_409_not_a_fake_success(self):
        handler, response = self._handler(FakeOwner(ready=False))
        self._resolve(handler, {'serial': SERIAL, 'request_id': REQUEST, 'client_id': 'client-1'})
        self.assertEqual(response['code'], 409)
        self.assertFalse(response['payload']['available'])
        self.assertEqual(response['payload']['reason'], response['payload']['error'])

    def test_a_console_board_answers_200_without_a_task(self):
        handler, response = self._handler(FakeOwner())
        handler.manager.boards = {SERIAL: SimpleNamespace(connection=SimpleNamespace(
            present=True, fd=object(), stop=threading.Event()))}
        self._resolve(handler, {'serial': SERIAL, 'request_id': REQUEST, 'client_id': 'client-1'})
        self.assertEqual((response['code'], response['payload']['mode']), (200, 'console'))


class UsbDownloadCapabilityTests(unittest.TestCase):
    def test_web_capabilities_advertise_usb_only_only_with_the_owner_ready_flag(self):
        from decklab_core import web
        for ready, expected in ((True, True), (False, False)):
            with self.subTest(ready=ready), patch.object(web, 'MGR', manager(FakeOwner(ready=ready))):
                handler = web.Handler.__new__(web.Handler)
                handler.path = '/api/capabilities'
                handler._json = Mock()
                handler.do_GET()
                status, result = handler._json.call_args.args
                self.assertEqual(status, 200)
                self.assertEqual(result['features'].get('usb_only_download'), expected)


if __name__ == '__main__':
    unittest.main()
