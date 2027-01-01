"""Exercise the internal CI selection without a live service or workstation."""
import hashlib
import io
import json
import os
from pathlib import Path
import shutil
import subprocess
import tempfile
import unittest
from unittest.mock import patch

from tools import ci_internal as ci
from tools.release_inputs import updates


BASE = 'https://packages.example.test/repository/managed/stations'
COMMIT = 'a' * 40
VERSION = ci.__version__
TAG = 'v' + VERSION
PAYLOAD = b'example installer'


def manifest():
    packages = {}
    for platform in ci.PLATFORMS:
        name = (updates.arch_package_name(VERSION, internal=True) if platform == 'arch'
                else updates.package_name(platform, VERSION))
        packages[platform] = dict(name=name, size=len(PAYLOAD), sha256=hashlib.sha256(PAYLOAD).hexdigest())
    return dict(schema=1, edition='internal', version=VERSION, public_commit=COMMIT, packages=packages)


class InternalPipeline(unittest.TestCase):
    @unittest.skipUnless(os.name == 'posix' and shutil.which('install'), 'Requires the Linux packaging tools')
    def test_ubuntu_packages_use_one_verified_mirror(self):
        # Intercept both apt-get calls, including the update before certificates are installed.
        script = (ci.ROOT / 'tools/ci/ubuntu.sh').read_text().replace(
            '. /etc/os-release', 'ID=ubuntu; VERSION_CODENAME=jammy')
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            ca = root / 'runner cert.pem'
            ca.write_text('runner CA')
            apt = root / 'apt-get'
            apt.write_text("""#!/bin/bash
set -eu
echo "$*" >> calls
for arg in "$@"; do
  case $arg in
    Dir::Etc::sourcelist=*) cat "${arg#*=}" >> sources ;;
    Acquire::https::*::CAInfo=*) cmp "${arg#*=}" "$CI_SERVER_TLS_CA_FILE" ;;
  esac
done
exit "${apt_status:-0}"
""")
            apt.chmod(0o700)
            env = dict(PATH=directory + ':/usr/bin:/bin', TMPDIR=directory,
                       CI_SERVER_TLS_CA_FILE=str(ca), DECKLAB_INTERNAL_BASE=BASE)

            def run(**settings):
                return subprocess.run(['bash', '-c', script, 'ubuntu.sh', 'jq', 'zstd'],
                                      env={**env, **settings}, cwd=root, capture_output=True, text=True)

            calls = root / 'calls'
            self.assertNotEqual(run(DECKLAB_INTERNAL_BASE='http://packages.example.test/repository/x/y').returncode, 0)
            self.assertFalse(calls.exists())
            result = run()
            self.assertEqual(result.returncode, 0, result.stderr)
            update, install = calls.read_text().splitlines()
            self.assertIn('update -qq', update)
            self.assertIn('install -qy --no-install-recommends jq zstd', install)
            for command in (update, install):
                self.assertIn('Dir::Etc::sourceparts=-', command)
                self.assertIn('Acquire::https::packages.example.test::Proxy=DIRECT', command)
                self.assertIn('Acquire::https::packages.example.test::CAInfo=', command)
            self.assertEqual((root / 'sources').read_text().splitlines(), 2 * [
                'deb [signed-by=/usr/share/keyrings/ubuntu-archive-keyring.gpg] '
                f'https://packages.example.test/repository/ubuntu {suite} main universe'
                for suite in ('jammy', 'jammy-updates', 'jammy-security')])
            calls.unlink()
            self.assertNotEqual(run(apt_status='100').returncode, 0)
            self.assertEqual(len(calls.read_text().splitlines()), 1)
            self.assertFalse(any(path.is_dir() for path in root.iterdir()))

    @unittest.skipUnless(os.name == 'posix' and shutil.which('sha256sum'), 'Requires the Linux SDK tools')
    def test_go_sdk_mirror_fails_over_only_on_transfer_error(self):
        script = (ci.ROOT / 'tools/ci/linux-package.sh').read_text().replace(
            '. tools/ci/go-sdk.sh', (ci.ROOT / 'tools/ci/go-sdk.sh').read_text()
        ).replace('. tools/ci/go-cache.sh', 'go_cache() { :; }')
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            # Skip the Ubuntu helper, extraction and packaging in this SDK test.
            for program in ('bash', 'tar', 'python3'):
                (root / program).symlink_to('/bin/true')
            for program in ('mktemp', 'sha256sum', 'rm'):
                (root / program).symlink_to(shutil.which(program))
            for line in script.splitlines():
                if line.lstrip().startswith('get_sdk https://'):
                    pin = script.split(line)[1].split()[0]
                    script = script.replace(pin, hashlib.sha256(PAYLOAD).hexdigest())
            client = root / 'curl'
            client.write_text("""#!/bin/bash
set -eu
while [[ $1 != -o ]]; do shift; done
echo "$3" >> requests
if [[ ! -f tried ]]; then
  : > tried
  echo partial > "$2"
  exit "$status"
fi
printf '%s' "$payload" > "$2"
""")
            client.chmod(0o700)
            for status in (0, 35):
                with self.subTest(status=status):
                    (root / 'tried').unlink(missing_ok=True)
                    log = root / 'requests'
                    log.write_text('')
                    env = dict(PATH=directory, TMPDIR=directory, status=str(status), payload=PAYLOAD.decode())
                    result = subprocess.run(['/bin/bash', '-c', script], env=env, cwd=root,
                                            capture_output=True, text=True)
                    urls = log.read_text().splitlines()
                    self.assertTrue(urls[0].startswith('https://mirrors.aliyun.com/golang/'))
                    if status == 0:
                        self.assertNotEqual(result.returncode, 0)
                        self.assertEqual(len(urls), 1)
                    else:
                        self.assertEqual(result.returncode, 0, result.stderr)
                        self.assertEqual(urls[1], 'https://mirrors.nju.edu.cn/golang/' + Path(urls[0]).name)
                        self.assertEqual(len(urls), 3)

    def test_tag_fetches_only_matching_complete_installer(self):
        for platform in ci.PLATFORMS:
            with self.subTest(platform=platform), tempfile.TemporaryDirectory() as output:
                data = manifest()
                data['default_installers'] = {'linux': {'name': 'other.deb'}}
                package = data['packages'][platform]
                with patch.object(ci, 'build_opener') as client:
                    open_url = client.return_value.open
                    open_url.side_effect = [io.BytesIO(json.dumps(data).encode()), io.BytesIO(PAYLOAD)]
                    path = ci.fetch(BASE, Path(output), platform, COMMIT, tag=TAG)
                    self.assertEqual(path.name, package['name'])
                    self.assertEqual(path.read_bytes(), PAYLOAD)
                    self.assertEqual([row.args[0] for row in open_url.call_args_list],
                                     [f'{BASE}/{TAG}/release.json', f'{BASE}/{TAG}/{path.name}'])

    def test_development_package_inherits_only_a_verified_batch(self):
        with tempfile.TemporaryDirectory() as tmp, patch.object(ci.subprocess, 'run') as run, \
                patch.object(ci, 'stage_components'), patch.object(ci.ci_workers, 'linux_arguments', return_value=[]), \
                patch.object(updates, 'packaged_update_channel', return_value={'nexus_base': BASE}):
            work = Path(tmp)
            app = work / 'base/usr/lib/decklab'
            app.mkdir(parents=True)
            batch = app / ci.selftest.BATCH_FILE

            def build():
                run.reset_mock()
                ci.build_development(work / 'input.deb', work, work / 'out', BASE, COMMIT)
                return run.call_args_list[1].args[0]

            self.assertNotIn('--release-batch', build())
            batch.write_text('{}')
            (app / 'visual-cases.json').write_text('{"release_plan":{"checks":[]}}')
            with self.assertRaises(ValueError):
                build()
            self.assertEqual(run.call_count, 1)  # Extracted only, never built.
            with patch.object(ci.selftest, 'check_packaged_batch') as verify:
                command = build()
                verify.assert_called_once_with(app)
                self.assertEqual(command[command.index('--release-batch') + 1], batch)

    def test_tag_fails_closed(self):
        for change in (dict(edition='community'), dict(edition=None), dict(packages={}),
                       dict(public_commit=None), dict(public_commit='b' * 40), dict(version='0.0.0')):
            with self.subTest(change=change), self.assertRaises(ValueError):
                ci.package_for(dict(manifest(), **change), BASE, 'linux', tag=TAG, commit=COMMIT)
        with self.assertRaises(ValueError):
            ci.package_for(manifest(), BASE, 'linux', tag='v0.0.0', commit=COMMIT)

    def test_previous_internal_baseline_and_broken_content(self):
        previous = manifest()
        previous.pop('public_commit')
        self.assertEqual(ci.package_for(previous, BASE, 'linux')['size'], len(PAYLOAD))
        with self.assertRaises(ValueError):
            ci.package_for(previous, 'http://packages.example.test/repository/dev/build', 'linux')
        with tempfile.TemporaryDirectory() as output, patch.object(ci, 'build_opener') as client:
            client.return_value.open.side_effect = [io.BytesIO(json.dumps(previous).encode()),
                                                    io.BytesIO(bytes(len(PAYLOAD)))]
            with self.assertRaises(updates.UpdateError):
                ci.fetch(BASE, Path(output), 'linux', COMMIT)
            self.assertFalse(list(Path(output).glob('*.deb')))
        previous['packages']['linux']['name'] = '../other.deb'
        with self.assertRaises(ValueError):
            ci.package_for(previous, BASE, 'linux')

    @unittest.skipIf(os.name == 'nt', 'Runner shell is Linux only')
    def test_only_named_network_variables_are_imported_as_data(self):
        script = '. tools/ci/network.sh && printf "%s %s" "$HTTPS_PROXY" "$DECKLAB_INTERNAL_BASE"'

        def apply(lines):
            return subprocess.run(['sh', '-c', script], env={'DECKLAB_CI_NETWORK': lines},
                                  cwd=ci.ROOT, capture_output=True, text=True)

        result = apply('HTTPS_PROXY=$(echo unsafe)\nDECKLAB_INTERNAL_BASE=' + BASE + '\n')
        self.assertEqual(result.stdout, '$(echo unsafe) ' + BASE)
        self.assertNotEqual(apply('PATH=/example').returncode, 0)
