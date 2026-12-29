"""Exercise the real atomic push against local, disposable Git repositories."""
import json
import os
from pathlib import Path
import subprocess
from tempfile import TemporaryDirectory
import unittest
from unittest.mock import patch

from tools import publish_release as release, sync_release_mirror as mirror


class MirrorTests(unittest.TestCase):
    def git(self, *args):
        return subprocess.check_output(['git', *args], cwd=self.root, text=True, stderr=subprocess.PIPE).strip()

    def setUp(self):
        temp = TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.root = Path(temp.name)
        for context in (patch.object(mirror, 'ROOT', self.root),
                        patch.dict(os.environ, GIT_CONFIG_GLOBAL=os.devnull, GIT_CONFIG_NOSYSTEM='1')):
            context.start()
            self.addCleanup(context.stop)
        self.git('init', '-q', '-b', 'main')
        self.git('config', 'user.name', 'Release tests')
        self.git('config', 'user.email', 'release@example.test')
        self.git('config', 'push.followTags', 'true')
        for remote in ('github', 'copy'):
            self.git('init', '-q', '--bare', '-b', 'main', remote + '.git')
            self.git('remote', 'add', remote, str(self.root / (remote + '.git')))
        self.git('config', '--local', 'decklab.releaseMirror', 'copy')
        self.git('commit', '--allow-empty', '-m', 'previous')
        self.base = self.git('rev-parse', 'HEAD')
        self.git('push', 'copy', 'main')
        self.git('commit', '--allow-empty', '-m', 'published')
        self.commit = self.git('rev-parse', 'HEAD')
        self.tag = 'v1.2.3'
        self.ref = 'refs/tags/' + self.tag
        self.git('tag', '-a', self.tag, '-m', 'release')
        self.annotation = self.git('rev-parse', self.tag)
        self.git('push', 'github', 'main', self.ref)
        self.git('tag', '-a', 'archive/example', '-m', 'local only')
        self.git('commit', '--allow-empty', '-m', 'future')
        proof = dict(status='verified', tag=self.tag, tag_object=self.annotation, expected_commit=self.commit,
                     commit=self.commit)
        self.audit = dict(result='both_current', version='1.2.3', paired_candidate=dict(public_commit=self.commit),
                          channels=dict(community=dict(public_tag=proof)))

    def test_only_published_main_and_single_tag_and_response_loss(self):
        run, pushes = subprocess.run, []

        def transport(cmd, *args, **kwargs):
            response = run(cmd, *args, **kwargs)
            if 'push' in cmd:
                pushes.append(cmd)
                response.returncode = 1
            return response

        with patch.object(mirror.subprocess, 'run', side_effect=transport):
            self.assertEqual(mirror.sync_release(self.audit)['status'], 'confirmed_after_error')
            self.assertEqual(mirror.sync_release(self.audit)['status'], 'current')
        self.assertEqual(len(pushes), 1)
        self.assertIn('--atomic', pushes[0])
        self.assertEqual(set(self.git('ls-remote', '--refs', 'copy').splitlines()),
                         {self.commit + '\trefs/heads/main', self.annotation + '\t' + self.ref})

    def test_missing_and_ambiguous_mirror(self):
        self.git('config', '--unset', 'decklab.releaseMirror')
        self.assertIsNone(mirror.sync_release(self.audit))
        with self.assertRaises(ValueError):
            mirror.sync_release(self.audit, required=True)
        for key in ('github', 'missing', '--all', 'copy'):
            self.git('config', 'decklab.releaseMirror', key)
            self.git('config', 'remote.copy.pushurl', 'github.git')
            with self.assertRaises(ValueError):
                mirror.sync_release(self.audit)
        self.git('config', '--unset', 'remote.copy.pushurl')
        self.git('config', 'remote.copy.mirror', 'true')
        with self.assertRaises(ValueError):
            mirror.sync_release(self.audit)

    def test_reject_wrong_tag_and_preserve_main(self):
        self.git('-C', 'copy.git', 'tag', self.tag, self.base)
        with self.assertRaisesRegex(ValueError, 'different tag'):
            mirror.sync_release(self.audit)
        self.assertEqual(self.git('-C', 'copy.git', 'rev-parse', 'HEAD'), self.base)

    def test_never_rewind_a_newer_mirror(self):
        self.git('-c', 'push.followTags=false', 'push', 'copy', 'main')
        with self.assertRaises(ValueError):
            mirror.sync_release(self.audit)
        self.assertEqual(self.git('-C', 'copy.git', 'rev-parse', 'HEAD'), self.git('rev-parse', 'HEAD'))
        self.assertFalse(self.git('-C', 'copy.git', 'tag', '--list'))

    def test_require_tag_and_confirmed_release(self):
        with self.assertRaises(ValueError):
            mirror.sync_release(dict(self.audit, result='candidates_verified'))
        with self.assertRaises(ValueError):
            mirror.sync_release(dict(self.audit, version='1.2.4'))
        self.git('-C', 'github.git', 'tag', '-d', self.tag)
        with self.assertRaises(ValueError):
            mirror.sync_release(self.audit)
        self.assertEqual(self.git('-C', 'copy.git', 'rev-parse', 'HEAD'), self.base)

    def test_publication_failure_never_pushes_and_mirror_failure_preserves_receipt(self):
        receipt = self.root / 'published.json'
        report = {'version': self.audit['version'], 'commit': self.commit}
        with patch.object(release, 'sync_release', side_effect=ValueError('unavailable')) as sync:
            bad = subprocess.CompletedProcess([], 1, stdout=json.dumps(dict(self.audit, result='incomplete')))
            self.assertEqual(release.record_publication(receipt, {}, bad), 1)
            sync.assert_not_called()
            good = subprocess.CompletedProcess([], 0, stdout=json.dumps(self.audit))
            with self.assertRaisesRegex(ValueError, 'Retry only'):
                release.record_publication(receipt, dict(report), good)
            saved = json.loads(receipt.read_text())
            self.assertEqual(saved['readback'], self.audit)
            self.assertEqual(saved['mirror'], {'status': 'unconfirmed'})
        for change in (dict(version='1.2.4'), dict(commit=self.base), dict(result='incomplete')):
            with self.subTest(change=change), self.assertRaisesRegex(ValueError, 'receipt'):
                mirror.sync_release({**saved, **change})
        self.assertEqual(self.git('-C', 'copy.git', 'rev-parse', 'HEAD'), self.base)
        self.assertEqual(release.record_publication(receipt, report, good), 0)
        self.assertEqual(json.loads(receipt.read_text())['mirror']['status'], 'updated')
