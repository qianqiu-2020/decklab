"""Exercise the internal CI selection without a live service or workstation."""
import hashlib
import io
import json
import os
from pathlib import Path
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
