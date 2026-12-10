"""Part B.2: maintainers may use the device assistant on their own boards and chats."""
import json
import os
import tempfile
import threading
import unittest
from pathlib import Path
from unittest import mock
from urllib.error import HTTPError
from urllib.request import Request, urlopen

from decklab_core.agent_grants import AgentGrantStore
from decklab_core.control_server import AgentExecutionHandler, UnixHTTPConnection
from decklab_core.httpd import BoundedThreadingUnixServer
from test_agent_execution import BOARD, api, web
from test_flash_discovery_integration import api_request, automatic_flashing


CONFIG = ('docker', 'fixture-image', 'fixture-model', 'https://fixture.example.test', 'fixture-key')


def selected_board(_tools, devices=None, serial=''):
    # Mirror the original: the turn's pinned serial filters the selected board.
    expected = serial or _tools.serial
    return BOARD if not expected or expected == BOARD['serial'] else None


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


@unittest.skipUnless(os.name == 'posix', 'requires a private Unix socket and POSIX subprocesses')
class MaintainerInvitationTests(unittest.TestCase):
    def test_maintainer_invitation_runs_the_assistant_on_its_own_chats_and_boards(self):
        seen, started = [], threading.Event()

        def run_chat(_config, _message, tools, _assertion, *, on_output=None, **_kwargs):
            seen.append({'owner': tools.owner, 'serial': tools.serial,
                         'desktop': tools.desktop.mode if tools.desktop else '',
                         'collaborator': tools.desktop.collaborator if tools.desktop else None,
                         'command_serial': tools.command_serial})
            started.set()
            return {'answer': 'The fixture board is online', 'tools': []}

        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            socket_path = root / 'agent.sock'
            grants = AgentGrantStore(str(root / 'agent-grants.sqlite3'))
            self.addCleanup(grants.close)
            maintainer, one = grants.invite_collaborator('Maintainer One', 'maintainer', False, 3600)
            second, _two = grants.invite_collaborator('Maintainer Two', 'maintainer', False, 3600)
            operator, _operator = grants.invite_collaborator('Operator One', 'operator', False, 3600)
            with (mock.patch('decklab_core.control_server.BASE', str(root)),
                  mock.patch.object(AgentExecutionHandler, 'grant_store', grants),
                  mock.patch('decklab_core.device_agent.BoardTools.selected_board', selected_board),
                  mock.patch('decklab_core.device_agent.configuration', return_value=CONFIG),
                  mock.patch('decklab_core.device_agent.runtime_state', return_value='ready'),
                  mock.patch('decklab_core.device_agent.run', side_effect=run_chat) as model,
                  BoundedThreadingUnixServer(str(socket_path), AgentExecutionHandler) as runner):
                thread = threading.Thread(target=runner.serve_forever, daemon=True)
                thread.start()
                try:
                    chat_id, turn_id = '5' * 32, '6' * 32
                    def call_runner(route, body=None, **headers):
                        conn = UnixHTTPConnection(str(socket_path), timeout=5)
                        try:
                            conn.request('POST' if body is not None else 'GET', route,
                                         body=None if body is None else json.dumps(body).encode(),
                                         headers={'Content-Type': 'application/json', **headers})
                            reply = conn.getresponse()
                            return reply.status, json.load(reply)
                        finally:
                            conn.close()

                    # The private runner verifies the forwarded member itself and
                    # keeps model and runtime configuration with the owner.
                    member_header = {'X-DeckLab-Runner-Member': maintainer}
                    self.assertEqual(call_runner('/api/device-agent/config', {
                        'url': 'https://fixture.example.test', 'key': 'fixture-key'}, **member_header)[0], 403)
                    self.assertEqual(call_runner('/api/device-agent/runtime', {}, **member_header)[0], 403)
                    self.assertEqual(call_runner('/api/device-agent')[0], 403)
                    self.assertEqual(call_runner('/api/device-agent', **{'X-DeckLab-Runner-Member': 'member-' + 'B' * 43})[0], 403)
                    with web(root, socket_path) as url:
                        status, runtime = member_api(url, 'device-agent', maintainer)
                        self.assertEqual(status, 200, runtime)
                        self.assertFalse(runtime['can_configure'])
                        self.assertNotIn('url', runtime, 'maintainers never read the model endpoint')
                        self.assertEqual(member_api(url, 'device-agent/config', maintainer, {
                            'url': 'https://fixture.example.test', 'key': 'fixture-key'})[0], 403)
                        self.assertEqual(member_api(url, 'device-agent', operator)[0], 403)
                        # A caller-supplied owner header at the public edge changes nothing.
                        status, runtime = member_api(url, 'device-agent', maintainer,
                                                     **{'X-DeckLab-Runner-Owner': '1'})
                        self.assertEqual((status, runtime.get('can_configure')), (200, False))
                        status, accepted = member_api(url, 'device-agent', maintainer, dict(
                            BOARD, message='Is the fixture online?', chat_id=chat_id, request_id=turn_id,
                            share_serial=True, desktop='interact', allow_board_commands=True))
                        self.assertEqual((status, accepted.get('answer')), (200, 'The fixture board is online'), accepted)
                        self.assertTrue(started.wait(5))
                        self.assertEqual(seen, [{'owner': False, 'serial': '', 'desktop': 'interact',
                                                 'collaborator': {'id': one['id'], 'name': 'Maintainer One'},
                                                 'command_serial': BOARD['serial']}])
                        model.assert_called_once()
                        listing = member_api(url, 'device-agent/chats', maintainer)[1]
                        self.assertEqual([row['id'] for row in listing['chats']], [chat_id])
                        self.assertEqual(member_api(url, 'device-agent/chats', second)[1]['chats'], [])
                        self.assertEqual(member_api(url, 'device-agent/chats?chat_id=' + chat_id, second)[0], 404)
                        status, denied = member_api(url, 'device-agent', second, dict(
                            BOARD, message='Continue another chat', chat_id=chat_id, request_id='7' * 32))
                        self.assertEqual(status, 403, denied)
                        # The owner still reviews every chat.
                        review = api(url, 'device-agent/chats?chat_id=' + chat_id)[1]
                        self.assertEqual((review['chat']['principal'], review['turns'][0]['state']),
                                         ('collaborator/' + one['id'], 'completed'))
                finally:
                    runner.shutdown()
                    thread.join(3)


class MaintainerGrantTests(unittest.TestCase):
    def test_maintainer_grant_is_pinned_to_its_board_and_cannot_configure_the_model(self):
        seen = []

        def run_chat(_config, _message, tools, _assertion, *, on_output=None, **_kwargs):
            seen.append((tools.owner, tools.serial))
            return {'answer': 'Pinned', 'tools': []}

        with tempfile.TemporaryDirectory() as directory, automatic_flashing([]) as fixture, \
                mock.patch('decklab_core.control_server.BASE', directory), \
                mock.patch('decklab_core.device_agent.BoardTools.selected_board', selected_board), \
                mock.patch('decklab_core.device_agent.configuration', return_value=CONFIG), \
                mock.patch('decklab_core.device_agent.runtime_state', return_value='ready'), \
                mock.patch('decklab_core.device_agent.run', side_effect=run_chat) as model:
            request = lambda route, token, payload=None, query=None: api_request(
                fixture.url, '/api/device-agent' + route, token, payload, query)
            own, _ = fixture.grants.issue('device', BOARD['serial'], role='maintainer', name='Fixture maintainer')
            other, _ = fixture.grants.issue('device', 'OTHER-FIXTURE', role='maintainer')
            operator, _ = fixture.grants.issue('device', BOARD['serial'], role='operator')
            observer, _ = fixture.grants.issue('device', BOARD['serial'], role='observer')
            status, runtime = request('', own)
            self.assertEqual(status, 200)
            self.assertEqual((runtime['can_configure'], 'url' in runtime), (False, False))
            status, accepted = request('', own, dict(BOARD, message='Inspect', request_id='8' * 32))
            self.assertEqual((status, accepted.get('answer')), (200, 'Pinned'), accepted)
            self.assertEqual(seen, [(False, BOARD['serial'])])
            self.assertEqual(model.call_count, 1)
            self.assertEqual(request('', operator)[0], 403)
            self.assertEqual(request('', observer)[0], 403)
            self.assertEqual(request('', other, dict(BOARD, message='Inspect', request_id='9' * 32))[0], 409)
            self.assertEqual(model.call_count, 1)
            self.assertEqual(request('/config', own, {'url': 'https://fixture.example.test', 'key': 'fixture-key'})[0], 403)
            self.assertEqual(request('/runtime', own, {})[0], 403)

    def test_runner_accepts_only_a_member_token_that_its_own_store_verifies(self):
        with tempfile.TemporaryDirectory() as directory:
            grants = AgentGrantStore(str(Path(directory) / 'grants.sqlite3'))
            self.addCleanup(grants.close)
            token, member = grants.invite_collaborator('Runner member', 'maintainer', False, 3600)
            operator, _ = grants.invite_collaborator('Runner operator', 'operator', False, 3600)

            def handler(**headers):
                value = AgentExecutionHandler.__new__(AgentExecutionHandler)
                value.headers = headers
                value.grant_store = grants
                return value

            self.assertEqual(handler(**{'X-DeckLab-Runner-Member': token})._runner_member()['id'],
                             member['id'])
            self.assertIsNone(handler(**{'X-DeckLab-Runner-Member': operator})._runner_member())
            self.assertIsNone(handler(**{'X-DeckLab-Runner-Member': 'member-' + 'A' * 43})._runner_member())
            self.assertIsNone(handler()._runner_member())
            for forged in ({'X-DeckLab-Runner-Owner': '1'}, {'Authorization': 'Bearer ' + token},
                           {'X-DeckLab-Runner-Fleet-Web': token}):
                self.assertIsNone(handler(**{'X-DeckLab-Runner-Member': token, **forged})._runner_member())


if __name__ == '__main__':
    unittest.main()
