"""Verify the optional Windows terminal layout and switching from a cached build."""
import hashlib
import json
from pathlib import Path
import struct
import tempfile
import unittest
from unittest.mock import patch

from tools import build_terminal_worker as native
from tools import windows_frozen_inputs as stage


def digest(data):
    return hashlib.sha256(data).hexdigest()


class WindowsTerminalWorkerTests(unittest.TestCase):
    def setUp(self):
        scratch = tempfile.TemporaryDirectory()
        self.addCleanup(scratch.cleanup)
        self.root = Path(scratch.name)
        self.bundle = self.root / 'bundle'
        self.internal = self.bundle / '_internal'
        self.internal.mkdir(parents=True)
        self.worker = self.root / 'worker'
        self.worker.mkdir()
        # A minimal non-runnable x64 PE header suffices for package checks.
        self.binary = bytearray(70)
        self.binary[:2] = b'MZ'
        struct.pack_into('<I', self.binary, 60, 64)
        self.binary[64:] = b'PE\0\0\x64\x86'
        self.executable = self.worker / 'decklab-terminal-worker.exe'
        for file in native.NOTICES:
            (self.worker / file).write_bytes(file.encode())
        self.prepare_worker()
        for file in ('node.exe', 'LICENSE', 'source.json'):
            path = self.root / 'build/terminal-runtime' / file
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_bytes(file.encode())
        for name in stage.NODE_SCRIPTS:
            path = self.root / name
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_bytes(name.encode())
        root = patch.object(stage, 'ROOT', self.root)
        root.start()
        self.addCleanup(root.stop)

    def prepare_worker(self):
        self.executable.write_bytes(self.binary)
        files = {file.name: digest(file.read_bytes()) for file in self.worker.iterdir() if file.name != 'source.json'}
        (self.worker / 'source.json').write_text(json.dumps({
            'worker': self.executable.name, 'platform': 'windows-amd64', 'go_version': 'go1.26.0',
            'xterm_go_revision': native.XTERM_GO_REVISION, 'sha256': files,
            'source': {name: digest(data) for name, data in native.source_inputs().items()},
        }), encoding='utf-8')

    def test_cached_build_can_switch_layout_and_refresh_same_source_worker(self):
        stage.stage_terminal(self.internal)
        self.assertIsNone(stage.terminal_worker_receipt(self.bundle))
        self.assertTrue(all((self.internal / name).is_file() for name in stage.NODE_FILES))
        stage.stage_terminal(self.internal, self.worker)
        self.assertTrue(all(not (self.internal / name).exists() for name in stage.NODE_FILES))
        first = stage.terminal_worker_receipt(self.bundle)
        self.assertEqual(first['files'][self.executable.name], digest(self.binary))
        self.binary.extend(b'updated worker')
        self.prepare_worker()
        stage.stage_terminal(self.internal, self.worker)
        second = stage.terminal_worker_receipt(self.bundle)
        self.assertNotEqual(first['manifest_sha256'], second['manifest_sha256'])
        self.assertEqual(second['files'][self.executable.name], digest(self.binary))
        stage.stage_terminal(self.internal)
        self.assertIsNone(stage.terminal_worker_receipt(self.bundle))
        self.assertTrue(all((self.internal / name).is_file() for name in stage.NODE_FILES))

    def test_bad_worker_is_rejected_before_removing_previous_node(self):
        stage.stage_terminal(self.internal)
        self.executable.write_bytes(b'corrupt')
        with self.assertRaisesRegex(ValueError, 'differ from their inventory'):
            stage.stage_terminal(self.internal, self.worker)
        self.assertTrue(all((self.internal / name).is_file() for name in stage.NODE_FILES))
        self.assertIsNone(stage.terminal_worker_receipt(self.bundle))

    def test_packaged_notices_and_node_leftovers_are_verified(self):
        stage.stage_terminal(self.internal, self.worker)
        (self.internal / 'runtime').mkdir()
        legacy = self.internal / 'runtime/node.exe'
        legacy.touch()
        with self.assertRaisesRegex(ValueError, 'still contains Node'):
            stage.terminal_worker_receipt(self.bundle)
        legacy.unlink()
        (self.internal / stage.NATIVE_TERMINAL / 'Go-LICENSE').write_bytes(b'modified')
        with self.assertRaisesRegex(ValueError, 'differ from their inventory'):
            stage.terminal_worker_receipt(self.bundle)


if __name__ == '__main__':
    unittest.main()
