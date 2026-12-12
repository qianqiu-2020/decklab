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

from build_deb import build, __version__


CHECK = r'''
import importlib.util, json, os, pathlib, pwd, signal, socket, stat, subprocess, sys, time
from urllib.error import HTTPError
from urllib.parse import urlencode
from urllib.request import Request, urlopen

assert importlib.util.find_spec('mcp') is None, 'Target system Python must have no MCP SDK'
assert not os.environ.get('DECKLAB_MCP_PYTHON'), 'No external MCP Python is permitted'
try:
    socket.create_connection(('1.1.1.1', 443), timeout=1).close()
except OSError:
    pass
else:
    raise AssertionError('Installed acceptance must run after container network disconnection')
base = pathlib.Path('/data/decklab-data')
config = pathlib.Path('/etc/decklab/decklab.env')
account = pwd.getpwnam('decklab')
assert stat.S_IMODE(base.stat().st_mode) == 0o2770
assert base.stat().st_uid == account.pw_uid
assert config.stat().st_uid == 0
assert config.stat().st_gid == account.pw_gid
assert stat.S_IMODE(config.stat().st_mode) == 0o640
helper = pathlib.Path('/usr/libexec/decklab/rescue.sh')
assert helper.stat().st_uid == 0 and not helper.stat().st_mode & 0o022
tools = pathlib.Path('/usr/lib/decklab/platform-tools')
if tools.is_dir():
    for name, argument in [('adb', 'version'), ('fastboot', '--version')]:
        path = tools / name
        assert path.stat().st_uid == 0 and not path.stat().st_mode & 0o022
        output = subprocess.check_output(['runuser', '-u', 'decklab', '--', str(path), argument], text=True)
        assert name in output.lower() or 'Android Debug Bridge' in output
    assert (tools / 'NOTICE.txt').stat().st_size > 0
subprocess.run(['visudo', '-c'], check=True)
original = config.read_bytes()
config.write_bytes(original + b'\n# installation preservation fixture\n')
sentinel = base / 'preserve.log'
sentinel.write_text('runtime data must survive')
os.chown(sentinel, account.pw_uid, account.pw_gid)
os.chmod(sentinel, 0o660)
assert config.read_bytes() == original + b'\n# installation preservation fixture\n'
assert sentinel.read_text() == 'runtime data must survive'
assert sentinel.stat().st_gid == account.pw_gid
assert stat.S_IMODE(sentinel.stat().st_mode) == 0o660
print('PASS: installed ownership, sudoers, modified conffile and runtime preservation', flush=True)

empty = pathlib.Path('/tmp/no-serial-devices')
empty.mkdir()
socket_dir = pathlib.Path('/run/decklab')
socket_dir.mkdir(exist_ok=True)
os.chown(socket_dir, account.pw_uid, account.pw_gid)
os.chmod(socket_dir, 0o750)
environment = dict(os.environ, DECKLAB_BASE=str(base), DECKLAB_STATIC='/usr/lib/decklab',
                   DECKLAB_SOCKET='/run/decklab/collector.sock', DECKLAB_BY_PATH=str(empty),
                   DECKLAB_AUTH_TOKEN='', DECKLAB_BIND='127.0.0.1', DECKLAB_PORT='18898',
                   HOME=account.pw_dir, PATH='/usr/sbin:/usr/bin:/sbin:/bin')
for name in ('PYTHONPATH', 'PYTHONHOME', 'VIRTUAL_ENV', 'DECKLAB_MCP_PYTHON', 'DECKLAB_REGISTRY_OWNER'):
    environment.pop(name, None)
terminal_probe = r"""
import sys
sys.path.insert(0, '/usr/lib/decklab')
from decklab_core.terminal_backend import SharedTerminal
t = SharedTerminal('ssh', 120, 32)
assert t.feed(b'\x1b[32766;32766H\x1b[6n', 21) == ['\x1b[32;120R'], t.metadata()
snapshot = t.snapshot()
u = SharedTerminal('ssh')
assert u.restore(snapshot), u.metadata()
assert u.metadata()['geometry'] == {'cols': 120, 'rows': 32}
t.close()
u.close()
print('PASS: installed canonical terminal parser, replies and snapshots')
"""
subprocess.run(['sudo', '-u', 'decklab', '--preserve-env', 'python3', '-c', terminal_probe],
               env=environment, check=True)
package = subprocess.check_output(['dpkg-deb', '-f', '/tmp/decklab.deb', 'Package'], text=True).strip()
assert package in ('decklab', 'decklab-station')
addon = pathlib.Path('/tmp/desktop-component.deb')
runtime = pathlib.Path('/usr/lib/decklab/mcp-runtime')
if package == 'decklab-station':
    assert not runtime.exists(), 'station should run independently of the desktop worker'
workers = []
station_url = 'http://127.0.0.1:18898'
owner_password = 'installed package fixture password'
def station_request(path, timeout=3, authenticated=True, **options):
    headers = options.pop('headers', {})
    if authenticated:
        headers = dict(headers, Authorization='Bearer ' + owner_password)
    return urlopen(Request(station_url + path, headers=headers, **options), timeout=timeout)

def setup_admin():
    deadline = time.monotonic() + 30
    while time.monotonic() < deadline:
        try:
            with station_request('/', authenticated=False) as response:
                assert response.geturl().endswith('/setup') and '设置管理员密码'.encode() in response.read()
            break
        except OSError:
            time.sleep(.1)
    else:
        raise AssertionError('Installed first-run page did not start')
    try:
        station_request('/api/devices', authenticated=False)
    except HTTPError as error:
        assert error.code == 428
    else:
        raise AssertionError('Station exposed devices before setup')
    data = urlencode({'password':owner_password, 'confirm':owner_password}).encode()
    with station_request('/setup', data=data, headers={'Origin':station_url,
                         'Content-Type':'application/x-www-form-urlencoded'}, authenticated=False) as response:
        # urlopen follows the redirect independently of the browser cookie.
        assert response.status == 200
    with station_request('/api/access') as response:
        assert json.load(response)['admin_signed_in'] is True
    try:
        station_request('/api/devices', authenticated=False)
    except HTTPError as error:
        assert error.code == 401
    else:
        raise AssertionError('Loopback received administrator access without signing in')
    print('PASS: first installed launch requires setup; local browser access requires authentication afterward', flush=True)

os.umask(0o007)  # Match the packaged systemd units for newly created runtime files.
def start(program):
    process = subprocess.Popen(['sudo', '-u', 'decklab', '--preserve-env', program],
                               env=environment, start_new_session=True)
    workers.append(process)
    return process
def stop(process, clean=False):
    if process.poll() is None:
        os.killpg(process.pid, signal.SIGTERM)
        try:
            process.wait(timeout=10)
        except subprocess.TimeoutExpired:
            os.killpg(process.pid, signal.SIGKILL)
            process.wait(timeout=5)
    if clean:
        assert process.returncode == 0, 'candidate process did not stop cleanly'
def ready():
    deadline = time.monotonic() + 30
    while time.monotonic() < deadline:
        try:
            with station_request('/api/devices', timeout=1) as response:
                assert json.load(response)['devices'] == []
            return
        except OSError:
            time.sleep(.1)
    raise AssertionError('Installed control/collector API did not start')
def credentials(phase):
    subprocess.run(['sudo', '-u', 'decklab', '--preserve-env', 'python3',
                    '/tmp/installed_ssh_credentials_check.py', '--phase', phase,
                    '--database', str(base / 'ssh-credentials-fixture.sqlite3')],
                   env=environment, check=True, timeout=20)
try:
    collector = start('/usr/bin/decklab-collector')
    control = start('/usr/bin/decklab-control')
    setup_admin()
    ready()
    with station_request('/api/health') as response:
        first_health = json.load(response)
    first_pid = first_health['pid']
    metadata = json.loads(pathlib.Path('/usr/lib/decklab/installation.json').read_bytes())
    declared_owner = metadata.get('registry_owner_default', 'python')
    expected_owner = sys.argv[1] if len(sys.argv) > 1 else declared_owner
    assert declared_owner == expected_owner, f'Package defaults to {declared_owner}, expected {expected_owner}'
    assert first_health['registry_owner'] == expected_owner, first_health
    print(f'PASS: installed collector uses {expected_owner} as the default registry owner', flush=True)
    installed_id = pathlib.Path('/usr/lib/decklab/.collector-build-id').read_bytes()
    restart_marker = pathlib.Path('/run/decklab-collector-restart-required')
    if pathlib.Path('/tmp/decklab-previous.deb').is_file():
        # The previous-package upgrade ran without systemd. Starting and checking
        # the new collector above completes the pending restart in this fixture.
        restart_marker.unlink(missing_ok=True)
    stop(control)
    subprocess.run(['dpkg', '--force-confold', '-i', '/tmp/decklab.deb'], check=True)
    assert not restart_marker.exists(), 'unchanged collector code requested a restart'
    assert config.read_bytes() == original + b'\n# installation preservation fixture\n'
    assert sentinel.read_text() == 'runtime data must survive'
    control = start('/usr/bin/decklab-control')
    ready()
    with station_request('/api/health') as response:
        installed_pid = json.load(response)['pid']
    assert installed_pid == first_pid
    print('PASS: unchanged collector fingerprint keeps the existing collector PID', flush=True)
    credentials('seed')
    # Seed only after the incoming package is active: the old thin upgrade
    # fixture predates remembered credentials. A second real reinstall proves
    # that the new private record survives package scripts and a fresh process.
    stop(control, clean=True)
    # Seed a real timestamp-based cache for a previous source of equal length
    # and mtime. Only the disposable container's compiled cache is changed.
    import py_compile, re
    version_path = pathlib.Path('/usr/lib/decklab/decklab_core/version.py')
    def reported_version():
        return subprocess.check_output(['python3', '-c', 'from decklab_core import __version__; print(__version__)'],
                                       cwd=version_path.parent.parent, text=True).strip()
    expected = reported_version()
    package_version = subprocess.check_output(['dpkg-query', '-W', '-f=${Version}', package], text=True).strip()
    if re.fullmatch(r'[0-9]+\.[0-9]+\.[0-9]+', package_version):
        assert expected == package_version, 'application and Debian package version disagree'
    stale = '0.0.0'
    other = pathlib.Path('/tmp/previous-version.py')
    cached_source = f'__version__ = {stale!r}\n'.encode('ascii')
    other.write_bytes(cached_source.ljust(version_path.stat().st_size, b' '))
    mtime_ns = version_path.stat().st_mtime_ns
    os.utime(other, ns=(mtime_ns, mtime_ns))
    cached = importlib.util.cache_from_source(str(version_path))
    py_compile.compile(str(other), cfile=cached, dfile=str(version_path), doraise=True,
                       invalidation_mode=py_compile.PycInvalidationMode.TIMESTAMP)
    assert reported_version() == stale, 'bytecode upgrade fixture did not reproduce'
    subprocess.run(['dpkg', '--force-confold', '-i', '/tmp/decklab.deb'], check=True)
    assert reported_version() == expected, 'same-length stale bytecode survived install'
    assert not restart_marker.exists(), 'same-code reinstall requested a collector restart'
    control = start('/usr/bin/decklab-control')
    ready()
    with station_request('/api/health') as response:
        assert json.load(response)['pid'] == installed_pid
    assert config.read_bytes() == original + b'\n# installation preservation fixture\n'
    assert sentinel.read_text() == 'runtime data must survive'
    credentials('check')
    subprocess.run(['python3', '/tmp/installed_mcp_check.py', '--url', station_url, '--owner-token-env', 'DECKLAB_TEST_OWNER'],
                   env=dict(environment, DECKLAB_TEST_OWNER=owner_password), check=True, timeout=30)
    subprocess.run(['runuser', '-u', 'decklab', '--', 'python3', '/tmp/installed_desktop_check.py',
                    '--pixels-only'], env=environment, check=True, timeout=30)
    profile_path = pathlib.Path('/usr/lib/decklab/installation.json')
    if profile_path.is_file() and json.loads(profile_path.read_text()).get('profile') in ('complete', 'station'):
        probe = r"""
import json, os, pathlib, sys
sys.path.insert(0, '/usr/lib/decklab')
from decklab_core.flash_discovery import executor_command
from decklab_core.flash_loaders import manifest_path
assert not os.environ.get('DECKLAB_FLASH_EXECUTOR') and not os.environ.get('DECKLAB_FLASH_LOADERS')
assert executor_command() == ('/usr/libexec/decklab/decklab-flash',)
assert manifest_path() == pathlib.Path('/usr/lib/decklab/flash-loaders/manifest.json')
assert 'k3' in json.loads(manifest_path().read_text())['families']
print('PASS: complete installation automatically discovers embedded flashing executor and RAM materials')
"""
        subprocess.run(['sudo', '-u', 'decklab', '--preserve-env', 'python3', '-c', probe], env=environment, check=True)
        access_config = pathlib.Path('/tmp/access-fixture.env')
        access_config.write_text('DECKLAB_BASE=/data/decklab-data\nDECKLAB_BIND=127.0.0.1\nDECKLAB_PORT=18898\n')
        access = json.loads(subprocess.check_output(['/usr/bin/decklab-access', '--config', str(access_config), '--json'],env=environment,text=True))
        assert access['urls'][0].startswith(station_url + '/share/'), access.get('expires_in')
        with station_request('/api/image-library') as response:
            assert json.load(response)['artifacts'] == []
        with station_request('/static/app.js') as response:
            assert b'/api/image-library' in response.read()
        print('PASS: installed browser access links, image cache API and workbench asset', flush=True)
    if addon.is_file():
        assert package == 'decklab-station'
        subprocess.run(['dpkg', '-i', str(addon)], check=True)
        subprocess.run(['runuser', '-u', 'decklab', '--', 'env', 'PYTHONPATH=/usr/lib/decklab',
                        'python3', '/tmp/test_desktop_security.py',
                        '--executable', str(runtime / 'decklab-mcp-worker')], check=True, timeout=120)
        descriptor = json.loads((runtime / 'runtime-manifest.json').read_bytes())
        if descriptor['schema'] == 3:
            assert descriptor['platform'] == 'linux-amd64' and descriptor['go_version']
            assert not any('python' in f.name.lower() or f.suffix in ('.py', '.pyc', '.pyz')
                           for f in runtime.rglob('*'))
        else:
            assert descriptor['schema'] == 2
        for target in ('onie_target', 'board_case_target', 'desktop_gnome_target', 'desktop_lxqt_target'):
            script = pathlib.Path('/usr/lib/decklab/decklab_core') / (target + '.py')
            assert script.is_file() and script.stat().st_size
            if descriptor['schema'] == 2:
                assert script.read_bytes() == (runtime / '_internal/decklab_core' / script.name).read_bytes()
        subprocess.run(['runuser', '-u', 'decklab', '--', 'python3', '/tmp/installed_desktop_check.py'],
                       check=True, timeout=40)
        subprocess.run(['dpkg', '--purge', 'decklab-desktop'], check=True)
        assert not runtime.exists()
        assert control.poll() is None and collector.poll() is None
        print('PASS: matching desktop component installed and removed offline while station was running', flush=True)
    elif runtime.is_dir() and (runtime / '_internal/desktop-runtime/freerdp').is_dir():
        subprocess.run(['runuser', '-u', 'decklab', '--', 'python3', '/tmp/installed_desktop_check.py'],
                       check=True, timeout=40)
    worker_users = []
    for process in pathlib.Path('/proc').glob('[0-9]*'):
        try:
            command = (process / 'cmdline').read_bytes().split(b'\0')[0]
            if command == b'/usr/lib/decklab/decklab-mcp-gateway':
                worker_users.append((process / 'status').read_text().split('Uid:', 1)[1].split()[0])
        except (OSError, IndexError):
            pass
    assert worker_users and set(worker_users) == {str(account.pw_uid)}, worker_users
    stop(control, clean=True)
    control = start('/usr/bin/decklab-control')
    ready()
    subprocess.run(['python3', '/tmp/installed_mcp_check.py', '--url', station_url, '--owner-token-env', 'DECKLAB_TEST_OWNER'],
                   env=dict(environment, DECKLAB_TEST_OWNER=owner_password), check=True, timeout=30)
    with station_request('/api/health') as response:
        assert json.load(response)['pid'] == installed_pid
    credentials('check')
    assert importlib.util.find_spec('mcp') is None
    assert collector.poll() is None
    subprocess.run(['/usr/bin/decklabctl', '--url', station_url, 'devices'], check=True,
                   env=dict(os.environ, DECKLAB_TOKEN=owner_password))
    subprocess.run(['/usr/bin/decklab-admin', '--help'], check=True, stdout=subprocess.DEVNULL)
    print('PASS: network-disabled service-account API/CLI/MCP and independent control restart', flush=True)
finally:
    for process in reversed(workers):
        stop(process)
subprocess.run(['dpkg', '--purge', package], check=True)
assert sentinel.read_text() == 'runtime data must survive'
assert (base / 'registry.sqlite3').is_file()
assert not pathlib.Path('/usr/bin/decklab-collector').exists()
assert not pathlib.Path('/usr/lib/decklab/mcp-runtime').exists()
credentials('purged')
registry = base / 'registry.sqlite3'
assert stat.S_IMODE(registry.stat().st_mode) == 0o600
# Reproduce retained legacy permissions after checking that purge kept private
# data intact. The fixture DB remains owner-only; old registries/snapshots must
# be tightened by postinst itself, before any Store has a chance to open them.
os.chmod(registry, 0o660)
for snapshot in (base / 'backups').glob('*.sqlite3'):
    os.chmod(snapshot, 0o660)
subprocess.run(['dpkg', '--force-confold', '-i', '/tmp/decklab.deb'], check=True)
assert stat.S_IMODE(registry.stat().st_mode) == 0o600
credentials('check')
assert stat.S_IMODE(sentinel.stat().st_mode) == 0o660
assert sentinel.read_text() == 'runtime data must survive'
subprocess.run(['dpkg', '--purge', package], check=True)
assert not pathlib.Path('/usr/bin/decklab-collector').exists()
assert not pathlib.Path('/usr/lib/decklab/mcp-runtime').exists()
assert stat.S_IMODE(registry.stat().st_mode) == 0o600
credentials('purged')
print('PASS: purge/fresh reinstall preserves private credentials and snapshots, ordinary log permissions and runtime data', flush=True)
print('NOT COVERED: systemd activation, real UART, privileged USB recovery', flush=True)
'''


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


STATION_UPGRADE = r'''
from pathlib import Path
import subprocess
previous = subprocess.check_output(['dpkg-deb', '-f', '/tmp/decklab-previous.deb', 'Version'], text=True).strip()
incoming = subprocess.check_output(['dpkg-deb', '-f', '/tmp/decklab.deb', 'Version'], text=True).strip()
name = subprocess.check_output(['dpkg-deb', '-f', '/tmp/decklab.deb', 'Package'], text=True).strip()
assert subprocess.check_output(['dpkg-query', '-W', '-f=${Version}', name], text=True) == previous
subprocess.run(['dpkg', '--compare-versions', previous, 'lt', incoming], check=True)
base = Path('/data/decklab-data')
config = Path('/etc/decklab/decklab.env')
sentinel = base / 'upgrade-retention.log'
sentinel.write_text('fixture before upgrade')
saved = config.read_bytes() + b'\n# existing station before upgrade\n'
config.write_bytes(saved)
subprocess.run(['dpkg', '--force-confold', '-i', '/tmp/decklab.deb'], check=True)
assert subprocess.check_output(['dpkg-query', '-W', '-f=${Version}', name], text=True) == incoming
assert config.read_bytes() == saved and sentinel.read_text() == 'fixture before upgrade'
print(f'PASS: upgraded {name} from {previous} to {incoming} and preserved config and station data')
'''


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--image', choices=('ubuntu:22.04', 'ubuntu:24.04'), default='ubuntu:24.04')
    parser.add_argument('--runtime', type=Path, help='prepared native MCP runtime directory')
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
        package = args.package.resolve() if args.package else build(Path(directory), __version__, runtime=args.runtime)
        check = Path(directory) / 'check.py'
        check.write_text(CHECK, encoding='utf-8')
        created = False
        try:
            subprocess.run(['docker', 'create', '--name', name, args.image, 'sleep', 'infinity'], check=True)
            created = True
            subprocess.run(['docker', 'start', name], check=True)
            subprocess.run(['docker', 'cp', str(package), name + ':/tmp/decklab.deb'], check=True)
            subprocess.run(['docker', 'cp', str(check), name + ':/tmp/check.py'], check=True)
            subprocess.run(['docker', 'cp', str(Path(__file__).with_name('installed_mcp_check.py')),
                            name + ':/tmp/installed_mcp_check.py'], check=True)
            subprocess.run(['docker', 'cp', str(Path(__file__).with_name('installed_ssh_credentials_check.py')),
                            name + ':/tmp/installed_ssh_credentials_check.py'], check=True)
            subprocess.run(['docker', 'cp', str(Path(__file__).with_name('installed_desktop_check.py')),
                            name + ':/tmp/installed_desktop_check.py'], check=True)
            if args.desktop_component:
                subprocess.run(['docker', 'cp', str(args.desktop_component.resolve()), name + ':/tmp/desktop-component.deb'], check=True)
                subprocess.run(['docker', 'cp', str(Path(__file__).with_name('test_desktop_security.py')),
                                name + ':/tmp/test_desktop_security.py'], check=True)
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
            subprocess.run(['docker', 'network', 'disconnect', 'bridge', name], check=True)
            if args.upgrade_from:
                previous_name = subprocess.check_output(['dpkg-deb', '-f', str(args.upgrade_from), 'Package'],
                                                        text=True).strip()
                upgrade = LEGACY_UPGRADE if previous_name == 'seriald' else STATION_UPGRADE
                subprocess.run(['docker', 'exec', name, 'python3', '-c', upgrade], check=True, timeout=60)
            check_args = [args.expect_registry_owner] if args.expect_registry_owner else []
            subprocess.run(['docker', 'exec', name, 'python3', '/tmp/check.py', *check_args],
                           check=True, timeout=180)
            subprocess.run(['docker', 'inspect', '--format', '{{.Image}}', name], check=True)
        finally:
            if created:
                subprocess.run(['docker', 'rm', '-f', name], check=True)


if __name__ == '__main__':
    main()
