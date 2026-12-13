"""Verify the packaged Go terminal, source binding and installer receipt."""
import hashlib
import json
from pathlib import Path
import struct
import tempfile
import unittest

from tools import build_terminal_worker as native
from tools import stage_windows_native as stage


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
        self.destination = self.internal / 'terminal-worker'

    def prepare_worker(self):
        self.executable.write_bytes(self.binary)
        files = {file.name: digest(file.read_bytes()) for file in self.worker.iterdir() if file.name != 'source.json'}
        (self.worker / 'source.json').write_text(json.dumps({
            'worker': self.executable.name, 'platform': 'windows-amd64', 'go_version': 'go1.26.0',
            'xterm_go_revision': native.XTERM_GO_REVISION, 'sha256': files,
            'source': native.terminal_source_digests(),
        }), encoding='utf-8')

    def test_installed_receipt_binds_the_original_manifest_and_current_sources(self):
        manifest = native.stage_worker(self.worker, self.destination, stage.PLATFORM)
        receipt = stage.terminal_receipt(self.internal)
        raw = (self.worker / 'source.json').read_bytes()
        self.assertEqual(receipt['manifest_json'].encode(), raw)
        self.assertEqual(receipt['manifest_sha256'], digest(raw))
        self.assertEqual(receipt['files'][self.executable.name], digest(self.binary))
        sources = native.terminal_source_digests()
        self.assertEqual(native.check_windows_worker_source(receipt, sources), manifest)
        with self.assertRaisesRegex(ValueError, 'manifest differs'):
            native.check_windows_worker_source(dict(receipt, manifest_json=raw.decode() + ' '), sources)
        with self.assertRaisesRegex(ValueError, 'provenance'):
            native.check_windows_worker_source(receipt, {**sources, 'go.mod': '0' * 64})

    def test_invalid_worker_or_existing_destination_prevents_staging(self):
        self.executable.write_bytes(b'corrupt')
        with self.assertRaisesRegex(ValueError, 'differ from their inventory'):
            native.stage_worker(self.worker, self.destination, stage.PLATFORM)
        self.assertFalse(self.destination.exists())
        self.prepare_worker()
        native.stage_worker(self.worker, self.destination, stage.PLATFORM)
        self.binary.extend(b'new build')
        self.prepare_worker()
        with self.assertRaises(FileExistsError):
            native.stage_worker(self.worker, self.destination, stage.PLATFORM)
        self.assertNotEqual((self.destination / self.executable.name).read_bytes(), self.binary)

    def test_modified_notice_and_unexpected_executable_are_rejected(self):
        native.stage_worker(self.worker, self.destination, stage.PLATFORM)
        extra = self.destination / 'node.exe'
        extra.touch()
        with self.assertRaisesRegex(ValueError, 'unexpected'):
            stage.terminal_receipt(self.internal)
        extra.unlink()
        (self.destination / 'Go-LICENSE').write_bytes(b'modified')
        with self.assertRaisesRegex(ValueError, 'differ from their inventory'):
            stage.terminal_receipt(self.internal)
