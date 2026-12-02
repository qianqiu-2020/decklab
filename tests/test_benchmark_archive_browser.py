import contextlib
import hashlib
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import json
from pathlib import Path
import shutil
import subprocess
import tempfile
import threading
import time
import unittest
from urllib.parse import parse_qs, urlsplit

from tools.benchmark_browser_client import prepared_browser, navigate_when_ready, browser_result


ROOT = Path(__file__).resolve().parents[1]
TEXT = '2026-01-01 00:00:00  synthetic board ready — 已启动'
OWNER = 'dummy-browser-fixture-owner'
OFFSET = 157

PAGE = """<!doctype html><meta charset="utf-8">
<div id="archive-content"><div id="rows"></div></div>
<div id="cover" style="position:fixed;inset:0;background:white"></div>
<script>
const target = new URLSearchParams(location.hash.slice(1));
const q = new URLSearchParams({key:'example-board', serial:target.get('device'),
 file:target.get('log'), off:target.get('at'), view:'preview', complete:'auto'});
fetch('/forbidden-write',{method:'POST'}).catch(()=>{});
fetch(FOREIGN_URL).catch(()=>{});
fetch('/api/log?'+q).then(r=>r.json()).then(data=>{
 data.lines.forEach((item, i)=>{
  const row = document.createElement('div');
  row.className = 'archive-line';
  row.textContent = item.text;
  if (i === SELECTED) row.setAttribute('aria-current','true');
  document.querySelector('#rows').appendChild(row);
 });
 setTimeout(()=>fetch('/uncover').then(()=>document.querySelector('#cover').remove()),350);
});
</script>"""


class FixtureHandler(BaseHTTPRequestHandler):
    def log_message(self, *args):
        pass

    def do_POST(self):
        self.server.bad_requests.append('POST')
        self.send_error(405)

    def do_GET(self):
        if self.server.foreign:
            self.server.bad_requests.append('different origin')
            self.send_error(403)
            return
        if self.headers.get('Authorization') != 'Bearer ' + OWNER:
            self.send_error(401)
            return
        parts = urlsplit(self.path)
        if parts.path == '/':
            body = PAGE.replace('FOREIGN_URL', json.dumps(self.server.foreign_url))
            body = body.replace('SELECTED', str(self.server.selected))
            mime = 'text/html;charset=utf-8'
        elif parts.path == '/api/log':
            query = parse_qs(parts.query)
            if (query.get('file') != ['serial-20260101.log'] or query.get('serial') != ['EXAMPLE'] or
                    query.get('off') != [str(OFFSET)] or query.get('view') != ['preview']):
                self.send_error(400)
                return
            body = json.dumps({'key': 'example-board', 'file': query['file'][0],
                               'lines': [{'off': 0, 'text': TEXT}, {'off': OFFSET, 'text': TEXT}]})
            mime = 'application/json'
        elif parts.path == '/uncover':
            self.server.uncovered_ns = time.monotonic_ns()
            body = ''
            mime = 'text/plain'
        else:
            self.send_error(404)
            return
        raw = body.encode()
        self.send_response(200)
        self.send_header('Content-Length', str(len(raw)))
        self.send_header('Content-Type', mime)
        self.end_headers()
        self.wfile.write(raw)


@contextlib.contextmanager
def http_server(foreign=False):
    with ThreadingHTTPServer(('127.0.0.1', 0), FixtureHandler) as http:
        http.bad_requests = []
        http.foreign = foreign
        worker = threading.Thread(target=http.serve_forever, daemon=True)
        worker.start()
        try:
            yield http
        finally:
            http.shutdown()
            worker.join()


class ArchiveBrowserTest(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        node = shutil.which('node')
        if not node:
            raise unittest.SkipTest('requires Node.js')
        if int(subprocess.check_output([node, '-p', 'process.versions.node.split(".")[0]'], text=True)) < 22:
            raise unittest.SkipTest('requires Node.js 22 or newer')
        resolved = subprocess.run([node, '-p', 'require("./tools/browser_launch").browserExecutable()'],
                                  cwd=ROOT, capture_output=True, text=True)
        if resolved.returncode or not shutil.which(resolved.stdout.strip()):
            raise unittest.SkipTest('requires Chromium')

    def probe(self, selected, expected_text):
        with http_server(foreign=True) as foreign, http_server() as http, tempfile.TemporaryDirectory() as tmp:
            http.foreign_url = f'http://127.0.0.1:{foreign.server_port}/foreign'
            http.selected = selected
            http.uncovered_ns = None
            settings = {'browser_url': f'http://127.0.0.1:{http.server_port}', 'owner': OWNER,
                        'key': 'example-board', 'serial': 'EXAMPLE', 'archive': 'serial-20260101.log', 'anchor': OFFSET,
                        'sha256': hashlib.sha256(expected_text.encode()).hexdigest(),
                        'utf8_bytes': len(expected_text.encode())}
            p = Path(tmp, 'settings.json')
            p.write_text(json.dumps(settings))
            with prepared_browser(p) as browser:
                started = time.monotonic_ns()
                navigation = navigate_when_ready(browser, ('127.0.0.1', http.server_port))
                try:
                    result = browser_result(browser, settings, started, navigation)
                except ValueError as error:
                    code, out = 1, str(error)
                else:
                    code, out = 0, json.dumps(result)
            self.assertNotIn(TEXT, out)
            self.assertNotIn(OWNER, out)
            self.assertEqual(http.bad_requests + foreign.bad_requests, [])
            self.assertIsNotNone(http.uncovered_ns)
            self.assertLess(started, http.uncovered_ns)
            return code, out, http.uncovered_ns

    def test_visible_line_matches_response_and_waits_for_overlay(self):
        code, out, uncovered = self.probe(1, TEXT)
        self.assertEqual(code, 0)
        receipt = json.loads(out)
        self.assertGreater(receipt['browser_visible_ns'], uncovered)
        self.assertEqual(receipt['browser_line_sha256'], hashlib.sha256(TEXT.encode()).hexdigest())

    def test_same_text_at_another_offset_does_not_count(self):
        code, out, _ = self.probe(0, TEXT)
        self.assertNotEqual(code, 0)
        self.assertIn('without a matching', out)

    def test_wrong_source_digest_does_not_count(self):
        code, out, _ = self.probe(1, TEXT[::-1])
        self.assertNotEqual(code, 0)
        self.assertIn('without a matching', out)
