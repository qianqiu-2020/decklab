import json
from pathlib import Path
from tempfile import TemporaryDirectory
from types import SimpleNamespace
import unittest
from unittest.mock import Mock, patch

from tools import publish_release as release


class PublishReleaseTests(unittest.TestCase):
    def test_dmg_release_keeps_zip_updates_and_channels_separate(self):
        version = '1.2.4'
        name = release.updates.package_name('darwin', version)
        image = Path(name).with_suffix('.dmg').name
        with TemporaryDirectory() as tmp:
            root = Path(tmp)
            args = SimpleNamespace(version=version, community=root / 'community', internal=root / 'internal',
                                   internal_config=root / 'config')
            pair = {'assets': {}}
            for edition in ('community', 'internal'):
                directory = getattr(args, edition)
                directory.mkdir()
                entries = pair['assets'][edition] = {}
                for kind, file in [('linux', 'linux.deb'), ('windows', 'setup.exe'), ('center', 'center.tar.gz'),
                                   ('darwin', name), ('darwin-dmg', image)]:
                    path = directory / file
                    path.write_bytes(b'MZ' + (edition + kind).encode())
                    entries[kind] = release.release_file(path)
            (args.community / release.RECEIPT).write_bytes(b'{}')
            public, private = pair['assets'].values()
            mac = pair['macos_internal'] = dict(asset=private.pop('darwin'), dmg=private.pop('darwin-dmg'),
                                                channel_sha256='c' * 64)
            nexus = Mock()
            nexus.read.return_value = None, {}
            draft = dict(draft=True, prerelease=False, tag_name='v' + version, html_url='https://example.test',
                         assets=[], body='')

            def github(*command, **options):
                if command[1] == 'create':
                    notes = command.index('--notes-file') + 1
                    draft['body'] = Path(command[notes]).read_text()
                    for value in command[notes + 1:]:
                        row = release.release_file(Path(value))
                        draft['assets'].append(dict(name=row['name'], size=row['size'], state='uploaded',
                                                    digest='sha256:' + row['sha256']))
                elif command[1] == 'edit':
                    draft['draft'] = False

            with (patch.object(release, 'Nexus', return_value=nexus), patch.object(release, 'ensure_tag'),
                  patch.object(release, 'release_info', side_effect=[None, draft, draft]),
                  patch.object(release, 'gh', side_effect=github), patch('subprocess.check_output', return_value='[]')):
                release.publish(args, pair, 'e' * 40, 'notes', b'{}', root)
            self.assertIn('/' + image + ')', draft['body'])
            self.assertNotIn('/' + name + ')', draft['body'])
            checksums = (root / release.CHECKSUM_MANIFEST).read_text()
            for kind in ('darwin', 'darwin-dmg'):
                self.assertIn(public[kind]['sha256'], checksums)
            for key in ('asset', 'dmg'):
                row = mac[key]
                nexus.verify_asset.assert_any_call('macos/v1.2.4/' + row['name'], row, args.internal / row['name'])
                self.assertNotIn(row['sha256'], checksums)
            writes = {call.args[0]: json.loads(call.args[1]) for call in nexus.write_manifest.call_args_list}
            self.assertEqual(writes['macos/latest.json'], writes['macos/v1.2.4/release.json'])
            self.assertEqual(writes['macos/latest.json']['packages'], {'darwin': mac['asset']})
            self.assertEqual(writes['macos/latest.json']['default_installers'], {'darwin': mac['dmg']})
            self.assertNotIn('darwin', writes['latest.json']['packages'])
            self.assertNotIn('darwin-dmg', writes['latest.json']['components'])

    def test_mac_channel_may_only_advance_from_the_checked_manifest(self):
        version = '1.2.4'
        server = Mock()
        files = {}
        server.read.side_effect = lambda path: (files.get(path), {'etag': 'old'})
        asset = dict(name=release.updates.package_name('darwin', version), size=12, sha256='a' * 64)
        mac = dict(asset=asset, channel_sha256='c' * 64)

        def prepare():
            return release.prepare_macos(server, version, mac, 'notes', b'{}')

        prefix, staged, (data, before, condition) = prepare()
        self.assertIsNone(before)
        self.assertEqual(condition, {'If-None-Match': '*'})
        self.assertEqual(prefix, 'macos/v1.2.4/')
        self.assertEqual(json.loads(data)['packages'], {'darwin': asset})
        files.update({path: value for path, (value, _) in staged.items()})
        files['macos/latest.json'] = data
        self.assertEqual(prepare()[2], (data, data, {'If-Match': 'old'}))
        files['macos/latest.json'] = b'{}'
        with self.assertRaises(ValueError):
            prepare()
        files.clear()
        files[prefix + 'release.json'] = b'{}'
        with self.assertRaises(ValueError):
            prepare()
        server.put.assert_not_called()

    def test_versioned_changes_are_bounded_and_exclude_unreleased_content(self):
        body = '## [1.2.4] - 2026-01-02\n\n### Fixed\n\n- 示例\n\n## [1.2.3] - 2026-01-01\n\n- Earlier'
        raw = '## [Unreleased]\n\n- Later\n\n' + body + '\n\n[1.2.3]: https://example.test/old\n'
        self.assertEqual(json.loads(release.internal_changelog('1.2.4', raw)),
                         {'schema': 1, 'version': '1.2.4', 'changelog': body})
        with self.assertRaises(ValueError):
            release.internal_changelog('1.2.5', raw)
        with self.assertRaises(ValueError):
            release.internal_changelog('1.2.4', body + 'x' * (512 * 1024))

    def test_internal_default_installers_follow_verified_profiles(self):
        assets = {role: {'name': role, 'size': 10, 'sha256': '1' * 64}
                  for role in ('linux', 'windows', 'center', 'linux-station')}
        manifest = json.loads(release.internal_manifest('1.19.181', assets, 'release notes\n'))
        self.assertEqual(manifest['packages'], {role: assets[role] for role in ('linux', 'windows')})
        self.assertEqual(manifest['default_installers'],
                         {'linux': assets['linux-station'], 'windows': assets['windows']})
        self.assertEqual(manifest['components'], {'linux-station': assets['linux-station']})

    def test_fast_compressed_internal_installers_are_refused(self):
        def pair(linux, windows):
            community = {'linux': {'size': 54347650}, 'windows': {'size': 56631554}}
            return {'assets': {'community': community, 'internal': {'linux': {'size': linux}, 'windows': {'size': windows}}}}
        release.check_compression_parity(pair(54500000, 57900000))
        with self.assertRaisesRegex(ValueError, 'linux installer is 129%.*--release-compression'):
            release.check_compression_parity(pair(69876958, 57900000))
        with self.assertRaisesRegex(ValueError, 'windows installer is 150%.*-FastCompression'):
            release.check_compression_parity(pair(54500000, 85063442))

    def test_only_the_matching_embedded_runtime_is_accounted_for(self):
        from tools.verify_release import measure_titanx

        with TemporaryDirectory() as temp:
            runtime = Path(temp)
            (runtime / 'edge').write_bytes(b'edge' * 8192)
            (runtime / 'unrelated').write_bytes(b'unrelated' * 1024)
            row = measure_titanx(runtime, ['edge'])
            self.assertEqual((row['files'], row['bytes']), (1, 32768))
            self.assertLess(row['xz_bytes'], row['bytes'])
            self.assertEqual(row, measure_titanx(runtime, ['edge']))

        for platform in ('linux', 'windows'):
            package = {'size': 110 + row['xz_bytes'], 'sha256': '2' * 64}
            pair = {'assets': {'community': {platform: {'size': 100}}, 'internal': {platform: package}}}
            with self.assertRaisesRegex(ValueError, 'compression'):
                release.check_compression_parity(pair)
            pair['embedded_titanx'] = {platform: dict(row, installer_sha256=package['sha256'])}
            release.check_compression_parity(pair)
            package['size'] += 10
            with self.assertRaisesRegex(ValueError, 'compression'):
                release.check_compression_parity(pair)
            package['sha256'] = '3' * 64
            with self.assertRaisesRegex(ValueError, 'measurement'):
                release.check_compression_parity(pair)
            package['sha256'] = '2' * 64
            pair['embedded_titanx'][platform]['xz_bytes'] = package['size']
            with self.assertRaisesRegex(ValueError, 'measurement'):
                release.check_compression_parity(pair)

    def test_nexus_reuses_an_attachment_using_server_sha_without_downloading(self):
        nexus = object.__new__(release.Nexus)
        nexus.base = release.urlsplit('https://example.test/repository/releases/decklab')
        nexus.repository = 'releases'
        nexus.prefix = 'decklab'
        row = {'name': 'package.deb', 'size': 123, 'sha256': '1' * 64}
        relative = 'v1.19.181/package.deb'
        asset = {'path': 'decklab/' + relative, 'checksum': {'sha256': row['sha256']}}
        with patch.object(nexus, 'request', side_effect=[
            (b'', {'content-length': '123'}), (json.dumps({'items': [asset]}).encode(), {})
        ]) as request:
            nexus.verify_asset(relative, row, Path('missing-and-unneeded.deb'))
        self.assertEqual([call.args[0] for call in request.call_args_list], ['HEAD', 'GET'])
        self.assertIn('/service/rest/v1/search/assets?', request.call_args.args[1])

    def test_github_refuses_missing_or_different_attachments(self):
        release_data = {'tag_name': 'v1.19.181', 'prerelease': False, 'assets': []}
        expected = {'package.deb': {'name': 'package.deb', 'size': 123, 'sha256': '1' * 64}}
        with TemporaryDirectory() as directory, self.assertRaisesRegex(ValueError, 'package.deb'):
            release.verify_github_assets(release_data, expected, Path(directory), Path('unused'))


if __name__ == '__main__':
    unittest.main()
