"""Exercise packaged board drivers using only new, private pseudo-terminals."""
import hashlib
import json
import os
from pathlib import Path
import re
import select
import subprocess
import time

from tools.check_macos_binaries import check_binary

DRIVERS = ('modbus-driver', 'esphome-board-driver')
COIL = bytes.fromhex('01050000ff008c3a')
HELP = b'reset <n> | fastboot <n> | power <n> [sec] | status\r\n'
STATUS = b'b0=1 b1=0 b2=1 b3=1\r\n'


def exchange(argv, action, frames, *, bad_ack=False):
    master, slave = os.openpty()
    try:
        port = os.ttyname(slave)
        params = dict(protocol=1, serial='BOARD', controller=argv[2], port=port, slot=1, action=action)
        requests = [dict(jsonrpc='2.0', id='describe', method='driver.describe', params=dict(protocol=1)),
                    dict(jsonrpc='2.0', id='execute', method='control.execute', params=params)]
        with subprocess.Popen(argv, stdin=subprocess.PIPE, stdout=subprocess.PIPE) as process:
            try:
                process.stdin.write(b''.join(json.dumps(r).encode() + b'\n' for r in requests))
                process.stdin.flush()
                deadline = time.monotonic() + 8
                for expected, answer in frames:
                    wire = bytearray()
                    while len(wire) < len(expected):
                        timeout = deadline - time.monotonic()
                        if timeout <= 0 or not select.select([master], [], [], timeout)[0]:
                            raise TimeoutError(f'Driver did not send {expected!r}')
                        wire.extend(os.read(master, 1024))
                    if wire != expected:
                        raise RuntimeError(f'Unexpected controller frame {wire!r}')
                    os.write(master, answer)
                response = process.communicate(timeout=8)[0]
            finally:
                if process.poll() is None:
                    process.kill()
                    process.wait()
    finally:
        os.close(master)
        os.close(slave)
    info, receipt = map(json.loads, response.splitlines())
    if (info['id'] != 'describe' or action not in info['result']['actions'] or receipt['id'] != 'execute'
            or (bad_ack and (process.returncode != 1 or receipt['error']['code'] != -32000))
            or (not bad_ack and (process.returncode or receipt['result']['outcome'] != 'acknowledged'
                                 or not re.fullmatch('[a-f0-9]{32}', receipt['result']['receipt_id'])))):
        raise RuntimeError('Unexpected board driver receipt')


def check_driver(argv):
    if Path(argv[0]).name == 'decklab-modbus-driver':
        exchange(argv, 'reset', [(COIL, COIL)])
        exchange(argv, 'reset', [(COIL, bytes(8))], bad_ack=True)
    else:
        exchange(argv, 'reset', [(b'status\n', STATUS), (b'reset 1\n', b'ok: reset 1\n')])
        exchange([*argv, '--profile', 'four-slot'], 'enter-download',
                 [(b'help\n', HELP), (b'status\n', STATUS), (b'fastboot 1\n', b'ok: fastboot 1\n')])


def check_market(api, root, base, retry):
    route = '/api/plugins/board-control'
    catalog = api(route)
    if not catalog.get('available') or sorted(p['id'] for p in catalog['plugins']) != sorted(DRIVERS):
        raise RuntimeError('Packaged drivers missing from catalog')
    for item in DRIVERS:
        request = {'id': item}
        api(route, request)
        # A second click or refresh uses the running installation.
        api(route, request)
        state = retry(lambda: next(p for p in api(route)['plugins'] if p['id'] == item),
                      lambda p: p['state'] != 'installing', 'Driver installation timed out')
        if state['state'] != 'installed':
            raise RuntimeError('Driver installation failed')
        manifest = Path(state['manifest'])
        version = json.loads((root / 'installation.json').read_bytes())['version']
        expected = base / 'board-drivers' / item / version
        if manifest.resolve() != (expected / 'manifest.json').resolve():
            raise RuntimeError('Unexpected driver destination')
        receipt_path = expected / 'receipt.json'
        receipt_bytes = receipt_path.read_bytes()
        receipt = json.loads(receipt_bytes)
        name = f'decklab-{item}-{version}-darwin-arm64.tar.gz'
        if receipt != dict(archive=name, version=version,
                           sha256=hashlib.sha256((root / 'drivers' / name).read_bytes()).hexdigest()):
            raise RuntimeError('Driver receipt differs from archive')
        manifest_bytes = manifest.read_bytes()
        entry = json.loads(manifest_bytes)
        binary = expected / ('decklab-' + item)
        if entry['platforms'] != ['darwin'] or Path(entry['argv'][0]).resolve() != binary.resolve():
            raise RuntimeError('Installed driver is not bound to the current platform')
        digest = hashlib.sha256(binary.read_bytes()).digest()
        binary.unlink()
        state = next(p for p in api(route)['plugins'] if p['id'] == item)
        if state['state'] != 'failed' or state['manifest'] or not state['error']:
            raise RuntimeError('Missing driver executable still advertised as installed')
        if api(route, request)['state'] != 'installing':
            raise RuntimeError('Driver repair was not queued')
        state = retry(lambda: next(p for p in api(route)['plugins'] if p['id'] == item),
                      lambda p: p['state'] != 'installing', 'Driver repair timed out')
        if (state['state'] != 'installed' or hashlib.sha256(binary.read_bytes()).digest() != digest
                or manifest.read_bytes() != manifest_bytes or receipt_path.read_bytes() != receipt_bytes):
            raise RuntimeError('Driver repair did not preserve the original installation')
        check_binary(binary)
        check_driver(entry['argv'])
    print('OK: board plugins, duplicate submission, repair, receipts, Modbus echo and rejection, ESPHome reset / four-slot PTY')
