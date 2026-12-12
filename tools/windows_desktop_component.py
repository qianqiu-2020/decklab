"""Split Windows desktop-only files from the shared interpreter and verify the standalone archive."""
import argparse
import hashlib
import json
from importlib import metadata
from pathlib import Path
import shutil
import sys
import tempfile
import zipfile

ROOT = Path(__file__).resolve().parent.parent
sys.path.insert(0, str(ROOT))
from decklab_core.desktop_component import RDP_SOURCE_PACKAGES, RDP_SOURCES
from decklab_core.version import __version__
from tools import collect_windows_notices as notices

NAME = 'desktop-component'
MANIFEST = 'component-manifest.json'
DESKTOP_PACKAGES = ('aardwolf', 'vncdotool', 'twisted', 'asysocks', 'asyauth', 'minikerberos', 'unicrypto')


def inventory(directory):
    files = {}
    for path in sorted(directory.rglob('*')):
        if path.is_symlink() or getattr(path, 'is_junction', lambda: False)():
            raise ValueError('redirected desktop component file')
        if path.is_file() and path != directory / MANIFEST:
            files[path.relative_to(directory).as_posix()] = hashlib.sha256(path.read_bytes()).hexdigest()
    return files


def verify(directory, edition, version=__version__):
    data = json.loads((directory / MANIFEST).read_text(encoding='utf-8'))
    expected = dict(schema=1, component='desktop', platform='windows-amd64', version=version,
                    edition=edition, files=inventory(directory))
    if (data != expected
            or not all(any(name.startswith('_internal/' + package + '/') for name in data['files'])
                       for package in ('desktop-runtime/freerdp', *DESKTOP_PACKAGES))
            or not {'_internal/third-party/inventory.json', '_internal/third-party/desktop-codec/inventory.json'} <= data['files'].keys()):
        raise ValueError('Windows desktop component files, platform, edition or version do not match')
    return data


def pack_rdp_sources(libraries):
    """Keep package initializers on disk and group their importable children in one file."""
    sources = []
    # The upstream layout index spells this module both KBDNE and kbdne.
    # Keep the filesystem's case handling for that entry on Windows.
    dutch_layout = libraries / 'aardwolf/keyboard/layouts/layout_KBDNE.py'
    for name in RDP_SOURCE_PACKAGES:
        package = libraries.joinpath(*name.split('.'))
        initializer = package / '__init__.py'
        # These reviewed subpackages have empty initializers. An upstream change
        # could import children before the worker adds the archive to __path__.
        if not initializer.is_file() or initializer.read_bytes().strip():
            return
        for path in sorted(package.rglob('*')):
            if path.is_symlink() or getattr(path, 'is_junction', lambda: False)():
                raise ValueError(f'Redirected RDP package path: {path}')
            # Native modules, data and namespace packages can need real paths.
            # Preserve the original loose layout when the wheel gains any.
            if path.is_dir():
                if not (path / '__init__.py').is_file():
                    return
            elif path not in (initializer, dutch_layout):
                if path.suffix != '.py' or not path.is_file():
                    return
                sources.append(path)

    if not sources:
        return
    archive = libraries / RDP_SOURCES
    # Compress large layouts inside the installed archive. Leave small modules
    # stored so the solid installer can share their common text across files.
    with zipfile.ZipFile(archive, 'x') as writer:
        for path in sources:
            data = path.read_bytes()
            entry = zipfile.ZipInfo(path.relative_to(libraries).as_posix())
            if len(data) >= 11 * 1024:
                entry.compress_type = zipfile.ZIP_DEFLATED
            writer.writestr(entry, data, compresslevel=9)
    with zipfile.ZipFile(archive) as reader:
        for path in sources:
            if reader.read(path.relative_to(libraries).as_posix()) != path.read_bytes():
                raise ValueError(f'Archived RDP source differs: {path}')
    for path in sources:
        path.unlink()
    for package in RDP_SOURCE_PACKAGES:
        root = libraries.joinpath(*package.split('.'))
        for directory in sorted(root.rglob('*'), reverse=True):
            if directory.is_dir():
                directory.rmdir()


def split(bundle, output, edition):
    directory = bundle / NAME
    directory.mkdir()
    internal = directory / '_internal'
    internal.mkdir()
    for name in ('desktop-runtime', *DESKTOP_PACKAGES):
        (bundle / '_internal' / name).rename(internal / name)
    pack_rdp_sources(internal)
    licenses = internal / 'third-party'
    notices.inventory([metadata.distribution(name) for name in DESKTOP_PACKAGES], licenses,
                      Path(sys.base_prefix) / 'LICENSE.txt')
    source = ROOT / 'packaging/third-party/linux-mcp-native-notices'
    catalog = (source / 'inventory.json').read_bytes()
    if hashlib.sha256(catalog).hexdigest() != notices.DESKTOP_SOURCE_CATALOG_HASH:
        raise ValueError('Desktop codec notice catalog differs from the reviewed inventory')
    codec = json.loads(catalog)
    notices.verify_native_providers(directory, codec['providers'])
    for name, digest in codec['files'].items():
        if hashlib.sha256((source / name).read_bytes()).hexdigest() != digest:
            raise ValueError('Desktop codec notice content differs from its inventory')
    shutil.copytree(source, licenses / 'desktop-codec')
    data = dict(schema=1, component='desktop', platform='windows-amd64', version=__version__,
                edition=edition, files=inventory(directory))
    (directory / MANIFEST).write_text(json.dumps(data, indent=2, sort_keys=True) + '\n', encoding='utf-8')
    verify(directory, edition)
    output.parent.mkdir(parents=True, exist_ok=True)
    with tempfile.TemporaryDirectory(dir=output.parent) as temporary:
        archive = Path(temporary) / output.name
        with zipfile.ZipFile(archive, 'w', compression=zipfile.ZIP_DEFLATED, compresslevel=6) as writer:
            for name in [MANIFEST, *data['files']]:
                member = zipfile.ZipInfo(name)
                member.compress_type = zipfile.ZIP_DEFLATED
                with (directory / name).open('rb') as source, writer.open(member, 'w') as sink:
                    shutil.copyfileobj(source, sink)
        archive.replace(output)


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('bundle', type=Path)
    parser.add_argument('archive', type=Path)
    parser.add_argument('--edition', required=True, choices=['community', 'internal'])
    args = parser.parse_args()
    split(args.bundle, args.archive, args.edition)
