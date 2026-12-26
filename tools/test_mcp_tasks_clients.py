"""Exercise real MCP clients against one isolated Go demo. No account required.

On Linux, build the native demo, then run the clients and deterministic model
endpoints in a new loopback-only network namespace. The recorder forwards the
clients' JSON-RPC bodies unchanged. No credentials or conversations are logged.
See docs/development/mcp-task-clients.md.
"""
import argparse
import concurrent.futures
from contextlib import contextmanager
import hashlib
import http.client
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import json
import os
from pathlib import Path
import re
import shutil
import signal
import socket
import subprocess
import sys
import tempfile
import threading
import time

ROOT = Path(__file__).resolve().parents[1]
VERSION = '2026-07-28'
EXTENSION = 'io.modelcontextprotocol/tasks'
PROMPT = 'Observe the simulated terminal and list its board.'
TOOLS = ['mcp__decklab__read_terminal', 'mcp__decklab__list_devices']


def require(ok, message):
    if not ok:
        raise AssertionError(message)


def request(port, path, data=None, headers=None):
    client = http.client.HTTPConnection('127.0.0.1', port, timeout=12)
    try:
        client.request('POST' if data else 'GET', path, data, headers or {})
        response = client.getresponse()
        return response.status, response.getheader('Content-Type'), response.read()
    finally:
        client.close()


def api(port, path, payload=None, headers=None):
    body = json.dumps(payload).encode() if payload else None
    status, _, data = request(port, path, body, {'Content-Type': 'application/json', **(headers or {})})
    require(status == 200, f'{path} returned {status}')
    return json.loads(data)


def after_exit(port, token, task_id, timeout):
    # Once the original client has exited, check the actual station outcome
    # using the same grant over a new connection.
    meta = {'io.modelcontextprotocol/protocolVersion': VERSION,
            'io.modelcontextprotocol/clientInfo': {'name': 'check', 'version': '1'},
            'io.modelcontextprotocol/clientCapabilities': {'extensions': {EXTENSION: {}}}}
    headers = {'Authorization': 'Bearer ' + token, 'MCP-Method': 'tasks/get', 'MCP-Name': task_id,
               'Accept': 'application/json, text/event-stream', 'MCP-Protocol-Version': VERSION}
    deadline = time.monotonic() + timeout
    i = 0
    while time.monotonic() < deadline:
        i += 1
        result = api(port, '/mcp', {'jsonrpc': '2.0', 'id': i, 'method': 'tasks/get',
                                    'params': {'taskId': task_id, '_meta': meta}}, headers)['result']
        require(result.get('taskId') == task_id and result.get('resultType') == 'complete',
                'invalid tasks/get after client exit')
        if result['status'] != 'working':
            return result
        time.sleep(result.get('pollIntervalMs', 1000) / 1000)
    raise AssertionError('worker still active after client exit')


def responses(call, arguments):
    """Responses API fixture: emit both MCP calls in the same model response."""
    items = [dict(type='function_call', id='fc_' + name, call_id='call_' + name,
                  namespace='mcp__decklab', name=name, arguments=json.dumps(args))
             for name, args in arguments.items()]
    if not items:
        items = [dict(type='message', id=f'msg_{call}', role='assistant', status='completed',
                      content=[{'type': 'output_text', 'text': 'Done', 'annotations': []}])]
    response = dict(id=f'resp_{call}', type='response', status='in_progress', output=[])
    yield dict(type='response.created', response=response)
    for index, item in enumerate(items):
        for event in ('added', 'done'):
            yield dict(type='response.output_item.' + event, output_index=index, item=item)
    yield dict(type='response.completed', response=dict(response, status='completed', output=items))


def messages(call, model, arguments):
    """Messages API fixture. TaskStop takes Claude's local background ID."""
    message = dict(id=f'msg_{call}', type='message', role='assistant', model=model,
                   content=[], stop_reason=None, stop_sequence=None, usage=dict(input_tokens=2, output_tokens=1))
    yield dict(type='message_start', message=message)
    for index, (name, args) in enumerate(arguments.items() or [('text', {})]):
        if name == 'text':
            block = dict(type='text', text='')
            delta = dict(type='text_delta', text='Done')
        else:
            tool = name if name == 'TaskStop' else 'mcp__decklab__' + name
            block = dict(type='tool_use', id='toolu_' + name, name=tool, input={})
            delta = dict(type='input_json_delta', partial_json=json.dumps(args))
        yield dict(type='content_block_start', index=index, content_block=block)
        yield dict(type='content_block_delta', index=index, delta=delta)
        yield dict(type='content_block_stop', index=index)
    reason = 'tool_use' if arguments else 'end_turn'
    yield dict(type='message_delta', delta=dict(stop_reason=reason, stop_sequence=None), usage=dict(output_tokens=8))
    yield dict(type='message_stop')


class Handler(BaseHTTPRequestHandler):
    def log_message(self, *args):
        pass

    def do_POST(self):
        data = self.rfile.read(int(self.headers['Content-Length']))
        body = json.loads(data)
        if self.path == '/mcp':
            if self.server.scenario == 'complete' and body.get('params', {}).get('name') == 'list_devices':
                # Both calls may arrive together. Forward the fast one only
                # once the first poll has confirmed an active station task.
                self.server.polling.wait(1.5)
            headers = {k: v for k, v in self.headers.items()
                       if k.lower() not in ('host', 'content-length', 'connection', 'accept-encoding')}
            status, mime, raw = request(self.server.port, '/mcp', data, headers)
            reply = json.loads(raw) if raw else {}
            self.server.record(body, reply.get('result', {}), self.headers)
        elif self.path.split('?')[0] in ('/v1/responses', '/v1/messages'):
            events = self.server.model(body)
            raw = ''.join('event: ' + event['type'] + '\ndata: ' + json.dumps(event) + '\n\n'
                          for event in events).encode()
            status, mime = 200, 'text/event-stream'
        else:
            self.send_error(404)
            return
        self.send_response(status)
        self.send_header('Content-Length', str(len(raw)))
        if mime:
            self.send_header('Content-Type', mime)
        self.end_headers()
        try:
            self.wfile.write(raw)
        except (BrokenPipeError, ConnectionResetError):
            # An interrupted client can exit before reading its cancellation ack.
            pass


class Probe(ThreadingHTTPServer):
    """One client and grant per probe. All probes forward to one station."""
    def __init__(self, port, client, scenario, terminal):
        super().__init__(('127.0.0.1', 0), Handler)
        self.port, self.client, self.scenario, self.terminal = port, client, scenario, terminal
        self.url = f'http://127.0.0.1:{self.server_port}'
        self.events = []
        self.calls = 0
        self.received = threading.Event()
        self.polling = threading.Event()
        self.cancelled = threading.Event()
        self.progress = set()

    def model(self, body):
        self.calls += 1
        content = str(body.get('input', body.get('messages')))
        if '"start_off"' in content and re.search(r'"off"\s*:\s*' + str(self.terminal['offset']) + r'\b', content):
            self.received.set()
        arguments = {}
        if self.calls == 1:
            arguments = {'read_terminal': self.terminal, 'list_devices': {}}
        elif self.client != 'codex' and self.scenario == 'cancel' and self.calls == 2:
            match = re.search(r'TaskStop with task_id "([^"]+)"', content)
            if match:
                self.polling.wait(2)
                arguments = {'TaskStop': {'task_id': match[1]}}
        if self.client == 'codex':
            return responses(self.calls, arguments)
        return messages(self.calls, body['model'], arguments)

    def record(self, body, result, headers):
        params = body.get('params', {})
        caps = params.get('_meta', {}).get('io.modelcontextprotocol/clientCapabilities', {})
        method = body['method']
        if method not in ('initialize', 'server/discover', 'tools/call') and not method.startswith('tasks/'):
            return
        name = params['name'] if method == 'tools/call' else method
        version = headers.get('MCP-Protocol-Version')
        self.events.append(dict(name=name, version=version, supports=EXTENSION in caps.get('extensions', {}),
                                at=time.monotonic(), result=result, task_id=params.get('taskId'),
                                header_name=headers.get('MCP-Name')))
        if method == 'tasks/get':
            self.polling.set()
        elif method == 'tasks/cancel':
            self.cancelled.set()

    def read_client(self, stream):
        for line in stream:
            try:
                obj = json.loads(line)
            except ValueError:
                continue
            if obj.get('type') == 'item.updated' and obj['item'].get('tool') == 'read_terminal':
                self.progress.add(obj['item'].get('progress'))
            if obj.get('subtype') == 'task_progress' and obj.get('tool_use_id') == 'toolu_read_terminal':
                self.progress.add(obj.get('summary'))

    def check(self, token):
        def one(name):
            found = [e for e in self.events if e['name'] == name]
            require(len(found) == 1, f'expected one {name}, got {len(found)}')
            return found[0]

        call, listing = one('read_terminal'), one('list_devices')
        require(listing['result']['structuredContent']['devices'][0]['key'] == 'demo-k1', 'wrong board')
        result = call['result']
        polls = [e for e in self.events if e['name'] == 'tasks/get']
        if self.scenario != 'legacy':
            require(EXTENSION in one('server/discover')['result']['capabilities'].get('extensions', {}),
                    'missing Tasks capability')
        if self.scenario == 'legacy':
            negotiated = one('initialize')['result']['protocolVersion']
            require(negotiated in ('2025-06-18', '2025-11-25') and call['version'] == negotiated,
                    'legacy protocol negotiation failed')
            require(not call['supports'] and not polls and 'taskId' not in result,
                    'legacy client received a task')
        elif self.scenario in ('compat', 'one-shot'):
            require(call['version'] == VERSION and not call['supports'] and not polls
                    and result.get('resultType') == 'complete' and 'taskId' not in result,
                    'expected ordinary tool result on a 2026 request without Tasks')
        else:
            require(call['version'] == VERSION and call['supports'] and result.get('resultType') == 'task',
                    'expected per-request negotiation and CreateTaskResult')
            require(polls and polls[0]['result'].get('status') == 'working', 'no working task on first poll')
            require(all(e['task_id'] == e['header_name'] == result['taskId'] and e['version'] == VERSION
                        and e['supports']
                        and e['result'].get('resultType') == 'complete'
                        for e in self.events if e['name'].startswith('tasks/')), 'invalid task exchange')
            if self.scenario == 'cancel':
                one('tasks/cancel')
                check = after_exit(self.port, token, result['taskId'], 2.5)
                require(check['status'] == 'cancelled', 'cancellation did not stop the worker')
                return f'cancelled after {len(polls)} tasks/get'
            if self.scenario == 'disconnect':
                require(not self.cancelled.is_set(), 'unexpected tasks/cancel')
                check = after_exit(self.port, token, result['taskId'], 8)
                require(check['status'] == 'completed' and not check['result'].get('isError')
                        and check['result']['structuredContent']['off'] == self.terminal['offset'],
                        'lost task after abrupt client exit')
                return 'receipt retrieved after client exit'
            require(polls[0]['at'] < listing['at'] < polls[-1]['at'], 'no device listing during active task')
            require(polls[-1]['at'] - call['at'] >= 4, 'terminal wait ended too early')
            messages = {e['result'].get('statusMessage') for e in [call, *polls] if e['result'].get('status') == 'working'}
            require((messages & self.progress) - {None, ''}, 'no server progress on the client')
            require(polls[-1]['result'].get('status') == 'completed', 'missing completed status')
            result = polls[-1]['result']['result']
        require(not result.get('isError') and result['structuredContent']['off'] == self.terminal['offset']
                and self.received.is_set(), 'terminal result did not reach the client and model')
        return f'{call["version"]}, {len(polls)} polls, {len(self.progress)} progress messages, receipt delivered'


@contextmanager
def process(args, directory, env):
    with subprocess.Popen(args, cwd=directory, env=env, stdin=subprocess.PIPE, stdout=subprocess.PIPE,
                          stderr=subprocess.DEVNULL, text=True, start_new_session=True) as child:
        try:
            yield child
        finally:
            if child.poll() is None:
                os.killpg(child.pid, signal.SIGTERM)
                try:
                    child.wait(5)
                except subprocess.TimeoutExpired:
                    os.killpg(child.pid, signal.SIGKILL)
                    child.wait()


def command(probe, path, home, token, env):
    env['DECKLAB_AGENT_TOKEN'] = token
    if probe.client == 'codex':
        config = home / '.codex'
        config.mkdir()
        env.update(CODEX_HOME=str(config), CODEX_API_KEY='fixture')
        modern = probe.scenario != 'legacy'
        (config / 'config.toml').write_text(f"""
model = "gpt-5.4"
model_provider = "fixture"
approval_policy = "never"
[features]
mcp_2026_07_28 = {str(modern).lower()}
[model_providers.fixture]
name = "fixture"
base_url = "{probe.url}/v1"
wire_api = "responses"
env_key = "CODEX_API_KEY"
[mcp_servers.decklab]
url = "{probe.url}/mcp"
bearer_token_env_var = "DECKLAB_AGENT_TOKEN"
enabled_tools = ["read_terminal", "list_devices"]
{"tool_timeout_sec = 2" if modern else ""}
""")
        return [path, 'exec', '--skip-git-repo-check', '--ephemeral', '--sandbox', 'read-only',
                '--json', '--web-search', 'disabled', PROMPT]
    env.update(CLAUDE_CONFIG_DIR=str(home / '.claude'), ANTHROPIC_API_KEY='fixture',
               ANTHROPIC_BASE_URL=probe.url, CLAUDE_AUTO_BACKGROUND_TASKS='1',
               CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC='1', DISABLE_AUTOUPDATER='1',
               DISABLE_TELEMETRY='1', ENABLE_TOOL_SEARCH='0')
    config = {'mcpServers': {'decklab': {
        'type': 'http', 'url': probe.url + '/mcp',
        'headers': {'Authorization': 'Bearer ${DECKLAB_AGENT_TOKEN}'},
    }}}
    (home / 'mcp.json').write_text(json.dumps(config))
    if probe.client == 'sdk':
        return ['node', ROOT / 'tools/mcp_tasks_client_sdk.mjs', path.as_uri(), PROMPT]
    args = [path, '--strict-mcp-config', '--mcp-config', 'mcp.json', '--model', 'claude-sonnet-4-6',
            '--tools', 'TaskStop', '--allowedTools', ','.join(['TaskStop', *TOOLS]), '--permission-mode', 'dontAsk',
            '--setting-sources', '', '--print', '--verbose', '--output-format', 'stream-json']
    return args + ([PROMPT] if probe.scenario == 'one-shot' else ['--input-format', 'stream-json'])


def exercise(port, terminal, client, path, scenario):
    grant = api(port, '/api/agent-share', {'scope': 'device', 'serial': 'DEMO-001'})
    try:
        with tempfile.TemporaryDirectory() as folder, Probe(port, client, scenario, terminal) as probe:
            home = Path(folder)
            scratch = home / 'tmp'
            scratch.mkdir()
            env = dict(HOME=folder, TMPDIR=str(scratch), PATH=os.environ['PATH'], LANG='C.UTF-8')
            args = command(probe, path, home, grant['token'], env)
            serving = threading.Thread(target=probe.serve_forever, daemon=True)
            serving.start()
            try:
                with process(args, home, env) as child:
                    reader = threading.Thread(target=probe.read_client, args=(child.stdout,), daemon=True)
                    reader.start()
                    if client == 'claude' and scenario != 'one-shot':
                        child.stdin.write(json.dumps(dict(type='user', message=dict(role='user', content=PROMPT))) + '\n')
                        child.stdin.flush()
                        event = probe.cancelled if scenario == 'cancel' else probe.received
                        require(event.wait(15), 'no result or cancellation before closing Claude input')
                    child.stdin.close()
                    interrupted = client == 'codex' and scenario in ('cancel', 'disconnect')
                    if interrupted:
                        require(probe.polling.wait(10), 'no poll before interrupt')
                        # Only this disposable client group, never the demo.
                        os.killpg(child.pid, signal.SIGINT if scenario == 'cancel' else signal.SIGKILL)
                    require(child.wait(35) == 0 or interrupted, 'client failed')
                    reader.join(2)
                    return probe.check(grant['token'])
            finally:
                probe.shutdown()
                serving.join()
    finally:
        api(port, '/api/agent-revoke', {'id': grant['grant']['id']})


def isolated(root, clients):
    require([name for _, name in socket.if_nameindex()] == ['lo'], 'expected isolated loopback')
    for name, path in clients.items():
        if name == 'sdk':
            version = json.loads((path.parent / 'package.json').read_text())['version']
        else:
            version = subprocess.check_output([path, '--version'], text=True, timeout=15).strip()
        print(name, version, flush=True)
    with process([root / 'decklab-mcp-gateway', 'demo', '--port', '0'], root, os.environ) as demo:
        ready = re.match(r'DeckLab DEMO: http://127\.0\.0\.1:(\d+)/', demo.stdout.readline())
        require(ready, 'demo did not start')
        port = int(ready[1])
        board = next(d for d in api(port, '/api/devices')['devices'] if d['key'] == 'demo-k1')
        link = board['connection_id']
        off = api(port, '/api/session?key=demo-k1&sid=serial&off=0&connection_id=' + link)['off']
        terminal = dict(device=board['key'], connection_id=link, offset=off, limit=2048, wait_seconds=5)
        # One workstation, several real clients and independent grants.
        modern = [(name, path) for name, path in clients.items() if name != 'claude_compat']
        first = [(name, path, 'complete') for name, path in modern]
        second = [(name, path, 'cancel') for name, path in modern]
        if 'codex' in clients:
            first.append(('codex', clients['codex'], 'legacy'))
            second.append(('codex', clients['codex'], 'disconnect'))
        if 'claude_compat' in clients:
            first.append(('claude', clients['claude_compat'], 'compat'))
        if 'claude' in clients:
            second.append(('claude', clients['claude'], 'one-shot'))
        with concurrent.futures.ThreadPoolExecutor(max_workers=5) as pool:
            for batch in (first, second):
                runs = {(name, scenario): pool.submit(exercise, port, terminal, name, path, scenario)
                        for name, path, scenario in batch}
                for (name, scenario), run in runs.items():
                    print(name, scenario, run.result(), flush=True)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--codex', type=Path, help='Codex CLI executable')
    parser.add_argument('--claude', type=Path, help='Claude Code executable')
    parser.add_argument('--claude-compat', type=Path, help='Claude Code build expected to omit Tasks offline')
    parser.add_argument('--sdk', type=Path, help='Claude Agent SDK package sdk.mjs')
    parser.add_argument('--isolated', type=Path, help=argparse.SUPPRESS)
    args = parser.parse_args()
    clients = {name: path.resolve() for name in ('codex', 'claude', 'claude_compat', 'sdk')
               if (path := getattr(args, name))}
    if not clients or not all(path.is_file() for path in clients.values()):
        parser.error('provide at least one installed client path')
    if args.isolated:
        return isolated(args.isolated, clients)
    sys.path.insert(0, str(ROOT))
    from tools.dev_go import build_gateway
    with tempfile.TemporaryDirectory(prefix='decklab-task-clients-') as folder:
        root = Path(folder)
        binary = build_gateway(root)
        digest = hashlib.sha256()
        with binary.open('rb') as source:
            while chunk := source.read(1024 * 1024):
                digest.update(chunk)
        print('Demo SHA-256', digest.hexdigest(), flush=True)
        shutil.copy2(ROOT / 'index.html', root)
        shutil.copy2(ROOT / 'native/mcp-gateway/mcp-catalog.json', root)
        scratch = root / 'tmp'
        scratch.mkdir()
        paths = ['/usr/bin', '/bin', '/usr/sbin']
        if node := shutil.which('node'):
            paths.insert(0, str(Path(node).parent))
        # A separate PID namespace also tears down CLI helpers that detach
        # from their process group when a client is interrupted.
        command = ['unshare', '--map-current-user', '--keep-caps', '--net', '--pid', '--fork',
                   '--kill-child', 'bash', '-ec',
                   'ip link set lo up; exec "$@"', '_', sys.executable, '-I', __file__, '--isolated', folder]
        for name, path in clients.items():
            command.extend(['--' + name.replace('_', '-'), str(path)])
        subprocess.run(command, check=True, cwd=root,
                       env=dict(HOME=folder, TMPDIR=str(scratch), LANG='C.UTF-8', PATH=os.pathsep.join(paths)))


if __name__ == '__main__':
    main()
