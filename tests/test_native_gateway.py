import json
from pathlib import Path
import tempfile
import unittest
from unittest.mock import ANY, patch

from tools.build_native_gateway import (SOURCE, VISUAL_STATIC, collector_go_inputs, gateway_source_inputs,
                                        sha256, ubuntu_visual_inputs, verify_gateway)
from tools.dev_go import gateway_sources


def package_gateway_fixture(platform, output, notices, *, ubuntu=False, station_registry=False):
    output.parent.mkdir(parents=True, exist_ok=True)
    output.write_bytes(b'\x7fELF\x02\x01' + bytes(12) + b'\x3e\x00' + bytes(64))
    output.chmod(0o755)
    files = {}
    for module in ('Go', 'example.test/sdk'):
        path = notices / module / 'LICENSE'
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text('Test fixture\n')
        files[path.relative_to(notices).as_posix()] = sha256(path)
    (notices / 'inventory.json').write_text(json.dumps({'platform': platform, 'sha256': sha256(output),
        'station_registry': station_registry,
        'go_version': 'go1.25.0', 'modules': {'example.test/sdk': 'v1.0.0'}, 'notices': files,
        'collector': {'arguments': ['-mod=readonly'], 'environment': {'GOVERSION': 'go1.25.0'},
                      'modules': {}, 'checksums': {}}}))
    return output


class GatewayPackageTests(unittest.TestCase):
    def test_ubuntu_build_checks_exact_revision_and_static_files(self):
        inputs = json.loads(VISUAL_STATIC.read_text(encoding='utf-8'))
        versions = {row['package'] + ':amd64': row['version'] for row in inputs.values()}
        files = {path: digest for row in inputs.values() for path, digest in row['files'].items()}
        with patch('tools.build_native_gateway.subprocess.check_output',
                   side_effect=lambda args, **kwargs: versions[args[-1]]), \
                patch('tools.build_native_gateway.sha256', side_effect=files.__getitem__):
            self.assertEqual(ubuntu_visual_inputs(), inputs)
            gcc = inputs['gcc-runtime']
            package = gcc['package'] + ':amd64'
            versions[package] = 'old-revision'
            with self.assertRaises(ValueError) as error:
                ubuntu_visual_inputs()
            for value in (package, 'old-revision', gcc['version'], VISUAL_STATIC.name):
                self.assertIn(value, str(error.exception))
            versions[package] = gcc['version']
            files[next(iter(gcc['files']))] = '0' * 64
            with self.assertRaisesRegex(ValueError, 'Static gcc-runtime'):
                ubuntu_visual_inputs()

    def test_embedded_station_resources_are_gateway_inputs(self):
        sources = set(gateway_sources())
        files = gateway_source_inputs(station_registry=True)['files']
        for name in ('internal/desktopentry/open.js', 'internal/stationcore/ssh_key_edit.sh',
                     'internal/stationweb/login.html',
                     'internal/stationweb/firewall/Get-decklab-LANFirewall.ps1'):
            with self.subTest(resource=name):
                self.assertIn(SOURCE / name, sources)
                self.assertEqual(files['native/mcp-gateway/' + name], sha256(SOURCE / name))

    def test_collector_build_receipt_uses_selected_modules_and_ignores_web_checksums(self):
        with tempfile.TemporaryDirectory() as work, patch('tools.build_native_gateway.SOURCE', Path(work)):
            lock = Path(work) / 'registry-slice.sum'
            lock.write_text('example.test/collector v1.0.0 h1:collector\n'
                            'example.test/collector v1.0.0/go.mod h1:collector-mod\n'
                            'example.test/serial v1.2.0 h1:serial\n'
                            'example.test/web v1.0.0 h1:web\n')
            def go(command, *arguments, capture):
                self.assertTrue(capture)
                if command == 'list':
                    self.assertIn('-modfile=registry-slice.mod', arguments)
                    self.assertEqual(arguments[arguments.index('-f') + 2:],
                                     ('./internal/stationentry', './internal/stationcore'))
                    return 'example.test/collector\tv1.0.0\t\nexample.test/serial\tv1.2.0\t\n'
                return '{"GOOS":"linux","GOARCH":"amd64","CGO_ENABLED":"0","GOVERSION":"go1.26.0"}'
            args = ['-tags', 'decklab_deflate,decklab_registry_slice', '-mod=readonly', '-modfile=registry-slice.mod']
            before = collector_go_inputs(go, args, args, True)
            self.assertEqual(before['arguments'][1], 'decklab_registry_slice')
            self.assertEqual(before['modules'], {'example.test/collector': 'v1.0.0', 'example.test/serial': 'v1.2.0'})
            self.assertEqual(len(before['checksums']), 3)
            lock.write_text(lock.read_text().replace('h1:web', 'h1:new-web'))
            self.assertEqual(collector_go_inputs(go, args, args, True), before)
            unchanged = lock.read_text()
            for dependency in ('serial', 'collector-mod'):
                with self.subTest(dependency=dependency):
                    lock.write_text(unchanged.replace('h1:' + dependency, 'h1:new-' + dependency))
                    self.assertNotEqual(collector_go_inputs(go, args, args, True), before)

    def test_station_registry_is_explicit_and_verifies_compiled_dependencies(self):
        with tempfile.TemporaryDirectory() as work:
            root = Path(work)
            exe, notices = root / 'gateway', root / 'notices'
            package_gateway_fixture('linux-amd64', exe, notices)
            inventory = notices / 'inventory.json'
            manifest = json.loads(inventory.read_text())
            manifest.update(station_registry=True, source=gateway_source_inputs())
            inventory.write_text(json.dumps(manifest))
            with self.assertRaisesRegex(ValueError, 'build mode'):
                verify_gateway(exe, 'linux-amd64', notices)
            with self.assertRaisesRegex(ValueError, 'module source fingerprint'):
                verify_gateway(exe, 'linux-amd64', notices, station_registry=True)

            manifest['source'] = gateway_source_inputs(station_registry=True)
            path = notices / 'modernc.org/sqlite/LICENSE'
            path.parent.mkdir(parents=True)
            path.write_text('Test fixture\n')
            manifest['modules']['modernc.org/sqlite'] = 'v1.40.1'
            manifest['notices']['modernc.org/sqlite/LICENSE'] = sha256(path)
            inventory.write_text(json.dumps(manifest))
            metadata = {'GoVersion': manifest['go_version'],
                        'Settings': [{'Key': key, 'Value': value} for key, value in
                                     {'GOOS': 'linux', 'GOARCH': 'amd64', '-tags': 'decklab_registry_slice'}.items()],
                        'Deps': [{'Path': name, 'Version': version} for name, version in manifest['modules'].items()]}
            with patch('tools.build_native_gateway.subprocess.check_output') as go_version:
                go_version.return_value = json.dumps(metadata)
                verify_gateway(exe, 'linux-amd64', notices, require_current_source=True, station_registry=True)
                go_version.assert_called_once_with(['go', 'version', '-m', '-json', str(exe)], cwd=SOURCE,
                                                   env=ANY, text=True)
                metadata['Deps'].pop()
                go_version.return_value = json.dumps(metadata)
                with self.assertRaisesRegex(ValueError, 'linked modules'):
                    verify_gateway(exe, 'linux-amd64', notices, station_registry=True)
            with patch('tools.build_native_gateway.shutil.which', return_value=None), \
                    patch('tools.build_native_gateway.subprocess.check_output') as go_version:
                with self.assertRaisesRegex(ValueError, 'needs the Go toolchain on PATH'):
                    verify_gateway(exe, 'linux-amd64', notices, station_registry=True)
                go_version.assert_not_called()

    def test_prebuilt_gateway_requires_source_provenance_matching_the_checkout(self):
        with tempfile.TemporaryDirectory() as work:
            root = Path(work)
            exe, notices = root / 'gateway', root / 'notices'
            package_gateway_fixture('linux-amd64', exe, notices)
            manifest = notices / 'inventory.json'
            source = root / 'native'
            adb = source / 'internal/stationadb/terminal.go'
            adb.parent.mkdir(parents=True)
            adb.write_bytes(b'package stationadb\n')
            (source / 'go.mod').write_bytes(b'module example.test/native\n')
            (source / 'go.sum').write_bytes(b'')
            with patch('tools.build_native_gateway.SOURCE', source):
                verify_gateway(exe, 'linux-amd64', notices)
                with self.assertRaisesRegex(ValueError, 'unrecorded source'):
                    verify_gateway(exe, 'linux-amd64', notices, require_current_source=True)
                metadata = json.loads(manifest.read_text())
                metadata['source'] = gateway_source_inputs()
                self.assertIn('native/mcp-gateway/internal/stationadb/terminal.go', metadata['source']['files'])
                manifest.write_text(json.dumps(metadata))
                verify_gateway(exe, 'linux-amd64', notices, require_current_source=True)
                adb.write_bytes(b'package stationadb\r\n')
                verify_gateway(exe, 'linux-amd64', notices, require_current_source=True)
                adb.write_bytes(b'package stationadb\nvar changed = true\n')
                with self.assertRaisesRegex(ValueError, 'different or unrecorded source'):
                    verify_gateway(exe, 'linux-amd64', notices, require_current_source=True)
                verify_gateway(exe, 'linux-amd64', notices)
                metadata['source']['sha256'] = '0' * 64
                manifest.write_text(json.dumps(metadata))
                with self.assertRaisesRegex(ValueError, 'Invalid source fingerprint'):
                    verify_gateway(exe, 'linux-amd64', notices)

    def test_rejects_stale_or_incomplete_gateway_inventory(self):
        with tempfile.TemporaryDirectory() as work:
            root = Path(work)
            exe, notices = root / 'gateway', root / 'notices'
            package_gateway_fixture('linux-amd64', exe, notices)
            verify_gateway(exe, 'linux-amd64', notices)
            with self.assertRaisesRegex(ValueError, 'architecture mismatch'):
                verify_gateway(exe, 'linux-arm64', notices)
            (notices / 'Go/LICENSE').unlink()
            with self.assertRaisesRegex(ValueError, 'notices differ'):
                verify_gateway(exe, 'linux-amd64', notices)
            exe.write_bytes(exe.read_bytes() + b'changed')
            with self.assertRaisesRegex(ValueError, 'inventory differs'):
                verify_gateway(exe, 'linux-amd64', notices)
