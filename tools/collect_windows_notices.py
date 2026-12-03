"""Offline build-environment inventory and license collection for Windows bundles.

The environment inventory is a conservative superset, not a claim that every
installed distribution is frozen. Native library attribution still needs review.
"""
import argparse
import hashlib
from importlib import metadata
import json
from pathlib import Path, PurePosixPath
import re
import shutil
import sys
import tempfile


ROOT = Path(__file__).resolve().parent.parent
sys.path.insert(0, str(ROOT))
from tools import windows_notice_archive
from tools.windows_frozen_inputs import terminal_worker_receipt


FALLBACKS = {('pyserial', '3.5'): (
    ROOT / 'packaging/third-party/pyserial-3.5/LICENSE.txt',
    'https://github.com/pyserial/pyserial/blob/v3.5/LICENSE.txt')}
OPENSSL_LICENSE_HASH = '7d5450cb2d142651b8afa315b5f238efc805dad827d91ba367d8516bc9d49e7a'
OPENSSL_VERSIONS = ('3.0.16', '4.0.3')
OPENSSL_PROVIDERS = ('_internal/libcrypto-3.dll',
                     '_internal/cryptography/hazmat/bindings/_rust.pyd')
RUNTIME_SOURCE_NOTICES = (
    ('expat-COPYING', '122f2c27000472a201d337b9b31f7eb2b52d091b02857061a8880371612d9534',
     'https://github.com/python/cpython/blob/v3.12.10/Modules/expat/COPYING'),
    ('zlib-LICENSE', '845efc77857d485d91fb3e0b884aaa929368c717ae8186b66fe1ed2495753243',
     'https://github.com/python/cpython-source-deps/blob/zlib-1.3.1/LICENSE'),
    ('xz-COPYING', 'bcb02973ef6e87ea73d331b3a80df7748407f17efdb784b61b47e0e610d3bb5c',
     'https://github.com/python/cpython-source-deps/blob/xz-5.2.5/COPYING'))
NATIVE_SOURCE_CATALOG_HASH = 'a20d92f7de96c8ac7a30fa7f352e2444f0da9bbc4f90e11d63eeb76cd3ae0273'
DESKTOP_SOURCE_CATALOG_HASH = 'ae6aeefe705de7d76c4283f88063acc133910c60812703c639aaf7f1c285651f'
PARAMIKO_SOURCE_HASH = '6a25f07b380cc9c9a88d2b920ad37167ac4667f8d9886ccebd8f90f654b5d69f'
DESKTOP_RUNTIME = '_internal/desktop-runtime/freerdp'


def desktop_runtime_notices(bundle, destination=None):
    from tools.package_desktop_runtime import notice_inventory
    component = Path(bundle) / 'desktop-component'
    if not component.is_dir():
        return notice_inventory(bundle, 'windows-amd64', destination)
    result = notice_inventory(component, 'windows-amd64', destination)
    if result:
        result['path'] = 'desktop-component/' + result['path']
        result['providers'] = {'desktop-component/' + path: digest
                               for path, digest in result['providers'].items()}
    return result


def paramiko_source_notices(distributions, destination, override=None):
    """Preserve the source archive used for an optional local library replacement."""
    versions = [row['version'] for row in distributions if normalized(row['name']) == 'paramiko']
    if not versions:
        if override is not None:
            raise ValueError('Paramiko source supplied without installed Paramiko')
        return []
    if override is None:
        if versions != ['4.0.0']:
            raise ValueError('unreviewed Paramiko corresponding source version')
        source = ROOT / 'packaging/third-party/paramiko-4.0.0/paramiko-4.0.0.tar.gz'
        provenance = 'https://pypi.org/project/paramiko/4.0.0/'
        scope = 'unmodified-upstream-source-distribution'
    else:
        source = Path(override)
        provenance = 'local-build-source-archive'
        scope = 'user-supplied-source-installed-by-builder'
    if source.is_symlink() or not source.is_file():
        raise ValueError('Paramiko source must be a regular archive')
    if not source.name.endswith(('.tar.gz', '.zip')):
        raise ValueError('Paramiko source must be a .tar.gz or .zip source archive')
    data = source.read_bytes()
    checksum = hashlib.sha256(data).hexdigest()
    if not data or (override is None and checksum != PARAMIKO_SOURCE_HASH):
        raise ValueError('Paramiko source archive checksum mismatch')
    if checksum == PARAMIKO_SOURCE_HASH and versions == ['4.0.0']:
        provenance = 'https://pypi.org/project/paramiko/4.0.0/'
        scope = 'unmodified-upstream-source-distribution'
    suffix = '.tar.gz' if source.name.endswith('.tar.gz') else '.zip'
    relative = 'sources/paramiko-source' + suffix
    target = Path(destination) / relative
    target.parent.mkdir(parents=True, exist_ok=True)
    target.write_bytes(data)
    return [{'file': relative, 'sha256': checksum, 'installed_version': versions[0],
             'source': provenance, 'scope': scope}]


def verify_native_providers(bundle, providers):
    for relative, checksum in providers.items():
        path = PurePosixPath(relative)
        if path.is_absolute() or '..' in path.parts or '\\' in relative or ':' in relative:
            raise ValueError('invalid native source provider path')
        binary = Path(bundle) / relative
        if not binary.is_symlink() and not binary.exists() and relative.startswith(('_internal/pydantic_core/', '_internal/rpds/')):
            # Previous SDK worker bundles embedded these Rust providers.
            continue
        if (binary.is_symlink() or not binary.resolve().is_relative_to(Path(bundle).resolve())
                or hashlib.sha256(binary.read_bytes()).hexdigest() != checksum):
            raise ValueError('unreviewed native source provider: ' + relative)


def native_source_notices(bundle, destination):
    """Copy reviewed source-graph notices only for the observed frozen providers."""
    source = ROOT / 'packaging/third-party/native-source-notices'
    data = (source / 'inventory.json').read_bytes()
    if hashlib.sha256(data).hexdigest() != NATIVE_SOURCE_CATALOG_HASH:
        raise ValueError('pinned native source catalog checksum mismatch')
    catalog = json.loads(data)
    verify_native_providers(bundle, catalog['providers'])
    entries = []
    files = dict(catalog['files'], **{'inventory.json': NATIVE_SOURCE_CATALOG_HASH})
    for relative, checksum in files.items():
        path = PurePosixPath(relative)
        if path.is_absolute() or '..' in path.parts or '\\' in relative or ':' in relative:
            raise ValueError('invalid native source notice path')
        notice = source / relative
        if notice.is_symlink() or not notice.resolve().is_relative_to(source.resolve()):
            raise ValueError('native source notice escapes catalog')
        notice_data = notice.read_bytes()
        if hashlib.sha256(notice_data).hexdigest() != checksum:
            raise ValueError('native source notice checksum mismatch: ' + relative)
        target = Path(destination) / 'native-source' / relative
        target.parent.mkdir(parents=True, exist_ok=True)
        target.write_bytes(notice_data)
        entries.append({'file': 'native-source/' + relative, 'sha256': checksum})
    # Desktop's native codec uses the same upstream Rust source graph on both
    # platforms. Add its locked source notices without changing prior providers.
    source = ROOT / 'packaging/third-party/linux-mcp-native-notices'
    data = (source / 'inventory.json').read_bytes()
    checksum = DESKTOP_SOURCE_CATALOG_HASH
    if hashlib.sha256(data).hexdigest() != checksum:
        raise ValueError('pinned desktop source notices mismatch')
    additional = json.loads(data)
    component = Path(bundle) / 'desktop-component'
    desktop = component if component.is_dir() else Path(bundle)
    if not (desktop / '_internal/aardwolf').is_dir() and not any(
            (desktop / relative).is_file() for relative in additional['providers']):
        return entries
    verify_native_providers(desktop, additional['providers'])
    for relative, expected in dict(additional['files'], **{'inventory.json': checksum}).items():
        path = PurePosixPath(relative)
        if path.is_absolute() or '..' in path.parts or '\\' in relative or ':' in relative:
            raise ValueError('invalid desktop notice path')
        original = source / relative
        if original.is_symlink() or not original.resolve().is_relative_to(source.resolve()):
            raise ValueError('desktop notice escapes catalog')
        value = original.read_bytes()
        if hashlib.sha256(value).hexdigest() != expected:
            raise ValueError('desktop source notice checksum mismatch')
        target = Path(destination) / 'native-source/desktop' / relative
        target.parent.mkdir(parents=True, exist_ok=True)
        target.write_bytes(value)
        entries.append({'file': 'native-source/desktop/' + relative, 'sha256': expected})
    return entries


def runtime_source_notices(destination):
    """Conservative source notices, explicitly scoped to the reviewed baseline."""
    rows = []
    for name, checksum, url in RUNTIME_SOURCE_NOTICES:
        data = (ROOT / 'packaging/third-party/cpython-3.12.10' / name).read_bytes()
        if hashlib.sha256(data).hexdigest() != checksum:
            raise ValueError('pinned runtime source notice checksum mismatch: ' + name)
        relative = 'runtime-source/cpython-3.12.10/' + name
        target = Path(destination) / relative
        target.parent.mkdir(parents=True, exist_ok=True)
        target.write_bytes(data)
        rows.append({'file': relative, 'sha256': checksum, 'source': url,
                     'scope': 'CPython-3.12.10-source-baseline-not-binary-identification'})
    return rows


def native_crypto_notices(bundle, destination):
    """Attribute observed OpenSSL providers; this is not a complete native SBOM."""
    bundle, destination = Path(bundle), Path(destination)
    rows = []
    for relative in OPENSSL_PROVIDERS:
        binary = bundle / relative
        if binary.is_symlink() or not binary.resolve().is_relative_to(bundle.resolve()):
            raise ValueError('native provider escapes bundle')
        data = binary.read_bytes()
        versions = set(re.findall(rb'OpenSSL ([0-9]+\.[0-9]+\.[0-9]+)(?= )', data))
        if len(versions) != 1:
            raise ValueError('missing or ambiguous OpenSSL version: ' + relative)
        version = versions.pop().decode('ascii')
        if version not in OPENSSL_VERSIONS:
            raise ValueError('unreviewed OpenSSL version %s in %s' % (version, relative))
        license_data = (ROOT / 'packaging/third-party' / ('openssl-' + version) / 'LICENSE.txt').read_bytes()
        if hashlib.sha256(license_data).hexdigest() != OPENSSL_LICENSE_HASH:
            raise ValueError('pinned OpenSSL license checksum mismatch')
        target = destination / 'native' / ('openssl-' + version) / 'LICENSE.txt'
        target.parent.mkdir(parents=True, exist_ok=True)
        target.write_bytes(license_data)
        rows.append({'component': 'OpenSSL', 'version': version,
                     'binary': relative, 'binary_sha256': hashlib.sha256(data).hexdigest(),
                     'file': target.relative_to(destination).as_posix(),
                     'sha256': OPENSSL_LICENSE_HASH,
                     'source': 'https://github.com/openssl/openssl/blob/openssl-%s/LICENSE.txt' % version})
    return rows


def normalized(name):
    if not isinstance(name, str) or not re.fullmatch(r'[A-Za-z0-9][A-Za-z0-9._-]*', name):
        raise ValueError('invalid distribution name')
    return re.sub(r'[-_.]+', '-', name).lower()


def license_file(value):
    path = PurePosixPath(str(value).replace('\\', '/'))
    if path.suffix.lower() in ('.py', '.pyc', '.pyd', '.dll', '.exe', '.so'):
        return False
    return (any(part.lower() in ('licenses', 'licences') for part in path.parts)
            or bool(re.match(r'^(license|licence|copying|notice)([._-]|$)', path.name, re.I)))


def inventory(distributions, destination, python_license, fallbacks=None, native_bundle=None,
              paramiko_source=None):
    """Build into a private directory; failed collection cannot publish a manifest."""
    fallbacks = FALLBACKS if fallbacks is None else fallbacks
    if paramiko_source is not None and native_bundle is None:
        raise ValueError('Paramiko replacement source requires a frozen bundle')
    destination = Path(destination)
    if destination.exists():
        raise ValueError('notice destination already exists; use a fresh bundle')
    destination.parent.mkdir(parents=True, exist_ok=True)
    temporary = Path(tempfile.mkdtemp(prefix='.notices-', dir=destination.parent))
    rows, seen = [], set()
    try:
        for distribution in sorted(distributions, key=lambda item: normalized(item.metadata['Name'])):
            name = distribution.metadata['Name']
            key = normalized(name)
            version = distribution.version
            if key in seen:
                raise ValueError('duplicate installed distribution: ' + key)
            seen.add(key)
            sources = [(str(file), Path(distribution.locate_file(file)), 'installed-distribution')
                       for file in distribution.files or () if license_file(file)]
            if not sources and (key, version) in fallbacks:
                path, url = fallbacks[key, version]
                sources = [(Path(path).name, Path(path), url)]
            if not sources:
                raise ValueError('license files missing for %s %s' % (name, version))
            entries = []
            for index, (original, path, source) in enumerate(sorted(sources)):
                data = path.read_bytes()
                if not data.strip():
                    raise ValueError('empty license file for ' + name)
                target = temporary / key / ('%03d-%s' % (index, re.sub(r'[^A-Za-z0-9._-]', '_', path.name)))
                target.parent.mkdir(parents=True, exist_ok=True)
                target.write_bytes(data)
                entries.append({'file': target.relative_to(temporary).as_posix(),
                                'sha256': hashlib.sha256(data).hexdigest(),
                                'original': original, 'source': source})
            rows.append({'name': name, 'version': version,
                         'license_expression': distribution.metadata.get('License-Expression'),
                         'license_metadata': distribution.metadata.get('License'),
                         'requires_dist': list(distribution.requires or ()), 'licenses': entries})
        data = Path(python_license).read_bytes()
        if not data.strip():
            raise ValueError('Python license file is empty')
        (temporary / 'Python-LICENSE.txt').write_bytes(data)
        manifest = {'schema': 1, 'scope': 'installed-build-environment-superset',
                    'python': {'version': sys.version.split()[0],
                               'license': 'Python-LICENSE.txt',
                               'sha256': hashlib.sha256(data).hexdigest()},
                    'distributions': rows}
        if native_bundle is not None:
            manifest['native_crypto_providers'] = native_crypto_notices(native_bundle, temporary)
            manifest['runtime_source_notices'] = runtime_source_notices(temporary)
            manifest['native_source_notices'] = native_source_notices(native_bundle, temporary)
            if manifest['native_source_notices']:
                manifest['native_source_archive'] = windows_notice_archive.build(
                    temporary, manifest['native_source_notices'], native_catalog_pins())
            manifest['corresponding_sources'] = paramiko_source_notices(rows, temporary, paramiko_source)
            desktop = desktop_runtime_notices(native_bundle, temporary)
            if desktop is not None:
                manifest['desktop_runtime'] = desktop
            terminal_worker = terminal_worker_receipt(native_bundle)
            if terminal_worker is not None:
                manifest['terminal_worker'] = terminal_worker
        (temporary / 'inventory.json').write_text(json.dumps(manifest, ensure_ascii=False, indent=2) + '\n', encoding='utf-8')
        native_source_help = 'native-source/inventory.json records a reviewed source-graph superset and matched provider hashes.\n'
        if 'native_source_archive' in manifest:
            native_source_help = (
                'Open native-source-index.html and choose native-source.zip to read and verify notices offline.\n'
                'ZIP members retain their native-source/ paths, including the reviewed provider catalogs.\n')
        (temporary / 'README.txt').write_text(
            'These notices cover all installed Python distributions in the build environment.\n'
            'Some components are build tools and are not shipped as executable modules.\n'
            'inventory.json records exact versions and hashes of copied notices.\n'
            'native_crypto_providers, when present, links observed OpenSSL binaries to pinned licenses.\n'
            'runtime_source_notices covers a named CPython source baseline, not arbitrary runtime versions.\n'
            f'{native_source_help}'
            'desktop_runtime links the validated native desktop SDK to its reviewed sources and notices.\n'
            'terminal_worker, when present, records the Go terminal worker and notices in _internal/terminal-worker.\n'
            'This is not a complete native-library SBOM; inspect frozen binaries separately.\n', encoding='utf-8')
        temporary.rename(destination)
        return manifest
    finally:
        if temporary.exists():
            shutil.rmtree(temporary)


def native_catalog_pins():
    return {windows_notice_archive.HOST: NATIVE_SOURCE_CATALOG_HASH,
            windows_notice_archive.DESKTOP: DESKTOP_SOURCE_CATALOG_HASH}


def verify(destination):
    destination = Path(destination)
    manifest = json.loads((destination / 'inventory.json').read_text(encoding='utf-8'))
    if manifest.get('schema') != 1 or manifest.get('scope') != 'installed-build-environment-superset':
        raise ValueError('unsupported notice inventory')
    entries = [{'file': manifest['python']['license'], 'sha256': manifest['python']['sha256']}]
    names = set()
    for row in manifest['distributions']:
        name = normalized(row['name'])
        if name in names or not row['licenses']:
            raise ValueError('duplicate distribution or missing notices')
        names.add(name)
        entries.extend(row['licenses'])
    native_files = {}
    for row in manifest.get('native_crypto_providers', []):
        relative = row['binary']
        if relative not in OPENSSL_PROVIDERS:
            raise ValueError('invalid native provider path')
        binary = destination.parent / relative
        if binary.is_symlink() or not binary.resolve().is_relative_to(destination.parent.resolve()):
            raise ValueError('native provider escapes bundle')
        if hashlib.sha256(binary.read_bytes()).hexdigest() != row['binary_sha256']:
            raise ValueError('native provider checksum mismatch: ' + relative)
        previous = native_files.get(row['file'])
        if previous is not None and previous['sha256'] != row['sha256']:
            raise ValueError('conflicting native notices')
        native_files[row['file']] = row
    entries.extend(native_files.values())
    entries.extend(manifest.get('runtime_source_notices', []))
    sources = manifest.get('native_source_notices', [])
    catalogs = None
    if 'native_source_archive' in manifest:
        catalogs = windows_notice_archive.verify(destination, sources, native_catalog_pins(),
                                                manifest['native_source_archive'])
        if (destination.parent / 'desktop-component').is_dir() and windows_notice_archive.DESKTOP not in catalogs:
            raise ValueError('desktop source catalog missing from native notice ZIP')
    else:
        entries.extend(sources)
    entries.extend(manifest.get('corresponding_sources', []))
    desktop = desktop_runtime_notices(destination.parent)
    if desktop != manifest.get('desktop_runtime'):
        raise ValueError('desktop runtime notice association mismatch')
    if terminal_worker_receipt(destination.parent) != manifest.get('terminal_worker'):
        raise ValueError('terminal worker source and notice association mismatch')
    if desktop is not None:
        entries.extend(desktop['notice_files'])
    files = {row['file'] for row in sources} if catalogs is not None else set()
    for entry in entries:
        relative = entry['file']
        path = PurePosixPath(relative)
        if (not isinstance(relative, str) or path.is_absolute() or '\\' in relative
                or ':' in relative or '..' in path.parts or relative in files):
            raise ValueError('invalid notice path')
        files.add(relative)
        target = destination / relative
        if not target.resolve().is_relative_to(destination.resolve()) or target.is_symlink():
            raise ValueError('notice escapes bundle')
        if hashlib.sha256(target.read_bytes()).hexdigest() != entry['sha256']:
            raise ValueError('notice checksum mismatch: ' + relative)
    if manifest.get('native_source_notices'):
        catalog_path = 'native-source/inventory.json'
        if catalog_path not in files:
            raise ValueError('native source catalog missing from notice inventory')
        catalog = (catalogs[catalog_path] if catalogs is not None else
                   json.loads((destination / catalog_path).read_text(encoding='utf-8')))
        verify_native_providers(destination.parent, catalog['providers'])
        desktop_catalog = 'native-source/desktop/inventory.json'
        if desktop_catalog in files:
            catalog = (catalogs[desktop_catalog] if catalogs is not None else
                       json.loads((destination / desktop_catalog).read_text(encoding='utf-8')))
            component = destination.parent / 'desktop-component'
            verify_native_providers(component if component.is_dir() else destination.parent, catalog['providers'])
    return manifest


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('destination', type=Path)
    parser.add_argument('--verify', action='store_true')
    parser.add_argument('--python-license', type=Path, default=Path(sys.base_prefix) / 'LICENSE.txt')
    parser.add_argument('--bundle', type=Path, help='Inspect frozen OpenSSL providers and copy pinned licenses')
    parser.add_argument('--paramiko-source', type=Path, help='Source archive installed by the replacement builder')
    args = parser.parse_args()
    try:
        manifest = (verify(args.destination) if args.verify else
                    inventory(metadata.distributions(), args.destination, args.python_license,
                              native_bundle=args.bundle, paramiko_source=args.paramiko_source))
    except (ValueError, OSError, KeyError, TypeError) as error:
        parser.exit(1, 'Notice collection failed: %s\n' % error)
    print('Collected notices for %d installed distributions' % len(manifest['distributions']))


if __name__ == '__main__':
    main()
