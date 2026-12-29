#!/usr/bin/env python3
"""Build an Apple silicon installer using only the Mac CLT and reviewed inputs.

Repeat --archive, --sha256, --edition and --output in the same order to build
both editions together. Their menu app and station ZIP bytes are reused as-is.
"""
import argparse
from contextlib import contextmanager
import hashlib
import json
import os
from pathlib import Path
import platform
import plistlib
import re
import shutil
import stat
import subprocess
import sys
import tempfile
import unicodedata
from zipfile import BadZipFile, ZipFile, ZipInfo, ZIP_DEFLATED


ROOT = Path(__file__).resolve().parents[1]
GUI = 'packaging/macos/gui'
PINS = 'packaging/flash-components/macos/manifest.json'
ICON = 'static/decklab.png'
SOURCES = {'DeckLabMenu': ('Station.swift', 'StationTrust.swift', 'Menu.swift'),
           'DeckLabInstaller': ('Station.swift', 'StationTrust.swift', 'Installer.swift', 'InstallerView.swift')}
SOURCE_FILES = ('tools/build_macos_dmg.py', ICON, PINS,
                *sorted({f'{GUI}/{src}' for files in SOURCES.values() for src in files}))
VOLUME = 'DeckLab'
INSTALLER = 'Install DeckLab.app'
MENU = 'DeckLab.app'
ARCHIVE = re.compile(r'decklab-([0-9]{1,6}\.[0-9]{1,6}\.[0-9]{1,6})-macos-arm64-complete\.zip')
MAX_SIZE = 512 << 20


def digest(path):
    result = hashlib.sha256()
    with path.open('rb') as f:
        for data in iter(lambda: f.read(1 << 20), b''):
            result.update(data)
    return result.hexdigest()


def source_digest(root=ROOT):
    # Compare with the exact inputs exported from the public release commit.
    inputs = {name: digest(root / name) for name in SOURCE_FILES}
    return hashlib.sha256(json.dumps(inputs, sort_keys=True).encode()).hexdigest()


def dmg_name(version):
    return f'decklab-{version}-macos-arm64.dmg'


def archive_identity(path, edition, expected):
    """Check the digest, channel and unpacking contract before wrapping the ZIP.

    This deliberately runs without a repository checkout on the Mac. The
    release checker's full check_archive and inspect_pair still apply.
    """
    match = ARCHIVE.fullmatch(path.name)
    info = path.lstat()
    if (not match or edition not in ('internal', 'community') or not stat.S_ISREG(info.st_mode)
            or not 0 < info.st_size <= MAX_SIZE or digest(path) != expected):
        raise ValueError('Expected the approved Apple silicon complete ZIP and its SHA-256')
    version = match[1]
    with ZipFile(path) as archive:
        entries = archive.infolist()
        if len(entries) > 16384 or sum(e.file_size for e in entries) > 2 << 30:
            raise ValueError('Mac installation exceeds the supported size')
        names = set()
        for entry in entries:
            name = entry.filename
            key = unicodedata.normalize('NFD', name).casefold()
            if (key in names or not name.startswith('DeckLab/') or '\\' in name
                    or any(c in ('', '.', '..') for c in name.split('/'))
                    or entry.orig_filename != name or not stat.S_ISREG(entry.external_attr >> 16)):
                raise ValueError('Unexpected file or path in the Mac ZIP')
            names.add(key)

        def read(name, limit=1 << 20):
            with archive.open('DeckLab/' + name) as f:
                data = f.read(limit + 1)
                if not 0 < len(data) <= limit:
                    raise ValueError('Invalid Mac ZIP resource size')
                return data

        raw = read('bundle-manifest.json', 4 << 20)
        manifest = json.loads(raw)
        files = manifest['files']
        record = json.loads(read('installation.json'))
        internal = edition == 'internal'
        if (type(manifest['schema']) is not int or manifest['schema'] != 1
                or manifest['scope'] != 'complete-distribution-files'
                or not isinstance(files, dict) or 'bundle-manifest.json' in files
                or not {'decklab', 'Install-DeckLab.command', 'Start-DeckLab.command',
                        'Stop-DeckLab.command', 'flash/decklab-flash'} <= files.keys()
                or {e.filename[8:] for e in entries} != {*files, 'bundle-manifest.json'}
                or record['platform'] != 'darwin-arm64' or record['profile'] != 'macos-complete'
                or record['version'] != version or record['titanx_worker'] is not internal
                or record['offline_updates'] is not (not internal)
                or read('release-edition.txt') != (edition + '\n').encode()):
            raise ValueError('Mac ZIP does not match the requested edition or version')
        team = {'visual-cases.json', 'release-batch.json', 'legacy-components.json',
                'titanx/edge', 'titanx/case-cli', 'titanx/manifest.json', 'update-channel.json'}
        private = team | {'station-root-ca.cer', 'fleet-center.json', 'station-defaults.json', 'update-nexus-ca.pem'}
        if internal:
            if not (team | {'station-root-ca.cer'}) <= files.keys():
                raise ValueError('Missing internal Mac components')
        elif any(name.casefold().startswith(('titanx/', 'visual-fixtures/'))
                 or name.rsplit('/', 1)[-1].casefold() in private for name in files):
            raise ValueError('Internal resources are not allowed in the community installer')
        pins = json.loads((ROOT / PINS).read_bytes())
        executor = (pins['internal_executors']['darwin-arm64'] if internal
                    else pins['targets']['darwin-arm64']['decklab-flash'])
        if files['flash/decklab-flash']['sha256'] != executor:
            raise ValueError('Unexpected Mac flash component for this edition')
        if files.get('flash/libusb-1.0.dylib', {}).get('sha256') != pins['targets']['darwin-arm64']['libusb-1.0.dylib']:
            raise ValueError('Unexpected Mac USB library')
        for name, row in files.items():
            part = archive.getinfo('DeckLab/' + name)
            if (name.endswith('.command') or name in ('decklab', 'flash/decklab-flash')) and not (
                    part.external_attr >> 16 & 0o100):
                raise ValueError('Mac installation program is not executable')
            with archive.open(part) as stream:
                hasher = hashlib.sha256()
                for block in iter(lambda: stream.read(1 << 20), b''):
                    hasher.update(block)
            if part.file_size != row['size'] or hasher.hexdigest() != row['sha256']:
                raise ValueError('Mac archive file differs from its manifest')
    return version, hashlib.sha256(raw).hexdigest()


def app_info(version, payload=None):
    menu = payload is None
    name = 'DeckLab' if menu else 'Install DeckLab'
    return {
        'CFBundleDevelopmentRegion': 'en',
        'CFBundleIdentifier': 'io.decklab.menu' if menu else 'io.decklab.installer',
        'CFBundleName': name,
        'CFBundleDisplayName': name,
        'CFBundleExecutable': 'DeckLabMenu' if menu else 'DeckLabInstaller',
        'CFBundleIconFile': 'DeckLab.icns',
        'CFBundleInfoDictionaryVersion': '6.0',
        'CFBundlePackageType': 'APPL',
        'CFBundleShortVersionString': version,
        'CFBundleVersion': version,
        'LSMinimumSystemVersion': '14.0',
        'LSUIElement': menu,
        'NSHighResolutionCapable': True,
        **(payload or {}),
    }


def localization(menu, language):
    title = 'DeckLab' if menu else '安装 DeckLab' if language == 'zh-Hans' else 'Install DeckLab'
    return plistlib.dumps({'CFBundleDisplayName': title, 'CFBundleName': title}, fmt=plistlib.FMT_BINARY)


def run(*args, cwd=None):
    subprocess.run(args, check=True, timeout=300, cwd=cwd, stdin=subprocess.DEVNULL, stdout=sys.stderr)


def icon(work):
    folder = work / 'DeckLab.iconset'
    folder.mkdir()
    for edge in (16, 32, 128, 256, 512):
        for scale in (1, 2):
            length = str(edge * scale)
            suffix = '@2x' if scale == 2 else ''
            target = folder / f'icon_{edge}x{edge}{suffix}.png'
            run('/usr/bin/sips', '-z', length, length, ROOT / ICON, '--out', target)
    result = work / 'DeckLab.icns'
    run('/usr/bin/iconutil', '-c', 'icns', '-o', result, folder)
    return result


def compile_apps(work):
    for name, sources in SOURCES.items():
        run('/usr/bin/xcrun', '--sdk', 'macosx', 'swiftc', '-target', 'arm64-apple-macos14.0',
            '-O', '-parse-as-library', '-module-name', name, *sources, '-o', work / name, cwd=ROOT / GUI)


def sign(app, work, metadata):
    contents = app / 'Contents'
    binary = metadata['CFBundleExecutable']
    (contents / 'MacOS').mkdir(parents=True)
    shutil.copyfile(work / binary, contents / 'MacOS' / binary)
    (contents / 'MacOS' / binary).chmod(0o755)
    (contents / 'Info.plist').write_bytes(plistlib.dumps(metadata))
    resources = contents / 'Resources'
    for language in ('en', 'zh-Hans'):
        folder = resources / (language + '.lproj')
        folder.mkdir(parents=True)
        (folder / 'InfoPlist.strings').write_bytes(localization(metadata['LSUIElement'], language))
    shutil.copyfile(work / 'DeckLab.icns', resources / 'DeckLab.icns')
    run('/usr/bin/codesign', '--force', '--timestamp=none', '--sign', '-', app)
    run('/usr/bin/codesign', '--verify', '--strict', '--arch', 'arm64', app)


def zip_menu(app, target):
    # Only regular files. Avoid timestamps, xattrs and AppleDouble sidecars.
    with ZipFile(target, 'w') as output:
        for file in sorted(app.rglob('*')):
            if not file.is_file():
                continue
            entry = ZipInfo(file.relative_to(app.parent).as_posix())
            entry.create_system = 3
            mode = 0o755 if file.parent.name == 'MacOS' else 0o644
            entry.external_attr = (stat.S_IFREG | mode) << 16
            output.writestr(entry, file.read_bytes(), compress_type=ZIP_DEFLATED)


@contextmanager
def mounted_installer(image):
    run('/usr/bin/hdiutil', 'verify', image)
    mount = Path(tempfile.mkdtemp(prefix='decklab-check-'))
    try:
        run('/usr/bin/hdiutil', 'attach', '-nobrowse', '-readonly', '-noautoopen', '-mountpoint', mount, image)
        try:
            app = mount / INSTALLER
            run('/usr/bin/codesign', '--verify', '--strict', '--arch', 'arm64', app)
            yield app / 'Contents'
        finally:
            run('/usr/bin/hdiutil', 'detach', mount)
    finally:
        # Never recursively delete a mount point, even on a failed detach.
        if mount.exists() and not mount.is_mount():
            mount.rmdir()


def verify_image(image, payload):
    with mounted_installer(image) as contents:
        resources = contents / 'Resources'
        if (digest(resources / 'DeckLab.zip') != payload['DeckLabArchiveSHA256']
                or digest(resources / 'Menu.zip') != payload['DeckLabMenuSHA256']):
            raise ValueError('Mounted installer payload differs from the candidate')
        with tempfile.TemporaryDirectory(prefix='decklab-menu-') as out:
            run('/usr/bin/ditto', '-x', '-k', resources / 'Menu.zip', out)
            run('/usr/bin/codesign', '--verify', '--strict', '--arch', 'arm64', Path(out) / MENU)


def reuse_gui(work, image, expected, version, source_hash):
    """Use the accepted public GUI unchanged for the matching private installer."""
    if (image.name != dmg_name(version) or not stat.S_ISREG(image.lstat().st_mode)
            or image.stat().st_size > MAX_SIZE or digest(image) != expected):
        raise ValueError('Expected the approved community disk image and SHA-256')
    with mounted_installer(image) as contents:
        info = plistlib.loads((contents / 'Info.plist').read_bytes())
        resources = contents / 'Resources'
        if (info.get('DeckLabEdition') != 'community' or info.get('CFBundleVersion') != version
                or info.get('DeckLabSourceSHA256') != source_hash
                or info.get('DeckLabMenuSHA256') != digest(resources / 'Menu.zip')):
            raise ValueError('Community installer version, source or menu differs from the candidate')
        for name in ('Menu.zip', 'DeckLab.icns'):
            shutil.copyfile(resources / name, work / name)
        shutil.copyfile(contents / 'MacOS/DeckLabInstaller', work / 'DeckLabInstaller')


def build(work, version, archive, sha256, edition, output, manifest_hash, source_hash):
    output.mkdir(mode=0o700, parents=True, exist_ok=True)
    destination = output / dmg_name(version)
    if os.path.lexists(destination):
        raise FileExistsError(f'Use a fresh output directory: {destination}')
    volume = work / edition
    app = volume / INSTALLER
    resources = app / 'Contents' / 'Resources'
    resources.mkdir(parents=True)
    shutil.copyfile(archive, resources / 'DeckLab.zip')
    if digest(resources / 'DeckLab.zip') != sha256:
        raise ValueError('Mac archive changed during packaging')
    shutil.copyfile(work / 'Menu.zip', resources / 'Menu.zip')
    payload = dict(DeckLabEdition=edition, DeckLabArchiveSHA256=sha256, DeckLabMenuSHA256=digest(work / 'Menu.zip'),
                   DeckLabManifestSHA256=manifest_hash, DeckLabSourceSHA256=source_hash)
    sign(app, work, app_info(version, payload))
    shutil.copyfile(work / 'DeckLab.icns', volume / '.VolumeIcon.icns')
    run('/usr/bin/xcrun', 'SetFile', '-a', 'C', volume)
    with tempfile.TemporaryDirectory(dir=output, prefix='.decklab-') as scratch:
        image = Path(scratch) / destination.name
        run('/usr/bin/hdiutil', 'create', '-srcfolder', volume, '-fs', 'HFS+', '-layout', 'NONE',
            '-volname', VOLUME, '-nospotlight', '-format', 'UDZO', '-o', image)
        verify_image(image, payload)
        if source_digest() != source_hash:
            raise ValueError('Mac application sources changed during packaging')
        image.chmod(0o600)
        os.link(image, destination)
    return {'name': destination.name, 'edition': edition, 'size': destination.stat().st_size,
            'sha256': digest(destination), 'inputs': payload}


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--archive', action='append', type=Path, required=True)
    parser.add_argument('--sha256', action='append', required=True, help='independently approved ZIP SHA-256')
    parser.add_argument('--edition', action='append', choices=('community', 'internal'), required=True)
    parser.add_argument('--output', action='append', type=Path, required=True, help='edition-specific output directory')
    parser.add_argument('--community-dmg', type=Path, help='reuse the accepted GUI when building the internal DMG')
    parser.add_argument('--community-sha256', help='approved SHA-256 of --community-dmg')
    args = parser.parse_args()
    if sys.platform != 'darwin' or platform.machine() != 'arm64':
        parser.error('Run this builder natively on an Apple silicon Mac')
    count = len(args.edition)
    if (len(set(args.edition)) != count or len({d.resolve() for d in args.output}) != count
            or len(args.archive) != count or len(args.sha256) != count or len(args.output) != count):
        parser.error('Specify one unique edition and output directory per archive and digest')
    if (args.community_dmg is not None or args.community_sha256 is not None) and (
            not args.community_dmg or not args.community_sha256 or args.edition != ['internal']):
        parser.error('Use both community input options only for a single internal DMG')
    # DMG contents must also be readable by users other than the build owner.
    original_umask = os.umask(0o022)
    try:
        source_hash = source_digest()
        inputs = list(zip(args.archive, args.sha256, args.edition, args.output))
        identities = [archive_identity(a, e, h) for a, h, e, _ in inputs]
        version = identities[0][0]
        if any(v != version for v, _ in identities):
            raise ValueError('Both editions must have the same version')
        with tempfile.TemporaryDirectory(prefix='decklab-dmg-') as directory:
            work = Path(directory)
            if args.community_dmg:
                reuse_gui(work, args.community_dmg, args.community_sha256, version, source_hash)
            else:
                compile_apps(work)
                icon(work)
                sign(work / MENU, work, app_info(version))
                zip_menu(work / MENU, work / 'Menu.zip')
            for options, (_, manifest_hash) in zip(inputs, identities):
                result = build(work, version, *options, manifest_hash, source_hash)
                print(json.dumps(result, sort_keys=True), flush=True)
    except (OSError, subprocess.SubprocessError, BadZipFile, ValueError, KeyError, TypeError) as error:
        parser.exit(2, f'Mac installer: {error}\n')
    finally:
        os.umask(original_umask)


if __name__ == '__main__':
    main()
