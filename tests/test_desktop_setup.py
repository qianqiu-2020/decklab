"""Real bounded handshake/HTTP setup checks; no UART, target login or desktop input."""
from contextlib import contextmanager
from copy import deepcopy
import hashlib
import json
import os
from pathlib import Path
import secrets
import socket
import ssl
import struct
import tempfile
import sys
import threading
import time
from types import SimpleNamespace
import unittest
from unittest import mock
from urllib.parse import unquote, urlsplit, urlunsplit

from decklab_core.desktop import DesktopBook, DesktopSessions
from decklab_core.desktop_setup import checked_host, hosts_for, probe, receive
from decklab_core.tasks import TaskError
from decklab_core.web_settings import WebSettings
from test_desktop import Screen
import test_flash_discovery_integration as fixture


@contextmanager
def peer(handler):
    listener = socket.socket()
    listener.bind(('127.0.0.1', 0)); listener.listen()
    failures = []
    def serve():
        try:
            with listener.accept()[0] as stream:
                stream.settimeout(3)
                handler(stream)
        except Exception as error:
            failures.append(error)
    worker = threading.Thread(target=serve)
    worker.start()
    try:
        yield listener.getsockname()[1]
    finally:
        listener.close(); worker.join(4)
        if worker.is_alive():
            raise AssertionError('probe peer did not close')
        if failures:
            raise failures[0]


class ProbeTests(unittest.TestCase):
    def test_only_known_unicast_board_interfaces_are_selected(self):
        device = SimpleNamespace(probe_info={'ips': ['lo 127.0.0.1/8', 'docker0 172.17.0.1/16',
            'vethX 10.0.1.1/24', 'end0 10.0.0.2/24', 'wifi0 10.0.0.2/24',
            'eth1 2001:db8::5/64', 'eth2 fe80::1/64', 'eth3 224.0.0.1/4', 'bad input', None]})
        self.assertEqual(hosts_for(device), ['10.0.0.2', '2001:db8::5'])
        for host in ('http://example', 'user@example', '0.0.0.0', 'a/../../b', 'a%eth0', '.host', 'a..b', 'a\n'):
            with self.subTest(host=host), self.assertRaises(TaskError):
                checked_host(host)
        self.assertEqual(checked_host('2001:db8::5'), '2001:db8::5')

    def test_vnc_is_identified_from_real_banner_without_sending_authentication(self):
        sent = []
        def serve(stream):
            stream.sendall(b'RFB 003.008\n'); sent.append(stream.recv(1))
        with peer(serve) as port:
            result = probe('127.0.0.1', port, 'vnc')
        self.assertEqual(result['protocol_version'], 'RFB 003.008')
        self.assertEqual(sent, [b''])
        with peer(lambda s: s.sendall(b'HTTP/1.0 200')) as port:
            self.assertIsNone(probe('127.0.0.1', port, 'vnc'))

    def test_rdp_tls_pin_is_observation_only_and_no_credentials_follow(self):
        certs = Path(__file__).parent / 'fixtures/backend-tls'
        context = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
        context.load_cert_chain(certs / 'certificate.pem', certs / 'public-test-key.pem')
        received = []
        def serve(stream):
            received.append(receive(stream, 19))
            stream.sendall(bytes.fromhex('030000130ed000000000000200080002000000'))
            try:
                with context.wrap_socket(stream, server_side=True) as secured:
                    received.append(secured.recv(1))
            except (BrokenPipeError, ConnectionResetError, ConnectionAbortedError, ssl.SSLEOFError):
                # TLS 1.3 may write its final ticket after the probe has closed.
                # Windows can report the close while wrap_socket is returning.
                # The caller still asserts the exact certificate obtained by the
                # client; a failed client handshake cannot pass this test.
                received.append(b'')
        with peer(serve) as port:
            result = probe('127.0.0.1', port, 'rdp', timeout=2)
        expected = hashlib.sha256(ssl.PEM_cert_to_DER_cert((certs / 'certificate.pem').read_text())).hexdigest()
        self.assertEqual(result['certificate_sha256'], expected)
        self.assertFalse(result['certificate_trusted'])
        self.assertEqual(received[-1], b'')
        self.assertEqual(received[0][-4:], b'\x0b\x00\x00\x00')

    def test_legacy_rdp_is_detected_but_never_entered(self):
        sent = []
        def serve(stream):
            receive(stream, 19)
            stream.sendall(bytes.fromhex('0300000b06d00000000000'))
            sent.append(stream.recv(1))
        with peer(serve) as port:
            result = probe('127.0.0.1', port, 'rdp')
        self.assertIn('TLS', result['error']); self.assertEqual(sent, [b''])


@unittest.skipIf(sys.platform == 'win32', 'the target helpers run on Linux boards')
class BoardDesktopStartupTests(unittest.TestCase):
    def test_offline_handover_follows_the_same_client_into_its_user_session(self):
        from decklab_core import desktop_gnome_target as target

        old = ('path-old', 'client-old', 'c5')
        greeter = ('path-greeter', 'client-current', 'c6')
        desktop = ('path-desktop', 'client-current', '8')
        unrelated = ('path-someone-else', 'other-client', 'c7')
        greeter_process, desktop_process = mock.Mock(), mock.Mock()
        greeter_process.poll.return_value = desktop_process.poll.return_value = None
        with mock.patch.object(target.signal, 'signal'), mock.patch.object(target.select, 'select', side_effect=[
            ([], [], []), ([], [], []), ([0], [], []),
        ]), mock.patch.object(target, 'network_offline', return_value=True), mock.patch.object(
            target, 'remote_sessions', side_effect=[[old, greeter], [greeter, unrelated, desktop]],
        ), mock.patch.object(target, 'start_handover', side_effect=[greeter_process, desktop_process]) as start:
            target.monitor_handover([old])
        self.assertEqual(start.call_args_list, [mock.call('c6'), mock.call('8')])
        greeter_process.terminate.assert_called_once()
        desktop_process.terminate.assert_called_once()


class SetupTests(unittest.TestCase):
    request = fixture.FlashDiscoveryHTTPIntegrationTests.request

    @contextmanager
    def setup(self):
        with fixture.automatic_flashing([('GRAPHICS-SN', 'graphics')]) as f, tempfile.TemporaryDirectory() as directory:
            settings = WebSettings(Path(directory) / 'web-settings.json', {'DECKLAB_BASE': directory})
            screen = Screen()
            f.manager.desktop = DesktopSessions(f.manager, provider_factory=lambda c: screen,
                book=DesktopBook(), settings=settings)
            device = f.manager.resolve('graphics')
            if device is None:
                device = f.manager.all_devices()[0]
            device.probe_info = dict(device.probe_info, ips=['eth0 10.0.0.2/24'])
            yield f, device, settings, screen

    def payload(self, settings, **changes):
        value = dict(revision=settings.snapshot()['revision'], provider='vnc', host='10.0.0.2',
                     port=5900, username='', password='private-pass', allow_agent=False)
        return dict(value, **changes)

    def test_owner_quick_open_uses_transient_credentials_and_board_stage(self):
        with self.setup() as (f, device, settings, screen):
            desktop = f.manager.desktop
            device.present = True
            device.board.attach(device)
            secret = secrets.token_hex(12)
            ephemeral = dict(provider='rdp', display='desktop', display_kind='unknown',
                             secret_url=urlunsplit(('rdp+ntlm-password', f'test-user:{secret}@board.example.test:3390', '', '', '')))
            body = dict(key=device.key, serial=device.serial)
            with mock.patch.object(desktop.setup, 'quick_config', return_value=(ephemeral, 'initial')):
                status, data = self.request(f, '/api/desktop/quick-open', body)
            self.assertEqual(status, 200, data)
            self.assertEqual(data['session']['login_stage'], 'initial')
            self.assertNotIn('secret_url', json.dumps(data))
            self.assertNotIn(secret, json.dumps(data))
            self.assertNotIn(device.serial, desktop.book.boards)
            self.assertIs(desktop.get(device, data['session']['id'], 'web')['config'], ephemeral)
            session = dict(body, sid=data['session']['id'])
            with mock.patch.object(desktop.setup, 'quick_config', return_value=(None, 'login')) as probe:
                self.assertEqual(self.request(f, '/api/desktop/login-stage', session), (200, {'login_stage': 'login', 'key': device.key}))
                probe.assert_called_once_with(device, None, stage_only=True)
                status, _ = self.request(f, '/api/desktop/login-stage', dict(session, client_id='other'))
                self.assertEqual(status, 403)
                self.assertEqual(probe.call_count, 1)
            desktop.close_actor()
            self.assertFalse(desktop.list(device, 'web')['supported'])
            with mock.patch.object(desktop.setup, 'quick_config', return_value=(None, 'no-user')):
                status, data = self.request(f, '/api/desktop/quick-open', body)
            self.assertTrue(data['manual'])
            self.assertEqual(data['login_stage'], 'no-user')

    def test_desktop_adb_receipts_visible_in_device_history_without_credentials(self):
        with self.setup() as (f, device, settings, screen):
            device.present = True
            device.board.attach(device)
            desktop = f.manager.desktop
            body = dict(key=device.key, serial=device.serial)
            secret = secrets.token_hex(16)
            data = dict(stage='login', username='rdp', password=secret, pin='a' * 64, port=3389,
                        queries=['show-seat', 'grdctl', secret])
            reply = SimpleNamespace(stdout=json.dumps(data), returncode=0)
            with mock.patch('decklab_core.platform_tools.adb_executable', return_value='fixture-adb'), mock.patch(
                    'decklab_core.board_cases.find_transport', return_value=('2-3.2', '5', {'boot_id':'boot'})) as lookup, mock.patch(
                    'decklab_core.board_cases.adb_command', return_value=reply) as adb_command:
                status, result = self.request(f, '/api/desktop/quick-open', body)
                self.assertEqual(status, 200, result)
                self.assertEqual(result['session']['login_stage'], 'login')
                reply.returncode = 3
                desktop.setup.quick_config(device, None, actor='test-agent', stage_only=True)
                self.assertEqual(adb_command.call_count, 2)
                self.assertIs(lookup.call_args.kwargs['manager'], f.manager)
            status, activity = self.request(f, '/api/activity?key=' + device.key)
            self.assertEqual(status, 200)
            rows = [e for e in activity['events'] if e['action'] == 'desktop-adb']
            self.assertEqual([e['actor'] for e in rows], ['test-agent', 'web'])
            self.assertIn('退出码 3', rows[0]['detail'])
            self.assertIn('grdctl --system status', rows[1]['detail'])
            self.assertIn('GNOME 登录', rows[1]['detail'])
            self.assertIn('2-3.2', rows[1]['detail'])
            connection = [e for e in activity['events'] if e['action'] == 'desktop-connection']
            self.assertEqual(connection[0]['detail'], '使用 USB 检查获得的桌面入口 · RDP · 连接已建立 · login')
            self.assertNotIn(secret, json.dumps(activity))
            desktop.close_actor()

    def test_saved_3390_rechecks_debian_initial_setup_and_uses_current_credentials(self):
        with self.setup() as (f, device, settings, screen):
            device.present = True
            device.board.attach(device)
            desktop = f.manager.desktop
            body = dict(key=device.key, serial=device.serial)
            status, data = self.request(f, '/api/desktop/configure', dict(body, **self.payload(settings,
                provider='rdp', port=3390, username='rdp', certificate_policy='accept')))
            self.assertEqual(status, 200, data)
            original = deepcopy(desktop.book.boards[device.serial])
            fresh = secrets.token_hex(12)
            reply = SimpleNamespace(returncode=0, stdout=json.dumps(dict(
                stage='initial', port=3390, pin='b'*64, username='rdp', password=fresh)))
            with mock.patch('decklab_core.platform_tools.adb_executable', return_value='adb'), mock.patch(
                    'decklab_core.board_cases.find_transport', return_value=('usb', '5', {'boot_id':'boot'})), mock.patch(
                    'decklab_core.board_cases.adb_command', return_value=reply):
                self.assertTrue(desktop.setup.public(device)['quick_connect'])
                status, result = self.request(f, '/api/desktop/quick-open', body)
            self.assertEqual(status, 200, result)
            self.assertEqual(result['session']['login_stage'], 'initial')
            config = desktop.get(device, result['session']['id'], 'web')['config']
            self.assertEqual(unquote(urlsplit(config['secret_url']).password), fresh)
            self.assertEqual(config['certificate_sha256'], 'b'*64)
            self.assertEqual(desktop.book.boards[device.serial], original)
            self.assertNotIn(fresh, json.dumps(result))
            desktop.close_actor()

    def test_usb_rdp_uses_verified_board_even_with_a_cached_network_address(self):
        with self.setup() as (f, device, settings, screen):
            device.present = True
            device.board.attach(device)
            desktop = f.manager.desktop
            body = dict(key=device.key, serial=device.serial)
            status, result = self.request(f, '/api/desktop/configure', dict(body,
                revision=settings.snapshot()['revision'], transport='usb', provider='rdp', allow_agent=True))
            self.assertEqual(status, 200, result)
            self.assertEqual(result['setup']['connection'],
                             dict(provider='rdp', transport='usb', allow_agent=True))
            reply = SimpleNamespace(returncode=0, stdout=json.dumps(dict(
                stage='login', port=3389, pin='a' * 64, username='rdp', password='ephemeral-secret')))
            with mock.patch('decklab_core.platform_tools.adb_executable', return_value='adb'), mock.patch(
                    'decklab_core.board_cases.find_transport', return_value=('2-3.2', '5', {'boot_id': 'boot'})), mock.patch(
                    'decklab_core.board_cases.adb_command', return_value=reply):
                status, result = self.request(f, '/api/desktop/open', body)
                self.assertEqual(status, 200, result)
                self.assertEqual(result['session']['transport'], 'usb')
                session = desktop.get(device, result['session']['id'], 'web')
                self.assertEqual(session['config']['usb_rdp_endpoint'], '5')
                self.assertEqual(urlsplit(session['config']['secret_url']).hostname, '127.0.0.1')
                self.assertEqual(session['config']['certificate_sha256'], 'a' * 64)
                desktop.close_actor()
                reply.stdout = json.dumps(dict(stage='login'))
                status, result = self.request(f, '/api/desktop/open', body)
                self.assertEqual(status, 409, result)
            self.assertNotIn('secret_url', desktop.book.boards[device.serial])

    def test_can_switch_back_to_usb_wayvnc_after_rdp_fails_with_stale_os_family(self):
        with self.setup() as (f, device, settings, screen):
            device.present = True
            device.board.attach(device)
            desktop = f.manager.desktop
            body = dict(key=device.key, serial=device.serial)
            reply = SimpleNamespace(returncode=0, stdout=json.dumps(dict(stage='lxqt-initial')))
            with mock.patch.object(device, 'ssh_settings', return_value={'os_family': 'debian'}), mock.patch(
                    'decklab_core.platform_tools.adb_executable', return_value='adb'), mock.patch(
                    'decklab_core.board_cases.find_transport', return_value=('2-3.2', '5', {'boot_id': 'boot'})), mock.patch(
                    'decklab_core.board_cases.adb_command', return_value=reply):
                status, result = self.request(f, '/api/desktop/configure', dict(body,
                    revision=settings.snapshot()['revision'], transport='usb', provider='rdp', allow_agent=True))
                self.assertEqual(status, 200, result)
                status, result = self.request(f, '/api/desktop/open', body)
                self.assertEqual(status, 409, result)

                status, result = self.request(f, '/api/desktop/configure', dict(body,
                    revision=settings.snapshot()['revision'], transport='usb', provider='vnc', allow_agent=True))
                self.assertEqual(status, 200, result)
                status, result = self.request(f, '/api/desktop/open', body)
                self.assertEqual(status, 200, result)
                self.assertEqual(result['session']['transport'], 'usb')
                self.assertEqual(result['session']['provider'], 'vnc')
                self.assertEqual(result['session']['login_stage'], 'lxqt-initial')
                desktop.close_actor()

    def test_verified_system_login_keeps_the_saved_shared_desktop(self):
        with self.setup() as (f, device, settings, screen):
            device.present = True
            device.board.attach(device)
            desktop = f.manager.desktop
            body = dict(key=device.key, serial=device.serial)
            status, result = self.request(f, '/api/desktop/configure', dict(body, **self.payload(settings,
                provider='rdp', port=3391, username='shared-user', certificate_policy='accept')))
            self.assertEqual(status, 200, result)
            original = deepcopy(desktop.book.boards[device.serial])
            entry = dict(body, system_login=True)
            fresh = secrets.token_hex(12)
            unavailable = SimpleNamespace(returncode=0, stdout=json.dumps(dict(
                stage='initial', port=3390, pin='b' * 64, username='rdp', password=fresh)))
            login = SimpleNamespace(returncode=0, stdout=json.dumps(dict(
                stage='login', port=3389, pin='b' * 64, username='rdp', password=fresh)))
            with mock.patch('decklab_core.platform_tools.adb_executable', return_value='adb'), mock.patch(
                    'decklab_core.board_cases.find_transport', return_value=('usb', '5', {'boot_id': 'boot'})), mock.patch(
                    'decklab_core.board_cases.adb_command', side_effect=[unavailable, login]):
                self.assertFalse(desktop.setup.public(device)['quick_connect'])
                status, _ = self.request(f, '/api/desktop/quick-open', entry)
                self.assertEqual(status, 409)
                self.assertFalse(desktop.sessions)
                status, result = self.request(f, '/api/desktop/quick-open', entry)
            self.assertEqual(status, 200, result)
            session = result['session']
            self.assertEqual(session['login_stage'], 'login')
            selected = desktop.get(device, session['id'], 'web')['config']
            self.assertEqual(urlsplit(selected['secret_url']).port, 3389)
            self.assertEqual(desktop.book.boards[device.serial], original)
            self.assertNotIn(fresh, json.dumps(result))
            desktop.close_actor()

    def test_reserved_initial_setup_requires_agent_approval_and_the_current_gnome_stage(self):
        with self.setup() as (f, device, settings, screen):
            device.present = True
            device.board.attach(device)
            desktop = f.manager.desktop
            body = dict(key=device.key, serial=device.serial)
            status, result = self.request(f, '/api/desktop/configure', dict(body, **self.payload(settings,
                provider='rdp', port=3391, username='shared-user', certificate_policy='accept')))
            self.assertEqual(status, 200, result)
            reserved = 'desktop-reserved-' + '3' * 32
            with self.assertRaises(TaskError):
                desktop.open(device, 'web', '', reserved_id=reserved, initial_setup=True)
            with self.assertRaises(TaskError):
                desktop.open(device, 'shared-agent/test', '', reserved_id=reserved, initial_setup=True)
            desktop.book.boards[device.serial]['allow_agent'] = True
            expected_profile = deepcopy(desktop.book.boards[device.serial])
            password = secrets.token_hex(12)

            def output(stage, port):
                return SimpleNamespace(returncode=0, stdout=json.dumps(dict(
                    stage=stage, port=port, pin='b' * 64, username='rdp', password=password)))

            with mock.patch('decklab_core.platform_tools.adb_executable', return_value='adb'), mock.patch(
                    'decklab_core.board_cases.find_transport', return_value=('usb', '5', {'boot_id': 'boot'})), mock.patch(
                    'decklab_core.board_cases.adb_command', side_effect=[output('login', 3389), output('initial', 3390)]):
                with self.assertRaisesRegex(TaskError, '首次设置桌面'):
                    desktop.open(device, 'shared-agent/test', '', reserved_id=reserved, initial_setup=True)
                self.assertFalse(desktop.sessions)
                response = desktop.open(device, 'shared-agent/test', '', reserved_id=reserved, initial_setup=True)
            self.assertEqual(response['session']['login_stage'], 'initial')
            config = desktop.get(device, reserved, 'shared-agent/test')['config']
            self.assertEqual(urlsplit(config['secret_url']).port, 3390)
            self.assertEqual(desktop.book.boards[device.serial], expected_profile)
            self.assertNotIn(password, json.dumps(response))
            desktop.close_actor()

    def test_unavailable_adb_is_reported_when_saved_rdp_authentication_fails(self):
        with self.setup() as (f, device, settings, screen):
            device.present = True
            device.board.attach(device)
            desktop = f.manager.desktop
            body = dict(key=device.key, serial=device.serial)
            status, result = self.request(f, '/api/desktop/configure', dict(body, **self.payload(settings,
                provider='rdp', port=3390, username='rdp', certificate_policy='accept')))
            self.assertEqual(status, 200, result)
            with mock.patch('decklab_core.platform_tools.adb_executable', return_value='adb'), mock.patch(
                    'decklab_core.board_cases.find_transport', side_effect=ConnectionError('USB link missing')):
                status, result = self.request(f, '/api/desktop/quick-open', body)
                self.assertEqual(status, 200, result)
                self.assertEqual(result['session']['login_stage'], 'usb-unavailable')
                desktop.close_actor()
                with mock.patch.object(desktop, 'provider_factory', side_effect=RuntimeError('authentication failed')):
                    status, result = self.request(f, '/api/desktop/quick-open', body)
                self.assertEqual(status, 502, result)
                self.assertEqual(result['login_stage'], 'usb-unavailable')
                self.assertNotIn('private-pass', json.dumps(result))
            _, activity = self.request(f, '/api/activity?key=' + device.key)
            connection = next(e for e in activity['events'] if e['action'] == 'desktop-connection')
            self.assertEqual(connection['detail'], '自动检查后使用已保存的桌面入口 · RDP · 连接失败 · desktop-authentication-failed')

    def test_usb_desktop_exposes_adb_failure_separately_from_login_state(self):
        from decklab_core.board_cases import AdbTransportUnavailable

        with self.setup() as (f, device, settings, screen):
            device.present = True
            device.board.attach(device)
            desktop = f.manager.desktop
            body = dict(key=device.key, serial=device.serial)
            configured, _ = self.request(f, '/api/desktop/configure',
                dict(body, revision=settings.snapshot()['revision'], provider='rdp', transport='usb', allow_agent=True))
            self.assertEqual(configured, 200)
            reason = '登记端口的 USB 调试连接离线'
            with mock.patch('decklab_core.platform_tools.adb_executable', return_value='adb'), mock.patch(
                    'decklab_core.board_cases.find_transport', side_effect=AdbTransportUnavailable(reason)), mock.patch(
                    'decklab_core.board_cases.adb_command') as downstream:
                status, data = self.request(f, '/api/desktop/quick-open', body)
                self.assertEqual(status, 409, data)
                self.assertEqual(data['code'], 'desktop-usb-unavailable')
                self.assertEqual(data['login_stage'], 'usb-unavailable')
                self.assertIn('USB ADB 未就绪', data['error'])
                for stage in ('initial_setup', 'system_login'):
                    with self.subTest(stage=stage), self.assertRaises(TaskError) as outcome:
                        desktop.open(device, 'shared-agent/test', '', reserved_id='desktop-reserved-' + '3' * 32,
                                     **{stage: True})
                    self.assertEqual(outcome.exception.code, 'desktop-usb-unavailable')
                downstream.assert_not_called()
            self.assertFalse(desktop.sessions)
            _, activity = self.request(f, '/api/activity?key=' + device.key)
            rows = [e for e in activity['events'] if e['action'] == 'desktop-adb']
            self.assertEqual(len(rows), 3)
            self.assertTrue(all(reason in row['detail'] for row in rows))

    def test_web_can_set_up_an_unconfigured_board_without_restart_or_secret_response(self):
        with self.setup() as (f, device, settings, screen):
            q='?key=' + device.key + '&serial=' + device.serial
            status, data = self.request(f, '/api/desktop/sessions' + q)
            self.assertEqual(status, 200); self.assertFalse(data['supported'])
            self.assertEqual(data['setup']['hosts'], ['10.0.0.2'])
            payload = dict(self.payload(settings), key=device.key, serial=device.serial)
            status, data = self.request(f, '/api/desktop/configure', payload)
            self.assertEqual((status, data.get('state')), (200, 'configured'), data)
            self.assertNotIn('private-pass', json.dumps(data))
            self.assertTrue(data['setup']['connection']['password_saved'])
            status, data = self.request(f, '/api/desktop/open', {'key':device.key,'serial':device.serial})
            self.assertEqual(status, 200, data)
            self.assertIn('desktop-', data['session']['id'])
            saved = settings.read()['documents']['desktop']['boards'][device.serial]
            self.assertEqual(unquote(urlsplit(saved['secret_url']).password), 'private-pass')
            if os.name != 'nt':
                self.assertEqual(Path(settings.path).stat().st_mode & 0o777, 0o600)
            # A new native manager loads exactly the same original settings document.
            restarted = DesktopBook(settings.effective()['documents']['desktop'])
            self.assertEqual(restarted.boards[device.serial], saved)

    def test_setup_and_discovery_cannot_mutate_from_an_agent_grant(self):
        from decklab_mcp import Adapter, Settings
        from decklabctl import ClientError
        from decklab_core.agent_grants import attach_agent_grants
        with self.setup() as (f, device, settings, _):
            attach_agent_grants(f.manager, f.grants)
            token, grant = f.grants.issue('device', serial=device.serial)
            from decklabctl import Client
            client = Client(f.url, token=token)
            client.key, client.serial = device.key, device.serial
            with self.assertRaises(ClientError) as error:
                client.post('/api/desktop/configure', **self.payload(settings))
            self.assertEqual(error.exception.status, 403)
            adapter = Adapter(Settings(f.url, token))
            with mock.patch('decklab_core.desktop_setup.probe', return_value=None) as network:
                result = adapter.desktop(device.serial, 'discover')
                self.assertEqual(result['hosts'], ['10.0.0.2'])
                self.assertEqual({call.args[0] for call in network.call_args_list}, {'10.0.0.2'})
            with self.assertRaises(ClientError):
                adapter.desktop(device.serial, 'open')
            self.assertFalse(f.manager.desktop.sessions)
            self.assertFalse(settings.path.exists())

    def test_cache_and_identity_change_never_scan_a_subnet_or_reuse_old_result(self):
        with self.setup() as (f, device, settings, _):
            setup = f.manager.desktop.setup
            with mock.patch('decklab_core.desktop_setup.probe', side_effect=lambda host, port, provider:
                    {'host':host,'port':port,'provider':provider} if port==5900 else None) as call:
                first=setup.discover(device); self.assertEqual(len(first['candidates']),1)
                self.assertEqual(call.call_count,5)
                self.assertIn(mock.call('10.0.0.2', 3389, 'rdp'), call.call_args_list)
                self.assertIn(mock.call('10.0.0.2', 3390, 'rdp'), call.call_args_list)
                self.assertEqual(setup.discover(device),first); self.assertEqual(call.call_count,5)
                device.probe_info['ips']=['eth0 10.0.0.3/24']
                with self.assertRaises(TaskError) as error:
                    setup.configure(device, self.payload(settings,candidate_id=first['candidates'][0]['id']))
                self.assertEqual(error.exception.status,409)
                second=setup.discover(device)
                self.assertEqual(second['hosts'],['10.0.0.3']);self.assertEqual(call.call_count,10)

    def test_rdp_recheck_includes_both_default_ports_and_keeps_custom_ports_exact(self):
        with self.setup() as (f, device, settings, _):
            setup = f.manager.desktop.setup
            with mock.patch('decklab_core.desktop_setup.probe', side_effect=lambda host, port, provider:
                    {'host': host, 'port': port, 'provider': provider, 'certificate_sha256': 'a' * 64}) as network:
                for port in (3389, 3390):
                    network.reset_mock()
                    result = setup.discover(device, ('10.0.0.9', port, 'rdp'))
                    self.assertCountEqual(network.call_args_list, [mock.call('10.0.0.9', p, 'rdp') for p in (3389, 3390)])
                    self.assertEqual([item['port'] for item in result['candidates']], [3389, 3390])
                candidate = result['candidates'][1]
                setup.configure(device, self.payload(settings, provider='rdp', host='10.0.0.9', port=3390,
                    username='rdp', certificate_sha256='a' * 64, trust_certificate=True, candidate_id=candidate['id']))
                network.reset_mock()
                setup.discover(device, ('10.0.0.9', 3391, 'rdp'))
                network.assert_called_once_with('10.0.0.9', 3391, 'rdp')

    def test_new_certificate_requires_explicit_trust_and_password_is_not_reused_on_target_change(self):
        with self.setup() as (f, device, settings, _):
            setup=f.manager.desktop.setup
            payload=self.payload(settings,provider='rdp',port=3389,username='user',certificate_sha256='a'*64)
            with self.assertRaises(TaskError):setup.configure(device,payload)
            setup.configure(device,dict(payload,trust_certificate=True))
            same=self.payload(settings,provider='rdp',port=3389,username='user',certificate_sha256='a'*64,reuse_password=True)
            same.pop('password')
            setup.configure(device,same)
            changed=dict(same,revision=settings.snapshot()['revision'],host='10.0.0.3')
            with self.assertRaises(TaskError):setup.configure(device,changed)
            settings.save({'version':1,'environment':{'UI_LANGUAGE':'en'}},settings.snapshot()['revision'])
            with self.assertRaises(TaskError):setup.configure(device,same)

    def test_rdp_defaults_to_accepting_new_certificates_and_can_replace_an_old_pin(self):
        with self.setup() as (f, device, settings, _):
            setup = f.manager.desktop.setup
            observed = {'host':'10.0.0.2', 'port':3389, 'provider':'rdp', 'certificate_sha256':'a' * 64}
            with mock.patch('decklab_core.desktop_setup.probe', return_value=observed):
                candidate = setup.discover(device, ('10.0.0.2',3389,'rdp'))['candidates'][0]
            payload = dict(provider='rdp', host='10.0.0.2', port=3389, username='rdp')
            result = setup.configure(device, self.payload(settings, **payload, candidate_id=candidate['id']))
            self.assertEqual(result['setup']['connection']['certificate_policy'], 'accept')
            config = setup.desktop.book.boards[device.serial]
            self.assertNotIn('certificate_sha256', config)
            setup.configure(device, self.payload(settings, **payload, certificate_sha256='a' * 64, trust_certificate=True))
            result = setup.configure(device, self.payload(settings, **payload, certificate_policy='accept',
                                                           password=None, reuse_password=True))
            self.assertEqual(result['setup']['connection']['certificate_policy'], 'accept')
            self.assertTrue(result['setup']['connection']['password_saved'])
            self.assertEqual(f.manager.desktop.book.boards[device.serial]['engine'],'freerdp')

    def test_other_boards_configuration_and_active_session_ownership_are_preserved(self):
        with self.setup() as (f, device, settings, _):
            setup=f.manager.desktop.setup
            setup.configure(device,self.payload(settings))
            original=settings.read()
            f.manager.desktop.open(device,'web','browser-a')
            with self.assertRaises(TaskError) as error:
                setup.configure(device,self.payload(settings,host='10.0.0.4'))
            self.assertEqual(error.exception.status,423)
            self.assertEqual(settings.read(),original)

    def test_manual_probe_is_one_explicit_owner_target_and_agents_cannot_select_it(self):
        from decklabctl import Client, ClientError
        from decklab_core.agent_grants import attach_agent_grants
        with self.setup() as (f, device, settings, _):
            with mock.patch('decklab_core.desktop_setup.probe', side_effect=lambda host, port, provider:
                    {'host':host,'port':port,'provider':provider}) as network:
                scope={'key':device.key,'serial':device.serial}
                status,data=self.request(f,'/api/desktop/discover',dict(scope,host='10.0.0.9',port=5905,provider='vnc'))
                self.assertEqual(status,200,data);network.assert_called_once_with('10.0.0.9',5905,'vnc')
                candidate=data['candidates'][0]
                f.manager.desktop.setup.configure(device,self.payload(settings,host='10.0.0.9',port=5905,candidate_id=candidate['id']))
                attach_agent_grants(f.manager,f.grants);token,_=f.grants.issue('device',serial=device.serial)
                client=Client(f.url,token=token);client.key,client.serial=device.key,device.serial
                with self.assertRaises(ClientError) as error:
                    client.post('/api/desktop/discover',key=device.key,host='10.0.0.8',port=5905,provider='vnc')
                self.assertEqual(error.exception.status,403)
                self.assertEqual(network.call_count,1)

    def test_private_config_preserves_other_boards_reservation_and_display_metadata(self):
        with self.setup() as (f, device, settings, _):
            other={'provider':'vnc','secret_url':'vnc+plain://:other-private@10.0.0.5:5900',
                   'display':'physical-A','display_kind':'physical'}
            lease={'origin':'http://console.example','credential_file':str(Path(settings.path).parent/'private-fixture.json'),
                   'device_id':'board-id','task':'TASK-1','requester':'owner','lease_id':'lease-1'}
            current=dict(other,display='monitor-B',reservation=lease,scale=1.5,width=1280,height=800)
            document={'boards':{device.serial:current,'OTHER-SN':other}}
            file=Path(settings.path).parent/'external-desktop.json';file.write_text(json.dumps(document))
            settings.environment['DECKLAB_DESKTOP']=str(file)
            f.manager.desktop.book=DesktopBook(document)
            f.manager.desktop.setup.configure(device,self.payload(settings))
            saved=settings.read()['documents']['desktop']['boards']
            self.assertEqual(saved['OTHER-SN'],other)
            self.assertEqual(f.manager.desktop.book.boards['OTHER-SN'],other)
            self.assertEqual(saved[device.serial]['reservation'],lease)
            self.assertEqual({k:saved[device.serial][k] for k in ('display','scale','width','height')},
                             {'display':'monitor-B','scale':1.5,'width':1280,'height':800})
            self.assertNotIn('private',json.dumps(f.manager.desktop.setup.public(device)))

    def test_identity_change_during_discovery_discards_results(self):
        with self.setup() as (f, device, settings, _):
            def changed(*args):
                device.probe_info['ips']=['eth0 10.0.0.4/24']
                return None
            with mock.patch('decklab_core.desktop_setup.probe',side_effect=changed),self.assertRaises(TaskError) as error:
                f.manager.desktop.setup.discover(device)
            self.assertEqual(error.exception.status,409)
            self.assertFalse(f.manager.desktop.setup.cache)
            self.assertFalse(settings.path.exists())

    def test_open_rechecks_binding_after_configuration_changes(self):
        with self.setup() as (f, device, settings, screen):
            desktop=f.manager.desktop
            desktop.setup.configure(device,self.payload(settings))
            factory=mock.Mock(return_value=screen);desktop.provider_factory=factory
            def change(_):
                replacement=dict(desktop.book.boards[device.serial],secret_url='vnc+plain://new-target:5900')
                desktop.book=DesktopBook({'boards':{device.serial:replacement}})
            with mock.patch('decklab_core.desktop.check_reservation',side_effect=change),self.assertRaises(TaskError) as error:
                desktop.open(device,'web','browser')
            self.assertEqual(error.exception.status,409);factory.assert_not_called()
            self.assertFalse(desktop.sessions)


    def test_legacy_vnc_password_in_username_never_becomes_public_username(self):
        with self.setup() as (f, device, settings, _):
            config={'provider':'vnc','secret_url':'vnc+plain://legacy-private@10.0.0.2:5900',
                    'display':'vnc','display_kind':'unknown'}
            f.manager.desktop.book=DesktopBook({'boards':{device.serial:config}})
            public=f.manager.desktop.setup.public(device)
            self.assertEqual(public['connection']['username'],'')
            self.assertTrue(public['connection']['password_saved'])
            self.assertNotIn('legacy-private',json.dumps(public))
            payload=self.payload(settings,reuse_password=True);payload.pop('password')
            f.manager.desktop.setup.configure(device,payload)
            saved=settings.read()['documents']['desktop']['boards'][device.serial]
            self.assertEqual(unquote(urlsplit(saved['secret_url']).password),'legacy-private')


    def test_explicit_manual_recheck_is_fresh_while_automatic_results_are_cached(self):
        with self.setup() as (f, device, settings, _):
            endpoint=('10.0.0.2',5905,'vnc')
            with mock.patch('decklab_core.desktop_setup.probe',side_effect=[None,{'host':endpoint[0],'port':5905,'provider':'vnc'}]) as network:
                self.assertEqual(f.manager.desktop.setup.discover(device,endpoint)['candidates'],[])
                result=f.manager.desktop.setup.discover(device,endpoint)
                self.assertEqual(len(result['candidates']),1)
                self.assertEqual(network.call_count,2)
