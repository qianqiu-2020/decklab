"""Real authenticated HTTPS across isolated Web/backend stores; no tty or USB I/O."""
from contextlib import closing, contextmanager
import http.client
import json
import os
from pathlib import Path
import shutil
import ssl
import subprocess
import sys
import tempfile
import threading
import time
from types import SimpleNamespace
import unittest
from unittest import mock
from urllib.parse import urlencode

from decklab_core import control_server, device as device_module
from decklab_core.agent_grants import AgentGrantStore, attach_agent_grants
from decklab_core.backend_link import BackendConfigurationError, BackendLink, server_context
from decklab_core.backend_server import BackendServer
from decklab_core.devices import Manager
from decklab_core.httpd import BoundedThreadingTCPServer
from decklab_core.profiles import ProfileBook
from decklab_core.remote_settings import configure_remote_control, node_snapshot
from decklab_core.settings_restart import configure_collector
from decklab_core.storage import Store
from decklab_core.web_settings import WebSettings
from test_connection_access import api_request
from test_flash_discovery_integration import FakeDiscoveryExecutor
from decklab_core.flash_runner import FlashBook

ROOT = Path(__file__).resolve().parents[1]
TOKEN = 'backend-fixture-' + 'b' * 40


def certificates(folder=None):
    fixture = ROOT / 'tests/fixtures/backend-tls'
    return fixture / 'certificate.pem', fixture / 'public-test-key.pem'


@contextmanager
def split_nodes(certificate, key):
    with tempfile.TemporaryDirectory() as directory:
        base = Path(directory)
        (base / 'backend').mkdir(); (base / 'web').mkdir()
        store = Store(base / 'backend/registry.sqlite3')
        grants = AgentGrantStore(base / 'web/agent-grants.sqlite3')
        manager = Manager(store, artifact_dir=base / 'backend/artifacts', profiles=ProfileBook({
            'default': 'raw', 'profiles': {'raw': {'probe': 'manual'}}}))
        backend_grants = attach_agent_grants(manager, base / 'backend/agent-grants.sqlite3')
        manager.flash_book, manager.flash_executor = FlashBook(), FakeDiscoveryExecutor()
        manager.flash_discovery_argv = ('fake-never-executed',)
        backend_settings = WebSettings(base / 'backend/web-settings.json', {
            'DECKLAB_BASE': str(base / 'backend'), 'DECKLAB_BACKEND_CERT': str(certificate),
            'DECKLAB_BACKEND_KEY': str(key), 'DECKLAB_BACKEND_TOKEN': TOKEN})
        device = device_module.Device('fake-port', 'FAKE-COM4', manager)
        device.fd, device.present = 98765, True
        manager.devices[device.by_path] = device
        with BackendServer(('127.0.0.1', 0), server_context(str(certificate), str(key)), TOKEN) as backend:
            backend.manager, backend.host_settings = manager, backend_settings
            configure_collector(backend, backend_settings)
            url = 'https://127.0.0.1:%d' % backend.server_address[1]
            settings = WebSettings(base / 'web/web-settings.json', {'DECKLAB_BASE': str(base / 'web'),
                'DECKLAB_BACKEND_URL': url, 'DECKLAB_BACKEND_TOKEN': TOKEN,
                'DECKLAB_BACKEND_CA': str(certificate)})
            class Control(control_server.ControlHandler):
                collector_link = BackendLink(url, TOKEN, str(certificate))
                collector_socket = str(base / 'web/this-socket-must-not-exist')
                auth_token = 'fixture-web-owner'
                grant_store = grants
                agent_tokens = {}
                trust_loopback = False
            Control.settings = settings
            with BoundedThreadingTCPServer(('127.0.0.1', 0), Control) as control, \
                    mock.patch.object(device, 'send', return_value=(True, '')) as send, \
                    mock.patch.object(device_module, 'LOG_ROOT', str(base / 'backend/logs')):
                settings.environment.update(DECKLAB_PORT=str(control.server_address[1]), DECKLAB_BIND='127.0.0.1')
                configure_remote_control(control, settings)
                workers = [threading.Thread(target=server.serve_forever, daemon=True) for server in (backend, control)]
                for worker in workers: worker.start()
                try:
                    yield SimpleNamespace(base=base, backend=backend, control=control, settings=settings,
                        backend_settings=backend_settings, device=device, send=send, grants=grants, manager=manager,
                        token=Control.auth_token, url='http://127.0.0.1:%d' % control.server_address[1],
                        backend_url=url, link=Control.collector_link)
                finally:
                    device.fd, device.present = None, False
                    with device.cv: device.cv.notify_all()
                    for server in (control, backend): server.shutdown()
                    for worker in workers: worker.join(timeout=3)
        manager.close(); backend_grants.close(); grants.close(); store.close()


class SplitNodeTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.folder = tempfile.TemporaryDirectory()
        cls.certificate, cls.key = certificates(cls.folder.name)

    @classmethod
    def tearDownClass(cls):
        cls.folder.cleanup()

    def test_https_devices_commands_and_authorization_revocation_keep_backend_ownership(self):
        with split_nodes(self.certificate, self.key) as f:
            code, issued = api_request(f.url, '/api/agent-share', f.token,
                {'scope': 'connection', 'key': f.device.key, 'connection_id': f.device.connection_id})
            self.assertEqual(code, 200, issued)
            token = issued['token']
            f.device.append(b'backend-only-output\r\n')
            code, devices = api_request(f.url, '/api/devices', token)
            self.assertEqual(code, 200, devices)
            self.assertEqual(devices['devices'][0]['dev'], 'FAKE-COM4')
            direct = control_server.mcp_station_query(f.control, '/api/devices', token, False)
            self.assertEqual(direct.status, 200, direct.payload)
            self.assertEqual(direct.payload['devices'], devices['devices'])
            code, data = api_request(f.url, '/api/session', token, query={'key': f.device.key, 'sid': 'serial', 'off': 0})
            self.assertEqual(code, 200, data); self.assertIn('backend-only-output', data['data'])
            code, result = api_request(f.url, '/api/session-send', token,
                {'key': f.device.key, 'sid': 'serial', 'data': 'help\r'})
            self.assertEqual(code, 200, result); f.send.assert_called_once_with('help\r')
            self.assertFalse((f.base / 'web/registry.sqlite3').exists())
            self.assertFalse((f.base / 'web/this-socket-must-not-exist').exists())
            self.assertEqual(api_request(f.url, '/api/settings?target=backend', token)[0], 403)
            self.assertEqual(api_request(f.url, '/api/backend-settings', token)[0], 404)
            self.assertEqual(api_request(f.url, '/api/settings-activate', token, {'revision': 'x'})[0], 404)
            code, result = api_request(f.url, '/api/agent-revoke', f.token, {'id': issued['grant']['id']})
            self.assertEqual(code, 200, result)
            self.assertEqual(api_request(f.url, '/api/devices', token)[0], 401)
            self.assertEqual(control_server.mcp_station_query(f.control, '/api/devices', token, False).status, 401)

    def test_board_plugin_market_installs_on_hardware_backend(self):
        route = '/api/plugins/board-control'
        plugin = {'id': 'esphome-board-driver', 'state': 'installing'}
        with split_nodes(self.certificate, self.key) as f, \
                mock.patch('decklab_core.web.BASE', str(f.base / 'backend')), \
                mock.patch('decklab_core.control_server.BASE', str(f.base / 'web')), \
                mock.patch('decklab_core.driver_components.updates.platform_name', return_value='linux'), \
                mock.patch('decklab_core.driver_components.install', return_value=plugin) as install, \
                mock.patch('decklab_core.driver_components.status', return_value=[plugin]) as catalog:
            code, grant = api_request(f.url, '/api/agent-share', f.token, {'scope': 'all'})
            self.assertEqual(code, 200, grant)
            self.assertEqual(api_request(f.url, route, grant['token'])[0], 403)
            self.assertEqual(api_request(f.url, route, grant['token'], {'id': plugin['id']})[0], 403)
            with closing(f.link.connection()) as backend:
                backend.request('GET', route, headers={'X-DeckLab-Actor': 'agent/test'})
                denied = backend.getresponse()
                self.assertEqual(denied.status, 403)
                denied.read()
            install.assert_not_called()
            catalog.assert_not_called()
            self.assertEqual(api_request(f.url, route, f.token, {'id': plugin['id'], 'path': '/tmp'})[0], 400)
            install.assert_not_called()
            self.assertEqual(api_request(f.url, route, f.token), (200, {'available': True, 'plugins': [plugin]}))
            self.assertEqual(api_request(f.url, route, f.token, {'id': plugin['id']}), (202, plugin))
            self.assertTrue(catalog.call_args_list)
            self.assertTrue(all(call.args == (str(f.base / 'backend'),) for call in catalog.call_args_list))
            install.assert_called_once_with(str(f.base / 'backend'), plugin['id'], 'linux')

    def test_revocation_retries_after_control_store_reopens_and_https_recovers(self):
        with split_nodes(self.certificate, self.key) as f:
            _, issued = api_request(f.url, '/api/agent-share', f.token, {'scope': 'all'})
            online = threading.Event()
            def connection(timeout):
                if not online.is_set():
                    raise ConnectionRefusedError('isolated backend link unavailable')
                return f.link.connection(timeout)
            original = control_server.RevocationReconciler(f.grants, connection, interval=.02).start()
            f.control.revocation_reconciler = original
            try:
                code, revoked = api_request(f.url, '/api/agent-revoke', f.token, {'id': issued['grant']['id']})
                self.assertEqual(code, 200, revoked)
                self.assertFalse(revoked['sessions_closed'])
                self.assertTrue(revoked['revocation_pending'])
                self.assertEqual(api_request(f.url, '/api/devices', issued['token'])[0], 401)
            finally:
                original.close()
            reopened = AgentGrantStore(str(f.base / 'web/agent-grants.sqlite3'))
            replacement = control_server.RevocationReconciler(reopened, connection, interval=.02)
            try:
                self.assertEqual(len(reopened.pending_revocations()), 1)
                online.set()
                replacement.start()
                deadline = time.monotonic() + 3
                while reopened.pending_revocations() and time.monotonic() < deadline:
                    time.sleep(.01)
                self.assertEqual(reopened.pending_revocations(), [])
                from decklab_core.agent_grants import GrantRevoked
                with self.assertRaises(GrantRevoked):
                    f.manager.agent_grants.check_actor(issued['grant']['actor'], 0)
                code, confirmed = api_request(f.url, '/api/agent-revoke', f.token, {'id': issued['grant']['id']})
                self.assertEqual(code, 200, confirmed)
                self.assertTrue(confirmed['sessions_closed'])
                self.assertFalse(confirmed['revocation_pending'])
            finally:
                replacement.close()
                reopened.close()

    def test_backend_rejects_web_credentials_and_untrusted_or_wrong_host_certificates(self):
        with split_nodes(self.certificate, self.key) as f:
            for supplied in ('', 'fixture-web-owner', 'decklab-ag-fake'):
                connection = http.client.HTTPSConnection(*f.backend.server_address,
                    context=ssl.create_default_context(cafile=str(self.certificate)), timeout=3)
                try:
                    connection.request('GET', '/api/devices', headers={'Authorization': 'Bearer ' + supplied})
                    self.assertEqual(connection.getresponse().status, 401)
                finally: connection.close()
            with self.assertRaises(ssl.SSLCertVerificationError):
                connection = BackendLink(f.backend_url, TOKEN).connection(3)
                try: connection.request('GET', '/api/devices')
                finally: connection.close()
            code, web_settings = api_request(f.url, '/api/settings', f.token)
            self.assertEqual(code, 200, web_settings)
            self.assertEqual(web_settings['node_role'], 'web')
            self.assertEqual(web_settings['configuration']['environment']['BACKEND_TOKEN'], {'$redacted': True})
            self.assertNotIn(TOKEN, json.dumps(web_settings))

    def test_web_reports_failed_backend_certificate_verification(self):
        with split_nodes(self.certificate, self.key) as f:
            with mock.patch.object(f.control.RequestHandlerClass, 'collector_link', BackendLink(f.backend_url, TOKEN)):
                code, error = api_request(f.url, '/api/devices', f.token)
                self.assertEqual(code, 503, error)
                self.assertEqual(error['code'], 'backend-unavailable')
                self.assertEqual(error['detail'], 'backend TLS certificate verification failed')
            self.assertEqual(api_request(f.url, '/api/devices', f.token)[0], 200)

    def test_settings_are_stored_on_the_selected_node_and_web_restart_never_restarts_backend(self):
        with split_nodes(self.certificate, self.key) as f:
            code, current = api_request(f.url, '/api/settings?target=backend', f.token)
            self.assertEqual(code, 200, current); self.assertEqual(current['node_role'], 'backend')
            code, saved = api_request(f.url, '/api/settings?target=backend', f.token,
                {'action': 'save', 'revision': current['revision'],
                 'configuration': {'version': 1, 'environment': {'BAUD': '9600'}}})
            self.assertEqual(code, 200, saved)
            self.assertEqual(f.backend_settings.read()['environment']['BAUD'], '9600')
            self.assertEqual(f.settings.read(), {'version': 1, 'environment': {}, 'documents': {}})
            _, current = api_request(f.url, '/api/settings', f.token)
            code, denied = api_request(f.url, '/api/settings', f.token,
                {'action': 'save', 'revision': current['revision'],
                 'configuration': {'version': 1, 'environment': {'BAUD': '19200'}}})
            self.assertEqual(code, 400, denied)
            code, saved = api_request(f.url, '/api/settings', f.token,
                {'action': 'save', 'revision': current['revision'],
                 'configuration': {'version': 1, 'environment': {'UI_LANGUAGE': 'zh-CN'}}})
            self.assertEqual(code, 200, saved)
            with mock.patch.object(f.control, 'shutdown') as shutdown:
                code, applying = api_request(f.url, '/api/settings', f.token,
                    {'action': 'activate', 'revision': saved['revision']})
                self.assertEqual(code, 202, applying)
                for _ in range(100):
                    if shutdown.called: break
                    threading.Event().wait(0.01)
                self.assertTrue(shutdown.called)
            self.assertFalse(f.backend.restart_requested)

    def test_displayed_desktop_document_can_be_saved_only_on_hardware_node(self):
        with split_nodes(self.certificate, self.key) as f:
            path = '/api/settings?target=backend'
            code, snapshot = api_request(f.url, path, f.token)
            self.assertEqual(code, 200)
            self.assertIn('desktop', snapshot['document_names'])
            patch = {'version': 1, 'documents': {'desktop': {'boards': {}}}}
            code, response = api_request(f.url, path, f.token, {
                'action': 'save', 'revision': snapshot['revision'], 'configuration': patch,
            })
            self.assertEqual(code, 200, response)
            self.assertEqual(f.backend_settings.read()['documents'], patch['documents'])
            _, web = api_request(f.url, '/api/settings', f.token)
            self.assertNotIn('desktop', web['document_names'])
            code, _ = api_request(f.url, '/api/settings', f.token, {
                'action': 'save', 'revision': web['revision'], 'configuration': patch,
            })
            self.assertEqual(code, 400)

    def test_upload_and_usb_discovery_use_backend_cache_and_cannot_be_delegated_to_connection_grant(self):
        with split_nodes(self.certificate, self.key) as f:
            code, listed = api_request(f.url, '/api/flash-discover', f.token)
            self.assertEqual(code, 200, listed)
            target = listed['targets'][0]
            code, result = api_request(f.url, '/api/flash-target', f.token,
                {'target_id': target['target_id'], 'target_generation': target['target_generation']})
            self.assertEqual(code, 200, result)
            code, created = api_request(f.url, '/api/artifact-create', f.token,
                {'target_id': target['target_id'], 'target_generation': target['target_generation'], 'name': 'image.bin', 'size': 3})
            self.assertEqual(code, 200, created)
            import base64
            artifact = created['artifact']['id']
            self.assertEqual(api_request(f.url, '/api/artifact-append', f.token,
                {'id': artifact, 'offset': 0, 'data_b64': base64.b64encode(b'abc').decode()})[0], 200)
            self.assertEqual(api_request(f.url, '/api/artifact-seal', f.token, {'id': artifact})[0], 200)
            self.assertTrue((f.base / 'backend/artifacts' / (artifact + '.bin')).exists())
            self.assertFalse((f.base / 'web/artifacts').exists())

    def test_sse_offsets_are_forwarded_immediately_and_revocation_stops_remote_access(self):
        with split_nodes(self.certificate, self.key) as f:
            _, issued = api_request(f.url, '/api/agent-share', f.token,
                {'scope':'connection','key':f.device.key,'connection_id':f.device.connection_id})
            f.device.append(b'one')
            connection = http.client.HTTPConnection(*f.control.server_address, timeout=3)
            route='/api/session-events?'+urlencode({'key':f.device.key,'sid':'serial','off':0})
            try:
                connection.request('GET',route,headers={'Authorization':'Bearer '+issued['token']})
                stream=connection.getresponse();self.assertEqual(stream.status,200)
                first=stream.readline();second=stream.readline()
                self.assertEqual(first,b'id: 3\n');self.assertIn(b'data:',second)
                f.grants.revoke(issued['grant']['id']);f.device.append(b'two')
                self.assertEqual(api_request(f.url,'/api/devices',issued['token'])[0],401)
            finally: connection.close()

    def test_remote_reset_runs_only_the_fixed_backend_helper(self):
        from decklab_core.hardware import HardwareBook
        with split_nodes(self.certificate,self.key) as f:
            record=f.manager.store.bind({'serial':'REMOTE-BOARD','serial_source':'device-tree'},f.device.by_path,f.device.dev,'remote-board')
            f.device.record=record;f.device.board.attach(f.device);f.manager.boards[f.device.serial]=f.device.board
            marker=f.base/'backend/reset-fixture.txt'
            f.manager.hardware=HardwareBook({'boards':{f.device.serial:{'reset':{
                'argv':[sys.executable,'-c','from pathlib import Path; Path('+repr(str(marker))+').write_text("fixture-reset")']}}}})
            code, started=api_request(f.url,'/api/task-start',f.token,{'kind':'hardware-reset','key':f.device.key,
                'serial':f.device.serial,'connection_id':f.device.connection_id})
            self.assertEqual(code,202,started)
            for _ in range(100):
                _,current=api_request(f.url,'/api/task',f.token,query={'id':started['task']['id'],'serial':f.device.serial})
                if current['task']['state'] not in ('queued','running'):break
                threading.Event().wait(.02)
            self.assertEqual(current['task']['state'],'completed',current)
            self.assertEqual(marker.read_text(),'fixture-reset')
            self.assertFalse((f.base/'web/reset-fixture.txt').exists())

    def test_flash_task_survives_web_reconnection_and_repeated_request_id_does_not_reflash(self):
        with split_nodes(self.certificate,self.key) as f:
            _,listed=api_request(f.url,'/api/flash-discover',f.token);target=listed['targets'][0]
            scope={key:target[key] for key in ('target_id','target_generation')}
            self.assertEqual(api_request(f.url,'/api/flash-target',f.token,scope)[0],200)
            _,created=api_request(f.url,'/api/artifact-create',f.token,dict(scope,name='fixture.img',size=3));artifact=created['artifact']['id']
            self.assertEqual(api_request(f.url,'/api/artifact-append',f.token,{'id':artifact,'offset':0,'data_b64':'YWJj'})[0],200)
            self.assertEqual(api_request(f.url,'/api/artifact-seal',f.token,{'id':artifact})[0],200)
            code,preview=api_request(f.url,'/api/flash-plan',f.token,dict(scope,mode='partitions',artifact_id=artifact,
                selections=[{'storage':'emmc','partition':'rootfs','artifact_id':artifact}],verify='if-supported'))
            self.assertEqual(code,200,preview)
            f.manager.flash_executor.block=True
            payload=dict(scope,kind='flash',plan_id=preview['plan']['id'],binding_revision=1,request_id='remote-single-flash-001')
            code,started=api_request(f.url,'/api/task-start',f.token,payload);self.assertEqual(code,202,started)
            self.assertTrue(f.manager.flash_executor.started.wait(3))
            # A different front door, with its own listener, reuses the same
            # remote backend. It creates no collector or registry copy.
            f.control.shutdown()
            handler=f.control.RequestHandlerClass
            with BoundedThreadingTCPServer(('127.0.0.1',0),handler) as fresh:
                worker=threading.Thread(target=fresh.serve_forever,daemon=True);worker.start()
                try:
                    code,repeated=api_request('http://127.0.0.1:%d'%fresh.server_address[1],'/api/task-start',f.token,payload)
                    self.assertEqual(code,202,repeated);self.assertEqual(repeated['task']['id'],started['task']['id'])
                    self.assertEqual(len(f.manager.flash_executor.executions),1)
                    f.manager.flash_executor.release.set()
                    for _ in range(100):
                        _,current=api_request('http://127.0.0.1:%d'%fresh.server_address[1],'/api/task',f.token,query=dict(scope,id=started['task']['id']))
                        if current['task']['state'] not in ('queued','running'):break
                        threading.Event().wait(.02)
                    self.assertEqual(current['task']['state'],'completed',current)
                    self.assertEqual(len(f.manager.flash_executor.executions),1)
                finally:fresh.shutdown();worker.join(timeout=3)


class BackendValidationTests(unittest.TestCase):
    def test_link_rejects_plaintext_redirect_credentials_and_invalid_header_tokens(self):
        for url in ('http://host:8899', 'https://user:secret@host', 'https://host/path',
                    'https://host?token=secret', 'https://host/#fragment', 'https://host:70000'):
            with self.subTest(url=url), self.assertRaises(BackendConfigurationError): BackendLink(url, TOKEN)
        for token in ('', 'short', 'x' * 32 + '\r\nInjected: true', '文' * 40):
            with self.subTest(token=repr(token)), self.assertRaises(BackendConfigurationError): BackendLink('https://localhost', token)
