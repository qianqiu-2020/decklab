"""Exercise the disposable build cache without a network or a Runner."""
from hashlib import sha256
from io import BytesIO
import os
from pathlib import Path
import subprocess
import tarfile
from tempfile import TemporaryDirectory
import unittest


ROOT = Path(__file__).resolve().parents[1]


@unittest.skipUnless(os.name == 'posix', 'Linux build jobs')
class GoCacheTest(unittest.TestCase):
    def setUp(self):
        temp = TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.root = Path(temp.name)
        self.env = dict(PATH=str(self.root) + os.pathsep + os.defpath, INPUT=str(self.root),
                        CI_JOB_TOKEN='example-job', CI_API_V4_URL='https://example.test/api/v4')
        (self.root / 'go').write_text('#!/bin/bash\necho go1.26.12\n')
        (self.root / 'curl').write_text(r'''#!/bin/bash
set -eu
read -r header
[[ $header == 'JOB-TOKEN: example-job' && $* != *example-job* ]]
[[ $* != *--location* && $* != *-L* ]]
while [[ $1 != -o ]]; do shift; done
case $3 in
  https://example.test/api/v4/projects/7/packages/generic/decklab-go-checks/go1.26.12/*.tar.gz) stream=checks ;;
  https://example.test/api/v4/projects/7/packages/generic/decklab-go-modules/go1.26.12/*.tar.gz) stream=modules ;;
  *) exit 9 ;;
esac
cp "$INPUT/$stream" "$2"
''')
        for program in ('go', 'curl'):
            (self.root / program).chmod(0o700)
        pins = []
        for role, member in [('checks', 'objects'), ('modules', 'modules')]:
            path = self.root / role
            with tarfile.open(path, 'w:gz') as archive:
                entry = tarfile.TarInfo(member + '/marker')
                entry.size = 2
                archive.addfile(entry, BytesIO(b'OK'))
            pins.append(role + ' ' + sha256(path.read_bytes()).hexdigest())
        (self.root / 'pins').write_text('\n'.join(pins) + '\n')

    def restore(self):
        dest = self.root / 'scratch'
        dest.mkdir()
        run = subprocess.run(['bash', '-c', '''
            set -euo pipefail
            . tools/ci/go-cache.sh
            go_cache checks "$INPUT/scratch" "$INPUT/pins" 7
            [[ $GOMODCACHE == "$INPUT/scratch/modules" && $GOCACHE == "$INPUT/scratch/objects" ]]
        '''], env=self.env, cwd=ROOT, capture_output=True, text=True)
        self.assertEqual(run.returncode, 0, run.stderr)
        self.assertNotIn('example-job', run.stdout + run.stderr)
        return sorted(p.parent.name for p in dest.rglob('marker'))

    def test_restores_only_matching_build_and_module_archives(self):
        self.assertEqual(self.restore(), ['modules', 'objects'])

    def test_wrong_archive_is_not_extracted(self):
        with (self.root / 'checks').open('ab') as stream:
            stream.write(b'changed')
        self.assertEqual(self.restore(), ['modules'])

    def test_unavailable_download_is_a_cold_build(self):
        (self.root / 'modules').unlink()
        self.assertEqual(self.restore(), ['objects'])

    def test_missing_credentials_do_not_block_local_builds(self):
        del self.env['CI_JOB_TOKEN']
        self.assertEqual(self.restore(), [])

    def test_an_ambiguous_pin_cannot_restore_objects(self):
        with (self.root / 'pins').open('a') as stream:
            stream.write('checks ' + 'a' * 64 + '\n')
        self.assertEqual(self.restore(), ['modules'])


if __name__ == '__main__':
    unittest.main()
