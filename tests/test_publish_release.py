from copy import deepcopy
from hashlib import sha256
import json
from pathlib import Path
from tempfile import TemporaryDirectory
from types import SimpleNamespace
import unittest
from unittest.mock import Mock, patch

from tools import publish_release as release


class PublishReleaseTests(unittest.TestCase):
    def test_one_dmg_per_channel_no_public_receipt_or_parallel_mac_channel(self):
        version = '1.2.4'
        image = release.updates.package_name('darwin', version)
        self.assertEqual(image, 'decklab-1.2.4-macos-arm64.dmg')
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
                                   ('darwin', image)]:
                    path = directory / file
                    path.write_bytes(b'MZ' + (edition + kind).encode())
                    entries[kind] = release.release_file(path)
            (args.community / release.RECEIPT).write_bytes(b'{}')
            public, private = pair['assets'].values()
            for edition in ('community', 'internal'):
                (getattr(args, edition) / 'decklab-1.2.4-macos-arm64-complete.zip').write_bytes(b'build input')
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
            checksums = (root / release.CHECKSUM_MANIFEST).read_text()
            self.assertIn(public['darwin']['sha256'], checksums)
            self.assertNotIn(private['darwin']['sha256'], checksums)
            self.assertNotIn(release.RECEIPT, checksums)
            self.assertNotIn('.zip', checksums)
            self.assertEqual(sorted(a['name'] for a in draft['assets']),
                             sorted([release.CHECKSUM_MANIFEST, *(a['name'] for a in public.values())]))
            self.assertEqual(len(nexus.verify_asset.call_args_list), len(private))
            for row in private.values():
                nexus.verify_asset.assert_any_call('v1.2.4/' + row['name'], row, args.internal / row['name'])
            writes = {call.args[0]: json.loads(call.args[1]) for call in nexus.write_manifest.call_args_list}
            self.assertEqual(set(writes), {'latest.json', 'v1.2.4/release.json', 'v1.2.4/changelog.json'})
            self.assertEqual(writes['latest.json'], writes['v1.2.4/release.json'])
            packages = {k: private[k] for k in ('darwin', 'linux', 'windows')}
            self.assertEqual(writes['latest.json']['packages'], packages)
            self.assertEqual(writes['latest.json']['default_installers'], packages)
            self.assertNotIn('darwin', writes['latest.json']['components'])
            self.assertFalse(any(call.args[0].startswith('macos/') for call in nexus.read.call_args_list))

    def test_tag_workflow_keeps_windows_evidence_outside_release_assets(self):
        workflow = (release.ROOT / '.github/workflows/release.yml').read_text()
        self.assertIn('--windows-receipt ../packages/' + release.RECEIPT, workflow)
        self.assertNotIn(release.RECEIPT, workflow.split('assets=(', 1)[1].split('for asset in', 1)[0])
        self.assertIn('sha256sum "${assets[@]}" | LC_ALL=C sort -k2', workflow)
        self.assertIn('"${assets[@]}" SHA256SUMS.txt', workflow)

    def test_only_complete_the_generated_draft_after_each_confirmed_step(self):
        tag, notes = 'v1.19.217', 'Test release\n'
        with TemporaryDirectory() as tmp:
            root = Path(tmp)
            paths, public = {}, {}
            for kind in ('windows', 'linux', 'center', 'darwin'):
                name = release.updates.package_name(kind, tag[1:]) or 'center.tar.gz'
                paths[name] = root / name
                paths[name].write_bytes(b'MZ' + kind.encode())
                public[kind] = release.release_file(paths[name])
            manifest = release.CHECKSUM_MANIFEST
            image = public['darwin']['name']
            expected = {row['name']: row for row in public.values()}
            paths[manifest] = root / manifest
            paths[manifest].write_bytes(release.checksum_bytes(expected))
            expected[manifest] = release.release_file(paths[manifest])
            notes_file = root / 'notes.md'
            notes_file.write_text(release.github_notes(tag, public, notes))
            simple = {key: row for key, row in public.items() if key != 'darwin'}
            before = {row['name']: row for row in simple.values()}
            original = release.checksum_bytes(before)
            before[manifest] = dict(name=manifest, size=len(original), sha256=sha256(original).hexdigest())

            def draft(files, body):
                return dict(id=123, name='DeckLab ' + tag, tag_name=tag, draft=True, prerelease=False, body=body,
                            assets=[dict(name=row['name'], size=row['size'], state='uploaded',
                                         digest='sha256:' + row['sha256']) for row in files.values()])

            body = release.github_notes(tag, simple, notes).replace('\n', '\r\n').rstrip()
            phases = [draft(before, body), draft({**before, image: expected[image]}, body),
                      draft(expected, body), draft(expected, notes_file.read_text())]
            calls = [('release', 'upload', tag, str(paths[image])),
                     ('release', 'upload', tag, str(paths[manifest]), '--clobber'),
                     ('release', 'edit', tag, '--notes-file', str(notes_file))]

            def complete(initial):
                return release.complete_mac_draft(initial, tag, public, notes, expected, paths, notes_file)

            # An upload can reach GitHub even if the CLI loses the reply.
            for i in range(3):
                with (patch.object(release, 'release_info', side_effect=phases[i:]),
                      patch.object(release, 'gh', return_value=SimpleNamespace(returncode=1)) as gh):
                    done = complete(phases[i])
                    self.assertEqual([c.args for c in gh.call_args_list], calls[i:])
                    release.verify_github_assets(done, expected, root, paths[manifest])

            for change in (dict(body='edited'), dict(id=124), dict(draft=False), dict(prerelease=True)):
                with (patch.object(release, 'release_info', return_value={**phases[1], **change}),
                      patch.object(release, 'gh') as gh, self.assertRaises(ValueError)):
                    complete(phases[1])
                gh.assert_not_called()
            for change in (dict(name='renamed'), dict(tag_name='v1.19.218'), dict(prerelease=True)):
                with (patch.object(release, 'release_info', side_effect=[phases[2], {**phases[3], **change}]),
                      patch.object(release, 'gh') as gh, self.assertRaisesRegex(ValueError, 'confirm')):
                    complete(phases[2])
                self.assertEqual([c.args for c in gh.call_args_list], calls[-1:])
            for digest in (None, public['windows']['sha256'], 'sha256:' + '0' * 63):
                altered = deepcopy(phases[0])
                altered['assets'][0]['digest'] = digest
                with self.assertRaisesRegex(ValueError, 'SHA-256'):
                    release.mac_draft_steps(altered, tag, public, notes, expected)
            for index in (0, -1):
                altered = deepcopy(phases[0])
                altered['assets'][index]['size'] += 1
                with self.assertRaisesRegex(ValueError, 'differs from'):
                    release.mac_draft_steps(altered, tag, public, notes, expected)
            with (patch.object(release, 'release_info', return_value=phases[0]),
                  patch.object(release, 'gh') as gh, self.assertRaisesRegex(ValueError, 'confirm')):
                complete(phases[0])
            self.assertEqual([c.args for c in gh.call_args_list], calls[:1])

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
