"""Check both editions' release candidates and compare their shipped application code offline."""
import argparse
from hashlib import sha256
from io import BytesIO
import json
from pathlib import Path, PurePosixPath
import re
import subprocess
import sys
import tarfile
from tempfile import TemporaryDirectory
from zipfile import BadZipFile, ZipFile

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
from decklab_core.updates import component_name, package_name, version_key
from tools.build_go_fleet_center import archive_name as center_archive_name
from tools.build_modbus_driver import ESPHOME, MODBUS, PLATFORMS as DRIVER_PLATFORMS, archive_name, verify_archive
from tools.build_native_gateway import GATEWAY_SOURCE_SCHEMA, gateway_source_inputs
from tools.build_terminal_worker import (XTERM_GO_REVISION, check_windows_worker_source, check_worker_provenance,
                                         terminal_source_digests)
from tools.build_visual_runner import BUILD_SOURCES as VISUAL_RUNNER_SOURCES
from tools.frontend_assets import asset_digests, prepare_frontend
from tools.install_components import INTERNAL_FLASH_CAPABILITIES
from tools.verify_release import (STATION_RECEIPT, WINDOWS_DESKTOP_SDK, browser_source_digest, browser_source_files,
                                  check_windows_receipt, fingerprint, inspect_complete_web_pair, inspect_components, inspect_linux_packages,
                                  read_web_predecessors, release_file, source_digest)
from tools.windows_app_sources import ENTRY_MODULES, INSTALLED_SOURCE_ROWS_SCHEMA
from tools.native_station_assets import BROWSER, STATION_RESOURCES, client_source
from tools.windows_frozen_inputs import NODE_SCRIPTS
from tools.windows_offline import RECEIPT as WINDOWS_COMPLETE_RECEIPT, SHA256 as OFFLINE_SHA256


LEGACY_WINDOWS_CHECKOUT_ASSETS = frozenset(('vendor/addon-fit.js', 'vendor/xterm.css', 'vendor/xterm.js'))
BROWSER_CHECKOUT_SUFFIXES = frozenset(('.css', '.js', '.sh', '.svg', '.txt'))
XTERM_GO_LICENSE = 'xterm-go-LICENSE'
# gitpod-io/xterm-go LICENSE at XTERM_GO_REVISION, before any checkout conversion.
XTERM_GO_LICENSE_LF_SHA256 = 'e625cb3be4cc70b4d7555ad71e0fb4a1485c3020e82a9763de711658e00f939d'


def public_sources(repository, revision):
    """Read committed objects, even when the supplied checkout contains local edits."""
    git = ['git', '-C', str(repository)]
    root = subprocess.check_output([*git, 'rev-parse', '--show-toplevel'], text=True).strip()
    if repository.resolve() != Path(root).resolve():
        raise ValueError('Public source must be the root of its own checkout')
    commit = subprocess.check_output([*git, 'rev-parse', '--verify', '--end-of-options', revision + '^{commit}'],
                                     text=True).strip()
    native = bool(subprocess.check_output([*git, 'ls-tree', '--name-only', commit, '--',
                                            'tools/native_station_assets.py']))
    windows = {name + '.py' for name in ENTRY_MODULES}
    inputs = list(BROWSER) if native else sorted(windows | {'decklab.py', 'index.html', 'decklab_core', 'static', 'vendor'})
    sources = {}
    with subprocess.Popen([*git, 'archive', '--format=tar', commit, '--', *inputs],
                          stdout=subprocess.PIPE) as process:
        with tarfile.open(fileobj=process.stdout, mode='r|') as archive:
            for item in archive:
                if item.isfile():
                    sources[item.name] = fingerprint(archive.extractfile(item))['sha256']
        if process.wait():
            raise ValueError('Could not read the pinned public source')
    # Older tags carry their browser bundles as blobs. New tags carry the
    # locked TypeScript build and are checked against a fresh build of it.
    if 'static/app.js' not in sources:
        with TemporaryDirectory(prefix='decklab-public-frontend-') as folder:
            root = Path(folder)
            contents = subprocess.check_output([*git, 'archive', '--format=zip', commit, '--',
                                                'frontend', 'index.html'])
            with ZipFile(BytesIO(contents)) as archive:
                archive.extractall(root)
            prepare_frontend(root)
            sources.update({name: digest for name, digest in asset_digests(root).items()
                            if name.startswith('static/')})
    python = {name: digest for name, digest in sources.items()
              if name in windows or name.startswith('decklab_core/') and name.endswith('.py')}
    if native:
        # The installed application is a Go binary. Its separately distributed
        # resources come from the same pinned revision on both platforms.
        def blob(name):
            return subprocess.check_output([*git, 'cat-file', 'blob', f'{commit}:{name}'])
        for name in STATION_RESOURCES:
            if name == 'mcp-catalog.json':
                sources[name] = json.loads(blob('tests/contracts/station-contract.json'))['catalog_sha256']
            elif name == 'client-downloads.json':
                text = blob('decklabctl.py').decode('utf-8').replace('\r\n', '\n')
                sources[name] = sha256(client_source(text)).hexdigest()
            else:
                sources[name] = sha256(blob(name).replace(b'\r\n', b'\n')).hexdigest()
    else:
        del sources['decklab_windows.py']  # Windows-only executable entry point.
    # Keep Go provenance out of the exact browser/Python payload map used
    # to compare old packages. Independent Web review consumes it separately.
    if subprocess.check_output([*git, 'ls-tree', '--name-only', commit, '--', 'tools/native_web_assets.py']):
        from tools.native_web_assets import WebSources
        sources = WebSources(sources)
        sources.native_gateway = public_native_gateway(repository, commit)
    return commit, sources, None if native else source_digest(python)


def build_public_center(repository, commit, version):
    with TemporaryDirectory() as folder:
        root = Path(folder)
        archive = root / 'source.zip'
        git = ['git', '-C', str(repository)]
        native_recipe = 'tools/build_go_fleet_center.py'
        native = bool(subprocess.check_output([*git, 'ls-tree', '--name-only', commit, '--', native_recipe]).strip())
        recipe = native_recipe if native else 'tools/build_fleet_center.py'
        inputs = [recipe, 'decklab_core', 'LICENSE', 'NOTICE']
        if native:
            inputs.extend(['native/fleet-center', 'packaging/decklab-center-go.service'])
        if not native or not subprocess.check_output([*git, 'ls-tree', '--name-only', commit, '--',
                                                     'native/fleet-center/ui/index.html']).strip():
            inputs.append('decklab_fleet')
        preact = 'vendor/preact'
        if subprocess.check_output([*git, 'ls-tree', '--name-only', commit, '--', preact]).strip():
            inputs.append(preact)
        if native or not subprocess.check_output([*git, 'ls-tree', '--name-only', commit, '--', 'decklab_fleet/ui/app.js']):
            inputs.extend(['frontend', 'index.html', 'tools/frontend_assets.py'])
        subprocess.run([*git, 'archive', '--format=zip', '--output', str(archive), commit, *inputs], check=True)
        with ZipFile(archive) as source:
            source.extractall(root)
        center = root / (center_archive_name(version) if native else f'decklab-center-{version}.pyz')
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


def public_windows_rows(repository, commit, reference):
    """Release snapshots predating source rows retain aggregate verification."""
    git = ['git', '-C', str(repository)]
    if 'mcp-catalog.json' in reference:
        return {name: reference[name] for name in STATION_RESOURCES}
    recipe = 'tools/windows_app_sources.py'
    if not subprocess.check_output([*git, 'ls-tree', '-r', '--name-only', commit, '--', recipe]):
        return None
    source = subprocess.check_output([*git, 'show', f'{commit}:{recipe}'], text=True)
    schema = re.search(r'^INSTALLED_SOURCE_ROWS_SCHEMA\s*=\s*(\d+)\s*$', source, re.MULTILINE)
    if not schema:
        return None
    if int(schema[1]) != INSTALLED_SOURCE_ROWS_SCHEMA:
        raise ValueError('Unsupported installed source row schema in the pinned public checkout')
    windows_entries = {name + '.py' for name in ENTRY_MODULES}
    sources = {name: digest for name, digest in reference.items()
               if name in windows_entries or name.startswith('decklab_core/') and name.endswith('.py')}
    entry = subprocess.check_output([*git, 'show', f'{commit}:decklab_windows.py'])
    sources['decklab_windows.py'] = fingerprint(BytesIO(entry))['sha256']
    return sources


def checkout_crlf_hash(data, path):
    if b'\r' in data or b'\0' in data:
        raise ValueError('Expected reviewed LF text for Windows checkout: ' + path)
    data.decode('utf-8')
    return sha256(data.replace(b'\n', b'\r\n')).hexdigest()


def community_windows_checkout(repository, commit, reference, windows_rows):
    """Derive the exact CI checkout from the reviewed Git objects for allowed paths."""
    if windows_rows is None:
        raise ValueError('Windows checkout comparison requires installed source rows')
    windows_entries = {name + '.py' for name in ENTRY_MODULES}
    source = 'station' if 'mcp-catalog.json' in reference else 'python'
    rows = {source: dict(windows_rows), 'browser': browser_source_files(reference)}
    changes = {}
    git = ['git', '--no-replace-objects', '-C', str(repository)]
    static_blobs = set(subprocess.check_output(
        [*git, 'ls-tree', '-r', '--name-only', commit, '--', 'static'], text=True).splitlines())
    compiled_assets = 'static/app.js' not in static_blobs
    for kind, entries in rows.items():
        for path, original in entries.items():
            if kind == 'station':
                continue  # Canonical LF resources, independent of checkout line endings.
            if kind == 'python':
                allowed = path in windows_entries or (path.startswith('decklab_core/') and path.endswith('.py'))
            else:
                allowed = (path == 'index.html' or path in LEGACY_WINDOWS_CHECKOUT_ASSETS or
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


def inspect_candidate(directory, version, edition, public_center, *, collect_native=False, collect_rows=False,
                      terminal_sources=None, windows_terminal_manifest=None, station_registry=False,
                      require_web_components=False, web_source_digests=None, web_predecessors=None,
                      visual_sources=None):
    linux = directory / package_name('linux', version)
    windows = directory / package_name('windows', version)
    assets = {'linux': release_file(linux), 'windows': release_file(windows)}
    native = {} if collect_native else None
    linux_workers = {}
    windows_workers = {}
    verify_flash_executor = edition == 'internal'
    complete = inspect_linux_packages(linux, version, edition, collect_sources=True, native_sources=native,
                                      terminal_sources=terminal_sources, terminal_manifests=linux_workers,
                                      station_registry=station_registry, verify_flash_executor=verify_flash_executor,
                                      visual_sources=visual_sources)
    station = {}
    complete_name = WINDOWS_COMPLETE_RECEIPT
    complete_receipt = check_windows_receipt(directory / complete_name, version, assets['windows']['sha256'],
                                             edition, station_registry=station_registry, visual_sources=visual_sources)
    complete_receipt_file = release_file(directory / complete_name)
    split_artifacts = ('linux-station', 'linux-desktop', 'windows-station', 'windows-desktop')
    split = any((directory / component_name(kind, version)).exists() for kind in split_artifacts)
    if split:
        assets.update(inspect_components(version, edition, directory, directory, station_sources=station,
                                        native_sources=native, windows_sdk_manifest=complete_receipt.get(WINDOWS_DESKTOP_SDK),
                                        terminal_sources=terminal_sources, terminal_manifests=linux_workers,
                                        windows_terminal_manifest=windows_terminal_manifest, station_registry=station_registry,
                                        require_web_components=require_web_components, web_source_digests=web_source_digests,
                                        web_predecessors=web_predecessors, verify_flash_executor=verify_flash_executor,
                                        visual_sources=visual_sources))
    else:
        for platform in ('linux', 'windows'):
            assets.update(inspect_complete_web_pair(directory, version, edition, platform,
                                                     required=require_web_components,
                                                     predecessor=(web_predecessors or {}).get(platform),
                                                     source_digests=web_source_digests))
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
        receipts[profile] = {'browser': receipt.get('browser_sources_sha256')}
        if receipt.get('web_runtime') == 'go-v1':
            receipts[profile]['station'] = source_digest(receipt['station_resources'])
            if collect_rows:
                rows[profile] = {'station': receipt['station_resources'],
                                 'browser': receipt.get('browser_source_files'),
                                 'receipt': release_file(directory / name)}
        else:
            receipts[profile]['python'] = receipt.get('application_sources_sha256')
        if collect_native:
            receipts[profile]['native-gateway'] = receipt.get('native_gateway_sources_sha256')
        if collect_rows and receipt.get('web_runtime') != 'go-v1' and type(receipt.get('installed_source_rows_schema')) is int \
                and receipt['installed_source_rows_schema'] == INSTALLED_SOURCE_ROWS_SCHEMA:
            rows[profile] = {'python': receipt.get('application_source_files'),
                             'browser': receipt.get('browser_source_files'),
                             'receipt': release_file(directory / name)}
    linux_sources = {'complete': complete}
    if split:
        linux_sources['station'] = station
    return {'assets': assets, 'linux': linux_sources, 'windows': receipts,
            'windows_complete_receipt': complete_receipt_file,
            'native': native, 'windows_rows': rows, 'terminal_workers': {'linux': linux_workers, 'windows': windows_workers}}


def inspect_shared_modbus(directories, version, *, required=False):
    return inspect_shared_driver(directories, version, MODBUS, required=required)


def inspect_shared_driver(directories, version, driver, *, required=False):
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
    if assets['community'] != assets['internal']:
        raise ValueError(f'Both editions must deliver the same independent {driver.label} driver archives')
    return assets


def inspect_shared_ubuntu_offline(directories, version, candidates, *, required=False):
    from tools.ubuntu_offline import inspect_ubuntu_offline, offline_names

    names = offline_names(version)
    if not required:
        paths = (directory / names[role] for directory in directories.values()
                 for role in ('apt', 'manifest', 'installer'))
        if not any(path.exists() or path.is_symlink() for path in paths):
            return {}

    assets = {edition: inspect_ubuntu_offline(directory, version, edition)['assets']
              for edition, directory in directories.items()}
    if ('linux-hermes-image' in assets['community']) != ('linux-hermes-image' in assets['internal']):
        raise ValueError('Both editions must use the same Ubuntu offline installation profile')
    for role in ('linux-offline-apt', 'linux-hermes-image'):
        if assets['community'].get(role) != assets['internal'].get(role):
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
    native = 'mcp-catalog.json' in reference

    def linux_rows(files):
        if native:
            return {'station': {name: files.get(name) for name in STATION_RESOURCES},
                    'browser': browser_source_files(files)}
        return {'python': {name: digest for name, digest in files.items() if name.endswith('.py')
                           and (name.startswith('decklab_core/') or '/' not in name)},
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
                  'windows': {('station' if native else 'python'): windows, 'browser': browser_source_files(reference)}}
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
        for edition in ('community', 'internal'):
            result = candidates[edition]
            for profile in result['linux']:
                manifest = (result.get('terminal_workers') or {}).get(platform, {}).get(profile)
                check_worker_provenance(manifest, platform + '-amd64', sources)
                asset = platform + ('-station' if profile == 'station' else '')
                installer = result['assets'][asset]['sha256']
                if not isinstance(installer, str) or not re.fullmatch('[0-9a-f]{64}', installer):
                    raise ValueError('Missing installer hash for terminal worker in ' + edition + ' ' + asset)
                workers[edition + '-' + profile] = {'installer_sha256': installer, 'files': manifest['sha256'],
                                                    'go_version': manifest['go_version']}
        first = workers['community-complete']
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


def compare(version, candidates, commit, reference, windows_python, public_native=None, windows_rows=None,
            terminal_sources=None, *, community_checkout=None, xterm_checkout=None):
    if terminal_sources is not None:
        # The pinned public source also contains server-side JS for rebuilding a legacy Node package.
        reference = {name: digest for name, digest in reference.items() if name not in NODE_SCRIPTS}
    linux = {f'{edition}-{profile}': files for edition, result in candidates.items()
             for profile, files in result['linux'].items()}
    linux['public-commit'] = reference
    names = sorted(set().union(*linux.values()))
    differences = [name for name in names if len({files.get(name) for files in linux.values()}) != 1]
    fingerprints = {'browser': {'public-commit': browser_source_digest(reference)}}
    native = 'mcp-catalog.json' in reference
    if native:
        if not public_native or not windows_rows:
            raise ValueError('Missing native gateway or station resource fingerprints')
        fingerprints['station'] = {'public-commit': source_digest({k: reference[k] for k in STATION_RESOURCES})}
    else:
        fingerprints['python'] = {'public-commit': windows_python}
    if public_native is not None:
        fingerprints['native-gateway'] = {'public-commit': public_native}
    for edition, result in candidates.items():
        for profile, receipt in result['windows'].items():
            if native and set(receipt) != {'station', 'browser', 'native-gateway'}:
                raise ValueError('Incomplete Windows native fingerprints')
            for component, digest in receipt.items():
                fingerprints.setdefault(component, {})[f'windows-{edition}-{profile}'] = digest
            if public_native is not None:
                fingerprints['native-gateway'][f'windows-{edition}-{profile}'] = receipt.get('native-gateway')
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
    if windows_rows is not None:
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


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--version', required=True)
    parser.add_argument('--public-source', type=Path, required=True, help='reviewed community release checkout')
    parser.add_argument('--public-commit', default='HEAD', help='commit or ref in the public source checkout')
    parser.add_argument('--internal-build-record', type=Path, action='append', default=[],
                        help='existing private build-input record to fingerprint locally (repeatable)')
    parser.add_argument('--community', type=Path, required=True, help='community candidate files and installation receipts')
    parser.add_argument('--internal', type=Path, required=True, help='internal candidate files and installation receipts')
    parser.add_argument('--require-modbus-driver', action='store_true',
                        help='require the same independently installable Modbus archives in both editions')
    parser.add_argument('--require-esphome-board-driver', action='store_true',
                        help='require the same independently installable ESPHome board archives in both editions')
    parser.add_argument('--require-web-components', action='store_true',
                        help='require independent Web components for both platforms in both editions')
    for edition in ('community', 'internal'):
        parser.add_argument('--' + edition + '-web-predecessor', type=Path, action='append', default=[],
                            help='earlier-base Web receipt for this edition (repeatable)')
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
    if args.windows_terminal_manifest and not args.require_go_terminal:
        parser.error('--windows-terminal-manifest requires --require-go-terminal')
    if args.xterm_go_source and not (args.community_windows_checkout_crlf and args.require_go_terminal):
        parser.error('--xterm-go-source requires --community-windows-checkout-crlf and --require-go-terminal')
    if (args.community_web_predecessor or args.internal_web_predecessor) and not args.require_web_components:
        parser.error('Web predecessor receipts require --require-web-components')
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
        commit, reference, python = public_sources(args.public_source, args.public_commit)
        web_predecessors = {edition: read_web_predecessors(getattr(args, edition + '_web_predecessor'),
                                                          args.version, edition, commit)
                            for edition in ('community', 'internal')}
        center = build_public_center(args.public_source, commit, args.version)
        native, station_registry = public_native_gateway(args.public_source, commit, with_build_mode=True)
        rows = public_windows_rows(args.public_source, commit, reference)
        checkout = (community_windows_checkout(args.public_source, commit, reference, rows)
                    if args.community_windows_checkout_crlf else None)
        xterm_checkout = xterm_go_license_checkout(args.xterm_go_source) if args.xterm_go_source else None
        terminal = public_terminal_sources(args.public_source, commit) if args.require_go_terminal else None
        visual_sources = public_visual_runner(args.public_source, commit)
        candidates = {edition: inspect_candidate(getattr(args, edition), args.version, edition, center,
                                                collect_native=native is not None, collect_rows=rows is not None,
                                                terminal_sources=terminal, windows_terminal_manifest=args.windows_terminal_manifest,
                                                station_registry=station_registry,
                                                require_web_components=args.require_web_components,
                                                web_source_digests=reference, web_predecessors=web_predecessors[edition],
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
        report = compare(args.version, candidates, commit, reference, python, native, rows, terminal,
                         community_checkout=checkout, xterm_checkout=xterm_checkout)
        if visual_sources is not None:
            report['visual_runner_sources'] = visual_sources
        if any(web_predecessors.values()):
            report['web_predecessors'] = web_predecessors
        if verify_windows_offline:
            windows_offline_directories = {edition: getattr(args, edition + '_windows_offline') or directory
                                           for edition, directory in directories.items()}
            report['windows_offline'] = inspect_paired_windows_offline(
                windows_offline_directories, args.version, candidates, **windows_offline_checks,
                terminal_sources=terminal, windows_terminal_manifest=args.windows_terminal_manifest)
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
