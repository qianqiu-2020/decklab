"""Exercise native packaged HTTP MCP with simulated devices, or validate the source SDK adapter."""
import argparse
import asyncio
import base64
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import json
import os
from pathlib import Path
import re
import subprocess
import sys
import tempfile
import threading
import time
from urllib.error import HTTPError, URLError
from urllib.parse import parse_qs, urlsplit
from urllib.request import urlopen


ROOT = Path(__file__).resolve().parents[1]
TOKEN = 'decklab-ag-' + 'packagedFixtureOnly' * 2
KEY = 'packaged-unknown-os'
CONNECTION = 'packaged-fixture-connection'


class FixtureAPI(BaseHTTPRequestHandler):
    def log_message(self, *args):
        pass

    def do_GET(self):
        if not self.authorized():
            return
        parsed = urlsplit(self.path)
        query = {key: values[0] for key, values in parse_qs(parsed.query).items()}
        if parsed.path == '/api/devices':
            return self.reply(200, {'devices': [{'key': KEY, 'label': KEY, 'serial': '',
                'connection_id': CONNECTION, 'alive': True}]})
        if parsed.path == '/api/session' and query.get('key') == KEY:
            data = b'packaged unknown OS> '
            return self.reply(200, {'key': KEY, 'sid': 'serial', 'off': len(data), 'alive': True,
                                   'data_b64': base64.b64encode(data).decode()})
        return self.reply(404, {'error': 'fixture has no board/probe endpoint'})

    def do_POST(self):
        if not self.authorized():
            return
        payload = json.loads(self.rfile.read(int(self.headers.get('Content-Length', '0'))))
        if (self.path == '/api/session-send' and payload.get('key') == KEY
                and payload.get('connection_id') == CONNECTION and payload.get('sid') == 'serial'):
            self.server.inputs.append(payload['data'])
            return self.reply(200, {'ok': True, 'key': KEY})
        return self.reply(404, {'error': 'fixture has no board/probe endpoint'})

    def authorized(self):
        if self.server.active and self.headers.get('Authorization') == 'Bearer ' + TOKEN:
            return True
        self.reply(401, {'error': 'fixture grant revoked', 'code': 'unauthorized'})
        return False

    def reply(self, status, payload):
        body = json.dumps(payload).encode()
        self.send_response(status)
        self.send_header('Content-Type', 'application/json')
        self.send_header('Content-Length', str(len(body)))
        self.end_headers()
        self.wfile.write(body)


async def check_tools(endpoint, api):
    from mcp import Client
    from mcp.client.streamable_http import streamable_http_client
    import httpx2

    for mode in ('legacy', 'auto'):
        async with httpx2.AsyncClient(headers={'Authorization': 'Bearer ' + TOKEN}) as http:
            async with Client(streamable_http_client(endpoint, http_client=http), mode=mode) as client:
                tools = await client.list_tools()
                assert {'list_devices', 'read_terminal', 'send_input', 'get_task'}.issubset(
                    {tool.name for tool in tools.tools})
                listed = await client.call_tool('list_devices', {})
                assert not listed.is_error, repr(listed)
                assert listed.structured_content['devices'][0]['key'] == KEY
                read = await client.call_tool('read_terminal', {'device': KEY})
                assert not read.is_error, repr(read)
                assert 'packaged unknown OS>' in read.structured_content['data']
                sent = await client.call_tool('send_input', {'device': KEY, 'data': 'help',
                    'enter': True, 'connection_id': CONNECTION})
                assert not sent.is_error, repr(sent)
                assert sent.structured_content['ok']
    assert api.inputs == ['help\r', 'help\r'], api.inputs


def check_public_control(url):
    """Check the packaged host's same-origin route, without selecting a board."""
    from urllib.request import Request
    from mcp import Client
    from mcp.client.streamable_http import streamable_http_client
    import httpx2

    base = url.rstrip('/')
    token = os.environ.get('DECKLAB_MCP_TEST_OWNER', '')
    owner_headers = {'Authorization': 'Bearer ' + token} if token else {}
    with urlopen(Request(base + '/api/access', headers=owner_headers), timeout=5) as response:
        access = json.load(response)
    assert access['mcp_enabled'], access.get('mcp_error', 'public MCP disabled')
    assert access['mcp_url'] == '/mcp', access['mcp_url']
    request = Request(base + '/api/agent-share', data=b'{"scope":"all"}',
                      headers={**owner_headers, 'Content-Type': 'application/json'})
    with urlopen(request, timeout=5) as response:
        grant = json.load(response)
    endpoint = base + access['mcp_url']
    try:
        async def check():
            async with httpx2.AsyncClient(headers={'Authorization': 'Bearer ' + grant['token']}) as http:
                for mode in ('legacy', 'auto'):
                    async with Client(streamable_http_client(endpoint, http_client=http), mode=mode) as client:
                        tools = await client.list_tools()
                        assert 'read_terminal' in {tool.name for tool in tools.tools}
                        listed = await client.call_tool('list_devices', {})
                        assert not listed.is_error, repr(listed)
                        assert isinstance(listed.structured_content['devices'], list)
        asyncio.run(check())
    finally:
        request = Request(base + '/api/agent-revoke', data=json.dumps({'id': grant['grant']['id']}).encode(),
                          headers={**owner_headers, 'Content-Type': 'application/json'})
        with urlopen(request, timeout=5) as response:
            revoked = json.load(response)
        assert revoked['id'] == grant['grant']['id'], revoked
    try:
        urlopen(Request(endpoint, headers={'Authorization': 'Bearer ' + grant['token']}), timeout=5).close()
    except HTTPError as error:
        assert error.code == 401, error.code
        error.close()
    else:
        raise AssertionError('revoked HTTP grant accepted')
    print('PASS: same-origin /mcp, legacy/current SDK clients, tools, scoped grant and revocation')
    return 0


def check_packaged_terminal(base, expected_worker, system_root):
    with urlopen(base + '/api/session?key=demo-k1&sid=serial&screen=1', timeout=5) as response:
        screen = json.load(response)
    if not screen['terminal_state']['managed'] or not screen['terminal_snapshot']['data']:
        raise AssertionError('Installed Go terminal did not produce a managed screen')
    with urlopen(base + '/healthz', timeout=5) as response:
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
    with tempfile.TemporaryDirectory(prefix='decklab-frozen-smoke-') as folder:
        log = Path(folder) / 'demo.log'
        environment = dict(os.environ, DECKLAB_MCP_ENABLED='1', TMP=folder, TEMP=folder)
        environment.pop('DECKLAB_MCP_PYTHON', None)
        worker = executable.resolve().parent / '_internal/terminal-worker/decklab-terminal-worker.exe'
        check_worker = os.name == 'nt' and worker.is_file()
        if check_worker:
            system_root = Path(os.environ['SystemRoot']).resolve()
            environment.pop('DECKLAB_TERMINAL_GO_WORKER', None)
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
                        return check_public_control(match[1])
                    if process.poll() is not None:
                        break
                    time.sleep(.1)
                raise AssertionError('Frozen demo failed to start: ' + log.read_text(errors='replace'))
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
    mode.add_argument('--executable', type=Path, help='Frozen decklab.exe built by PyInstaller')
    mode.add_argument('--source', action='store_true', help='Validate the harness against the source worker')
    mode.add_argument('--control-url', help='Running isolated host; DECKLAB_MCP_TEST_OWNER supplies its password')
    args = parser.parse_args(argv)
    if args.control_url:
        return check_public_control(args.control_url)
    if args.executable:
        return check_packaged_demo(args.executable)
    command = [sys.executable, str(ROOT / 'decklab_mcp.py')]
    with ThreadingHTTPServer(('127.0.0.1', 0), FixtureAPI) as api, tempfile.TemporaryDirectory() as folder:
        api.active, api.inputs = True, []
        worker = threading.Thread(target=api.serve_forever, daemon=True)
        worker.start()
        ready = Path(folder) / 'mcp-ready.json'
        log = Path(folder) / 'mcp-worker.log'
        # An inherited owner token must never give HTTP callers implicit access.
        environment = dict(os.environ, DECKLAB_TOKEN='fixture-owner-must-not-be-used')
        with log.open('wb') as output, subprocess.Popen(command + [
                '--transport', 'streamable-http', '--url', 'http://127.0.0.1:%d' % api.server_port,
                '--host', '127.0.0.1', '--port', '0', '--ready-file', str(ready)],
                env=environment, stdout=output, stderr=output) as process:
            try:
                deadline = time.monotonic() + 25
                while not ready.is_file():
                    if process.poll() is not None or time.monotonic() >= deadline:
                        output.flush()
                        raise AssertionError('MCP worker startup failed: ' + log.read_text(errors='replace'))
                    time.sleep(.05)
                selected = json.loads(ready.read_text())
                endpoint = 'http://%s:%d/mcp' % (selected['host'], selected['port'])
                while True:
                    try:
                        urlopen(endpoint, timeout=3).close()
                    except HTTPError as error:
                        assert error.code == 401, error.code
                        error.close()
                        break
                    except URLError:
                        if process.poll() is not None or time.monotonic() >= deadline:
                            raise
                        time.sleep(.05)
                    else:
                        raise AssertionError('HTTP worker accepted a missing grant')
                asyncio.run(check_tools(endpoint, api))
                api.active = False
                from urllib.request import Request
                try:
                    urlopen(Request(endpoint, headers={'Authorization': 'Bearer ' + TOKEN}), timeout=3).close()
                except HTTPError as error:
                    assert error.code == 401, error.code
                    error.close()
                else:
                    raise AssertionError('packaged HTTP worker accepted a revoked grant')
            finally:
                process.terminate()
                try:
                    process.wait(timeout=5)
                except subprocess.TimeoutExpired:
                    process.kill()
                    process.wait(timeout=5)
                api.shutdown()
                worker.join(timeout=3)
    print('PASS: packaged MCP SDK, legacy/current HTTP, unknown-OS terminal, grant enforcement; no COM access')
    return 0


if __name__ == '__main__':
    raise SystemExit(main())
