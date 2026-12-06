#!/usr/bin/env python3
"""Run the source development server with simulated boards and live reload."""

import argparse
from pathlib import Path
import shutil
import signal
import subprocess
import sys
import tempfile
import time


ROOT = Path(__file__).resolve().parents[1]
if __package__ is None:
    sys.path.insert(0, str(ROOT))

POLL_INTERVAL = 0.2
SAVE_DEBOUNCE = 0.15


def source_state(paths):
    sources = {}
    for path in paths:
        try:
            info = path.stat()
        except FileNotFoundError:
            continue  # Editors can replace a path between enumeration and stat.
        sources[path] = (info.st_mtime_ns, info.st_size)
    return sources


def python_sources():
    for name in ('decklab_demo.py', 'decklab_mcp.py', 'decklabctl.py'):
        yield ROOT / name
    for directory in ('decklab_core', 'decklab_fleet'):
        yield from (ROOT / directory).rglob('*.py')


def stop_process(process):
    if process.poll() is not None:
        return
    process.terminate()
    try:
        process.wait(timeout=4)
    except subprocess.TimeoutExpired:
        process.kill()
        process.wait()


def serve(node, port, scratch, native_gateway, *, native_registry=False):
    # Use a new bytecode prefix. Same-size saves within one second must not reuse
    # an existing __pycache__ file when the development process starts again.
    demo = [sys.executable, '-B', '-X', f'pycache_prefix={scratch / "pycache"}',
            str(ROOT / 'decklab_demo.py'), '--port', str(port), '--dev-assets', str(scratch)]
    gateway = None
    gateway_state = {}
    if native_gateway:
        from tools.dev_go import build_gateway, gateway_sources
        next_gateway_dir = scratch / 'gateway-next'
        gateway_state = source_state(gateway_sources())
        print('Building the native Go gateway with the local Go cache.', flush=True)
        gateway = build_gateway(scratch / 'gateway')

    def start_backend():
        args = demo + (['--native-gateway', str(gateway)] if gateway else [])
        if native_registry:
            args.append('--native-registry')
        return subprocess.Popen(args, cwd=ROOT)

    frontend = subprocess.Popen([node, str(ROOT / 'frontend' / 'dev.mjs'), str(scratch)], cwd=ROOT)
    backend = None
    try:
        initial_build_deadline = time.monotonic() + 6
        while not (scratch / 'revision.json').is_file() and time.monotonic() < initial_build_deadline:
            if frontend.poll() is not None:
                return frontend.returncode
            time.sleep(POLL_INTERVAL)
        observed = source_state(python_sources())
        restart_at = None
        python_changed = False
        gateway_changed = False
        restarted = False
        exit_reported = False
        backend = start_backend()
        while True:
            if frontend.poll() is not None:
                return frontend.returncode
            current = source_state(python_sources())
            now = time.monotonic()
            if current != observed:
                observed = current
                restart_at = now + SAVE_DEBOUNCE
                python_changed = True
            if native_gateway:
                current_gateway = source_state(gateway_sources())
                if current_gateway != gateway_state:
                    gateway_state = current_gateway
                    restart_at = now + SAVE_DEBOUNCE
                    gateway_changed = True
            if restart_at is not None and now >= restart_at:
                next_gateway = None
                if gateway_changed:
                    try:
                        next_gateway = build_gateway(next_gateway_dir)
                    except (OSError, RuntimeError, subprocess.CalledProcessError) as error:
                        shutil.rmtree(next_gateway_dir, ignore_errors=True)
                        print(f'Go rebuild failed: {error}. The previous gateway remains available.',
                              file=sys.stderr, flush=True)
                if python_changed or next_gateway is not None:
                    print('Restarting the simulated backend.', flush=True)
                    stop_process(backend)
                    if next_gateway is not None:
                        next_gateway_dir = gateway.parent
                        gateway = next_gateway
                        shutil.rmtree(next_gateway_dir, ignore_errors=True)
                    backend = start_backend()
                    restarted = True
                    exit_reported = False
                gateway_changed = False
                python_changed = False
                restart_at = None
            if backend.poll() is not None:
                if not restarted and restart_at is None:
                    return backend.returncode
                if not exit_reported:
                    print('The simulated backend exited. Save a Python file to retry.', file=sys.stderr, flush=True)
                    exit_reported = True
            time.sleep(POLL_INTERVAL)
    finally:
        if backend is not None:
            stop_process(backend)
        stop_process(frontend)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--port', type=int, default=8899, help='local browser port (default: 8899)')
    parser.add_argument('--native-gateway', action='store_true', help='build and watch the native Go MCP gateway')
    parser.add_argument('--native-registry', action='store_true',
                        help='build and watch Go and let it own the temporary board registry')
    args = parser.parse_args()
    if not 1 <= args.port <= 65535:
        parser.error('--port must be between 1 and 65535')
    node = shutil.which('node')
    if not node:
        parser.error('Node.js is required for the frontend watcher')
    if not (ROOT / 'frontend' / 'node_modules' / 'typescript').is_dir():
        parser.error('install frontend dependencies with npm --prefix frontend ci')

    def interrupt(_signum, _frame):
        raise KeyboardInterrupt

    signal.signal(signal.SIGTERM, interrupt)
    try:
        with tempfile.TemporaryDirectory(prefix='decklab-dev-') as directory:
            return serve(node, args.port, Path(directory), args.native_gateway or args.native_registry,
                         native_registry=args.native_registry)
    except KeyboardInterrupt:
        return 0
    except (OSError, RuntimeError, subprocess.CalledProcessError) as error:
        print(f'Development server: {error}', file=sys.stderr)
        return 1


if __name__ == '__main__':
    raise SystemExit(main())
