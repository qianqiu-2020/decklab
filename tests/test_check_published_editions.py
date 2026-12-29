import hashlib
import io
import json
from pathlib import Path
import sys
import tempfile
import unittest
from contextlib import redirect_stdout
from unittest.mock import Mock, patch
from urllib.error import HTTPError

from tools.release_inputs import updates
from tools.check_published_editions import verify_both_downloads, verify_download
from tools.check_published_editions import audit_channel, audit_macos, main, read_candidate, read_release, summarize
from tools.ubuntu_offline import OFFLINE_ASSETS, offline_names


class PublishedEditionTests(unittest.TestCase):
    version = '1.2.3'
    base = 'https://updates.example.test/repository/software/decklab'
    commit = 'e' * 40

    def metadata(self, version=None):
        version = version or self.version
        return {'schema': 1, 'edition': 'internal', 'version': version, 'packages': {
            platform: {'name': updates.package_name(platform, version), 'size': 1024, 'sha256': 'a' * 64}
            for platform in ('linux', 'windows')}}

    def response(self, obj):
        return io.BytesIO(json.dumps(obj).encode())

    def public_release_with_aliases(self, assets):
        aliases = [{**item, 'name': updates.GITHUB_INSTALLER_ALIASES[kind]} for kind, item in assets.items()]
        return {'tag_name': 'v' + self.version, 'draft': False, 'prerelease': False, 'assets': [
            {'name': item['name'], 'size': item['size'], 'state': 'uploaded', 'digest': 'sha256:' + item['sha256'],
             'browser_download_url': f'{updates.PROJECT}/releases/download/v{self.version}/' + item['name']}
            for item in (*assets.values(), *aliases)]}

    def test_dmg_uses_the_same_channel_root_and_download_checks_as_other_platforms(self):
        version = '1.19.217'
        data = self.metadata(version)
        name = updates.package_name('darwin', version)
        self.assertEqual(name, 'decklab-1.19.217-macos-arm64.dmg')
        blobs = {name: b'dmg'}
        for item in data['packages'].values():
            blobs[item['name']] = item['name'].encode()
            item.update(size=len(blobs[item['name']]), sha256=hashlib.sha256(blobs[item['name']]).hexdigest())
        data['packages']['darwin'] = dict(name=name, size=3, sha256=hashlib.sha256(b'dmg').hexdigest())
        data['default_installers'] = dict(data['packages'])
        prefix = self.base + '/v' + version + '/'
        latest = self.base + '/latest.json'
        target = prefix + 'release.json'

        def opener(url):
            if url in (latest, target):
                return self.response(data)
            self.assertTrue(url.startswith(prefix))
            return io.BytesIO(blobs[url[len(prefix):]])

        result = audit_channel(latest, target, opener, self.base, version, data['packages'], downloads=True)
        self.assertEqual(result['candidate_asset_differences'], [])
        self.assertEqual(result['downloads']['darwin']['status'], 'verified')
        self.assertEqual(set(result['downloads']), {'linux', 'windows', 'darwin'})
        for bad in ({'size': True}, {'sha256': None}, {'name': 'other.dmg'}):
            with patch.dict(data['packages']['darwin'], bad):
                self.assertEqual(read_release(target, opener, self.base)['status'], 'invalid_metadata')
        with patch.dict(data, default_installers={}):
            self.assertEqual(read_release(target, opener, self.base)['status'], 'invalid_metadata')
        with patch.dict(blobs, {name: b'bad'}):
            mismatch = audit_channel(latest, target, opener, self.base, version, data['packages'], downloads=True)
            self.assertEqual(mismatch['downloads']['darwin']['status'], 'verification_failed')

        public = {'tag_name': 'v' + version, 'draft': False, 'prerelease': False, 'assets': [
            {'name': row['name'], 'size': row['size'], 'state': 'uploaded', 'digest': 'sha256:' + row['sha256'],
             'browser_download_url': f'{updates.PROJECT}/releases/download/v{version}/' + row['name']}
            for row in data['packages'].values()]}
        public['assets'][-1]['digest'] = 'sha256:' + 'e' * 64

        def read_public():
            return read_release('tag', lambda _: self.response(public))

        record = read_public()
        self.assertEqual(record['assets']['darwin']['name'], name)
        channels = {'internal': result, 'community': {'requested': record, 'latest': record}}
        self.assertEqual(summarize(channels, version)['result'], 'both_current')
        with patch.dict(record['assets'], darwin=data['packages']['darwin']):
            self.assertEqual(summarize(channels, version)['result'], 'artifact_mismatch')
        for extra in ('windows-install-verification.json', 'decklab-1.19.217-macos-arm64-complete.zip',
                      'other.dmg', name):
            with patch.dict(public, assets=[*public['assets'], dict(public['assets'][-1], name=extra)]):
                self.assertEqual(read_public()['status'], 'invalid_metadata')

        # A stale checksum row is also a broken download even if the attachment is gone.
        download = f'{updates.PROJECT}/releases/download/v{version}/'
        listings = [row['digest'][7:] + '  ' + row['name'] for row in public['assets']]
        for stale in ('windows-install-verification.json', 'decklab-1.19.217-macos-arm64-complete.zip'):
            raw = ('\n'.join([*listings, 'e' * 64 + '  ' + stale]) + '\n').encode()
            entry = dict(name='SHA256SUMS.txt', size=len(raw), state='uploaded',
                         digest='sha256:' + hashlib.sha256(raw).hexdigest(),
                         browser_download_url=download + 'SHA256SUMS.txt')
            with patch.dict(public, assets=[*public['assets'], entry]):
                def fetch(url):
                    if url in ('latest', 'tag'):
                        return self.response(public)
                    return io.BytesIO(raw if url.endswith('SHA256SUMS.txt') else blobs[url[len(download):]])

                audit = audit_channel('latest', 'tag', fetch, None, version, None, downloads=True)
                self.assertEqual(audit['published_checksum']['status'], 'entry_mismatch')
                self.assertEqual(audit['published_checksum']['unexpected'], [stale])

    def test_dmg_pair_must_include_independent_edition_evidence(self):
        data = self.metadata()['packages']
        data['center'] = {}
        mac = {'channel_sha256': '1' * 64, 'menu_sha256': '2' * 64, 'dmg_source_sha256': '3' * 64,
               'payload_sha256': {'community': '4' * 64, 'internal': '5' * 64}}
        images = {role: dict(name=updates.package_name('darwin', self.version), size=19, sha256=digest * 64)
                  for role, digest in [('community', '6'), ('internal', '7')]}
        report = dict(schema=1, version=self.version, application_matches=True, public_commit=self.commit, macos=mac,
                      assets={role: dict(data, darwin=row) for role, row in images.items()})
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp) / 'candidate.json'

            def read():
                path.write_text(json.dumps(report))
                return read_candidate(path, self.version)

            self.assertEqual(read()['macos'], mac)
            for field in mac:
                with self.subTest(field=field), patch.dict(mac, {field: None}), self.assertRaises(ValueError):
                    read()
            with patch.dict(report['assets']['internal'], darwin=images['community']), self.assertRaises(ValueError):
                read()
            with patch.dict(report, macos_internal={}), self.assertRaises(ValueError):
                read()
            del report['assets']['internal']['darwin']
            with self.assertRaises(ValueError):
                read()

    def test_macos_zip_and_independent_channel_are_both_verified(self):
        name = f'decklab-{self.version}-macos-arm64-complete.zip'
        assets = self.metadata()['packages']
        release = self.public_release_with_aliases(assets)
        item = dict(name=name, size=3, sha256=hashlib.sha256(b'zip').hexdigest())
        release['assets'].append(dict(name=name, state='uploaded', size=3, digest='sha256:' + item['sha256'],
                                      browser_download_url=f'{updates.PROJECT}/releases/download/v{self.version}/{name}'))
        result = read_release('latest', lambda _: self.response(release))
        self.assertEqual(result['assets']['darwin'], item)
        release['assets'].append(release['assets'][-1])
        self.assertEqual(read_release('latest', lambda _: self.response(release))['status'], 'invalid_metadata')
        current = dict(self.metadata(), packages={'darwin': item}, channel_sha256='a' * 64)
        expected = dict(asset=item, channel_sha256=current['channel_sha256'])
        prefix = self.base + '/macos/'
        sources = {prefix + 'latest.json': current, prefix + 'v1.2.3/release.json': current}
        payload = prefix + 'v1.2.3/' + name

        def check(content):
            def opener(url):
                return io.BytesIO(content) if url == payload else self.response(sources[url])
            return audit_macos(self.base, opener, self.version, expected, True)['status']

        self.assertEqual(check(b'zip'), 'verified')
        self.assertEqual(check(b'bad'), 'download_verification_failed')
        sources[prefix + 'latest.json'] = self.metadata()
        self.assertEqual(check(b'zip'), 'artifact_mismatch')

    def test_apple_dmg_and_zip_are_verified_separately_on_both_channels(self):
        name = f'decklab-{self.version}-macos-arm64-complete.zip'
        archive = dict(name=name, size=3, sha256=hashlib.sha256(b'zip').hexdigest())
        image = dict(name=Path(name).with_suffix('.dmg').name, size=3, sha256=hashlib.sha256(b'dmg').hexdigest())
        release = self.public_release_with_aliases(self.metadata()['packages'])
        for item in (image, archive):
            link = f'{updates.PROJECT}/releases/download/v{self.version}/{item["name"]}'
            release['assets'].append(dict(name=item['name'], size=3, state='uploaded',
                                          digest='sha256:' + item['sha256'], browser_download_url=link))
            response = read_release('latest', lambda _: self.response(release))
            if item == image:
                self.assertEqual(response['status'], 'invalid_metadata')
        self.assertEqual(response['assets']['darwin-dmg'], image)
        self.assertEqual(response['assets']['darwin'], archive)
        zip_only = {key: row for key, row in response['assets'].items() if key != 'darwin-dmg'}
        audit = audit_channel('latest', 'tag', lambda _: self.response(release), None, self.version, zip_only)
        self.assertEqual(audit['candidate_asset_differences'], ['darwin-dmg'])
        for changed in ({'size': True}, {'digest': 'invalid'}, {'name': 'unexpected.dmg'},
                        {'browser_download_url': 'https://example.test/file'}, {'state': 'new'}):
            with self.subTest(changed=changed), patch.dict(release['assets'][-2], changed):
                self.assertEqual(read_release('latest', lambda _: self.response(release))['status'], 'invalid_metadata')
        release['assets'].append(release['assets'][-2])
        self.assertEqual(read_release('latest', lambda _: self.response(release))['status'], 'invalid_metadata')

        latest = self.base + '/macos/latest.json'
        prefix = self.base + '/macos/v' + self.version + '/'
        current = dict(self.metadata(), packages={'darwin': archive}, channel_sha256='c' * 64,
                       default_installers={'darwin': image})
        expected = dict(asset=archive, dmg=image, channel_sha256=current['channel_sha256'])
        payloads = {prefix + name: b'zip', prefix + image['name']: b'dmg'}

        def opener(url):
            if url in (latest, prefix + 'release.json'):
                return self.response(current)
            return io.BytesIO(payloads[url])

        check = audit_macos(self.base, opener, self.version, expected, True)
        self.assertEqual(check['status'], 'verified')
        self.assertEqual(check['download']['sha256'], archive['sha256'])
        self.assertEqual(check['dmg_download']['sha256'], image['sha256'])
        with patch.dict(payloads, {prefix + image['name']: b'bad'}):
            self.assertEqual(audit_macos(self.base, opener, self.version, expected, True)['status'],
                             'download_verification_failed')
        for key, value in [('packages', {'darwin': image}), ('default_installers', {'darwin': archive}),
                           ('default_installers', None)]:
            with self.subTest(key=key), patch.dict(current, {key: value}):
                self.assertEqual(audit_macos(self.base, opener, self.version, expected, False)['status'],
                                 'artifact_mismatch')

    def test_real_update_urls_and_digests_required_for_public_assets(self):
        assets = [{'name': item['name'], 'state': 'uploaded', 'digest': 'sha256:' + item['sha256'],
                   'browser_download_url': f'{updates.PROJECT}/releases/download/v{self.version}/' + item['name'],
                   'size': item['size']} for item in self.metadata()['packages'].values()]
        data = {'tag_name': 'v' + self.version, 'draft': False, 'prerelease': False, 'assets': assets}
        result = read_release('url', lambda _: self.response(data), requested=self.version)
        self.assertEqual(result['assets'], self.metadata()['packages'])
        assets[0]['browser_download_url'] = 'https://example.test/other'
        self.assertEqual(read_release('url', lambda _: self.response(data))['missing_installers'], ['linux'])
        data['draft'] = True
        self.assertEqual(read_release('url', lambda _: self.response(data))['status'], 'not_formal')

    def test_center_archive_is_recognized_by_both_channels(self):
        from tools.build_go_fleet_center import archive_name

        private = self.metadata()
        public = self.public_release_with_aliases(private['packages'])
        for name in (archive_name(self.version), f'decklab-center-{self.version}.pyz'):
            item = {'name': name, 'size': 4096, 'sha256': 'b' * 64}
            attachment = {'name': name, 'size': item['size'], 'state': 'uploaded', 'digest': 'sha256:' + item['sha256'],
                          'browser_download_url': f'{updates.PROJECT}/releases/download/v{self.version}/{name}'}
            with self.subTest(name=name):
                private['center'] = item
                tagged = {**public, 'assets': [*public['assets'], attachment]}
                self.assertEqual(read_release('test', lambda _: self.response(private), self.base)['assets']['center'], item)
                self.assertEqual(read_release('test', lambda _: self.response(tagged))['assets']['center'], item)
                tagged['assets'].append(attachment)
                self.assertEqual(read_release('test', lambda _: self.response(tagged))['status'], 'invalid_metadata')

    def test_release_without_duplicate_installers_passes_candidate_comparison(self):
        assets = self.metadata()['packages']
        release = self.public_release_with_aliases(assets)
        release['assets'] = [entry for entry in release['assets'] if entry['name'] in
                             {asset['name'] for asset in assets.values()}]
        result = audit_channel('latest', 'tag', lambda _: self.response(release), None, self.version, assets)
        self.assertTrue(result['latest_matches_versioned_assets'])
        self.assertEqual(result['candidate_asset_differences'], [])
        self.assertNotIn('installer_alias_differences', result)

    def test_readback_uses_versioned_urls_and_rejects_different_binary_bytes(self):
        data = self.metadata()
        package_bytes = {'linux': b'apk fixture', 'windows': b'exe fixture', 'linux-station': b'station fixture'}
        data['components'] = {'linux-station': {'name': updates.component_name('linux-station', self.version)}}
        assets = {**data['packages'], **data['components']}
        for kind, asset in assets.items():
            raw = package_bytes[kind]
            asset.update(size=len(raw), sha256=hashlib.sha256(raw).hexdigest())
        public = self.public_release_with_aliases(assets)
        metadata = {'community': public, 'internal': data}
        channels = {}
        for edition, descriptor in metadata.items():
            base = self.base if edition == 'internal' else None
            prefix = (f'{self.base}/v{self.version}/' if base else
                      f'{updates.PROJECT}/releases/download/v{self.version}/')
            payloads = {} if base else {
                f'{updates.PROJECT}/releases/latest/download/{updates.GITHUB_INSTALLER_ALIASES[kind]}': raw
                for kind, raw in package_bytes.items()}
            payloads.update({prefix + asset['name']: package_bytes[kind] for kind, asset in assets.items()})
            if edition == 'internal':
                payloads[prefix + assets['linux-station']['name']] = b'x' * assets['linux-station']['size']
            opener = Mock(side_effect=lambda url: self.response(descriptor)
                          if url in ('latest', 'tag') else io.BytesIO(payloads[url]))
            channels[edition] = audit_channel('latest', 'tag', opener, base, self.version, assets, downloads=True)
            self.assertEqual([call.args[0] for call in opener.call_args_list], ['latest', 'tag', *payloads])
            self.assertEqual(channels[edition]['candidate_asset_differences'], [])
            self.assertEqual(channels[edition]['downloads']['windows'], {**assets['windows'], 'status': 'verified'})
        self.assertEqual(channels['community']['installer_alias_downloads']['linux-station'], {
            **assets['linux-station'], 'name': updates.GITHUB_INSTALLER_ALIASES['linux-station'], 'status': 'verified'})
        self.assertEqual(channels['internal']['downloads']['linux-station']['status'], 'verification_failed')
        self.assertEqual(summarize(channels, self.version)['result'], 'download_verification_failed')

    def test_latest_alias_must_match_both_attachment_metadata_and_download(self):
        contents = {kind: kind.encode() for kind in updates.GITHUB_INSTALLER_ALIASES}
        assets = {kind: {'name': (updates.component_name(kind, self.version) if kind.endswith('-station')
                                  else updates.package_name(kind, self.version)),
                         'size': len(raw), 'sha256': hashlib.sha256(raw).hexdigest()}
                  for kind, raw in contents.items()}
        data = self.public_release_with_aliases(assets)
        missing = updates.GITHUB_INSTALLER_ALIASES['windows-station']
        alias = next(item for item in data['assets'] if item['name'] == missing)
        data['assets'].remove(alias)
        old = audit_channel('latest', 'tag', lambda _: self.response(data), None, self.version, assets)
        self.assertEqual(old['installer_alias_differences'], ['windows-station'])
        self.assertEqual(summarize({'community': old}, self.version)['result'], 'artifact_mismatch')

        data['assets'].append(alias)
        latest_urls = {f'{updates.PROJECT}/releases/latest/download/{name}': contents[kind]
                       for kind, name in updates.GITHUB_INSTALLER_ALIASES.items()}
        canonical_urls = {f'{updates.PROJECT}/releases/download/v{self.version}/{item["name"]}': contents[kind]
                          for kind, item in assets.items()}
        latest_urls[f'{updates.PROJECT}/releases/latest/download/{missing}'] = b'x' * alias['size']
        payloads = {**latest_urls, **canonical_urls}
        latest = audit_channel('latest', 'tag', lambda url: self.response(data) if url in ('latest', 'tag')
                               else io.BytesIO(payloads[url]), None, self.version, assets, downloads=True)
        self.assertEqual(latest['installer_alias_differences'], [])
        self.assertEqual(latest['downloads']['windows-station']['status'], 'verified')
        self.assertEqual(latest['installer_alias_downloads']['windows-station']['status'], 'verification_failed')
        self.assertEqual(summarize({'community': latest}, self.version)['result'], 'download_verification_failed')

    def test_published_checksum_entries_must_match_installer_and_alias_metadata(self):
        contents = {'linux': b'deb fixture', 'windows': b'exe fixture'}
        assets = {kind: {'name': updates.package_name(kind, self.version),
                         'size': len(raw), 'sha256': hashlib.sha256(raw).hexdigest()}
                  for kind, raw in contents.items()}
        release = self.public_release_with_aliases(assets)
        prefix = f'{updates.PROJECT}/releases/download/v{self.version}/'
        sums_url = prefix + 'SHA256SUMS.txt'
        aliases = {item['name']: item['digest'][7:] for item in release['assets']}
        lines = [digest + '  ' + name for name, digest in aliases.items()]

        def audit(manifest, *, altered_after_publish=False, missing=False, pinned=False):
            descriptor = {**release, 'assets': release['assets'][:]}
            payloads = {prefix + asset['name']: contents[kind] for kind, asset in assets.items()}
            payloads.update({f'{updates.PROJECT}/releases/latest/download/{updates.GITHUB_INSTALLER_ALIASES[kind]}': raw
                             for kind, raw in contents.items()})
            if not missing:
                raw = ('\n'.join(manifest) + '\n').encode()
                descriptor['assets'].append(dict(name='SHA256SUMS.txt', size=len(raw), state='uploaded',
                                                 digest='sha256:' + hashlib.sha256(raw).hexdigest(),
                                                 browser_download_url=sums_url))
                payloads[sums_url] = b'x' * len(raw) if altered_after_publish else raw
            if pinned:
                api = updates.LATEST.split('/releases/', 1)[0] + '/git/'
                payloads[api + 'ref/tags/v' + self.version] = json.dumps({
                    'ref': 'refs/tags/v' + self.version, 'object': {'sha': 'a' * 40, 'type': 'tag'}}).encode()
                payloads[api + 'tags/' + 'a' * 40] = json.dumps({
                    'tag': 'v' + self.version, 'sha': 'a' * 40,
                    'object': {'sha': self.commit, 'type': 'commit'}}).encode()
            return audit_channel('latest', 'tag', lambda url: self.response(descriptor) if url in ('latest', 'tag')
                                 else io.BytesIO(payloads[url]), None, self.version, assets, downloads=True,
                                 public_commit=self.commit if pinned else None)

        verified = audit(lines)
        self.assertEqual(verified['published_checksum']['status'], 'verified')
        self.assertEqual(verified['published_checksum']['entries_checked'], 4)
        self.assertEqual(audit(lines, altered_after_publish=True)['published_checksum']['status'], 'verification_failed')
        self.assertEqual(audit(lines + [lines[0]])['published_checksum']['status'], 'invalid_entries')
        bad = audit(lines[:-2] + ['f' * 64 + lines[-1][64:]])
        self.assertEqual(bad['published_checksum']['missing'], [updates.GITHUB_INSTALLER_ALIASES['linux']])
        self.assertEqual(bad['published_checksum']['digest_differences'], [updates.GITHUB_INSTALLER_ALIASES['windows']])
        self.assertEqual(summarize({'community': bad}, self.version)['result'], 'download_verification_failed')
        legacy = audit(lines, missing=True)
        self.assertNotIn('published_checksum', legacy)
        required = audit(lines, missing=True, pinned=True)
        self.assertEqual(required['published_checksum']['status'], 'missing_or_invalid_metadata')
        self.assertEqual(summarize({'community': required}, self.version)['result'], 'download_verification_failed')

    def test_published_assets_require_the_reviewed_annotated_tag_with_a_candidate(self):
        assets = self.metadata()['packages']
        public = self.public_release_with_aliases(assets)
        internal = audit_channel('latest', 'release', lambda _: self.response(self.metadata()),
                                 self.base, self.version, assets)
        api = updates.LATEST.split('/releases/', 1)[0] + '/git/'
        tag = 'v' + self.version
        tag_oid = 'a' * 40
        ref = {'ref': 'refs/tags/' + tag, 'object': {'type': 'tag', 'sha': tag_oid}}
        annotation = {'sha': tag_oid, 'tag': tag, 'object': {'type': 'commit', 'sha': self.commit}}
        urls = ['latest', 'release', api + 'ref/tags/' + tag, api + 'tags/' + tag_oid]

        def audit(*metadata):
            opener = Mock(side_effect=[self.response(public), self.response(public), *metadata])
            community = audit_channel('latest', 'release', opener, None, self.version, assets,
                                      public_commit=self.commit)
            self.assertEqual(community['candidate_asset_differences'], [])
            result = summarize({'community': community, 'internal': internal}, self.version)
            return community['public_tag'], result['result'], [call.args[0] for call in opener.call_args_list]

        evidence, result, requested = audit(self.response(ref), self.response(annotation))
        self.assertEqual(evidence, {'tag': tag, 'status': 'verified', 'expected_commit': self.commit,
                                    'commit': self.commit, 'tag_object': tag_oid})
        self.assertEqual(result, 'both_current')
        self.assertEqual(requested, urls)

        annotation['object']['sha'] = 'b' * 40
        evidence, result, _ = audit(self.response(ref), self.response(annotation))
        self.assertEqual(evidence['status'], 'commit_mismatch')
        self.assertEqual(evidence['commit'], 'b' * 40)
        self.assertEqual(result, 'artifact_mismatch')

        ref['object'] = {'type': 'commit', 'sha': self.commit}
        evidence, result, requested = audit(self.response(ref))
        self.assertEqual(evidence['status'], 'not_annotated')
        self.assertEqual(result, 'artifact_mismatch')
        self.assertEqual(requested, urls[:3])

        evidence, result, _ = audit(HTTPError(urls[2], 403, 'denied', {}, io.BytesIO()))
        self.assertEqual(evidence['http_status'], 403)
        self.assertEqual(result, 'check_failed')

    def test_pair_verifies_each_published_url_once_and_retries_only_the_transient_failure(self):
        version = '1.19.224'
        urls = {'community': f'{updates.PROJECT}/releases/download/v{version}/',
                'internal': f'{self.base}/v{version}/'}
        bodies, channels = {}, {}
        for edition, prefix in urls.items():
            assets = {}
            for kind in ('windows', 'linux', 'darwin'):
                name = updates.package_name(kind, version)
                data = bodies[prefix + name] = (edition + name).encode()
                assets[kind] = dict(name=name, size=len(data), sha256=hashlib.sha256(data).hexdigest())
            release = dict(status='published', version=version, assets=assets)
            channels[edition] = dict(latest=release, requested=release, latest_matches_versioned_assets=True,
                                     candidate_asset_differences=[])
        public = channels['community']
        public['public_tag'] = dict(status='verified')
        target = public['requested']
        name = 'SHA256SUMS.txt'
        manifest = urls['community'] + name
        data = bodies[manifest] = ''.join(f"{a['sha256']}  {a['name']}\n" for a in target['assets'].values()).encode()
        target['checksum_manifest'] = dict(name=name, size=len(data), sha256=hashlib.sha256(data).hexdigest())
        retry = urls['internal'] + target['assets']['windows']['name']
        seen = []

        def get(url):
            seen.append(url)
            if url == retry and seen.count(url) == 1:
                raise HTTPError(url, 503, 'busy', {}, io.BytesIO())
            return io.BytesIO(bodies[url])

        with patch.object(updates, 'open_github', get):
            with patch.dict(public, candidate_asset_differences=['windows']), self.assertRaises(ValueError):
                verify_both_downloads(channels, version, self.base, get)
            self.assertEqual(seen, [])
            with patch.dict(bodies, {manifest: b'invalid'}):
                verify_both_downloads(channels, version, self.base, get)
            self.assertEqual(seen, [manifest])
            self.assertEqual(summarize(channels, version)['result'], 'download_verification_failed')
            public.pop('published_checksum')
            seen.clear()
            verify_both_downloads(channels, version, self.base, get)
        self.assertEqual(seen[0], manifest)
        self.assertCountEqual(seen, [*bodies, retry])
        self.assertEqual(summarize(channels, version)['result'], 'both_current')
        self.assertEqual(channels['internal']['downloads']['windows']['attempts'], 2)
        for state in channels.values():
            self.assertEqual(set(state['downloads']), {'windows', 'linux', 'darwin'})

    def test_bad_bytes_and_permanent_failures_are_not_retried(self):
        item = dict(name='a.exe', size=2, sha256=hashlib.sha256(b'ok').hexdigest())
        cases = ((io.BytesIO(b'no'), 'verification_failed', 1),
                 (HTTPError('a.exe', 404, 'missing', {}, io.BytesIO()), 'request_error', 1),
                 (TimeoutError(), 'request_error', 2))
        for response, status, count in cases:
            get = Mock(side_effect=[response] * count)
            row = verify_download(item, get, '', retry=True)
            self.assertEqual(row['status'], status)
            self.assertEqual(get.call_count, count)

    def test_missing_download_fails_even_when_release_and_candidate_match(self):
        data = self.metadata()
        missing = HTTPError(self.base + '/missing', 404, 'not found', {}, io.BytesIO())
        opener = Mock(side_effect=[self.response(data), self.response(data), missing,
                                   io.BytesIO(b'overpublished' * 1024)])
        result = audit_channel('latest', 'tag', opener, self.base, self.version, data['packages'], downloads=True)
        self.assertEqual(result['downloads']['linux']['http_status'], 404)
        self.assertEqual(result['downloads']['windows']['status'], 'verification_failed')
        self.assertNotIn(self.base, json.dumps(result))
        self.assertEqual(summarize({'internal': result}, self.version)['result'], 'download_verification_failed')

    def test_external_driver_attachments_use_normal_readback_and_require_both_matching_editions(self):
        data = self.metadata()
        drivers = (*updates.MODBUS_COMPONENTS, *updates.ESPHOME_BOARD_COMPONENTS)
        data['components'] = {role: {'name': updates.component_name(role, self.version), 'size': 414,
                                     'sha256': 'b' * 64} for role in drivers}
        public = {'tag_name': 'v' + self.version, 'draft': False, 'prerelease': False, 'assets': [
            {'name': asset['name'], 'size': asset['size'], 'state': 'uploaded', 'digest': 'sha256:' + asset['sha256'],
             'browser_download_url': f'{updates.PROJECT}/releases/download/v{self.version}/' + asset['name']}
            for asset in (*data['packages'].values(), *data['components'].values())]}
        first = read_release('public', lambda _: self.response(public))
        second = read_release('internal', lambda _: self.response(data), self.base)
        self.assertEqual(first['assets'], second['assets'])
        channels = {'community': {'latest': first, 'requested': first},
                    'internal': {'latest': second, 'requested': second}}
        self.assertEqual(summarize(channels, self.version)['result'], 'both_current')
        data['components']['linux-modbus-driver']['sha256'] = 'a' * 64
        del data['components']['windows-modbus-driver']
        del data['components']['linux-esphome-board-driver']
        channels['internal']['requested'] = read_release('internal', lambda _: self.response(data), self.base)
        report = summarize(channels, self.version)
        self.assertEqual(report['result'], 'artifact_mismatch')
        self.assertEqual(report['shared_modbus_differences'], list(updates.MODBUS_COMPONENTS))
        self.assertEqual(report['shared_esphome_board_driver_differences'], ['linux-esphome-board-driver'])

    def test_ubuntu_offline_metadata_binds_public_urls_and_shared_assets(self):
        data = self.metadata()
        names = offline_names(self.version)
        data['components'] = {role: {'name': names[key], 'size': 1196807684 if key == 'hermes' else 150,
                                     'sha256': 'b' * 64} for key, role in OFFLINE_ASSETS.items()}
        public = {'tag_name': 'v' + self.version, 'draft': False, 'prerelease': False, 'assets': [
            {'name': asset['name'], 'size': asset['size'], 'state': 'uploaded', 'digest': 'sha256:' + asset['sha256'],
             'browser_download_url': f'{updates.PROJECT}/releases/download/v{self.version}/' + asset['name']}
            for asset in (*data['packages'].values(), *data['components'].values())]}
        data['components'][OFFLINE_ASSETS['manifest']]['sha256'] = 'c' * 64
        first = read_release('public', lambda _: self.response(public))
        second = read_release('internal', lambda _: self.response(data), self.base)
        self.assertEqual(first['assets'][OFFLINE_ASSETS['hermes']]['size'], 1196807684)
        self.assertNotEqual(first['assets'][OFFLINE_ASSETS['manifest']], second['assets'][OFFLINE_ASSETS['manifest']])
        channels = {'community': {'latest': first, 'requested': first},
                    'internal': {'latest': second, 'requested': second}}
        self.assertEqual(summarize(channels, self.version)['result'], 'both_current')

        internal_apt = data['components'][OFFLINE_ASSETS['apt']]
        internal_apt['sha256'] = 'f' * 64
        channels['internal']['requested'] = read_release('internal', lambda _: self.response(data), self.base)
        report = summarize(channels, self.version)
        self.assertEqual(report['result'], 'artifact_mismatch')
        self.assertEqual(report['shared_ubuntu_offline_differences'], [OFFLINE_ASSETS['apt']])

        installer = next(asset for asset in public['assets'] if asset['name'] == names['installer'])
        installer['browser_download_url'] = 'https://example.test/unversioned'
        self.assertEqual(read_release('public', lambda _: self.response(public))['status'], 'invalid_metadata')
        del data['components'][OFFLINE_ASSETS['installer']]
        self.assertEqual(read_release('internal', lambda _: self.response(data), self.base)['status'], 'invalid_metadata')
        data['components'] = {OFFLINE_ASSETS['hermes']: data['components'][OFFLINE_ASSETS['hermes']]}
        self.assertEqual(read_release('internal', lambda _: self.response(data), self.base)['status'], 'published')

    def test_complete_installer_kit_reads_three_files_and_matches_each_candidate(self):
        private = self.metadata()
        names = offline_names(self.version)
        private['components'] = {OFFLINE_ASSETS[key]: {'name': names[key], 'size': 150, 'sha256': 'b' * 64}
                                 for key in ('apt', 'manifest', 'installer')}
        expected = {**private['packages'], **private['components']}
        public = {'tag_name': 'v' + self.version, 'draft': False, 'prerelease': False, 'assets': [
            {**item, 'state': 'uploaded', 'digest': 'sha256:' + item['sha256'],
             'browser_download_url': f'{updates.PROJECT}/releases/download/v{self.version}/' + item['name']}
            for item in expected.values()]}

        def audit():
            return {'community': audit_channel('latest', 'tag', lambda _: self.response(public),
                                               None, self.version, expected),
                    'internal': audit_channel('latest', 'tag', lambda _: self.response(private),
                                              self.base, self.version, expected)}

        channels = audit()
        self.assertEqual(summarize(channels, self.version)['result'], 'both_current')
        for channel in channels.values():
            self.assertEqual(channel['requested']['assets'], expected)
        # Per-edition installers can differ, but each must match its approved candidate.
        installer = OFFLINE_ASSETS['installer']
        private['components'][installer] = {**expected[installer], 'sha256': 'c' * 64}
        channels = audit()
        self.assertEqual(channels['internal']['candidate_asset_differences'], [installer])
        self.assertEqual(summarize(channels, self.version)['result'], 'artifact_mismatch')
        private['components'][installer] = expected[installer]
        hermes = OFFLINE_ASSETS['hermes']
        private['components'][hermes] = {'name': names['hermes'], 'size': 150, 'sha256': 'd' * 64}
        self.assertEqual(summarize(audit(), self.version)['shared_ubuntu_offline_differences'], [hermes])
        public['assets'].pop()
        self.assertEqual(audit()['community']['requested']['status'], 'invalid_metadata')

    def test_ubuntu_offline_candidate_requires_both_complete_sets(self):
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp) / 'report.json'
            standard = {role: {} for role in ('linux', 'windows', 'center', 'linux-station', 'linux-desktop',
                                              'windows-station', 'windows-desktop')}
            offline = {role: {'sha256': 'b' * 64} for role in OFFLINE_ASSETS.values()}
            assets = {edition: {**standard, **offline} for edition in ('community', 'internal')}
            assets['internal'][OFFLINE_ASSETS['manifest']] = {'sha256': 'c' * 64}

            def read_candidates():
                path.write_text(json.dumps({'schema': 1, 'version': self.version, 'application_matches': True,
                                            'public_commit': self.commit, 'assets': assets}))
                return read_candidate(path, self.version)['assets']

            self.assertEqual(read_candidates(), assets)
            hermes = OFFLINE_ASSETS['hermes']
            assets['internal'][hermes] = {'sha256': 'd' * 64}
            with self.assertRaisesRegex(ValueError, 'complete Ubuntu offline kits'):
                read_candidates()
            del assets['internal'][hermes]
            with self.assertRaisesRegex(ValueError, 'complete Ubuntu offline kits'):
                read_candidates()
            del assets['community'][hermes]
            self.assertEqual(read_candidates(), assets)
            del assets['internal'][OFFLINE_ASSETS['installer']]
            with self.assertRaisesRegex(ValueError, 'complete Ubuntu offline kits'):
                read_candidates()

    def test_reading_latest_and_version_independently_detects_asset_mismatch(self):
        old = self.metadata()
        old['packages']['linux']['sha256'] = 'b' * 64
        channel = audit_channel('latest', 'release', Mock(side_effect=[self.response(old), self.response(self.metadata())]),
                                self.base, self.version, old['packages'])
        self.assertEqual(channel['candidate_asset_differences'], ['linux'])
        self.assertFalse(channel['latest_matches_versioned_assets'])
        result = summarize({'community': channel, 'internal': channel}, self.version)
        self.assertEqual(result['result'], 'artifact_mismatch')

    def test_recognized_attachment_absent_from_candidate_fails_formal_readback(self):
        data = self.metadata()
        assets = data['packages']
        roles = ['linux-desktop', 'windows-desktop']
        data['components'] = {role: {'name': updates.component_name(role, self.version),
                                     'size': 512, 'sha256': 'b' * 64} for role in roles}
        community = audit_channel('latest', 'release', lambda _: self.response(self.public_release_with_aliases(assets)),
                                  None, self.version, assets)
        opener = lambda _: self.response(data)
        internal = audit_channel('latest', 'release', opener, self.base, self.version, assets)
        self.assertTrue(internal['latest_matches_versioned_assets'])
        self.assertEqual(internal['candidate_asset_differences'], roles)
        self.assertEqual(summarize({'community': community, 'internal': internal}, self.version)['result'],
                         'artifact_mismatch')

        approved = audit_channel('latest', 'release', opener, self.base, self.version,
                                 {**assets, **data['components']})
        self.assertEqual(summarize({'community': community, 'internal': approved}, self.version)['result'],
                         'both_current')

    def test_mixed_versions_and_partial_publication_are_distinct(self):
        latest = self.metadata('1.2.1')
        missing = HTTPError('https://example.test/private', 404, 'not found', {}, io.BytesIO())
        first = audit_channel('latest', 'release', Mock(side_effect=[self.response(latest), missing]), self.base,
                              self.version, None)
        other = audit_channel('latest', 'release', Mock(side_effect=[self.response(self.metadata()),
                                                                    self.response(self.metadata())]), self.base,
                              self.version, None)
        result = summarize({'community': first, 'internal': other}, self.version)
        self.assertEqual(result['result'], 'partially_published')
        self.assertEqual(result['latest_comparison'], 'different')
        self.assertEqual(result['latest_versions'], {'community': '1.2.1', 'internal': '1.2.3'})
        self.assertEqual(summarize({'community': other, 'internal': other}, self.version)['result'], 'both_current')
        first['requested'] = other['requested']
        self.assertEqual(summarize({'community': first, 'internal': other}, self.version)['result'], 'published_not_current')

    def test_request_or_version_error_does_not_report_absence_or_leak_sites(self):
        errors = [HTTPError(self.base, 403, 'denied', {}, io.BytesIO()), TimeoutError(self.base)]
        for error in errors:
            item = read_release('url', Mock(side_effect=error), self.base)
            self.assertEqual(item['status'], 'request_error')
            self.assertNotIn('example.test', json.dumps(item))
            self.assertEqual(summarize({'internal': {'requested': item, 'latest': item}}, self.version)['result'],
                             'check_failed')
        result = read_release('url', lambda _: self.response(self.metadata()), self.base, requested='2.0.0')
        self.assertEqual(result['status'], 'wrong_version')

    def test_paired_candidate_version_and_full_asset_set_required(self):
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp) / 'report.json'
            path.write_text(json.dumps({'schema': 1, 'version': self.version, 'application_matches': True,
                                        'public_commit': self.commit, 'assets': {'community': {}, 'internal': {}}}))
            with self.assertRaisesRegex(ValueError, 'complete distributions'):
                read_candidate(path, self.version)
            with self.assertRaisesRegex(ValueError, 'requested version'):
                read_candidate(path, '2.0.0')

    def test_mac_candidates_must_be_paired_and_distinct(self):
        assets = {role: {} for role in ('linux', 'windows', 'center')}
        mac = dict(name=f'decklab-{self.version}-macos-arm64-complete.zip', size=12, sha256='a' * 64)
        report = dict(schema=1, version=self.version, application_matches=True, public_commit=self.commit,
                      assets={'community': assets, 'internal': assets.copy()},
                      macos_internal=dict(asset=mac, channel_sha256='b' * 64))
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp) / 'report.json'
            path.write_text(json.dumps(report))
            with self.assertRaisesRegex(ValueError, 'Missing community Mac'):
                read_candidate(path, self.version)
            assets['darwin'] = mac
            path.write_text(json.dumps(report))
            with self.assertRaisesRegex(ValueError, 'own edition'):
                read_candidate(path, self.version)
            assets['darwin'] = dict(mac, sha256='c' * 64)
            path.write_text(json.dumps(report))
            self.assertEqual(read_candidate(path, self.version)['macos_internal']['asset'], mac)
            image = dict(mac, name=Path(mac['name']).with_suffix('.dmg').name, sha256='d' * 64)
            private = report['macos_internal']
            private.update(dmg=image, menu_sha256='e' * 64, dmg_source_sha256='f' * 64)
            path.write_text(json.dumps(report))
            with self.assertRaisesRegex(ValueError, 'two distinct Mac DMGs'):
                read_candidate(path, self.version)
            assets['darwin-dmg'] = dict(image, sha256='1' * 64)
            path.write_text(json.dumps(report))
            self.assertEqual(read_candidate(path, self.version)['macos_internal']['dmg'], image)
            for wrong in (dict(dmg=None), dict(menu_sha256=None), dict(dmg_source_sha256='x' * 64),
                          dict(dmg=assets['darwin-dmg']), dict(dmg=dict(image, name=mac['name']))):
                with self.subTest(invalid=list(wrong)), patch.dict(private, wrong):
                    path.write_text(json.dumps(report))
                    with self.assertRaisesRegex(ValueError, 'two distinct Mac DMGs'):
                        read_candidate(path, self.version)

    def test_complete_candidates_require_a_full_set_of_optional_profiles(self):
        report = {'schema': 1, 'version': self.version, 'application_matches': True, 'public_commit': self.commit}
        assets = {role: {} for role in ('linux', 'windows', 'center')}
        report['assets'] = {'community': assets, 'internal': assets.copy()}
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp) / 'report.json'
            path.write_text(json.dumps(report))
            self.assertEqual(read_candidate(path, self.version)['assets'], report['assets'])
            report['assets']['internal']['linux-station'] = {}
            path.write_text(json.dumps(report))
            with self.assertRaisesRegex(ValueError, 'complete distributions'):
                read_candidate(path, self.version)

    def test_cli_verifies_github_downloads_and_uses_nexus_release_metadata(self):
        published = {'status': 'published', 'version': self.version, 'assets': self.metadata()['packages']}
        state = {'latest': published, 'requested': published}
        with (patch.object(sys, 'argv', ['check', '--version', self.version, '--internal-config', '.',
                                         '--verify-downloads']),
              patch.object(updates, 'packaged_update_channel', return_value={'nexus_base': self.base}),
              patch('tools.check_published_editions.audit_channel', return_value=state) as audit,
              redirect_stdout(io.StringIO())):
            self.assertEqual(main(), 0)
        self.assertEqual(audit.call_count, 2)
        by_base = {call.args[3]: call for call in audit.call_args_list}
        github, nexus = by_base[None], by_base[self.base]
        self.assertTrue(github.kwargs['downloads'])
        self.assertFalse(nexus.kwargs.get('downloads', False))

    def test_candidate_with_matching_assets_must_pass_public_source_comparison(self):
        assets = {role: {} for role in ('linux', 'windows', 'center', 'linux-station', 'linux-desktop',
                                        'windows-station', 'windows-desktop')}
        report = {'schema': 1, 'version': self.version, 'assets': {'community': assets, 'internal': assets}}
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp) / 'report.json'
            for comparison in ({}, {'application_matches': False}, {'application_matches': 1}):
                with self.subTest(comparison=comparison):
                    path.write_text(json.dumps({**report, **comparison}))
                    with self.assertRaisesRegex(ValueError, 'match the public source'):
                        read_candidate(path, self.version)
            report['application_matches'] = True
            for malformed in (None, self.commit[:12], 'A' * 40):
                path.write_text(json.dumps({**report, 'public_commit': malformed}))
                with self.assertRaisesRegex(ValueError, 'full reviewed public commit'):
                    read_candidate(path, self.version)
            path.write_text(json.dumps({**report, 'public_commit': self.commit}))
            self.assertEqual(read_candidate(path, self.version), {
                'assets': report['assets'], 'public_commit': self.commit,
                'sha256': hashlib.sha256(path.read_bytes()).hexdigest()})

    def test_only_the_explicit_installation_supplies_the_internal_ca(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            updates.write_packaged_update_channel(root, self.base)
            (root / updates.UPDATE_CHANNEL).write_text(json.dumps({'nexus_base': self.base, 'nexus_ca': True}))
            with patch.object(updates.ssl, 'create_default_context') as context, patch.object(updates, 'build_opener'):
                updates.open_nexus(self.base + '/latest.json', self.base, config_root=root)
                context.assert_called_once_with(cafile=str(root / updates.NEXUS_CA_FILE))
