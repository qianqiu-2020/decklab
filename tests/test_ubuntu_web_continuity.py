from contextlib import redirect_stdout
from copy import deepcopy
from hashlib import sha256
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from io import StringIO
import json
import os
from pathlib import Path
import sys
from tempfile import TemporaryDirectory
from threading import Thread
import unittest
from unittest.mock import patch
from urllib.parse import parse_qsl, urlsplit

from decklab_core.web_assets import MANIFEST, WEB_MODULES, WebAssets, compatibility
from test_windows_web_continuity import BOARD, MARKER, TASK, Station
from tools import ubuntu_web_continuity as continuity
from legacy_web_fixture import build


TTY = '/dev/ttyUSB4'


class LinuxStation(Station):
    def __init__(self, index, assets):
        super().__init__(index)
        self.assets = assets
        self.board['dev'] = TTY
        self.requests = []

    def units(self):
        return {name: {'ActiveState': 'active', 'MainPID': str(pid), 'InvocationID': f'{pid:032x}'}
                for name, pid in (('decklab.service', self.web_pid), ('decklab-collector.service', 120),
                                  ('decklab-agent-runner.service', 130))}

    def response(self, path):
        route = urlsplit(path)
        params = dict(parse_qsl(route.query))
        if 'off' in params:
            params['off'] = int(params['off'])
        self.requests.append(route.path)
        active = self.assets.selected(None)
        if route.path == '/index.html':
            return (active.root if active else self.assets.installation).joinpath('index.html').read_bytes()
        result = super().read(route.path, **params)
        if route.path == '/healthz':
            component = {'version': active.version, 'sha256': active.digest} if active else None
            result.update(backend_transport='local', web_assets=component, web_assets_supported=True,
                          web_runtime=active.runtime_sha256 if active else None)
        if route.path == '/api/serial':
            result['dev'] = TTY
        return json.dumps(result).encode()


@unittest.skipUnless(sys.platform.startswith('linux'), 'Ubuntu station observer runs on Linux')
class UbuntuWebContinuityTests(unittest.TestCase):
    def setUp(self):
        temporary = TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.root = Path(temporary.name)
        installed = self.root / 'installed'
        installed.mkdir()
        for filename, value in {'index.html': 'installed Web', 'installation.json': '{"version":"1.19.121"}',
                                'release-edition.txt': 'internal', '.collector-build-id': '1' * 64,
                                '.agent-build-id': '2' * 64}.items():
            (installed / filename).write_text(value)
        candidate = self.root / 'candidate'
        candidate.mkdir()
        (candidate / 'index.html').write_text('updated Web')
        archive, self.metadata = self.root / 'component.zip', self.root / 'component.json'
        digest = build(candidate, installed, '1.19.122', archive, ['index.html'], metadata_output=self.metadata)
        self.assets = WebAssets(installed, self.root / 'slots', owner=os.getuid())
        self.target = self.assets.stage(archive, digest, {'index.html'})

    def observe(self, station, *arguments):
        class Handler(BaseHTTPRequestHandler):
            def log_message(self, *_):
                pass

            def do_GET(self):
                data = station.response(self.path)
                self.send_response(200)
                self.send_header('Content-Length', str(len(data)))
                self.end_headers()
                self.wfile.write(data)

        with ThreadingHTTPServer(('127.0.0.1', 0), Handler) as server:
            worker = Thread(target=server.serve_forever, kwargs={'poll_interval': .01}, daemon=True)
            worker.start()
            try:
                output = StringIO()
                with (
                    patch.object(continuity, 'snapshot', side_effect=lambda read, get, assets:
                                 self.real_snapshot(read, get, assets, station.units)),
                    patch.object(continuity, 'WebAssets', return_value=self.assets),
                    redirect_stdout(output),
                ):
                    continuity.main([*arguments, '--port', str(server.server_port),
                                     '--web-metadata', str(self.metadata)])
                return json.loads(output.getvalue())
            finally:
                server.shutdown()
                worker.join(2)

    real_snapshot = staticmethod(continuity.snapshot)

    def round_trip_samples(self):
        files, samples = [], []
        for index, phase in enumerate(continuity.PHASES):
            if index in (1, 2):
                target = self.target.digest if index == 1 else None
                self.assets.change(target, lambda _: None, {'index.html'})
            station = LinuxStation(index, self.assets)
            args = ['capture', phase, '--serial', BOARD['serial'], '--tty', TTY, '--task', TASK, '--marker', MARKER]
            if files:
                args.extend(('--previous', str(files[-1])))
            sample = self.observe(station, *args)
            path = self.root / f'{phase}.json'
            path.write_text(json.dumps(sample))
            samples.append(sample)
            files.append(path)
        return files, samples

    def test_loopback_cli_checks_installed_assets_and_four_witness_captures(self):
        station = LinuxStation(0, self.assets)
        baseline = self.observe(station, 'baseline')
        self.assertEqual(baseline['phase'], 'read-only-baseline')
        self.assertIsNone(baseline['station']['component'])
        self.assertEqual(station.requests, ['/healthz', '/api/health', '/index.html'])
        files, _ = self.round_trip_samples()
        output = StringIO()
        with redirect_stdout(output):
            continuity.main(['verify', '--witness-count', '4', '--web-metadata', str(self.metadata),
                             *map(str, files)])
        result = json.loads(output.getvalue())
        self.assertEqual(result['web_pids'], [101, 102, 103])
        self.assertEqual(result['witness_count'], 4)
        self.assertEqual(result['web_unit'], 'decklab.service')

    def test_verifier_rejects_changed_invocation_index_and_log_tail(self):
        _, samples = self.round_trip_samples()
        metadata = continuity.reviewed_metadata(self.metadata)
        faults = [(1, ('station', 'invocations', 'agent_pid'), 'f' * 32, 'Agent systemd invocation'),
                  (2, ('station', 'invocations', 'web_pid'),
                   samples[0]['station']['invocations']['web_pid'], 'Web systemd invocations'),
                  (2, ('station', 'index_sha256'), 'f' * 64, 'Web index or runtime'),
                  (3, ('archive', 'marks'), [], 'complete serial witness')]
        for index, keys, replacement, error in faults:
            with self.subTest(error=error):
                changed = deepcopy(samples)
                row = changed[index]
                for key in keys[:-1]:
                    row = row[key]
                row[keys[-1]] = replacement
                with self.assertRaisesRegex(ValueError, error):
                    continuity.verify_ubuntu(changed, metadata, 4)

    def test_checks_linux_fingerprints_and_wrong_runtime_type(self):
        self.assets.change(self.target.digest, lambda _: None, {'index.html'})
        station = LinuxStation(1, self.assets)
        observed = self.real_snapshot(lambda route: json.loads(station.response(route)), station.response,
                                      self.assets, station.units)
        metadata = continuity.reviewed_metadata(self.metadata)
        continuity.check_snapshot(observed, metadata, 'active')
        with self.assertRaisesRegex(ValueError, 'release channel, version and role builds'):
            continuity.check_snapshot(observed, dict(metadata, edition='community'), 'active')
        with self.assertRaisesRegex(ValueError, 'runtime type'):
            continuity.check_snapshot(observed, dict(metadata, runtime=True), 'active')
        with self.assertRaisesRegex(ValueError, 'not been rolled back'):
            continuity.check_snapshot(observed, metadata, 'rollback')

    def test_full_upgrade_ignores_selected_legacy_service_and_observes_installed_page(self):
        installation = self.assets.installation / 'installation.json'
        installation.write_text('{"version":"1.19.185"}')
        source = self.root / 'candidate'
        for name in WEB_MODULES:
            (source / name).parent.mkdir(exist_ok=True)
            (source / name).write_text('raise AssertionError("unexpected old service")')
        archive = self.root / 'old.zip'
        digest = build(source, self.assets.installation, '1.19.185', archive, ['index.html'], include_runtime=True)
        self.assets.stage(archive, digest, {'index.html'})
        self.assets.change(digest, lambda _: None, {'index.html'})
        installation.write_text('{"version":"1.19.186","web_runtime":"go-v1"}')
        station = LinuxStation(0, self.assets)

        def read(route):
            row = station.read(route)
            if route == '/healthz':
                row.update(backend_transport='local', web_assets=None, web_runtime=None, web_assets_supported=True)
            return row

        with patch.object(self.assets, 'selected', side_effect=AssertionError('historical reader')):
            result = self.real_snapshot(read, lambda _: b'installed Web', self.assets, station.units)
            self.assertIsNone(result['component'])
            self.assertIsNone(result['runtime_sha256'])
            self.assertEqual(self.assets.selection()['active'], digest)
            with self.assertRaisesRegex(ValueError, 'selected index'):
                self.real_snapshot(read, lambda _: b'updated Web', self.assets, station.units)

    def test_native_component_checks_selected_binary_and_index(self):
        (self.assets.installation / 'installation.json').write_text('{"version":"1.19.186","web_runtime":"go-v1"}')
        base = compatibility(self.assets.installation)
        slot = self.target.root
        path = slot / MANIFEST
        manifest = json.loads(path.read_bytes())
        manifest.update(**base, version='1.19.187')
        binary = 'web-runtime/decklab-web'
        (slot / binary).parent.mkdir(mode=0o755)
        (slot / binary).write_bytes(b'test executable')
        (slot / binary).chmod(0o755)
        runtime = sha256(b'test executable').hexdigest()
        manifest['files'][binary] = runtime
        path.write_text(json.dumps(manifest))
        selected = continuity.selected_component(self.assets, base, self.target.digest)
        self.assertEqual((selected.version, selected.runtime_sha256), ('1.19.187', runtime))
        for name in ('index.html', binary):
            original = (slot / name).read_bytes()
            (slot / name).write_bytes(b'changed')
            with self.assertRaisesRegex(ValueError, 'file digest'):
                continuity.selected_component(self.assets, base, self.target.digest)
            (slot / name).write_bytes(original)
