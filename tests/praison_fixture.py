import os
from pathlib import Path
from unittest import SkipTest
from unittest.mock import patch


def visual_runner_fixture():
    path = os.environ.get('DECKLAB_TEST_VISUAL_RUNNER')
    if not path:
        raise SkipTest('Set DECKLAB_TEST_VISUAL_RUNNER to test the compiled PraisonAI runner')
    return patch('decklab_core.visual_runner.runner_path', return_value=Path(path).resolve())
