"""Stage reviewed macOS USB inputs. Never fetch components or execute a target binary."""
import json
from pathlib import Path
import shutil

from tools import build_native_gateway, install_components, package_flash_loaders


COMPONENTS = Path(__file__).resolve().parents[1] / 'packaging/flash-components'
PROGRAM = 'flash/decklab-flash'
IMPORTER = 'flash/decklab-import'
LIBRARY = 'flash/libusb-1.0.dylib'
NOTICES = 'flash-third-party'
LOADERS = 'flash-loaders'


def importer_digest(platform):
    manifest = Path(__file__).resolve().parents[1] / 'native/mcp-gateway/internal/stationflash/import.sha256'
    matches = [sha for sha, path in (row.split() for row in manifest.read_text().splitlines())
               if path == platform + '/decklab-import']
    if len(matches) != 1:
        raise ValueError('Expected one reviewed macOS image importer')
    return matches[0]


def checked_copy(source, destination, sha256):
    install_components.regular(source)
    if not 0 < source.stat().st_size <= 32 * 1024 ** 2:
        raise ValueError('Invalid macOS component size for ' + source.name)
    shutil.copyfile(source, destination)
    if install_components.digest(destination) != sha256:
        raise ValueError('Unexpected macOS component digest for ' + source.name)


def publish(source, root, platform, *, internal=False):
    source = Path(source)
    inputs = json.loads((COMPONENTS / 'macos/manifest.json').read_bytes())
    if inputs['version'] != 1 or platform not in inputs['targets']:
        raise ValueError('Unsupported macOS USB component set')
    pins = dict(inputs['targets'][platform])
    if internal:
        try:
            pins['decklab-flash'] = inputs['internal_executors'][platform]
        except KeyError as exc:
            raise ValueError('No reviewed internal macOS flash component') from exc
    for directory in (source, source / platform, source / 'notices'):
        if directory.is_symlink() or not directory.is_dir():
            raise ValueError('Missing or redirected macOS USB input directory')
    (root / 'flash').mkdir()
    files = {PROGRAM: 2, LIBRARY: 6}
    # An older component set still provides ordinary import and USB flashing.
    importer = source / platform / Path(IMPORTER).name
    if importer.exists() or importer.is_symlink():
        pins[importer.name] = importer_digest(platform)
        files[IMPORTER] = 2
    for relative, filetype in files.items():
        # MH_EXECUTE and MH_DYLIB must be for the target host, including cross-builds.
        name = Path(relative).name
        target = root / relative
        checked_copy(source / platform / name, target, pins[name])
        with target.open('rb') as stream:
            if not build_native_gateway.macho_header(stream.read(64), platform, filetype):
                raise ValueError('Incorrect macOS USB component type or CPU for ' + name)
        if filetype == 2:
            target.chmod(0o755)

    # These loaders, their source offers and the platform-independent notices
    # are the same pinned inputs used in the community workstation packages.
    common = json.loads((COMPONENTS / 'linux-amd64/manifest.json').read_bytes())
    loaders = COMPONENTS / 'common' / LOADERS
    if install_components.tree_inventory(loaders) != common['loaders']['files']:
        raise ValueError('Unexpected macOS RAM loader inventory')
    document = package_flash_loaders.publish(loaders, root / LOADERS)
    if set(document['families']) != {'k1', 'k3'}:
        raise ValueError('Missing macOS RAM loader family')

    notes = root / NOTICES
    notes.mkdir()
    for name, record in common['notices']['files'].items():
        if name not in ('BUILD-INFO.txt', 'libusb-SOURCE.txt'):
            checked_copy(source / 'notices' / name, notes / name, record['sha256'])
    libusb = inputs['libusb']
    archive = Path(libusb['source']).name
    checked_copy(source / archive, notes / archive, libusb['sha256'])
    for name in ('darwin-hotplug.patch', 'build-libusb.sh', 'darwin_hotplug.c'):
        checked_copy(COMPONENTS / 'macos' / name, notes / name, libusb['build_files'][name])
    (notes / 'libusb-SOURCE.txt').write_text(
        'libusb 1.0.30, LGPL-2.1-or-later, dynamically linked. See libusb-COPYING.txt.\n'
        f'Upstream source included: {libusb["source"]}\nSHA-256: {libusb["sha256"]}\n'
        'Modified by DeckLab on 2026-12-28 to let pending Darwin hotplug callbacks finish at exit.\n'
        'See darwin-hotplug.patch. On Apple silicon with Xcode Command Line Tools, run:\n'
        f'/bin/bash build-libusb.sh {archive} output\n'
        f'Install output/libusb-1.0.dylib as {LIBRARY}.\n'
        f'SHA-256: {pins["libusb-1.0.dylib"]}\n', encoding='utf-8')
    extra = ''
    if IMPORTER in files:
        extra = f"decklab-import (pgzip, concurrent readback), SHA-256: {pins[importer.name]}\n"
    (notes / 'BUILD-INFO.txt').write_text(
        f'DeckLab flash executor, {platform}, Go 1.26.12, CGO_ENABLED=0\n'
        'pgzip v1.2.6 with strict trailer checks in Read and WriteTo.\n'
        'go build -modfile=.decklab-gzip/build.mod -mod=readonly -trimpath -buildvcs=false -tags remote -ldflags="-s -w"\n'
        f'SHA-256: {pins["decklab-flash"]}\n'
        f'{extra}'
        'See PRIVATE-COMPONENT.txt and the accompanying dependency licenses.\n', encoding='utf-8')
