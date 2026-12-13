import subprocess
import unittest
from pathlib import Path
from unittest.mock import patch

from tools.check_prepared_loaders import check


class OfflineLoaderToolsTests(unittest.TestCase):
    def test_requires_exactly_one_successful_offline_report(self):
        path = Path(__file__)
        report = 'fixture.go:1: offline-loader-report {"ok":true}\n'
        with patch.object(subprocess, 'run') as run:
            with self.assertRaises(ValueError):
                check(path, path, running=True)
            run.assert_not_called()
            for code, output in [(0, 'PASS'), (1, report), (0, report + report)]:
                run.return_value = subprocess.CompletedProcess([], code, output)
                with self.assertRaises(ValueError):
                    check(path, path)
            run.return_value = subprocess.CompletedProcess([], 0, report)
            self.assertEqual(check(path, path, path, True), {'ok': True})
            self.assertIn('-run=^TestOfflinePreparedLoaders$', run.call_args.args[0])
            self.assertEqual(run.call_args.kwargs['env']['DECKLAB_TEST_LOADER_RUNNING'], '1')
