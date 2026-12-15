#!/usr/bin/env python3
"""Watch Go and browser sources against the workstation's simulated boards."""
import argparse
from html import escape
import json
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

from tools import demo_station, native_catalog
from tools.contract_snapshot import FLASH_SKILL
from tools.dev_go import build_gateway, gateway_sources


def source_state():
    sources = {}
    for path in (*gateway_sources(), ROOT / 'native/mcp-gateway/mcp-catalog.json', ROOT / FLASH_SKILL):
        try:
            info = path.stat()
        except FileNotFoundError:
            continue
        sources[path] = (info.st_mtime_ns, info.st_size)
    return sources


def write(path, data):
    if path.is_file() and path.read_bytes() == data:
        return
    path.parent.mkdir(parents=True, exist_ok=True)
    pending = path.with_suffix(path.suffix + '.tmp')
    pending.write_bytes(data)
    pending.replace(path)


def publish(scratch, root, generation):
    # Write the index last. Its ETag signals that all assets for the revision
    # are ready. Only the temporary tree gets the development script.
    for folder in (ROOT / 'static', scratch / 'static'):
        for source in folder.rglob('*'):
            if source.is_file() and not source.is_symlink() and not source.name.endswith('.tmp'):
                if source.suffix == '.js' and folder.parent == ROOT:
                    continue
                write(root / 'static' / source.relative_to(folder), source.read_bytes())
    state = json.loads((scratch / 'revision.json').read_text(encoding='utf-8'))
    state['backend'] = str(generation)
    client = (scratch / 'reload-client.js').read_text(encoding='utf-8')
    revision = escape(json.dumps(state, separators=(',', ':')), quote=True)
    script = f'<script data-revision="{revision}">{client}</script>'
    page = (ROOT / 'index.html').read_text(encoding='utf-8')
    write(root / 'index.html', page.replace('</head>', script + '</head>', 1).encode())


def serve(node, port, scratch):
    bundle = scratch / 'station'
    root = demo_station.assets(bundle)
    frontend = subprocess.Popen([node, str(ROOT / 'frontend/dev.mjs'), str(scratch)], cwd=ROOT)
    backend = None
    try:
        revision = scratch / 'revision.json'
        while not revision.is_file():
            if frontend.poll() is not None:
                return frontend.returncode
            time.sleep(.15)
        observed = source_state()
        binary = demo_station.stage(bundle, development=True)
        generation = 0
        seen = None
        while frontend.poll() is None:
            current = source_state()
            if current != observed:
                observed = current
                try:
                    data = native_catalog.content()
                    candidate = build_gateway(scratch / 'next')
                except (ValueError, OSError, subprocess.CalledProcessError) as error:
                    print(f'Keeping the last working build: {error}', file=sys.stderr)
                    continue
                demo_station.stop(backend)
                candidate.replace(binary)
                write(root / 'mcp-catalog.json', data)
                backend = None
                generation += 1
            changed = revision.stat().st_mtime_ns
            if not backend or changed != seen:
                publish(scratch, root, generation)
                seen = changed
            if backend is None:
                backend = demo_station.start(binary, port)
            if backend.poll() is not None:
                return backend.returncode
            time.sleep(.2)
        return frontend.returncode
    finally:
        demo_station.stop(backend)
        demo_station.stop(frontend)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--port', type=int, default=8899)
    args = parser.parse_args()
    if not 1 <= args.port <= 65535:
        parser.error('port must be between 1 and 65535')
    node = shutil.which('node')
    if not node or not (ROOT / 'frontend/node_modules/typescript').is_dir():
        parser.error('install Node.js and run npm --prefix frontend ci')
    signal.signal(signal.SIGTERM, demo_station.interrupt)
    try:
        with tempfile.TemporaryDirectory(prefix='decklab-dev-') as directory:
            return serve(node, args.port, Path(directory))
    except KeyboardInterrupt:
        return 0
    except (OSError, ValueError, subprocess.CalledProcessError) as error:
        print(f'Development server: {error}', file=sys.stderr)
        return 1


if __name__ == '__main__':
    raise SystemExit(main())
