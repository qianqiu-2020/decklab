#!/usr/bin/env python3
"""Build and verify a portable, unsigned macOS workstation preview."""
import argparse
import hashlib
import json
import os
from pathlib import Path
import shutil
import stat
import subprocess
import sys
import tempfile
import unicodedata
from zipfile import ZIP_DEFLATED, ZipFile, ZipInfo

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT))
from tools import build_native_gateway, build_terminal_worker, bundle_manifest, macos_flash
from tools import native_catalog, native_station_assets
from tools.frontend_assets import prepare_frontend
from tools.release_inputs import __version__


PLATFORMS = ('darwin-arm64',)
LAUNCHERS = ('Start-DeckLab.command', 'decklabctl')
EXECUTABLES = (*LAUNCHERS, 'decklab', 'terminal-worker/decklab-terminal-worker')


def executables(inventory):
    if any(name.startswith(('flash/', 'flash-loaders/', 'flash-third-party/')) for name in inventory):
        required = {macos_flash.PROGRAM, macos_flash.LIBRARY, 'flash-loaders/manifest.json',
                    'flash-third-party/PRIVATE-COMPONENT.txt', 'flash-third-party/libusb-COPYING.txt'}
        if not required <= inventory.keys():
            raise ValueError('Incomplete macOS USB archive')
        return (*EXECUTABLES, macos_flash.PROGRAM)
    return EXECUTABLES


def verify_archive(path, manifest):
    """Read back the ZIP, including Unix permissions, before replacing a prior build."""
    with ZipFile(path) as archive:
        inventory = manifest['files']
        expected = {*inventory, bundle_manifest.NAME}
        programs = executables(inventory)
        if not set(programs) <= expected or sorted(archive.namelist()) != sorted('DeckLab/' + f for f in expected):
            raise ValueError('Incomplete macOS archive')
        # A case-sensitive builder must not create colliding files for a
        # default, case-insensitive macOS volume.
        if len({unicodedata.normalize('NFD', f).casefold() for f in expected}) != len(expected):
            raise ValueError('Conflicting macOS archive filenames')
        for name in sorted(expected):
            info = archive.getinfo('DeckLab/' + name)
            if name in programs and (info.create_system != 3 or not (info.external_attr >> 16) & 0o100):
                raise ValueError('Missing execute permission for ' + name)
            with archive.open(info) as stream:
                if name == bundle_manifest.NAME:
                    if json.load(stream) != manifest:
                        raise ValueError('Stale macOS archive inventory')
                    continue
                digest = hashlib.sha256()
                for chunk in iter(lambda: stream.read(1024 * 1024), b''):
                    digest.update(chunk)
                if digest.hexdigest() != inventory[name]['sha256'] or info.file_size != inventory[name]['size']:
                    raise ValueError('Unexpected macOS archive content in ' + name)


def package(root, output):
    manifest = bundle_manifest.create(root)
    programs = executables(manifest['files'])
    output.parent.mkdir(parents=True, exist_ok=True)
    with tempfile.TemporaryDirectory(dir=output.parent) as directory:
        staged = Path(directory) / output.name
        with ZipFile(staged, 'w', ZIP_DEFLATED) as archive:
            for name in sorted([*manifest['files'], bundle_manifest.NAME]):
                path = root / name
                # Omit the build machine's timestamps and umask. Preserve
                # the execute bit only on the intended entry points.
                executable = name in programs and path.stat().st_mode & stat.S_IXUSR
                entry = ZipInfo('DeckLab/' + name)
                entry.create_system = 3
                entry.external_attr = (stat.S_IFREG | (0o755 if executable else 0o644)) << 16
                entry.compress_type = ZIP_DEFLATED
                with path.open('rb') as source, archive.open(entry, 'w') as dest:
                    shutil.copyfileobj(source, dest)
        verify_archive(staged, manifest)
        staged.replace(output)
    return output


def build(platform, output, *, xterm_go=None, terminal_worker=None, flash_components=None):
    if platform not in PLATFORMS or (xterm_go is None) == (terminal_worker is None):
        raise ValueError('Select a macOS target and exactly one terminal worker input')
    prepare_frontend()
    arch = platform.removeprefix('darwin-')
    profile = 'usb-preview' if flash_components is not None else 'preview'
    archive = Path(output) / f'decklab-{__version__}-macos-{arch}-{profile}.zip'
    with tempfile.TemporaryDirectory(prefix='decklab-macos-') as directory:
        root = Path(directory) / 'DeckLab'
        root.mkdir()
        if flash_components is not None:
            macos_flash.publish(flash_components, root, platform)
        worker = root / 'terminal-worker'
        if terminal_worker:
            build_terminal_worker.stage_worker(terminal_worker, worker, platform)
        else:
            # The offline worker build uses GOTOOLCHAIN=local. Resolve the
            # module's Go toolchain before entering its isolated build tree.
            goroot = subprocess.check_output(['go', 'env', 'GOROOT'], cwd=build_terminal_worker.SOURCE,
                                             env=dict(os.environ, GOWORK='off', GOFLAGS=''), text=True)
            build_terminal_worker.build(platform, xterm_go, worker, go=str(Path(goroot.strip()) / 'bin/go'))
        build_native_gateway.build(platform, root / 'decklab', station_registry=True)
        native_station_assets.copy_assets(ROOT, root)
        native_catalog.stage(root)
        native_station_assets.resource_digests(root)
        for name in LAUNCHERS:
            shutil.copyfile(ROOT / 'packaging/macos' / name, root / name)
        for name in EXECUTABLES:
            (root / name).chmod(0o755)
        for name in ('LICENSE', 'NOTICE', 'THIRD_PARTY.md'):
            shutil.copyfile(ROOT / name, root / name)
        shutil.copyfile(ROOT / 'docs/operations/install-macos.md', root / 'README.md')
        metadata = {'version': __version__, 'profile': 'macos-' + profile, 'platform': platform}
        (root / 'installation.json').write_text(json.dumps(metadata, indent=2) + '\n', encoding='utf-8')
        return package(root, archive)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--platform', choices=PLATFORMS, default=PLATFORMS[0])
    worker = parser.add_mutually_exclusive_group(required=True)
    worker.add_argument('--xterm-go', type=Path, help='local clone containing the pinned xterm-go revision')
    worker.add_argument('--terminal-worker', type=Path, help='verified terminal worker for the selected platform')
    parser.add_argument('--flash-components', type=Path, help='include the pinned macOS USB executor and library')
    parser.add_argument('--output', type=Path, default=ROOT / 'dist')
    args = parser.parse_args()
    path = build(**vars(args))
    print(build_native_gateway.sha256(path), path)


if __name__ == '__main__':
    main()
