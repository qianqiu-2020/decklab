"""Verify downloaded draft packages, with an optional native flash capability check."""
import argparse
import hashlib
import json
import lzma
from pathlib import Path
import re
import subprocess
import sys
import tarfile
import tempfile
import zipfile

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT))
from tools.release_inputs.hermes_component import MAX_ARCHIVE as MAX_HERMES_ARCHIVE, image_archive_id, image_inputs
from tools.release_inputs.legacy_components import FILENAME as LEGACY_COMPONENTS_FILE, read_legacy_components
from tools.release_inputs.fleet_defaults import CONFIG_FILE as FLEET_CENTER_FILE, deployment_center
from tools.release_inputs.station_defaults import FILENAME as STATION_DEFAULTS_FILE, check_packaged_defaults
from tools.release_inputs.fastboot_examples import FILENAME as FASTBOOT_EXAMPLES_FILE, load_examples
from tools.release_inputs.updates import (GITHUB_INSTALLER_ALIASES, LEGACY_ATTACHMENTS_THROUGH, MAX_PACKAGE, arch_package_name,
                                          component_name, packaged_update_channel, version_key)
from tools.build_deb import TITANX_UNITS, browser_install_modes
from tools.build_third_party_notices import VENDOR, markdown_receipt, verify_installed_markdown
from tools.install_components import executor_metadata, image_import_files, tree_inventory, verify_internal_flash_executor
from tools.package_flash_loaders import publish as inspect_loaders
from tools.build_desktop_worker import verify as verify_desktop_worker
from tools.build_native_gateway import PACKAGE_STATION_REGISTRY, verify_gateway
from tools.build_terminal_worker import (check_windows_worker_source, check_worker_provenance,
                                         terminal_source_digests, verify_worker)
from tools.package_desktop_runtime import MANIFEST as DESKTOP_MANIFEST, RESOURCE_PATH
from tools.build_go_fleet_center import archive_name as center_archive_name, build as build_center
from tools.frontend_assets import prepare_frontend
from tools.build_modbus_driver import ESPHOME, MODBUS, RELEASE_PLATFORMS as DRIVER_PLATFORMS, archive_name as driver_archive
from tools.build_modbus_driver import verify_archive as verify_driver_archive
from tools.release_inputs.version import __version__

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


def verify_linux_browser_access(root):
    # Extraction makes the verifier the owner. A successful read here says
    # nothing about the access that decklab will have after dpkg installs it.
    for path, mode in browser_install_modes(root):
        required = mode & 0o007
        if path.stat().st_mode & required != required:
            raise ValueError('Web service cannot read packaged browser resource: ' + str(path.relative_to(root)))


def inspect_complete_install(root, platform, profile='complete'):
    root = Path(root)
    windows = platform == 'windows-amd64'
    code = root if windows else root / 'usr/lib/decklab'
    info = json.loads((code / 'installation.json').read_text())
    if info.get('profile') != profile:
        raise ValueError('release requires the selected complete standalone installation profile')
    executor = root / ('_internal/decklab-flash.exe' if windows else 'usr/libexec/decklab/decklab-flash')
    actual = executor_metadata(executor, platform)
    image_import_files(executor.parent, platform)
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


def inspect_platform_tools(tools):
    for name, option in (('adb', 'version'), ('fastboot', '--version')):
        subprocess.run([str(tools / name), option], check=True, capture_output=True, timeout=10)
    if not (tools / 'NOTICE.txt').stat().st_size:
        raise ValueError('Bundled USB tool notices are missing')


def inspect_edition(resources):
    from tools.release_inputs.selftest import BATCH_FILE, check_packaged_batch
    from tools.release_inputs import station_ca
    channel = packaged_update_channel(resources)
    station_ca.fingerprint(resources)
    if channel:
        check_packaged_batch(resources)
        deployment_center(resources, environ={})
        read_legacy_components(resources)
        check_packaged_defaults(resources)
        load_examples(resources)
        if channel['nexus_ca'] != (resources / 'update-nexus-ca.pem').is_file():
            raise ValueError('Nexus trust configuration differs from the installed files')
        return 'internal'
    private_files = [resources / LEGACY_COMPONENTS_FILE, resources / FLEET_CENTER_FILE,
                     resources / STATION_DEFAULTS_FILE, resources / FASTBOOT_EXAMPLES_FILE, resources / 'station-docker-installer.txt']
    private_files.extend((resources / 'visual-cases.json', resources / 'visual-fixtures', resources / BATCH_FILE))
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
    from tools.native_station_assets import SCRIPTS
    from tools.contract_snapshot import SNAPSHOT
    return {'mcp-catalog.json': json.loads(SNAPSHOT.read_bytes())['catalog_sha256'],
            **{name: hashlib.sha256((ROOT / name).read_bytes().replace(b'\r\n', b'\n')).hexdigest()
               for name in SCRIPTS}}


def check_native_windows(report):
    from tools.build_desktop_worker import FIELDS, NOTICES, binary_name, sources
    from tools.check_native_install import _require_clean, upgraded_windows
    from tools.package_desktop_runtime import WRAPPERS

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
    check_native_windows(report)
    if not re.fullmatch(r'[0-9a-f]{64}', str(report.get('native_gateway_sources_sha256'))):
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
    if any(report.get(key) != expected for key, expected in markdown_receipt(VENDOR).items()):
        raise ValueError('Windows installed-file verification lacks matching Markdown browser bundle and notices')
    manifest = report.get(WINDOWS_DESKTOP_SDK)
    if not isinstance(manifest, str) or not re.fullmatch(r'[0-9a-f]{64}', manifest):
        raise ValueError('Windows installed-file verification has an invalid desktop SDK digest')
    if report.get('profile') not in ('complete', 'station'):
        raise ValueError('Windows Go terminal receipt must identify the installed profile')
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


def measure_titanx(directory, names):
    """Estimate solid LZMA size from the verified, edition-specific runtime only."""
    compressor = lzma.LZMACompressor(preset=6)
    total = packed = 0
    digests = {}
    for name in sorted(names):
        path = directory / name
        if path.is_symlink() or not path.is_file() or not path.resolve().is_relative_to(directory.resolve()):
            raise ValueError('Unexpected TitanX runtime file: ' + name)
        digest = hashlib.sha256()
        with path.open('rb') as source:
            for block in iter(lambda: source.read(1024 * 1024), b''):
                total += len(block)
                packed += len(compressor.compress(block))
                digest.update(block)
        digests[name] = digest.hexdigest()
    return {'bytes': total, 'xz_bytes': packed + len(compressor.flush()), 'files': len(digests),
            'files_sha256': source_digest(digests)}


def verify_linux_titanx_files(root):
    directory = root / 'usr/libexec/decklab/titanx'
    manifest = json.loads((root / 'usr/share/doc/decklab/titanx-components.json').read_text())
    if (not isinstance(manifest, dict) or set(manifest) != {'edge', 'case-cli'}
            or directory.is_symlink() or {path.name for path in directory.iterdir()} != set(manifest)):
        raise ValueError('TitanX addon must contain exactly Edge and case-cli')
    for name, digest in manifest.items():
        worker = directory / name
        if (worker.is_symlink() or executor_metadata(worker, 'linux-amd64')['sha256'] != digest
                or worker.stat().st_mode & 0o111 != 0o111):
            raise ValueError('TitanX component executable does not match its manifest: ' + name)
    return directory, manifest


def inspect_linux_titanx(addon, version, edition):
    if edition != 'internal':
        raise ValueError('TitanX component requires an internal station')
    inspect_debian_metadata(addon, 'decklab-titanx', version, edition)
    inspect_station_dependency(addon, version, edition)
    with tempfile.TemporaryDirectory(prefix='decklab-titanx-inspection-') as temporary:
        root = Path(temporary)
        subprocess.run(['dpkg-deb', '--extract', str(addon), str(root)], check=True)
        directory, manifest = verify_linux_titanx_files(root)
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
                or path.name in ('terminal_worker.js', 'terminal_snapshot.js')):
            raise ValueError('Node terminal runtime in Go package: ' + str(path.relative_to(root)))


def verify_arch_package(archive, root, version, edition):
    """Compare the pacman program files with the already extracted full Linux package."""
    name = 'decklab-internal' if edition == 'internal' else 'decklab'
    record = 'usr/lib/decklab/installation.json'
    shared = {path.relative_to(root).as_posix(): path
              for folder in ('usr/lib/decklab', 'usr/libexec/decklab', 'usr/share/decklab/arch')
              for path in (root / folder).rglob('*') if path.is_file() and not path.is_symlink()}
    expected = json.loads(shared.pop(record).read_bytes())
    shared['.INSTALL'] = root / 'usr/share/decklab/arch/decklab.install'
    seen = set()
    with subprocess.Popen(['zstd', '-dc', '--', archive], stdout=subprocess.PIPE) as proc:
        try:
            with tarfile.open(fileobj=proc.stdout, mode='r|') as tar:
                for entry in tar:
                    key = entry.name
                    if key in seen or key.startswith('/') or '..' in Path(key).parts:
                        raise ValueError('Invalid Arch package member')
                    seen.add(key)
                    if key not in shared and key not in (record, '.PKGINFO'):
                        continue
                    if not entry.isfile() or entry.uid or entry.gid:
                        raise ValueError('Invalid Arch file or ownership: ' + key)
                    data = tar.extractfile(entry)
                    if key == '.PKGINFO':
                        fields = set(data.read(65536).decode().splitlines())
                        if not {f'pkgname = {name}', f'pkgver = {version}-1', 'arch = x86_64'} <= fields:
                            raise ValueError('Unexpected pacman package identity')
                    elif key == record:
                        if json.loads(data.read(65536)) != dict(expected, package_format='pacman'):
                            raise ValueError('Incorrect pacman installation metadata')
                    else:
                        with shared[key].open('rb') as original:
                            if fingerprint(data) != fingerprint(original):
                                raise ValueError('Arch package differs from the full Linux package: ' + key)
            while proc.stdout.read(65536):
                pass
        finally:
            proc.stdout.close()
        if proc.wait() or not (shared.keys() | {record, '.PKGINFO', '.MTREE'}) <= seen:
            raise ValueError('Incomplete Arch Linux package')


def debian_feature_version(version):
    # Local builds include a source revision. Keep the full string for dpkg
    # metadata and dependency comparisons, including the paired desktop addon.
    return version_key(re.sub(r'\+local\.g[0-9a-f]{8,40}\Z', '', version))


def inspect_linux_packages(package, version, edition, addon=None, *, collect_sources=False, native_sources=None,
                           terminal_sources=None, terminal_manifests=None, station_registry=PACKAGE_STATION_REGISTRY,
                           hermes_inputs=None, verify_flash_executor=False,
                           require_visual_runner=False, visual_sources=None, embedded_titanx=None, install_scan=None):
    profile = 'station' if addon else 'complete'
    inspect_debian_metadata(package, 'decklab-station' if addon else 'decklab', version, edition)
    with tempfile.TemporaryDirectory(prefix='decklab-debian-inspection-') as temporary:
        root = Path(temporary)
        subprocess.run(['dpkg-deb', '--extract', str(package), str(root)], check=True)
        installation = inspect_complete_install(root, 'linux-amd64', profile=profile)
        code = root / 'usr/lib/decklab'
        if inspect_edition(code) != edition:
            raise ValueError('Expected a matching edition in the Debian package')
        arch = Path(package).parent / arch_package_name(version, internal=edition == 'internal')
        if profile == 'complete' and arch.exists():
            verify_arch_package(arch, root, version, edition)
        from tools.check_native_install import inventory, _require_clean
        from tools.native_station_assets import resource_digests
        if (installation.get('web_runtime') != 'go-v1' or installation.get('registry_owner_default') != 'go'
                or installation.get('terminal_engine') != 'go' or installation.get('web_runtime_mcp') is not True
                or installation.get('version') != version or installation.get('hermes_image') != image_inputs(ROOT)[0]
                or resource_digests(code) != native_resources()
                or (code / 'mcp-runtime').exists() or (code / 'mcp-runtime').is_symlink()):
            raise ValueError('Debian native station resources or engine do not match this build')
        desktop_dir = 'desktop-worker'
        if require_visual_runner or visual_sources is not None:
            from tools.build_visual_runner import verify as verify_visual_runner

            verify_visual_runner(code, 'linux-amd64', expected_sources=visual_sources)
        if verify_flash_executor:
            verify_internal_flash_executor(root / 'usr/libexec/decklab/decklab-flash', 'linux-amd64', code)
        if hermes_inputs is not None and hermes_inputs != image_inputs(ROOT)[1]:
            raise ValueError('Hermes image sources differ from the reviewed native image reference')
        manifest = verify_worker(code / 'terminal-worker', 'linux-amd64', require_current_source=False)
        if terminal_sources is not None:
            check_worker_provenance(manifest, 'linux-amd64', terminal_sources)
        debian_feature_version(version)
        verify_installed_markdown(code)
        verify_linux_browser_access(root)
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
            if delivery == 'embedded':
                directory, files = verify_linux_titanx_files(root)
                if embedded_titanx is not None:
                    embedded_titanx['linux'] = measure_titanx(directory, files)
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
        for index, deb in enumerate([package, addon] if addon else [package]):
            with tempfile.TemporaryDirectory(prefix='decklab-verify-control-') as folder:
                control = Path(folder)
                subprocess.run(['dpkg-deb', '--control', str(deb), str(control)], check=True)
                scan = inventory(root if index == 0 else code / desktop_dir, control=control)
                _require_clean(scan, 1, 'Linux')
                if install_scan is not None and not addon:
                    install_scan['linux'] = scan
        check_linux_go_payload(root, (package, addon) if addon else (package,))
        inspect_platform_tools(code / 'platform-tools')
        gateway = verify_gateway(code / 'decklab-mcp-gateway', 'linux-amd64', root / 'usr/share/doc/decklab/mcp-gateway',
                                 station_registry=True)
        if native_sources is not None:
            native_sources[profile] = (gateway.get('source') or {}).get('sha256')
        verify_desktop_worker(code / desktop_dir, 'linux-amd64')
        if terminal_sources is not None and terminal_manifests is not None:
            terminal_manifests[profile] = manifest
        if collect_sources:
            return shipped_station_sources(code)
        return installation


def shipped_station_sources(code):
    """Fingerprint distributed application and browser files, excluding installation configuration."""
    from tools.native_station_assets import reject_legacy_clients
    reject_legacy_clients(code)
    paths = [p for p in code.iterdir() if p.suffix in ('.html', '.js')
             or p.name == 'mcp-catalog.json']
    for directory in ('ramboot', 'static', 'vendor'):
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
               or name.startswith('vendor/')}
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


def inspect_center(path, version, receipt=None, commit=None):
    if version != __version__ or path.name != center_archive_name(version):
        raise ValueError('Center package filename and checkout must match the release version')
    item = release_file(path)
    if receipt is not None:
        # The tag job selects both artifacts from the same successful main
        # run. A second runner built this digest independently of the archive.
        if not commit or not re.fullmatch(r'[a-f0-9]{40}', commit):
            raise ValueError('Center verification requires the full release commit')
        if json.loads(Path(receipt).read_text(encoding='utf-8')) != {'commit': commit, 'archive': item}:
            raise ValueError('Center package differs from the independent build of the release commit')
        return item
    with tempfile.TemporaryDirectory() as folder:
        rebuilt = Path(folder) / path.name
        build_center(rebuilt)
        if release_file(rebuilt) != item:
            raise ValueError('Center package differs from the reproducible build of this checkout')
    return item


def check_windows_sdk(archive, station_manifest, complete_manifest):
    from tools.windows_desktop_component import WORKER
    if complete_manifest is not None and complete_manifest != station_manifest:
        raise ValueError('Windows complete and station installs used different desktop SDK inputs')
    name = f'{WORKER}/{RESOURCE_PATH}/{DESKTOP_MANIFEST}'
    match = [entry for entry in archive.infolist() if entry.filename == name]
    if (len(match) != 1 or not 0 < match[0].file_size <= 512 * 1024
            or hashlib.sha256(archive.read(match[0])).hexdigest() != station_manifest):
        raise ValueError('Windows desktop component SDK differs from the installed receipt')


def inspect_components(version, edition, linux_dir=None, windows_dir=None, *, station_sources=None,
                       native_sources=None, windows_sdk_manifest=None, terminal_sources=None,
                       windows_terminal_manifest=None, terminal_manifests=None, windows_terminal_files=None,
                       station_registry=PACKAGE_STATION_REGISTRY, verify_flash_executor=False, require_visual_runner=False,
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
        if platform == 'linux':
            result = inspect_linux_packages(station, version, edition, desktop, collect_sources=station_sources is not None,
                                            native_sources=native_sources, terminal_sources=terminal_sources,
                                            terminal_manifests=terminal_manifests, station_registry=station_registry,
                                            verify_flash_executor=verify_flash_executor,
                                            require_visual_runner=require_visual_runner, visual_sources=visual_sources)
            if station_sources is not None:
                station_sources.update(result)
        else:
            report = check_windows_receipt(station.with_name(STATION_RECEIPT), version,
                                           files['windows-station']['sha256'], edition, terminal_sources=terminal_sources,
                                           windows_terminal_manifest=windows_terminal_manifest,
                                           station_registry=station_registry,
                                           require_visual_runner=require_visual_runner, visual_sources=visual_sources)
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
                check_windows_sdk(archive, report.get(WINDOWS_DESKTOP_SDK), windows_sdk_manifest)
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
                from tools.release_inputs.titanx_component import inspect_archive
                inspect_archive(titanx, version)
                if (report.get('titanx_component') is not True
                        or report.get('titanx_sha256') != artifact['sha256']):
                    raise ValueError('Windows station receipt must verify installation of the exact TitanX archive')
            files[titanx_kind] = artifact
        components.update(files)
    return components


def inspect_release(directory, version, require_components=False, require_center=False, require_modbus_driver=False,
                    *, require_esphome_board_driver=False, terminal_sources=None,
                    windows_terminal_manifest=None, terminal_manifests=None, require_visual_runner=False,
                    windows_receipt=None, release_commit=None, center_receipt=None):
    if not re.fullmatch(r'[0-9]+\.[0-9]+\.[0-9]+', version):
        raise ValueError('invalid package version')
    directory = Path(directory)
    if release_commit:
        from tools.check_release_editions import (public_sources, public_native_gateway, public_macos_dmg_sources,
                                                   public_windows_rows)
        commit, reference = public_sources(ROOT, release_commit)
        if commit != release_commit or commit != subprocess.check_output(
                ['git', 'rev-parse', 'HEAD'], cwd=ROOT, text=True).strip():
            raise ValueError('Expected the checked-out release commit')
        expected_native = public_native_gateway(ROOT, commit)
    deb = f'decklab_{version}_amd64.deb'
    setup = f'decklab-{version}-windows-x64-setup.exe'
    # The CI installation receipt remains mandatory but is no longer an
    # installer attachment. Older releases included it in SHA256SUMS.
    legacy_receipt = 'windows-install-verification.json'
    if windows_receipt is None and version_key(version) > LEGACY_ATTACHMENTS_THROUGH:
        raise ValueError('Use --windows-receipt to verify the Windows installer against the CI installation report')
    receipt_path = Path(windows_receipt) if windows_receipt else directory / legacy_receipt
    aliases = {alias: package for alias, package in
               ((GITHUB_INSTALLER_ALIASES['windows'], setup), (GITHUB_INSTALLER_ALIASES['linux'], deb))
               if (directory / alias).exists()}
    for role in ('linux-station', 'windows-station'):
        alias = GITHUB_INSTALLER_ALIASES[role]
        if require_components or (directory / alias).exists():
            aliases[alias] = component_name(role, version)
    component_dirs = {}
    extra_files = []
    arch = directory / arch_package_name(version)
    if arch.exists():
        extra_files.append(arch.name)
    if windows_receipt is None:
        extra_files.append(legacy_receipt)
    from tools.macos_payload import archive_name, check_archive
    from tools.check_macos_dmg import check_dmg, dmg_name
    archive = directory / archive_name(version)
    image = directory / dmg_name(version)
    images = [path for path in directory.iterdir() if path.suffix.lower() == '.dmg']
    if images == [image]:
        if archive.exists() or archive.is_symlink():
            raise ValueError('Publish only the Mac DMG')
        with tempfile.TemporaryDirectory(prefix='decklab-mac-verify-') as folder:
            payload = Path(folder) / archive.name
            mac_source = public_macos_dmg_sources(ROOT, commit) if release_commit else None
            check_dmg(image, payload, 'community', extract_archive=True, source_sha256=mac_source)
            if release_commit:
                from tools.macos_payload import inspect_channel
                inspect_channel(payload, version, None, reference, community=True)
            else:
                check_archive(payload, None, community=True)
        extra_files.append(image.name)
    elif release_commit:
        raise ValueError('Tagged builds require the complete community Mac DMG')
    elif images or archive.exists() or archive.is_symlink():
        if (version_key(version) > LEGACY_ATTACHMENTS_THROUGH or not archive.is_file()
                or images and images != [archive.with_suffix('.dmg')]):
            raise ValueError('Expected a Mac DMG or a legacy image with its corresponding ZIP')
        asset, _ = check_archive(archive, None, community=True)
        extra_files.append(archive.name)
        if images:
            check_dmg(images[0], archive, 'community', archive_sha256=asset['sha256'], legacy_name=True)
            extra_files.append(images[0].name)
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
    if require_center or center_receipt is not None or center.exists():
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
        if require_components or any((directory / name).exists() for name in names):
            component_dirs[platform + '_dir'] = directory
            extra_files.extend(names)
    release_digests = checksums(directory, 'SHA256SUMS.txt', (deb, setup, *aliases, *extra_files))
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
    report = check_windows_receipt(receipt_path, version, digest, 'community',
                                   terminal_sources=terminal_sources, windows_terminal_manifest=windows_terminal_manifest,
                                   station_registry=PACKAGE_STATION_REGISTRY, require_visual_runner=require_visual_runner)
    if report.get('profile') != 'complete':
        raise ValueError('Expected Windows complete installer receipt')

    if terminal_sources is not None and terminal_manifests is None:
        terminal_manifests = {}
    native = {}
    linux = inspect_linux_packages(directory / deb, version, 'community', terminal_sources=terminal_sources,
                                   terminal_manifests=terminal_manifests, require_visual_runner=require_visual_runner,
                                   collect_sources=bool(release_commit), native_sources=native if release_commit else None)
    if release_commit:
        if (linux != reference or native.get('complete') != expected_native
                or report.get('native_gateway_sources_sha256') != expected_native
                or report.get('station_resources') != public_windows_rows(reference)
                or report.get('browser_source_files') != browser_source_files(reference)
                or report.get('browser_sources_sha256') != browser_source_digest(reference)
                or 'running_upgrade' not in report):
            raise ValueError('Community installation receipts or payloads do not match the release commit')
    inspect_components(version, 'community', **component_dirs, windows_sdk_manifest=report.get(WINDOWS_DESKTOP_SDK),
                       terminal_sources=terminal_sources, windows_terminal_manifest=windows_terminal_manifest,
                       terminal_manifests=terminal_manifests,
                       require_visual_runner=require_visual_runner,
                       windows_terminal_files=(
                           report['terminal_worker']['files'] if terminal_sources is not None else None))
    if (terminal_sources is not None and 'linux_dir' in component_dirs
            and terminal_manifests['complete']['sha256'] != terminal_manifests['station']['sha256']):
        raise ValueError('Debian complete and station packages use different terminal worker files')
    if center.name in extra_files:
        inspect_center(center, version, center_receipt, release_commit)
    for driver, names in driver_files.items():
        for platform, name in names.items():
            verify_driver_archive(directory / name, platform, driver=driver)
    return {'version': version, 'debian_architectures': ['amd64'], 'bundle_files': report['bundle_files'],
            'web_runtime': report['web_runtime']}


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('directory', type=Path)
    parser.add_argument('--version', required=True)
    parser.add_argument('--release-commit', help='verify all three installers here against the tagged commit')
    mode = parser.add_mutually_exclusive_group()
    mode.add_argument('--linux-package', action='store_true', help='verify just the supplied amd64 deb')
    mode.add_argument('--hermes-image', action='store_true', help='verify the shared offline Hermes image archive')
    mode.add_argument('--ubuntu-offline', action='store_true', help='verify a complete Jammy amd64 offline kit')
    mode.add_argument('--windows-offline', action='store_true', help='verify a complete Windows amd64 offline kit')
    parser.add_argument('--sha256', help='published SHA-256 for the Hermes image in the selected verification mode')
    engine = parser.add_mutually_exclusive_group()
    engine.add_argument('--docker-sha256', help='approved Docker Desktop archive SHA-256 for a Windows offline kit')
    engine.add_argument('--rancher-sha256', help='approved Rancher Desktop x64 MSI SHA-256 for a Windows offline kit')
    parser.add_argument('--wsl-sha256', help='approved WSL x64 MSI SHA-256 for a Windows offline kit')
    parser.add_argument('--require-components', action='store_true', help='require both station and desktop packages on both platforms')
    parser.add_argument('--require-center', action='store_true', help='require the independent Go resource center archive')
    parser.add_argument('--center-receipt', type=Path, help='compare with an independent CI rebuild of the tagged source')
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
    parser.add_argument('--windows-receipt', type=Path,
                        help='independent installation receipt from the exact Windows build (required for new releases)')
    parser.add_argument('--windows-terminal-manifest', type=Path,
                        help='original Windows terminal-worker/source.json for a receipt without the embedded manifest')
    parser.add_argument('--desktop-component', type=Path, help='verify a station deb together with its desktop addon')
    parser.add_argument('--edition', choices=('community', 'internal'), default='community')
    args = parser.parse_args()
    if args.center_receipt is not None and not (args.release_commit and args.require_center):
        parser.error('--center-receipt needs --release-commit and --require-center')
    if args.release_commit is not None and (
            not re.fullmatch(r'[a-f0-9]{40}', args.release_commit)
            or not (args.require_go_terminal and args.require_visual_runner and args.windows_receipt)):
        parser.error('--release-commit needs the full commit, terminal, visual runner and Windows receipt')
    if args.require_visual_runner and (args.hermes_image or args.ubuntu_offline or args.windows_offline):
        parser.error('--require-visual-runner verifies the current station installer')
    if args.require_internal_flash and (not args.linux_package or args.edition != 'internal'):
        parser.error('--require-internal-flash needs --linux-package --edition internal on the matching build host')
    if args.sha256 and not (args.hermes_image or args.ubuntu_offline or args.windows_offline):
        parser.error('--sha256 requires Hermes or offline kit verification')
    if (args.hermes_image or args.windows_offline) and not args.sha256:
        parser.error('this verification mode requires --sha256 for the Hermes archive')
    if args.windows_offline and not ((args.docker_sha256 or args.rancher_sha256) and args.wsl_sha256):
        parser.error('--windows-offline requires --wsl-sha256 and either --rancher-sha256 or --docker-sha256')
    if not args.windows_offline and (args.docker_sha256 or args.rancher_sha256 or args.wsl_sha256):
        parser.error('vendor prerequisite digests require --windows-offline')
    if args.windows_receipt and (args.hermes_image or args.ubuntu_offline or args.windows_offline or args.linux_package):
        parser.error('--windows-receipt applies to the complete community release')
    if args.windows_terminal_manifest and (not args.require_go_terminal or args.linux_package):
        parser.error('--windows-terminal-manifest requires Windows release verification with --require-go-terminal')
    require_driver = args.require_modbus_driver or args.require_esphome_board_driver
    if require_driver and (args.hermes_image or args.ubuntu_offline or args.windows_offline or args.linux_package):
        parser.error('independent driver requirements apply to the release directory')
    try:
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
        result = inspect_release(args.directory, args.version, args.require_components, args.require_center,
                                 args.require_modbus_driver, require_esphome_board_driver=args.require_esphome_board_driver,
                                 terminal_sources=terminal_sources, windows_receipt=args.windows_receipt,
                                 windows_terminal_manifest=args.windows_terminal_manifest,
                                 require_visual_runner=args.require_visual_runner, release_commit=args.release_commit)
    except (ValueError, OSError, KeyError, tarfile.TarError, zipfile.BadZipFile, subprocess.SubprocessError) as error:
        parser.exit(1, 'Release verification failed: %s\n' % error)
    print('Verified native Go release %s with %s bundle files' % (result['version'], result['bundle_files']))


if __name__ == '__main__':
    main()
