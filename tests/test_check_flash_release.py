import json
from pathlib import Path
import tempfile
import unittest

from tools.check_flash_release import CASES, DISTRIBUTIONS, check_report


class FlashReleaseTests(unittest.TestCase):
    version = '1.19.0'
    packages = {'linux': '1' * 64, 'windows': '2' * 64}

    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.root = Path(temporary.name)
        self.path = self.root / 'flash-regression.json'
        self.report = {'schema': 1, 'version': self.version, 'packages_sha256': self.packages,
                       'reviewed_by': 'release reviewer', 'images': {}, 'cases': {}}
        for index, distribution in enumerate(DISTRIBUTIONS, 3):
            self.report['images'][distribution] = {'name': distribution + '.zip', 'sha256': str(index) * 64}
        for index, case in enumerate(CASES, 1):
            distribution, mode = case.split('/')
            image = self.report['images'][distribution]['sha256']
            name = case.replace('/', '-') + '.json'
            row = {'status': 'passed', 'image_sha256': image, 'board_serial': 'test-board', 'task': name}
            for key in ('protocol', 'console', 'readback'):
                row[key] = case.replace('/', '-') + f'-{key}.log'
                (self.root / row[key]).write_text('sample receipt\n')
            self.report['cases'][case] = row
            task = {'id': f'{index:024x}', 'state': 'completed', 'board_targets': ['test-board'],
                    'kind': 'flash', 'flash': {'plan_id': 'test-plan'},
                    'result': {'write_result': 'completed', 'verify_result': 'verified'}}
            if mode == 'url':
                media = {'system': {'target': 'nvme:0'}}
                if distribution != 'bianbu':
                    media['nor'] = {'partition_table': 'partition_4M.json'}
                task['flash'] = {'operation': 'stream'}
                task['result'].update(media_written=media, verify_result='zip-crc')
                if distribution == 'debian':
                    task['result'].update(layout_source='builtin', verify_result='pinned-archive', archive_sha256=image)
            if mode == 'ram':
                task.update(kind='ram-boot', result={'handoff': 'acknowledged', 'write_result': 'not-started',
                                                    'ram_boot': {'image_sha256': image}})
            (self.root / name).write_text(json.dumps({'task': task}))

    def check(self):
        self.path.write_text(json.dumps(self.report))
        check_report(self.path, self.version, self.packages)

    def test_all_cases_present_and_bound_to_installers(self):
        self.check()
        with self.assertRaisesRegex(ValueError, 'does not match the release installers'):
            check_report(self.path, self.version, dict(self.packages, linux='0' * 64))

    def test_paths_require_explicit_scope_and_three_complete_receipts(self):
        self.report['profile'] = 'paths'
        extra = self.report['cases']['debian/url']
        self.report['cases'] = {k: self.report['cases'][k]
                                for k in ('debian/normal', 'bianbu/url', 'buildroot/ram')}
        with self.assertRaisesRegex(ValueError, 'unexpected flashing regression profile'):
            self.check()
        check_report(self.path, self.version, self.packages, 'paths')
        self.report['cases']['debian/url'] = extra
        self.path.write_text(json.dumps(self.report))
        with self.assertRaisesRegex(ValueError, 'unexpected paths'):
            check_report(self.path, self.version, self.packages, 'paths')
        del self.report['cases']['debian/url']
        for case, row in self.report['cases'].items():
            row['status'] = 'started'
            self.path.write_text(json.dumps(self.report))
            with self.subTest(case=case), self.assertRaisesRegex(ValueError, 'case has not passed'):
                check_report(self.path, self.version, self.packages, 'paths')
            row['status'] = 'passed'

    def test_not_run_or_duplicate_task_blocks_release(self):
        row = self.report['cases']['buildroot/ram']
        row['status'] = 'blocked'
        with self.assertRaisesRegex(ValueError, 'buildroot/ram: case has not passed'):
            self.check()
        row.update(status='passed', task=self.report['cases']['debian/ram']['task'])
        with self.assertRaisesRegex(ValueError, 'distinct completed DeckLab task'):
            self.check()

    def test_system_only_result_cannot_pass_buildroot_mixed_case(self):
        path = self.root / self.report['cases']['buildroot/url']['task']
        task = json.loads(path.read_text())
        del task['task']['result']['media_written']['nor']
        path.write_text(json.dumps(task))
        with self.assertRaisesRegex(ValueError, 'buildroot/url: .*written media'):
            self.check()
