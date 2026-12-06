import asyncio
import base64
import importlib.util
import json
import io
import os
from pathlib import Path
import socket
import ssl
import time
from tempfile import TemporaryDirectory
import unittest
from unittest.mock import Mock, call, patch
from urllib.error import HTTPError, URLError

from decklab_core.agent_tool_catalog import DESKTOP_INPUTS, tool_catalog
from decklab_core.desktop_actions import PUBLIC_INPUT_FIELDS
from decklab_core.device_agent import (AgentError, BoardTools, DesktopTurn, check_visual_model,
                                      configuration, model_request, read_model_stream, run, visual_verdict,
                                      with_terminal_handoff_guidance)
from tools.device_agent_worker import Broker, final_verdict, serve_broker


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


class SandboxTests(unittest.TestCase):
    def test_worker_update_selects_a_new_image_without_changing_a_started_run(self):
        with TemporaryDirectory() as folder, patch('decklab_core.config.STATIC', folder), \
             patch.dict(os.environ, {'DECKLAB_DEVICE_AGENT_IMAGE': ''}), \
             patch('decklab_core.device_agent.docker_command', return_value='/path/to/docker'), \
             patch('decklab_core.device_agent.model_settings', return_value=('https://example.test', 'fixture-key')):
            root = Path(folder)
            dockerfile = root / 'packaging/device-agent.Dockerfile'
            dockerfile.parent.mkdir()
            dockerfile.write_bytes(b'FROM fixture\n')
            worker = root / 'tools/device_agent_worker.py'
            worker.parent.mkdir()
            worker.write_bytes(b'first worker\n')
            started = configuration()
            replacement = worker.with_suffix('.new')
            replacement.write_bytes(b'new worker\n')
            replacement.replace(worker)
            later = configuration()
            self.assertNotEqual(started[1], later[1])
            self.assertEqual(started[2:], later[2:])
            self.assertEqual(configuration(), later)

    def test_completed_graphical_worker_can_return_the_verdict_as_strict_json(self):
        data = {'verdict': 'PASS', 'reason': 'The captured playback time advanced.'}
        text = json.dumps(data)
        self.assertEqual(final_verdict({'final_response': text}), {'verdict': 'PASS', 'text': data['reason']})
        self.assertFalse(final_verdict({'final_response': text, 'error': True}))
        self.assertFalse(final_verdict({'final_response': 'PASS based on the last screenshot'}))
        self.assertFalse(final_verdict({'final_response': json.dumps({**data, 'extra': 'PASS'})}))
        self.assertFalse(final_verdict({'final_response': json.dumps({**data, 'reason': '  '})}))

    def test_case_input_observes_only_confirmed_actions_and_archives_both_frames(self):
        before = {'id': 'before', 'width': 1280, 'height': 800}
        after = {**before, 'id': 'after'}
        click = {'type': 'tool', 'name': 'click_desktop', 'arguments': {'frame_id': 'before', 'x': 42, 'y': 19},
                 'observe_after_input': True}
        messages = [{'type': 'tool', 'name': 'capture_desktop'}, click,
                    {'type': 'answer', 'text': 'Application is visible', 'verdict': 'PASS'}]
        for outcome in ('acknowledged', 'unknown'):
            with self.subTest(outcome=outcome):
                process = Mock()
                process.stdout.readline.side_effect = [(json.dumps(item) + '\n').encode() for item in messages]
                tools = Mock(desktop=Mock(mode='interact', remaining_inputs=None), visual_library=None, events=[])
                receipt = {'id': 'receipt', 'frame_id': 'before', 'outcome': outcome}
                if outcome == 'unknown':
                    receipt['error'] = 'Input outcome is unknown'
                tools.call.side_effect = [{'frame': before, 'image': 'before-image'}, receipt,
                                          {'frame': after, 'image': 'after-image'}]
                archive = Mock(return_value=True)
                config = ('docker', 'fixture-image', 'fixture-model', 'https://example.test', 'fixture-key')
                with patch('decklab_core.device_agent.subprocess.Popen', return_value=process), \
                     patch('decklab_core.device_agent.subprocess.run'), patch('decklab_core.device_agent.threading.Timer'):
                    result = run(config, 'Open application', tools, 'Application appears', on_frame=archive)
                worker_message = json.loads(process.stdin.write.call_args_list[0].args[0])['message']
                self.assertTrue(worker_message.startswith('Open application\n'))
                self.assertIn('Stop icon', worker_message)
                self.assertIn('Activities search', worker_message)
                reply = json.loads(process.stdin.write.call_args.args[0])
                self.assertEqual(result['tools'][1]['frame_id'], before['id'])
                if outcome == 'acknowledged':
                    self.assertEqual(result['verdict'], 'PASS')
                    self.assertEqual(result['tools'][2]['replay_frame'], after['id'])
                    self.assertEqual(reply['observation'], {'frame': after, 'image': 'after-image'})
                    self.assertEqual(archive.call_args_list, [call(before, 'before-image'), call(after, 'after-image')])
                else:
                    self.assertEqual(result['verdict'], 'INCONCLUSIVE')
                    self.assertNotIn('observation', reply)
                    archive.assert_called_once_with(before, 'before-image')

    def test_worker_offers_the_post_input_frame_to_the_model_without_embedded_tool_data(self):
        setup = {'assertion': 'Application appears', 'model': 'fixture', 'deepseek': False,
                 'tools': tool_catalog('interact', True), 'input_tools': list(DESKTOP_INPUTS)}
        reply = {'outcome': 'acknowledged', 'observation': {'frame': {'id': 'after'}, 'image': 'fixture-image'}}
        worker = Broker(setup)
        with patch('tools.device_agent_worker.ask', return_value=reply) as wire:
            arguments = {'frame_id': 'before', 'x': 42, 'y': 19}
            result = worker.tool({'name': 'click_desktop', 'arguments': arguments})
            wire.assert_called_once_with('tool', name='click_desktop', arguments=arguments, observe_after_input=True)
            self.assertEqual(result['observation'], {'frame': {'id': 'after'}})
            worker.model({'model': 'fixture', 'messages': []})
            body = wire.call_args.kwargs['body']
            image = body['messages'][0]['content'][1]['image_url']['url']
            self.assertEqual(image, 'data:image/png;base64,fixture-image')

    @unittest.skipUnless(os.environ.get('DECKLAB_TEST_HERMES_IMAGE'), 'optional packaged Hermes image')
    def test_packaged_hermes_assistant_and_graphical_turns(self):
        # Use the real sandbox command and the image's own worker, with synthetic
        # board and model responses. Nothing mounts the host or contacts a board.
        image = os.environ['DECKLAB_TEST_HERMES_IMAGE']
        config = ('docker', image, 'fixture', 'https://example.test', 'fixture-key')
        png = ('iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42'
               'mP8/x8AAusB9WLpJIwAAAAASUVORK5CYII=')
        for graphical in (False, True):
            with self.subTest(graphical=graphical):
                tool = 'capture_desktop' if graphical else 'run_board_command'
                tools = Mock(desktop=Mock(mode='observe', remaining_inputs=None) if graphical else None, visual_library=True,
                             command_serial='fixture', terminal_serial='fixture', events=[])
                frame = {'id': 'fixture-frame', 'width': 1, 'height': 1}
                tools.call.return_value = ({'frame': frame, 'image': png} if graphical else
                                           {'channel': 'adb', 'sid': 'fixture-session', 'output': 'ready', 'exit_code': 0})
                seen = []

                def model(_endpoint, _key, model_name, body):
                    names = {entry['function']['name'] for entry in body['tools']}
                    self.assertEqual(any(n.endswith('start_visual_case_run') for n in names), not graphical)
                    self.assertEqual(any(n.endswith('run_board_command') for n in names), not graphical)
                    seen.append(body['messages'])
                    if len(seen) == 1:
                        name = next(n for n in names if n.endswith(tool))
                        args = {} if graphical else {'command': 'printf ready', 'channel': 'adb'}
                        message = {'role': 'assistant', 'content': None, 'tool_calls': [{'id': 'fixture-call',
                                   'type': 'function', 'function': {'name': name, 'arguments': json.dumps(args)}}]}
                    else:
                        self.assertEqual(len(seen), 2)
                        if graphical:
                            self.assertIn('data:image/png;base64,' + png, json.dumps(seen[-1]))
                        else:
                            self.assertIn('fixture-session', json.dumps(seen[-1]))
                        message = {'role': 'assistant', 'content': '{"verdict":"PASS","reason":"Observed"}'
                                   if graphical else 'Board ready'}
                    return {'status': 200, 'body': {'id': 'fixture', 'object': 'chat.completion', 'created': 1,
                            'model': model_name, 'choices': [{'index': 0, 'message': message,
                            'finish_reason': 'tool_calls' if len(seen) == 1 else 'stop'}]}}

                archive = Mock(return_value=True)
                with patch('decklab_core.device_agent.model_request', side_effect=model):
                    result = run(config, 'Check the selected board', tools, 'Expected frame' if graphical else '',
                                 on_frame=archive)
                self.assertEqual(len(seen), 2)
                self.assertEqual(result['tools'][0]['tool'], tool)
                if graphical:
                    self.assertEqual(result['verdict'], 'PASS')
                    self.assertEqual(result['tools'][0]['replay_frame'], frame['id'])
                    archive.assert_called_once_with(frame, png)
                else:
                    self.assertEqual(result['tools'][0]['sid'], 'fixture-session')

    @unittest.skipUnless(os.environ.get('DECKLAB_TEST_HERMES_IMAGE'), 'optional packaged Hermes image')
    def test_packaged_hermes_cannot_send_extra_graphical_input(self):
        config = ('docker', os.environ['DECKLAB_TEST_HERMES_IMAGE'], 'fixture', 'https://example.test', 'fixture-key')
        limits = {'click_desktop': 1, 'press_desktop_key': 1}
        tools = BoardTools(Mock(), 'fixture-board', 'fixture-connection', False)
        turn = tools.desktop = DesktopTurn(tools, 'interact', None, None, input_limits=limits, include_screenshot=True)
        turn.session_id = 'fixture-session'
        frames, sent = [], []

        def desktop(route, payload=None, write=False):
            if route == '/api/desktop/frame':
                frame = {'id': f'frame-{len(frames)}', 'width': 1, 'height': 1}
                frames.append(frame)
                return {'frame': frame, 'session': {'id': turn.session_id}, 'png_base64':
                        'iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAusB9WLpJIwAAAAASUVORK5CYII='}
            self.assertEqual((route, write), ('/api/desktop/input', True))
            sent.append((payload['action'], payload['frame_id']))
            return {'task': {'id': f'input-{len(sent)}', 'state': 'completed', 'outcome': 'acknowledged'}}

        turn.request = desktop
        steps = iter(('capture_desktop', 'click_desktop', 'click_desktop', 'press_desktop_key', None))

        def model(_endpoint, _key, model_name, body):
            registered = [tool['function']['name'] for tool in body['tools']]
            allowed = {*limits, 'capture_desktop', 'report_test_result'}
            self.assertEqual(len(registered), len(allowed))
            self.assertTrue(all(any(name.endswith(action) for action in allowed) for name in registered))
            action = next(steps)
            if action is None:
                message = {'role': 'assistant', 'content': '{"verdict":"PASS","reason":"Observed"}'}
            else:
                arguments = {'frame_id': frames[-1]['id']} if frames else {}
                if action == 'click_desktop':
                    arguments.update(x=0, y=0)
                if action == 'press_desktop_key':
                    self.assertIn('not-issued', json.dumps(body['messages']))
                    arguments.update(keys=['Escape'])
                message = {'role': 'assistant', 'content': None, 'tool_calls': [{
                    'id': f'call-{action}-{len(tools.events)}', 'type': 'function',
                    'function': {'name': next(name for name in registered if name.endswith(action)),
                                 'arguments': json.dumps(arguments)}}]}
            return {'status': 200, 'body': {'id': 'fixture', 'object': 'chat.completion', 'created': 1,
                    'model': model_name, 'choices': [{'index': 0, 'message': message,
                    'finish_reason': 'tool_calls' if action else 'stop'}]}}

        with patch('decklab_core.device_agent.model_request', side_effect=model):
            result = run(config, 'Click once and press Escape', tools, 'Expected frame')
        self.assertEqual(sent, [('click', 'frame-0'), ('key', 'frame-1')])
        self.assertEqual([event['outcome'] for event in result['tools'] if event['tool'] == 'click_desktop'],
                         ['acknowledged', 'not-issued'])
        self.assertEqual(result['verdict'], 'PASS')

    @unittest.skipUnless(importlib.util.find_spec('mcp') and importlib.util.find_spec('uvicorn'),
                         'requires the container MCP SDK and uvicorn')
    def test_graphical_turn_http_client_receives_frame_and_cannot_dispatch(self):
        from mcp import Client
        from mcp.client.streamable_http import streamable_http_client
        setup = {'assertion': 'Window visible', 'model': 'fixture', 'deepseek': False,
                 'tools': tool_catalog('interact', True, visual_library=True, board_commands=True),
                 'input_tools': list(DESKTOP_INPUTS)}
        worker = Broker(setup)
        frame = {'frame': {'id': 'source', 'width': 1280, 'height': 800}, 'image': 'fixture-pixels'}

        async def check(endpoint):
            async with Client(streamable_http_client(endpoint)) as client:
                tools = await client.list_tools()
                self.assertEqual({tool.name for tool in tools.tools}, SCREEN_TOOLS | {'report_test_result'})
                denied = await client.call_tool('start_visual_case_run', {})
                self.assertTrue(denied.is_error or 'unavailable' in denied.content[0].text.lower())
                proof = await client.call_tool('capture_desktop', {})
                self.assertFalse(proof.is_error)
                self.assertEqual(json.loads(proof.content[0].text), {'frame': frame['frame']})
                self.assertEqual(worker.capture, ('source', 'fixture-pixels'))

        with patch('tools.device_agent_worker.ask', return_value=frame) as wire, serve_broker(worker) as url:
            asyncio.run(check(url + '/mcp'))
        wire.assert_called_once_with('tool', name='capture_desktop', arguments={}, observe_after_input=False)

    def test_replay_decision_does_not_include_typed_values_or_model_key(self):
        typed = 'sensitive-value-' * 8
        frame = {'id': 'frame-a', 'width': 1280, 'height': 800}
        messages = [dict(type='tool', name='capture_desktop', arguments={'reason': 'Inspect the current screen'}),
                    dict(type='tool', name='type_desktop_text', arguments={'frame_id': 'frame-a', 'text': typed,
                         'reason': 'Enter ' + typed + ' with fixture-key'}),
                    dict(type='answer', text='Completed')]
        answers = [{'frame': frame, 'image': 'fixture-image-bytes'},
                   {'frame_id': 'frame-a', 'input': {'action': 'text'}, 'id': 'receipt'}]
        process = Mock()
        process.stdout.readline.side_effect = [(json.dumps(message) + '\n').encode() for message in messages]
        tools = Mock(desktop=Mock(mode='interact', remaining_inputs=None), visual_library=None, events=[])
        tools.call.side_effect = answers
        archived, events = Mock(return_value=True), []
        config = ('docker', 'fixture-image', 'fixture-model', 'https://example.test', 'fixture-key')
        with patch('decklab_core.device_agent.subprocess.Popen', return_value=process), \
             patch('decklab_core.device_agent.subprocess.run'), patch('decklab_core.device_agent.threading.Timer'):
            run(config, 'Inspect fixture', tools, on_event=events.append, on_frame=archived)
        archived.assert_called_once_with(frame, 'fixture-image-bytes')
        tools.call.assert_has_calls([call('capture_desktop', {}),
                                     call('type_desktop_text', {'frame_id': frame['id'], 'text': typed})])
        self.assertEqual(events[1]['replay_frame'], 'frame-a')
        self.assertRegex(events[1]['frame']['image_digest'], r'^[0-9a-f]{64}$')
        self.assertEqual(events[3]['decision'], 'Enter … with …')
        self.assertEqual(events[3]['id'], 'receipt')
        self.assertNotIn('fixture-image-bytes', json.dumps(events))

    def test_turn_rejects_arguments_outside_its_catalogue_before_dispatching(self):
        process = Mock()
        messages = [
            dict(type='tool', name='capture_desktop', arguments={'device': 'other-board'}),
            dict(type='tool', name='click_desktop', arguments={'frame_id': 'fixture-frame', 'x': True, 'y': 2}),
            dict(type='tool', name='click_desktop', arguments={'frame_id': 'fixture-frame', 'x': 1.0, 'y': 2}),
            dict(type='answer', text='Completed'),
        ]
        process.stdout.readline.side_effect = [(json.dumps(message) + '\n').encode() for message in messages]
        tools = Mock(desktop=Mock(mode='interact', remaining_inputs=None), visual_library=None, events=[])
        tools.call.return_value = {'outcome': 'acknowledged'}
        events = []
        with patch('decklab_core.device_agent.subprocess.Popen', return_value=process), \
             patch('decklab_core.device_agent.subprocess.run'), patch('decklab_core.device_agent.threading.Timer'):
            run(('docker', 'fixture-image', 'fixture-model', 'https://example.test', 'fixture-key'),
                'Inspect fixture', tools, on_event=events.append)
        tools.call.assert_called_once_with('click_desktop', {'frame_id': 'fixture-frame', 'x': 1, 'y': 2})
        self.assertEqual([event['outcome'] for event in tools.events], ['not-issued', 'not-issued', 'acknowledged'])
        self.assertEqual([event['step'] for event in events if event['phase'] == 'tool-end'], [0, 1, 2])
        self.assertNotIn('other-board', json.dumps(events))

    def test_case_worker_has_only_desktop_tools_and_cannot_dispatch(self):
        graphical = tool_catalog('interact', True, visual_library=True)
        self.assertEqual(set(graphical), SCREEN_TOOLS | {'report_test_result'})
        for name, action in DESKTOP_INPUTS.items():
            self.assertEqual(set(graphical[name][1]['required']),
                             PUBLIC_INPUT_FIELDS[action] - {'button'} | {'frame_id'})
        self.assertEqual(set(tool_catalog('observe', True)), {'capture_desktop', 'report_test_result'})
        self.assertNotIn('run_board_command', tool_catalog('interact', True, board_commands=True))
        self.assertNotIn('run_board_command', tool_catalog('none', False))
        self.assertIn('run_board_command', tool_catalog('none', False, board_commands=True))
        self.assertNotIn('read_shared_terminal', tool_catalog('interact', True, observe_terminal=True))
        observer = tool_catalog('observe', False, observe_terminal=True)
        self.assertIn('read_shared_terminal', observer)
        self.assertNotIn('run_board_command', observer)
        self.assertNotIn('press_desktop_key', observer)
        assistant = tool_catalog('none', False, visual_library=True)
        self.assertIn('start_visual_case_run', assistant)
        self.assertNotIn('report_test_result', assistant)
        self.assertNotIn('capture_desktop', assistant)
        limits = {'click_desktop': 1, 'press_desktop_key': 1}
        constrained = tool_catalog('interact', True, input_limits=limits)
        self.assertEqual(set(constrained), {*limits, 'capture_desktop', 'report_test_result'})
        self.assertIn('at most 1', constrained['click_desktop'][0])

        process = Mock()
        process.stdout.readline.return_value = b'{"type":"tool","name":"start_visual_case_run","arguments":{}}\n'
        tools = Mock(desktop=Mock(mode='interact', remaining_inputs=None), visual_library=Mock(), events=[])
        config = ('docker', 'fixture-image', 'fixture-model', 'https://example.test', 'fixture-key')
        with patch('decklab_core.device_agent.subprocess.Popen', return_value=process), \
             patch('decklab_core.device_agent.subprocess.run'), patch('decklab_core.device_agent.threading.Timer'):
            with self.assertRaisesRegex(AgentError, '只能使用本用例的桌面工具'):
                run(config, 'Inspect fixture desktop', tools, 'The application is visible')
        tools.call.assert_not_called()

    def test_input_limits_reach_the_worker_and_are_archived_before_tools_run(self):
        process = Mock()
        frame = {'id': 'fixture', 'width': 1280, 'height': 800}
        process.stdout.readline.side_effect = [
            b'{"type":"tool","name":"capture_desktop","arguments":{}}\n',
            b'{"type":"answer","text":"Result","verdict":"INCONCLUSIVE"}\n']
        limits = {'click_desktop': 1}
        tools = BoardTools(Mock(), 'fixture', 'fixture-link', False)
        tools.desktop = DesktopTurn(tools, 'interact', None, None, input_limits=limits)
        tools.desktop.capture = Mock(return_value={'frame': frame, 'image': 'fixture-image'})
        events = []
        config = ('docker', 'fixture-image', 'fixture-model', 'https://example.test', 'fixture-key')
        with patch('decklab_core.device_agent.subprocess.Popen', return_value=process), \
             patch('decklab_core.device_agent.subprocess.run'), patch('decklab_core.device_agent.threading.Timer'):
            run(config, 'Inspect fixture desktop', tools, 'The application is visible', on_event=events.append)
        setup = json.loads(process.stdin.write.call_args_list[0].args[0])
        self.assertEqual(set(setup['tools']), {'click_desktop', 'capture_desktop', 'report_test_result'})
        self.assertEqual(setup['input_tools'], ['click_desktop'])
        self.assertIn('at most 1', setup['tools']['click_desktop'][0])
        self.assertEqual(events[0]['input_limits'], limits)
        self.assertEqual(events[0]['tool'], 'visual_input_limits')

    def test_agent_sandbox_overrides_the_base_volume_and_cleans_anonymous_volumes(self):
        process = Mock()
        process.stdout.readline.return_value = b'{"type":"answer","text":"fixture answer"}\n'
        tools = Mock(desktop=None, visual_library=None, events=[])
        config = ('docker', 'fixture-image', 'fixture-model', 'https://example.test', 'fixture-key')
        with patch('decklab_core.device_agent.subprocess.Popen', return_value=process) as launch, \
             patch('decklab_core.device_agent.subprocess.run') as cleanup, \
             patch('decklab_core.device_agent.threading.Timer'):
            result = run(config, 'Check fixture status', tools)
        self.assertEqual(result['answer'], 'fixture answer')
        command = launch.call_args.args[0]
        mounts = [command[index + 1] for index, arg in enumerate(command) if arg == '--tmpfs']
        self.assertIn('/opt/data:ro,noexec,nosuid,nodev,size=1m', mounts)
        name = command[command.index('--name') + 1]
        self.assertEqual(cleanup.call_args.args[0], ['docker', 'rm', '--force', '--volumes', name])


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
