"""Real systemd/package lifecycle in a disposable Ubuntu cloud-image VM.

Requires qemu-system-x86_64, qemu-img, genisoimage, ssh/scp and a verified cloud
image. Uses a private overlay, temporary SSH keys and loopback-only forwarding;
no physical devices or host directory sharing. Never installs on the host.
"""
import argparse
import hashlib
import json
from pathlib import Path
import secrets
import socket
import subprocess
import tempfile
import time
import uuid

from build_deb import build, __version__


CHECK = r'''
import grp, importlib.util, os, pathlib, pwd, stat, subprocess, time
import installed_native_check as native
from contextlib import contextmanager
from hashlib import sha256
from urllib.error import HTTPError
from urllib.parse import urlencode
from http.cookiejar import CookieJar
from urllib.request import HTTPCookieProcessor, Request, build_opener, urlopen
from zipfile import ZipFile
import json

# Measure the service actions requested by DeckLab's package scripts. Keep
# Ubuntu's needrestart in list mode so it cannot replace the collector itself.
os.environ['NEEDRESTART_MODE'] = 'l'
owner_password = pathlib.Path('/etc/decklab-check-web').read_text().strip()

def command(*args):
    return subprocess.check_output(args, text=True)
def station_request(url, **options):
    return urlopen(Request(url, headers={'Authorization': 'Bearer ' + owner_password}), **options)
def check_mcp():
    subprocess.run(['python3', '/tmp/installed_mcp_check.py', '--url', 'http://127.0.0.1:8898',
                    '--owner-token-env', 'DECKLAB_TOKEN'], env=dict(os.environ, DECKLAB_TOKEN=owner_password),
                   check=True, timeout=30)
def check_browser_session(browser):
    with browser.open('http://127.0.0.1:8898/api/access', timeout=5) as response:
        access = json.load(response)
        assert access['admin_signed_in'] is True and access['admin_browser_session'] is True

def first_login():
    # Persist the administrator password where both the Web service and
    # component updater will find it, including after a service restart.
    origin = 'http://127.0.0.1:8898'
    deadline = time.monotonic() + 30
    while time.monotonic() < deadline:
        try:
            with urlopen(origin + '/', timeout=2) as page:
                assert page.geturl() == origin + '/setup'
                break
        except OSError:
            time.sleep(.1)
    else:
        raise AssertionError('first-run page unavailable')
    try:
        urlopen(origin + '/api/devices', timeout=2).close()
    except HTTPError as error:
        assert error.code == 428
    else:
        raise AssertionError('device access before first login')
    body = urlencode({'password': owner_password, 'confirm': owner_password}).encode()
    request = Request(origin + '/setup', data=body, headers={'Origin': origin,
                      'Content-Type': 'application/x-www-form-urlencoded'})
    browser = build_opener(HTTPCookieProcessor(CookieJar()))
    with browser.open(request, timeout=5) as response:
        assert response.status == 200 and response.geturl() == origin + '/?setup=workstation'
    check_browser_session(browser)
    with station_request(origin + '/api/access', timeout=5) as response:
        assert json.load(response)['admin_signed_in'] is True
    print('PASS: first login saved through the installed setup form', flush=True)
    return browser

def ready():
    deadline = time.monotonic() + 30
    while time.monotonic() < deadline:
        try:
            with station_request('http://127.0.0.1:8898/api/health', timeout=2) as response:
                value = json.load(response)
                assert value['devices'] == 0
                return value['pid']
        except OSError:
            time.sleep(.1)
    raise AssertionError('collector/control not healthy')
def install(path):
    result = command('dpkg', '--force-confold', '-i', path)
    print(result, flush=True)
    return result
def installed_version():
    return command('dpkg-query', '-W', '-f=${Version}', package_name).strip()

def agent_ready():
    unit = 'decklab-agent-runner.service'
    socket = pathlib.Path('/run/decklab-agent-runner/control.sock')
    deadline = time.monotonic() + 30
    while time.monotonic() < deadline:
        if socket.is_socket() and subprocess.run(['systemctl', 'is-active', '--quiet', unit]).returncode == 0:
            break
        time.sleep(.1)
    else:
        subprocess.run(['systemctl', '--no-pager', 'status', unit], check=False)
        raise AssertionError('installed Agent runner did not start')
    pid = command('systemctl', 'show', '--property=MainPID', '--value', unit).strip()
    assert pathlib.Path('/proc', pid).stat().st_uid == pwd.getpwnam('decklab').pw_uid
    if pathlib.Path('/lib/systemd/system/decklab-agent-runner.service.d/60-docker.conf').is_file():
        group = grp.getgrnam('docker')
        status = pathlib.Path('/proc', pid, 'status').read_text()
        groups = next(line.split()[1:] for line in status.splitlines() if line.startswith('Groups:'))
        assert str(group.gr_gid) in groups, 'Agent runner did not receive the requested Docker group'
    print('PASS: installed Agent service and socket, with the Docker group when requested', flush=True)
def credentials(phase):
    args = ['--phase', phase, '--database', str(base / 'ssh-credentials-fixture.sqlite3')]
    installation = native.ROOT / 'installation.json'
    if installation.is_file() and json.loads(installation.read_bytes()).get('web_runtime') == 'go-v1':
        args.append('--native')
    subprocess.run(['sudo', '-u', 'decklab', 'python3', '/tmp/installed_ssh_credentials_check.py', *args],
                   check=True, timeout=20)

def check_web_component(expected_config):
    archive = pathlib.Path('/tmp/decklab-web-fixture.zip')
    if not archive.is_file():
        return
    metadata = json.loads(pathlib.Path('/tmp/decklab-web-fixture.json').read_text())

    def page(route):
        with station_request('http://127.0.0.1:8898' + route, timeout=5) as response:
            return response.read()

    def role(unit):
        return command('systemctl', 'show', '-p', 'MainPID', '-p', 'InvocationID', unit)

    def snapshot():
        return (json.loads(page('/healthz')), sha256(page('/index.html')).hexdigest(),
                tuple(role(unit) for unit in ('decklab-collector.service', 'decklab-agent-runner.service')))

    original, original_index, roles = snapshot()
    assert original['web_assets'] is None and original['web_runtime'] is None
    assert original['web_runtime_supported']
    with ZipFile(archive) as bundle:
        candidate_index = sha256(bundle.read('index.html')).hexdigest()

    command('decklab-web-update', '--archive', str(archive), '--sha256', metadata['sha256'])
    active, served_index, active_roles = snapshot()
    assert active['web_assets'] == {'version': metadata['version'], 'sha256': metadata['sha256']}
    assert bool(active['web_runtime']) == metadata['runtime']
    assert active['pid'] != original['pid'] and served_index == candidate_index
    assert active_roles == roles and ready() == first
    check_mcp()

    command('decklab-web-update', '--rollback')
    restored, served_index, restored_roles = snapshot()
    assert restored['web_assets'] == original['web_assets']
    assert restored['web_runtime'] == original['web_runtime']
    assert restored['pid'] != active['pid'] and served_index == original_index
    assert restored_roles == roles and ready() == first
    check_mcp()
    assert config.read_bytes() == expected_config and marker.read_text() == 'preserve runtime across service upgrades'
    print('PASS: installed updater switched and rolled back Web runtime without restarting the collector or Agent', flush=True)

def check_image_workspace(url, certificate):
    import tempfile
    from installed_image_workspace_check import check

    with tempfile.TemporaryDirectory(prefix='decklab-install-check-', dir='/run') as temporary:
        fixture = pathlib.Path(temporary)
        fixture.chmod(0o755)
        check(url, owner_password, certificate, fixture)
    assert ready() == first

@contextmanager
def https_acceptance(config):
    if not any(pathlib.Path(path).is_file() for path in (
            '/tmp/decklab-https-acceptance', '/tmp/installed_image_workspace_check.py')):
        yield (lambda: None), None
        return
    import http.client
    import ssl
    import tempfile
    import threading
    from http.server import BaseHTTPRequestHandler, HTTPServer

    original = config.read_bytes()
    with tempfile.TemporaryDirectory(prefix='decklab-https-proxy-') as directory:
        # The reverse proxy has its own certificate and uses no station code.
        proxy_cert, proxy_key = (pathlib.Path(directory) / name for name in ('proxy.crt', 'proxy.key'))
        subprocess.run(['openssl', 'req', '-new', '-x509', '-newkey', 'rsa:2048', '-nodes', '-days', '2',
                        '-subj', '/CN=localhost', '-addext', 'subjectAltName=IP:127.0.0.3',
                        '-keyout', proxy_key, '-out', proxy_cert], check=True, capture_output=True)
        proxy_context = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
        proxy_context.load_cert_chain(proxy_cert, proxy_key)
        proxy_trust = ssl.create_default_context(cafile=proxy_cert)

        def station_ca():
            authority = (base / 'web-tls' / 'issuer.pem').read_text().split('-----END CERTIFICATE-----', 1)[0]
            return authority + '-----END CERTIFICATE-----\n'

        def station_trust():
            return ssl.create_default_context(cadata=station_ca())

        class Proxy(BaseHTTPRequestHandler):
            def do_GET(self):
                with station_request(f'https://127.0.0.1:{port}/healthz', context=station_trust(), timeout=3) as reply:
                    body = reply.read()
                self.send_response(200)
                self.send_header('Content-Length', str(len(body)))
                self.end_headers()
                self.wfile.write(body)

        with HTTPServer(('127.0.0.3', 0), Proxy) as proxy:
            port = proxy.server_port
            proxy.socket = proxy_context.wrap_socket(proxy.socket, server_side=True)
            worker = threading.Thread(target=proxy.serve_forever)
            worker.start()
            try:
                config.write_bytes(original +
                                   ('\nDECKLAB_HTTPS_CERT_MODE=self-signed\n'
                                    f'DECKLAB_HTTPS_PORT={port}\n'
                                    'DECKLAB_HTTPS_LISTEN_ADDRESSES=127.0.0.1,127.0.0.2\n').encode())
                command('systemctl', 'restart', 'decklab.service')

                def verify():
                    with station_request('http://127.0.0.1:8898/healthz', timeout=5) as reply:
                        expected = json.load(reply)
                    for address, context in (('127.0.0.2', station_trust()), ('127.0.0.3', proxy_trust)):
                        connection = http.client.HTTPSConnection(address, port, timeout=5, context=context)
                        try:
                            connection.request('GET', '/healthz', headers={'Authorization': 'Bearer ' + owner_password})
                            reply = connection.getresponse()
                            assert reply.status == 200
                            status = json.load(reply)
                            assert status['pid'] == expected['pid'] and status['version'] == expected['version']
                        finally:
                            connection.close()
                    print('PASS: installed Web and independent TLS proxy both serve trusted HTTPS on the same port', flush=True)

                ready()
                verify()
                yield verify, (f'https://127.0.0.1:{port}', station_ca())
            finally:
                proxy.shutdown()
                worker.join()
                config.write_bytes(original)

subprocess.run(['apt-get', 'update', '-qq'], check=True)
previous = pathlib.Path('/tmp/decklab-previous.deb').is_file()
initial = '/tmp/decklab-previous.deb' if previous else '/tmp/decklab.deb'
package_name = command('dpkg-deb', '-f', '/tmp/decklab.deb', 'Package').strip()
# The VM harness uses ip to disconnect Internet routing after installing the test package.
subprocess.run(['apt-get', 'install', '-y', initial, 'iproute2', 'openssl'], check=True)
if previous:
    # Stage new dependencies while leaving the predecessor installed and running.
    subprocess.run(['apt-get', 'install', '-y', '--download-only', '/tmp/decklab.deb'], check=True)
# Keep the connected SSH path on the local virtual subnet, but remove Internet
# routing before MCP acceptance and upgrades. No pip or SDK is installed here.
for family in ('-4', '-6'):
    if command('ip', family, 'route', 'show', 'default').strip():
        subprocess.run(['ip', family, 'route', 'del', 'default'], check=True)
    assert not command('ip', family, 'route', 'show', 'default').strip()
assert importlib.util.find_spec('mcp') is None
assert not os.environ.get('DECKLAB_MCP_PYTHON')
browser = first_login()
first = ready()
fingerprint = pathlib.Path('/usr/lib/decklab/.collector-build-id')
installed_id = fingerprint.read_bytes()
base = pathlib.Path('/data/decklab-data')
marker = base / 'vm-preserve.log'
marker.write_text('preserve runtime across service upgrades')
os.chmod(marker, 0o660)
config = pathlib.Path('/etc/decklab/decklab.env')
saved = config.read_bytes() + b'\n# VM conffile preservation\n'
config.write_bytes(saved)

def reject_wrong_edition(first, check_https, expected_config):
    wrong_edition = pathlib.Path('/tmp/decklab-other-edition.deb')
    if wrong_edition.is_file():
        original_version = installed_version()
        original_id = fingerprint.read_bytes()
        rejected = subprocess.run(['dpkg', '--force-confold', '-i', str(wrong_edition)],
                                  stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True)
        assert rejected.returncode != 0 and 'DeckLab edition mismatch' in rejected.stdout, rejected.stdout
        assert installed_version() == original_version and fingerprint.read_bytes() == original_id
        assert config.read_bytes() == expected_config and marker.read_text() == 'preserve runtime across service upgrades'
        assert ready() == first
        check_https()
        assert command('dpkg-query', '-W', '-f=${db:Status-Status}', package_name).strip() == 'installed'
        assert not pathlib.Path('/run/decklab-downgrade-' + package_name).exists()
        agent_ready()
        print(f'PASS: rejected alternate edition while preserving version {original_version} and its services', flush=True)

def upgrade_previous(first, check_https, expected_config):
    original_version = installed_version()
    new_version = command('dpkg-deb', '-f', '/tmp/decklab.deb', 'Version').strip()
    command('dpkg', '--compare-versions', original_version, 'lt', new_version)
    reject_wrong_edition(first, check_https, expected_config)
    # Jammy APT needs its local file transport even with every remote dependency
    # already cached. The guest has no default routes at this point.
    upgrade = command('apt-get', 'install', '-y', '-o', 'Acquire::Retries=0',
                      '-o', 'Dpkg::Options::=--force-confold', '/tmp/decklab.deb')
    print(upgrade, flush=True)
    assert installed_version() == new_version
    collector_changed = fingerprint.read_bytes() != installed_id
    upgraded = ready()
    if collector_changed:
        assert 'collector restarted (collector code changed)' in upgrade
        assert upgraded != first
        print('PASS: real systemd upgrade restarts collector when its fingerprint changes', flush=True)
    else:
        assert 'collector kept running (collector code unchanged)' in upgrade
        assert upgraded == first
        print('PASS: real systemd upgrade retains collector when its fingerprint is unchanged', flush=True)
    assert config.read_bytes() == expected_config
    assert marker.read_text() == 'preserve runtime across service upgrades'
    assert not pathlib.Path('/run/decklab-collector-restart-required').exists()
    check_https()
    print(f'PASS: upgrade from {original_version} to {installed_version()} preserves configuration and runtime data', flush=True)
    return upgraded

with https_acceptance(config) as (check_https, image_https):
    if previous:
        first = upgrade_previous(first, check_https, config.read_bytes())
        # This exercises the native prerm/postinst abort-upgrade pair too.
        reject_wrong_edition(first, check_https, config.read_bytes())
    check_browser_session(browser)
    native.assert_dependencies('/tmp/decklab.deb')
    native.installed_layout(installed_version())
    agent_ready()
    check_mcp()
    if pathlib.Path('/tmp/installed_image_workspace_check.py').is_file():
        check_image_workspace(*image_https)
    account = pwd.getpwnam('decklab')
    control_pid = command('systemctl', 'show', '-p', 'MainPID', '--value', 'decklab.service').strip()
    assert pathlib.Path('/proc/' + control_pid).stat().st_uid == account.pw_uid
    for unit in ('decklab.service', 'decklab-collector.service'):
        assert command('systemctl', 'is-active', unit).strip() == 'active'
    subprocess.run(['decklabctl', 'devices'], env=dict(os.environ, DECKLAB_TOKEN=owner_password), check=True)
    credentials('seed')
    check_web_component(config.read_bytes())
    check_browser_session(browser)
    unchanged = install('/tmp/decklab.deb')
    assert 'collector kept running (collector code unchanged)' in unchanged
    assert ready() == first
    check_https()
    credentials('check')
    check_mcp()
    subprocess.run(['systemctl', 'restart', 'decklab.service'], check=True)
    assert ready() == first
    check_https()
    credentials('check')
check_mcp()
changed = install('/tmp/decklab-changed.deb')
assert 'collector restarted (collector code changed)' in changed
second = ready()
assert second != first
assert config.read_bytes() == saved
assert marker.read_text() == 'preserve runtime across service upgrades'
assert not pathlib.Path('/run/decklab-collector-restart-required').exists()
credentials('check')
reinstall = install('/tmp/decklab-changed.deb')
assert 'collector kept running (collector code unchanged)' in reinstall
assert ready() == second
credentials('check')
print('PASS: real systemd startup, unchanged/changed collector decisions and conffile/data preservation', flush=True)
if previous and native.package_field(initial, 'Version') == '1.19.185':
    # Exercise both service generations on the same guest, offline, without
    # replacing the live database or starting a second collector.
    for target in (initial, '/tmp/decklab.deb'):
        install(target)
        assert installed_version() == native.package_field(target, 'Version')
        current = ready()
        assert current != second and current == int(command(
            'systemctl', 'show', '-p', 'MainPID', '--value', 'decklab-collector.service'))
        second = current
        check_browser_session(browser)
        agent_ready()
        credentials('check')
        check_mcp()
        assert config.read_bytes() == saved and marker.read_text() == 'preserve runtime across service upgrades'
    native.installed_layout(installed_version())
    print('PASS: offline systemd downgrade to 1.19.185 and native re-upgrade retained state', flush=True)
subprocess.run(['dpkg', '--purge', package_name], check=True)
for unit in ('decklab.service', 'decklab-collector.service'):
    assert subprocess.run(['systemctl', 'is-active', '--quiet', unit]).returncode != 0
assert marker.is_file() and (base / 'registry.sqlite3').is_file()
credentials('purged')
registry = base / 'registry.sqlite3'
assert stat.S_IMODE(registry.stat().st_mode) == 0o600
os.chmod(registry, 0o660)
for snapshot in (base / 'backups').glob('*.sqlite3'):
    os.chmod(snapshot, 0o660)
install('/tmp/decklab.deb')
ready()
assert stat.S_IMODE(registry.stat().st_mode) == 0o600
credentials('check')
assert marker.read_text() == 'preserve runtime across service upgrades'
assert stat.S_IMODE(marker.stat().st_mode) == 0o660
subprocess.run(['dpkg', '--purge', package_name], check=True)
for unit in ('decklab.service', 'decklab-collector.service'):
    assert subprocess.run(['systemctl', 'is-active', '--quiet', unit]).returncode != 0
assert stat.S_IMODE(registry.stat().st_mode) == 0o600
credentials('purged')
print('PASS: purge/fresh reinstall preserves private credentials and snapshots, ordinary log permissions and runtime data', flush=True)
print('NOT COVERED: physical UART/USB recovery or Windows behavior', flush=True)
'''


def changed_package(package, root):
    stage = root / 'changed-package'
    subprocess.run(['dpkg-deb', '-R', str(package), str(stage)], check=True)
    code = stage / 'usr/lib/decklab'
    original_id = (code / '.collector-build-id').read_text().strip()
    # Source and dependency inputs are deliberately absent from the installer.
    # Test the service lifecycle with a distinct fingerprint. Package tests
    # separately check which source changes must change that fingerprint.
    if len(original_id) != 64 or not all(c in '0123456789abcdef' for c in original_id):
        raise ValueError('missing build fingerprint in the package under test')
    new_id = hashlib.sha256(('vm-collector-change:' + original_id).encode('ascii')).hexdigest()
    (code / '.collector-build-id').write_text(new_id + '\n')
    preinst = stage / 'DEBIAN/preinst'
    preinst_text = preinst.read_text()
    if original_id not in preinst_text or original_id == new_id:
        raise ValueError('collector fixture does not match the extracted package fingerprint')
    preinst.write_text(preinst_text.replace(original_id, new_id))
    control = stage / 'DEBIAN/control'
    control_text = control.read_text()
    version = next(line.split(': ', 1)[1] for line in control_text.splitlines()
                   if line.startswith('Version: '))
    control.write_text(control_text.replace('Version: ' + version + '\n',
                                           'Version: ' + version + '+vmcheck1\n'))
    result = root / 'decklab-changed.deb'
    subprocess.run(['dpkg-deb', '--root-owner-group', '-Zgzip', '-z1', '--build', str(stage), str(result)], check=True)
    return result


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--image', type=Path, required=True)
    parser.add_argument('--sha256', required=True, help='expected hash from the cloud image provider')
    parser.add_argument('--accel', choices=('kvm', 'tcg'), default='kvm')
    parser.add_argument('--runtime', type=Path, help='prepared native desktop worker directory')
    parser.add_argument('--terminal-worker', type=Path, help='prepared terminal worker directory for a source build')
    parser.add_argument('--package', type=Path, help='test this already-built package instead of building')
    parser.add_argument('--upgrade-from', type=Path, help='previously released package to install first')
    parser.add_argument('--wrong-edition', type=Path, help='alternate-channel package to reject before and after that upgrade')
    parser.add_argument('--web-archive', type=Path, help='Web component bound to the package under test')
    parser.add_argument('--web-metadata', type=Path, help='reviewed metadata for --web-archive')
    parser.add_argument('--image-workspace', action='store_true', help='exercise local image import via installed HTTPS MCP and Web')
    parser.add_argument('--https-coexistence', action='store_true',
                        help='verify native HTTPS and a second TLS proxy across upgrade, reinstall and Web restart')
    args = parser.parse_args()
    if not args.package and not args.terminal_worker:
        parser.error('building from source requires --terminal-worker')
    if bool(args.web_archive) != bool(args.web_metadata):
        parser.error('--web-archive and --web-metadata must be provided together')
    if args.wrong_edition and not args.upgrade_from:
        parser.error('--wrong-edition requires --upgrade-from')
    for package_path in (args.package, args.upgrade_from, args.wrong_edition, args.web_archive, args.web_metadata):
        if package_path is not None and not package_path.is_file():
            parser.error('package must be an existing regular file: ' + str(package_path))
    image = args.image.resolve()
    if not image.is_file():
        parser.error('image must be a regular cloud image file')
    digest = hashlib.sha256()
    with image.open('rb') as source:
        for chunk in iter(lambda: source.read(1024 * 1024), b''):
            digest.update(chunk)
    expected = args.sha256.lower()
    if digest.hexdigest() != expected:
        parser.error('cloud image checksum mismatch; no VM started')
    print('Cloud image checksum verified:', expected, flush=True)
    info = json.loads(subprocess.check_output(['qemu-img', 'info', '--output=json', str(image)]))
    if info['format'] not in ('qcow2', 'raw'):
        parser.error('unsupported backing image format')
    with tempfile.TemporaryDirectory(prefix='decklab-systemd-vm-') as directory:
        root = Path(directory)
        package = (args.package.resolve() if args.package else
                   build(root, __version__, runtime=args.runtime, terminal_worker=args.terminal_worker))
        changed = changed_package(package, root)
        key = root / 'key'
        subprocess.run(['ssh-keygen', '-q', '-t', 'ed25519', '-N', '', '-f', str(key)], check=True)
        (root / 'user-data').touch(mode=0o600)
        (root / 'meta-data').write_text('instance-id: decklab-' + uuid.uuid4().hex + '\nlocal-hostname: decklab-check\n')
        (root / 'user-data').write_text('#cloud-config\nusers:\n  - name: decklab\n'
            '    sudo: ALL=(ALL) NOPASSWD:ALL\n    shell: /bin/bash\n    ssh_authorized_keys:\n'
            '      - ' + key.with_suffix('.pub').read_text().strip() + '\n'
            'write_files:\n  - path: /etc/systemd/system/decklab-collector.service.d/check.conf\n'
            '    content: |\n      [Service]\n      Environment=DECKLAB_BY_PATH=/tmp/no-serial-devices\n'
            '  - path: /etc/decklab-check-web\n    permissions: "0600"\n'
            f'    content: |\n      {secrets.token_hex(24)}\n'
            'runcmd:\n  - [mkdir, -p, /tmp/no-serial-devices]\n')
        subprocess.run(['genisoimage', '-quiet', '-output', str(root / 'seed.iso'), '-volid', 'cidata',
                        '-joliet', '-rock', str(root / 'user-data'), str(root / 'meta-data')], check=True)
        disk = root / 'disk.qcow2'
        subprocess.run(['qemu-img', 'create', '-f', 'qcow2', '-F', info['format'], '-b', str(image), str(disk)], check=True)
        subprocess.run(['qemu-img', 'resize', str(disk), '8G'], check=True)
        with socket.socket() as reservation:
            reservation.bind(('127.0.0.1', 0))
            port = reservation.getsockname()[1]
        ssh = ['ssh', '-F', '/dev/null', '-i', str(key), '-p', str(port), '-o', 'BatchMode=yes',
               '-o', 'IdentitiesOnly=yes', '-o', 'PasswordAuthentication=no',
               '-o', 'StrictHostKeyChecking=accept-new', '-o', 'UserKnownHostsFile=' + str(root / 'known_hosts'),
               '-o', 'ConnectTimeout=2', 'decklab@127.0.0.1']
        with (root / 'boot.log').open('wb') as log:
            vm = subprocess.Popen(['qemu-system-x86_64', '-accel', args.accel, '-m', '1536', '-smp', '2',
                '-display', 'none', '-serial', 'stdio', '-monitor', 'none',
                '-drive', 'file=' + str(disk) + ',if=virtio,format=qcow2',
                '-drive', 'file=' + str(root / 'seed.iso') + ',media=cdrom,readonly=on',
                '-netdev', 'user,id=net0,hostfwd=tcp:127.0.0.1:' + str(port) + '-:22',
                '-device', 'virtio-net-pci,netdev=net0'], stdout=log, stderr=log)
            try:
                deadline = time.monotonic() + 180
                while True:
                    if vm.poll() is not None:
                        raise RuntimeError('VM exited: ' + (root / 'boot.log').read_text(errors='replace')[-2000:])
                    if subprocess.run(ssh + ['true'], stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL).returncode == 0:
                        break
                    if time.monotonic() >= deadline:
                        raise RuntimeError('VM SSH timeout: ' + (root / 'boot.log').read_text(errors='replace')[-2000:])
                    time.sleep(.5)
                subprocess.run(ssh + ['cloud-init status --wait'], check=True, timeout=180)
                check = root / 'check.py'
                check.write_text(CHECK)
                scp = ['scp', '-F', '/dev/null', '-i', str(key), '-P', str(port), '-o', 'BatchMode=yes',
                       '-o', 'IdentitiesOnly=yes', '-o', 'PasswordAuthentication=no',
                       '-o', 'StrictHostKeyChecking=yes', '-o', 'UserKnownHostsFile=' + str(root / 'known_hosts')]
                files = [(package, 'decklab.deb'), (changed, 'decklab-changed.deb'), (check, 'check.py'),
                         (Path(__file__).with_name('installed_mcp_check.py'), 'installed_mcp_check.py'),
                         (Path(__file__).with_name('installed_native_check.py'), 'installed_native_check.py'),
                         (Path(__file__).with_name('installed_ssh_credentials_check.py'),
                          'installed_ssh_credentials_check.py')]
                if args.upgrade_from:
                    files.append((args.upgrade_from.resolve(), 'decklab-previous.deb'))
                if args.image_workspace:
                    files.append((Path(__file__).with_name('installed_image_workspace_check.py'),
                                  'installed_image_workspace_check.py'))
                if args.https_coexistence:
                    flag = root / 'decklab-https-acceptance'
                    flag.touch()
                    files.append((flag, flag.name))
                if args.wrong_edition:
                    files.append((args.wrong_edition.resolve(), 'decklab-other-edition.deb'))
                if args.web_archive:
                    files.extend(((args.web_archive.resolve(), 'decklab-web-fixture.zip'),
                                  (args.web_metadata.resolve(), 'decklab-web-fixture.json')))
                for source, destination in files:
                    subprocess.run(scp + [str(source), 'decklab@127.0.0.1:/tmp/' + destination], check=True)
                subprocess.run(ssh + ['sudo env DEBIAN_FRONTEND=noninteractive python3 /tmp/check.py'], check=True, timeout=600)
                print('Tested cloud image SHA-256:', expected)
            finally:
                vm.terminate()
                try:
                    vm.wait(timeout=10)
                except subprocess.TimeoutExpired:
                    vm.kill()
                    vm.wait(timeout=5)


if __name__ == '__main__':
    main()
