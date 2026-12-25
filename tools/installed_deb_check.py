"""Run as root only inside tools/test_deb_container.py's disposable test image."""
import importlib.util
import json
import os
from pathlib import Path
import pwd
import signal
import socket
import stat
import subprocess
import sys
import time
from urllib.error import HTTPError
from urllib.parse import urlencode
from urllib.request import Request, urlopen

if __package__:
    from . import installed_native_check as native
else:
    import installed_native_check as native


def main():
    if not __debug__ or not Path('/.dockerenv').is_file() or Path(__file__) != Path('/tmp/check.py'):
        raise RuntimeError('run this fixture only through test_deb_container.py')
    assert importlib.util.find_spec('mcp') is None, 'Target system Python must have no MCP SDK'
    try:
        socket.create_connection(('1.1.1.1', 443), timeout=1).close()
    except OSError:
        pass
    else:
        raise AssertionError('Installed acceptance must run after container network disconnection')
    base = Path('/data/decklab-data')
    config = Path('/etc/decklab/decklab.env')
    account = pwd.getpwnam('decklab')
    incoming = Path('/tmp/decklab.deb')
    old = Path('/tmp/decklab-previous.deb')
    addon = Path('/tmp/desktop-component.deb')
    package = native.package_field(incoming, 'Package')
    version = native.package_field(incoming, 'Version')
    assert package in ('decklab', 'decklab-station')
    native.assert_dependencies(incoming)
    if addon.exists():
        assert package == 'decklab-station' and native.package_field(addon, 'Package') == 'decklab-desktop'
        assert native.package_field(addon, 'Version') == version
        native.assert_dependencies(addon)
    upgrade = old.is_file() and native.package_field(old, 'Package') != 'seriald'
    previous = native.package_field(old, 'Version') if upgrade else ''
    rollback = previous == '1.19.185'
    restart_marker = Path('/run/decklab-collector-restart-required')
    registry = base / 'registry.sqlite3'
    os.umask(0o007)
    empty = Path('/tmp/no-serial-devices')
    empty.mkdir()
    empty.chmod(0o755)
    socket_dir = Path('/run/decklab')
    socket_dir.mkdir(exist_ok=True)
    os.chown(socket_dir, account.pw_uid, account.pw_gid)
    os.chmod(socket_dir, 0o750)
    environment = dict(os.environ, DECKLAB_BASE=str(base), DECKLAB_STATIC='/usr/lib/decklab',
                       DECKLAB_SOCKET='/run/decklab/collector.sock', DECKLAB_BY_PATH=str(empty),
                       DECKLAB_AUTH_TOKEN='', DECKLAB_BIND='127.0.0.1', DECKLAB_PORT='18898',
                       HOME=account.pw_dir, PATH='/usr/sbin:/usr/bin:/sbin:/bin')
    for name in ('PYTHONPATH', 'PYTHONHOME', 'VIRTUAL_ENV', 'DECKLAB_REGISTRY_OWNER'):
        environment.pop(name, None)
    workers = []
    station_url = 'http://127.0.0.1:18898'
    owner_password = 'installed package fixture password'

    def check_launcher(expected, *args):
        # A desktop user outside the service group knows neither the port
        # nor the station credentials. Without a GUI the launcher prints
        # exactly the URL that it would hand to the browser.
        user = pwd.getpwnam('nobody')
        output = subprocess.check_output(
            ['/usr/bin/decklab-open', *args], text=True, timeout=20,
            user=user.pw_uid, group=user.pw_gid, extra_groups=[],
            env={'PATH': '/usr/bin:/bin', 'HOME': '/tmp', 'LANG': 'C'})
        assert output == expected, 'unexpected local browser target'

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
        check_launcher(station_url + '/setup\n')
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
        check_launcher(station_url + '/\n')
        check_launcher('', '--setup-only')
        print('PASS: unprivileged launcher found the actual port and skipped setup after sign-in', flush=True)
        print('PASS: first installed launch requires setup; local browser access requires authentication afterward', flush=True)

    def start(program, *args, env=None):
        process = subprocess.Popen([program, *args], env=env or environment, start_new_session=True,
                                   user=account.pw_uid, group=account.pw_gid,
                                   extra_groups=os.getgrouplist('decklab', account.pw_gid))
        workers.append(process)
        return process

    def stop(process, clean=False):
        if process.poll() is None:
            # Mirror the installed collector's KillMode=mixed. Let it close
            # its registry first and escalate to the group on timeout.
            if process.args[0] == '/usr/bin/decklab-collector':
                process.terminate()
            else:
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

    def credentials(phase, driver, legacy=False, native_db=False):
        folder = base / 'legacy-credentials' if legacy and not native_db else base
        if legacy and phase == 'seed':
            folder.mkdir(mode=0o700)
            os.chown(folder, account.pw_uid, account.pw_gid)
        subprocess.run(['runuser', '-u', 'decklab', '--', driver, '/tmp/installed_ssh_credentials_check.py',
                        '--phase', phase, '--database', str(folder / 'ssh-credentials-fixture.sqlite3'),
                        *([] if legacy else ['--native'])], env=environment, check=True, timeout=35)

    def check_mcp(driver):
        subprocess.run([driver, '/tmp/installed_mcp_check.py', '--url', station_url,
                        '--owner-token-env', 'DECKLAB_TEST_OWNER'],
                       env=dict(environment, DECKLAB_TEST_OWNER=owner_password), check=True, timeout=40)

    def installed_version():
        return subprocess.check_output(['dpkg-query', '-W', '-f=${Version}', package], text=True).strip()

    def assert_preserved():
        assert config.read_bytes() == original + b'\n# installation preservation fixture\n'
        assert sentinel.read_text() == 'runtime data must survive'
        if upgrade:
            assert upgrade_file.read_text() == 'fixture before upgrade'

    def legacy_station(seed):
        assert installed_version() == previous
        # Keep the first-run administrator setup available to the candidate.
        env = dict(environment, DECKLAB_AUTH_TOKEN=owner_password) if seed else environment
        collector = start('/usr/bin/decklab-collector', env=env)
        control = start('/usr/bin/decklab-control', env=env)
        try:
            ready()
            check_mcp(sys.executable)
            credentials('seed' if seed else 'check', sys.executable, legacy=True)
            if not seed:
                # The previous Store must read a database generated by Go, too.
                credentials('check', sys.executable, legacy=True, native_db=True)
            assert registry.is_file()
        finally:
            stop(control)
            stop(collector)

    if upgrade:
        assert native.package_field(old, 'Package') == package and installed_version() == previous
        subprocess.run(['dpkg', '--compare-versions', previous, 'lt', version], check=True)
        # Reproduce the legacy directory in this disposable upgrade fixture.
        helper_dir = Path('/usr/libexec/decklab')
        if helper_dir.is_dir() and not helper_dir.is_symlink():
            helper_dir.chmod(0o775)
        upgrade_file = base / 'upgrade-retention.log'
        upgrade_file.write_text('fixture before upgrade')
        saved = config.read_bytes() + b'\n# existing station before upgrade\n'
        config.write_bytes(saved)
        if rollback:
            legacy_station(True)
            native.stale_cache(legacy=True)

    with native.isolated_driver() as driver:
        if upgrade:
            subprocess.run(['dpkg', '--force-confold', '-i', str(incoming)], check=True)
            assert config.read_bytes() == saved and upgrade_file.read_text() == 'fixture before upgrade'
            print(f'PASS: upgraded {package} from {previous} to {version} with station data intact', flush=True)
        assert installed_version() == version
        metadata = native.installed_layout(version)
        if package == 'decklab-station':
            assert not native.DESKTOP.parent.exists(), 'station should run independently of the desktop worker'
        assert stat.S_IMODE(base.stat().st_mode) == 0o2770
        assert base.stat().st_uid == account.pw_uid
        assert config.stat().st_uid == 0
        assert config.stat().st_gid == account.pw_gid
        assert stat.S_IMODE(config.stat().st_mode) == 0o640
        helper = Path('/usr/libexec/decklab/rescue.sh')
        for directory in helper.parents:
            info = directory.lstat()
            assert stat.S_ISDIR(info.st_mode) and info.st_uid == 0 and not info.st_mode & 0o022, directory
        info = helper.lstat()
        assert stat.S_ISREG(info.st_mode) and info.st_uid == 0 and info.st_mode & 0o111 and not info.st_mode & 0o022
        tools = Path('/usr/lib/decklab/platform-tools')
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

        def as_service(script, *args, timeout=40):
            subprocess.run(['runuser', '-u', 'decklab', '--', driver, '/tmp/' + script, *args],
                           env=environment, check=True, timeout=timeout)

        as_service('installed_native_check.py')
        try:
            collector = start('/usr/bin/decklab-collector')
            agent_socket = str(socket_dir / 'agent.sock')
            agent = start('/usr/bin/decklab-control', '--serve-agent', agent_socket)
            # Mirror RuntimeDirectory and its mode from decklab.service.
            browser_dir = Path('/run/decklab-web')
            browser_dir.mkdir(exist_ok=True)
            os.chown(browser_dir, account.pw_uid, account.pw_gid)
            browser_dir.chmod(0o755)
            control = start('/usr/bin/decklab-web', '--agent-socket', agent_socket,
                            env=dict(environment, RUNTIME_DIRECTORY=str(browser_dir)))
            setup_admin()
            ready()
            assert Path(agent_socket).is_socket() and agent.poll() is None
            with station_request('/api/health') as response:
                first_health = json.load(response)
            first_pid = first_health['pid']
            assert first_pid == collector.pid and first_health['version'] == version
            declared_owner = metadata.get('registry_owner_default', 'go')
            expected_owner = sys.argv[1] if len(sys.argv) > 1 else declared_owner
            assert declared_owner == expected_owner == 'go'
            assert first_health['registry_owner'] == expected_owner
            print(f'PASS: installed collector uses {expected_owner} as the default registry owner', flush=True)
            installed_id = (native.ROOT / '.collector-build-id').read_bytes()
            assert installed_id.strip()
            if old.exists():
                if rollback:
                    assert restart_marker.is_file(), 'new collector did not request a restart'
                # This fixture starts the new collector without systemd.
                restart_marker.unlink(missing_ok=True)
            stop(control, clean=True)
            assert not (browser_dir / 'listener').exists(), 'stopped Web left a browser target behind'
            subprocess.run(['dpkg', '--force-confold', '-i', str(incoming)], check=True)
            assert not restart_marker.exists(), 'unchanged collector code requested a restart'
            assert_preserved()
            control = start('/usr/bin/decklab-control')
            ready()
            with station_request('/api/health') as response:
                installed_pid = json.load(response)['pid']
            assert installed_pid == first_pid
            print('PASS: unchanged collector fingerprint keeps the existing collector PID', flush=True)
            credentials('seed', driver)
            stop(control, clean=True)
            cached = native.stale_cache()
            subprocess.run(['dpkg', '--force-confold', '-i', str(incoming)], check=True)
            assert not cached.exists(), 'stale Python cache survived install'
            assert not restart_marker.exists(), 'same-code reinstall requested a collector restart'
            assert (native.ROOT / '.collector-build-id').read_bytes() == installed_id
            native.installed_layout(version)
            control = start('/usr/bin/decklab-control')
            ready()
            with station_request('/api/health') as response:
                health = json.load(response)
                assert health['pid'] == installed_pid and health['version'] == version
            assert_preserved()
            credentials('check', driver)
            check_mcp(driver)
            as_service('installed_desktop_check.py', '--native-pixels', str(native.GATEWAY))
            for name in ('decklabctl.py', 'serialctl.py', 'client-downloads.json'):
                assert not os.path.lexists(native.ROOT / name), name
                try:
                    with station_request('/' + name):
                        raise AssertionError('retired client still served: ' + name)
                except HTTPError as error:
                    with error:
                        assert error.code == 404, error.code
            if metadata['profile'] in ('complete', 'station'):
                native.flash_materials(metadata, environment)
                access_config = Path('/tmp/access-fixture.env')
                access_config.write_text('DECKLAB_BASE=/data/decklab-data\nDECKLAB_BIND=127.0.0.1\nDECKLAB_PORT=18898\n')
                access = json.loads(subprocess.check_output(['/usr/bin/decklab-access', '--config', str(access_config), '--json'],env=environment,text=True))
                assert access['urls'][0].startswith(station_url + '/share/'), access.get('expires_in')
                with station_request('/api/image-library') as response:
                    assert json.load(response)['artifacts'] == []
                with station_request('/static/app.js') as response:
                    assert b'/api/image-library' in response.read()
                print('PASS: installed browser access links, image cache API and workbench asset', flush=True)
            if addon.is_file():
                subprocess.run(['dpkg', '-i', str(addon)], check=True)
            if addon.is_file() or package == 'decklab':
                native.desktop_layout()
                as_service('test_desktop_security.py', '--executable', str(native.DESKTOP), timeout=120)
                as_service('installed_desktop_check.py', '--native-worker', str(native.DESKTOP))
            if addon.is_file():
                subprocess.run(['dpkg', '--purge', 'decklab-desktop'], check=True)
                assert not native.DESKTOP.parent.exists()
                assert control.poll() is None and collector.poll() is None
                print('PASS: installed and removed matching desktop component with station live', flush=True)
            for worker, role in ((agent, 'station-agent'), (collector, 'station-collector'), (control, 'station-web')):
                process = Path('/proc') / str(worker.pid)
                command = (process / 'cmdline').read_bytes().split(b'\0')
                assert command[:2] == [bytes(native.GATEWAY), role.encode()]
                if role == 'station-collector' and metadata.get('flash_executor'):
                    bundled = b'--bundled-flash-executor'
                    assert command.count(bundled) == 1 and b'--flash-executor' not in command
                    assert command[command.index(bundled) + 1] == metadata['flash_executor'].encode()
            worker_users = []
            for process in Path('/proc').glob('[0-9]*'):
                try:
                    command = (process / 'cmdline').read_bytes().split(b'\0')[0]
                    uid = (process / 'status').read_text().split('Uid:', 1)[1].split()[0]
                    if command == bytes(native.GATEWAY):
                        worker_users.append(uid)
                    if uid == str(account.pw_uid):
                        assert b'python' not in command.lower() and b'container-test-driver' not in command
                except (OSError, IndexError):
                    pass
            assert worker_users and set(worker_users) == {str(account.pw_uid)}, worker_users
            stop(control, clean=True)
            control = start('/usr/bin/decklab-control')
            ready()
            check_mcp(driver)
            with station_request('/api/health') as response:
                assert json.load(response)['pid'] == installed_pid
            credentials('check', driver)
            assert importlib.util.find_spec('mcp') is None
            assert collector.poll() is None
            subprocess.run(['/usr/bin/decklabctl', '--url', station_url, 'devices'], check=True,
                           env=dict(os.environ, DECKLAB_TOKEN=owner_password))
            subprocess.run(['/usr/bin/decklab-admin', '--help'], check=True, stdout=subprocess.DEVNULL)
            print('PASS: network-disabled service-account API/CLI/MCP and independent control restart', flush=True)
        finally:
            for process in reversed(workers):
                stop(process)

    if rollback:
        # Restore the system interpreter before unpacking the published .185
        # package. Verify its actual collector, access policy, registry and MCP.
        subprocess.run(['dpkg', '--force-downgrade', '--force-confold', '-i', str(old)], check=True)
        assert_preserved()
        assert (native.ROOT / 'decklab_core/version.py').is_file()
        assert (native.ROOT / '.collector-build-id').read_bytes() != installed_id
        legacy_station(False)
        assert_preserved()
        print(f'PASS: {previous} -> {version} -> {previous} real downgrade and service checks', flush=True)

    with native.isolated_driver() as driver:
        if rollback:
            subprocess.run(['dpkg', '--force-confold', '-i', str(incoming)], check=True)
            assert installed_version() == version
            native.installed_layout(version)
            assert_preserved()
            credentials('check', driver)
        subprocess.run(['dpkg', '--purge', package], check=True)
        assert sentinel.read_text() == 'runtime data must survive'
        assert (base / 'registry.sqlite3').is_file()
        assert not Path('/usr/bin/decklab-collector').exists()
        assert not (native.ROOT / 'mcp-runtime').exists() and not native.DESKTOP.parent.exists()
        assert not native.GATEWAY.exists()
        credentials('purged', driver)
        assert stat.S_IMODE(registry.stat().st_mode) == 0o600
        # Reproduce retained legacy permissions after checking that purge kept private
        # data intact. The fixture DB remains owner-only; old registries/snapshots must
        # be tightened by postinst itself, before any Store has a chance to open them.
        os.chmod(registry, 0o660)
        for snapshot in (base / 'backups').glob('*.sqlite3'):
            os.chmod(snapshot, 0o660)
        subprocess.run(['dpkg', '--force-confold', '-i', '/tmp/decklab.deb'], check=True)
        assert stat.S_IMODE(registry.stat().st_mode) == 0o600
        credentials('check', driver)
        assert stat.S_IMODE(sentinel.stat().st_mode) == 0o660
        assert sentinel.read_text() == 'runtime data must survive'
        subprocess.run(['dpkg', '--purge', package], check=True)
        assert not Path('/usr/bin/decklab-collector').exists()
        assert not (native.ROOT / 'mcp-runtime').exists() and not native.DESKTOP.parent.exists()
        assert not native.GATEWAY.exists()
        assert stat.S_IMODE(registry.stat().st_mode) == 0o600
        credentials('purged', driver)
        print('PASS: purge/fresh reinstall preserves private credentials and snapshots, ordinary log permissions and runtime data', flush=True)
        print('NOT COVERED: systemd activation, real UART, privileged USB recovery', flush=True)


if __name__ == '__main__':
    main()
