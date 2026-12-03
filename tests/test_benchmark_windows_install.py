from argparse import Namespace
from contextlib import contextmanager, nullcontext
import hashlib
import json
from pathlib import Path
import tempfile
import time
import unittest
from unittest.mock import Mock, patch

from tools import benchmark_windows_install as win


def sha(data):
    return hashlib.sha256(data).hexdigest()


def make_installed(app, version='1.2.3', internal=True):
    (app / '_internal').mkdir(parents=True)
    files = {'decklab.exe': {}}
    if internal:
        files['_internal/update-channel.json'] = {}
    (app / 'bundle-manifest.json').write_text(json.dumps(dict(scope='complete-distribution-files', files=files)))
    (app / 'installation.json').write_text(json.dumps({'profile': 'complete'}))
    (app / 'package-version.txt').write_text(version)
    (app / 'decklab.exe').touch()
    (app / 'unins000.exe').touch()


class WindowsBenchmarkTest(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.root = Path(self.temp.name)
        self.identity = dict(key='fixture', serial='EXAMPLE-1', archive='serial-20260101.log', anchor=4,
                             sha256=sha(b'original synthetic characters'), utf8_bytes=29, connection_id='testing-link')

    def test_bridge_has_to_match_every_input(self):
        args = Namespace(key='fixture', serial='EXAMPLE-1', archive='serial-20260101.log', offset=4,
                         line_sha256=self.identity['sha256'])
        link = Mock()
        conn = link.connection.return_value
        reply = conn.getresponse.return_value
        reply.status = 200
        record = dict(self.identity, schema='decklab-readonly-archive-v1')
        reply.read.return_value = json.dumps(record).encode()
        self.assertEqual(win.bridge_identity(link, args), self.identity)
        for diff in [{'serial': 'OTHER'}, {'sha256': 'f'*64}, {'connection_id': ''}, {'schema': 'ordinary-api'},
                     {'utf8_bytes': 0}, {'anchor': 8}]:
            reply.read.return_value = json.dumps(dict(record, **diff)).encode()
            with self.subTest(diff=diff), self.assertRaises(ValueError):
                win.bridge_identity(link, args)
        conn.request.assert_called_with('GET', '/benchmark/identity')

    def test_complete_profile_channel_and_version(self):
        make_installed(self.root)
        win.check_distribution(self.root, '1.2.3', 'internal')
        with self.assertRaisesRegex(ValueError, 'edition'):
            win.check_distribution(self.root, '1.2.3', 'community')
        with self.assertRaisesRegex(ValueError, 'version'):
            win.check_distribution(self.root, '3.2.1', 'internal')
        (self.root/'_internal/release-edition.txt').write_text('community')
        with self.assertRaisesRegex(ValueError, 'edition'):
            win.check_distribution(self.root, '1.2.3', 'internal')

    def test_production_remote_payload_is_not_reported_as_an_adjacent_download(self):
        log = self.root/'setup.log'
        log.write_text('Retrieving DeckLab payload with the frozen release transport policy.')
        with self.assertRaises(ValueError):
            win.check_transfer_mode(log, None)
        log.write_text('Installation process succeeded')
        with self.assertRaises(ValueError):
            win.check_transfer_mode(log, 'companion.bin')
        win.check_transfer_mode(log, None)

    def measure_adjacent_payload(self, *, phase_receipt=False, chromium=False):
        setup = self.root/'release-setup.exe'
        payload = self.root/'release-payload.7z'
        setup.write_bytes(b'fixture installer')
        payload.write_bytes(b'fixture payload')
        args = Namespace(version='1.2.3', edition='internal', round=1, mbps=100, snapshot_id='snapshot',
                       chromium=chromium, phase_receipt=phase_receipt,
                       bridge_url='https://station.example.test', ca=self.root/'ca.pem',
                       installer=setup, sha256=win.file_digest(setup), payload=payload,
                       payload_sha256=win.file_digest(payload))
        work = self.root/'fresh'
        work.mkdir()
        app = work/'installed'
        seen = []

        def setup_or_uninstall(command, **options):
            seen.append(command)
            if len(seen) == 1:
                self.assertIn('/DIR='+str(app), command)
                self.assertIn('/NOCLOSEAPPLICATIONS', command)
                self.assertEqual(Path(command[0]), work/'downloads'/setup.name)
                self.assertEqual((work/'downloads'/payload.name).read_bytes(), payload.read_bytes())
                self.assertNotIn('DECKLAB_BACKEND_TOKEN', options['env'])
                make_installed(app)
                (work/'setup.log').write_text('Preparing adjacent DeckLab payload.')
            else:
                self.assertEqual(command[0], str(app/'unins000.exe'))
                (app/'unins000.exe').unlink()

        @contextmanager
        def installed_web(target, port, env, log):
            self.assertEqual(target, app)
            self.assertEqual(env['DECKLAB_BASE'], str(work/'web-state'))
            self.assertEqual(env['DECKLAB_BACKEND_URL'], args.bridge_url)
            yield

        def read_one(config, endpoint, *, phases=None):
            self.assertEqual(config['sha256'], self.identity['sha256'])
            self.assertEqual(config['connection_id'], self.identity['connection_id'])
            self.assertEqual(endpoint[0], '127.0.0.1')
            self.assertEqual(phases is not None, args.phase_receipt)
            if phases is not None:
                phases['web_device_verified'] = time.monotonic_ns()
            web = time.monotonic_ns()
            if phases is not None:
                phases['mcp_initialized'] = time.monotonic_ns()
            return dict(web_ns=web, mcp_ns=time.monotonic_ns())

        def navigate(browser, endpoint, *, phases):
            self.assertEqual(endpoint[0], '127.0.0.1')
            phases['web_listener_seen'] = time.monotonic_ns()
            return time.monotonic_ns()

        def visible(browser, identity, start, navigation):
            return dict(start_to_browser_archive_s=(navigation-start)/1e9, browser_visible_ns=navigation)

        with (win.installer_source({'/setup': setup, '/payload': payload}, 100_000_000) as base,
              patch.object(win.subprocess, 'run', side_effect=setup_or_uninstall),
              patch.object(win, 'installed_web', installed_web), patch.object(win, 'owned_size', return_value=4096),
              patch.object(win, 'prepared_browser', return_value=nullcontext(Mock())),
              patch.object(win, 'navigate_when_ready', side_effect=navigate),
              patch.object(win, 'browser_result', side_effect=visible),
              patch.object(win, 'check_at_endpoint', side_effect=read_one),
              patch.object(win, 'installed_version', return_value=args.version)):
            r = win.measure(args, base, self.identity, 'fixture-only', work)
        self.assertEqual(len(seen), 2)
        self.assertEqual(r['payload_downloads'], {payload.name: dict(bytes=payload.stat().st_size, sha256=args.payload_sha256)})
        self.assertEqual(r['downloaded_bytes'], setup.stat().st_size)
        self.assertEqual(r['total_downloaded_bytes'], setup.stat().st_size+payload.stat().st_size)
        self.assertGreaterEqual(r['start_to_mcp_archive_s'], r['start_to_web_archive_s'])
        self.assertNotIn('fixture-only', json.dumps(r))
        return r

    def test_adjacent_payload_install_reads_one_scoped_archive_and_only_uninstalls_own_target(self):
        self.assertNotIn('phase_receipt', self.measure_adjacent_payload())

    def test_opt_in_windows_phase_receipt_preserves_aggregate_measurements(self):
        row = self.measure_adjacent_payload(phase_receipt=True, chromium=True)
        receipt = row['phase_receipt']
        self.assertEqual(receipt['schema'], 'decklab-first-install-phases-v1')
        stamps = receipt['elapsed_ns']
        ordered = [stamps[name] for name in ('download_verified', 'installer_finished', 'web_spawn_requested',
                   'web_spawn_returned', 'web_listener_seen', 'chromium_navigation_sent', 'web_device_verified',
                   'web_archive_verified', 'mcp_initialized', 'mcp_archive_verified')]
        self.assertEqual(ordered, sorted(ordered))
        self.assertAlmostEqual((stamps['installer_finished']-stamps['download_verified'])/1e9, row['install_s'])
        for service, name in [('web', 'web_archive_verified'), ('mcp', 'mcp_archive_verified'),
                              ('browser', 'chromium_visible')]:
            self.assertAlmostEqual(stamps[name]/1e9, row[f'start_to_{service}_archive_s'])

    def test_no_chromium_uses_the_existing_http_readiness_path(self):
        row = self.measure_adjacent_payload(phase_receipt=True)
        phases = row['phase_receipt']['elapsed_ns']
        self.assertGreater(phases['web_device_verified'], phases['web_spawn_returned'])
        self.assertNotIn('web_listener_seen', phases)
        self.assertNotIn('chromium_visible', phases)
