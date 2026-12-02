"""Exercise the Windows installation fixture's TLS and byte-counting boundaries locally."""
from contextlib import ExitStack
import hashlib
import http.client
from http.server import ThreadingHTTPServer
import json
from pathlib import Path
import ssl
import sys
import tempfile
import time
import unittest
from unittest.mock import patch
from urllib.error import HTTPError
from urllib.parse import parse_qs, urlencode, urlsplit

from decklab_core.backend_link import BackendLink, server_context
from tools.benchmark_archive_bridge import archive_handler, main as serve_archive
from tools.benchmark_download import QuietHandler, file_digest, get_installer, installer_source, serving
from tools.benchmark_linux_install import PinnedArchive, UnixHTTPConnection, UnixServer


TLS_FIXTURE = Path(__file__).resolve().parent / 'fixtures' / 'backend-tls'
BOARD = {'key': 'example-board', 'serial': 'EXAMPLE-001', 'connection_id': 'example-link', 'alive': True}
ARCHIVE = 'serial-20260101.log'
LINE = '2026-01-01 00:01:00  启动完成'
DIGEST = hashlib.sha256(LINE.encode()).hexdigest()
TOKEN = 'fixture-archive-' + 'x' * 32
QUERY = {'key': BOARD['key'], 'serial': BOARD['serial'], 'file': ARCHIVE, 'off': '19', 'view': 'lines'}


class CollectorHandler(QuietHandler):
    def do_GET(self):
        self.server.reads.append(self.path)
        req = urlsplit(self.path)
        if req.path == '/api/devices':
            body = {'devices': [self.server.board, dict(BOARD, key='other', serial='OTHER')], 'server_time': 42}
        elif req.path == '/api/log':
            if self.server.drop_archive:
                self.wfile.write(b'invalid upstream response\r\n')
                self.close_connection = True
                return
            body = {'key': BOARD['key'], 'file': ARCHIVE, 'lines': [
                {'off': 0, 'text': 'earlier', 'private': 'internal field'},
                {'off': 19, 'text': self.server.line}], 'range': {'start': 0, 'end': 64, 'size': 64}}
            if parse_qs(req.query).get('view') == ['lines']:
                body['focus'] = 19
        else:
            self.send_error(404)
            return
        raw = json.dumps(body).encode()
        self.send_response(200)
        self.send_header('Content-Length', str(len(raw)))
        self.end_headers()
        self.wfile.write(raw)


class ArchiveBridgeTest(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        resources = ExitStack()
        cls.addClassCleanup(resources.close)
        path = Path(resources.enter_context(tempfile.TemporaryDirectory())) / 'collector.sock'
        cls.collector = resources.enter_context(serving(UnixServer(str(path), CollectorHandler)))
        cls.collector.board = dict(BOARD)
        cls.collector.line = LINE
        cls.collector.drop_archive = False
        cls.collector.reads = []
        cls.source = PinnedArchive(lambda: UnixHTTPConnection(str(path), timeout=2),
                                   BOARD['key'], BOARD['serial'], ARCHIVE, 19, DIGEST, browser=True)
        cert = TLS_FIXTURE / 'certificate.pem'
        server = ThreadingHTTPServer(('127.0.0.1', 0), archive_handler(cls.source, TOKEN))
        server.socket = server_context(str(cert), str(TLS_FIXTURE / 'public-test-key.pem')).wrap_socket(
            server.socket, server_side=True)
        cls.bridge = resources.enter_context(serving(server))
        cls.url = f'https://127.0.0.1:{server.server_port}'
        cls.ca = str(cert)

    def setUp(self):
        self.collector.reads.clear()
        self.collector.board = dict(BOARD, private='do not export')
        self.collector.line = LINE
        self.collector.drop_archive = False

    def request(self, method, path, *, token=TOKEN, headers=None):
        conn = BackendLink(self.url, token, self.ca).connection(timeout=3)
        try:
            conn.request(method, path, headers=headers or {})
            with conn.getresponse() as response:
                data = response.read()
                return response.status, json.loads(data) if response.headers.get_content_type() == 'application/json' else None
        finally:
            conn.close()

    def test_cli_requires_explicit_browser_preview(self):
        args = ['archive-bridge', '--socket', '/unused', '--port', '18443', '--cert', self.ca,
                '--key-file', str(TLS_FIXTURE / 'public-test-key.pem'), '--key', BOARD['key'],
                '--serial', BOARD['serial'], '--archive', ARCHIVE, '--offset', '19', '--line-sha256', DIGEST]
        with tempfile.TemporaryDirectory() as directory:
            token = Path(directory) / 'token'
            token.write_text(TOKEN)
            for flags in ([], ['--allow-preview']):
                with self.subTest(flags=flags), patch.object(sys, 'argv', [*args, '--token-file', str(token), *flags]), \
                        patch('tools.benchmark_archive_bridge.PinnedArchive') as pinned, \
                        patch('tools.benchmark_archive_bridge.server_context'), \
                        patch('tools.benchmark_archive_bridge.ThreadingHTTPServer'):
                    serve_archive()
                    self.assertIs(pinned.call_args.kwargs['browser'], bool(flags))

    def test_pinned_identity_and_window_over_authenticated_https(self):
        status, info = self.request('GET', '/benchmark/identity')
        self.assertEqual(status, 200)
        self.assertEqual(info, dict(schema='decklab-readonly-archive-v1', key=BOARD['key'], serial=BOARD['serial'],
                                    connection_id=BOARD['connection_id'], archive=ARCHIVE, anchor=19,
                                    utf8_bytes=len(LINE.encode()), sha256=DIGEST))
        self.assertEqual([urlsplit(path).path for path in self.collector.reads], ['/api/devices', '/api/log'])
        self.assertEqual(self.request('GET', '/api/devices'), (200, {'devices': [BOARD], 'server_time': 42}))
        status, log = self.request('GET', '/api/log?' + urlencode(QUERY))
        self.assertEqual(status, 200)
        self.assertEqual(log['lines'], [{'off': 19, 'text': LINE}])
        status, preview = self.request('GET', '/api/log?' + urlencode(dict(QUERY, view='preview', complete='auto')))
        self.assertEqual(status, 200)
        self.assertEqual(preview['lines'], [{'off': 19, 'archive_off': 19, 'text': LINE}])
        self.assertFalse(preview['complete'])
        self.assertNotIn('earlier', json.dumps(preview))

    def test_rejects_other_clients_paths_offsets_and_writes_without_a_collector_request(self):
        self.assertEqual(self.request('GET', '/benchmark/identity', token='different-fixture-' + 'z' * 32)[0], 401)
        self.assertEqual(self.request('GET', '/benchmark/identity', headers={'X-DeckLab-Connection': 'old'})[0], 409)
        for method, path in [('POST', '/api/log?' + urlencode(QUERY)), ('POST', '/benchmark/identity'),
                             ('GET', '/api/devices?serial=OTHER'), ('GET', '/api/serial'),
                             ('GET', '/api/log?' + urlencode(dict(QUERY, file='another.log'))),
                             ('GET', '/api/log?' + urlencode(dict(QUERY, view='preview', complete='auto', off='0')))]:
            with self.subTest(method=method, path=path):
                self.assertGreaterEqual(self.request(method, path)[0], 400)
        self.assertFalse(self.collector.reads)

    def test_connection_and_line_content_are_rechecked_each_time(self):
        self.collector.board['connection_id'] = 'replacement'
        self.assertEqual(self.request('GET', '/benchmark/identity'), (409, {}))
        self.assertEqual(self.collector.reads, ['/api/devices'])
        self.collector.board = dict(BOARD)
        self.collector.line = 'replaced output'
        for path in ['/benchmark/identity', '/api/log?' + urlencode(QUERY)]:
            self.assertEqual(self.request('GET', path), (409, {}))
        self.collector.drop_archive = True
        self.assertEqual(self.request('GET', '/benchmark/identity'), (502, {}))

    def test_untrusted_tls_does_not_read_the_collector(self):
        conn = http.client.HTTPSConnection('127.0.0.1', self.bridge.server_port,
                                           context=ssl.SSLContext(ssl.PROTOCOL_TLS_CLIENT), timeout=2)
        try:
            with self.assertRaises(ssl.SSLCertVerificationError):
                conn.request('GET', '/benchmark/identity', headers={'Authorization': 'Bearer ' + TOKEN})
        finally:
            conn.close()
        self.assertFalse(self.collector.reads)


class InstallerDownloadTest(unittest.TestCase):
    def test_installer_and_adjacent_payload_download_real_bytes_at_the_configured_rate(self):
        with tempfile.TemporaryDirectory() as folder:
            root = Path(folder)
            expected = {'setup.exe': b'fixture setup\n', 'package.wim': bytes(range(256)) * 1025}
            paths = {}
            for name, data in expected.items():
                paths[name] = root / name
                paths[name].write_bytes(data)
            (root / 'received').mkdir()
            rate = 4_194_304
            with installer_source({'/' + name: p for name, p in paths.items()}, rate) as base:
                total = 0
                for name, data in expected.items():
                    target = root / 'received' / name
                    start = time.monotonic()
                    get_installer(base + '/' + name, target, hashlib.sha256(data).hexdigest())
                    elapsed = time.monotonic() - start
                    self.assertGreaterEqual(elapsed, len(data) * 8 / rate * 0.95)
                    self.assertEqual(target.read_bytes(), data)
                    self.assertEqual(file_digest(target), hashlib.sha256(data).hexdigest())
                    total += target.stat().st_size
                self.assertEqual(total, sum(map(len, expected.values())))
                with self.assertRaises(HTTPError) as unavailable:
                    get_installer(base + '/unlisted.bin', root / 'unlisted', '0' * 64)
                self.assertEqual(unavailable.exception.code, 404)
                with self.assertRaisesRegex(ValueError, 'SHA-256'):
                    get_installer(base + '/package.wim', root / 'wrong-digest', '0' * 64)
