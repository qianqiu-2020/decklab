"""Verify downloaded draft packages, with an optional native flash capability check."""
import argparse
import hashlib
import json
from pathlib import Path, PurePosixPath
import re
import subprocess
import sys
import tarfile
import tempfile
import zipfile

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT))
from decklab_core.hermes_component import MAX_ARCHIVE as MAX_HERMES_ARCHIVE, image_archive_id, image_inputs
from decklab_core.legacy_components import FILENAME as LEGACY_COMPONENTS_FILE, read_legacy_components
from decklab_core.fleet_defaults import CONFIG_FILE as FLEET_CENTER_FILE, deployment_center
from decklab_core.station_defaults import FILENAME as STATION_DEFAULTS_FILE, check_packaged_defaults
from decklab_core.fastboot_examples import FILENAME as FASTBOOT_EXAMPLES_FILE, load_examples
from decklab_core.updates import (GITHUB_INSTALLER_ALIASES, MAX_PACKAGE, component_name, package_name,
                                  packaged_update_channel, version_key)
from decklab_core.web_assets import (MAX_BYTES as MAX_WEB_BYTES, MAX_DESCRIPTOR, WEB_ENTRY, WEB_MCP_MODULES,
                                     archive_manifest, compatibility, installation_supports_web_mcp, release_binding,
                                     validate_manifest)
from tools.build_deb import TITANX_UNITS
from tools.build_third_party_notices import VENDOR, markdown_receipt, verify_installed_markdown
from tools.collect_linux_mcp_notices import verify as verify_linux_notices
from tools.install_components import executor_metadata, tree_inventory, verify_internal_flash_executor
from tools.package_flash_loaders import publish as inspect_loaders
from tools.build_linux_mcp import DESKTOP_RUNTIME, SOURCES, check_target_scripts
from tools.build_native_gateway import PACKAGE_STATION_REGISTRY, verify_gateway
from tools.build_terminal_worker import (check_windows_worker_source, check_worker_provenance,
                                         terminal_source_digests, verify_worker)
from tools.package_desktop_runtime import MANIFEST as DESKTOP_MANIFEST, validate as inspect_desktop_runtime
from tools.build_go_fleet_center import archive_name as center_archive_name, build as build_center
from tools.frontend_assets import prepare_frontend
from tools.native_web_assets import LAST_PYTHON, MAX_NATIVE, inspect_native, supports_native
from tools.build_modbus_driver import ESPHOME, MODBUS, PLATFORMS as DRIVER_PLATFORMS, archive_name as driver_archive
from tools.build_modbus_driver import verify_archive as verify_driver_archive
from decklab_core.version import __version__

WINDOWS_DESKTOP_SDK = 'desktop_runtime_manifest_sha256'


def frontend_component_files():
    prepare_frontend(ROOT)
    return (
        'index.html', 'static/app.css',
        *(path.relative_to(ROOT).as_posix() for path in sorted((ROOT / 'static').glob('*.js'))),
        'vendor/preact/preact.umd.js', 'vendor/preact/LICENSE', 'vendor/preact/source.json',
    )


def verify_frontend_components(resources):
    """Compare every application script, including on-demand components, against this release."""
    expected = frontend_component_files()
    installed_scripts = {path.relative_to(resources).as_posix() for path in (resources / 'static').glob('*.js')}
    shipped_scripts = {name for name in expected if name.startswith('static/') and name.endswith('.js')}
    if extra_scripts := installed_scripts - shipped_scripts:
        raise ValueError('Unexpected installed frontend scripts: ' + ', '.join(sorted(extra_scripts)))
    for name in expected:
        path = resources / name
        if not path.is_file() or path.is_symlink() or path.read_bytes() != (ROOT / name).read_bytes():
            raise ValueError('Installed frontend resource differs from the release checkout: ' + name)


def inspect_complete_install(root, platform, profile='complete'):
    root = Path(root)
    windows = platform == 'windows-amd64'
    code = root if windows else root / 'usr/lib/decklab'
    info = json.loads((code / 'installation.json').read_text())
    if info.get('profile') != profile:
        raise ValueError('release requires the selected complete standalone installation profile')
    executor = root / ('_internal/decklab-flash.exe' if windows else 'usr/libexec/decklab/decklab-flash')
    actual = executor_metadata(executor, platform)
    pinned = info if windows else json.loads((root / 'usr/share/doc/decklab/flash-executor.json').read_text())
    if any(actual[key] != pinned.get(key) for key in ('sha256', 'size')):
        raise ValueError('installed flash executor checksum mismatch')
    loaders = root / ('_internal/flash-loaders' if windows else 'usr/lib/decklab/flash-loaders')
    with tempfile.TemporaryDirectory() as temporary:
        inspect_loaders(loaders, temporary)
    notices = root / ('flash-third-party' if windows else 'usr/share/doc/decklab/flash-third-party')
    tree_inventory(notices)
    if windows:
        driver = root / 'usb-driver'
        if tree_inventory(driver) != info.get('driver_files'):
            raise ValueError('installed USB driver inventory mismatch')
        for name in ('spacemit_usb.inf', 'WinUSB/spacemit_amd64.cat', 'driverinstall.exe'):
            if not (driver / name).is_file(): raise ValueError('installed USB driver is incomplete')
    return info


def checksums(directory, manifest, expected, source_prefix=''):
    rows = {}
    for line in (directory / manifest).read_text(encoding='utf-8').splitlines():
        match = re.fullmatch(r'([0-9a-fA-F]{64}) [ *]([^\\:]+)', line)
        name = match[2].removeprefix(source_prefix) if match else ''
        if not match or '/' in name or name in rows or name in ('.', '..'):
            raise ValueError('invalid or duplicate checksum entry in ' + manifest)
        rows[name] = match[1].lower()
    if set(rows) != set(expected):
        raise ValueError('release checksum file set mismatch: ' + manifest)
    for name, digest in rows.items():
        with (directory / name).open('rb') as artifact:
            if fingerprint(artifact)['sha256'] != digest:
                raise ValueError('release checksum mismatch: ' + name)
    return rows


def inspect_linux_runtime(runtime, architecture):
    """Independently check the complete embedded runtime without executing it."""
    manifest_path = runtime / 'runtime-manifest.json'
    if runtime.is_symlink() or manifest_path.is_symlink():
        raise ValueError('Debian desktop runtime and manifest must not be symbolic links')
    manifest = json.loads(manifest_path.read_text(encoding='utf-8'))
    if manifest.get('schema') == 3:
        from tools.build_desktop_worker import verify
        return verify(runtime, 'linux-' + architecture)
    if (manifest.get('schema') != 2 or manifest.get('architecture') != architecture
            or manifest.get('role') != 'desktop-worker'
            or not str(manifest.get('python_version', '')).startswith('3.12.')
            or manifest.get('executable') != 'decklab-mcp-worker'
            or manifest.get('notices') != 'third-party/inventory.json'):
        raise ValueError('Debian desktop runtime metadata mismatch')
    platform = manifest.get('build_platform', {})
    if ((platform.get('os'), platform.get('version'), platform.get('glibc')) != ('ubuntu', '22.04', '2.35')
            or platform.get('machine') != {'amd64': 'x86_64', 'arm64': 'aarch64'}[architecture]):
        raise ValueError('Debian desktop runtime requires the Ubuntu 22.04 build baseline')
    if manifest.get('requirements_sha256') != hashlib.sha256(
            (ROOT / 'packaging/linux-mcp-requirements.lock').read_bytes()).hexdigest():
        raise ValueError('Debian desktop runtime requirements differ from the reviewed hash lock')
    if manifest.get('source_files') != {name: hashlib.sha256((ROOT / name).read_bytes()).hexdigest()
                                      for name in SOURCES}:
        raise ValueError('Debian desktop runtime adapter differs from the checked-out release')
    files = manifest.get('files')
    if not isinstance(files, dict) or not files:
        raise ValueError('Debian desktop runtime file manifest missing')
    actual = set()
    for path in runtime.rglob('*'):
        if path.is_symlink():
            raise ValueError('Debian desktop runtime contains a symbolic link')
        if path.is_file() and path != manifest_path:
            actual.add(path.relative_to(runtime).as_posix())
    if actual != set(files):
        raise ValueError('Debian desktop runtime file set mismatch')
    check_target_scripts(runtime)
    for name, row in files.items():
        relative = PurePosixPath(name)
        if (relative.is_absolute() or '..' in relative.parts or '\\' in name
                or not relative.parts or relative.as_posix() != name):
            raise ValueError('unsafe Debian desktop runtime manifest path')
        payload = (runtime / name).read_bytes()
        if (not isinstance(row, dict) or row.get('size') != len(payload)
                or row.get('sha256') != hashlib.sha256(payload).hexdigest()):
            raise ValueError('Debian desktop runtime checksum mismatch: ' + name)
    executable = runtime / 'decklab-mcp-worker'
    header = executable.read_bytes()[:20]
    if (len(header) != 20 or header[:5] != b'\x7fELF\x02' or header[5] != 1
            or int.from_bytes(header[18:20], 'little') != {'amd64': 62, 'arm64': 183}[architecture]
            or not executable.stat().st_mode & 0o111):
        raise ValueError('Debian desktop runtime executable architecture mismatch')
    for name in files:
        header = (runtime / name).read_bytes()[:20]
        if header[:4] == b'\x7fELF' and (len(header) != 20 or header[4:6] != b'\x02\x01'
                or int.from_bytes(header[18:20], 'little') != {'amd64': 62, 'arm64': 183}[architecture]):
            raise ValueError('Debian desktop native library architecture mismatch: ' + name)
    inventory = verify_linux_notices(runtime / 'third-party', bundle=runtime)
    distributions = inventory.get('distributions', [])
    names = {row.get('name', '').lower().replace('_', '-') for row in distributions}
    if not {'vncdotool', 'aardwolf', 'pillow'}.issubset(names) or names.intersection(
            {'mcp', 'mcp-types', 'pydantic', 'pydantic-core', 'uvicorn', 'starlette'}):
        raise ValueError('Debian desktop component license inventory does not match its role')
    if not inventory.get('native_providers'):
        raise ValueError('Debian desktop native dependency notices missing')
    return manifest


def inspect_platform_tools(tools):
    for name, option in (('adb', 'version'), ('fastboot', '--version')):
        subprocess.run([str(tools / name), option], check=True, capture_output=True, timeout=10)
    if not (tools / 'NOTICE.txt').stat().st_size:
        raise ValueError('Bundled USB tool notices are missing')


def inspect_edition(resources):
    channel = packaged_update_channel(resources)
    if channel:
        deployment_center(resources, environ={})
        read_legacy_components(resources)
        check_packaged_defaults(resources)
        load_examples(resources)
        if channel['nexus_ca'] != (resources / 'update-nexus-ca.pem').is_file():
            raise ValueError('Nexus trust configuration differs from the installed files')
        return 'internal'
    private_files = [resources / LEGACY_COMPONENTS_FILE, resources / FLEET_CENTER_FILE,
                     resources / STATION_DEFAULTS_FILE, resources / FASTBOOT_EXAMPLES_FILE, resources / 'station-docker-installer.txt']
    private_files.extend((resources / 'visual-cases.json', resources / 'visual-fixtures'))
    if resources.name == '_internal':
        private_files.extend((resources.parent / 'lan-firewall.json', resources.parent / 'titanx'))
    elif resources.parent.name == 'lib' and resources.parent.parent.name == 'usr':
        private_files.extend((resources.parent.parent / 'libexec/decklab/titanx',
                              resources.parents[2] / 'etc/decklab/visual-cases.json',
                              resources.parents[2] / 'etc/decklab/visual-fixtures'))
    if any(path.exists() or path.is_symlink() for path in private_files):
        raise ValueError('Private station configuration or tools found in a community package')
    return 'community'


def native_resources():
    from tools.native_station_assets import SCRIPTS, client_download
    from tools.contract_snapshot import SNAPSHOT
    return {'mcp-catalog.json': json.loads(SNAPSHOT.read_bytes())['catalog_sha256'],
            'client-downloads.json': hashlib.sha256(client_download(ROOT)).hexdigest(),
            **{name: hashlib.sha256((ROOT / name).read_bytes().replace(b'\r\n', b'\n')).hexdigest()
               for name in SCRIPTS}}


def check_native_windows(report):
    from tools.build_desktop_worker import FIELDS, NOTICES, binary_name, sources
    from tools.check_native_install import _require_clean, upgraded_windows
    from tools.package_desktop_runtime import RESOURCE_PATH, WRAPPERS

    _require_clean(report.get('python_inventory'), report['bundle_files'], 'Windows')
    if 'running_upgrade' in report:
        upgraded_windows(report)
    platform = 'windows-amd64'
    name = binary_name(platform)
    worker = report.get('desktop_worker')
    files = worker.get('files') if isinstance(worker, dict) else None
    if (not isinstance(files, dict) or set(worker) != FIELDS or worker.get('schema') != 3
            or worker.get('platform') != platform or worker.get('architecture') != 'amd64'
            or worker.get('role') != 'desktop-worker' or worker.get('executable') != name
            or worker.get('source_files') != sources() or not isinstance(files.get(name), dict)
            or not isinstance(files.get(RESOURCE_PATH + '/' + DESKTOP_MANIFEST), dict)
            or files[RESOURCE_PATH + '/' + DESKTOP_MANIFEST].get('sha256') != report.get(WINDOWS_DESKTOP_SDK)
            or not all(isinstance(row, dict) and re.fullmatch('[0-9a-f]{64}', str(row.get('sha256')))
                       and type(row.get('size')) is int and row['size'] > 0 for row in files.values())):
        raise ValueError('Missing verified native Windows desktop worker')
    if (RESOURCE_PATH + '/' + WRAPPERS[platform] not in files
            or any(files.get('third-party/Go-' + label, {}).get('sha256') != expected
                   for label, expected in NOTICES.items())):
        raise ValueError('Missing Windows desktop library or worker notices')
    if (report.get('platform') != platform or report.get('process_model') != 'split'
            or report.get('terminal_engine') != 'go' or report.get('web_runtime') != 'go-v1'
            or report.get('native_gateway_station_registry') is not True
            or report.get('station_resources') != native_resources()
            or not re.fullmatch('[0-9a-f]{64}', str(report.get('web_host_sha256')))
            or report.get('hermes_image') != image_inputs(ROOT)[0]):
        raise ValueError('Windows installed native station inputs differ from the reviewed build')


def check_windows_receipt(path, version, digest, edition, *, terminal_sources=None, windows_terminal_manifest=None,
                          station_registry=False, require_visual_runner=False, visual_sources=None):
    report = json.loads(Path(path).read_text(encoding='utf-8'))
    if (not isinstance(report, dict) or report.get('schema') != 1 or report.get('version') != version
            or report.get('sha256') != digest or report.get('edition') != edition
            or type(report.get('bundle_files')) is not int or report['bundle_files'] <= 0):
        raise ValueError('Windows installed-file verification does not match the exact installer and edition')
    if version_key(version) > LAST_PYTHON or report.get('web_runtime') == 'go-v1':
        check_native_windows(report)
        station_registry = True
    elif type(report.get('distribution_notice_sets')) is not int or report['distribution_notice_sets'] <= 0:
        raise ValueError('Windows installed-file verification does not match the exact installer and edition')
    if station_registry and (report.get('native_gateway_station_registry') is not True
                             or not re.fullmatch(r'[0-9a-f]{64}', str(report.get('native_gateway_sources_sha256')))):
        raise ValueError('Windows installed-file verification lacks the Go station registry build')
    if require_visual_runner or visual_sources is not None:
        from tools.build_visual_runner import source_digests as visual_source_digests

        expected = visual_source_digests() if visual_sources is None else visual_sources
        runner = report.get('visual_runner')
        if (not isinstance(runner, dict) or runner.get('engine') != 'praisonai-rust'
                or not re.fullmatch(r'[0-9a-f]{64}', str(runner.get('sha256')))
                or type(runner.get('bytes')) is not int or runner['bytes'] <= 0
                or runner.get('simulated_case_passed') is not True
                or runner.get('sources') != expected):
            raise ValueError('Windows installed-file verification lacks the matching PraisonAI runner build')
    if version_key(version) >= (1, 19, 111):
        if any(report.get(key) != expected for key, expected in markdown_receipt(VENDOR).items()):
            raise ValueError('Windows installed-file verification lacks matching Markdown browser bundle and notices')
    if WINDOWS_DESKTOP_SDK in report:
        manifest = report[WINDOWS_DESKTOP_SDK]
        if not isinstance(manifest, str) or not re.fullmatch(r'[0-9a-f]{64}', manifest):
            raise ValueError('Windows installed-file verification has an invalid desktop SDK digest')
    if terminal_sources is not None:
        if report.get('terminal_engine') != 'go':
            raise ValueError('Windows release requires an installed Go terminal worker')
        if report.get('platform') != 'windows-amd64' or report.get('profile') not in ('complete', 'station'):
            raise ValueError('Windows Go terminal receipt must identify the installed platform and profile')
    if report.get('terminal_engine') == 'go':
        from tools.build_terminal_worker import NOTICES, XTERM_GO_REVISION, worker_name

        worker = report.get('terminal_worker')
        files = worker.get('files') if isinstance(worker, dict) else None
        if (not isinstance(files, dict) or worker.get('directory') != '_internal/terminal-worker'
                or worker.get('xterm_go_revision') != XTERM_GO_REVISION
                or set(files) != NOTICES | {worker_name('windows-amd64')}
                or not all(isinstance(value, str) and re.fullmatch(r'[0-9a-f]{64}', value)
                           for value in (*files.values(), worker.get('manifest_sha256')))):
            raise ValueError('Windows installed-file verification lacks the native terminal worker inventory')
        if terminal_sources is not None:
            check_windows_worker_source(worker, terminal_sources, windows_terminal_manifest)
    elif report.get('terminal_engine', 'node') != 'node' or 'terminal_worker' in report:
        raise ValueError('Windows installed-file verification has an inconsistent terminal engine')
    return report


def inspect_debian_metadata(path, name, version, edition):
    fields = subprocess.run(['dpkg-deb', '--field', str(path), 'Package', 'Version', 'Architecture',
                             'DeckLab-Edition'], check=True, capture_output=True, text=True).stdout
    expected = {'Package': name, 'Version': version, 'Architecture': 'amd64', 'DeckLab-Edition': edition}
    if dict(line.split(': ', 1) for line in fields.splitlines()) != expected:
        raise ValueError('Debian package metadata mismatch: ' + str(path))


def inspect_station_dependency(addon, version, edition):
    dependencies = subprocess.check_output(['dpkg-deb', '--field', str(addon), 'Depends'], text=True)
    required = {f'decklab-station (= {version})', f'decklab-station-{edition} (= {version})'}
    if not required.issubset(dependency.strip() for dependency in dependencies.split(',')):
        raise ValueError('Component must depend on its matching station and release channel')


def inspect_linux_titanx(addon, version, edition):
    if edition != 'internal':
        raise ValueError('TitanX component requires an internal station')
    inspect_debian_metadata(addon, 'decklab-titanx', version, edition)
    inspect_station_dependency(addon, version, edition)
    with tempfile.TemporaryDirectory(prefix='decklab-titanx-inspection-') as temporary:
        root = Path(temporary)
        subprocess.run(['dpkg-deb', '--extract', str(addon), str(root)], check=True)
        directory = root / 'usr/libexec/decklab/titanx'
        manifest = json.loads((root / 'usr/share/doc/decklab/titanx-components.json').read_text())
        if (not isinstance(manifest, dict) or set(manifest) != {'edge', 'case-cli'}
                or {path.name for path in directory.iterdir()} != set(manifest)):
            raise ValueError('TitanX addon must contain exactly Edge and case-cli')
        for name, digest in manifest.items():
            worker = directory / name
            if executor_metadata(worker, 'linux-amd64')['sha256'] != digest or worker.stat().st_mode & 0o111 != 0o111:
                raise ValueError('TitanX component executable does not match its manifest: ' + name)
        unit_root = root / 'lib/systemd/system'
        units = {unit_root / name for name in TITANX_UNITS}
        if any(not unit.is_file() or unit.is_symlink() for unit in units):
            raise ValueError('TitanX addon lacks a required station unit')
        link = root / 'lib/systemd/system/decklab.service.wants/decklab-titanx.service'
        if not link.is_symlink() or link.readlink() != Path('../decklab-titanx.service'):
            raise ValueError('TitanX addon lacks its station service link')
        expected = units | {link, *(directory / name for name in manifest),
                            root / 'usr/share/doc/decklab/titanx-components.json'}
        observed = {path for path in root.rglob('*') if path.is_file() or path.is_symlink()}
        if observed != expected:
            raise ValueError('TitanX addon contains files outside its runtime and units')


def check_linux_go_payload(root, packages):
    for package in packages:
        for field in ('Depends', 'Pre-Depends'):
            dependencies = subprocess.check_output(['dpkg-deb', '--field', str(package), field], text=True)
            if re.search(r'(?:^|[,|])\s*nodejs(?=[:\s,(|]|$)', dependencies):
                raise ValueError('Go terminal package depends on Node.js: ' + str(package))
    for path in root.rglob('*'):
        if path.is_dir() and not path.is_symlink():
            continue
        if (path.name.lower() in ('node', 'nodejs', 'node.exe', 'nodejs.exe', 'libnode.dll')
                or re.fullmatch(r'libnode\.so(?:\.[0-9]+)*', path.name)
                or path.parent.name == 'decklab_core' and path.name in ('terminal_worker.js', 'terminal_snapshot.js')):
            raise ValueError('Node terminal runtime in Go package: ' + str(path.relative_to(root)))


def debian_feature_version(version):
    # Local builds include a source revision. Keep the full string for dpkg
    # metadata and dependency comparisons, including the paired desktop addon.
    return version_key(re.sub(r'\+local\.g[0-9a-f]{8,40}\Z', '', version))


def inspect_linux_packages(package, version, edition, addon=None, *, collect_sources=False, native_sources=None,
                           terminal_sources=None, terminal_manifests=None, station_registry=PACKAGE_STATION_REGISTRY,
                           hermes_inputs=None, web_compatibility=None, verify_flash_executor=False,
                           require_visual_runner=False, visual_sources=None):
    profile = 'station' if addon else 'complete'
    inspect_debian_metadata(package, 'decklab-station' if addon else 'decklab', version, edition)
    with tempfile.TemporaryDirectory(prefix='decklab-debian-inspection-') as temporary:
        root = Path(temporary)
        subprocess.run(['dpkg-deb', '--extract', str(package), str(root)], check=True)
        installation = inspect_complete_install(root, 'linux-amd64', profile=profile)
        code = root / 'usr/lib/decklab'
        native = installation.get('web_runtime') == 'go-v1'
        if native:
            from tools.check_native_install import inventory, _require_clean
            from tools.native_station_assets import resource_digests
            if (installation.get('registry_owner_default') != 'go' or installation.get('terminal_engine') != 'go'
                    or installation.get('web_runtime_mcp') is not True or installation.get('version') != version
                    or installation.get('hermes_image') != image_inputs(ROOT)[0]
                    or resource_digests(code) != native_resources()
                    or (code / 'mcp-runtime').exists() or (code / 'mcp-runtime').is_symlink()):
                raise ValueError('Debian native station resources or engine do not match this build')
            station_registry = True
        desktop_dir = 'desktop-worker' if native else 'mcp-runtime'
        if require_visual_runner or visual_sources is not None:
            from tools.build_visual_runner import verify as verify_visual_runner

            verify_visual_runner(code, 'linux-amd64', expected_sources=visual_sources)
        if verify_flash_executor:
            verify_internal_flash_executor(root / 'usr/libexec/decklab/decklab-flash', 'linux-amd64', code)
        if web_compatibility is not None:
            web_compatibility.update(compatibility(code))
        if native and hermes_inputs is not None:
            if hermes_inputs != image_inputs(ROOT)[1]:
                raise ValueError('Hermes image sources differ from the reviewed native image reference')
        elif hermes_inputs is not None:
            worker_inputs = {'Dockerfile': code / 'packaging/device-agent.Dockerfile',
                             'tools/device_agent_worker.py': code / 'tools/device_agent_worker.py'}
            for name, worker_file in worker_inputs.items():
                if worker_file.is_symlink() or not worker_file.is_file() or worker_file.read_bytes() != hermes_inputs[name]:
                    raise ValueError('Installed Hermes worker differs from the offline image: ' + name)
        terminal_engine = installation.get('terminal_engine')
        terminal_worker = code / 'terminal-worker'
        if terminal_sources is not None:
            if terminal_engine != 'go':
                raise ValueError('Debian release requires an installed Go terminal worker')
            manifest = verify_worker(terminal_worker, 'linux-amd64', require_current_source=False)
            check_worker_provenance(manifest, 'linux-amd64', terminal_sources)
        elif terminal_engine is not None or terminal_worker.exists() or terminal_worker.is_symlink():
            depends = subprocess.check_output(['dpkg-deb', '--field', str(package), 'Depends'], text=True)
            depends_on_node = bool(re.search(r'\bnodejs\b', depends))
            if terminal_engine == 'go' and not depends_on_node:
                verify_worker(terminal_worker, 'linux-amd64', require_current_source=False)
            elif (terminal_engine != 'node' or not depends_on_node or
                    terminal_worker.exists() or terminal_worker.is_symlink()):
                raise ValueError('Debian terminal worker differs from the installation profile')
        if inspect_edition(code) != edition:
            raise ValueError('Expected a matching edition in the Debian package')
        features = debian_feature_version(version)
        if not native and features > LAST_PYTHON:
            raise ValueError('A new station must ship a native runtime')
        if features >= (1, 19, 111):
            verify_installed_markdown(code)
        if features > (1, 19, 113) or (code / 'vendor/preact').exists():
            verify_frontend_components(code)
        delivery = installation.get('titanx_delivery')
        if delivery is not None:
            worker = root / 'usr/libexec/decklab/titanx'
            system = root / 'lib/systemd/system'
            units = [(system / name).is_file() for name in TITANX_UNITS]
            link = system / 'decklab.service.wants/decklab-titanx.service'
            bundled_units = delivery in ('embedded', 'retained')
            if (delivery not in ('none', 'embedded', 'separate', 'retained')
                    or (delivery == 'embedded') != worker.exists()
                    or any(present != bundled_units for present in units)
                    or bundled_units != link.is_symlink()
                    or bundled_units and link.readlink() != Path('../decklab-titanx.service')
                    or (root / 'var/lib/decklab-titanx-runtime').exists()
                    or (delivery == 'embedded') != installation.get('titanx_worker')
                    or (delivery == 'separate' and (edition != 'internal' or profile != 'station'))
                    or (bundled_units and (edition != 'internal' or profile != 'complete'))):
                raise ValueError('Debian TitanX payload differs from its delivery profile')
        if addon:
            inspect_debian_metadata(addon, 'decklab-desktop', version, edition)
            inspect_station_dependency(addon, version, edition)
            if (code / desktop_dir).exists():
                raise ValueError('Station already contains the separate desktop runtime')
            desktop_root = root / 'addon'
            subprocess.run(['dpkg-deb', '--extract', str(addon), str(desktop_root)], check=True)
            desktop_runtime = desktop_root / 'usr/lib/decklab' / desktop_dir
            for path in desktop_root.rglob('*'):
                if path.is_file() and not path.is_relative_to(desktop_runtime):
                    raise ValueError('Desktop component contains files outside the desktop runtime')
            desktop_runtime.rename(code / desktop_dir)
        if native:
            for index, deb in enumerate([package, addon] if addon else [package]):
                with tempfile.TemporaryDirectory(prefix='decklab-verify-control-') as folder:
                    control = Path(folder)
                    subprocess.run(['dpkg-deb', '--control', str(deb), str(control)], check=True)
                    _require_clean(inventory(root if index == 0 else code / desktop_dir, control=control), 1, 'Linux')
        if terminal_sources is not None or native:
            check_linux_go_payload(root, (package, addon) if addon else (package,))
        inspect_platform_tools(code / 'platform-tools')
        gateway = verify_gateway(code / 'decklab-mcp-gateway', 'linux-amd64', root / 'usr/share/doc/decklab/mcp-gateway',
                                 station_registry=station_registry)
        if native_sources is not None:
            native_sources[profile] = (gateway.get('source') or {}).get('sha256')
        inspect_desktop_runtime(code / desktop_dir / DESKTOP_RUNTIME, 'linux-amd64')
        runtime = inspect_linux_runtime(code / desktop_dir, 'amd64')
        if native and runtime['schema'] != 3:
            raise ValueError('Native Debian worker manifest is missing')
        if runtime['schema'] == 2:
            check_target_scripts(code / 'mcp-runtime', code / 'decklab_core')
        for name, digest in runtime['source_files'].items():
            if name.startswith('decklab_core/') and hashlib.sha256((code / name).read_bytes()).hexdigest() != digest:
                raise ValueError('Debian desktop module differs from frozen runtime: ' + name)
        if terminal_sources is not None and terminal_manifests is not None:
            terminal_manifests[profile] = manifest
        if collect_sources:
            return shipped_station_sources(code)
        return installation


def shipped_station_sources(code):
    """Fingerprint distributed application and browser files, excluding installation configuration."""
    paths = [p for p in code.iterdir() if p.suffix in ('.py', '.html', '.js')
             or p.name in ('mcp-catalog.json', 'client-downloads.json')]
    for directory in ('decklab_core', 'decklab_fleet', 'static', 'vendor'):
        paths.extend((code / directory).rglob('*'))
    sources = {}
    for path in paths:
        if path.is_symlink():
            raise ValueError('Unexpected symbolic link in packaged application: ' + str(path.relative_to(code)))
        if path.is_file():
            with path.open('rb') as stream:
                sources[path.relative_to(code).as_posix()] = fingerprint(stream)['sha256']
    return sources


def source_digest(sources):
    result = hashlib.sha256()
    for name, digest in sorted(sources.items()):
        result.update(name.encode('utf-8') + b'\0' + bytes.fromhex(digest))
    return result.hexdigest()


def browser_source_files(sources):
    """Use the same browser asset names on Linux and Windows."""
    browser = {name: digest for name, digest in sources.items()
               if name == 'index.html' or name.startswith('static/')
               or (name.startswith('vendor/') and not name.startswith('vendor/python/'))}
    if 'index.html' not in browser or not any(name.startswith('static/') for name in browser):
        raise ValueError('Incomplete packaged browser resources')
    return browser


def browser_source_digest(sources):
    return source_digest(browser_source_files(sources))


def fingerprint(stream):
    digest = hashlib.sha256()
    size = 0
    while block := stream.read(1024 * 1024):
        digest.update(block)
        size += len(block)
    return {'sha256': digest.hexdigest(), 'size': size}


def release_file(path):
    size = path.stat().st_size
    if not 0 < size <= MAX_PACKAGE:
        raise ValueError('Package size is outside update limits: ' + path.name)
    with path.open('rb') as stream:
        if path.suffix == '.exe' and stream.read(2) != b'MZ':
            raise ValueError('Windows installer is not an executable')
        stream.seek(0)
        return {'name': path.name, **fingerprint(stream)}


def inspect_hermes_archive(path, version, sha256):
    if version != __version__ or path.name != f'decklab-{version}-hermes-linux-amd64.tar.gz':
        raise ValueError('Hermes archive filename and checkout must match the release version')
    if path.is_symlink() or not path.is_file() or not 0 < path.stat().st_size <= MAX_HERMES_ARCHIVE:
        raise ValueError('Invalid Hermes archive file or size')
    image, _ = image_inputs()
    with path.open('rb') as source:
        file = fingerprint(source)
        if not sha256 or not re.fullmatch(r'[a-fA-F0-9]{64}', sha256) or file['sha256'] != sha256.lower():
            raise ValueError('Hermes archive differs from the published SHA-256')
        source.seek(0)
        image_id, architecture = image_archive_id(source, image)
    if architecture != 'amd64':
        raise ValueError('The shared Windows and Ubuntu Hermes archive must be linux/amd64')
    return {'name': path.name, **file, 'image': image, 'image_id': image_id, 'platform': 'linux/' + architecture}


STATION_RECEIPT = 'windows-station-install-verification.json'


def inspect_center(path, version):
    if version != __version__ or path.name != center_archive_name(version):
        raise ValueError('Center package filename and checkout must match the release version')
    item = release_file(path)
    with tempfile.TemporaryDirectory() as folder:
        rebuilt = Path(folder) / path.name
        build_center(rebuilt)
        if release_file(rebuilt) != item:
            raise ValueError('Center package differs from the reproducible build of this checkout')
    return item


def inspect_web_assets(path, version, edition, platform='linux', *, station=None, source_digests=None,
                       require_runtime=True, expected_mcp_runtime=None):
    from decklab_core.control_server import ControlHandler

    required = {'index.html'} | {route[1:] for route in ControlHandler.allowed_static}
    if station is not None and station['edition'] != edition:
        raise ValueError('Web component base station belongs to a different release channel')
    item = release_file(path)
    if item['size'] > MAX_NATIVE or path.is_symlink():
        raise ValueError('Web component is outside update limits')
    with zipfile.ZipFile(path) as bundle:
        native = any(name.startswith('web-runtime/') for name in bundle.namelist())
        if native:
            manifest = inspect_native(bundle, version, edition, platform, required, station, source_digests, ROOT)
        else:
            if item['size'] > MAX_WEB_BYTES:
                raise ValueError('Web component is outside update limits')
            manifest = archive_manifest(bundle, required)
            if not isinstance(manifest, dict) or manifest.get('version') != version:
                raise ValueError('Web component does not match the release version')
            base = {name: manifest.get(name) for name in ('station_version', 'collector_build_id', 'agent_build_id')}
            validate_manifest(manifest, required, station if station is not None else dict(base, edition=edition), platform)
            if station is not None and require_runtime and WEB_ENTRY not in manifest['files']:
                raise ValueError('The required independent Web component must carry Web service code')
            if WEB_ENTRY in manifest['files'] and version_key(version) > LAST_PYTHON:
                raise ValueError('A new Web component cannot carry a legacy Python runtime')
            if WEB_ENTRY in manifest['files'] and expected_mcp_runtime is not None:
                if (WEB_MCP_MODULES <= manifest['files'].keys()) != expected_mcp_runtime:
                    raise ValueError('Web component MCP tools do not match the installed predecessor capability')
            for name, digest in manifest['files'].items():
                with bundle.open(name) as payload:
                    archived = fingerprint(payload)
                if source_digests is None:
                    with (ROOT / name).open('rb') as reviewed:
                        expected = fingerprint(reviewed)['sha256']
                else:
                    expected = source_digests.get(name)
                if archived['sha256'] != expected or archived['sha256'] != digest:
                    raise ValueError('Web component asset differs from the reviewed source: ' + name)
    metadata = path.with_suffix('.json')
    if (station is not None or native) and (not metadata.is_file() or metadata.is_symlink()):
        raise ValueError('Missing compatibility metadata for the independent Web component')
    if metadata.is_file():
        expected = release_binding(version, manifest, item, runtime=native or WEB_ENTRY in manifest['files'], platform=platform)
        with metadata.open('rb') as source:
            data = source.read(MAX_DESCRIPTOR + 1)
        binding = json.loads(data) if len(data) <= MAX_DESCRIPTOR else None
        if (not isinstance(binding, dict) or type(binding.get('schema')) is not int
                or type(binding.get('runtime')) is not bool or binding != expected):
            raise ValueError('Web component metadata differs from the verified archive')
    return item


def inspect_web_update(path, version, edition, platform, installation, *, source_digests=None):
    station = compatibility(installation, platform)
    if version_key(version) <= version_key(station['station_version']):
        raise ValueError('An online Web component needs a version newer than its base station')
    if path.name != component_name(platform + '-web-assets', version):
        raise ValueError('Online Web component filename does not match its release')
    with zipfile.ZipFile(path) as bundle:
        if any(name.startswith('web-runtime/') for name in bundle.namelist()) and not supports_native(installation, station):
            raise ValueError('The predecessor does not support a native Web runtime')
    archive = inspect_web_assets(path, version, edition, platform, station=station,
                                 source_digests=source_digests, require_runtime=False,
                                 expected_mcp_runtime=installation_supports_web_mcp(installation))
    return {'base': station, 'archive': archive, 'metadata': release_file(path.with_suffix('.json'))}


def web_predecessor_installer_name(platform, profile, version):
    if profile == 'complete':
        return package_name(platform, version)
    return component_name(platform + '-station', version)


def make_web_predecessor_receipt(web, platform, edition, profile, installation, installer, expected_digest, commit):
    installation_data = json.loads((installation / 'installation.json').read_text(encoding='utf-8'))
    if not isinstance(installation_data, dict) or installation_data.get('profile') != profile:
        raise ValueError('Installed predecessor profile differs from the approved input')
    provenance = release_file(installer)
    if (provenance['name'] != web_predecessor_installer_name(platform, profile, web['base']['station_version'])
            or provenance['sha256'] != expected_digest):
        raise ValueError('Predecessor installer name or SHA-256 differs from the approved input')
    return {**web, 'schema': 1, 'platform': platform, 'edition': edition, 'profile': profile,
            'public_source_commit': commit, 'predecessor_installer': provenance}


def read_web_predecessors(paths, version, edition, commit):
    if paths and (not isinstance(commit, str) or not re.fullmatch('[a-f0-9]{40}', commit)):
        raise ValueError('Web predecessor receipts need the checked-out public source commit')
    receipts = {}
    for path in paths:
        with path.open('rb') as source:
            raw = source.read(MAX_DESCRIPTOR + 1)
        entry = json.loads(raw) if len(raw) <= MAX_DESCRIPTOR else None
        fields = {'schema', 'platform', 'edition', 'profile', 'public_source_commit', 'predecessor_installer',
                  'base', 'archive', 'metadata'}
        if (not isinstance(entry, dict) or entry.keys() != fields or type(entry['schema']) is not int
                or entry['schema'] != 1 or entry['edition'] != edition or entry['public_source_commit'] != commit
                or entry['platform'] not in ('linux', 'windows') or entry['profile'] not in ('station', 'complete')):
            raise ValueError('Invalid Web predecessor receipt or release source')
        platform, base = entry['platform'], entry['base']
        if (not isinstance(base, dict) or base.keys() != {'station_version', 'edition', 'collector_build_id', 'agent_build_id'}
                or base['edition'] != edition or version_key(base['station_version']) >= version_key(version)
                or not all(isinstance(base[role], str) and re.fullmatch('[a-f0-9]{64}', base[role])
                           for role in ('collector_build_id', 'agent_build_id'))
                or platform == 'windows' and base['collector_build_id'] != base['agent_build_id']):
            raise ValueError('Web predecessor receipt does not describe an earlier same-channel station')
        expected = {
            'predecessor_installer': (web_predecessor_installer_name(platform, entry['profile'], base['station_version']), MAX_PACKAGE),
            'archive': (component_name(platform + '-web-assets', version),
                        MAX_NATIVE if version_key(base['station_version']) > LAST_PYTHON else MAX_WEB_BYTES),
            'metadata': (component_name(platform + '-web-assets-metadata', version), MAX_DESCRIPTOR),
        }
        for role, (name, limit) in expected.items():
            item = entry[role]
            if (not isinstance(item, dict) or item.keys() != {'name', 'size', 'sha256'}
                    or item['name'] != name or type(item['size']) is not int or not 0 < item['size'] <= limit
                    or not isinstance(item['sha256'], str) or not re.fullmatch('[a-f0-9]{64}', item['sha256'])):
                raise ValueError('Invalid Web predecessor receipt artifact: ' + role)
        if platform in receipts:
            raise ValueError('Duplicate Web predecessor receipt: ' + platform)
        receipts[platform] = entry
    return receipts


def inspect_linux_web_assets(path, version, edition):
    return inspect_web_assets(path, version, edition)


def inspect_predecessor_web_pair(directory, version, edition, platform, predecessor, *, source_digests=None):
    kind = platform + '-web-assets'
    archive = Path(directory) / component_name(kind, version)
    metadata = archive.with_suffix('.json')
    verified = inspect_web_assets(archive, version, edition, platform, station=predecessor['base'],
                                  require_runtime=False, source_digests=source_digests)
    binding = release_file(metadata)
    if verified != predecessor['archive'] or binding != predecessor['metadata']:
        raise ValueError('Published Web pair differs from its verified predecessor receipt: ' + platform)
    return {kind: verified, kind + '-metadata': binding}


def inspect_complete_web_pair(directory, version, edition, platform, *, required=False, predecessor=None,
                              source_digests=None):
    archive = Path(directory) / component_name(platform + '-web-assets', version)
    metadata = archive.with_suffix('.json')
    if predecessor is None:
        if not required and not any(path.exists() or path.is_symlink() for path in (archive, metadata)):
            return {}
        raise ValueError('Web attachments alongside complete installers need a verified predecessor receipt: ' + platform)
    return inspect_predecessor_web_pair(directory, version, edition, platform, predecessor,
                                        source_digests=source_digests)


def check_windows_sdk(archive, station_manifest, complete_manifest, *, native=False):
    if complete_manifest is not None and complete_manifest != station_manifest:
        raise ValueError('Windows complete and station installs used different desktop SDK inputs')
    if station_manifest is None:
        return  # Historical installed receipts did not include an SDK digest.
    name = (DESKTOP_RUNTIME / DESKTOP_MANIFEST).as_posix()
    if native:
        from tools.windows_desktop_component import WORKER
        name = WORKER + '/' + name
    match = [entry for entry in archive.infolist() if entry.filename == name]
    if (len(match) != 1 or not 0 < match[0].file_size <= 512 * 1024
            or hashlib.sha256(archive.read(match[0])).hexdigest() != station_manifest):
        raise ValueError('Windows desktop component SDK differs from the installed receipt')


def inspect_components(version, edition, linux_dir=None, windows_dir=None, *, station_sources=None,
                       native_sources=None, windows_sdk_manifest=None, terminal_sources=None,
                       windows_terminal_manifest=None, terminal_manifests=None, windows_terminal_files=None,
                       station_registry=PACKAGE_STATION_REGISTRY, require_web_components=False, web_source_digests=None,
                       web_predecessors=None, verify_flash_executor=False, require_visual_runner=False,
                       visual_sources=None):
    components = {}
    for platform, directory in (('linux', linux_dir), ('windows', windows_dir)):
        if directory is None:
            continue
        station, desktop = (Path(directory) / component_name(platform + '-' + role, version)
                            for role in ('station', 'desktop'))
        if not station.is_file() or not desktop.is_file():
            raise ValueError('A station installer and matching desktop component are required for ' + platform)
        files = {platform + '-station': release_file(station), platform + '-desktop': release_file(desktop)}
        earlier = (web_predecessors or {}).get(platform)
        web_compatibility = {} if require_web_components and earlier is None else None
        if platform == 'linux':
            result = inspect_linux_packages(station, version, edition, desktop, collect_sources=station_sources is not None,
                                            native_sources=native_sources, terminal_sources=terminal_sources,
                                            terminal_manifests=terminal_manifests, station_registry=station_registry,
                                            web_compatibility=web_compatibility, verify_flash_executor=verify_flash_executor,
                                            require_visual_runner=require_visual_runner, visual_sources=visual_sources)
            if station_sources is not None:
                station_sources.update(result)
        else:
            report = check_windows_receipt(station.with_name(STATION_RECEIPT), version,
                                           files['windows-station']['sha256'], edition, terminal_sources=terminal_sources,
                                           windows_terminal_manifest=windows_terminal_manifest,
                                           station_registry=station_registry,
                                           require_visual_runner=require_visual_runner, visual_sources=visual_sources)
            if web_compatibility is not None:
                host_digest = report.get('web_host_sha256')
                if not isinstance(host_digest, str) or not re.fullmatch(r'[0-9a-f]{64}', host_digest):
                    raise ValueError('Windows station install receipt lacks the verified Web host digest')
                web_compatibility.update(station_version=version, edition=edition,
                                         collector_build_id=host_digest, agent_build_id=host_digest)
            if (windows_terminal_files is not None
                    and report.get('terminal_worker', {}).get('files') != windows_terminal_files):
                raise ValueError('Windows complete and station packages use different terminal worker files')
            if (report.get('profile') != 'station' or report.get('platform') != 'windows-amd64'
                    or report.get('desktop_sha256') != files['windows-desktop']['sha256']):
                raise ValueError('Windows station receipt does not match the installed profile and desktop archive')
            with zipfile.ZipFile(desktop) as archive:
                entry = archive.getinfo('component-manifest.json')
                if entry.file_size > 4 * 1024 * 1024:
                    raise ValueError('Oversized Windows desktop component manifest')
                info = json.loads(archive.read(entry))
                expected = {'schema': 1, 'component': 'desktop', 'platform': 'windows-amd64',
                            'version': version, 'edition': edition}
                if not isinstance(info, dict) or any(info.get(key) != value for key, value in expected.items()):
                    raise ValueError('Windows desktop archive metadata differs from its station')
                check_windows_sdk(archive, report.get(WINDOWS_DESKTOP_SDK), windows_sdk_manifest,
                                  native=report.get('web_runtime') == 'go-v1')
        titanx_kind = platform + '-titanx'
        titanx = Path(directory) / component_name(titanx_kind, version)
        if platform == 'windows' and report.get('titanx_component') is True and not titanx.is_file():
            raise ValueError('Windows station receipt declares a TitanX addon missing from the release')
        if titanx.is_file():
            if edition != 'internal':
                raise ValueError('TitanX component requires an internal station')
            artifact = release_file(titanx)
            if platform == 'linux':
                inspect_linux_titanx(titanx, version, edition)
            else:
                from decklab_core.titanx_component import inspect_archive
                inspect_archive(titanx, version)
                if (report.get('titanx_component') is not True
                        or report.get('titanx_sha256') != artifact['sha256']):
                    raise ValueError('Windows station receipt must verify installation of the exact TitanX archive')
            files[titanx_kind] = artifact
        web_kind = platform + '-web-assets'
        web_assets = Path(directory) / component_name(web_kind, version)
        web_metadata = web_assets.with_suffix('.json')
        if earlier is not None:
            files.update(inspect_predecessor_web_pair(directory, version, edition, platform, earlier,
                                                      source_digests=web_source_digests))
        else:
            if require_web_components or web_assets.is_file():
                files[web_kind] = inspect_web_assets(web_assets, version, edition, platform, station=web_compatibility,
                                                     source_digests=web_source_digests)
            if web_metadata.is_file():
                if web_kind not in files:
                    raise ValueError('Web component metadata needs its matching archive')
                files[web_kind + '-metadata'] = release_file(web_metadata)
        components.update(files)
    return components


def inspect_release(directory, version, require_components=False, require_center=False, require_modbus_driver=False,
                    *, require_esphome_board_driver=False, require_web_components=False, terminal_sources=None,
                    windows_terminal_manifest=None, terminal_manifests=None, web_predecessors=None,
                    web_source_digests=None, require_visual_runner=False):
    if not re.fullmatch(r'[0-9]+\.[0-9]+\.[0-9]+', version):
        raise ValueError('invalid package version')
    directory = Path(directory)
    deb = f'decklab_{version}_amd64.deb'
    setup = f'decklab-{version}-windows-x64-setup.exe'
    windows_receipt = 'windows-install-verification.json'
    aliases = {alias: package for alias, package in
               ((GITHUB_INSTALLER_ALIASES['windows'], setup), (GITHUB_INSTALLER_ALIASES['linux'], deb))
               if (directory / alias).exists()}
    for role in ('linux-station', 'windows-station'):
        alias = GITHUB_INSTALLER_ALIASES[role]
        if require_components or (directory / alias).exists():
            aliases[alias] = component_name(role, version)
    component_dirs = {}
    extra_files = []
    from tools.ubuntu_offline import inspect_ubuntu_offline, offline_names
    offline = offline_names(version)
    if any((directory / offline[role]).exists() for role in ('manifest', 'installer', 'apt')):
        info = inspect_ubuntu_offline(directory, version, 'community', terminal_sources=terminal_sources)
        extra_files.extend(info['assets'][role]['name'] for role in (
            'linux-offline-manifest', 'linux-offline-installer', 'linux-offline-apt', 'linux-hermes-image')
                           if role in info['assets'])
    center = directory / center_archive_name(version)
    legacy_center = directory / f'decklab-center-{version}.pyz'
    if legacy_center.exists():
        raise ValueError('This release requires the Go resource center archive')
    if require_center or center.exists():
        extra_files.append(center.name)
    driver_files = {}
    for driver, required in ((MODBUS, require_modbus_driver), (ESPHOME, require_esphome_board_driver)):
        names = {platform: driver_archive(platform, version, driver=driver) for platform in DRIVER_PLATFORMS}
        if required or any((directory / name).exists() for name in names.values()):
            driver_files[driver] = names
            extra_files.extend(names.values())
    for platform in ('linux', 'windows'):
        names = [component_name(platform + '-' + role, version) for role in ('station', 'desktop')]
        if platform == 'windows':
            names.append(STATION_RECEIPT)
        predecessor = (web_predecessors or {}).get(platform)
        if require_components or any((directory / name).exists() for name in names):
            component_dirs[platform + '_dir'] = directory
            for role in ('web-assets', 'web-assets-metadata'):
                web_asset = component_name(platform + '-' + role, version)
                if require_web_components or predecessor is not None or (directory / web_asset).is_file():
                    names.append(web_asset)
            extra_files.extend(names)
        else:
            web = inspect_complete_web_pair(directory, version, 'community', platform,
                                            required=require_web_components, predecessor=predecessor,
                                            source_digests=web_source_digests)
            extra_files.extend(item['name'] for item in web.values())
    release_digests = checksums(directory, 'SHA256SUMS.txt', (deb, setup, windows_receipt, *aliases, *extra_files))
    for alias, canonical in aliases.items():
        if release_file(directory / alias)['sha256'] != release_file(directory / canonical)['sha256']:
            raise ValueError('stable download alias differs from versioned package: ' + alias)
    if (directory / 'linux-SHA256SUMS.txt').exists():
        checksums(directory, 'linux-SHA256SUMS.txt', [deb])
    digest = release_digests[setup]
    windows_sidecar = directory / (setup + '.sha256')
    if windows_sidecar.exists() and windows_sidecar.read_text(encoding='ascii').strip().lower() != digest:
        raise ValueError('installer checksum mismatch')
    with (directory / setup).open('rb') as installer:
        if installer.read(2) != b'MZ':
            raise ValueError('installer is not a Windows executable')
    report = check_windows_receipt(directory / windows_receipt, version, digest, 'community',
                                   terminal_sources=terminal_sources, windows_terminal_manifest=windows_terminal_manifest,
                                   station_registry=PACKAGE_STATION_REGISTRY, require_visual_runner=require_visual_runner)
    if report.get('profile', 'complete') != 'complete':
        raise ValueError('Expected Windows complete installer receipt')

    if terminal_sources is not None and terminal_manifests is None:
        terminal_manifests = {}
    inspect_linux_packages(directory / deb, version, 'community', terminal_sources=terminal_sources,
                           terminal_manifests=terminal_manifests, require_visual_runner=require_visual_runner)
    inspect_components(version, 'community', **component_dirs, windows_sdk_manifest=report.get(WINDOWS_DESKTOP_SDK),
                       terminal_sources=terminal_sources, windows_terminal_manifest=windows_terminal_manifest,
                       terminal_manifests=terminal_manifests, require_web_components=require_web_components,
                       web_predecessors=web_predecessors, web_source_digests=web_source_digests,
                       require_visual_runner=require_visual_runner,
                       windows_terminal_files=(
                           report['terminal_worker']['files'] if terminal_sources is not None else None))
    if (terminal_sources is not None and 'linux_dir' in component_dirs
            and terminal_manifests['complete']['sha256'] != terminal_manifests['station']['sha256']):
        raise ValueError('Debian complete and station packages use different terminal worker files')
    if center.name in extra_files:
        inspect_center(center, version)
    for driver, names in driver_files.items():
        for platform, name in names.items():
            verify_driver_archive(directory / name, platform, driver=driver)
    summary = {'version': version, 'debian_architectures': ['amd64'], 'bundle_files': report['bundle_files']}
    if report.get('web_runtime') == 'go-v1':
        summary['web_runtime'] = report['web_runtime']
    else:
        summary['distribution_notice_sets'] = report['distribution_notice_sets']
    return summary


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('directory', type=Path)
    parser.add_argument('--version', required=True)
    mode = parser.add_mutually_exclusive_group()
    mode.add_argument('--linux-package', action='store_true', help='verify just the supplied amd64 deb')
    mode.add_argument('--hermes-image', action='store_true', help='verify the shared offline Hermes image archive')
    mode.add_argument('--ubuntu-offline', action='store_true', help='verify a complete Jammy amd64 offline kit')
    mode.add_argument('--windows-offline', action='store_true', help='verify a complete Windows amd64 offline kit')
    mode.add_argument('--web-component', choices=('linux', 'windows'),
                      help='verify an online Web component for an earlier station')
    parser.add_argument('--base-installation', type=Path, help='installation files from the verified base station')
    parser.add_argument('--public-source-commit', help='reviewed local Git commit for the component source')
    parser.add_argument('--base-installer', type=Path, help='earlier installer used for the Web predecessor receipt')
    parser.add_argument('--base-profile', choices=('station', 'complete'), help='approved earlier installation profile')
    parser.add_argument('--base-installer-sha256', help='approved earlier installer SHA-256')
    parser.add_argument('--web-predecessor', type=Path, action='append', default=[],
                        help='earlier-base Web receipt to use when verifying the tagged release (repeatable)')
    parser.add_argument('--sha256', help='published SHA-256 for the Hermes image in the selected verification mode')
    engine = parser.add_mutually_exclusive_group()
    engine.add_argument('--docker-sha256', help='approved Docker Desktop archive SHA-256 for a Windows offline kit')
    engine.add_argument('--rancher-sha256', help='approved Rancher Desktop x64 MSI SHA-256 for a Windows offline kit')
    parser.add_argument('--wsl-sha256', help='approved WSL x64 MSI SHA-256 for a Windows offline kit')
    parser.add_argument('--require-components', action='store_true', help='require both station and desktop packages on both platforms')
    parser.add_argument('--require-center', action='store_true', help='require the independent Go resource center archive')
    parser.add_argument('--require-web-components', action='store_true',
                        help='require matching Linux and Windows independent Web archives and compatibility metadata')
    parser.add_argument('--require-modbus-driver', action='store_true',
                        help='require independently installable Modbus drivers for both platforms')
    parser.add_argument('--require-esphome-board-driver', action='store_true',
                        help='require independently installable ESPHome board drivers for both platforms')
    parser.add_argument('--require-go-terminal', action='store_true',
                        help='require the verified Go terminal worker from this checkout in every selected installer')
    parser.add_argument('--require-visual-runner', action='store_true',
                        help='require the bundled PraisonAI graphical case runner in complete installers')
    parser.add_argument('--require-internal-flash', action='store_true',
                        help='run --capabilities on the reviewed internal Debian flash executor without opening USB')
    parser.add_argument('--windows-terminal-manifest', type=Path,
                        help='original Windows terminal-worker/source.json for a receipt without the embedded manifest')
    parser.add_argument('--desktop-component', type=Path, help='verify a station deb together with its desktop addon')
    parser.add_argument('--edition', choices=('community', 'internal'), default='community')
    args = parser.parse_args()
    if args.require_visual_runner and (args.web_component or args.hermes_image or args.ubuntu_offline or args.windows_offline):
        parser.error('--require-visual-runner verifies the current station installer')
    if args.require_internal_flash and (not args.linux_package or args.edition != 'internal'):
        parser.error('--require-internal-flash needs --linux-package --edition internal on the matching build host')
    if args.web_component and args.base_installation is None:
        parser.error('--web-component requires --base-installation')
    proof_fields = (args.base_installer, args.base_profile, args.base_installer_sha256)
    if any(proof_fields) and (not all(proof_fields) or not args.public_source_commit or not args.web_component):
        parser.error('a Web predecessor receipt needs --web-component, --public-source-commit and all --base-* installer inputs')
    if not args.web_component and args.base_installation:
        parser.error('--base-installation requires --web-component')
    if not args.web_component and args.public_source_commit and not args.web_predecessor:
        parser.error('--public-source-commit requires --web-component or --web-predecessor')
    if args.web_predecessor and (not args.require_web_components or not args.public_source_commit):
        parser.error('--web-predecessor requires --require-web-components and --public-source-commit')
    if args.sha256 and not (args.hermes_image or args.ubuntu_offline or args.windows_offline):
        parser.error('--sha256 requires Hermes or offline kit verification')
    if (args.hermes_image or args.windows_offline) and not args.sha256:
        parser.error('this verification mode requires --sha256 for the Hermes archive')
    if args.windows_offline and not ((args.docker_sha256 or args.rancher_sha256) and args.wsl_sha256):
        parser.error('--windows-offline requires --wsl-sha256 and either --rancher-sha256 or --docker-sha256')
    if not args.windows_offline and (args.docker_sha256 or args.rancher_sha256 or args.wsl_sha256):
        parser.error('vendor prerequisite digests require --windows-offline')
    if args.windows_terminal_manifest and (not args.require_go_terminal or args.linux_package):
        parser.error('--windows-terminal-manifest requires Windows release verification with --require-go-terminal')
    require_driver = args.require_modbus_driver or args.require_esphome_board_driver
    if require_driver and (args.hermes_image or args.ubuntu_offline or args.windows_offline or args.linux_package
                           or args.web_component):
        parser.error('independent driver requirements apply to the release directory')
    if args.require_web_components and (args.hermes_image or args.ubuntu_offline or args.windows_offline
                                        or args.linux_package or args.web_component):
        parser.error('independent Web component requirements apply to the release directory')
    try:
        commit = None
        if args.public_source_commit:
            from tools.check_release_editions import public_sources
            commit, web_source_digests, _ = public_sources(ROOT, args.public_source_commit)
        else:
            web_source_digests = None
        if args.web_component:
            if args.desktop_component or args.require_components or args.require_center or args.require_go_terminal:
                parser.error('--web-component verifies only the online Web component')
            result = inspect_web_update(args.directory, args.version, args.edition, args.web_component,
                                        args.base_installation, source_digests=web_source_digests)
            if args.base_installer:
                result = make_web_predecessor_receipt(result, args.web_component, args.edition, args.base_profile,
                                                      args.base_installation, args.base_installer,
                                                      args.base_installer_sha256, commit)
            print(json.dumps(result, indent=2, sort_keys=True))
            return
        if args.hermes_image:
            if (args.desktop_component or args.edition != 'community' or args.require_go_terminal
                    or args.require_components or args.require_center):
                parser.error('--hermes-image verifies a shared asset independently of the station packages')
            print(json.dumps(inspect_hermes_archive(args.directory, args.version, args.sha256), indent=2))
            return
        terminal_sources = terminal_source_digests() if args.require_go_terminal else None
        if args.windows_offline:
            if args.desktop_component or args.require_components or args.require_center:
                parser.error('--windows-offline verifies the selected offline Windows components')
            from tools.windows_offline import inspect_windows_offline
            print(json.dumps(inspect_windows_offline(args.directory, args.version, args.edition,
                                                      terminal_sources=terminal_sources,
                                                      windows_terminal_manifest=args.windows_terminal_manifest,
                                                      docker_sha256=args.docker_sha256, rancher_sha256=args.rancher_sha256,
                                                      wsl_sha256=args.wsl_sha256,
                                                      hermes_sha256=args.sha256), indent=2, sort_keys=True))
            return
        if args.ubuntu_offline:
            if (args.desktop_component or args.windows_terminal_manifest or args.require_components
                    or args.require_center):
                parser.error('--ubuntu-offline already verifies the selected offline Linux components')
            from tools.ubuntu_offline import inspect_ubuntu_offline
            print(json.dumps(inspect_ubuntu_offline(args.directory, args.version, args.edition,
                                                    terminal_sources=terminal_sources, hermes_sha256=args.sha256),
                             indent=2, sort_keys=True))
            return
        if args.linux_package:
            inspect_linux_packages(args.directory, args.version, args.edition, args.desktop_component,
                                   terminal_sources=terminal_sources, verify_flash_executor=args.require_internal_flash,
                                   require_visual_runner=args.require_visual_runner)
            print('Debian package verification passed')
            return
        if args.desktop_component or args.edition != 'community':
            parser.error('choose --linux-package for edition or component checks')
        web_options = {}
        if args.web_predecessor:
            web_options = {'web_predecessors': read_web_predecessors(args.web_predecessor, args.version, 'community', commit),
                           'web_source_digests': web_source_digests}
        result = inspect_release(args.directory, args.version, args.require_components, args.require_center,
                                 args.require_modbus_driver, require_esphome_board_driver=args.require_esphome_board_driver,
                                 require_web_components=args.require_web_components, terminal_sources=terminal_sources,
                                 windows_terminal_manifest=args.windows_terminal_manifest,
                                 require_visual_runner=args.require_visual_runner, **web_options)
    except (ValueError, OSError, KeyError, tarfile.TarError, zipfile.BadZipFile, subprocess.SubprocessError) as error:
        parser.exit(1, 'Release verification failed: %s\n' % error)
    if result.get('web_runtime') == 'go-v1':
        print('Verified native Go release %s with %s bundle files' % (result['version'], result['bundle_files']))
    else:
        print('Release verified: %s; %s bundle files; %s distribution notice sets' %
              (result['version'], result['bundle_files'], result['distribution_notice_sets']))


if __name__ == '__main__':
    main()
