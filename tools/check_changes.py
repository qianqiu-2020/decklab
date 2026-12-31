"""Run a first pass on edited packages. The complete CI suites still run before release."""
import argparse
import os
from pathlib import Path, PurePosixPath
import shlex
import shutil
import subprocess
import sys


ROOT = Path(__file__).resolve().parents[1]
PYTHON = sys.executable
GO_MODULES = {'native/mcp-gateway', 'native/fleet-center', 'native/desktop-worker', 'native/macusb'}
STATION_TIMEOUT = '15m'
STATION_BUILD = ('-tags', 'decklab_registry_slice', '-modfile=registry-slice.mod')
STATION = ('-timeout=' + STATION_TIMEOUT, *STATION_BUILD)
# Local Go checks keep their test cache. CI further splits each half.
CONNECTION_TESTS = '^Test(Batch|Slot|Identify|Alias|Hardware|ResolvedBoard|Serial|Collector|EEPROM|ManagedPort|USB|Terminal|Interactive|ChannelLease|Desktop|Remote)'
WEB_SUITES = ('frontend', 'share', 'image-store', 'desktop', 'browser-process')
FRONTEND_SUITES = ('desktop-entry', 'serial-progress', 'board-control', 'board-links', 'flashing', 'device-order',
                   'i18n', 'session-list', 'station-plan', 'station-status')
MAC_RELEASE_TESTS = ('test_macos_dmg.py', 'test_macos_community.py', 'test_macos_payload.py', 'test_check_release_editions.py',
                     'test_verify_release.py', 'test_publish_release.py', 'test_check_published_editions.py')
MAC_BUILD_TESTS = {
    'tools/build_macos_dmg.py': MAC_RELEASE_TESTS,
    'tools/macos_community.py': MAC_RELEASE_TESTS,
    'tools/check_macos_dmg.py': MAC_RELEASE_TESTS,
    'tools/macos_payload.py': MAC_RELEASE_TESTS,
    'tools/macos_install.py': ('test_macos_install.py',),
    'tools/package_docs.py': ('test_package_docs.py', 'test_macos_install.py'),
    'tools/macos_cases.py': ('test_macos_cases.py',),
    'tools/check_macos_cases.py': ('test_macos_cases.py',),
    'tools/build_visual_runner.py': ('test_macos_cases.py',),
    'tools/build_macos_desktop.py': ('test_macos_desktop.py', 'test_desktop_runtime_package.py'),
    'tools/build_desktop_worker.py': ('test_desktop_runtime_package.py', 'test_native_desktop_worker.py'),
    'tools/package_desktop_runtime.py': ('test_desktop_runtime_package.py',),
    'tools/build_modbus_driver.py': ('test_modbus_driver_package.py', 'test_verify_release.py',
                                     'test_check_release_editions.py'),
    'tools/stage_platform_tools.py': ('test_macos_platform_tools.py', 'test_verify_release.py'),
}


def changes(root, base):
    def git(*args):
        return subprocess.check_output(['git', *args], cwd=root)

    revision = git('rev-parse', '--verify', '--end-of-options', base + '^{commit}').decode().strip()
    # A move can affect both the original and the destination package.
    tracked = git('diff', '--name-only', '--no-renames', '-z', revision, '--')
    new = git('ls-files', '-z', '--others', '--exclude-standard')
    return revision, {os.fsdecode(name) for name in (tracked + new).split(b'\0') if name}


def plan(root, paths):
    commands, unhandled = [], []
    modules, suites, web = {}, set(), set()
    typecheck = docs = contract = workflows = False
    for name in sorted(paths):
        path = PurePosixPath(name)
        module = '/'.join(path.parts[:2])
        if (name.startswith(('native/mcp-gateway/internal/stationca/', 'native/mcp-gateway/cmd/check-station-ca/'))
                or name in ('tools/build_deb.py', 'packaging/postinst', 'packaging/install-station-ca.sh',
                            'packaging/decklab-windows.iss', 'tools/build_macos.py')):
            suites.add('test_station_ca.py')
        if module in GO_MODULES and path.suffix in ('.go', '.mod', '.sum', '.c', '.h'):
            packages = modules.setdefault(module, set())
            if module == 'native/macusb' and 'testdata' in path.parts:
                # The C fixture is an input to a subprocess test, outside Go's test cache.
                packages.add('.')
                if path.suffix == '.go':
                    packages.add('./' + path.parent.relative_to(module).as_posix())
            elif path.suffix in ('.mod', '.sum') or not any((root / path.parent).glob('*.go')):
                packages.add('./...')
            else:
                package = path.parent.relative_to(module).as_posix()
                packages.add('.' if package == '.' else './' + package)
            contract |= module == 'native/mcp-gateway'
            if name.startswith(('native/mcp-gateway/internal/usbstat/',
                                'native/mcp-gateway/internal/serialdriver/', 'native/mcp-gateway/internal/stationexec/')):
                suites.add('test_package.py')
        elif path.parent == PurePosixPath('examples/serial-drivers') and path.suffix == '.json':
            modules.setdefault('native/mcp-gateway', set()).add('./internal/serialdriver')
            web.update(WEB_SUITES)
        elif name == 'native/mcp-gateway/internal/stationflash/import.sha256':
            modules.setdefault(module, set()).add('./internal/stationflash')
            suites.update(('test_package.py', 'test_macos.py', 'test_macos_payload.py'))
        elif name.startswith('tools/rapidgzip/importer/') and path.suffix in ('.go', '.py'):
            suites.update(('test_macos.py', 'test_macos_payload.py'))
        elif name == 'native/mcp-gateway/internal/stationweb/login.html':
            modules.setdefault(module, set()).add('./internal/stationweb')
        elif name == '.gitattributes':
            suites.update(('test_frontend_assets.py', 'test_windows_build_env.py', 'test_windows_native.py'))
        elif name.startswith('native/mcp-gateway/internal/desktopentry/open.'):
            modules.setdefault(module, set()).add('./internal/stationweb')
            web.add('frontend')
            typecheck = True
            suites.update(('test_frontend_assets.py', 'test_native_gateway.py'))
        elif name == 'native/mcp-gateway/mcp-catalog.json' or name.startswith('tests/contracts/'):
            contract = True
        elif (name.startswith(('frontend/', 'static/', 'tests/frontend-fixtures/'))
              or name in ('index.html', 'tests/browser_assets.js', 'tests/preact-dom.js')):
            web.update(WEB_SUITES)
            typecheck |= name.startswith('tests/frontend-fixtures/') or name == 'frontend/tsconfig.tests.json'
        elif (path.parent == PurePosixPath('tests') and name.endswith('.test.js')
              and path.name.removesuffix('.test.js') in WEB_SUITES + FRONTEND_SUITES):
            if (root / path).is_file():
                web.add(path.name.removesuffix('.test.js'))
            else:
                web.update(WEB_SUITES)
                unhandled.append(name)
        elif name in ('.github/workflows/release.yml', '.github/workflows/ci.yml',
                      '.github/workflows/windows-installer.yml', '.github/workflows/macos-installer.yml'):
            workflows |= bool(shutil.which('actionlint'))
            suites.update(('test_publish_release.py', 'test_verify_release.py'))
            if name == '.github/workflows/ci.yml':
                suites.update(('test_ci_station.py', 'test_check_changes.py'))
            if name == '.github/workflows/windows-installer.yml':
                suites.add('test_ci_windows_upgrade.py')
            if name == '.github/workflows/macos-installer.yml':
                suites.update(MAC_RELEASE_TESTS)
        elif name.startswith(('.github/workflows/', '.github/actions/')) and shutil.which('actionlint'):
            workflows = True
        elif name.endswith('.md'):
            docs = True
            if name.startswith('docs/') or name.startswith('README'):
                suites.add('test_package_docs.py')
        elif name == 'rescue.sh':
            commands.append(('bash', '-n', name))
        elif name in ('tools/release_inputs/station_ca.py', 'tests/station_ca_fixture.py'):
            suites.update(('test_station_ca.py', 'test_package.py', 'test_windows_native.py',
                           'test_macos.py', 'test_macos_payload.py', 'test_verify_release.py'))
        elif name.startswith('packaging/arch/'):
            suites.add('test_arch_package.py')
        elif name in ('tools/build_deb.py', 'packaging/postinst', 'packaging/install-station-ca.sh',
                      'packaging/prerm', 'packaging/postrm'):
            suites.update(('test_arch_package.py', 'test_package.py', 'test_deb_archive.py'))
        elif name in ('packaging/decklab.desktop', 'packaging/decklab-tray', 'packaging/decklab-tray.desktop',
                      'tests/ubuntu/tray_panel.py'):
            suites.update(('test_package.py', 'test_ubuntu_tray.py'))
        elif (name.startswith('packaging/flash-components/') or name in (
                'tests/fixtures/deckmedia_mock.c', 'tools/build_ram_loaders.py', 'tools/package_flash_loaders.py')):
            suites.update(('test_flash_loaders.py', 'test_install_components.py', 'test_prepared_loaders.py',
                           'test_removable_loader.py', 'test_check_flash_release.py', 'test_package_docs.py'))
            if name.startswith('packaging/flash-components/macos/'):
                suites.add('test_macos.py')
                modules.setdefault('native/macusb', set()).add('.')
        elif name in ('tools/build_windows.ps1', 'tools/build_windows_installer.ps1',
                      'tools/stage_windows_native.py', 'packaging/windows-station-ca.ps1'):
            suites.update(('test_station_ca.py', 'test_windows_build_env.py', 'test_windows_native.py'))
        elif name in ('packaging/decklab-windows.iss', 'packaging/windows-shortcuts.iss',
                      'tools/test_windows_installer.ps1', 'tools/test_windows_shortcuts.ps1'):
            suites.update(('test_windows_native.py', 'test_fleet_uninstall.py'))
        elif name == 'tools/release_inputs/updates.py':
            suites.update(MAC_RELEASE_TESTS)
            suites.add('test_native_release.py')
        elif name.startswith(('packaging/macos/', 'tests/macos/')):
            if name.startswith(('packaging/macos/gui/', 'tests/macos/')):
                suites.update(MAC_RELEASE_TESTS)
            suites.update(('test_macos.py', 'test_macos_install.py'))
        elif name in ('native/freerdp/macos_trust.c', 'native/freerdp/test_macos_trust.c'):
            suites.update(MAC_BUILD_TESTS['tools/build_macos_desktop.py'])
        elif name in MAC_BUILD_TESTS:
            suites.add('test_macos.py')
            suites.update(MAC_BUILD_TESTS[name])
        elif name in ('tools/build_macos.py', 'tools/macos_flash.py', 'tools/check_macos.py',
                      'tools/check_macos_usb.py', 'tools/check_macos_cards.py', 'tools/check_macos_drivers.py',
                      'tools/check_macos_binaries.py',
                      'tools/prepare_pgzip.py'):
            suites.add('test_macos.py')
            if name == 'tools/build_macos.py':
                suites.update(suite for tests in MAC_BUILD_TESTS.values() for suite in tests)
        elif name == 'tools/check_native_install.py':
            suites.add('test_native_install.py')
        elif name in ('tools/build_local_release.py', 'tools/verify_windows_install.py'):
            suites.update(('test_verify_release.py', 'test_windows_native.py'))
        elif name in ('tools/publish_community.py', 'tools/publish_release.py', 'tools/check_published_editions.py', 'tools/sync_release_mirror.py'):
            suites.update(('test_publish_release.py', 'test_sync_release_mirror.py', 'test_check_published_editions.py'))
        elif name.startswith('tools/') and path.suffix == '.py':
            suite = 'test_' + path.name
            if (root / 'tests' / suite).is_file():
                suites.add(suite)
            else:
                unhandled.append(name)
        elif path.parent == PurePosixPath('tests') and path.match('test_*.py') and (root / path).is_file():
            suites.add(path.name)
        else:
            unhandled.append(name)

    if workflows:
        commands.append(('actionlint',))
    if contract:
        commands.append((PYTHON, 'tools/contract_snapshot.py'))
    if docs:
        commands.append((PYTHON, 'tools/check_public_docs.py'))
    for module, packages in sorted(modules.items()):
        targets = ['./...'] if './...' in packages else sorted(packages)
        options = STATION if module == 'native/mcp-gateway' else ()
        if './internal/serialdriver' in targets:
            # The checked examples are outside the Go module's test cache.
            options += ('-count=1',)
        if module == 'native/macusb':
            options = ('-count=1',)
        base = ('go', '-C', module, 'test', '-p=1', *options)
        if module == 'native/mcp-gateway' and './...' in targets:
            commands.extend((PYTHON, 'tools/ci_station.py', group) for group in ('connections', 'remaining'))
            continue
        if module == 'native/mcp-gateway' and './internal/stationcore' in targets:
            targets.remove('./internal/stationcore')
            commands.append((*base, '-skip=' + CONNECTION_TESTS, './internal/stationcore'))
            commands.append((*base, '-run=' + CONNECTION_TESTS, './internal/stationcore'))
        if targets:
            commands.append((*base, *targets))
    if web:
        if web != {'browser-process'}:
            commands.append((PYTHON, 'tools/frontend_assets.py'))
        if typecheck:
            commands.append((shutil.which('npm') or 'npm', '--prefix', 'frontend', 'run', 'check'))
        # A directly edited test can run alone. The umbrella entry already
        # imports the child suites when shared code was also edited.
        if 'frontend' in web:
            web.difference_update(FRONTEND_SUITES)
        for suite in WEB_SUITES + FRONTEND_SUITES:
            if suite in web:
                commands.append(('node', 'tests/' + suite + '.test.js'))
    for suite in sorted(suites):
        commands.append((PYTHON, '-m', 'unittest', 'discover', '-s', 'tests', '-p', suite))
    return commands, unhandled


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--base', default='HEAD', help='compare the working tree to this commit')
    parser.add_argument('--list', action='store_true', help='show selections without running checks')
    args = parser.parse_args()
    revision, paths = changes(ROOT, args.base)
    commands, unhandled = plan(ROOT, paths)
    print(f'Focused checks for {len(paths)} changed paths against {revision[:12]}')
    for name in unhandled:
        print(f'No focused test selected for {name!r}')
    for command in [('git', 'diff', '--check', revision, '--'), *commands]:
        print(shlex.join(command), flush=True)
        if not args.list:
            status = subprocess.run(command, cwd=ROOT).returncode
            if status:
                return status
    return 0


if __name__ == '__main__':
    sys.exit(main())
