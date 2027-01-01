import hashlib
from contextlib import redirect_stderr
from io import StringIO
import json
from pathlib import Path
import subprocess
import unittest
from tempfile import TemporaryDirectory
from unittest.mock import patch

from tools.release_inputs.updates import ESPHOME_BOARD_COMPONENTS, MODBUS_COMPONENTS, component_name
from tools.build_modbus_driver import ESPHOME
from tools.native_station_assets import BROWSER, SCRIPTS, STATION_RESOURCES
from tools.build_native_gateway import gateway_source_inputs
from tools.build_terminal_worker import NOTICES, XTERM_GO_REVISION, check_windows_worker_source, worker_name
from tools.check_release_editions import (XTERM_GO_LICENSE, check_windows_profiles, checkout_crlf_hash, community_windows_checkout,
                                         compare, inspect_paired_windows_offline, inspect_shared_driver, inspect_shared_modbus,
                                         inspect_shared_ubuntu_offline, main,
                                         public_native_gateway, public_sources, public_terminal_sources,
                                         public_windows_rows, terminal_rows, windows_build_digests, xterm_go_license_checkout)
from tools.ubuntu_offline import OFFLINE_ASSETS, offline_names
from tools.verify_release import (browser_source_digest, browser_source_files, release_file, shipped_station_sources,
                                  source_digest)
from tools.windows_offline import offline_names as windows_offline_names


class ReleaseEditionTests(unittest.TestCase):
    def test_macos_gui_sources_are_read_from_the_selected_commit(self):
        from tools.build_macos_dmg import SOURCE_FILES, source_digest
        from tools.check_release_editions import public_macos_dmg_sources

        with TemporaryDirectory() as tmp:
            root = Path(tmp)
            for path in SOURCE_FILES:
                (root / path).parent.mkdir(parents=True, exist_ok=True)
                (root / path).write_text('original')
            frozen = source_digest(root)
            git = ['git', '-C', tmp]
            subprocess.run([*git, 'init', '-q'], check=True)
            subprocess.run([*git, 'add', '.'], check=True)
            subprocess.run([*git, '-c', 'user.name=Fixture', '-c', 'user.email=fixture@example.test',
                            'commit', '-qm', 'fixture'], check=True)
            (root / SOURCE_FILES[-1]).write_text('changed')
            self.assertNotEqual(source_digest(root), frozen)
            self.assertEqual(public_macos_dmg_sources(root, 'HEAD'), frozen)

    def test_macos_pair_binds_each_dmg_to_its_archive_and_both_to_the_same_menu(self):
        from tools.check_release_editions import check_macos_pair
        from tools.check_macos_dmg import dmg_name
        from tools.macos_payload import archive_name

        version = '1.2.3'
        editions = ('community', 'internal')
        roots = {role: Path(role) for role in editions}
        archives = {role: {'name': archive_name(version), 'size': 3, 'sha256': value * 64}
                    for role, value in zip(editions, 'ab')}
        images = {role: {'name': dmg_name(version), 'size': 4, 'sha256': value * 64}
                  for role, value in zip(editions, 'cd')}
        menus = dict.fromkeys(editions, 'e' * 64)
        gui = 'f' * 64

        extracted = []

        def check(path, archive, role, *, source_sha256, extract_archive):
            self.assertEqual(path, roots[role] / images[role]['name'])
            self.assertEqual(archive.name, archives[role]['name'])
            self.assertNotEqual(archive.parent, roots[role])
            self.assertTrue(extract_archive)
            self.assertEqual(source_sha256, gui)
            archive.write_bytes(b'zip')
            extracted.append(archive)
            return images[role], menus[role]

        def inspect(source=gui):
            report = {'assets': {'community': {}, 'internal': {}}}
            check_macos_pair(report, roots, version, Path('config'), {}, dmg_source=source)
            return report

        with (patch('tools.macos_payload.inspect_pair', return_value=(archives, '1' * 64)),
              patch('tools.check_macos_dmg.check_dmg', side_effect=check) as checker):
            with self.assertRaisesRegex(ValueError, 'source identity'):
                inspect(None)
            checker.assert_not_called()
            report = inspect()
            self.assertEqual(report['assets'], {role: {'darwin': images[role]} for role in editions})
            self.assertNotIn('macos_internal', report)
            self.assertEqual(report['macos']['dmg_source_sha256'], gui)
            self.assertEqual(report['macos']['payload_sha256'], {k: v['sha256'] for k, v in archives.items()})
            self.assertFalse(any(p.exists() for p in extracted))
            with patch.dict(menus, internal='2' * 64), self.assertRaisesRegex(ValueError, 'menu bar'):
                inspect()
            with patch.dict(images, internal=images['community']), self.assertRaisesRegex(ValueError, 'own edition'):
                inspect()

    def reference(self):
        return {'index.html': '0' * 64, 'static/app.js': '1' * 64,
                **dict.fromkeys(STATION_RESOURCES, '3' * 64)}

    def candidates(self):
        reference = self.reference()
        station = public_windows_rows(reference)
        candidates = {}
        for edition in ('community', 'internal'):
            linux, windows, rows, native = {}, {}, {}, {}
            for profile in ('station', 'complete'):
                linux[profile] = dict(reference)
                native[profile] = 'a' * 64
                rows[profile] = {'station': dict(station), 'browser': browser_source_files(reference)}
                windows[profile] = {'station': source_digest(station), 'native-gateway': native[profile],
                                    'browser': browser_source_digest(reference)}
            candidates[edition] = {'linux': linux, 'windows': windows, 'assets': {}, 'native': native,
                                   'windows_rows': rows}
        return candidates

    def report(self, editions, public_native='a' * 64):
        return compare('1.2.3', editions, 'c' * 40, self.reference(), public_native)

    def test_all_four_profiles_share_sources(self):
        self.assertTrue(self.report(self.candidates())['application_matches'])

    def test_windows_jobs_must_supply_matching_installers_inputs_and_upgrade(self):
        from test_native_release import windows_report
        from tools.release_inputs.updates import package_name
        from tools.verify_release import STATION_RECEIPT, WINDOWS_DESKTOP_SDK
        from tools.windows_offline import RECEIPT

        version = '1.19.190'
        base = windows_report()
        browser = {'index.html': '1' * 64, 'static/app.js': '2' * 64}
        reference = {**base['station_resources'], **browser}
        terminal = {'main.go': 'a' * 64}
        manifest = json.dumps(self.worker('windows-amd64', terminal))
        base['terminal_worker'].update(manifest_json=manifest, manifest_sha256=hashlib.sha256(manifest.encode()).hexdigest(),
                                       files=json.loads(manifest)['sha256'])
        runner = {'engine': 'praisonai-rust', 'bytes': 50, 'simulated_case_passed': True,
                  'sha256': 'c' * 64, 'sources': {'Cargo.lock': 'd' * 64}}
        base.update(version=version, browser_source_files=browser, browser_sources_sha256=source_digest(browser),
                    visual_runner=runner)
        upgrade = dict(version=version, python_inventory=base['python_inventory'], https_same_port_before_and_after=True,
                       saved_tls_configuration_retained=True, verified_direct_and_proxy=True, https_restart_with_launch_bind=True)
        with (TemporaryDirectory() as tmp,
              patch('tools.check_release_editions.public_sources', return_value=('c' * 40, reference)),
              patch('tools.check_release_editions.public_native_gateway', return_value=base['native_gateway_sources_sha256']),
              patch('tools.check_release_editions.public_terminal_sources', return_value=terminal),
              patch('tools.check_release_editions.public_visual_runner', return_value=runner['sources'])):
            root = Path(tmp)
            desktop = root / component_name('windows-desktop', version)
            desktop.write_bytes(b'desktop')

            def installer(name):
                (root / name).write_bytes(b'MZ' + name.encode())
                digest = release_file(root / name)['sha256']
                (root / (name + '.sha256')).write_text(digest)
                return digest

            complete = dict(base, sha256=installer(package_name('windows', version)), running_upgrade=upgrade)
            station = dict(base, profile='station', sha256=installer(component_name('windows-station', version)),
                           desktop_sha256=release_file(desktop)['sha256'])

            def check(first=complete, second=station, *, digests=None):
                (root / RECEIPT).write_text(json.dumps(first))
                (root / STATION_RECEIPT).write_text(json.dumps(second))
                check_windows_profiles(root, 'HEAD', root, version, build_digests=digests)

            check()
            with self.assertRaisesRegex(ValueError, 'running upgrade'):
                check(first=dict(complete, running_upgrade=None))
            for key in ('profile', 'sha256', 'browser_sources_sha256', 'native_gateway_sources_sha256',
                        'web_host_sha256', WINDOWS_DESKTOP_SDK, 'desktop_sha256'):
                with self.subTest(key=key), self.assertRaises(ValueError):
                    check(second={**station, key: 'complete' if key == 'profile' else '0' * 64})
            measured = {p: windows_build_digests(root, version, p) for p in ('complete', 'station')}
            (root / package_name('windows', version)).write_bytes(b'MZ changed')
            with self.assertRaisesRegex(ValueError, 'checksum'):
                check()
            for path in root.iterdir():
                if path.suffix != '.json':
                    path.unlink()
            check(digests=measured)
            for profile, field in (('complete', 'installer'), ('station', 'installer'), ('station', 'desktop')):
                with self.subTest(profile=profile, field=field), self.assertRaises(ValueError):
                    check(digests={**measured, profile: {**measured[profile], field: '1' * 64}})
            with self.assertRaisesRegex(ValueError, 'checksums'):
                check(digests={'complete': measured['complete']})

    def test_two_complete_only_editions_compare_without_debug_profiles(self):
        candidates = self.candidates()
        for candidate in candidates.values():
            candidate['linux'].pop('station')
            candidate['windows'].pop('station')
        report = self.report(candidates)
        self.assertTrue(report['application_matches'])
        self.assertEqual(set(report['source_digests']['station']),
                         {'public-commit', 'windows-community-complete', 'windows-internal-complete'})

    def worker(self, platform, sources):
        name = worker_name(platform)
        return {'worker': name, 'platform': platform, 'go_version': 'go1.25.1', 'source': sources,
                'xterm_go_revision': XTERM_GO_REVISION, 'sha256': {file: 'a' * 64 for file in NOTICES | {name}}}

    def test_pinned_terminal_worker_source_ignores_uncommitted_changes_and_normalizes_line_endings(self):
        with TemporaryDirectory() as tmp:
            root = Path(tmp)
            native = root / 'native/terminal-worker'
            native.mkdir(parents=True)
            for name in ('main.go', 'go.mod', 'xterm-go.patch', 'notes.txt'):
                (native / name).write_bytes(b'original\r\n')
            subprocess.run(['git', 'init', '-q', str(root)], check=True)
            subprocess.run(['git', '-C', str(root), 'add', '.'], check=True)
            subprocess.run(['git', '-C', str(root), '-c', 'user.name=Fixture', '-c', 'user.email=fixture@example.test',
                            'commit', '-qm', 'fixture'], check=True)
            (native / 'main.go').write_text('local edits')
            digest = hashlib.sha256(b'original\n').hexdigest()
            self.assertEqual(public_terminal_sources(root, 'HEAD'), {k: digest for k in ('main.go', 'go.mod', 'xterm-go.patch')})

    def test_pinned_visual_runner_returns_committed_fingerprints(self):
        from tools.check_release_editions import public_visual_runner, VISUAL_RUNNER_SOURCES

        with TemporaryDirectory() as tmp:
            root = Path(tmp)
            native = root / 'native/visual-runner'
            subprocess.run(['git', 'init', '-q', str(root)], check=True)
            def commit(message):
                subprocess.run(['git', 'add', '.'], cwd=root, check=True)
                subprocess.run(['git', '-c', 'user.name=Fixture', '-c', 'user.email=fixture@example.test',
                                'commit', '-qm', message], cwd=root, check=True)
            (root / 'README.md').write_text('old package')
            commit('old')
            self.assertIsNone(public_visual_runner(root, 'HEAD'))
            for name in VISUAL_RUNNER_SOURCES:
                source = native / name
                source.parent.mkdir(parents=True, exist_ok=True)
                source.write_bytes(name.encode())
            commit('new')
            (native / 'src/main.rs').write_text('local edits')
            self.assertEqual(public_visual_runner(root, 'HEAD'),
                             {name: hashlib.sha256(name.encode()).hexdigest() for name in VISUAL_RUNNER_SOURCES})

    def test_native_profiles_bind_pinned_source_and_same_platform_payloads(self):
        sources = {'main.go': '0' * 64}
        editions = self.candidates()
        for result in editions.values():
            result['terminal_workers'] = {}
            for platform in ('linux', 'windows'):
                result['terminal_workers'][platform] = {}
                for profile in ('complete', 'station'):
                    result['terminal_workers'][platform][profile] = self.worker(platform + '-amd64', sources)
                    result['assets'][platform + ('-station' if profile == 'station' else '')] = {'sha256': 'a' * 64}
        reference = self.reference()
        def verify():
            return compare('1.2.3', editions, 'c' * 40, reference, 'a' * 64, terminal_sources=sources)
        result = verify()
        self.assertTrue(result['application_matches'])
        self.assertEqual(len(result['terminal_workers']['platforms']['linux']), 4)
        manifests = editions['internal']['terminal_workers']['windows']
        manifest = manifests.pop('station')
        with self.assertRaisesRegex(ValueError, 'provenance'):
            verify()
        manifests['station'] = dict(manifest, source={'main.go': '1' * 64})
        with self.assertRaisesRegex(ValueError, 'provenance'):
            verify()
        manifests['station'] = manifest
        manifest['sha256'][worker_name('windows-amd64')] = 'f' * 64
        self.assertFalse(verify()['application_matches'])
        self.assertEqual(verify()['terminal_workers']['different_payloads'], ['windows'])

    def test_windows_receipt_binds_exact_manifest_bytes_for_new_and_archived_go_packages(self):
        sources = {'main.go': '0' * 64}
        manifest = self.worker('windows-amd64', sources)
        raw = (json.dumps(manifest, indent=2) + '\n').replace('\n', '\r\n')
        receipt = {'directory': '_internal/terminal-worker', 'manifest_sha256': hashlib.sha256(raw.encode()).hexdigest(),
                   'files': manifest['sha256'], 'xterm_go_revision': XTERM_GO_REVISION}
        with self.assertRaisesRegex(ValueError, 'original'):
            check_windows_worker_source(receipt, sources)
        with TemporaryDirectory() as tmp:
            path = Path(tmp) / 'source.json'
            path.write_bytes(raw.encode())
            self.assertEqual(check_windows_worker_source(receipt, sources, path), manifest)
            with self.assertRaisesRegex(ValueError, 'provenance'):
                check_windows_worker_source(receipt, {'main.go': 'f' * 64}, path)
        self.assertEqual(check_windows_worker_source(dict(receipt, manifest_json=raw), sources), manifest)
        with self.assertRaisesRegex(ValueError, 'differs from the installed'):
            check_windows_worker_source(dict(receipt, manifest_json=raw.replace('\r\n', '\n')), sources)
        with self.assertRaisesRegex(ValueError, 'files differ'):
            check_windows_worker_source(dict(receipt, manifest_json=raw, files={}), sources)

    def test_both_editions_must_ship_identical_verified_driver_archives(self):
        with TemporaryDirectory() as folder:
            directories = {edition: Path(folder) / edition for edition in ('community', 'internal')}
            for directory in directories.values():
                directory.mkdir()
            self.assertEqual(inspect_shared_modbus(directories, '1.2.3'), {})
            with self.assertRaises(FileNotFoundError):
                inspect_shared_modbus(directories, '1.2.3', required=True)
            for directory in directories.values():
                for role in MODBUS_COMPONENTS:
                    (directory / component_name(role, '1.2.3')).write_bytes(role.encode())
            with patch('tools.check_release_editions.verify_archive') as verify:
                assets = inspect_shared_modbus(directories, '1.2.3', required=True)
                self.assertEqual(assets['community'], assets['internal'])
                self.assertEqual(verify.call_count, 4)
                path = directories['internal'] / component_name('windows-modbus-driver', '1.2.3')
                path.write_bytes(b'different Windows driver archive')
                with self.assertRaisesRegex(ValueError, 'same independent Modbus'):
                    inspect_shared_modbus(directories, '1.2.3')
                path.unlink()
                with self.assertRaises(FileNotFoundError):
                    inspect_shared_modbus(directories, '1.2.3')

    def test_esphome_attachments_are_shared_by_both_editions(self):
        with TemporaryDirectory() as folder:
            directories = {edition: Path(folder) / edition for edition in ('community', 'internal')}
            for directory in directories.values():
                directory.mkdir()
                for role in ESPHOME_BOARD_COMPONENTS:
                    (directory / component_name(role, '1.2.3')).write_bytes(role.encode())
            with patch('tools.check_release_editions.verify_archive') as verify:
                assets = inspect_shared_driver(directories, '1.2.3', ESPHOME, required=True)
                self.assertEqual(assets['community'], assets['internal'])
                self.assertEqual(set(assets['community']), set(ESPHOME_BOARD_COMPONENTS))
                self.assertEqual([call.kwargs['driver'] for call in verify.call_args_list], [ESPHOME] * 4)
                duplicate = directories['internal'] / component_name(ESPHOME_BOARD_COMPONENTS[0], '1.2.3')
                duplicate.write_bytes(b'different binary')
                with self.assertRaisesRegex(ValueError, 'same independent ESPHome board'):
                    inspect_shared_driver(directories, '1.2.3', ESPHOME)

    def test_ubuntu_offline_check_is_opt_in_unless_ubuntu_attachments_are_present(self):
        with TemporaryDirectory() as folder:
            root = Path(folder)
            directories = {edition: root / edition for edition in ('community', 'internal')}
            for directory in directories.values():
                directory.mkdir()
            names = offline_names('1.2.3')
            (directories['community'] / names['hermes']).touch()
            self.assertEqual(inspect_shared_ubuntu_offline(directories, '1.2.3', {}), {})
            with patch('tools.ubuntu_offline.inspect_ubuntu_offline', side_effect=ValueError('missing manifest')) as verify:
                with self.assertRaisesRegex(ValueError, 'missing manifest'):
                    inspect_shared_ubuntu_offline(directories, '1.2.3', {}, required=True)
                (directories['internal'] / names['apt']).touch()
                with self.assertRaisesRegex(ValueError, 'missing manifest'):
                    inspect_shared_ubuntu_offline(directories, '1.2.3', {})
                self.assertEqual(verify.call_count, 2)

    def test_windows_offline_pair_binds_installers_and_receipts_to_each_edition(self):
        version = '1.2.3'
        names = windows_offline_names(version)
        approved = {role + '_sha256': str(i) * 64 for i, role in enumerate(('docker', 'wsl', 'hermes'))}
        with TemporaryDirectory() as folder:
            directories = {edition: Path(folder) / edition for edition in ('community', 'internal')}
            candidates = self.candidates()
            reports = {}
            for edition, directory in directories.items():
                directory.mkdir()
                manifest = directory / names['manifest']
                manifest.write_text(edition, encoding='utf-8')
                setup = {'name': names['setup'], 'size': 21, 'sha256': hashlib.sha256(edition.encode()).hexdigest()}
                receipt = dict(setup, name=names['receipt'], size=22)
                candidates[edition]['windows_complete_receipt'] = receipt
                candidates[edition]['assets']['windows'] = setup
                reports[edition] = {'files': {'setup': setup, 'receipt': receipt}}

            def inspect(directory, selected_version, edition, **pins):
                self.assertEqual((directory, selected_version, pins), (directories[edition], version, approved))
                return reports[edition]

            with patch('tools.windows_offline.inspect_windows_offline', side_effect=inspect) as verify:
                def pair():
                    return inspect_paired_windows_offline(directories, version, candidates, **approved)

                verified = pair()
                self.assertEqual(verify.call_count, 2)
                self.assertEqual(verified['internal']['manifest'], release_file(directories['internal'] / names['manifest']))
                self.assertEqual(candidates['internal']['assets'], {'windows': reports['internal']['files']['setup']})
                for role, message in (('setup', 'installer'), ('receipt', 'install receipt')):
                    with self.subTest(role=role):
                        original = reports['internal']['files'][role]
                        reports['internal']['files'][role] = reports['community']['files'][role]
                        with self.assertRaisesRegex(ValueError, message + ' differs from the verified release: internal'):
                            pair()
                        reports['internal']['files'][role] = original

    def test_windows_offline_requires_approved_digests_before_reading_candidates(self):
        arguments = ['check_release_editions.py', '--version', '1.2.3', '--public-source', 'missing',
                     '--community', 'community', '--internal', 'internal', '--require-windows-offline']
        with patch('sys.argv', arguments), redirect_stderr(StringIO()) as diagnostic, self.assertRaises(SystemExit) as error:
            main()
        self.assertEqual(error.exception.code, 2)
        self.assertIn('Windows offline verification needs approved', diagnostic.getvalue())

    def test_ubuntu_offline_verification_binds_shared_and_edition_specific_assets(self):
        names = offline_names('1.2.3')
        directories = {edition: Path(edition) for edition in ('community', 'internal')}
        candidates = self.candidates()
        inspected = {}
        for index, edition in enumerate(directories, 1):
            package_roles = ('linux-station', 'linux-desktop') + (('linux-titanx',) if edition == 'internal' else ())
            packages = {role: {'name': role + '.deb', 'size': 10, 'sha256': str(index) * 64}
                        for role in package_roles}
            candidates[edition]['assets'] = packages
            inspected[edition] = {**packages, **{role: {'name': names[key], 'size': 20,
                                                       'sha256': str(index if key in ('manifest', 'installer') else 0) * 64}
                                                  for key, role in OFFLINE_ASSETS.items()}}
        def inspect(directory, version, edition):
            self.assertEqual((directory, version), (directories[edition], '1.2.3'))
            return {'assets': inspected[edition]}

        with patch('tools.ubuntu_offline.inspect_ubuntu_offline', side_effect=inspect):
            def paired():
                return inspect_shared_ubuntu_offline(directories, '1.2.3', candidates, required=True)

            assets = paired()
            self.assertEqual(set(assets['internal']), set(OFFLINE_ASSETS.values()))
            for key in ('manifest', 'installer'):
                role = OFFLINE_ASSETS[key]
                self.assertNotEqual(assets['internal'][role], assets['community'][role])
            for key in ('apt', 'hermes'):
                role = OFFLINE_ASSETS[key]
                original = inspected['internal'][role]
                inspected['internal'][role] = dict(original, sha256='f' * 64)
                with self.assertRaisesRegex(ValueError, role):
                    paired()
                inspected['internal'][role] = original
            for role in ('linux-station', 'linux-desktop', 'linux-titanx'):
                original = inspected['internal'][role]
                inspected['internal'][role] = dict(original, sha256='f' * 64)
                with self.assertRaisesRegex(ValueError, role):
                    paired()
                inspected['internal'][role] = original

    def test_complete_ubuntu_offline_kit_binds_each_channel_to_its_full_deb(self):
        directories = {edition: Path(edition) for edition in ('community', 'internal')}
        candidates = {}
        inspected = {}
        for edition, digest in (('community', 'a' * 64), ('internal', 'b' * 64)):
            package = {'name': 'decklab_1.2.3_amd64.deb', 'size': 10, 'sha256': digest}
            candidates[edition] = {'assets': {'linux': package}}
            inspected[edition] = {'assets': {'linux': package, 'linux-offline-apt': {'sha256': 'c' * 64}}}
        with patch('tools.ubuntu_offline.inspect_ubuntu_offline',
                   side_effect=lambda directory, version, edition: inspected[edition]):
            assets = inspect_shared_ubuntu_offline(directories, '1.2.3', candidates, required=True)
            self.assertEqual(set(assets['internal']), {'linux-offline-apt'})
            inspected['internal']['assets']['linux'] = inspected['community']['assets']['linux']
            with self.assertRaisesRegex(ValueError, 'verified release: internal linux'):
                inspect_shared_ubuntu_offline(directories, '1.2.3', candidates, required=True)

    def test_missing_or_different_file_and_stale_receipt_distinguished(self):
        editions = self.candidates()
        editions['internal']['linux']['station']['static/new.js'] = '9' * 64
        editions['community']['windows']['complete']['station'] = '7' * 64
        report = self.report(editions)
        self.assertFalse(report['application_matches'])
        self.assertEqual(report['linux_application']['different_paths'], ['static/new.js'])
        self.assertCountEqual(report['missing_or_different_digests'], ['station', 'browser'])

    def test_missing_evidence_on_all_four_windows_profiles_is_not_a_match(self):
        editions = self.candidates()
        for candidate in editions.values():
            for profile in candidate['windows'].values():
                profile['station'] = None
        self.assertEqual(self.report(editions)['missing_or_different_digests'], ['station'])

    def test_public_native_gateway_requires_proof_for_both_platforms_and_editions(self):
        digest = 'f' * 64
        candidates = self.candidates()
        self.assertEqual(self.report(candidates, digest)['missing_or_different_digests'], ['native-gateway'])
        for candidate in candidates.values():
            candidate['native'] = {'complete': digest, 'station': digest}
            for profile in candidate['windows'].values():
                profile['native-gateway'] = digest
        self.assertTrue(self.report(candidates, digest)['application_matches'])
        candidates['internal']['native']['station'] = 'e' * 64
        self.assertEqual(self.report(candidates, digest)['missing_or_different_digests'], ['native-gateway'])

    def test_public_native_source_reads_the_pinned_commit_and_supports_old_archives(self):
        with TemporaryDirectory() as tmp:
            root = Path(tmp)
            for name, content in {'tools/build_native_gateway.py': 'GATEWAY_SOURCE_SCHEMA = 1\n',
                                  'native/mcp-gateway/go.mod': 'module example.test/station\n',
                                  'native/mcp-gateway/go.sum': '',
                                  'native/mcp-gateway/internal/stationadb/terminal.go': 'package stationadb\n',
                                  'packaging/visual-static-linux-amd64.json': '{}\n'}.items():
                path = root / name
                path.parent.mkdir(exist_ok=True, parents=True)
                path.write_text(content)
            git = ['git', '-C', str(root)]
            subprocess.run([*git, 'init', '--quiet'], check=True)
            subprocess.run([*git, 'add', '.'], check=True)
            commit = [*git, '-c', 'user.name=Tester', '-c', 'user.email=operator@example.test', 'commit', '-qm']
            subprocess.run([*commit, 'provenance fixture'], check=True)
            pinned = subprocess.check_output([*git, 'rev-parse', 'HEAD'], text=True).strip()
            expected = gateway_source_inputs(root)['sha256']
            recipe = root / 'tools/build_native_gateway.py'
            recipe.write_text(recipe.read_text() + 'PACKAGE_STATION_REGISTRY = True\n')
            (root / 'native/mcp-gateway/registry-slice.mod').write_text('module example.test/station\n')
            (root / 'native/mcp-gateway/registry-slice.sum').write_text('')
            subprocess.run([*git, 'add', '.'], check=True)
            subprocess.run([*commit, 'packaged registry fixture'], check=True)
            tagged = subprocess.check_output([*git, 'rev-parse', 'HEAD'], text=True).strip()
            expected_tagged = gateway_source_inputs(root, station_registry=True)['sha256']
            recipe.write_text('old build recipe without source inventory\n')
            subprocess.run([*git, 'add', '.'], check=True)
            subprocess.run([*commit, 'legacy recipe fixture'], check=True)
            self.assertNotEqual(gateway_source_inputs(root)['sha256'], expected)
            self.assertEqual(public_native_gateway(root, pinned), expected)
            self.assertEqual(public_native_gateway(root, pinned, with_build_mode=True), (expected, False))
            self.assertEqual(public_native_gateway(root, tagged, with_build_mode=True), (expected_tagged, True))
            self.assertIsNone(public_native_gateway(root, 'HEAD'))

    def test_exact_installed_source_rows_reject_a_missing_windows_file_even_when_aggregates_match(self):
        reference = self.reference()
        windows = public_windows_rows(reference)
        candidates = self.candidates()
        installer = '5' * 64
        for candidate in candidates.values():
            candidate['assets'] = dict.fromkeys(('linux', 'linux-station', 'windows', 'windows-station'),
                                                {'sha256': installer})
            candidate['windows_rows'] = {}
            for profile in ('complete', 'station'):
                candidate['linux'][profile] = dict(reference)
                candidate['windows_rows'][profile] = {'station': dict(windows), 'browser': browser_source_files(reference)}
        report = compare('1.2.3', candidates, 'c' * 40, reference, 'a' * 64)
        self.assertTrue(report['application_matches'])
        proof = report['installed_source_rows']
        self.assertEqual(proof['observed']['windows-community-station']['installer_sha256'], installer)
        self.assertEqual(proof['observed']['linux-internal-station']['station']['mcp-catalog.json'], '3' * 64)
        del candidates['community']['windows_rows']['station']['station']['mcp-catalog.json']
        report = compare('1.2.3', candidates, 'c' * 40, reference, 'a' * 64)
        self.assertFalse(report['application_matches'])
        self.assertEqual(report['missing_or_different_digests'], [])
        self.assertEqual(report['installed_source_rows']['different_paths'],
                         {'windows-community-station': {'station': ['mcp-catalog.json']}})

    def test_community_windows_checkout_compares_only_named_text_against_reviewed_git_bytes(self):
        source = {'index.html': b'<main>Case \xc3\xa9</main>\n',
                  'static/app.js': b'function test() {\n    return 1;\n}\n',
                  'static/picture.png': b'\x89PNG\0\n',
                  'vendor/xterm.js': b'// reviewed legacy asset\n',
                  'vendor/preact/core.js': b'// preserved upstream asset\n',
                  **dict.fromkeys(STATION_RESOURCES, b'normalized input\n')}
        raw = {name: hashlib.sha256(data).hexdigest() for name, data in source.items()}
        reference = dict(raw)
        windows = public_windows_rows(reference)
        converted_paths = {'index.html', 'static/app.js', 'vendor/xterm.js'}
        with TemporaryDirectory() as folder:
            root = Path(folder)
            git = ['git', '-C', folder, '-c', 'core.autocrlf=false']
            subprocess.run([*git, 'init', '-q'], check=True)
            for name, data in source.items():
                path = root / name
                path.parent.mkdir(parents=True, exist_ok=True)
                path.write_bytes(data)
            subprocess.run([*git, 'add', '.'], check=True)
            subprocess.run([*git, '-c', 'user.name=Fixture', '-c', 'user.email=operator@example.test',
                            'commit', '-qm', 'fixture'], check=True)
            commit = subprocess.check_output([*git, 'rev-parse', 'HEAD'], text=True).strip()
            (root / 'static/app.js').write_text('Unreviewed working tree.')
            checkout = community_windows_checkout(root, commit, reference, windows)
            with self.assertRaisesRegex(ValueError, 'differs from public source inventory'):
                mismatched = dict(reference, **{'static/app.js': 'f' * 64})
                community_windows_checkout(root, commit, mismatched, windows)
        self.assertEqual(set(checkout['changes']), converted_paths)
        for name in converted_paths:
            self.assertEqual(checkout['changes'][name], {
                'git_blob_sha256': raw[name],
                'checkout_crlf_sha256': hashlib.sha256(source[name].replace(b'\n', b'\r\n')).hexdigest(),
            })

        candidates = self.candidates()
        for edition, candidate in candidates.items():
            for profile in ('complete', 'station'):
                candidate['linux'][profile] = dict(reference)
                observed = (checkout['rows'] if edition == 'community' else
                            {'station': windows, 'browser': browser_source_files(reference)})
                candidate.setdefault('windows_rows', {})[profile] = {
                    kind: dict(rows) for kind, rows in observed.items()}
                candidate['windows'][profile] = {kind: source_digest(rows) for kind, rows in observed.items()}
                candidate['windows'][profile]['native-gateway'] = 'a' * 64

        def run(allow_checkout=True):
            return compare('1.2.3', candidates, commit, reference, 'a' * 64,
                           community_checkout=checkout if allow_checkout else None)

        self.assertTrue(run()['application_matches'])
        self.assertFalse(run(False)['application_matches'])
        for edition, kind, path, altered in (
            ('community', 'station', 'mcp-catalog.json', b'# common\r\nanswer  = 1\r\n'),
            ('community', 'browser', 'static/app.js', source['static/app.js']),
            ('community', 'browser', 'static/picture.png', b'\x89PNG\0\r\n'),
            ('community', 'browser', 'vendor/preact/core.js', b'// preserved upstream asset\r\n'),
            ('internal', 'station', SCRIPTS[0], b'# Windows\r\n'),
        ):
            with self.subTest(edition=edition, path=path):
                rows = candidates[edition]['windows_rows']['complete'][kind]
                old = rows[path]
                rows[path] = hashlib.sha256(altered).hexdigest()
                # Leave the aggregate unchanged to also test the underlying installed rows.
                self.assertFalse(run()['application_matches'])
                rows[path] = old
        candidates['community']['windows']['station']['station'] = 'b' * 64
        self.assertEqual(run()['missing_or_different_digests'], ['station'])

    def test_checkout_text_transform_rejects_non_utf8_nul_and_mixed_newlines(self):
        for payload in (b'\xff\n', b'\0\n', b'line\r\nmixed\n'):
            with self.subTest(payload=payload), self.assertRaises(ValueError):
                checkout_crlf_hash(payload, 'static/app.js')

    def test_audited_xterm_license_preserves_every_other_terminal_worker_hash(self):
        candidates = self.candidates()
        sources = {'main.go': '0' * 64}
        approved = b'Published license text.\n'
        original = hashlib.sha256(approved).hexdigest()
        converted = hashlib.sha256(approved.replace(b'\n', b'\r\n')).hexdigest()
        with patch('tools.check_release_editions.subprocess.check_output', return_value=approved):
            with self.assertRaisesRegex(ValueError, 'audited SHA-256'):
                xterm_go_license_checkout(Path('upstream'))
            with patch('tools.check_release_editions.XTERM_GO_LICENSE_LF_SHA256', original):
                checkout = xterm_go_license_checkout(Path('upstream'))
        self.assertEqual(checkout['checkout_crlf_sha256'], converted)
        for edition, candidate in candidates.items():
            candidate['terminal_workers'] = {}
            for platform in ('linux', 'windows'):
                candidate['terminal_workers'][platform] = {}
                for profile in ('complete', 'station'):
                    worker = self.worker(platform + '-amd64', sources)
                    worker['sha256'][XTERM_GO_LICENSE] = converted if platform == 'windows' and edition == 'community' else original
                    candidate['terminal_workers'][platform][profile] = worker
                    key = platform + ('-station' if profile == 'station' else '')
                    candidate['assets'][key] = {'sha256': 'a' * 64}
        self.assertEqual(terminal_rows(candidates, sources)['different_payloads'], ['windows'])
        self.assertEqual(terminal_rows(candidates, sources, checkout)['different_payloads'], [])
        files = candidates['internal']['terminal_workers']['windows']['complete']['sha256']
        for name, altered in ((XTERM_GO_LICENSE, converted), ('Go-LICENSE', converted),
                              (worker_name('windows-amd64'), converted)):
            with self.subTest(name=name):
                old = files[name]
                files[name] = altered
                self.assertEqual(terminal_rows(candidates, sources, checkout)['different_payloads'], ['windows'])
                files[name] = old
        candidates['internal']['terminal_workers']['windows']['complete']['go_version'] = 'go1.0.0'
        self.assertEqual(terminal_rows(candidates, sources, checkout)['different_payloads'], ['windows'])

    def test_cross_edition_agreement_does_not_hide_a_difference_from_the_public_commit(self):
        editions = self.candidates()
        for candidate in editions.values():
            for profile in candidate['linux'].values():
                profile['index.html'] = '2' * 64
        self.assertEqual(self.report(editions)['linux_application']['different_paths'], ['index.html'])

    def public_tree(self, root, generated=False):
        files = [*SCRIPTS, 'static/app.css', 'frontend/src/app.ts']
        if not generated:
            files.append('static/app.js')
        for name in BROWSER:
            if name != 'static':
                files.append(name if Path(name).suffix else name + '/LICENSE')
        for name in files:
            path = root / name
            path.parent.mkdir(exist_ok=True, parents=True)
            path.write_text(name, encoding='utf-8')
        for name, data in (
            ('native/mcp-gateway/mcp-catalog.json', {}),
            ('tests/contracts/station-contract.json', {'catalog_sha256': hashlib.sha256(b'{}').hexdigest()}),
        ):
            path = root / name
            path.parent.mkdir(exist_ok=True, parents=True)
            path.write_text(json.dumps(data), encoding='utf-8')

    def test_public_source_uses_committed_objects_and_rejects_subdirectories(self):
        with TemporaryDirectory() as tmp:
            root = Path(tmp)
            self.public_tree(root)
            git = ['git', '-C', str(root)]
            subprocess.run([*git, 'init', '--quiet'], check=True)
            subprocess.run([*git, 'add', '.'], check=True)
            subprocess.run([*git, '-c', 'user.name=Tester', '-c', 'user.email=operator@example.test',
                            'commit', '-qm', 'source fixture'], check=True)
            commit, sources = public_sources(root, 'HEAD')
            (root / SCRIPTS[0]).write_text('uncommitted changes')
            self.assertEqual(set(public_windows_rows(sources)), set(STATION_RESOURCES))
            self.assertEqual(public_sources(root, commit), (commit, sources))
            (root / 'native/mcp-gateway/mcp-catalog.json').write_text('{"new": true}')
            subprocess.run([*git, 'add', 'native/mcp-gateway/mcp-catalog.json'], check=True)
            subprocess.run([*git, '-c', 'user.name=Tester', '-c', 'user.email=operator@example.test',
                            'commit', '-qm', 'changed catalog'], check=True)
            with self.assertRaisesRegex(ValueError, 'catalog differs'):
                public_sources(root, 'HEAD')
            with self.assertRaisesRegex(ValueError, 'root of its own checkout'):
                public_sources(root / 'static', commit)

    def test_pinned_browser_receipt_is_checked_against_the_tagged_sources(self):
        from tools.frontend_assets import prepare_frontend
        with TemporaryDirectory() as tmp:
            root = Path(tmp)
            self.public_tree(root, generated=True)
            (root / 'frontend/package-lock.json').write_text('{}')
            git = ['git', '-C', str(root)]
            subprocess.run([*git, 'init', '--quiet'], check=True)
            subprocess.run([*git, 'add', '.'], check=True)
            subprocess.run([*git, '-c', 'user.name=Tester', '-c', 'user.email=operator@example.test',
                            'commit', '-qm', 'source fixture'], check=True)

            def build(*args, **kwargs):
                (root / 'frontend/node_modules').mkdir(exist_ok=True)
                (root / 'frontend/node_modules/.package-lock.json').write_text('locked')
                (root / 'static/app.js').write_text('generated')
                (root / 'native/fleet-center/ui').mkdir(parents=True, exist_ok=True)
                (root / 'native/fleet-center/ui/app.js').write_text('center')

            with (patch('tools.frontend_assets.shutil.which', return_value='node'),
                  patch('tools.frontend_assets.subprocess.run', side_effect=build)):
                prepare_frontend(root)
            pin = hashlib.sha256((root / 'frontend/.build-state.json').read_bytes()).hexdigest()
            (root / 'frontend/src/app.ts').write_text('uncommitted edit')
            with patch.dict('os.environ', DECKLAB_BUILD_FRONTEND_SHA256=pin):
                _, files = public_sources(root, 'HEAD')
                self.assertEqual(files['static/app.js'], hashlib.sha256(b'generated').hexdigest())
                (root / 'static/app.js').write_text('other')
                with self.assertRaisesRegex(ValueError, 'Prebuilt browser assets'):
                    public_sources(root, 'HEAD')
                (root / 'static/app.js').write_text('generated')
                subprocess.run([*git, '-c', 'user.name=Tester', '-c', 'user.email=operator@example.test',
                                'commit', '-aqm', 'other frontend sources'], check=True)
                with self.assertRaisesRegex(ValueError, 'Prebuilt browser assets'):
                    public_sources(root, 'HEAD')

    def test_public_source_builds_untracked_browser_bundles_from_the_reviewed_commit(self):
        with TemporaryDirectory() as tmp:
            root = Path(tmp)
            self.public_tree(root, generated=True)
            profile = Path('examples/serial-drivers/meter.json')
            (root / profile).parent.mkdir(parents=True)
            (root / profile).write_text('{"id":"meter"}')
            entry = Path('native/mcp-gateway/internal/desktopentry/open.js')
            (root / entry).parent.mkdir(parents=True)
            (root / entry).write_text('export function desktopOpen() {}')
            (root / entry.with_suffix('.d.ts')).write_text('export function desktopOpen(): void;')
            git = ['git', '-C', str(root)]
            subprocess.run([*git, 'init', '--quiet'], check=True)
            subprocess.run([*git, 'add', '.'], check=True)
            subprocess.run([*git, '-c', 'user.name=Tester', '-c', 'user.email=operator@example.test',
                            'commit', '-qm', 'source fixture'], check=True)
            (root / 'frontend/src/app.ts').write_text('unreviewed source')
            (root / 'static/app.js').write_text('unreviewed bundle')
            (root / profile).write_text('unreviewed example')
            (root / entry).write_text('unreviewed script')

            def build_archived_frontend(archive):
                self.assertEqual((archive / profile).read_text(), '{"id":"meter"}')
                self.assertEqual((archive / entry).read_text(), 'export function desktopOpen() {}')
                self.assertTrue((archive / entry.with_suffix('.d.ts')).is_file())
                source = (archive / 'frontend/src/app.ts').read_bytes()
                (archive / 'static').mkdir()
                (archive / 'static/app.js').write_bytes(source)

            with patch('tools.check_release_editions.prepare_frontend', side_effect=build_archived_frontend):
                commit, reference = public_sources(root, 'HEAD')
            self.assertEqual(reference['static/app.js'], hashlib.sha256(b'frontend/src/app.ts').hexdigest())
            windows = community_windows_checkout(root, commit, reference, public_windows_rows(reference))
            self.assertEqual(windows['rows']['browser']['static/app.js'], reference['static/app.js'])
            self.assertNotIn('static/app.js', windows['changes'])

    def test_shipped_sources_include_frontend_and_backend_but_not_station_config(self):
        with TemporaryDirectory() as tmp:
            root = Path(tmp)
            for name in ('index.html', 'static/file.js', 'vendor/browser/LICENSE', 'ramboot/test.sh',
                         'mcp-catalog.json', 'station-defaults.json', 'visual-fixtures/sample.txt'):
                path = root / name
                path.parent.mkdir(exist_ok=True, parents=True)
                path.write_text(name)
            sources = shipped_station_sources(root)
            self.assertEqual(set(sources), {'mcp-catalog.json', 'ramboot/test.sh', 'index.html',
                                            'static/file.js', 'vendor/browser/LICENSE'})
            retired = root / 'client-downloads.json'
            retired.write_text('{}')
            with self.assertRaisesRegex(ValueError, 'Retired Python client'):
                shipped_station_sources(root)
            retired.unlink()
            browser = browser_source_digest(sources)
            sources['ramboot/test.sh'] = 'a' * 64
            self.assertEqual(browser_source_digest(sources), browser)
            sources['vendor/browser/LICENSE'] = 'b' * 64
            self.assertNotEqual(browser_source_digest(sources), browser)
            (root / 'static/file.js').unlink()
            (root / 'static/file.js').symlink_to(root / 'station-defaults.json')
            with self.assertRaisesRegex(ValueError, 'symbolic link'):
                shipped_station_sources(root)
