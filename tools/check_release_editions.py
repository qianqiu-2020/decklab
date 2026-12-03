"""Check both editions' release candidates and compare their shipped application code offline."""
import argparse
import json
from pathlib import Path
import re
import subprocess
import sys
import tarfile
from tempfile import TemporaryDirectory
from zipfile import BadZipFile, ZipFile

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
from decklab_core.updates import package_name, version_key
from tools.build_native_gateway import GATEWAY_SOURCE_SCHEMA, gateway_source_inputs
from tools.verify_release import (STATION_RECEIPT, browser_source_digest, check_windows_receipt, fingerprint,
                                  inspect_components, inspect_linux_packages, release_file, source_digest)
from tools.windows_app_sources import ENTRY_MODULES


def public_sources(repository, revision):
    """Read committed objects, even when the supplied checkout contains local edits."""
    git = ['git', '-C', str(repository)]
    root = subprocess.check_output([*git, 'rev-parse', '--show-toplevel'], text=True).strip()
    if repository.resolve() != Path(root).resolve():
        raise ValueError('Public source must be the root of its own checkout')
    commit = subprocess.check_output([*git, 'rev-parse', '--verify', '--end-of-options', revision + '^{commit}'],
                                     text=True).strip()
    windows = {name + '.py' for name in ENTRY_MODULES}
    inputs = sorted(windows | {'decklab.py', 'index.html', 'decklab_core', 'static', 'vendor'})
    sources = {}
    with subprocess.Popen([*git, 'archive', '--format=tar', commit, '--', *inputs],
                          stdout=subprocess.PIPE) as process:
        with tarfile.open(fileobj=process.stdout, mode='r|') as archive:
            for item in archive:
                if item.isfile():
                    sources[item.name] = fingerprint(archive.extractfile(item))['sha256']
        if process.wait():
            raise ValueError('Could not read the pinned public source')
    python = {name: digest for name, digest in sources.items()
              if name in windows or name.startswith('decklab_core/') and name.endswith('.py')}
    del sources['decklab_windows.py']  # Windows-only executable entry point.
    return commit, sources, source_digest(python)


def build_public_center(repository, commit, version):
    with TemporaryDirectory() as folder:
        root = Path(folder)
        archive = root / 'source.zip'
        subprocess.run(['git', '-C', str(repository), 'archive', '--format=zip', '--output', str(archive), commit,
                        'tools/build_fleet_center.py', 'decklab_fleet', 'decklab_core/version.py', 'LICENSE', 'NOTICE'],
                       check=True)
        with ZipFile(archive) as source:
            source.extractall(root)
        center = root / f'decklab-center-{version}.pyz'
        subprocess.run([sys.executable, '-I', str(root / 'tools/build_fleet_center.py'), str(center)], check=True)
        return release_file(center)


def public_native_gateway(repository, commit):
    """An archived public checkout may predate the Go source inventory."""
    git = ['git', '-C', str(repository)]
    recipe = 'tools/build_native_gateway.py'
    files = subprocess.check_output([*git, 'ls-tree', '-r', '--name-only', commit, '--', recipe])
    if not files:
        return None
    source = subprocess.check_output([*git, 'show', f'{commit}:{recipe}'], text=True)
    schema = re.search(r'^GATEWAY_SOURCE_SCHEMA\s*=\s*(\d+)\s*$', source, re.MULTILINE)
    if not schema:
        return None
    if int(schema[1]) != GATEWAY_SOURCE_SCHEMA:
        raise ValueError('Unsupported native gateway inventory schema in the pinned public checkout')
    with TemporaryDirectory() as folder:
        root = Path(folder)
        archive = root / 'native.zip'
        subprocess.run([*git, 'archive', '--format=zip', '--output', str(archive), commit, '--', recipe,
                        'native/mcp-gateway', 'packaging/visual-static-linux-amd64.json'], check=True)
        with ZipFile(archive) as files:
            files.extractall(root)
        return gateway_source_inputs(root)['sha256']


def inspect_candidate(directory, version, edition, public_center, *, collect_native=False):
    linux = directory / package_name('linux', version)
    windows = directory / package_name('windows', version)
    assets = {'linux': release_file(linux), 'windows': release_file(windows)}
    native = {} if collect_native else None
    complete = inspect_linux_packages(linux, version, edition, collect_sources=True, native_sources=native)
    station = {}
    assets.update(inspect_components(version, edition, directory, directory, station_sources=station,
                                    native_sources=native))
    assets['center'] = release_file(directory / public_center['name'])
    if assets['center'] != public_center:
        raise ValueError('Resource center differs from the reproducible build of the pinned public commit: ' + edition)
    receipts = {}
    for profile, name, role in (('complete', 'windows-install-verification.json', 'windows'),
                                ('station', STATION_RECEIPT, 'windows-station')):
        receipt = check_windows_receipt(directory / name, version, assets[role]['sha256'], edition)
        if receipt.get('profile') != profile or receipt.get('platform') != 'windows-amd64':
            raise ValueError('Expected matching Windows profile and platform: ' + name)
        receipts[profile] = {
            'python': receipt.get('application_sources_sha256'),
            'browser': receipt.get('browser_sources_sha256'),
        }
        if collect_native:
            receipts[profile]['native-gateway'] = receipt.get('native_gateway_sources_sha256')
    return {'assets': assets, 'linux': {'complete': complete, 'station': station}, 'windows': receipts,
            'native': native}


def compare(version, candidates, commit, reference, windows_python, public_native=None):
    linux = {f'{edition}-{profile}': files for edition, result in candidates.items()
             for profile, files in result['linux'].items()}
    linux['public-commit'] = reference
    names = sorted(set().union(*linux.values()))
    differences = [name for name in names if len({files.get(name) for files in linux.values()}) != 1]
    fingerprints = {'python': {'public-commit': windows_python},
                    'browser': {'public-commit': browser_source_digest(reference)}}
    if public_native is not None:
        fingerprints['native-gateway'] = {'public-commit': public_native}
    for edition, result in candidates.items():
        for profile, receipt in result['windows'].items():
            for component, digest in receipt.items():
                fingerprints.setdefault(component, {})[f'windows-{edition}-{profile}'] = digest
            if public_native is not None:
                fingerprints['native-gateway'][f'windows-{edition}-{profile}'] = receipt.get('native-gateway')
                fingerprints['native-gateway'][f'linux-{edition}-{profile}'] = (result.get('native') or {}).get(profile)
            fingerprints['browser'][f'linux-{edition}-{profile}'] = browser_source_digest(result['linux'][profile])
    mismatched = [name for name, digests in fingerprints.items()
                  if len(set(digests.values())) != 1 or
                  any(not isinstance(digest, str) or not re.fullmatch('[0-9a-f]{64}', digest)
                      for digest in digests.values())]
    return {
        'schema': 1, 'version': version, 'public_commit': commit, 'application_matches': not differences and not mismatched,
        'assets': {edition: data['assets'] for edition, data in candidates.items()},
        'linux_application': {'compared_files': len(names), 'different_paths': differences},
        'source_digests': fingerprints, 'missing_or_different_digests': mismatched,
    }


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--version', required=True)
    parser.add_argument('--public-source', type=Path, required=True, help='reviewed community release checkout')
    parser.add_argument('--public-commit', default='HEAD', help='commit or ref in the public source checkout')
    parser.add_argument('--internal-build-record', type=Path, action='append', default=[],
                        help='existing private build-input record to fingerprint locally (repeatable)')
    parser.add_argument('--community', type=Path, required=True, help='community candidate files and installation receipts')
    parser.add_argument('--internal', type=Path, required=True, help='internal candidate files and installation receipts')
    args = parser.parse_args()
    try:
        version_key(args.version)
        if args.community.resolve() == args.internal.resolve():
            raise ValueError('Use a separate candidate directory for each edition')
        commit, reference, python = public_sources(args.public_source, args.public_commit)
        center = build_public_center(args.public_source, commit, args.version)
        native = public_native_gateway(args.public_source, commit)
        candidates = {edition: inspect_candidate(getattr(args, edition), args.version, edition, center,
                                                collect_native=native is not None)
                      for edition in ('community', 'internal')}
        report = compare(args.version, candidates, commit, reference, python, native)
        report['internal_build_records'] = []
        for path in args.internal_build_record:
            with path.open('rb') as record:
                report['internal_build_records'].append({'name': path.name, **fingerprint(record)})
    except (AttributeError, BadZipFile, KeyError, OSError, TypeError, ValueError, subprocess.CalledProcessError) as error:
        parser.exit(1, f'Edition verification failed: {error}\n')
    print(json.dumps(report, indent=2, sort_keys=True))
    return 0 if report['application_matches'] else 1


if __name__ == '__main__':
    raise SystemExit(main())
