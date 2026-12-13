"""Create the separately installable native Windows desktop worker ZIP."""
import argparse
import hashlib
import json
from pathlib import Path
import sys
import tempfile
import zipfile

ROOT = Path(__file__).resolve().parent.parent
sys.path.insert(0, str(ROOT))
from decklab_core.version import __version__
from tools import build_desktop_worker
from tools.check_native_install import inventory as python_inventory

NAME = 'desktop-component'
MANIFEST = 'component-manifest.json'
# The 1.19.185 installer retires this runtime directory on downgrade. Keep
# the native worker and its private DLLs together inside that boundary.
WORKER = '_internal/desktop-runtime/worker'
PLATFORM = 'windows-amd64'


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
    if (edition not in ('community', 'internal') or data != expected
            or any(not name.startswith(WORKER + '/') for name in data['files'])
            or python_inventory(directory)['findings']):
        raise ValueError('Windows desktop component files, platform, edition or version do not match')
    build_desktop_worker.verify(directory / WORKER, PLATFORM)
    return data


def pack_rdp_sources(libraries):
    """Keep package initializers on disk and group their importable children in one file."""
    # Only used by archival compatibility tests for previous installers.
    from decklab_core.desktop_component import RDP_SOURCE_PACKAGES, RDP_SOURCES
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
    """Do not relocate any DLL relative to the executable that loads it."""
    if edition not in ('community', 'internal'):
        raise ValueError('Invalid desktop component edition')
    worker = bundle / WORKER
    build_desktop_worker.verify(worker, PLATFORM)
    if python_inventory(worker)['findings']:
        raise ValueError('Invalid desktop worker payload')
    files = {WORKER + '/' + name: digest for name, digest in inventory(worker).items()}
    data = dict(schema=1, component='desktop', platform=PLATFORM, version=__version__,
                edition=edition, files=files)
    output.parent.mkdir(parents=True, exist_ok=True)
    with tempfile.TemporaryDirectory(dir=output.parent) as temporary:
        archive = Path(temporary) / output.name
        with zipfile.ZipFile(archive, 'x') as writer:
            def member(name, content):
                writer.writestr(zipfile.ZipInfo(name), content, compress_type=zipfile.ZIP_DEFLATED)
            member(MANIFEST, (json.dumps(data, sort_keys=True) + '\n').encode())
            for name in files:
                member(name, (bundle / name).read_bytes())
        with zipfile.ZipFile(archive) as reader:
            if (json.loads(reader.read(MANIFEST)) != data
                    or any(hashlib.sha256(reader.read(name)).hexdigest() != digest
                           for name, digest in files.items())):
                raise ValueError('Windows desktop worker changed during packaging')
        archive.replace(output)
    return data


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('bundle', type=Path)
    parser.add_argument('archive', type=Path)
    parser.add_argument('--edition', required=True, choices=['community', 'internal'])
    args = parser.parse_args()
    split(args.bundle, args.archive, args.edition)
