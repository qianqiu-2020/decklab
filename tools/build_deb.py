#!/usr/bin/env python3
"""Build a native Ubuntu package from reviewed inputs and a prepared desktop runtime."""
import argparse
import hashlib
import json
import os
import platform
from pathlib import Path
import shutil
import stat
import struct
import subprocess
import sys
import tempfile

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT))
from decklab_core import __version__
from decklab_core.fleet_defaults import write_packaged_center
from decklab_core.legacy_components import stage_legacy_components
from decklab_core.station_defaults import write_packaged_defaults
from decklab_core.updates import write_packaged_update_channel
from tools.package_docs import publish as publish_docs
from tools.package_flash_loaders import publish as publish_flash_loaders
from tools.build_linux_mcp import DESKTOP_RUNTIME, MACHINES, validate_runtime
from tools.build_native_gateway import PACKAGE_STATION_REGISTRY, REGISTRY_MODULE_FILES, build as build_gateway
from tools.build_terminal_worker import stage_worker
from tools import build_visual_runner
from tools.frontend_assets import prepare_frontend
from tools.stage_platform_tools import stage as stage_platform_tools


TITANX_UNITS = ('decklab-titanx.service', 'decklab-titanx-prepare.service',
                'decklab-titanx-enroll.service', 'decklab-titanx.path',
                'decklab-titanx-boards.path', 'decklab-titanx-boards.service')


WEB_AGENT_MODULES = frozenset({'agent_tool_catalog.py', 'agent_turn.py', 'device_agent.py', 'device_agent_chats.py', 'visual_suites.py', 'visual_runner.py',
                               'visual_login.py', 'visual_fixtures.py', 'visual_frames.py'})
NODE_TERMINAL_SCRIPTS = ('decklab_core/terminal_worker.js', 'decklab_core/terminal_snapshot.js')
NATIVE_COLLECTOR_PACKAGES = (
    'stationentry', 'stationadb', 'stationdriver', 'stationflash', 'stationlease', 'stationowner', 'stationtask',
    'stationuart', 'controllerhttp', 'homeassistant', 'modbusrtu', 'redfish', 'spacemitbmc', 'strictjson',
)


def agent_build_id(root=ROOT, *, visual_runner=None):
    modules = WEB_AGENT_MODULES | {'agent_grants.py', 'control_server.py', 'desktop_actions.py', 'httpd.py'}
    sources = [root / 'decklab_core' / name for name in modules]
    sources.extend(root / name for name in ('decklabctl.py', 'packaging/decklab-agent-runner.service'))
    digest = hashlib.sha256()
    for path in sorted(sources):
        digest.update(path.relative_to(root).as_posix().encode('utf-8') + b'\0' + path.read_bytes() + b'\0')
    if visual_runner:
        digest.update(bytes.fromhex(visual_runner['sha256']))
    return digest.hexdigest()


def collector_build_id(root=ROOT, *, terminal_worker_manifest=None, fresh_board_audit=False, gateway_inventory=None):
    """Hash code and service policy that require replacing the live collector."""
    # The collector owns desktop sessions and board execution. Agent dispatch,
    # review storage, and visual case orchestration run outside the collector.
    excluded = WEB_AGENT_MODULES | {
        'admin.py', 'control_server.py', 'static_assets.py', 'web_tls.py', 'desktop_proxy.py', 'mcp_host.py', 'version.py', 'updates.py',
        'web_assets.py', 'web_assets_update.py', 'web_runtime.py', 'hermes_component.py',
        'fleet_web.py', 'fleet_node.py', 'fleet_defaults.py', 'fleet_node_execution.py', 'managed_web_certificate.py',
        'native_mcp.py',
    }
    sources = [path for path in (root / 'decklab_core').glob('*.py')
               if path.name not in excluded]
    sources.append(root / 'packaging/decklab-collector.service')
    terminal_sources = ('static/root-ssh-policy.sh',)
    if terminal_worker_manifest is None:
        terminal_sources += (*NODE_TERMINAL_SCRIPTS, 'static/serial-progress.js')
        sources.extend((root / 'vendor/terminal').glob('*.js'))
    sources.extend(root / name for name in terminal_sources if (root / name).is_file())
    # The collector imports these pinned pure-Python protocol implementations.
    sources.extend((root / 'vendor/python').glob('*.whl'))
    # Track the collector dispatch, its packages, and shared Go dependencies.
    # Web-only changes to the native gateway's MCP and archive code can reload
    # the Web service without replacing the collector.
    gateway = root / 'native/mcp-gateway'
    entrypoint = gateway / 'main.go'
    if entrypoint.is_file():
        sources.append(entrypoint)
    if gateway_inventory is None:
        # Also support source-only diagnostics and older extracted packages.
        sources.extend(gateway / name for name in ('go.mod', 'go.sum', *REGISTRY_MODULE_FILES)
                       if (gateway / name).is_file())
    for component in NATIVE_COLLECTOR_PACKAGES:
        directory = gateway / 'internal' / component
        sources.extend(path for path in directory.rglob('*.go') if not path.name.endswith('_test.go'))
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


def build_archive(stage, output, local_fast):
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


def build(output, version, runtime=None, flash_executor=None, flash_notices=None, flash_loaders=None,
          complete=False, components_manifest=None, local_fast=False, titanx_tools=None, bundle_platform_tools=False,
          visual_cases=None, visual_fixtures=None, nexus_update_base=None,
          nexus_update_ca=None, separate_desktop=False, fleet_center_url=None, fleet_center_ca=None, legacy_components=None,
          terminal_worker=None, station_defaults=None, visual_runner=None, compile_visual_runner=False,
          fastboot_examples=None):
    if separate_desktop and not complete:
        raise ValueError('separate desktop installation requires the complete flashing inputs')
    if (nexus_update_ca or titanx_tools or visual_cases is not None or visual_fixtures is not None or fastboot_examples) and not nexus_update_base:
        raise ValueError('Organization tools, test cases, media and private CA require an internal release channel')
    if (fleet_center_url or fleet_center_ca) and not nexus_update_base:
        raise ValueError('Packaged fleet center defaults require an internal release channel')
    if station_defaults is not None and not nexus_update_base:
        raise ValueError('Packaged station defaults require an internal release channel')
    if runtime is None:
        architecture = {'x86_64': 'amd64', 'aarch64': 'arm64',
                        'riscv64': 'riscv64'}.get(platform.machine())
        runtime = ROOT / 'build/linux-mcp' / (architecture or platform.machine()) / 'runtime'
    runtime = Path(runtime)
    if not runtime.is_dir():
        raise ValueError('Prepared desktop runtime is required. Run tools/build_linux_mcp.py '
                         '--arch <amd64|arm64> first, then pass --runtime PATH.')
    descriptor = validate_runtime(runtime)
    architecture = descriptor['architecture']
    desktop_runtime = runtime / DESKTOP_RUNTIME
    if complete and architecture == 'amd64':
        from tools.package_desktop_runtime import validate
        if not desktop_runtime.is_dir():
            raise ValueError('Complete x64 installation requires the prepared desktop SDK in the frozen runtime')
        validate(desktop_runtime, 'linux-amd64')
    lz4 = None
    if complete:
        from tools.install_components import load, default_manifest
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
            destination.chmod(mode)
        def write(target, text, mode=0o644, *, root=stage):
            destination = root / target
            destination.parent.mkdir(parents=True, exist_ok=True)
            destination.write_text(text)
            destination.chmod(mode)
        edition = 'internal' if nexus_update_base else 'community'
        update_dir = stage / 'usr/lib/decklab'
        update_dir.mkdir(parents=True, exist_ok=True)
        visual_runner_receipt = None
        if visual_runner is not None:
            visual_runner_receipt = build_visual_runner.stage(visual_runner, update_dir, 'linux-' + architecture)
        elif compile_visual_runner:
            visual_runner_receipt = build_visual_runner.build('linux-' + architecture, update_dir)
        worker_manifest = None
        if terminal_worker is not None:
            installed_worker = update_dir / 'terminal-worker'
            stage_worker(terminal_worker, installed_worker, 'linux-' + architecture)
            worker_manifest = installed_worker / 'source.json'
        gateway_notices = stage / 'usr/share/doc/decklab/mcp-gateway'
        build_gateway('linux-' + architecture, update_dir / 'decklab-mcp-gateway', gateway_notices,
                      ubuntu=True, station_registry=PACKAGE_STATION_REGISTRY)
        gateway_inventory = json.loads((gateway_notices / 'inventory.json').read_text(encoding='utf-8'))
        write_packaged_update_channel(update_dir, nexus_update_base, nexus_update_ca)
        write_packaged_center(update_dir, fleet_center_url, fleet_center_ca)
        write_packaged_defaults(update_dir, station_defaults)
        if fastboot_examples is not None:
            from decklab_core.fastboot_examples import stage_examples
            stage_examples(update_dir, fastboot_examples)
        stage_legacy_components(update_dir, edition, legacy_components)
        titanx_as_addon = bool(titanx_tools and separate_desktop)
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
            wants.mkdir(exist_ok=True)
            (wants / 'decklab-titanx.service').symlink_to('../decklab-titanx.service')
        if lz4 is not None:
            put(lz4 / 'lz4', 'usr/lib/decklab/ramboot-tools/lz4', 0o755)
            (stage / 'usr/lib/decklab/ramboot-tools/lz4cat').symlink_to('lz4')
            for name in ('copyright', 'source.json'):
                put(lz4 / name, 'usr/share/doc/decklab/ramboot-lz4/' + name)
        build_id = collector_build_id(terminal_worker_manifest=worker_manifest, fresh_board_audit=complete,
                                      gateway_inventory=gateway_inventory)
        runner_id = agent_build_id(visual_runner=visual_runner_receipt)
        for name in ('decklab.py', 'decklab_demo.py', 'decklabctl.py', 'decklab_mcp.py', 'index.html'):
            put(name, 'usr/lib/decklab/' + name)
        write('usr/lib/decklab/.collector-build-id', build_id + '\n')
        write('usr/lib/decklab/.agent-build-id', runner_id + '\n')
        for name in ('decklab_core', 'static', 'vendor'):
            for path in (ROOT / name).rglob('*'):
                if path.is_file() and '__pycache__' not in path.parts and path.suffix != '.pyc':
                    relative = path.relative_to(ROOT).as_posix()
                    if worker_manifest is not None and relative in NODE_TERMINAL_SCRIPTS:
                        continue
                    put(relative, 'usr/lib/decklab/' + relative)
        if visual_cases is not None:
            from decklab_core.visual_suites import load_catalogue
            put(Path(visual_cases).resolve(), 'usr/lib/decklab/visual-cases.json')
            if not load_catalogue(update_dir / 'visual-cases.json', component_root=update_dir)['cases']:
                raise ValueError('invalid graphical case catalogue')
            put(Path(visual_cases).resolve(), 'etc/decklab/visual-cases.json')
        if visual_fixtures is not None:
            from decklab_core.visual_fixtures import stage_samples
            stage_samples(visual_fixtures, stage / 'usr/lib/decklab/visual-fixtures')
        bundled_tools = bundle_platform_tools and architecture == 'amd64'
        if bundled_tools:
            stage_platform_tools('linux', stage / 'usr/lib/decklab/platform-tools')
        stage_desktop_runtime(runtime, desktop_stage / 'usr/lib/decklab/mcp-runtime', descriptor['files'])
        write('usr/bin/decklabctl',
              '#!/bin/sh\nexec /usr/lib/decklab/decklab-mcp-gateway station-cli "$@"\n', 0o755)
        for command, invocation in [('decklab-admin', '-m decklab_core.admin'),
                                    ('decklab-collector', '-m decklab_core.collector_server'),
                                    ('decklab-control', '-m decklab_core.control_server'),
                                    ('decklab-web', '-m decklab_core.web_runtime'),
                                    ('decklab-backend', '-m decklab_core.backend_server')]:
            write('usr/bin/' + command, '#!/bin/sh\nexport PYTHONPATH=/usr/lib/decklab\nexec /usr/bin/python3 ' + invocation + ' "$@"\n', 0o755)
        write('usr/bin/decklab-access',
              '#!/bin/sh\nexec /usr/lib/decklab/decklab-mcp-gateway station-access "$@"\n', 0o755)
        put('rescue.sh', 'usr/libexec/decklab/rescue.sh', 0o755)
        write('usr/bin/decklab-update',
              '#!/bin/sh\nexec /usr/bin/python3 -I -c \'import sys; sys.path.insert(0, "/usr/lib/decklab"); from decklab_core.updates import main; sys.exit(main())\' "$@"\n',
              0o755)
        write('usr/bin/decklab-web-update',
              '#!/bin/sh\nexec /usr/bin/python3 -I -c \'import sys; sys.path.insert(0, "/usr/lib/decklab"); from decklab_core.web_assets_update import main; sys.exit(main())\' "$@"\n',
              0o755)
        put('packaging/decklab.service', 'lib/systemd/system/decklab.service')
        put('packaging/decklab-agent-runner.service', 'lib/systemd/system/decklab-agent-runner.service')
        put('packaging/decklab-collector.service', 'lib/systemd/system/decklab-collector.service')
        put('packaging/decklab-web.service', 'lib/systemd/system/decklab-web.service')
        put('packaging/decklab-backend.service', 'lib/systemd/system/decklab-backend.service')
        for unit in ('decklab-usb-throughput.socket', 'decklab-usb-throughput@.service'):
            put('packaging/' + unit, 'lib/systemd/system/' + unit)
        for unit in ('decklab-update.socket', 'decklab-update@.service'):
            put('packaging/' + unit, 'lib/systemd/system/' + unit)
        put('packaging/decklab.env', 'etc/decklab/decklab.env', 0o640)
        write('etc/sudoers.d/decklab-rescue', 'decklab ALL=(root) NOPASSWD: /usr/libexec/decklab/rescue.sh\n', 0o440)
        publish_docs(stage / 'usr/share/doc/decklab', 'linux')
        write('usr/lib/decklab/installation.json', json.dumps({
            'profile': ('station' if separate_desktop else 'complete') if complete else 'core',
            'version': version, 'titanx_worker': bool(titanx_tools and not titanx_as_addon),
            'web_runtime_mcp': True,
            'terminal_engine': 'go' if worker_manifest is not None else 'node',
            **({'terminal_audit_default': 'per-board-fresh'} if complete else {}),
            **({'registry_owner_default': 'go'} if complete and PACKAGE_STATION_REGISTRY else {}),
            'titanx_delivery': ('separate' if titanx_as_addon else 'embedded' if titanx_tools
                                else 'retained' if retains_titanx else 'none'),
            'flash_executor': '/usr/libexec/decklab/decklab-flash' if flash_executor else '',
            'ram_loaders': '/usr/lib/decklab/flash-loaders/manifest.json' if flash_loaders else ''}, indent=2) + '\n')
        if flash_loaders is not None:
            publish_flash_loaders(flash_loaders, stage / 'usr/lib/decklab/flash-loaders')
        if executor_metadata is not None:
            put('packaging/70-decklab-fastboot.rules', 'lib/udev/rules.d/70-decklab-fastboot.rules')
            target = stage / executor_metadata['installed_path'].lstrip('/')
            target.parent.mkdir(parents=True, exist_ok=True)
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
                   .replace('@TITANX_RETENTION_SOURCE@', (ROOT / 'decklab_core/titanx_linux.py').read_text().rstrip()
                            if retains_titanx else ''))
        write('DEBIAN/preinst', preinst, 0o755)
        for name in ('postinst', 'prerm', 'postrm'):
            put('packaging/' + name, 'DEBIAN/' + name, 0o755)
        conffiles = '/etc/decklab/decklab.env\n/etc/sudoers.d/decklab-rescue\n'
        if visual_cases is not None:
            conffiles += '/etc/decklab/visual-cases.json\n'
        write('DEBIAN/conffiles', conffiles)
        flash_dependency = ''
        if executor_metadata is not None:
            flash_dependency = ', libusb-1.0-0, udev, e2fsprogs, device-tree-compiler, initramfs-tools-core, zstd, xz-utils, bzip2'
            if lz4 is None:
                flash_dependency += ', lz4'
        embeds_titanx = bool(titanx_tools and not titanx_as_addon)
        if embeds_titanx and not bundled_tools:
            flash_dependency += ', adb'
        desktop_dependency = ', libstdc++6, libgcc-s1' if desktop_runtime.is_dir() and not separate_desktop else ''
        visual_dependency = ', libssl3 | libssl3t64' if visual_runner_receipt else ''
        recommends = '' if bundled_tools or embeds_titanx else 'Recommends: adb\n'
        conflicts = 'seriald, decklab' if separate_desktop else 'seriald, decklab-station, decklab-desktop, decklab-titanx'
        replaces = 'seriald' if separate_desktop else conflicts
        provides = 'Provides: decklab-station-%s (= %s)\n' % (edition, version) if separate_desktop else ''
        terminal_dependency = 'nodejs (>= 12), ' if worker_manifest is None else ''
        write('DEBIAN/control', (
            f'Package: {package_name}\nVersion: {version}\nSection: admin\nPriority: optional\n'
            f'Installed-Size: {installed_kib(stage)}\n'
            f'Architecture: {architecture}\nDeckLab-Edition: {edition}\n{provides}Conflicts: {conflicts}\n'
            f'Replaces: {replaces}\nMaintainer: DeckLab contributors <root@localhost>\n'
            f'Depends: libc6 (>= 2.35), python3 (>= 3.10), python3-cryptography, {terminal_dependency}'
            f'openssh-client, sshpass, sudo, adduser, init-system-helpers{flash_dependency}{desktop_dependency}{visual_dependency}\n'
            f'{recommends}Description: Persistent serial board registry and shared agent console\n'
            ' Serial capture, web terminals, agent operation history and Streamable HTTP MCP.\n'
        ))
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
    for operation in ('postinst', 'prerm'):
        target = control / operation
        shutil.copyfile(ROOT / 'packaging' / ('titanx-' + operation), target)
        target.chmod(0o755)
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
    parser.add_argument('--flash-executor', type=Path,
                        help='optional local decklab-flash ELF to include for private testing')
    parser.add_argument('--flash-notices', type=Path,
                        help='license/build notices accompanying the optional local executor')
    parser.add_argument('--flash-loaders', type=Path, help='prebuilt RAM-only FSBL/U-Boot bundle')
    parser.add_argument('--legacy-components', type=Path, help='compatibility data for existing organization inputs')
    parser.add_argument('--visual-cases', type=Path, help='registered graphical case catalogue')
    parser.add_argument('--visual-fixtures', type=Path, help='directory of four pinned graphical test samples')
    parser.add_argument('--nexus-update-base', help='raw repository directory for private installer updates')
    parser.add_argument('--nexus-update-ca', type=Path, help='PEM CA for the packaged private Nexus update directory')
    parser.add_argument('--fleet-center-url', help='default resource center origin for an internal station')
    parser.add_argument('--fleet-center-ca', type=Path, help='additional PEM CA for that HTTPS center only')
    parser.add_argument('--station-defaults', type=Path, help='organization model and image URLs for an internal release')
    parser.add_argument('--fastboot-examples', type=Path, help='reviewed RAM diagnostics catalogue for the internal release')
    args = parser.parse_args()
    if args.core_only and any((args.components_manifest, args.flash_executor, args.flash_notices, args.flash_loaders)):
        parser.error('--core-only cannot be combined with flashing components')
    print(build(args.output, args.version, runtime=args.runtime, flash_executor=args.flash_executor,
                flash_notices=args.flash_notices, flash_loaders=args.flash_loaders,
                complete=not args.core_only, components_manifest=args.components_manifest, local_fast=args.local_fast,
                titanx_tools=args.titanx_tools, bundle_platform_tools=not args.core_only,
                visual_cases=args.visual_cases, visual_fixtures=args.visual_fixtures,
                nexus_update_base=args.nexus_update_base, nexus_update_ca=args.nexus_update_ca,
                separate_desktop=args.separate_desktop, fleet_center_url=args.fleet_center_url,
                fleet_center_ca=args.fleet_center_ca, legacy_components=args.legacy_components,
                terminal_worker=args.terminal_worker, station_defaults=args.station_defaults,
                visual_runner=args.visual_runner, compile_visual_runner=not args.core_only,
                fastboot_examples=args.fastboot_examples))
