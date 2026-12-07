import hashlib
from contextlib import contextmanager
import io
import json
from pathlib import Path
import socket
import subprocess
import sys
import tempfile
import textwrap
import unittest
from unittest.mock import patch

from decklab_core import updates


class UpdateTests(unittest.TestCase):
    def release(self, payload=b'debian-package'):
        name = 'decklab_1.20.0_amd64.deb'
        asset = {'name': name, 'state': 'uploaded', 'size': len(payload),
                 'browser_download_url': updates.PROJECT + '/releases/download/v1.20.0/' + name,
                 'digest': 'sha256:' + hashlib.sha256(payload).hexdigest()}
        return {'tag_name': 'v1.20.0', 'draft': False, 'prerelease': False, 'assets': [asset]}

    def check(self, data, current='1.19.9'):
        with patch.object(updates, 'open_github', return_value=io.BytesIO(json.dumps(data).encode())):
            return updates.check_update(current=current, target='linux')

    def test_only_exact_stable_release_package_with_a_digest(self):
        release = self.release()
        self.assertTrue(self.check(release)['available'])
        self.assertFalse(self.check(release, current='1.21.0')['available'])
        self.assertIsNotNone(self.check(release)['package'])
        release['assets'][0]['browser_download_url'] = 'https://example.test/decklab.deb'
        self.assertIsNone(self.check(release)['package'])
        with self.assertRaises(updates.UpdateError):
            self.check(dict(release, prerelease=True))

    def test_package_must_match_size_and_digest(self):
        payload = b'debian-package'
        package = self.check(self.release(payload))['package']
        with tempfile.TemporaryDirectory() as folder:
            destination = Path(folder) / package['name']
            with patch.object(updates, 'open_github', return_value=io.BytesIO(payload)):
                updates.download_package(package, destination)
            self.assertEqual(destination.read_bytes(), payload)
            with patch.object(updates, 'open_github', return_value=io.BytesIO(b'Z' * len(payload))):
                with self.assertRaises(updates.UpdateError):
                    updates.download_package(package, Path(folder) / 'bad')

    def test_private_channel_uses_only_versioned_nexus_assets(self):
        base = 'https://updates.example.test/repository/releases/workstation'
        manifest = {'schema': 1, 'version': '1.20.0', 'notes': '  - Improved terminal handoff  ', 'packages': {
            'windows': {'name': 'decklab-1.20.0-windows-x64-setup.exe', 'size': 12, 'sha256': 'a' * 64,
                        'url': 'https://malicious.example.test/other.exe'}}}
        with patch.object(updates, 'packaged_update_base', return_value=base), \
                patch.object(updates, 'open_github') as github, \
                patch.object(updates, 'open_nexus', return_value=io.BytesIO(json.dumps(manifest).encode())) as nexus:
            result = updates.check_update(current='1.19.9', target='windows')
            self.assertTrue(result['available'])
            self.assertEqual(result['channel'], 'nexus')
            self.assertEqual(result['release_url'], base + '/v1.20.0/release.json')
            self.assertEqual(result['notes'], '- Improved terminal handoff')
            self.assertEqual(result['package']['url'], base + '/v1.20.0/decklab-1.20.0-windows-x64-setup.exe')
            nexus.assert_called_once_with(base + '/latest.json', base)
            github.assert_not_called()

    def test_internal_station_upgrade_preserves_the_existing_titanx_component(self):
        version = '1.90.1'
        base = 'https://updates.example.test/repository/software/decklab'
        entries = {name: {'name': updates.component_name(name, version), 'size': 10, 'sha256': 'a' * 64}
                   for name in ('linux-station', 'linux-titanx', 'linux-desktop')}
        with patch.object(updates, 'station_profile', return_value=True), \
                patch.object(updates, 'desktop_installed', return_value=True), \
                patch.object(updates, 'titanx_installed', return_value=True), \
                patch.object(updates, 'packaged_update_base', return_value=base):
            without_addon = {name: desc for name, desc in entries.items() if name != 'linux-titanx'}
            self.assertIsNone(updates.upgrade_package({'components': without_addon}, version, base, 'linux'))
            selected = updates.upgrade_package({'components': entries}, version, base, 'linux')
            self.assertEqual(selected['titanx']['sha256'], entries['linux-titanx']['sha256'])

            def package_field(arguments, **kwargs):
                if Path(arguments[0]).name == 'dpkg-query':
                    return '1.90.0\n'
                package = Path(arguments[-2]).name.split('_', 1)[0]
                return {'Package': package, 'Version': version, 'Architecture': 'amd64',
                        'DeckLab-Edition': 'internal'}[arguments[-1]]

            with patch.object(updates.tempfile, 'TemporaryDirectory', return_value=tempfile.TemporaryDirectory()), \
                    patch.object(updates, 'download_package') as download, \
                    patch.object(updates.subprocess, 'check_output', side_effect=package_field), \
                    patch.object(updates.subprocess, 'run') as run:
                updates.install_linux(selected, version)
                self.assertEqual([Path(call.args[1]).name for call in download.call_args_list],
                                 [entries[name]['name'] for name in ('linux-titanx', 'linux-station', 'linux-desktop')])
                self.assertEqual(run.call_args.args[0][:2], ['/usr/bin/dpkg', '-i'])
                self.assertEqual([Path(path).name for path in run.call_args.args[0][2:]],
                                 [entries[name]['name'] for name in ('linux-titanx', 'linux-station', 'linux-desktop')])

    def test_linux_single_package_update_can_install_new_dependencies(self):
        version = '1.90.1'
        package = {'name': f'decklab_{version}_amd64.deb'}
        with patch.object(updates, 'station_profile', return_value=False), \
                patch.object(updates, 'packaged_update_base', return_value=None), \
                patch.object(updates, 'download_package') as download, \
                patch.object(updates.subprocess, 'check_output',
                             side_effect=['1.90.0', 'decklab', version, 'amd64', 'community']), \
                patch.object(updates.subprocess, 'run') as run:
            updates.install_linux(package, version)
        command = run.call_args.args[0]
        self.assertEqual(command[:-1], ['/usr/bin/apt-get', '-y', '--no-remove', '--no-install-recommends',
                                       '-o', 'Dpkg::Options::=--force-confold', 'install'])
        self.assertEqual(Path(command[-1]), download.call_args.args[1])
        self.assertEqual(run.call_args.kwargs['env']['DEBIAN_FRONTEND'], 'noninteractive')

    def test_formal_complete_update_migrates_an_existing_station_with_only_decklab_removals(self):
        version = '1.20.0'
        with patch.object(updates, 'station_profile', return_value=True):
            package = updates.upgrade_package(self.release(), version, None, 'linux')
        self.assertEqual(package['name'], updates.package_name('linux', version))
        for removed, accepted in (('decklab-desktop', True), ('unrelated', False)):
            with self.subTest(removed=removed), patch.object(updates, 'station_profile', return_value=True), \
                    patch.object(updates, 'packaged_update_base', return_value=None), \
                    patch.object(updates, 'download_package'), \
                    patch.object(updates.subprocess, 'check_output', side_effect=[
                        '1.19.0', 'decklab', version, 'amd64', 'community',
                        f'Remv decklab-station [1.19.0]\nRemv {removed} [1.19.0]\n']), \
                    patch.object(updates.subprocess, 'run') as run:
                if accepted:
                    updates.install_linux(package, version)
                    self.assertIn('--no-purge', run.call_args.args[0])
                    self.assertEqual(run.call_args.args[0][-2], 'install')
                else:
                    with self.assertRaisesRegex(updates.UpdateError, 'APT'):
                        updates.install_linux(package, version)
                    self.assertEqual(run.call_count, 1)  # Only the version comparison.

    def test_titanx_component_install_checks_the_channel_before_downloading(self):
        with patch.object(updates, 'packaged_update_base', return_value=None), \
                patch.object(updates, 'station_profile', return_value=True), \
                patch.object(updates, 'component_release') as query:
            with self.assertRaises(updates.UpdateError):
                updates.titanx_package(updates.__version__, 'linux')
            query.assert_not_called()

    def test_public_release_notes_are_returned_as_bounded_text(self):
        release = self.release()
        release['body'] = 'a' * (updates.MAX_RELEASE_NOTES + 10)
        self.assertEqual(self.check(release)['notes'], release['body'][:updates.MAX_RELEASE_NOTES])
        release['body'] = {'unexpected': 'shape'}
        self.assertEqual(self.check(release)['notes'], '')

    def test_missing_or_conflicting_packaged_channel_never_contacts_another_repository(self):
        base = 'https://updates.example.test/repository/releases/workstation'
        with tempfile.TemporaryDirectory() as folder:
            root = Path(folder)
            (root / 'installation.json').write_text('{}')
            with patch.object(updates, 'UPDATE_CONFIG_ROOT', root), patch.object(updates, 'open_github') as github, \
                    patch.object(updates, 'open_nexus') as nexus:
                updates.write_packaged_update_channel(root, base)
                self.assertEqual(updates.packaged_update_base(), base)
                (root / updates.UPDATE_CHANNEL).unlink()
                with self.assertRaises(updates.UpdateError):
                    updates.check_update()
                (root / updates.EDITION_FILE).unlink()
                with self.assertRaises(updates.UpdateError):
                    updates.check_update()
                updates.write_packaged_update_channel(root)
                self.assertIsNone(updates.packaged_update_base())
                (root / updates.UPDATE_CHANNEL).write_text(json.dumps({'nexus_base': base}))
                with self.assertRaises(updates.UpdateError):
                    updates.check_update()
                (root / updates.EDITION_FILE).write_text('unrecognised')
                with self.assertRaises(updates.UpdateError):
                    updates.check_update()
                github.assert_not_called()
                nexus.assert_not_called()

    def test_nexus_redirect_cannot_leave_release_directory(self):
        base = 'https://updates.example.test/repository/releases/workstation'
        handler = updates.NexusRedirects(base)
        for url in (base + '-other/package.deb', base + '/../package.deb', base + '/%2e%2e/package.deb',
                    'https://malicious.example.test/package.deb'):
            with self.assertRaises(updates.UpdateError):
                handler.redirect_request(None, None, 302, '', {}, url)

    def test_nexus_ca_is_used_only_for_the_packaged_channel(self):
        base = 'https://updates.example.test/repository/releases/workstation'
        other = 'https://mirror.example.test/repository/releases/workstation'
        with tempfile.TemporaryDirectory() as folder, \
                patch.object(updates, 'UPDATE_CONFIG_ROOT', Path(folder)), \
                patch.object(updates.ssl, 'create_default_context') as context, \
                patch.object(updates, 'HTTPSHandler') as handler, \
                patch.object(updates, 'build_opener'):
            root = Path(folder)
            pem = root / 'issuer.pem'
            pem.write_text('-----BEGIN CERTIFICATE-----\nYQ==\n-----END CERTIFICATE-----\n')
            updates.write_packaged_update_channel(root, base, pem)
            self.assertEqual(updates.packaged_update_base(), base)
            context.reset_mock()
            updates.open_nexus(other + '/latest.json', other)
            context.assert_not_called()
            with self.assertRaises(updates.UpdateError):
                updates.open_nexus(base + '/../other.json', base)
            updates.open_nexus(base + '/latest.json', base)
            context.assert_called_once_with(cafile=str(root / updates.NEXUS_CA_FILE))
            handler.assert_called_once_with(context=context.return_value)

    def test_nexus_build_rejects_non_certificate_pem(self):
        base = 'https://updates.example.test/repository/releases/workstation'
        with tempfile.TemporaryDirectory() as folder:
            root = Path(folder)
            pem = root / 'issuer.pem'
            pem.write_text('-----BEGIN PUBLIC KEY-----\nYQ==\n-----END PUBLIC KEY-----\n')
            with self.assertRaises(updates.UpdateError):
                updates.write_packaged_update_channel(root, base, pem)
            self.assertFalse((root / updates.NEXUS_CA_FILE).exists())

    def test_installer_cannot_switch_to_a_different_release(self):
        result = self.check(self.release())
        with patch.object(updates, 'check_update', return_value=result), patch.object(updates, 'install_linux') as install:
            self.assertEqual(updates.main(['1.19.1']), 1)
            install.assert_not_called()

    @unittest.skipUnless(sys.platform.startswith('linux'), 'uses a Linux socket-activated updater')
    def test_socket_activated_installer_closes_the_request_and_keeps_valid_child_stdin(self):
        program = textwrap.dedent('''
            from contextlib import nullcontext
            import os
            import stat
            import subprocess
            import sys
            from unittest.mock import patch

            from decklab_core import linux_update

            def run_installer(package, version, **kwargs):
                current = os.fstat(0)
                assert stat.S_ISCHR(current.st_mode) and current.st_rdev == os.stat(os.devnull).st_rdev
                subprocess.run([sys.executable, '-c', 'import os; assert not os.read(0, 1)'], check=True)

            candidate = {'platform': 'linux', 'available': True, 'latest': '1.20.0', 'package': {'name': 'fixture'}}
            with (
                patch.object(linux_update, 'check_update', return_value=candidate),
                patch.object(linux_update, '_install_context', return_value=nullcontext()),
                patch.object(linux_update, 'install_linux', side_effect=run_installer) as install,
                patch.object(linux_update, '_record') as record,
            ):
                linux_update.serve()
                install.assert_called_once()
                record.assert_called_with('1.20.0', 'installed')
        ''')
        client, inherited = socket.socketpair()
        with client, inherited, subprocess.Popen([sys.executable, '-c', program], stdin=inherited,
                stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True) as worker:
            inherited.close()
            client.settimeout(5)
            try:
                client.sendall(b'1.20.0\n')
                with client.makefile('rb') as response:
                    self.assertEqual(response.readline(32), b'accepted\n')
                    self.assertEqual(response.read(1), b'')
                _, error = worker.communicate(timeout=10)
                self.assertEqual(worker.returncode, 0, error)
            finally:
                if worker.poll() is None:
                    worker.kill()
                    worker.communicate(timeout=5)

    def test_offline_windows_component_receipts_survive_redirected_legacy_output(self):
        args = ['--desktop-archive', 'desktop.zip', '--sha256', 'a' * 64]
        with io.TextIOWrapper(io.BytesIO(), encoding='cp1252', newline='\n') as stdout, \
                io.TextIOWrapper(io.BytesIO(), encoding='cp1252', newline='\n') as stderr, \
                patch('sys.stdout', stdout), patch('sys.stderr', stderr), \
                patch.object(updates, 'platform_name', return_value='windows'), \
                patch.object(updates, 'installation_root', return_value=Path('DeckLab')), \
                patch.object(updates, 'packaged_update_base', return_value=''), \
                patch('decklab_core.desktop_component.install_windows_archive') as install:
            self.assertEqual(updates.main(args), 0)
            install.assert_called_once_with(Path('desktop.zip'), Path('DeckLab'), version=updates.__version__,
                                            edition='community', sha256='a' * 64)
            stdout.flush()
            self.assertEqual(stdout.buffer.getvalue(), b'Desktop component installed\n')
            self.assertEqual(stderr.buffer.getvalue(), b'')

            install.side_effect = OSError('Cannot read 镜像.zip')
            self.assertEqual(updates.main(args), 1)
            stderr.flush()
            self.assertEqual(stderr.buffer.getvalue(), b'DeckLab: Cannot read \\u955c\\u50cf.zip\n')

    def test_windows_auto_update_checks_again_after_download_and_installs_in_current_directory(self):
        package = {'name': 'decklab-1.20.0-windows-x64-setup.exe'}
        with tempfile.TemporaryDirectory() as folder:
            stage = Path(folder)
            install_dir = Path('C:/DeckLab Install')
            @contextmanager
            def guard():
                self.assertTrue((stage / package['name']).is_file())
                yield
            with patch.object(updates.tempfile, 'mkdtemp', return_value=folder), \
                    patch.object(updates, 'download_package', side_effect=lambda _, path: path.touch()), \
                    patch.object(updates.subprocess, 'Popen') as launch:
                process = updates.install_windows(package, install_dir=install_dir,
                                                  language='zh-CN', launch_context=guard)
                arguments, = launch.call_args.args
                self.assertIs(process, launch.return_value)
                self.assertEqual(arguments, [
                    str(stage / package['name']), '/SILENT', '/SP-', '/NORESTART',
                    '/MERGETASKS=!usbdriver', '/DECKLABUPDATE=1',
                    '/DIR=' + str(install_dir), '/LANG=chinesesimplified',
                ])

    def test_windows_installer_never_opens_when_the_host_becomes_busy(self):
        package = {'name':'decklab-1.20.0-windows-x64-setup.exe'}
        with tempfile.TemporaryDirectory() as folder:
            stage = Path(folder) / 'pending'
            stage.mkdir()
            @contextmanager
            def busy():
                if stage.exists():
                    raise updates.UpdateError('busy')
                yield
            with patch.object(updates.tempfile, 'mkdtemp', return_value=str(stage)), \
                    patch.object(updates, 'download_package', side_effect=lambda _, path: path.touch()), \
                    patch.object(updates.subprocess, 'Popen') as launch:
                with self.assertRaisesRegex(updates.UpdateError, 'busy'):
                    updates.install_windows(package, install_dir=stage, launch_context=busy)
                launch.assert_not_called()
                self.assertFalse(stage.exists())
