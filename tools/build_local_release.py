#!/usr/bin/env python3
"""Build versioned installers on the local Ubuntu or Windows build host."""
import argparse
import hashlib
import json
import os
from pathlib import Path
import shutil
import subprocess
import sys
from tempfile import TemporaryDirectory
import time


ROOT = Path(__file__).resolve().parents[1]
DIST = ROOT / 'dist'


def run(*args, **kwargs):
    if not kwargs.get('capture_output'):
        kwargs.setdefault('stdout', sys.stderr)
    return subprocess.run(args, cwd=ROOT, check=True, **kwargs)


def checkout():
    commit = run('git', 'rev-parse', 'HEAD', capture_output=True, text=True).stdout.strip()
    status = run('git', 'status', '--porcelain', capture_output=True, text=True)
    if status.stdout:
        raise ValueError('Use a clean checkout to build a versioned installer.')
    return commit


def builder_options(parser, args, extra, windows):
    if extra and extra[0] == '--':
        extra = extra[1:]
    if windows:
        blocked = {'-coreonly', '-withoutdesktop', '-localfast', '-fastcompression', '-terminalworker', '-stagingroot'}
        suffix = ':'
        nexus_flag = '-nexusupdatebase'
    else:
        blocked = {'--core-only', '--separate-desktop', '--both-profiles', '--local-fast',
                   '--terminal-worker', '--output', '--version'}
        suffix = '='
        nexus_flag = '--nexus-update-base'
    options = {arg.split(suffix, 1)[0].lower() for arg in extra if arg.startswith('-')}
    if blocked & options:
        parser.error('Choose profile, compression and terminal worker using the local build options.')
    if (nexus_flag in options) != (args.edition == 'internal'):
        parser.error('Pass the upstream Nexus update setting exactly for the internal edition.')
    return extra


def build_linux(args, extra, version):
    missing = [command for command in ('go', 'node', 'npm', 'dpkg', 'dpkg-deb') if not shutil.which(command)]
    if missing:
        raise ValueError('Install the required Linux build tools before packaging: ' + ', '.join(missing))
    subprocess.run(['go', 'env', 'GOVERSION'], cwd=ROOT / 'native/mcp-gateway', check=True, stdout=sys.stderr,
                   env={**os.environ, 'GOWORK': 'off'})
    recipe = [sys.executable, 'tools/build_deb.py', '--terminal-worker', str(args.terminal_worker), *extra]
    if not args.release_compression:
        recipe.append('--local-fast')
    arch = run('dpkg', '--print-architecture', capture_output=True, text=True).stdout.strip()
    verification = ['--edition', args.edition, '--require-go-terminal', '--require-visual-runner']
    if args.edition == 'internal':
        verification.append('--require-internal-flash')
    flags = {'complete': [], 'station': ['--separate-desktop'], 'both': ['--both-profiles']}
    run(*recipe, *flags[args.profile])
    packages = []
    if args.profile in ('complete', 'both'):
        complete = DIST / f'decklab_{version}_{arch}.deb'
        run(sys.executable, 'tools/verify_release.py', str(complete), '--linux-package', '--version', version,
            *verification)
        packages.append(complete)
    if args.profile in ('station', 'both'):
        station = DIST / f'decklab-station_{version}_{arch}.deb'
        desktop = DIST / f'decklab-desktop_{version}_{arch}.deb'
        run(sys.executable, 'tools/verify_release.py', str(station), '--linux-package', '--version', version,
            *verification, '--desktop-component', str(desktop))
        packages.extend((station, desktop))
        if any(option.split('=', 1)[0] == '--titanx-tools' for option in extra):
            packages.append(DIST / f'decklab-titanx_{version}_{arch}.deb')
    return packages


def build_windows(args, extra, version, staging_root):
    from tools.install_components import verify_internal_flash_executor

    if args.verify_windows_installer:
        flags = windows_install_flags('station' if args.profile == 'station' else 'complete',
                                      args.windows_upgrade_from)
        run_windows_install_check(*flags, '-PreflightOnly')
    recipe = ['powershell.exe', '-NoProfile', '-NonInteractive', '-ExecutionPolicy', 'Bypass',
              '-File', 'tools/build_windows.ps1', '-LocalFast', '-TerminalWorker', str(args.terminal_worker),
              '-StagingRoot', str(staging_root), *extra]
    if not args.release_compression:
        recipe.append('-FastCompression')
    stage = staging_root / 'decklab'

    def verify_stage(profile):
        metadata = json.loads((stage / 'installation.json').read_text(encoding='utf-8-sig'))
        edition = (stage / '_internal/release-edition.txt').read_text(encoding='ascii').strip()
        if metadata.get('profile') != profile or edition != args.edition or metadata.get('terminal_engine') != 'go':
            raise ValueError('Windows build has the wrong profile, edition or terminal engine.')
        if edition == 'internal':
            verify_internal_flash_executor(stage / '_internal/decklab-flash.exe', 'windows-amd64', stage / '_internal')

    packages = []
    receipts = []
    if args.profile in ('complete', 'both'):
        run(*recipe)
        verify_stage('complete')
        installer = DIST / f'decklab-{version}-windows-x64-setup.exe'
        packages.append(installer)
        if args.verify_windows_installer:
            receipts.append(verify_windows_installer(installer, version, args.edition, 'complete',
                                                     previous=args.windows_upgrade_from, bundle=stage))
    if args.profile in ('station', 'both'):
        run(*recipe, '-WithoutDesktop')
        verify_stage('station')
        installer = DIST / f'decklab-{version}-station-windows-x64-setup.exe'
        packages.extend((installer, DIST / f'decklab-{version}-desktop-windows-amd64.zip'))
        if args.verify_windows_installer:
            receipts.append(verify_windows_installer(installer, version, args.edition, 'station', bundle=stage))
    return packages, receipts


def verify_linux_installer(args, packages, version):
    expected = [artifact(path) for path in packages]
    checks = []
    if args.profile in ('complete', 'both'):
        predecessor = artifact(args.linux_upgrade_from) if args.linux_upgrade_from else None
        command = [sys.executable, 'tools/test_deb_vm.py', '--package', str(packages[0]),
                   '--image', str(args.linux_vm_image), '--sha256', args.linux_vm_sha256, '--https-coexistence']
        if args.linux_upgrade_from:
            command.extend(('--upgrade-from', str(args.linux_upgrade_from)))
        run(*command)
        if predecessor and artifact(args.linux_upgrade_from) != predecessor:
            raise ValueError('The predecessor changed during upgrade acceptance.')
        checks.append({'profile': 'complete', 'environment': 'ubuntu-systemd-vm',
                       'image_sha256': args.linux_vm_sha256.lower(), 'https_after_restart': True,
                       'https_across_version_upgrade': predecessor is not None,
                       'upgrade_from': predecessor})
    if args.profile in ('station', 'both'):
        start = 1 if args.profile == 'both' else 0
        station, desktop = packages[start:start + 2]
        run(sys.executable, 'tools/test_deb_container.py', '--package', str(station),
            '--desktop-component', str(desktop), '--expect-registry-owner', 'go')
        checks.append({'profile': 'station', 'environment': 'ubuntu-container', 'desktop_component': desktop.name})
    if [artifact(path) for path in packages] != expected:
        raise ValueError('A Debian package changed while its installation was being verified.')
    output = ROOT / 'build' / 'linux-install-verification' / version / args.edition
    output.mkdir(parents=True, exist_ok=True)
    final = output / ('linux-' + args.profile + '-install.json')
    with TemporaryDirectory(prefix='.verify-', dir=output) as temporary:
        receipt = Path(temporary) / final.name
        receipt.write_text(json.dumps({'version': version, 'edition': args.edition,
                                       'checks': checks, 'artifacts': expected}, indent=2) + '\n', encoding='utf-8')
        receipt.replace(final)
    return [final]


def windows_install_flags(profile, previous):
    flags = ['-Station'] if profile == 'station' else []
    if previous:
        flags.extend(('-PreviousSetup', str(previous)))
    return flags


def run_windows_install_check(*flags):
    run('powershell.exe', '-NoProfile', '-NonInteractive', '-ExecutionPolicy', 'Bypass',
        '-File', 'tools/test_windows_installer.ps1', *flags)


def verify_windows_installer(installer, version, edition, profile, *, previous=None, bundle=None):
    from tools.verify_release import check_windows_receipt, STATION_RECEIPT
    from tools.windows_offline import RECEIPT as COMPLETE_RECEIPT

    output = ROOT / 'build' / 'windows-install-verification' / version / edition
    output.mkdir(parents=True, exist_ok=True)
    name = STATION_RECEIPT if profile == 'station' else COMPLETE_RECEIPT
    flags = windows_install_flags(profile, previous)
    expected = artifact(installer)
    predecessor = artifact(previous) if previous else None
    if bundle is not None:
        flags += ['-BundleDirectory', str(bundle)]
    with TemporaryDirectory(prefix='.verify-', dir=output) as temporary:
        receipt = Path(temporary) / name
        run_windows_install_check('-ReceiptPath', str(receipt), *flags)
        verified = check_windows_receipt(receipt, version, expected['sha256'], edition, station_registry=True,
                                         require_visual_runner=True)
        if (verified.get('profile') != profile or verified.get('terminal_engine') != 'go'
                or verified.get('platform') != 'windows-amd64' or verified.get('installer_bytes') != expected['bytes']):
            raise ValueError('Windows installer verification returned inconsistent installer metadata.')
        if profile == 'complete':
            upgrade = verified.get('running_upgrade') or {}
            if (upgrade.get('version') != version or not all(upgrade.get(key) is True for key in (
                    'https_same_port_before_and_after', 'saved_tls_configuration_retained', 'verified_direct_and_proxy',
                    'https_restart_with_launch_bind'))):
                raise ValueError('Windows acceptance did not verify both trusted HTTPS endpoints after upgrade and LAN restart.')
            if previous and (artifact(previous) != predecessor or upgrade.get('previous_setup_sha256') != predecessor['sha256']
                             or upgrade.get('previous_version') == version):
                raise ValueError('Windows upgrade did not verify the supplied previous release.')
        if artifact(installer) != expected:
            raise ValueError('The Windows installer changed while it was being verified.')
        final = output / name
        receipt.replace(final)
    return final


def artifact(path):
    digest = hashlib.sha256()
    with path.open('rb') as stream:
        for block in iter(lambda: stream.read(1024 * 1024), b''):
            digest.update(block)
    return {'file': path.name, 'bytes': path.stat().st_size, 'sha256': digest.hexdigest()}


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--edition', choices=('community', 'internal'), required=True)
    parser.add_argument('--profile', choices=('station', 'complete', 'both'), default='complete')
    parser.add_argument('--terminal-worker', type=Path, required=True)
    parser.add_argument('--release-compression', action='store_true', help='use the normal archive compression level')
    parser.add_argument('--accept-install', action='store_true',
                        help='build and verify installation with the native platform acceptance fixture')
    parser.add_argument('--linux-vm-image', type=lambda value: Path(value).resolve(),
                        help='verified Ubuntu amd64 cloud image for complete-package acceptance')
    parser.add_argument('--linux-vm-sha256', help='expected SHA-256 of the Ubuntu cloud image')
    parser.add_argument('--linux-upgrade-from', type=lambda value: Path(value).resolve(),
                        help='approved prior complete Debian package for the same channel')
    parser.add_argument('--windows-upgrade-from', type=lambda value: Path(value).resolve(),
                        help='approved prior complete Windows installer for the same channel')
    parser.add_argument('--verify-windows-installer', action='store_true',
                        help='run the release installer checks and save receipts from a clean Windows test account')
    parser.add_argument('builder_arguments', nargs=argparse.REMAINDER, help='pass reviewed platform arguments after --')
    args = parser.parse_args()
    windows = os.name == 'nt'
    extra = builder_options(parser, args, args.builder_arguments, windows)
    if args.verify_windows_installer and not windows:
        parser.error('--verify-windows-installer requires Windows.')
    if args.windows_upgrade_from and (not windows or args.profile == 'station'
            or not (args.accept_install or args.verify_windows_installer) or not args.windows_upgrade_from.is_file()):
        parser.error('--windows-upgrade-from requires a previous complete installer and Windows installation verification.')
    linux_vm = not windows and args.accept_install and args.profile in ('complete', 'both')
    if linux_vm:
        if not args.linux_vm_image or not args.linux_vm_image.is_file() or not args.linux_vm_sha256:
            parser.error('Pass an Ubuntu cloud image and its SHA-256 for complete-package acceptance.')
        if args.linux_upgrade_from and not args.linux_upgrade_from.is_file():
            parser.error('The prior complete Debian package is missing.')
    elif args.linux_vm_image or args.linux_vm_sha256 or args.linux_upgrade_from:
        parser.error('Linux VM options require --accept-install and a complete Debian package.')
    args.terminal_worker = args.terminal_worker.resolve()
    if not (args.terminal_worker / 'source.json').is_file():
        parser.error('Pass the verified native terminal worker directory.')
    if not windows and sys.platform != 'linux':
        parser.error('Build on the matching Ubuntu or Windows build host.')

    sys.path.insert(0, str(ROOT))
    from tools.release_inputs.version import __version__
    commit = checkout()
    started = time.monotonic()
    if windows:
        args.verify_windows_installer |= args.accept_install
        with TemporaryDirectory(prefix='decklab-release-') as staging_root:
            packages, receipts = build_windows(args, extra, __version__, Path(staging_root))
    else:
        packages = build_linux(args, extra, __version__)
        receipts = verify_linux_installer(args, packages, __version__) if args.accept_install else []
    if checkout() != commit:
        raise ValueError('Checked-out source changed during the build.')
    report = {'version': __version__, 'source_commit': commit, 'platform': 'windows' if windows else 'linux',
              'edition': args.edition, 'profile': args.profile, 'elapsed_seconds': round(time.monotonic() - started, 2),
              'artifacts': [artifact(path) for path in packages]}
    if receipts:
        report['install_verification'] = [{**artifact(path), 'path': path.relative_to(ROOT).as_posix()}
                                          for path in receipts]
    print(json.dumps(report, indent=2), flush=True)


if __name__ == '__main__':
    try:
        main()
    except subprocess.CalledProcessError as error:
        sys.exit(f'{Path(error.cmd[0]).name} failed with exit code {error.returncode}. See the build output.')
    except (OSError, ValueError) as error:
        sys.exit(str(error))
