"""Run the PraisonAI graphical case with the original DeckLab board lease."""
from hmac import compare_digest
from http.server import BaseHTTPRequestHandler, HTTPServer
import json
import os
import secrets
import subprocess
import time

from .device_agent import AgentError, LIMIT, ModelServiceError
from .native_binary import installation_root


ENGINE = 'praisonai-rust'
BINARY = 'decklab-visual-runner' + ('.exe' if os.name == 'nt' else '')


def runner_path():
    root = installation_root()
    for path in (root / BINARY, root / 'build/visual-runner-local' / BINARY):
        if path.is_file():
            return path
    return None


class CaseBridge(HTTPServer):
    """Expose only the current case's model and MCP calls over local loopback."""

    timeout = .1

    def __init__(self, turn):
        super().__init__(('127.0.0.1', 0), CaseRequest)
        self.turn = turn
        self.token = secrets.token_urlsafe(32)
        self.expected = []
        self.error = None

    def get_request(self):
        client, address = super().get_request()
        client.settimeout(2)
        return client, address

    def config(self):
        system, user = self.turn.messages
        return {'url': f'http://127.0.0.1:{self.server_port}', 'token': self.token,
                'model': self.turn.model, 'instructions': system['content'], 'prompt': user['content'],
                'max_iterations': self.turn.limit + 1,
                'tools': [entry['function'] for entry in self.turn.definitions]}

    def model(self, request):
        turn = self.turn
        if self.expected or not isinstance(request.get('messages'), list):
            raise AgentError('图形执行器的模型请求与当前步骤不符')
        if turn.verdict or turn.model_calls >= turn.limit:
            return {'choices': [{'message': {'content': '', 'role': 'assistant'}, 'finish_reason': 'stop'}]}
        response, _, calls = turn.request_model(request['messages'])
        for call in calls:
            function = call['function']
            name = function['name']
            if name not in turn.schemas:
                raise AgentError('图形用例执行器只能使用本用例的桌面工具')
            try:
                arguments = json.loads(function['arguments'])
            except ValueError:
                raise ModelServiceError('模型服务返回了无效的工具参数', 'invalid-response') from None
            self.expected.append((name, arguments))
        return response['body']

    def tool(self, request):
        params = request.get('params')
        if (request.get('jsonrpc') != '2.0' or request.get('method') != 'tools/call'
                or not isinstance(params, dict) or not self.expected):
            raise AgentError('图形执行器调用了本用例以外的工具')
        name, arguments = self.expected[0]
        if params.get('name') != name or params.get('arguments') != arguments or self.turn.verdict:
            raise AgentError('图形执行器请求与模型指令不符')
        del self.expected[0]
        result = self.turn.call_tool(name, arguments)
        return {'jsonrpc': '2.0', 'id': request.get('id'), 'result': {'content': [], 'structuredContent': result}}


class CaseRequest(BaseHTTPRequestHandler):
    def log_message(self, format, *args):
        pass

    def do_POST(self):
        bridge = self.server
        provided = self.headers.get('Authorization', '').encode('latin-1')
        if not compare_digest(provided, ('Bearer ' + bridge.token).encode('ascii')):
            self.send_error(403)
            return
        route = {'/chat/completions': bridge.model, '/mcp': bridge.tool}.get(self.path)
        if route is None:
            self.send_error(404)
            return
        try:
            length = int(self.headers.get('Content-Length', '0'))
            if not 0 < length <= LIMIT:
                raise ValueError
            request = json.loads(self.rfile.read(length))
            if not isinstance(request, dict):
                raise ValueError
        except (ValueError, OSError):
            self.send_error(400)
            return
        try:
            if time.monotonic() >= bridge.turn.deadline:
                raise AgentError('图形用例超过本轮执行时间', 504)
            bridge.turn.tools.check_grant()
            body = json.dumps(route(request), ensure_ascii=False).encode()
        except AgentError as error:
            bridge.error = error
            self.send_error(502)
            return
        except Exception as error:
            bridge.error = error
            self.send_error(502)
            return
        self.send_response(200)
        self.send_header('Content-Type', 'application/json')
        self.send_header('Content-Length', str(len(body)))
        self.end_headers()
        self.wfile.write(body)


def run_case(turn):
    binary = runner_path()
    if binary is None:
        raise AgentError('缺少图形用例执行器，请使用完整安装包', 503)
    # The child gets only a per-case loopback token. The model key and board
    # lease remain with the original case thread in DeckLab.
    env = {name: os.environ[name] for name in ('SYSTEMROOT', 'WINDIR') if name in os.environ}
    env['NO_PROXY'] = '127.0.0.1'
    with CaseBridge(turn) as bridge:
        try:
            process = subprocess.Popen([str(binary)], env=env, stdin=subprocess.PIPE,
                                       stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL,
                                       creationflags=getattr(subprocess, 'CREATE_NO_WINDOW', 0))
        except OSError as error:
            raise AgentError('无法启动图形用例执行器，请检查安装包', 503) from error
        with process:
            try:
                try:
                    with process.stdin:
                        process.stdin.write(json.dumps(bridge.config()).encode())
                except BrokenPipeError as error:
                    raise AgentError('图形用例执行器在启动时退出，请检查安装包', 503) from error
                while process.poll() is None and bridge.error is None and time.monotonic() < turn.deadline:
                    bridge.handle_request()
                if bridge.error is not None:
                    raise bridge.error
                if process.poll() is None:
                    raise AgentError('图形用例超过本轮执行时间', 504)
                if process.returncode or bridge.expected:
                    raise AgentError('图形用例执行器提前退出，请核对原任务回执')
                turn._finish('')
                return turn.result
            finally:
                if process.poll() is None:
                    process.kill()
