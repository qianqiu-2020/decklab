"""Measure the resident CPU and memory cost of the station services over time.

Each systemd unit is sampled through its cgroup, so child processes such as the
native gateway, terminal workers and desktop workers are included. The receipt
reports average CPU use over the run, memory percentiles, and the memory trend
in MB per hour, which shows a slow leak during a long idle or loaded run.
A unit that restarts during the run is counted in `restarts` instead of ending
the measurement, because a restart is itself a stability result.

Run it on an idle station for the baseline (for example 30 minutes with the
usual boards attached), and with the same boards and duration for a candidate.
Linux only; it needs cgroup v2.
"""
import argparse
import json
import os
from pathlib import Path
import statistics
import subprocess
import sys
import time

CGROUP = Path('/sys/fs/cgroup/system.slice')
DEFAULT_UNITS = ('decklab-collector.service', 'decklab.service', 'decklab-agent-runner.service')


def read_unit(unit, root=CGROUP):
    directory = root / unit
    usage = next(int(line.split()[1]) for line in (directory / 'cpu.stat').read_text().splitlines()
                 if line.startswith('usage_usec '))
    memory = int((directory / 'memory.current').read_text())
    processes = len((directory / 'cgroup.procs').read_text().split())
    return {'cpu_usec': usage, 'memory_bytes': memory, 'processes': processes}


def slope_per_hour(points):
    """Least-squares slope of (seconds, bytes) points, in MB per hour."""
    if len(points) < 2:
        return 0.0
    xs, ys = zip(*points)
    mean_x, mean_y = statistics.fmean(xs), statistics.fmean(ys)
    denominator = sum((x - mean_x) ** 2 for x in xs)
    if not denominator:
        return 0.0
    slope = sum((x - mean_x) * (y - mean_y) for x, y in points) / denominator
    return slope * 3600 / 1e6


def summarize(unit, samples, missed=0):
    if not samples:
        return {'unit': unit, 'samples': 0, 'missed_samples': missed, 'restarts': 0}
    first, last = samples[0], samples[-1]
    elapsed = last['t'] - first['t']
    memory = sorted(row['memory_bytes'] for row in samples)
    # A restarted unit gets a new cgroup whose counter starts again near zero.
    # Count the restart and add only the usage seen within each cgroup.
    cpu_usec = restarts = 0
    for before, after in zip(samples, samples[1:]):
        if after['cpu_usec'] < before['cpu_usec']:
            restarts += 1
            cpu_usec += after['cpu_usec']
        else:
            cpu_usec += after['cpu_usec'] - before['cpu_usec']
    return {
        'unit': unit,
        'samples': len(samples),
        'missed_samples': missed,
        'restarts': restarts,
        'seconds': round(elapsed, 1),
        'cpu_percent': round(cpu_usec / 1e4 / elapsed, 3) if elapsed else None,
        'memory_mb': {'min': round(memory[0] / 1e6, 1),
                      'median': round(statistics.median(memory) / 1e6, 1),
                      'max': round(memory[-1] / 1e6, 1)},
        'memory_trend_mb_per_hour': round(slope_per_hour([(row['t'], row['memory_bytes']) for row in samples]), 2),
        'processes': {'min': min(row['processes'] for row in samples),
                      'max': max(row['processes'] for row in samples)},
    }


def installed_version():
    try:
        return subprocess.check_output(['dpkg-query', '-W', '-f', '${Version}', 'decklab'], text=True,
                                       stderr=subprocess.DEVNULL).strip()
    except (OSError, subprocess.CalledProcessError):
        return ''


def measure(units, duration, interval, root=CGROUP, clock=time.monotonic, sleep=time.sleep):
    samples = {unit: [] for unit in units}
    missed = dict.fromkeys(units, 0)
    start = now = clock()
    while True:
        for unit in units:
            try:
                samples[unit].append(dict(read_unit(unit, root), t=now - start))
            except (OSError, ValueError, StopIteration):
                # The unit is restarting or stopped; its cgroup is gone for now.
                missed[unit] += 1
        if now - start >= duration:
            break
        sleep(min(interval, max(0.0, duration - (now - start))))
        now = clock()
    return [summarize(unit, rows, missed[unit]) for unit, rows in samples.items()]


def main():
    cli = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    cli.add_argument('--unit', action='append', help='systemd unit to sample (repeatable)')
    cli.add_argument('--duration', type=float, default=1800, help='seconds (default 1800)')
    cli.add_argument('--interval', type=float, default=10, help='seconds between samples (default 10)')
    cli.add_argument('--label', default='', help='free text stored in the receipt, such as the attached boards')
    cli.add_argument('--output', type=Path, help='write the JSON receipt here')
    args = cli.parse_args()
    units = args.unit or [unit for unit in DEFAULT_UNITS if (CGROUP / unit).is_dir()]
    missing = [unit for unit in units if not (CGROUP / unit / 'cpu.stat').is_file()]
    if missing:
        cli.error('no cgroup v2 statistics for: ' + ', '.join(missing))
    receipt = {'tool': 'benchmark_station_resident', 'version': installed_version(), 'label': args.label,
               'host_cpus': os.cpu_count(), 'interval': args.interval,
               'started': time.strftime('%Y-%m-%dT%H:%M:%S%z'),
               'units': measure(units, args.duration, args.interval)}
    text = json.dumps(receipt, ensure_ascii=False, indent=1)
    if args.output:
        args.output.write_text(text + '\n', encoding='utf-8')
    print(text)
    return 0


if __name__ == '__main__':
    sys.exit(main())
