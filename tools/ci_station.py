"""Run the native gateway suite with one build of the large stationcore test binary."""
import argparse
from concurrent.futures import ThreadPoolExecutor
import os
from pathlib import Path
import subprocess
import sys
from tempfile import TemporaryDirectory
import time

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
from tools.check_changes import CONNECTION_TESTS, ROOT, STATION, STATION_BUILD, STATION_TIMEOUT

GATEWAY = ROOT / 'native/mcp-gateway'
CORE = 'internal/stationcore'


def groups():
    # First match wins. Serial used to be part of connections. The final
    # group includes every new test, example or fuzz seed not named above.
    previous = []
    for name, pattern in (
        ('serial', '^TestSerial'),
        ('connections', CONNECTION_TESTS),
        ('plans', '^Test(Team|CasePlan|Plan|TemporaryPlan|Personal|PC|Long|ReleasePersonal)'),
        ('other', ''),
    ):
        flags = ['-test.run=' + pattern] if pattern else []
        if previous:
            flags.append('-test.skip=' + '|'.join(previous))
        yield name, flags
        previous.append(pattern)


def core():
    with TemporaryDirectory(prefix='station-tests-') as work:
        binary = Path(work) / ('stationcore.test.exe' if os.name == 'nt' else 'stationcore.test')
        subprocess.run(['go', 'test', '-p=1', *STATION_BUILD, '-c', '-o', binary, './' + CORE], cwd=GATEWAY, check=True)

        def run(group):
            name, flags = group
            start = time.monotonic()
            result = subprocess.run([binary, '-test.paniconexit0', '-test.timeout=' + STATION_TIMEOUT, *flags],
                                    cwd=GATEWAY / CORE,
                                    stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
            print(f'stationcore/{name} ({time.monotonic() - start:.1f}s)\n'
                  + result.stdout.decode(errors='replace'), flush=True)
            return result.returncode

        # Separate processes keep each fixture's simulated hosts, ports
        # and process-wide environment isolated. Wait for all failure logs.
        with ThreadPoolExecutor(max_workers=4) as pool:
            codes = list(pool.map(run, groups()))
        return int(any(codes))


def remaining():
    names = subprocess.check_output(['go', 'list', *STATION_BUILD, './...'], cwd=GATEWAY, text=True).splitlines()
    names.remove('decklab/mcp-gateway/' + CORE)
    return subprocess.call(['go', 'test', '-p=1', *STATION, *names], cwd=GATEWAY)


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('group', choices=('connections', 'remaining'))
    args = parser.parse_args()
    sys.exit(core() if args.group == 'connections' else remaining())
