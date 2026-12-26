"""Exercise the actual K1/K3 command with simulated block I/O only."""
import hashlib
from pathlib import Path
import re
import shutil
import subprocess
import tempfile
import unittest


ROOT = Path(__file__).resolve().parents[1]
COMMAND = ROOT / 'packaging/flash-components/common/flash-loaders/patches/deckmedia.c'


@unittest.skipUnless(shutil.which('cc') and Path('/usr/include/openssl/sha.h').exists(),
                     'Requires a C compiler and OpenSSL development headers')
class RemovableLoaderTests(unittest.TestCase):
    def test_selected_medium_only(self):
        with tempfile.TemporaryDirectory() as directory:
            tmp = Path(directory)
            source = COMMAND.read_text()
            for header in re.findall(r'^#include <([\w./-]+)>', source, re.MULTILINE):
                (tmp / header).parent.mkdir(exist_ok=True, parents=True)
                (tmp / header).touch()
            for family, flags in [('k1', []), ('k3', ['-DCONFIG_TARGET_SPACEMIT_K3'])]:
                with self.subTest(family=family):
                    exe = tmp / family
                    subprocess.run(['cc', '-std=c11', '-Wall', '-Werror', '-I', tmp, '-I',
                                    COMMAND.parent, *flags, ROOT / 'tests/fixtures/deckmedia_mock.c',
                                    '-lcrypto', '-o', exe], check=True)
                    output = subprocess.check_output([exe], text=True, timeout=5)
                    count = 1 if family == 'k1' else 2
                    self.assertEqual(output.count('DL_MEDIA '), count)
                    self.assertEqual(output.count(hashlib.sha256(bytes(512)).hexdigest()), count)
                    self.assertIn(f'DL_END 1 {count}', output)
                    self.assertIn('DL_MEDIA sd 131072 ', output)
                    self.assertEqual('DL_MEDIA usb1 262144 ' in output, family == 'k3')
                    self.assertNotIn('private-', output)
                    if family == 'k3':
                        self.assertRegex(output, r'DL_MEDIA usb1 262144 [0-9a-f]{64} 1209:7abc/9Ab1\n')
