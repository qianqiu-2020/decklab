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
from types import SimpleNamespace
from unittest.mock import patch
from urllib.request import Request, urlopen
import zipfile

from tools.verify_release import check_windows_receipt, checksums, inspect_edition, inspect_linux_packages, inspect_release, ROOT
from tools.build_third_party_notices import markdown_receipt, VENDOR
from test_native_release import windows_report
from tools.verify_release import (check_linux_go_payload, check_windows_sdk, frontend_component_files, main,
                                  verify_frontend_components)


class ReleaseVerificationTests(unittest.TestCase):
    def test_center_matches_a_second_build_of_the_tagged_commit(self):
        from tools.release_inputs.version import __version__
        from tools.verify_release import center_archive_name, inspect_center, release_file

        commit = 'a' * 40
        with tempfile.TemporaryDirectory() as folder, patch('tools.verify_release.build_center') as build:
            archive = Path(folder) / center_archive_name(__version__)
            receipt = Path(folder) / 'check.json'
            archive.write_bytes(b'center')
            expected = release_file(archive)
            receipt.write_text(json.dumps({'commit': commit, 'archive': expected}))
            self.assertEqual(inspect_center(archive, __version__, receipt, commit), expected)
            for stale in ('b' * 40, None, commit[:10]):
                with self.assertRaises(ValueError):
                    inspect_center(archive, __version__, receipt, stale)
            for key in expected:
                receipt.write_text(json.dumps({'commit': commit, 'archive': dict(expected, **{key: 'wrong'})}))
                with self.assertRaises(ValueError):
                    inspect_center(archive, __version__, receipt, commit)
            receipt.write_text(json.dumps({'commit': commit, 'archive': expected}))
            archive.write_bytes(b'edited')
            with self.assertRaises(ValueError):
                inspect_center(archive, __version__, receipt, commit)
            build.assert_not_called()
            # An ordinary standalone check still rebuilds from source.
            build.side_effect = lambda output: output.write_bytes(b'center')
            with self.assertRaisesRegex(ValueError, 'reproducible'):
                inspect_center(archive, __version__)
            build.assert_called_once()

    def test_local_debian_revision_selects_only_package_feature_checks(self):
        from tools.verify_release import debian_feature_version
        from tools.release_inputs.updates import UpdateError, version_key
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
        from tools.release_inputs.version import __version__
        from tools.build_go_fleet_center import archive_name, build
        from tools.check_release_editions import public_build

        center = self.root / archive_name(__version__)
        build(center)
        commit, sources, rebuilt = public_build(ROOT, 'HEAD', center_version=__version__)
        self.assertEqual(commit, subprocess.check_output(['git', 'rev-parse', 'HEAD'], cwd=ROOT, text=True).strip())
        self.assertIn('static/app.js', sources)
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

    def test_local_linux_build_compiles_once_but_checks_each_profile(self):
        from tools import build_local_release as local

        for profile, flags, count in (('complete', [], 1), ('station', ['--separate-desktop'], 2),
                                      ('both', ['--both-profiles'], 3)):
            args = SimpleNamespace(terminal_worker='terminal', release_compression=True,
                                   edition='internal', profile=profile)
            with (self.subTest(profile=profile), patch.object(local.shutil, 'which', return_value='tool'),
                  patch.object(local.subprocess, 'run'), patch.object(local, 'run') as run):
                run.return_value.stdout = 'amd64\n'
                packages = local.build_linux(args, [], '1.2.3')
                self.assertEqual(len(packages), count)
                _, build, *checks = [call.args for call in run.call_args_list]
                self.assertEqual(build[1:], ('tools/build_deb.py', '--terminal-worker', 'terminal', *flags))
                self.assertEqual(len(checks), 2 if profile == 'both' else 1)
                for command in checks:
                    self.assertEqual(command[1], 'tools/verify_release.py')
                    self.assertIn('--require-internal-flash', command)
                for package in packages:
                    self.assertEqual(sum(str(package) in command for command in checks), 1)

    def test_local_windows_build_retains_only_verified_installer_receipt(self):
        from tools import build_local_release
        from tools.build_visual_runner import source_digests

        installer = self.root / 'candidate.exe'
        installer.write_bytes(b'exact installer')
        digest = hashlib.sha256(installer.read_bytes()).hexdigest()
        receipt = windows_report()
        version = receipt['version']
        receipt.update(edition='internal', sha256=digest, profile='station', installer_bytes=installer.stat().st_size,
                       visual_runner={'engine': 'praisonai-rust', 'sha256': 'd' * 64, 'simulated_case_passed': True,
                                      'bytes': 3000000, 'sources': source_digests()})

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
        (stage / 'DEBIAN').chmod(0o755)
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

    def write_checksums(self, manifest, names):
        (self.root / manifest).write_text(''.join(
            hashlib.sha256((self.root / name).read_bytes()).hexdigest() + '  ' + name + '\n'
            for name in names))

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
        receipt = dict(windows_report(), version='1.19.0', sha256=digest)
        (self.root / self.receipt).write_text(json.dumps(receipt))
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

    def test_dmg_only_downloads_and_separate_ci_receipt_remain_verified(self):
        self.fixture()
        private = self.root / 'evidence'
        private.mkdir()
        receipt = (self.root / self.receipt).rename(private / self.receipt)
        image = self.root / 'decklab-1.19.0-macos-arm64.dmg'
        image.write_bytes(b'Mac DMG')
        names = [name for name in self.artifacts if name != self.receipt] + [image.name]
        self.write_checksums('SHA256SUMS.txt', names)
        with (patch('tools.verify_release.inspect_linux_packages'), patch('tools.macos_payload.check_archive') as payload,
              patch('tools.check_macos_dmg.check_dmg') as checked):
            inspect_release(self.root, '1.19.0', windows_receipt=receipt)
            checked.assert_called_once()
            self.assertTrue(checked.call_args.kwargs['extract_archive'])
            self.assertEqual(checked.call_args.args[0], image)
            payload.assert_called_once_with(checked.call_args.args[1], None, community=True)
            self.assertFalse(checked.call_args.args[1].parent.exists())
            with self.assertRaisesRegex(ValueError, 'checksum file set mismatch'):
                inspect_release(self.root, '1.19.0')
            changed = json.loads(receipt.read_text())
            changed['sha256'] = 'c' * 64
            receipt.write_text(json.dumps(changed))
            with self.assertRaisesRegex(ValueError, 'does not match the exact installer'):
                inspect_release(self.root, '1.19.0', windows_receipt=receipt)
            (self.root / 'decklab-1.19.0-macos-arm64-complete.zip').write_bytes(b'zip')
            with self.assertRaisesRegex(ValueError, 'only the Mac DMG'):
                inspect_release(self.root, '1.19.0', windows_receipt=receipt)

    def test_new_release_needs_the_private_windows_receipt_even_if_a_public_file_exists(self):
        self.fixture()
        with self.assertRaisesRegex(ValueError, '--windows-receipt'):
            inspect_release(self.root, '1.19.217')

    def test_legacy_draft_mac_image_needs_its_own_zip_and_both_checksums(self):
        self.fixture()
        archive = self.root / 'decklab-1.19.0-macos-arm64-complete.zip'
        image = archive.with_suffix('.dmg')
        image.write_bytes(b'image')
        with self.assertRaisesRegex(ValueError, 'corresponding ZIP'):
            inspect_release(self.root, '1.19.0')
        archive.write_bytes(b'zip')
        digest = hashlib.sha256(b'zip').hexdigest()
        with (patch('tools.verify_release.inspect_linux_packages'),
              patch('tools.macos_payload.check_archive', return_value=({'sha256': digest}, None)),
              patch('tools.check_macos_dmg.check_dmg') as checker):
            self.write_checksums('SHA256SUMS.txt', [*self.artifacts, archive.name, image.name])
            inspect_release(self.root, '1.19.0')
            checker.assert_called_once_with(image, archive, 'community', archive_sha256=digest, legacy_name=True)
            self.write_checksums('SHA256SUMS.txt', [*self.artifacts, archive.name])
            with self.assertRaisesRegex(ValueError, 'checksum file set mismatch'):
                inspect_release(self.root, '1.19.0')
            checker.side_effect = ValueError('wrong edition')
            with self.assertRaisesRegex(ValueError, 'wrong edition'):
                inspect_release(self.root, '1.19.0')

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
        report = windows_report()
        fields = markdown_receipt(VENDOR)
        for hashes in ({}, dict(fields, markdown_notices_sha256='0' * 64)):
            body = {key: value for key, value in report.items() if key not in fields}
            path.write_text(json.dumps({**body, **hashes}))
            with self.assertRaisesRegex(ValueError, 'Markdown browser bundle and notices'):
                check_windows_receipt(path, report['version'], report['sha256'], 'community')

    def test_current_windows_release_requires_the_packaged_registry_receipt(self):
        self.fixture()
        path = self.root / self.receipt
        report = json.loads(path.read_text())
        self.assertEqual(check_windows_receipt(path, report['version'], report['sha256'], 'community',
                                               station_registry=True), report)
        del report['native_gateway_station_registry']
        path.write_text(json.dumps(report))
        with self.assertRaisesRegex(ValueError, 'native station inputs'):
            check_windows_receipt(path, report['version'], report['sha256'], 'community')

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
            from tools.windows_desktop_component import WORKER
            from tools.package_desktop_runtime import MANIFEST, RESOURCE_PATH
            writer.writestr(f'{WORKER}/{RESOURCE_PATH}/{MANIFEST}', content)
        with zipfile.ZipFile(stream) as archive:
            check_windows_sdk(archive, checksum, checksum)
            with self.assertRaisesRegex(ValueError, 'differs from the installed receipt'):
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
        report = dict(windows_report(), version='1.19.117', terminal_worker=worker)
        path.write_text(json.dumps(report))
        self.assertEqual(check_windows_receipt(path, '1.19.117', 'a' * 64, 'community'), report)
        del worker['files'][worker_name('windows-amd64')]
        path.write_text(json.dumps(report))
        with self.assertRaisesRegex(ValueError, 'native terminal worker inventory'):
            check_windows_receipt(path, '1.19.117', 'a' * 64, 'community')

    def test_strict_windows_terminal_rejects_historical_node_and_requires_bound_source(self):
        from tools.build_terminal_worker import NOTICES, XTERM_GO_REVISION, terminal_source_digests, worker_name
        path = self.root / 'windows-install-verification.json'
        report = dict(windows_report(), terminal_engine='node')
        path.write_text(json.dumps(report))
        args = (path, report['version'], report['sha256'], report['edition'])
        sources = terminal_source_digests()
        for expected in (None, sources):
            with self.assertRaisesRegex(ValueError, 'native station inputs'):
                check_windows_receipt(*args, terminal_sources=expected)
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
            for rel in ('usr/lib/decklab/terminal_worker.js', 'usr/lib/decklab/terminal_snapshot.js',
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
                    patch('tools.verify_release.inspect_edition', return_value='community'), \
                    self.assertRaisesRegex(ValueError, 'native station resources'):
                inspect_linux_packages(self.root / 'package.deb', '1.19.117', 'community', addon,
                                       terminal_sources={'main.go': 'f'*64})

    def test_strict_cli_propagates_source_and_optional_windows_manifest(self):
        sources = {'main.go': 'f'*64}
        common = ['verify_release.py', str(self.root), '--version', '1.19.117',
                  '--require-go-terminal', '--require-visual-runner']
        manifest = self.root / 'windows-source.json'
        with patch('tools.verify_release.terminal_source_digests', return_value=sources), patch('builtins.print'):
            with patch('sys.argv', [*common, '--windows-terminal-manifest', str(manifest),
                                    '--require-esphome-board-driver']), \
                    patch('tools.verify_release.inspect_release', return_value={'version': '1.19.117',
                          'bundle_files': 1, 'web_runtime': 'go-v1'}) as release:
                main()
                self.assertEqual(release.call_args.kwargs, dict(require_esphome_board_driver=True,
                                                             terminal_sources=sources,
                                                             windows_receipt=None,
                                                             windows_terminal_manifest=manifest,
                                                             require_visual_runner=True, release_commit=None))
            with patch('sys.argv', [*common, '--release-commit', 'f' * 40, '--windows-receipt', 'installed.json']), \
                    patch('tools.verify_release.inspect_release', return_value={'version': '1.19.117',
                          'bundle_files': 1, 'web_runtime': 'go-v1'}) as release:
                main()
                self.assertEqual(release.call_args.kwargs['release_commit'], 'f' * 40)
            for extra in ([], ['--desktop-component', str(self.root / 'desktop.deb')]):
                with self.subTest(args=extra), patch('sys.argv', [*common, '--linux-package', *extra]), \
                        patch('tools.verify_release.inspect_linux_packages') as package:
                    main()
                    self.assertEqual(package.call_args.kwargs['terminal_sources'], sources)
                    self.assertTrue(package.call_args.kwargs['require_visual_runner'])

    def test_release_checks_installer_receipt_and_native_debian_payload(self):
        from tools.contract_snapshot import catalog_bytes, tool_catalog
        from tools.native_station_assets import SCRIPTS
        from tools.verify_release import image_inputs

        self.fixture()
        install = {'profile': 'complete', 'version': '1.19.0', 'registry_owner_default': 'go',
                   'terminal_engine': 'go', 'web_runtime_mcp': True, 'web_runtime': 'go-v1',
                   'hermes_image': image_inputs(ROOT)[0]}
        obsolete = None

        def dpkg(command, **kwargs):
            dest = Path(command[3])
            if command[1] == '--control':
                (dest / 'control').write_text('Depends: libc6\n')
            else:
                self.assertEqual(command[1], '--extract')
                code = dest / 'usr/lib/decklab'
                code.mkdir(parents=True)
                (code / 'release-edition.txt').write_text('community\n')
                (code / 'mcp-catalog.json').write_bytes(catalog_bytes(tool_catalog()))
                for name in SCRIPTS:
                    (code / name).parent.mkdir(exist_ok=True, parents=True)
                    (code / name).write_bytes((ROOT / name).read_bytes().replace(b'\r\n', b'\n'))
                if obsolete:
                    (code / obsolete).write_bytes(b'obsolete')

        with (patch('tools.verify_release.inspect_debian_metadata'),
              patch('tools.verify_release.subprocess.run', side_effect=dpkg),
              patch('tools.verify_release.inspect_complete_install', return_value=install),
              patch('tools.verify_release.verify_installed_markdown'),
              patch('tools.verify_release.verify_linux_browser_access') as browser_access,
              patch('tools.verify_release.verify_frontend_components'),
              patch('tools.verify_release.check_linux_go_payload'),
              patch('tools.verify_release.verify_worker') as terminal,
              patch('tools.verify_release.verify_gateway', return_value={}) as gateway,
              patch('tools.verify_release.verify_desktop_worker') as desktop,
              patch('tools.verify_release.inspect_platform_tools') as usb):
            result = inspect_release(self.root, '1.19.0')
            self.assertEqual(result['debian_architectures'], ['amd64'])
            browser_access.assert_called_once()
            self.assertTrue(gateway.call_args.kwargs['station_registry'])
            self.assertEqual(desktop.call_args.args[0].name, 'desktop-worker')
            terminal.assert_called_once()
            usb.assert_called_once()
            for obsolete in ('decklabctl.py', 'serialctl.py', 'client-downloads.json'):
                with self.subTest(name=obsolete), self.assertRaisesRegex(ValueError, 'Retired Python client'):
                    inspect_release(self.root, '1.19.0')
            for obsolete in ('mcp-runtime', 'obsolete.py'):
                with self.subTest(name=obsolete), self.assertRaisesRegex(ValueError, 'native station|Python dependency'):
                    inspect_release(self.root, '1.19.0')
