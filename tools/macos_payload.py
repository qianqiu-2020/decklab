"""Verify the embedded Mac station payloads before publishing the two disk images."""

from hashlib import sha256
import os
from pathlib import Path, PurePosixPath
import re
import ssl
import stat
from tempfile import TemporaryDirectory
from zipfile import ZipFile

from tools import build_macos, bundle_manifest, macos_cases, macos_flash
from tools.build_native_gateway import macho_header
from tools.release_inputs import __version__, updates
from tools.release_inputs.request_json import load_object
from tools.verify_release import fingerprint


PLATFORM = 'darwin-arm64'
MAX_MANIFEST = 1 << 20
DIGEST = re.compile(r'[0-9a-f]{64}')


def archive_name(version):
    # Build input inside the DMG. Older releases also shipped it as an attachment.
    return f'decklab-{version}-macos-arm64-complete.zip'


def valid_digest(value):
    return isinstance(value, str) and DIGEST.fullmatch(value) is not None


def valid_asset(asset, name):
    return (isinstance(asset, dict) and set(asset) == {'name', 'size', 'sha256'}
            and asset['name'] == name and type(asset['size']) is int
            and 0 < asset['size'] <= updates.MAX_PACKAGE and valid_digest(asset['sha256']))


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
              build_macos.station_ca.FILENAME: build_macos.station_ca.LIMIT,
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


def community_package(archive, inventory, *, version=__version__):
    record = load_object(archive_file(archive, 'installation.json', MAX_MANIFEST))
    if (record.get('version') != version or record.get('platform') != PLATFORM
            or record.get('profile') != 'macos-complete' or record.get('offline_updates') is not True
            or record.get('titanx_worker') is not False
            or archive_file(archive, updates.EDITION_FILE, 128) != b'community\n'
            or inventory.keys() & (macos_cases.TEAM | macos_cases.WORKER | build_macos.PRIVATE_DEFAULTS)):
        raise ValueError('Expected a standalone macOS community package without team resources')


def check_archive(path, source, *, community=False):
    info = path.lstat()
    if (path.name != archive_name(__version__) or not stat.S_ISREG(info.st_mode)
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
            if inventory[macos_flash.LIBRARY]['sha256'] != pins['targets'][PLATFORM]['libusb-1.0.dylib']:
                raise ValueError('macOS USB library differs from the reviewed input')
        build_macos.verify_archive(stream, manifest)
        stream.seek(0)
        asset = fingerprint(stream)
        after = path.lstat()
        if (not os.path.samestat(after, before) or after.st_size != asset['size'] or before.st_size != after.st_size
                or (before.st_mtime_ns, before.st_ctime_ns) != (after.st_mtime_ns, after.st_ctime_ns)):
            raise ValueError('macOS archive changed while verifying')
    return {'name': path.name, **asset}, identity


def inspect_channel(archive, version, config, reference, *, community):
    """Check an edition on its own builder, without requiring the other edition's archive."""
    if version != __version__:
        raise ValueError('Mac packages must be checked with the matching checkout')
    channel = None if community else updates.packaged_update_channel(config)
    if not community and not channel:
        raise ValueError('Missing internal update configuration')
    asset, identity = check_archive(archive, None if community else channel['nexus_base'], community=community)
    with ZipFile(archive) as bundle:
        files = archive_inventory(bundle)['files']
        if not community:
            expected_ca = (config / updates.NEXUS_CA_FILE).read_bytes() if channel['nexus_ca'] else b''
            ca = (archive_file(bundle, updates.NEXUS_CA_FILE, 128 << 10)
                  if updates.NEXUS_CA_FILE in files else b'')
            if ca != expected_ca:
                raise ValueError('Mac and workstation update CA differ')
    if any(files.get(name, {}).get('sha256') != digest for name, digest in reference.items()):
        raise ValueError('Mac workstation resources differ from the reviewed public source')
    return asset, identity, files


def inspect_pair(directories, version, config, reference):
    assets, files = {}, {}
    for edition in ('community', 'internal'):
        archive = directories[edition] / archive_name(version)
        assets[edition], identity, files[edition] = inspect_channel(
            archive, version, config, reference, community=edition == 'community')
    # Native executables and all shared resources must match. Never make an
    # exception for a whole directory, even if it usually carries private data.
    private = macos_cases.TEAM | macos_cases.WORKER | build_macos.PRIVATE_DEFAULTS
    different = {'installation.json', updates.EDITION_FILE, macos_flash.PROGRAM, 'flash-third-party/BUILD-INFO.txt'}
    public, team = files['community'], files['internal']
    if public.keys() - team.keys() or team.keys() - public.keys() - private:
        raise ValueError('Unexpected difference in macOS package files')
    if any(public[name] != team[name] for name in public.keys() - different):
        raise ValueError('Shared macOS package contents differ')
    return assets, identity
