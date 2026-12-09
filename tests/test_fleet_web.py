import base64
import json
import tempfile
import threading
import time
import unittest
from http.client import HTTPConnection
from pathlib import Path
from unittest.mock import Mock, patch

from decklab_core.control_server import ControlHandler, station_public_origin
from decklab_core.fleet_web import fleet_registration
from decklab_core.httpd import BoundedThreadingTCPServer


class FleetWebTests(unittest.TestCase):
    def setUp(self):
        class Handler(ControlHandler):
            auth_token = ''
            trust_loopback = False
            grant_store = None

        self.server = BoundedThreadingTCPServer(('127.0.0.1', 0), Handler)
        self.addCleanup(self.server.server_close)
        self.folder = tempfile.TemporaryDirectory()
        self.addCleanup(self.folder.cleanup)
        self.factory = Mock(side_effect=AssertionError('unenrolled station should not probe hardware'))
        registration = fleet_registration(self.server, Path(self.folder.name), self.factory,
                                          maintenance_origin=lambda: station_public_origin(self.server))
        registration.__enter__()
        self.addCleanup(registration.__exit__, None, None, None)
        thread = threading.Thread(target=self.server.serve_forever, daemon=True)
        thread.start()
        self.addCleanup(thread.join, 5)
        self.addCleanup(self.server.shutdown)
        self.origin = 'http://127.0.0.1:%d' % self.server.server_address[1]

    def request(self, body=None, **headers):
        conn = HTTPConnection(*self.server.server_address, timeout=5)
        try:
            if body is None:
                conn.request('GET', '/api/fleet-node', headers=headers)
            else:
                conn.request('POST', '/api/fleet-node', json.dumps(body), {'Content-Type': 'application/json', **headers})
            reply = conn.getresponse()
            return reply.status, json.loads(reply.read())
        finally:
            conn.close()

    def test_new_station_stays_private_and_idle(self):
        status, state = self.request()
        self.assertEqual(status, 200)
        self.assertFalse(state['enrolled'])
        self.assertFalse(state['share_all'])
        self.assertEqual(state['shared_serials'], [])
        self.factory.assert_not_called()

    def test_maintenance_uses_the_active_station_https_origin(self):
        origin = 'https://station.example.test:8443'
        self.server.managed_web_certificate = Mock(active=None)
        with patch('decklab_core.control_server.PUBLIC_ORIGIN', ''):
            self.assertFalse(self.server.fleet_node.maintenance_origin_is(origin))
            lan = 'https://192.0.2.10:8443'
            self.server.managed_web_certificate.active = {'origins': (lan,), 'expires': time.time() + 60}
            self.assertTrue(self.server.fleet_node.maintenance_origin_is(lan))
            self.server.managed_web_certificate.active['origins'] = (lan, origin, 'https://other.example.test:8443')
            self.assertTrue(self.server.fleet_node.maintenance_origin_is(origin))
            self.assertFalse(self.server.fleet_node.maintenance_origin_is(lan))
            self.assertFalse(self.server.fleet_node.maintenance_origin_is('https://station.example.test'))
        with patch('decklab_core.control_server.PUBLIC_ORIGIN', 'https://shared.example.test'):
            self.assertTrue(self.server.fleet_node.maintenance_origin_is('https://shared.example.test'))
            self.assertFalse(self.server.fleet_node.maintenance_origin_is(origin))

    def test_only_owner_can_register_from_current_web_origin(self):
        enroll = {'action': 'enroll', 'center_url': 'https://fleet.example.test', 'registration_code': 'example', 'name': 'bench'}
        with patch.object(self.server.fleet_node, 'enroll', return_value={'enrolled': True}) as submit:
            self.assertEqual(self.request(enroll, Origin='https://another.example.test')[0], 403)
            self.assertEqual(self.request(enroll, Host='fleet.example.test', Origin='http://fleet.example.test')[0], 403)
            self.assertEqual(self.request(enroll, Origin=self.origin, **{'X-Forwarded-For': '192.0.2.14'})[0], 403)
            submit.assert_not_called()
            self.assertEqual(self.request(enroll, Origin=self.origin), (200, {'enrolled': True}))
            submit.assert_called_once_with(center_url=enroll['center_url'], name='bench', registration_code='example')

    def test_only_owner_can_unenroll_from_current_web_origin(self):
        leave = {'action': 'unenroll', 'revision': 5}
        with patch.object(self.server.fleet_node, 'unenroll', return_value={'enrolled':False}) as submit:
            self.assertEqual(self.request(leave, Origin='https://another.example.test')[0], 403)
            self.assertEqual(self.request({**leave, 'node_id':'elsewhere'}, Origin=self.origin)[0], 400)
            submit.assert_not_called()
            self.assertEqual(self.request(leave, Origin=self.origin), (200, {'enrolled':False}))
            submit.assert_called_once_with(revision=5)

    def test_scoped_credentials_do_not_inherit_local_admin_rights(self):
        handler = self.server.RequestHandlerClass
        handler.auth_token = 'workspace-owner-fixture'
        handler.trust_loopback = True
        handler.agent_tokens = {}
        handler.share_seconds = 60
        share = handler.__new__(handler)._new_share()
        config = {'action': 'configure', 'revision': 1, 'share_all': True, 'paused': False, 'shared_serials': []}
        with patch.object(self.server.fleet_node, 'configure', return_value={'revision': 2}) as change:
            for headers in ({'Authorization': 'Bearer ' + share}, {'Cookie': 'decklab_share=' + share}):
                self.assertEqual(self.request(**headers)[0], 403)
                self.assertEqual(self.request(config, Origin=self.origin, **headers)[0], 403)
            self.assertEqual(self.request(config, Origin=self.origin,
                **{'X-Forwarded-Host': 'station.example.test', 'Cookie': 'decklab_share=' + share})[0], 403)
            change.assert_not_called()
            self.assertEqual(self.request(config, Origin=self.origin, Authorization='Bearer ' + handler.auth_token)[0], 200)
            change.assert_called_once()

    def test_write_without_origin_requires_explicit_owner_bearer(self):
        handler = self.server.RequestHandlerClass
        handler.auth_token = 'workspace-owner-fixture'
        basic = base64.b64encode(('decklab:' + handler.auth_token).encode()).decode()
        bearer = {'Authorization': 'Bearer ' + handler.auth_token}
        config = {'action': 'configure', 'revision': 1, 'share_all': True, 'paused': False, 'shared_serials': []}
        with patch.object(self.server.fleet_node, 'configure', return_value={'revision': 2}) as change:
            self.assertEqual(self.request(config, Authorization='Basic ' + basic)[0], 403)
            self.assertEqual(self.request(config, Origin='http://different.example.test', **bearer)[0], 403)
            self.assertEqual(self.request(config, **{'Sec-Fetch-Site': 'cross-site', **bearer})[0], 403)
            self.assertEqual(self.request({**config, 'actor': 'agent'}, **bearer)[0], 400)
            change.assert_not_called()
            self.assertEqual(self.request({**config, 'actor': 'web'}, **bearer), (200, {'revision': 2}))
            change.assert_called_once_with(revision=1, share_all=True, paused=False, shared_serials=[])

    def test_configured_local_https_proxy_preserves_owner_and_browser_origin(self):
        handler = self.server.RequestHandlerClass
        handler.auth_token = 'workspace-owner-fixture'
        basic = base64.b64encode(('decklab:' + handler.auth_token).encode()).decode()
        authority = 'station.example.test:8443'
        origin = 'https://' + authority
        headers = {'Host': authority, 'Authorization': 'Basic ' + basic, 'X-Forwarded-Proto': 'https'}
        config = {'action': 'configure', 'revision': 1, 'share_all': True, 'paused': False, 'shared_serials': []}
        self.assertEqual(self.request(**headers)[0], 403)
        with (patch('decklab_core.control_server.PUBLIC_ORIGIN', origin),
              patch.object(self.server.fleet_node, 'configure', return_value={'revision': 2}) as change):
            self.assertEqual(self.request(**headers)[0], 200)
            for extra in ({'X-Forwarded-Proto': 'http'}, {'X-Forwarded-Proto': 'https,http'},
                          {'Host': 'other.example.test:8443'}, {'Authorization': ''}):
                self.assertIn(self.request(**{**headers, **extra})[0], (401, 403))
            self.assertEqual(self.request(config, **headers)[0], 403)
            self.assertEqual(self.request(config, Origin='http://' + authority, **headers)[0], 403)
            self.assertEqual(self.request(config, Origin=origin, **headers, **{'Sec-Fetch-Site': 'cross-site'})[0], 403)
            change.assert_not_called()
            self.assertEqual(self.request(config, Origin=origin, **headers), (200, {'revision': 2}))
            change.assert_called_once_with(revision=1, share_all=True, paused=False, shared_serials=[])

    def test_https_proxy_marker_requires_loopback_at_both_ends(self):
        handler = ControlHandler.__new__(ControlHandler)
        handler.headers = Mock()
        handler.headers.get_all.side_effect = lambda name, default=None: {
            'Host': ['station.example.test'], 'X-Forwarded-Proto': ['https'],
        }.get(name, default)
        handler.connection = Mock()
        with patch('decklab_core.control_server.PUBLIC_ORIGIN', 'https://station.example.test'):
            for peer, target in (('192.0.2.12', '127.0.0.1'), ('127.0.0.1', '192.0.2.14')):
                handler.client_address = (peer, 12345)
                handler.connection.getsockname.return_value = (target, 8898)
                self.assertFalse(handler._configured_https_proxy())
