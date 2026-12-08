import gzip
import hashlib
import http.client
import os
from pathlib import Path
import tempfile
import threading
import unittest

from decklab_core import control_server, static_assets
from decklab_core.httpd import BoundedThreadingTCPServer
from tools.verify_release import frontend_component_files


class StaticCompressionTests(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.root = Path(temp.name)
        (self.root / 'static').mkdir()
        self.page = b'<!doctype html><main>' + b'fixture\n' * 400 + b'</main>'
        (self.root / 'index.html').write_bytes(self.page)
        (self.root / 'static/app.js').write_bytes(b'let test = 1;\n' * 500)
        (self.root / 'static/decklab.png').write_bytes(b'PNG bytes verbatim')
        (self.root / 'decklabctl.py').write_text('print("example")\n')

        class Handler(control_server.ControlHandler):
            static_root = self.root
            auth_token = ''

        self.handler = Handler
        self.server = BoundedThreadingTCPServer(('127.0.0.1', 0), Handler)
        thread = threading.Thread(target=self.server.serve_forever, daemon=True)
        thread.start()
        self.addCleanup(self.server.server_close)
        self.addCleanup(self.server.shutdown)
        self.port = self.server.server_address[1]

    def read(self, path, encoding=None, extra=None, method='GET'):
        headers = dict(extra or {})
        if encoding is not None:
            headers['Accept-Encoding'] = encoding
        c = http.client.HTTPConnection('127.0.0.1', self.port, timeout=5)
        try:
            c.request(method, path, headers=headers)
            r = c.getresponse()
            return r.status, r.headers, r.read()
        finally:
            c.close()

    def test_static_http_version_preserves_chromium_validators_and_connection_limits(self):
        for route, request_version, response_version, connection in (
                ('/', 11, 11, 'close'), ('/static/app.js', 11, 11, 'close'),
                ('/', 10, 10, None), ('/healthz', 11, 10, None),
                ('/decklabctl.py', 11, 10, None)):
            with self.subTest(route=route, request_version=request_version):
                client = http.client.HTTPConnection('127.0.0.1', self.port, timeout=5)
                if request_version == 10:
                    client._http_vsn = 10
                    client._http_vsn_str = 'HTTP/1.0'
                try:
                    client.request('GET', route, headers={'Accept-Encoding': 'gzip'})
                    response = client.getresponse()
                    self.assertEqual(response.version, response_version)
                    self.assertEqual(response.getheader('Connection'), connection)
                    self.assertTrue(response.will_close)
                    response.read()
                finally:
                    client.close()

    def test_content_negotiation_and_conditionals(self):
        for enc in ('gzip', 'GZIP, br', '*;q=0.4', 'gzip;q=0.900'):
            with self.subTest(enc=enc):
                status, headers, body = self.read('/?dashboard', enc)
                self.assertEqual(status, 200)
                self.assertEqual(headers['Content-Encoding'], 'gzip')
                self.assertEqual(headers['Vary'], 'Accept-Encoding')
                self.assertEqual(len(body), int(headers['Content-Length']))
                self.assertEqual(gzip.decompress(body), self.page)
        for enc in ('identity', None, 'br', 'gzip;q=0, *;q=1', 'gzip;q=illegal', 'identity;q=1, gzip;q=0.3'):
            with self.subTest(enc=enc):
                status, headers, body = self.read('/', enc)
                self.assertEqual(status, 200)
                self.assertEqual(headers['Vary'], 'Accept-Encoding')
                self.assertIsNone(headers['Content-Encoding'])
                self.assertEqual(body, self.page)
        for enc in ('*;q=0', 'identity;q=0, gzip;q=0'):
            self.assertEqual(self.read('/', enc)[0], 406)
        self.assertEqual(self.read('/', 'x-gzip')[1]['Content-Encoding'], 'gzip')
        previous = self.read('/', 'gzip')[1]
        status, headers, body = self.read('/', 'gzip', {'If-None-Match': previous['ETag'],
                                                        'If-Modified-Since': previous['Last-Modified']})
        self.assertEqual((status, body, headers['Vary'], headers['ETag']),
                         (304, b'', 'Accept-Encoding', previous['ETag']))
        legacy = self.read('/', 'gzip', {'If-Modified-Since': previous['Last-Modified']})
        self.assertEqual((legacy[0], gzip.decompress(legacy[2])), (200, self.page))
        self.assertEqual(self.read('/static/app.js', 'gzip', {'Range': 'bytes=0-4'})[1]['Content-Encoding'], None)
        status, headers, body = self.read('/', 'gzip', method='HEAD')
        self.assertEqual((status, headers['Content-Encoding'], body), (200, 'gzip', b''))
        self.assertEqual(headers['Content-Length'], self.read('/', 'gzip')[1]['Content-Length'])

    def test_content_updated_in_place_and_nonstatic_responses(self):
        first = self.root / 'static/app.js'
        old = first.read_bytes()
        stamp = first.stat()
        _, previous, encoded = self.read('/static/app.js?x=1', 'gzip')
        self.assertEqual(gzip.decompress(encoded), old)
        self.assertEqual(gzip.decompress(self.read('/static/app.js', 'gzip')[2]), old)
        first.write_bytes(old.replace(b'1', b'2'))
        os.utime(first, ns=(stamp.st_atime_ns, stamp.st_mtime_ns))
        conditional = {'If-None-Match': previous['ETag'], 'If-Modified-Since': previous['Last-Modified']}
        status, response, encoded = self.read('/static/app.js', 'gzip', conditional)
        self.assertEqual((status, gzip.decompress(encoded)), (200, first.read_bytes()))
        self.assertNotEqual(previous['ETag'], response['ETag'])
        identity, headers, raw = self.read('/static/app.js', 'identity', {'If-None-Match': response['ETag']})
        self.assertEqual((identity, raw), (200, first.read_bytes()))
        self.assertNotEqual(headers['ETag'], response['ETag'])
        for matches in ('*', 'W/"another", ' + headers['ETag'][2:]):
            self.assertEqual(self.read('/static/app.js', 'identity', {'If-None-Match': matches})[0], 304)
        self.assertEqual(self.read('/static/app.js', 'identity', {'If-None-Match': 'W/*'})[0], 200)
        for url in ('/healthz', '/static/decklab.png', '/decklabctl.py', '/missing.js', '/static/../../index.html'):
            self.assertIsNone(self.read(url, 'gzip')[1]['Content-Encoding'], url)
        self.handler.auth_token = 'unit-test-credential'
        self.assertEqual(self.read('/', 'gzip')[0], 401)
        code, headers, body = self.read('/', 'gzip', method='HEAD')
        self.assertEqual((code, headers['ETag'], body), (401, None, b''))

    def test_vendor_and_nontext_assets_use_validators_and_keep_downloads_unchanged(self):
        for name in ('xterm.js', 'xterm.css', 'addon-fit.js', 'ace/ace.js', 'markdown-it/markdown-it.min.js',
                     'preact/preact.umd.js'):
            path = self.root / 'vendor' / name
            path.parent.mkdir(exist_ok=True, parents=True)
            path.write_bytes(self.page)
            route = '/vendor/' + name
            with self.subTest(route=route):
                code, headers, body = self.read(route, 'gzip')
                self.assertEqual((code, gzip.decompress(body)), (200, self.page))
                self.assertEqual(headers['Cache-Control'], 'no-cache, must-revalidate')
                code, headers, body = self.read(route, 'gzip', {'If-None-Match': headers['ETag']})
                self.assertEqual((code, body), (304, b''))
                self.assertEqual(headers['Cache-Control'], 'no-cache, must-revalidate')
        code, png, body = self.read('/static/decklab.png', 'gzip')
        self.assertEqual((code, body, png['Content-Encoding']), (200, b'PNG bytes verbatim', None))
        self.assertEqual(self.read('/static/decklab.png', 'gzip', {'If-None-Match': png['ETag']})[0], 304)
        for route in ('/healthz', '/decklabctl.py'):
            headers = self.read(route, 'gzip')[1]
            self.assertIsNone(headers['ETag'])
            self.assertIsNone(headers['Vary'])

    def test_frontend_component_scripts_are_served_from_the_workstation(self):
        component_files = frontend_component_files()
        self.handler.static_root = Path(__file__).resolve().parents[1]
        status, _, page = self.read('/')
        self.assertEqual(status, 200)
        initial_scripts = {'static/app.js', 'static/i18n.js', 'static/ui-common.js',
                           'vendor/preact/preact.umd.js'}
        lazy_scripts = {'static/board-tests.js', 'static/flashing.js'}
        entry_status, _, entry = self.read('/static/app.js', 'identity')
        self.assertEqual(entry_status, 200)
        for relative in component_files:
            if not relative.endswith('.js'):
                continue
            with self.subTest(relative=relative):
                route = '/' + relative
                script_tag = ('src="' + route + '"').encode()
                if relative in initial_scripts:
                    self.assertIn(script_tag, page)
                elif relative in lazy_scripts:
                    self.assertNotIn(script_tag, page)
                    self.assertIn(route.encode(), entry)
                else:
                    self.assertNotIn(script_tag, page)
                    self.assertNotIn(route.encode(), entry)
                code, headers, body = self.read(route, 'identity')
                self.assertEqual(code, 200)
                self.assertIn('javascript', headers['Content-Type'])
                self.assertEqual(body, (self.handler.static_root / relative).read_bytes())

    def test_station_entries_bundle_task_modules_without_the_legacy_global(self):
        self.handler.static_root = Path(__file__).resolve().parents[1]
        _, _, page = self.read('/')
        self.assertNotIn(b'<script src="/static/tasks.js"', page)
        for entry, modules in {
            'app.js': ('client', 'presentation', 'recovery'),
            'flashing.js': ('client', 'presentation', 'recovery'),
            'board-tests.js': ('client', 'recovery'),
        }.items():
            with self.subTest(entry=entry):
                _, _, bundle = self.read('/static/' + entry)
                self.assertNotIn(b'DeckLabTasks', bundle)
                for name in modules:
                    marker = f'// src/browser-modules/tasks/{name}.ts'.encode()
                    self.assertEqual(bundle.count(marker), 1, name)
        _, _, use_cases = self.read('/static/board-tests.js')
        self.assertIn(b'export {', use_cases)
        _, _, flashing = self.read('/static/flashing.js')
        self.assertIn(b'export {', flashing)
        self.assertNotIn(b'DeckLabFlashing', flashing)
        self.assertEqual(self.read('/static/flash-evidence.js')[0], 404)
        for old_global in (b'DeckLabBoardTests', b'DeckLabDeviceAgent', b'DeckLabTitanX'):
            self.assertNotIn(old_global, use_cases)
        for script in ('tasks', 'desktop', 'devices', 'board-links', 'file-transfer', 'image-workspaces', 'web-update'):
            with self.subTest(script=script):
                relative = f'static/{script}.js'
                self.assertEqual(self.read('/' + relative)[0], 404)
                self.assertFalse((self.handler.static_root / relative).exists())

    def test_large_asset_streams_identity_and_revalidates_same_timestamp(self):
        path = self.root / 'static/app.js'
        original = b'a' * (static_assets.MAX_ASSET_BYTES + 1)
        path.write_bytes(original)
        os.utime(path, (0, 0))
        code, headers, body = self.read('/static/app.js', 'gzip')
        self.assertEqual((code, headers['Content-Encoding'], body), (200, None, original))
        self.assertEqual(self.read('/static/app.js', 'identity;q=0, gzip')[0], 406)
        new = original[:-1] + b'b'
        path.write_bytes(new)
        os.utime(path, (0, 0))
        code, _, body = self.read('/static/app.js', 'gzip', {'If-None-Match': headers['ETag']})
        self.assertEqual((code, body), (200, new))

    def test_cache_stays_bounded_with_new_and_replaced_assets(self):
        for _ in range(160):
            input_bytes = os.urandom(24000)
            key = hashlib.sha256(input_bytes).hexdigest()
            self.assertEqual(gzip.decompress(static_assets.gzip_body(key, input_bytes)), input_bytes)
        self.assertLessEqual(len(static_assets._cache), 128)
        self.assertLessEqual(sum(map(len, static_assets._cache.values())), static_assets.CACHE_BYTES)
