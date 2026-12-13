#!/usr/bin/env python3
"""Real separate Web/backend processes and TLS, using explicitly simulated boards.

Runs on Windows/Ubuntu; optional --exe exercises the native package entrypoint.
No serial discovery, USB opening, reset, SSH or board storage writes occur.
"""
import argparse
import base64
import json
import os
from pathlib import Path
import socket
import subprocess
import sys
import tempfile
import time
from urllib.error import URLError
from urllib.request import Request, urlopen

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT))
from tools.frontend_assets import prepare_frontend


def port():
    with socket.socket() as stream:
        stream.bind(('127.0.0.1', 0))
        return stream.getsockname()[1]


def request(address, route, payload=None):
    raw = json.dumps(payload).encode() if payload is not None else None
    req = Request(address + route, data=raw, headers={'Authorization': 'Bearer split-web-owner',
        'Content-Type': 'application/json'})
    with urlopen(req, timeout=3) as incoming:
        return json.load(incoming)


def ready(address, route, process, log):
    for _ in range(150):
        if process.poll() is not None:
            raise RuntimeError('node exited: ' + log.read_text(errors='replace')[-4096:])
        try:
            return request(address, route)
        except (OSError, ValueError, URLError):
            time.sleep(.1)
    raise RuntimeError('node not ready: ' + log.read_text(errors='replace')[-4096:])


def stop(process):
    if process is None or process.poll() is not None:
        return
    process.terminate()
    try:
        process.wait(8)
    except subprocess.TimeoutExpired:
        process.kill()
        process.wait(5)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--exe', type=Path)
    args = parser.parse_args()
    if args.exe is None:
        prepare_frontend()
    backend = control = None
    with tempfile.TemporaryDirectory(prefix='decklab-split-') as directory:
        base = Path(directory)
        hardware, web = base / 'backend', base / 'web'
        hardware.mkdir()
        web.mkdir()
        backend_port, web_port = port(), port()
        address = 'http://127.0.0.1:%d' % web_port
        common = {key: value for key, value in os.environ.items() if not key.upper().startswith(('DECKLAB_', 'SERIALD_'))}
        static = ROOT
        native_linux = bool(args.exe and sys.platform.startswith('linux'))
        native = native_linux
        if args.exe:
            static = args.exe.resolve().parent
            if not native_linux:
                descriptor = static / 'installation.json'
                native = descriptor.is_file() and json.loads(descriptor.read_text(encoding='utf-8-sig')).get('web_runtime') == 'go-v1'
                static /= '_internal'
        common['NO_PROXY'] = '127.0.0.1'
        common.update(DECKLAB_STATIC=str(static), DECKLAB_MCP_ENABLED='0', DECKLAB_AUTH_TOKEN='split-web-owner',
                      DECKLAB_BACKEND_TOKEN='split-backend-' + 'x' * 48)
        cert = ROOT / 'tests/fixtures/backend-tls/certificate.pem'
        key = ROOT / 'tests/fixtures/backend-tls/public-test-key.pem'
        backend_environment = dict(common, DECKLAB_BASE=str(hardware), DECKLAB_BACKEND_BIND='127.0.0.1',
            DECKLAB_BACKEND_PORT=str(backend_port), DECKLAB_BACKEND_CERT=str(cert), DECKLAB_BACKEND_KEY=str(key))
        # Native backends keep the simulated registry in a fresh disposable
        # directory, never in the installation's configured station database.
        backend_environment.update(TMPDIR=str(hardware), TMP=str(hardware), TEMP=str(hardware))
        web_environment = dict(common, DECKLAB_BASE=str(web), DECKLAB_BACKEND_URL='https://127.0.0.1:%d' % backend_port,
            DECKLAB_BACKEND_CA=str(cert), DECKLAB_PORT=str(web_port), DECKLAB_BIND='127.0.0.1')
        def command(role):
            if args.exe:
                return [str(args.exe.resolve()), 'station-' + role if native_linux else role]
            return [sys.executable, '-m', 'decklab_core.' + ('backend_server' if role == 'backend' else 'control_server')]
        backend_log, web_log = base / 'backend.log', base / 'web.log'
        with backend_log.open('wb') as backend_output, web_log.open('wb') as web_output:
            try:
                backend = subprocess.Popen(command('backend') + ['--demo'], cwd=ROOT, env=backend_environment,
                    stdout=backend_output, stderr=subprocess.STDOUT)
                def start_web():
                    flags = ['--require-backend'] if native_linux else ['--no-browser', '--require-backend']
                    return subprocess.Popen(command('web') + flags, cwd=ROOT,
                        env=web_environment, stdout=web_output, stderr=subprocess.STDOUT)
                control = start_web()
                devices = ready(address, '/api/devices', control, web_log)['devices']
                if len(devices) != 3:
                    raise AssertionError('demo backend boards unavailable')
                board = next(row for row in devices if row.get('serial') == 'DEMO-001')
                registries = list(hardware.rglob('registry.sqlite3'))
                if len(registries) != 1 or not registries[0].is_file():
                    raise AssertionError('missing or duplicate backend registry')
                if native:
                    if not registries[0].parent.name.startswith('decklab-backend-demo-'):
                        raise AssertionError('simulated backend opened the station registry')
                elif registries[0] != hardware / 'registry.sqlite3':
                    raise AssertionError('missing legacy backend registry')
                if any(web.rglob('registry.sqlite3')) or any(web.rglob('.collector-owner.lock')):
                    raise AssertionError('hardware ownership leaked into Web node')
                scope = {'key': board['key'], 'serial': board['serial']}
                request(address, '/api/session-send', dict(scope, sid='serial', data='echo split-node-proof\r'))
                for _ in range(50):
                    output = request(address, '/api/session?key=' + board['key'] + '&sid=serial&off=0')
                    data = output.get('data')
                    if data is None:
                        data = base64.b64decode(output['data_b64'], validate=True).decode()
                    if 'split-node-proof' in data:
                        break
                    time.sleep(.05)
                else:
                    raise AssertionError('terminal write did not reach backend')
                snapshot = request(address, '/api/settings?target=backend')
                if native:
                    env = snapshot['configuration']['environment']
                    if (Path(env['BASE']).resolve() != registries[0].parent.resolve()
                            or env.get('BACKEND_TOKEN') or env.get('BACKEND_KEY')
                            or snapshot['restart_available']):
                        raise AssertionError('simulated settings did not use the isolated registry')
                if snapshot['node_role'] != 'backend':
                    raise AssertionError('wrong settings node')
                web_snapshot = request(address, '/api/settings')
                if web_snapshot['node_role'] != 'web':
                    raise AssertionError('wrong Web settings node')
                before = backend.pid
                stop(control)
                if backend.poll() is not None:
                    raise AssertionError('Web stop terminated hardware backend')
                control = start_web()
                restored = ready(address, '/api/devices', control, web_log)['devices']
                after = next(row for row in restored if row.get('serial') == board['serial'])
                if after['connection_id'] != board['connection_id'] or backend.pid != before:
                    raise AssertionError('Web restart replaced backend connection')
                print('PASS: separate processes, authenticated TLS, backend-only registry, terminal I/O, node settings, Web restart preserves backend connection')
            finally:
                stop(control)
                stop(backend)


if __name__ == '__main__':
    main()
