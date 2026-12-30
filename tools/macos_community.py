#!/usr/bin/env python3
"""Stage reviewed public inputs for a new Apple silicon community build."""
import argparse
from contextlib import contextmanager
import io
import json
from pathlib import Path
import shutil
import stat
import sys
import tempfile
from urllib.request import urlopen
from zipfile import ZipFile

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
from tools import build_desktop_worker as desktop, build_macos_dmg as dmg, build_terminal_worker as terminal
from tools import build_visual_runner as visual, macos_cases, macos_flash, macos_payload
from tools.release_inputs import updates

BASE = '1.19.223'
SHA256 = '5f798e481cbfe3b9a19c60194a2da4c3f1f3001e5c494157cad044bbe66f490c'
PLATFORM = macos_cases.PLATFORM


def checked_image(cache):
    cache.mkdir(parents=True, exist_ok=True)
    name = dmg.dmg_name(BASE)
    image = cache / name
    if not image.exists() and not image.is_symlink():
        url = f'{updates.PROJECT}/releases/download/v{BASE}/{name}'
        with tempfile.TemporaryDirectory(dir=cache) as folder:
            new = Path(folder) / name
            with urlopen(url, timeout=90) as response, new.open('xb') as out:
                while block := response.read(1 << 20):
                    if out.tell() + len(block) > dmg.MAX_SIZE:
                        raise ValueError('Public Mac input exceeds the installer limit')
                    out.write(block)
            if dmg.digest(new) != SHA256:
                raise ValueError('Unexpected public Mac download')
            new.replace(image)
    elif (not stat.S_ISREG(image.lstat().st_mode) or image.stat().st_size > dmg.MAX_SIZE
          or dmg.digest(image) != SHA256):
        raise ValueError('Unexpected cached public Mac input')
    return image


@contextmanager
def public_zip(image):
    if sys.platform == 'darwin':
        with dmg.mounted_installer(image) as app, ZipFile(app / 'Resources/DeckLab.zip') as archive:
            yield archive
    else:
        from tools.check_macos_dmg import APP, read_image
        with ZipFile(io.BytesIO(read_image(image)[APP + 'Resources/DeckLab.zip'])) as archive:
            yield archive


def same_go(module, metadata):
    return ('go ' + metadata['go_version'].removeprefix('go')) in (module / 'go.mod').read_text().splitlines()


def stage(archive, output):
    inventory = macos_payload.archive_inventory(archive)['files']
    macos_payload.community_package(archive, inventory, version=BASE)
    output.mkdir(parents=True, exist_ok=False)

    def metadata(name):
        return json.loads(macos_payload.archive_file(archive, name, 1 << 20))

    def copy(name, target):
        info = archive.getinfo('DeckLab/' + name)
        destination = output / target
        destination.parent.mkdir(parents=True, exist_ok=True)
        with archive.open(info) as source, destination.open('xb') as out:
            shutil.copyfileobj(source, out)
        destination.chmod(0o755 if info.external_attr >> 16 & 0o111 else 0o644)
        if dmg.digest(destination) != inventory[name]['sha256']:
            raise ValueError('Invalid component: ' + name)

    # The old image supplies dependencies only. Never stage its executor:
    # the current commit may carry a new flash protocol for all three hosts.
    inputs = json.loads((macos_flash.COMPONENTS / 'macos/manifest.json').read_bytes())
    executor = Path(macos_flash.PROGRAM).name
    (output / PLATFORM).mkdir()
    macos_flash.checked_copy(macos_flash.COMPONENTS / PLATFORM / executor, output / PLATFORM / executor,
                             inputs['targets'][PLATFORM][executor])
    (output / PLATFORM / executor).chmod(0o755)
    for name in (macos_flash.LIBRARY, macos_flash.IMPORTER):
        copy(name, PLATFORM + '/' + Path(name).name)
    common = json.loads((macos_flash.COMPONENTS / 'linux-amd64/manifest.json').read_bytes())
    for name in common['notices']['files'].keys() - {'BUILD-INFO.txt', 'libusb-SOURCE.txt'}:
        copy(macos_flash.NOTICES + '/' + name, 'notices/' + name)
    libusb = inputs['libusb']
    source = Path(libusb['source']).name
    copy(macos_flash.NOTICES + '/' + source, source)

    # A changed source, toolchain or dependency invalidates only that worker.
    # The normal package builders verify all staged inputs again before use.
    term = metadata('terminal-worker/source.json')
    desk = metadata('desktop-worker/' + desktop.MANIFEST)
    runner = metadata(visual.NOTICES + '/source.json')
    reuse = {
        'terminal': (term['source'] == terminal.terminal_source_digests()
                     and term['xterm_go_revision'] == terminal.XTERM_GO_REVISION and same_go(terminal.SOURCE, term)),
        'desktop': desk['source_files'] == desktop.sources() and same_go(desktop.SOURCE, desk),
        'visual': runner['sources'] == visual.source_digests() and runner['rust'] == visual.RUST,
    }
    sdk = 'desktop-worker/' + desktop.RESOURCE_PATH + '/'
    for name in inventory:
        if reuse['terminal'] and name.startswith('terminal-worker/'):
            copy(name, name)
        elif reuse['desktop'] and name.startswith('desktop-worker/'):
            copy(name, name)
        elif name.startswith(sdk):
            copy(name, 'sdk/' + name[len(sdk):])
        elif reuse['visual'] and name in macos_cases.PUBLIC:
            copy(name, 'cases/' + name)
    return reuse


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--cache', type=Path, required=True)
    parser.add_argument('--output', type=Path, required=True)
    args = parser.parse_args()
    with public_zip(checked_image(args.cache)) as bundle:
        for key, reused in stage(bundle, args.output).items():
            print(f'{key}={"reuse" if reused else "build"}')
