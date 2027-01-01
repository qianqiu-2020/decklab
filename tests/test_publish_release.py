from copy import deepcopy
from hashlib import sha256
import json
from pathlib import Path
import shutil
import subprocess
from tempfile import TemporaryDirectory
from textwrap import dedent
from types import SimpleNamespace
import unittest
from unittest.mock import Mock, patch

from tools import publish_community, publish_release as release


class PublishReleaseTests(unittest.TestCase):
    def test_retry_only_transient_metadata_failures(self):
        broken = release.subprocess.CalledProcessError(1, 'gh', stderr='gh: unexpected EOF')
        denied = release.subprocess.CalledProcessError(1, 'gh', stderr='gh: denied (HTTP 403)')
        row = dict(id=8, tag_name='v1.2.3')
        with (patch.object(release.subprocess, 'check_output', side_effect=[broken, json.dumps(row), denied]) as get,
              patch.object(release.time, 'sleep') as pause):
            self.assertEqual(release.release_info('v1.2.3'), row)
            with self.assertRaisesRegex(ValueError, '403'):
                release.release_info('v1.2.3')
            self.assertEqual(get.call_count, 3)
            pause.assert_called_once_with(1)
        with (patch.object(release.subprocess, 'check_output', side_effect=broken) as get,
              patch.object(release.time, 'sleep')):
            with self.assertRaisesRegex(ValueError, 'EOF'):
                release.tagged_run('v1.2.3', 'a' * 40)
            self.assertEqual(get.call_count, 3)

    def test_preflight_queries_the_actual_latest_tag_only(self):
        with patch.object(release, 'github_metadata') as fetch:
            for current in (None, {'tagName': 'v1.2.3'}, {'tagName': 'v1.2.4'}):
                fetch.return_value = {'data': {'repository': {'latestRelease': current}}}
                release.check_latest_version('1.2.4')
            self.assertEqual(fetch.call_args.args[:2], ('api', 'graphql'))
            self.assertIn('latestRelease { tagName }', fetch.call_args.args[-1])
            self.assertNotIn('assets', fetch.call_args.args[-1])
            fetch.return_value = {'data': {'repository': {'latestRelease': {'tagName': 'v1.2.10'}}}}
            with self.assertRaisesRegex(ValueError, 'already points'):
                release.check_latest_version('1.2.4')

    def test_lookup_draft_fetches_only_its_own_attachment_list(self):
        tag = 'v1.2.3'
        row = dict(id=8, tag_name=tag, draft=True)
        missing = release.subprocess.CalledProcessError(1, 'gh', stderr='not found (HTTP 404)')

        def page(name, more=False):
            entries = dict(nodes=[dict(databaseId=8, tagName=name)], pageInfo=dict(hasNextPage=more))
            return dict(data=dict(repository=dict(releases=entries)))

        pages = [page('v1.2.2', True), page(tag)]
        with patch.object(release.subprocess, 'check_output',
                          side_effect=[missing, json.dumps(pages), json.dumps(row)]) as query:
            self.assertEqual(release.release_info(tag), row)
            lookup = query.call_args_list[1].args[0]
            self.assertIn('--paginate', lookup)
            self.assertIn('nodes {tagName databaseId}', lookup[-1])
            self.assertNotIn('assets', lookup[-1])
            self.assertTrue(query.call_args.args[0][-1].endswith('/releases/8'))
        for result in ([], [page(tag, True)], [page(tag, True), page(tag)], [{'errors': ['unavailable']}]):
            with patch.object(release.subprocess, 'check_output', side_effect=[missing, json.dumps(result)]):
                with self.assertRaises(ValueError):
                    release.release_info(tag)
        with patch.object(release.subprocess, 'check_output', side_effect=[missing, json.dumps([page('old')])]):
            self.assertIsNone(release.release_info(tag))
        for changed in (dict(row, tag_name='v1.0.0'), dict(row, id=7)):
            with patch.object(release.subprocess, 'check_output', return_value=json.dumps(changed)):
                with self.assertRaisesRegex(ValueError, 'different release'):
                    release.release_info(tag, 8)

    def test_wait_only_for_release_metadata_without_repeating_downloads(self):
        version = '1.2.3'
        current = dict(status='published', version=version)
        missing = dict(status='not_found')
        old = dict(status='published', version='1.2.2')
        stale = dict(result='partially_published', channels={
            'internal': dict(requested=current, latest=current),
            'community': dict(requested=missing, latest=old)})
        lag = deepcopy(stale)
        lag['result'] = 'published_not_current'
        lag['channels']['community']['requested'] = current
        good = SimpleNamespace(returncode=0, stdout='{}')

        def result(state):
            return SimpleNamespace(returncode=1, stdout=json.dumps(state))

        cmd = ['audit', '--verify-both-downloads']
        with (patch.object(release.subprocess, 'run', side_effect=[result(stale), result(lag), good]) as run,
              patch.object(release.time, 'sleep') as wait):
            self.assertIs(release.readback(cmd, version), good)
            self.assertEqual(wait.call_count, 2)
            self.assertEqual([call.args[0] for call in run.call_args_list], [cmd, cmd, cmd])
        newer = deepcopy(lag)
        newer['channels']['community']['latest']['version'] = '1.2.4'
        fetched = deepcopy(stale)
        fetched['channels']['internal']['downloads'] = {}
        for state, command in [(newer, cmd), (fetched, cmd), (stale, ['audit', '--verify-downloads']),
                               (dict(stale, result='artifact_mismatch'), cmd),
                               (dict(stale, result='download_verification_failed'), cmd)]:
            with (patch.object(release.subprocess, 'run', return_value=result(state)) as run,
                  patch.object(release.time, 'sleep') as wait):
                self.assertEqual(release.readback(command, version).returncode, 1)
                run.assert_called_once()
                wait.assert_not_called()

    def test_existing_annotated_tag_and_main_use_one_git_query(self):
        commit = 'd' * 40
        tag = 'v1.2.3'
        refs = f'{commit}\trefs/heads/main\n{"c"*40}\trefs/tags/{tag}'
        with (patch.object(release, 'git', return_value=refs) as git,
              patch.object(release.subprocess, 'run'),
              patch.object(release, 'read_public_tag', return_value={'status': 'verified'}) as lookup):
            release.ensure_tag(tag, commit, create=False)
            git.assert_called_once_with('ls-remote', 'github', 'refs/heads/main', 'refs/tags/' + tag)
            lookup.assert_called_once()
            lookup.reset_mock()
            release.ensure_tag(tag, commit, create=False, verified_object='c' * 40)
            with self.assertRaisesRegex(ValueError, 'changed'):
                release.ensure_tag(tag, commit, create=False, verified_object='a' * 40)
            lookup.assert_not_called()

    def workflow_release(self, version='1.19.224'):
        tag, commit = 'v' + version, 'f' * 40
        run = dict(path='.github/workflows/release.yml', id=41, head_branch=tag, head_sha=commit,
                   status='completed', event='push', conclusion='success',
                   run_started_at='2026-01-02T12:00:00Z', updated_at='2026-01-02T12:05:00Z')
        names = {role: release.updates.package_name(role, version) for role in ('linux', 'windows', 'darwin')}
        names['center'] = release.center_archive_name(version)
        if version == '1.19.226':
            names['arch'] = 'decklab-1.19.226-1-x86_64.pkg.tar.zst'
        names.update({role: release.updates.component_name(role, version) for role in release.OPTIONAL_COMPONENTS})
        public = {role: dict(name=name, size=len(name) + 2, sha256=sha256(b'MZ' + name.encode()).hexdigest())
                  for role, name in names.items()}
        data = release.checksum_bytes({item['name']: item for item in public.values()})
        rows = [*public.values(), dict(name=release.CHECKSUM_MANIFEST, size=len(data), sha256=sha256(data).hexdigest())]
        bot = {'login': 'github-actions[bot]'}
        draft = dict(id=9, tag_name=tag, name='DeckLab ' + tag, author=bot, draft=True, prerelease=False,
                     body=release.github_notes(tag, public, 'notes'), html_url='https://example.test/release',
                     assets=[dict(id=i, name=row['name'], state='uploaded', size=row['size'], uploader=bot,
                                  created_at=run['run_started_at'], updated_at=run['updated_at'],
                                  digest='sha256:' + row['sha256']) for i, row in enumerate(rows, 1)])
        return version, commit, public, run, draft

    def test_tag_job_promotes_only_its_checked_draft_and_rechecks_on_lost_response(self):
        version, commit, public, run, draft = self.workflow_release('1.19.226')
        env = dict(GITHUB_REPOSITORY=release.REPO, GITHUB_REF='refs/tags/v' + version,
                   GITHUB_SHA=commit, GITHUB_EVENT_NAME='push', GITHUB_RUN_ID=str(run['id']))
        current = dict(run, status='in_progress', conclusion=None)
        formal = dict(draft, draft=False)
        annotation = dict(status='verified', tag_object='b' * 40)
        with (TemporaryDirectory() as directory, patch.object(release, 'git', return_value=commit),
              patch.object(release, 'github_metadata', return_value=current),
              patch.object(release, 'read_public_tag', return_value=annotation),
              patch.object(release, 'release_info') as lookup,
              patch.object(release, 'check_latest_version'),
              patch.object(subprocess, 'run', return_value=SimpleNamespace(returncode=1)) as write):
            root = Path(directory)
            for row in public.values():
                (root / row['name']).write_bytes(b'MZ' + row['name'].encode())
            sums = release.checksum_bytes({a['name']: a for a in public.values()})
            (root / release.CHECKSUM_MANIFEST).write_bytes(sums)
            for invalid in (dict(env, GITHUB_REF='refs/heads/main'), dict(env, GITHUB_RUN_ID='100')):
                with self.assertRaises(ValueError):
                    publish_community.promote(invalid, version, root, 'notes')
            lookup.return_value = draft
            (root / release.CHECKSUM_MANIFEST).write_bytes(b'changed')
            with self.assertRaisesRegex(ValueError, 'attachments'):
                publish_community.promote(env, version, root, 'notes')
            write.assert_not_called()
            (root / release.CHECKSUM_MANIFEST).write_bytes(sums)
            lookup.side_effect = [draft, formal]
            publish_community.promote(env, version, root, 'notes')
            write.assert_called_once()
            self.assertIn('repos/' + release.REPO + '/releases/9', write.call_args.args[0])
            lookup.assert_called_with(draft['tag_name'], 9)

    def test_nexus_only_never_needs_a_github_credential_and_rejects_drafts(self):
        version, commit, public, run, draft = self.workflow_release('1.19.226')
        formal = dict(draft, draft=False)
        annotation = dict(status='verified', tag_object='b' * 40)
        with (TemporaryDirectory() as directory, patch.object(release, 'read_public_tag', return_value=annotation),
              patch.object(release, 'read_metadata') as read, patch.object(release, 'ensure_tag') as ensure,
              patch.object(release, 'Nexus') as nx, patch.object(release, 'publish_github') as write,
              patch.object(release, 'github_metadata') as cli, patch.object(release, 'gh') as gh):
            for bad in (draft, dict(formal, tag_name='v2.2.2'), dict(formal, prerelease=True)):
                read.side_effect = [dict(workflow_runs=[run]), bad]
                with self.assertRaisesRegex(ValueError, 'published GitHub release'):
                    release.verified_draft(version, commit, 'notes', public_only=True)
            read.side_effect = [dict(workflow_runs=[run]), formal]
            assets, proof = release.verified_draft(version, commit, 'notes', public_only=True)
            root = Path(directory)
            args = SimpleNamespace(version=version, community=None, internal=root, internal_config=root,
                                   nexus_only=True)
            for row in public.values():
                (root / row['name']).write_bytes(b'MZ' + row['name'].encode())
            pair = dict(github_workflow=proof, assets=dict(community=assets, internal=public))
            nx.return_value.read.return_value = None, {}
            read.side_effect = [formal, dict(formal, id=17)]
            with self.assertRaisesRegex(ValueError, 'published GitHub release'):
                release.publish(args, pair, commit, 'notes', b'{}', root)
            nx.return_value.verify_asset.assert_not_called()
            read.side_effect = [formal, formal, formal]
            release.publish(args, pair, commit, 'notes', b'{}', root)
            ensure.assert_called_once_with('v' + version, commit, create=False, verified_object='b' * 40)
            self.assertEqual(nx.return_value.write_manifest.call_args.args[0], 'latest.json')
            write.assert_not_called()
            cli.assert_not_called()
            gh.assert_not_called()

    def test_arch_installer_uses_its_own_channel_and_keeps_the_ubuntu_default(self):
        version, commit, public, run, draft = self.workflow_release('1.19.226')
        with (patch.object(release, 'release_info', return_value=draft),
              patch.object(release, 'read_public_tag', return_value={'status': 'verified', 'tag_object': 'b' * 40}),
              patch.object(release, 'tagged_run', return_value=run)):
            assets, proof = release.verified_draft(version, commit, 'notes')
            self.assertEqual(assets, public)
            self.assertIn(public['arch']['name'], proof['asset_ids'])
            draft['assets'] = [item for item in draft['assets'] if item['name'] != public['arch']['name']]
            with self.assertRaisesRegex(ValueError, 'missing'):
                release.verified_draft(version, commit, 'notes')
        internal = dict(public, arch=dict(public['arch'], name='decklab-internal-1.19.226-1-x86_64.pkg.tar.zst'))
        data = json.loads(release.internal_manifest(version, internal, 'notes'))
        self.assertEqual(data['default_installers']['linux'], internal['linux'])
        self.assertEqual(data['default_installers']['arch'], internal['arch'])
        base = 'https://example.test/files'
        self.assertEqual(release.updates.release_package(data, version, base, 'arch')['name'], internal['arch']['name'])
        data['packages']['arch'] = public['arch']
        self.assertIsNone(release.updates.release_package(data, version, base, 'arch'))

    def test_workflow_metadata_only_and_lost_publish_response(self):
        version, commit, public, run, draft = self.workflow_release()
        with (patch.object(release, 'release_info', return_value=draft) as lookup,
              patch.object(release, 'read_public_tag', return_value={'status': 'verified', 'tag_object': 'b' * 40}),
              patch('subprocess.check_output', return_value=json.dumps({'workflow_runs': [run]})) as query,
              patch.object(release, 'gh') as github, TemporaryDirectory() as folder):
            assets, proof = release.verified_draft(version, commit, 'notes')
            self.assertEqual(assets, public)
            self.assertEqual(proof['run_id'], run['id'])
            query.assert_called_once()
            self.assertIn('head_sha=' + commit, query.call_args.args[0])
            self.assertIn('event=push', query.call_args.args[0])
            github.assert_not_called()
            root = Path(folder)
            args = SimpleNamespace(version=version, community=None, internal=root, internal_config=root)
            private = {}
            for kind, row in public.items():
                path = root / row['name']
                path.write_bytes(b'MZ' + row['name'].encode())
                private[kind] = release.release_file(path)
            pair = dict(github_workflow=proof, assets=dict(community=assets, internal=private))
            nexus = Mock()
            nexus.read.return_value = None, {}
            query.return_value = '{"data":{"repository":{"latestRelease":null}}}'
            with patch.object(release, 'Nexus', return_value=nexus), patch.object(release, 'ensure_tag') as ensure:
                replacement = deepcopy(draft)
                replacement['assets'][0]['id'] += 100
                lookup.side_effect = [replacement]
                with self.assertRaisesRegex(ValueError, 'attachments changed'):
                    release.publish(args, pair, commit, 'notes', b'{}', root)
                nexus.verify_asset.assert_not_called()
                lookup.side_effect = [draft, draft, dict(draft, draft=False)]
                github.return_value = SimpleNamespace(returncode=1)
                release.publish(args, pair, commit, 'notes', b'{}', root)
                ensure.assert_called_once_with('v' + version, commit, create=False, verified_object='b' * 40)
                github.assert_called_once_with('release', 'edit', 'v' + version, '--draft=false', '--latest', check=False)
                lookup.assert_called_with('v' + version, draft['id'])

    def test_workflow_preflight_only_needs_internal_files_and_preserves_audit_receipt(self):
        version, commit, public, run, draft = self.workflow_release()
        workflow = dict(run_id=run['id'], release_id=draft['id'], tag='v' + version, commit=commit,
                        asset_ids={a['name']: a['id'] for a in draft['assets']})
        private = dict(public, darwin=dict(public['darwin'], sha256='1' * 64))
        mac = dict(channel_sha256='2' * 64, dmg_source_sha256='3' * 64,
                   menu_sha256='4' * 64, payload_sha256={'internal': '5' * 64})
        scans = {'internal': {'linux': {'installed': True}, 'windows': {'installed': True}}}
        report = dict(schema=1, version=version, public_commit=commit, application_matches=True,
                      assets=dict(community=public, internal=private), macos=mac, native_installs=scans)
        with TemporaryDirectory() as folder:
            receipt = Path(folder) / 'checked.json'
            with (patch('sys.argv', ['publish_release.py', version, '--internal', folder,
                                     '--internal-config', folder, '--receipt', str(receipt)]),
                  patch.object(release, 'git', side_effect=[commit, f'## [{version}] - 2026-01-02\n\n- ok\n']),
                  patch.object(release, 'extract', return_value='notes'),
                  patch.object(release, 'verified_draft', return_value=(public, workflow)) as remote,
                  patch('tools.check_release_editions.check_internal_release', return_value=report) as local,
                  patch.object(release, 'check_release', side_effect=AssertionError('redundant unpack')),
                  patch.object(release, 'publish') as publish):
                self.assertEqual(release.main(), 0)
                remote.assert_called_once_with(version, commit, 'notes', public_only=False)
                local.assert_called_once_with(release.ROOT, commit, version, Path(folder).resolve(),
                                              Path(folder).resolve(), public)
                publish.assert_not_called()
            saved = json.loads(receipt.read_bytes())
            self.assertEqual(saved['result'], 'candidates_verified')
            self.assertEqual(saved['native_installs'], scans)
            self.assertEqual(release.read_candidate(receipt, version)['github_workflow'], workflow)
            saved['candidate']['assets']['community']['linux']['size'] += 1
            receipt.write_text(json.dumps(saved))
            with self.assertRaisesRegex(ValueError, 'changed after verification'):
                release.read_candidate(receipt, version)
            for invalid in (dict(commit='0' * 40), dict(tag='v0.1.2'), dict(asset_ids={}), dict(run_id=True),
                            dict(asset_ids=dict.fromkeys(workflow['asset_ids'], 1))):
                with self.subTest(invalid=invalid):
                    receipt.write_text(json.dumps(dict(report, github_workflow=dict(workflow, **invalid))))
                    with self.assertRaises(ValueError):
                        release.read_candidate(receipt, version)

    def test_live_approval_keeps_the_dry_receipt_and_does_not_duplicate_assembly(self):
        version, commit, public, run, draft = self.workflow_release()
        workflow = dict(run_id=run['id'], release_id=draft['id'], tag='v' + version, commit=commit,
                        asset_ids={a['name']: a['id'] for a in draft['assets']}, tag_object='f' * 40)
        private = dict(public, darwin=dict(public['darwin'], sha256='1' * 64))
        mac = dict(channel_sha256='2' * 64, dmg_source_sha256='3' * 64,
                   menu_sha256='4' * 64, payload_sha256={'internal': '5' * 64})
        report = dict(schema=1, version=version, public_commit=commit, application_matches=True,
                      assets=dict(community=public, internal=private), macos=mac, native_installs={})
        with TemporaryDirectory() as folder:
            dry, final = (Path(folder) / name for name in ('check.json', 'published.json'))
            args = [version, '--commit', commit, '--internal', folder, '--nexus-only', '--internal-config', folder]
            approved = [*args, '--receipt', str(final), '--publish', '--verify-both-downloads']

            def confirm(receipt):
                self.assertEqual(receipt, dry.read_bytes())
                self.assertEqual(json.loads(receipt)['candidate']['github_workflow'], workflow)
                self.assertFalse(final.exists())
                publish.assert_not_called()
                return approved

            with (patch.object(release, 'git', side_effect=[commit, f'## [{version}] - 2026-01-02\n\n- ok\n']),
                  patch.object(release, 'extract', return_value='notes'),
                  patch.object(release, 'verified_draft', return_value=(public, workflow)) as remote,
                  patch('tools.check_release_editions.check_internal_release', return_value=report) as local,
                  patch.object(release, 'publish', return_value={}) as publish,
                  patch.object(release, 'readback', return_value={}) as readback,
                  patch.object(release, 'record_publication', return_value=0) as record):
                self.assertEqual(release.main([*args, '--receipt', str(dry)], after_preflight=confirm,
                                              nexus_auth='test-only'), 0)
                remote.assert_called_once_with(version, commit, 'notes', public_only=True)
                local.assert_called_once()
                publish.assert_called_once()
                self.assertEqual(publish.call_args.kwargs['nexus_auth'], 'test-only')
                self.assertEqual(final.read_bytes(), dry.read_bytes())
                self.assertIn('--verify-both-downloads', readback.call_args.args[0])
                self.assertFalse(record.call_args.kwargs['mirror_enabled'])
                self.assertEqual(record.call_args.args[0], final)

    def test_live_approval_does_not_accept_input_changes_or_implicit_writes(self):
        import argparse
        parser = argparse.ArgumentParser()
        for flag in ('nexus-only', 'publish', 'verify-github-downloads', 'verify-both-downloads'):
            parser.add_argument('--' + flag, action='store_true')
        parser.add_argument('--receipt', type=Path)
        parser.add_argument('--commit')
        args = ['--nexus-only', '--commit', 'original', '--receipt', 'dry.json']
        checked = parser.parse_args(args)
        good = [*args, '--receipt', 'final.json', '--publish', '--verify-both-downloads']
        for invalid in [good[:-1], good[:-2], [*good, '--receipt', 'dry.json'],
                        [*good, '--commit', 'another'], good[1:]]:
            with self.subTest(invalid=invalid), self.assertRaises(ValueError):
                release.publication_request(parser, checked, invalid)

    def test_unverified_metadata_stops_without_fetching_files(self):
        version, commit, _, run, draft = self.workflow_release()
        with (patch.object(release, 'release_info', return_value=draft) as lookup,
              patch.object(release, 'read_public_tag', return_value={'status': 'verified'}) as tag,
              patch('subprocess.check_output') as query, patch.object(release, 'gh') as github):
            def check():
                release.verified_draft(version, commit, 'notes')

            for invalid in ([], [run, run], [dict(run, head_branch='main')], [dict(run, head_sha='e' * 40)],
                            [dict(run, conclusion='failure')], [dict(run, status='in_progress')],
                            [dict(run, event='pull_request')], [dict(run, path='other.yml')]):
                query.return_value = json.dumps({'workflow_runs': invalid})
                with self.subTest(invalid=invalid), self.assertRaisesRegex(ValueError, 'tagged workflow'):
                    check()
            lookup.assert_not_called()
            query.return_value = json.dumps({'workflow_runs': [run]})
            for change in (dict(size=0), dict(size=True), dict(digest=None), dict(digest='sha256:' + '0' * 64),
                           dict(state='pending'), dict(updated_at='2026-01-02T12:05:01Z'),
                           dict(created_at='2026-01-02T11:59:59Z'), dict(uploader={'login': 'other'})):
                with self.subTest(change=change), patch.dict(draft['assets'][0], change), self.assertRaises(ValueError):
                    check()
            for changes in (dict(assets=draft['assets'][1:]), dict(assets=draft['assets'][:-1]),
                            dict(assets=draft['assets'] * 2), dict(author=None), dict(body='changed')):
                with patch.dict(draft, changes), self.assertRaises(ValueError):
                    check()
            tag.return_value = {'status': 'commit_mismatch'}
            with self.assertRaisesRegex(ValueError, 'annotated'):
                check()
            github.assert_not_called()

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
            tag = 'v' + version
            entries = {row['name']: row for row in public.values()}
            checksums = release.checksum_bytes(entries)
            entries[release.CHECKSUM_MANIFEST] = dict(name=release.CHECKSUM_MANIFEST, size=len(checksums),
                                                     sha256=sha256(checksums).hexdigest())
            draft = dict(id=7, name='DeckLab ' + tag, draft=True, prerelease=False, tag_name=tag,
                         html_url='https://example.test', body=release.github_notes(tag, public, 'notes'),
                         assets=[dict(name=name, size=row['size'], state='uploaded', digest='sha256:' + row['sha256'])
                                 for name, row in entries.items()])
            with (patch.object(release, 'Nexus', return_value=nexus), patch.object(release, 'ensure_tag') as ensure,
                  patch.object(release, 'release_info') as lookup, patch.object(release, 'gh') as github,
                  patch('subprocess.check_output', return_value='{"data":{"repository":{"latestRelease":null}}}')):
                for missing in (None, {**draft, 'assets': draft['assets'][:-2]}):
                    lookup.return_value = missing
                    with self.assertRaises(ValueError):
                        release.publish(args, pair, 'e' * 40, 'notes', b'{}', root)
                github.assert_not_called()
                ensure.assert_not_called()
                nexus.verify_asset.assert_not_called()
                lookup.side_effect = [draft, deepcopy(draft), {**draft, 'draft': False}]
                github.return_value = SimpleNamespace(returncode=1)  # write succeeded but its response was lost
                release.publish(args, pair, 'e' * 40, 'notes', b'{}', root)
                github.assert_called_once_with('release', 'edit', tag, '--draft=false', '--latest', check=False)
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
            self.assertEqual(writes['latest.json']['public_commit'], 'e' * 40)
            self.assertEqual(writes['latest.json']['packages'], packages)
            self.assertEqual(writes['latest.json']['default_installers'], packages)
            self.assertNotIn('darwin', writes['latest.json']['components'])
            self.assertFalse(any(call.args[0].startswith('macos/') for call in nexus.read.call_args_list))

    def test_tag_workflow_keeps_windows_evidence_outside_release_assets(self):
        workflow = (release.ROOT / '.github/workflows/release.yml').read_text()
        self.assertIn('--windows-receipt ../packages/' + release.RECEIPT, workflow)
        self.assertIn('--release-commit "$GITHUB_SHA"', workflow)
        self.assertNotIn(release.RECEIPT, workflow.split('assets=(', 1)[1].split('for asset in', 1)[0])
        self.assertIn('sha256sum "${assets[@]}" | LC_ALL=C sort -k2', workflow)
        self.assertIn('"${assets[@]}" SHA256SUMS.txt', workflow)

    def test_only_accept_the_workflow_draft_and_keep_private_assets_out(self):
        tag, notes = 'v1.19.224', 'Test release\n'
        public = {kind: {'name': release.updates.package_name(kind, tag[1:]) or 'center.tar.gz'}
                  for kind in ('windows', 'linux', 'center', 'darwin')}
        draft = dict(id=124, name='DeckLab ' + tag, draft=True, tag_name=tag, prerelease=False,
                     body=release.github_notes(tag, public, notes))
        release.check_workflow_draft(draft, tag, public, notes)
        simple = {k: v for k, v in public.items() if k != 'darwin'}
        for change in (dict(body='edited'), dict(id=None), dict(name='wrong'), dict(tag_name='v1.19.222'),
                       dict(prerelease=True), dict(body=release.github_notes(tag, simple, notes))):
            with self.subTest(change=change), self.assertRaises(ValueError):
                release.check_workflow_draft({**draft, **change}, tag, public, notes)
        for digest in (None, 'f' * 64, 'sha256:' + '0' * 63):
            with self.assertRaisesRegex(ValueError, 'SHA-256'):
                release.github_assets({'assets': [dict(name='demo', state='uploaded', size=4, digest=digest)]})

    def test_tag_picks_only_the_accepted_profiles_and_links_the_dmg(self):
        workflows = release.ROOT / '.github/workflows'
        mac = (workflows / 'macos-installer.yml').read_text()
        self.assertIn('macos-arm64.dmg', mac.split('uses: actions/upload-artifact')[1])
        self.assertNotIn('.zip', mac.split('uses: actions/upload-artifact')[1])
        self.assertNotIn('--internal', mac)
        tag = (workflows / 'release.yml').read_text()
        self.assertIn('"${runs[macos-installer.yml]}" --name decklab-macos-arm64', tag)
        self.assertLess(tag.index('runs[$workflow]=$run_id'), tag.index('gh run download'))
        self.assertLess(tag.index('ubuntu-offline-kit.yml'), tag.index('gh run download'))
        self.assertIn('.head_sha == $sha', tag)
        self.assertIn('mac=decklab-${version}-macos-arm64.dmg', tag)
        self.assertIn('"$mac"', tag.split('assets=(')[1].split('for asset in')[0])
        self.assertIn('[macOS Apple silicon]', tag)
        self.assertIn('--name decklab-drivers', tag)
        linux = (workflows / 'ci.yml').read_text()
        self.assertIn('needs.package_install.outputs[matrix.profile]', linux)
        self.assertIn('name: decklab-drivers', linux)
        self.assertIn('name: decklab-center\n', linux.split('  native_regression:')[0])
        self.assertIn('name: decklab-center-check\n', linux.split('  test:\n')[1].split('  browser:\n')[0])
        self.assertEqual(tag.count('gh run download "${runs[ci.yml]}"'), 1)
        self.assertIn('--name decklab-center --name decklab-center-check', tag)
        self.assertNotIn('tools/build_go_fleet_center.py', tag)
        self.assertIn('--center-receipt ../packages/center-verification.json', tag)
        self.assertNotIn('center-verification.json', tag.split('assets=(')[1].split('for asset in')[0])
        windows = (workflows / 'windows-installer.yml').read_text()
        self.assertIn("matrix.profile == 'complete' && 'decklab-windows' || 'decklab-windows-station'", windows)
        self.assertNotIn('upload-artifact', windows.split('  collect:')[1])
        self.assertIn('pattern: windows-checks-*', windows.split('  collect:')[1])
        self.assertNotIn('decklab-windows', windows.split('  collect:')[1])
        desktop = windows.split('  desktop:')[1].split('  visual:')[0]
        for key in ('URL', 'SHA256', 'MANIFEST_SHA256'):
            self.assertIn(f"vars.WINDOWS_DESKTOP_SDK_{key} == ''", desktop.split('run: python tools/fetch_install_components.py')[0])

    @unittest.skipUnless(shutil.which('bash'), 'GitHub release runner uses Bash')
    def test_tag_joins_downloads_and_rejects_failures_and_collisions(self):
        workflow = (release.ROOT / '.github/workflows/release.yml').read_text()
        step = dedent(workflow[workflow.index('          mkdir packages artifacts'):
                               workflow.index('      - uses: actions/setup-node')])
        fixture = r'''
set -eu
declare -A runs=([ci.yml]=1 [windows-installer.yml]=2 [macos-installer.yml]=3)
RUN_ID=
gh() {
    local run=$3 dir=${!#}
    mkdir -p "$dir"
    case "$run" in
        1) for name in linux drivers center center-check; do
               mkdir "$dir/decklab-$name"
               touch "$dir/decklab-$name/$name"
           done ;;
        2) [[ "$case" != failure ]] || return 1
           if [[ "$case" == collision ]]; then touch "$dir/linux"; else touch "$dir/windows"; fi ;;
        3) touch "$dir/mac" ;;
        *) return 2 ;;
    esac
}
'''
        for case in ('ok', 'failure', 'collision'):
            with self.subTest(case=case), TemporaryDirectory() as root:
                result = subprocess.run(['bash', '-c', f'case={case}\n' + fixture + step], cwd=root)
                self.assertEqual(result.returncode == 0, case == 'ok')
                if case == 'ok':
                    self.assertEqual({p.name for p in (Path(root) / 'packages').iterdir()},
                                     {'linux', 'drivers', 'center', 'center-check', 'windows', 'mac'})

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
        with self.assertRaisesRegex(ValueError, 'package.deb'):
            release.verify_github_assets(release_data, expected)


if __name__ == '__main__':
    unittest.main()
