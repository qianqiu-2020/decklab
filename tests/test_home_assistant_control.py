from contextlib import ExitStack
import json
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import os
from pathlib import Path
import socket
import tempfile
import threading
import time
import unittest
from unittest.mock import patch

from decklab_core.adb_native import _worker
from decklab_core.collector_runtime import station_lock, station_registry
from decklab_core.demo import DemoManager
from decklab_core.task_actions import TaskActions
from decklab_core.tasks import TaskError
from decklab_core.web_settings import WebSettings
from decklab_core.websocket_io import _protocol_modules
from examples.home_assistant_control import call


class HomeAssistantControlTests(unittest.TestCase):
    def setUp(self):
        folder = tempfile.TemporaryDirectory()
        self.addCleanup(folder.cleanup)
        self.token = Path(folder.name) / 'token'
        self.token.write_text('fixture-token')
        client = patch('examples.home_assistant_control.HTTPConnection')
        self.connection = client.start().return_value
        self.addCleanup(client.stop)
        self.response = self.connection.getresponse.return_value
        self.response.status = 200
        self.response.read.return_value = b'[]'

    def test_slot_pulse_and_download_use_one_service_call(self):
        for entity, service in [('switch.slot_reset', 'switch/turn_on'), ('button.slot_fastboot', 'button/press')]:
            with self.subTest(entity=entity):
                self.connection.reset_mock()
                self.assertEqual(call('http://fixture', self.token, entity), 'acknowledged')
                args, kwargs = self.connection.request.call_args
                self.assertEqual(args, ('POST', '/api/services/' + service))
                self.assertEqual(json.loads(kwargs['body']), {'entity_id': entity})
                self.assertEqual(kwargs['headers']['Authorization'], 'Bearer fixture-token')
                self.connection.request.assert_called_once()

    def test_button_state_check_never_presses(self):
        self.response.read.return_value = b'{"entity_id":"button.slot","state":"unknown"}'
        self.assertEqual(call('http://fixture', self.token, 'button.slot', check=True), 'unknown')
        self.assertEqual(self.connection.request.call_args.args, ('GET', '/api/states/button.slot'))
        self.connection.request.assert_called_once()

    def test_lost_receipt_does_not_repeat_action(self):
        self.connection.getresponse.side_effect = TimeoutError()
        with self.assertRaises(TimeoutError):
            call('http://fixture', self.token, 'button.slot')
        self.connection.request.assert_called_once()
        self.connection.close.assert_called_once()


FIXTURE_TOKEN = 'fixture-registry-token'
FIXTURE_CONTROLLER = 'fixture-controller'
FIXTURE_ENTITY = 'button.fixture_board_2_reset'
FIXTURE_SLOT = FIXTURE_CONTROLLER + '/2'
NATIVE = os.environ.get('DECKLAB_TEST_NATIVE_GATEWAY')


class RegistryFixture(BaseHTTPRequestHandler):
    def log_message(self, *_):
        pass

    def do_GET(self):
        if self.path == '/api/websocket':
            self.read_registries()
        elif self.path == '/api/states/' + FIXTURE_ENTITY and self.headers.get('Authorization') == 'Bearer ' + FIXTURE_TOKEN:
            self.server.fixture_calls.append(self.path)
            self.json_reply({'entity_id': FIXTURE_ENTITY, 'state': 'off'})
        else:
            self.send_error(404)

    def read_registries(self):
        protocol, events = _protocol_modules()
        peer = protocol.WSConnection(protocol.ConnectionType.SERVER)
        headers = [(k.encode('ascii'), v.encode('latin-1')) for k, v in self.headers.raw_items()]
        peer.initiate_upgrade_connection(headers, self.path)
        next(peer.events())
        self.connection.sendall(peer.send(events.AcceptConnection()))
        self.connection.settimeout(3)

        def send(value):
            self.connection.sendall(peer.send(events.TextMessage(data=json.dumps(value))))

        def receive():
            text = []
            while chunk := self.rfile.read1(65536):
                peer.receive_data(chunk)
                for event in peer.events():
                    if isinstance(event, events.TextMessage):
                        text.append(event.data)
                        if event.message_finished:
                            return json.loads(''.join(text))
            raise ValueError('fixture peer did not request a registry')

        send({'type': 'auth_required'})
        if receive() != {'type': 'auth', 'access_token': FIXTURE_TOKEN}:
            self.server.fixture_calls.append('denied')
            send({'type': 'auth_invalid'})
            return
        send({'type': 'auth_ok'})
        registries = (
            [{'area_id': 'desk', 'name': 'Development'}],
            [{'id': FIXTURE_CONTROLLER, 'name': 'Fixture controller', 'area_id': 'desk'}],
            [{'device_id': FIXTURE_CONTROLLER, 'platform': 'esphome', 'entity_id': FIXTURE_ENTITY,
              'unused_extra_data': 'x' * (1024 * 1024 + 1)}],
        )
        for index, registry in enumerate(registries, start=1):
            request = receive()
            self.server.fixture_calls.append(request['type'])
            send({'type': 'result', 'id': index, 'success': True, 'result': registry})

    def do_POST(self):
        self.server.fixture_calls.append(self.path)
        payload = json.loads(self.rfile.read(int(self.headers['Content-Length'])))
        if (self.path != '/api/services/button/press' or payload != {'entity_id': FIXTURE_ENTITY}
                or self.headers.get('Authorization') != 'Bearer ' + FIXTURE_TOKEN):
            self.send_error(400)
        elif self.server.drop_receipt:
            self.connection.shutdown(socket.SHUT_RDWR)
        else:
            self.json_reply([])

    def json_reply(self, value):
        content = json.dumps(value).encode()
        self.send_response(200)
        self.send_header('Content-Length', str(len(content)))
        self.end_headers()
        self.wfile.write(content)


@unittest.skipUnless(NATIVE, 'set DECKLAB_TEST_NATIVE_GATEWAY to the Go worker')
class NativeHomeAssistantSlotTests(unittest.TestCase):
    def setUp(self):
        server = ThreadingHTTPServer(('127.0.0.1', 0), RegistryFixture)
        self.addCleanup(server.server_close)
        worker = threading.Thread(target=server.serve_forever, kwargs={'poll_interval': .01}, daemon=True)
        worker.start()
        self.addCleanup(worker.join)
        self.addCleanup(server.shutdown)
        self.addCleanup(_worker.close)
        server.fixture_calls, server.drop_receipt = [], False
        self.server, self.url = server, 'http://127.0.0.1:%s' % server.server_port
        native = patch('decklab_core.ha_native.bundled_gateway', return_value=Path(NATIVE).resolve())
        native.start()
        self.addCleanup(native.stop)
        self.legacy = patch('decklab_core.ha_slots._protocol_modules', side_effect=AssertionError('legacy transport used'))
        self.legacy.start()
        self.addCleanup(self.legacy.stop)

        stack = ExitStack()
        self.addCleanup(stack.close)
        temporary = Path(stack.enter_context(tempfile.TemporaryDirectory()))
        stack.enter_context(patch.dict(os.environ, {'DECKLAB_REGISTRY_OWNER': 'go', 'DECKLAB_HARDWARE': ''}))
        stack.enter_context(patch('decklab_core.device.LOG_ROOT', str(temporary / 'logs')))
        stack.enter_context(patch('decklab_core.devices.LOG_ROOT', str(temporary / 'logs')))
        guard = stack.enter_context(station_lock(temporary))
        store, registry = stack.enter_context(station_registry(guard, gateway=Path(NATIVE).resolve()))
        self.manager = DemoManager(store, registry_owner=registry)
        stack.callback(self.manager.close)
        self.device = self.manager.resolve('demo-k1')
        self.slots = self.manager.control_slots
        self.slots.settings = WebSettings(temporary / 'settings.json', {})

    def discover(self, token=FIXTURE_TOKEN):
        revision = self.slots.execute({})['revision']
        return self.slots.execute(dict(action='discover', origin=self.url, revision=revision,
                                       token=token, controller=FIXTURE_CONTROLLER))

    def test_native_discovery_and_bound_action_preserve_target_and_unknown_outcome(self):
        discovered = self.discover()
        self.assertEqual([(row['key'], row['area']) for row in discovered['slots']], [(FIXTURE_SLOT, 'Development')])
        self.slots.execute(dict(action='save', revision=discovered['revision'], scan=discovered['scan'],
                                changes={FIXTURE_SLOT: {'serial': self.device.serial, 'allow_agent': False}}))
        self.server.drop_receipt = True
        actions = TaskActions(self.manager)
        payload = {'kind': 'hardware-reset', 'serial': self.device.serial, 'connection_id': self.device.connection_id,
                   'request_id': 'fixture-reset'}
        response = actions.start(payload, self.device, 'web')
        self.assertEqual(response.status, 202, response.payload)
        task_id = response.payload['task']['id']
        store = self.manager.tasks.store
        deadline = time.monotonic() + 4
        task = store.get(task_id)
        while task['state'] in ('queued', 'running') and time.monotonic() < deadline:
            time.sleep(.01)
            task = store.get(task_id)
        self.assertEqual((task['state'], task['outcome']), ('failed', 'unknown'), task)
        self.assertIn('board control outcome unknown', task['error'])
        self.assertEqual(task['result']['control']['slot'], 2)
        replay = actions.start(payload, self.device, 'web')
        self.assertEqual(replay.payload['task']['id'], task_id)
        self.assertNotIn(FIXTURE_TOKEN, json.dumps(replay.payload))
        commands = ['config/area_registry/list', 'config/device_registry/list', 'config/entity_registry/list']
        self.assertEqual(self.server.fixture_calls, commands * 2 + [
            '/api/states/' + FIXTURE_ENTITY, '/api/services/button/press'])

    def test_native_denial_does_not_open_compatibility_connection(self):
        with self.assertRaisesRegex(TaskError, '拒绝认证或读取注册表') as rejected:
            self.discover('fixture-other-token')
        self.assertNotIn('fixture-other-token', str(rejected.exception))
        self.assertEqual(self.server.fixture_calls, ['denied'])
