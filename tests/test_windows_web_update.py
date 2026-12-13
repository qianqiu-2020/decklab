from argparse import Namespace
from concurrent.futures import ThreadPoolExecutor
from contextlib import contextmanager, redirect_stderr
import hashlib
import http.client
from io import BytesIO, StringIO
import json
import os
from pathlib import Path
import shutil
import signal
import ssl
import subprocess
import sys
from tempfile import TemporaryDirectory
import time
from types import SimpleNamespace
import unittest
from unittest.mock import ANY, Mock, call, patch
from urllib.error import HTTPError
from urllib.parse import urlencode
from urllib.request import Request, urlopen

from decklab_core.updates import UpdateError
from decklab_core.web_assets import WEB_ENTRY, WEB_MODULES
from decklab_core.windows_station import RECEIPT, _LocalStationWeb
from decklab_core.windows_web_update import STATUS_FILE, browser_status, change, required_assets, windows_assets
from legacy_web_fixture import build


ROOT = Path(__file__).resolve().parents[1]
OWNER = 'windows-web-update-fixture'


class WindowsWebUpdateTests(unittest.TestCase):
    def test_reload_retries_only_the_windows_receipt_open(self):
        from decklab_core import windows_station as station

        base = Path('fixture')
        start = BytesIO(b'{"state":"running","run_id":"test","backend_pid":1}')
        done = BytesIO(b'{"state":"running","run_id":"test","reload_id":"once","reload_result":"applied"}')
        with patch.object(station, 'os', SimpleNamespace(name='nt')), \
                patch.object(station, 'time') as clock, \
                patch.object(station.secrets, 'token_hex', return_value='once'), \
                patch.object(station, '_write_record') as write, \
                patch.object(Path, 'open', autospec=True, side_effect=[start, PermissionError(), done]) as opened:
            clock.monotonic.return_value = 1
            self.assertEqual(station._reload(base)['reload_result'], 'applied')
        write.assert_called_once_with(base / station.RELOAD, {'id': 'once', 'run_id': 'test', 'selection': True})
        self.assertEqual(opened.call_args_list, [call(base / RECEIPT, 'rb')] * 3)
        clock.sleep.assert_called_once_with(.05)

    def test_receipt_open_preserves_permission_failures_and_deadline(self):
        from decklab_core import windows_station as station

        for platform, deadline, attempts in [('nt', 45, 5), ('nt', .01, 1), ('nt', None, 1), ('posix', 45, 1)]:
            with self.subTest(platform=platform, deadline=deadline), \
                    patch.object(station, 'os', SimpleNamespace(name=platform)), \
                    patch.object(station, 'time') as clock:
                clock.monotonic.return_value = 0
                path = Mock()
                path.open.side_effect = PermissionError()
                with self.assertRaises(PermissionError):
                    station._read_record(path, open_deadline=deadline)
                self.assertEqual(path.open.call_args_list, [call('rb')] * attempts)
                self.assertEqual(clock.sleep.call_args_list, [call(.05)] * (attempts - 1))

        with patch.object(station, 'os', SimpleNamespace(name='nt')):
            path = Mock()
            source = BytesIO()
            source.read = Mock(side_effect=PermissionError())
            path.open.return_value = source
            with self.assertRaises(PermissionError):
                station._read_record(path, open_deadline=float('inf'))
            path.open.assert_called_once_with('rb')
            self.assertTrue(source.closed)

    def test_shutdown_uses_the_current_collector_lease_through_child_cleanup(self):
        from decklab_core import windows_station
        from decklab_core.web_settings import SettingsError

        for allowed in (False, True):
            with self.subTest(allowed=allowed), TemporaryDirectory() as directory:
                parent = Path(directory)
                base, runtime = parent / 'data', parent / 'processes'
                base.mkdir()
                runtime.mkdir()
                options = Namespace(demo=None, bind='127.0.0.1', port=0, no_browser=True)
                children = {'backend': Mock(pid=100), 'web': Mock(pid=101)}
                children['backend'].poll.side_effect = (None, KeyboardInterrupt)
                children['web'].poll.return_value = None
                events = []
                records = []
                write = windows_station._write_record

                def capture(path, record):
                    write(path, record)
                    if path == base / windows_station.RECEIPT:
                        records.append(dict(record))
                        if record['state'] == 'running' and not (base / windows_station.SHUTDOWN).exists():
                            write(base / windows_station.SHUTDOWN,
                                  {'run_id': record['run_id'], 'id': '0' * 32})

                @contextmanager
                def lease(_):
                    if not allowed:
                        raise SettingsError('board case running', 409)
                    events.append('held')
                    try:
                        yield
                    finally:
                        events.append('released')

                def stop(child):
                    if child:
                        events.append(child.pid)

                with (patch.dict(os.environ, {'DECKLAB_STATIC': str(ROOT)}),
                      patch.object(windows_station, '_write_record', side_effect=capture),
                      patch.object(windows_station, '_update_lease', side_effect=lease),
                      patch.object(windows_station, '_start', side_effect=lambda _, role, *_a, **_k: children[role]),
                      patch.object(windows_station, '_ready'),
                      patch.object(windows_station, '_stop', side_effect=stop),
                      patch.object(windows_station.time, 'sleep')):
                    windows_station._run_station(options, [], windows_station._settings(base), runtime, base)

                if allowed:
                    self.assertEqual(events, ['held', 101, 100, 'released'])
                    self.assertEqual(records[-2]['state'], 'stopping')
                    self.assertEqual(records[-1]['state'], 'stopped')
                else:
                    self.assertEqual(records[-2]['state'], 'running')
                    self.assertEqual(records[-2]['shutdown_result'], 'denied')
                    self.assertEqual(records[-2]['shutdown_error'], 'board case running')

    def test_noninteractive_split_station_can_update_only_the_web_component(self):
        server = SimpleNamespace()
        process = Mock()
        process.wait.return_value = 0
        with (patch.object(sys, 'frozen', True, create=True),
              patch('decklab_core.updates.interactive_windows_desktop', return_value=False),
              patch('decklab_core.windows_web_update.launch_browser_update', return_value=process) as launch,
              patch('decklab_core.windows_station._update_lease') as lease,
              patch('decklab_core.updates.install_windows') as full):
            _LocalStationWeb(object()).configure_updates(server)
            self.assertFalse(hasattr(server, 'open_update_installer'))
            _LocalStationWeb(object(), object(), web_updates=True).configure_updates(server)
            self.assertTrue(server.web_update_only)
            self.assertTrue(callable(server.update_install_status))
            for mode in ({}, {'desktop': True}, {'titanx': True}):
                with self.assertRaises(UpdateError):
                    server.open_update_installer('1.19.118', **mode)
            self.assertEqual(server.open_update_installer('1.19.118', web=True), 'install-started')
            launch.assert_called_once_with('1.19.118')
            lease.assert_not_called()
            full.assert_not_called()

    def test_browser_starts_a_separate_web_updater_without_a_collector_lease(self):
        server = SimpleNamespace()
        process = Mock()
        process.wait.return_value = 0
        station = _LocalStationWeb(object(), object(), web_updates=True)
        with (patch.object(sys, 'frozen', True, create=True),
              patch('decklab_core.updates.interactive_windows_desktop', return_value=True),
              patch('decklab_core.windows_web_update.launch_browser_update', return_value=process) as launch,
              patch('decklab_core.windows_station._update_lease') as lease):
            station.configure_updates(server)
            self.assertEqual(server.open_update_installer('1.19.118', web=True), 'install-started')
            launch.assert_called_once_with('1.19.118')
            lease.assert_not_called()

    def test_windows_desktop_setup_failure_keeps_the_component_in_the_receipt(self):
        server = SimpleNamespace()
        process = Mock()
        process.wait.return_value = 2
        station = _LocalStationWeb(object(), object())
        version = '1.19.118'
        with (patch.object(sys, 'frozen', True, create=True),
              patch('decklab_core.updates.interactive_windows_desktop', return_value=True),
              patch('decklab_core.updates.desktop_package', return_value={'name': 'fixture.exe'}),
              patch('decklab_core.updates.install_windows', return_value=process),
              patch('decklab_core.windows_station.threading.Thread') as thread):
            station.configure_updates(server)
            server.open_update_installer(version, desktop=True)
            thread.call_args.kwargs['target']()
            self.assertEqual(server.update_install_failure, {
                'version': version, 'exit_code': 2, 'component': 'desktop', 'updated': ANY,
            })

    def test_full_update_releases_the_preflight_lease_before_starting_setup(self):
        server = SimpleNamespace()
        station = _LocalStationWeb(object())
        events = []

        @contextmanager
        def lease(link):
            self.assertIs(link, station.link)
            events.append('held')
            try:
                yield
            finally:
                events.append('released')

        def launch(_package, *, launch_context, **_options):
            with launch_context():
                events.append('setup')
            return Mock()

        with (patch.object(sys, 'frozen', True, create=True),
              patch('decklab_core.updates.interactive_windows_desktop', return_value=True),
              patch('decklab_core.updates.check_update'),
              patch('decklab_core.updates.package_for_version', return_value={'name': 'fixture.exe'}),
              patch('decklab_core.updates.install_windows', side_effect=launch),
              patch('decklab_core.windows_station._update_lease', side_effect=lease),
              patch('decklab_core.windows_station.threading.Thread')):
            station.configure_updates(server)
            server.open_update_installer('1.19.146')
        self.assertEqual(events, ['held', 'released', 'setup'])

    def test_browser_rollback_uses_the_split_station_update_lock_but_no_collector_lease(self):
        from threading import Event
        from decklab_core.web_settings import SettingsError

        server = SimpleNamespace()
        station = _LocalStationWeb(object(), object(), web_updates=True)
        wait_for_release = Event()
        process = Mock()
        process.wait.side_effect = lambda: 0 if wait_for_release.wait(5) else 1
        version, token, active = '1.19.117', 'a' * 64, 'b' * 64
        with (patch.object(sys, 'frozen', True, create=True),
              patch('decklab_core.updates.interactive_windows_desktop', return_value=False),
              patch('decklab_core.windows_web_update.launch_browser_rollback', return_value=process) as launch,
              patch('decklab_core.windows_web_update.windows_assets') as assets,
              patch('decklab_core.windows_web_update.browser_status', return_value={}),
              patch.object(station, 'web_update_status', return_value='ready') as ready,
              patch('decklab_core.windows_station._update_lease') as lease):
            station.configure_updates(server)
            try:
                required = {'index.html'}
                self.assertIs(server.web_rollback_offer(ROOT, required, active),
                              assets.return_value.rollback_offer.return_value)
                assets.assert_called_once_with(ROOT)
                assets.return_value.rollback_offer.assert_called_once_with(required, active)

                ready.return_value = 'split-unavailable'
                with self.assertRaises(UpdateError):
                    server.open_web_rollback(version, token)
                launch.assert_not_called()
                ready.return_value = 'ready'
                self.assertEqual(server.open_web_rollback(version, token), 'install-started')
                with self.assertRaisesRegex(SettingsError, '已有更新'):
                    server.open_update_installer('1.19.118', web=True)
                launch.assert_called_once_with(version, token)
                lease.assert_not_called()
            finally:
                wait_for_release.set()

    def test_detached_browser_rollback_rejects_unbound_requests(self):
        from decklab_core.windows_web_update import launch_browser_rollback, main

        version, digest = '1.19.117', 'a' * 64
        with patch('decklab_core.windows_web_update._launch_update') as launch:
            self.assertIs(launch_browser_rollback(version, digest), launch.return_value)
            launch.assert_called_once_with('--rollback', '--rollback-version', version, '--rollback-token', digest)
            for value in ('-bad', 'B' * 64, None):
                with self.assertRaises(UpdateError):
                    launch_browser_rollback(version, value)
            self.assertEqual(launch.call_count, 1)
        with patch('decklab_core.windows_web_update.windows_assets') as assets, redirect_stderr(StringIO()):
            for arguments in (['--rollback', '--rollback-version', version],
                              ['--rollback', '--rollback-token', digest],
                              ['--status', '--rollback-version', version, '--rollback-token', digest],
                              ['--rollback', '--rollback-version', version, '--rollback-token', 'invalid']):
                with self.subTest(arguments=arguments), self.assertRaises(SystemExit) as failure:
                    main(arguments)
                self.assertEqual(failure.exception.code, 2)
            assets.assert_not_called()

    def test_browser_status_keeps_legacy_records_and_marks_interrupted_rollbacks_failed(self):
        with TemporaryDirectory() as directory:
            base = Path(directory)
            record = base / STATUS_FILE
            record.write_text(json.dumps({'version': '1.19.118', 'state': 'installed'}))
            self.assertEqual(browser_status(base), {'version': '1.19.118', 'component': 'web', 'state': 'installed'})
            rollback = {'version': '1.19.117', 'component': 'web-rollback', 'state': 'installing', 'updated': 60}
            record.write_text(json.dumps(rollback))
            with patch('decklab_core.windows_web_update.time.time', return_value=61):
                self.assertEqual(browser_status(base), rollback)
            with patch('decklab_core.windows_web_update.time.time', return_value=1561):
                status = browser_status(base)
                self.assertEqual((status['component'], status['state'], status['exit_code']), ('web-rollback', 'failed', 1))

    def test_windows_web_update_status_observes_role_privileges_and_live_agent(self):
        from decklab_core.windows_web_update import legacy_web_update_status

        agent = Mock(token='runner-fixture')
        split = _LocalStationWeb(object(), agent, web_updates=True)
        without_cache = _LocalStationWeb(object(), agent)
        without_agent = _LocalStationWeb(object())
        with (patch.object(sys, 'frozen', True, create=True),
              patch('decklab_core.updates.interactive_windows_desktop', return_value=False),
              patch('decklab_core.windows_web_update.windows_has_admin_token', return_value=True) as admin,
              patch('decklab_core.windows_station._request') as request):
            self.assertEqual(legacy_web_update_status(), 'administrator-token')
            self.assertEqual(split.web_update_status(), 'administrator-token')
            self.assertEqual(without_cache.web_update_status(), 'administrator-token')
            request.assert_not_called()
            admin.return_value = False
            self.assertEqual(legacy_web_update_status(), 'single-process')
            server = SimpleNamespace()
            without_agent.configure_updates(server)
            self.assertEqual(server.windows_web_update_status(), 'split-unavailable')
            self.assertFalse(hasattr(server, 'open_update_installer'))
            self.assertFalse(hasattr(server, 'open_web_rollback'))
            without_cache.configure_updates(server)
            self.assertEqual(server.windows_web_update_status(), 'split-unavailable')
            self.assertFalse(hasattr(server, 'open_update_installer'))
            request.assert_not_called()
            split.configure_updates(server)
            request.return_value = {'pid':42}
            self.assertEqual(server.windows_web_update_status(), 'ready')
            agent.connection.assert_called_once_with(1)
            request.assert_called_once_with(agent.connection.return_value, '/healthz',
                                            headers={'X-DeckLab-Runner-Token':'runner-fixture'})
            for health in ({}, {'pid':True}, {'pid':0}, []):
                request.return_value = health
                self.assertEqual(server.windows_web_update_status(), 'split-unavailable')
            request.side_effect = OSError('agent disconnected')
            self.assertEqual(server.windows_web_update_status(), 'split-unavailable')

    def test_interactive_split_without_a_web_cache_cannot_launch_web_updates(self):
        server = SimpleNamespace()
        station = _LocalStationWeb(object(), object())
        with (patch.object(sys, 'frozen', True, create=True),
              patch('decklab_core.updates.interactive_windows_desktop', return_value=True),
              patch('decklab_core.windows_web_update.launch_browser_update') as launch):
            station.configure_updates(server)
            self.assertFalse(server.web_update_only)
            self.assertFalse(hasattr(server, 'web_rollback_offer'))
            self.assertFalse(hasattr(server, 'open_web_rollback'))
            self.assertFalse(hasattr(server, 'update_install_status'))
            with self.assertRaisesRegex(UpdateError, '未启用独立 Web 更新'):
                server.open_update_installer('1.19.118', web=True)
        launch.assert_not_called()

    def test_web_child_on_the_packaged_assets_accepts_a_separate_agent_link(self):
        from decklab_core import config, windows_station

        overrides = {'DECKLAB_BACKEND_URL': 'https://127.0.0.1:1', 'DECKLAB_BACKEND_TOKEN': 'collector-secret',
                     'DECKLAB_BACKEND_CA': 'fixture-ca', 'DECKLAB_STATIC': str(ROOT),
                     'agent_url': 'https://127.0.0.1:2', 'agent_token': 'agent-secret'}
        document = dict(environment=overrides, private_state='fixture-private')
        stdin = SimpleNamespace(buffer=BytesIO(json.dumps(document).encode() + b'\n'))
        with (patch.object(sys, 'stdin', stdin), patch.object(sys, 'argv', ['station-child']),
              patch.dict(os.environ, {}, clear=False), patch.object(config, 'STATIC', str(ROOT)),
              patch.object(windows_station, 'BackendLink') as collector,
              patch.object(windows_station, '_AgentLink') as agent,
              patch('decklab_core.windows_web_update.windows_assets') as cache,
              patch('decklab_core.control_server.main') as control):
            windows_station.child_main(['web'])
        cache.assert_not_called()
        station = control.call_args.kwargs['local_station']
        self.assertIs(station.link, collector.return_value)
        self.assertIs(station.agent_link, agent.return_value)
        self.assertFalse(station.web_updates)
        self.assertFalse(control.call_args.kwargs['web_runtime_supported'])

    def test_installed_station_refuses_manual_assets_when_web_components_are_unavailable(self):
        from decklab_core import windows_station

        with TemporaryDirectory() as directory:
            base = Path(directory)
            runtime = base / 'runtime'
            runtime.mkdir()
            staged = base / 'staged'
            (staged / 'static').mkdir(parents=True)
            (staged / 'index.html').write_text('<p>Unverified fixture</p>')
            (staged / 'static' / 'app.js').touch()
            options = Namespace(demo=None, bind='127.0.0.1', port=0, no_browser=True)
            backend, web, agent = Mock(pid=101), Mock(pid=102), Mock(pid=103)
            backend.poll.side_effect = (None, KeyboardInterrupt())
            web.poll.return_value = None
            agent.poll.return_value = None
            titanx = Mock()
            titanx.tick.return_value = 'inactive'
            records = []
            write_record = windows_station._write_record

            def write(path, record):
                write_record(path, record)
                records.append(dict(record))
                if record.get('state') == 'running' and 'reload_id' not in record:
                    write_record(base / windows_station.RELOAD,
                                 {'id': 'a' * 32, 'run_id': record['run_id'], 'web_root': str(staged)})

            with (patch.object(sys, 'frozen', True, create=True),
                  patch.dict(os.environ, {'DECKLAB_STATIC': str(ROOT)}),
                  patch('decklab_core.titanx_windows.StationTitanX', return_value=titanx),
                  patch.object(windows_station, '_write_record', side_effect=write),
                  patch.object(windows_station, '_start', side_effect=(backend, agent, web)) as start,
                  patch.object(windows_station, '_ready'),
                  patch.object(windows_station, '_stop') as stop,
                  patch.object(windows_station.time, 'sleep')):
                windows_station._run_station(options, [], windows_station._settings(base), runtime, base)
                self.assertEqual([call.args[1] for call in start.call_args_list], ['backend', 'agent', 'web'])
                self.assertIn('agent_url', start.call_args_list[-1].args[3])
                self.assertIsNone(start.call_args_list[-1].kwargs['web_update'])
                self.assertEqual(stop.call_args_list, [call(web), call(agent), call(backend)])
                with patch.object(windows_station, '_reload') as reload, redirect_stderr(StringIO()):
                    with self.assertRaises(SystemExit) as rejected:
                        windows_station.reload_main([str(staged)])
                    self.assertEqual(rejected.exception.code, 1)
                reload.assert_not_called()
            rejected = next(row for row in records if row.get('reload_result') == 'failed')
            self.assertEqual((rejected['backend_pid'], rejected['web_pid']), (101, 102))
            self.assertEqual(rejected['web_root'], str(ROOT))
            self.assertEqual(rejected['agent_pid'], 103)
            self.assertIsNone(rejected['web_compatibility'])
            self.assertEqual(rejected['preferred_launch'], 'split')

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

    def test_complete_installation_remembers_split_only_after_agent_and_web_are_ready(self):
        from decklab_core import windows_station

        for previously_ready, web_ready in ((False, False), (False, True), (True, False)):
            with self.subTest(previously_ready=previously_ready, web_ready=web_ready), TemporaryDirectory() as directory:
                parent = Path(directory)
                assets = self.prepare(parent)
                (assets.installation / 'installation.json').write_text('{"profile":"complete","titanx_worker":true}')
                base, runtime = parent / 'data', parent / 'runtime'
                base.mkdir()
                runtime.mkdir()
                options = Namespace(demo=None, bind='127.0.0.1', port=0, no_browser=True)
                children = {role: Mock(pid=pid) for pid, role in enumerate(('backend', 'agent', 'web'), 101)}
                children['backend'].poll.side_effect = KeyboardInterrupt
                children['agent'].poll.return_value = None

                def readiness(child, _probe):
                    if child is children['web'] and not web_ready:
                        raise RuntimeError('fake Web readiness failure')

                if previously_ready:
                    windows_station._write_record(base / RECEIPT, {'preferred_launch': 'split', 'state': 'stopped'})
                else:
                    windows_station.select_legacy(base)
                self.assertEqual(windows_station.default_start(assets.installation, base), previously_ready)
                with (patch.dict(os.environ, {'DECKLAB_STATIC': str(ROOT)}),
                      patch.object(windows_station, '_start', side_effect=lambda _, role, *_args, **_kw: children[role]),
                      patch.object(windows_station, '_ready', side_effect=readiness),
                      patch.object(windows_station, '_stop')):
                    settings = windows_station._settings(base)
                    if web_ready:
                        windows_station._run_station(options, [], settings, runtime, base, components=assets)
                    else:
                        with self.assertRaisesRegex(RuntimeError, 'fake Web readiness failure'):
                            windows_station._run_station(options, [], settings, runtime, base, components=assets)

                preferred = previously_ready or web_ready
                self.assertEqual(windows_station.default_start(assets.installation, base), preferred)
                receipt = windows_station._read_record(base / RECEIPT)
                self.assertEqual(receipt['state'], 'stopped')
                self.assertEqual(receipt.get('preferred_launch'), 'split' if preferred else None)
                self.assertEqual((base / windows_station.LEGACY).exists(), not preferred)
                if preferred:
                    windows_station.select_legacy(base)
                    self.assertFalse(windows_station.default_start(assets.installation, base))

    def test_verified_runtime_update_and_failed_activation_keep_the_live_backend(self):
        with TemporaryDirectory() as directory:
            parent = Path(directory)
            base = parent / 'data'
            runtime = parent / 'processes'
            base.mkdir()
            runtime.mkdir()
            (base / 'visual-cases.json').write_text(json.dumps({'gui_checks': [{
                'id': 'SCREEN', 'title': 'Screen', 'session': 'desktop', 'desktop': 'observe',
                'steps': 'Read the fixture', 'assertion': 'The desktop is visible'}]}), encoding='utf-8')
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
            metadata = archive.with_suffix('.json')
            sha256 = build(source, assets.installation, '1.19.118', archive, required,
                           include_runtime=True, platform='windows', metadata_output=metadata)
            module.write_text("raise RuntimeError('intentional readiness failure')\n", encoding='utf-8')
            broken = parent / 'broken-web.zip'
            broken_sha = build(source, assets.installation, '1.19.119', broken, required,
                               include_runtime=True, platform='windows')
            agent_child = '''
from pathlib import Path
import os
import sys
import time
from unittest.mock import patch
from decklab_core.windows_station import child_main

def wait_for_release(base):
    # Staging a component and the supervisor's bounded reload can outlast an HTTP health check.
    deadline = time.monotonic() + 60
    while not (base / 'agent-turn-finish').exists():
        if time.monotonic() > deadline:
            raise RuntimeError('test Agent continuation was never released')
        time.sleep(.05)

def run(_config, _message, _tools, _assertion, *, on_output, **_kwargs):
    base = Path(os.environ['DECKLAB_BASE'])
    on_output('The same Agent is working')
    (base / 'agent-turn-started').touch()
    wait_for_release(base)
    return {'answer': 'The original Agent finished', 'tools': []}

def run_suite(service, directory, record, *_args):
    from decklab_core.device_agent_chats import chat_store
    archive = chat_store(str(service.base))
    case_turn = 'e' * 32
    board = record['board']
    archive.begin(record['run_id'], case_turn, 'visual', board['key'], board['serial'], 'Fixture case')
    archive.finish(case_turn, {'answer': 'The fixture passed'}, 200)
    base = Path(os.environ['DECKLAB_BASE'])
    (base / 'agent-suite-started').touch()
    wait_for_release(base)
    with service.lock:
        service._write(directory, dict(record, state='completed', lease_released=True))
        service.active.discard(record['run_id'])
        service.active_boards.discard(board['serial'])
    (base / 'agent-suite-saved').touch()

if sys.argv[1] == 'agent':
    config = ('docker', 'fixture-image', 'fixture-model', 'https://fixture.example.test', 'fixture-key')
    with (patch('decklab_core.device_agent.configuration', return_value=config),
          patch('decklab_core.device_agent.runtime_state', return_value='ready'),
          patch('decklab_core.device_agent.run', side_effect=run),
          patch('decklab_core.visual_suites.VisualSuites._execute', run_suite)):
        raise SystemExit(child_main(sys.argv[1:]))
raise SystemExit(child_main(sys.argv[1:]))
'''
            agent_script = parent / 'station-child.py'
            agent_script.write_text(agent_child, encoding='utf-8')
            demo = '''
from argparse import Namespace
from pathlib import Path
import sys
from decklab_core.windows_station import _configure_stop_signal, _run_station, _settings
from decklab_core.windows_web_update import windows_assets
base, runtime, installation, cache, script = map(Path, sys.argv[1:])
options = Namespace(demo=base, bind='127.0.0.1', port=0, no_browser=True)
_configure_stop_signal()
_run_station(options, [sys.executable, script], _settings(base), runtime, base,
             components=windows_assets(installation, cache=cache))
'''
            env = {key: value for key, value in os.environ.items() if not key.startswith('DECKLAB_')}
            env.update(DECKLAB_AUTH_TOKEN=OWNER, DECKLAB_STATIC=str(ROOT), DECKLAB_BASE=str(base),
                       PYTHONPATH=str(ROOT))
            flags = subprocess.CREATE_NEW_PROCESS_GROUP if os.name == 'nt' else 0
            logfile = parent / 'station.log'

            def receipt():
                return json.loads((base / RECEIPT).read_text(encoding='utf-8'))

            with ThreadPoolExecutor(max_workers=1) as workers, logfile.open('wb') as output, subprocess.Popen(
                    (sys.executable, '-c', demo, base, runtime, assets.installation, assets.root.parent, agent_script),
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
                    context = ssl.create_default_context(cafile=str(runtime / 'ca.pem'))
                    with_agent = http.client.HTTPSConnection('127.0.0.1', before['agent_port'], context=context, timeout=3)
                    try:
                        with_agent.request('GET', '/api/device-agent', headers={'X-DeckLab-Runner-Owner': '1'})
                        self.assertEqual(with_agent.getresponse().status, 403)
                    finally:
                        with_agent.close()

                    def call(path, payload=None, *, timeout=5):
                        data = json.dumps(payload).encode() if payload is not None else None
                        request = Request(origin + path, data=data, headers={
                            'Authorization': 'Bearer ' + OWNER, 'Content-Type': 'application/json'})
                        with urlopen(request, timeout=timeout) as response:
                            return json.load(response) if response.headers.get_content_type() == 'application/json' else response.read()

                    board = next(row for row in call('/api/devices')['devices'] if row['serial'] == 'DEMO-001')
                    scope = {key: board[key] for key in ('key', 'serial', 'connection_id')}
                    task = call('/api/task-start', dict(scope, kind='identify'))['task']
                    call('/api/session-send', dict(scope, sid='serial', data='echo windows-before'))
                    chat_id, turn_id = 'c' * 32, 'd' * 32
                    run_id = 'b' * 32
                    revision = call('/api/visual-case-catalog')['revision']
                    call('/api/visual-case-run', dict(scope, run_id=run_id, stage='desktop', revision=revision))
                    pending_chat = workers.submit(call, '/api/device-agent', dict(
                        message='Inspect the fixture', chat_id=chat_id, request_id=turn_id, stream_answer=True, **scope),
                        timeout=60)
                    deadline = time.monotonic() + 5
                    while not all((base / name).exists() for name in ('agent-turn-started', 'agent-suite-started')):
                        if pending_chat.done():
                            pending_chat.result()
                            self.fail('Agent returned before the Web update')
                        if time.monotonic() >= deadline:
                            self.fail('Agent did not start')
                        time.sleep(.05)
                    self.assertFalse(pending_chat.done(), 'the original Web request must still be waiting for the Agent')
                    apply = Namespace(status=False, rollback=False, archive=None, sha256=None, version='1.19.118')
                    endpoint = 'https://github.com/qianqiu-2020/decklab/releases/download/v1.19.118/'
                    offers = {}
                    bodies = {}
                    for name, file in (('web_package', archive), ('web_metadata', metadata)):
                        raw = file.read_bytes()
                        offers[name] = {'name': file.name, 'url': endpoint + file.name,
                                        'size': len(raw), 'sha256': hashlib.sha256(raw).hexdigest()}
                        bodies[endpoint + file.name] = raw
                    with (patch('decklab_core.windows_web_update.check_update',
                                return_value={'platform': 'windows', 'latest': apply.version, **offers}),
                          patch('decklab_core.updates.packaged_update_base', return_value=None),
                          patch('decklab_core.updates.open_github', side_effect=lambda url: BytesIO(bodies[url]))):
                        self.assertEqual(change(apply, assets, base), {'active': sha256, 'web_version': '1.19.118'})
                    self.assertEqual(browser_status(base), {
                        'version': '1.19.118', 'component': 'web', 'state': 'installed', 'updated': ANY})
                    after = receipt()
                    self.assertNotEqual(before['web_pid'], after['web_pid'])
                    self.assertEqual(before['backend_pid'], after['backend_pid'])
                    self.assertEqual(before['agent_pid'], after['agent_pid'])
                    # The old Web process stopped, but the Agent is still waiting for release.
                    # Require a transport close, so a client timeout cannot count as a handoff.
                    with self.assertRaises((ConnectionResetError, ConnectionAbortedError)):
                        pending_chat.result(timeout=6)
                    chat = '/api/device-agent/chats?chat_id=' + chat_id
                    self.assertEqual(call(chat)['turns'][0]['answer'], 'The same Agent is working')
                    self.assertEqual(call(chat)['turns'][0]['id'], turn_id)
                    self.assertEqual(call(chat)['turns'][0]['state'], 'running')
                    run = '/api/visual-case-run?run_id=' + run_id

                    def read_suite(timeout=5):
                        try:
                            return call(run, timeout=timeout)
                        except HTTPError as error:
                            if error.code == 503:
                                # Keep the HTTP failure, but never log an untrusted response.
                                try:
                                    with error:
                                        body = error.read(4096)
                                except (OSError, http.client.HTTPException):
                                    body = b""
                                if '图形用例记录暂不可用'.encode() in body:
                                    error.msg = 'visual run record unavailable'
                                elif '设备助手执行服务未返回结果，请查看原运行记录'.encode() in body:
                                    error.msg = 'Agent proxy received no response'
                                else:
                                    error.msg = 'unclassified visual run failure'
                            raise

                    self.assertEqual(read_suite()['state'], 'running')
                    self.assertEqual(call('/api/device-agent/chats?chat_id=' + run_id)['turns'][0]['id'], 'e' * 32)
                    (base / 'agent-turn-finish').touch()
                    deadline = time.monotonic() + 5
                    # The Agent replaces run.json under a process-local lock. Let it
                    # publish the result before the new Web process opens that file.
                    while (remaining := deadline - time.monotonic()) > 0:
                        if (base / 'agent-suite-saved').is_file():
                            turn = call(chat, timeout=remaining)['turns'][0]
                            if turn['state'] == 'completed':
                                self.assertEqual((turn['id'], turn['answer']), (turn_id, 'The original Agent finished'))
                                break
                        time.sleep(min(.05, max(0, deadline - time.monotonic())))
                    else:
                        self.fail('the original Agent turn or suite did not complete')
                    remaining = deadline - time.monotonic()
                    self.assertGreater(remaining, 0, 'timed out before reading the archived suite')
                    suite = read_suite(timeout=remaining)
                    self.assertEqual((suite['run_id'], suite['state']), (run_id, 'completed'))
                    self.assertTrue(suite['lease_released'])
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
                    self.assertEqual(receipt()['agent_pid'], before['agent_pid'])
                    self.assertEqual(call('/healthz')['windows_update_proof'], 'verified-source')

                    rollback = Namespace(status=False, rollback=True, archive=None, sha256=None, version=None)
                    offer = assets.rollback_offer(required, sha256)
                    self.assertEqual(offer['version'], '1.19.117')
                    rollback_base = receipt()
                    with self.assertRaisesRegex(UpdateError, '网页组件已变化'):
                        change(rollback, assets, base, expected_rollback=dict(offer, token='b' * 64))
                    self.assertEqual(browser_status(base)['state'], 'failed')
                    self.assertEqual(receipt()['web_pid'], rollback_base['web_pid'])
                    self.assertEqual(assets.selection()['active'], sha256)
                    from decklab_core.windows_station import _reload

                    def observe_reload(station_base):
                        self.assertEqual(browser_status(station_base), {
                            'version': '1.19.117', 'component': 'web-rollback', 'state': 'installing', 'updated': ANY})
                        return _reload(station_base)

                    with patch('decklab_core.windows_station._reload', side_effect=observe_reload):
                        self.assertEqual(change(rollback, assets, base, expected_rollback=offer), {'active': None})
                    self.assertEqual(browser_status(base),
                                     {'version': '1.19.117', 'component': 'web-rollback', 'state': 'installed', 'updated': ANY})
                    self.assertNotIn(offer['token'], (base / STATUS_FILE).read_text())
                    final = receipt()
                    self.assertNotEqual(final['web_pid'], rollback_base['web_pid'])
                    self.assertEqual(final['backend_pid'], before['backend_pid'])
                    self.assertEqual(final['agent_pid'], before['agent_pid'])
                    self.assertEqual(call('/healthz')['web_assets'], None)
                    self.assertNotIn('windows_update_proof', call('/healthz'))
                    current = next(row for row in call('/api/devices')['devices'] if row['serial'] == board['serial'])
                    self.assertEqual(current['connection_id'], board['connection_id'])
                    self.assertIn('\r\nwindows-before-after\r\n',
                                  call('/api/session?' + urlencode({'key': board['key'], 'sid': 'serial', 'off': 0}))['data'])
                finally:
                    (base / 'agent-turn-finish').touch()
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
