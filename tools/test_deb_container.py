"""Install/upgrade/purge a Debian package in a disposable, hardware-free Ubuntu container.

No host mounts, devices, published ports or privileged mode. This tests real dpkg
scripts and installed entrypoints, not systemd activation or real serial adapters.
"""
import argparse
import re
from pathlib import Path
import subprocess
import tempfile
import uuid

LEGACY_UPGRADE = r'''
from pathlib import Path
import json
import os
import pwd
import subprocess

legacy = Path('/data/seriald-data')
account = pwd.getpwnam('seriald')
previous = subprocess.check_output(['dpkg-query', '-W', '-f=${Version}', 'seriald'], text=True)
config = Path('/etc/seriald/seriald.env')
with config.open('a') as stream:
    stream.write('\n# legacy config retained by the rename\nSERIALD_PORT=19088\n')
file = legacy / 'rename-check.txt'
file.write_text('legacy file still referenced by its old path')
os.chown(file, account.pw_uid, account.pw_gid)
file.chmod(0o600)
saved_path = legacy / 'web-settings.json'
saved_path.write_text(json.dumps({'version': 1, 'environment': {
    'BASE': str(legacy), 'SOCKET': '/run/seriald/collector.sock',
    'STATIC': '/usr/lib/seriald', 'BIND': '127.0.0.1',
}, 'documents': {}}))
os.chown(saved_path, account.pw_uid, account.pw_gid)
saved_path.chmod(0o600)
subprocess.run(['apt-get', 'install', '-y', '/tmp/decklab.deb'], check=True)
new_config = Path('/etc/decklab/decklab.env').read_text()
assert '# legacy config retained by the rename' in new_config and 'DECKLAB_PORT=19088' in new_config
assert Path('/data/decklab-data/rename-check.txt').read_bytes() == file.read_bytes()
assert pwd.getpwnam('decklab').pw_uid == account.pw_uid
assert json.loads(saved_path.read_text())['environment'] == {
    'BASE': '/data/decklab-data', 'SOCKET': '/run/decklab/collector.sock',
    'STATIC': '/usr/lib/decklab', 'BIND': '127.0.0.1',
}
assert saved_path.stat().st_uid == account.pw_uid and saved_path.stat().st_mode & 0o777 == 0o600
stat_result = file.stat()
assert stat_result.st_uid == account.pw_uid and stat_result.st_mode & 0o777 == 0o600
print(f'PASS: legacy package {previous} migrated with config, ownership and both data paths readable')
'''


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--image', choices=('ubuntu:22.04', 'ubuntu:24.04'), default='ubuntu:22.04')
    parser.add_argument('--runtime', type=Path, help='prepared native desktop worker directory')
    parser.add_argument('--terminal-worker', type=Path, help='prepared native terminal worker for a fresh build')
    parser.add_argument('--package', type=Path, help='test this already-built package instead of building')
    parser.add_argument('--desktop-component', type=Path, help='install matching addon on a station package offline')
    parser.add_argument('--upgrade-from', type=Path, help='published prior package to install first (thin or bundled MCP)')
    parser.add_argument('--expect-registry-owner', choices=('go', 'python'),
                        help='require this registry owner in the package and running collector without an override')
    args = parser.parse_args()
    for path in (args.package, args.upgrade_from, args.desktop_component):
        if path is not None and not path.is_file():
            parser.error('package must be an existing regular file: ' + str(path))
    name = 'decklab-deb-check-' + uuid.uuid4().hex[:12]
    with tempfile.TemporaryDirectory(prefix='decklab-deb-check-') as directory:
        if args.package:
            package = args.package.resolve()
        else:
            if __package__:
                from .build_deb import build, __version__
            else:
                from build_deb import build, __version__
            package = build(Path(directory), __version__, runtime=args.runtime,
                            terminal_worker=args.terminal_worker)
        created = False
        try:
            subprocess.run(['docker', 'create', '--name', name, args.image, 'sleep', 'infinity'], check=True)
            created = True
            subprocess.run(['docker', 'start', name], check=True)
            subprocess.run(['docker', 'cp', str(package), name + ':/tmp/decklab.deb'], check=True)
            for checker in ('installed_deb_check.py', 'installed_native_check.py', 'installed_mcp_check.py',
                            'installed_ssh_credentials_check.py', 'installed_desktop_check.py',
                            'test_desktop_security.py'):
                target = 'check.py' if checker == 'installed_deb_check.py' else checker
                subprocess.run(['docker', 'cp', str(Path(__file__).with_name(checker)),
                                name + ':/tmp/' + target], check=True)
            if args.desktop_component:
                subprocess.run(['docker', 'cp', str(args.desktop_component.resolve()), name + ':/tmp/desktop-component.deb'], check=True)
            initial = '/tmp/decklab.deb'
            if args.upgrade_from:
                subprocess.run(['docker', 'cp', str(args.upgrade_from.resolve()),
                                name + ':/tmp/decklab-previous.deb'], check=True)
                initial = '/tmp/decklab-previous.deb'
            subprocess.run(['docker', 'exec', name, 'apt-get', 'update', '-qq'], check=True, timeout=300)
            subprocess.run(['docker', 'exec', '-e', 'DEBIAN_FRONTEND=noninteractive', name,
                            'apt-get', 'install', '-y', initial], check=True, timeout=300)
            if args.upgrade_from:
                # Install the candidate's OS dependencies before disconnecting.
                # The application itself is still the old version at this point.
                packages = []
                for field in ('Depends', 'Recommends'):
                    declared = subprocess.check_output(
                        ['dpkg-deb', '--field', str(package), field], text=True)
                    packages.extend(re.match(r'[a-z0-9][a-z0-9+.-]*', item.strip())[0]
                                    for item in declared.split(',') if item.strip())
                subprocess.run(['docker', 'exec', '-e', 'DEBIAN_FRONTEND=noninteractive', name,
                                'apt-get', 'install', '-y', *packages],
                               check=True, timeout=300)
            # Install the external fixture driver only after the package itself.
            # Its interpreter is hidden while exercising native entry points.
            subprocess.run(['docker', 'exec', '-e', 'DEBIAN_FRONTEND=noninteractive', name,
                            'apt-get', 'install', '--no-install-recommends', '-y', 'python3', 'openssl'],
                           check=True, timeout=300)
            subprocess.run(['docker', 'network', 'disconnect', 'bridge', name], check=True)
            if args.upgrade_from:
                previous_name = subprocess.check_output(['dpkg-deb', '-f', str(args.upgrade_from), 'Package'],
                                                        text=True).strip()
                if previous_name == 'seriald':
                    subprocess.run(['docker', 'exec', name, 'python3', '-c', LEGACY_UPGRADE], check=True, timeout=60)
            check_args = [args.expect_registry_owner] if args.expect_registry_owner else []
            subprocess.run(['docker', 'exec', name, 'python3', '/tmp/check.py', *check_args],
                           check=True, timeout=420)
            subprocess.run(['docker', 'inspect', '--format', '{{.Image}}', name], check=True)
        finally:
            if created:
                subprocess.run(['docker', 'rm', '-f', name], check=True)


if __name__ == '__main__':
    main()
