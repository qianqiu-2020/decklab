"""Check the native Windows station's HTTP MCP endpoint and installed demo."""
import argparse
import json
import os
from pathlib import Path
import re
import subprocess
import tempfile
import time
from urllib.parse import urlsplit
from urllib.request import ProxyHandler, build_opener

if __package__:
    from . import installed_mcp_check
else:
    import installed_mcp_check


ROOT = Path(__file__).resolve().parents[1]


def builtin_ports():
    import winreg

    try:
        key = winreg.OpenKey(winreg.HKEY_LOCAL_MACHINE, r'HARDWARE\DEVICEMAP\SERIALCOMM')
    except FileNotFoundError:
        return set()
    with key:
        values = (winreg.EnumValue(key, i) for i in range(winreg.QueryInfoKey(key)[1]))
        return {port for name, port, _ in values
                if re.fullmatch(r'\\Device\\Serial[0-9]+', name, re.I) and re.fullmatch(r'COM[1-9][0-9]*', port)}


def check_public_control(url, *, demo=False):
    if urlsplit(url).hostname not in ('localhost', '127.0.0.1', '::1'):
        raise ValueError('Windows installation checks require a loopback fixture')
    token = None if demo else os.environ.get('DECKLAB_MCP_TEST_OWNER')
    ports = None if demo else builtin_ports()
    for version in ('2025-11-25', installed_mcp_check.DISCOVERY_VERSION):
        installed_mcp_check.check(url, token, demo, protocol_version=version, require_no_sdk=False,
                                  pending_ports=ports)
    return 0


def check_packaged_terminal(base, expected_worker, system_root):
    opener = build_opener(ProxyHandler({}))
    with opener.open(base + '/api/session?key=demo-k1&sid=serial&screen=1', timeout=5) as response:
        screen = json.load(response)
    if not screen['terminal_state']['managed'] or not screen['terminal_snapshot']['data']:
        raise AssertionError('Installed Go terminal did not produce a managed screen')
    with opener.open(base + '/healthz', timeout=5) as response:
        host = int(json.load(response)['pid'])
    powershell = system_root / 'System32/WindowsPowerShell/v1.0/powershell.exe'
    process_source = str(ROOT / 'packaging/windows-process-launch.cs').replace("'", "''")
    command = ("$ErrorActionPreference='Stop'; [Console]::OutputEncoding=[Text.UTF8Encoding]::new($false); "
               f"Add-Type -Path '{process_source}'; "
               'Get-Process -Name decklab-terminal-worker -ErrorAction SilentlyContinue | '
               f'Where-Object {{ ([DeckLab.Setup.ProcessLaunch]::Read($_)).ParentProcessId -eq {host} }} | '
               'Select-Object -ExpandProperty Path')
    found = subprocess.check_output([str(powershell), '-NoProfile', '-NonInteractive', '-Command', command],
                                    encoding='utf-8', timeout=15).splitlines()
    if len(found) != 1 or Path(found[0]).resolve() != expected_worker:
        raise AssertionError('Managed screen was not served by the installed Go terminal worker')
    print('PASS: managed screen uses the installed Go terminal worker with no Node in PATH')


def check_packaged_demo(executable):
    with tempfile.TemporaryDirectory(prefix='decklab-native-smoke-') as folder:
        log = Path(folder) / 'demo.log'
        environment = {key: value for key, value in os.environ.items() if not key.upper().startswith('DECKLAB_')}
        environment.update(DECKLAB_MCP_ENABLED='1', TMP=folder, TEMP=folder, TMPDIR=folder)
        worker = executable.resolve().parent / '_internal/terminal-worker/decklab-terminal-worker.exe'
        check_worker = os.name == 'nt'
        if check_worker:
            system_root = Path(os.environ['SystemRoot']).resolve()
            if not worker.is_file():
                raise ValueError('Missing installed Go terminal worker')
            environment['PATH'] = str(system_root / 'System32')
        with log.open('wb') as output, subprocess.Popen(
            [str(executable.resolve()), 'demo', '--port', '0'], stdout=output, stderr=output,
            env=environment,
        ) as process:
            try:
                deadline = time.monotonic() + 45
                while time.monotonic() < deadline:
                    content = log.read_text(errors='replace')
                    match = re.search(r'DeckLab DEMO: (http://127[.]0[.]0[.]1:[0-9]+)/', content)
                    if match:
                        if check_worker:
                            check_packaged_terminal(match[1], worker, system_root)
                        return check_public_control(match[1], demo=True)
                    if process.poll() is not None:
                        break
                    time.sleep(.1)
                raise AssertionError('Installed Windows demo failed to start')
            finally:
                if process.poll() is None:
                    if os.name == 'nt':
                        stopped = subprocess.run(['taskkill.exe', '/pid', str(process.pid), '/t', '/f'],
                                                 stdout=subprocess.DEVNULL, check=False)
                        if stopped.returncode and process.poll() is None:
                            process.terminate()
                    else:
                        process.terminate()
                    process.wait(timeout=10)


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    mode = parser.add_mutually_exclusive_group(required=True)
    mode.add_argument('--executable', type=Path, help='Installed native decklab.exe')
    mode.add_argument('--control-url', help='Running isolated host; DECKLAB_MCP_TEST_OWNER supplies its password')
    args = parser.parse_args(argv)
    if args.control_url:
        return check_public_control(args.control_url)
    return check_packaged_demo(args.executable)


if __name__ == '__main__':
    raise SystemExit(main())
