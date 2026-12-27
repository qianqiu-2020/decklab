"""Command-level compatibility. Archive and device tree fixtures live in stationram."""
import contextlib
import io
import json
from pathlib import Path
import platform
import subprocess
import sys
import tempfile
import unittest
from unittest.mock import patch

from tools import prepare_ramboot


class PrepareRAMBootTests(unittest.TestCase):
    @patch.object(sys, 'platform', 'darwin')
    @patch.object(platform, 'machine', return_value='arm64')
    def test_use_candidate_and_preserve_receipt(self, _machine):
        with tempfile.TemporaryDirectory() as directory:
            gateway = Path(directory) / 'candidate'
            gateway.touch()
            args = ['prepare_ramboot.py', 'example image.tar', '--gateway', str(gateway),
                    '--board-model', 'SpacemiT K3 Pico-ITX', '--ram-bytes', '32000000000',
                    '--output', 'result', '--expected-sha256', 'a' * 64]
            receipt = {'files': {'Image': {'size': 1}}, 'board_model': args[5]}
            output = io.StringIO()
            with patch.object(sys, 'argv', args), contextlib.redirect_stdout(output), patch.object(
                    subprocess, 'run', return_value=subprocess.CompletedProcess([], 0, json.dumps(receipt))) as run:
                self.assertEqual(prepare_ramboot.main(), 0)
            command = list(map(str, run.call_args.args[0]))
            self.assertEqual(command, [str(gateway.resolve()), 'prepare-ramboot', '--board-model', args[5],
                                       '--ram-bytes', args[7], '--output', 'result', '--assets',
                                       str(gateway.resolve().parent), '--expected-sha256', 'a' * 64,
                                       '--', args[1]])
            self.assertEqual(json.loads(output.getvalue()), receipt)

    @patch.object(sys, 'platform', 'linux')
    def test_native_rejection_is_a_task_failure(self):
        args = ['prepare_ramboot.py', 'archive', '--gateway', sys.executable, '--board-model', 'unknown',
                '--ram-bytes', '32000000000', '--output', 'result', '--task-result']
        output = io.StringIO()
        with patch.object(sys, 'argv', args), contextlib.redirect_stdout(output), patch.object(
                subprocess, 'run', return_value=subprocess.CompletedProcess([], 1, '', 'unsupported board')):
            self.assertEqual(prepare_ramboot.main(), 1)
        self.assertEqual(json.loads(output.getvalue()), {'error': 'unsupported board'})

    def test_unsupported_platform(self):
        args = ['prepare_ramboot.py', 'archive', '--gateway', sys.executable, '--board-model', 'unknown',
                '--ram-bytes', '32000000000', '--output', 'result']
        for system, machine in [('darwin', 'x86_64'), ('win32', 'ARM64')]:
            with self.subTest(system=system), patch.object(sys, 'argv', args), patch.object(
                    sys, 'platform', system), patch.object(platform, 'machine', return_value=machine), patch.object(
                    subprocess, 'run') as run, contextlib.redirect_stderr(io.StringIO()), self.assertRaises(SystemExit):
                prepare_ramboot.main()
            run.assert_not_called()
