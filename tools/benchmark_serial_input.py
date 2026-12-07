#!/usr/bin/env python3
"""Measure Web UART input, output streaming and durable audits through local pseudo-terminals."""

import argparse
import base64
from concurrent.futures import ThreadPoolExecutor
from contextlib import ExitStack, closing
import hashlib
import http.client
import json
import math
import os
from pathlib import Path
import pty
import queue
import re
import select
import sqlite3
import statistics
import sys
import tempfile
import threading
import time
from urllib.parse import urlencode


def serve(stack, server):
    worker = threading.Thread(target=server.serve_forever, args=(.05,), daemon=True)
    worker.start()
    stack.callback(worker.join, 3)
    stack.callback(server.shutdown)


def wait_ready(check):
    deadline = time.monotonic() + 15
    while time.monotonic() < deadline:
        if check():
            return
        time.sleep(.02)
    raise TimeoutError('fixture did not become ready')


def sample(source, base, count, rounds):
    ports = base / 'ports'
    ports.mkdir()
    os.environ.update(DECKLAB_BASE=str(base), DECKLAB_BY_PATH=str(ports),
                      DECKLAB_STATIC=str(source), DECKLAB_TERMINAL_AUDIT_PER_BOARD='1', DECKLAB_HARDWARE='',
                      DECKLAB_REGISTRY_OWNER='go')
    sys.path.insert(0, str(source))
    from decklab_core.collector_runtime import station_lock, station_registry
    from decklab_core.control_server import ControlHandler
    from decklab_core import device as device_module
    from decklab_core.device import Device
    from decklab_core.devices import Manager
    from decklab_core.httpd import BoundedThreadingUnixServer, WebTCPServer
    from decklab_core.models import Board
    from decklab_core.web import Handler

    if Path(device_module.__file__).resolve().parent.parent != source:
        raise ValueError('source directory does not contain the requested DeckLab installation')

    class QuietControl(ControlHandler):
        def log_message(self, *args):
            pass

    class QuietCollector(Handler):
        def log_message(self, *args):
            pass

    failures = queue.Queue()
    with ExitStack() as stack:
        lock = stack.enter_context(station_lock(base))
        _, owner = stack.enter_context(station_registry(lock))
        descriptors = stack.enter_context(ExitStack())
        manager = Manager(registry_owner=owner)
        stack.callback(manager.close)
        echo_exit = threading.Event()
        devices = []
        echo_threads = []
        for i in range(count):
            serial = f'BENCH-BOARD-{i:02}'
            key = f'bench-{i:02}'
            master, slave = pty.openpty()
            descriptors.callback(os.close, master)
            descriptors.callback(os.close, slave)
            dev = os.ttyname(slave)
            if not dev.startswith('/dev/pts/'):
                raise RuntimeError('expected a locally allocated pseudo-terminal')
            (ports / key).symlink_to(dev)
            identity = os.stat(dev)
            info = {'serial': serial, 'serial_source': 'device-tree', 'identity_status': 'confirmed',
                    'hostname': key, 'ok': True}
            record = manager.board_registry.bind(info, key, dev, label=key)
            board = Board(record)
            manager.boards[serial] = board
            device = Device(key, dev, manager, board=board)
            manager.board_registry.attach_connection(serial, device.connection_id)
            device.identity = (identity.st_dev, identity.st_ino, identity.st_rdev)
            device.present = True
            board.attach(device)
            manager.devices[key] = device
            device.thread = threading.Thread(target=manager._capture, args=(device,), daemon=True)
            device.thread.start()
            devices.append((device, master))

        def echo(fd):
            try:
                while not echo_exit.is_set():
                    if select.select([fd], [], [], .1)[0]:
                        data = os.read(fd, 65536)
                        if not data:
                            break
                        os.write(fd, data.replace(b'\r', b'\r\n'))
            except OSError as error:
                if not echo_exit.is_set():
                    failures.put(error)

        wait_ready(lambda: all(d.fd is not None for d, _ in devices))
        for device, master in devices:
            thread = threading.Thread(target=echo, args=(master,), daemon=True)
            thread.start()
            echo_threads.append(thread)
        for thread in echo_threads:
            stack.callback(thread.join, 2)
        stack.callback(echo_exit.set)

        collector = stack.enter_context(BoundedThreadingUnixServer(str(base / 'collector.sock'), QuietCollector))
        collector.manager = manager
        serve(stack, collector)
        QuietControl.collector_socket = collector.server_address
        QuietControl.auth_token = ''
        control = stack.enter_context(WebTCPServer(('127.0.0.1', 0), QuietControl))
        serve(stack, control)
        endpoint = control.server_address

        def request(route, payload=None):
            with closing(http.client.HTTPConnection(*endpoint, timeout=10)) as conn:
                conn.request('POST' if payload is not None else 'GET', route,
                             json.dumps(payload) if payload is not None else None,
                             {'Content-Type': 'application/json'} if payload is not None else {})
                with conn.getresponse() as res:
                    data = json.load(res)
                    if res.status != 200:
                        raise RuntimeError(f'{route} returned HTTP {res.status}: {data}')
                    return data

        ready = [threading.Event() for _ in devices]
        replies = [queue.Queue() for _ in devices]

        def observe(i, device):
            params = urlencode({'key': device.key, 'connection_id': device.connection_id,
                                'sid': 'serial', 'client_id': f'bench-{i:02}', 'off': 0})
            try:
                with closing(http.client.HTTPConnection(*endpoint, timeout=6)) as conn:
                    conn.request('GET', '/api/session-events?' + params)
                    with conn.getresponse() as response:
                        if response.status != 200:
                            raise RuntimeError(f'stream returned HTTP {response.status}')
                        ready[i].set()
                        buffered = b''
                        for line in response:
                            if echo_exit.is_set():
                                break
                            if not line.startswith(b'data: '):
                                continue
                            payload = json.loads(line[6:])
                            if payload['key'] != device.key:
                                raise RuntimeError('terminal output crossed connections')
                            buffered += base64.b64decode(payload.get('data_b64', ''))
                            lines = buffered.split(b'\n')
                            buffered = lines.pop()
                            for line in lines:
                                markers = re.findall(rb'BENCH-\d+-\d+', line)
                                for marker in markers:
                                    replies[i].put((marker.decode(), time.perf_counter()))
            except Exception as error:
                if not echo_exit.is_set():
                    failures.put(error)

        for i, (device, _) in enumerate(devices):
            payload = {'key': device.key, 'serial': device.serial, 'connection_id': device.connection_id,
                       'sid': 'serial', 'client_id': f'bench-{i:02}'}
            claim = request('/api/input-claim', dict(payload, scope='serial'))
            if not claim['ok']:
                raise RuntimeError('fixture could not claim serial input')
            thread = threading.Thread(target=observe, args=(i, device), daemon=True)
            thread.start()
        if not all(event.wait(6) for event in ready):
            raise RuntimeError('one or more terminal observers did not connect')

        start = threading.Barrier(count, timeout=20)

        def measure(i, device):
            payload = {'key': device.key, 'serial': device.serial, 'connection_id': device.connection_id,
                       'sid': 'serial', 'client_id': f'bench-{i:02}'}
            observed = []
            for j in range(rounds + 1):
                token = f'BENCH-{i:02}-{j:03}'
                start.wait()
                before = time.perf_counter()
                result = request('/api/session-send', dict(payload, data='echo ' + token + '\r'))
                ack = time.perf_counter()
                if not result['ok']:
                    raise RuntimeError('terminal input was not acknowledged')
                marker, echo_at = replies[i].get(timeout=8)
                if marker != token:
                    raise RuntimeError(f'expected output {token}, received {marker}')
                if j:
                    observed.append(((ack - before) * 1000, (echo_at - before) * 1000))
            return observed

        with ThreadPoolExecutor(count) as pool:
            samples = list(pool.map(measure, range(count), (device for device, _ in devices)))
        if not failures.empty():
            raise failures.get_nowait()

    rows = sorted(echo for series in samples for _, echo in series)
    acks = sorted(ack for series in samples for ack, _ in series)
    audit_counts = []
    for archive in (base / 'terminal-input-audits').glob('*.sqlite3'):
        with closing(sqlite3.connect(f'{archive.as_uri()}?mode=ro', uri=True)) as db:
            audit_counts.append(db.execute('SELECT COUNT(*) FROM input_audit').fetchone()[0])
    if audit_counts != [rounds + 1] * count:
        raise RuntimeError(f'expected {rounds + 1} durable input records per board, found {audit_counts}')
    return {'source': str(source), 'sessions': count, 'rounds': rounds, 'samples': len(rows),
            'gateway_sha256': hashlib.sha256((source / 'decklab-mcp-gateway').read_bytes()).hexdigest(),
            'durable_input_audits': sum(audit_counts), 'p95_echo_sse_ms': rows[math.ceil(.95 * len(rows)) - 1],
            'p95_ack_ms': acks[math.ceil(.95 * len(acks)) - 1],
            'median_echo_sse_ms': statistics.median(rows)}


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--source', type=Path, default=Path('/usr/lib/decklab'))
    parser.add_argument('--sessions', type=int, choices=(4, 32), required=True)
    parser.add_argument('--rounds', type=int, default=20)
    parser.add_argument('--scratch-parent', type=Path, help='Existing directory on the disk to be measured')
    args = parser.parse_args()
    if not 1 <= args.rounds <= 1000:
        parser.error('--rounds must be between 1 and 1000')
    with tempfile.TemporaryDirectory(prefix='decklab-serial-input-', dir=args.scratch_parent) as temporary:
        print(json.dumps(sample(args.source.resolve(), Path(temporary), args.sessions, args.rounds)))


if __name__ == '__main__':
    main()
