"""Edition-pinned optional desktop delivery, exercised without host installation."""
import hashlib
import io
import json
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest
from unittest import mock
from zipfile import ZIP_DEFLATED, ZIP_STORED, ZipFile

from decklab_core import desktop_component, updates
from test_connection_access import api_request, protected_connection
import test_flash_discovery_integration as fixture
from test_desktop import setup as setup_desktop


class DesktopComponentTests(unittest.TestCase):
    def test_windows_worker_imports_loose_and_packed_rdp_sources(self):
        from tools.windows_desktop_component import pack_rdp_sources

        libraries = self.root / 'libraries'
        for name in ('aardwolf', 'aardwolf.keyboard', *desktop_component.RDP_SOURCE_PACKAGES):
            folder = libraries.joinpath(*name.split('.'))
            folder.mkdir(parents=True, exist_ok=True)
            (folder / '__init__.py').write_bytes(b'')
        layout = libraries / 'aardwolf/keyboard/layouts/layout_KBDUS.py'
        layout.write_bytes(b"layoutdata = 'US'\n" + b'# key mapping\n' * 1024)
        dutch = layout.with_name('layout_KBDNE.py')
        dutch.write_bytes(b"layoutdata = 'NL'\n")
        protocol = libraries / 'aardwolf/protocol/nested'
        protocol.mkdir()
        (protocol / '__init__.py').write_bytes(b'')
        (protocol / 'example.py').write_bytes(b'value = 7\n')
        native = libraries / 'aardwolf/_rle.pyd'
        native.write_bytes(b'native fixture')
        resource = protocol / 'example.dat'
        resource.write_bytes(b'resource fixture')
        pack_rdp_sources(libraries)
        self.assertFalse((libraries / desktop_component.RDP_SOURCES).exists())
        self.assertTrue(layout.is_file())
        self.assertEqual(resource.read_bytes(), b'resource fixture')
        resource.unlink()
        check = """
import importlib, sys
from pathlib import Path
from decklab_core.desktop_component import activate_windows_libraries
activate_windows_libraries(Path(sys.argv[1]))
layout = importlib.import_module('aardwolf.keyboard.layouts.layout_KBDUS')
from aardwolf.protocol.nested import example
assert layout.layoutdata == 'US' and example.value == 7
assert ('rdp-sources.zip' in layout.__file__) == bool(int(sys.argv[2]))
"""
        for packed in (False, True):
            if packed:
                pack_rdp_sources(libraries)
                with ZipFile(libraries / desktop_component.RDP_SOURCES) as archive:
                    self.assertEqual(archive.getinfo(layout.relative_to(libraries).as_posix()).compress_type,
                                     ZIP_DEFLATED)
                    self.assertEqual(archive.getinfo('aardwolf/protocol/nested/example.py').compress_type,
                                     ZIP_STORED)
                self.assertFalse(layout.exists())
                self.assertTrue(dutch.is_file())
                self.assertFalse(protocol.exists())
                self.assertEqual(native.read_bytes(), b'native fixture')
            subprocess.run([sys.executable, '-B', '-c', check, str(libraries), str(int(packed))],
                           cwd=Path(__file__).resolve().parents[1], check=True)

    def setUp(self):
        folder = tempfile.TemporaryDirectory()
        self.addCleanup(folder.cleanup)
        self.root = Path(folder.name)
        patcher = mock.patch.object(updates, 'UPDATE_CONFIG_ROOT', self.root)
        patcher.start()
        self.addCleanup(patcher.stop)
        (self.root / 'installation.json').write_text('{"profile": "station"}')
        self.version = updates.__version__
        self.base = 'https://updates.example.test/repository/releases/workstation'
        self.kind = 'linux-desktop'
        self.name = updates.component_name(self.kind, self.version)
        self.item = {'name': self.name, 'sha256': 'a' * 64, 'size': 1024}
        self.release = {'version': self.version, 'schema': 1, 'edition': 'internal',
                        'components': {self.kind: self.item}}
        updates.write_packaged_update_channel(self.root, self.base)

    def test_internal_desktop_resolves_from_immutable_version_only(self):
        self.item['url'] = 'https://unrelated.example.test/setup.deb'
        with mock.patch.object(updates, 'open_github', side_effect=AssertionError('cross-channel request')), \
                mock.patch.object(updates, 'open_nexus', side_effect=lambda *_: io.BytesIO(json.dumps(self.release).encode())) as read:
            result = updates.desktop_package(self.version, 'linux')
            read.assert_called_once_with(f'{self.base}/v{self.version}/release.json', self.base)
            self.assertEqual(result['url'], f'{self.base}/v{self.version}/{self.name}')
            self.release['version'] = '0.0.1'
            with self.assertRaises(updates.UpdateError):
                updates.desktop_package(self.version, 'linux')
            self.release['version'] = self.version
            self.release['edition'] = 'community'
            with self.assertRaises(updates.UpdateError):
                updates.desktop_package(self.version, 'linux')
            (self.root / updates.UPDATE_CHANNEL).unlink()
            with self.assertRaises(updates.UpdateError):
                updates.desktop_package(self.version, 'linux')

    def test_community_windows_component_uses_checked_same_version_full_installer(self):
        # Windows Setup performs elevation and installs the complete runtime.
        updates.write_packaged_update_channel(self.root)
        name = updates.package_name('windows', self.version)
        url = f'{updates.PROJECT}/releases/download/v{self.version}/{name}'
        asset = {'name': name, 'browser_download_url': url, 'size': 64,
                 'state': 'uploaded', 'digest': 'sha256:' + 'a' * 64}
        release = {'tag_name': 'v' + self.version, 'draft': False, 'prerelease': False, 'assets': [asset]}
        with mock.patch.object(updates, 'open_github', side_effect=lambda *_: io.BytesIO(json.dumps(release).encode())) as read:
            self.assertEqual(updates.desktop_package(self.version, 'windows')['url'], url)
            read.assert_called_once_with(updates.LATEST.rsplit('/', 1)[0] + '/tags/v' + self.version)
            asset['browser_download_url'] = 'https://unrelated.example.test/setup.exe'
            with self.assertRaises(updates.UpdateError):
                updates.desktop_package(self.version, 'windows')
            read.reset_mock()
            with self.assertRaises(updates.UpdateError):
                updates.desktop_package('0.0.1', 'windows')
            read.assert_not_called()

    def test_station_update_preserves_installed_component_and_refuses_an_incomplete_set(self):
        # This fixture models a station with only the desktop component installed.
        patcher = mock.patch.object(updates, 'titanx_installed', return_value=False)
        patcher.start()
        self.addCleanup(patcher.stop)
        folder = self.root / 'mcp-runtime'
        folder.mkdir()
        (folder / 'decklab-mcp-worker').touch()
        station = dict(self.item, name=updates.component_name('linux-station', self.version))
        self.release['components']['linux-station'] = station
        package = updates.upgrade_package(self.release, self.version, self.base, 'linux')
        self.assertEqual((package['name'], package['desktop']['name']), (station['name'], self.name))
        del self.release['components']['linux-desktop']
        self.assertIsNone(updates.upgrade_package(self.release, self.version, self.base, 'linux'))
        (folder / 'decklab-mcp-worker').unlink()
        self.assertEqual(updates.upgrade_package(self.release, self.version, self.base, 'linux')['name'], station['name'])

    def test_debian_install_checks_file_contents_edition_and_version_before_apt(self):
        deb = self.root / self.name
        debian = self.root / 'fake/DEBIAN'
        debian.mkdir(parents=True)
        control = ('Package: decklab-desktop\nVersion: ' + self.version +
                   '\nArchitecture: amd64\nMaintainer: Test <test@example.test>\nDescription: fixture\n')
        real_run = subprocess.run
        real_output = subprocess.check_output
        def query(args, **kwargs):
            return self.version if args[0] == '/usr/bin/dpkg-query' else real_output(args, **kwargs)
        for edition in ('internal', 'community'):
            (debian / 'control').write_text(control + 'DeckLab-Edition: ' + edition + '\n')
            real_run(['dpkg-deb', '--build', self.root / 'fake', deb], stdout=subprocess.DEVNULL, check=True)
            self.item.update(sha256=hashlib.sha256(deb.read_bytes()).hexdigest(), size=deb.stat().st_size)
            item = updates.release_package(self.release, self.version, self.base, 'linux', self.kind)
            installs = []
            def run(args, **kwargs):
                if args[0] == '/usr/bin/apt-get':
                    installs.append(args)
                    return subprocess.CompletedProcess(args, 0)
                if args[:2] == ['/usr/bin/dpkg-deb', '-f']:
                    return real_run(args, **kwargs)
                raise AssertionError(f'Unexpected installation command: {args[0]}')
            with mock.patch.object(updates, 'open_nexus', side_effect=lambda *_: deb.open('rb')), \
                    mock.patch.object(updates.subprocess, 'check_output', side_effect=query), \
                    mock.patch.object(updates.subprocess, 'run', side_effect=run):
                if edition == 'internal':
                    updates.install_linux(item, self.version, desktop_only=True)
                    self.assertEqual(len(installs), 1)
                    self.assertEqual(installs[0][-2], 'install')
                    self.assertEqual(Path(installs[0][-1]).name, self.name)
                else:
                    with self.assertRaises(updates.UpdateError):
                        updates.install_linux(item, self.version, desktop_only=True)
                    self.assertFalse(installs)
                with self.assertRaises(updates.UpdateError):
                    updates.install_linux(dict(item, sha256='b' * 64), self.version, desktop_only=True)

    def test_open_reports_missing_runtime_before_board_setup_and_preserves_external_helpers(self):
        with fixture.automatic_flashing([('GRAPHICS-SN', 'graphics')]) as station:
            setup_desktop(station)
            payload = {'key': 'graphics', 'serial': 'GRAPHICS-SN', 'client_id': 'local-browser'}
            # A configured external helper works even when the built-in runtime
            # is absent; a new board uses the packaged RDP/VNC providers.
            status, opened = fixture.api_request(station.url, '/api/desktop/open', station.token, payload)
            self.assertEqual(status, 200)
            self.assertIn('id', opened['session'])
            station.manager.desktop.book.boards.clear()
            with mock.patch.dict('os.environ', {'DECKLAB_MCP_PYTHON': ''}), \
                    mock.patch.object(station.manager.desktop.setup, 'quick_config') as configure:
                status, error = fixture.api_request(station.url, '/api/desktop/quick-open', station.token, payload)
                self.assertEqual((status, error['code']), (409, 'desktop-component-missing'))
                configure.assert_not_called()

    def test_windows_offline_archive_is_atomic_and_cannot_write_outside_the_component(self):
        root = self.root / 'windows'
        (root / '_internal').mkdir(parents=True)
        updates.write_packaged_update_channel(root / '_internal')
        (root / 'package-version.txt').write_text(self.version)
        (root / 'installation.json').write_text('{"profile":"station"}')
        archive = self.root / 'desktop.zip'
        data = b'component fixture'
        sha = hashlib.sha256(data).hexdigest()
        files = {'_internal/' + name + '/sample.dll': sha for name in desktop_component.ROOTS
                 if name not in ('desktop-runtime', 'third-party')}
        files['_internal/desktop-runtime/freerdp/library.dll'] = sha
        files.update(dict.fromkeys(desktop_component.NOTICE_FILES, sha))

        def write(files, edition='community'):
            manifest = dict(schema=1, component='desktop', version=self.version, edition=edition,
                            platform='windows-amd64', files=files)
            with ZipFile(archive, 'w') as bundle:
                bundle.writestr(desktop_component.MANIFEST, json.dumps(manifest))
                for name in files:
                    bundle.writestr(name, data)
            return hashlib.sha256(archive.read_bytes()).hexdigest()

        destination = root / 'desktop-component'
        for extra in ({'_internal/aardwolf/../../outside': sha}, {'_internal/aardwolf/CON': sha},
                      {'_internal/aardwolf/colon:stream': sha}, {'_internal/aardwolf/bad.py': '0' * 64}):
            digest = write(dict(files, **extra))
            with self.assertRaises(updates.UpdateError):
                desktop_component.install_windows_archive(archive, root, version=self.version,
                                                         edition='community', sha256=digest)
            self.assertFalse(destination.exists())
            self.assertFalse(list(root.glob('.decklab-desktop-*')))
        mismatch = write(files, edition='internal')
        for digest in (mismatch, '0' * 64):
            with self.assertRaises(updates.UpdateError):
                desktop_component.install_windows_archive(archive, root, version=self.version,
                                                         edition='community', sha256=digest)
        digest = write(files)
        with mock.patch.object(updates, 'UPDATE_CONFIG_ROOT', root / '_internal'), \
                mock.patch.object(updates, 'platform_name', return_value='windows'), \
                mock.patch.object(updates, 'open_github', side_effect=AssertionError('unexpected online check')):
            self.assertEqual(updates.main(['--desktop-archive', str(archive), '--sha256', digest]), 0)
        self.assertEqual((destination / '_internal/desktop-runtime/freerdp/library.dll').read_bytes(), data)
        with self.assertRaises(updates.UpdateError):
            desktop_component.install_windows_archive(archive, root, version=self.version,
                                                     edition='community', sha256=digest)

    def test_web_component_management_accepts_only_local_owner_and_exact_version(self):
        get = '/api/components/desktop'
        install = get + '/install'
        with protected_connection() as fixture, \
                mock.patch.object(updates, 'open_nexus', side_effect=lambda *_: io.BytesIO(json.dumps(self.release).encode())), \
                mock.patch.object(updates, 'platform_name', return_value='linux'):
            launch = fixture.control.open_update_installer = mock.Mock(return_value='install-started')
            local = {'Origin': fixture.url}
            self.assertEqual(api_request(fixture.url, get, fixture.token)[0], 403)
            code, view = api_request(fixture.url, get, fixture.owner_token)
            self.assertEqual((code, view['needed'], view['local_install'], view['package']['name']),
                             (200, True, True, self.name))
            for credential, payload, headers, status in [
                    (fixture.token, {'version': self.version}, local, 403),
                    (fixture.owner_token, {'version': self.version}, {}, 403),
                    (fixture.owner_token, {'version': self.version, 'url': 'https://example.test'}, local, 400),
                    (fixture.owner_token, {'version': '0.0.1'}, local, 409)]:
                self.assertEqual(api_request(fixture.url, install, credential, payload, headers=headers)[0], status)
            launch.assert_not_called()
            self.assertEqual(api_request(fixture.url, install, fixture.owner_token, {'version': self.version},
                                        headers=local)[0], 200)
            launch.assert_called_once_with(self.version, desktop=True)
