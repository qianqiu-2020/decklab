#!/usr/bin/env python3
"""Verify repeated candidate UART enumeration and identity reads without opening a port."""
import argparse
from datetime import datetime, timezone
import hashlib
import json
import os
from pathlib import Path
import statistics
import subprocess
import sys
import threading
import time


def request(worker, **message):
    worker.stdin.write(json.dumps(message).encode() + b'\n')
    worker.stdin.flush()
    line = worker.stdout.readline(1 << 20)
    if not line.endswith(b'\n'):
        raise ValueError('missing or oversized discovery reply')
    result = json.loads(line)
    if not isinstance(result, dict) or result.get('version') != 1 or 'error' in result:
        raise ValueError('native enumeration failed')
    return result


def snapshot(worker, directory, windows):
    if windows:
        result = request(worker, mode='windows-enumerate')
        if result.get('windows_enumeration') is not True:
            raise ValueError('native Windows enumeration unavailable')
    else:
        result = request(worker, mode='linux-snapshot', directory=directory)
    ports = result.get('ports')
    if not isinstance(ports, list):
        raise ValueError('invalid port list')
    rows = {}
    for item in ports:
        if not isinstance(item, dict):
            raise ValueError('invalid port')
        key, device, identity = (item.get(k) for k in ('key', 'device', 'identity'))
        if (not isinstance(key, str) or not key or key in rows or not isinstance(device, str) or not device
                or not isinstance(identity, list) or len(identity) != 3
                or any(type(v) is not int or not 0 <= v < 2**64 for v in identity)):
            raise ValueError('invalid or ambiguous port identity')
        rows[key] = (device, identity)
    return rows


def verify(worker, directory, windows, rounds, minimum):
    durations, counts = [], []
    for _ in range(rounds):
        start = time.perf_counter_ns()
        first = snapshot(worker, directory, windows)
        durations.append((time.perf_counter_ns() - start) / 1e6)
        if len(first) < minimum:
            raise ValueError(f'found {len(first)} serial ports, need at least {minimum}')
        if first != snapshot(worker, directory, windows):
            raise ValueError('a port changed between discovery and readback')
        if not windows:
            for key, (_, identity) in first.items():
                if request(worker, mode='linux-match', directory=directory, key=key, identity=identity).get('matches') is not True:
                    raise ValueError('a serial port changed after enumeration')
        counts.append(len(first))
    return {'identical_native_snapshot_pairs': rounds, 'matched_ports_per_round': counts,
            'one_worker': True, 'snapshot_median_ms': round(statistics.median(durations), 3)}


def check(gateway, rounds, minimum):
    if sys.platform != 'win32' and not sys.platform.startswith('linux'):
        raise ValueError('UART verification requires Linux or Windows')
    directory = os.environ.get('DECKLAB_BY_PATH') or '/dev/serial/by-path'
    checksum = hashlib.sha256()
    with gateway.open('rb') as source:
        for chunk in iter(lambda: source.read(1024 * 1024), b''):
            checksum.update(chunk)
    with subprocess.Popen([gateway, 'station-uart-discovery'], stdin=subprocess.PIPE,
                          stdout=subprocess.PIPE, stderr=subprocess.DEVNULL) as worker:
        deadline = threading.Timer(30 + 10 * rounds, worker.kill)
        deadline.start()
        try:
            result = verify(worker, directory, sys.platform == 'win32', rounds, minimum)
            worker.stdin.close()
            if worker.wait(timeout=5) != 0:
                raise ValueError('discovery worker exited unsuccessfully')
        finally:
            deadline.cancel()
            deadline.join()
            if worker.poll() is None:
                worker.kill()
    result.update(platform=sys.platform, completed_at=datetime.now(timezone.utc).isoformat(),
                  gateway_sha256=checksum.hexdigest(), scope='native enumeration and identity readback, no port opens')
    return result


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--gateway', required=True, type=Path, help='native executable from the candidate package')
    parser.add_argument('--rounds', default=20, type=int)
    parser.add_argument('--minimum-ports', default=1, type=int)
    args = parser.parse_args()
    if not 1 <= args.rounds <= 100 or args.minimum_ports < 1:
        parser.error('rounds must be 1–100 and minimum-ports must be positive')
    try:
        result = check(args.gateway.resolve(strict=True), args.rounds, args.minimum_ports)
    except (ValueError, OSError, subprocess.TimeoutExpired) as error:
        parser.exit(1, f'UART readback failed: {error}\n')
    print(json.dumps(result, indent=2))


if __name__ == '__main__':
    main()
