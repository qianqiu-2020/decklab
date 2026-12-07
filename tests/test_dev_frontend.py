import json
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


@unittest.skipUnless(os.name == 'posix' and shutil.which('node') and
                     (ROOT / 'frontend/node_modules/typescript').is_dir(),
                     'requires the installed Node development dependencies on POSIX')
class DevelopmentFrontendTests(unittest.TestCase):
    def test_cold_start_waits_for_valid_sources_and_reloads_after_saves(self):
        with tempfile.TemporaryDirectory(prefix='decklab-dev-test-') as directory:
            checkout = Path(directory)
            for name in ('frontend', 'static', 'tools', 'decklab_core', 'decklab_fleet', 'vendor'):
                patterns = ['__pycache__', '.build*', 'node_modules']
                if name in ('static', 'decklab_fleet'):
                    patterns.append('*.js')
                shutil.copytree(ROOT / name, checkout / name, ignore=shutil.ignore_patterns(*patterns))
            (checkout / 'frontend/node_modules').symlink_to(ROOT / 'frontend/node_modules', target_is_directory=True)
            for name in ('index.html', 'decklab_demo.py', 'decklab_mcp.py', 'decklabctl.py'):
                shutil.copy2(ROOT / name, checkout / name)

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

            revision = '/__decklab_dev__/revision'
            with log.open('wb') as output:
                process = subprocess.Popen([sys.executable, 'tools/dev.py', '--port', str(port)], cwd=checkout,
                                           stdout=output, stderr=subprocess.STDOUT,
                                           env={**os.environ, 'TMPDIR': str(scratch)})
                try:
                    wait_for(lambda: 'TS1109' in log.read_text(encoding='utf-8'))
                    time.sleep(.5)
                    self.assertFalse(list(scratch.glob('decklab-dev-*/revision.json')))
                    with self.assertRaises(OSError):
                        read(revision)
                    source.write_text(valid_source, encoding='utf-8')
                    before = json.loads(wait_for(lambda: read(revision)))
                    self.assertGreater(len(read('/static/app.js')), 1000)
                    marker = b'decklab-dev-test-save'
                    source.write_text(valid_source + f'\nconsole.info({marker.decode()!r});\n', encoding='utf-8')
                    wait_for(lambda: json.loads(read(revision))['reload'] > before['reload'])
                    wait_for(lambda: marker in read('/static/app.js'))
                    after = json.loads(read(revision))
                    self.assertGreater(after['reload'], before['reload'])
                    self.assertEqual(after['backend'], before['backend'])
                    stylesheet = checkout / 'static/app.css'
                    with stylesheet.open('a', encoding='utf-8') as css:
                        css.write('\n/* decklab-dev-test-style */\n')
                    wait_for(lambda: json.loads(read(revision))['styles'].get('/static/app.css'))
                    styled = json.loads(read(revision))
                    self.assertEqual(styled['reload'], after['reload'])
                    self.assertIn(b'decklab-dev-test-style', read('/static/app.css'))
                finally:
                    process.terminate()
                    process.wait(timeout=12)
