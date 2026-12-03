from argparse import Namespace
import json
import os
from pathlib import Path
import shutil
import signal
import subprocess
import sys
from tempfile import TemporaryDirectory
import time
import unittest
from urllib.parse import urlencode
from urllib.request import Request, urlopen

from decklab_core.updates import UpdateError
from decklab_core.web_assets import WEB_ENTRY, WEB_MODULES
from decklab_core.windows_station import RECEIPT
from decklab_core.windows_web_update import change, required_assets, windows_assets
from tools.build_web_assets import build


ROOT = Path(__file__).resolve().parents[1]
OWNER = 'windows-web-update-fixture'


class WindowsWebUpdateTests(unittest.TestCase):
    def prepare(self, parent):
        installation = parent / 'installed'
        config = installation / '_internal'
        config.mkdir(parents=True)
        (installation / 'decklab.exe').write_bytes(b'frozen code fingerprint fixture')
        (installation / 'package-version.txt').write_text('1.19.117', encoding='ascii')
        (config / 'release-edition.txt').write_text('community', encoding='ascii')
        cache = parent / 'cache'
        cache.mkdir(mode=0o700)
        return windows_assets(installation, cache=cache)

    def test_verified_runtime_update_and_failed_activation_keep_the_live_backend(self):
        with TemporaryDirectory() as directory:
            parent = Path(directory)
            base = parent / 'data'
            runtime = parent / 'processes'
            base.mkdir()
            runtime.mkdir()
            assets = self.prepare(parent)
            source = parent / 'source'
            required = required_assets()
            for name in required | WEB_MODULES:
                output = source / name
                output.parent.mkdir(parents=True, exist_ok=True)
                shutil.copyfile(ROOT / name, output)
            (source / 'index.html').write_text('<!doctype html><title>Windows update proof</title>', encoding='utf-8')
            module = source / WEB_ENTRY
            basic = module.read_text(encoding='utf-8')
            old = "return self._json(200, {'ok': True, 'role': 'control', 'pid': os.getpid(),"
            self.assertIn(old, basic)
            module.write_text(basic.replace(old, old + "'windows_update_proof': 'verified-source',"), encoding='utf-8')
            archive = parent / 'windows-web.zip'
            sha256 = build(source, assets.installation, '1.19.118', archive, required,
                           include_runtime=True, platform='windows')
            module.write_text("raise RuntimeError('intentional readiness failure')\n", encoding='utf-8')
            broken = parent / 'broken-web.zip'
            broken_sha = build(source, assets.installation, '1.19.119', broken, required,
                               include_runtime=True, platform='windows')
            demo = '''
from argparse import Namespace
from pathlib import Path
import sys
from decklab_core.windows_station import _configure_stop_signal, _launcher, _run_station, _settings
from decklab_core.windows_web_update import windows_assets
base, runtime, installation, cache = map(Path, sys.argv[1:])
options = Namespace(demo=base, bind='127.0.0.1', port=0, no_browser=True)
_configure_stop_signal()
_run_station(options, _launcher(), _settings(base), runtime, base,
             components=windows_assets(installation, cache=cache))
'''
            env = {key: value for key, value in os.environ.items() if not key.startswith('DECKLAB_')}
            env.update(DECKLAB_AUTH_TOKEN=OWNER, DECKLAB_STATIC=str(ROOT), DECKLAB_BASE=str(base))
            flags = subprocess.CREATE_NEW_PROCESS_GROUP if os.name == 'nt' else 0
            logfile = parent / 'station.log'

            def receipt():
                return json.loads((base / RECEIPT).read_text(encoding='utf-8'))

            with logfile.open('wb') as output, subprocess.Popen(
                    (sys.executable, '-c', demo, base, runtime, assets.installation, assets.root.parent),
                    cwd=ROOT, env=env, stdout=output, stderr=output, creationflags=flags) as process:
                try:
                    deadline = time.monotonic() + 25
                    while process.poll() is None and time.monotonic() < deadline:
                        if (base / RECEIPT).is_file() and receipt()['state'] == 'running':
                            break
                        time.sleep(.05)
                    else:
                        self.fail(logfile.read_text(errors='replace'))
                    before = receipt()
                    origin = f"http://127.0.0.1:{before['web_port']}"

                    def call(path, payload=None):
                        data = json.dumps(payload).encode() if payload is not None else None
                        request = Request(origin + path, data=data, headers={
                            'Authorization': 'Bearer ' + OWNER, 'Content-Type': 'application/json'})
                        with urlopen(request, timeout=5) as response:
                            return json.load(response) if response.headers.get_content_type() == 'application/json' else response.read()

                    board = next(row for row in call('/api/devices')['devices'] if row['serial'] == 'DEMO-001')
                    scope = {key: board[key] for key in ('key', 'serial', 'connection_id')}
                    task = call('/api/task-start', dict(scope, kind='identify'))['task']
                    call('/api/session-send', dict(scope, sid='serial', data='echo windows-before'))
                    apply = Namespace(status=False, rollback=False, archive=archive, sha256=sha256)
                    self.assertEqual(change(apply, assets, base), {'active': sha256, 'web_version': '1.19.118'})
                    after = receipt()
                    self.assertNotEqual(before['web_pid'], after['web_pid'])
                    self.assertEqual(before['backend_pid'], after['backend_pid'])
                    self.assertEqual(call('/healthz')['windows_update_proof'], 'verified-source')
                    self.assertIn(b'<title>Windows update proof</title>', call('/index.html'))
                    current = next(row for row in call('/api/devices')['devices'] if row['serial'] == board['serial'])
                    self.assertEqual(current['connection_id'], board['connection_id'])
                    original_task = call('/api/task?' + urlencode({'id': task['id'], 'key': board['key']}))['task']
                    self.assertEqual(original_task['id'], task['id'])
                    call('/api/session-send', dict(scope, sid='serial', data='-after\r'))
                    serial = call('/api/session?' + urlencode({'key': board['key'], 'sid': 'serial', 'off': 0}))
                    self.assertIn('\r\nwindows-before-after\r\n', serial['data'])

                    apply.archive, apply.sha256 = broken, broken_sha
                    with self.assertRaisesRegex(UpdateError, '原网页已恢复'):
                        change(apply, assets, base)
                    self.assertEqual(assets.selection()['active'], sha256)
                    self.assertEqual(receipt()['backend_pid'], before['backend_pid'])
                    self.assertEqual(call('/healthz')['windows_update_proof'], 'verified-source')

                    apply.rollback = True
                    self.assertEqual(change(apply, assets, base), {'active': None})
                    self.assertEqual(receipt()['backend_pid'], before['backend_pid'])
                    self.assertEqual(call('/healthz')['web_assets'], None)
                    self.assertNotIn('windows_update_proof', call('/healthz'))
                finally:
                    if process.poll() is None:
                        process.send_signal(signal.CTRL_BREAK_EVENT if os.name == 'nt' else signal.SIGINT)
                        try:
                            process.wait(timeout=25)
                        except subprocess.TimeoutExpired:
                            process.kill()
                            process.wait(timeout=6)

    def test_wrong_executable_and_channel_are_rejected_before_activation(self):
        with TemporaryDirectory() as directory:
            parent = Path(directory)
            assets = self.prepare(parent)
            required = {'index.html'}
            (parent / 'index.html').write_text('component', encoding='utf-8')
            archive = parent / 'web.zip'
            sha256 = build(parent, assets.installation, '1.19.118', archive, required, platform='windows')
            (assets.installation / '_internal' / 'release-edition.txt').write_text('internal', encoding='ascii')
            with self.assertRaisesRegex(UpdateError, '不兼容'):
                assets.stage(archive, sha256, required)
            (assets.installation / '_internal' / 'release-edition.txt').write_text('community', encoding='ascii')
            (assets.installation / 'decklab.exe').write_bytes(b'different executable')
            with self.assertRaisesRegex(UpdateError, '不兼容'):
                assets.stage(archive, sha256, required)
            self.assertIsNone(assets.selection()['active'])
