import hashlib
import os
from pathlib import Path
from tempfile import TemporaryDirectory
import unittest
from unittest.mock import patch
from zipfile import ZipFile

from tools import stage_platform_tools


class MacPlatformToolsTest(unittest.TestCase):
    def test_local_archive_keeps_only_both_executables_and_original_notices(self):
        _, names = stage_platform_tools.INPUTS['darwin']
        self.assertEqual(names, ('adb', 'fastboot'))
        with TemporaryDirectory() as tmp:
            root = Path(tmp)
            cache = root / 'build/platform-tools'
            cache.mkdir(parents=True)
            archive = cache / f'platform-tools_r{stage_platform_tools.VERSION}-darwin.zip'
            files = ('adb', 'fastboot', 'NOTICE.txt', 'source.properties')
            with ZipFile(archive, 'w') as z:
                for name in (*files, 'lib64/libc++.dylib', 'sqlite3'):
                    z.writestr('platform-tools/' + name, name.encode())
            digest = hashlib.sha256(archive.read_bytes()).hexdigest()
            dest = root / 'DeckLab/platform-tools'
            with patch.object(stage_platform_tools, '__file__', str(root / 'tools/stage_platform_tools.py')), \
                    patch.dict(stage_platform_tools.INPUTS, {'darwin': (digest, names)}), \
                    patch.object(stage_platform_tools, 'urlopen') as download:
                stage_platform_tools.stage('darwin', dest)
                self.assertEqual({p.name for p in dest.iterdir()}, set(files))
                for name in files:
                    path = dest / name
                    self.assertEqual(path.read_bytes(), name.encode())
                    if os.name != "nt":
                        self.assertEqual(path.stat().st_mode & 0o777, 0o755 if name in names else 0o644)
                archive.write_bytes(b'partial archive')
                with self.assertRaisesRegex(ValueError, 'digest mismatch'):
                    stage_platform_tools.stage('darwin', dest)
                download.assert_not_called()
