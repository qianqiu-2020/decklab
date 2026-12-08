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
import socket
import subprocess
import sys
import tempfile
import threading
import time
from urllib.request import Request, build_opener, ProxyHandler

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT))
from decklab_fleet.http import FleetHTTP
from decklab_fleet.store import FleetStore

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


@contextmanager
def center(db, port=0, *, binary=None):
    if binary is not None:
        if not port:
            with socket.socket() as listener:
                listener.bind(('127.0.0.1', 0))
                port = listener.getsockname()[1]
        origin = f'http://127.0.0.1:{port}'
        with tempfile.TemporaryFile() as output:
            child = subprocess.Popen([binary, '--db', db, 'serve', '--port', str(port)],
                                     stdout=output, stderr=output)
            try:
                deadline = time.monotonic() + 10
                while child.poll() is None and time.monotonic() < deadline:
                    try:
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
        return
    with FleetHTTP(('127.0.0.1', port), FleetStore(db)) as server:
        thread = threading.Thread(target=server.serve_forever)
        thread.start()
        try:
            yield server.server_address[1]
        finally:
            server.shutdown()
            thread.join(10)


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
        path = Path(base) / 'center.sqlite3'
        store = FleetStore(path)
        token = store.project_token('regression')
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
                       'center_url': origin, 'registration_code': store.invite('regression', 'personal')})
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


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--center-binary', type=Path)
    options = parser.parse_args()
    check(options.center_binary.resolve(strict=True) if options.center_binary else None)
