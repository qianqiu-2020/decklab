"""Build and verify the optional Jammy amd64 offline component set."""
import argparse
import json
import os
from pathlib import Path
import re
import shlex
import subprocess
import sys
import tempfile

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT))

from tools.release_inputs.hermes_component import image_inputs
from tools.release_inputs.updates import component_name, package_name, version_key
from tools.release_inputs.version import __version__
from tools.ubuntu_offline_apt import PLATFORM as TARGET, SOURCES

SCHEMA = 1
OFFLINE_ASSETS = {
    'manifest': 'linux-offline-manifest',
    'installer': 'linux-offline-installer',
    'apt': 'linux-offline-apt',
    'hermes': 'linux-hermes-image',
}
ENGINE = ('docker-ce', 'docker-ce-cli', 'containerd.io')
INSTALLER = ROOT / 'tools/ubuntu_offline_install.sh'


def offline_names(version):
    version_key(version)
    prefix = f'decklab-{version}-{TARGET}'
    return {'manifest': prefix + '-offline.json', 'apt': prefix + '-apt.tar.gz',
            'installer': prefix + '-install.sh', 'hermes': f'decklab-{version}-hermes-linux-amd64.tar.gz'}


def file_names(version, titanx=False, *, complete=False):
    names = {role: name for role, name in offline_names(version).items() if role != 'manifest'}
    if complete:
        names.pop('hermes')
        names['complete'] = package_name('linux', version)
        return names
    for role in ('station', 'desktop', *(('titanx',) if titanx else ())):
        names[role] = component_name('linux-' + role, version)
    return names


def read_manifest(path, version, edition):
    if path.is_symlink() or not path.is_file() or not 0 < path.stat().st_size < 16384:
        raise ValueError('Ubuntu offline manifest missing or outside size limits')

    def unique_pairs(pairs):
        result = {}
        for key, value in pairs:
            if key in result:
                raise ValueError('Duplicate Ubuntu offline manifest field: ' + key)
            result[key] = value
        return result

    info = json.loads(path.read_text(), object_pairs_hook=unique_pairs)
    if (not isinstance(info, dict) or set(info) != {'schema', 'platform', 'version', 'edition', 'files'}
            or type(info['schema']) is not int or info['schema'] != SCHEMA or info['platform'] != TARGET
            or info['version'] != version or info['edition'] != edition or not isinstance(info['files'], dict)):
        raise ValueError('Ubuntu offline manifest metadata mismatch')
    files = info['files']
    with_titanx = 'titanx' in files
    if with_titanx and edition != 'internal':
        raise ValueError('The community offline kit cannot include TitanX')
    expected = file_names(version, with_titanx, complete='complete' in files)
    if set(files) != set(expected):
        raise ValueError('Ubuntu offline member list mismatch')
    for role, name in expected.items():
        entry = files[role]
        if (not isinstance(entry, dict) or set(entry) != {'name', 'sha256', 'size'} or entry['name'] != name
                or not isinstance(entry['sha256'], str) or not re.fullmatch(r'[a-f0-9]{64}', entry['sha256'])
                or type(entry['size']) is not int or entry['size'] <= 0
                or role == 'installer' and entry['size'] > 128 * 1024):
            raise ValueError('Invalid Ubuntu offline asset receipt: ' + role)
    return files


def _asset_receipt(path):
    from tools.verify_release import release_file
    if path.is_symlink() or not path.is_file():
        raise ValueError('Missing Ubuntu offline asset: ' + path.name)
    return release_file(path)


def apt_configuration(root, links, path_prefix=None, *, sources=SOURCES):
    """Create APT cache names for already authenticated InRelease and Packages bytes."""
    root = Path(root)
    prefix = Path(path_prefix) if path_prefix is not None else root
    entries = []
    for source in sources:
        index_root = source['inrelease'].removesuffix('InRelease')
        components = [index.removeprefix(index_root).split('/')[0] for index in source['indices']]
        entries.append(f"deb [arch=amd64 signed-by={prefix / source['keyring']}] "
                       f"{source['base']} {source['suite']} {' '.join(components)}")
        for origin in (source['inrelease'], *source['indices']):
            name = origin.removeprefix('indices/').replace('/', '_')
            links.append((origin, name))
    return '\n'.join(entries) + '\n'


def _resolve_closure(root, apps, *, engine=()):
    """Resolve the signed package set using APT's pinned clean-image status."""
    lists, cache, apt_state = (root / name for name in ('apt-lists', 'apt-cache', 'apt-state'))
    for path in (lists, cache, apt_state):
        path.mkdir()
    links = []
    sources = root / 'offline.sources.list'
    sources.write_text(apt_configuration(root, links, sources=SOURCES if engine else SOURCES[1:]))
    for origin, name in links:
        os.link(root / origin, lists / name)
    base = root / 'apt-baseline.status'
    if base.is_symlink() or not base.is_file():
        raise ValueError('Ubuntu offline APT baseline is missing')
    # APT is asked for URIs without performing downloads or opening the host
    # database. Paths and install hooks are isolated from the host configuration.
    command = ['apt-get', '-o', 'Dir::Etc::main=/dev/null', '-o', 'Dir::Etc::parts=-',
               '-o', 'Dir::Etc::sourceparts=-', '-o', 'Dir::Etc::preferences=/dev/null',
               '-o', 'Dir::Etc::preferencesparts=-', '-o', f'Dir::Etc::sourcelist={sources}',
               '-o', f'Dir::State={apt_state}', '-o', f'Dir::State::status={base}',
               '-o', f'Dir::State::lists={lists}', '-o', f'Dir::Cache={cache}',
               '-o', f'Dir::Cache::archives={cache}',
               '-o', 'APT::Architecture=amd64', '-o', 'APT::Architectures::=amd64',
               '-o', 'Debug::NoLocking=true', '--assume-yes', '--no-install-recommends',
               '--no-remove', '--download-only', '--print-uris', 'install',
               *engine, *map(str, apps)]
    receipt = subprocess.run(command, capture_output=True, text=True,
                             env={**os.environ, 'LC_ALL': 'C', 'APT_CONFIG': '/dev/null'}, timeout=90)
    if receipt.returncode:
        raise ValueError('Ubuntu offline APT dependency resolution failed: ' + receipt.stderr.strip())
    requests = {}
    for line in receipt.stdout.splitlines():
        if not line.startswith("'https://"):
            continue
        _, name, size, *_ = shlex.split(line)
        if name in requests:
            raise ValueError('APT requested a duplicate package: ' + name)
        requests[name] = int(size)
    return requests


def _verify_closure(root, package_rows, apps, *, include_engine=True):
    versions = {row['package']: row['version'] for row in package_rows}
    if include_engine and not set(ENGINE) <= versions.keys():
        raise ValueError('Ubuntu offline engine packages are missing')
    engine = tuple(name + '=' + versions[name] for name in ENGINE) if include_engine else ()
    requests = _resolve_closure(root, apps, engine=engine)
    if requests != {row['filename']: row['bytes'] for row in package_rows}:
        raise ValueError('Ubuntu offline APT archive does not match the resolved dependency closure')


def installer_bytes(version, edition, files):
    prefix = ["#!/bin/sh", f"# DeckLab {version}, {edition}, Jammy amd64",
              "# Generated from the checked release attachments.", "set -eu"]
    for role, item in sorted(files.items()):
        if role != 'installer':
            prefix.append(f"{role}={shlex.quote(item['name'])}")
    prefix.extend(['bundle_dir=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)',
                   'cd "$bundle_dir"', "sha256sum -c - <<'DECKLAB_RELEASE_HASHES'"])
    prefix.extend(f"{entry['sha256']}  {entry['name']}" for name, entry in sorted(files.items()) if name != 'installer')
    prefix.append('DECKLAB_RELEASE_HASHES')
    if 'hermes' in files:
        prefix.append('hermes_digest=' + files['hermes']['sha256'])
    prefix.append('edition=' + shlex.quote(edition))
    prefix.append('version=' + shlex.quote(version))
    links = []
    sources = apt_configuration(Path('.'), links, Path('/DECKLAB_OFFLINE_WORK'),
                                sources=SOURCES if 'hermes' in files else SOURCES[1:])
    prefix.append("configure_apt() {")
    for origin, target in links:
        prefix.append(f'    ln -s "$work"/{shlex.quote(origin)} "$work/apt-lists"/{shlex.quote(target)}')
    prefix.append('    cat > "$work/apt.list" <<DECKLAB_APT_SOURCES')
    prefix.extend(sources.replace('/DECKLAB_OFFLINE_WORK', '$work').splitlines())
    prefix.extend(['DECKLAB_APT_SOURCES', '}', ''])
    return ('\n'.join(prefix) + INSTALLER.read_text()).encode()


def inspect_ubuntu_offline(directory, version, edition, *, terminal_sources=None, hermes_sha256=None):
    from tools.ubuntu_offline_apt import inspect_dependencies
    from tools.verify_release import inspect_hermes_archive, inspect_linux_packages, inspect_linux_titanx

    directory = Path(directory).resolve()
    if version != __version__:
        raise ValueError('Ubuntu offline kit must match the checkout version')
    names = offline_names(version)
    manifest = directory / names['manifest']
    files = read_manifest(manifest, version, edition)
    paths = {role: directory / item['name'] for role, item in files.items()}
    for role, path in paths.items():
        if role != 'hermes' and _asset_receipt(path) != files[role]:
            raise ValueError('Ubuntu offline asset differs from manifest: ' + path.name)
    include_engine = 'hermes' in files
    hermes = None
    if include_engine:
        digest = files['hermes']['sha256']
        if hermes_sha256 is not None and hermes_sha256.lower() != digest:
            raise ValueError('Ubuntu offline Hermes digest differs from the approved archive')
        hermes = inspect_hermes_archive(paths['hermes'], version, digest)
        if any(hermes[k] != files['hermes'][k] for k in ('name', 'size', 'sha256')):
            raise ValueError('Ubuntu offline Hermes asset differs from manifest')
        _, worker_inputs = image_inputs()
        inspect_linux_packages(paths['station'], version, edition, paths['desktop'],
                               terminal_sources=terminal_sources, hermes_inputs=worker_inputs)
        apps = [paths['station'], paths['desktop']]
        if 'titanx' in paths:
            inspect_linux_titanx(paths['titanx'], version, edition)
            apps.append(paths['titanx'])
    else:
        if hermes_sha256 is not None:
            raise ValueError('Ubuntu complete offline kit has no Hermes digest')
        apps = [paths['complete']]
        inspect_linux_packages(paths['complete'], version, edition, terminal_sources=terminal_sources,
                               require_visual_runner=True)
    if paths['installer'].read_bytes() != installer_bytes(version, edition, files):
        raise ValueError('Ubuntu offline installer differs from this release and manifest')
    with tempfile.TemporaryDirectory(prefix='decklab-offline-verify-') as tmp:
        root = Path(tmp)
        dependencies = inspect_dependencies(paths['apt'], destination=root)
        if dependencies['sources'] != list(SOURCES if include_engine else SOURCES[1:]):
            raise ValueError('Ubuntu offline dependency archive does not match the installation profile')
        _verify_closure(root, dependencies['packages'], apps, include_engine=include_engine)
    assets = {OFFLINE_ASSETS.get(role, 'linux-' + role): value for role, value in files.items()}
    if 'complete' in files:
        assets['linux'] = assets.pop('linux-complete')
    assets[OFFLINE_ASSETS['manifest']] = _asset_receipt(manifest)
    return {'version': version, 'edition': edition, 'platform': TARGET, 'assets': assets,
            'apt_packages': len(dependencies['packages']), 'hermes': hermes, 'titanx': 'titanx' in files}


def build_ubuntu_offline(directory, version, edition, *, apt_staging=None, with_titanx=False, hermes_sha256=None,
                         complete=False):
    from tools.ubuntu_offline_apt import build_dependencies

    directory = Path(directory).resolve()
    if (version != __version__ or with_titanx and (edition != 'internal' or complete)
            or (hermes_sha256 is not None if complete else
                not hermes_sha256 or not re.fullmatch(r'[a-fA-F0-9]{64}', hermes_sha256))):
        raise ValueError('Invalid version, edition or Hermes digest for the Ubuntu offline kit')
    names = file_names(version, with_titanx, complete=complete)
    with tempfile.TemporaryDirectory(dir=directory, prefix='.decklab-offline-build-') as tmp:
        stage = Path(tmp)
        paths = {role: stage / name for role, name in names.items()}
        for role, path in paths.items():
            if role == 'installer' or role == 'apt' and apt_staging is not None:
                continue
            original = directory / path.name
            if original.is_symlink() or not original.is_file():
                raise ValueError('Missing Ubuntu offline build input: ' + path.name)
            os.link(original, path)
        if apt_staging is not None:
            build_dependencies(Path(apt_staging), paths['apt'], include_engine=not complete)
        files = {role: _asset_receipt(path) for role, path in paths.items() if role not in ('installer', 'hermes')}
        if not complete:
            files['hermes'] = {'name': paths['hermes'].name, 'size': paths['hermes'].stat().st_size,
                               'sha256': hermes_sha256.lower()}
        paths['installer'].write_bytes(installer_bytes(version, edition, files))
        paths['installer'].chmod(0o755)
        files['installer'] = _asset_receipt(paths['installer'])
        manifest = stage / offline_names(version)['manifest']
        manifest.write_text(json.dumps({'schema': SCHEMA, 'platform': TARGET, 'version': version,
                                        'edition': edition, 'files': files}, sort_keys=True, indent=2) + '\n')
        result = inspect_ubuntu_offline(stage, version, edition, hermes_sha256=hermes_sha256)
        if apt_staging is not None:
            paths['apt'].replace(directory / paths['apt'].name)
        paths['installer'].replace(directory / paths['installer'].name)
        manifest.replace(directory / manifest.name)
    return result


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('directory', type=Path, help='local release staging directory with same-channel packages')
    parser.add_argument('--version', required=True)
    parser.add_argument('--edition', choices=('community', 'internal'), required=True)
    parser.add_argument('--apt-staging', type=Path, help='sealed signed Jammy APT inputs, omit to reuse the staged dependency archive')
    profile = parser.add_mutually_exclusive_group(required=True)
    profile.add_argument('--complete', action='store_true', help='use the standard complete DeckLab deb')
    profile.add_argument('--hermes-sha256', help='approved SHA-256 of the Hermes archive for historical split packages')
    parser.add_argument('--with-titanx', action='store_true', help='include the matching internal TitanX package')
    args = parser.parse_args()
    try:
        result = build_ubuntu_offline(args.directory, args.version, args.edition, apt_staging=args.apt_staging,
                                     with_titanx=args.with_titanx, hermes_sha256=args.hermes_sha256,
                                     complete=args.complete)
    except (ValueError, OSError, KeyError, subprocess.SubprocessError) as error:
        parser.exit(1, f'Ubuntu offline build failed: {error}\n')
    print(json.dumps(result, indent=2, sort_keys=True))


if __name__ == '__main__':
    main()
