"""Verify matching native installer inputs and reject incomplete receipts."""
import hashlib
import io
import json
import sys
import tempfile
import unittest
from contextlib import redirect_stdout
from pathlib import Path
from unittest.mock import patch

from tools import build_desktop_worker as desktop
from tools import build_terminal_worker as terminal
from tools import package_desktop_runtime as sdk
from tools import verify_release as verify
from tools.check_release_editions import compare, public_windows_rows
from tools.native_station_assets import STATION_RESOURCES


class NativeStationRelease(unittest.TestCase):
    def windows_report(self):
        platform = 'windows-amd64'
        name = desktop.binary_name(platform)
        files = {key: {'size': 1, 'sha256': 'f' * 64} for key in (
            name, sdk.RESOURCE_PATH + '/' + sdk.MANIFEST, sdk.RESOURCE_PATH + '/' + sdk.WRAPPERS[platform])}
        for label, digest in desktop.NOTICES.items():
            files['third-party/Go-' + label] = {'size': 10, 'sha256': digest}
        return {
            'schema': 1, 'version': '1.19.186', 'sha256': 'a' * 64, 'edition': 'community',
            'platform': platform, 'web_runtime': 'go-v1', 'web_host_sha256': 'c' * 64,
            'profile': 'complete', 'process_model': 'split', 'bundle_files': 20,
            'python_inventory': {'schema': 1, 'files': 21, 'findings': {}},
            'native_gateway_station_registry': True, 'native_gateway_sources_sha256': 'b' * 64,
            'hermes_image': verify.image_inputs(verify.ROOT)[0],
            'station_resources': verify.native_resources(),
            'desktop_worker': {
                'schema': 3, 'platform': platform, 'architecture': 'amd64', 'executable': name,
                'role': 'desktop-worker', 'go_version': 'go1.25.0', 'source_files': desktop.sources(),
                'files': files,
            },
            verify.WINDOWS_DESKTOP_SDK: 'f' * 64,
            'terminal_engine': 'go', 'terminal_worker': {
                'directory': '_internal/terminal-worker', 'manifest_sha256': 'd' * 64,
                'xterm_go_revision': terminal.XTERM_GO_REVISION,
                'files': {n: 'e' * 64 for n in terminal.NOTICES | {terminal.worker_name(platform)}},
            },
            **verify.markdown_receipt(verify.VENDOR),
        }

    def test_native_windows_requires_all_station_resources_and_a_complete_scan(self):
        report = self.windows_report()
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp) / 'report.json'

            def read(**changes):
                path.write_text(json.dumps(dict(report, **changes)), encoding='utf-8')
                return verify.check_windows_receipt(path, report['version'], report['sha256'], 'community')

            self.assertEqual(read(), report)
            inventory = report['python_inventory']
            changed = [
                {'python_inventory': None},
                {'python_inventory': dict(inventory, files=19)},
                {'python_inventory': dict(inventory, findings={'files': ['python.exe']})},
                {'web_runtime': None, 'distribution_notice_sets': 1},
                {'process_model': 'legacy'},
                {'native_gateway_station_registry': False},
                {'desktop_worker': dict(report['desktop_worker'], source_files={})},
                {verify.WINDOWS_DESKTOP_SDK: '0' * 64},
            ]
            for name in STATION_RESOURCES:
                changed.append({'station_resources': {**report['station_resources'], name: '0' * 64}})
            for name in report['desktop_worker']['files']:
                files = report['desktop_worker']['files'].copy()
                del files[name]
                changed.append({'desktop_worker': dict(report['desktop_worker'], files=files)})
            for number, changes in enumerate(changed):
                with self.subTest(case=number), self.assertRaises(ValueError):
                    read(**changes)

    def test_native_release_cli_reports_verified_package_without_python_notice_count(self):
        report = self.windows_report()
        version = report['version']
        setup = b'MZ test installer'
        report['sha256'] = hashlib.sha256(setup).hexdigest()
        files = {
            f'decklab-{version}-windows-x64-setup.exe': setup,
            f'decklab_{version}_amd64.deb': b'test deb',
            'windows-install-verification.json': json.dumps(report).encode(),
        }
        with tempfile.TemporaryDirectory() as tmp:
            directory = Path(tmp)
            for name, data in files.items():
                (directory / name).write_bytes(data)
            manifest = ''.join(f'{hashlib.sha256(data).hexdigest()}  {name}\n' for name, data in files.items())
            (directory / 'SHA256SUMS.txt').write_text(manifest, encoding='ascii')
            output = io.StringIO()
            with patch.object(verify, 'inspect_linux_packages') as linux, \
                    patch.object(sys, 'argv', ['verify_release.py', tmp, '--version', version]), redirect_stdout(output):
                verify.main()
            linux.assert_called_once()
            self.assertIn(f'Verified native Go release {version} with 20 bundle files', output.getvalue())
            self.assertNotIn('distribution notice sets', output.getvalue())

    def test_legacy_release_still_requires_python_distribution_notices(self):
        report = self.windows_report()
        report.pop('web_runtime')
        report['version'] = '1.19.185'
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp) / 'report.json'
            path.write_text(json.dumps(report), encoding='utf-8')
            with self.assertRaisesRegex(ValueError, 'installed-file verification'):
                verify.check_windows_receipt(path, report['version'], report['sha256'], 'community')

    def test_compare_native_editions_binds_individual_files_and_gateway(self):
        station = verify.native_resources()
        browser = {'index.html': 'a' * 64, 'static/app.js': 'b' * 64}
        reference = {**station, **browser}
        gateway = 'e' * 64
        windows = public_windows_rows(None, None, reference)
        self.assertEqual(windows, station)
        editions = {}
        for edition in ('internal', 'community'):
            fingerprints = {'browser': verify.browser_source_digest(reference), 'native-gateway': gateway,
                            'station': verify.source_digest(station)}
            editions[edition] = {
                'linux': {'complete': reference.copy()}, 'windows': {'complete': fingerprints},
                'windows_rows': {'complete': {'station': station.copy(), 'browser': browser.copy()}},
                'native': {'complete': gateway}, 'assets': {},
            }

        def result():
            return compare('1.19.186', editions, 'c' * 40, reference, None, gateway, windows)

        self.assertTrue(result()['application_matches'])
        edition = editions['internal']
        edition['windows_rows']['complete']['station']['mcp-catalog.json'] = '0' * 64
        altered = result()
        self.assertFalse(altered['application_matches'])
        self.assertEqual(altered['installed_source_rows']['different_paths'],
                         {'windows-internal-complete': {'station': ['mcp-catalog.json']}})
        edition['windows_rows']['complete']['station'] = station.copy()
        edition['native']['complete'] = '0' * 64
        self.assertEqual(result()['missing_or_different_digests'], ['native-gateway'])
        del edition['windows']['complete']['station']
        with self.assertRaises(ValueError):
            result()
