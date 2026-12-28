#!/usr/bin/env python3
"""Build and verify the Apple silicon workstation or a smaller portable preview."""
import argparse
import hashlib
import json
import os
from pathlib import Path
import shutil
import stat
import subprocess
import sys
import tempfile
import unicodedata
from zipfile import ZIP_DEFLATED, ZipFile, ZipInfo

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT))
from tools import build_native_gateway, build_terminal_worker, bundle_manifest, macos_flash
from tools import build_desktop_worker, build_modbus_driver, macos_install, stage_platform_tools
from tools import native_catalog, native_station_assets, package_docs
from tools.frontend_assets import prepare_frontend
from tools.release_inputs import __version__, fleet_defaults, station_ca, station_defaults as packaged_defaults, updates
from tools.release_inputs.hermes_component import image_inputs
from tools.release_inputs.request_json import load_object


PLATFORMS = ('darwin-arm64',)
LAUNCHERS = ('Start-DeckLab.command', 'decklabctl')
EXECUTABLES = (*LAUNCHERS, 'decklab', 'terminal-worker/decklab-terminal-worker')


FLASH_FILES = {macos_flash.PROGRAM, macos_flash.LIBRARY, 'flash-loaders/manifest.json',
               'flash-third-party/PRIVATE-COMPONENT.txt', 'flash-third-party/libusb-COPYING.txt'}
DESKTOP = 'desktop-worker/decklab-mcp-worker'
PLATFORM_PROGRAMS = tuple('platform-tools/' + name for name in stage_platform_tools.INPUTS['darwin'][1])
PRIVATE_DEFAULTS = {station_ca.FILENAME, fleet_defaults.CONFIG_FILE, packaged_defaults.FILENAME, updates.UPDATE_CHANNEL, updates.NEXUS_CA_FILE}
RELEASE_FILES = PRIVATE_DEFAULTS | {updates.EDITION_FILE}


def driver_files():
    return {'drivers/' + build_modbus_driver.archive_name(PLATFORMS[0], __version__, driver=driver)
            for driver in build_modbus_driver.DRIVERS.values()}


def executables(inventory):
    programs = list(EXECUTABLES)
    if any(name.startswith(('flash/', 'flash-loaders/', 'flash-third-party/')) for name in inventory):
        if not FLASH_FILES <= inventory.keys():
            raise ValueError('Incomplete macOS USB archive')
        programs.append(macos_flash.PROGRAM)
        if macos_flash.IMPORTER in inventory:
            programs.append(macos_flash.IMPORTER)
    from tools import macos_cases
    installer = macos_install.executables(inventory)
    runners = macos_cases.executables(inventory)
    for name in inventory:
        folded = name.rsplit('/', 1)[-1].casefold()
        if folded in RELEASE_FILES and (name != folded or not runners or
                                        name in PRIVATE_DEFAULTS and not macos_cases.WORKER <= inventory.keys()):
            raise ValueError('Unexpected macOS release settings')
    if installer or runners or any(name.startswith(('platform-tools/', 'desktop-worker/', 'drivers/'))
                                   for name in inventory):
        required = {*FLASH_FILES, *PLATFORM_PROGRAMS, 'platform-tools/NOTICE.txt', 'platform-tools/source.properties',
                    DESKTOP, 'desktop-worker/runtime-manifest.json', 'installation.json', *driver_files(),
                    'desktop-worker/_internal/desktop-runtime/freerdp/libdecklab-freerdp.dylib',
                    'desktop-worker/_internal/desktop-runtime/freerdp/runtime-manifest.json'}
        if not (installer and runners and required <= inventory.keys()):
            raise ValueError('Incomplete macOS workstation')
        programs.extend((*installer, *PLATFORM_PROGRAMS, DESKTOP, *runners))
    return tuple(programs)


def stage_complete(root, platform, desktop_worker, case_components, internal):
    from tools import macos_cases
    macos_install.stage(root)
    stage_platform_tools.stage('darwin', root / 'platform-tools')
    for driver in build_modbus_driver.DRIVERS.values():
        build_modbus_driver.build(root / 'drivers', driver=driver, platforms=(platform,))
    build_desktop_worker.verify(desktop_worker, platform)
    desktop = root / 'desktop-worker'
    shutil.copytree(desktop_worker, desktop, symlinks=True)
    build_desktop_worker.verify(desktop, platform)
    return macos_cases.stage(case_components, root, internal=internal)


def stage_release(root, *, complete, internal, nexus_update_base, nexus_update_ca, fleet_center_url, fleet_center_ca,
                  station_defaults=None, station_root_ca=None):
    options = (fleet_center_url, fleet_center_ca, nexus_update_base, nexus_update_ca, station_defaults, station_root_ca)
    if not (complete and internal) and any(x is not None for x in options):
        raise ValueError('Station, resource center and update defaults require --complete --internal')
    if not complete:
        return
    # A team workstation may be distributed entirely offline. Declare that
    # explicitly so a missing channel on an online installation is still fatal.
    if nexus_update_base or nexus_update_ca:
        updates.write_packaged_update_channel(root, nexus_update_base, nexus_update_ca)
    else:
        (root / updates.EDITION_FILE).write_text('internal\n' if internal else 'community\n', encoding='ascii')
    fleet_defaults.write_packaged_center(root, fleet_center_url, fleet_center_ca)
    station_ca.stage(root, station_root_ca)
    # Offline packages must never inherit the builder's TitanX configuration.
    packaged_defaults.write_packaged_defaults(root, station_defaults)


def check_release(root, inventory):
    from tools import macos_cases
    metadata = load_object((root / 'installation.json').read_bytes())
    internal = macos_cases.WORKER <= inventory.keys()
    edition = 'internal' if internal else 'community'
    if (metadata.get('profile') != 'macos-complete' or metadata.get('platform') not in PLATFORMS or
            metadata.get('titanx_worker') is not internal or updates.EDITION_FILE not in inventory or
            (root / updates.EDITION_FILE).read_text(encoding='ascii').strip() != edition):
        raise ValueError('macOS edition and installed components differ')
    if metadata.get('offline_updates') is True:
        if {updates.UPDATE_CHANNEL, updates.NEXUS_CA_FILE} & inventory.keys():
            raise ValueError('Unexpected update channel in offline package')
    else:
        channel = updates.packaged_update_channel(root)
        if (metadata.get('offline_updates') is not False or not channel or
                channel['nexus_ca'] != (root / updates.NEXUS_CA_FILE).is_file()):
            raise ValueError('Invalid macOS update channel')
    fleet_defaults.deployment_center(root, environ={})
    if station_ca.fingerprint(root) is None and internal:
        raise ValueError('Missing internal station root CA')
    packaged_defaults.check_packaged_defaults(root)


def verify_archive(path, manifest):
    """Read back the ZIP, including Unix permissions, before replacing a prior build."""
    with ZipFile(path) as archive:
        inventory = manifest['files']
        expected = {*inventory, bundle_manifest.NAME}
        programs = executables(inventory)
        if not set(programs) <= expected or sorted(archive.namelist()) != sorted('DeckLab/' + f for f in expected):
            raise ValueError('Incomplete macOS archive')
        # A case-sensitive builder must not create colliding files for a
        # default, case-insensitive macOS volume.
        if len({unicodedata.normalize('NFD', f).casefold() for f in expected}) != len(expected):
            raise ValueError('Conflicting macOS archive filenames')
        for name in sorted(expected):
            info = archive.getinfo('DeckLab/' + name)
            mode = info.external_attr >> 16
            if name in programs and (info.create_system != 3 or not mode & 0o100):
                raise ValueError('Missing execute permission for ' + name)
            if not stat.S_ISREG(mode) or stat.S_IMODE(mode) != (0o755 if name in programs else 0o644):
                raise ValueError('Unexpected macOS archive mode for ' + name)
            with archive.open(info) as stream:
                if name == bundle_manifest.NAME:
                    if json.load(stream) != manifest:
                        raise ValueError('Stale macOS archive inventory')
                    continue
                digest = hashlib.sha256()
                for chunk in iter(lambda: stream.read(1024 * 1024), b''):
                    digest.update(chunk)
                if digest.hexdigest() != inventory[name]['sha256'] or info.file_size != inventory[name]['size']:
                    raise ValueError('Unexpected macOS archive content in ' + name)


def package(root, output):
    manifest = bundle_manifest.create(root)
    programs = executables(manifest['files'])
    if DESKTOP in programs:
        check_release(root, manifest['files'])
    output.parent.mkdir(parents=True, exist_ok=True)
    with tempfile.TemporaryDirectory(dir=output.parent) as directory:
        staged = Path(directory) / output.name
        with ZipFile(staged, 'w', ZIP_DEFLATED) as archive:
            for name in sorted([*manifest['files'], bundle_manifest.NAME]):
                path = root / name
                # Omit the build machine's timestamps and umask. Preserve
                # the execute bit only on the intended entry points.
                executable = name in programs and path.stat().st_mode & stat.S_IXUSR
                entry = ZipInfo('DeckLab/' + name)
                entry.create_system = 3
                entry.external_attr = (stat.S_IFREG | (0o755 if executable else 0o644)) << 16
                entry.compress_type = ZIP_DEFLATED
                with path.open('rb') as source, archive.open(entry, 'w') as dest:
                    shutil.copyfileobj(source, dest)
        verify_archive(staged, manifest)
        staged.replace(output)
    return output


def build(platform, output, *, xterm_go=None, terminal_worker=None, flash_components=None,
          complete=False, desktop_worker=None, case_components=None, internal=False,
          fleet_center_url=None, fleet_center_ca=None, nexus_update_base=None, nexus_update_ca=None,
          station_defaults=None, station_root_ca=None):
    if platform not in PLATFORMS or (xterm_go is None) == (terminal_worker is None):
        raise ValueError('Select a macOS target and exactly one terminal worker input')
    if complete:
        if flash_components is None or desktop_worker is None or case_components is None:
            raise ValueError('A complete workstation requires flash, desktop and graphical case inputs')
    elif desktop_worker is not None or case_components is not None or internal:
        raise ValueError('Desktop, graphical cases and team tools require --complete')
    arch = platform.removeprefix('darwin-')
    profile = 'complete' if complete else 'usb-preview' if flash_components is not None else 'preview'
    archive = Path(output) / f'decklab-{__version__}-macos-{arch}-{profile}.zip'
    with tempfile.TemporaryDirectory(prefix='decklab-macos-') as directory:
        root = Path(directory) / 'DeckLab'
        root.mkdir()
        stage_release(root, complete=complete, internal=internal, nexus_update_base=nexus_update_base,
                      nexus_update_ca=nexus_update_ca, fleet_center_url=fleet_center_url, fleet_center_ca=fleet_center_ca,
                      station_defaults=station_defaults, station_root_ca=station_root_ca)
        prepare_frontend()
        if flash_components is not None:
            macos_flash.publish(flash_components, root, platform, internal=internal)
        worker = root / 'terminal-worker'
        if terminal_worker:
            build_terminal_worker.stage_worker(terminal_worker, worker, platform)
        else:
            # The offline worker build uses GOTOOLCHAIN=local. Resolve the
            # module's Go toolchain before entering its isolated build tree.
            goroot = subprocess.check_output(['go', 'env', 'GOROOT'], cwd=build_terminal_worker.SOURCE,
                                             env=dict(os.environ, GOWORK='off', GOFLAGS=''), text=True)
            build_terminal_worker.build(platform, xterm_go, worker, go=str(Path(goroot.strip()) / 'bin/go'))
        build_native_gateway.build(platform, root / 'decklab', station_registry=True)
        native_station_assets.copy_assets(ROOT, root)
        native_catalog.stage(root)
        native_station_assets.resource_digests(root)
        for name in LAUNCHERS:
            shutil.copyfile(ROOT / 'packaging/macos' / name, root / name)
        for name in EXECUTABLES:
            (root / name).chmod(0o755)
        package_docs.publish(root, 'darwin')
        metadata = {'version': __version__, 'profile': 'macos-' + profile, 'platform': platform}
        if complete:
            metadata['offline_updates'] = not nexus_update_base
            metadata['hermes_image'] = image_inputs(ROOT)[0]
            metadata.update(stage_complete(root, platform, desktop_worker, case_components, internal))
        (root / 'installation.json').write_text(json.dumps(metadata, indent=2) + '\n', encoding='utf-8')
        return package(root, archive)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--platform', choices=PLATFORMS, default=PLATFORMS[0])
    worker = parser.add_mutually_exclusive_group(required=True)
    worker.add_argument('--xterm-go', type=Path, help='local clone containing the pinned xterm-go revision')
    worker.add_argument('--terminal-worker', type=Path, help='verified terminal worker for the selected platform')
    parser.add_argument('--flash-components', type=Path, help='include the pinned macOS USB executor and library')
    parser.add_argument('--complete', action='store_true', help='build an installable workstation with all local tools')
    parser.add_argument('--desktop-worker', type=Path, help='verified Apple silicon desktop worker directory')
    parser.add_argument('--case-components', type=Path, help='verified graphical case inputs')
    parser.add_argument('--internal', action='store_true', help='require the matching private executor and team case tools')
    parser.add_argument('--station-defaults', type=Path, help='internal station endpoint defaults (JSON, no credentials)')
    parser.add_argument('--fleet-center-url', help='default resource center origin for an internal station')
    parser.add_argument('--fleet-center-ca', type=Path, help='additional PEM CA for that HTTPS center only')
    parser.add_argument('--station-root-ca', type=Path, help='approved single PEM organization root for internal installers')
    parser.add_argument('--nexus-update-base', help='raw repository directory for private installer updates')
    parser.add_argument('--nexus-update-ca', type=Path, help='PEM CA for the packaged private Nexus update directory')
    parser.add_argument('--output', type=Path, default=ROOT / 'dist')
    args = parser.parse_args()
    path = build(**vars(args))
    print(build_native_gateway.sha256(path), path)


if __name__ == '__main__':
    main()
