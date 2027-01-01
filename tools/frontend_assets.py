"""Build the station and fleet browser bundles from the locked frontend sources."""
from contextlib import contextmanager
from hashlib import sha256
import json
import os
from pathlib import Path
import shutil
import subprocess
import sys
import time


ROOT = Path(__file__).resolve().parents[1]
FLEET_BUNDLE = 'native/fleet-center/ui/app.js'


@contextmanager
def build_lock(path):
    with path.open('a+b') as lock:
        if os.name == 'nt':
            import msvcrt

            deadline = time.monotonic() + 180
            while True:
                try:
                    lock.seek(0)
                    msvcrt.locking(lock.fileno(), msvcrt.LK_LOCK, 1)
                    break
                except OSError:
                    if time.monotonic() >= deadline:
                        raise
        else:
            import fcntl

            fcntl.flock(lock, fcntl.LOCK_EX)
        yield


def asset_digests(root):
    files = [*(root / 'static').glob('*.js'), root / FLEET_BUNDLE]
    return {path.relative_to(root).as_posix(): sha256(path.read_bytes()).hexdigest()
            for path in files if path.is_file()}


def prepare_frontend(root=ROOT, *, check_fixtures=False):
    root = Path(root).resolve()
    frontend = root / 'frontend'
    state_path = frontend / '.build-state.json'
    with build_lock(frontend / '.build.lock'):
        inputs = sorted((*frontend.glob('*.mjs'), *frontend.glob('*.json'),
                         *(frontend / 'src').rglob('*.ts'), *(frontend / 'src').rglob('*.tsx'),
                         *(root / 'native/mcp-gateway/internal/desktopentry').glob('open.*'),
                         *(root / 'examples/serial-drivers').glob('*.json'), root / 'index.html'))
        digest = sha256()
        for path in inputs:
            if path != state_path:
                digest.update(path.relative_to(root).as_posix().encode() + b'\0')
                digest.update(sha256(path.read_bytes()).digest())
        key = digest.hexdigest()
        receipt = b''
        try:
            receipt = state_path.read_bytes()
            state = json.loads(receipt)
        except (FileNotFoundError, json.JSONDecodeError):
            state = {}
        if not isinstance(state, dict):
            state = {}
        lock_digest = sha256((frontend / 'package-lock.json').read_bytes()).hexdigest()
        # An isolated builder can provide the exact receipt from the job that
        # compiled these sources. Never infer this mode from files in a checkout.
        pinned = os.environ.get('DECKLAB_BUILD_FRONTEND_SHA256')
        if pinned is not None:
            if check_fixtures:
                raise ValueError('Fixture checks require a fresh browser build')
            dependencies = state.get('dependencies')
            assets = asset_digests(root)
            if (sha256(receipt).hexdigest() != pinned or state.get('source') != key
                    or not isinstance(dependencies, list) or len(dependencies) != 2
                    or dependencies[0] != lock_digest or not dependencies[1]
                    or FLEET_BUNDLE not in assets or 'static/app.js' not in assets
                    or state.get('assets') != assets
                    or any((root / path).is_symlink() for path in assets)):
                raise ValueError('Prebuilt browser assets do not match the pinned build receipt and source')
            return
        installed_lock = frontend / 'node_modules/.package-lock.json'
        if installed_lock.is_file() and all((frontend / 'node_modules' / name).is_file() for name in
                                           ('typescript/bin/tsc', 'esbuild/package.json', 'preact/package.json')):
            installed_digest = sha256(installed_lock.read_bytes()).hexdigest()
        else:
            installed_digest = ''
        dependencies = [lock_digest, installed_digest]
        if (not check_fixtures and state.get('source') == key and state.get('dependencies') == dependencies
                and installed_digest and state.get('assets') == asset_digests(root)):
            return
        node = shutil.which('node')
        if not node:
            raise RuntimeError('Install Node.js and npm to build the DeckLab browser assets.')
        if not installed_digest or state.get('dependencies') != dependencies:
            # npm ci empties node_modules through the link, so it would
            # delete the packages of the checkout the link points to.
            modules = frontend / 'node_modules'
            if modules.is_symlink() or getattr(modules, 'is_junction', lambda: False)():
                raise RuntimeError(f'{modules} links to another directory, and npm ci would delete the packages '
                                   'there. Remove the link and build again.')
            npm = shutil.which('npm.cmd' if os.name == 'nt' else 'npm')
            if not npm:
                raise RuntimeError('Install npm to restore the locked DeckLab frontend dependencies.')
            subprocess.run([npm, 'ci', '--include=dev', '--ignore-scripts', '--no-audit',
                            '--no-fund', '--prefer-offline'], cwd=frontend, check=True, stdout=sys.stderr)
            dependencies[1] = sha256(installed_lock.read_bytes()).hexdigest()
        build = [node, 'frontend/build.mjs']
        if check_fixtures:
            build.append('--check-fixtures')
        subprocess.run(build, cwd=root, check=True, stdout=sys.stderr)
        state_path.write_text(json.dumps({'source': key, 'dependencies': dependencies,
                                          'assets': asset_digests(root)}) + '\n', encoding='utf-8')


if __name__ == '__main__':
    import argparse
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--check-fixtures', action='store_true')
    prepare_frontend(check_fixtures=parser.parse_args().check_fixtures)
