"""Check both editions' release candidates and compare their shipped application code offline."""
import argparse
from concurrent.futures import ThreadPoolExecutor
from hashlib import sha256
import json
import os
from pathlib import Path, PurePosixPath
import re
import shutil
import subprocess
import sys
import tarfile
from tempfile import TemporaryDirectory
from zipfile import BadZipFile, ZipFile

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
from tools.release_inputs.updates import arch_package_name, component_name, package_name, version_key
from tools.build_go_fleet_center import archive_name as center_archive_name
from tools.build_modbus_driver import ESPHOME, MODBUS, RELEASE_PLATFORMS as DRIVER_PLATFORMS, archive_name, verify_archive
from tools.build_native_gateway import GATEWAY_SOURCE_SCHEMA, gateway_source_inputs
from tools.build_terminal_worker import (XTERM_GO_REVISION, check_windows_worker_source, check_worker_provenance,
                                         terminal_source_digests)
from tools.build_visual_runner import BUILD_SOURCES as VISUAL_RUNNER_SOURCES
from tools.check_native_install import upgraded_windows
from tools.frontend_assets import asset_digests, prepare_frontend
from tools.contract_snapshot import assembled_catalog, catalog_bytes
from tools.install_components import INTERNAL_FLASH_CAPABILITIES
from tools.verify_release import (STATION_RECEIPT, WINDOWS_DESKTOP_SDK, browser_source_digest, browser_source_files,
                                  check_windows_receipt, fingerprint, inspect_components, inspect_linux_packages,
                                  release_file, source_digest)
from tools.native_station_assets import BROWSER, STATION_RESOURCES
from tools.windows_offline import RECEIPT as WINDOWS_COMPLETE_RECEIPT, SHA256 as OFFLINE_SHA256


INSTALLED_SOURCE_ROWS_SCHEMA = 1
WINDOWS_CHECKOUT_ASSETS = frozenset(('vendor/addon-fit.js', 'vendor/xterm.css', 'vendor/xterm.js'))
BROWSER_CHECKOUT_SUFFIXES = frozenset(('.css', '.js', '.sh', '.svg', '.txt'))
XTERM_GO_LICENSE = 'xterm-go-LICENSE'
# gitpod-io/xterm-go LICENSE at XTERM_GO_REVISION, before any checkout conversion.
XTERM_GO_LICENSE_LF_SHA256 = 'e625cb3be4cc70b4d7555ad71e0fb4a1485c3020e82a9763de711658e00f939d'


def public_sources(repository, revision):
    commit, sources, _ = public_build(repository, revision)
    return commit, sources


def public_build(repository, revision, *, center_version=None):
    """Read committed objects, even when the supplied checkout contains local edits."""
    git = ['git', '-C', str(repository)]
    root = subprocess.check_output([*git, 'rev-parse', '--show-toplevel'], text=True).strip()
    if repository.resolve() != Path(root).resolve():
        raise ValueError('Public source must be the root of its own checkout')
    commit = subprocess.check_output([*git, 'rev-parse', '--verify', '--end-of-options', revision + '^{commit}'],
                                     text=True).strip()
    inputs = list(BROWSER)
    sources = {}
    with subprocess.Popen([*git, 'archive', '--format=tar', commit, '--', *inputs],
                          stdout=subprocess.PIPE) as process:
        with tarfile.open(fileobj=process.stdout, mode='r|') as archive:
            for item in archive:
                if item.isfile():
                    sources[item.name] = fingerprint(archive.extractfile(item))['sha256']
        if process.wait():
            raise ValueError('Could not read the pinned public source')
    # Both native installers ship the same normalized resources.
    def blob(name):
        return subprocess.check_output([*git, 'cat-file', 'blob', f'{commit}:{name}'])

    for name in STATION_RESOURCES:
        if name == 'mcp-catalog.json':
            catalog = assembled_catalog(blob)
            data = catalog_bytes(catalog)
            if sha256(data).hexdigest() != json.loads(blob('tests/contracts/station-contract.json'))['catalog_sha256']:
                raise ValueError('Public MCP catalog differs from the reviewed contract')
        else:
            data = blob(name).replace(b'\r\n', b'\n')
        sources[name] = sha256(data).hexdigest()
    center = None
    if 'static/app.js' not in sources or center_version is not None:
        center = build_public_assets(git, commit, sources, center_version, repository)
    return commit, sources, center


def build_public_assets(git, commit, sources, center_version, repository):
    # Build both browser bundles once in a fresh archive. The pinned center
    # recipe checks the input and output digests again before reusing them.
    with TemporaryDirectory(prefix='decklab-public-assets-') as folder:
        root = Path(folder)
        archive = root / 'source.zip'
        recipe = 'tools/build_go_fleet_center.py'
        inputs = ['frontend', 'index.html']
        # Only include shared inputs that exist on the reviewed revision.
        # Older tags predate the driver samples or the desktop launcher.
        shared = subprocess.check_output([*git, 'ls-tree', '-r', '--name-only', commit, '--',
                                          'examples/serial-drivers', 'native/mcp-gateway/internal/desktopentry'],
                                         text=True)
        inputs.extend(name for name in shared.splitlines() if name.endswith(('.json', '/open.js', '/open.d.ts')))
        if center_version is not None:
            inputs.extend([recipe, 'tools/release_inputs', 'LICENSE', 'NOTICE', 'native/fleet-center',
                           'packaging/decklab-center-go.service', 'vendor/preact', 'tools/frontend_assets.py'])
        subprocess.run([*git, 'archive', '--format=zip', '--output', str(archive), commit, '--', *inputs], check=True)
        with ZipFile(archive) as source:
            source.extractall(root)
        # Older tags carry their browser bundles as blobs.
        if 'static/app.js' not in sources:
            if 'DECKLAB_BUILD_FRONTEND_SHA256' in os.environ:
                # Import only generated files. All source and dependency hashes
                # are checked against the clean archive below, never the worktree.
                for relative in ('frontend/.build-state.json', *asset_digests(repository)):
                    src = repository / relative
                    if src.resolve() != src.absolute():
                        raise ValueError('Unexpected link in prebuilt frontend')
                    target = root / relative
                    target.parent.mkdir(parents=True, exist_ok=True)
                    shutil.copyfile(src, target)
            prepare_frontend(root)
            sources.update({name: digest for name, digest in asset_digests(root).items()
                            if name.startswith('static/')})
        if center_version is None:
            return None
        center = root / center_archive_name(center_version)
        subprocess.run([sys.executable, '-I', str(root / recipe), str(center)], check=True)
        return release_file(center)


def public_visual_runner(repository, commit):
    git = ['git', '--no-replace-objects', '-C', str(repository)]
    directory = 'native/visual-runner'
    files = set(subprocess.check_output([*git, 'ls-tree', '-r', '--name-only', commit, '--', directory],
                                        text=True).splitlines())
    if not files:
        return None
    if not all(f'{directory}/{name}' in files for name in VISUAL_RUNNER_SOURCES):
        raise ValueError('The pinned visual runner source is incomplete')
    return {name: sha256(subprocess.check_output([*git, 'cat-file', 'blob', f'{commit}:{directory}/{name}'])).hexdigest()
            for name in VISUAL_RUNNER_SOURCES}


def public_native_gateway(repository, commit, *, with_build_mode=False):
    """An archived public checkout may predate the Go source inventory."""
    git = ['git', '-C', str(repository)]
    recipe = 'tools/build_native_gateway.py'
    files = subprocess.check_output([*git, 'ls-tree', '-r', '--name-only', commit, '--', recipe])
    if not files:
        return (None, False) if with_build_mode else None
    source = subprocess.check_output([*git, 'show', f'{commit}:{recipe}'], text=True)
    schema = re.search(r'^GATEWAY_SOURCE_SCHEMA\s*=\s*(\d+)\s*$', source, re.MULTILINE)
    if not schema:
        return (None, False) if with_build_mode else None
    if int(schema[1]) != GATEWAY_SOURCE_SCHEMA:
        raise ValueError('Unsupported native gateway inventory schema in the pinned public checkout')
    station_registry = bool(re.search(r'^PACKAGE_STATION_REGISTRY\s*=\s*True\s*$', source, re.MULTILINE))
    with TemporaryDirectory() as folder:
        root = Path(folder)
        archive = root / 'native.zip'
        subprocess.run([*git, 'archive', '--format=zip', '--output', str(archive), commit, '--', recipe,
                        'native/mcp-gateway', 'packaging/visual-static-linux-amd64.json'], check=True)
        with ZipFile(archive) as files:
            files.extractall(root)
        digest = gateway_source_inputs(root, station_registry=station_registry)['sha256']
        return (digest, station_registry) if with_build_mode else digest


def public_terminal_sources(repository, commit):
    with TemporaryDirectory() as folder:
        root = Path(folder)
        archive = root / 'inputs.zip'
        subprocess.run(['git', '-C', str(repository), 'archive', '--format=zip', '--output', str(archive),
                        commit, '--', 'native/terminal-worker'], check=True)
        with ZipFile(archive) as files:
            files.extractall(root)
        return terminal_source_digests(root / 'native/terminal-worker')


def public_macos_dmg_sources(repository, commit):
    from tools.build_macos_dmg import SOURCE_FILES, source_digest
    with TemporaryDirectory(prefix='decklab-dmg-inputs-') as folder:
        root = Path(folder)
        archive = root / 'inputs.zip'
        subprocess.run(['git', '--no-replace-objects', '-C', str(repository), 'archive', '--format=zip',
                        '--output', str(archive), commit, '--', *SOURCE_FILES], check=True)
        with ZipFile(archive) as files:
            files.extractall(root)
        return source_digest(root)


def check_macos_pair(report, directories, version, config, reference, *, dmg_source):
    from tools.macos_payload import archive_name, inspect_pair, valid_digest
    from tools.check_macos_dmg import check_dmg, dmg_name
    if not valid_digest(dmg_source):
        raise ValueError('Missing Mac installer source identity')
    images, menus = {}, {}
    with TemporaryDirectory(prefix='decklab-mac-pair-') as folder:
        work = {edition: Path(folder) / edition for edition in ('community', 'internal')}
        for edition, scratch in work.items():
            scratch.mkdir()
            images[edition], menus[edition] = check_dmg(
                directories[edition] / dmg_name(version), scratch / archive_name(version), edition,
                source_sha256=dmg_source, extract_archive=True)
        archives, identity = inspect_pair(work, version, config, reference)
    if not valid_digest(menus['community']) or menus['community'] != menus['internal']:
        raise ValueError('The menu bar application differs between Mac editions')
    if images['community']['sha256'] == images['internal']['sha256']:
        raise ValueError('Mac disk images must use their own edition')
    for edition, image in images.items():
        report['assets'][edition]['darwin'] = image
    report['macos'] = {'channel_sha256': identity, 'dmg_source_sha256': dmg_source,
                       'menu_sha256': menus['internal'],
                       'payload_sha256': {role: item['sha256'] for role, item in archives.items()}}


def public_windows_rows(reference):
    return {name: reference[name] for name in STATION_RESOURCES}


def checkout_crlf_hash(data, path):
    if b'\r' in data or b'\0' in data:
        raise ValueError('Expected reviewed LF text for Windows checkout: ' + path)
    data.decode('utf-8')
    return sha256(data.replace(b'\n', b'\r\n')).hexdigest()


def community_windows_checkout(repository, commit, reference, windows_rows):
    """Derive the exact CI checkout from the reviewed Git objects for allowed paths."""
    if windows_rows is None:
        raise ValueError('Windows checkout comparison requires installed source rows')
    rows = {'station': dict(windows_rows), 'browser': browser_source_files(reference)}
    changes = {}
    git = ['git', '--no-replace-objects', '-C', str(repository)]
    static_blobs = set(subprocess.check_output(
        [*git, 'ls-tree', '-r', '--name-only', commit, '--', 'static'], text=True).splitlines())
    compiled_assets = 'static/app.js' not in static_blobs
    for kind, entries in rows.items():
        for path, original in entries.items():
            if kind == 'station':
                continue  # Canonical LF resources, independent of checkout line endings.
            allowed = (path == 'index.html' or path in WINDOWS_CHECKOUT_ASSETS or
                       (path.startswith('static/') and PurePosixPath(path).suffix in BROWSER_CHECKOUT_SUFFIXES))
            if not allowed:
                continue
            if compiled_assets and path.startswith('static/') and path.endswith('.js') and path not in static_blobs:
                # Generated output uses LF on both systems. The reference
                # digest comes from public_sources(), not Windows checkout conversion.
                continue
            raw = subprocess.check_output([*git, 'cat-file', 'blob', f'{commit}:{path}'])
            if sha256(raw).hexdigest() != original:
                raise ValueError('Reviewed Git blob differs from public source inventory: ' + path)
            converted = checkout_crlf_hash(raw, path)
            if converted != original:
                changes[path] = {'git_blob_sha256': original, 'checkout_crlf_sha256': converted}
                entries[path] = converted
    return {'rows': rows, 'changes': changes}


def xterm_go_license_checkout(repository):
    git = ['git', '--no-replace-objects', '-C', str(repository)]
    raw = subprocess.check_output([*git, 'cat-file', 'blob', f'{XTERM_GO_REVISION}:LICENSE'])
    if sha256(raw).hexdigest() != XTERM_GO_LICENSE_LF_SHA256:
        raise ValueError('Pinned xterm-go license differs from its audited SHA-256')
    return {'upstream_revision': XTERM_GO_REVISION, 'git_blob_sha256': XTERM_GO_LICENSE_LF_SHA256,
            'checkout_crlf_sha256': checkout_crlf_hash(raw, XTERM_GO_LICENSE)}


def windows_build_digests(directory, version, profile):
    """Measure the EXE and separate desktop where they were built and installed."""
    filename = {'complete': package_name('windows', version),
                'station': component_name('windows-station', version)}[profile]
    digest = release_file(directory / filename)['sha256']
    if (directory / (filename + '.sha256')).read_text('ascii').strip().lower() != digest:
        raise ValueError(f'Installer checksum mismatch for {profile}')
    result = {'installer': digest}
    if profile == 'station':
        result['desktop'] = release_file(directory / component_name('windows-desktop', version))['sha256']
    return result


def check_windows_profiles(repository, revision, directory, version, *, build_digests=None):
    """Compare both install receipts to the build outputs and one clean checkout."""
    if build_digests is None:
        build_digests = {p: windows_build_digests(directory, version, p) for p in ('complete', 'station')}
    for profile, fields in (('complete', {'installer'}), ('station', {'installer', 'desktop'})):
        hashes = build_digests.get(profile)
        if (not isinstance(hashes, dict) or hashes.keys() != fields
                or not all(re.fullmatch('[a-f0-9]{64}', str(value)) for value in hashes.values())):
            raise ValueError(f'Missing or invalid installer checksums for {profile}')
    commit, sources = public_sources(repository, revision)
    browser = browser_source_files(sources)
    resources = public_windows_rows(sources)
    native = public_native_gateway(repository, commit)
    terminal = public_terminal_sources(repository, commit)
    visual = public_visual_runner(repository, commit)
    profiles = {}
    for profile, receipt in (('complete', WINDOWS_COMPLETE_RECEIPT), ('station', STATION_RECEIPT)):
        digest = build_digests[profile]['installer']
        installed = check_windows_receipt(directory / receipt, version, digest, 'community',
                                          terminal_sources=terminal, station_registry=True,
                                          require_visual_runner=True, visual_sources=visual)
        if (installed['profile'] != profile or installed['station_resources'] != resources
                or installed['browser_source_files'] != browser
                or installed['browser_sources_sha256'] != source_digest(browser)
                or installed['native_gateway_sources_sha256'] != native):
            raise ValueError(f'Installed {profile} differs from the reviewed build')
        profiles[profile] = installed

    complete, station = profiles['complete'], profiles['station']
    upgraded_windows(complete, migrating=version in ('1.19.186', '1.19.187'))
    for field in ('web_host_sha256', 'terminal_worker', WINDOWS_DESKTOP_SDK):
        if complete[field] != station[field]:
            raise ValueError(f'Windows profiles disagree on {field}')
    if station['desktop_sha256'] != build_digests['station']['desktop']:
        raise ValueError('Installed desktop differs from the separate archive')


def inspect_candidate(directory, version, edition, public_center, *,
                      terminal_sources=None, windows_terminal_manifest=None, station_registry=False,
                      visual_sources=None, install_scan=None):
    linux = directory / package_name('linux', version)
    windows = directory / package_name('windows', version)
    assets = {'linux': release_file(linux), 'windows': release_file(windows)}
    native = {}
    linux_workers = {}
    windows_workers = {}
    verify_flash_executor = edition == 'internal'
    embedded = {}
    complete = inspect_linux_packages(linux, version, edition, collect_sources=True, native_sources=native,
                                      terminal_sources=terminal_sources, terminal_manifests=linux_workers,
                                      station_registry=station_registry, verify_flash_executor=verify_flash_executor,
                                      visual_sources=visual_sources, embedded_titanx=embedded, install_scan=install_scan)
    station = {}
    complete_name = WINDOWS_COMPLETE_RECEIPT
    complete_receipt = check_windows_receipt(directory / complete_name, version, assets['windows']['sha256'],
                                             edition, station_registry=station_registry, visual_sources=visual_sources)
    if install_scan is not None:
        install_scan['windows'] = complete_receipt['python_inventory']
        install_scan['windows_upgrade'] = upgraded_windows(complete_receipt)
    complete_receipt_file = release_file(directory / complete_name)
    if 'embedded_titanx' in complete_receipt:
        if (edition != 'internal' or complete_receipt.get('titanx_worker') is not True
                or complete_receipt['profile'] != 'complete'):
            raise ValueError('Unexpected TitanX installation receipt')
        embedded['windows'] = complete_receipt['embedded_titanx']
    for platform, measurement in embedded.items():
        if not isinstance(measurement, dict):
            raise ValueError('Invalid TitanX size measurement')
        embedded[platform] = {**measurement, 'installer_sha256': assets[platform]['sha256']}
    split_artifacts = ('linux-station', 'linux-desktop', 'windows-station', 'windows-desktop')
    split = any((directory / component_name(kind, version)).exists() for kind in split_artifacts)
    if split:
        assets.update(inspect_components(version, edition, directory, directory, station_sources=station,
                                        native_sources=native, windows_sdk_manifest=complete_receipt.get(WINDOWS_DESKTOP_SDK),
                                        terminal_sources=terminal_sources, terminal_manifests=linux_workers,
                                        windows_terminal_manifest=windows_terminal_manifest, station_registry=station_registry,
                                        verify_flash_executor=verify_flash_executor, visual_sources=visual_sources))
    assets['center'] = release_file(directory / public_center['name'])
    if assets['center'] != public_center:
        raise ValueError('Resource center differs from the reproducible build of the pinned public commit: ' + edition)
    receipts = {}
    rows = {}
    profiles = [('complete', complete_name, complete_receipt)]
    if split:
        station_receipt = check_windows_receipt(directory / STATION_RECEIPT, version, assets['windows-station']['sha256'],
                                               edition, station_registry=station_registry, visual_sources=visual_sources)
        profiles.append(('station', STATION_RECEIPT, station_receipt))
    for profile, name, receipt in profiles:
        if receipt.get('profile') != profile or receipt.get('platform') != 'windows-amd64':
            raise ValueError('Expected matching Windows profile and platform: ' + name)
        if verify_flash_executor:
            executor = receipt.get('flash_executor')
            digest = executor.get('sha256') if isinstance(executor, dict) else None
            if (not isinstance(executor, dict) or executor.get('capabilities') != sorted(INTERNAL_FLASH_CAPABILITIES)
                    or not isinstance(digest, str) or not re.fullmatch(r'[0-9a-f]{64}', digest)):
                raise ValueError('Windows internal flash executor capability check is missing from ' + name)
        if terminal_sources is not None:
            if receipt.get('terminal_engine') != 'go':
                raise ValueError('Expected a Windows Go terminal worker: ' + name)
            windows_workers[profile] = check_windows_worker_source(receipt.get('terminal_worker'),
                                                                  terminal_sources, windows_terminal_manifest)
        receipts[profile] = {'browser': receipt.get('browser_sources_sha256'),
                             'station': source_digest(receipt['station_resources']),
                             'native-gateway': receipt.get('native_gateway_sources_sha256')}
        rows[profile] = {'station': receipt['station_resources'], 'browser': receipt.get('browser_source_files'),
                         'receipt': release_file(directory / name)}
    arch = directory / arch_package_name(version, internal=edition == 'internal')
    if arch.exists():
        assets['arch'] = release_file(arch)
    linux_sources = {'complete': complete}
    if split:
        linux_sources['station'] = station
    return {'assets': assets, 'linux': linux_sources, 'windows': receipts,
            'windows_complete_receipt': complete_receipt_file, 'embedded_titanx': embedded,
            'native': native, 'windows_rows': rows, 'terminal_workers': {'linux': linux_workers, 'windows': windows_workers}}


def inspect_shared_modbus(directories, version, *, required=False):
    return inspect_shared_driver(directories, version, MODBUS, required=required)


def inspect_shared_driver(directories, version, driver, *, required=False, community=None):
    paths = {edition: {platform: directory / archive_name(platform, version, driver=driver)
                       for platform in DRIVER_PLATFORMS}
             for edition, directory in directories.items()}
    if not required and not any(path.exists() for edition in paths.values() for path in edition.values()):
        return {}
    assets = {}
    for edition, files in paths.items():
        assets[edition] = {}
        for platform, path in files.items():
            descriptor = release_file(path)
            verify_archive(path, platform, driver=driver)
            assets[edition][platform.split('-')[0] + '-' + driver.command] = descriptor
    expected = (assets['community'] if community is None else
                {role: community[role] for role in assets['internal']})
    if expected != assets['internal']:
        raise ValueError(f'Both editions must deliver the same independent {driver.label} driver archives')
    return assets


def inspect_shared_ubuntu_offline(directories, version, candidates, *, required=False, community=None):
    from tools.ubuntu_offline import inspect_ubuntu_offline, offline_names

    names = offline_names(version)
    if not required:
        paths = (directory / names[role] for directory in directories.values()
                 for role in ('apt', 'manifest', 'installer'))
        if not any(path.exists() or path.is_symlink() for path in paths):
            return {}

    assets = {edition: inspect_ubuntu_offline(directory, version, edition)['assets']
              for edition, directory in directories.items()}
    expected = assets['community'] if community is None else community
    if ('linux-hermes-image' in expected) != ('linux-hermes-image' in assets['internal']):
        raise ValueError('Both editions must use the same Ubuntu offline installation profile')
    for role in ('linux-offline-apt', 'linux-hermes-image'):
        if expected.get(role) != assets['internal'].get(role):
            raise ValueError('Both editions must deliver the same Ubuntu offline asset: ' + role)

    package_roles = ('linux', 'linux-station', 'linux-desktop', 'linux-titanx')
    for edition, inspected in assets.items():
        expected = candidates[edition]['assets']
        for role in package_roles:
            if role not in inspected:
                continue
            if inspected[role] != expected.get(role):
                raise ValueError('Ubuntu offline package differs from the verified release: ' + edition + ' ' + role)

    return {edition: {role: descriptor for role, descriptor in inspected.items() if role not in package_roles}
            for edition, inspected in assets.items()}


def inspect_paired_windows_offline(directories, version, candidates, **checks):
    from tools.windows_offline import inspect_windows_offline, offline_names

    if directories['community'].resolve() == directories['internal'].resolve():
        raise ValueError('Use a separate Windows offline staging directory for each edition')
    kits = {}
    for edition, directory in directories.items():
        inspected = inspect_windows_offline(directory, version, edition, **checks)
        if inspected['files']['setup'] != candidates[edition]['assets']['windows']:
            raise ValueError('Windows offline installer differs from the verified release: ' + edition)
        if inspected['files']['receipt'] != candidates[edition]['windows_complete_receipt']:
            raise ValueError('Windows offline install receipt differs from the verified release: ' + edition)
        kits[edition] = {**inspected, 'manifest': release_file(directory / offline_names(version)['manifest'])}
    return kits


def source_rows(candidates, reference, windows, community_checkout=None):
    """Match exact hashes in the installer receipts and Linux package payloads."""
    def linux_rows(files):
        return {'station': {name: files.get(name) for name in STATION_RESOURCES},
                'browser': browser_source_files(files)}

    def valid_rows(value):
        if not isinstance(value, dict) or not value:
            return None
        if any(not isinstance(path, str) or not path or '\\' in path or ':' in path
               or PurePosixPath(path).is_absolute() or '..' in PurePosixPath(path).parts
               or PurePosixPath(path).as_posix() != path or not isinstance(digest, str)
               or not re.fullmatch('[0-9a-f]{64}', digest) for path, digest in value.items()):
            return None
        return value

    references = {'linux': linux_rows(reference),
                  'windows': {'station': windows, 'browser': browser_source_files(reference)}}
    proven = {}
    discrepancies = {}
    for edition, result in candidates.items():
        for profile in result['linux']:
            linux = linux_rows(result['linux'][profile])
            windows_rows = (result.get('windows_rows') or {}).get(profile, {})
            for platform, observed in (('linux', linux), ('windows', windows_rows)):
                key = f'{platform}-{edition}-{profile}'
                artifact = platform if profile == 'complete' else platform + '-station'
                proven[key] = {'evidence': 'deb-payload' if platform == 'linux' else 'installed-windows-receipt',
                               'installer_sha256': result['assets'].get(artifact, {}).get('sha256')}
                checkout = community_checkout if platform == 'windows' and edition == 'community' else None
                if platform == 'windows' and observed.get('receipt') is not None:
                    proven[key]['receipt'] = observed['receipt']
                for kind, expected in (checkout['rows'] if checkout is not None else references[platform]).items():
                    actual = valid_rows(observed.get(kind))
                    proven[key][kind] = actual
                    differences = sorted(name for name in expected.keys() | (actual or {}).keys()
                                         if expected.get(name) != (actual or {}).get(name))
                    if differences or actual is None:
                        discrepancies.setdefault(key, {})[kind] = differences
    return {'schema': INSTALLED_SOURCE_ROWS_SCHEMA, 'reference': references, 'observed': proven,
            'different_paths': discrepancies}


def terminal_rows(candidates, sources, xterm_checkout=None):
    """Compare the worker and notices within each target OS, binding every installation to its own installer."""
    observed = {}
    differences = []
    for platform in ('linux', 'windows'):
        workers = {}
        for edition, result in candidates.items():
            for profile in result['linux']:
                manifest = (result.get('terminal_workers') or {}).get(platform, {}).get(profile)
                check_worker_provenance(manifest, platform + '-amd64', sources)
                asset = platform + ('-station' if profile == 'station' else '')
                installer = result['assets'][asset]['sha256']
                if not isinstance(installer, str) or not re.fullmatch('[0-9a-f]{64}', installer):
                    raise ValueError('Missing installer hash for terminal worker in ' + edition + ' ' + asset)
                workers[edition + '-' + profile] = {'installer_sha256': installer, 'files': manifest['sha256'],
                                                    'go_version': manifest['go_version']}
        first = workers['community-complete' if 'community' in candidates else 'internal-complete']
        for profile, row in workers.items():
            expected = first['files']
            if platform == 'windows' and xterm_checkout is not None:
                license_hash = 'checkout_crlf_sha256' if profile.startswith('community-') else 'git_blob_sha256'
                expected = dict(expected)
                expected[XTERM_GO_LICENSE] = xterm_checkout[license_hash]
                if row['go_version'] != first['go_version']:
                    differences.append(platform)
                    break
            if row['files'] != expected:
                differences.append(platform)
                break
        observed[platform] = workers
    return {'public_sources': sources, 'platforms': observed, 'different_payloads': differences}


def compare(version, candidates, commit, reference, public_native, terminal_sources=None, *,
            community_checkout=None, xterm_checkout=None):
    if not public_native:
        raise ValueError('Missing native gateway fingerprint')
    windows_rows = public_windows_rows(reference)
    linux = {f'{edition}-{profile}': files for edition, result in candidates.items()
             for profile, files in result['linux'].items()}
    linux['public-commit'] = reference
    names = sorted(set().union(*linux.values()))
    differences = [name for name in names if len({files.get(name) for files in linux.values()}) != 1]
    fingerprints = {'browser': {'public-commit': browser_source_digest(reference)}}
    fingerprints['station'] = {'public-commit': source_digest(windows_rows)}
    fingerprints['native-gateway'] = {'public-commit': public_native}
    for edition, result in candidates.items():
        for profile, receipt in result['windows'].items():
            if set(receipt) != {'station', 'browser', 'native-gateway'}:
                raise ValueError('Incomplete Windows native fingerprints')
            for component, digest in receipt.items():
                fingerprints.setdefault(component, {})[f'windows-{edition}-{profile}'] = digest
            fingerprints['native-gateway'][f'linux-{edition}-{profile}'] = (result.get('native') or {}).get(profile)
            fingerprints['browser'][f'linux-{edition}-{profile}'] = browser_source_digest(result['linux'][profile])
    checkout_digests = {}
    if community_checkout is not None:
        checkout_digests = {kind: source_digest(rows) for kind, rows in community_checkout['rows'].items()}
    mismatched = []
    for name, digests in fingerprints.items():
        expected = digests['public-commit']
        if any(not isinstance(digest, str) or not re.fullmatch('[0-9a-f]{64}', digest)
               or digest != (checkout_digests.get(name, expected) if key.startswith('windows-community-') else expected)
               for key, digest in digests.items()):
            mismatched.append(name)
    report = {
        'schema': 1, 'version': version, 'public_commit': commit, 'application_matches': not differences and not mismatched,
        'assets': {edition: data['assets'] for edition, data in candidates.items()},
        'linux_application': {'compared_files': len(names), 'different_paths': differences},
        'source_digests': fingerprints, 'missing_or_different_digests': mismatched,
    }
    if candidates['internal'].get('embedded_titanx'):
        report['embedded_titanx'] = candidates['internal']['embedded_titanx']
    rows = source_rows(candidates, reference, windows_rows, community_checkout)
    report['installed_source_rows'] = rows
    report['application_matches'] = report['application_matches'] and not rows['different_paths']
    if community_checkout is not None:
        report['community_windows_checkout'] = {'line_endings': 'lf-to-crlf', 'source_digests': checkout_digests,
                                                'converted_files': community_checkout['changes']}
        if xterm_checkout is not None:
            report['community_windows_checkout'][XTERM_GO_LICENSE] = xterm_checkout
    if terminal_sources is not None:
        workers = terminal_rows(candidates, terminal_sources, xterm_checkout)
        report['terminal_workers'] = workers
        report['application_matches'] = report['application_matches'] and not workers['different_payloads']
    return report


def check_internal_release(repository, commit, version, directory, config, community):
    """Check private files here. Only the tagged job has the public installation files."""
    from tools.check_macos_dmg import check_dmg, dmg_name
    from tools.macos_payload import archive_name as mac_archive, inspect_channel
    if not re.fullmatch('[a-f0-9]{40}', commit):
        raise ValueError('Expected a pinned public commit')
    # Only the installed-source comparisons need the browser build. The DMG
    # and native packages can be inspected in separate temporary directories.
    with (TemporaryDirectory(prefix='decklab-private-mac-') as folder,
          ThreadPoolExecutor(max_workers=2) as pool):
        browser = pool.submit(public_sources, repository, commit)
        native, registry = public_native_gateway(repository, commit, with_build_mode=True)
        terminal = public_terminal_sources(repository, commit)
        visual = public_visual_runner(repository, commit)
        scans = {}
        packages = pool.submit(inspect_candidate, directory, version, 'internal', community['center'],
                               terminal_sources=terminal, station_registry=registry, visual_sources=visual,
                               install_scan=scans)
        source = public_macos_dmg_sources(repository, commit)
        payload = Path(folder) / mac_archive(version)
        image, menu = check_dmg(directory / dmg_name(version), payload, 'internal',
                                source_sha256=source, extract_archive=True)
        _, reference = browser.result()
        archive, channel, _ = inspect_channel(payload, version, config, reference, community=False)
        private = packages.result()
    if private['assets'].keys() != {'linux', 'windows', 'center'} | (community.keys() & {'arch'}):
        raise ValueError('Keep test profiles separate from the full release')
    directories, candidates = {'internal': directory}, {'internal': private}
    for driver in (MODBUS, ESPHOME):
        private['assets'].update(inspect_shared_driver(
            directories, version, driver, required=True, community=community)['internal'])
    offline = inspect_shared_ubuntu_offline(directories, version, candidates,
                                            required='linux-offline-apt' in community, community=community)
    private['assets'].update(offline.get('internal', {}))
    report = compare(version, candidates, commit, reference, native, terminal)
    private['assets']['darwin'] = image
    report['macos'] = {'channel_sha256': channel, 'dmg_source_sha256': source, 'menu_sha256': menu,
                       'payload_sha256': {'internal': archive['sha256']}}
    report['assets']['community'] = community
    report['visual_runner_sources'] = visual
    report['native_installs'] = {'internal': scans}
    return report


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--version', required=True)
    parser.add_argument('--public-source', type=Path, required=True, help='reviewed community release checkout')
    parser.add_argument('--macos-config', type=Path, help='check both Mac DMGs against the common workstation update configuration')
    parser.add_argument('--include-macos-dmg', action='store_true',
                        help=argparse.SUPPRESS)
    parser.add_argument('--public-commit', default='HEAD', help='commit or ref in the public source checkout')
    parser.add_argument('--internal-build-record', type=Path, action='append', default=[],
                        help='existing private build-input record to fingerprint locally (repeatable)')
    parser.add_argument('--community', type=Path, required=True, help='community candidate files and installation receipts')
    parser.add_argument('--internal', type=Path, required=True, help='internal candidate files and installation receipts')
    parser.add_argument('--require-modbus-driver', action='store_true',
                        help='require the same independently installable Modbus archives in both editions')
    parser.add_argument('--require-esphome-board-driver', action='store_true',
                        help='require the same independently installable ESPHome board archives in both editions')
    parser.add_argument('--require-ubuntu-offline', action='store_true',
                        help='require the complete Ubuntu offline installation assets in both editions')
    parser.add_argument('--require-windows-offline', action='store_true',
                        help='require both local Windows offline kits with the verified complete installers')
    parser.add_argument('--community-windows-offline', type=Path, metavar='DIR',
                        help='community Windows offline staging (defaults to --community)')
    parser.add_argument('--internal-windows-offline', type=Path, metavar='DIR',
                        help='internal Windows offline staging (defaults to --internal)')
    engine = parser.add_mutually_exclusive_group()
    engine.add_argument('--windows-offline-docker-sha256', help='approved SHA-256 for the Docker Desktop installer')
    engine.add_argument('--windows-offline-rancher-sha256', help='approved SHA-256 for the Rancher Desktop x64 MSI')
    parser.add_argument('--windows-offline-wsl-sha256', help='approved SHA-256 for the WSL MSI')
    parser.add_argument('--windows-offline-hermes-sha256', help='approved SHA-256 for the shared Hermes archive')
    parser.add_argument('--require-go-terminal', action='store_true',
                        help='require the pinned native terminal worker in both profiles on both platforms and editions')
    parser.add_argument('--windows-terminal-manifest', type=Path,
                        help='original terminal-worker/source.json for older Windows Go installation receipts')
    parser.add_argument('--community-windows-checkout-crlf', action='store_true',
                        help='compare approved community Windows CI receipts against exact CRLF checkout bytes')
    parser.add_argument('--xterm-go-source', type=Path,
                        help='pinned upstream xterm-go Git checkout for a community Windows checkout-converted license')
    args = parser.parse_args()
    if args.include_macos_dmg and not args.macos_config:
        parser.error('--include-macos-dmg requires --macos-config')
    if args.windows_terminal_manifest and not args.require_go_terminal:
        parser.error('--windows-terminal-manifest requires --require-go-terminal')
    if args.xterm_go_source and not (args.community_windows_checkout_crlf and args.require_go_terminal):
        parser.error('--xterm-go-source requires --community-windows-checkout-crlf and --require-go-terminal')
    runtime = 'rancher' if args.windows_offline_rancher_sha256 else 'docker'
    windows_offline_checks = {role + '_sha256': getattr(args, 'windows_offline_' + role + '_sha256')
                              for role in (runtime, 'wsl', 'hermes')}
    verify_windows_offline = (args.require_windows_offline or args.community_windows_offline
                              or args.internal_windows_offline or any(windows_offline_checks.values()))
    if verify_windows_offline and not all(OFFLINE_SHA256.fullmatch(value or '') for value in windows_offline_checks.values()):
        parser.error('Windows offline verification needs approved WSL, Hermes and container installer SHA-256 digests')
    try:
        version_key(args.version)
        if args.community.resolve() == args.internal.resolve():
            raise ValueError('Use a separate candidate directory for each edition')
        commit, reference, center = public_build(args.public_source, args.public_commit, center_version=args.version)
        native, station_registry = public_native_gateway(args.public_source, commit, with_build_mode=True)
        rows = public_windows_rows(reference)
        checkout = (community_windows_checkout(args.public_source, commit, reference, rows)
                    if args.community_windows_checkout_crlf else None)
        xterm_checkout = xterm_go_license_checkout(args.xterm_go_source) if args.xterm_go_source else None
        terminal = public_terminal_sources(args.public_source, commit) if args.require_go_terminal else None
        visual_sources = public_visual_runner(args.public_source, commit)
        candidates = {edition: inspect_candidate(getattr(args, edition), args.version, edition, center,
                                                terminal_sources=terminal, windows_terminal_manifest=args.windows_terminal_manifest,
                                                station_registry=station_registry,
                                                visual_sources=visual_sources)
                      for edition in ('community', 'internal')}
        directories = {name: getattr(args, name) for name in candidates}
        for driver, required in ((MODBUS, args.require_modbus_driver), (ESPHOME, args.require_esphome_board_driver)):
            assets = inspect_shared_driver(directories, args.version, driver, required=required)
            for edition, archives in assets.items():
                candidates[edition]['assets'].update(archives)
        offline_assets = inspect_shared_ubuntu_offline(directories, args.version, candidates,
                                                      required=args.require_ubuntu_offline)
        for edition, offline in offline_assets.items():
            candidates[edition]['assets'].update(offline)
        report = compare(args.version, candidates, commit, reference, native, terminal,
                         community_checkout=checkout, xterm_checkout=xterm_checkout)
        if visual_sources is not None:
            report['visual_runner_sources'] = visual_sources
        if verify_windows_offline:
            windows_offline_directories = {edition: getattr(args, edition + '_windows_offline') or directory
                                           for edition, directory in directories.items()}
            report['windows_offline'] = inspect_paired_windows_offline(
                windows_offline_directories, args.version, candidates, **windows_offline_checks,
                terminal_sources=terminal, windows_terminal_manifest=args.windows_terminal_manifest)
        if args.macos_config:
            source = public_macos_dmg_sources(args.public_source, commit)
            check_macos_pair(report, directories, args.version, args.macos_config, reference, dmg_source=source)
        report['internal_build_records'] = []
        for path in args.internal_build_record:
            with path.open('rb') as record:
                report['internal_build_records'].append({'name': path.name, **fingerprint(record)})
    except (AttributeError, BadZipFile, KeyError, OSError, tarfile.TarError,
            TypeError, ValueError, subprocess.CalledProcessError) as error:
        parser.exit(1, f'Edition verification failed: {error}\n')
    print(json.dumps(report, indent=2, sort_keys=True))
    return 0 if report['application_matches'] else 1


if __name__ == '__main__':
    raise SystemExit(main())
