#!/usr/bin/env python3
"""Generate or verify an offline update plan for a private Apple silicon channel."""

import argparse
from hashlib import sha256
import json
import os
from pathlib import Path, PurePosixPath
import re
import ssl
import stat
import sys
from tempfile import TemporaryDirectory
from urllib.parse import urlsplit
from zipfile import BadZipFile, ZipFile

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
from tools import build_macos, bundle_manifest, macos_cases, macos_flash, release_notes
from tools.build_native_gateway import macho_header
from tools.release_inputs import __version__, updates
from tools.release_inputs.request_json import load_object
from tools.verify_release import fingerprint


PLATFORM = 'darwin-arm64'
MAX_MANIFEST = 1 << 20
DIGEST = re.compile(r'[0-9a-f]{64}')
CHANGELOG_DIGEST = 'changelog_sha256'


def installer_name(version):
    return updates.package_name('darwin', version)


def valid_digest(value):
    return isinstance(value, str) and DIGEST.fullmatch(value) is not None


def valid_asset(asset, name):
    return (isinstance(asset, dict) and set(asset) == {'name', 'size', 'sha256'}
            and asset['name'] == name and type(asset['size']) is int
            and 0 < asset['size'] <= updates.MAX_PACKAGE and valid_digest(asset['sha256']))


def read_file(path, limit=None):
    info = path.lstat()
    if limit is None:
        limit = info.st_size
    if not stat.S_ISREG(info.st_mode) or not 0 < info.st_size <= limit:
        raise ValueError(f'Invalid local file: {path.name}')
    with path.open('rb') as stream:
        data = stream.read(limit + 1)
    if len(data) != info.st_size:
        raise ValueError(f'Local file changed while reading: {path.name}')
    return data


def archive_file(archive, name, limit):
    with archive.open('DeckLab/' + name) as stream:
        data = stream.read(limit + 1)
    if not 0 < len(data) <= limit:
        raise ValueError(f'Invalid macOS archive resource: {name}')
    return data


def archive_inventory(archive):
    entries = archive.infolist()
    if len(entries) > 16384 or sum(info.file_size for info in entries) > 2 << 30:
        raise ValueError('macOS archive exceeds installer limits')
    manifest = load_object(archive_file(archive, bundle_manifest.NAME, 4 << 20))
    files = manifest.get('files')
    if (type(manifest.get('schema')) is not int or manifest['schema'] != 1
            or manifest.get('scope') != 'complete-distribution-files' or not isinstance(files, dict) or not files):
        raise ValueError('Invalid macOS bundle inventory')
    for name, row in files.items():
        parts = name.split('/')
        if (any(part in ('', '.', '..') for part in parts) or '\\' in name or '\0' in name
                or parts[0].casefold() == 'data' or PurePosixPath(name).as_posix() != name
                or not isinstance(row, dict) or type(row.get('size')) is not int or row['size'] < 0
                or row.get('kind') not in ('native', 'resource') or not valid_digest(row.get('sha256'))):
            raise ValueError('Invalid macOS bundle inventory entry')
    return manifest


def channel_fingerprint(archive, inventory, source):
    limits = {'installation.json': MAX_MANIFEST, updates.EDITION_FILE: 128,
              updates.UPDATE_CHANNEL: 65536, updates.NEXUS_CA_FILE: 128 << 10,
              build_macos.fleet_defaults.CONFIG_FILE: MAX_MANIFEST,
              build_macos.packaged_defaults.FILENAME: MAX_MANIFEST}
    with TemporaryDirectory(prefix='decklab-macos-channel-') as directory:
        root = Path(directory)
        for name, limit in limits.items():
            if name in inventory:
                (root / name).write_bytes(archive_file(archive, name, limit))
        build_macos.check_release(root, inventory)
        record = load_object((root / 'installation.json').read_bytes())
        if (record.get('version') != __version__ or record.get('offline_updates') is not False
                or record.get('titanx_worker') is not True):
            raise ValueError('Expected this checkout’s online internal macOS complete package')
        channel = updates.packaged_update_channel(root)
        if channel is None or channel['nexus_base'] != source:
            raise ValueError('Package update source differs from the requested private channel')
        marker = (root / updates.EDITION_FILE).read_bytes()
        config = (root / updates.UPDATE_CHANNEL).read_bytes()
        load_object(config)
        ca = (root / updates.NEXUS_CA_FILE).read_bytes() if channel['nexus_ca'] else b''
        if ca:
            if not updates.PEM_CERTIFICATES.fullmatch(ca):
                raise ValueError('Invalid macOS update CA')
            ssl.create_default_context(cadata=ca.decode('ascii'))
        return sha256(b'\0'.join((marker, config, ca))).hexdigest()


def community_package(archive, inventory):
    record = load_object(archive_file(archive, 'installation.json', MAX_MANIFEST))
    if (record.get('version') != __version__ or record.get('platform') != PLATFORM
            or record.get('profile') != 'macos-complete' or record.get('offline_updates') is not True
            or record.get('titanx_worker') is not False
            or archive_file(archive, updates.EDITION_FILE, 128) != b'community\n'
            or inventory.keys() & (macos_cases.TEAM | macos_cases.WORKER | build_macos.PRIVATE_DEFAULTS)):
        raise ValueError('Expected a standalone macOS community package without team resources')


def check_archive(path, source, *, community=False):
    info = path.lstat()
    if (path.name != installer_name(__version__) or not stat.S_ISREG(info.st_mode)
            or not 0 < info.st_size <= updates.MAX_PACKAGE):
        raise ValueError('Expected this checkout’s Apple silicon complete ZIP')
    with path.open('rb') as stream:
        before = os.fstat(stream.fileno())
        if not os.path.samestat(info, before) or info.st_size != before.st_size:
            raise ValueError('macOS archive changed while opening')
        with ZipFile(stream) as archive:
            manifest = archive_inventory(archive)
            inventory = manifest['files']
            required = {'index.html', 'static/app.js', 'mcp-catalog.json', build_macos.DESKTOP}
            if not community:
                required.update(macos_cases.WORKER)
            if not required <= inventory.keys():
                raise ValueError('Missing macOS complete package resources')
            if community:
                community_package(archive, inventory)
                identity = None
            else:
                identity = channel_fingerprint(archive, inventory, source)
            programs = ['decklab', 'terminal-worker/decklab-terminal-worker', macos_flash.PROGRAM,
                        build_macos.DESKTOP, macos_cases.RUNNER]
            if not community:
                programs.extend(macos_cases.PROGRAMS)
            if macos_flash.IMPORTER in inventory:
                if inventory[macos_flash.IMPORTER]['sha256'] != macos_flash.importer_digest(PLATFORM):
                    raise ValueError('Unexpected macOS image importer')
                programs.append(macos_flash.IMPORTER)
            for name in programs:
                with archive.open('DeckLab/' + name) as program:
                    if not macho_header(program.read(64), PLATFORM, 2):
                        raise ValueError(f'Expected an Apple silicon executable: {name}')
            pins = load_object((macos_flash.COMPONENTS / 'macos/manifest.json').read_bytes())
            expected = (pins['targets'][PLATFORM]['decklab-flash'] if community
                        else pins['internal_executors'][PLATFORM])
            if inventory[macos_flash.PROGRAM]['sha256'] != expected:
                edition = 'community' if community else 'internal'
                raise ValueError(f'macOS flash executor differs from the reviewed {edition} input')
        build_macos.verify_archive(stream, manifest)
        stream.seek(0)
        asset = fingerprint(stream)
        after = path.lstat()
        if (not os.path.samestat(after, before) or after.st_size != asset['size'] or before.st_size != after.st_size
                or (before.st_mtime_ns, before.st_ctime_ns) != (after.st_mtime_ns, after.st_ctime_ns)):
            raise ValueError('macOS archive changed while verifying')
    return {'name': path.name, **asset}, identity


def inspect_pair(directories, version, config, reference):
    if version != __version__:
        raise ValueError('Mac packages must be checked with the matching checkout')
    channel = updates.packaged_update_channel(config)
    if not channel:
        raise ValueError('Missing internal update configuration')
    source = channel['nexus_base'] + '/macos'
    assets, files = {}, {}
    for edition in ('community', 'internal'):
        archive = directories[edition] / installer_name(version)
        assets[edition], identity = check_archive(archive, source, community=edition == 'community')
        with ZipFile(archive) as bundle:
            files[edition] = archive_inventory(bundle)['files']
            if edition == 'internal':
                expected_ca = (config / updates.NEXUS_CA_FILE).read_bytes() if channel['nexus_ca'] else b''
                ca = (archive_file(bundle, updates.NEXUS_CA_FILE, 128 << 10)
                      if updates.NEXUS_CA_FILE in files[edition] else b'')
                if ca != expected_ca:
                    raise ValueError('Mac and workstation update CA differ')
    # Native executables and all shared resources must match. Never make an
    # exception for a whole directory, even if it usually carries private data.
    private = macos_cases.TEAM | macos_cases.WORKER | build_macos.PRIVATE_DEFAULTS
    different = {'installation.json', updates.EDITION_FILE, macos_flash.PROGRAM, 'flash-third-party/BUILD-INFO.txt'}
    public, team = files['community'], files['internal']
    if public.keys() - team.keys() or team.keys() - public.keys() - private:
        raise ValueError('Unexpected difference in macOS package files')
    if any(public[name] != team[name] for name in public.keys() - different):
        raise ValueError('Shared macOS package contents differ')
    if any(public.get(name, {}).get('sha256') != digest for name, digest in reference.items()):
        raise ValueError('Mac workstation resources differ from the reviewed public source')
    return assets, identity


def check_previous(previous, current):
    optional = {CHANGELOG_DIGEST, 'default_installers'}
    if (set(previous) - optional != set(current) - optional
            or (CHANGELOG_DIGEST in previous and not valid_digest(previous[CHANGELOG_DIGEST]))
            or type(previous.get('schema')) is not int or previous['schema'] != 1
            or previous.get('edition') != 'internal' or not isinstance(previous.get('notes'), str)
            or not isinstance(previous.get('packages'), dict) or set(previous['packages']) != {'darwin'}):
        raise ValueError('Previous manifest must belong to an independent internal macOS channel')
    if previous['channel_sha256'] != current['channel_sha256']:
        raise ValueError('Previous manifest belongs to a different update source or trust configuration')
    version = previous['version']
    before, after = updates.version_key(version), updates.version_key(current['version'])
    asset = previous['packages']['darwin']
    if not valid_asset(asset, installer_name(version)):
        raise ValueError('Previous macOS manifest has invalid package metadata')
    if 'default_installers' in previous:
        from tools.check_macos_dmg import dmg_name
        defaults = previous['default_installers']
        if (not isinstance(defaults, dict) or set(defaults) != {'darwin'}
                or not valid_asset(defaults['darwin'], dmg_name(version))
                or defaults['darwin']['sha256'] == asset['sha256']):
            raise ValueError('Previous macOS manifest has invalid DMG metadata')
    if before > after or before == after and previous != current:
        raise ValueError('Channel already has a newer release or a different manifest of this version')


def release_record(asset, identity, version, notes, history, *, dmg=None):
    current = {'schema': 1, 'edition': 'internal', 'version': version, 'notes': notes.strip(),
               'packages': {'darwin': asset}, 'channel_sha256': identity}
    if dmg is not None:
        from tools.check_macos_dmg import dmg_name
        if not valid_asset(dmg, dmg_name(version)) or dmg['sha256'] == asset['sha256']:
            raise ValueError('Invalid macOS disk image metadata')
        # Installed clients continue to fetch the ZIP from packages.darwin.
        current['default_installers'] = {'darwin': dmg}
    if history is not None:
        current[CHANGELOG_DIGEST] = sha256(history).hexdigest()
    return current


def process(args):
    source = updates.nexus_update_base(args.source)
    # The shared URL checker normalizes the directory. Parse the port too,
    # since the installed client rejects malformed HTTPS ports.
    if urlsplit(source).port == 0:
        raise ValueError('Invalid Nexus update port')
    notes = read_file(args.notes, 4 * updates.MAX_RELEASE_NOTES).decode('utf-8').strip() if args.notes else ''
    if len(notes) > updates.MAX_RELEASE_NOTES:
        raise ValueError('Release notes exceed the update dialog limit')
    history = None
    if args.changelog:
        raw = read_file(args.changelog).decode('utf-8').replace('\r\n', '\n').replace('\r', '\n')
        release_notes.extract(raw, __version__)
        from tools.publish_release import internal_changelog
        history = internal_changelog(__version__, raw)
    asset, identity = check_archive(args.archive, source)
    dmg = None
    if getattr(args, 'dmg', None):
        from tools.check_macos_dmg import check_dmg
        dmg, _ = check_dmg(args.dmg, args.archive, 'internal', archive_sha256=asset['sha256'])
    current = release_record(asset, identity, __version__, notes, history, dmg=dmg)
    if args.previous:
        check_previous(load_object(read_file(args.previous, MAX_MANIFEST)), current)
    body = (json.dumps(current, ensure_ascii=False, indent=2, sort_keys=True) + '\n').encode('utf-8')
    version_dir = args.output / ('v' + __version__)
    files = {args.output / 'latest.json': body, version_dir / 'release.json': body}
    if history is not None:
        files[version_dir / 'changelog.json'] = history
    if args.action == 'generate':
        args.output.mkdir(mode=0o700)
        version_dir.mkdir(mode=0o700)
        for path, content in files.items():
            with path.open('xb') as stream:
                stream.write(content)
    else:
        for path, content in files.items():
            if read_file(path, MAX_MANIFEST) != content:
                raise ValueError(f'Local update files do not match the verified release inputs: {path.name}')
    return current


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('action', choices=('generate', 'verify'))
    parser.add_argument('--archive', required=True, type=Path)
    parser.add_argument('--dmg', type=Path, help='matching private Mac disk image for first-time installation')
    parser.add_argument('--source', required=True, help='Nexus HTTPS directory already embedded in the ZIP')
    parser.add_argument('--output', required=True, type=Path, help='new private plan directory, or existing one to verify')
    baseline = parser.add_mutually_exclusive_group(required=True)
    baseline.add_argument('--previous', type=Path, help='saved latest.json from this exact private Mac channel')
    baseline.add_argument('--initialize', action='store_true', help='operator confirmed this is a new, empty channel')
    parser.add_argument('--notes', type=Path, help='optional UTF-8 release notes file')
    parser.add_argument('--changelog', type=Path, help='optional UTF-8 Markdown history with the current version section')
    args = parser.parse_args()
    try:
        result = process(args)
    except (BadZipFile, KeyError, OSError, RuntimeError, ValueError) as error:
        parser.exit(2, f'Mac update manifest: {error}\n')
    print(json.dumps(result, ensure_ascii=False, sort_keys=True))


if __name__ == '__main__':
    main()
