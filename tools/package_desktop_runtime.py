"""Validate and copy a reviewed native desktop SDK without loading its libraries."""
import argparse
from hashlib import sha256
import json
from pathlib import Path, PurePosixPath
import re
import shutil
import sys
from urllib.parse import urlsplit

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT))
from tools.build_native_gateway import macho_header
from tools.install_components import digest, executor_metadata, regular, tree_inventory

MANIFEST = 'runtime-manifest.json'
WRAPPERS = {'linux-amd64': 'libdecklab-freerdp.so',
            'windows-amd64': 'decklab-freerdp.dll',
            'darwin-arm64': 'libdecklab-freerdp.dylib'}
RESOURCE_PATH = '_internal/desktop-runtime/freerdp'
SOURCES = ('native/freerdp/CMakeLists.txt', 'native/freerdp/decklab_rdp.c',
           'native/freerdp/decklab_rdp.h')
FIELDS = {'schema', 'platform', 'abi', 'wrapper', 'source_files', 'sources', 'notices', 'files'}

# The v1.19.214 ABI 1 SDKs predate only the optional start-timeout
# diagnostic. Pin both the entire old inventory and the current source
# revision. Any further wrapper change requires a fresh SDK review.
TIMEOUT_SOURCES = {
    'native/freerdp/CMakeLists.txt': '4e83fdb38dd9d0db7bb41c572d14226c98abafab5cb194e09e7eb285861dd30d',
    'native/freerdp/decklab_rdp.c': '959b19b4ee1788ac09ff98dd5909d65e716063e7a06cd33af1c76140703d970c',
    'native/freerdp/decklab_rdp.h': '6ff5080f82a2a106fe9e4885dd410c22bcbf42f4f59d2ced24ef886b70a70976',
}
PRE_TIMEOUT_MANIFESTS = {
    'linux-amd64': '3a61d21d7ecd0083f4746d583b95337fa9b0fa8d92d47a872d8c95173cdb66c2',
    'windows-amd64': '42d07ddd4ebcc8df1892864306e6561535991a018dbb4a7c72b1032787fbd393',
}


def relative_path(value):
    path = PurePosixPath(value)
    if (not value or value == '.' or path.is_absolute() or '..' in path.parts or '\\' in value
            or ':' in value or path.as_posix() != value):
        raise ValueError('invalid runtime path: ' + value)
    return path


def read_metadata(path):
    raw = regular(path).read_bytes()
    if len(raw) > 512 * 1024:
        raise ValueError('desktop runtime JSON exceeds size limit')
    return raw


def read_json(path):
    return json.loads(read_metadata(path))


def reviewed_sources():
    reviewed = read_json(ROOT / 'packaging/third-party/freerdp-sources.json')
    if (not isinstance(reviewed, dict) or set(reviewed) != {'schema', 'sources'}
            or type(reviewed['schema']) is not int or reviewed['schema'] != 1
            or not isinstance(reviewed['sources'], dict)
            or set(reviewed['sources']) != {'freerdp', 'openssl', 'openh264'}):
        raise ValueError('invalid reviewed desktop sources')
    for component in reviewed['sources'].values():
        if (not isinstance(component, dict) or set(component) != {'version', 'url', 'sha256'}
                or not isinstance(component['version'], str) or not component['version']
                or not isinstance(component['url'], str)
                or not re.fullmatch(r'[0-9a-f]{64}', str(component['sha256']))):
            raise ValueError('invalid reviewed desktop source')
        url = urlsplit(component['url'])
        if url.scheme != 'https' or not url.hostname or url.username or url.password:
            raise ValueError('desktop sources require a public HTTPS URL')
    return reviewed['sources']


def reject_local_paths(source, names, build_roots):
    """Check only the reviewed SDK inventory for paths from this build."""
    variants = set()
    for value in build_roots:
        root = Path(value).absolute()
        for path in (root, root.resolve()):
            if path == Path(path.anchor):
                raise ValueError('expected a specific desktop SDK build directory')
            variants.update((str(path), path.as_posix(), path.as_posix().replace('/', '\\')))
    patterns = {pattern for value in variants for pattern in (
        value.encode(), value.encode('utf-16le'), json.dumps(value)[1:-1].encode())}
    for name in names:
        data = regular(source / name).read_bytes()
        if any(pattern in data for pattern in patterns):
            raise ValueError('desktop SDK contains a local build path')


def source_paths(platform):
    if platform == 'darwin-arm64':
        return (*SOURCES, 'native/freerdp/macos_trust.c', 'tools/build_macos_desktop.py')
    return SOURCES


def native_library(name, header):
    return (name.endswith(('.so', '.dylib')) or '.so.' in name or name.lower().endswith('.dll')
            or header[:4] in (b'\x7fELF', b'\xcf\xfa\xed\xfe') or header[:2] == b'MZ')


def validate(source, platform, *, reject_build_roots=()):
    """Check exact ABI sources, upstream inputs, native architecture and every byte."""
    if platform not in WRAPPERS:
        raise ValueError('unsupported desktop runtime platform')
    source = Path(source)
    if source.is_symlink() or not source.is_dir():
        raise ValueError('desktop runtime must be a regular directory')
    raw = read_metadata(source / MANIFEST)
    manifest = json.loads(raw)
    if (not isinstance(manifest, dict) or set(manifest) != FIELDS
            or type(manifest['schema']) is not int or manifest['schema'] != 1
            or type(manifest['abi']) is not int or manifest['abi'] != 1
            or manifest['platform'] != platform or manifest['wrapper'] != WRAPPERS[platform]):
        raise ValueError('desktop runtime schema, platform, ABI or wrapper mismatch')
    sources = {name: digest(regular(ROOT / name)) for name in source_paths(platform)}
    compatible = sources == TIMEOUT_SOURCES and sha256(raw).hexdigest() == PRE_TIMEOUT_MANIFESTS.get(platform)
    if manifest['source_files'] != sources and not compatible:
        raise ValueError('desktop wrapper source differs from this checkout; rebuild the SDK')
    if manifest['sources'] != reviewed_sources():
        raise ValueError('desktop upstream sources differ from the reviewed inputs')
    files = manifest['files']
    if not isinstance(files, dict) or not files or MANIFEST in files:
        raise ValueError('desktop runtime file inventory is missing or includes itself')
    for name, row in files.items():
        relative_path(name)
        if (not isinstance(row, dict) or set(row) != {'sha256', 'size'}
                or type(row['size']) is not int or row['size'] < 0
                or not re.fullmatch(r'[0-9a-f]{64}', str(row['sha256']))):
            raise ValueError('invalid desktop runtime file inventory')
    actual = tree_inventory(source)
    del actual[MANIFEST]
    if files != actual:
        raise ValueError('desktop runtime files are missing, unexpected or have changed checksums')
    if manifest['wrapper'] not in files:
        raise ValueError('desktop runtime wrapper is missing')
    for name in files:
        path = source / name
        with path.open('rb') as stream:
            header = stream.read(64)
        if name != manifest['wrapper'] and not native_library(name, header):
            continue
        if platform == 'darwin-arm64':
            if not macho_header(header, platform, 6) or files[name]['size'] > 64 * 1024 ** 2:  # MH_DYLIB
                raise ValueError('desktop library architecture or type mismatch')
        else:
            executor_metadata(path, platform)
    notices = manifest['notices']
    if not isinstance(notices, dict) or set(notices) != set(manifest['sources']):
        raise ValueError('desktop notices must identify every reviewed source')
    for names in notices.values():
        if (not isinstance(names, list) or not names
                or any(not isinstance(name, str) for name in names) or len(set(names)) != len(names)):
            raise ValueError('desktop source notices require unique file paths')
        for name in names:
            relative_path(name)
            if not name.startswith('third-party/') or name not in files or files[name]['size'] == 0:
                raise ValueError('desktop source notice is missing from third-party inventory')
    if reject_build_roots:
        reject_local_paths(source, (*files, MANIFEST), reject_build_roots)
    return manifest


def publish(source, destination, platform, *, reject_build_roots=()):
    """Copy an exact validated SDK into a new package directory; never run it."""
    source, destination = Path(source), Path(destination)
    manifest = validate(source, platform, reject_build_roots=reject_build_roots)
    if destination.exists() or destination.is_symlink():
        raise ValueError('desktop runtime destination already exists')
    if source.resolve() in destination.resolve().parents:
        raise ValueError('desktop runtime destination cannot be inside its source')
    destination.mkdir(parents=True, mode=0o755)
    destination.chmod(0o755)
    for name in [*manifest['files'], MANIFEST]:
        target = destination / name
        target.parent.mkdir(parents=True, exist_ok=True, mode=0o755)
        for parent in target.parents:
            if parent == destination:
                break
            parent.chmod(0o755)
        shutil.copyfile(source / name, target)
        target.chmod(0o644)
    if validate(destination, platform, reject_build_roots=reject_build_roots) != manifest:
        raise ValueError('desktop runtime changed while copying')
    return manifest


def notice_inventory(bundle, platform, destination=None):
    """Attribute the fixed SDK and copy its source notices into the package inventory."""
    source = Path(bundle) / RESOURCE_PATH
    if not source.exists() and not source.is_symlink():
        return None
    if source.is_symlink() or not source.resolve().is_relative_to(Path(bundle).resolve()):
        raise ValueError('desktop runtime escapes bundle')
    manifest = validate(source, platform)
    records, paths = [], {}
    for name, row in manifest['files'].items():
        if not name.startswith('third-party/'):
            continue
        relative = 'desktop-sdk/' + name
        if destination is not None:
            target = Path(destination) / relative
            target.parent.mkdir(parents=True, exist_ok=True)
            if digest(source / name) != row['sha256']:
                raise ValueError('desktop runtime notice changed during collection')
            shutil.copyfile(source / name, target)
            if digest(target) != row['sha256']:
                raise ValueError('desktop runtime notice changed during collection')
        records.append({'file': relative, 'sha256': row['sha256']})
        paths[name] = relative
    providers = {}
    for name, row in manifest['files'].items():
        with (source / name).open('rb') as stream:
            magic = stream.read(4)
        if native_library(name, magic):
            providers[RESOURCE_PATH + '/' + name] = row['sha256']
    if destination is not None and validate(source, platform) != manifest:
        raise ValueError('desktop runtime changed during notice collection')
    return {'path': RESOURCE_PATH, 'manifest_sha256': digest(source / MANIFEST),
            'sources': manifest['sources'], 'providers': providers,
            'notices': {name: [paths[path] for path in files]
                        for name, files in manifest['notices'].items()},
            'notice_files': records}


def prune_frozen_aliases(bundle, platform):
    """Keep the SDK closure in its fixed location, without PyInstaller duplicates."""
    bundle = Path(bundle)
    inventory = notice_inventory(bundle, platform)
    if inventory is None:
        return []
    aliases = set()
    for name, checksum in inventory['providers'].items():
        alias = bundle / '_internal' / Path(name).name
        if alias.exists() or alias.is_symlink():
            if not alias.resolve().is_relative_to(bundle.resolve()):
                raise ValueError('frozen desktop library alias escapes bundle')
            if digest(regular(alias)) != checksum:
                raise ValueError('frozen desktop library alias differs from reviewed SDK: ' + alias.name)
            aliases.add(alias)
    # Check every duplicate before removing any. Other libraries retain their
    # original provenance checks; an unexpected byte is never accepted by name.
    for alias in sorted(aliases):
        alias.unlink()
    return [path.relative_to(bundle).as_posix() for path in sorted(aliases)]


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('source', type=Path)
    parser.add_argument('--platform', required=True, choices=tuple(WRAPPERS))
    parser.add_argument('--destination', type=Path)
    parser.add_argument('--reject-build-root', action='append', type=Path, default=[],
                        help='reject this build directory in any SDK payload or notice; can repeat')
    parser.add_argument('--prune-frozen-aliases', action='store_true',
                        help='source is a frozen bundle; remove only identical top-level SDK duplicates')
    args = parser.parse_args()
    if args.prune_frozen_aliases and (args.destination or args.reject_build_root):
        parser.error('--prune-frozen-aliases cannot copy or review SDK files')
    if args.prune_frozen_aliases:
        result = {'removed_aliases': prune_frozen_aliases(args.source, args.platform)}
    elif args.destination:
        result = publish(args.source, args.destination, args.platform, reject_build_roots=args.reject_build_root)
    else:
        result = validate(args.source, args.platform, reject_build_roots=args.reject_build_root)
    print(json.dumps(result, indent=2))
