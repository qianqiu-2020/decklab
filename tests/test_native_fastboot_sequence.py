"""Exercise an owner HTTP request through the real Go journal and a fake USB process."""
from contextlib import contextmanager, nullcontext
import base64
import copy
import hashlib
import json
import os
from pathlib import Path
import sys
import tempfile
import time
import unittest
from unittest import mock

from decklab_core.collector_runtime import station_lock, station_registry
from decklab_core.fastboot_examples import FILENAME as EXAMPLES_FILENAME, load_examples, stage_examples
from decklab_core.flash_runner import LocalFlashExecutor
from decklab_core.native_flash_sequence import _edit, parse_script, public_step, retained_payload, workspace_catalogue
from decklab_core.tasks import TaskError
from test_connection_access import api_request
from test_flash_discovery_integration import automatic_flashing


GATEWAY = os.environ.get('DECKLAB_TEST_NATIVE_GATEWAY')
FAKE_HELPER = '''
import hashlib
import json
from pathlib import Path
import sys
import time

assert sys.argv[1] == 'fastboot-sequence'
request = json.loads(Path(sys.argv[-1]).read_text())
selector = request['device']
gate = Path(__file__).with_suffix('.release')
for _ in range(100):
    if gate.exists():
        break
    time.sleep(.025)
for index, value in enumerate(request['steps'], 1):
    kind = 'download' if 'download' in value else 'wait-usb' if 'wait_usb' in value else 'command'
    step = dict(step=index, operation=kind, selector=selector, state='running')
    if kind == 'download':
        file = value['download']
        data = Path(file['path']).read_bytes()
        assert file['size'] == len(data) and file['sha256'] == hashlib.sha256(data).hexdigest()
        step['artifact'] = file
    elif kind == 'wait-usb':
        step['expected'] = value['wait_usb']
    else:
        step['command'] = value['command']
    print(json.dumps(dict(event='sequence-step', result=step)), flush=True)
    step.update(state='completed', elapsed_ms=12)
    if kind == 'wait-usb':
        selector = dict(selector, usb_address=8)
        step['observed_selector'] = selector
    elif kind == 'command':
        step['reply'] = 'fixture reply'
    print(json.dumps(dict(event='sequence-step', result=step)), flush=True)
print(json.dumps(dict(event='result', result=dict(steps_completed=len(request['steps']), final_device=selector))))
'''


class FastbootSequenceTests(unittest.TestCase):
    def test_internal_example_can_be_copied_once_and_keeps_the_maintainer_board_scope(self):
        data = b'fixture payload'
        checksum = hashlib.sha256(data).hexdigest()
        script = 'fastboot stage fixture.bin\nfastboot continue'
        fixture = {'version': 1, 'examples': [{'id': 'test', 'name': 'Fixture', 'description': 'RAM test',
            'script': script, 'files': {'fixture.bin': {'base64': base64.b64encode(data).decode(), 'sha256': checksum}}}]}
        with tempfile.TemporaryDirectory() as folder:
            root = Path(folder)
            source, presets = root / 'examples.json', root / 'fastboot-sequences.json'
            source.write_text(json.dumps(fixture))
            (root / 'release-edition.txt').write_text('community')
            with self.assertRaisesRegex(ValueError, 'internal release'):
                stage_examples(root, source)
            (root / 'release-edition.txt').write_text('internal')
            stage_examples(root, source)
            loaded = load_examples(root)
            artifacts = mock.Mock()
            artifacts.recovery_claim_locks.return_value = nullcontext()
            artifacts.create.return_value = {'id': 'a' * 24}
            artifacts.get.return_value = {'serial': 'FIXTURE', 'state': 'ready', 'direction': 'upload',
                                          'size': len(data), 'sha256': checksum}
            actor = 'shared-agent/' + 'b' * 16
            request = {'action': 'sequence-save', 'example_id': 'test', 'serial': 'FIXTURE'}
            with mock.patch('decklab_core.native_flash_sequence.load_examples', return_value=loaded):
                catalogue = _edit(artifacts, presets, {'action': 'sequence-list'}, actor, actor).payload
                self.assertEqual(catalogue['examples'][0]['files'], ['fixture.bin'])
                self.assertEqual(catalogue['presets'], [])
                created = _edit(artifacts, presets, request, actor, actor).payload['preset']
                repeated = _edit(artifacts, presets, request, actor, actor).payload['preset']
                self.assertEqual(created, repeated)
            self.assertEqual(created['script'], script)
            self.assertEqual(created['owner'], actor)
            artifacts.create.assert_called_once_with('upload', 'fixture.bin', len(data), actor, 'FIXTURE')
            artifacts.seal.assert_called_once_with('a' * 24, actor, expected_sha256=checksum)
            fixture['examples'][0]['script'] += '\nfastboot erase rootfs'
            (root / EXAMPLES_FILENAME).write_text(json.dumps(fixture))
            with self.assertRaisesRegex(ValueError, 'diagnostic program'):
                load_examples(root)

    def test_script_requires_explicit_usb_and_file_steps(self):
        artifact = 'b' * 24
        steps, commands = parse_script(f'# example\ngetvar:version-IC\ndownload {artifact}\ncontinue\nwait-usb 0x1001 spl 30')
        self.assertEqual(steps[1], {'artifact_id': artifact})
        self.assertEqual(steps[-1]['wait_usb'], {'product_id': 0x1001, 'version_ic': 'spl', 'stage': 'spl',
                                                 'seconds': 30, 'stages': ['spl']})
        self.assertNotIn('#', commands)
        for script in ('download:00000020', 'download /tmp/file', 'stage /tmp/file',
                       'wait-usb 1001 spl', 'getvar:version-IC\nwait-usb 1001 spl 0'):
            with self.subTest(script=script), self.assertRaises(TaskError):
                parse_script(script)

    def test_named_stage_uses_the_workspace_attachment_and_cli_continue(self):
        script = 'fastboot stage "factory/boot test.itb"\nfastboot continue'
        files = {'factory/boot test.itb': 'a' * 24}
        self.assertEqual(parse_script(script, files), ([{'artifact_id': 'a' * 24}, {'command': 'continue'}], script))
        with self.assertRaisesRegex(TaskError, '第 1 行'):
            parse_script(script, {})

    def test_replacing_a_file_revises_the_preset_and_keeps_the_script(self):
        with tempfile.TemporaryDirectory() as folder:
            path = Path(folder) / 'fastboot-sequences.json'
            artifacts = mock.Mock()
            artifacts.recovery_claim_locks.return_value = nullcontext()
            artifacts.get.return_value = {'state':'ready', 'direction':'upload', 'size':9, 'sha256':'a' * 64}
            first, second = 'b' * 24, 'c' * 24
            script = 'fastboot stage boot.itb\nfastboot continue'
            definition = {'action':'sequence-save', 'name':'My boot', 'script':script}
            original = _edit(artifacts, path, {**definition, 'files':{'boot.itb':first}}).payload['preset']
            self.assertTrue(retained_payload(Path(folder) / 'artifacts', first))
            updated = _edit(artifacts, path, {**definition, 'id':original['id'], 'revision':original['revision'],
                                            'files':{'boot.itb':second}}).payload['preset']
            self.assertNotEqual(updated['revision'], original['revision'])
            self.assertEqual(updated['script'], script)
            self.assertEqual(parse_script(updated['script'], updated['files'])[0][0], {'artifact_id':second})
            self.assertTrue(retained_payload(Path(folder) / 'artifacts', second))
            self.assertFalse(retained_payload(Path(folder) / 'artifacts', first))

    def test_workspace_directories_keep_same_relative_names_in_separate_sequences(self):
        with tempfile.TemporaryDirectory() as folder:
            root = Path(folder)
            artifacts = mock.Mock()
            artifacts.recovery_claim_locks.return_value = nullcontext()
            artifacts.get.return_value = {'state':'ready', 'direction':'upload', 'size':9, 'sha256':'a' * 64}
            relative = 'factory/loader.itb'
            presets = []
            for name, artifact in [('Board A', 'a' * 24), ('Board B', 'b' * 24)]:
                presets.append(_edit(artifacts, root / 'fastboot-sequences.json', {
                    'action':'sequence-save', 'name':name, 'script':f'fastboot stage {relative}',
                    'files':{relative:artifact},
                }).payload['preset'])
            members, directories = workspace_catalogue(root / 'artifacts', '')
            self.assertEqual(members, {'a' * 24, 'b' * 24})
            self.assertEqual([item['id'] for item in directories], [item['id'] for item in presets])
            self.assertEqual([item['files'] for item in directories], [[relative], [relative]])
            self.assertEqual(workspace_catalogue(root / 'artifacts', None), (members, []))

    def test_cached_serial_cannot_verify_another_generation_or_bootrom(self):
        from decklab_core.flash_discovery import serial_evidence

        row = {'serial': 'BOARD-01', 'generation': 'a' * 24}
        proof = {'serial': row['serial'], 'source': 'eeprom', 'verified': True,
                 'target_generation': row['generation']}
        data = {'mode': 'loader', 'serial_evidence': proof}
        self.assertEqual(serial_evidence(row, data, current=True), proof)
        for target, document, current in ((row, data, False), (row, dict(data, mode='bootrom'), True),
                                          (dict(row, generation='b' * 24), data, True)):
            evidence = serial_evidence(target, document, current=current)
            self.assertEqual((evidence['source'], evidence['verified']), ('board-binding', False))

    @unittest.skipUnless(GATEWAY, 'set native gateway under test')
    def test_browser_can_list_copy_and_delete_a_bundled_template_with_its_tab_identity(self):
        @contextmanager
        def open_registry(base):
            with station_lock(base) as guard, station_registry(guard, gateway=Path(GATEWAY)) as registry:
                yield registry

        data = b'fixture payload'
        example = {'id': 'test', 'name': 'Fixture', 'description': 'RAM test',
                   'script': 'fastboot stage fixture.bin\nfastboot continue',
                   'files': {'fixture.bin': (data, hashlib.sha256(data).hexdigest())}}
        env = {key: value for key, value in os.environ.items() if not key.startswith(('DECKLAB_', 'SERIALD_'))}
        with mock.patch.dict(os.environ, {**env, 'DECKLAB_REGISTRY_OWNER': 'go'}, clear=True), automatic_flashing(
                open_registry=open_registry) as fixture, mock.patch(
                    'decklab_core.native_flash_sequence.load_examples', return_value={'test': example}):
            def api(action, **payload):
                return api_request(fixture.url, '/api/flash-target', fixture.token,
                                   payload={'action': action, 'client_id': 'browser-tab-1', **payload})

            status, result = api('sequence-list')
            self.assertEqual(status, 200, result)
            self.assertEqual([row['id'] for row in result['examples']], ['test'])
            status, result = api('sequence-save', example_id='test')
            self.assertEqual(status, 200, result)
            preset = result['preset']
            self.assertEqual(preset['script'], example['script'])
            self.assertEqual(api('sequence-list')[1]['presets'], [preset])
            self.assertEqual(api('sequence-list', target_id='unrelated')[0], 400)
            self.assertEqual(api('sequence-delete', id=preset['id'], revision=preset['revision'])[0], 200)
            self.assertEqual(api('sequence-list')[1]['presets'], [])

    @unittest.skipUnless(GATEWAY, 'set native gateway under test')
    def test_sequence_is_pinned_replayed_and_archived(self):
        @contextmanager
        def open_registry(base):
            with station_lock(base) as guard, station_registry(guard, gateway=Path(GATEWAY)) as registry:
                yield registry

        env = {key: value for key, value in os.environ.items() if not key.startswith(('DECKLAB_', 'SERIALD_'))}
        with mock.patch.dict(os.environ, {**env, 'DECKLAB_REGISTRY_OWNER': 'go'}, clear=True), automatic_flashing(
                open_registry=open_registry) as fixture:
            def api(route, payload=None, query=None):
                return api_request(fixture.url, route, fixture.token, payload, query)

            root = fixture.manager.artifacts.root.parent
            helper = root / 'fastboot_fixture.py'
            helper.write_text(FAKE_HELPER, encoding='utf-8')
            fixture.manager.flash_discovery_argv = (sys.executable, str(helper))
            fixture.executor.features = lambda argv: {'custom_fastboot_sequence': True,
                'eeprom_identity_supported': False, 'stream_flash_extended': False, 'k3_usb_speed_supported': False}
            segments = []

            def fastboot_sequence(argv, device, steps, check, *, on_event):
                # DeckLab runs wait-usb itself: after the first segment's
                # continue, the board enumerates again at the same port as SPL.
                segments.append([step.get('command') or 'download' for step in steps])
                result = LocalFlashExecutor(root / 'flashing').fastboot_sequence(argv, device, steps, check,
                                                                                 on_event=on_event)
                loader = copy.deepcopy(fixture.executor.candidates[0])
                loader['device']['usb_address'] = 8
                loader['identity']['version-IC'] = 'spacemit,k3'
                fixture.executor.candidates = [loader]
                return result

            fixture.executor.fastboot_sequence = fastboot_sequence
            code, response = api('/api/flash-discover')
            self.assertEqual(code, 200, response)
            target, = response['targets']
            self.assertTrue(target['custom_fastboot_sequence'], target)
            scope = {key: target[key] for key in ('target_id', 'target_generation')}

            payload = b'fixture binary'
            code, response = api('/api/image-workspace', {'action':'stage', 'name':'loader.bin', 'size':len(payload)})
            self.assertEqual(code, 200, response)
            file_id = response['artifact']['id']
            self.assertEqual(api('/api/artifact-append', {'id':file_id, 'offset':0,
                'data_b64':base64.b64encode(payload).decode()})[0], 200)
            self.assertEqual(api('/api/artifact-seal', {'id':file_id})[0], 200)
            code, response = api('/api/flash-target', {'action':'sequence-save', 'name':'Debug loader',
                'files':{'factory/loader.bin':file_id},
                'script':'fastboot getvar version-IC\nfastboot stage factory/loader.bin\nfastboot continue\nwait-usb 1001 spl'})
            self.assertEqual(code, 200, response)
            self.assertEqual(response['preset']['files'], {'factory/loader.bin':file_id})
            preset = {key: response['preset'][key] for key in ('id', 'revision')}
            data = {'action':'sequence-run', **scope, **preset, 'request_id':'fixture-fastboot-001'}
            code, response = api('/api/flash-target', data)
            self.assertEqual(code, 202, response)
            task_id = response['task']['id']
            code, response = api('/api/flash-target', {'action':'sequence-save', 'name':'Read only', 'script':'getvar:version-IC'})
            self.assertEqual(code, 200, response)
            other = {key: response['preset'][key] for key in ('id', 'revision')}
            code, response = api('/api/flash-target', {**data, **other, 'request_id':'competing-sequence-01'})
            self.assertEqual(code, 423, response)
            helper.with_suffix('.release').touch()
            for _ in range(100):
                code, response = api('/api/task', query={'id':task_id})
                self.assertEqual(code, 200, response)
                if response['task']['state'] != 'running':
                    break
                time.sleep(.025)
            self.assertEqual(response['task']['state'], 'completed', response)
            self.assertEqual(response['task']['result']['steps_completed'], 4)
            self.assertEqual(api('/api/flash-target', data)[1]['task']['id'], task_id)
            self.assertEqual(api('/api/flash-target', dict(data, target_generation='f' * 24))[0], 409)
            self.assertEqual(api('/api/task', query={'request_id':data['request_id'], 'target_id':scope['target_id']})[1]['task']['id'], task_id)
            code, response = api('/api/flash-events', query={'id':task_id})
            self.assertEqual(code, 200, response)
            self.assertNotIn(str(root), str(response))
            receipts = [event for event in response['events'] if event['event'] == 'sequence-step' and event['status'] == 'completed']
            self.assertEqual(receipts[1]['artifact']['sha256'], hashlib.sha256(payload).hexdigest())
            self.assertEqual(receipts[2]['command'], 'continue')
            self.assertEqual(receipts[-1]['observed_selector']['usb_address'], 8)
            self.assertEqual((receipts[-1]['step'], receipts[-1]['step_kind'], receipts[-1]['observed_stage']),
                             (4, 'wait-usb', 'spl'))
            self.assertEqual(segments, [['getvar:version-IC', 'download', 'continue']])
            self.assertEqual(fixture.manager.artifacts.get(file_id)['state'], 'ready')
            fixture.manager.artifacts.expire(now=time.time() + 8 * 86400)
            self.assertEqual(fixture.manager.artifacts.get(file_id)['state'], 'ready')
            self.assertEqual(api('/api/flash-target', {'action':'sequence-delete', **preset})[0], 200)
            self.assertEqual(api('/api/flash-target', data)[1]['task']['id'], task_id)
            fixture.manager.artifacts.expire(now=time.time() + 8 * 86400)
            self.assertEqual(fixture.manager.artifacts.get(file_id)['state'], 'expired')

    @unittest.skipUnless(GATEWAY, 'set native gateway under test')
    def test_failed_read_only_sequence_archives_executor_step(self):
        @contextmanager
        def open_registry(base):
            with station_lock(base) as guard, station_registry(guard, gateway=Path(GATEWAY)) as registry:
                yield registry

        def fail(argv, device, steps, check, *, on_event):
            command, = steps
            on_event(public_step(dict(command, operation='command', step=1, state='running')))
            on_event(public_step(dict(command, operation='command', step=1, state='failed', elapsed_ms=9,
                                      error='FAIL: Variable not implemented')))
            on_event({'event': 'executor-error', 'code': 'protocol-failed'})
            raise TaskError('protocol-failed', 502)

        env = {key: value for key, value in os.environ.items() if not key.startswith(('DECKLAB_', 'SERIALD_'))}
        with mock.patch.dict(os.environ, {**env, 'DECKLAB_REGISTRY_OWNER': 'go'}, clear=True), automatic_flashing(
                open_registry=open_registry) as fixture:
            fixture.executor.fastboot_sequence = fail
            fixture.executor.features = lambda argv: {'custom_fastboot_sequence': True,
                'eeprom_identity_supported': False, 'stream_flash_extended': False, 'k3_usb_speed_supported': False}

            def api(route, payload=None, query=None):
                code, result = api_request(fixture.url, route, fixture.token, payload, query)
                self.assertIn(code, (200, 202), result)
                return result

            target, = api('/api/flash-discover')['targets']
            self.assertEqual(target['serial_evidence']['source'], 'none')
            preset = api('/api/flash-target', {'action': 'sequence-save', 'name': 'Read',
                                              'script': 'fastboot getvar serialno'})['preset']
            request = {'action': 'sequence-run', 'request_id': 'fixture-read-failure',
                       'target_id': target['target_id'], 'target_generation': target['target_generation'],
                       'id': preset['id'], 'revision': preset['revision']}
            task_id = api('/api/flash-target', request)['task']['id']
            for _ in range(100):
                task = api('/api/task', query={'id': task_id})['task']
                if task['state'] != 'running':
                    break
                time.sleep(.025)
            self.assertEqual((task['state'], task['outcome']), ('failed', 'not-issued'), task)
            flash = task['flash']
            self.assertEqual((flash['storage_writes'], flash['write_result']), ('none', 'not-started'))
            self.assertEqual(flash['failure']['code'], 'protocol-failed')
            self.assertIn('Variable not implemented', task['error'])
            step, = flash['step_receipts']
            self.assertEqual(step, dict(step=1, operation='command', command='getvar:serialno', state='failed',
                                        error='FAIL: Variable not implemented', elapsed_ms=9))
            event = api('/api/flash-events', query={'id': task_id})['events'][1]
            self.assertEqual((event['step_kind'], event['status'], event['step_elapsed_ms'], event['error']),
                             (step['operation'], step['state'], step['elapsed_ms'], step['error']))
            self.assertEqual(api('/api/flash-target', request)['task']['flash'], flash)
