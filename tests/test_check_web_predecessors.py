import contextlib
import copy
import io
import json
from pathlib import Path
import tempfile
import unittest
from unittest.mock import Mock, patch
from urllib.error import HTTPError

from decklab_core import updates
from tools.check_web_predecessors import check_channel, main
from tools.verify_release import web_predecessor_installer_name


class WebPredecessorChecks(unittest.TestCase):
    candidate = '1.20.1'
    community = '1.19.120'
    internal = '1.20.0'
    commit = 'a' * 40
    nexus = 'https://updates.example.test/repository/software/decklab'

    def receipt(self, edition, platform, profile, predecessor):
        return {
            'schema': 1, 'platform': platform, 'edition': edition, 'profile': profile,
            'public_source_commit': self.commit,
            'base': {'station_version': predecessor, 'edition': edition,
                     'collector_build_id': '1' * 64, 'agent_build_id': '1' * 64},
            'predecessor_installer': {'name': web_predecessor_installer_name(platform, profile, predecessor),
                                      'size': 4096, 'sha256': ('c' if edition == 'community' else 'd') * 64},
            'archive': {'name': updates.component_name(platform + '-web-assets', self.candidate),
                        'size': 1024, 'sha256': '3' * 64},
            'metadata': {'name': updates.component_name(platform + '-web-assets-metadata', self.candidate),
                         'size': 512, 'sha256': '4' * 64},
        }

    def releases(self, edition, rows, version):
        packages = {platform: {'name': updates.package_name(platform, version), 'size': 4096, 'sha256': '6' * 64}
                    for platform in ('linux', 'windows')}
        stations = {}
        for platform, row in rows.items():
            reference = row['predecessor_installer']
            if row['profile'] == 'complete':
                packages[platform] = reference
            else:
                stations[platform + '-station'] = reference
        if edition == 'internal':
            return {'schema': 1, 'edition': edition, 'version': version, 'packages': packages, 'components': stations}
        return {'tag_name': 'v' + version, 'draft': False, 'prerelease': False, 'assets': [
            {'name': asset['name'], 'size': asset['size'], 'state': 'uploaded', 'digest': 'sha256:' + asset['sha256'],
             'browser_download_url': f'{updates.PROJECT}/releases/download/v{version}/' + asset['name']}
            for asset in (*packages.values(), *stations.values())]}

    @staticmethod
    def response(document):
        return io.BytesIO(json.dumps(document).encode())

    def test_public_stale_receipt_for_an_older_formal_release_fails_without_reading_the_stale_tag(self):
        row = self.receipt('community', 'linux', 'complete', '1.19.50')
        latest = self.releases('community', {}, self.community)
        opener = Mock(side_effect=[self.response(latest)])
        result = check_channel({'linux': row}, opener)
        opener.assert_called_once_with(updates.LATEST)
        self.assertEqual(result['platforms']['linux']['status'], 'not_current')
        self.assertEqual(result['latest_version'], self.community)

    def test_nexus_latest_and_versioned_metadata_must_agree_with_the_verified_base(self):
        row = self.receipt('internal', 'linux', 'station', self.internal)
        rows = {'linux': row}
        latest = self.releases('internal', rows, self.internal)
        tag = copy.deepcopy(latest)
        tag['components']['linux-station']['sha256'] = '9' * 64

        cases = (
            (latest, latest, 'verified'),
            (latest, tag, 'channel_metadata_differs'),
            (tag, tag, 'installer_differs'),
            (latest, {**tag, 'components': {}}, 'installer_missing'),
            (latest, {**tag, 'version': '1.12.0'}, 'versioned_release_unavailable'),
        )
        for channel, versioned, expected in cases:
            with self.subTest(expected=expected):
                opener = Mock(side_effect=[self.response(channel), self.response(versioned)])
                check = check_channel(rows, opener, self.nexus)
                self.assertEqual(check['platforms']['linux']['status'], expected)
                self.assertEqual([call.args[0] for call in opener.call_args_list],
                                 [self.nexus + '/latest.json', self.nexus + f'/v{self.internal}/release.json'])
                self.assertNotIn(self.nexus, json.dumps(check))

    def test_draft_or_unreadable_current_release_cannot_establish_a_predecessor(self):
        release = self.releases('community', {}, self.community)
        release['draft'] = True
        row = self.receipt('community', 'windows', 'complete', self.community)
        draft = check_channel({'windows': row}, Mock(return_value=self.response(release)))
        self.assertEqual(draft['latest_status'], 'not_formal')
        self.assertEqual(draft['platforms'], {})
        missing = HTTPError(updates.LATEST, 404, 'Not Found', {}, None)
        unavailable = check_channel({'windows': row}, Mock(side_effect=missing))
        self.assertEqual(unavailable['latest_status'], 'not_found')
        self.assertEqual(unavailable['platforms'], {})

    def test_complete_preflight_is_channel_specific_and_requires_all_platform_proofs(self):
        editions = {'community': self.community, 'internal': self.internal}
        channel_data = {}
        with tempfile.TemporaryDirectory() as directory:
            args = ['--version', self.candidate, '--public-source-commit', self.commit, '--internal-config', directory]
            for edition, version in editions.items():
                rows = {platform: self.receipt(edition, platform, profile, version)
                        for platform, profile in (('linux', 'station'), ('windows', 'complete'))}
                flag = '--web-predecessor' if edition == 'community' else '--internal-web-predecessor'
                for platform, row in rows.items():
                    path = Path(directory, f'{edition}-{platform}.json')
                    path.write_text(json.dumps(row), encoding='utf-8')
                    args.extend([flag, str(path)])
                channel_data[edition] = self.releases(edition, rows, version)

            with (patch.object(updates, 'open_github', side_effect=lambda _: self.response(channel_data['community'])),
                  patch.object(updates, 'open_nexus', side_effect=lambda *a, **k: self.response(channel_data['internal'])),
                  patch.object(updates, 'packaged_update_channel', return_value={'nexus_base': self.nexus}),
                  contextlib.redirect_stdout(io.StringIO()) as stdout,
                  contextlib.redirect_stderr(io.StringIO()) as stderr):
                self.assertEqual(main(args), 0)
                result = json.loads(stdout.getvalue())
                self.assertEqual(result['result'], 'verified')
                self.assertEqual(result['public_source_commit'], self.commit)
                for edition, version in editions.items():
                    self.assertEqual(result['channels'][edition]['latest_version'], version)
                    self.assertEqual(set(result['channels'][edition]['platforms']), {'linux', 'windows'})
                with self.assertRaises(SystemExit) as missing:
                    main(args[:-2])
                self.assertEqual(missing.exception.code, 2)
                self.assertIn('requires Linux and Windows', stderr.getvalue())

                # Same filename and byte length, but the candidate used the other edition's installer.
                private = Path(directory, 'internal-windows.json')
                row = json.loads(private.read_text(encoding='utf-8'))
                row['predecessor_installer']['sha256'] = 'c' * 64
                private.write_text(json.dumps(row), encoding='utf-8')
                stdout.truncate(0)
                stdout.seek(0)
                self.assertEqual(main(args), 1)
                result = json.loads(stdout.getvalue())
                self.assertEqual(result['result'], 'predecessor_unverified')
                self.assertEqual(result['channels']['internal']['platforms']['windows']['status'], 'installer_differs')


if __name__ == '__main__':
    unittest.main()
