"""Protected control/collector integration on fake attachments; never opens a tty."""
from contextlib import contextmanager
from concurrent.futures import ThreadPoolExecutor
import json
import tempfile
import threading
from types import SimpleNamespace
import unittest
from unittest import mock
from urllib.error import HTTPError
from urllib.parse import urlencode
from urllib.request import Request, urlopen

from decklab_core import control_server, device as device_module, web
from decklab_core.agent_grants import AgentGrantStore, attach_agent_grants
from decklab_core.devices import Manager
from decklab_core.httpd import BoundedThreadingTCPServer
from decklab_core.profiles import ProfileBook
from decklab_core.models import Board
from decklab_core.storage import Store


def api_request(url, route, token, payload=None, query=None, headers=None):
    if query:
        route += '?' + urlencode(query)
    data = None if payload is None else json.dumps(payload).encode()
    request = Request(url + route, data=data, headers={
        'Authorization': 'Bearer ' + token, 'Content-Type': 'application/json', **(headers or {})})
    try:
        with urlopen(request, timeout=5) as response:
            return response.status, json.load(response)
    except HTTPError as response:
        with response:
            return response.code, json.load(response)


@contextmanager
def protected_connection():
    """A real authenticated API with manual/unknown OS and in-memory registry."""
    with tempfile.TemporaryDirectory() as directory, mock.patch.object(device_module, 'LOG_ROOT', directory):
        store, grants = Store(':memory:'), AgentGrantStore(':memory:')
        manager = Manager(store, profiles=ProfileBook({
            'default': 'raw', 'profiles': {'raw': {'probe': 'manual'}}}))
        attach_agent_grants(manager, grants)
        device = device_module.Device('fake-usb-port', 'FAKE-COM7', manager)
        device.fd, device.present = 98765, True
        manager.devices[device.by_path] = device
        class Control(control_server.ControlHandler):
            auth_token = 'fixture-owner-token'
            grant_store = grants
            trust_loopback = False
            agent_tokens = {}
        with BoundedThreadingTCPServer(('127.0.0.1', 0), web.Handler) as collector, \
                BoundedThreadingTCPServer(('127.0.0.1', 0), Control) as control, \
                mock.patch.object(device, 'send', return_value=(True, '')) as send, \
                mock.patch.object(device, 'run_probe', side_effect=AssertionError('unexpected OS probe')) as probe:
            collector.manager = manager
            Control.collector_socket = collector.server_address
            workers = [threading.Thread(target=server.serve_forever, daemon=True)
                       for server in (collector, control)]
            for worker in workers:
                worker.start()
            fixture = SimpleNamespace(url='http://127.0.0.1:%d' % control.server_address[1],
                owner_token=Control.auth_token, grant_store=grants, manager=manager,
                device=device, send=send, probe=probe, control=control)
            try:
                status, issued = api_request(fixture.url, '/api/agent-share', fixture.owner_token,
                    {'scope': 'connection', 'key': device.key, 'connection_id': device.connection_id})
                if status != 200:
                    raise AssertionError('could not issue connection grant: ' + repr(issued))
                fixture.token, fixture.grant = issued['token'], issued['grant']
                yield fixture
            finally:
                device.fd, device.present = None, False
                with device.cv:
                    device.cv.notify_all()
                for server in (collector, control):
                    server.shutdown()
                for worker in workers:
                    worker.join(timeout=3)
                manager.close()
                grants.close()
                store.close()


class ConnectionAccessTests(unittest.TestCase):
    def test_device_history_only_reaches_owner_through_control_proxy(self):
        with protected_connection() as fixture:
            device = fixture.device
            device.simulated = True
            record = fixture.manager.store.bind({'serial': 'SN-EXAMPLE-A', 'serial_source': 'device-tree'},
                                                device.by_path, device.dev, 'Previous')
            fixture.manager.boards[record['serial']] = Board(record)
            def inventory(token, **headers):
                status, payload = api_request(fixture.url, '/api/devices', token, headers=headers)
                self.assertEqual(status, 200, payload)
                return [row['port_candidate'] for row in payload['devices'] if 'port_candidate' in row]

            self.assertEqual(inventory(fixture.owner_token)[0]['serial'], record['serial'])
            all_token, _ = fixture.grant_store.issue('all')
            single, _ = fixture.grant_store.issue('device', record['serial'])
            status, share = api_request(fixture.url, '/api/share-link', fixture.owner_token, {})
            self.assertEqual(status, 200)
            legacy = share['path'].rsplit('/share/', 1)[1]
            for token in (all_token, single, fixture.token, legacy):
                self.assertFalse(inventory(token, **{'X-DeckLab-Owner': '1'}))
            member, _ = fixture.grant_store.invite_collaborator('Observer', 'observer', False, 3600)
            request = Request(fixture.url + '/api/devices', headers={'Cookie': 'decklab_share=' + member})
            with urlopen(request, timeout=5) as response:
                self.assertNotIn('port_candidate', response.read().decode())

    def test_registry_state_survives_empty_filtered_device_directory(self):
        with protected_connection() as fixture:
            fixture.device.simulated = True
            all_token, _ = fixture.grant_store.issue('all')
            single, _ = fixture.grant_store.issue('device', 'SN-EXAMPLE-OFFLINE')
            fixture.device.connection_id = 'replacement-connection'
            original = fixture.device.snapshot

            def degraded():
                return dict(original(), registry_degraded=True)

            with mock.patch.object(fixture.device, 'snapshot', degraded):
                for token, count in ((fixture.owner_token, 1), (all_token, 1), (single, 0), (fixture.token, 0)):
                    status, body = api_request(fixture.url, '/api/devices', token)
                    self.assertEqual(status, 200)
                    self.assertEqual(len(body['devices']), count)
                    self.assertIs(body['registry_degraded'], True)
                    self.assertNotIn('registry', body)
                self.assertEqual(set(body), {'devices', 'server_time', 'registry_degraded'})
            status, body = api_request(fixture.url, '/api/devices', fixture.token)
            self.assertEqual(status, 200)
            self.assertEqual(body['devices'], [])
            self.assertIs(body['registry_degraded'], False)

    def test_terminal_wait_returns_new_bytes_and_honors_revocation_during_read(self):
        with protected_connection() as fixture, ThreadPoolExecutor(max_workers=1) as executor:
            device = fixture.device
            device.record = fixture.manager.store.bind({'serial': 'SN-FIXTURE', 'serial_source': 'device-tree'},
                device.by_path, device.dev, 'identified-label')
            device.board.attach(device)
            fixture.manager.boards[device.serial] = device.board
            token, grant = fixture.grant_store.issue('device', device.serial)
            device.append(b'initial archivable bytes\r\n')
            begin_read = threading.Event()
            original = device.read

            def read(*args, **kwargs):
                begin_read.set()
                return original(*args, **kwargs)

            def wait_for_output():
                query = {'key': device.key, 'connection_id': device.connection_id,
                         'off': device.now_off(), 'window': 'page', 'max_bytes': 128, 'wait_seconds': 3}
                begin_read.clear()
                pending = executor.submit(api_request, fixture.url, '/api/session', token, query=query)
                self.assertTrue(begin_read.wait(2))
                self.assertFalse(pending.done())
                return pending

            with mock.patch.object(device, 'read', side_effect=read):
                status, stale = api_request(fixture.url, '/api/session', token, query={
                    'key': device.key, 'connection_id': 'previous-connection', 'wait': 0})
                self.assertEqual(status, 404)
                self.assertNotIn('data', stale)
                self.assertFalse(begin_read.is_set())
                pending = wait_for_output()
                device.append(b'new output\r\n')
                code, payload = pending.result(timeout=4)
                self.assertEqual((code, payload['data']), (200, 'new output\r\n'))
                pending = wait_for_output()
                fixture.grant_store.revoke(grant['id'])
                device.append(b'after revocation\r\n')
                code, payload = pending.result(timeout=4)
                self.assertEqual((code, payload['code']), (401, 'unauthorized'))
                self.assertNotIn('data', payload)

    def test_only_owner_can_delete_the_checked_shell_case_revision(self):
        route = '/api/board-test-cases'
        with protected_connection() as fixture:
            def request(payload=None, token=None):
                return api_request(fixture.url, route, token or fixture.owner_token, payload)

            draft = {'name': 'Temporary CI check', 'script': 'true', 'timeout': 5}
            status, saved = request(draft)
            self.assertEqual(status, 200)
            case = saved['case']['id']
            status, edited = request(dict(draft, id=case, revision=1))
            self.assertEqual(status, 200)
            self.assertEqual(edited['case']['revision'], 2)
            deletion = {'action': 'delete', 'id': case, 'revision': 1}
            self.assertEqual(request(deletion)[0], 409)
            self.assertEqual(request(dict(deletion, id='rtc-wake'))[0], 400)
            current = dict(deletion, revision=2)
            self.assertEqual(request(current, fixture.token)[0], 403)
            self.assertIn(edited['case'], request()[1]['cases'])
            self.assertEqual(request(current), (200, {'deleted': {'id': case, 'revision': 2}}))
            self.assertEqual(request(current)[0], 409)
            status, remaining = request()
            self.assertEqual(status, 200)
            self.assertNotIn(case, {row['id'] for row in remaining['cases']})
            self.assertIn('rtc-wake', {row['id'] for row in remaining['cases']})

    def test_windows_installer_requires_same_origin_local_owner_and_version_only(self):
        with protected_connection() as fixture:
            launch = fixture.control.open_update_installer = mock.Mock()
            local = {'Origin': fixture.url}
            check = {'current': '1.19.103', 'platform': 'windows'}
            with mock.patch('decklab_core.updates.check_update', return_value=check.copy()):
                self.assertTrue(api_request(fixture.url, '/api/update-check', fixture.owner_token)[1]['local_install'])
                self.assertFalse(api_request(fixture.url, '/api/update-check', fixture.owner_token,
                    headers={'Host':'updates.example.test'})[1]['local_install'])
            for hdrs in ({}, {'Origin':'https://updates.example.test'},
                         {**local, 'Host':'updates.example.test'}, {**local, 'X-Forwarded-For':'192.0.2.20'}):
                self.assertEqual(api_request(fixture.url, '/api/update-install', fixture.owner_token,
                    {'version':'1.19.104'}, headers=hdrs)[0], 403)
            self.assertEqual(api_request(fixture.url, '/api/update-install', fixture.token,
                {'version':'1.19.104'}, headers=local)[0], 403)
            self.assertEqual(api_request(fixture.url, '/api/update-install', fixture.owner_token,
                {'version':'1.19.104', 'url':'https://updates.example.test/setup.exe'}, headers=local)[0], 400)
            launch.assert_not_called()
            code, result = api_request(fixture.url, '/api/update-install', fixture.owner_token,
                {'version':'1.19.104'}, headers=local)
            self.assertEqual((code, result['state']), (200, 'installer-opened'))
            launch.assert_called_once_with('1.19.104')
            failure = fixture.control.update_install_failure = {'version': '1.19.104', 'exit_code': 2}
            self.assertEqual(api_request(fixture.url, '/api/access', fixture.owner_token)[1]
                             ['update_install_failure'], failure)
            self.assertNotIn('update_install_failure', api_request(fixture.url, '/api/access', fixture.owner_token,
                             headers={'Host': 'updates.example.test'})[1])

    def test_only_the_owner_can_read_the_host_usb_tree(self):
        with protected_connection() as fixture:
            result = {'available': True, 'buses': [], 'recorded': []}
            with mock.patch('decklab_core.usb_topology.usb_tree', return_value=result) as read:
                self.assertEqual(api_request(fixture.url, '/api/usb-topology', fixture.owner_token), (200, result))
                self.assertEqual(api_request(fixture.url, '/api/usb-topology', fixture.token)[0], 403)
                all_token, _ = fixture.grant_store.issue('all')
                self.assertEqual(api_request(fixture.url, '/api/usb-topology', all_token)[0], 403)
                read.assert_called_once_with(fixture.manager)

    def test_linux_update_is_offered_only_when_the_local_installer_is_available(self):
        with protected_connection() as fixture:
            launch = fixture.control.open_update_installer = mock.Mock(return_value='install-started')
            fixture.control.update_installer_available = mock.Mock(return_value=False)
            local = {'Origin': fixture.url}
            check = {'current': '1.19.109', 'platform': 'linux'}
            with mock.patch('decklab_core.updates.check_update', return_value=check):
                self.assertFalse(api_request(fixture.url, '/api/update-check', fixture.owner_token)[1]['local_install'])
                self.assertEqual(api_request(fixture.url, '/api/update-install', fixture.owner_token,
                    {'version': '1.19.110'}, headers=local)[0], 403)
                fixture.control.update_installer_available.return_value = True
                self.assertTrue(api_request(fixture.url, '/api/update-check', fixture.owner_token)[1]['local_install'])
            self.assertEqual(api_request(fixture.url, '/api/local-update-lease', fixture.owner_token)[0], 404)
            self.assertEqual(api_request(fixture.url, '/api/update-install', fixture.owner_token,
                {'version': '1.19.110'}, headers=local), (200, {'ok': True, 'state': 'install-started'}))
            launch.assert_called_once_with('1.19.110')

    def test_web_only_update_requires_local_owner_and_reports_its_own_receipt(self):
        with protected_connection() as fixture:
            fixture.control.RequestHandlerClass.web_assets_enabled = True
            fixture.control.update_install_status = mock.Mock(return_value={})
            launch = fixture.control.open_update_installer = mock.Mock(return_value='install-started')
            local = {'Origin': fixture.url}
            payload = {'version': '1.19.117', 'component': 'web'}
            update = {'current': '1.19.116', 'platform': 'linux', 'web_package': {}, 'web_metadata': {}}
            with mock.patch('decklab_core.updates.check_update', side_effect=lambda: update.copy()), \
                    mock.patch('decklab_core.web_assets_update.compatible_release', return_value={
                        'version': payload['version'], 'size': 760000}) as binding:
                status, offer = api_request(fixture.url, '/api/update-check', fixture.owner_token)
                self.assertEqual(status, 200)
                self.assertEqual(offer['web_component'], {'version': payload['version'], 'size': 760000,
                                                         'can_install': True})
                self.assertNotIn('web_metadata', offer)
                self.assertNotIn('web_component', api_request(fixture.url, '/api/update-check', fixture.owner_token,
                                                            headers={'Host': 'updates.example.test'})[1])
                self.assertEqual(binding.call_count, 1)
            for token, headers in ((fixture.token, local), (fixture.owner_token, {}),
                                   (fixture.owner_token, {**local, 'X-Forwarded-For': '192.0.2.20'})):
                self.assertEqual(api_request(fixture.url, '/api/update-install', token, payload, headers=headers)[0], 403)
            launch.assert_not_called()
            self.assertEqual(api_request(fixture.url, '/api/update-install', fixture.owner_token, payload, headers=local),
                             (200, {'ok': True, 'state': 'install-started', 'component': 'web'}))
            launch.assert_called_once_with(payload['version'], web=True)
            receipt = {'version': payload['version'], 'state': 'installing', 'component': 'web'}
            fixture.control.update_install_status.return_value = receipt
            access = api_request(fixture.url, '/api/access', fixture.owner_token)[1]
            self.assertIsNone(access['web_component_version'])
            self.assertEqual(access['update_install_status'], receipt)

    def test_windows_web_update_diagnostics_require_local_owner_and_verified_runtime(self):
        with protected_connection() as fixture:
            handler = fixture.control.RequestHandlerClass
            handler.web_assets_enabled = True
            handler.web_runtime_supported = True
            update = {'current': '1.19.117', 'latest': '1.19.118', 'platform': 'windows'}
            launch = fixture.control.open_update_installer = mock.Mock()
            readiness = fixture.control.windows_web_update_status = mock.Mock()
            with mock.patch('decklab_core.updates.check_update', side_effect=lambda: update.copy()), \
                    mock.patch('decklab_core.web_assets_update.compatible_release', return_value=None) as binding:
                for headers in ({'Host':'updates.example.test'}, {'X-Forwarded-For':'192.0.2.20'},
                                {'Sec-Fetch-Site':'cross-site'}, {'Origin':'https://updates.example.test'}):
                    code, offer = api_request(fixture.url, '/api/update-check', fixture.owner_token, headers=headers)
                    self.assertEqual(code, 200)
                    self.assertNotIn('web_update_status', offer)
                self.assertEqual(api_request(fixture.url, '/api/update-check', fixture.token)[0], 403)
                readiness.assert_not_called()
                for status in ('administrator-token', 'single-process', 'split-unavailable'):
                    with self.subTest(status=status):
                        readiness.return_value = status
                        code, offer = api_request(fixture.url, '/api/update-check', fixture.owner_token)
                        self.assertEqual(code, 200)
                        self.assertEqual(offer['web_update_status'], status)
                        self.assertNotIn('web_component', offer)
                        self.assertTrue(offer['local_install'])
                readiness.return_value = 'ready'
                handler.web_runtime_supported = False
                self.assertEqual(api_request(fixture.url, '/api/update-check', fixture.owner_token)[1]
                                 ['web_update_status'], 'split-unavailable')
                binding.assert_not_called()
                handler.web_runtime_supported = True
                ready = api_request(fixture.url, '/api/update-check', fixture.owner_token)[1]
                self.assertEqual(ready['web_update_status'], 'ready')
                self.assertNotIn('web_component', ready)
                binding.return_value = {'version':update['latest'],'size':128}
                ready = api_request(fixture.url, '/api/update-check', fixture.owner_token)[1]
                self.assertEqual(ready['web_component'], {'version':update['latest'],'size':128,'can_install':True})
            launch.assert_not_called()

    def test_windows_headless_web_offer_uses_the_frozen_installation_and_local_origin(self):
        with protected_connection() as fixture:
            fixture.control.RequestHandlerClass.web_assets_enabled = True
            fixture.control.RequestHandlerClass.web_runtime_supported = True
            update = {'current': '1.19.117', 'latest': '1.19.118', 'platform': 'windows',
                      'web_package': {}, 'web_metadata': {}}
            pending = {'component': 'web', 'state': 'downloading', 'version': '1.19.118'}
            fixture.control.web_update_only = True
            fixture.control.update_install_status = mock.Mock(return_value=pending)
            launch = fixture.control.open_update_installer = mock.Mock(return_value='install-started')
            with mock.patch('decklab_core.updates.check_update', side_effect=lambda: update.copy()), \
                    mock.patch('decklab_core.updates.installation_root', return_value='frozen-installation'), \
                    mock.patch('decklab_core.web_assets_update.compatible_release', return_value={
                        'version': update['latest'], 'size': 760000}) as binding:
                offer = api_request(fixture.url, '/api/update-check', fixture.owner_token)[1]
                self.assertFalse(offer['local_install'])
                self.assertEqual(offer['web_component']['version'], update['latest'])
                binding.assert_called_once()
                self.assertEqual(binding.call_args.args[1], 'frozen-installation')
                self.assertEqual(binding.call_args.kwargs, {'active_version': None, 'runtime_supported': True,
                                                            'platform': 'windows'})
                offsite = api_request(fixture.url, '/api/update-check', fixture.owner_token,
                                      headers={'Host': 'updates.example.test'})[1]
                self.assertNotIn('web_component', offsite)
                self.assertEqual(binding.call_count, 1)
            payload = {'version': update['latest'], 'component': 'web'}
            for route in ('/api/update-install', '/api/components/desktop/install', '/api/components/titanx/install'):
                status, _ = api_request(fixture.url, route, fixture.owner_token, {'version': update['latest']},
                                        headers={'Origin': fixture.url})
                self.assertEqual(status, 409 if route == '/api/update-install' else 403)
            launch.assert_not_called()
            self.assertEqual(api_request(fixture.url, '/api/update-install', fixture.token, payload,
                                        headers={'Origin': fixture.url})[0], 403)
            self.assertEqual(api_request(fixture.url, '/api/update-install', fixture.owner_token, payload,
                                        headers={'Origin': fixture.url}),
                             (200, {'ok': True, 'state': 'install-started', 'component': 'web'}))
            launch.assert_called_once_with('1.19.118', web=True)
            self.assertEqual(api_request(fixture.url, '/api/access', fixture.owner_token)[1]
                             ['update_install_status'], pending)
            self.assertNotIn('update_install_status', api_request(fixture.url, '/api/access', fixture.owner_token,
                             headers={'Host': 'updates.example.test'})[1])

    def test_only_the_owner_can_sample_usb_throughput(self):
        with protected_connection() as fixture:
            result = {'available': True, 'dropped': 0, 'devices': {}}
            with mock.patch('decklab_core.usb_throughput.usb_throughput', return_value=result) as sample:
                self.assertEqual(api_request(fixture.url, '/api/usb-throughput', fixture.owner_token), (200, result))
                self.assertEqual(api_request(fixture.url, '/api/usb-throughput', fixture.token)[0], 403)
                all_token, _ = fixture.grant_store.issue('all')
                self.assertEqual(api_request(fixture.url, '/api/usb-throughput', all_token)[0], 403)
                sample.assert_called_once_with(fixture.manager)

    def test_remote_owner_can_read_update_receipts_without_an_installation_token(self):
        with protected_connection() as fixture:
            handler = fixture.control.RequestHandlerClass
            handler.web_assets_enabled = True
            handler.web_assets = SimpleNamespace(version='1.19.136', digest='a' * 64)
            rollback = fixture.control.web_rollback_offer = mock.Mock(
                return_value={'version': '1.19.135', 'token': 'b' * 64})
            fixture.control.open_web_rollback = mock.Mock()
            fixture.control.open_update_installer = mock.Mock()
            receipt = fixture.control.update_install_status = mock.Mock(return_value={
                'state': 'installing', 'component': 'web-rollback', 'version': '1.19.135', 'updated': 100.5,
            })
            route = '/api/update-status'
            headers = {'Host': 'updates.example.test'}
            all_token, _ = fixture.grant_store.issue('all')
            for token in (fixture.token, all_token):
                self.assertEqual(api_request(fixture.url, route, token, headers=headers)[0], 403)
            rollback.assert_not_called()
            receipt.assert_not_called()
            with mock.patch('decklab_core.updates.check_update', side_effect=AssertionError('network access')):
                status, result = api_request(fixture.url, route, fixture.owner_token, headers=headers)
                self.assertEqual(status, 200, result)
                self.assertEqual(result['web_update_status'], 'ready')
                self.assertEqual(result['web_component_version'], '1.19.136')
                self.assertEqual(result['web_rollback_version'], '1.19.135')
                self.assertEqual(result['update_install_status'], receipt.return_value)
                self.assertNotIn('b' * 64, json.dumps(result))
                access = api_request(fixture.url, '/api/access', fixture.owner_token)[1]
                self.assertEqual(result['package_version'], access['package_version'])
                self.assertEqual(result['update_install_status'], access['update_install_status'])
                receipt.return_value.update(state='failed', exit_code=9, error='local installer detail', updated=101.5)
                failed = api_request(fixture.url, route, fixture.owner_token, headers=headers)[1]
                self.assertNotIn('update_install_status', failed)
                self.assertEqual(failed['update_install_failure'], {
                    'version': '1.19.135', 'exit_code': 9, 'component': 'web-rollback', 'updated': 101.5,
                })
                local = api_request(fixture.url, '/api/access', fixture.owner_token)[1]
                self.assertEqual(local['update_install_failure']['error'], 'local installer detail')
                self.assertEqual(local['update_install_failure']['updated'], 101.5)
                desktop_failure = {'version': '1.19.136', 'exit_code': 2, 'component': 'desktop'}
                fixture.control.update_install_failure = desktop_failure
                local = api_request(fixture.url, '/api/access', fixture.owner_token)[1]
                remote = api_request(fixture.url, route, fixture.owner_token, headers=headers)[1]
                self.assertEqual(local['update_install_failure'], desktop_failure)
                self.assertEqual(remote['update_install_failure'], desktop_failure)
            self.assertEqual(api_request(fixture.url, '/api/update-web-rollback', fixture.owner_token,
                                         headers=headers)[0], 403)
            fixture.control.open_update_installer.assert_not_called()
            fixture.control.open_web_rollback.assert_not_called()

    def test_device_grant_binding_keeps_the_requested_generation(self):
        with protected_connection() as fixture:
            device = fixture.device
            record = fixture.manager.store.bind({'serial':'SAMPLE-BOARD', 'hostname':'board-one',
                'identity_status':'confirmed', 'serial_source':'device-tree'}, device.by_path, device.dev)
            board = Board(record)
            fixture.manager.boards[board.serial] = board
            board.attach(device)
            token, _ = fixture.grant_store.issue('device', device.serial)
            query = {'key': device.key, 'serial': device.serial,
                     'connection_id': device.connection_id, 'adb_binding': '1'}
            start = {k: v for k, v in query.items() if k != 'adb_binding'}
            start['adb_discovery'] = 'start'
            with mock.patch.object(fixture.manager.adb_discovery, 'start', return_value='round') as scan:
                self.assertEqual(api_request(fixture.url, '/api/hardware', token, query=start),
                                 (200, {'adb_scan': 'round', 'key': device.key}))
                self.assertEqual(api_request(fixture.url, '/api/hardware', fixture.token, query=start)[0], 403)
                self.assertEqual(api_request(fixture.url, '/api/hardware', token, query=dict(start, serial='other'))[0], 403)
                scan.assert_called_once()
            self.assertEqual(api_request(fixture.url, '/api/hardware', token,
                                         query=dict(query, adb_scan='unknown'))[0], 409)
            with mock.patch('decklab_core.board_cases.adb_binding', return_value={'serial': device.serial}) as read:
                status, data = api_request(fixture.url, '/api/hardware', token, query=query)
                self.assertEqual(status, 200, data)
                self.assertEqual(data['adb_binding']['serial'], device.serial)
                query['connection_id'] = 'earlier'
                self.assertEqual(api_request(fixture.url, '/api/hardware', token, query=query)[0], 404)
                self.assertEqual(api_request(fixture.url, '/api/hardware', fixture.token, query=query)[0], 403)
                read.assert_called_once()

    def test_board_grant_reads_the_wiring_revision_needed_for_hardware_tasks(self):
        with protected_connection() as fixture:
            device = fixture.device
            record = fixture.manager.store.bind({'serial': 'SAMPLE-BOARD', 'identity_status': 'confirmed',
                'serial_source': 'device-tree'}, device.by_path, device.dev)
            board = Board(record)
            fixture.manager.boards[board.serial] = board
            board.attach(device)
            token, _ = fixture.grant_store.issue('device', device.serial)
            wiring = {'name': 'fixture slot', 'number': 1, 'revision': 'a' * 64}
            query = {'key': device.key, 'connection_id': device.connection_id}
            with mock.patch.object(fixture.manager.hardware, 'wiring', return_value=wiring) as read:
                for credential in (fixture.owner_token, token):
                    status, data = api_request(fixture.url, '/api/hardware', credential, query=query)
                    self.assertEqual(status, 200, data)
                    self.assertEqual(data['wiring'], wiring)
                self.assertEqual({call.args for call in read.call_args_list}, {(device.serial,)})
            with mock.patch.object(fixture.manager.hardware, 'wiring', return_value=None):
                status, data = api_request(fixture.url, '/api/hardware', token, query=query)
                self.assertEqual(status, 200, data)
                self.assertIsNone(data['wiring'], 'an unconfigured board pins the empty revision')

    def test_unidentified_raw_access_and_grant_revocation_use_real_protected_api(self):
        with protected_connection() as fixture:
            device, token = fixture.device, fixture.token
            status, listed = api_request(fixture.url, '/api/devices', token)
            self.assertEqual(status, 200)
            self.assertEqual([item['key'] for item in listed['devices']], [device.key])
            self.assertEqual(listed['devices'][0]['serial'], '')
            device.append(b'unsupported-os> ')
            status, terminal = api_request(fixture.url, '/api/session', token,
                query={'key': device.key, 'sid': 'serial', 'off': 0})
            self.assertEqual(status, 200)
            self.assertIn('unsupported-os>', terminal['data'])
            status, _ = api_request(fixture.url, '/api/session-send', token,
                {'key': device.key, 'sid': 'serial', 'data': 'help\r'})
            self.assertEqual(status, 200)
            fixture.send.assert_called_once_with('help\r')
            fixture.probe.assert_not_called()
            fixture.grant_store.revoke(fixture.grant['id'])
            self.assertEqual(api_request(fixture.url, '/api/devices', token)[0], 401)

    def test_same_connection_remains_discoverable_after_identification_but_replacement_is_denied(self):
        with protected_connection() as fixture:
            device, token = fixture.device, fixture.token
            # Simulate a separately completed identity bind without exercising a shell.
            record = fixture.manager.store.bind({'serial': 'SN-FIXTURE', 'serial_source': 'device-tree'},
                device.by_path, device.dev, 'identified-label')
            device.record = record
            device.board.attach(device)
            fixture.manager.boards[device.serial] = device.board
            status, listed = api_request(fixture.url, '/api/devices', token)
            self.assertEqual(status, 200)
            self.assertEqual([item['key'] for item in listed['devices']], ['identified-label'])
            old_connection = device.connection_id
            device.connection_id = 'replacement-connection'
            status, listed = api_request(fixture.url, '/api/devices', token)
            self.assertEqual(status, 200)
            self.assertEqual(listed['devices'], [])
            status, _ = api_request(fixture.url, '/api/session-send', token,
                {'key': device.key, 'connection_id': old_connection, 'sid': 'serial', 'data': 'help\r'})
            self.assertEqual(status, 404)
            fixture.send.assert_not_called()

    def test_uart_grant_rejects_ssh_and_adb_before_forwarding_terminal_requests(self):
        with protected_connection() as fixture:
            device = fixture.device
            device.record = fixture.manager.store.bind({'serial': 'SN-FIXTURE', 'serial_source': 'device-tree'},
                device.by_path, device.dev, 'identified-label')
            device.board.attach(device)
            fixture.manager.boards[device.serial] = device.board
            target = {'key': device.key, 'serial': device.serial, 'connection_id': device.connection_id}
            with mock.patch.object(web.Handler, '_post_payload', autospec=True,
                                   side_effect=lambda handler, route, payload: handler._json(200, {'ok': True})) as forward:
                for kind in ('ssh-connect', 'adb-connect'):
                    with self.subTest(kind=kind):
                        for route, body in (('/api/task-start', dict(target, kind=kind)), ('/api/' + kind, target)):
                            status, result = api_request(fixture.url, route, fixture.token, body)
                            self.assertEqual((status, result['code']), (403, 'board-grant-required'))
                forward.assert_not_called()

                token, _ = fixture.grant_store.issue('device', device.serial)
                status, _ = api_request(fixture.url, '/api/task-start', token, dict(target, kind='ssh-connect'))
                self.assertEqual(status, 200)
                self.assertEqual(forward.call_args.args[2]['serial'], device.serial)


if __name__ == '__main__':
    unittest.main()
