#!/usr/bin/env python3
"""Exercise an unpacked macOS workstation with private PTYs and no physical devices."""
import argparse
import errno
import fcntl
from http.client import HTTPResponse
from contextlib import contextmanager
import json
import os
from pathlib import Path
import re
import secrets
import select
import signal
import socket
import ssl
import subprocess
import sys
import tempfile
import time
from urllib.error import HTTPError, URLError
from urllib.parse import urlencode
from urllib.request import build_opener, HTTPCookieProcessor, HTTPSHandler, ProxyHandler, Request


ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT))
from tools.check_macos_binaries import check_bundle
from tools.check_macos_cases import check_cases


def check_clients(app, scratch):
    """Run the same CLI, archive and runner contracts as other installers."""
    env = dict(HOME=str(scratch), TMPDIR=str(scratch), PATH=os.defpath,
               PYTHONPATH=str(ROOT / 'tests'), NO_PROXY='127.0.0.1,localhost',
               DECKLAB_TEST_NATIVE_GATEWAY=str(app / 'decklab'))
    tests = ['test_native_cli', 'test_native_archive_search']
    importer = app / 'flash/decklab-import'
    if importer.is_file():
        env['DECKLAB_TEST_MAC_IMPORTER'] = str(importer)
        tests.append('test_image_import.LocalImageImport')
    runner = app / 'decklab-visual-runner'
    if runner.is_file():
        env['DECKLAB_TEST_VISUAL_RUNNER'] = str(runner)
        tests.append('test_device_agent.LightweightAgentTests')
    subprocess.run([sys.executable, '-B', '-m', 'unittest', *tests],
                   cwd=ROOT, env=env, check=True, timeout=180)
    print('OK: packaged ' + ', '.join(tests))


@contextmanager
def station(argv, env, *, expected_status=0):
    with subprocess.Popen(argv, env=env, stdin=subprocess.DEVNULL, stdout=subprocess.PIPE) as proc:
        try:
            if not select.select([proc.stdout], [], [], 30)[0]:
                raise TimeoutError('Station readiness timeout')
            ready = re.search(rb'http://127\.0\.0\.1:\d+/', proc.stdout.readline(1024))
            if not ready:
                raise RuntimeError('Missing loopback URL')
            yield ready.group().decode().rstrip('/'), proc.pid
        finally:
            if proc.poll() is None:
                proc.terminate()
            try:
                status = proc.wait(20)
            except subprocess.TimeoutExpired:
                proc.kill()
                proc.wait()
                raise
        if status != expected_status:
            raise RuntimeError(f'Station exited with status {status}, expected {expected_status}')


@contextmanager
def terminal(directory):
    master, slave = os.openpty()
    try:
        device = os.ttyname(slave)
        os.close(slave)
        pending = directory.parent / '.next'
        pending.symlink_to(device)
        pending.replace(directory / 'fixture')
        yield master
    finally:
        os.close(master)


def retry(read, valid, description):
    deadline = time.monotonic() + 20
    while True:
        value = read()
        if valid(value):
            return value
        if time.monotonic() >= deadline:
            raise TimeoutError(description)
        time.sleep(0.1)


def check_owner(path, pid):
    # Inspect the collector without opening another reader. A read/write
    # descriptor would also violate the one reader + write-only rule.
    if sys.platform == 'darwin':
        report = subprocess.check_output(
            ['/usr/sbin/lsof', '-nP', '-a', '-p', str(pid), '-F0fa', '--', str(path.resolve(strict=True))],
            timeout=10)
        modes = re.findall(rb'\x00a([^\x00]*)\x00', report)
        if sorted(modes) != [b'r', b'w']:
            raise RuntimeError('Expected one read-only and one write-only serial descriptor')
    # Darwin PTYs can accept another open even after TIOCEXCL. The
    # collector's advisory lock must still exclude a cooperating client.
    try:
        probe = os.open(path, os.O_WRONLY | os.O_NOCTTY | os.O_NONBLOCK)
    except OSError as error:
        if error.errno != errno.EBUSY:
            raise
        return
    try:
        fcntl.flock(probe, fcntl.LOCK_EX | fcntl.LOCK_NB)
    except BlockingIOError:
        return
    finally:
        os.close(probe)
    raise RuntimeError('The active PTY accepted a second exclusive lock')


def station_children(binary, parent):
    """Only examine direct children of this test's private station."""
    result = {}
    scan = subprocess.run(['/usr/bin/pgrep', '-P', str(parent)], capture_output=True, timeout=5)
    for child in scan.stdout.split():
        row = subprocess.run(['/bin/ps', '-ww', '-p', child.decode(), '-o', 'ppid=,command='],
                             capture_output=True, text=True, timeout=5)
        fields = row.stdout.strip().split(None, 1)
        if len(fields) != 2 or fields[0] != str(parent):
            continue
        for role in ('web', 'agent'):
            if fields[1] == f'{binary} station-child {role}':
                if role in result:
                    raise RuntimeError('Duplicate child process')
                result[role] = int(child)
    return result


def agent_pid(base):
    with socket.socket(socket.AF_UNIX, socket.SOCK_STREAM) as client:
        client.settimeout(3)
        client.connect(str(base / 'agent.sock'))
        client.sendall(b'GET /healthz HTTP/1.0\r\nHost: localhost\r\n\r\n')
        with HTTPResponse(client) as response:
            response.begin()
            result = json.load(response)
            if response.status != 200 or result['role'] != 'agent' or result['ok'] is not True:
                raise RuntimeError('Bad private Agent health response')
            return result['pid']


def identify_fixture(api, master, target, *, serial='BOARD-A', during=None, after=None):
    """Reply to the normal identification task on a private PTY. Never run its command."""
    def receive(ending):
        data = bytearray()
        end = time.monotonic() + 10
        while not data.endswith(ending):
            remaining = end - time.monotonic()
            if remaining <= 0 or not select.select([master], [], [], remaining)[0]:
                raise TimeoutError('Missing identification frame')
            chunk = os.read(master, 4096)
            if not chunk or len(data) > 65536:
                raise RuntimeError('Invalid identification frame')
            data.extend(chunk)
        return bytes(data)

    request = {key: target[key] for key in ('client_id', 'key', 'connection_id')}
    task = api('/api/task-start', dict(request, kind='identify', request_id=secrets.token_hex(16)))['task']
    if receive(b'\r') != b'\r':
        raise RuntimeError('Unexpected identification prompt')
    os.write(master, b'\r\nroot@fixture:~# ')
    wire = receive(b'"$__decklab_command"\r')
    match = re.search(rb"'__SD_CHECK_' '([0-9a-f]{24}__)'", wire)
    if not match:
        raise RuntimeError('Missing identification marker')
    nonce = match[1]
    payload = b''.join(line.split(b"'", 1)[1][:-1] for line in wire.split(b'\r')[:-2])
    if nonce not in payload or b'HOST=' not in payload:
        raise RuntimeError('Unexpected identification request')
    os.write(master, b'\r\n__SD_CHECK_' + nonce + b':' + payload + b'\r\n# ')
    receive(b'unset __decklab_command\r')
    if during:
        during()
    os.write(master, b'\r\n__SD_B_' + nonce + b'\r\nHOST=fixture\r\nSERIAL=' + serial.encode('ascii') +
                     b'\r\nMODEL=fixture\r\nSSHD=inactive\r\n__SD_E_' + nonce + b'\r\n# ')
    if after:
        after()
    result = retry(lambda: api('/api/task?id=' + task['id'])['task'],
                   lambda t: t['state'] in ('failed', 'completed', 'cancelled'), 'Identification timeout')
    if result['state'] != 'completed':
        raise RuntimeError('Could not identify the private PTY')
    return task['id']


def check_usb_topology(api, operator):
    # Read the registry only. No USB scan, board probe or second UART opener.
    diagnostics = dict(jsonrpc='2.0', id=3, method='tools/call',
                       params={'name': 'get_usb_diagnostics', 'arguments': {'view': 'topology'}})
    access = dict(jsonrpc='2.0', id=4, method='tools/call',
                  params={'name': 'get_workbench_access', 'arguments': {}})
    for credentials, expected in (({}, True), ({'auth': operator}, False)):
        actions = api('/mcp', access, secure=True, **credentials)['result']['structuredContent']['workbench_actions']
        if (actions.get('usb_topology') is not expected
                or api('/api/access', **credentials).get('usb_topology_enabled') is not expected):
            raise RuntimeError('USB topology access differs between Web and MCP')
    web = api('/api/usb-topology')
    mcp = api('/mcp', diagnostics, secure=True)['result']['structuredContent']
    for view in (web, mcp):
        if (view.get('platform') != 'darwin' or view.get('available') is not True or not view.get('buses')
                or not isinstance(view.get('physical'), list) or view.get('recorded') != []):
            raise RuntimeError('Missing macOS USB topology')
        pending = list(view['buses'])
        while pending:
            node = pending.pop()
            if node.get('bindings') or 'IORegistryEntryChildren' in node or 'USB Serial Number' in node:
                raise RuntimeError('Private PTY joined physical USB or raw registry data escaped')
            pending.extend(node['children'])
    sample = api('/api/usb-throughput')
    if web.get('throughput_scope') == 'payload':
        if (mcp.get('throughput_scope') != 'payload' or sample.get('available') is not True
                or sample.get('throughput_scope') != 'payload' or not isinstance(sample.get('devices'), dict)):
            raise RuntimeError('Missing macOS USB payload counters or scope')
    elif sample.get('available') is not False:
        raise RuntimeError('Unexpected USB throughput for a station without counters')
    try:
        api('/api/usb-topology', auth=operator)
    except HTTPError as error:
        with error:
            if error.code != 403:
                raise
    else:
        raise RuntimeError('Operator could read owner USB topology')
    reply = api('/mcp', diagnostics, operator, secure=True)
    if not reply.get('error') and reply.get('result', {}).get('isError') is not True:
        raise RuntimeError('Operator received owner USB diagnostics')
    print('OK: macOS USB tree via HTTP and MCP, owner scope, private PTY separate')


@contextmanager
def pending_listener(api, port):
    """Keep a rejected port change pending during a Web restart."""
    def propose(revision, value):
        cfg = {'version': 1, 'environment': {'PORT': str(value)}}
        return api('/api/settings', {'action': 'save', 'revision': revision, 'configuration': cfg})['revision']

    with socket.socket() as busy:
        busy.bind(('127.0.0.1', 0))
        busy.listen()
        initial = api('/api/settings')
        proposal = propose(initial['revision'], busy.getsockname()[1])
        try:
            api('/api/settings', {'action': 'activate', 'revision': proposal})
        except HTTPError as error:
            with error:
                if error.code != 409:
                    raise
        else:
            raise RuntimeError('Accepted an occupied port')
        yield
        current = api('/api/settings')
        if (current['revision'] != proposal or current['active_revision'] != initial['active_revision']
                or current['activation']['state'] != 'failed'):
            raise RuntimeError('Web recovery lost or activated a rejected edit')
        propose(proposal, port)


def check(root, directory, *, usb_fixture=None, check_plugins=False):
    base = directory / 'Station Data'
    ports = directory / 'ports'
    ports.mkdir()
    env = {k: v for k, v in os.environ.items() if not k.startswith(('DECKLAB_', 'SERIALD_'))}
    token = secrets.token_urlsafe(32)
    env.update(DECKLAB_BASE=str(base), DECKLAB_BY_PATH=str(ports),
               DECKLAB_BIND='127.0.0.1', DECKLAB_HTTPS_PORT='0', TMPDIR=str(directory))
    disrupt = sys.platform == 'darwin' and (check_plugins or usb_fixture is None)
    port = 0
    if disrupt:
        # Keep the same listener address after an unexpected exit.
        with socket.socket() as local:
            local.bind(('127.0.0.1', 0))
            port = local.getsockname()[1]
    argv = [root / 'decklab', 'start', '--port', str(port)]
    opener = build_opener(ProxyHandler({}))

    def api(path, payload=None, auth=token, *, secure=False):
        headers = {'Content-Type': 'application/json', 'Authorization': 'Bearer ' + auth,
                   'Accept': 'application/json, text/event-stream', 'MCP-Protocol-Version': '2025-11-25'}
        body = None if payload is None else json.dumps(payload).encode()
        client, origin = opener, url
        if secure:
            # Owner MCP requires HTTPS. Trust only this disposable station's CA.
            with opener.open(url + '/DeckLab-Root-CA.cer', timeout=10) as ca:
                context = ssl.create_default_context(cadata=ca.read())
            client = build_opener(ProxyHandler({}), HTTPSHandler(context=context))
            origin = 'https://127.0.0.1:' + env['DECKLAB_HTTPS_PORT']
        with client.open(Request(origin + path, body, headers), timeout=10) as response:
            return json.load(response)

    def current(previous=None, serial=None):
        rows = retry(lambda: [row for row in api('/api/devices')['devices'] if row['alive']],
                     lambda rows: len(rows) == 1 and rows[0]['connection_id'] != previous,
                     'Private PTY did not attach')
        if rows[0]['by_path'] != 'fixture' or (serial is not None and rows[0].get('serial') != serial):
            raise RuntimeError('Unexpected serial device')
        return {'key': rows[0]['key'], 'connection_id': rows[0]['connection_id'], 'sid': 'serial',
                'client_id': 'preview-test'}

    def reject_stale(target):
        try:
            api('/api/session-send', dict(target, data='stale'))
        except HTTPError as error:
            with error:
                if error.code not in (404, 409):
                    raise
        else:
            raise RuntimeError('The old connection could write to a replacement')

    def exchange(master, target, marker):
        os.write(master, marker + b'\r\n')
        row = retry(lambda: api('/api/session?' + urlencode(target)),
                    lambda row: marker.decode() in row['data'], 'Missing serial log bytes')
        if not row['terminal_state']['managed'] or row['terminal_state']['error']:
            raise RuntimeError('Terminal worker is unavailable')
        data = b'preview\r'
        sent = api('/api/session-send', dict(target, data=data.decode()))
        if not sent['ok'] or sent['written'] != len(data):
            raise RuntimeError('Serial write failed')
        wire = bytearray()
        while len(wire) < len(data) and select.select([master], [], [], 3)[0]:
            wire.extend(os.read(master, 1024))
        if wire != data:
            raise RuntimeError('Serial output differed')

    def reconnected(master, previous, serial):
        link = current(previous=previous['connection_id'], serial=serial)
        events = api('/api/activity?capture=1&serial=' + serial)['capture_events']
        gaps = [e.get('reconnect_ms') for e in events if e['connection_id'] == link['connection_id']
                and e['event'] == 'serial-capture-started']
        if len(gaps) != 1 or not 0 < (gaps[0] or 0) <= 2000:
            raise RuntimeError('Missing or duplicated brief reconnection')
        check_owner(ports / 'fixture', pid)
        reject_stale(previous)
        exchange(master, link, b'restored-' + serial.encode('ascii'))
        print(f'OK: {serial} resumed in {gaps[0]} ms on a new connection')
        return link

    with station([root / 'decklab', 'demo', '--port', '0'], env) as (url, _):
        if len(api('/api/devices', auth='')['devices']) != 3:
            raise RuntimeError('Demo devices missing')
    if disrupt:
        with socket.socket() as local:
            local.bind(('127.0.0.1', 0))
            env.update(DECKLAB_HTTPS_PORT=str(local.getsockname()[1]), DECKLAB_HTTPS_CERT_MODE='self-signed')
    with terminal(ports) as master, station(argv, env) as (url, pid):
        # Exercise the initial loopback setup, then use separate API credentials
        # for the CLI and MCP client. The generated password never leaves this test.
        browser = build_opener(ProxyHandler({}), HTTPCookieProcessor())
        with browser.open(url + '/', timeout=10) as page:
            if '/setup' not in page.geturl():
                raise RuntimeError('Expected a fresh local setup')
        form = urlencode(dict(password=token, confirm=token)).encode()
        with browser.open(Request(url + '/setup', form, headers={'Origin': url}), timeout=10) as page:
            if page.geturl().split('?', 1)[0] != url + '/' or b'DeckLab' not in page.read():
                raise RuntimeError('Could not initialize the Web account')
        with browser.open(url + '/static/app.js', timeout=10) as asset:
            if asset.headers.get_content_type() not in ('application/javascript', 'text/javascript') or not asset.read(1):
                raise RuntimeError('Missing browser application')
        if sys.platform == 'darwin' or usb_fixture:
            flash = usb_fixture is not None or (root / 'flash/decklab-flash').is_file()
            access = api('/api/access')
            capabilities = api('/api/capabilities')
            features = capabilities['features']
            desktop = (root / 'desktop-worker/decklab-mcp-worker').is_file()
            adb = all((root / 'platform-tools' / f).is_file() for f in ('adb', 'fastboot'))
            if (access.get('flashing_enabled') is not flash or access.get('adb_enabled') is not adb or
                    features.get('adb') is not adb or features.get('desktop') is not desktop or
                    ('desktop' in capabilities) != desktop or
                    any(access.get(k) is not desktop for k in ('desktop_preview_enabled', 'desktop_quick_connect_enabled'))):
                raise RuntimeError('Web actions and collector capabilities differ from installed components')
            if sys.platform == 'darwin':
                for suffix in ('', '?status=1'):
                    component = api('/api/components/desktop' + suffix)
                    if (component.get('needed') is not (not desktop) or component.get('platform') != 'darwin' or
                            component.get('local_install') is not False or component.get('package') is not None):
                        raise RuntimeError('Desktop readiness must follow the actual Mac bundle')
            if access.get('usb_topology_enabled') is not True or features.get('usb_topology') is not True:
                raise RuntimeError('USB topology unavailable')
            if features.get('serial') is not True or any(features.get(k) is not flash for k in (
                    'flashing', 'nor_workspace', 'usb_only_download')):
                raise RuntimeError('Unexpected macOS collector capabilities')
            kinds = set(capabilities['tasks']['kinds'])
            if (not {'serial-command', 'ssh-command'} <= kinds or
                    capabilities['tasks']['submission'].get('/api/rescue') != ['serial-rescue'] or
                    'serial-rescue' in kinds or
                    any((k in kinds) != adb for k in ('adb-command', 'adb-connect'))
                    or any((k in kinds) != flash for k in ('flash', 'nor-backup', 'ram-boot'))):
                raise RuntimeError(f'Unexpected macOS task list {sorted(kinds)!r}')
            if disrupt and flash:
                from tools.installed_image_workspace_check import check as check_images
                with opener.open(url + '/DeckLab-Root-CA.cer', timeout=10) as ca:
                    check_images('https://127.0.0.1:' + env['DECKLAB_HTTPS_PORT'], token, ca.read(), directory,
                                 static_dir=root / 'static')
            if check_plugins and (root / 'drivers').is_dir():
                from tools.check_macos_drivers import check_market
                check_market(api, root, base, retry)
        original = current()
        revision = check_cases(api, root, base) if check_plugins else None
        check_owner(ports / 'fixture', pid)
        exchange(master, original, b'first-pty')
        duplicate = subprocess.run(argv, env=env, timeout=10, capture_output=True)
        if not duplicate.returncode:
            raise RuntimeError('Duplicate station accepted')
        if sys.platform == 'darwin':
            message = (duplicate.stdout + duplicate.stderr).decode('utf-8', 'replace')
            if '原终端' not in message or 'Start-DeckLab.command' not in message:
                raise RuntimeError('Duplicate startup did not explain how to reopen the existing station')
        grant = api('/api/agent-share', {'scope': 'all', 'role': 'operator'})
        try:
            if sys.platform == 'darwin' and usb_fixture is None:
                check_usb_topology(api, grant['token'])
            packet = api('/mcp', dict(jsonrpc='2.0', id=1, method='tools/call',
                                      params={'name': 'list_devices', 'arguments': {'compact': True}}), grant['token'])
            cli = subprocess.run([root / 'decklabctl', 'devices'], timeout=10, stdout=subprocess.PIPE, check=True,
                                 env=dict(env, DECKLAB_URL=url, DECKLAB_TOKEN=grant['token']))
            for reply in (packet['result']['structuredContent'], json.loads(cli.stdout)):
                if not any(d.get('connection_id') == original['connection_id'] for d in reply['devices']):
                    raise RuntimeError('Web, CLI and MCP disagree on the live PTY')
        finally:
            api('/api/agent-revoke', {'id': grant['grant']['id']})
        try:
            api('/api/devices', auth=grant['token'])
        except HTTPError as error:
            with error:
                if error.code not in (401, 403):
                    raise
        else:
            raise RuntimeError('The revoked operator grant still lists devices')
        if usb_fixture:
            grant = api('/api/agent-share', {'scope': 'all', 'role': 'maintainer'})
            try:
                usb_fixture(api, directory, grant['token'])
            finally:
                api('/api/agent-revoke', {'id': grant['grant']['id']})
        bound = None
        with terminal(ports) as replacement:
            new = current(previous=original['connection_id'])
            check_owner(ports / 'fixture', pid)
            reject_stale(original)
            exchange(replacement, new, b'second-pty')
            if disrupt:
                def children():
                    return station_children(argv[0], pid)

                def live():
                    try:
                        roles = children()
                        if roles.get('agent') == agent_pid(base) and api('/api/devices'):
                            return roles
                    except (ConnectionError, URLError, OSError):
                        pass
                    return {}

                before = live()
                if set(before) != {'agent', 'web'}:
                    raise RuntimeError('Missing Web or Agent child')

                def interrupt_web():
                    # The collector is halfway through a single real task on
                    # this private PTY. Never repeat the task after a lost Web.
                    os.kill(before['web'], signal.SIGKILL)

                def resume():
                    retry(live, lambda now: now.get('agent') == before['agent']
                          and now.get('web') not in (None, before['web']), 'Web recovery failed')

                with pending_listener(api, port):
                    task_id = identify_fixture(api, replacement, new, during=interrupt_web, after=resume)
                print('OK: kept the active port and pending change after a failed Apply and Web crash')
                bound = current(serial='BOARD-A')
                if bound['connection_id'] != new['connection_id']:
                    raise RuntimeError('Web exit interrupted serial collection')
                before = live()
                os.kill(before['agent'], signal.SIGKILL)
                exchange(replacement, bound, b'during-agent-restart')
                retry(live, lambda now: now.get('web') == before['web']
                      and now.get('agent') not in (None, before['agent']), 'Agent recovery failed')
                if current(serial='BOARD-A') != bound:
                    raise RuntimeError('Agent exit interrupted serial collection')
                check_owner(ports / 'fixture', pid)
                print('OK: Web and Agent recovered independently with the same serial reader, connection and task')
        if bound is not None:
            # Closing the master signals a real hangup. Let devfs choose
            # whether or not the next PTY reuses the old device number.
            with terminal(ports) as restored:
                board = reconnected(restored, bound, 'BOARD-A')
                reply = api('/api/switch-mode', dict(key=board['key'], connection_id=board['connection_id'],
                                                     serial='BOARD-A', actor='web'))
                pending = current(previous=board['connection_id'], serial='')
                if (not reply['ok'] or reply['old_serial'] != 'BOARD-A' or
                        reply['connection_id'] != pending['connection_id']):
                    raise RuntimeError('Switch did not start a new unbound connection')
                reject_stale(board)
                next_task_id = identify_fixture(api, restored, pending, serial='BOARD-B')
                switched = current(serial='BOARD-B')
                if switched['connection_id'] != pending['connection_id'] or next_task_id == task_id:
                    raise RuntimeError('Unexpected switch identification receipt')
            with terminal(ports) as replugged:
                reconnected(replugged, switched, 'BOARD-B')
    if any((base / name).exists() for name in ('agent.sock', 'decklab.sock')):
        raise RuntimeError('Station did not release its sockets')
    if not any(b'first-pty' in p.read_bytes() for p in (base / 'logs').rglob('*') if p.is_file()):
        raise RuntimeError('Missing persisted serial log')
    admin = subprocess.run([root / 'decklab', 'admin', 'reset-password'], env=env, timeout=10,
                           capture_output=True, check=True, stdin=subprocess.DEVNULL)
    if json.loads(admin.stdout).get('applied') is not False:
        raise RuntimeError('Expected a read-only password reset preview')
    if disrupt:
        with station(argv, env, expected_status=-signal.SIGKILL) as (url, pid):
            children = station_children(argv[0], pid)
            if set(children) != {'agent', 'web'} or children['agent'] != agent_pid(base):
                raise RuntimeError('Missing supervised workers before parent interruption')
            os.kill(pid, signal.SIGKILL)

        def workers_stopped():
            for worker in children.values():
                try:
                    os.kill(worker, 0)
                except ProcessLookupError:
                    continue
                return False
            return True

        retry(workers_stopped, bool, 'Worker survived the loss of its supervisor')
    with station(argv, env) as (url, _):
        if disrupt:
            for job in (task_id, next_task_id):
                prior = api('/api/task?id=' + job)['task']
                if prior['state'] != 'completed' or prior['id'] != job:
                    raise RuntimeError('Restart failed to recover the original identification receipt')
            print('OK: parent loss stopped both workers, restart kept both tasks and reused the original port')
        if api('/api/devices')['by_path'] != str(ports):
            raise RuntimeError('Restart lost the private serial directory')
        if revision:
            check_cases(api, root, base, revision=revision)


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('bundle', type=Path, help='unpacked DeckLab directory')
    args = parser.parse_args()
    if (args.bundle / 'flash').exists():
        parser.error('For a USB build, run tools/check_macos_usb.py to isolate the physical USB bus')
    check_bundle(args.bundle.resolve())
    # Keep Darwin Unix socket paths short even when the bundle lives in a deep directory.
    with tempfile.TemporaryDirectory(prefix='dl-mac-', dir='/tmp') as temp:
        check_clients(args.bundle.resolve(), Path(temp).resolve())
        check(args.bundle.resolve(), Path(temp).resolve())
    print('OK: demo, Web setup, CLI, MCP, serial I/O, logs, stale connection, exclusive owner, shutdown and restart')
