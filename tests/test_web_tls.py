from contextlib import closing
import http.client
from http.server import BaseHTTPRequestHandler
import json
import os
from pathlib import Path
import socket
import ssl
import sys
import tempfile
import threading
import time
import unittest
from unittest.mock import Mock, patch

from decklab_core.control_server import ControlHandler
from decklab_core.httpd import BoundedThreadingTCPServer, WebTCPServer
from decklab_core.web_tls import https_listener


class Handler(BaseHTTPRequestHandler):
    def do_GET(self):
        value = self.server.receipt
        self.send_response(200)
        self.send_header('Content-Length', str(len(value)))
        self.end_headers()
        self.wfile.write(value)

    def log_message(self, *args):
        pass


class WebTLSTests(unittest.TestCase):
    def test_automatically_enrolled_http_station_redirects_web_but_keeps_http_health(self):
        class Control(ControlHandler):
            def log_message(self, *args):
                pass

        origin = 'https://192.0.2.10:8443'
        with WebTCPServer(('127.0.0.1', 0), Control) as server:
            server.fleet_node = Mock()
            server.fleet_node.snapshot.return_value = {'self_enrolled': True}
            server.managed_web_certificate = Mock()
            server.managed_web_certificate.active = {'origins': [origin], 'expires': time.time() + 60}
            worker = threading.Thread(target=server.serve_forever)
            worker.start()
            try:
                with closing(http.client.HTTPConnection(*server.server_address, timeout=2)) as connection:
                    connection.request('GET', '/')
                    response = connection.getresponse()
                    self.assertEqual(response.status, 303)
                    self.assertEqual(response.getheader('Location'), origin + '/')
                    response.read()
                    connection.request('GET', '/?setup=workstation')
                    response = connection.getresponse()
                    self.assertEqual(response.getheader('Location'), origin + '/?setup=workstation')
                    response.read()
                    connection.request('GET', '/healthz')
                    response = connection.getresponse()
                    self.assertEqual(response.status, 200)
                    self.assertTrue(json.load(response)['ok'])
            finally:
                server.shutdown()
                worker.join()

    @unittest.skipUnless(socket.has_dualstack_ipv6(), 'dual-stack sockets unavailable')
    def test_lan_http_and_https_serve_both_address_families(self):
        with tempfile.TemporaryDirectory() as folder, WebTCPServer(('0.0.0.0', 0), Handler) as server:
            server.receipt = b'one listener'
            worker = threading.Thread(target=server.serve_forever)
            worker.start()
            try:
                with socket.socket() as free:
                    free.bind(('127.0.0.1', 0))
                    port = free.getsockname()[1]
                with patch.dict(os.environ, DECKLAB_HTTPS_PORT=str(port), DECKLAB_HTTPS_CERT='', DECKLAB_HTTPS_KEY=''):
                    with https_listener(server, folder):
                        trust = ssl.create_default_context(cadata=server.https_ca)
                        hosts = ['127.0.0.1', '::1']
                        if sys.platform.startswith('linux'):
                            # A new local destination can obtain a leaf from the already trusted CA.
                            hosts.append('127.0.0.2')
                        for host in hosts:
                            for conn in (http.client.HTTPConnection(host, server.server_address[1], timeout=3),
                                         http.client.HTTPSConnection(host, port, context=trust, timeout=3)):
                                try:
                                    conn.request('GET', '/')
                                    self.assertEqual(conn.getresponse().read(), server.receipt)
                                finally:
                                    conn.close()
            finally:
                server.shutdown()
                worker.join()

    def test_lan_falls_back_to_ipv4_if_ipv6_is_unavailable(self):
        with patch('socket.has_dualstack_ipv6', return_value=False):
            with WebTCPServer(('0.0.0.0', 0), Handler) as server:
                self.assertEqual(server.server_address[0], '0.0.0.0')
                self.assertFalse(server.dual_stack)

    @unittest.skipUnless(sys.platform.startswith('linux'), 'requires multiple Linux loopback addresses')
    def test_explicit_addresses_share_port_with_other_listener_in_either_start_order(self):
        with tempfile.TemporaryDirectory() as folder, WebTCPServer(('0.0.0.0', 0), Handler) as server:
            server.receipt = b'same control server'
            for proxy_first in (True, False):
                with self.subTest(proxy_first=proxy_first), socket.socket() as proxy:
                    if proxy_first:
                        proxy.bind(('127.0.0.3', 0))
                        proxy.listen()
                        port = proxy.getsockname()[1]
                    else:
                        with socket.socket() as free:
                            free.bind(('127.0.0.1', 0))
                            port = free.getsockname()[1]
                    with patch.dict(os.environ, DECKLAB_HTTPS_PORT=str(port), DECKLAB_HTTPS_BIND='',
                                    DECKLAB_HTTPS_CERT='', DECKLAB_HTTPS_KEY='', DECKLAB_HTTPS_CERT_MODE='self-signed',
                                    DECKLAB_HTTPS_LISTEN_ADDRESSES='127.0.0.1, 127.0.0.2'):
                        with https_listener(server, folder):
                            self.assertEqual(server.https_status['state'], 'active')
                            if not proxy_first:
                                proxy.bind(('127.0.0.3', port))
                                proxy.listen()
                            trust = ssl.create_default_context(cadata=server.https_ca)
                            for host in ('127.0.0.1', '127.0.0.2'):
                                conn = http.client.HTTPSConnection(host, port, context=trust, timeout=2)
                                try:
                                    conn.request('GET', '/')
                                    self.assertEqual(conn.getresponse().read(), server.receipt)
                                finally:
                                    conn.close()

    def test_both_ports_reach_same_control_and_trust_survives_restart(self):
        with tempfile.TemporaryDirectory() as folder, BoundedThreadingTCPServer(('127.0.0.1', 0), Handler) as server:
            worker = threading.Thread(target=server.serve_forever)
            server.receipt = os.urandom(16)
            worker.start()
            self.addCleanup(worker.join)
            self.addCleanup(server.shutdown)
            with socket.socket() as free:
                free.bind(('127.0.0.1', 0))
                port = free.getsockname()[1]
            with patch.dict(os.environ, DECKLAB_HTTPS_PORT=str(port), DECKLAB_HTTPS_CERT='', DECKLAB_HTTPS_KEY='',
                            DECKLAB_PUBLIC_ORIGIN=f'https://station.example.test:{port}'):
                with https_listener(server, folder):
                    self.assertEqual(server.https_status, {'state': 'active', 'port': port, 'certificate': 'decklab-local'})
                    trust = server.https_ca
                    context = ssl.create_default_context(cadata=trust)
                    context.verify_flags |= ssl.VERIFY_X509_STRICT
                    with socket.create_connection(('127.0.0.1', port), timeout=3) as sock:
                        with context.wrap_socket(sock, server_hostname='station.example.test') as secured:
                            self.assertIn(('DNS', 'station.example.test'), secured.getpeercert()['subjectAltName'])
                    for conn in (http.client.HTTPConnection(*server.server_address, timeout=3),
                                 http.client.HTTPSConnection("127.0.0.1", port, context=context, timeout=3)):
                        try:
                            conn.request('GET', '/')
                            self.assertEqual(conn.getresponse().read(), server.receipt)
                        finally:
                            conn.close()
                with https_listener(server, folder):
                    self.assertEqual(server.https_ca, trust)
                self.assertTrue((Path(folder) / 'web-tls/server.pem').is_file())

    def test_https_bind_failure_reports_the_port_and_stage(self):
        with tempfile.TemporaryDirectory() as folder, WebTCPServer(('127.0.0.1', 0), Handler) as server:
            with socket.socket() as occupied:
                occupied.bind(('127.0.0.1', 0))
                occupied.listen()
                port = occupied.getsockname()[1]
                with patch.dict(os.environ, DECKLAB_HTTPS_PORT=str(port)):
                    with https_listener(server, folder):
                        self.assertEqual(server.https_status, {'state': 'failed', 'phase': 'bind', 'port': port})

    def test_remote_installer_denial_arrives_complete_with_a_small_tls_request_body(self):
        origin_checked = threading.Event()
        denied = threading.Event()

        class Control(ControlHandler):
            auth_token = 'fixture-web-owner'
            trust_loopback = False

            def _local_update_origin(self):
                origin = super()._local_update_origin()
                origin_checked.set()
                return origin

            def _json(self, code, payload):
                if code == 403:
                    denied.set()
                return super()._json(code, payload)

        with tempfile.TemporaryDirectory() as folder, WebTCPServer(('127.0.0.1', 0), Control) as server:
            server.open_update_installer = Mock()
            with socket.socket() as free:
                free.bind(('127.0.0.1', 0))
                port = free.getsockname()[1]
            with patch.dict(os.environ, DECKLAB_HTTPS_PORT=str(port), DECKLAB_HTTPS_CERT='', DECKLAB_HTTPS_KEY=''):
                with https_listener(server, folder):
                    context = ssl.create_default_context(cadata=server.https_ca)
                    authority = f'station.example.test:{port}'
                    body = b'{"version":"1.19.117"}'
                    for length, send_body in ((len(body), True), (len(body), False), (129, False)):
                        with self.subTest(length=length, send_body=send_body):
                            origin_checked.clear()
                            denied.clear()
                            connection = http.client.HTTPSConnection('127.0.0.1', port, context=context, timeout=2)
                            try:
                                connection.putrequest('POST', '/api/update-install', skip_host=True)
                                connection.putheader('Host', authority)
                                connection.putheader('Origin', f'https://{authority}')
                                connection.putheader('Authorization', 'Bearer ' + Control.auth_token)
                                connection.putheader('Content-Type', 'application/json')
                                connection.putheader('Content-Length', str(length))
                                connection.endheaders()
                                if send_body:
                                    self.assertTrue(origin_checked.wait(1))
                                    self.assertFalse(denied.wait(0.05), 'the small body is still arriving')
                                    connection.send(body)
                                response = connection.getresponse()
                                self.assertEqual(response.status, 403)
                                self.assertEqual(json.load(response)['code'], 'forbidden')
                            finally:
                                connection.close()
            server.open_update_installer.assert_not_called()
