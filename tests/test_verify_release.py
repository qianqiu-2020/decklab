import hashlib
import io
import json
from pathlib import Path
import socket
import tarfile
import tempfile
import shutil
import subprocess
import time
import unittest
from unittest.mock import patch
from types import SimpleNamespace
from urllib.request import Request, urlopen
import zipfile

from tools.verify_release import check_windows_receipt, checksums, inspect_edition, inspect_linux_packages, inspect_release, inspect_linux_runtime, ROOT
from tools.build_third_party_notices import markdown_receipt, VENDOR
from tools.build_linux_mcp import SOURCES, TARGET_SCRIPTS
from tools.verify_release import (check_linux_go_payload, check_windows_sdk, frontend_component_files, main,
                                  verify_frontend_components)


class ReleaseVerificationTests(unittest.TestCase):
    def test_local_debian_revision_selects_only_package_feature_checks(self):
        from tools.verify_release import debian_feature_version
        from decklab_core.updates import UpdateError, version_key
        version = '1.19.185+local.g12345678'
        self.assertEqual(debian_feature_version(version), (1, 19, 185))
        self.assertEqual(debian_feature_version('1.19.113'), (1, 19, 113))
        with self.assertRaises(UpdateError):
            version_key(version)
        for invalid in (version + '-suffix', '1.19.185+local.g', '1.19.185+local.gABCDEFGH'):
            with self.assertRaises(UpdateError):
                debian_feature_version(invalid)

    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.root = Path(temporary.name)

    def test_platform_tools_preflight_verifies_cached_input_before_staging(self):
        from tools import stage_platform_tools

        cache = self.root / 'build/platform-tools'
        cache.mkdir(parents=True)
        archive = cache / f'platform-tools_r{stage_platform_tools.VERSION}-win.zip'
        archive.write_bytes(b'fixture archive')
        digest = hashlib.sha256(archive.read_bytes()).hexdigest()
        with patch.object(stage_platform_tools, '__file__', str(self.root / 'tools/stage_platform_tools.py')), \
                patch.dict(stage_platform_tools.INPUTS, {'win': (digest, ('adb.exe',))}), \
                patch.object(stage_platform_tools, 'urlopen') as download:
            self.assertEqual(stage_platform_tools.checked_archive('win'), archive)
            archive.write_bytes(b'corrupt fixture archive')
            with self.assertRaisesRegex(ValueError, 'archive digest mismatch'):
                stage_platform_tools.checked_archive('win')
            download.assert_not_called()

    def test_pinned_release_center_is_go_and_serves_its_bundled_web(self):
        from decklab_core.version import __version__
        from tools.build_go_fleet_center import archive_name, build
        from tools.check_release_editions import build_public_center

        center = self.root / archive_name(__version__)
        build(center)
        rebuilt = build_public_center(ROOT, 'HEAD', __version__)
        self.assertEqual(rebuilt['name'], center.name)
        self.assertEqual(rebuilt['sha256'], hashlib.sha256(center.read_bytes()).hexdigest())
        with tarfile.open(center) as package:
            names = package.getnames()
            self.assertTrue(all(member.isfile() and '..' not in Path(member.name).parts for member in package))
            self.assertIn('licenses/github.com/modelcontextprotocol/go-sdk/LICENSE', names)
            self.assertFalse(any(name.endswith(('.py', '.pyz')) for name in names))
            package.extractall(self.root, filter='data')

        binary = self.root / 'decklab-center'
        env = {'PATH': ''}
        db = self.root / 'test.sqlite'
        self.assertEqual(subprocess.check_output([binary, '--version'], env=env, text=True).strip(), __version__)
        token = subprocess.check_output([binary, '--db', db, 'project-token', 'fixture'], env=env, text=True).strip()
        with socket.socket() as free:
            free.bind(('127.0.0.1', 0))
            port = free.getsockname()[1]
        base = f'http://127.0.0.1:{port}'
        with subprocess.Popen([binary, '--db', db, 'serve', '--port', str(port)], env=env,
                              stdout=subprocess.DEVNULL, stderr=subprocess.PIPE) as process:
            try:
                for _ in range(100):
                    try:
                        with urlopen(base + '/healthz', timeout=1) as response:
                            self.assertEqual(json.load(response)['version'], __version__)
                        break
                    except OSError:
                        if process.poll() is not None:
                            self.fail(process.stderr.read().decode())
                        time.sleep(.03)
                else:
                    self.fail('packaged Go center did not listen')
                with urlopen(base, timeout=2) as response:
                    self.assertEqual(response.read(), (self.root / 'ui/index.html').read_bytes())
                with urlopen(base + '/ui/app.js', timeout=2) as response:
                    self.assertEqual(response.read(), (self.root / 'ui/app.js').read_bytes())
                request = Request(base + '/mcp', headers={'Authorization': 'Bearer ' + token,
                    'Content-Type': 'application/json', 'Accept': 'application/json, text/event-stream'},
                    data=json.dumps({'jsonrpc': '2.0', 'id': 1, 'method': 'tools/list', 'params': {}}).encode())
                with urlopen(request, timeout=2) as response:
                    self.assertIn('list_resources', {tool['name'] for tool in json.load(response)['result']['tools']})
            finally:
                if process.poll() is None:
                    process.terminate()
                    process.wait(timeout=5)

    def test_local_windows_build_retains_only_verified_installer_receipt(self):
        from tools import build_local_release
        from tools.build_terminal_worker import NOTICES, XTERM_GO_REVISION, worker_name
        from tools.build_visual_runner import source_digests

        installer = self.root / 'candidate.exe'
        installer.write_bytes(b'exact installer')
        digest = hashlib.sha256(installer.read_bytes()).hexdigest()
        version = '1.19.149'
        receipt = {
            'schema': 1, 'version': version, 'edition': 'internal', 'sha256': digest,
            'bundle_files': 42, 'distribution_notice_sets': 3, 'profile': 'station',
            'platform': 'windows-amd64', 'installer_bytes': installer.stat().st_size,
            'native_gateway_station_registry': True, 'native_gateway_sources_sha256': 'a' * 64,
            'terminal_engine': 'go',
            'visual_runner': {'engine': 'praisonai-rust', 'sha256': 'd' * 64, 'simulated_case_passed': True,
                              'bytes': 3000000, 'sources': source_digests()},
            'terminal_worker': {'directory': '_internal/terminal-worker', 'xterm_go_revision': XTERM_GO_REVISION,
                                'manifest_sha256': 'b' * 64,
                                'files': dict.fromkeys(NOTICES | {worker_name('windows-amd64')}, 'c' * 64)},
            **markdown_receipt(VENDOR),
        }

        def installed(*command):
            self.assertIn('-Station', command)
            self.assertEqual(command[-2:], ('-BundleDirectory', str(bundle)))
            output = Path(command[command.index('-ReceiptPath') + 1])
            output.write_text(json.dumps(receipt), encoding='utf-8')

        bundle = self.root / 'scratch' / 'decklab'
        with patch.object(build_local_release, 'ROOT', self.root), patch.object(build_local_release, 'run', installed):
            output = build_local_release.verify_windows_installer(installer, version, 'internal', 'station', bundle=bundle)
            self.assertEqual(json.loads(output.read_bytes()), receipt)
            self.assertEqual(output.parent, self.root / 'build/windows-install-verification' / version / 'internal')
            self.assertEqual(list(output.parent.iterdir()), [output])
            original = output.read_bytes()
            receipt['installer_bytes'] += 1
            with self.assertRaisesRegex(ValueError, 'inconsistent installer metadata'):
                build_local_release.verify_windows_installer(installer, version, 'internal', 'station', bundle=bundle)
            self.assertEqual(output.read_bytes(), original)
            self.assertEqual(list(output.parent.iterdir()), [output])

    def test_local_linux_acceptance_binds_restarted_https_to_the_installer(self):
        from tools import build_local_release

        package = self.root / 'decklab_1.19.169_amd64.deb'
        previous = self.root / 'decklab_1.19.168_amd64.deb'
        package.write_bytes(b'candidate package')
        previous.write_bytes(b'prior package')
        args = SimpleNamespace(profile='complete', edition='internal', linux_vm_image=self.root / 'test.img',
                               linux_vm_sha256='a' * 64, linux_upgrade_from=previous)
        with patch.object(build_local_release, 'ROOT', self.root), patch.object(build_local_release, 'run') as run:
            [receipt] = build_local_release.verify_linux_installer(args, [package], '1.19.169')
            self.assertIn('--https-coexistence', run.call_args.args)
            self.assertEqual(run.call_args.args[-2:], ('--upgrade-from', str(previous)))
            original = receipt.read_bytes()
            evidence = json.loads(original)
            self.assertTrue(evidence['checks'][0]['https_after_restart'])
            self.assertTrue(evidence['checks'][0]['https_across_version_upgrade'])
            self.assertEqual(evidence['checks'][0]['upgrade_from'], build_local_release.artifact(previous))
            self.assertEqual(evidence['artifacts'], [build_local_release.artifact(package)])

            run.side_effect = lambda *command: package.write_bytes(b'changed during acceptance')
            with self.assertRaisesRegex(ValueError, 'changed while'):
                build_local_release.verify_linux_installer(args, [package], '1.19.169')
            self.assertEqual(receipt.read_bytes(), original)
            self.assertEqual(list(receipt.parent.iterdir()), [receipt])

    def test_local_windows_complete_acceptance_requires_the_two_https_checks(self):
        from tools import build_local_release, verify_release

        installer = self.root / 'decklab-1.19.170-windows-x64-setup.exe'
        previous = self.root / 'decklab-1.19.168-windows-x64-setup.exe'
        installer.write_bytes(b'candidate installer')
        previous.write_bytes(b'previous installer')
        old = build_local_release.artifact(previous)
        report = {'profile': 'complete', 'terminal_engine': 'go', 'platform': 'windows-amd64',
                  'installer_bytes': installer.stat().st_size}

        def run(*command):
            self.assertEqual(command[-2:], ('-PreviousSetup', str(previous)))
            output = Path(command[command.index('-ReceiptPath') + 1])
            output.write_text(json.dumps(report), encoding='utf-8')

        def verify():
            return build_local_release.verify_windows_installer(
                installer, '1.19.170', 'internal', 'complete', previous=previous)

        with patch.object(build_local_release, 'ROOT', self.root), patch.object(build_local_release, 'run', run), \
                patch.object(verify_release, 'check_windows_receipt', return_value=report):
            with self.assertRaisesRegex(ValueError, 'both trusted HTTPS endpoints'):
                verify()
            report['running_upgrade'] = {'version': '1.19.170', 'previous_version': '1.19.168',
                                         'https_same_port_before_and_after': True, 'verified_direct_and_proxy': True,
                                         'saved_tls_configuration_retained': True, 'previous_setup_sha256': old['sha256']}
            with self.assertRaisesRegex(ValueError, 'after upgrade and LAN restart'):
                verify()
            report['running_upgrade']['https_restart_with_launch_bind'] = True
            receipt = verify()
            self.assertEqual(json.loads(receipt.read_bytes()), report)
            previous.write_bytes(b'different baseline')
            with self.assertRaisesRegex(ValueError, 'supplied previous release'):
                verify()
            self.assertEqual(list(receipt.parent.iterdir()), [receipt])

    def test_installed_component_entry_pages_runtime_and_license_match_release(self):
        files = frontend_component_files()
        self.assertIn('static/app.js', files)
        for name in files:
            target = self.root / name
            target.parent.mkdir(parents=True, exist_ok=True)
            shutil.copyfile(ROOT / name, target)
        verify_frontend_components(self.root)
        leftover = self.root / 'static/tasks.js'
        leftover.write_text('legacy fixture')
        with self.assertRaisesRegex(ValueError, 'Unexpected installed frontend scripts: static/tasks.js'):
            verify_frontend_components(self.root)
        leftover.unlink()
        for name in files:
            with self.subTest(name=name):
                path = self.root / name
                path.write_bytes(b'different')
                with self.assertRaisesRegex(ValueError, 'frontend resource differs'):
                    verify_frontend_components(self.root)
                path.unlink()
                with self.assertRaisesRegex(ValueError, 'frontend resource differs'):
                    verify_frontend_components(self.root)
                shutil.copyfile(ROOT / name, path)

    @unittest.skipUnless(shutil.which('dpkg-deb'), 'requires dpkg-deb')
    def test_debian_community_archive_rejects_embedded_visual_inputs_after_extract(self):
        stage = self.root / 'stage'
        (stage / 'DEBIAN').mkdir(parents=True)
        (stage / 'DEBIAN/control').write_text('Package: decklab\nVersion: 1\nArchitecture: amd64\n'
            'Maintainer: Example <packager@example.test>\nDescription: fixture\nDeckLab-Edition: community\n')
        resources = stage / 'usr/lib/decklab'
        resources.mkdir(parents=True)
        (resources / 'release-edition.txt').write_text('community\n')
        package = self.root / 'fixture.deb'
        # Isolate edition inspection; the real dpkg package contains no executable runtime.
        with patch('tools.verify_release.inspect_complete_install', return_value={'profile': 'complete'}):
            for directory in (resources, stage / 'etc/decklab'):
                directory.mkdir(parents=True, exist_ok=True)
                for relative in ('visual-cases.json', 'visual-fixtures/sample.txt'):
                    item = directory / relative
                    item.parent.mkdir(exist_ok=True)
                    item.write_text('example fixture')
                    subprocess.run(['dpkg-deb', '--build', str(stage), str(package)], check=True, capture_output=True)
                    with self.subTest(directory=directory, item=relative), self.assertRaisesRegex(ValueError, 'community package'):
                        inspect_linux_packages(package, '1', 'community')
                    item.unlink()
                    if item.parent != directory:
                        item.parent.rmdir()

    def test_windows_community_install_rejects_staged_visual_inputs(self):
        resources = self.root / '_internal'
        resources.mkdir()
        (resources / 'release-edition.txt').write_text('community\n')
        self.assertEqual(inspect_edition(resources), 'community')
        for name in ('visual-cases.json', 'visual-fixtures', 'legacy-components.json'):
            entry = resources / name
            if name.endswith('.json'):
                entry.write_text('{}')
            else:
                entry.mkdir()
            with self.subTest(name=name), self.assertRaisesRegex(ValueError, 'community package'):
                inspect_edition(resources)
            if entry.is_dir():
                entry.rmdir()
            else:
                entry.unlink()

    def test_checksums_reject_changed_missing_duplicate_and_escaping_names(self):
        (self.root / 'file.zip').write_bytes(b'fixture')
        digest = hashlib.sha256(b'fixture').hexdigest()
        manifest = self.root / 'SHA256SUMS.txt'
        manifest.write_text(digest + '  file.zip\n')
        checksums(self.root, manifest.name, ['file.zip'])
        for text in (digest + '  ../file.zip\n', (digest + '  file.zip\n') * 2,
                     '0' * 64 + '  file.zip\n', digest + '  other.zip\n'):
            manifest.write_text(text)
            with self.subTest(text=text), self.assertRaises(ValueError):
                checksums(self.root, manifest.name, ['file.zip'])

    def test_build_directory_prefix_is_explicit_and_does_not_allow_other_paths(self):
        (self.root / 'fixture.deb').write_bytes(b'deb')
        digest = hashlib.sha256(b'deb').hexdigest()
        manifest = self.root / 'linux-SHA256SUMS.txt'
        manifest.write_text(digest + '  dist/fixture.deb\n')
        checksums(self.root, manifest.name, ['fixture.deb'], 'dist/')
        with self.assertRaises(ValueError):
            checksums(self.root, manifest.name, ['fixture.deb'])

    def fixture(self):
        self.deb = 'decklab_1.19.0_amd64.deb'
        self.setup = 'decklab-1.19.0-windows-x64-setup.exe'
        self.receipt = 'windows-install-verification.json'
        self.aliases = {'decklab_latest_amd64.deb': self.deb,
                        'decklab-windows-x64-setup.exe': self.setup}
        (self.root / self.deb).write_bytes(b'fixture deb')
        (self.root / self.setup).write_bytes(b'MZ fixture installer')
        digest = hashlib.sha256((self.root / self.setup).read_bytes()).hexdigest()
        (self.root / (self.setup + '.sha256')).write_text(digest)
        (self.root / self.receipt).write_text(json.dumps({
            'schema': 1, 'version': '1.19.0', 'sha256': digest, 'edition': 'community',
            'bundle_files': 26, 'distribution_notice_sets': 4,
            'native_gateway_station_registry': True, 'native_gateway_sources_sha256': '0' * 64,
        }))
        for alias, canonical in self.aliases.items():
            (self.root / alias).write_bytes((self.root / canonical).read_bytes())
        self.artifacts = [self.deb, self.setup, self.receipt, *self.aliases]
        self.write_checksums('SHA256SUMS.txt', self.artifacts)
        self.write_checksums('linux-SHA256SUMS.txt', [self.deb])

    def test_complete_release_accepts_one_checksum_manifest(self):
        self.fixture()
        (self.root / 'linux-SHA256SUMS.txt').unlink()
        (self.root / (self.setup + '.sha256')).unlink()
        with patch('tools.verify_release.inspect_linux_packages'):
            inspect_release(self.root, '1.19.0')
        (self.root / self.setup).write_bytes(b'MZ changed installer')
        with self.assertRaisesRegex(ValueError, 'release checksum mismatch'):
            inspect_release(self.root, '1.19.0')

    def test_independent_web_archive_must_match_the_installed_station(self):
        from decklab_core.control_server import ControlHandler
        from decklab_core.web_assets import WEB_MODULES, compatibility
        from tools.build_web_assets import build
        from tools.verify_release import inspect_web_assets

        version = '1.19.117'
        base = self.root / 'station'
        base.mkdir()
        for name, value in {'installation.json': json.dumps({'version': version}),
                            'release-edition.txt': 'community', '.collector-build-id': '1' * 64,
                            '.agent-build-id': '2' * 64}.items():
            (base / name).write_text(value, encoding='ascii')
        archive = self.root / 'web.zip'
        metadata = archive.with_suffix('.json')
        required = {'index.html'} | {route[1:] for route in ControlHandler.allowed_static}
        station = compatibility(base)
        build(ROOT, base, version, archive, required, include_runtime=True, metadata_output=metadata)
        self.assertEqual(inspect_web_assets(archive, version, 'community', station=station)['name'], archive.name)
        with self.assertRaisesRegex(ValueError, 'MCP tools do not match'):
            inspect_web_assets(archive, version, 'community', station=station, expected_mcp_runtime=True)
        approved = {name: hashlib.sha256((ROOT / name).read_bytes()).hexdigest()
                    for name in required | WEB_MODULES}
        with patch('tools.verify_release.ROOT', self.root):
            # The dual-edition gate uses the supplied Git commit's hashes even
            # when its own checkout no longer contains these bytes.
            inspect_web_assets(archive, version, 'community', station=station, source_digests=approved)
            changed = dict(approved, **{'index.html': 'b' * 64})
            missing = dict(approved)
            missing.pop('index.html')
            for invalid in (changed, missing):
                with self.assertRaisesRegex(ValueError, 'reviewed source: index.html'):
                    inspect_web_assets(archive, version, 'community', station=station, source_digests=invalid)
        for changed in (dict(station, collector_build_id='3' * 64), dict(station, station_version='1.19.116')):
            with self.subTest(base=changed), self.assertRaisesRegex(ValueError, '不兼容'):
                inspect_web_assets(archive, version, 'community', station=changed)
        metadata.unlink()
        with self.assertRaisesRegex(ValueError, 'compatibility metadata'):
            inspect_web_assets(archive, version, 'community', station=station)
        build(ROOT, base, version, archive, required, metadata_output=metadata)
        with self.assertRaisesRegex(ValueError, 'Web service code'):
            inspect_web_assets(archive, version, 'community', station=station)
        (base / 'installation.json').write_text(json.dumps({'version': version, 'web_runtime_mcp': True}),
                                                encoding='ascii')
        build(ROOT, base, version, archive, required, include_runtime=True, metadata_output=metadata)
        self.assertEqual(inspect_web_assets(archive, version, 'community', station=station,
                                            expected_mcp_runtime=True)['name'], archive.name)
        with self.assertRaisesRegex(ValueError, 'MCP tools do not match'):
            inspect_web_assets(archive, version, 'community', station=station, expected_mcp_runtime=False)

    def test_online_web_offer_checks_the_earlier_station_and_channel(self):
        from decklab_core.control_server import ControlHandler
        from decklab_core.updates import component_name
        from tools.build_web_assets import build
        from tools.verify_release import inspect_web_update

        base = self.root / 'station'
        base.mkdir()
        (base / '_internal').mkdir()
        (base / 'installation.json').write_text('{"version":"1.19.119"}', encoding='ascii')
        (base / 'package-version.txt').write_text('1.19.119', encoding='ascii')
        for name in ('release-edition.txt', '_internal/release-edition.txt'):
            (base / name).write_text('internal', encoding='ascii')
        (base / '.collector-build-id').write_text('1' * 64, encoding='ascii')
        (base / '.agent-build-id').write_text('2' * 64, encoding='ascii')
        (base / 'decklab.exe').write_bytes(b'verified station host')
        (self.root / 'index.html').write_text('browser', encoding='ascii')
        version = '1.19.120'
        for platform in ('linux', 'windows'):
            with self.subTest(platform=platform), patch.object(ControlHandler, 'allowed_static', ()):
                archive = self.root / component_name(platform + '-web-assets', version)
                metadata = archive.with_suffix('.json')
                build(self.root, base, version, archive, {'index.html'}, metadata_output=metadata, platform=platform)
                source = {'index.html': hashlib.sha256(b'browser').hexdigest()}
                result = inspect_web_update(archive, version, 'internal', platform, base, source_digests=source)
                self.assertEqual(result['base']['station_version'], '1.19.119')
                self.assertEqual(result['metadata']['name'], metadata.name)
                with self.assertRaisesRegex(ValueError, 'different release channel'):
                    inspect_web_update(archive, version, 'community', platform, base, source_digests=source)
                with self.assertRaisesRegex(ValueError, 'newer than its base'):
                    inspect_web_update(archive, '1.19.119', 'internal', platform, base, source_digests=source)
                metadata.unlink()
                with self.assertRaisesRegex(ValueError, 'compatibility metadata'):
                    inspect_web_update(archive, version, 'internal', platform, base, source_digests=source)

    def test_release_can_use_only_the_explicitly_verified_earlier_web_pair(self):
        from decklab_core.control_server import ControlHandler
        from decklab_core.updates import component_name
        from tools.build_web_assets import build
        from tools.verify_release import (inspect_components, inspect_web_update, make_web_predecessor_receipt,
                                          read_web_predecessors, web_predecessor_installer_name)

        base, candidate = self.root / 'station', self.root / 'candidate'
        (base / '_internal').mkdir(parents=True)
        candidate.mkdir()
        previous, version, commit = '1.19.119', '1.19.120', '1' * 40
        (base / 'installation.json').write_text(json.dumps({'version': previous, 'profile': 'complete'}), encoding='ascii')
        (base / 'package-version.txt').write_text(previous, encoding='ascii')
        for name in ('release-edition.txt', '_internal/release-edition.txt'):
            (base / name).write_text('community', encoding='ascii')
        (base / '.collector-build-id').write_text('a' * 64, encoding='ascii')
        (base / '.agent-build-id').write_text('b' * 64, encoding='ascii')
        (base / 'decklab.exe').write_bytes(b'MZ installed predecessor host')
        (self.root / 'index.html').write_bytes(b'reviewed browser')
        approved = {'index.html': hashlib.sha256(b'reviewed browser').hexdigest()}
        for platform in ('linux', 'windows'):
            with self.subTest(platform=platform), patch.object(ControlHandler, 'allowed_static', ()):
                installer = self.root / web_predecessor_installer_name(platform, 'complete', previous)
                installer.write_bytes(b'MZ approved predecessor installer')
                digest = hashlib.sha256(installer.read_bytes()).hexdigest()
                archive = candidate / component_name(platform + '-web-assets', version)
                metadata = archive.with_suffix('.json')
                build(self.root, base, version, archive, {'index.html'}, platform=platform, metadata_output=metadata)
                proof = inspect_web_update(archive, version, 'community', platform, base, source_digests=approved)
                with self.assertRaisesRegex(ValueError, 'profile'):
                    make_web_predecessor_receipt(proof, platform, 'community', 'station', base, installer, digest, commit)
                with self.assertRaisesRegex(ValueError, 'SHA-256'):
                    make_web_predecessor_receipt(proof, platform, 'community', 'complete', base, installer, '0' * 64, commit)
                receipt = make_web_predecessor_receipt(proof, platform, 'community', 'complete', base, installer, digest, commit)
                receipt_path = self.root / (platform + '-predecessor.json')
                receipt_path.write_text(json.dumps(receipt), encoding='ascii')
                loaded = read_web_predecessors([receipt_path], version, 'community', commit)
                self.assertEqual(loaded, {platform: receipt})
                for expected_version, edition, ref in ((previous, 'community', commit),
                                                       (version, 'internal', commit),
                                                       (version, 'community', '2' * 40)):
                    with self.assertRaises(ValueError):
                        read_web_predecessors([receipt_path], expected_version, edition, ref)
                with self.assertRaisesRegex(ValueError, 'Duplicate'):
                    read_web_predecessors([receipt_path, receipt_path], version, 'community', commit)

                station = candidate / component_name(platform + '-station', version)
                station.write_bytes(b'MZ new station installer')
                desktop = candidate / component_name(platform + '-desktop', version)
                with zipfile.ZipFile(desktop, 'w') as addon:
                    addon.writestr('component-manifest.json', json.dumps({'schema': 1, 'component': 'desktop',
                        'platform': 'windows-amd64', 'version': version, 'edition': 'community'}))
                new_host = {'web_host_sha256': 'c' * 64, 'profile': 'station', 'platform': 'windows-amd64',
                            'desktop_sha256': hashlib.sha256(desktop.read_bytes()).hexdigest()}

                def inspect_new_linux(*_, web_compatibility=None, **_kwargs):
                    if web_compatibility is not None:
                        web_compatibility.update(station_version=version, edition='community',
                                                 collector_build_id='c' * 64, agent_build_id='d' * 64)

                with patch('tools.verify_release.inspect_linux_packages', side_effect=inspect_new_linux), \
                        patch('tools.verify_release.check_windows_receipt', return_value=new_host):
                    inputs = {platform + '_dir': candidate, 'require_web_components': True, 'web_source_digests': approved}
                    result = inspect_components(version, 'community', **inputs, web_predecessors=loaded)
                    self.assertEqual(result[platform + '-web-assets'], receipt['archive'])
                    self.assertEqual(result[platform + '-web-assets-metadata'], receipt['metadata'])
                    with self.assertRaises(ValueError):
                        inspect_components(version, 'community', **inputs)
                    metadata.write_text(metadata.read_text() + '\n')
                    with self.assertRaisesRegex(ValueError, 'verified predecessor receipt'):
                        inspect_components(version, 'community', **inputs, web_predecessors=loaded)

    def test_complete_release_accepts_predecessor_web_pairs_without_split_installers(self):
        from decklab_core.control_server import ControlHandler
        from decklab_core.updates import component_name
        from tools.build_web_assets import build
        from tools.check_release_editions import inspect_candidate
        from tools.verify_release import (inspect_web_update, make_web_predecessor_receipt, release_file,
                                          web_predecessor_installer_name)

        self.fixture()
        previous, version = '1.18.0', '1.19.0'
        base = self.root / 'earlier'
        (base / '_internal').mkdir(parents=True)
        for name, content in {
            'installation.json': json.dumps({'version': previous, 'profile': 'complete'}),
            'package-version.txt': previous,
            'release-edition.txt': 'community',
            '_internal/release-edition.txt': 'community',
            '.collector-build-id': 'a' * 64,
            '.agent-build-id': 'b' * 64,
            'decklab.exe': 'MZ installed predecessor host',
        }.items():
            (base / name).write_text(content, encoding='ascii')
        (self.root / 'index.html').write_bytes(b'reviewed browser')
        approved = {'index.html': hashlib.sha256(b'reviewed browser').hexdigest()}
        receipts, web_files = {}, []
        center = self.root / f'decklab-center-{version}-linux-amd64.tar.gz'
        center.write_bytes(b'center')
        windows = self.root / self.receipt
        windows.write_text(json.dumps(dict(json.loads(windows.read_text()), profile='complete', platform='windows-amd64')))
        with (patch.object(ControlHandler, 'allowed_static', ()),
              patch('tools.verify_release.inspect_linux_packages'),
              patch('tools.check_release_editions.inspect_linux_packages')):
            for platform in ('linux', 'windows'):
                archive = self.root / component_name(platform + '-web-assets', version)
                metadata = archive.with_suffix('.json')
                build(self.root, base, version, archive, {'index.html'}, platform=platform, metadata_output=metadata)
                proof = inspect_web_update(archive, version, 'community', platform, base, source_digests=approved)
                installer = base / web_predecessor_installer_name(platform, 'complete', previous)
                installer.write_bytes(b'MZ approved predecessor installer')
                receipts[platform] = make_web_predecessor_receipt(
                    proof, platform, 'community', 'complete', base, installer, release_file(installer)['sha256'], '1' * 40)
                web_files.extend((archive.name, metadata.name))

            self.write_checksums('SHA256SUMS.txt', [*self.artifacts, center.name, *web_files])
            options = {'require_web_components': True, 'web_predecessors': receipts, 'web_source_digests': approved}
            with patch('tools.verify_release.inspect_center'), patch('tools.verify_release.inspect_components') as split:
                inspect_release(self.root, version, **options)
                split.assert_called_once()
                self.assertNotIn('linux_dir', split.call_args.kwargs)
                self.assertNotIn('windows_dir', split.call_args.kwargs)
            paired = inspect_candidate(self.root, version, 'community', release_file(center), **options)
            self.assertEqual(set(paired['linux']), {'complete'})
            self.assertEqual(set(paired['windows']), {'complete'})
            self.assertEqual({item['name'] for kind, item in paired['assets'].items() if '-web-' in kind}, set(web_files))
            with self.assertRaisesRegex(ValueError, 'verified predecessor receipt: windows'):
                inspect_release(self.root, version, **dict(options, web_predecessors={'linux': receipts['linux']}))
            self.write_checksums('SHA256SUMS.txt', [*self.artifacts, center.name, *web_files[:-1]])
            with self.assertRaisesRegex(ValueError, 'release checksum file set mismatch'):
                inspect_release(self.root, version, **options)
            metadata.write_bytes(metadata.read_bytes() + b'\n')
            self.write_checksums('SHA256SUMS.txt', [*self.artifacts, center.name, *web_files])
            with self.assertRaisesRegex(ValueError, 'differs from its verified predecessor receipt'):
                inspect_release(self.root, version, **options)

    def test_aliases_must_match_and_installer_receipt_is_bound_to_exact_file(self):
        self.fixture()
        (self.root / 'decklab_latest_amd64.deb').write_bytes(b'different deb')
        self.write_checksums('SHA256SUMS.txt', self.artifacts)
        with self.assertRaisesRegex(ValueError, 'alias differs'):
            inspect_release(self.root, '1.19.0')
        shutil.copyfile(self.root / self.deb, self.root / 'decklab_latest_amd64.deb')
        receipt = json.loads((self.root / self.receipt).read_text())
        receipt['sha256'] = '1' * 64
        (self.root / self.receipt).write_text(json.dumps(receipt))
        self.write_checksums('SHA256SUMS.txt', self.artifacts)
        with self.assertRaisesRegex(ValueError, 'does not match the exact installer'):
            inspect_release(self.root, '1.19.0')

    def test_versions_can_publish_one_installer_per_platform(self):
        self.fixture()
        for alias in self.aliases:
            (self.root / alias).unlink()
        self.write_checksums('SHA256SUMS.txt', [self.deb, self.setup, self.receipt])
        with patch('tools.verify_release.inspect_linux_packages'):
            inspect_release(self.root, '1.19.0')

    def test_component_release_downloads_reference_the_station_installers(self):
        self.fixture()
        station_aliases = {
            'decklab-station_latest_amd64.deb': 'decklab-station_1.19.0_amd64.deb',
            'decklab-station-windows-x64-setup.exe': 'decklab-1.19.0-station-windows-x64-setup.exe',
        }
        extras = ['decklab-desktop_1.19.0_amd64.deb', 'decklab-1.19.0-desktop-windows-amd64.zip',
                  'windows-station-install-verification.json']
        for name in [*station_aliases.values(), *extras]:
            (self.root / name).write_bytes(b'MZ lightweight fixture')
        for alias, canonical in station_aliases.items():
            shutil.copyfile(self.root / canonical, self.root / alias)
        artifacts = [*self.artifacts, *station_aliases, *station_aliases.values(), *extras]
        self.write_checksums('SHA256SUMS.txt', artifacts)
        with patch('tools.verify_release.inspect_components'), patch('tools.verify_release.inspect_linux_packages'):
            inspect_release(self.root, '1.19.0', require_components=True)

        web_assets = ['decklab-web-assets_1.19.0_amd64.zip', 'decklab-web-assets_1.19.0_amd64.json',
                      'decklab-1.19.0-web-windows-amd64.zip', 'decklab-1.19.0-web-windows-amd64.json']
        for name in web_assets:
            (self.root / name).write_bytes(b'web fixture')
        with patch('tools.verify_release.inspect_components') as components, patch('tools.verify_release.inspect_linux_packages'):
            for missing in web_assets:
                with self.subTest(missing=missing):
                    self.write_checksums('SHA256SUMS.txt', [*artifacts, *(name for name in web_assets if name != missing)])
                    with self.assertRaisesRegex(ValueError, 'checksum file set mismatch'):
                        inspect_release(self.root, '1.19.0', require_web_components=True)
            self.write_checksums('SHA256SUMS.txt', [*artifacts, *web_assets])
            inspect_release(self.root, '1.19.0', require_web_components=True)
            self.assertTrue(components.call_args.kwargs['require_web_components'])
        for name in web_assets:
            (self.root / name).unlink()

        for alias, full in zip(station_aliases, (self.deb, self.setup)):
            with self.subTest(alias=alias):
                shutil.copyfile(self.root / full, self.root / alias)
                self.write_checksums('SHA256SUMS.txt', artifacts)
                with self.assertRaisesRegex(ValueError, 'stable download alias differs'):
                    inspect_release(self.root, '1.19.0', require_components=True)
                shutil.copyfile(self.root / station_aliases[alias], self.root / alias)

        missing = next(iter(station_aliases))
        (self.root / missing).unlink()
        self.write_checksums('SHA256SUMS.txt', [name for name in artifacts if name != missing])
        with self.assertRaisesRegex(ValueError, 'release checksum file set mismatch'):
            inspect_release(self.root, '1.19.0', require_components=True)

    def test_modbus_release_checksums_require_both_standalone_packages(self):
        self.fixture()
        names = ('decklab-modbus-driver-1.19.0-linux-amd64.tar.gz',
                 'decklab-modbus-driver-1.19.0-windows-amd64.zip')
        with self.assertRaisesRegex(ValueError, 'release checksum file set mismatch'):
            inspect_release(self.root, '1.19.0', require_modbus_driver=True)
        for name in names:
            (self.root / name).write_bytes(name.encode())
        self.write_checksums('SHA256SUMS.txt', [*self.artifacts, *names])
        with (patch('tools.verify_release.inspect_linux_packages'),
              patch('tools.verify_release.verify_driver_archive') as verify):
            inspect_release(self.root, '1.19.0', require_modbus_driver=True)
        self.assertEqual([item.args for item in verify.call_args_list],
                         [(self.root / names[0], 'linux-amd64'), (self.root / names[1], 'windows-amd64')])
        (self.root / names[1]).unlink()
        self.write_checksums('SHA256SUMS.txt', [*self.artifacts, names[0]])
        with self.assertRaisesRegex(ValueError, 'release checksum file set mismatch'):
            inspect_release(self.root, '1.19.0')

    def test_esphome_release_checksums_require_both_standalone_packages(self):
        self.fixture()
        names = ('decklab-esphome-board-driver-1.19.0-linux-amd64.tar.gz',
                 'decklab-esphome-board-driver-1.19.0-windows-amd64.zip')
        with self.assertRaisesRegex(ValueError, 'release checksum file set mismatch'):
            inspect_release(self.root, '1.19.0', require_esphome_board_driver=True)
        for name in names:
            (self.root / name).write_bytes(name.encode())
        self.write_checksums('SHA256SUMS.txt', [*self.artifacts, *names])
        with (patch('tools.verify_release.inspect_linux_packages'),
              patch('tools.verify_release.verify_driver_archive') as verify):
            inspect_release(self.root, '1.19.0', require_esphome_board_driver=True)
        self.assertEqual([item.args for item in verify.call_args_list],
                         [(self.root / names[0], 'linux-amd64'), (self.root / names[1], 'windows-amd64')])
        self.assertEqual([item.kwargs['driver'].id for item in verify.call_args_list], ['esphome-board'] * 2)

    def test_markdown_hashes_required_on_new_windows_receipts(self):
        path = self.root / 'report.json'
        old = {'schema': 1, 'version': '1.19.110', 'sha256': 'a' * 64, 'edition': 'community',
               'bundle_files': 3, 'distribution_notice_sets': 1}
        path.write_text(json.dumps(old))
        check_windows_receipt(path, old['version'], old['sha256'], 'community')
        for hashes in ({}, dict(markdown_receipt(VENDOR), markdown_notices_sha256='0' * 64)):
            path.write_text(json.dumps(dict(old, version='1.19.111', **hashes)))
            with self.assertRaisesRegex(ValueError, 'Markdown browser bundle and notices'):
                check_windows_receipt(path, '1.19.111', old['sha256'], 'community')

    def test_current_windows_release_requires_the_packaged_registry_receipt(self):
        self.fixture()
        path = self.root / self.receipt
        report = json.loads(path.read_text())
        self.assertEqual(check_windows_receipt(path, report['version'], report['sha256'], 'community',
                                               station_registry=True), report)
        del report['native_gateway_station_registry']
        path.write_text(json.dumps(report))
        check_windows_receipt(path, report['version'], report['sha256'], 'community')
        with self.assertRaisesRegex(ValueError, 'lacks the Go station registry build'):
            check_windows_receipt(path, report['version'], report['sha256'], 'community', station_registry=True)

    def test_windows_visual_runner_receipt_must_match_reviewed_sources(self):
        self.fixture()
        path = self.root / self.receipt
        report = json.loads(path.read_text())
        reviewed = {'Cargo.toml': 'a' * 64, 'Cargo.lock': 'b' * 64, 'src/main.rs': 'c' * 64}
        args = (path, report['version'], report['sha256'], 'community')
        with self.assertRaisesRegex(ValueError, 'matching PraisonAI'):
            check_windows_receipt(*args, visual_sources=reviewed)
        report['visual_runner'] = {'engine': 'praisonai-rust', 'sha256': 'd' * 64, 'simulated_case_passed': True,
                                   'bytes': 3000000, 'sources': {**reviewed, 'Cargo.lock': 'e' * 64}}
        path.write_text(json.dumps(report))
        with self.assertRaisesRegex(ValueError, 'matching PraisonAI'):
            check_windows_receipt(*args, visual_sources=reviewed)
        report['visual_runner']['sources'] = reviewed
        path.write_text(json.dumps(report))
        self.assertEqual(check_windows_receipt(*args, visual_sources=reviewed), report)
        report['visual_runner']['simulated_case_passed'] = False
        path.write_text(json.dumps(report))
        with self.assertRaisesRegex(ValueError, 'matching PraisonAI'):
            check_windows_receipt(*args, visual_sources=reviewed)

    def test_windows_desktop_sdk_matches_profile_receipts_and_archive(self):
        content = b'fixture installed runtime manifest'
        checksum = hashlib.sha256(content).hexdigest()
        stream = io.BytesIO()
        with zipfile.ZipFile(stream, 'w') as writer:
            writer.writestr('_internal/desktop-runtime/freerdp/runtime-manifest.json', content)
        with zipfile.ZipFile(stream) as archive:
            check_windows_sdk(archive, checksum, checksum)
            check_windows_sdk(archive, None, None)
            with self.assertRaisesRegex(ValueError, 'different desktop SDK inputs'):
                check_windows_sdk(archive, checksum, '0' * 64)
            with self.assertRaisesRegex(ValueError, 'differs from the installed receipt'):
                check_windows_sdk(archive, '0' * 64, '0' * 64)

    def test_windows_native_terminal_receipt_requires_the_verified_worker_inventory(self):
        from tools.build_terminal_worker import NOTICES, XTERM_GO_REVISION, worker_name

        path = self.root / 'report.json'
        worker = {'directory': '_internal/terminal-worker', 'manifest_sha256': 'b' * 64,
                  'xterm_go_revision': XTERM_GO_REVISION,
                  'files': {name: 'c' * 64 for name in NOTICES | {worker_name('windows-amd64')}}}
        report = {'schema': 1, 'version': '1.19.117', 'sha256': 'a' * 64, 'edition': 'community',
                  'bundle_files': 3, 'distribution_notice_sets': 1, 'terminal_engine': 'go',
                  'terminal_worker': worker, **markdown_receipt(VENDOR)}
        path.write_text(json.dumps(report))
        self.assertEqual(check_windows_receipt(path, '1.19.117', 'a' * 64, 'community'), report)
        del worker['files'][worker_name('windows-amd64')]
        path.write_text(json.dumps(report))
        with self.assertRaisesRegex(ValueError, 'native terminal worker inventory'):
            check_windows_receipt(path, '1.19.117', 'a' * 64, 'community')

    def test_strict_windows_terminal_rejects_historical_node_and_requires_bound_source(self):
        from tools.build_terminal_worker import NOTICES, XTERM_GO_REVISION, terminal_source_digests, worker_name
        path = self.root / 'windows-install-verification.json'
        report = {'schema': 1, 'version': '1.19.117', 'sha256': 'a' * 64, 'edition': 'community',
                  'bundle_files': 3, 'distribution_notice_sets': 1, **markdown_receipt(VENDOR)}
        path.write_text(json.dumps(report))
        args = (path, report['version'], report['sha256'], report['edition'])
        self.assertEqual(check_windows_receipt(*args), report)
        sources = terminal_source_digests()
        with self.assertRaisesRegex(ValueError, 'requires an installed Go'):
            check_windows_receipt(*args, terminal_sources=sources)
        executable = worker_name('windows-amd64')
        manifest = {'worker': executable, 'platform': 'windows-amd64', 'xterm_go_revision': XTERM_GO_REVISION,
                    'go_version': 'go1.25.13', 'source': sources, 'sha256': {name: 'b'*64 for name in NOTICES | {executable}}}
        original = self.root / 'source.json'
        original.write_bytes(json.dumps(manifest, indent=2).encode() + b'\r\n')
        inventory = {'directory': '_internal/terminal-worker', 'files': manifest['sha256'],
                     'manifest_sha256': hashlib.sha256(original.read_bytes()).hexdigest(), 'xterm_go_revision': XTERM_GO_REVISION}
        report.update(terminal_engine='go', terminal_worker=inventory, profile='complete', platform='windows-amd64')
        path.write_text(json.dumps(report))
        with self.assertRaisesRegex(ValueError, 'original terminal-worker'):
            check_windows_receipt(*args, terminal_sources=sources)
        self.assertEqual(check_windows_receipt(*args, terminal_sources=sources, windows_terminal_manifest=original), report)
        inventory['manifest_json'] = original.read_bytes().decode()
        path.write_text(json.dumps(report))
        self.assertEqual(check_windows_receipt(*args, terminal_sources=sources), report)
        with self.assertRaisesRegex(ValueError, 'provenance'):
            check_windows_receipt(*args, terminal_sources={**sources, 'main.go': 'f'*64})

    def test_strict_linux_package_rejects_node_dependencies_and_server_worker_but_keeps_browser(self):
        browser = self.root / 'usr/lib/decklab/vendor/terminal/xterm-headless.js'
        browser.parent.mkdir(parents=True)
        browser.write_text('browser and vendor assets are retained')
        with patch('tools.verify_release.subprocess.check_output', return_value='libc6, some-package'):
            check_linux_go_payload(self.root, ('station.deb',))
            for rel in ('usr/lib/decklab/decklab_core/terminal_worker.js', 'usr/lib/decklab/decklab_core/terminal_snapshot.js',
                        'usr/lib/decklab/runtime/node', 'usr/bin/nodejs', 'usr/lib/libnode.so.108'):
                with self.subTest(rel=rel):
                    artifact = self.root / rel
                    artifact.parent.mkdir(parents=True, exist_ok=True)
                    artifact.write_text('obsolete runtime')
                    with self.assertRaisesRegex(ValueError, 'Node terminal runtime'):
                        check_linux_go_payload(self.root, ('station.deb',))
                    artifact.unlink()
        for field in ('Pre-Depends', 'Depends'):
            def dependency(command, **kwargs):
                return 'a | nodejs:any (>= 18)' if command[-1] == field and 'addon.deb' in command else 'libc6'
            with self.subTest(field=field), patch('tools.verify_release.subprocess.check_output', side_effect=dependency), \
                    self.assertRaisesRegex(ValueError, 'depends on Node'):
                check_linux_go_payload(self.root, ('station.deb', 'addon.deb'))

    def test_strict_linux_profile_cannot_drop_go_marker_and_use_historical_compatibility(self):
        for addon, profile in ((None, 'complete'), (self.root / 'addon.deb', 'station')):
            with self.subTest(profile=profile), patch('tools.verify_release.inspect_debian_metadata'), \
                    patch('tools.verify_release.subprocess.run'), \
                    patch('tools.verify_release.inspect_complete_install', return_value={'profile': profile}), \
                    self.assertRaisesRegex(ValueError, 'requires an installed Go'):
                inspect_linux_packages(self.root / 'package.deb', '1.19.117', 'community', addon,
                                       terminal_sources={'main.go': 'f'*64})

    def test_strict_cli_propagates_source_and_optional_windows_manifest(self):
        sources = {'main.go': 'f'*64}
        common = ['verify_release.py', str(self.root), '--version', '1.19.117',
                  '--require-go-terminal', '--require-visual-runner']
        manifest = self.root / 'windows-source.json'
        with patch('tools.verify_release.terminal_source_digests', return_value=sources), patch('builtins.print'):
            with patch('sys.argv', [*common, '--windows-terminal-manifest', str(manifest),
                                    '--require-esphome-board-driver', '--require-web-components']), \
                    patch('tools.verify_release.inspect_release', return_value={'version': '1.19.117',
                          'bundle_files': 1, 'distribution_notice_sets': 1}) as release:
                main()
                self.assertEqual(release.call_args.kwargs, dict(require_esphome_board_driver=True,
                                                             require_web_components=True, terminal_sources=sources,
                                                             windows_terminal_manifest=manifest,
                                                             require_visual_runner=True))
            for extra in ([], ['--desktop-component', str(self.root / 'desktop.deb')]):
                with self.subTest(args=extra), patch('sys.argv', [*common, '--linux-package', *extra]), \
                        patch('tools.verify_release.inspect_linux_packages') as package:
                    main()
                    self.assertEqual(package.call_args.kwargs['terminal_sources'], sources)
                    self.assertTrue(package.call_args.kwargs['require_visual_runner'])

    def linux_runtime(self, architecture='amd64'):
        runtime = self.root / ('runtime-' + architecture)
        runtime.mkdir()
        header = bytearray(64)
        header[:6] = b'\x7fELF\x02\x01'
        header[18:20] = {'amd64': 62, 'arm64': 183}[architecture].to_bytes(2, 'little')
        executable = runtime / 'decklab-mcp-worker'
        executable.write_bytes(header)
        executable.chmod(0o755)
        notices = runtime / 'third-party/inventory.json'
        notices.parent.mkdir()
        library = runtime / '_internal/native-fixture.so'
        library.parent.mkdir()
        target = library.parent / 'decklab_core'
        target.mkdir()
        for name in TARGET_SCRIPTS:
            shutil.copy(ROOT / 'decklab_core' / name, target / name)
        library.write_bytes(header)
        entries = []
        for name in ('pillow-license.txt', 'vncdotool-license.txt', 'aardwolf-license.txt', 'native-license.txt'):
            data = ('fixture ' + name).encode()
            (notices.parent / name).write_bytes(data)
            entries.append({'file': name, 'sha256': hashlib.sha256(data).hexdigest()})
        notices.write_text(json.dumps({'schema': 1, 'notices': [entries[-1]],
            'distributions': [{'name': name, 'version': '1', 'licenses': [entry]}
                              for name, entry in zip(('pillow', 'vncdotool', 'aardwolf'), entries)],
            'native_providers': [{'binary': '_internal/native-fixture.so', 'kind': 'dpkg',
                'size': len(header), 'sha256': hashlib.sha256(header).hexdigest(),
                'notice': entries[-1]['file']}]}))
        manifest = {'schema': 2, 'role': 'desktop-worker', 'architecture': architecture, 'executable': executable.name,
                    'python_version': '3.12.16', 'notices': 'third-party/inventory.json',
                    'requirements_sha256': hashlib.sha256((ROOT / 'packaging/linux-mcp-requirements.lock').read_bytes()).hexdigest(),
                    'source_files': {name: hashlib.sha256((ROOT / name).read_bytes()).hexdigest()
                                     for name in SOURCES},
                    'build_platform': {'os': 'ubuntu', 'version': '22.04', 'glibc': '2.35',
                                       'machine': {'amd64': 'x86_64', 'arm64': 'aarch64'}[architecture]}, 'files': {}}
        for path in runtime.rglob('*'):
            if path.is_file():
                manifest['files'][path.relative_to(runtime).as_posix()] = {
                    'size': path.stat().st_size, 'sha256': hashlib.sha256(path.read_bytes()).hexdigest()}
        (runtime / 'runtime-manifest.json').write_text(json.dumps(manifest))
        return runtime

    def write_checksums(self, manifest, names):
        (self.root / manifest).write_text(''.join(
            hashlib.sha256((self.root / name).read_bytes()).hexdigest() + '  ' + name + '\n'
            for name in names))

    def test_native_debian_runtime_checks_file_set_hash_baseline_and_elf_architecture(self):
        runtime = self.linux_runtime()
        inspect_linux_runtime(runtime, 'amd64')
        with self.assertRaisesRegex(ValueError, 'metadata mismatch'):
            inspect_linux_runtime(runtime, 'arm64')
        executable = runtime / 'decklab-mcp-worker'
        saved = executable.read_bytes()
        executable.write_bytes(saved + b'modified')
        with self.assertRaisesRegex(ValueError, 'checksum mismatch'):
            inspect_linux_runtime(runtime, 'amd64')
        executable.write_bytes(saved)
        extra = runtime / 'unexpected'
        extra.write_text('not listed')
        with self.assertRaisesRegex(ValueError, 'file set mismatch'):
            inspect_linux_runtime(runtime, 'amd64')
        extra.unlink()
        manifest_path = runtime / 'runtime-manifest.json'
        manifest = json.loads(manifest_path.read_text())
        manifest['build_platform']['version'] = '24.04'
        manifest_path.write_text(json.dumps(manifest))
        with self.assertRaisesRegex(ValueError, '22.04 build baseline'):
            inspect_linux_runtime(runtime, 'amd64')
        manifest['build_platform']['version'] = '22.04'
        manifest['architecture'] = 'arm64'
        manifest['build_platform']['machine'] = 'aarch64'
        manifest_path.write_text(json.dumps(manifest))
        with self.assertRaisesRegex(ValueError, 'executable architecture mismatch'):
            inspect_linux_runtime(runtime, 'arm64')

    def test_release_checks_installer_receipt_and_debian_runtime(self):
        self.fixture()
        runtime = self.linux_runtime()
        def dpkg(command, **kwargs):
            if command[1] == '--field':
                return SimpleNamespace(stdout='Package: decklab\nVersion: 1.19.0\nArchitecture: amd64\nDeckLab-Edition: community\n')
            self.assertEqual(command[1], '--extract')
            code = Path(command[3]) / 'usr/lib/decklab'
            shutil.copytree(runtime, code / 'mcp-runtime')
            from test_native_gateway import package_gateway_fixture
            package_gateway_fixture('linux-amd64', code / 'decklab-mcp-gateway',
                                    Path(command[3]) / 'usr/share/doc/decklab/mcp-gateway')
            (code / 'release-edition.txt').write_text('community\n')
            (code / 'decklab_core').mkdir()
            for name in TARGET_SCRIPTS:
                shutil.copyfile(ROOT / 'decklab_core' / name, code / 'decklab_core' / name)
            for name in SOURCES:
                if name.startswith('decklab_core/'):
                    shutil.copyfile(ROOT / name, code / name)
            return SimpleNamespace(returncode=0)
        with patch('tools.verify_release.subprocess.run', side_effect=dpkg), \
             patch('tools.verify_release.inspect_complete_install', return_value={'profile': 'complete'}), \
             patch('tools.verify_release.inspect_desktop_runtime'), \
             patch('tools.verify_release.inspect_platform_tools') as platform_tools:
            with self.assertRaisesRegex(ValueError, 'Native gateway build mode differs from inventory'):
                inspect_release(self.root, '1.19.0')
            platform_tools.reset_mock()
            with patch('tools.verify_release.verify_gateway', return_value={}):
                result = inspect_release(self.root, '1.19.0')
        platform_tools.assert_called_once()
        self.assertEqual(result['debian_architectures'], ['amd64'])
        self.assertEqual(result['bundle_files'], 26)
        with patch('tools.verify_release.inspect_complete_install', return_value={'profile': 'complete'}), \
             patch('tools.verify_release.inspect_desktop_runtime'), \
             patch('tools.verify_release.verify_gateway', return_value={}), \
             patch('tools.verify_release.inspect_platform_tools'):
            for name in TARGET_SCRIPTS:
                for relative in ('decklab_core', 'mcp-runtime/_internal/decklab_core'):
                    for change in ('missing', 'stale'):
                        def broken_package(command, **kwargs):
                            result = dpkg(command, **kwargs)
                            if command[1] == '--extract':
                                code = Path(command[3]) / 'usr/lib/decklab'
                                script = code / relative / name
                                if change == 'missing':
                                    script.unlink()
                                else:
                                    script.write_bytes(b'# old script\n')
                                if relative.startswith('mcp-runtime/'):
                                    manifest_path = code / 'mcp-runtime/runtime-manifest.json'
                                    manifest = json.loads(manifest_path.read_text())
                                    key = script.relative_to(manifest_path.parent).as_posix()
                                    if change == 'missing':
                                        del manifest['files'][key]
                                    else:
                                        data = script.read_bytes()
                                        manifest['files'][key] = {
                                            'size': len(data), 'sha256': hashlib.sha256(data).hexdigest()}
                                    manifest_path.write_text(json.dumps(manifest))
                            return result

                        with self.subTest(name=name, location=relative, change=change), \
                             patch('tools.verify_release.subprocess.run', side_effect=broken_package), \
                             self.assertRaisesRegex(ValueError, name):
                            inspect_release(self.root, '1.19.0')

    def test_desktop_package_rejects_reintroduced_python_mcp_dependency(self):
        runtime = self.linux_runtime()
        notices = runtime / 'third-party/inventory.json'
        inventory = json.loads(notices.read_text())
        inventory['distributions'][0]['name'] = 'mcp'
        notices.write_text(json.dumps(inventory))
        manifest_path = runtime / 'runtime-manifest.json'
        manifest = json.loads(manifest_path.read_text())
        manifest['files']['third-party/inventory.json'] = {
            'sha256': hashlib.sha256(notices.read_bytes()).hexdigest(), 'size': notices.stat().st_size}
        manifest_path.write_text(json.dumps(manifest))
        with self.assertRaisesRegex(ValueError, 'license inventory'):
            inspect_linux_runtime(runtime, 'amd64')

    def test_native_debian_notices_and_library_provenance_are_independently_checked(self):
        runtime = self.linux_runtime()
        manifest_path = runtime / 'runtime-manifest.json'
        manifest = json.loads(manifest_path.read_text())
        notices = runtime / 'third-party/inventory.json'
        inventory = json.loads(notices.read_text())
        inventory['native_providers'][0]['sha256'] = '0' * 64
        notices.write_text(json.dumps(inventory))
        manifest['files']['third-party/inventory.json'] = {
            'sha256': hashlib.sha256(notices.read_bytes()).hexdigest(), 'size': notices.stat().st_size}
        manifest_path.write_text(json.dumps(manifest))
        with self.assertRaisesRegex(ValueError, 'native provider checksum mismatch'):
            inspect_linux_runtime(runtime, 'amd64')

    def test_native_debian_rejects_wrong_architecture_in_a_shared_library(self):
        runtime = self.linux_runtime()
        library = runtime / '_internal/native-fixture.so'
        data = bytearray(library.read_bytes())
        data[18:20] = (183).to_bytes(2, 'little')
        library.write_bytes(data)
        manifest_path = runtime / 'runtime-manifest.json'
        manifest = json.loads(manifest_path.read_text())
        manifest['files']['_internal/native-fixture.so'] = {
            'sha256': hashlib.sha256(data).hexdigest(), 'size': len(data)}
        manifest_path.write_text(json.dumps(manifest))
        with self.assertRaisesRegex(ValueError, 'native library architecture mismatch'):
            inspect_linux_runtime(runtime, 'amd64')
