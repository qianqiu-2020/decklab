#!/usr/bin/env python3
"""Stage the real Go workstation with simulated boards in a temporary directory."""
import argparse
import os
from pathlib import Path
import shutil
import signal
import subprocess
import sys
import tempfile

ROOT = Path(__file__).resolve().parents[1]
if __package__ is None:
    sys.path.insert(0, str(ROOT))

from tools import native_catalog
from tools.dev_go import build_gateway
from tools.frontend_assets import prepare_frontend
from tools.native_station_assets import copy_assets


def assets(directory):
    return directory / '_internal' if os.name == 'nt' else directory


def stage(directory, gateway=None, *, development=False):
    if not development:
        prepare_frontend()
    directory.mkdir(parents=True, exist_ok=True)
    root = assets(directory)
    copy_assets(ROOT, root)
    native_catalog.stage(root)
    terminal = os.environ.get('DECKLAB_TEST_TERMINAL_WORKER') or os.environ.get('DECKLAB_TERMINAL_GO_WORKER')
    if terminal:
        name = 'decklab-terminal-worker' + ('.exe' if os.name == 'nt' else '')
        (root / 'terminal-worker').mkdir()
        shutil.copy2(terminal, root / 'terminal-worker' / name)
    if gateway is None:
        return build_gateway(directory)
    return Path(shutil.copy2(gateway, directory / Path(gateway).name))


def start(executable, port):
    # The native demo discards station configuration before opening any store.
    # Keep even the OS temporary directory private to this run.
    directory = str(executable.parent)
    env = dict(os.environ, TEMP=directory, TMP=directory, TMPDIR=directory)
    return subprocess.Popen([str(executable), 'demo', '--port', str(port)], cwd=directory, env=env)


def stop(process):
    if process and process.poll() is None:
        process.terminate()
        try:
            process.wait(timeout=6)
        except subprocess.TimeoutExpired:
            process.kill()
            process.wait()


def interrupt(_signal, _frame):
    raise KeyboardInterrupt


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--port', type=int, default=8899)
    parser.add_argument('--native-gateway', type=Path, help='test an existing native station binary')
    args = parser.parse_args()
    if not 0 <= args.port <= 65535:
        parser.error('port must be between 0 and 65535')
    signal.signal(signal.SIGTERM, interrupt)
    try:
        with tempfile.TemporaryDirectory(prefix='decklab-source-') as tmp:
            binary = stage(Path(tmp), args.native_gateway)
            # Keep the browser audit on this stream, after any build output.
            print('Starting DeckLab native demo', file=sys.stderr, flush=True)
            process = start(binary, args.port)
            try:
                return process.wait()
            finally:
                stop(process)
    except KeyboardInterrupt:
        return 0


if __name__ == '__main__':
    raise SystemExit(main())
