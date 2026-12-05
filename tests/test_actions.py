"""Application service contracts through direct calls and the HTTP adapter."""
import io
import json
import types
import unittest
from unittest import mock

from decklab_core.actions import DeviceActions, capabilities
from decklab_core.device import Device
from decklab_core.session_base import SSHAuthenticationError
from decklab_core.transactions import TransactionError
from decklab_core import web


class ActionTests(unittest.TestCase):
    def setUp(self):
        self.device = Device('fake-usb', '/fake/tty', record={
            'serial': 'SN1', 'label': 'board', 'info': {}})
        self.device.fd, self.device.present = 98765, True
        self.manager = types.SimpleNamespace(store=mock.Mock(), resolve=lambda key: self.device)
        self.actions = DeviceActions(self.manager)

    def test_direct_resize_rejects_infinity_before_session_lookup(self):
        with mock.patch.object(self.device, 'get_session') as lookup:
            result = self.actions.execute('session-resize', {'sid': 'ssh1', 'cols': float('inf'),
                                           'rows': 24}, self.device)
        self.assertEqual(result.status, 400)
        lookup.assert_not_called()

    def http(self, action, payload):
        handler = web.Handler.__new__(web.Handler)
        body = json.dumps(dict(payload, key='board', serial='SN1')).encode()
        handler.path = '/api/' + action
        handler.headers = {'Content-Length': str(len(body))}
        handler.rfile, handler.wfile = io.BytesIO(body), io.BytesIO()
        handler.send_response, handler.send_header, handler.end_headers = mock.Mock(), mock.Mock(), mock.Mock()
        with mock.patch.object(web, 'MGR', self.manager):
            handler.do_POST()
        result = json.loads(handler.wfile.getvalue())
        result.pop('key', None)  # The HTTP adapter annotates the selected key.
        return handler.send_response.call_args.args[0], result

    def test_direct_and_http_input_share_actor_scope_and_audit(self):
        actors = []

        def write(text):
            actors.append(self.device.transactions.current.actor)
            return True, ''

        with mock.patch.object(self.device, '_write', side_effect=write), \
                mock.patch.object(self.device, 'record_input') as record:
            payload = {'sid': 'serial', 'data': 'uname\r', 'actor': 'agent-one'}
            direct = self.actions.execute('session-send', payload, self.device, actor='agent-one')
            status, http = self.http('session-send', payload)
        self.assertEqual((direct.status, direct.payload), (status, http))
        self.assertEqual(actors, ['agent-one', 'agent-one'])
        self.assertEqual(record.call_args_list, [mock.call('serial', 'agent-one', 'uname\r')] * 2)
        self.assertIsNone(self.device.transactions.current)

    def test_invalid_input_and_ssh_permissions_have_stable_codes(self):
        cases = [('session-send', {'data': ''}, 400, 'invalid-argument'),
                 ('session-close', {'sid': 'missing'}, 404, 'not-found'),
                 ('unknown', {}, 404, 'not-found')]
        for action, payload, status, code in cases:
            direct = self.actions.execute(action, payload, self.device)
            self.assertEqual(direct.status, status)
            self.assertEqual(direct.payload['code'], code)
            self.assertEqual(self.http(action, payload), (direct.status, direct.payload))
        session = mock.Mock(actor='owner', takeovers=set())
        self.device.ssh_sessions['ssh1'] = session
        result = self.actions.execute('session-send', {'sid': 'ssh1', 'data': 'x'},
                                      self.device, actor='spectator')
        self.assertEqual(result.status, 403)
        self.assertEqual(result.payload['code'], 'forbidden')
        session.write.assert_not_called()

    def test_cancellation_service_enforces_owner_and_audits_success(self):
        with self.assertRaises(TransactionError):
            with self.device.transactions.begin('probe', 2, actor='agent-one') as lease:
                payload = {'id': lease.id}
                denied = self.actions.execute('operation-cancel', payload, self.device, 'agent-two')
                self.assertEqual((denied.status, denied.payload['code']), (403, 'forbidden'))
                self.assertFalse(lease.cancelled.is_set())
                result = self.actions.execute('operation-cancel', payload, self.device, 'agent-one')
                self.assertEqual(result.status, 200)
                self.manager.store.event.assert_called_once_with('SN1', 'agent-one', 'operation-cancel', lease.id)

    def test_direct_service_rejects_invalid_actor_or_payload_before_writing(self):
        with mock.patch.object(self.device, 'send') as send:
            for actor in ('', 'x' * 81, None):
                result = self.actions.execute('send', {'data': 'x'}, self.device, actor)
                self.assertEqual(result.status, 400)
            self.assertEqual(self.actions.execute('send', [], self.device).status, 400)
        send.assert_not_called()

    def test_capabilities_need_no_board_lookup_and_expose_no_credentials(self):
        handler = web.Handler.__new__(web.Handler)
        handler.path = '/api/capabilities'
        handler.wfile = io.BytesIO()
        handler.send_response, handler.send_header, handler.end_headers = mock.Mock(), mock.Mock(), mock.Mock()
        with mock.patch.object(web, 'MGR') as manager:
            handler.do_GET()
        manager.resolve.assert_not_called()
        manager.all_devices.assert_not_called()
        self.assertEqual(json.loads(handler.wfile.getvalue()), capabilities().payload)
        self.assertTrue(capabilities().payload['file_transfer']['requires_linux_shell'])

    def test_only_linux_board_registry_collectors_advertise_durable_serial_reconnect(self):
        for platform, support in (('linux', True), ('linux', False), ('win32', True)):
            with self.subTest(platform=platform, support=support), mock.patch.object(web, 'MGR') as manager, \
                    mock.patch.object(web.sys, 'platform', platform):
                manager.tasks.registry_owner.supports_board = support
                handler = web.Handler.__new__(web.Handler)
                handler.path = '/api/capabilities'
                handler._json = mock.Mock()
                handler.do_GET()
                status, result = handler._json.call_args.args
                self.assertEqual(status, 200)
                self.assertEqual(result['features'].get('serial_reconnect_task'),
                                 True if platform == 'linux' and support else None)
                manager.resolve.assert_not_called()

    def test_ssh_authentication_failure_exposes_only_safe_manual_retry_metadata(self):
        with mock.patch.object(self.device, 'ssh_connect', side_effect=SSHAuthenticationError('ubuntu')):
            result = self.actions.execute('ssh-connect', {'ssh_user': 'ubuntu',
                                          'ssh_password': 'private-board-password'}, self.device)
        self.assertEqual(result.status, 502)
        self.assertEqual(result.payload['code'], 'ssh-authentication-failed')
        self.assertEqual(result.payload['ssh_user'], 'ubuntu')
        self.assertNotIn('private-board-password', json.dumps(result.payload))

    def test_ssh_credentials_reject_control_characters_and_option_injection_before_connecting(self):
        with mock.patch.object(self.device, 'ssh_connect') as connect:
            for user in ('', '-oProxyCommand=x', 'root@other-host', 'root\n', 'root\t',
                         'root user', 'a' * 129, 'root\x00', '\x1broot'):
                with self.subTest(user=repr(user)):
                    result = self.actions.execute('ssh-connect', {'ssh_user': user}, self.device)
                    self.assertEqual(result.status, 400)
            for password in ('x\ny', 'x\ry', 'x\x00y', 'x' * 4097):
                result = self.actions.execute('ssh-connect', {'ssh_password': password}, self.device)
                self.assertEqual(result.status, 400)
        connect.assert_not_called()

    def test_ssh_credentials_preserve_password_spaces_and_shell_characters(self):
        session = mock.Mock(sid='ssh-safe', ip='192.0.2.1', persistent=False, auto_configured=False)
        password = '  quote\"$value; with spaces  '
        with mock.patch.object(self.device, 'ssh_connect', return_value=(session, '')) as connect:
            result = self.actions.execute('ssh-connect', {'ssh_user': 'ubuntu',
                                          'ssh_password': password}, self.device)
        self.assertEqual(result.status, 200)
        self.assertEqual(connect.call_args.kwargs['ssh_password'], password)

    def test_ssh_success_returns_only_safe_credential_save_status(self):
        session = types.SimpleNamespace(sid='ssh-saved', ip='192.0.2.1', persistent=False,
                                        auto_configured=False, ssh_credentials_saved=True,
                                        ssh_credentials_note='', ssh_password='server-only-password')
        with mock.patch.object(self.device, 'ssh_connect', return_value=(session, '')):
            result = self.actions.execute('ssh-connect', {}, self.device)
        self.assertEqual(result.status, 200)
        self.assertIs(result.payload['ssh_credentials_saved'], True)
        self.assertEqual(result.payload['ssh_credentials_note'], '')
        self.assertNotIn('ssh_password', result.payload)
        self.assertNotIn('server-only-password', json.dumps(result.payload))

    def test_ssh_connected_but_unsaved_is_still_a_successful_connection(self):
        note = 'SSH 已连接，但凭据保存失败，请检查服务端存储'
        session = types.SimpleNamespace(sid='ssh-unsaved', ip='192.0.2.1', persistent=False,
                                        auto_configured=False, ssh_credentials_saved=False,
                                        ssh_credentials_note=note)
        with mock.patch.object(self.device, 'ssh_connect', return_value=(session, '')):
            result = self.actions.execute('ssh-connect', {}, self.device)
        self.assertEqual(result.status, 200)
        self.assertIs(result.payload['ok'], True)
        self.assertIs(result.payload['ssh_credentials_saved'], False)
        self.assertEqual(result.payload['ssh_credentials_note'], note)


if __name__ == '__main__':
    unittest.main()
