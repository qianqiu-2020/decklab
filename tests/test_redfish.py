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
from decklab_core.maintenance import diagnostic_summary
from decklab_core.redfish import redfish_actions
from decklab_core.storage import Store
from decklab_core.tasks import TaskError
from test_integration_client import MemoryHTTP


TLS = Path(__file__).parent / 'fixtures/backend-tls'
IDS = ('971229f5-e460-45d6-baf2-e1cb4949bdf2', '1730ffbd-b51c-4ba4-8556-67311b429d21')
PROCESSOR_ASSETS = ('EXAMPLE-CPU-29A1', 'EXAMPLE-CPU-29B2')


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

    def processor_config(self, server, systems, index=0):
        config = self.config(server, index)
        del config['system_uuid']
        config.update(processor_id='cpu0', processor_serial_number=PROCESSOR_ASSETS[index])
        path = '/redfish/v1/Systems/' + config['system_id']
        system = systems[path]
        del system['UUID']
        system['Links'] = {'ManagedBy': [{'@odata.id': '/redfish/v1/Managers/Rack'}]}
        action = system['Actions']['#ComputerSystem.Reset']
        action.pop('ResetType@Redfish.AllowableValues')
        info_path = path + '/ResetActionInfo'
        action['@Redfish.ActionInfo'] = info_path
        systems[info_path] = {'Parameters': [{'Name': 'ResetType', 'AllowableValues': ['On', 'ForceOff']}]}
        processor_path = path + '/Processors/cpu0'
        systems[processor_path] = {'@odata.id': processor_path, 'Id': 'cpu0', 'ProcessorType': 'CPU',
                                   'SerialNumber': PROCESSOR_ASSETS[index], 'Status': {'State': 'Enabled'}}
        return config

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

    def test_processor_asset_mapping_rejects_blank_placeholders_duplicates_and_other_identity_modes(self):
        with rack() as (server, systems, requests):
            config = self.processor_config(server, systems)
            for change in ({'processor_id': ''}, {'processor_id': 'cpu0/../cpu1'}, {'processor_serial_number': ''},
                           {'processor_serial_number': '0-0-0'}, {'processor_serial_number': 'F.F.F'},
                           {'processor_serial_number': 'not_available'}, {'processor_serial_number': 'CPU0'},
                           {'processor_serial_number': 'Node0'}, {'system_uuid': IDS[0]},
                           {'chassis_id': 'Rack'}, {'serial_number': 'RACK-ASSET'}):
                with self.subTest(change=change), self.assertRaises(ValueError):
                    redfish_actions(dict(config, **change))
            second = self.processor_config(server, systems, 1)
            second['processor_serial_number'] = PROCESSOR_ASSETS[0].lower()
            with self.assertRaisesRegex(ValueError, 'duplicate Redfish processor asset serial'):
                HardwareBook({'boards': {'module-a': {'control': config}, 'module-b': {'control': second}}})
            self.assertEqual(requests, [])

    def test_processor_pin_does_not_fall_back_for_replaced_offline_or_malformed_module(self):
        with rack() as (server, systems, requests):
            config = self.processor_config(server, systems)
            action = redfish_actions(config)['power-on']
            path = action.target.path
            processor_path = path + '/Processors/cpu0'
            asset = systems[processor_path].copy()
            info = action.target.inspect(lambda: None)
            self.assertEqual((info['system_uuid'], info['power_state'], info['actions']),
                             ('', 'Off', ['power-on', 'power-off']))
            self.assertRegex(info['resource_id'], r'^redfish-processor:[a-f0-9]{64}$')
            self.assertNotIn(PROCESSOR_ASSETS[0], json.dumps(info))
            systems[path]['UUID'] = IDS[1]
            self.assertEqual(action.target.inspect(lambda: None)['resource_id'], info['resource_id'])
            variants = [{'SerialNumber': PROCESSOR_ASSETS[1]}, {'SerialNumber': None},
                        {'Status': {'State': 'Absent'}}, {'Status': []}, {'ProcessorType': 'Accelerator'},
                        {'Id': 'cpu1'}, {'@odata.id': '/redfish/v1/Systems/Node1/Processors/cpu0'},
                        {'@odata.id': 'https://foreign.example.test' + processor_path}]
            for update in variants:
                with self.subTest(update=update):
                    systems[processor_path] = dict(asset, **update)
                    outcomes = []
                    message = ('Redfish processor is absent; asset identity could not be verified'
                               if update.get('Status') == {'State': 'Absent'}
                               else 'Redfish processor identity changed or unavailable')
                    with self.assertRaisesRegex(TaskError, '^' + message + '$'):
                        action.run(lambda: None, outcome=outcomes.append)
                    self.assertEqual(outcomes, [])
            self.assertEqual({(method, route) for method, route, _ in requests},
                             {('GET', path), ('GET', path + '/ResetActionInfo'), ('GET', processor_path)})

    def test_management_diagnostics_explain_absence_before_registering_board(self):
        with rack() as (server, systems, requests):
            serial = 'private-asset'
            control = self.processor_config(server, systems)
            manager = Manager(None, hardware=HardwareBook({'boards': {serial: {'control': control}}}))
            self.addCleanup(manager.close)
            target = manager.hardware.management_targets[serial]
            system = systems[target.path + '/Processors/cpu0']
            system['Status'] = {'State': 'Absent'}
            self.assertEqual(diagnostic_summary(manager, self.secret.parent, 0)['management'][0]['state'], 'pending')
            manager._poll_management_target(serial, target)
            result = diagnostic_summary(manager, self.secret.parent, 0)
            self.assertFalse(result['boards'])
            self.assertEqual(result['management'][0]['state'], 'processor-absent')
            self.assertEqual(result['management'][0]['provider'], 'redfish')
            for private in (serial, PROCESSOR_ASSETS[0], str(self.secret), control['url']):
                self.assertNotIn(private, json.dumps(result))
            self.assertTrue(all(method == 'GET' for method, _, _ in requests))

    def test_processor_pinned_module_publishes_stable_id_and_uses_normal_board_task(self):
        with rack() as (server, systems, requests):
            control = self.processor_config(server, systems, 1)
            store = Store(':memory:')
            self.addCleanup(store.close)
            manager = Manager(store, hardware=HardwareBook({'boards': {'module-b': {'control': control}}}))
            self.addCleanup(manager.close)
            target = manager.hardware.management_targets['module-b']
            manager._poll_management_target('module-b', target)
            board = manager.boards['module-b']
            device = manager.resolve(board.label)
            self.assertEqual(board.record['info']['management_id'], target.resource_id)
            self.assertEqual(device.snapshot()['management']['resource_id'], target.resource_id)
            with mock.patch.object(decklabctl, 'urlopen', side_effect=MemoryHTTP(manager)):
                client = decklabctl.Client('http://fixture.invalid', token='dummy')
                client.actor = 'platform-contract'
                client.select_mapping({'serial': 'module-b', 'platform_device_id': 'slot1',
                                       'connection_id': device.connection_id})
                client.claim_board(60)
                try:
                    def submit(request_id):
                        result = client.submit_task('hardware-power-on', request_id)
                        with manager.tasks._lock:
                            active = manager.tasks._active.get(result['task']['id'])
                        if active:
                            active[1].join(2)
                        return client.task_by_request(request_id)['task']

                    task = submit('redfish-processor-task')
                    self.assertEqual((task['state'], task['outcome']), ('completed', 'acknowledged'), task)
                    # A replacement after discovery invalidates the next task even with a live lease.
                    systems[target.path + '/Processors/cpu0']['SerialNumber'] = PROCESSOR_ASSETS[0]
                    rejected = submit('redfish-replaced-module')
                    self.assertEqual((rejected['state'], rejected['outcome']), ('failed', 'not-issued'), rejected)
                finally:
                    client.release_board()
            manager._poll_management_target('module-b', target)
            self.assertFalse(device.snapshot()['management']['reachable'])
            self.assertEqual([entry for entry in requests if entry[0] == 'POST'],
                             [('POST', target.path + '/Actions/ComputerSystem.Reset', {'ResetType': 'On'})])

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
