#!/usr/bin/env python3
"""Compare native and previous station UART discovery without opening a port."""
import argparse
from datetime import datetime, timezone
import hashlib
import json
from pathlib import Path
import statistics
import sys
import time
from types import SimpleNamespace
from unittest.mock import patch


ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT))

from decklab_core import __version__, uart_native
from decklab_core.hardware import HardwareBook


def check(gateway, rounds, minimum):
    """Use each platform's actual collector discovery and match entry points."""
    if sys.platform == 'win32':
        from decklab_core.windows_manager import WindowsManager as Manager
    elif sys.platform.startswith('linux'):
        from decklab_core.devices import Manager
    else:
        raise ValueError('UART verification requires a Linux or Windows station')
    checksum = hashlib.sha256()
    with gateway.open('rb') as source:
        for chunk in iter(lambda: source.read(1024 * 1024), b''):
            checksum.update(chunk)
    manager = Manager(hardware=HardwareBook())
    worker = uart_native.UartDiscoveryWorker()
    measurements = {'python': [], 'go': []}
    ports, pids = [], set()
    try:
        with patch.object(uart_native, '_worker', worker):
            for _ in range(rounds):
                snapshots = {}
                for label, binary in (('python', None), ('go', gateway)):
                    with patch.object(uart_native, 'bundled_gateway', return_value=binary):
                        start = time.perf_counter_ns()
                        snapshots[label] = manager._discover()
                        measurements[label].append((time.perf_counter_ns() - start) / 1e6)
                if snapshots['python'] != snapshots['go']:
                    raise ValueError('native and previous snapshots differ; check hardware stability')
                snapshot = snapshots['go']
                if len(snapshot) < minimum:
                    raise ValueError(f'found {len(snapshot)} serial ports, need at least {minimum}')
                if worker.process is None or worker.process.poll() is not None:
                    raise ValueError('native discovery worker did not stay running')
                pids.add(worker.process.pid)
                ports.append(len(snapshot))
                with patch.object(uart_native, 'bundled_gateway', return_value=gateway):
                    if sys.platform == 'win32' and uart_native.native_windows_snapshot() != snapshot:
                        raise ValueError('candidate bypassed native SetupAPI enumeration')
                    for key, (dev, identity) in snapshot.items():
                        device = SimpleNamespace(by_path=key, dev=dev, identity=identity)
                        matched = []
                        expected = worker.request

                        def observe(binary, document):
                            result = expected(binary, document)
                            matched.append('error' not in result)
                            return result

                        with patch.object(worker, 'request', side_effect=observe):
                            same_attachment = manager._matches(device)
                        if not same_attachment or matched != [True]:
                            raise ValueError('a serial port changed after enumeration')
    finally:
        worker.close()
        manager.close()
    if len(pids) != 1:
        raise ValueError('discovery restarted during verification')
    return {'source_version': __version__, 'platform': sys.platform, 'completed_at': datetime.now(timezone.utc).isoformat(),
            'gateway_sha256': checksum.hexdigest(), 'scope': 'physical enumeration and identity readback, no port opens',
            'identical_snapshot_pairs': rounds, 'matched_ports_per_round': ports, 'one_worker': True,
            'snapshot_median_ms': {label: round(statistics.median(values), 3) for label, values in measurements.items()}}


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
    except (ValueError, OSError) as error:
        parser.exit(1, f'UART readback failed: {error}\n')
    print(json.dumps(result, indent=2))


if __name__ == '__main__':
    main()
