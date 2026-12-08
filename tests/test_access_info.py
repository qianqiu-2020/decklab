import io
import contextlib
import threading
import json
from http.client import HTTPConnection
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch
from urllib.error import HTTPError
from decklab_core import access_info
from decklab_core.access_info import links, read_environment


class AccessTests(unittest.TestCase):
    def test_installed_cli_uses_running_public_origin_and_authenticates_locally(self):
        from urllib.parse import urlsplit
        from decklab_core import control_server
        from test_connection_access import protected_connection, api_request
        origin = 'https://station.example.test:9443'
        with patch.object(control_server, 'PUBLIC_ORIGIN', origin), protected_connection() as fixture, \
                tempfile.TemporaryDirectory() as directory:
            public = {'Host': 'station.example.test:9443', 'X-Forwarded-Host': 'unknown.example.test'}
            status, access = api_request(fixture.url, '/api/access', fixture.owner_token, headers=public)
            self.assertEqual(status, 200)
            self.assertEqual(access['public_origin'], origin)
            self.assertTrue(access['share_host_allowed'])
            status, access = api_request(fixture.url, '/api/access', fixture.owner_token,
                                        headers={'Host': 'unknown.example.test', 'X-Forwarded-Host': public['Host']})
            self.assertEqual(status, 200)
            self.assertFalse(access['share_host_allowed'])
            self.assertEqual(access['public_origin'], origin)
            result = links({'DECKLAB_BASE': directory, 'DECKLAB_PORT': str(urlsplit(fixture.url).port),
                            'DECKLAB_AUTH_TOKEN': fixture.owner_token})
            self.assertEqual(len(result['urls']), 1)
            self.assertTrue(result['urls'][0].startswith(origin + '/share/'))
            self.assertNotIn(fixture.owner_token, str(result))
            connection = HTTPConnection('127.0.0.1', urlsplit(fixture.url).port, timeout=2)
            try:
                connection.request('GET', urlsplit(result['urls'][0]).path, headers=public)
                reply = connection.getresponse()
                self.assertEqual(reply.status, 303)
                self.assertTrue(reply.getheader('Set-Cookie').startswith('decklab_tls_share='))
                self.assertIn('; Secure', reply.getheader('Set-Cookie'))
            finally:
                connection.close()

    def test_access_response_exposes_running_web_version_without_credentials(self):
        from decklab_core import __version__
        from test_connection_access import protected_connection, api_request
        with protected_connection() as fixture:
            status, result = api_request(fixture.url, '/api/access', fixture.owner_token)
            self.assertEqual(status, 200)
            self.assertEqual(result['version'], __version__)
            self.assertNotIn(fixture.owner_token, json.dumps(result))

    def test_access_advertises_only_a_running_network_https_listener(self):
        from test_connection_access import protected_connection, api_request
        with protected_connection() as fixture:
            fixture.control.bind_host = '0.0.0.0'
            for state, expected in [('failed', None), ('active', 8443)]:
                fixture.control.https_status = {'state': state, 'port': 8443}
                status, access = api_request(fixture.url, '/api/access', fixture.owner_token)
                self.assertEqual(status, 200)
                self.assertEqual(access['share_https_port'], expected)
            fixture.control.bind_host = '127.0.0.1'
            status, access = api_request(fixture.url, '/api/access', fixture.owner_token)
            self.assertEqual(status, 200)
            self.assertIsNone(access['share_https_port'])

    def test_installed_environment_is_parsed_without_shell_execution(self):
        with tempfile.TemporaryDirectory() as directory:
            file = Path(directory)/'service.env'
            file.write_text('# comment\nDECKLAB_PORT=1234\nDECKLAB_AUTH_TOKEN="has space"\nexport WRONG=x\nDECKLAB_VALUE=\'$(no-command)\'\n')
            env = read_environment(file)
            self.assertEqual(env['DECKLAB_AUTH_TOKEN'], 'has space')
            self.assertEqual(env['DECKLAB_VALUE'], '$(no-command)')
            self.assertNotIn('WRONG',env)

    def test_password_uses_existing_share_api_never_prints_owner_secret(self):
        with tempfile.TemporaryDirectory() as directory:
            requests=[]
            class Opener:
                def open(self, request, timeout):
                    requests.append(request)
                    return io.BytesIO(json.dumps({'open_access':False,'lan_hosts':['10.0.0.3','::1','evil.test']} if request.full_url.endswith('/api/access') else {'path':'/share/signed','expires_in':86400}).encode())
            result = links({'DECKLAB_BASE':directory,'DECKLAB_BIND':'0.0.0.0','DECKLAB_PORT':'1234','DECKLAB_AUTH_TOKEN':'owner-secret'},Opener())
            self.assertEqual(result['urls'],['http://127.0.0.1:1234/share/signed','http://10.0.0.3:1234/share/signed'])
            self.assertNotIn('owner-secret',json.dumps(result))
            self.assertEqual(requests[1].get_method(),'POST')
            self.assertEqual(requests[0].headers['Authorization'],'Bearer owner-secret')

    def test_saved_configuration_and_ipv6_are_used(self):
        with tempfile.TemporaryDirectory() as directory:
            (Path(directory)/'web-settings.json').write_text(json.dumps({'version':1,'environment':{'BIND':'::1','PORT':'1235'},'documents':{}}))
            class Opener:
                def open(self, request, timeout):
                    self.url=request.full_url
                    return io.BytesIO(b'{"open_access":true}')
            opener=Opener();result=links({'DECKLAB_BASE':directory},opener)
            self.assertEqual(opener.url,'http://[::1]:1235/api/access')
            self.assertEqual(result['urls'],['http://[::1]:1235/'])

    def test_real_service_share_link_grants_browser_cookie_without_owner_password(self):
        from urllib.request import build_opener, HTTPCookieProcessor, ProxyHandler
        from http.cookiejar import CookieJar
        from urllib.parse import urlsplit
        from test_connection_access import protected_connection
        with protected_connection() as fixture, tempfile.TemporaryDirectory() as directory:
            port=str(urlsplit(fixture.url).port)
            result=links({'DECKLAB_BASE':directory,'DECKLAB_BIND':'127.0.0.1','DECKLAB_PORT':port,'DECKLAB_AUTH_TOKEN':fixture.owner_token})
            opener=build_opener(ProxyHandler({}), HTTPCookieProcessor(CookieJar()))
            # Follow the existing share redirect and then access authenticated API.
            with opener.open(result['urls'][0],timeout=3) as response:
                self.assertEqual(response.status,200)
            with opener.open(fixture.url+'/api/access',timeout=3) as response:
                self.assertFalse(json.load(response)['open_access'])
            self.assertNotIn(fixture.owner_token,json.dumps(result))


class AccessStartupTests(unittest.TestCase):
    def test_installer_waits_for_late_web_listener_without_starting_any_service(self):
        from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
        import socket
        calls = []
        class Handler(BaseHTTPRequestHandler):
            def do_GET(self):
                calls.append(self.path)
                self.send_response(200)
                self.end_headers()
                self.wfile.write(b'{"open_access":true}')
            def log_message(self, *args):
                pass
        with socket.socket() as reserved:
            reserved.bind(('127.0.0.1', 0))
            port = reserved.getsockname()[1]
        server = []
        ready = threading.Event()
        def late_start():
            ready.wait(.15)
            endpoint = ThreadingHTTPServer(('127.0.0.1', port), Handler)
            server.append(endpoint)
            endpoint.serve_forever(poll_interval=.01)
        worker = threading.Thread(target=late_start)
        worker.start()
        try:
            with tempfile.TemporaryDirectory() as directory:
                config = Path(directory) / 'decklab.env'
                config.write_text('DECKLAB_BASE=' + directory + '\nDECKLAB_BIND=127.0.0.1\nDECKLAB_PORT=' + str(port) + '\n')
                output = io.StringIO()
                with contextlib.redirect_stdout(output):
                    access_info.main(['--config', str(config), '--wait', '2'])
                self.assertIn('http://127.0.0.1:' + str(port) + '/', output.getvalue())
                self.assertEqual(calls, ['/api/access'])
        finally:
            ready.set()
            if server:
                server[0].shutdown()
                server[0].server_close()
            worker.join(timeout=3)

    def test_connection_failure_is_not_reported_as_missing_credentials(self):
        errors = io.StringIO()
        with patch.object(access_info, 'read_environment', return_value={}), patch.object(
                access_info, 'links', side_effect=ConnectionRefusedError()), contextlib.redirect_stderr(errors):
            with self.assertRaises(SystemExit) as result:
                access_info.main(['--wait', '.01'])
        self.assertEqual(result.exception.code, 1)
        self.assertIn('服务未就绪', errors.getvalue())
        self.assertNotIn('凭证', errors.getvalue())
        self.assertNotIn('密码', errors.getvalue())

    def test_unreadable_configuration_is_distinct_from_a_stopped_service(self):
        errors = io.StringIO()
        with patch.object(access_info, 'read_environment', side_effect=PermissionError()), patch.object(
                access_info, 'links') as request, contextlib.redirect_stderr(errors):
            with self.assertRaises(SystemExit):
                access_info.main(['--wait', '20'])
        request.assert_not_called()
        self.assertIn('sudo decklab-access', errors.getvalue())

    def test_authentication_failure_is_not_retried_as_startup(self):
        errors = io.StringIO()
        with patch.object(access_info, 'read_environment', return_value={}), patch.object(
                access_info, 'links', side_effect=HTTPError('http://localhost', 401, '', {}, None)) as request, contextlib.redirect_stderr(errors):
            with self.assertRaises(SystemExit):
                access_info.main(['--wait', '20'])
        self.assertEqual(request.call_count, 1)
        self.assertIn('凭证与运行服务不一致', errors.getvalue())
