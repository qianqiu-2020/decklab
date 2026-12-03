"""Run two simulated Redfish slots over verified loopback TLS. No host hardware."""
from contextlib import contextmanager
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import json
from pathlib import Path
import ssl
import tempfile
import threading
import unittest
from unittest import mock

import decklabctl
from decklab_core.devices import Manager
from decklab_core.hardware import HardwareBook
from decklab_core.redfish import redfish_actions
from decklab_core.storage import Store
from decklab_core.tasks import TaskError
from test_integration_client import MemoryHTTP


TLS = Path(__file__).parent / 'fixtures/backend-tls'
IDS = ('971229f5-e460-45d6-baf2-e1cb4949bdf2', '1730ffbd-b51c-4ba4-8556-67311b429d21')


@contextmanager
def rack():
    systems = {}
    requests = []
    for index, uuid in enumerate(IDS):
        name = 'Node' + str(index)
        path = '/redfish/v1/Systems/' + name
        systems[path] = {
            '@odata.id': path, 'Id': name, 'UUID': uuid.upper(), 'PowerState': 'Off',
            'Actions': {'#ComputerSystem.Reset': {'target': path + '/Actions/ComputerSystem.Reset',
                                                  'ResetType@Redfish.AllowableValues': ['On', 'ForceOff']}}}

    class Handler(BaseHTTPRequestHandler):
        def log_message(self, *args):
            pass

        def do_GET(self):
            if not self.headers.get('Authorization', '').startswith('Basic '):
                return self.send_error(401)
            requests.append((self.command, self.path, None))
            body = systems.get(self.path)
            if body is None:
                return self.send_error(404)
            self.send_response(200)
            self.end_headers()
            self.wfile.write(body if isinstance(body, bytes) else json.dumps(body).encode())

        def do_POST(self):
            requests.append((self.command, self.path, json.loads(self.rfile.read(int(self.headers['Content-Length'])))))
            if self.server.after_post is not None:
                self.server.after_post()
            if self.server.drop_ack:
                return
            if self.server.redirect:
                self.send_response(307)
                self.send_header('Location', self.server.redirect)
                self.end_headers()
                return
            self.send_response(202)
            self.end_headers()

    with ThreadingHTTPServer(('127.0.0.1', 0), Handler) as server:
        tls = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
        tls.load_cert_chain(TLS / 'certificate.pem', TLS / 'public-test-key.pem')
        server.socket = tls.wrap_socket(server.socket, server_side=True)
        server.drop_ack = False
        server.redirect = ''
        server.after_post = None
        listener = threading.Thread(target=server.serve_forever, daemon=True)
        listener.start()
        try:
            yield server, systems, requests
        finally:
            server.shutdown()
            listener.join()


class RedfishTests(unittest.TestCase):
    def setUp(self):
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        self.secret = Path(directory.name) / 'user.json'
        self.secret.write_text(json.dumps({'username': 'example', 'password': 'dummy'}))
        self.secret.chmod(0o600)

    def config(self, server, index=0):
        return {'provider': 'redfish', 'url': 'https://127.0.0.1:' + str(server.server_port),
                'system_id': 'Node' + str(index), 'system_uuid': IDS[index],
                'credentials_file': str(self.secret), 'ca_file': str(TLS / 'certificate.pem'),
                'actions': ['power-on', 'power-off', 'reset'], 'allow_agent': True}

    def test_identity_action_capabilities_and_single_unknown_submission(self):
        with rack() as (server, systems, requests):
            cfg = self.config(server)
            action = redfish_actions(cfg)['power-on']
            status = action.target.inspect(lambda: None)
            self.assertEqual((status['system_uuid'], status['power_state'], status['actions']),
                             (IDS[0], 'Off', ['power-on', 'power-off']))
            path = action.target.path
            detail = systems[path]['Actions']['#ComputerSystem.Reset']
            del detail['ResetType@Redfish.AllowableValues']
            detail['@Redfish.ActionInfo'] = path + '/ResetActionInfo'
            systems[detail['@Redfish.ActionInfo']] = {'Parameters': [{'Name': 'ResetType', 'AllowableValues': ['On']}]}
            self.assertEqual(action.target.inspect(lambda: None)['actions'], ['power-on'])
            outcomes = []
            server.drop_ack = True
            with self.assertRaisesRegex(TaskError, 'outcome unknown'):
                action.run(lambda: None, outcome=outcomes.append)
            self.assertEqual(outcomes, ['issued', 'unknown'])
            self.assertEqual([r for r in requests if r[0] == 'POST'],
                             [('POST', path + '/Actions/ComputerSystem.Reset', {'ResetType': 'On'})])
            systems[path]['UUID'] = IDS[1]
            with self.assertRaisesRegex(TaskError, 'identity changed'):
                action.run(lambda: None)
            self.assertEqual(sum(r[0] == 'POST' for r in requests), 1)

    def test_cross_slot_and_untrusted_links_never_receive_credentials(self):
        with rack() as (server, systems, requests):
            action = redfish_actions(self.config(server))['power-on']
            path = action.target.path
            detail = systems[path]['Actions']['#ComputerSystem.Reset']
            for link in ('https://foreign.example.test/Actions/Reset', '/redfish/v1/Systems/Node1/Actions/Reset',
                         path + '/../Node1/reset', path + '/%2e%2e/reset'):
                detail['target'] = link
                with self.assertRaisesRegex(TaskError, 'does not advertise'):
                    action.run(lambda: None)
            self.assertEqual(set(r[1] for r in requests), {path})

    def test_slot_identity_without_system_uuid_checks_link_chassis_and_asset_serial(self):
        with rack() as (server, systems, requests):
            config = self.config(server)
            chassis_uuid = config.pop('system_uuid')
            config.update(chassis_id='Enclosure', chassis_uuid=chassis_uuid, serial_number='EXAMPLE-17')
            action = redfish_actions(config)['power-on']
            system = systems[action.target.path]
            del system['UUID']
            chassis_path = '/redfish/v1/Chassis/Enclosure'
            system.update(Links={'Chassis': [{'@odata.id': chassis_path}]}, SerialNumber='EXAMPLE-17')
            systems[chassis_path] = {'@odata.id': chassis_path, 'Id': 'Enclosure', 'UUID': chassis_uuid}
            status = action.target.inspect(lambda: None)
            self.assertEqual(status['system_uuid'], '')
            self.assertRegex(status['resource_id'], r'^redfish-slot:[a-f0-9]{64}$')
            system['SerialNumber'] = 'REPLACED'
            with self.assertRaisesRegex(TaskError, 'mapping changed'):
                action.run(lambda: None)
            system['SerialNumber'] = 'EXAMPLE-17'
            systems[chassis_path]['UUID'] = IDS[1]
            with self.assertRaisesRegex(TaskError, 'identity changed'):
                action.run(lambda: None)
            self.assertFalse(any(r[0] == 'POST' for r in requests))

    def test_reject_duplicate_uuid_slots_invalid_credentials_path_or_http(self):
        with rack() as (server, _, _):
            cfg = self.config(server)
            for changes in ({'url': 'http://untrusted.example.test'}, {'system_id': '..'},
                            {'system_uuid': 'invalid'}, {'actions': ['enter-download']},
                            {'credentials_file': 'relative/path'}):
                with self.assertRaises(ValueError):
                    redfish_actions(dict(cfg, **changes))
            for changes in ({'system_id': 'Node1'}, {'system_uuid': IDS[1]}):
                with self.assertRaisesRegex(ValueError, 'duplicate Redfish'):
                    HardwareBook({'boards': {'server1': {'control': cfg},
                                             'server2': {'control': dict(cfg, **changes)}}})

    def test_real_collector_discovery_lease_and_task_on_second_powered_off_slot(self):
        with rack() as (server, _, requests):
            configs = {'server' + str(i): {'control': self.config(server, i)} for i in range(2)}
            store = Store(':memory:')
            self.addCleanup(store.close)
            manager = Manager(store, hardware=HardwareBook({'boards': configs}))
            self.addCleanup(manager.close)
            for serial, target in manager.hardware.management_targets.items():
                manager._poll_management_target(serial, target)
            self.assertEqual(set(manager.boards), set(configs))
            device = manager.resolve(manager.boards['server1'].label)
            self.assertFalse(device.present)
            self.assertEqual(device.snapshot()['management']['power_state'], 'Off')
            with mock.patch.object(decklabctl, 'urlopen', side_effect=MemoryHTTP(manager)):
                client = decklabctl.Client('http://fixture.invalid', token='dummy')
                client.actor = 'platform-contract'
                client.select_mapping({'serial': 'server1', 'platform_device_id': 'slot1',
                                       'connection_id': device.connection_id})
                client.claim_board(60)
                try:
                    result = client.submit_task('hardware-power-on', 'redfish-test-01')
                    task_id = result['task']['id']
                    with manager.tasks._lock:
                        active = manager.tasks._active.get(task_id)
                    if active:
                        active[1].join(2)
                    task = client.task_by_request('redfish-test-01')['task']
                    self.assertEqual((task['state'], task['outcome']), ('completed', 'acknowledged'), task)
                    self.assertEqual(task['result']['provider'], 'redfish')
                finally:
                    client.release_board()
            self.assertEqual([r for r in requests if r[0] == 'POST'],
                             [('POST', '/redfish/v1/Systems/Node1/Actions/ComputerSystem.Reset', {'ResetType': 'On'})])
