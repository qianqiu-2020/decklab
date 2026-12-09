#!/usr/bin/env python3
"""Measure Go center latency with concurrent simulated station heartbeats."""
import argparse
from concurrent.futures import ThreadPoolExecutor
import json
from pathlib import Path
from statistics import median
import sys
import tempfile
import time
from urllib.request import Request, urlopen

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT))

from tools.test_fleet_station import build_center_fixture, center, center_command, request


def seeded_inventory(binary, database, origin, count, boards):
    nodes = []
    for index in range(count):
        token = f'fixture-node-{index:04d}'.ljust(43, 'n')
        invite = center_command(binary, database, 'invite', 'example')
        request(origin, '/api/fleet/enroll', {'name': f'fixture-{index}', 'token': token}, invite)
        resources = [
            {'id': f'board-{board}', 'serial': f'EXAMPLE-BOARD-{index:03d}-{board}', 'model': 'Pico',
             'capabilities': ['serial'], 'available': True, 'connection_id': f'fixture-{index}-{board}'}
            for board in range(boards)
        ]
        payload = {'resources': resources, 'paused': False, 'receipts': []}
        request(origin, '/api/fleet/sync', payload, token)
        nodes.append((token, json.dumps(payload).encode()))
    return nodes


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
        executable = build_center_fixture(temporary / 'runtime')
        results = []
        for index in range(args.repeat):
            database = temporary / f'run-{index}.sqlite'
            with center(database, binary=executable) as port:
                origin = f'http://127.0.0.1:{port}'
                nodes = seeded_inventory(executable, database, origin, args.stations, args.boards)
                results.append(exercise(origin, nodes, args.rounds))
        report = {
            'scope': 'Simulated station heartbeats over loopback HTTP with a fresh database per run.',
            'stations': args.stations, 'boards_per_station': args.boards, 'requests_per_station': args.rounds,
            'median_of_runs': {key: round(median(sample[key] for sample in results), 2) for key in results[0]},
            'runs': results,
        }
    text = json.dumps(report, indent=2) + '\n'
    if args.output:
        args.output.write_text(text)
    print(text, end='')


if __name__ == '__main__':
    main()
