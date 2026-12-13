"""Check the Windows installer notice inventory without building executable code."""
from hashlib import sha256
import json
from pathlib import Path
from tempfile import TemporaryDirectory
import unittest

from tools import stage_windows_native as stage
from tools.package_desktop_runtime import RESOURCE_PATH


class WindowsNoticeTests(unittest.TestCase):
    def setUp(self):
        directory = TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        self.bundle = Path(directory.name)

    def put(self, name, data):
        path = self.bundle / name
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_bytes(data)
        return path

    def test_profile_includes_each_component_and_preserves_notice_bytes(self):
        common = (
            'third-party/mcp-gateway/Go/LICENSE',
            'third-party/visual-runner/licenses.zip',
            '_internal/terminal-worker/xterm-go-LICENSE',
            '_internal/vendor/markdown-it/LICENSE',
            'flash-third-party/LICENSE',
            'platform-tools/NOTICE.txt',
        )
        desktop = (stage.WORKER + '/third-party/Go-LICENSE',
                   stage.WORKER + '/' + RESOURCE_PATH + '/LICENSE')
        self.put('_internal/terminal-worker/decklab-terminal-worker.exe', b'executable')
        self.put('_internal/vendor/xterm.js', b'asset')
        expected = {}
        for profile, names in (('station', common), ('complete', desktop)):
            self.put('installation.json', json.dumps({'profile': profile}).encode())
            for name in names:
                data = name.encode() + b'\r\n'
                self.put(name, data)
                expected[name] = sha256(data).hexdigest()
            with self.subTest(profile=profile):
                stage.finalize(self.bundle)
                index = json.loads((self.bundle / stage.INDEX).read_bytes())
                self.assertEqual(index['files'], expected)
                self.assertEqual(stage.notice_index(self.bundle), index)

    def test_redirected_notice_is_rejected(self):
        notice = self.put('third-party/LICENSE', b'local')
        try:
            (notice.parent / 'alias').symlink_to(notice)
        except OSError:
            self.skipTest('Symbolic links unavailable')
        with self.assertRaisesRegex(ValueError, 'redirected'):
            stage.notice_index(self.bundle)

    def test_legacy_runtime_directory_is_rejected_before_component_loading(self):
        self.put('installation.json', b'{"profile": "station"}')
        self.put('third-party/LICENSE', b'local')
        stage.finalize(self.bundle)
        for name in ('_internal/runtime/node.exe', '_internal/vendor/python/legacy.whl'):
            path = self.put(name, b'legacy')
            with self.subTest(name=name), self.assertRaisesRegex(ValueError, 'Unexpected Windows installation file'):
                stage.verify(self.bundle)
            path.unlink()
            path.parent.rmdir()
