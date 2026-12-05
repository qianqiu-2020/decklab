"""Measure the installed or source shared-terminal parser without opening devices."""
import argparse
import base64
from concurrent.futures import ThreadPoolExecutor
import hashlib
import json
import math
import os
from pathlib import Path
import statistics
import sys
import tempfile
import threading
import time


def memory(pid):
    # smaps_rollup includes PSS, which discounts pages shared with other processes.
    try:
        rows = Path('/proc', str(pid), 'smaps_rollup').read_text().splitlines()
    except OSError:
        return {}
    return {k[:-1].lower() + '_mib': round(int(n) / 1024, 2) for row in rows
            if row.startswith(('Rss:', 'Pss:')) for k, n, _ in [row.split()]}


def cpu_times(pid):
    parser = None
    if sys.platform.startswith('linux'):
        # Fields 14 and 15 are user and system ticks. The name in parentheses
        # may contain whitespace or a closing parenthesis.
        fields = Path('/proc', str(pid), 'stat').read_text().rsplit(')', 1)[1].split()
        parser = (int(fields[11]) + int(fields[12])) / os.sysconf('SC_CLK_TCK')
    return time.process_time(), parser


def cpu_usage(before, after, input_mib=None):
    host = after[0] - before[0]
    parser = None if before[1] is None else after[1] - before[1]
    usage = {'host_seconds': round(host, 4),
             'parser_seconds': None if parser is None else round(parser, 4)}
    if input_mib and parser is not None:
        usage['combined_seconds_per_mib'] = round((host + parser) / input_mib, 4)
    return usage


def sample(source, count, rounds):
    os.environ['DECKLAB_STATIC'] = str(source)
    sys.path.insert(0, str(source))
    from decklab_core import terminal_backend
    from decklab_core.terminal_backend import ENGINE, SharedTerminal

    parser_file = Path(terminal_backend.__file__).resolve()
    if parser_file.parent.parent != source:
        raise ValueError('source directory does not contain the requested DeckLab installation')
    worker = Path(ENGINE.go_worker) if ENGINE.go_worker else parser_file.with_name('terminal_worker.js')

    chunk_bytes = 4096
    line = b'\x1b[36m0000 sample serial console resources status=ok\x1b[0m\r\n'
    ready = threading.Barrier(count, timeout=20)
    screens = [SharedTerminal('serial', 120, 32) for _ in range(count)]

    def feed(i):
        elapsed = []
        for j in range(rounds):
            tail = ('\r\nEND-%02d-%02d\r\n' % (i, j)).encode('ascii')
            n = chunk_bytes - len(tail)
            block = (line * (n // len(line))).ljust(n, b' ') + tail
            ready.wait()
            start = time.perf_counter()
            replies = screens[i].feed(block, (j + 1) * chunk_bytes)
            if replies or screens[i].error:
                raise RuntimeError(screens[i].error or 'unexpected terminal replies')
            elapsed.append((time.perf_counter() - start) * 1000)
        return elapsed

    try:
        for screen in screens:
            if not screen.resize(120, 32):
                raise RuntimeError(screen.error)
        pid = ENGINE.process.pid
        idle = memory(pid)
        start = time.perf_counter()
        feed_start = cpu_times(pid)
        with ThreadPoolExecutor(count) as pool:
            latencies = sorted(t for seq in pool.map(feed, range(count)) for t in seq)
        elapsed = time.perf_counter() - start
        input_mib = count * rounds * chunk_bytes / (1024 ** 2)
        feed_cpu = cpu_usage(feed_start, cpu_times(pid), input_mib)
        after_feed = memory(pid)
        markers = [('END-%02d-%02d' % (i, rounds - 1)).encode('ascii') for i in range(count)]
        output = []
        observer_start = time.perf_counter()
        observer_cpu_start = cpu_times(pid)
        for i, screen in enumerate(screens):
            for _ in range(2):
                snap = screen.snapshot()
                if not snap or snap['off'] != rounds * chunk_bytes:
                    raise RuntimeError('incomplete screen')
                data = base64.b64decode(snap['data'])
                if [marker for marker in markers if marker in data] != [markers[i]]:
                    raise RuntimeError('screen contains the wrong session marker')
                output.append(hashlib.sha256(data).hexdigest())
        observer_seconds = time.perf_counter() - observer_start
        observer_cpu = cpu_usage(observer_cpu_start, cpu_times(pid))
        after_observers = memory(pid)
        source_files = (parser_file, worker) if not ENGINE.go_worker else (parser_file,)
        legacy_memory = {} if ENGINE.go_worker else {
            'node_after_create': idle, 'node_after_feed': after_feed, 'node_after_observers': after_observers,
        }
        return {'sessions': count, 'rounds': rounds, 'chunk_bytes': chunk_bytes,
                'sources_sha256': {p.name: hashlib.sha256(p.read_bytes()).hexdigest() for p in source_files},
                'worker': {'name': worker.name, 'runtime': 'go' if ENGINE.go_worker else 'node',
                           'sha256': hashlib.sha256(worker.read_bytes()).hexdigest(),
                           'after_create': idle, 'after_feed': after_feed, 'after_observers': after_observers},
                'elapsed_feed_seconds': round(elapsed, 3),
                'p50_feed_ms': round(statistics.median(latencies), 2),
                'p95_feed_ms': round(latencies[math.ceil(.95 * len(latencies)) - 1], 2),
                'mib_per_second': round(input_mib / elapsed, 3), 'feed_cpu': feed_cpu,
                'two_snapshots_per_session_seconds': round(observer_seconds, 3), 'observers_cpu': observer_cpu,
                'snapshot_set_sha256': hashlib.sha256(''.join(output).encode('ascii')).hexdigest(),
                **legacy_memory}
    finally:
        ENGINE.close()


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--source', type=Path, default=Path(__file__).resolve().parents[1])
    parser.add_argument('--sessions', type=int, default=4)
    parser.add_argument('--rounds', type=int, default=24)
    args = parser.parse_args()
    if min(args.sessions, args.rounds) < 1:
        parser.error('sessions and rounds must be positive')
    with tempfile.TemporaryDirectory() as folder:
        os.environ['DECKLAB_BASE'] = folder
        print(json.dumps(sample(args.source.resolve(), args.sessions, args.rounds)))


if __name__ == '__main__':
    main()
