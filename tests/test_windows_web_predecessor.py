from hashlib import sha256
from pathlib import Path
import shutil
from tempfile import TemporaryDirectory
import unittest
from zipfile import ZipFile

from decklab_core.windows_web_update import required_assets
from tools.build_web_assets import build
from tools.verify_windows_web_predecessor import NOVNC_MANIFEST, verify
from tools.windows_app_sources import ARCHIVE, stage_archive


ROOT = Path(__file__).resolve().parents[1]


class WindowsWebPredecessorTests(unittest.TestCase):
    def setUp(self):
        scratch = TemporaryDirectory()
        self.addCleanup(scratch.cleanup)
        self.root = Path(scratch.name)
        self.installation = self.root / 'installed'
        self.internal = self.installation / '_internal'
        self.internal.mkdir(parents=True)
        (self.installation / 'package-version.txt').write_text('1.19.118', encoding='ascii')
        (self.installation / 'decklab.exe').write_bytes(b'MZ separate predecessor')
        (self.internal / 'release-edition.txt').write_text('community', encoding='ascii')
        stage_archive(ROOT, self.internal)
        manifest = self.internal / NOVNC_MANIFEST
        manifest.parent.mkdir(parents=True)
        shutil.copyfile(ROOT / NOVNC_MANIFEST, manifest)
        self.archive = self.root / 'decklab-1.19.120-web-windows-amd64.zip'

    def build_candidate(self, *, version='1.19.120', include_runtime=True):
        return build(ROOT, self.installation, version, self.archive, required_assets(),
                     include_runtime=include_runtime, metadata_output=self.archive.with_suffix('.json'),
                     platform='windows')

    def test_stages_both_web_modes_without_mutating_the_predecessor(self):
        sources = self.internal / ARCHIVE
        source_digest = sha256(sources.read_bytes()).hexdigest()
        before = set(self.installation.rglob('*'))
        for runtime in (False, True):
            with self.subTest(runtime=runtime):
                digest = self.build_candidate(include_runtime=runtime)
                result = verify(self.installation, self.archive, '1.19.118', 'community')
                self.assertEqual(result, {
                    'scope': 'staging', 'predecessor_sources_sha256': source_digest,
                    'base': {
                        'station_version': '1.19.118', 'edition': 'community',
                        'collector_build_id': sha256(b'MZ separate predecessor').hexdigest(),
                        'agent_build_id': sha256(b'MZ separate predecessor').hexdigest(),
                    },
                    'version': '1.19.120', 'sha256': digest, 'runtime': runtime,
                    'required_browser_files': len(required_assets()),
                })
                self.assertEqual(set(self.installation.rglob('*')), before)

    def test_requires_the_specific_installed_channel_build_and_older_version(self):
        self.build_candidate()
        with self.assertRaisesRegex(ValueError, 'approved input'):
            verify(self.installation, self.archive, '1.19.119', 'community')
        with self.assertRaisesRegex(ValueError, 'approved input'):
            verify(self.installation, self.archive, '1.19.118', 'internal')
        (self.installation / 'decklab.exe').write_bytes(b'MZ different build of the same version')
        with self.assertRaisesRegex(ValueError, 'metadata does not match'):
            verify(self.installation, self.archive, '1.19.118', 'community')
        self.build_candidate(version='1.19.118')
        with self.assertRaisesRegex(ValueError, 'must be newer'):
            verify(self.installation, self.archive, '1.19.118', 'community')

    def test_uses_original_source_archive_to_check_required_assets(self):
        self.build_candidate()
        sources = self.internal / ARCHIVE
        replacement = self.root / 'predecessor.zip'
        with ZipFile(sources) as original, ZipFile(replacement, 'w') as older:
            for info in original.infolist():
                content = original.read(info)
                if info.filename == 'decklab_core/windows_web_update.py':
                    content += (b'\n_installed_required_assets = required_assets\n'
                                b'def required_assets():\n'
                                b"    return _installed_required_assets() | {'static/predecessor-required.js'}\n")
                older.writestr(info, content)
        replacement.replace(sources)
        with self.assertRaisesRegex(ValueError, 'Installed predecessor refused'):
            verify(self.installation, self.archive, '1.19.118', 'community')


if __name__ == '__main__':
    unittest.main()
