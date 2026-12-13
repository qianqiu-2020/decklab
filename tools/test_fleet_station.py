#!/usr/bin/env python3
"""Exercise the real Go center with a test-only Go station and simulated devices.

Only the paired loopback center can receive an enrollment. Production and
source demos do not implement this fixture, including when invoked by CI."""
import argparse
from contextlib import contextmanager, ExitStack
import base64
import json
import os
from pathlib import Path
import queue
import re
import shutil
import socket
import subprocess
import sys
import tempfile
import threading
import time
from urllib.request import HTTPSHandler, ProxyHandler, Request, build_opener

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT))
from tools.release_inputs.version import __version__
from tools.build_go_fleet_center import ASSETS, GO_TOOLCHAIN, SOURCE, prepare_frontend

opener = build_opener(ProxyHandler({}))


def request(origin, path, body=None, token=None):
    headers = {'Origin': origin, 'Content-Type': 'application/json', 'Accept': 'application/json, text/event-stream'}
    if token:
        headers['Authorization'] = 'Bearer ' + token
    data = json.dumps(body).encode() if body is not None else None
    with opener.open(Request(origin + path, data=data, headers=headers), timeout=10) as reply:
        return json.load(reply)


def wait(read, predicate, description):
    end = time.monotonic() + 45
    while time.monotonic() < end:
        result = read()
        if predicate(result):
            return result
        time.sleep(.1)
    raise RuntimeError('Timed out waiting for ' + description)


def build_center_fixture(directory):
    directory = Path(directory).resolve()
    binary = directory / ('decklab-center.exe' if os.name == 'nt' else 'decklab-center')
    prepare_frontend(ROOT)
    (directory / 'ui').mkdir(parents=True)
    for name, source in ASSETS.items():
        if name.startswith('ui/'):
            shutil.copyfile(ROOT / source, directory / name)
    subprocess.run(['go', 'build', '-mod=readonly', '-trimpath', '-buildvcs=false',
                    '-ldflags=-X main.version=' + __version__, '-o', str(binary), './cmd/decklab-center'],
                   cwd=SOURCE, env={**os.environ, 'GOENV': 'off', 'GOFLAGS': '', 'GOWORK': 'off',
                                    'GOTOOLCHAIN': GO_TOOLCHAIN, 'CGO_ENABLED': '0'}, check=True)
    return binary


def fixture_environment(directory):
    # In particular, don't load the host's center signing keys or DNS settings.
    folder = str(Path(directory).resolve())
    env = {'HOME': folder, 'TMPDIR': folder, 'TMP': folder, 'TEMP': folder, 'PATH': os.defpath}
    if os.name == 'nt':
        env['SystemRoot'] = os.environ['SystemRoot']
    return env


def center_command(binary, database, *args):
    return subprocess.check_output([binary, '--db', database, *args], text=True, timeout=12,
                                   env=fixture_environment(Path(database).parent)).strip()


def local_port():
    with socket.socket() as listener:
        listener.bind(('127.0.0.1', 0))
        return listener.getsockname()[1]


@contextmanager
def center(db, port=0, *, binary, tls=None, args=()):
    port = port or local_port()
    origin = f'{"https" if tls else "http"}://127.0.0.1:{port}'
    with tempfile.TemporaryFile() as output:
        child = subprocess.Popen([binary, '--db', db, 'serve', '--port', str(port), *args],
                                 stdout=output, stderr=output, env=fixture_environment(Path(db).parent))
        try:
            deadline = time.monotonic() + 10
            while child.poll() is None and time.monotonic() < deadline:
                try:
                    if tls:
                        with build_opener(ProxyHandler({}), HTTPSHandler(context=tls)).open(
                                origin + '/healthz', timeout=1) as reply:
                            json.load(reply)
                    else:
                        request(origin, '/healthz')
                    break
                except OSError:
                    time.sleep(.05)
            else:
                output.seek(0)
                raise RuntimeError('Go center failed to start: ' + output.read(4000).decode(errors='replace'))
            yield port
        finally:
            if child.poll() is None:
                child.terminate()
                try:
                    child.wait(timeout=12)
                except subprocess.TimeoutExpired:
                    child.kill()
                    child.wait()


@contextmanager
def station_fixture(directory, port):
    """Run one named Go test, with no inherited station settings or credentials."""
    directory = Path(directory).resolve()
    binary = directory / ('station.test.exe' if os.name == 'nt' else 'station.test')
    subprocess.run(['go', 'test', '-c', '-mod=readonly', '-modfile=registry-slice.mod',
                    '-tags', 'decklab_registry_slice', '-o', str(binary), '.'],
                   cwd=ROOT / 'native/mcp-gateway', check=True, stdout=sys.stderr,
                   env={**os.environ, 'GOENV': 'off', 'GOFLAGS': '', 'GOWORK': 'off',
                        'GOTOOLCHAIN': GO_TOOLCHAIN, 'CGO_ENABLED': '1'})
    env = fixture_environment(directory)
    env.update(DECKLAB_FLEET_FIXTURE='1', DECKLAB_FIXTURE_CENTER_PORT=str(port),
               DECKLAB_FIXTURE_VERSION=__version__)
    with subprocess.Popen([binary, '-test.run=^TestFleetStationFixture$', '-test.timeout=8m'],
                          cwd=ROOT, stdin=subprocess.PIPE, stdout=subprocess.PIPE, text=True, env=env) as process:
        startup = queue.Queue(maxsize=1)

        def read_output():
            startup.put(process.stdout.readline())
            for _ in process.stdout:
                pass

        thread = threading.Thread(target=read_output, daemon=True)
        thread.start()
        try:
            line = startup.get(timeout=30)
            url = json.loads(line)['address'] if line else ''
            if not re.fullmatch(r'http://127\.0\.0\.1:\d+', url):
                raise RuntimeError('Isolated station did not start')
            yield url
        finally:
            process.stdin.close()
            try:
                process.wait(timeout=15)
            except subprocess.TimeoutExpired:
                process.kill()
                process.wait()
                raise
            finally:
                thread.join(5)
        if process.returncode:
            raise RuntimeError('Isolated station failed')


def check(binary=None):
    with tempfile.TemporaryDirectory() as base, ExitStack() as cleanup:
        binary = binary or build_center_fixture(Path(base) / 'runtime')
        path = Path(base) / 'center.sqlite3'
        token = center_command(binary, path, 'project-token', 'regression')
        invite = center_command(binary, path, 'invite', 'regression')
        instance = cleanup.enter_context(ExitStack())
        port = instance.enter_context(center(path, binary=binary))
        origin = 'http://127.0.0.1:%d' % port
        station = cleanup.enter_context(station_fixture(base, port))

        def tool(name, **params):
            value = request(origin, '/mcp', {'jsonrpc': '2.0', 'id': 1, 'method': 'tools/call',
                                            'params': {'name': name, 'arguments': params}}, token)
            return value['result']['structuredContent']

        assert request(station, '/api/fleet-node')['enrolled'] is False
        node = request(station, '/api/fleet-node', {'action': 'enroll', 'name': 'Simulated workstation',
                       'center_url': origin, 'registration_code': invite})
        assert not tool('list_resources')['resources']
        request(station, '/api/fleet-node', {'action': 'configure', 'paused': False, 'share_all': False,
                'shared_serials': ['DEMO-002'], 'revision': node['revision']})
        resources = wait(lambda: tool('list_resources')['resources'], bool, 'shared inventory')
        assert [r['serial'] for r in resources] == ['DEMO-002']
        capabilities = ['serial', 'serial-command']
        assert 'identify' not in resources[0]['capabilities']
        allocation = tool('request_allocation', request_id='pipeline-example-1', capabilities=capabilities)
        aid = allocation['allocation']['id']

        def allocation_state():
            return tool('get_allocation', allocation_id=aid)['allocation']['state']

        wait(allocation_state, lambda state: state == 'active', 'local board lease')
        duplicate = tool('request_allocation', request_id='pipeline-example-1', capabilities=capabilities)
        assert duplicate['allocation']['id'] == aid
        queued = tool('request_allocation', request_id='competing-job', capabilities=['serial'])
        assert queued['allocation']['state'] == 'queued'
        tool('release_allocation', allocation_id=queued['allocation']['id'], request_id='cancel-wait')

        def operation(name, key, **args):
            reply = tool(name, allocation_id=aid, request_id=key, **args)['command']
            result = wait(lambda: tool('get_operation', allocation_id=aid, command_id=reply['id'])['command'],
                          lambda cmd: cmd['status'] not in ('queued', 'sent'), name)
            if result['status'] != 'ok':
                raise RuntimeError(f'{name} returned {result}')
            return result['result']

        session = operation('open_terminal', 'open-demo', channel='serial')['session_id']
        assert session == 'serial'
        operation('write_terminal', 'write-demo', session_id=session, text='echo fleet-roundtrip\r')
        read = operation('read_terminal', 'read-demo', session_id=session, offset=0)
        assert b'fleet-roundtrip' in base64.b64decode(read['data_b64'])
        task = operation('start_task', 'command-demo', kind='serial-command',
                         params={'command': 'echo fleet-task', 'timeout': 10})
        # Reopen the same store and HTTP listener while the original station keeps running.
        instance.close()
        cleanup.enter_context(center(path, port, binary=binary))
        assert allocation_state() == 'active'
        # Each center read has its own immutable receipt. Poll only the original task.
        def lookup():
            return operation('get_task', f'lookup-demo-{time.monotonic_ns()}', task_id=task['task_id'])

        receipt = wait(lookup, lambda row: row['state'] not in ('queued', 'running'), 'serial command receipt')
        assert receipt['task_id'] == task['task_id'] and receipt['request_id'] == task['request_id']
        assert receipt['kind'] == 'serial-command' and receipt['state'] == 'completed'
        serial = receipt['result']['serial_receipt']
        assert serial['exit_code'] == 0 and serial['stdout'].strip() == 'fleet-task'
        operation('close_terminal', 'close-demo', session_id=session)
        operation('release_allocation', 'release-demo')
        assert allocation_state() == 'released'
        print('PASS: enrolled station, selected private board, exclusive lease, serial output, task lookup after center restart, release')


def browser_fixture():
    """Keep both processes alive until browser_fleet_station.js closes its private pipe."""
    if sys.stdin.isatty() or sys.stdout.isatty():
        raise RuntimeError('This fixture requires a browser test driver')
    with tempfile.TemporaryDirectory() as base:
        directory = Path(base)
        binary = build_center_fixture(directory / 'center-runtime')
        database = directory / 'center.sqlite3'
        invite = center_command(binary, database, 'invite', 'demo')
        token = center_command(binary, database, 'project-token', 'demo')
        browser = center_command(binary, database, 'project-token', 'demo')
        with center(database, binary=binary) as port, station_fixture(directory, port) as station:
            print(json.dumps({'binary': str(binary), 'database': str(database), 'port': port,
                              'invite': invite, 'token': token, 'browser': browser,
                              'address': station + '/'}), flush=True)
            sys.stdin.buffer.read(1)


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description=__doc__)
    mode = parser.add_mutually_exclusive_group()
    mode.add_argument('--center-binary', type=Path)
    mode.add_argument('--browser-fixture', action='store_true', help=argparse.SUPPRESS)
    options = parser.parse_args()
    if options.browser_fixture:
        browser_fixture()
    else:
        check(options.center_binary.resolve(strict=True) if options.center_binary else None)
