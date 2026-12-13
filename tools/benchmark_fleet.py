"""Benchmark a packaged resource center over loopback using synthetic workstations."""
import argparse
from concurrent.futures import ThreadPoolExecutor
from contextlib import contextmanager
import hashlib
from http.client import HTTPConnection
import json
import math
import os
from pathlib import Path
import re
import secrets
import signal
import socket
import statistics
import subprocess
import sys
import tarfile
import tempfile
import time


def require(condition, message):
    if not condition:
        raise RuntimeError(message)


@contextmanager
def running_center(command, directory, env):
    with socket.create_server(('127.0.0.1', 0)) as listener:
        port = listener.getsockname()[1]
    process = subprocess.Popen([*command, 'serve', '--bind', '127.0.0.1', '--port', str(port)],
                               cwd=directory, env=env, stdout=subprocess.DEVNULL)
    try:
        deadline = time.monotonic() + 15
        while process.poll() is None and time.monotonic() < deadline:
            conn = HTTPConnection('127.0.0.1', port, timeout=1)
            try:
                conn.request('GET', '/healthz')
                if conn.getresponse().status == 200:
                    break
            except OSError:
                time.sleep(.05)
            finally:
                conn.close()
        else:
            raise RuntimeError('Timed out waiting for the local center to start')
        yield process.pid, port
    finally:
        if process.poll() is None:
            process.terminate()
            try:
                process.wait(timeout=5)
            except subprocess.TimeoutExpired:
                process.kill()
                process.wait()


def process_usage(pid):
    result = {}
    proc = Path('/proc') / str(pid)
    if sys.platform.startswith('linux'):
        try:
            # The first two stat fields are PID and the parenthesized command name.
            fields = (proc / 'stat').read_text().rsplit(')', 1)[1].split()
            result['cpu_s'] = (int(fields[11]) + int(fields[12])) / os.sysconf('SC_CLK_TCK')
        except (OSError, ValueError, IndexError):
            pass
        try:
            for line in (proc / 'smaps_rollup').read_text().splitlines():
                if line.startswith('Pss:'):
                    result['pss_kib'] = int(line.split()[1])
                    break
        except (OSError, ValueError, IndexError):
            pass
    return result


class LocalCenter:
    def __init__(self, port, token):
        self.port = port
        self.token = token

    def post(self, path, credential, payload):
        conn = HTTPConnection('127.0.0.1', self.port, timeout=15)
        try:
            conn.request('POST', path, json.dumps(payload).encode(), {
                'Origin': f'http://127.0.0.1:{self.port}',
                'Authorization': 'Bearer ' + credential,
                'Content-Type': 'application/json', 'Accept': 'application/json, text/event-stream',
            })
            response = conn.getresponse()
            require(200 <= response.status < 300, f'{path} returned HTTP {response.status}')
            return json.load(response)
        finally:
            conn.close()

    def tool(self, name, **arguments):
        reply = self.post('/mcp', self.token, {
            'jsonrpc': '2.0', 'id': 1, 'method': 'tools/call',
            'params': {'name': name, 'arguments': arguments},
        })
        result = reply.get('result', {})
        if result.get('isError') or 'structuredContent' not in result:
            codes = [item.get('text', '') for item in result.get('content', [])]
            code = next((s for s in codes if re.fullmatch(r'[a-z][a-z0-9-]{0,80}', s)), 'invalid-reply')
            raise RuntimeError(f'MCP tool {name} failed ({code})')
        return result['structuredContent']


def batch(count, workers, operation):
    def timed(index):
        start = time.perf_counter()
        value = operation(index)
        return value, (time.perf_counter() - start) * 1000

    start = time.perf_counter()
    pool = ThreadPoolExecutor(max_workers=workers)
    try:
        rows = list(pool.map(timed, range(count)))
    finally:
        # On interruption discard work still in the queue. Terminating the private
        # center in the caller also wakes the active HTTP clients.
        pool.shutdown(wait=False, cancel_futures=True)
    elapsed = time.perf_counter() - start
    latencies = sorted(ms for _, ms in rows)
    return [value for value, _ in rows], {
        'n': count, 'workers': workers, 'p50_ms': round(statistics.median(latencies), 2),
        'p95_ms': round(latencies[math.ceil(.95 * count) - 1], 2), 'max_ms': round(latencies[-1], 2),
        'wall_s': round(elapsed, 3), 'rps': round(count / elapsed, 2),
    }


def measure(config, center, pid, invites):
    tokens = [secrets.token_urlsafe(32) for _ in invites]
    inventory = []
    for i in range(config.stations):
        boards = {}
        for j in range(config.boards_per_station):
            serial = f'fixture-{i}-{j}'
            boards[serial] = {'id': serial, 'serial': serial, 'connection_id': f'link-{i}-{j}',
                              'model': 'exclusive-fixture' if i == j == 0 else 'fixture',
                              'capabilities': ['serial'], 'available': True}
        inventory.append(boards)

    def sync(i, receipts=()):
        return center.post('/api/fleet/sync', tokens[i], {
            'resources': list(inventory[i].values()), 'paused': False, 'receipts': list(receipts),
        })['commands']

    def request(i, **spec):
        return center.tool('request_allocation', request_id=f'build-job-{i}', capabilities=['serial'],
                           ttl=600, **spec)['allocation']

    def accept(i, kind, bindings):
        commands, seen = sync(i), set()
        while commands:
            require(len(commands) == 1, 'Center returned more than one command to a station')
            cmd = commands[0]
            aid, serial = cmd['allocation_id'], cmd['serial']
            require(aid not in seen and cmd['kind'] == kind and bindings.get(aid) == serial
                    and serial in inventory[i], f'Unexpected or repeated {kind} command')
            board = inventory[i][serial]
            require(board['id'] == cmd['resource_id'] and board['connection_id'] == cmd['connection_id']
                    and board['available'] == (kind == 'claim'), 'Resource binding or availability changed')
            board['available'] = kind == 'release'
            seen.add(aid)
            commands = sync(i, [{'command_id': cmd['command_id'], 'status': 'ok', 'result': {}}])
        return seen

    def release(aid):
        center.tool('release_allocation', allocation_id=aid, request_id='release-' + aid)

    def state(aid):
        return center.tool('get_allocation', allocation_id=aid)['allocation']['state']

    def usage():
        return process_usage(pid) if config.process_metrics else {}

    metrics = {}

    def run(name, count, operation):
        results, metrics[name] = batch(count, config.clients, operation)
        return results

    start = usage()
    nodes = run('enroll', config.stations, lambda i: center.post('/api/fleet/enroll', invites[i], {
        'name': f'station-{i:03d}', 'token': tokens[i],
    }))
    require(len({node['node_id'] for node in nodes}) == config.stations, 'Duplicate station IDs')
    run('initial_sync', config.stations, sync)
    total = config.stations * config.boards_per_station
    resources = center.tool('list_resources')['resources']
    require(len(resources) == total and all(row['available'] for row in resources), 'Incomplete inventory')
    before_idle = usage()
    run('steady_sync', config.stations * 3, lambda i: sync(i % config.stations))
    after_idle = usage()

    allocations = run('parallel_ci_requests', config.allocations, request)
    ids = [a['id'] for a in allocations]
    bindings = {a['id']: a['serial'] for a in allocations}
    require(len(bindings) == len(set(bindings.values())) == len(ids) and
            all(a['state'] == 'claiming' for a in allocations), 'Allocations are not exclusive')
    duplicates = run('idempotent_ci_replay', len(ids), request)
    require([a['id'] for a in duplicates] == ids, 'Replayed requests created new allocations')

    def station_round_trip(kind):
        replies = run(f'station_{kind}_round_trip', config.stations, lambda i: accept(i, kind, bindings))
        require(sum(map(len, replies)) == len(ids) and set().union(*replies) == set(ids),
                f'Incomplete {kind} receipts')

    station_round_trip('claim')
    states = run('read_active_allocations', len(ids), lambda i: state(ids[i]))
    require(all(s == 'active' for s in states), 'Claimed allocation did not become active')
    end_active = usage()
    run('release_requests', len(ids), lambda i: release(ids[i]))
    station_round_trip('release')
    require(all(s == 'released' for s in run('read_released_allocations', len(ids), lambda i: state(ids[i]))),
            'Released allocation did not reach its terminal state')

    # Force contention on exactly one board, also submitting each request ID twice.
    raced, _ = batch(4, 4, lambda i: request(f'contend-{i % 2}', model='exclusive-fixture'))
    require(raced[0]['id'] == raced[2]['id'] and raced[1]['id'] == raced[3]['id'] and
            {raced[0]['state'], raced[1]['state']} == {'claiming', 'queued'},
            'Concurrent requests for one board were not exclusive and idempotent')
    for allocation in sorted(raced[:2], key=lambda row: row['state'] != 'queued'):
        release(allocation['id'])
        require(state(allocation['id']) == 'released', 'Unissued claim or queued request remained active')
    resources = center.tool('list_resources')['resources']
    require(len(resources) == total and all(r['available'] for r in resources), 'Resources were not released')
    report = {'stations': config.stations, 'boards': total, 'active_distinct_leases': len(ids),
              'released_leases': len(ids), 'single_board_contention': 'passed', 'metrics': metrics,
              'center_start': start, 'center_end_active': end_active, 'center_end': usage()}
    if 'cpu_s' in before_idle and 'cpu_s' in after_idle:
        report['steady_sync_cpu_s'] = round(after_idle['cpu_s'] - before_idle['cpu_s'], 3)
    return report


def positive(raw):
    value = int(raw)
    if value < 1:
        raise argparse.ArgumentTypeError('must be a positive integer')
    return value


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('artifact', type=Path, help='Linux center .tar.gz package or archived .pyz')
    parser.add_argument('--stations', type=positive, default=64, help='simulated stations (default: 64)')
    parser.add_argument('--boards-per-station', type=positive, default=4, help='boards per station (default: 4)')
    parser.add_argument('--allocations', type=positive, help='simultaneous leases (default: up to 32)')
    parser.add_argument('--clients', type=positive, default=8, help='concurrent batch clients (default: 8)')
    parser.add_argument('--process-metrics', action=argparse.BooleanOptionalAction, default=True,
                        help='sample center CPU and PSS when Linux /proc permits it')
    parser.add_argument('--output', type=Path, help='write JSON to a new file (default: stdout)')
    config = parser.parse_args()
    artifact = config.artifact.resolve()
    if not artifact.is_file() or not artifact.name.endswith(('.tar.gz', '.pyz')):
        parser.error('supply a local Linux center .tar.gz package or archived .pyz')
    if config.output and config.output.exists():
        parser.error('output file already exists')
    capacity = config.stations * config.boards_per_station
    config.allocations = config.allocations or min(capacity, 32)
    if config.allocations > capacity or config.boards_per_station > 5000:
        parser.error('leases cannot exceed available boards and a station accepts at most 5000 boards')
    with tempfile.TemporaryDirectory(prefix='decklab-fleet-bench-') as folder:
        db = Path(folder) / 'center.sqlite3'
        with artifact.open('rb') as source:
            checksum = hashlib.sha256()
            for block in iter(lambda: source.read(1024 * 1024), b''):
                checksum.update(block)
            digest = checksum.hexdigest()
        # Only the historical benchmark uses a previously archived center.
        # Neither runtime may inherit live station, DNS or signing settings.
        env = {'HOME': folder, 'TMPDIR': folder, 'PATH': os.defpath}
        if artifact.suffix == '.pyz':
            package = Path(folder) / 'center.pyz'
            package.write_bytes(artifact.read_bytes())
            command = [sys.executable, '-I', '-B', '-u', str(package)]
        else:
            package = Path(folder) / 'decklab-center'
            with tarfile.open(artifact, 'r:gz') as bundle:
                member = bundle.getmember('decklab-center')
                if not member.isfile():
                    raise RuntimeError('The center package has no executable')
                with bundle.extractfile(member) as binary:
                    package.write_bytes(binary.read())
            package.chmod(0o700)
            command = [str(package)]
        command.extend(('--db', str(db)))

        def provision(*args):
            return subprocess.check_output([*command, *args], cwd=folder, env=env, text=True, timeout=15).strip()

        token = provision('project-token', 'benchmark')
        invites = [provision('invite', 'benchmark', '--pool', 'rack') for _ in range(config.stations)]
        with running_center(command, folder, env) as (pid, port):
            report = measure(config, LocalCenter(port, token), pid, invites)
        report.update(source=artifact.name, sha256=digest,
                      network='loopback HTTP, synthetic stations, fresh SQLite', sqlite_bytes=db.stat().st_size)
    payload = json.dumps(report, indent=2) + '\n'
    if config.output:
        with config.output.open('x', encoding='utf-8') as output:
            output.write(payload)
    else:
        sys.stdout.write(payload)


if __name__ == '__main__':
    def interrupt(signum, frame):
        raise KeyboardInterrupt

    signal.signal(signal.SIGTERM, interrupt)
    try:
        main()
    except KeyboardInterrupt:
        sys.exit(130)
    except (OSError, RuntimeError, subprocess.SubprocessError, ValueError, KeyError) as error:
        sys.exit(f'Fleet benchmark failed: {error}')
