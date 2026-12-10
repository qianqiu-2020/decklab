"""Exercise durable device-assistant chats with no model network or board traffic."""
from pathlib import Path
from urllib.request import Request, urlopen
from contextlib import closing
import json
import sqlite3
import tempfile
import unittest
from unittest.mock import patch

from decklab_core.device_agent_chats import ChatError, Chats
from test_flash_discovery_integration import api_request, automatic_flashing


def identifier(n):
    return f'{n:032x}'


class DeviceAgentChatTests(unittest.TestCase):
    def test_browser_advances_each_model_and_tool_step_and_retries_without_repeating_input(self):
        path = '/api/device-agent'
        chat_id, request_id = map(identifier, (691, 692))
        payload = {'chat_id': chat_id, 'request_id': request_id, 'message': 'Read the current board',
                   'browser_execution': True}
        config = ('builtin', 'builtin', 'fixture', 'https://example.test', 'fixture-key')
        calls = [{'id': 'tool-1', 'type': 'function', 'function': {'name': 'list_devices', 'arguments': '{}'}}]
        responses = [{'body': {'choices': [{'message': {'tool_calls': calls}}]}},
                     {'body': {'choices': [{'message': {'content': 'Finished'}}]}}]
        with tempfile.TemporaryDirectory() as directory, automatic_flashing([]) as f, \
             patch('decklab_core.control_server.BASE', directory), \
             patch('decklab_core.device_agent.configuration', return_value=config), \
             patch('decklab_core.device_agent.model_request', side_effect=responses) as model, \
             patch('decklab_core.device_agent.BoardTools.call', return_value={'devices': []}) as tool:
            call = lambda route, body: api_request(f.url, route, f.token, body)
            status, start = call(path, payload)
            self.assertEqual((status, start['browser_step'], start['browser_method']), (202, 0, 'model'))
            self.assertEqual(call(path, payload), (202, start))
            model.assert_not_called()
            tool.assert_not_called()
            route = path + '/step'
            step = {'request_id': request_id, 'step': 0, 'method': 'model', 'token': start['browser_token']}
            token, _ = f.grants.issue('device', 'fixture-serial')
            self.assertEqual(api_request(f.url, route, token, step)[0], 403)
            self.assertEqual(call(route, {**step, 'token': identifier(1)})[0], 403)
            self.assertEqual(call(route, {**step, 'step': 1})[0], 409)
            status, planned = call(route, step)
            self.assertEqual((status, planned), (200, {'browser_step': 1, 'browser_method': 'tools/call',
                                                      'browser_token': start['browser_token']}))
            tool.assert_not_called()
            perform = dict(step, step=1, method='tools/call')
            receipt = call(route, perform)
            self.assertEqual(call(route, perform), receipt)
            tool.assert_called_once_with('list_devices', {})
            status, result = call(route, dict(step, step=2))
            self.assertEqual((status, result['answer']), (200, 'Finished'))
            self.assertNotIn(config[4], json.dumps(result))
            _, history = api_request(f.url, path + '/chats', f.token, query={'chat_id': chat_id, 'turn_id': request_id})
            self.assertNotIn(start['browser_token'], json.dumps(history))
            self.assertEqual(history['turn']['state'], 'completed')
            self.assertEqual([event['tool'] for event in history['turn']['events'] if event['phase'] == 'tool-end'],
                             ['call_model', 'list_devices', 'call_model'])

    def test_old_turn_remains_readable_after_request_fingerprint_upgrade(self):
        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory) / 'chats.sqlite3'
            chat, first, second = map(identifier, (1, 2, 3))
            with closing(sqlite3.connect(path)) as legacy, legacy:
                legacy.execute("""CREATE TABLE chats (
                    id TEXT PRIMARY KEY, source TEXT NOT NULL, target TEXT NOT NULL, board TEXT NOT NULL,
                    title TEXT NOT NULL, updated INTEGER NOT NULL, last_turn TEXT NOT NULL)""")
                legacy.execute("""CREATE TABLE turns (
                    id TEXT PRIMARY KEY, chat_id TEXT NOT NULL REFERENCES chats(id), started INTEGER NOT NULL,
                    state TEXT NOT NULL, message TEXT NOT NULL, answer TEXT, completed INTEGER,
                    desktop_closed INTEGER, verdict TEXT, events TEXT NOT NULL DEFAULT '[]')""")
                legacy.execute('INSERT INTO chats VALUES (?,?,?,?,?,?,?)',
                               (chat, 'web', 'Fixture', 'board', 'Saved session', 2, first))
                legacy.execute('INSERT INTO turns (id,chat_id,started,state,message,answer,completed) VALUES (?,?,?,?,?,?,?)',
                               (first, chat, 1, 'completed', 'Earlier question', 'Earlier answer', 2))
            chats = Chats(path)
            self.assertEqual(chats.turn(chat, first)['answer'], 'Earlier answer')
            with self.assertRaises(ChatError):
                chats.begin(chat, first, 'web', 'Fixture', 'board', 'Earlier question', request_fingerprint='new-arguments')
            self.assertEqual(chats.begin(chat, second, 'web', 'Fixture', 'board', 'Next question',
                                         request_fingerprint='new-arguments'), (None, [
                {'role': 'user', 'content': 'Earlier question'}, {'role': 'assistant', 'content': 'Earlier answer'}]))

    def test_full_visual_turn_retains_the_last_input_and_its_observation(self):
        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory) / 'chats.sqlite3'
            chats = Chats(path)
            chat, turn = map(identifier, (1, 2))
            chats.begin(chat, turn, 'visual', 'Fixture', 'board', 'Exercise the full visual turn')
            for index, tool in enumerate(('call_model', 'click_desktop', 'capture_desktop') * 20):
                chats.event(turn, {'phase': 'tool-start', 'tool': tool, 'step': index})
                chats.event(turn, {'phase': 'tool-end', 'tool': tool, 'step': index, 'ok': True})
            chats.finish(turn, {'answer': 'Archived'}, 200)
            events = Chats(path).turn(chat, turn)['events']
            self.assertEqual(len(events), 120)
            self.assertEqual([(event['tool'], event['phase']) for event in events[-2:]],
                             [('capture_desktop', 'tool-start'), ('capture_desktop', 'tool-end')])

    def test_saved_frame_is_durable_and_scoped_to_one_owner_chat_turn(self):
        with tempfile.TemporaryDirectory() as directory, automatic_flashing([]) as f, \
             patch('decklab_core.control_server.BASE', directory):
            from decklab_core.device_agent_chats import chat_store
            chat, turn, other = map(identifier, (1, 2, 3))
            chats = chat_store(directory)
            chats.begin(chat, turn, 'web', 'Fixture', 'board', 'Inspect')
            self.assertFalse(chats.save_frame(turn, {'id': '../frame'}, 'iVBORw0KGgo='))
            self.assertFalse(chats.save_frame(turn, {'id': 'invalid'}, 'dGV4dA=='))
            self.assertTrue(chats.save_frame(turn, {'id': 'frame'}, 'iVBORw0KGgo='))
            chats.finish(turn, {'answer': 'Archived'}, 200)
            self.assertFalse(chats.save_frame(turn, {'id': 'late'}, 'iVBORw0KGgo='))
            self.assertEqual(Chats(chats.path).frame(chat, turn, 'frame'), b'\x89PNG\r\n\x1a\n')
            route = '/api/device-agent/frame'
            query = {'chat_id': chat, 'turn_id': turn, 'frame_id': 'frame'}
            token, _ = f.grants.issue('device', 'fixture-serial')
            self.assertEqual(api_request(f.url, route, token, query=query)[0], 403)
            self.assertEqual(api_request(f.url, route, f.token, query=dict(query, chat_id=other))[0], 404)
            url = f'{f.url}{route}?chat_id={chat}&turn_id={turn}&frame_id=frame'
            with urlopen(Request(url, headers={'Authorization': 'Bearer ' + f.token}), timeout=4) as reply:
                self.assertEqual(reply.headers.get_content_type(), 'image/png')
                self.assertEqual(reply.headers['Cache-Control'], 'no-store')
                self.assertEqual(reply.read(), b'\x89PNG\r\n\x1a\n')

    def test_visual_model_check_requires_a_fresh_board_grant_or_owner_and_never_opens_a_desktop(self):
        with automatic_flashing([]) as f:
            route = '/api/device-agent/check'
            token, _ = f.grants.issue('device', 'fixture-serial')
            all_token, _ = f.grants.issue('all')
            config = ('docker', 'fixture-image', 'fixture-model', 'https://example.test', 'fixture-key')
            with patch('decklab_core.device_agent.configuration', return_value=config), \
                 patch('decklab_core.device_agent.runtime_state', return_value='ready'), \
                 patch('decklab_core.device_agent.BoardTools.selected_board', return_value=None) as board, \
                 patch('decklab_core.device_agent.DesktopTurn.open_reserved') as desktop, \
                 patch('decklab_core.device_agent.check_visual_model') as probe:
                payload = {'key': 'fixture', 'connection_id': 'generation'}
                self.assertEqual(api_request(f.url, route, all_token, payload)[0], 403)
                self.assertEqual(api_request(f.url, route, token, payload)[0], 404)
                probe.assert_not_called()
                board.return_value = {'key': 'fixture'}
                self.assertTrue(api_request(f.url, route, token, payload)[1]['ready'])
                self.assertTrue(api_request(f.url, route, f.token, {})[1]['ready'])
                self.assertEqual(probe.call_count, 2)
                desktop.assert_not_called()

    def test_access_reports_package_version_when_installed(self):
        with tempfile.TemporaryDirectory() as directory, automatic_flashing([]) as f, \
             patch('decklab_core.control_server.ControlHandler.static_root', directory):
            metadata = Path(directory) / 'installation.json'
            metadata.write_text('{"version": "1.2.3~preview1"}', encoding='utf-8')
            reply, data = api_request(f.url, '/api/access', f.token)
            self.assertEqual(reply, 200)
            self.assertEqual(data['package_version'], '1.2.3~preview1')
            metadata.unlink()
            _, source = api_request(f.url, '/api/access', f.token)
            self.assertIsNone(source['package_version'])
            self.assertEqual(data['version'], source['version'])

    def test_resumable_history_and_binding(self):
        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory) / 'chats.sqlite3'
            chats = Chats(path)
            chat, first, second = map(identifier, (1, 2, 3))
            self.assertEqual(chats.begin(chat, first, 'web', 'Fixture board', 'fixture', 'What is online?'), (None, []))
            chats.event(first, {'phase': 'tool-start', 'tool': 'list_devices', 'step': 0})
            self.assertEqual(chats.detail(chat)['turns'][0]['events'][0]['phase'], 'tool-start')
            duplicate, _ = chats.begin(chat, first, 'web', 'Fixture board', 'fixture', 'What is online?')
            self.assertEqual(duplicate['state'], 'running')
            with self.assertRaises(ChatError):
                chats.begin(chat, second, 'web', 'Fixture board', 'fixture', 'Check the current device')
            chats.finish(first, {'answer': 'The fixture is online.'}, 200)
            chats = Chats(path)
            with self.assertRaises(ChatError):
                chats.begin(chat, second, 'web', 'Other board', 'other', 'Check the current device')
            existing, context = chats.begin(chat, second, 'web', 'Fixture board', 'fixture', 'Check the current device')
            self.assertIsNone(existing)
            self.assertEqual(context, [{'role': 'user', 'content': 'What is online?'},
                                       {'role': 'assistant', 'content': 'The fixture is online.'}])
            self.assertEqual(chats.list(search='fixture')['chats'][0]['title'], 'What is online?')
            self.assertFalse(chats.list(search='missing')['chats'])

    def test_each_principal_keeps_its_own_chats_and_cannot_append_to_another(self):
        with tempfile.TemporaryDirectory() as directory:
            chats = Chats(Path(directory) / 'chats.sqlite3')
            owner_chat, owner_turn = identifier(1), identifier(2)
            member_chat, member_turn = identifier(3), identifier(4)
            other_chat, other_turn = identifier(5), identifier(6)
            member = 'collaborator/' + 'a' * 16
            other = 'collaborator/' + 'b' * 16
            chats.begin(owner_chat, owner_turn, 'web', 'Fixture board', 'fixture', 'Owner question')
            chats.finish(owner_turn, {'answer': 'Owner answer'}, 200)
            chats.begin(member_chat, member_turn, 'web', 'Fixture board', 'fixture', 'Member question',
                        principal=member, principal_name='Fixture member')
            chats.finish(member_turn, {'answer': 'Member answer'}, 200)
            chats.begin(other_chat, other_turn, 'web', 'Fixture board', 'fixture', 'Other question',
                        principal=other)
            chats.finish(other_turn, {'answer': 'Other answer'}, 200)
            self.assertEqual([row['id'] for row in chats.list(principal=member)['chats']], [member_chat])
            self.assertEqual(chats.list(principal=member)['chats'][0]['principal_name'], 'Fixture member')
            self.assertEqual({row['id'] for row in chats.list()['chats']},
                             {owner_chat, member_chat, other_chat},
                             'without a principal the archive still lists every chat for the owner')
            self.assertEqual(chats.detail(member_chat, principal=member)['turns'][0]['answer'], 'Member answer')
            with self.assertRaises(ChatError) as hidden:
                chats.detail(owner_chat, principal=member)
            self.assertEqual(hidden.exception.status, 404)
            with self.assertRaises(ChatError) as hidden:
                chats.turn_with_source(owner_chat, owner_turn, member)
            self.assertEqual(hidden.exception.status, 404)
            with self.assertRaises(ChatError) as denied:
                chats.begin(owner_chat, identifier(7), 'web', 'Fixture board', 'fixture', 'Continue',
                            principal=member)
            self.assertEqual(denied.exception.status, 403)
            self.assertEqual(chats.principal(chat_id=member_chat), member)
            self.assertEqual(chats.principal(turn_id=owner_turn), 'web')

    def test_chat_principal_defaults_to_the_owner_for_saved_sessions(self):
        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory) / 'chats.sqlite3'
            chat, turn = identifier(11), identifier(12)
            with closing(sqlite3.connect(path)) as legacy, legacy:
                legacy.execute("""CREATE TABLE chats (
                    id TEXT PRIMARY KEY, source TEXT NOT NULL, target TEXT NOT NULL, board TEXT NOT NULL,
                    title TEXT NOT NULL, updated INTEGER NOT NULL, last_turn TEXT NOT NULL)""")
                legacy.execute("""CREATE TABLE turns (
                    id TEXT PRIMARY KEY, chat_id TEXT NOT NULL REFERENCES chats(id), started INTEGER NOT NULL,
                    state TEXT NOT NULL, message TEXT NOT NULL, answer TEXT, completed INTEGER,
                    desktop_closed INTEGER, verdict TEXT, events TEXT NOT NULL DEFAULT '[]',
                    request_fingerprint TEXT NOT NULL DEFAULT '')""")
                legacy.execute('INSERT INTO chats VALUES (?,?,?,?,?,?,?)',
                               (chat, 'web', 'Fixture', 'board', 'Saved session', 2, turn))
                legacy.execute('INSERT INTO turns (id,chat_id,started,state,message,answer) VALUES (?,?,?,?,?,?)',
                               (turn, chat, 1, 'completed', 'Earlier question', 'Earlier answer'))
            chats = Chats(path)
            self.assertEqual(chats.principal(chat_id=chat), 'web')
            self.assertEqual([row['id'] for row in chats.list(principal='web')['chats']], [chat])
            self.assertEqual(chats.detail(chat)['chat']['principal'], 'web')

    def test_includes_automation_and_paginates_every_session(self):
        with tempfile.TemporaryDirectory() as directory, patch('decklab_core.device_agent_chats.PAGE_SIZE', 2):
            chats = Chats(Path(directory) / 'chats.sqlite3')
            for n, source in enumerate(('web', 'visual', 'diagnostics')):
                chats.begin(identifier(n), identifier(10 + n), source, '', '', f'Message {n}')
            first = chats.list()
            second = chats.list(first['next'])
            self.assertEqual({item['source'] for item in first['chats'] + second['chats']},
                             {'web', 'visual', 'diagnostics'})
            self.assertFalse(second['next'])
            visual = chats.list(search='message', source='visual')
            self.assertEqual([item['id'] for item in visual['chats']], [identifier(1)])
            self.assertFalse(visual['next'])
            with self.assertRaises(ChatError):
                chats.begin(identifier(1), identifier(20), 'web', '', '', 'Attempt to resume a tool run')

    def test_owner_can_read_running_receipts_and_device_grants_cannot(self):
        with tempfile.TemporaryDirectory() as directory, automatic_flashing([]) as f:
            route = '/api/device-agent/chats'
            token, _ = f.grants.issue('all')
            chat, turn = identifier(1), identifier(2)
            with patch('decklab_core.control_server.BASE', directory):
                def run(config, message, tools, assertion, *, history, on_event, on_frame):
                    self.assertEqual(history, [])
                    on_event({'phase': 'tool-start', 'tool': 'list_devices', 'step': 0})
                    reply, data = api_request(f.url, route, f.token, query={'chat_id': chat})
                    self.assertEqual(reply, 200)
                    self.assertEqual(data['turns'][0]['state'], 'running')
                    self.assertEqual(data['turns'][0]['events'][0]['tool'], 'list_devices')
                    on_event({'phase': 'tool-end', 'tool': 'list_devices', 'step': 0, 'ok': True, 'duration_ms': 10})
                    return {'answer': 'Fixture answer', 'tools': []}

                with patch('decklab_core.device_agent.configuration', return_value=('x',) * 5), \
                     patch('decklab_core.device_agent.runtime_state', return_value='ready'), \
                     patch('decklab_core.device_agent.run', side_effect=run) as runner:
                    payload = {'chat_id': chat, 'request_id': turn, 'message': 'Inspect the fixture'}
                    self.assertEqual(api_request(f.url, '/api/device-agent', f.token, payload)[0], 200)
                    self.assertEqual(api_request(f.url, '/api/device-agent', f.token, payload)[0], 200)
                    runner.assert_called_once()
                self.assertEqual(api_request(f.url, route, token)[0], 403)
                _, data = api_request(f.url, route, f.token, query={'chat_id': chat})
                self.assertEqual(data['turns'][0]['answer'], 'Fixture answer')
                self.assertEqual(data['turns'][0]['events'][-1]['duration_ms'], 10)

    def test_sidebar_dispatch_permission_is_separate_from_direct_desktop(self):
        with tempfile.TemporaryDirectory() as directory, automatic_flashing([]) as f, \
             patch('decklab_core.control_server.BASE', directory), \
             patch('decklab_core.device_agent.configuration', return_value=('x',) * 5), \
             patch('decklab_core.device_agent.runtime_state', return_value='ready'), \
             patch('decklab_core.device_agent.BoardTools.selected_board',
                   return_value={'key': 'fixture', 'serial': 'fixture-serial'}), \
             patch('decklab_core.visual_suites.chat_tools') as library, \
             patch('decklab_core.device_agent.run', return_value={'answer': 'Fixture'}) as agent:
            payload = {'key': 'fixture', 'connection_id': 'generation', 'message': 'Run a fixture case'}
            route = '/api/device-agent'
            status, dispatch = api_request(f.url, route, f.token, dict(payload, allow_visual_cases=True))
            self.assertEqual(status, 200)
            self.assertIsNone(agent.call_args.args[2].desktop)
            self.assertIs(agent.call_args.args[2].visual_library, library.return_value)
            self.assertEqual(api_request(f.url, route, f.token,
                                         dict(payload, desktop='interact', allow_visual_cases=True))[0], 200)
            self.assertIs(agent.call_args.args[2].visual_library, library.return_value)
            self.assertEqual(agent.call_args.args[2].desktop.mode, 'interact')
            self.assertEqual(api_request(f.url, route, f.token, dict(payload, desktop='interact'))[0], 200)
            self.assertIsNone(agent.call_args.args[2].visual_library)
            self.assertEqual(agent.call_args.args[2].desktop.mode, 'interact')
            self.assertEqual(library.call_count, 2)
            _, data = api_request(f.url, '/api/device-agent/chats', f.token, query={'source': 'web'})
            self.assertIn(dispatch['chat_id'], [chat['id'] for chat in data['chats']])

    def test_visual_runtime_preparing_reports_a_terminal_result_without_opening_desktop(self):
        with automatic_flashing([]) as f:
            token, _ = f.grants.issue('device', 'fixture-serial')
            config = ('docker', 'fixture-image', 'fixture-model', 'https://example.test', 'fixture-key')
            with patch('decklab_core.device_agent.configuration', return_value=config), \
                 patch('decklab_core.device_agent.runtime_state', return_value='preparing') as state, \
                 patch('decklab_core.device_agent.DesktopTurn.open_reserved') as desktop:
                code, data = api_request(f.url, '/api/board-visual-test', token, {
                    'key': 'fixture', 'connection_id': 'generation', 'message': 'Inspect the desktop',
                    'assertion': 'Desktop is visible', 'desktop': 'observe',
                    'execution_lease': {'id': 'lease', 'generation': 1, 'token': 'fixture-proof'}})
            self.assertEqual(code, 200)
            self.assertEqual(data['verdict'], 'INCONCLUSIVE')
            self.assertEqual(data['runtime_error'], 'preparing')
            self.assertTrue(data['desktop_cleanup_confirmed'])
            self.assertEqual(data['tools'], [])
            state.assert_called_once_with(config, wait=5)
            desktop.assert_not_called()

    def test_initial_setup_conflict_requires_confirmed_desktop_cleanup(self):
        from decklab_core.device_agent import AgentError

        reason = '未找到经过 USB 核验的 GNOME 首次设置桌面'
        config = ('docker', 'fixture-image', 'fixture-model', 'https://example.test', 'fixture-key')
        with (tempfile.TemporaryDirectory() as directory, automatic_flashing([]) as f,
              patch('decklab_core.control_server.BASE', directory)):
            token, _ = f.grants.issue('device', 'fixture-serial')
            payload = {
                'key': 'fixture', 'connection_id': 'generation', 'message': 'Inspect the setup wizard',
                'assertion': 'Setup wizard is visible', 'desktop': 'observe', 'initial_setup': True,
                'execution_lease': {'id': 'lease', 'generation': 1, 'token': 'fixture-proof'},
            }
            for cleanup in (True, False):
                with (
                    self.subTest(cleanup=cleanup),
                    patch('decklab_core.device_agent.configuration', return_value=config),
                    patch('decklab_core.device_agent.runtime_state', return_value='ready'),
                    patch('decklab_core.device_agent.BoardTools.selected_board',
                          return_value={'key': 'fixture', 'serial': 'fixture-serial'}),
                    patch('decklab_core.device_agent.DesktopTurn.open_reserved',
                          side_effect=AgentError(reason, 409)) as desktop,
                    patch('decklab_core.device_agent.DesktopTurn.close', return_value=cleanup),
                    patch('decklab_core.device_agent.run') as run,
                ):
                    code, data = api_request(f.url, '/api/board-visual-test', token, payload)
                    desktop.assert_called_once_with(True)
                    run.assert_not_called()
                    self.assertIs(data['desktop_cleanup_confirmed'], cleanup)
                    if cleanup:
                        self.assertEqual((code, data['verdict'], data['answer']), (200, 'INCONCLUSIVE', reason))
                        self.assertEqual(data['tools'], [])
                    else:
                        self.assertEqual((code, data['error']), (409, reason))

    def test_visual_cases_in_one_run_share_an_archive_without_model_history(self):
        with (tempfile.TemporaryDirectory() as directory, automatic_flashing([]) as f,
              patch('decklab_core.control_server.BASE', directory)):
            token, _ = f.grants.issue('device', 'fixture-serial')
            other_token, _ = f.grants.issue('device', 'fixture-serial')
            payload = {
                'key': 'fixture', 'connection_id': 'generation', 'assertion': 'Visible',
                'desktop': 'observe', 'chat_id': identifier(123), 'run_title': 'Two visual cases',
                'execution_lease': {'id': 'lease', 'generation': 1, 'token': 'fixture-proof'},
            }
            with (
                patch('decklab_core.device_agent.configuration', return_value=('x',) * 5),
                patch('decklab_core.device_agent.runtime_state', return_value='ready'),
                patch('decklab_core.device_agent.BoardTools.selected_board',
                      return_value={'key': 'fixture', 'serial': 'fixture-serial'}),
                patch('decklab_core.device_agent.DesktopTurn.open_reserved'),
                patch('decklab_core.device_agent.DesktopTurn.close', return_value=True),
                patch('decklab_core.device_agent.run', return_value={
                    'verdict': 'PASS', 'answer': 'Visible', 'tools': []}) as run,
            ):
                for case in ('First case', 'Second case'):
                    code, result = api_request(f.url, '/api/board-visual-test', token, dict(payload, message=case))
                    self.assertEqual(code, 200, result)
                    self.assertEqual(result['chat_id'], payload['chat_id'])
                code, _ = api_request(f.url, '/api/board-visual-test', other_token, dict(payload, message='Other'))
                self.assertEqual(code, 409)
                self.assertEqual([item.kwargs['history'] for item in run.call_args_list], [[], []])
            code, result = api_request(f.url, '/api/device-agent/chats', f.token)
            self.assertEqual(code, 200)
            self.assertEqual([(chat['id'], chat['title']) for chat in result['chats']],
                             [(payload['chat_id'], payload['run_title'])])
            _, result = api_request(f.url, '/api/device-agent/chats', f.token, query={'chat_id': payload['chat_id']})
            self.assertEqual({turn['message'] for turn in result['turns']}, {'First case', 'Second case'})
