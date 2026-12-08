#!/usr/bin/env python3
"""Compare local center builds with identical simulated station heartbeats."""
import argparse
from concurrent.futures import ThreadPoolExecutor
from contextlib import contextmanager
import json
import os
from pathlib import Path
import shutil
import socket
from statistics import median
import subprocess
import sys
import tempfile
import time
from urllib.request import Request, urlopen

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT))

from decklab_fleet.store import FleetStore


def seeded_inventory(database, count, boards):
    center = FleetStore(database)
    nodes = []
    for index in range(count):
        token = f'fixture-node-{index:04d}'.ljust(43, 'n')
        invite = center.invite('example', 'personal')
        center.enroll(invite, {'name': f'fixture-{index}', 'token': token})
        resources = [
            {'id': f'board-{board}', 'serial': f'EXAMPLE-BOARD-{index:03d}-{board}', 'model': 'Pico',
             'capabilities': ['serial'], 'available': True, 'connection_id': f'fixture-{index}-{board}'}
            for board in range(boards)
        ]
        request = {'resources': resources, 'paused': False, 'receipts': []}
        center.sync(token, request)
        nodes.append((token, json.dumps(request).encode()))
    return nodes


@contextmanager
def serving(command, database):
    with socket.socket() as listener:
        listener.bind(('127.0.0.1', 0))
        port = listener.getsockname()[1]
    base = f'http://127.0.0.1:{port}'
    with tempfile.TemporaryFile() as output:
        process = subprocess.Popen([*command, '--db', str(database), 'serve', '--port', str(port)],
                                   cwd=ROOT, stdout=output, stderr=output)
        try:
            deadline = time.monotonic() + 10
            while process.poll() is None and time.monotonic() < deadline:
                try:
                    with urlopen(base + '/healthz', timeout=1) as response:
                        if json.load(response)['service'] == 'decklab-fleet':
                            break
                except OSError:
                    time.sleep(.05)
            else:
                output.seek(0)
                raise RuntimeError('Center failed to start: ' + output.read(4000).decode(errors='replace'))
            yield base
        finally:
            if process.poll() is None:
                process.terminate()
                try:
                    process.wait(10)
                except subprocess.TimeoutExpired:
                    process.kill()
                    process.wait()


def exercise(base, nodes, rounds):
    def one(node, count):
        token, data = node
        durations = []
        for _ in range(count):
            request = Request(base + '/api/fleet/sync', data=data, headers={
                'Authorization': 'Bearer ' + token, 'Content-Type': 'application/json',
                'X-DeckLab-Station-Version': '1.19.170',
            })
            start = time.perf_counter()
            with urlopen(request, timeout=10) as response:
                if json.load(response) != {'commands': []}:
                    raise RuntimeError('Unexpected operation during heartbeat benchmark')
            durations.append((time.perf_counter() - start) * 1000)
        return durations

    with ThreadPoolExecutor(max_workers=len(nodes)) as pool:
        list(pool.map(lambda node: one(node, 5), nodes))
        start = time.perf_counter()
        durations = sorted(ms for worker in pool.map(lambda node: one(node, rounds), nodes) for ms in worker)
        elapsed = time.perf_counter() - start
    size = len(durations)
    return {'requests': size, 'requests_per_second': round(size / elapsed, 1), 'p50_ms': round(median(durations), 2),
            'p95_ms': round(durations[(size * 95 + 99) // 100 - 1], 2)}


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--stations', type=int, default=16)
    parser.add_argument('--boards', type=int, default=4)
    parser.add_argument('--rounds', type=int, default=30)
    parser.add_argument('--repeat', type=int, default=3)
    parser.add_argument('--output', type=Path)
    args = parser.parse_args()
    if min(args.stations, args.boards, args.rounds, args.repeat) < 1:
        parser.error('station, board, round and repeat counts must be positive')
    with tempfile.TemporaryDirectory(prefix='decklab-center-benchmark-') as directory:
        temporary = Path(directory)
        executable = temporary / 'center'
        subprocess.run(['go', 'build', '-trimpath', '-ldflags=-s -w', '-o', str(executable), './cmd/decklab-center'],
                       cwd=ROOT / 'native/fleet-center', env=dict(os.environ, CGO_ENABLED='0'), check=True)
        seed = temporary / 'seed.sqlite'
        nodes = seeded_inventory(seed, args.stations, args.boards)
        commands = {'python': [sys.executable, '-m', 'decklab_fleet'], 'go': [str(executable)]}
        results = {name: [] for name in commands}
        for index in range(args.repeat):
            order = ('python', 'go') if index % 2 == 0 else ('go', 'python')
            for name in order:
                database = temporary / f'{name}-{index}.sqlite'
                shutil.copyfile(seed, database)
                with serving(commands[name], database) as base:
                    results[name].append(exercise(base, nodes, args.rounds))
        report = {
            'scope': 'Simulated station heartbeats, loopback HTTP, a separate process and database copy per run. '
                     'No real boards, TLS or active allocations involved.',
            'stations': args.stations, 'boards_per_station': args.boards, 'requests_per_station': args.rounds,
            'binary_bytes': executable.stat().st_size,
            'median_of_runs': {name: {key: round(median(sample[key] for sample in values), 2) for key in values[0]}
                               for name, values in results.items()},
            'runs': results,
        }
    text = json.dumps(report, indent=2) + '\n'
    if args.output:
        args.output.write_text(text)
    print(text, end='')


if __name__ == '__main__':
    main()
