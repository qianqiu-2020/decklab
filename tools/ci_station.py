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
WORKERS = 9


def groups():
    # Keep long PTY transfers and plan round trips in separate processes.
    # First match wins. The last group includes every unclassified test,
    # example or fuzz seed, including new ones.
    previous = []
    for name, pattern in (
        ('exclusive', '^TestCLIVirtualPort|^TestSlotLifecycle$'),
        ('serial-file', '^Test(Serial(Command|TurnsCommand)|Desktop)'),
        ('verified-input', '^Test(SerialVerified|K1|Fastboot|Disk)'),
        ('transfers', '^Test(Flash|ReleasePersonal|IndependentSerial|'
                      'Serial(Status|Upload|Slot|Input|TurnTiming|Turns(Unverified|Delivery)))'),
        ('serial', '^Test(Serial|Terminal|Session|Switch|BriefRecon|CaseExec|Console|Command|ManagedBoard)'),
        ('identity', '^Test(Batch|Slot|Identify|Alias|Stream)'),
        ('connections', CONNECTION_TESTS + '|^Test(Remote|Visual|PC|Mac)'),
        ('case-plans', '^Test(CasePlan|TemporaryPlan)'),
        ('team', '^Test(Team|Plan|Personal|Long|Execute|Inventory)'),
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
        subprocess.run(['go', 'test', *STATION_BUILD, '-c', '-o', binary, './' + CORE], cwd=GATEWAY, check=True)

        # The groups mostly wait for I/O. Limit CPU bursts in each fixture so
        # the other groups' serial and task deadlines still get scheduled.
        env = os.environ.copy()
        if env.get('GOMAXPROCS') != '1':
            env['GOMAXPROCS'] = '2'

        def run(group):
            name, flags = group
            start = time.monotonic()
            result = subprocess.run([binary, '-test.paniconexit0', '-test.timeout=' + STATION_TIMEOUT, *flags],
                                    cwd=GATEWAY / CORE, env=env,
                                    stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
            print(f'stationcore/{name} ({time.monotonic() - start:.1f}s)\n'
                  + result.stdout.decode(errors='replace'), flush=True)
            return result.returncode

        # The virtual-port test checks that a released /dev/pts entry
        # disappears. Other fixtures can immediately reuse its number.
        # Slot lifecycle polls a durable receipt with a four-second limit.
        # Keep it clear of parallel registry and serial fixture load.
        exclusive, *parallel = groups()
        codes = [run(exclusive)]
        with ThreadPoolExecutor(max_workers=WORKERS) as pool:
            codes.extend(pool.map(run, parallel))
        return int(any(codes))


def remaining():
    names = subprocess.check_output(['go', 'list', *STATION_BUILD, './...'], cwd=GATEWAY, text=True).splitlines()
    names.remove('decklab/mcp-gateway/' + CORE)
    return subprocess.call(['go', 'test', '-p=3', *STATION, *names], cwd=GATEWAY)


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('group', choices=('connections', 'remaining'))
    args = parser.parse_args()
    sys.exit(core() if args.group == 'connections' else remaining())
