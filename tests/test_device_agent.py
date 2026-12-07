import base64
import json
import io
import os
import socket
import ssl
import time
import unittest
from unittest.mock import Mock, call, patch
from urllib.error import HTTPError, URLError

from praison_fixture import visual_runner_fixture
from decklab_core.agent_tool_catalog import DESKTOP_INPUTS
from decklab_core.desktop_actions import PUBLIC_INPUT_FIELDS
from decklab_core.device_agent import (AgentError, BoardTools, DesktopTurn, check_visual_model,
                                      configuration, model_request, read_model_stream, run, visual_verdict,
                                      with_terminal_handoff_guidance)


SCREEN_TOOLS = DESKTOP_INPUTS.keys() | {'capture_desktop'}


class ModelRequestTests(unittest.TestCase):
    def test_terminal_handoff_guidance_joins_the_system_message(self):
        body = {'messages': [{'role':'system', 'content':'Role'}, {'role':'user', 'content':'Continue'}]}
        messages = with_terminal_handoff_guidance(body)['messages']
        self.assertEqual(len(messages), 2)
        self.assertTrue(messages[0]['content'].startswith('Role\n\n'))
        self.assertIn('read_shared_terminal with that session_id', messages[0]['content'])
        self.assertIn('terminal_access=write', messages[0]['content'])
        self.assertEqual(body['messages'][0]['content'], 'Role')

    def test_stream_emits_only_visible_text_and_preserves_tool_calls(self):
        def event(delta, finish=None):
            return b'data: ' + json.dumps({'choices': [{'index': 0, 'delta': delta,
                                                       'finish_reason': finish}]}).encode() + b'\r\n\r\n'

        stream = io.BytesIO(event({'reasoning_content': 'private', 'content': 'See '}) +
            event({'content': '**this**', 'tool_calls': [{'index': 0, 'id': 'c1',
                   'function': {'name': 'list_devices', 'arguments': '{'}}]}) +
            event({'tool_calls': [{'index': 0, 'function': {'arguments': '}'}}]}, 'tool_calls') +
            b'data: [DONE]\n\n')
        output = Mock()
        choice = read_model_stream(stream, 'fixture-model', output)['choices'][0]
        self.assertEqual(output.call_args_list, [call('See '), call('See **this**')])
        self.assertEqual(choice['finish_reason'], 'tool_calls')
        self.assertEqual(choice['message']['tool_calls'][0]['function'],
                         {'name': 'list_devices', 'arguments': '{}'})

    def test_truncated_stream_cannot_report_success(self):
        data = b'data: {"choices":[{"index":0,"delta":{"content":"some text"}}]}\n\n'
        output = Mock()
        with self.assertRaisesRegex(AgentError, '提前断开'):
            read_model_stream(io.BytesIO(data), 'fixture', output)
        output.assert_called_once_with('some text')

    def test_visual_check_requires_matching_colors_in_a_tool_call(self):
        colors = ['green', 'yellow', 'blue', 'red']
        config = ('docker', 'fixture-image', 'fixture-model', 'https://example.test', 'fixture-key')
        function = {'name': 'report_colors', 'arguments': json.dumps({'colors': colors})}
        response = {'body': {'choices': [{'message': {'tool_calls': [{'function': function}]}}]}}
        with patch('decklab_core.device_agent.secrets.SystemRandom') as random, \
             patch('decklab_core.device_agent.model_request', return_value=response) as request:
            random.return_value.sample.return_value = colors
            check_visual_model(config)
            content = request.call_args.args[-1]['messages'][0]['content']
            self.assertTrue(content[1]['image_url']['url'].startswith('data:image/png;base64,iVBORw0KGgo'))
            function['arguments'] = json.dumps({'colors': colors[::-1]})
            with self.assertRaises(AgentError) as error:
                check_visual_model(config)
            self.assertEqual(error.exception.details, {'code': 'visual-contract'})

    def test_provider_http_error_only_discloses_safe_status(self):
        endpoint = 'https://example.test/chat/completions'
        body = io.BytesIO(b'raw provider detail fixture')
        error = HTTPError(endpoint, 429, 'raw provider detail fixture', {}, body)
        with patch('decklab_core.device_agent.build_opener', return_value=Mock(open=Mock(side_effect=error))):
            with self.assertRaises(AgentError) as report:
                model_request(endpoint, 'fixture-secret', 'fixture', {'model': 'fixture'})
        self.assertIn('HTTP 429', str(report.exception))
        self.assertNotIn('fixture', str(report.exception))
        self.assertEqual(report.exception.details, {'code': 'http', 'http_status': 429})
        self.assertTrue(body.closed)

    def test_model_https_proxy_keeps_the_original_endpoint(self):
        proxy = 'http://127.0.0.1:3128'
        endpoint = 'https://example.test/chat/completions'
        with patch.dict(os.environ, {'DECKLAB_DEVICE_AGENT_HTTPS_PROXY': proxy}), \
             patch('decklab_core.device_agent.build_opener') as build:
            response = build.return_value.open.return_value.__enter__.return_value
            response.read.return_value = b'{"choices":[]}'
            model_request(endpoint, 'fixture-secret', 'fixture', {'model': 'fixture'})
            self.assertEqual(build.call_args.args[0].proxies, {'https': proxy})
            request = build.return_value.open.call_args.args[0]
            self.assertEqual(request.full_url, endpoint)
            self.assertEqual(request.get_header('Authorization'), 'Bearer fixture-secret')

    def test_invalid_model_proxy_fails_without_a_network_request(self):
        for proxy in ('http://example.test:3128', 'https://127.0.0.1:3128', 'http://127.0.0.1',
                      'http://fixture:secret@127.0.0.1:3128', 'http://127.0.0.1:3128/path'):
            with self.subTest(proxy=proxy), patch.dict(os.environ, {'DECKLAB_DEVICE_AGENT_HTTPS_PROXY': proxy}), \
                 patch('decklab_core.device_agent.build_opener') as build:
                with self.assertRaises(AgentError) as report:
                    model_request('https://example.test', 'fixture-secret', 'fixture', {'model': 'fixture'})
                self.assertEqual(report.exception.details, {'code': 'proxy-config'})
                build.assert_not_called()

    def test_transport_failures_are_distinguished_without_exception_contents(self):
        for error, label, code in ((TimeoutError('raw fixture'), '超时', 'timeout'),
                                   (socket.gaierror('raw fixture'), '域名', 'dns'),
                                   (ssl.SSLError('raw fixture'), 'TLS', 'tls')):
            opener = Mock(open=Mock(side_effect=URLError(error)))
            with self.subTest(label=label), patch('decklab_core.device_agent.build_opener', return_value=opener):
                with self.assertRaises(AgentError) as report:
                    model_request('https://example.test/chat/completions', 'fixture-secret',
                                  'fixture', {'model': 'fixture'})
                self.assertIn(label, str(report.exception))
                self.assertNotIn('fixture', str(report.exception))
                self.assertEqual(report.exception.details, {'code': code})


class LightweightAgentTests(unittest.TestCase):
    config = ('builtin', 'builtin', 'fixture-model', 'https://example.test', 'fixture-key')

    @staticmethod
    def response(index, *, tool=None, arguments=None, answer=None):
        message = {'role': 'assistant', 'content': answer}
        if tool is not None:
            message['tool_calls'] = [{'id': str(index), 'type': 'function', 'function': {
                'name': tool, 'arguments': json.dumps(arguments or {})}}]
        return {'body': {'choices': [{'message': message}]}}

    def tools(self, mode='interact', limits=None):
        desktop = None if mode == 'none' else Mock(mode=mode, remaining_inputs=limits)
        return Mock(desktop=desktop, visual_library=None, command_serial=None, terminal_serial=None, events=[])

    def test_configured_provider_is_ready_without_a_container(self):
        with patch('decklab_core.device_agent.model_settings',
                   return_value=(self.config[3], self.config[4])):
            config = configuration()
        self.assertEqual(config[:2], ('builtin', 'builtin'))

    def test_praison_case_archives_frames_and_observes_only_confirmed_input(self):
        before = {'id': 'before', 'width': 1280, 'height': 800}
        after = {**before, 'id': 'after'}
        for outcome in ('acknowledged', 'unknown'):
            with self.subTest(outcome=outcome):
                tools, archive = self.tools(limits={'click_desktop': 1}), Mock(return_value=True)
                click = {'id': 'receipt', 'frame_id': 'before', 'outcome': outcome}
                if outcome == 'unknown':
                    click['error'] = 'Input is unconfirmed'
                tools.call.side_effect = [{'frame': before, 'image': 'before-pixels'}, click,
                                          {'frame': after, 'image': 'after-pixels'}]
                replies = [self.response(0, tool='capture_desktop'),
                           self.response(1, tool='click_desktop', arguments={'frame_id': 'before', 'x': 42, 'y': 19}),
                           self.response(2, tool='report_test_result', arguments={'verdict': 'PASS', 'reason': 'Seen'}),
                           self.response(3, answer='Done')]
                events = []
                with visual_runner_fixture(), patch('decklab_core.device_agent.model_request', side_effect=replies) as model:
                    result = run(self.config, 'Open application', tools, 'Application appears',
                                 on_event=events.append, on_frame=archive)
                self.assertEqual(events[0]['input_limits'], {'click_desktop': 1})
                names = {item['function']['name'] for item in model.call_args_list[0].args[3]['tools']}
                self.assertEqual(names, {'capture_desktop', 'click_desktop', 'report_test_result'})
                body = model.call_args_list[2].args[3]
                if outcome == 'acknowledged':
                    self.assertEqual(result['verdict'], 'PASS')
                    self.assertIn('after-pixels', body['messages'][-1]['content'][1]['image_url']['url'])
                    self.assertNotIn('after-pixels', body['messages'][-2]['content'])
                    self.assertEqual(archive.call_args_list, [call(before, 'before-pixels'), call(after, 'after-pixels')])
                else:
                    self.assertEqual(result['verdict'], 'INCONCLUSIVE')
                    self.assertEqual(tools.call.call_count, 2)
                    archive.assert_called_once_with(before, 'before-pixels')
                tools.return_borrowed_inputs.assert_called_once()

    def test_tool_receipt_hides_sensitive_text_and_key(self):
        typed = 'fixture-sensitive-text'
        tools, archive, events = self.tools(), Mock(return_value=True), []
        frame = {'id': 'source', 'width': 1280, 'height': 800}
        tools.call.side_effect = [{'frame': frame, 'image': 'fixture-pixels'}, {'id': 'receipt'}]
        replies = [self.response(0, tool='capture_desktop'),
                   self.response(1, tool='type_desktop_text', arguments={
                       'frame_id': 'source', 'text': typed, 'reason': 'Enter ' + typed + ' with fixture-key'}),
                   self.response(2, answer='Completed')]
        with patch('decklab_core.device_agent.model_request', side_effect=replies):
            result = run(self.config, 'Inspect', tools, on_event=events.append, on_frame=archive)
        self.assertEqual(result['tools'][1]['decision'], 'Enter … with …')
        self.assertEqual(result['tools'][0]['replay_frame'], 'source')
        self.assertNotIn('fixture-pixels', json.dumps(events))
        self.assertNotIn(typed, json.dumps(events))

    def test_bad_arguments_are_recorded_without_dispatch(self):
        tools = self.tools()
        replies = [self.response(0, tool='capture_desktop', arguments={'device': 'other-board'}),
                   self.response(1, tool='click_desktop', arguments={'frame_id': 'source', 'x': True, 'y': 19}),
                   self.response(2, answer='Done')]
        with patch('decklab_core.device_agent.model_request', side_effect=replies):
            result = run(self.config, 'Inspect', tools)
        self.assertEqual([step['outcome'] for step in result['tools']], ['not-issued', 'not-issued'])
        tools.call.assert_not_called()

    def test_graphical_case_cannot_start_another_case_or_use_the_terminal(self):
        tools = self.tools()
        tools.visual_library = True
        tools.command_serial = 'fixture'
        for name in ('start_visual_case_run', 'run_board_command'):
            with self.subTest(name=name), visual_runner_fixture(), patch('decklab_core.device_agent.model_request',
                                                return_value=self.response(0, tool=name)) as model:
                with self.assertRaisesRegex(AgentError, '只能使用本用例的桌面工具'):
                    run(self.config, 'Inspect', tools, 'Window appears')
                self.assertEqual({entry['function']['name'] for entry in model.call_args.args[3]['tools']},
                                 SCREEN_TOOLS | {'report_test_result'})
        tools.call.assert_not_called()

    def test_model_cannot_reuse_a_tool_call_id_for_another_call(self):
        tools = self.tools('none')
        tools.call.return_value = {'status': 'online'}
        reply = self.response(0, tool='get_device_status')
        with patch('decklab_core.device_agent.model_request', return_value=reply):
            with self.assertRaisesRegex(AgentError, '无效的工具调用'):
                run(self.config, 'Inspect', tools)
        tools.call.assert_called_once()


class BoardToolsTests(unittest.TestCase):
    def setUp(self):
        self.board = {'key': 'board-fixture', 'connection_id': 'generation-1',
                      'serial': 'fixture-serial', 'alive': True, 'label': 'Fixture', 'busy': False}
        self.tools = BoardTools(Mock(), 'board-fixture', 'generation-1', True)

    def packet(self, sid, end, text, **fields):
        raw = text.encode()
        return dict(key=self.board['key'], sid=sid, off=end, head_off=end, start_off=end - len(raw),
                    data_b64=base64.b64encode(raw).decode(), **fields)

    def test_returns_bounded_serial_from_the_authorized_attachment(self):
        self.tools.fetch = Mock(side_effect=[{'devices': [self.board]}, self.packet('serial', 8192, 'ready')])
        self.assertEqual(self.tools.call('read_serial'), {'output': 'ready', 'off': 8192})
        self.assertEqual(self.tools.fetch.call_args_list, [call('/api/devices'), call('/api/session', {
            'key': 'board-fixture', 'connection_id': 'generation-1', 'serial': 'fixture-serial',
            'sid': 'serial', 'off': 0, 'wait': 0, 'window': 'tail', 'max_bytes': 4096})])

    def test_refuses_a_new_connection_or_unshared_serial(self):
        for share_serial, generation in [(True, 'generation-2'), (False, 'generation-1')]:
            self.tools.share_serial = share_serial
            self.tools.fetch = Mock(return_value={'devices': [dict(self.board, connection_id=generation)]})
            self.assertIn('error', self.tools.call('read_serial'))
            self.tools.fetch.assert_called_once_with('/api/devices')

    def test_board_commands_require_permission_and_the_original_identity(self):
        self.tools.fetch = Mock(return_value={'devices': [self.board]})
        self.tools.command_request = Mock()
        self.assertEqual(self.tools.call('run_board_command', {'command': 'ip -4 addr'})['outcome'], 'not-issued')
        self.tools.command_serial = 'different-serial'
        self.assertEqual(self.tools.call('run_board_command', {'command': 'ip -4 addr'})['outcome'], 'not-issued')
        self.tools.command_request.assert_not_called()

    def test_board_command_falls_back_only_from_a_known_rejection_and_releases_the_lease(self):
        self.tools.fetch = Mock(return_value={'devices': [self.board]})
        self.tools.command_serial = self.board['serial']
        proof = {'id': 'lease', 'generation': 1, 'token': 'fixture'}
        requests = []
        self.tools.wait_for_terminal_control = Mock(return_value=('', None))

        def request(route, data, _deadline, *, read=False):
            requests.append((route, data))
            if route == '/api/input-claim':
                return {'execution_lease': proof}
            self.assertEqual(data['execution_lease'], proof)
            self.assertEqual(data['actor'], requests[0][1]['actor'])
            if route == '/api/input-release':
                return {'ok': True}
            self.assertEqual(data['kind'], 'ssh-command')
            raise AgentError('no matching SSH credentials', 409)

        self.tools.command_request = request
        with patch.object(self.tools, 'run_shared_terminal', return_value={
                'channel': 'adb', 'sid': 'adba1', 'outcome': 'observed', 'exit_code': 2, 'stdout': 'fixture'}) as adb:
            result = self.tools.call('run_board_command', {'command': 'ip -4 addr'})
        self.assertEqual((result['channel'], result['sid'], result['exit_code']), ('adb', 'adba1', 2))
        self.assertEqual([attempt['channel'] for attempt in result['attempts']], ['ssh', 'adb'])
        self.assertEqual([route for route, _ in requests], ['/api/input-claim', '/api/task-start', '/api/input-release'])
        self.assertEqual(adb.call_args.args[0]['connection_id'], self.board['connection_id'])
        self.assertEqual(adb.call_args.args[0]['execution_lease'], proof)

    def test_adb_terminal_uses_a_normal_session_and_reads_its_original_output(self):
        import base64
        target = {**{k: self.board[k] for k in ('key', 'serial', 'connection_id')},
                  'actor': self.tools.command_actor, 'execution_lease': {}}
        raw = b'\n__SD_AGENT_B_ab12__\nanswer\n__SD_AGENT_E_ab12__:0\n'
        self.tools.command_request = Mock(side_effect=[
            {'sessions': [{'kind':'adb', 'alive':True, 'sid':'adba1', 'actor':self.tools.command_actor,
                           'terminal_state':{'controller':{'actor':self.tools.command_actor}}}]},
            {'off': 10, 'alive': True}, {'ok': True},
            {'off': 10 + len(raw), 'alive': True, 'data_b64': base64.b64encode(raw).decode()},
        ])
        with patch('decklab_core.device_agent.secrets.token_hex', return_value='ab12'):
            result = self.tools.run_shared_terminal(target, 'uname -a', time.monotonic() + 2)
        self.assertEqual((result['sid'], result['exit_code'], result['stdout']), ('adba1', 0, 'answer'))
        self.assertEqual([item.args[0] for item in self.tools.command_request.call_args_list],
                         ['/api/sessions', '/api/session', '/api/session-send', '/api/session'])
        self.assertIn('uname -a', self.tools.command_request.call_args_list[2].args[1]['data'])

    def test_adb_lost_send_stays_with_original_session(self):
        self.tools.fetch = Mock(return_value={'devices': [self.board]})
        self.tools.command_serial = self.board['serial']
        self.tools.wait_for_terminal_control = Mock(return_value=('', None))
        self.tools.command_request = Mock(side_effect=[
            {'execution_lease': {}}, {'sessions': []}, {'sid': 'adba1'},
            {'off': 10, 'alive': True}, TimeoutError(),
        ])
        result = self.tools.call('run_board_command', {'command': 'uname -a', 'channel': 'adb'})
        self.assertEqual((result['sid'], result['outcome']), ('adba1', 'unknown'))
        self.assertEqual([entry.args[0] for entry in self.tools.command_request.call_args_list],
                         ['/api/input-claim', '/api/sessions', '/api/adb-connect',
                          '/api/session', '/api/session-send'])

    def test_uncertain_dispatch_recovers_only_the_original_request(self):
        self.tools.fetch = Mock(return_value={'devices': [self.board]})
        self.tools.command_serial = self.board['serial']
        self.tools.wait_for_terminal_control = Mock(return_value=('', None))
        self.tools.command_request = Mock(side_effect=[{'execution_lease': {'id': 'fixture'}},
                                                      TimeoutError(), AgentError('missing task', 404)])
        result = self.tools.call('run_board_command', {'command': 'ip -4 addr'})
        claim, dispatch, query = self.tools.command_request.call_args_list
        self.assertEqual((claim.args[0], dispatch.args[0], query.args[0]),
                         ('/api/input-claim', '/api/task-start', '/api/task'))
        self.assertEqual(result['outcome'], 'unknown')
        self.assertEqual(dispatch.args[1]['request_id'], query.args[1]['request_id'])
        self.assertEqual(dispatch.args[1]['request_id'], result['request_id'])
        self.assertTrue(query.kwargs['read'])

    def test_agent_waits_for_original_terminal_before_acquiring_board(self):
        self.tools.command_serial = self.board['serial']
        self.tools.fetch = Mock(return_value={'devices': [self.board]})
        row = {'kind': 'adb', 'alive': True, 'sid': 'adba1', 'actor': self.tools.command_actor}
        manual = {**row, 'terminal_state': {'controller': {'actor': 'web', 'client_id': 'browser-abcdef'}}}
        returned = {**row, 'terminal_state': {'controller': {'actor': self.tools.command_actor}}}
        self.tools.command_request = Mock(side_effect=[
            {'sessions': [manual]}, {'sessions': [returned]}, {'execution_lease': {}}, {'ok': True}])
        with patch('decklab_core.device_agent.time.sleep'), patch.object(self.tools, 'run_shared_terminal',
                return_value={'sid':'adba1', 'channel':'adb', 'exit_code':0, 'outcome':'observed'}) as run:
            result = self.tools.run_board_command({'command': 'uname -a'})
        self.assertEqual(result['sid'], 'adba1')
        self.assertEqual(run.call_args.args[-1], 'adba1')
        self.assertEqual([req.args[0] for req in self.tools.command_request.call_args_list],
                         ['/api/sessions', '/api/sessions', '/api/input-claim', '/api/input-release'])

    def test_busy_original_terminal_does_not_fall_back_or_claim_the_board(self):
        self.tools.command_serial = self.board['serial']
        self.tools.fetch = Mock(return_value={'devices': [self.board]})
        self.tools.command_request = Mock(return_value={'sessions': [
            {'kind':'adb', 'alive':True, 'sid':'adba1', 'actor':self.tools.command_actor,
             'terminal_state':{'controller':{'actor':'web', 'client_id':'browser-abcdef'}}}]})
        for channel in ('auto', 'ssh', 'adb', 'serial'):
            self.tools.command_request.reset_mock()
            with self.subTest(channel=channel), patch('decklab_core.device_agent.TERMINAL_HANDOFF_WAIT', 0):
                result = self.tools.run_board_command({'command': 'uname -a', 'channel': channel})
                self.assertEqual((result['sid'], result['outcome'], result['controller']['client']),
                                 ('adba1', 'not-issued', 'abcdef'))
                self.tools.command_request.assert_called_once()

    def test_read_only_assistant_reads_original_terminal_without_writes(self):
        self.tools.terminal_serial = self.board['serial']
        self.tools.command_request = Mock()
        self.tools.fetch = Mock(side_effect=[
            {'sessions': [{'kind':'adb', 'alive':True, 'sid':'adba1'}]},
            self.packet('adba1', 20, 'human output', terminal_state={'controller':{'actor':'web','client_id':'page'}})])
        result = self.tools.call('read_shared_terminal', {'channel':'adb'})
        self.assertEqual((result['sid'], result['output'], result['controller']['actor']),
                         ('adba1', 'human output', 'web'))
        self.assertEqual(result['terminal_access'], 'observe')
        self.assertEqual(self.tools.fetch.call_args.args[1]['serial'], self.board['serial'])
        self.assertEqual(self.tools.fetch.call_count, 2)
        self.tools.command_request.assert_not_called()

    def test_late_adb_takeover_blocks_an_explicit_ssh_command(self):
        self.tools.command_serial = self.board['serial']
        self.tools.fetch = Mock(return_value={'devices':[self.board]})
        row = {'kind':'adb', 'alive':True, 'sid':'adba1', 'actor':self.tools.command_actor}
        self.tools.command_request = Mock(side_effect=[
            {'sessions':[{**row, 'terminal_state':{'controller':{'actor':self.tools.command_actor}}}]},
            {'execution_lease':{}},
            {'sessions':[{**row, 'terminal_state':{'controller':{'actor':'web'}}}]},
            {'ok':True},
        ])
        result = self.tools.run_board_command({'command':'uname -a', 'channel':'ssh'})
        self.assertEqual((result['sid'], result['outcome'], result['terminal_access']),
                         ('adba1', 'not-issued', 'observe'))
        self.assertEqual([req.args[0] for req in self.tools.command_request.call_args_list],
                         ['/api/sessions', '/api/input-claim', '/api/sessions', '/api/input-release'])

    def test_blocked_command_automatically_observes_and_a_fresh_read_detects_handoff(self):
        self.tools.command_serial = self.tools.terminal_serial = self.board['serial']
        row = {'kind':'adb', 'alive':True, 'sid':'adba1', 'actor':self.tools.command_actor}
        human_controller = {'actor':'web', 'client_id':'browser-abcdef'}
        agent_controller = {'actor':self.tools.command_actor}
        self.tools.command_request = Mock(return_value={'sessions': [
            {**row, 'terminal_state':{'controller':human_controller}}]})
        self.tools.fetch = Mock(side_effect=[{'devices':[self.board]},
            {'sessions':[row]}, self.packet('adba1', 20, 'human output', alive=True,
                                           terminal_state={'controller':human_controller}),
            {'sessions':[row]}, self.packet('adba1', 25, 'human output', alive=True,
                                           terminal_state={'controller':agent_controller})])
        with patch('decklab_core.device_agent.TERMINAL_HANDOFF_WAIT', 0):
            result = self.tools.run_board_command({'command':'uname -a'})
        self.assertEqual((result['outcome'], result['terminal_access']), ('not-issued', 'observe'))
        self.assertEqual(result['observation']['output'], 'human output')
        self.tools.command_request.assert_called_once()
        current = self.tools.read_shared_terminal({'session_id':result['sid']})
        self.assertEqual((current['sid'], current['terminal_access']), (result['sid'], 'write'))

    def test_assistant_keeps_original_ssh_when_control_is_returned(self):
        self.tools.command_serial = self.board['serial']
        self.tools.fetch = Mock(return_value={'devices':[self.board]})
        row = {'kind':'ssh', 'alive':True, 'sid':'ssha1', 'actor':self.tools.command_actor}
        manual = {**row, 'terminal_state':{'controller':{'actor':'web'}}}
        returned = {**row, 'terminal_state':{'controller':{'actor':self.tools.command_actor}}}
        self.tools.command_request = Mock(side_effect=[{'sessions':[manual]}, {'sessions':[returned]},
            {'execution_lease':{}}, {'ok':True}])
        with patch('decklab_core.device_agent.time.sleep'), patch.object(self.tools, 'run_shared_terminal',
            return_value={'sid':'ssha1', 'channel':'ssh', 'exit_code':0, 'outcome':'observed'}) as run:
            result = self.tools.run_board_command({'command':'uname -a'})
        self.assertEqual((result['channel'], result['sid'], run.call_args.args[-1]), ('ssh', 'ssha1', 'ssha1'))

    def test_explicit_terminal_takeover_uses_observed_revision_and_requires_a_reason(self):
        self.tools.command_serial = self.board['serial']
        self.tools.fetch = Mock(return_value={'devices':[self.board]})
        self.tools.command_request = Mock(side_effect=[{'sessions':[{'sid':'ssha1','alive':True,
            'terminal_state':{'control_revision':3,'controller':{'actor':'web'}}}]},
            {'terminal_state':{'control_revision':4,'controller':{'actor':self.tools.command_actor}}}, {'ok': True}])
        args = {'session_id':'ssha1', 'action':'claim'}
        self.assertIn('error', self.tools.call('manage_terminal_input', args))
        self.tools.command_request.assert_not_called()
        got = self.tools.call('manage_terminal_input', {**args, 'reason':'need to inspect the board'})
        self.assertEqual((got['sid'], got['terminal_access']), ('ssha1', 'write'))
        claim = self.tools.command_request.call_args
        self.assertEqual(claim.args[0], '/api/session-takeover')
        self.assertEqual(claim.args[1]['control_revision'], 3)
        self.tools.return_borrowed_inputs()
        release = self.tools.command_request.call_args
        self.assertEqual(release.args[0], '/api/session-release')
        self.assertEqual(release.args[1]['control_revision'], 4)
        self.assertFalse(self.tools.borrowed_inputs)

    def test_lost_terminal_claim_with_a_later_revision_remains_unconfirmed(self):
        self.tools.command_serial = self.board['serial']
        self.tools.fetch = Mock(return_value={'devices': [self.board]})
        session = {'sid': 'ssha1', 'alive': True}
        before = {**session, 'terminal_state': {'control_revision': 3, 'controller': {'actor': 'web'}}}
        later = {**session, 'terminal_state': {'control_revision': 6,
                                             'controller': {'actor': self.tools.command_actor}}}
        self.tools.command_request = Mock(side_effect=[
            {'sessions': [before]}, OSError('fixture lost the reply'), {'sessions': [later]}])
        got = self.tools.call('manage_terminal_input',
                              {'session_id': 'ssha1', 'action': 'claim', 'reason': 'inspect the fixture'})
        self.assertIn('待核对', got['error'])
        self.assertFalse(self.tools.borrowed_inputs)
        self.assertEqual([call.args[0] for call in self.tools.command_request.call_args_list],
                         ['/api/sessions', '/api/session-takeover', '/api/sessions'])

    def test_serial_conflict_reports_observation_without_dispatching(self):
        self.tools.terminal_serial = self.tools.command_serial = self.board['serial']
        self.tools.share_serial = True
        owner = {'input_owner':{'actor':'web','client_id':'page-abcdef'}}
        self.tools.fetch = Mock(side_effect=[{'devices':[self.board]},
            owner, {'sessions':[{'sid':'serial','kind':'serial','alive':True}]},
            self.packet('serial', 20, 'human serial output', alive=True, **owner)])
        self.tools.command_request = Mock(side_effect=[{'sessions':[]}, AgentError('occupied', 423)])
        result = self.tools.run_board_command({'command':'uname -a', 'channel':'serial'})
        self.assertEqual((result['sid'],result['terminal_access'],result['controller']['client']),
                         ('serial', 'observe', 'abcdef'))
        self.assertEqual(result['observation']['output'], 'human serial output')
        self.assertEqual([req.args[0] for req in self.tools.command_request.call_args_list],
                         ['/api/sessions', '/api/input-claim'])

    def test_inventory_omits_serial_connection_and_login_metadata(self):
        self.tools.fetch = Mock(return_value={'devices': [dict(self.board, info={'ips': ['example.test']})]})
        self.assertEqual(self.tools.call('list_devices'), {'devices': [
            {'label': 'Fixture', 'online': True, 'busy': False, 'selected': True}], 'total': 1})

    def test_delegated_diagnostics_only_expose_the_pinned_board(self):
        permitted = dict(self.board, info={'os_id': 'debian', 'model': 'Fixture', 'ips': ['example.test']},
                         last_line='unshared terminal', last_rx=42)
        other = dict(self.board, serial='other-serial', key='other-board')
        tools = BoardTools(Mock(), self.board['key'], self.board['connection_id'], False,
                           serial=self.board['serial'], authorized=Mock(return_value=True))
        tools.fetch = Mock(return_value={'devices': [other, permitted]})
        self.assertEqual(tools.call('list_devices')['total'], 1)
        self.assertEqual(tools.call('get_device_status'), {'online': True, 'busy': False,
            'serial_capture_paused': False, 'last_serial_at': 42, 'os_id': 'debian', 'model': 'Fixture'})
        self.assertIn('error', tools.call('read_serial'))
        tools.key = 'other-board'
        self.assertEqual(tools.call('list_devices')['devices'], [])
        tools.authorized.return_value = False
        tools.fetch.reset_mock()
        with self.assertRaises(AgentError) as denied:
            tools.call('get_device_status')
        self.assertEqual(denied.exception.status, 403)
        tools.fetch.assert_not_called()

    def test_unknown_tool_has_no_collector_access(self):
        with self.assertRaises(AgentError):
            self.tools.call('run_shell')
        self.tools.connect.assert_not_called()


class DesktopTurnTests(unittest.TestCase):
    def setUp(self):
        self.tools = BoardTools(Mock(), 'board-fixture', 'generation-1', False)
        self.turn = DesktopTurn(self.tools, 'interact', Mock(), Mock())
        self.turn.session_id = 'desktop-fixture'
        self.turn.frame = {'id': 'fixture-frame', 'height': 18, 'width': 24}
        self.turn.request = Mock(return_value={'task': {'id': 'input-fixture', 'state': 'completed',
                                                        'outcome': 'acknowledged'}})

    def test_only_the_latest_frame_can_issue_one_input(self):
        rejected = self.turn.call('click_desktop', {'frame_id': 'old', 'x': 1, 'y': 1})
        self.assertEqual(rejected['outcome'], 'not-issued')
        self.assertIn('error', self.turn.call('click_desktop', {'frame_id': 'fixture-frame', 'x': 24, 'y': 1}))
        self.turn.request.assert_not_called()
        click = {'frame_id': 'fixture-frame', 'x': 2, 'y': 3}
        self.assertEqual(self.turn.call('click_desktop', click)['id'], 'input-fixture')
        self.assertIn('error', self.turn.call('click_desktop', click))
        self.turn.request.assert_called_once()

    def test_input_limits_block_a_second_click_even_after_a_fresh_frame(self):
        limits = {'click_desktop': 1, 'press_desktop_key': 1}
        turn = DesktopTurn(self.tools, 'interact', None, None, input_limits=limits)
        turn.session_id = self.turn.session_id
        turn.frame = dict(self.turn.frame)
        turn.request = self.turn.request
        click = {'frame_id': 'fixture-frame', 'x': 2, 'y': 3}
        invalid = turn.call('click_desktop', dict(click, x=24))
        self.assertEqual(invalid['outcome'], 'not-issued')
        self.assertEqual(turn.call('click_desktop', click)['outcome'], 'acknowledged')
        turn.frame = dict(self.turn.frame, id='new-frame')
        result = turn.call('click_desktop', dict(click, frame_id='new-frame'))
        self.assertEqual(result['outcome'], 'not-issued')
        self.assertIn('已达到次数上限', result['error'])
        result = turn.call('type_desktop_text', {'frame_id': 'new-frame', 'text': 'fixture'})
        self.assertEqual(result['outcome'], 'not-issued')
        self.assertEqual(turn.call('press_desktop_key', {'frame_id': 'new-frame', 'keys': ['Escape']})['outcome'],
                         'acknowledged')
        self.assertEqual([entry.args[1]['action'] for entry in turn.request.call_args_list], ['click', 'key'])
        self.assertEqual(limits, {'click_desktop': 1, 'press_desktop_key': 1})

    def test_opted_in_evidence_tracks_the_latest_post_input_observation(self):
        frame = self.turn.frame.copy()
        reply = {'session': {'id': self.turn.session_id}, 'frame': frame, 'png_base64': 'PNG'}
        self.turn.request.side_effect = [
            reply, reply, {'task': {'id': 'input-fixture', 'state': 'completed', 'outcome': 'acknowledged'}},
            dict(reply, frame=dict(frame, id='after'))]
        with patch('decklab_core.device_agent.time.monotonic', side_effect=[0, 1, 2, 2, 2.05]), \
             patch('decklab_core.device_agent.time.sleep') as delay:
            self.turn.capture()
            self.assertIsNone(self.turn.screenshot)
            self.turn.include_screenshot = True
            self.turn.capture()
            self.assertEqual(self.turn.screenshot, {'frame': frame, 'png_base64': 'PNG'})
            self.turn.call('click_desktop', {'frame_id': frame['id'], 'x': 2, 'y': 3})
            self.assertIsNone(self.turn.screenshot)
            self.assertEqual(self.turn.intermediate_screenshots[0]['frame']['id'], 'fixture-frame')
            delay.assert_not_called()
            self.turn.capture()
            self.assertEqual(delay.call_count, 1)
            self.assertAlmostEqual(delay.call_args.args[0], .30)
        self.assertEqual(self.turn.screenshot['frame']['id'], 'after')

    def test_drag_scroll_and_public_text_use_the_observed_frame(self):
        for tool, args, action in (
            ('drag_desktop', {'x': 1, 'y': 2, 'end_x': 8, 'end_y': 3}, 'drag'),
            ('scroll_desktop', {'x': 1, 'y': 2, 'steps': -4}, 'scroll'),
            ('type_desktop_text', {'text': '算式 19+23'}, 'text'),
        ):
            with self.subTest(tool=tool):
                self.turn.frame = {'id': 'frame', 'height': 18, 'width': 24}
                self.turn.request.reset_mock()
                result = self.turn.call(tool, {'frame_id': 'frame', **args})
                self.assertEqual(result['outcome'], 'acknowledged')
                self.assertEqual(result['frame_id'], 'frame')
                self.assertEqual(result['input']['action'], action)
                self.assertNotIn('text', result['input'])
                sent = self.turn.request.call_args.args[1]
                self.assertEqual(sent['action'], action)
                self.assertTrue(all(sent[k] == v for k, v in args.items()))
                self.assertIn('error', self.turn.call(tool, {'frame_id': 'frame', **args}))
                self.turn.request.assert_called_once()

    def test_public_shortcut_is_normalized_before_provider_dispatch(self):
        args = {'frame_id': 'fixture-frame'}
        self.assertIn('error', self.turn.call('press_desktop_key', {**args, 'keys': ['Ctrl+no-such-key']}))
        self.turn.request.assert_not_called()
        result = self.turn.call('press_desktop_key', {**args, 'keys': ['Ctrl+A']})
        self.assertEqual(self.turn.request.call_args.args[1]['keys'], ['Control_L', 'a'])
        self.assertNotIn('keys', result['input'])

    def test_invalid_endpoints_and_control_characters_are_rejected_before_input(self):
        self.assertIn('error', self.turn.call('drag_desktop', {
            'frame_id': 'fixture-frame', 'x': 1, 'y': 1, 'end_x': 24, 'end_y': 1}))
        self.assertIn('error', self.turn.call('scroll_desktop', {
            'frame_id': 'fixture-frame', 'x': 1, 'y': 1, 'steps': 0}))
        self.assertIn('error', self.turn.call('type_desktop_text', {
            'frame_id': 'fixture-frame', 'text': 'public\nfixture'}))
        self.turn.request.assert_not_called()

    def test_capture_only_mode_rejects_input_and_lost_ack_forbids_any_new_input(self):
        click = {'frame_id': 'fixture-frame', 'x': 2, 'y': 3}
        self.turn.mode = 'observe'
        self.assertIn('error', self.turn.call('click_desktop', click))
        self.turn.request.assert_not_called()
        self.turn.mode = 'interact'
        self.turn.request.side_effect = TimeoutError
        result = self.turn.call('click_desktop', click)
        self.assertIn('error', result)
        self.assertEqual(result['outcome'], 'unknown')
        self.assertEqual(self.turn.request.call_args_list[1], call('/api/task', {'request_id': result['request_id']}))
        self.turn.frame = {'id': 'new-frame', 'height': 18, 'width': 24}
        self.assertIn('error', self.turn.call('click_desktop', dict(click, frame_id='new-frame')))
        self.assertEqual(self.turn.request.call_count, 2)

    def test_lost_desktop_response_can_only_recover_the_original_task(self):
        click = {'frame_id': 'fixture-frame', 'x': 2, 'y': 3}
        for same_request in (True, False):
            with self.subTest(same_request=same_request):
                sent = []
                self.turn.frame = {'id': 'fixture-frame', 'height': 18, 'width': 24}
                self.turn.input_unconfirmed = False

                def request(route, payload, write=False):
                    if write:
                        sent.append(payload['request_id'])
                        self.assertEqual(route, '/api/desktop/input')
                        raise TimeoutError('simulated response loss')
                    self.assertEqual((route, payload), ('/api/task', {'request_id': sent[0]}))
                    return {'task': {'request_id': sent[0] if same_request else 'another-request',
                                     'kind': 'desktop-input', 'id': 'fixture-task',
                                     'state': 'completed', 'outcome': 'acknowledged'}}

                self.turn.request = Mock(side_effect=request)
                result = self.turn.call('click_desktop', click)
                self.assertEqual(result['outcome'], 'acknowledged' if same_request else 'unknown')
                self.assertEqual(result['request_id'], sent[0])
                self.assertEqual(self.turn.request.call_count, 2)
                self.assertEqual(self.turn.input_unconfirmed, not same_request)

    def test_structured_verdict_requires_a_frame_after_the_last_input(self):
        capture = {'tool': 'capture_desktop', 'ok': True}
        click = {'tool': 'click_desktop', 'ok': True}
        self.assertEqual(visual_verdict('PASS', [capture, click], 'interact'), 'INCONCLUSIVE')
        self.assertEqual(visual_verdict('PASS', [capture, click, capture], 'interact'), 'PASS')
        self.assertEqual(visual_verdict('PASS', [capture, dict(click, ok=False), capture], 'interact'), 'INCONCLUSIVE')
        rejected = dict(click, ok=False, outcome='not-issued')
        self.assertEqual(visual_verdict('PASS', [capture, rejected, click, capture], 'interact'), 'PASS')
        self.assertEqual(visual_verdict('PASS', [capture, rejected, capture], 'interact'), 'INCONCLUSIVE')
        self.assertEqual(visual_verdict('FAIL', [capture], 'observe'), 'FAIL')
        self.assertEqual(visual_verdict('PASS', [capture, dict(capture, ok=False)], 'observe'), 'INCONCLUSIVE')

    def test_reserved_desktop_presents_the_existing_lease_and_closes_only_its_session(self):
        grant = {'actor': 'shared-agent/fixture', 'serial': 'fixture-serial', 'expires': None,
                 'revocation_generation': 0}
        proof = {'id': '0' * 32, 'generation': 2, 'token': '0' * 64}
        revoke = Mock()
        turn = DesktopTurn(self.tools, 'interact', Mock(), revoke, grant=grant, execution_lease=proof)
        connection = self.tools.connect.return_value
        response = connection.getresponse.return_value
        response.status = 200
        response.read.side_effect = lambda limit: json.dumps({
            'session': {'id': turn.session_id, 'serial': grant['serial']}, 'ok': True}).encode()

        turn.open_reserved()
        self.assertTrue(turn.close())
        revoke.assert_not_called()
        for request, action in zip(connection.request.call_args_list, ('open', 'close'), strict=True):
            self.assertEqual(request.args, ('POST', '/api/desktop/reserved-' + action))
            payload = json.loads(request.kwargs['body'])
            self.assertEqual(payload['execution_lease'], proof)
            self.assertEqual(payload['sid'], turn.session_id)
            self.assertEqual(request.kwargs['headers']['X-DeckLab-Connection'], 'generation-1')
