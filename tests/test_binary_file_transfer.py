"""Exercise the board-side file protocol in temporary local directories."""
from contextlib import contextmanager
import hashlib
import os
from pathlib import Path
import subprocess
import tempfile
import unittest
from unittest.mock import patch

from decklab_core.binary_file_transfer import BINARY_CHUNK_SIZE, BinaryFileTransfer
from decklab_core.file_transfer import TransferError
from decklab_core.tasks import TaskCancelled


class LocalPipe:
    def __init__(self, process):
        self.process = process

    def read(self, size):
        return self.process.stdout.read(size)

    def write(self, data):
        self.process.stdin.write(data)

    def close_input(self):
        self.process.stdin.close()

    def finish(self):
        if self.read(1) or self.process.wait(timeout=4):
            raise TransferError('unconfirmed binary fixture output', 502)


class LocalShell:
    def __init__(self, check):
        self.check = check
        self.streams = 0
        self.commands = 0
        self.lose_promotion_receipt = False
        self.lose_prepare_receipt = False

    def __call__(self, command, timeout=45, *, check=None):
        (self.check if check is None else check)()
        self.commands += 1
        result = subprocess.run(['/bin/sh', '-c', command], capture_output=True, text=True,
                                check=True, timeout=timeout)
        if self.lose_promotion_receipt and 'mv -f -- ' in command:
            self.lose_promotion_receipt = False
            raise TransferError('lost reply', 502)
        if self.lose_prepare_receipt and 'mkdir -- ' in command:
            self.lose_prepare_receipt = False
            raise TransferError('lost prepare reply', 502)
        return result.stdout

    @contextmanager
    def open_stream(self, command, timeout=45, *, check):
        check()
        self.streams += 1
        with subprocess.Popen(['/bin/sh', '-c', command], stdin=subprocess.PIPE,
                              stdout=subprocess.PIPE, stderr=subprocess.DEVNULL) as process:
            try:
                yield LocalPipe(process)
            finally:
                if process.poll() is None:
                    process.kill()
                try:
                    process.stdin.close()
                except BrokenPipeError:
                    # Abort can kill the reader before the local pipe flushes.
                    pass


@unittest.skipUnless(os.name == 'posix', 'uses a local board POSIX shell fixture')
class BinaryFileTransferTests(unittest.TestCase):
    def setUp(self):
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        self.root = Path(directory.name)
        self.shell = LocalShell(self.check)
        self.transfer = BinaryFileTransfer(self.shell, self.check)
        self.addCleanup(self.transfer.abort, check=lambda: None)
        self.cancelled = False

    def check(self):
        if self.cancelled:
            raise TaskCancelled('cancelled')

    def test_multiblock_roundtrip_uses_one_stream_and_two_control_commands_each(self):
        data = bytes(range(256)) * (3 * BINARY_CHUNK_SIZE // 256 + 5)
        digest = hashlib.sha256(data).hexdigest()
        target = self.root / '- name "with" quotes and Unicode 水'
        self.transfer.start('upload', str(target), len(data))
        for offset in range(0, len(data), BINARY_CHUNK_SIZE):
            self.transfer.write(offset, data[offset:offset + BINARY_CHUNK_SIZE])
            self.assertFalse(target.exists())
        self.assertEqual(self.transfer.finish(digest)['sha256'], digest)
        self.assertEqual(target.read_bytes(), data)
        self.assertEqual((self.shell.streams, self.shell.commands), (1, 2))

        metadata = self.transfer.start('download', str(target))
        self.assertEqual((metadata['size'], metadata['sha256']), (len(data), digest))
        read = bytearray()
        while len(read) < len(data):
            read.extend(self.transfer.read(len(read), BINARY_CHUNK_SIZE))
        self.assertEqual(read, data)
        self.assertEqual(self.transfer.finish()['sha256'], digest)
        self.assertEqual((self.shell.streams, self.shell.commands), (2, 4))
        self.assertEqual(list(self.root.glob('.decklab-*')), [])

    def test_no_clobber_when_a_target_appears_during_upload(self):
        target = self.root / 'destination'
        self.transfer.start('upload', str(target), 3)
        self.transfer.write(0, b'new')
        target.write_bytes(b'original')
        with self.assertRaisesRegex(TransferError, 'exists'):
            self.transfer.finish()
        self.transfer.abort()
        self.assertEqual(target.read_bytes(), b'original')
        self.assertEqual(list(self.root.glob('.decklab-*')), [])

    def test_overwrite_does_not_follow_a_destination_symlink(self):
        original = self.root / 'original'
        original.write_bytes(b'original')
        target = self.root / 'destination'
        target.symlink_to(original)
        self.transfer.start('upload', str(target), 3, overwrite=True)
        self.transfer.write(0, b'new')
        self.shell.lose_promotion_receipt = True
        self.assertEqual(self.transfer.finish()['size'], 3)
        self.assertFalse(target.is_symlink())
        self.assertEqual(target.read_bytes(), b'new')
        self.assertEqual(original.read_bytes(), b'original')

    def test_expected_hash_is_required_before_publication(self):
        target = self.root / 'destination'
        self.transfer.start('upload', str(target), 3)
        self.transfer.write(0, b'abc')
        with self.assertRaisesRegex(TransferError, 'SHA-256'):
            self.transfer.finish('0' * 64)
        self.assertFalse(target.exists())
        self.cancelled = True
        self.transfer.abort(check=lambda: None)
        self.assertEqual(list(self.root.glob('.decklab-*')), [])

    def test_changed_source_is_not_accepted_even_after_all_bytes_arrive(self):
        source = self.root / 'source'
        source.write_bytes(b'abc')
        self.transfer.start('download', str(source))
        self.assertEqual(self.transfer.read(0, 3), b'abc')
        source.write_bytes(b'def')
        with self.assertRaisesRegex(TransferError, '发生变化'):
            self.transfer.finish()

    def test_empty_file_and_interrupted_upload_cleanup(self):
        target = self.root / 'empty'
        self.transfer.start('upload', str(target), 0)
        self.transfer.finish()
        self.transfer.start('download', str(target))
        self.assertEqual(self.transfer.finish()['size'], 0)
        target = self.root / 'incomplete'
        self.transfer.start('upload', str(target), 10)
        self.transfer.write(0, b'abc')
        self.transfer.abort()
        self.assertFalse(target.exists())
        self.assertEqual(list(self.root.glob('.decklab-*')), [])

    def test_cleanup_after_an_ambiguous_prepare_receipt(self):
        target = self.root / 'destination'
        self.shell.lose_prepare_receipt = True
        with self.assertRaisesRegex(TransferError, 'lost prepare reply'):
            self.transfer.start('upload', str(target), 3)
        self.assertEqual(len(list(self.root.glob('.decklab-*'))), 1)
        self.transfer.abort()
        self.assertEqual(list(self.root.glob('.decklab-*')), [])

    def test_cleanup_does_not_touch_a_foreign_staging_directory(self):
        target = self.root / 'destination'
        staging = self.root / ('.decklab-' + '1' * 24 + '.part')
        staging.mkdir()
        (staging / '.owner').write_text('foreign')
        (staging / target.name).write_bytes(b'contents')
        with patch('decklab_core.binary_file_transfer.secrets.token_hex', side_effect=['1' * 24, '2' * 24]):
            with self.assertRaisesRegex(TransferError, 'create'):
                self.transfer.start('upload', str(target), 3)
        self.transfer.abort()
        self.assertEqual((staging / target.name).read_bytes(), b'contents')
        self.assertEqual((staging / '.owner').read_text(), 'foreign')
