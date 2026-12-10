from concurrent.futures import ThreadPoolExecutor
from contextlib import contextmanager
import json
import os
from pathlib import Path
import subprocess
import sys
from tempfile import TemporaryDirectory
import threading
import time
import unittest
from unittest.mock import Mock, patch
from urllib.error import HTTPError
from urllib.request import Request, urlopen

from decklab_core.agent_grants import AgentGrantStore
from decklab_core.control_server import AgentExecutionHandler, ControlHandler
from decklab_core.device_agent_chats import chat_store


ROOT = Path(__file__).resolve().parents[1]
OWNER = 'fixture-owner-token'
BOARD = {'key': 'fixture', 'serial': 'BOARD-FIXTURE', 'connection_id': 'fixture-connection', 'alive': True}


def api(url, route, body=None, token=OWNER, **headers):
    headers = {'Authorization': 'Bearer ' + token, 'Content-Type': 'application/json', **headers}
    request = Request(url + '/api/' + route, headers=headers,
                      data=None if body is None else json.dumps(body).encode())
    with urlopen(request, timeout=10) as reply:
        return reply.status, json.load(reply)


def member_api(url, route, member, body=None, **headers):
    """The same routes as a named invitation: a member cookie and no bearer token."""
    headers = {'Cookie': 'decklab_share=' + member, 'Content-Type': 'application/json', **headers}
    request = Request(url + '/api/' + route, headers=headers,
                      data=None if body is None else json.dumps(body).encode())
    try:
        with urlopen(request, timeout=10) as reply:
            return reply.status, json.load(reply)
    except HTTPError as failure:
        with failure:
            return failure.code, json.load(failure)


@contextmanager
def web(root, socket_path):
    env = dict(os.environ, DECKLAB_BASE=str(root), DECKLAB_STATIC=str(ROOT),
               DECKLAB_SOCKET=str(root / 'collector.sock'), DECKLAB_AUTH_TOKEN=OWNER,
               DECKLAB_MCP_ENABLED='0', DECKLAB_BACKEND_URL='')
    with subprocess.Popen([sys.executable, '-m', 'decklab_core.control_server', '0', '127.0.0.1',
                           '--agent-socket', str(socket_path)], cwd=ROOT, env=env,
                          stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True) as process:
        try:
            from select import select
            if not select([process.stdout], [], [], 7)[0]:
                raise RuntimeError('Web startup timed out')
            line = process.stdout.readline()
            prefix = 'decklab control on '
            if not line.startswith(prefix):
                raise RuntimeError('Web process exited: ' + process.stderr.read())
            yield line.removeprefix(prefix).strip().rstrip('/')
        finally:
            if process.poll() is None:
                process.terminate()
                try:
                    process.wait(5)
                except subprocess.TimeoutExpired:
                    process.kill()
                    process.wait()


@unittest.skipUnless(os.name == 'posix', 'requires a private Unix socket and POSIX subprocesses')
class AgentExecutionTests(unittest.TestCase):
    def test_unauthenticated_web_requires_a_verified_direct_tailnet_owner(self):
        handler = ControlHandler.__new__(ControlHandler)
        handler.auth_token = ''
        handler.headers = {'Host': '100.64.0.2:8898', 'Origin': 'http://100.64.0.2:8898'}
        handler.client_address = ('100.64.0.3', 12345)
        handler.connection = Mock()
        handler.connection.getsockname.return_value = ('100.64.0.2', 8898)
        response = Mock(status=200)
        identity = {'UserProfile': {'ID': 42}, 'Node': {'Tags': []}}
        with TemporaryDirectory() as directory, patch('decklab_core.control_server.BASE', directory), \
                patch('decklab_core.control_server.UnixHTTPConnection') as local_api:
            conn = local_api.return_value
            conn.getresponse.return_value = response
            response.read.side_effect = lambda _: json.dumps(identity).encode()
            self.assertFalse(handler._private_web_authorized())
            local_api.assert_not_called()
            (Path(directory) / 'tailscale-owner.json').write_text(json.dumps({'address': '100.64.0.2', 'user_id': 42}))
            self.assertTrue(handler._private_web_authorized())
            conn.request.assert_called_once_with('GET', '/localapi/v0/whois?addr=100.64.0.3',
                                                 headers={'Host': 'local-tailscaled.sock'})
            handler.headers['Origin'] = 'http://untrusted.example.test'
            self.assertFalse(handler._private_web_authorized())
            handler.headers.pop('Origin')
            handler.headers['Host'] = 'fixture.example.test:8898'
            self.assertFalse(handler._private_web_authorized())
            handler.headers['Host'] = '100.64.0.2:8898'
            identity['UserProfile']['ID'] = 43
            self.assertFalse(handler._private_web_authorized())
            identity['UserProfile']['ID'] = 42
            identity['Node']['Tags'] = ['tag:fixture']
            self.assertFalse(handler._private_web_authorized())
            handler.client_address = ('192.0.2.1', 12345)
            self.assertFalse(handler._private_web_authorized())

    def test_web_restart_preserves_visual_run_and_chat_and_cannot_assert_owner(self):
        from decklab_core.httpd import BoundedThreadingUnixServer

        suite_started, chat_started, finish = (threading.Event() for _ in range(3))

        def run_suite(service, directory, record, *_args):
            archive = chat_store(str(service.base))
            case_turn = '4' * 32
            archive.begin(record['run_id'], case_turn, 'visual', BOARD['key'], BOARD['serial'], 'First case')
            archive.finish(case_turn, {'answer': 'Passed'}, 200)
            suite_started.set()
            if finish.wait(15):
                with service.lock:
                    service._write(directory, dict(record, state='completed', lease_released=True))
                    service.active.discard(record['run_id'])

        def run_chat(_config, _message, tools, _assertion, *, on_output, **_kwargs):
            self.assertTrue(tools.share_serial)
            self.assertEqual(tools.command_serial, BOARD['serial'])
            self.assertEqual(tools.serial, '')
            self.assertEqual(tools.desktop.mode, 'interact')
            self.assertIsNotNone(tools.visual_library)
            on_output('A **partial** reply')
            chat_started.set()
            if not finish.wait(15):
                raise RuntimeError('test did not signal the chat')
            return {'answer': 'The original chat finished', 'tools': []}

        config = ('docker', 'fixture-image', 'fixture-model', 'https://fixture.example.test', 'fixture-key')
        with TemporaryDirectory() as directory:
            root = Path(directory)
            socket_path = root / 'agent.sock'
            catalogue = {'gui_checks': [dict(id='SCREEN', title='Screen', session='desktop', desktop='observe',
                                             steps='Take a screenshot', assertion='The desktop is visible')]}
            (root / 'visual-cases.json').write_text(json.dumps(catalogue))
            grants = AgentGrantStore(str(root / 'agent-grants.sqlite3'))
            self.addCleanup(grants.close)
            token, _ = grants.issue('device', BOARD['serial'])
            with (patch('decklab_core.control_server.BASE', str(root)),
                  patch.object(AgentExecutionHandler, 'grant_store', grants),
                  patch('decklab_core.device_agent.BoardTools.selected_board', return_value=BOARD),
                  patch('decklab_core.device_agent.configuration', return_value=config),
                  patch('decklab_core.device_agent.runtime_state', return_value='ready'),
                  patch('decklab_core.device_agent.run', side_effect=run_chat) as model,
                  patch('decklab_core.visual_suites.VisualSuites._execute', run_suite),
                  BoundedThreadingUnixServer(str(socket_path), AgentExecutionHandler) as runner,
                  ThreadPoolExecutor() as executor):
                thread = threading.Thread(target=runner.serve_forever, daemon=True)
                thread.start()
                try:
                    run_id, chat_id, turn_id = '1' * 32, '2' * 32, '3' * 32
                    with web(root, socket_path) as original:
                        with self.assertRaises(HTTPError) as failure:
                            api(original, 'device-agent/chats', token=token, **{'X-DeckLab-Runner-Owner': '1'})
                        self.assertEqual(failure.exception.code, 403)
                        revision = api(original, 'visual-case-catalog')[1]['revision']
                        status, _ = api(original, 'visual-case-run', dict(
                            BOARD, run_id=run_id, stage='desktop', revision=revision))
                        self.assertEqual(status, 202)
                        self.assertTrue(suite_started.wait(3))
                        executor.submit(api, original, 'device-agent',
                                        dict(BOARD, message='Inspect the fixture', chat_id=chat_id, request_id=turn_id,
                                             stream_answer=True, share_serial=True, desktop='interact',
                                             allow_board_commands=True, allow_visual_cases=True))
                        self.assertTrue(chat_started.wait(3))
                    with web(root, socket_path) as restarted:
                        run_route = 'visual-case-run?run_id=' + run_id
                        chat_route = 'device-agent/chats?chat_id=' + chat_id
                        self.assertEqual(api(restarted, run_route)[1]['state'], 'running')
                        pending = api(restarted, chat_route)[1]['turns'][0]
                        self.assertEqual((pending['state'], pending['answer']), ('running', 'A **partial** reply'))
                        archive = api(restarted, 'device-agent/chats?chat_id=' + run_id)[1]
                        self.assertEqual(archive['turns'][0]['state'], 'completed')
                        self.assertEqual(archive['visual_run_state'], 'running')
                        finish.set()
                        for _ in range(40):
                            run, chat = api(restarted, run_route)[1], api(restarted, chat_route)[1]['turns'][0]
                            if run['state'] == chat['state'] == 'completed':
                                break
                            time.sleep(.05)
                        self.assertEqual(run['run_id'], run_id)
                        self.assertTrue(run['lease_released'])
                        self.assertEqual((chat['id'], chat['answer']), (turn_id, 'The original chat finished'))
                        model.assert_called_once()
                finally:
                    finish.set()
                    runner.shutdown()
                    thread.join(3)
