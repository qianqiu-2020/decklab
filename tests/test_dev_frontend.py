from html import unescape
import json
import re
import os
from pathlib import Path
import shutil
import socket
import subprocess
import sys
import tempfile
import time
import unittest
from urllib.request import urlopen


ROOT = Path(__file__).resolve().parents[1]


@unittest.skipUnless(os.name == 'posix' and shutil.which('node') and shutil.which('go') and
                     (ROOT / 'frontend/node_modules/typescript').is_dir(),
                     'requires the installed Node development dependencies on POSIX')
class DevelopmentFrontendTests(unittest.TestCase):
    def test_cold_start_waits_for_valid_sources_and_reloads_after_saves(self):
        with tempfile.TemporaryDirectory(prefix='decklab-dev-test-') as directory:
            checkout = Path(directory)
            for name in ('frontend', 'static', 'tools', 'ramboot', 'vendor'):
                patterns = ['__pycache__', '.build*', 'node_modules']
                if name == 'static':
                    patterns.append('*.js')
                shutil.copytree(ROOT / name, checkout / name, ignore=shutil.ignore_patterns(*patterns))
            (checkout / 'frontend/node_modules').symlink_to(ROOT / 'frontend/node_modules', target_is_directory=True)
            shutil.copy2(ROOT / 'index.html', checkout / 'index.html')
            for path in ('native/mcp-gateway', 'tests/contracts', '.claude/skills/decklab-flash',
                         'examples/serial-drivers'):
                shutil.copytree(ROOT / path, checkout / path)

            source = checkout / 'frontend/src/browser-modules/workbench/index.ts'
            valid_source = source.read_text(encoding='utf-8')
            source.write_text(valid_source + '\nconst incomplete = ;\n', encoding='utf-8')
            with socket.socket() as listener:
                listener.bind(('127.0.0.1', 0))
                port = listener.getsockname()[1]
            address = f'http://127.0.0.1:{port}'
            log = checkout / 'dev.log'
            scratch = checkout / 'scratch'
            scratch.mkdir()

            def read(path):
                with urlopen(address + path, timeout=1) as response:
                    return response.read()

            def wait_for(probe, timeout=15):
                deadline = time.monotonic() + timeout
                while time.monotonic() < deadline and process.poll() is None:
                    try:
                        if value := probe():
                            return value
                    except OSError:
                        pass
                    time.sleep(.1)
                self.fail(log.read_text(encoding='utf-8', errors='replace'))

            def revision():
                page = read('/index.html').decode()
                return json.loads(unescape(re.search(r'data-revision="([^"]+)"', page)[1]))

            with log.open('wb') as output:
                process = subprocess.Popen([sys.executable, 'tools/dev.py', '--port', str(port)], cwd=checkout,
                                           stdout=output, stderr=subprocess.STDOUT,
                                           env={**os.environ, 'TMPDIR': str(scratch)})
                try:
                    wait_for(lambda: 'TS1109' in log.read_text(encoding='utf-8'))
                    time.sleep(.5)
                    self.assertFalse(list(scratch.glob('decklab-dev-*/revision.json')))
                    with self.assertRaises(OSError):
                        revision()
                    source.write_text(valid_source, encoding='utf-8')
                    before = wait_for(revision, timeout=180)
                    self.assertGreater(len(read('/static/app.js')), 1000)
                    marker = b'decklab-dev-test-save'
                    source.write_text(valid_source + f'\nconsole.info({marker.decode()!r});\n', encoding='utf-8')
                    wait_for(lambda: revision()['reload'] > before['reload'])
                    wait_for(lambda: marker in read('/static/app.js'))
                    after = revision()
                    self.assertGreater(after['reload'], before['reload'])
                    self.assertEqual(after['backend'], before['backend'])
                    profile = checkout / 'examples/serial-drivers/meter.json'
                    original = json.loads(profile.read_text(encoding='utf-8'))
                    profile.write_text('{', encoding='utf-8')
                    wait_for(lambda: 'meter.json' in log.read_text(encoding='utf-8'))
                    self.assertEqual(revision()['reload'], after['reload'])
                    original['name'] = 'changed-meter-example'
                    profile.write_text(json.dumps(original), encoding='utf-8')
                    wait_for(lambda: revision()['reload'] > after['reload'])
                    wait_for(lambda: b'changed-meter-example' in read('/static/app.js'))
                    changed = revision()
                    self.assertEqual(changed['backend'], after['backend'])
                    stylesheet = checkout / 'static/app.css'
                    with stylesheet.open('a', encoding='utf-8') as css:
                        css.write('\n/* decklab-dev-test-style */\n')
                    wait_for(lambda: revision()['styles'].get('/static/app.css'))
                    styled = revision()
                    self.assertEqual(styled['reload'], changed['reload'])
                    self.assertIn(b'decklab-dev-test-style', read('/static/app.css'))
                finally:
                    process.terminate()
                    process.wait(timeout=12)
