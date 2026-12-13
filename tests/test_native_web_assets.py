"""Native Web release contracts. No installer, browser or candidate is started."""
import hashlib
import json
from pathlib import Path
from tempfile import TemporaryDirectory
import unittest
from unittest.mock import patch
from zipfile import ZipFile

from decklab_core.web_assets import compatibility, MANIFEST
from tools.build_web_assets import build, write_entry
from tools.native_web_assets import (executable_name, inspect_native, LAST_PYTHON, supports_native,
                                     WebSources)
from tools.verify_windows_web_predecessor import verify


class NativeWebComponentTests(unittest.TestCase):
    def setUp(self):
        temp = TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.root = Path(temp.name)
        self.source = self.root / 'source'
        self.source.mkdir()
        (self.source / 'index.html').write_bytes(b'fixture page')
        self.archive = self.root / 'web.zip'
        self.metadata = self.archive.with_suffix('.json')
        self.base = self.root / 'installed'
        self.base.mkdir()
        for name, value in {'release-edition.txt': 'community', '.collector-build-id': 'a' * 64,
                            '.agent-build-id': 'b' * 64}.items():
            (self.base / name).write_text(value, encoding='ascii')
        self.install('1.19.186', 'go-v1')

    def install(self, version, runtime):
        record = {'profile': 'station', 'version': version, 'web_runtime': runtime}
        (self.base / 'installation.json').write_text(json.dumps(record), encoding='utf-8')

    def pack(self, **options):
        return build(self.source, self.base, '1.19.187', self.archive, {'index.html'},
                     metadata_output=self.metadata, **options)

    def test_historical_predecessors_support_only_static_candidates(self):
        self.assertEqual(LAST_PYTHON, (1, 19, 185))
        for version, marker in [('1.19.185', 'go-v1'), ('1.19.186', None), ('1.19.186', 'unrecognized')]:
            self.install(version, marker)
            self.assertFalse(supports_native(self.base, compatibility(self.base)))
            with self.assertRaisesRegex(ValueError, 'Upgrade the station'):
                self.pack()
        self.install('1.19.185', None)
        self.pack(include_runtime=False)
        with ZipFile(self.archive) as bundle:
            self.assertEqual(set(bundle.namelist()), {'index.html', MANIFEST})
        self.assertIs(json.loads(self.metadata.read_bytes())['runtime'], False)

    def test_static_builder_refuses_python_even_under_browser_paths(self):
        with self.assertRaisesRegex(ValueError, 'asset list'):
            build(self.source, self.base, '1.19.187', self.archive,
                  {'index.html', 'static/app.py'}, include_runtime=False)
        self.assertFalse(self.archive.exists())

    def test_malformed_or_unpinned_candidates_are_rejected_before_rebuild(self):
        required = {'index.html'}
        exe = executable_name('linux')
        base = compatibility(self.base)
        for extra in ('decklab_core/control_server.py', 'web-runtime/other', '../outside', ''):
            names = [exe, 'index.html'] + ([extra] if extra else [])
            manifest = dict(base, schema=1, component='linux-web-assets', version='1.19.187',
                            files={name: hashlib.sha256(b'fixture').hexdigest() for name in names})
            with ZipFile(self.archive, 'w') as bundle:
                write_entry(bundle, MANIFEST, json.dumps(manifest).encode())
                for name in names:
                    write_entry(bundle, name, b'fixture')
            with ZipFile(self.archive) as bundle, self.assertRaises(ValueError):
                inspect_native(bundle, '1.19.187', 'community', 'linux', required, base, WebSources(), self.source)

    def test_windows_native_predecessor_uses_verification_only_role(self):
        internal = self.base / '_internal'
        internal.mkdir()
        (internal / 'release-edition.txt').write_text('community', encoding='ascii')
        (self.base / 'package-version.txt').write_text('1.19.186', encoding='ascii')
        (self.base / 'decklab.exe').write_bytes(b'MZ fixture')
        sha = self.pack(include_runtime=False, platform='windows')
        expected = {'base': compatibility(self.base, 'windows'), 'version': '1.19.187', 'sha256': sha,
                    'runtime': False, 'required_browser_files': 1}
        with patch('tools.verify_windows_web_predecessor.subprocess.run') as run:
            run.return_value.returncode = 0
            run.return_value.stdout = json.dumps(expected)
            evidence = verify(self.base, self.archive, '1.19.186', 'community')
        self.assertEqual(run.call_args.args[0][1:], ['update-web', '--verify-archive', str(self.archive.resolve()),
                                                     '--sha256', sha, '--installation', str(self.base.resolve())])
        self.assertEqual(evidence['predecessor_binary_sha256'], expected['base']['collector_build_id'])
        self.assertFalse(Path(run.call_args.kwargs['cwd']).exists())


if __name__ == '__main__':
    unittest.main()
