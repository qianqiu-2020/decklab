"""Exercise the disposable build cache without a network or a Runner."""
from hashlib import sha256
from io import BytesIO
import json
import os
from pathlib import Path
import subprocess
import tarfile
from tempfile import TemporaryDirectory
import unittest
from unittest.mock import patch

from tools import ci_workers as workers


ROOT = Path(__file__).resolve().parents[1]


@unittest.skipUnless(os.name == 'posix', 'Linux build jobs')
class GoCacheTest(unittest.TestCase):
    def setUp(self):
        # A path containing -L is not a curl redirect option.
        temp = TemporaryDirectory(prefix='go-L-cache-')
        self.addCleanup(temp.cleanup)
        self.root = Path(temp.name)
        self.env = dict(PATH=str(self.root) + os.pathsep + os.defpath, INPUT=str(self.root),
                        CI_JOB_TOKEN='example-job', CI_API_V4_URL='https://example.test/api/v4')
        (self.root / 'go').write_text('#!/bin/bash\necho go1.26.12\n')
        (self.root / 'curl').write_text(r'''#!/bin/bash
set -eu
read -r header
[[ $header == 'JOB-TOKEN: example-job' && $* != *example-job* ]]
for arg in "$@"; do
  [[ $arg != --location* && ! $arg =~ ^-[[:alpha:]]*L ]]
done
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

    def test_go_sdk_download_checks_cached_bytes_and_keeps_the_token_off_the_mirror(self):
        sdk = (ROOT / 'tools/ci/go-sdk.sh').read_text()
        script = sdk.split('get_sdk https://')[0] + """
get_sdk "https://mirror.example.test/$go_sdk_version.linux-amd64.tar.gz" "$PIN"
"""
        (self.root / 'tar').symlink_to('/bin/true')
        (self.root / 'curl').write_text("""#!/bin/bash
set -eu
[[ $* != *example-job* ]]
case "$*" in
  *api/v4/projects/7/packages/generic/decklab-go-sdk/go1.26.12/*)
    read -r header
    [[ $header == 'JOB-TOKEN: example-job' ]]
    for arg in "$@"; do
      [[ $arg != --location* && ! $arg =~ ^-[[:alpha:]]*L ]]
    done
    payload="$MODE" ;;
  *mirror.example.test*)
    for arg in "$@"; do
      [[ $arg != --header* && ! $arg =~ ^-[[:alpha:]]*H ]]
    done
    payload=valid ;;
  *) exit 8 ;;
esac
while [[ $1 != -o ]]; do shift; done
printf "%s" "$payload" > "$2"
""")
        for mode in ('valid', 'corrupt'):
            env = dict(self.env, CI_PROJECT_ID='7', MODE=mode, PIN=sha256(b'valid').hexdigest())
            result = subprocess.run(['bash', '-ec', script], env=env, cwd=self.root, check=True,
                                    text=True, capture_output=True)
            self.assertEqual('SDK restored' in result.stdout, mode == 'valid')
            self.assertNotIn('example-job', result.stdout + result.stderr)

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


class WorkerRefreshTest(unittest.TestCase):
    def setUp(self):
        temp = TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.root = Path(temp.name)
        self.app = self.root / 'app'
        self.rows = {
            'terminal': ('terminal-worker/source.json', dict(source=workers.terminal.terminal_source_digests(),
                         xterm_go_revision=workers.terminal.XTERM_GO_REVISION)),
            'desktop': ('desktop-worker/' + workers.desktop.MANIFEST, dict(source_files=workers.desktop.sources())),
            'visual': (workers.visual.NOTICES + '/source.json', dict(sources=workers.visual.source_digests(),
                       rust=workers.visual.RUST, target=workers.visual.TARGETS[workers.LINUX])),
        }
        for key in self.rows:
            self.receipt(key)

    def receipt(self, key, **changes):
        name, row = self.rows[key]
        path = self.app / name
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(json.dumps({'platform': workers.LINUX, **row, **changes}))

    def test_unchanged_input_does_not_download_or_recompile(self):
        with patch('subprocess.run', side_effect=AssertionError):
            args = workers.linux_arguments(self.app, self.root)
        self.assertEqual(args[1::2], [self.app / 'terminal-worker', self.app / 'desktop-worker', self.app])

    def test_refresh_only_the_changed_worker_and_use_the_original_sdk(self):
        for key, change in [('terminal', dict(source={'changed': '1'})),
                            ('terminal', dict(xterm_go_revision='other')),
                            ('desktop', dict(source_files={'changed': '1'})),
                            ('visual', dict(sources={'changed': '1'})),
                            ('visual', dict(rust='other'))]:
            with self.subTest(key=key, field=list(change)[0]), TemporaryDirectory() as directory:
                self.receipt(key, **change)
                with patch.object(workers, 'xterm_input', return_value=self.root) as fetch, \
                        patch.object(workers.terminal, 'build') as terminal, \
                        patch.object(workers.desktop, 'build') as desktop, \
                        patch.object(workers.shutil, 'which', return_value=None), \
                        patch.object(workers.subprocess, 'run') as command:
                    args = workers.linux_arguments(self.app, Path(directory))
                self.receipt(key)
                scratch = Path(directory).resolve() / 'workers'
                self.assertEqual([p for p in args[1::2] if p.parent == scratch], [scratch / key])
                self.assertEqual(terminal.called, key == 'terminal')
                self.assertEqual(fetch.called, key == 'terminal')
                self.assertEqual(desktop.called, key == 'desktop')
                if desktop.called:
                    self.assertEqual(desktop.call_args.args[2], self.app / 'desktop-worker' / workers.desktop.RESOURCE_PATH)
                self.assertEqual(command.call_count, 2 if key == 'visual' else 0)
                for call in command.call_args_list:
                    self.assertTrue(call.kwargs['check'])

    def test_failed_rebuild_or_foreign_receipt_cannot_reuse_old_binary(self):
        self.receipt('terminal', platform='windows-amd64')
        with self.assertRaises(ValueError):
            workers.ensure_terminal(self.app / 'terminal-worker', self.root, workers.LINUX)
        self.receipt('desktop', source_files={})
        with self.assertRaises(ValueError):
            workers.ensure_desktop(self.app / 'desktop-worker', self.root, workers.LINUX, 'gcc-11')
        self.receipt('visual', rust='old')
        with patch.object(workers.subprocess, 'run', side_effect=OSError('missing tool')), self.assertRaises(OSError):
            workers.ensure_visual(self.app, self.root)


if __name__ == '__main__':
    unittest.main()
