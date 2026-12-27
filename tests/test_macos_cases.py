"""Exercise the same catalogue and bundle validators as the macOS build."""
import hashlib
import json
import os
from pathlib import Path
import struct
import tempfile
import unittest
import zipfile

from test_selftest_inputs import inputs
from tools import build_visual_runner as runner, macos_cases as cases
from tools.release_inputs import selftest, visual_fixtures


HEADER = struct.pack('<IIII', 0xFEEDFACF, 0x0100000C, 0, 2).ljust(64, b'\0')


def write_runner(root):
    program = root / cases.RUNNER
    program.write_bytes(HEADER)
    program.chmod(0o755)
    notices = root / runner.NOTICES
    notices.mkdir(parents=True)
    archive = notices / runner.LICENSE_ARCHIVE
    license_file = runner.PRAISON_LICENSE.read_bytes()
    with zipfile.ZipFile(archive, 'w') as bundle:
        bundle.writestr('praisonai-0.2.0/LICENSE', license_file)
    record = {'schema': 1, 'engine': 'praisonai-rust', 'rust': runner.RUST, 'platform': cases.PLATFORM,
              'target': runner.TARGETS[cases.PLATFORM], 'binary_sha256': runner.sha256(program),
              'licenses_sha256': runner.sha256(archive), 'sources': runner.source_digests(),
              'dependencies': {'praisonai-0.2.0': {'files': {'LICENSE': hashlib.sha256(license_file).hexdigest()}}}}
    (notices / 'source.json').write_text(json.dumps(record))


def write_team(root):
    visual, source = inputs()
    source['batch_checks'] = [
        dict(id=f'TX-{n}', mode='titanx', titanx=[f'board_{n}'], titanx_case_id=n,
             board_script_sha256=f'{n:064x}') for n in range(10, 15)]
    catalogue = selftest.with_release_plan(visual, source)
    (root / 'legacy-components.json').write_text('{}')
    (root / 'visual-cases.json').write_text(json.dumps(catalogue))
    (root / selftest.BATCH_FILE).write_text(json.dumps(selftest.batch_index(source)))
    (root / 'visual-fixtures').mkdir()
    for name in visual_fixtures.NAMES:
        (root / 'visual-fixtures' / name).write_bytes(b'fixture')
    (root / 'titanx').mkdir()
    files = {}
    for name, marker in [('edge', b'decklab-personal'), ('case-cli', b'managed_board')]:
        program = root / 'titanx' / name
        program.write_bytes(HEADER + marker)
        program.chmod(0o755)
        files[name] = runner.sha256(program)
    manifest = {'schema': 1, 'component': 'titanx', 'platform': cases.PLATFORM,
                'edition': 'internal', 'files': files}
    (root / 'titanx/manifest.json').write_text(json.dumps(manifest))
    return files


@unittest.skipUnless(os.name == 'posix', 'Unix execute permissions required')
class MacCasesTests(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.source = Path(temp.name) / 'reviewed inputs'
        self.output = Path(temp.name) / 'test bundle'
        self.source.mkdir()
        write_runner(self.source)

    def stage(self, internal=False):
        return cases.stage(self.source, self.output, internal=internal)

    def test_standalone(self):
        self.assertEqual(cases.executables({'decklab': {}, 'index.html': {}}), ())
        with self.assertRaises(ValueError):
            self.stage(internal=True)
        self.assertFalse(self.output.exists())
        result = self.stage()
        self.assertFalse(result['titanx_worker'])
        self.assertEqual(result['visual_cases'], 0)
        self.assertEqual(runner.verify(self.output, cases.PLATFORM), result['visual_runner'])
        self.assertEqual(cases.executables(cases.PUBLIC), (cases.RUNNER,))
        self.assertEqual({p.relative_to(self.output).as_posix() for p in self.output.rglob('*') if p.is_file()},
                         cases.PUBLIC)
        with self.assertRaises(ValueError):
            self.stage()

    def test_team_explicit_and_complete(self):
        files = write_team(self.source)
        with self.assertRaises(ValueError):
            self.stage()
        self.assertFalse(self.output.exists())
        result = self.stage(internal=True)
        self.assertTrue(result['titanx_worker'])
        self.assertEqual(result['titanx_files'], files)
        self.assertEqual(result['visual_cases'], 3)
        inventory = cases.PUBLIC | cases.TEAM | cases.WORKER
        self.assertEqual(cases.executables(inventory), (cases.RUNNER, *cases.PROGRAMS))
        for path in inventory:
            self.assertEqual((self.output / path).read_bytes(), (self.source / path).read_bytes())
            with self.subTest(path=path), self.assertRaises(ValueError):
                cases.executables(inventory - {path})

    def test_reject_mixed_unknown_and_linked_inputs(self):
        write_team(self.source)
        for path in ('device-agent.json', 'titanx/titanx-personal.json', 'third-party/visual-runner/extra'):
            with self.subTest(path=path), self.assertRaises(ValueError):
                (self.source / path).write_text('{}')
                self.stage(internal=True)
            (self.source / path).unlink()
        program = self.source / cases.RUNNER
        program.chmod(0o644)
        with self.assertRaises(ValueError):
            runner.verify(self.source, cases.PLATFORM)
        program.unlink()
        program.symlink_to('titanx/edge')
        with self.assertRaises(ValueError):
            self.stage(internal=True)

    def test_reject_stale_and_incompatible(self):
        manifest = self.source / runner.NOTICES / 'source.json'
        doc = json.loads(manifest.read_text())
        for key, value in [('rust', '0.1'), ('target', 'x86_64-apple-darwin'), ('sources', {})]:
            manifest.write_text(json.dumps({**doc, key: value}))
            with self.subTest(key=key), self.assertRaises(ValueError):
                runner.verify(self.source, cases.PLATFORM)
        write_team(self.source)
        for name in cases.PROGRAMS:
            program = self.source / name
            original = program.read_bytes()
            for payload in (original + b'wrong digest', HEADER, b'ELF' + original):
                program.write_bytes(payload)
                with self.subTest(name=name), self.assertRaises(ValueError):
                    cases.verify_worker(self.source)
            program.write_bytes(original)
            program.chmod(0o644)
            with self.assertRaises(ValueError):
                cases.verify_worker(self.source)
            program.chmod(0o755)

    def test_reject_ambiguous_input(self):
        manifest = self.source / runner.NOTICES / 'source.json'
        original = manifest.read_text()
        for raw in [original.replace('{', '{"schema":1,', 1),
                    original.replace('{', '{"unknown":1,', 1),
                    original.replace('"schema": 1', '"schema": true')]:
            manifest.write_text(raw)
            with self.assertRaises(ValueError):
                self.stage()
            self.assertFalse(self.output.exists())

    def test_reject_unknown_catalogue_and_stale_batch(self):
        write_team(self.source)
        for name in ('visual-cases.json', selftest.BATCH_FILE):
            path = self.source / name
            data = path.read_bytes()
            path.write_text('{"unknown":true}')
            with self.subTest(name=name), self.assertRaises((ValueError, KeyError)):
                self.stage(internal=True)
            path.write_bytes(data)
            self.output = self.output.with_name('other')


if __name__ == '__main__':
    unittest.main()
