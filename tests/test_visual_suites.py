from base64 import b64decode, b64encode
import importlib.util
from io import BytesIO
import json
from pathlib import Path
import tempfile
import threading
import unittest
from unittest.mock import Mock, patch
from urllib.request import Request, urlopen

from praison_fixture import visual_runner_fixture
from test_desktop import setup
from test_flash_discovery_integration import api_request, automatic_flashing
from decklab_core.device_agent_chats import ChatError
from decklab_core.visual_login import LoginRun
from decklab_core.visual_suites import VisualSuites, catalogue, draft_case, load_catalogue, visual_suites


def write_desktop_catalogue(directory):
    # Shadow any organisation catalogue installed on the machine running the tests.
    row = dict(id='SCREEN', title='Desktop', session='desktop', desktop='observe',
               steps='Capture the desktop', assertion='The desktop is visible')
    (Path(directory) / 'visual-cases.json').write_text(json.dumps({'gui_checks': [row]}))


class VisualSuiteTests(unittest.TestCase):
    def test_background_case_uses_praison_and_persists_original_screenshot(self):
        with tempfile.TemporaryDirectory() as directory:
            write_desktop_catalogue(directory)
            service = VisualSuites(directory)
            case = service.save_case({'title': 'Visible desktop', 'steps': 'Take a screenshot',
                                      'assertion': 'The desktop is visible'})
            board = {'key': 'fixture', 'serial': 'BOARD-FIXTURE', 'connection_id': 'original-link'}
            proof = {'id': 'f' * 32, 'generation': 2, 'token': 'p' * 43}
            grants = Mock()
            grants.lookup.return_value = {'actor': 'test-scheduler'}
            run_id = '9' * 32
            png = b64encode(b'\x89PNG\r\n\x1a\noriginal').decode()
            frame = {'id': 'before-input', 'width': 1280, 'height': 800}
            finished = threading.Event()
            write = service._write

            def observe(target, record):
                write(target, record)
                if record['state'] != 'running':
                    finished.set()

            def capture(tools, name, arguments):
                self.assertEqual((name, arguments), ('capture_desktop', {}))
                tools.desktop.screenshot = {'frame': frame, 'png_base64': png}
                return {'frame': frame, 'image': png}

            def reply(name, args):
                return {'body': {'choices': [{'message': {'tool_calls': [{'id': name,
                    'type': 'function', 'function': {'name': name, 'arguments': json.dumps(args)}}]}}]}}

            config = ('builtin', 'builtin', 'fixture-model', 'https://model.example.test', 'fixture-key')
            with visual_runner_fixture(), patch.object(service, '_write', observe), \
                    patch('decklab_core.visual_suites.check_visual_model'), \
                    patch('decklab_core.visual_suites.BoardTools.selected_board', return_value=board), \
                    patch('decklab_core.visual_suites.BoardTools.call', autospec=True, side_effect=capture), \
                    patch('decklab_core.visual_suites.collector_lease', return_value={'execution_lease': proof}), \
                    patch('decklab_core.visual_suites.DesktopTurn.open_reserved'), \
                    patch('decklab_core.visual_suites.DesktopTurn.close', return_value=True), \
                    patch('decklab_core.device_agent.model_request', side_effect=[
                        reply('capture_desktop', {}), reply('report_test_result', {'verdict': 'PASS', 'reason': 'Seen'})]):
                service.start(dict(run_id=run_id, case_id=case['id'], stage='desktop', execution_lease=proof,
                                   revision=catalogue(directory)['revision']), 'test-scheduler', board, Mock(),
                              grants, 'fixture-grant', Mock(), config)
                self.assertTrue(finished.wait(3))
            saved = VisualSuites(directory)
            result = saved.status(run_id, 'test-scheduler')
            self.assertEqual(result['state'], 'completed', result)
            self.assertEqual(result['results'][0]['verdict'], 'PASS')
            self.assertEqual(saved.replay(run_id, case['id'], board['serial'], frame['id'])['png_base64'], png)

    def test_wait_for_desktop_change_checks_each_distinct_capture(self):
        desktop = Mock()
        first = {'image': b64encode(b'first').decode()}
        last = {'image': b64encode(b'last').decode()}
        desktop.capture.side_effect = [first, dict(first), last]
        login = LoginRun({'username': 'fixture', 'password': ''}, desktop, Mock())
        with patch('decklab_core.visual_login.time.sleep'), \
                patch('decklab_core.visual_frames.prompt_changed', side_effect=[False, True]) as verify:
            self.assertEqual(login.wait_screen(first, 'timed out'), last)
        self.assertEqual(verify.call_count, 2)
        self.assertEqual(verify.call_args_list[0].args, (b'first', b'first', .01))
        self.assertEqual(verify.call_args_list[1].args, (b'first', b'last', .01))

    def test_scheduled_case_reuses_but_does_not_release_provided_board_lease(self):
        with tempfile.TemporaryDirectory() as directory:
            write_desktop_catalogue(directory)
            service = VisualSuites(directory)
            case = service.save_case({'title': 'Visible desktop', 'steps': 'Take a screenshot',
                                      'assertion': 'The desktop is visible'})
            board = {'key': 'fixture', 'serial': 'BOARD-FIXTURE', 'connection_id': 'original-link'}
            proof = {'id': 'f' * 32, 'generation': 2, 'token': 'p' * 43}
            grants = Mock()
            grants.lookup.return_value = {'actor': 'test-scheduler'}
            run_id = '1' * 32
            finished = threading.Event()
            write = service._write

            def observe(directory, record):
                write(directory, record)
                if record['state'] != 'running':
                    finished.set()

            with patch.object(service, '_write', observe), \
                    patch('decklab_core.visual_suites.runtime_state', return_value='ready'), \
                    patch('decklab_core.visual_suites.check_visual_model'), \
                    patch('decklab_core.visual_suites.BoardTools.selected_board', return_value=board), \
                    patch('decklab_core.visual_suites.collector_lease', return_value={'execution_lease': proof}) as lease, \
                    patch.object(service, '_run_case', return_value={'id': case['id'], 'verdict': 'PASS',
                                                                    'desktop_cleanup_confirmed': True}):
                service.start(dict(run_id=run_id, case_id=case['id'], stage='desktop', execution_lease=proof,
                                   revision=catalogue(directory)['revision']), 'test-scheduler', board, Mock(), grants,
                              'fixture-grant', Mock(), ('docker', 'image', 'model'))
                self.assertTrue(finished.wait(3))
                self.assertEqual([call.args[1] for call in lease.call_args_list], ['renew', 'renew'])
            record = service.status(run_id, 'test-scheduler')
            self.assertEqual(record['state'], 'completed')
            self.assertTrue(record['lease_reusable'])
            self.assertNotIn(proof['token'], json.dumps(record))

    def test_custom_case_versions_and_per_board_history_preserve_definition_at_execution(self):
        with tempfile.TemporaryDirectory() as directory:
            write_desktop_catalogue(directory)
            service = VisualSuites(directory)
            fields = {'title': 'Play a test clip', 'steps': 'Open the test clip', 'assertion': 'The playhead moves'}
            case = service.save_case(fields)
            original = catalogue(directory)
            run_id = '1' * 32
            run_dir = service.root / run_id
            run_dir.mkdir(parents=True)
            service._write(run_dir, {'principal': 'web', 'state': 'completed', 'run_id': run_id,
                'board': {'serial': 'BOARD-FIXTURE'}, 'stage': 'desktop', 'created': 1,
                'title': 'Graphical cases', 'cases': [case], 'results': [{'verdict': 'PASS'}]})
            service.save_case(dict(fields, case_id=case['id'], version=1, title='Play a different clip'))
            updated = catalogue(directory)
            self.assertNotEqual(original['revision'], updated['revision'])
            self.assertEqual(updated['cases'][-1]['version'], 2)
            with self.assertRaisesRegex(ChatError, '用例已修改'):
                service.save_case(dict(fields, case_id=case['id'], version=1))
            run, = service.history('BOARD-FIXTURE', '')['runs']
            self.assertEqual(run['title'], fields['title'])
            self.assertEqual(run['verdicts'], {'PASS': 1})
            self.assertEqual(service.history('OTHER-FIXTURE', '')['runs'], [])

    def test_catalogue_requires_explicit_login_primitives(self):
        base = dict(id='LOGIN-EXAMPLE', title='Sign in', session='login', desktop='interact',
                    steps='Use the dedicated account', assertion='Observe the new desktop')
        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory) / 'visual-cases.json'
            for fields in ({}, {'login_action': 'other'}, {'session': 'desktop', 'login_action': 'sign-in'}):
                with self.subTest(fields=fields):
                    path.write_text(json.dumps({'gui_checks': [{**base, **fields}]}))
                    with self.assertRaisesRegex(ChatError, 'login_action'):
                        load_catalogue(path)
            revisions = []
            for action in ('sign-in', 'logout-login'):
                path.write_text(json.dumps({'gui_checks': [dict(base, login_action=action)]}))
                loaded = load_catalogue(path)
                self.assertEqual(loaded['cases'][0]['login_action'], action)
                revisions.append(loaded['revision'])
            self.assertNotEqual(*revisions)

    def test_catalogue_input_limits_cover_required_actions(self):
        case = dict(id='LIMITED-DEMO', title='Open menu', session='desktop', desktop='interact',
                    steps='Open the menu once', assertion='The menu is visible', required_inputs=['click_desktop'])
        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory) / 'visual-cases.json'
            for invalid in ({'press_desktop_key': 1}, {'click_desktop': True}, {'click_desktop': 21}):
                path.write_text(json.dumps({'gui_checks': [dict(case, input_limits=invalid)]}))
                with self.subTest(invalid=invalid), self.assertRaises(ChatError):
                    load_catalogue(path)
            path.write_text(json.dumps({'gui_checks': [dict(case, input_limits={'click_desktop': 1})]}))
            limited = load_catalogue(path)
            self.assertEqual(limited['cases'][0]['input_limits'], {'click_desktop': 1})
            path.write_text(json.dumps({'gui_checks': [case]}))
            self.assertNotEqual(load_catalogue(path)['revision'], limited['revision'])

    def test_case_draft_only_returns_validated_case_fields(self):
        fields = {'title': 'Play a clip', 'steps': 'Seek to the first chapter', 'assertion': 'The playhead moves'}
        draft = {'name': 'record_case_definition', 'arguments': json.dumps(dict(fields, action='run'))}
        reply = {'body': {'choices': [{'message': {'tool_calls': [{'function': draft}]}}]}}
        with patch('decklab_core.visual_suites.model_settings', return_value=('https://model.example.test', 'key')), \
                patch('decklab_core.visual_suites.model_request', return_value=reply) as model:
            self.assertEqual(draft_case({'description': 'Play a clip'}), fields)
            self.assertEqual([tool['function']['name'] for tool in model.call_args.args[-1]['tools']],
                             ['record_case_definition'])

    def test_progress_update_waits_for_an_active_status_read(self):
        with tempfile.TemporaryDirectory() as directory:
            service = VisualSuites(directory)
            run_id = 'c' * 32
            run_dir = service.root / run_id
            run_dir.mkdir(parents=True)
            service._write(run_dir, {'principal': 'web', 'state': 'completed', 'results': []})
            reading, release_read, writer_started, replaced = (threading.Event() for _ in range(4))
            read_bytes, replace = Path.read_bytes, Path.replace

            def hold_open(path):
                if path != run_dir / 'run.json':
                    return read_bytes(path)
                with path.open('rb') as source:
                    reading.set()
                    release_read.wait(5)
                    return source.read()

            def observed_replace(path, target):
                replaced.set()
                return replace(path, target)

            def update():
                writer_started.set()
                service._write(run_dir, {'principal': 'web', 'state': 'completed', 'results': ['updated']})

            reader = threading.Thread(target=service.status, args=(run_id, 'web'))
            writer = threading.Thread(target=update)
            with patch.object(Path, 'read_bytes', hold_open), patch.object(Path, 'replace', observed_replace):
                reader.start()
                try:
                    self.assertTrue(reading.wait(2))
                    writer.start()
                    self.assertTrue(writer_started.wait(2))
                    self.assertFalse(replaced.wait(.3))
                finally:
                    release_read.set()
                    reader.join(5)
                    if writer.ident is not None:
                        writer.join(5)
            self.assertTrue(replaced.is_set())
            self.assertEqual(service.status(run_id, 'web')['results'], ['updated'])

    def test_background_run_and_reconciliation_use_one_lease_and_one_archive(self):
        cases = [dict(id=key, title=key, session='desktop', desktop='observe',
                      steps='Inspect desktop', assertion='It is visible') for key in ('FIRST', 'SECOND')]
        cases[0]['desktop'] = 'interact'
        cases[1].update(fixture='release-image.png', steps='Open {sample}')
        fixture_path = '/home/fixture/Music/DeckLabReleaseSelftest/release-image.png'
        board = {'key': 'fixture', 'serial': 'fixture-serial', 'connection_id': 'generation'}
        proof = {'id': 'fixture-lease', 'generation': 1, 'token': 'fixture-proof'}
        png = 'iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+a31sAAAAASUVORK5CYII='
        with tempfile.TemporaryDirectory() as directory, automatic_flashing([]) as f:
            (Path(directory) / 'visual-cases.json').write_text(
                json.dumps({'gui_checks': cases, 'media_test_user': 'fixture'}))
            token, _ = f.grants.issue('device', 'fixture-serial')
            other, _ = f.grants.issue('device', 'fixture-serial')
            different_board, _ = f.grants.issue('device', 'another-serial')
            traced, release_case, worker_exited = (threading.Event() for _ in range(3))
            suite = visual_suites(directory)
            execute_run = suite._execute

            def track_worker(*args):
                try:
                    execute_run(*args)
                finally:
                    worker_exited.set()

            def execute(config, message, tools, assertion, *, on_event, on_frame):
                first = message == 'Inspect desktop'
                frame = {'id': 'fixture-frame' if first else 'second-frame', 'width': 1, 'height': 1}
                self.assertTrue(on_frame(frame, png))
                on_event(dict(tool='capture_desktop', phase='tool-end', step=0, ok=True,
                              frame=frame, replay_frame=frame['id'], decision='Inspect the current screen'))
                if first:
                    on_event(dict(tool='click_desktop', phase='tool-end', step=1, ok=True, frame_id=frame['id'],
                                  id='original-click-receipt', outcome='acknowledged', input={'x': 0, 'y': 0}))
                    traced.set()
                    self.assertTrue(release_case.wait(8))
                tools.desktop.screenshot = {'frame': frame, 'png_base64': png}
                return {'verdict': 'PASS', 'answer': 'Desktop is visible', 'tools': []}

            with (
                patch('decklab_core.control_server.BASE', directory),
                patch('decklab_core.device_agent.configuration', return_value=('docker', 'image', 'model', 'url', 'key')),
                patch('decklab_core.device_agent.BoardTools.selected_board', return_value=board),
                patch('decklab_core.visual_suites.runtime_state', return_value='ready'),
                patch('decklab_core.visual_suites.check_visual_model'),
                patch('decklab_core.visual_suites.collector_lease',
                      return_value={'ok': True, 'execution_lease': proof}) as collector,
                patch('decklab_core.visual_suites.prepare_samples',
                      return_value=({'release-image.png': fixture_path}, {})) as prepare,
                patch('decklab_core.visual_suites.DesktopTurn.open_reserved'),
                patch('decklab_core.visual_suites.DesktopTurn.close', return_value=True),
                patch.object(suite, '_execute', side_effect=track_worker),
                patch('decklab_core.visual_suites.run', side_effect=execute) as runner,
            ):
                code, catalog = api_request(f.url, '/api/visual-case-catalog', token)
                self.assertEqual(code, 200)
                ident = 'a' * 32
                request = dict(board, stage='desktop', run_id=ident, revision=catalog['revision'])
                path = '/api/visual-case-run'
                code, accepted = api_request(f.url, path, token, request)
                replay_path = '/api/visual-case-replay'
                query = {'run_id': ident, 'case_id': 'FIRST'}
                try:
                    self.assertEqual((code, accepted['state']), (202, 'running'))
                    self.assertTrue(traced.wait(3))
                    code, live = api_request(f.url, replay_path, other, query=query)
                    self.assertEqual((code, live['run_state'], live['result']), (200, 'running', {}))
                    self.assertEqual([step['tool'] for step in live['steps']], ['capture_desktop', 'click_desktop'])
                    self.assertEqual(live['steps'][1]['id'], 'original-click-receipt')
                    self.assertEqual(live['steps'][1]['frame_id'], 'fixture-frame')
                    self.assertEqual(live['frames'], {'fixture-frame': {'id': 'fixture-frame', 'width': 1, 'height': 1}})
                    self.assertEqual(api_request(f.url, replay_path, other, query=dict(query, case_id='SECOND'))[1]['steps'], [])
                    self.assertEqual(api_request(f.url, replay_path, different_board, query=query)[0], 404)
                    frame_url = f'{f.url}{replay_path}?run_id={ident}&case_id=FIRST&frame_id=fixture-frame&format=png'
                    with urlopen(Request(frame_url, headers={'Authorization': 'Bearer ' + other}), timeout=4) as reply:
                        self.assertEqual(reply.headers.get_content_type(), 'image/png')
                        self.assertEqual(reply.read(), b64decode(png))
                    self.assertEqual(api_request(f.url, path, other, query={'run_id': ident})[0], 404)
                    self.assertNotIn('case_turns', api_request(f.url, path, token, query={'run_id': ident})[1])
                    self.assertNotIn('case_turns', api_request(f.url, path, token, request)[1])
                    with patch('decklab_core.visual_suites.visual_suites', return_value=VisualSuites(directory)):
                        code, after_restart = api_request(f.url, replay_path, other, query=query)
                        self.assertEqual((code, after_restart['run_state']), (200, 'interrupted'))
                        self.assertEqual(after_restart['steps'], live['steps'])
                        self.assertEqual(after_restart['frames'], live['frames'])
                        code, capture = api_request(f.url, replay_path, other, query=dict(query, frame_id='fixture-frame'))
                        self.assertEqual((code, capture['png_base64']), (200, png))
                finally:
                    release_case.set()
                    self.assertTrue(worker_exited.wait(5))
                code, status = api_request(f.url, path, token, query={'run_id': ident})
                self.assertEqual(code, 200)
                self.assertEqual(status['state'], 'completed')
                self.assertTrue(status['lease_released'])
                self.assertEqual([result['verdict'] for result in status['results']], ['PASS', 'PASS'])
                self.assertNotIn(proof['token'], json.dumps(status))
                self.assertEqual(api_request(f.url, path, other, query={'run_id': ident})[0], 404)
                with patch('decklab_core.control_server.ControlHandler.agent_socket', Path(directory) / 'unused.sock'):
                    code, history = api_request(f.url, path, other, query={'serial': 'fixture-serial'})
                self.assertEqual(code, 200)
                self.assertEqual([(row['run_id'], row['case_ids']) for row in history['runs']],
                                 [(ident, ['FIRST', 'SECOND'])])
                self.assertEqual(api_request(f.url, path, different_board, query={'serial': 'fixture-serial'})[0], 403)
                self.assertEqual(api_request(f.url, '/api/visual-case-definition', other,
                    {'action': 'save', 'title': 'Denied', 'steps': 'observe', 'assertion': 'visible'})[0], 403)
                code, evidence = api_request(f.url, replay_path, other, query=query)
                self.assertEqual(code, 200)
                self.assertEqual(evidence['assertion'], 'It is visible')
                self.assertEqual(evidence['result']['verdict'], 'PASS')
                self.assertEqual(evidence['steps'][0]['decision'], 'Inspect the current screen')
                self.assertEqual(evidence['steps'], live['steps'])
                self.assertEqual(evidence['frames'], live['frames'])
                self.assertNotIn('png_base64', evidence)
                self.assertEqual(api_request(f.url, replay_path, different_board, query=query)[0], 404)
                self.assertEqual(api_request(f.url, replay_path, other, query=dict(query, frame_id='second-frame'))[0], 404)
                code, capture = api_request(f.url, replay_path, other, query=dict(query, frame_id='fixture-frame'))
                self.assertEqual((code, capture['png_base64']), (200, png))
                self.assertEqual(api_request(f.url, path, token, request)[1]['state'], 'completed')
                self.assertEqual(api_request(f.url, path, token, dict(request, case_id='SECOND'))[0], 409)
                self.assertEqual(runner.call_count, 2)
                prepare.assert_called_once()
                self.assertEqual(runner.call_args.args[1], 'Open ' + fixture_path)
                self.assertEqual([call.args[1] for call in collector.call_args_list],
                                 ['claim', 'renew', 'renew', 'release'])
                _, archive = api_request(f.url, '/api/device-agent/chats', f.token, query={'chat_id': ident})
                self.assertEqual(len(archive['turns']), 2)
                self.assertEqual(archive['visual_run_state'], 'completed')
                run_file = suite.root / ident / 'run.json'
                legacy = json.loads(run_file.read_bytes())
                self.assertEqual(set(legacy.pop('case_turns')), {'FIRST', 'SECOND'})
                suite._write(run_file.parent, legacy)
                self.assertEqual(api_request(f.url, replay_path, other, query=query), (200, evidence))

    def test_visual_replay_before_the_case_chat_is_created_has_no_evidence(self):
        with tempfile.TemporaryDirectory() as directory:
            suite = VisualSuites(directory)
            run_id = 'a' * 32
            run_dir = suite.root / run_id
            run_dir.mkdir(parents=True)
            case = dict(id='SCREEN', title='Desktop', session='desktop', steps='Inspect', assertion='Visible')
            suite._write(run_dir, {'principal': 'web', 'state': 'running', 'board': {'serial': 'fixture-serial'},
                'cases': [case], 'results': [], 'case_turns': {'SCREEN': 'b' * 32}})
            replay = suite.replay(run_id, 'SCREEN', 'fixture-serial')
            self.assertEqual(replay['run_state'], 'interrupted')
            self.assertEqual((replay['steps'], replay['frames'], replay['result']), ([], {}, {}))
            self.assertNotIn('case_turns', suite.status(run_id, 'web'))

    @unittest.skipUnless(importlib.util.find_spec('PIL'), 'optional desktop image dependency not installed')
    def test_registered_gnome_login_uses_reserved_desktop_and_never_exports_password(self):
        self.run_gnome_group('login')

    @unittest.skipUnless(importlib.util.find_spec('PIL'), 'optional desktop image dependency not installed')
    def test_combined_run_keeps_the_authenticated_desktop_and_one_archive(self):
        self.run_gnome_group('post-setup')

    @unittest.skipUnless(importlib.util.find_spec('PIL'), 'optional desktop image dependency not installed')
    def test_combined_run_stops_and_keeps_lease_when_desktop_input_is_unconfirmed(self):
        self.run_gnome_group('post-setup', unknown_input=True)

    def run_gnome_group(self, stage, unknown_input=False):
        serial, password = 'GRAPHICS-SN', 'synthetic-login-password'
        combined = stage == 'post-setup'
        actions = [('END-SESSION', 'logout-login'), ('OPEN-DESKTOP', 'sign-in'),
                   ('AUTH-FAIL', 'reject-password'), ('LOCK-SCREEN', 'lock-unlock')]
        cases = [dict(id=key, title=key, session='login', login_action=action, desktop='interact',
                      steps='Use the configured test account', assertion='Verify GNOME session')
                 for key, action in actions]
        if combined:
            cases.insert(0, dict(id='OPEN-MEDIA', title='Registered image', session='desktop', desktop='observe',
                                 fixture='release-image.png', steps='Open {sample}', assertion='Verify image'))
            cases.append(dict(id='SEE-DESKTOP', title='Desktop view', session='desktop', desktop='observe',
                              steps='View desktop', assertion='Verify desktop'))
        with tempfile.TemporaryDirectory() as directory, automatic_flashing([(serial, 'graphics')]) as f:
            _, adapter, _ = setup(f)
            device = f.manager.resolve('graphics')
            device.present = True
            device.board.connection = device
            board = dict(key=device.key, serial=serial, connection_id=device.connection_id)
            (Path(directory) / 'visual-cases.json').write_text(
                json.dumps({'gui_checks': cases, 'media_test_user': 'fixture'}))
            simulated = LoginDesktop(password)
            desktop = f.manager.desktop
            previous = desktop.book.boards[serial]
            pinned = dict(previous, engine='freerdp', certificate_sha256='a' * 64)
            desktop.provider_factory = simulated.open
            token = adapter.settings.token
            config = ('docker', 'image', 'model', 'url', 'key') if combined else None
            sample = '/home/fixture/Music/DeckLabReleaseSelftest/release-image.png'
            model_sessions = []
            finished = threading.Event()
            write = VisualSuites._write

            def observe_write(service, run_directory, record):
                write(service, run_directory, record)
                if record['state'] != 'running':
                    finished.set()

            def run_model(config, message, tools, assertion, *, on_event, on_frame):
                self.assertIsNone(tools.desktop.frame)
                self.assertEqual(simulated.session, '2')
                self.assertEqual(set(desktop.sessions), {tools.desktop.session_id})
                model_sessions.append(tools.desktop.session_id)
                tools.desktop.capture()
                tools.desktop.input_unconfirmed = unknown_input
                return {'verdict': 'PASS', 'answer': 'Desktop is visible'}

            with (
                tempfile.TemporaryFile() as port,
                patch.object(device, 'fd', port.fileno()),
                patch('decklab_core.control_server.BASE', directory),
                patch('decklab_core.device_agent.configuration', return_value=config),
                patch.object(VisualSuites, '_write', observe_write),
                patch('decklab_core.visual_suites.runtime_state', return_value='ready') as runtime,
                patch('decklab_core.visual_suites.check_visual_model'),
                patch('decklab_core.visual_suites.prepare_samples',
                      return_value=({'release-image.png': sample}, {})) as prepare,
                patch('decklab_core.visual_suites.run', side_effect=run_model) as runner,
                patch.object(desktop.setup, 'quick_config', return_value=(pinned, 'login')) as quick,
                patch.object(desktop.setup, 'identified'),
                patch('decklab_core.visual_suites.FixtureBoard.command', side_effect=simulated.command) as command,
            ):
                account_route = '/api/visual-login-account'
                account = dict(board, action='save', username='fixture', password=password)
                status, saved = api_request(f.url, account_route, f.token, account)
                self.assertEqual(status, 200)
                self.assertRegex(saved['revision'], r'^[a-f0-9]{64}$')
                self.assertEqual({key: value for key, value in saved.items() if key != 'revision'},
                                 {'username': 'fixture', 'password_saved': True, 'allow_mcp': False})
                self.assertEqual(api_request(f.url, account_route, token, query=board)[0], 403)
                self.assertEqual(api_request(f.url, account_route, token, account)[0], 403)
                self.assertEqual(api_request(f.url, account_route, f.token, query=board)[1], saved)
                self.assertEqual(api_request(f.url, '/api/desktop/reserved-input', f.token, board)[0], 404)
                _, catalogue = api_request(f.url, '/api/visual-case-catalog', f.token)
                run_id = 'b' * 32
                request = dict(board, stage=stage, run_id=run_id, revision=catalogue['revision'])
                path = '/api/visual-case-run'
                self.assertEqual(api_request(f.url, path, token, request)[0], 403)
                self.assertEqual(simulated.inputs, [])
                status, saved = api_request(f.url, account_route, f.token,
                                            dict(account, password='', allow_mcp=True,
                                                 expected_revision=saved['revision']))
                self.assertEqual(status, 200)
                self.assertTrue(saved['allow_mcp'])
                self.assertEqual(api_request(f.url, path, token, request)[0], 202)
                # Wait for the final archive write before closing the HTTP fixture.
                completed = finished.wait(30)
                status, result = api_request(f.url, path, token, query={'run_id': run_id})
                self.assertEqual(status, 200, result)
                self.assertTrue(completed, result)
                self.assertEqual(result['state'], 'failed' if unknown_input else 'completed', result)
                outcomes = [('AUTH-FAIL', 'PASS'), ('OPEN-DESKTOP', 'PASS'), ('LOCK-SCREEN', 'PASS'), ('END-SESSION', 'PASS')]
                if combined:
                    outcomes += [('OPEN-MEDIA', 'INCONCLUSIVE' if unknown_input else 'PASS')]
                    if not unknown_input:
                        outcomes += [('SEE-DESKTOP', 'PASS')]
                self.assertEqual([(row['id'], row['verdict']) for row in result['results']], outcomes)
                self.assertIs(result['lease_released'], not unknown_input)
                status, lease = api_request(f.url, '/api/input-owner', f.token, query=dict(board, scope='board'))
                self.assertEqual(status, 200)
                if unknown_input:
                    self.assertEqual(lease['input_owner']['id'], result['lease']['id'])
                else:
                    self.assertIsNone(lease['input_owner'])
                self.assertTrue(result['login']['desktop_cleanup_confirmed'])
                self.assertEqual(result['login']['boot_id'], simulated.boot)
                self.assertEqual(simulated.session, '2')
                self.assertFalse(desktop.sessions)
                self.assertEqual(quick.call_count, 3)
                self.assertTrue(all(call.kwargs['system_login'] for call in quick.call_args_list))
                if combined:
                    self.assertEqual(result['login']['desktop_handoff'], {'boot_id': simulated.boot, 'session': '2'})
                    release = result['release_identity']
                    self.assertEqual(release['before'], dict(package_set_sha256='1' * 64,
                                                            kernel_release='1.2.3-fixture', boot_id=simulated.boot))
                    self.assertEqual(command.call_args_list[0].args[1], 'verify-release-before')
                    runtime.assert_called_once()
                    prepare.assert_called_once()
                    self.assertEqual(prepare.call_args.kwargs['expected_session'], (simulated.boot, '2'))
                    self.assertEqual(runner.call_args_list[0].args[1], 'Open ' + sample)
                    self.assertEqual(len(set(model_sessions)), 1)
                    if unknown_input:
                        self.assertEqual(result['stopped_at'], 'OPEN-MEDIA')
                        self.assertTrue(result['results'][-1]['input_unconfirmed'])
                        self.assertNotIn('after', release)
                    else:
                        self.assertEqual(command.call_args_list[-1].args[1], 'verify-release-after')
                        self.assertEqual(release['after'], release['before'])
                else:
                    runtime.assert_not_called()
                    runner.assert_not_called()
                _, archive = api_request(f.url, '/api/device-agent/chats', f.token, query={'chat_id': run_id})
                self.assertEqual(len(archive['turns']), len(outcomes))
                self.assertEqual(sum(event['tool'] == 'login_secret'
                                     for turn in archive['turns'] for event in turn['events']), 4)
                self.assertNotIn(password, json.dumps([result, archive]))
                self.assertNotIn(simulated.inputs[0], json.dumps([result, archive]))
                for turn in archive['turns'][:4]:
                    frames = {event['replay_frame'] for event in turn['events'] if 'replay_frame' in event}
                    secret = next(event for event in turn['events'] if event['tool'] == 'login_secret')
                    after_secret = turn['events'][turn['events'].index(secret) + 1]
                    self.assertIn(secret['frame_id'], frames)
                    self.assertEqual(after_secret['tool'], 'press_desktop_key')
                    self.assertNotIn(after_secret['frame_id'], frames)
                self.assertEqual(simulated.inputs[1:], [password] * 3)
                self.assertEqual(result['results'][0]['input_observations'][0]['image'], 'AUTH-FAIL-before-1.png')
                image_url = f'{f.url}/api/visual-case-screenshot?run_id={run_id}&case_id=AUTH-FAIL&before=1'
                with urlopen(Request(image_url, headers={'Authorization': 'Bearer ' + token}), timeout=4) as response:
                    self.assertEqual(response.headers.get_content_type(), 'image/png')
                    self.assertTrue(response.read().startswith(b'\x89PNG\r\n\x1a\n'))
                self.assertEqual(api_request(f.url, account_route, f.token, dict(board, action='remove'))[1],
                                 {'username': '', 'password_saved': False, 'allow_mcp': False, 'revision': ''})


class LoginDesktop:
    # Model the board and GDM transitions while exercising real HTTP authorization and task receipts.
    boot = '532b7230-da14-4e52-a398-508ae2ce0641'
    colors = {'picker': 35, 'prompt': 75, 'denied': 115, 'desktop': 205,
              'locked': 135, 'unlock': 175, 'logout': 125, 'confirm': 165, 'closed': 0}

    def __init__(self, password):
        self.password, self.phase = password, 'closed'
        self.inputs = []
        self.session, self.sessions = '', 0

    def open(self, config):
        self.phase = 'picker'
        return self

    def close(self):
        self.phase = 'closed'

    def screenshot(self):
        from PIL import Image

        stream = BytesIO()
        value = self.colors[self.phase]
        Image.new('RGB', (40, 30), (value,) * 3).save(stream, format='PNG')
        return {'png_base64': b64encode(stream.getvalue()).decode(), 'generation': 'current-display'}

    def input(self, request):
        if request['action'] == 'secret':
            assert self.phase in ('prompt', 'unlock')
            self.inputs.append(request['text'])
        elif request['keys'] == ['Return']:
            if self.phase == 'picker':
                self.phase = 'prompt'
            elif self.phase == 'confirm':
                self.session, self.phase = '', 'closed'
            elif self.inputs[-1] != self.password:
                self.phase = 'denied'
            elif self.phase == 'unlock':
                self.phase = 'desktop'
            else:
                self.sessions += 1
                self.session, self.phase = str(self.sessions), 'desktop'
        else:
            self.phase = {('Super_L', 'l'): 'locked', ('Escape',): 'unlock', ('Tab',): 'confirm'}[
                tuple(request['keys'])]
        return {'ok': True}

    def command(self, script, label):
        if label in ('verify-release-before', 'verify-release-after'):
            return '1' * 64 + '  -\n1.2.3-fixture\n' + self.boot + '\n'
        if label == 'gnome-desktop-ready':
            return 'b true'
        if label == 'gnome-logout':
            self.phase = 'logout'
            return ''
        if label == 'gnome-journal-cursor':
            return '{"__CURSOR":"before"}'
        if label == 'gnome-password-rejected':
            return json.dumps(dict(__CURSOR='after', MESSAGE='pam_unix(gdm-password:auth): '
                                    'authentication failure; user=fixture'))
        assert label == 'gnome-session-state'
        prefix = self.boot + '\n1000\n{"data":[["/org/freedesktop/Accounts/User1000"]]}\n'
        if self.session:
            locked = 'yes' if self.phase in ('locked', 'unlock') else 'no'
            return prefix + f'Id={self.session}\nName=fixture\nRemote=yes\nClass=user\nType=wayland\nActive=yes\nLockedHint={locked}\n'
        if self.phase != 'closed':
            return prefix + 'Id=greeter\nName=Debian-gdm\nRemote=yes\nClass=greeter\nType=wayland\nActive=yes\n'
        return prefix
