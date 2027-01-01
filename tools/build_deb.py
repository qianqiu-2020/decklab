#!/usr/bin/env python3
"""Build a native Ubuntu package from reviewed inputs and a prepared desktop runtime."""
import argparse
from concurrent.futures import ThreadPoolExecutor
import hashlib
import json
import os
import platform
import shlex
from pathlib import Path
import shutil
import stat
import struct
import subprocess
import sys
import tempfile
import textwrap

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT))
from tools.release_inputs import __version__, station_ca
from tools.release_inputs.fleet_defaults import write_packaged_center
from tools.release_inputs.legacy_components import stage_legacy_components
from tools.release_inputs.station_defaults import write_packaged_defaults
from tools.release_inputs.updates import EDITION_FILE, NEXUS_CA_FILE, UPDATE_CHANNEL, write_packaged_update_channel
from tools.package_docs import publish as publish_docs
from tools.package_flash_loaders import publish as publish_flash_loaders
from tools.build_desktop_worker import DESKTOP_RUNTIME, MACHINES, verify as verify_desktop_worker
from tools.native_station_assets import BROWSER, copy_assets, SCRIPTS
from tools.check_native_install import inventory as installation_inventory
from tools import native_catalog
from tools.build_native_gateway import (
    PACKAGE_STATION_REGISTRY, REGISTRY_MODULE_FILES, build as build_gateway, gateway_embedded_input,
)
from tools.build_terminal_worker import stage_worker
from tools import build_visual_runner
from tools.frontend_assets import prepare_frontend
from tools.stage_platform_tools import stage as stage_platform_tools


TITANX_UNITS = ('decklab-titanx.service', 'decklab-titanx-prepare.service',
                'decklab-titanx-boards.path', 'decklab-titanx-boards.service')


NATIVE_COLLECTOR_PACKAGES = (
    'stationentry', 'stationadb', 'stationdriver', 'stationflash', 'stationlease', 'stationowner', 'stationtask',
    'stationuart', 'controllerhttp', 'homeassistant', 'modbusrtu', 'redfish', 'serialdriver', 'spacemitbmc', 'strictjson',
    'esphomeboard', 'hostnetwork', 'logscan', 'stationaccess', 'stationartifact', 'stationboard',
    'stationcases', 'stationconfig', 'stationcore', 'stationdb', 'stationdemo', 'stationdesktop', 'stationimage',
    'stationexec', 'stationlink', 'stationlog', 'stationpath', 'stationram', 'stationrelease', 'stationsettings', 'stationshell', 'stationterm',
    'stationtitanx', 'stationtransfer', 'stationusb', 'teamrounds', 'usbstat',
)


def module_sources(gateway, packages):
    for name in packages:
        for path in (gateway / 'internal' / name).rglob('*'):
            if path.is_file() and (path.suffix in ('.go', '.c', '.h', '.s', '.S') or gateway_embedded_input(gateway, path)):
                if not path.name.endswith('_test.go'):
                    yield path


def agent_build_id(root=ROOT, *, visual_runner=None):
    gateway = root / 'native/mcp-gateway'
    sources = [root / 'packaging/decklab-agent-runner.service']
    sources.extend(gateway / n for n in ('main.go', 'agent_station.go', *REGISTRY_MODULE_FILES)
                   if (gateway / n).is_file())
    sources.extend(module_sources(gateway, ('stationapi', 'stationagent', 'stationweb', 'stationvisual', 'stationcases',
                                             'stationaccess', 'stationconfig', 'stationsettings', 'strictjson',
                                             'hostnetwork', 'serialdriver', 'teamrounds', 'visualframe')))
    digest = hashlib.sha256()
    for path in sorted(sources):
        digest.update(path.relative_to(root).as_posix().encode('utf-8') + b'\0' + path.read_bytes() + b'\0')
    if visual_runner:
        digest.update(bytes.fromhex(visual_runner['sha256']))
    return digest.hexdigest()


def collector_build_id(root=ROOT, *, terminal_worker_manifest=None, fresh_board_audit=False, gateway_inventory=None):
    """Keep the collector running across package upgrades when its inputs are unchanged."""
    sources = [root / 'packaging/decklab-collector.service']
    sources.extend(root / name for name in (*SCRIPTS, 'static/root-ssh-policy.sh') if (root / name).is_file())
    gateway = root / 'native/mcp-gateway'
    entrypoints = ('main.go', 'collector_config.go', 'collector_station_unix.go', 'collector_station_linux.go')
    sources.extend(gateway / name for name in entrypoints if (gateway / name).is_file())
    if gateway_inventory is None:
        # Also support source-only diagnostics and older extracted packages.
        sources.extend(gateway / name for name in ('go.mod', 'go.sum', *REGISTRY_MODULE_FILES)
                       if (gateway / name).is_file())
    sources.extend(module_sources(gateway, NATIVE_COLLECTOR_PACKAGES))
    digest = hashlib.sha256()
    for path in sorted(sources):
        relative = path.relative_to(root).as_posix().encode('utf-8')
        digest.update(relative + b'\0' + path.read_bytes() + b'\0')
    if terminal_worker_manifest is not None:
        digest.update(b'terminal-worker\0' + terminal_worker_manifest.read_bytes() + b'\0')
    if gateway_inventory is not None:
        collector = gateway_inventory.get('collector')
        if not isinstance(collector, dict) or set(collector) != {'arguments', 'environment', 'modules', 'checksums'}:
            raise ValueError('Native gateway is missing collector build inputs')
        digest.update(b'native-collector\0' + json.dumps(collector, sort_keys=True,
                                                        separators=(',', ':')).encode('ascii') + b'\0')
    if fresh_board_audit:
        digest.update(b'terminal-audit-default\0per-board-fresh\0')
    return digest.hexdigest()


def flash_executor_metadata(path, architecture):
    """Check an explicit local binary without running it or selecting hardware."""
    path = Path(path)
    info = path.lstat()
    if not stat.S_ISREG(info.st_mode):
        raise ValueError('flash executor must be a regular non-symlink file')
    with path.open('rb') as source:
        header = source.read(20)
        if (len(header) != 20 or header[:4] != b'\x7fELF' or header[4:6] != b'\x02\x01'
                or struct.unpack('<H', header[18:20])[0] != MACHINES[architecture][1]):
            raise ValueError('flash executor ELF architecture differs from the package runtime')
        digest = hashlib.sha256(header)
        size = len(header)
        while True:
            chunk = source.read(1024 * 1024)
            if not chunk:
                break
            digest.update(chunk)
            size += len(chunk)
    return {'schema': 1, 'architecture': architecture,
            'installed_path': '/usr/libexec/decklab/decklab-flash',
            'sha256': digest.hexdigest(), 'size': size,
            'origin': 'explicit-local-build-input'}


def installed_kib(stage):
    # Debian Installed-Size rounds each file up to a KiB. Count the content
    # of hard links once and allow a KiB per directory or special file.
    total = 1
    counted = set()
    for path in stage.rglob('*'):
        if path.relative_to(stage).parts[0] == 'DEBIAN':
            continue
        info = path.lstat()
        if stat.S_ISREG(info.st_mode) or stat.S_ISLNK(info.st_mode):
            if info.st_nlink > 1:
                inode = (info.st_dev, info.st_ino)
                if inode in counted:
                    continue
                counted.add(inode)
            total += (info.st_size + 1023) // 1024
        else:
            total += 1
    return total


def browser_install_modes(stage):
    """The root-owned package must let the unprivileged Web service open its assets."""
    code = stage / 'usr/lib/decklab'
    for directory in (stage / 'usr', stage / 'usr/lib', code, code / 'vendor'):
        if directory.is_symlink() or not directory.is_dir():
            raise ValueError('Invalid browser directory: ' + str(directory.relative_to(stage)))
        yield directory, 0o755
    for name in BROWSER:
        entry = code / name
        for path in (entry, *entry.rglob('*')):
            if path.is_symlink() or not (path.is_file() or path.is_dir()):
                raise ValueError('Invalid browser asset: ' + str(path.relative_to(stage)))
            yield path, 0o755 if path.is_dir() else 0o644


def install_members(stage, members, mode=0o644):
    """Set permissions only for declared package members and their parents.

    Named files may come from a private build cache. A producer that already
    sets file modes can request just directory traversal by passing mode=None.
    """
    directories = set()
    for member in members:
        relative = member.relative_to(stage)
        if not relative.parts or '..' in relative.parts:
            raise ValueError('Invalid package member: ' + str(member))
        for parent in reversed(relative.parents):
            if parent in directories:
                continue
            directory = stage / parent
            if not stat.S_ISDIR(directory.lstat().st_mode):
                raise ValueError('Invalid package directory: ' + str(directory))
            directory.chmod(0o755, follow_symlinks=False)
            directories.add(parent)
        info = member.lstat()
        if not stat.S_ISREG(info.st_mode) or (mode is not None and info.st_nlink != 1):
            raise ValueError('Invalid package file: ' + str(member))
        if mode is not None:
            member.chmod(mode, follow_symlinks=False)


def build_archive(stage, output, local_fast):
    # dpkg records modes from the staging tree, including parent directories
    # created under a developer's umask. Keep stricter modes and never chmod
    # through a symlink (some targets are outside the staged package).
    stage = Path(stage)
    control = stage / 'DEBIAN'
    if not stat.S_ISDIR(stage.lstat().st_mode) or not stat.S_ISDIR(control.lstat().st_mode):
        raise ValueError('Invalid Debian control directory')
    # dpkg-deb requires at least 0755 even under a private build umask.
    control.chmod(0o755, follow_symlinks=False)
    for path in (stage, *stage.rglob('*')):
        mode = path.lstat().st_mode
        if mode & 0o022 and (stat.S_ISDIR(mode) or stat.S_ISREG(mode)):
            path.chmod(stat.S_IMODE(mode) & ~0o022, follow_symlinks=False)
    env = os.environ.copy()
    env.setdefault('SOURCE_DATE_EPOCH', '0')
    # Keep every intermediate on the destination filesystem. Even dpkg's
    # fast path can fail after opening its output.
    with tempfile.TemporaryDirectory(dir=output.parent) as directory:
        folder = Path(directory).resolve()
        packed = folder / 'package.deb'
        if local_fast:
            subprocess.run(['dpkg-deb', '-Zzstd', '-z3', '--root-owner-group', '--build',
                            str(stage), str(packed)], env=env, check=True)
            packed.replace(output)
            return
        # Jammy can decode long-window zstd, but dpkg's builder caps levels
        # at 9. Preserve dpkg's control member and canonical payload tar.
        raw = folder / 'uncompressed.deb'
        subprocess.run(['dpkg-deb', '-Znone', '--uniform-compression', '--root-owner-group', '--build',
                        str(stage), str(raw)], env=env, check=True)
        members = subprocess.check_output(['ar', 't', str(raw)], text=True).splitlines()
        if members not in (['debian-binary', 'control.tar', 'data.tar'],
                           ['debian-binary', 'control.tar.gz', 'data.tar']):
            raise ValueError(f'unexpected dpkg-deb members: {members!r}')
        subprocess.run(['ar', 'x', str(raw)], cwd=folder, check=True)
        raw.unlink()
        subprocess.run(['zstd', '-q', '-T2', '-19', '--long=26', '--rm', 'data.tar'],
                       cwd=folder, check=True)
        subprocess.run(['ar', 'rcD', str(packed), 'debian-binary', members[1], 'data.tar.zst'],
                       cwd=folder, check=True)
        packed.replace(output)


def flash_notice_files(directory):
    directory = Path(directory)
    if directory.is_symlink() or not directory.is_dir():
        raise ValueError('flash notices require a regular non-symlink directory')
    files, total = {}, 0
    for path in sorted(directory.rglob('*')):
        if path.is_symlink() or not (path.is_file() or path.is_dir()):
            raise ValueError('flash notices must not contain links or special files')
        if path.is_file():
            total += path.stat().st_size
            if len(files) >= 128 or total > 16 * 1024 * 1024:
                raise ValueError('flash notices exceed the size or file limit')
            files[path.relative_to(directory).as_posix()] = {
                'sha256': hashlib.sha256(path.read_bytes()).hexdigest(), 'size': path.stat().st_size}
    if not files:
        raise ValueError('flash notices are empty')
    return files


def stage_desktop_runtime(source, destination, inventory):
    """Keep each loader search path while storing identical shared libraries once."""
    libraries = {}
    for path in sorted(source.rglob('*')):
        if not path.is_file():
            continue
        relative = path.relative_to(source)
        target = destination / relative
        target.parent.mkdir(parents=True, exist_ok=True)
        mode = 0o755 if path.stat().st_mode & 0o111 else 0o644
        if relative.parts[0] == '_internal' and (path.suffix == '.so' or '.so.' in path.name):
            key = (path.name, inventory[relative.as_posix()]['sha256'], mode)
            if key in libraries:
                os.link(libraries[key], target)
                continue
            libraries[key] = target
        shutil.copyfile(path, target)
        target.chmod(mode)


def postinst_script(*, manages_edge, addon=False, root_pin=None):
    name = 'titanx-postinst' if addon else 'postinst'
    template = (ROOT / 'packaging' / name).read_text()
    if not addon:
        marker = '    # @STATION_ROOT_CA@\n'
        if template.count(marker) != 1:
            raise ValueError('missing station CA marker')
        script = ''
        if root_pin:
            script = (ROOT / 'packaging/install-station-ca.sh').read_text().replace('@ROOT_SHA256@', root_pin)
        template = template.replace(marker, textwrap.indent(script, '    '))
    indent = '  ' if addon else '    '
    for action, prefix in [('retire', indent), ('refresh', indent + '  ')]:
        marker = f'{prefix}# @TITANX_{action.upper()}@\n'
        if template.count(marker) != 1:
            raise ValueError(f'missing TitanX {action} marker in {name}')
        script = (ROOT / f'packaging/{action}-titanx.sh').read_text() if manages_edge else ''
        template = template.replace(marker, textwrap.indent(script, prefix))
    return template


def stage_launchers(write, version, complete, flash):
    """Keep the installed command names and environment used by existing service files."""
    prefix = """#!/bin/sh
export DECKLAB_BASE="${DECKLAB_BASE-${SERIALD_BASE-/data/decklab-data}}"
export DECKLAB_STATIC="${DECKLAB_STATIC-${SERIALD_STATIC-/usr/lib/decklab}}"
"""
    exe = '/usr/lib/decklab/decklab-mcp-gateway'
    runtime = f'--terminal-worker /usr/lib/decklab/terminal-worker/decklab-terminal-worker --version {shlex.quote(version)}'
    if complete:
        runtime += ' --per-board-audit'
    if flash:
        runtime += ' --bundled-flash-executor /usr/libexec/decklab/decklab-flash'
    web = 'station-web --catalog /usr/lib/decklab/mcp-catalog.json'
    agent = f"""if [ "${{1:-}}" = --serve-agent ]; then
  shift
  exec {exe} station-agent --socket "$@"
fi
"""
    for command, args in {
        'decklabctl': 'station-cli', 'decklab-admin': 'station-admin',
        'decklab-collector': 'station-collector ' + runtime,
        'decklab-control': web, 'decklab-web': web,
        'decklab-access': 'station-access', 'decklab-open': 'station-open', 'decklab-update': 'update',
        'decklab-demo': 'demo',
    }.items():
        script = prefix + (agent if command == 'decklab-control' else '')
        if flash and command == 'decklab-collector':
            # An empty current setting masks the legacy setting and selects the bundled executable.
            script += 'export DECKLAB_FLASH_EXECUTOR="${DECKLAB_FLASH_EXECUTOR-${SERIALD_FLASH_EXECUTOR-}}"\n'
        write('usr/bin/' + command, script + f'exec {exe} {args} "$@"\n', 0o755)


def desktop_path(runtime):
    if runtime is not None:
        return Path(runtime)
    architecture = {'x86_64': 'amd64', 'aarch64': 'arm64'}.get(platform.machine(), platform.machine())
    return ROOT / 'build/desktop-worker' / ('linux-' + architecture)


def build_both(output, version, **options):
    """Compile once in a private directory, then stage each profile independently."""
    if not options.get('complete') or options.get('separate_desktop'):
        raise ValueError('Both profiles require complete flashing inputs and no single profile selection')
    runtime = desktop_path(options.get('runtime'))
    target = 'linux-' + json.loads((runtime / 'runtime-manifest.json').read_bytes())['architecture']
    with (tempfile.TemporaryDirectory(prefix='decklab-shared-') as folder,
          ThreadPoolExecutor(max_workers=2) as pool):
        shared = Path(folder)
        gateway = pool.submit(build_gateway, target, shared / 'decklab-mcp-gateway', shared / 'notices',
                              ubuntu=True, station_registry=PACKAGE_STATION_REGISTRY)
        prepare_frontend(ROOT)
        if options.get('visual_runner') is None and options.get('compile_visual_runner'):
            options['visual_runner'] = shared / 'visual'
            build_visual_runner.build(target, options['visual_runner'])
        gateway.result()
        options['_shared'] = shared
        full = pool.submit(build, output, version, **options)
        separate = pool.submit(build, output, version, **dict(options, separate_desktop=True))
        return full.result(), separate.result()


def build(output, version, runtime=None, flash_executor=None, flash_notices=None, flash_loaders=None,
          complete=False, components_manifest=None, local_fast=False, titanx_tools=None, bundle_platform_tools=False,
          visual_cases=None, visual_fixtures=None, nexus_update_base=None,
          nexus_update_ca=None, separate_desktop=False, fleet_center_url=None, fleet_center_ca=None, legacy_components=None,
          station_root_ca=None,
          terminal_worker=None, station_defaults=None, visual_runner=None, compile_visual_runner=False,
          fastboot_examples=None, release_batch=None, _shared=None):
    if separate_desktop and not complete:
        raise ValueError('separate desktop installation requires the complete flashing inputs')
    if release_batch and not visual_cases:
        raise ValueError('A batch requires the original registered release catalogue')
    if (station_root_ca or nexus_update_ca or titanx_tools or visual_cases is not None or visual_fixtures is not None or fastboot_examples) and not nexus_update_base:
        raise ValueError('Organization tools, test cases, media and private CA require an internal release channel')
    if (fleet_center_url or fleet_center_ca) and not nexus_update_base:
        raise ValueError('Packaged fleet center defaults require an internal release channel')
    if station_defaults is not None and not nexus_update_base:
        raise ValueError('Packaged station defaults require an internal release channel')
    runtime = desktop_path(runtime)
    if not runtime.is_dir():
        raise ValueError('A prepared Go desktop worker is required. Run tools/build_desktop_worker.py '
                         'first, then pass --runtime PATH.')
    metadata = json.loads((runtime / 'runtime-manifest.json').read_bytes())
    descriptor = verify_desktop_worker(runtime, 'linux-' + str(metadata.get('architecture')))
    if terminal_worker is None:
        raise ValueError('A native terminal worker is required. Pass --terminal-worker PATH.')
    architecture = descriptor['architecture']
    desktop_runtime = runtime / DESKTOP_RUNTIME
    if complete and architecture == 'amd64':
        from tools.package_desktop_runtime import validate
        if not desktop_runtime.is_dir():
            raise ValueError('Complete x64 installation requires the prepared FreeRDP SDK')
        validate(desktop_runtime, 'linux-amd64')
    lz4 = None
    if complete:
        from tools.install_components import load, default_manifest, image_import_files
        explicit = any(value is not None for value in (flash_executor, flash_notices, flash_loaders))
        if components_manifest is not None and explicit:
            raise ValueError('component manifest cannot be combined with individual flashing inputs')
        if explicit and not all(value is not None for value in (flash_executor, flash_notices, flash_loaders)):
            raise ValueError('complete standalone installation requires executor, notices and RAM materials together')
        if components_manifest is not None or flash_executor is None:
            components = load(components_manifest or default_manifest('linux-' + architecture), 'linux-' + architecture)
            flash_executor, flash_notices, flash_loaders = (components[name] for name in ('executor', 'notices', 'loaders'))
            lz4 = components.get('lz4')
        if not all(value is not None for value in (flash_executor, flash_notices, flash_loaders)):
            raise ValueError('complete standalone installation requires executor, notices and RAM materials')
    executor_metadata = flash_executor_metadata(flash_executor, architecture) if flash_executor is not None else None
    if flash_notices is not None and executor_metadata is None:
        raise ValueError('flash notices require an explicit flash executor')
    notices = flash_notice_files(flash_notices) if flash_notices is not None else None
    if _shared is None:
        prepare_frontend(ROOT)
    output.mkdir(parents=True, exist_ok=True)
    package_name = 'decklab-station' if separate_desktop else 'decklab'
    artifact = output.resolve() / ('%s_%s_%s.deb' % (package_name, version, architecture))
    with tempfile.TemporaryDirectory(prefix='decklab-deb-') as folder:
        stage = Path(folder) / 'station'
        desktop_stage = Path(folder) / 'desktop' if separate_desktop else stage
        def put(source, target, mode=0o644, *, root=stage):
            destination = root / target
            destination.parent.mkdir(parents=True, exist_ok=True)
            shutil.copyfile(ROOT / source, destination)
            install_members(root, [destination], mode)
        def write(target, text, mode=0o644, *, root=stage):
            destination = root / target
            destination.parent.mkdir(parents=True, exist_ok=True)
            destination.write_text(text)
            install_members(root, [destination], mode)
        edition = 'internal' if nexus_update_base else 'community'
        update_dir = stage / 'usr/lib/decklab'
        update_dir.mkdir(parents=True, exist_ok=True)
        visual_runner_receipt = None
        if visual_runner is not None:
            visual_runner_receipt = build_visual_runner.stage(visual_runner, update_dir, 'linux-' + architecture)
        elif compile_visual_runner:
            visual_runner_receipt = build_visual_runner.build('linux-' + architecture, update_dir)
        if visual_runner_receipt:
            runner = update_dir / build_visual_runner.binary_name('linux-' + architecture)
            licenses = update_dir / build_visual_runner.NOTICES
            install_members(stage, [runner], 0o755)
            install_members(stage, [licenses / 'source.json', licenses / build_visual_runner.LICENSE_ARCHIVE])
        worker_manifest = None
        if terminal_worker is not None:
            installed_worker = update_dir / 'terminal-worker'
            terminal = stage_worker(terminal_worker, installed_worker, 'linux-' + architecture)
            worker_manifest = installed_worker / 'source.json'
            install_members(stage, [installed_worker / terminal['worker']], 0o755)
            install_members(stage, [worker_manifest, *(installed_worker / name for name in terminal['sha256']
                                                      if name != terminal['worker'])])
        gateway_notices = stage / 'usr/share/doc/decklab/mcp-gateway'
        gateway = update_dir / 'decklab-mcp-gateway'
        if _shared is None:
            build_gateway('linux-' + architecture, gateway, gateway_notices,
                          ubuntu=True, station_registry=PACKAGE_STATION_REGISTRY)
        else:
            from tools.build_native_gateway import verify_gateway
            shutil.copy2(_shared / gateway.name, gateway)
            shutil.copytree(_shared / 'notices', gateway_notices)
            verify_gateway(gateway, 'linux-' + architecture, gateway_notices, require_current_source=True,
                           station_registry=PACKAGE_STATION_REGISTRY)
        gateway_inventory = json.loads((gateway_notices / 'inventory.json').read_text(encoding='utf-8'))
        install_members(stage, [update_dir / 'decklab-mcp-gateway'], 0o755)
        install_members(stage, [gateway_notices / 'inventory.json',
                                *(gateway_notices / name for name in gateway_inventory['notices'])])
        write_packaged_update_channel(update_dir, nexus_update_base, nexus_update_ca)
        write_packaged_center(update_dir, fleet_center_url, fleet_center_ca)
        root_pin = station_ca.stage(update_dir, station_root_ca)
        write_packaged_defaults(update_dir, station_defaults,
                                require_titanx=edition == 'internal' and complete and not local_fast)
        if fastboot_examples is not None:
            from tools.release_inputs.fastboot_examples import stage_examples
            stage_examples(update_dir, fastboot_examples)
        stage_legacy_components(update_dir, edition, legacy_components)
        titanx_as_addon = bool(titanx_tools and separate_desktop)
        embeds_titanx = bool(titanx_tools and not titanx_as_addon)
        retains_titanx = edition == 'internal' and complete and not separate_desktop and not titanx_tools
        titanx_stage = Path(folder) / 'titanx' if titanx_as_addon else stage
        if titanx_tools:
            bundle = Path(titanx_tools)
            manifest = json.loads((bundle / 'manifest.json').read_text())
            if not isinstance(manifest, dict) or set(manifest) != {'edge', 'case-cli'}:
                raise ValueError('invalid TitanX component manifest')
            for name, markers in [('edge', (b'decklab-bundled-case-cli', b'developer-edge/internal/decklab.(*Binder).startDiscoveryScan')),
                                  ('case-cli', (b'CASE_CLI_BOARD_ENDPOINT',))]:
                binary = bundle / name
                expected = manifest.get(name)
                metadata = flash_executor_metadata(binary, architecture)
                content = binary.read_bytes()
                if expected != metadata['sha256'] or not all(marker in content for marker in markers):
                    raise ValueError('incompatible TitanX component or digest mismatch: ' + name)
                target = 'usr/libexec/decklab/titanx/' + name
                put(binary, target, 0o755, root=titanx_stage)
                if hashlib.sha256((titanx_stage / target).read_bytes()).hexdigest() != expected:
                    raise ValueError('TitanX component changed while packaging')
            write('usr/share/doc/decklab/titanx-components.json', json.dumps(manifest, indent=2) + '\n', root=titanx_stage)
        if titanx_tools or retains_titanx:
            for unit in TITANX_UNITS:
                put('packaging/' + unit, 'lib/systemd/system/' + unit, root=titanx_stage)
            wants = titanx_stage / 'lib/systemd/system/decklab.service.wants'
            wants.mkdir()
            wants.chmod(0o755)
            (wants / 'decklab-titanx.service').symlink_to('../decklab-titanx.service')
        if lz4 is not None:
            put(lz4 / 'lz4', 'usr/lib/decklab/ramboot-tools/lz4', 0o755)
            (stage / 'usr/lib/decklab/ramboot-tools/lz4cat').symlink_to('lz4')
            for name in ('copyright', 'source.json'):
                put(lz4 / name, 'usr/share/doc/decklab/ramboot-lz4/' + name)
        build_id = collector_build_id(terminal_worker_manifest=worker_manifest, fresh_board_audit=complete,
                                      gateway_inventory=gateway_inventory)
        runner_id = agent_build_id(visual_runner=visual_runner_receipt)
        copy_assets(ROOT, update_dir)
        # copytree preserves cached bundles' modes, including 0600 from a
        # previous build under umask 077. Change only staged browser files.
        for path, mode in browser_install_modes(stage):
            path.chmod(mode)
        native_catalog.stage(update_dir)
        install_members(stage, [update_dir / name for name in (*SCRIPTS, 'mcp-catalog.json', EDITION_FILE)])
        optional = (UPDATE_CHANNEL, NEXUS_CA_FILE, station_ca.FILENAME, 'fleet-center.json', 'station-defaults.json',
                    'fastboot-examples.json', 'legacy-components.json')
        install_members(stage, (update_dir / name for name in optional if os.path.lexists(update_dir / name)))
        write('usr/lib/decklab/.collector-build-id', build_id + '\n')
        write('usr/lib/decklab/.agent-build-id', runner_id + '\n')
        if visual_cases is not None:
            from tools.release_inputs.visual_suites import load_catalogue
            put(Path(visual_cases).resolve(), 'usr/lib/decklab/visual-cases.json')
            if not load_catalogue(update_dir / 'visual-cases.json', component_root=update_dir)['cases']:
                raise ValueError('invalid graphical case catalogue')
            put(Path(visual_cases).resolve(), 'etc/decklab/visual-cases.json')
        if release_batch:
            from tools.release_inputs.selftest import BATCH_FILE, stage_batch
            stage_batch(update_dir, release_batch)
            install_members(stage, [update_dir / BATCH_FILE])
        if visual_fixtures is not None:
            from tools.release_inputs.visual_fixtures import stage_samples
            samples = update_dir / 'visual-fixtures'
            staged_samples = stage_samples(visual_fixtures, samples)
            install_members(stage, (samples / name for name in staged_samples))
        bundled_tools = bundle_platform_tools and architecture == 'amd64'
        if bundled_tools:
            stage_platform_tools('linux', stage / 'usr/lib/decklab/platform-tools')
            install_members(stage, [update_dir / 'platform-tools/adb'], None)
        worker = desktop_stage / 'usr/lib/decklab/desktop-worker'
        stage_desktop_runtime(runtime, worker, descriptor['files'])
        if verify_desktop_worker(worker, 'linux-' + architecture) != descriptor:
            raise ValueError('Desktop worker changed during packaging')
        install_members(desktop_stage, (worker / name for name in descriptor['files']), None)
        stage_launchers(write, version, complete, bool(flash_executor))
        # Arch uses the same reviewed full Linux payload and release channel.
        # Keep the conversion recipe with the release it describes.
        if complete and not separate_desktop and flash_executor and architecture == 'amd64':
            for name in ('build.sh', 'package.sh', 'decklab.install'):
                put('packaging/arch/' + name, 'usr/share/decklab/arch/' + name)
        put('packaging/decklab.desktop', 'usr/share/applications/decklab.desktop')
        put('packaging/decklab-tray', 'usr/bin/decklab-tray', 0o755)
        put('packaging/decklab-tray.desktop', 'etc/xdg/autostart/decklab-tray.desktop')
        put('static/decklab.svg', 'usr/share/icons/hicolor/scalable/apps/decklab.svg')
        put('rescue.sh', 'usr/libexec/decklab/rescue.sh', 0o755)
        put('packaging/decklab.service', 'lib/systemd/system/decklab.service')
        put('packaging/decklab-agent-runner.service', 'lib/systemd/system/decklab-agent-runner.service')
        put('packaging/decklab-collector.service', 'lib/systemd/system/decklab-collector.service')
        for unit in ('decklab-usb-throughput.socket', 'decklab-usb-throughput@.service'):
            put('packaging/' + unit, 'lib/systemd/system/' + unit)
        for unit in ('decklab-update.socket', 'decklab-update@.service'):
            put('packaging/' + unit, 'lib/systemd/system/' + unit)
        put('packaging/decklab.env', 'etc/decklab/decklab.env', 0o640)
        write('etc/sudoers.d/decklab-rescue', 'decklab ALL=(root) NOPASSWD: /usr/libexec/decklab/rescue.sh\n', 0o440)
        install_members(stage, publish_docs(stage / 'usr/share/doc/decklab', 'linux'), None)
        write('usr/lib/decklab/installation.json', json.dumps({
            'profile': ('station' if separate_desktop else 'complete') if complete else 'core',
            'version': version, 'titanx_worker': embeds_titanx,
            'web_runtime_mcp': True, 'web_runtime': 'go-v1',
            'hermes_image': 'decklab/hermes-agent:' + hashlib.sha256(
                (ROOT / 'packaging/device-agent.Dockerfile').read_bytes() + b'\0' +
                (ROOT / 'tools/device_agent_worker.py').read_bytes()).hexdigest()[:12],
            'terminal_engine': 'go',
            **({'terminal_audit_default': 'per-board-fresh'} if complete else {}),
            **({'registry_owner_default': 'go'} if complete and PACKAGE_STATION_REGISTRY else {}),
            'titanx_delivery': ('separate' if titanx_as_addon else 'embedded' if titanx_tools
                                else 'retained' if retains_titanx else 'none'),
            'flash_executor': '/usr/libexec/decklab/decklab-flash' if flash_executor else '',
            'ram_loaders': '/usr/lib/decklab/flash-loaders/manifest.json' if flash_loaders else ''}, indent=2) + '\n')
        if flash_loaders is not None:
            # Only the validated loader publisher populates this new directory.
            # It sets file permissions itself, including for nested board inputs.
            loaders = update_dir / 'flash-loaders'
            loaders.mkdir()
            publish_flash_loaders(flash_loaders, loaders)
            install_members(stage, (path for path in loaders.rglob('*') if stat.S_ISREG(path.lstat().st_mode)), None)
        if executor_metadata is not None:
            put('packaging/70-decklab-fastboot.rules', 'lib/udev/rules.d/70-decklab-fastboot.rules')
            target = stage / executor_metadata['installed_path'].lstrip('/')
            target.parent.mkdir(parents=True, exist_ok=True)
            if complete:
                image_import_files(target.parent, 'linux-' + architecture, stage=True)
            shutil.copyfile(flash_executor, target)
            target.chmod(0o755)
            if flash_executor_metadata(target, architecture) != executor_metadata:
                raise ValueError('flash executor changed while preparing the package')
            if notices is not None:
                notice_target = stage / 'usr/share/doc/decklab/flash-third-party'
                for name in notices:
                    put(Path(flash_notices) / name, 'usr/share/doc/decklab/flash-third-party/' + name)
                if flash_notice_files(notice_target) != notices:
                    raise ValueError('flash notices changed while preparing the package')
                executor_metadata['notices'] = notices
            write('usr/share/doc/decklab/flash-executor.json',
                  json.dumps(executor_metadata, sort_keys=True, indent=2) + '\n')
            example = stage / 'usr/share/doc/decklab/examples/flash.json'
            configuration = json.loads(example.read_text())
            for board in configuration['boards'].values():
                board['flash']['argv'] = [executor_metadata['installed_path']]
            example.write_text(json.dumps(configuration, indent=2) + '\n')
        preinst = ((ROOT / 'packaging/preinst').read_text().replace('@COLLECTOR_BUILD_ID@', build_id)
                   .replace('@AGENT_BUILD_ID@', runner_id).replace('@RELEASE_EDITION@', edition)
                   .replace('@TITANX_VERSION@', version if separate_desktop else '')
                   .replace('@RETAIN_TITANX@', 'yes' if retains_titanx else 'no')
                   .replace('@TITANX_RETENTION_SOURCE@', (ROOT / 'packaging/retain-titanx.sh').read_text().rstrip()
                            if retains_titanx else ''))
        write('DEBIAN/preinst', preinst, 0o755)
        write('DEBIAN/postinst', postinst_script(manages_edge=embeds_titanx or retains_titanx,
                                                root_pin=root_pin), 0o755)
        for name in ('prerm', 'postrm'):
            put('packaging/' + name, 'DEBIAN/' + name, 0o755)
        conffiles = '/etc/decklab/decklab.env\n/etc/sudoers.d/decklab-rescue\n'
        conffiles += '/etc/xdg/autostart/decklab-tray.desktop\n'
        if visual_cases is not None:
            conffiles += '/etc/decklab/visual-cases.json\n'
        write('DEBIAN/conffiles', conffiles)
        ca_dependency = 'ca-certificates, openssl, ' if root_pin else ''
        flash_dependency = ''
        if executor_metadata is not None:
            flash_dependency = ', libusb-1.0-0, udev, e2fsprogs, device-tree-compiler, initramfs-tools-core, zstd, xz-utils, bzip2'
            if lz4 is None:
                flash_dependency += ', lz4'
        if embeds_titanx and not bundled_tools:
            flash_dependency += ', adb'
        has_importer = complete and architecture == 'amd64'
        if has_importer:
            flash_dependency += ', zlib1g'
        needs_cpp = has_importer or (desktop_runtime.is_dir() and not separate_desktop)
        desktop_dependency = ', libstdc++6, libgcc-s1' if needs_cpp else ''
        visual_dependency = ', libssl3 | libssl3t64' if visual_runner_receipt else ''
        optional_tools = [] if bundled_tools or embeds_titanx else ['adb']
        if executor_metadata is not None:
            optional_tools.append('pigz')
        recommends = f'Recommends: {", ".join(optional_tools)}\n' if optional_tools else ''
        conflicts = 'seriald, decklab' if separate_desktop else 'seriald, decklab-station, decklab-desktop, decklab-titanx'
        replaces = 'seriald' if separate_desktop else conflicts
        provides = 'Provides: decklab-station-%s (= %s)\n' % (edition, version) if separate_desktop else ''
        write('DEBIAN/control', (
            f'Package: {package_name}\nVersion: {version}\nSection: admin\nPriority: optional\n'
            f'Installed-Size: {installed_kib(stage)}\n'
            f'Architecture: {architecture}\nDeckLab-Edition: {edition}\n{provides}Conflicts: {conflicts}\n'
            f'Replaces: {replaces}\nMaintainer: DeckLab contributors <root@localhost>\n'
            f'Depends: libc6 (>= 2.35), {ca_dependency}'
            f'openssh-client, sshpass, sudo, adduser, init-system-helpers{flash_dependency}{desktop_dependency}{visual_dependency}\n'
            'Suggests: gjs, gir1.2-gtk-3.0, gir1.2-dbusmenu-glib-0.4\n'
            f'{recommends}Description: Persistent serial board registry and shared agent console\n'
            ' Serial capture, web terminals, agent operation history and Streamable HTTP MCP.\n'
        ))
        for payload in [stage, desktop_stage] if separate_desktop else [stage]:
            scan = installation_inventory(payload, control=payload / 'DEBIAN' if payload == stage else None)
            if scan['findings']:
                raise ValueError('Python dependencies in native package: ' + str(scan['findings']))
        with tempfile.TemporaryDirectory(dir=output) as package_dir:
            candidate = Path(package_dir) / artifact.name
            build_archive(stage, candidate, local_fast)
            if separate_desktop:
                desktop_control = desktop_stage / 'DEBIAN/control'
                desktop_control.parent.mkdir()
                desktop_control.write_text(f'Package: decklab-desktop\nVersion: {version}\n'
                    f'Installed-Size: {installed_kib(desktop_stage)}\n'
                    f'Architecture: {architecture}\nDeckLab-Edition: {edition}\nSection: admin\nPriority: optional\n'
                    'Maintainer: DeckLab contributors <root@localhost>\n'
                    f'Depends: decklab-station (= {version}), decklab-station-{edition} (= {version}), libc6 (>= 2.35), libstdc++6, libgcc-s1\n'
                    'Conflicts: decklab\nDescription: Desktop session worker for DeckLab stations\n'
                    ' Provides the RDP and VNC providers and their runtime.\n')
                install_members(desktop_stage, [desktop_control])
                addon = Path(package_dir) / ('decklab-desktop_%s_%s.deb' % (version, architecture))
                build_archive(desktop_stage, addon, local_fast)
                addon.replace(artifact.parent / addon.name)
            if titanx_as_addon:
                build_titanx_addon(titanx_stage, Path(package_dir), output, version, architecture, local_fast,
                                   requires_system_adb=not bundled_tools)
            candidate.replace(artifact)
    return artifact


def build_titanx_addon(stage, package_dir, output, version, architecture, local_fast, *, requires_system_adb=False):
    control = stage / 'DEBIAN'
    control.mkdir()
    dependency = ', adb' if requires_system_adb else ''
    (control / 'control').write_text(
        f'Package: decklab-titanx\nVersion: {version}\nInstalled-Size: {installed_kib(stage)}\n'
        f'Architecture: {architecture}\nDeckLab-Edition: internal\nSection: admin\nPriority: optional\n'
        'Maintainer: DeckLab contributors <root@localhost>\n'
        f'Depends: decklab-station (= {version}), decklab-station-internal (= {version}){dependency}\n'
        f'Replaces: decklab-station (<< {version})\nConflicts: decklab\n'
        'Description: TitanX execution worker for internal DeckLab stations\n'
        ' Adds Edge and case-cli to a matching station without replacing the collector.\n')
    install_members(stage, [control / 'control'])
    (control / 'postinst').write_text(postinst_script(manages_edge=True, addon=True))
    (control / 'postinst').chmod(0o755)
    shutil.copyfile(ROOT / 'packaging/titanx-prerm', control / 'prerm')
    (control / 'prerm').chmod(0o755)
    addon = package_dir / f'decklab-titanx_{version}_{architecture}.deb'
    build_archive(stage, addon, local_fast)
    addon.replace(output / addon.name)


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--output', type=Path, default=ROOT / 'dist',
                        help='package output directory (default: dist/)')
    parser.add_argument('--titanx-tools', type=Path,
                        help='internal bundle containing edge, case-cli and their manifest.json SHA-256 values')
    parser.add_argument('--local-fast', action='store_true', help='use fast zstd compression for Ubuntu 22.04 and later')
    parser.add_argument('--version', default=__version__)
    parser.add_argument('--runtime', type=Path, help='prepared architecture-specific desktop runtime')
    parser.add_argument('--terminal-worker', type=Path, help='verified native terminal worker bundle for this package')
    parser.add_argument('--visual-runner', type=Path, help='reuse the compiled PraisonAI runner and notices for this platform')
    parser.add_argument('--components-manifest', type=Path, help='hash-pinned standalone installation input manifest')
    parser.add_argument('--core-only', action='store_true', help='explicit compatibility/CI build without integrated flashing; not a complete standalone installer')
    parser.add_argument('--separate-desktop', action='store_true',
                        help='build a flash-capable decklab-station deb and a matching decklab-desktop deb')
    parser.add_argument('--both-profiles', action='store_true',
                        help='build the complete deb and the station with separate desktop in one invocation')
    parser.add_argument('--flash-executor', type=Path,
                        help='optional local decklab-flash ELF to include for private testing')
    parser.add_argument('--flash-notices', type=Path,
                        help='license/build notices accompanying the optional local executor')
    parser.add_argument('--flash-loaders', type=Path, help='prebuilt RAM-only FSBL/U-Boot bundle')
    parser.add_argument('--legacy-components', type=Path, help='compatibility data for existing organization inputs')
    parser.add_argument('--release-batch', type=Path, help='reviewed release source for the optional board script group')
    parser.add_argument('--visual-cases', type=Path, help='registered graphical case catalogue')
    parser.add_argument('--visual-fixtures', type=Path, help='directory of pinned graphical test samples')
    parser.add_argument('--station-root-ca', type=Path, help='approved single PEM organization root for internal installers')
    parser.add_argument('--nexus-update-base', help='raw repository directory for private installer updates')
    parser.add_argument('--nexus-update-ca', type=Path, help='PEM CA for the packaged private Nexus update directory')
    parser.add_argument('--fleet-center-url', help='default resource center origin for an internal station')
    parser.add_argument('--fleet-center-ca', type=Path, help='additional PEM CA for that HTTPS center only')
    parser.add_argument('--station-defaults', type=Path, help='organization model, image and TitanX URLs for an internal release')
    parser.add_argument('--fastboot-examples', type=Path, help='reviewed RAM diagnostics catalogue for the internal release')
    args = parser.parse_args()
    if args.core_only and any((args.components_manifest, args.flash_executor, args.flash_notices, args.flash_loaders)):
        parser.error('--core-only cannot be combined with flashing components')
    if args.both_profiles and (args.core_only or args.separate_desktop):
        parser.error('--both-profiles cannot be combined with --core-only or --separate-desktop')
    builder = build_both if args.both_profiles else build
    result = builder(args.output, args.version, runtime=args.runtime, flash_executor=args.flash_executor,
                flash_notices=args.flash_notices, flash_loaders=args.flash_loaders,
                complete=not args.core_only, components_manifest=args.components_manifest, local_fast=args.local_fast,
                titanx_tools=args.titanx_tools, bundle_platform_tools=not args.core_only,
                visual_cases=args.visual_cases, visual_fixtures=args.visual_fixtures, release_batch=args.release_batch,
                nexus_update_base=args.nexus_update_base, nexus_update_ca=args.nexus_update_ca,
                separate_desktop=args.separate_desktop, fleet_center_url=args.fleet_center_url,
                fleet_center_ca=args.fleet_center_ca, legacy_components=args.legacy_components,
                station_root_ca=args.station_root_ca,
                terminal_worker=args.terminal_worker, station_defaults=args.station_defaults,
                visual_runner=args.visual_runner, compile_visual_runner=not args.core_only,
                fastboot_examples=args.fastboot_examples)
    for package in result if args.both_profiles else (result,):
        print(package)
