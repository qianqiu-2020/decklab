#!/usr/bin/env python3
"""Register the isolated demo station over HTTP and use it through the center."""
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
from decklab_core.version import __version__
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


def center_command(binary, database, *args):
    return subprocess.check_output([binary, '--db', database, *args], text=True, timeout=12).strip()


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
                                 stdout=output, stderr=output)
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
def demo():
    process = subprocess.Popen([sys.executable, '-u', 'decklab_demo.py', '--port', '0'], cwd=ROOT,
                               stdout=subprocess.PIPE, text=True, env={**os.environ, 'DECKLAB_MCP_ENABLED': '0'})
    startup = queue.Queue(maxsize=1)

    def read_output():
        startup.put(process.stdout.readline())
        for _ in process.stdout:
            pass

    thread = threading.Thread(target=read_output, daemon=True)
    thread.start()
    try:
        line = startup.get(timeout=20)
        url = re.search(r'http://127\.0\.0\.1:\d+', line)
        if not url:
            raise RuntimeError('Isolated simulator did not start')
        yield url.group()
    finally:
        process.terminate()
        try:
            process.wait(timeout=12)
        except subprocess.TimeoutExpired:
            process.kill()
            process.wait()
        thread.join(5)
        process.stdout.close()


def check(binary=None):
    with tempfile.TemporaryDirectory() as base, ExitStack() as cleanup:
        binary = binary or build_center_fixture(Path(base) / 'runtime')
        path = Path(base) / 'center.sqlite3'
        token = center_command(binary, path, 'project-token', 'regression')
        invite = center_command(binary, path, 'invite', 'regression')
        instance = cleanup.enter_context(ExitStack())
        port = instance.enter_context(center(path, binary=binary))
        origin = 'http://127.0.0.1:%d' % port
        station = cleanup.enter_context(demo())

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
        allocation = tool('request_allocation', request_id='pipeline-example-1', capabilities=['serial', 'identify'])
        aid = allocation['allocation']['id']

        def allocation_state():
            return tool('get_allocation', allocation_id=aid)['allocation']['state']

        wait(allocation_state, lambda state: state == 'active', 'local board lease')
        duplicate = tool('request_allocation', request_id='pipeline-example-1', capabilities=['serial', 'identify'])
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
        task = operation('start_task', 'identify-demo', kind='identify')
        # Reopen the same store and HTTP listener while the original station keeps running.
        instance.close()
        cleanup.enter_context(center(path, port, binary=binary))
        assert allocation_state() == 'active'
        receipt = operation('get_task', 'lookup-demo', task_id=task['task_id'])
        assert receipt['task_id'] == task['task_id']
        operation('close_terminal', 'close-demo', session_id=session)
        operation('release_allocation', 'release-demo')
        assert allocation_state() == 'released'
        print('PASS: enrolled station, selected private board, exclusive lease, serial output, task lookup after center restart, release')


def prepare_browser(directory):
    directory = directory.resolve(strict=True)
    binary = build_center_fixture(directory / 'center-runtime')
    database = directory / 'center.sqlite3'
    return {'binary': str(binary), 'database': str(database), 'port': local_port(),
            'invite': center_command(binary, database, 'invite', 'demo'),
            'token': center_command(binary, database, 'project-token', 'demo'),
            'browser': center_command(binary, database, 'project-token', 'demo')}


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description=__doc__)
    mode = parser.add_mutually_exclusive_group()
    mode.add_argument('--center-binary', type=Path)
    mode.add_argument('--prepare-browser', type=Path, metavar='TEST_DIRECTORY')
    options = parser.parse_args()
    if options.prepare_browser:
        print(json.dumps(prepare_browser(options.prepare_browser)))
    else:
        check(options.center_binary.resolve(strict=True) if options.center_binary else None)
