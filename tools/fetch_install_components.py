"""Fetch a reviewed build-input ZIP, verify its pinned hash, then extract offline.

Used by release builders, never during end-user installation. URLs and hashes
come from release configuration; all package inputs still need manifest validation.
"""
import argparse
import hashlib
import os
from pathlib import Path, PurePosixPath
import shutil
import stat
import tempfile
from urllib.parse import urlsplit
from urllib.request import urlopen
import zipfile

import sys
sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
from tools.install_components import digest as file_digest, load, regular


MAX_ARCHIVE = 512 * 1024 ** 2


# Keep the reviewed desktop libraries and drivers from these archives.
# A custom complete archive supplies its own flashing components.
BASE_ARCHIVES = {
    'linux-amd64': '804be4bc200ddefbc99a614e676ba829670100556d6da405bb3597cfb667127c',
    'windows-amd64': '41389f7c9b17a1a0054b154aad27fc183f0454cd7fd289b410d27e16cf5ad08d',
}


def unpack(archive, root):
    with zipfile.ZipFile(archive) as source:
        members = source.infolist()
        if not members or len(members) > 4096 or sum(i.file_size for i in members) > MAX_ARCHIVE:
            raise ValueError('component archive exceeds bounds')
        names = set()
        for entry in members:
            rel = PurePosixPath(entry.filename)
            mode = entry.external_attr >> 16
            if (not entry.filename or rel.is_absolute() or '..' in rel.parts or '\\' in entry.filename
                    or ':' in entry.filename or entry.filename in names or
                    stat.S_ISLNK(mode) or (stat.S_IFMT(mode) not in (0, stat.S_IFREG, stat.S_IFDIR))):
                raise ValueError('unsafe component archive entry')
            names.add(entry.filename)
            target = root.joinpath(*rel.parts)
            if entry.is_dir():
                target.mkdir(parents=True, exist_ok=True)
            else:
                target.parent.mkdir(parents=True, exist_ok=True)
                with source.open(entry) as stream, target.open('xb') as output:
                    shutil.copyfileobj(stream, output, 1024 * 1024)


def extract(archive, destination, platform, archive_sha256=None, *, desktop_manifest_sha256=None):
    destination = Path(destination)
    if destination.exists() or destination.is_symlink():
        raise ValueError('component destination already exists')
    destination.parent.mkdir(parents=True, exist_ok=True)
    with tempfile.TemporaryDirectory(dir=destination.parent, prefix='.components-') as temporary:
        root = Path(temporary)
        unpack(archive, root)
        if desktop_manifest_sha256 is not None:
            from tools.package_desktop_runtime import MANIFEST, validate

            if file_digest(regular(root / MANIFEST)) != desktop_manifest_sha256:
                raise ValueError('desktop SDK manifest checksum mismatch')
            validate(root, platform)
        else:
            load(root / 'manifest.json', platform)
            if archive_sha256 and archive_sha256 == BASE_ARCHIVES.get(platform):
                components = Path(__file__).resolve().parents[1] / 'packaging/flash-components'
                shutil.rmtree(root / 'flash-loaders')
                shutil.copytree(components / 'common', root, dirs_exist_ok=True)
                shutil.copytree(components / platform, root, dirs_exist_ok=True)
                load(root / 'manifest.json', platform)
        root.rename(destination)


def sha256_pin(value):
    return len(value) == 64 and all(c in '0123456789abcdef' for c in value)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--platform', required=True, choices=('linux-amd64','linux-arm64','windows-amd64'))
    parser.add_argument('--output', type=Path)
    parser.add_argument('--desktop-sdk-manifest-sha256', help='verify a standalone SDK and its reviewed runtime manifest')
    args = parser.parse_args()
    url, expected = os.environ.get('DECKLAB_COMPONENTS_URL',''), os.environ.get('DECKLAB_COMPONENTS_SHA256','')
    if urlsplit(url).scheme != 'https' or not sha256_pin(expected):
        parser.error('Complete release requires DECKLAB_COMPONENTS_URL (HTTPS) and reviewed DECKLAB_COMPONENTS_SHA256')
    manifest = args.desktop_sdk_manifest_sha256
    if manifest is not None and (not args.output or not sha256_pin(manifest)):
        parser.error('Standalone desktop SDK requires --output and a reviewed runtime manifest SHA-256')
    with tempfile.TemporaryFile() as archive:
        digest = hashlib.sha256(); count = 0
        with urlopen(url, timeout=30) as stream:
            if urlsplit(stream.geturl()).scheme != 'https': raise ValueError('component download requires HTTPS')
            while True:
                data = stream.read(1024 * 1024)
                if not data: break
                count += len(data)
                if count > MAX_ARCHIVE: raise ValueError('component download exceeds bounds')
                digest.update(data); archive.write(data)
        if digest.hexdigest() != expected: raise ValueError('component archive checksum mismatch')
        archive.seek(0)
        extract(archive, args.output or Path('build/install-components')/args.platform,
                args.platform, expected, desktop_manifest_sha256=manifest)
    print('Complete installation inputs verified for ' + args.platform)


if __name__ == '__main__': main()
