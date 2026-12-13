"""Exercise the installed PraisonAI Rust runner with only a loopback model and MCP.

The Go station tests own input policy, observation, replay and screenshot storage.
This check verifies the executable actually extracted from each installer.
"""
from http.server import BaseHTTPRequestHandler, HTTPServer
import json
import os
from pathlib import Path
import secrets
import subprocess
import tempfile
import threading
import unittest


class RunnerPeer(BaseHTTPRequestHandler):
    timeout = 5

    def log_message(self, *args):
        pass

    def do_POST(self):
        server = self.server
        size = int(self.headers.get('Content-Length', 0))
        if self.headers.get('Authorization') != 'Bearer ' + server.token or not 0 < size <= 1 << 20:
            server.errors.append('missing authentication or invalid request size')
            self.send_error(403)
            return
        request = json.loads(self.rfile.read(size))
        if self.path == '/chat/completions':
            reply = self.completion(request)
        elif self.path == '/mcp':
            reply = self.tool(request)
        else:
            reply = None
        if reply is None:
            server.errors.append('unexpected request or tool sequence')
            self.send_error(400)
            return
        data = json.dumps(reply).encode()
        self.send_response(200)
        self.send_header('Content-Type', 'application/json')
        self.send_header('Content-Length', str(len(data)))
        self.end_headers()
        self.wfile.write(data)

    def completion(self, request):
        server = self.server
        index = server.rounds
        if index != len(server.calls) or not request.get('messages') or index > len(server.steps):
            return None
        names = {item['function']['name'] for item in request.get('tools', [])}
        if names != {step[0] for step in server.steps}:
            return None
        server.rounds += 1
        message = {'role': 'assistant', 'content': 'Finished'}
        if index < len(server.steps):
            name, args, _ = server.steps[index]
            message['content'] = ''
            message['tool_calls'] = [{'id': f'call-{index}', 'type': 'function',
                                      'function': {'name': name, 'arguments': json.dumps(args)}}]
        return {'id': f'fixture-{index}', 'object': 'chat.completion', 'created': 1, 'model': request['model'],
                'choices': [{'index': 0, 'message': message,
                             'finish_reason': 'tool_calls' if 'tool_calls' in message else 'stop'}]}

    def tool(self, request):
        server = self.server
        index = len(server.calls)
        if (index >= len(server.steps) or server.rounds != index + 1
                or request.get('jsonrpc') != '2.0' or request.get('method') != 'tools/call'):
            return None
        name, args, result = server.steps[index]
        if request.get('params') != {'name': name, 'arguments': args}:
            return None
        server.calls.append(name)
        return {'jsonrpc': '2.0', 'id': request['id'], 'result': {'content': [], 'structuredContent': result}}


@unittest.skipUnless(os.environ.get('DECKLAB_TEST_VISUAL_RUNNER'), 'requires a packaged visual runner')
class LightweightAgentTests(unittest.TestCase):
    def invoke(self, config):
        executable = Path(os.environ['DECKLAB_TEST_VISUAL_RUNNER']).resolve(strict=True)
        with tempfile.TemporaryDirectory() as folder:
            env = {'NO_PROXY': '127.0.0.1', 'HOME': folder, 'TMPDIR': folder, 'TMP': folder, 'TEMP': folder}
            for key in ('SYSTEMROOT', 'WINDIR'):
                if key in os.environ:
                    env[key] = os.environ[key]
            return subprocess.run([str(executable)], cwd=folder, env=env, timeout=25,
                                  input=json.dumps(config).encode(), stdout=subprocess.DEVNULL,
                                  stderr=subprocess.DEVNULL).returncode

    def test_installed_runner_dispatches_only_the_requested_desktop_steps(self):
        with HTTPServer(('127.0.0.1', 0), RunnerPeer) as peer:
            peer.token = secrets.token_hex(32)
            peer.steps = [
                ('capture_desktop', {'reason': 'inspect'}, {'frame': {'id': 'screen-1'}}),
                ('click_desktop', {'frame_id': 'screen-1', 'x': 12, 'y': 32, 'reason': 'select menu'},
                 {'outcome': 'acknowledged', 'frame': {'id': 'screen-2'}}),
                ('report_test_result', {'verdict': 'PASS', 'reason': 'Menu appeared'}, {'accepted': True}),
            ]
            peer.rounds, peer.errors, peer.calls = 0, [], []
            tools = []
            for name, args, _ in peer.steps:
                properties = {key: {'type': 'integer' if isinstance(value, int) else 'string'}
                              for key, value in args.items()}
                tools.append({'name': name, 'description': name,
                              'parameters': {'type': 'object', 'properties': properties, 'required': list(args)}})
            thread = threading.Thread(target=peer.serve_forever, kwargs={'poll_interval': .05}, daemon=True)
            thread.start()
            try:
                status = self.invoke({'url': f'http://127.0.0.1:{peer.server_port}', 'token': peer.token,
                                      'model': 'fixture-model', 'instructions': 'Inspect the simulated desktop.',
                                      'prompt': 'Open the menu.', 'max_iterations': 6, 'tools': tools})
            finally:
                peer.shutdown()
                thread.join(timeout=5)
            self.assertFalse(thread.is_alive())
            self.assertEqual(peer.errors, [])
            self.assertEqual(status, 0)
            self.assertEqual(peer.calls, [name for name, _, _ in peer.steps])
            self.assertEqual(peer.rounds, len(peer.steps) + 1)

    def test_incomplete_runner_configuration_is_rejected(self):
        self.assertNotEqual(self.invoke({'prompt': 'Missing model and bridge settings'}), 0)
