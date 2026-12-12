"""Agent client regressions: fake HTTP/SSH streams; shell tests use local builtins only."""
import base64
import contextlib
import http.client
import io
import json
import os
import select
import shutil
import shlex
import signal
import sys
import subprocess
import tempfile
import hashlib
from pathlib import Path
import unittest
from unittest import mock

import decklabctl as ctl


NONCE = '0123456789abcdef01234567'


def response(data):
    return io.BytesIO(json.dumps(data).encode())


class ClientTests(unittest.TestCase):
    def test_client_marker_never_overrides_explicit_terminal_control(self):
        client = ctl.Client('http://example.test')
        with mock.patch.object(ctl, 'urlopen', side_effect=lambda *args, **kwargs: response({})) as send:
            client.request('/api/session')
            client.client_id = 'mcpc-' + 'a' * 16
            client.request('/api/task-start', payload={})
            client.request('/api/session-send', payload={'client_id': 'controller'})
            client.request('/api/session', query={'client_id': 'controller'})
            self.assertEqual([call.args[0].get_header('X-decklab-client-id') for call in send.call_args_list],
                             [None, client.client_id, None, None])

    def test_http_423_keeps_the_blocking_task_id(self):
        import urllib.error
        blocker = 'c' * 24
        detail = json.dumps({'ok': False, 'error': 'board operation or recovery hold is active',
                             'blocking_task_id': blocker}).encode()
        failure = urllib.error.HTTPError('http://127.0.0.1:8898/api/input-release', 423, 'Locked', {},
                                         io.BytesIO(detail))
        with mock.patch.object(ctl, 'urlopen', side_effect=failure):
            with self.assertRaises(ctl.ClientError) as raised:
                ctl.Client('http://127.0.0.1:8898').post('/api/input-release', scope='board')
        self.assertEqual((raised.exception.status, raised.exception.blocking_task_id), (423, blocker))
        self.assertIn('blocking task ' + blocker, str(raised.exception))

    def test_unidentified_selection_pins_regular_reads_and_raw_input_to_connection(self):
        client = ctl.Client('http://127.0.0.1:8898', token='grant')
        with mock.patch.object(ctl, 'urlopen', side_effect=[
                response({'devices': [{'key': 'pending', 'serial': '', 'connection_id': 'attachment-1'}]}),
                response({'ok': True}), response({'ok': True})]) as request:
            client.select('pending')
            client.get('/api/session', sid='serial', off=0)
            self.assertIn('connection_id=attachment-1', request.call_args.args[0].full_url)
            client.post('/api/session-send', sid='serial', data='help\r')
            sent = json.loads(request.call_args.args[0].data)
            self.assertEqual(sent['connection_id'], 'attachment-1')
            self.assertNotIn('serial', sent)

    def test_piped_json_preserves_unicode_under_legacy_output_encoding(self):
        for failed in (False, True):
            script = ("from unittest.mock import patch\nimport decklabctl as c\n"
                      "with patch.object(c, 'urlopen', side_effect=AssertionError('unexpected network')):\n"
                      + ("    with patch.object(c.Client, 'request', side_effect=c.ClientError('连接失败')):\n"
                         if failed else "    with patch.object(c.Client, 'request', return_value={'message':'中文'}):\n")
                      + "        raise SystemExit(c.main(['capabilities']))\n")
            result = subprocess.run([sys.executable, '-c', script],
                cwd=Path(__file__).resolve().parents[1],
                env=dict(os.environ, PYTHONIOENCODING='ascii', PYTHONUTF8='0'),
                capture_output=True, timeout=10)
            self.assertEqual(result.returncode, 1 if failed else 0, result.stderr)
            payload = json.loads(result.stdout.decode('utf-8'))
            self.assertEqual(payload['error' if failed else 'message'], '连接失败' if failed else '中文')

    def test_foreground_task_wait_polls_one_id_and_returns_collector_result(self):
        client = mock.Mock()
        client.get.side_effect = [{'task': {'id': 'copy', 'state': 'running'}},
            {'task': {'id': 'copy', 'state': 'completed', 'result': {'size': 3, 'sha256': 'digest'}}}]
        with mock.patch.object(ctl.time, 'sleep'):
            result = ctl.wait_task(client, {'task': {'id': 'copy', 'state': 'queued'}})
        self.assertEqual(result, {'size': 3, 'sha256': 'digest', 'task_id': 'copy'})
        self.assertEqual(client.get.call_args_list, [mock.call('/api/task', id='copy')] * 2)
        client.post.assert_not_called()

    def test_wait_failure_reports_id_without_replaying_or_cancelling_task(self):
        for failure in (ctl.ClientError('offline'), {'task': {'id': 'different', 'state': 'completed'}}):
            client = mock.Mock()
            if isinstance(failure, Exception):
                client.get.side_effect = failure
            else:
                client.get.return_value = failure
            with mock.patch.object(ctl.time, 'sleep'), self.assertRaisesRegex(ctl.ClientError, 'Task original:'):
                ctl.wait_task(client, {'task': {'id': 'original', 'state': 'running'}})
            client.post.assert_not_called()

    def test_interrupt_requests_cancel_for_original_task_and_reports_uncertain_result(self):
        for failed in (False, True):
            client = mock.Mock()
            if failed:
                client.post.side_effect = ctl.ClientError('offline')
            with mock.patch.object(ctl.time, 'sleep', side_effect=KeyboardInterrupt), \
                    self.assertRaisesRegex(ctl.ClientError, 'Interrupted task original:') as error:
                ctl.wait_task(client, {'task': {'id': 'original', 'state': 'running'}})
            client.post.assert_called_once_with('/api/task-cancel', id='original')
            self.assertIn('unconfirmed' if failed else 'requested', str(error.exception))

    def test_foreground_upload_and_copy_share_background_submission(self):
        client, destination = mock.Mock(), mock.Mock()
        destination.key, destination.serial, destination.connection_id = 'other', 'SN-2', 'other-generation'
        with mock.patch.object(ctl, 'wait_task', return_value={'ok': True}) as wait, \
                mock.patch.object(ctl, 'stage_upload_task', return_value={'task': {'id': 'upload'}}) as stage:
            ctl.file_put(client, 'local', '/target', True)
            stage.assert_called_once_with(client, 'local', '/target', True, channel=None)
            wait.assert_called_once_with(client, {'task': {'id': 'upload'}})
        with mock.patch.object(ctl, 'wait_task', return_value={'ok': True}):
            ctl.file_copy(client, destination, '/source', '/target')
        client.post.assert_called_once_with('/api/task-start', kind='file-copy',
            connection_id=client.connection_id, to_key='other', to_serial='SN-2',
            to_connection_id='other-generation', path='/source', to_path='/target', overwrite=False)

    def test_foreground_download_rejects_existing_local_target_before_submitting(self):
        with tempfile.TemporaryDirectory() as directory:
            target = Path(directory) / 'existing'; target.write_bytes(b'original')
            client = mock.Mock()
            with self.assertRaisesRegex(ctl.ClientError, 'already exists'):
                ctl.file_get(client, '/source', target)
            client.post.assert_not_called()

    def test_background_upload_stages_bounded_chunks_before_task_and_never_replays_lost_start(self):
        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory) / 'source.bin'
            data = b'x' * (1024 * 1024 + 17)
            path.write_bytes(data)
            for lost in (False, True):
                client = mock.Mock(connection_id='generation')
                received = bytearray()
                def post(route, **payload):
                    if route == '/api/artifact-create':
                        return {'artifact': {'id': 'stage'}}
                    if route == '/api/artifact-append':
                        self.assertEqual(payload['offset'], len(received))
                        chunk = base64.b64decode(payload['data_b64'], validate=True)
                        self.assertLessEqual(len(chunk), 1024 * 1024)
                        received.extend(chunk)
                        return {'artifact': {'received': len(received)}}
                    if route == '/api/artifact-seal':
                        return {'artifact': {'size': len(received), 'sha256': hashlib.sha256(received).hexdigest()}}
                    if route == '/api/task-start':
                        self.assertEqual(bytes(received), data)
                        if lost:
                            raise ctl.ClientError('lost response')
                        return {'task': {'id': 'upload-task'}}
                    self.fail('unexpected request: ' + route)
                client.post.side_effect = post
                if lost:
                    with self.assertRaises(ctl.ClientError):
                        ctl.stage_upload_task(client, path, '/target', True)
                else:
                    self.assertEqual(ctl.stage_upload_task(client, path, '/target', True)['task']['id'], 'upload-task')
                client.post.assert_called_with('/api/task-start', kind='file-upload', artifact_id='stage',
                                              path='/target', overwrite=True, connection_id='generation')

    def test_corrupted_staging_is_deleted_without_starting_upload(self):
        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory) / 'empty'
            path.write_bytes(b'')
            client = mock.Mock()
            client.post.side_effect = [{'artifact': {'id': 'stage'}},
                                       {'artifact': {'size': 0, 'sha256': 'bad'}}, {'ok': True}]
            with self.assertRaisesRegex(ctl.ClientError, 'SHA-256'):
                ctl.stage_upload_task(client, path, '/target')
            client.post.assert_called_with('/api/artifact-delete', id='stage')
            self.assertFalse(any(call.args[0] == '/api/task-start' for call in client.post.call_args_list))

    def test_background_download_returns_task_without_local_file_or_uart_requests(self):
        with mock.patch.object(ctl, 'Client') as factory, contextlib.redirect_stdout(io.StringIO()):
            client = factory.return_value
            client.connection_id = 'generation'
            client.post.return_value = {'task': {'id': 'download-task'}}
            self.assertEqual(ctl.main(['--device', 'board', 'file-get', '--remote', '/root/log.txt', '--background']), 0)
            client.post.assert_called_once_with('/api/task-start', kind='file-download',
                                               path='/root/log.txt', connection_id='generation')

    def test_explicit_adb_download_reaches_the_same_task_entry_point(self):
        with mock.patch.object(ctl, 'Client') as factory, contextlib.redirect_stdout(io.StringIO()):
            client = factory.return_value
            client.connection_id = 'generation'
            client.request.return_value = {'file_transfer': {'channels': ['serial', 'adb', 'ssh']}}
            client.post.return_value = {'task': {'id': 'download-task'}}
            self.assertEqual(ctl.main(['--device', 'board', 'file-get', '--remote', '/root/log.txt',
                                       '--channel', 'adb', '--background']), 0)
            client.request.assert_called_once_with('/api/capabilities')
            client.post.assert_called_once_with('/api/task-start', kind='file-download',
                                               path='/root/log.txt', connection_id='generation', channel='adb')

    def test_upload_and_copy_forward_the_independent_explicit_channels(self):
        client = mock.Mock(key='source', serial='SRC', connection_id='from-generation')
        destination = mock.Mock(key='destination', serial='DST', connection_id='to-generation')
        client.request.return_value = {'file_transfer': {'channels': ['serial', 'adb', 'ssh']}}
        with mock.patch.object(ctl, 'stage_upload_artifact', return_value={'id': 'staged'}):
            ctl.stage_upload_task(client, 'local', '/target', channel='ssh')
        ctl.start_copy_task(client, destination, '/source', '/target', source_channel='ssh',
                            destination_channel='adb')
        self.assertEqual(client.post.call_args_list, [
            mock.call('/api/task-start', kind='file-upload', artifact_id='staged', path='/target',
                      overwrite=False, connection_id='from-generation', channel='ssh'),
            mock.call('/api/task-start', kind='file-copy', connection_id='from-generation',
                      to_key='destination', to_serial='DST', to_connection_id='to-generation',
                      path='/source', to_path='/target', overwrite=False, source_channel='ssh',
                      destination_channel='adb'),
        ])

    def test_old_station_cannot_silently_transfer_on_serial_after_selecting_ssh(self):
        client = mock.Mock()
        client.request.return_value = {'file_transfer': {'transport': 'serial'}}
        with mock.patch.object(ctl, 'stage_upload_artifact') as stage:
            with self.assertRaisesRegex(ctl.ClientError, 'does not advertise'):
                ctl.stage_upload_task(client, 'local', '/target', channel='ssh')
            stage.assert_not_called()
        client.post.assert_not_called()

    def test_client_preserves_stable_error_code_from_http_and_success_status_failure(self):
        client = ctl.Client('http://127.0.0.1:8898')
        error = ctl.HTTPError(client.url, 409, 'Conflict', {}, response({'code': 'busy', 'error': 'busy'}))
        with mock.patch.object(ctl, 'urlopen', side_effect=error):
            with self.assertRaises(ctl.ClientError) as failure:
                client.request('/api/session-send', {'key': 'board', 'data': 'x'})
        self.assertEqual((failure.exception.status, failure.exception.code), (409, 'busy'))
        with mock.patch.object(ctl, 'urlopen', return_value=response({'ok': False, 'code': 'operation-failed'})):
            with self.assertRaises(ctl.ClientError) as failure:
                client.request('/api/probe', {'key': 'board'})
        self.assertEqual(failure.exception.code, 'operation-failed')

    def test_capabilities_and_operation_commands_use_public_endpoints(self):
        with mock.patch.object(ctl, 'Client') as factory, contextlib.redirect_stdout(io.StringIO()):
            client = factory.return_value
            client.request.return_value = {'api_version': 1}
            self.assertEqual(ctl.main(['capabilities']), 0)
            client.request.assert_called_once_with('/api/capabilities')
            client.select.assert_not_called()
            client.request.reset_mock()
            self.assertEqual(ctl.main(['diagnostics']), 0)
            client.request.assert_called_once_with('/api/diagnostics')
            client.select.assert_not_called()
            client.get.return_value = {'operation': None}
            self.assertEqual(ctl.main(['--device', 'board', 'operation']), 0)
            client.get.assert_called_once_with('/api/operation')
            client.post.return_value = {'ok': True}
            self.assertEqual(ctl.main(['--device', 'board', 'operation-cancel', 'operation-id']), 0)
            client.post.assert_called_once_with('/api/operation-cancel', id='operation-id')
            client.post.reset_mock()
            self.assertEqual(ctl.main(['--device', 'board', 'input-claim']), 0)
            client.post.assert_called_once_with('/api/input-claim')
            client.post.reset_mock()
            self.assertEqual(ctl.main(['--device', 'board', 'input-release', 'claim-id']), 0)
            client.post.assert_called_once_with('/api/input-release', id='claim-id')

    def test_boot_log_latest_resolves_id_then_reads_complete_epoch(self):
        with mock.patch.object(ctl, 'Client') as factory, contextlib.redirect_stdout(io.StringIO()):
            client = factory.return_value
            client.get.side_effect = [{'boots': [{'id': 'boot-stable'}]}, {'data': 'full boot'}]
            self.assertEqual(ctl.main(['--device', 'board', 'boot-log', '--latest']), 0)
        self.assertEqual(client.get.call_args_list,
                         [mock.call('/api/logs'), mock.call('/api/boot-log', id='boot-stable')])

    def test_boot_log_id_does_not_reselect_latest_and_empty_latest_fails(self):
        with mock.patch.object(ctl, 'Client') as factory, contextlib.redirect_stdout(io.StringIO()):
            factory.return_value.get.return_value = {'data': 'complete'}
            self.assertEqual(ctl.main(['--device', 'board', 'boot-log', '--id', 'boot-old']), 0)
            factory.return_value.get.assert_called_once_with('/api/boot-log', id='boot-old')
        with mock.patch.object(ctl, 'Client') as factory, \
                contextlib.redirect_stdout(io.StringIO()), contextlib.redirect_stderr(io.StringIO()):
            factory.return_value.get.return_value = {'boots': []}
            self.assertNotEqual(ctl.main(['--device', 'board', 'boot-log', '--latest']), 0)

    def test_boot_search_passes_literal_query_and_page_offset(self):
        with mock.patch.object(ctl, 'Client') as factory, contextlib.redirect_stdout(io.StringIO()):
            factory.return_value.get.return_value = {'results': []}
            self.assertEqual(ctl.main(['--device', 'board', 'boot-search', '--query', 'panic',
                                       '--offset', '20']), 0)
            factory.return_value.get.assert_called_once_with('/api/boot-search', q='panic', offset=20)

    def test_health_does_not_require_a_device_selector(self):
        out = io.StringIO()
        with mock.patch.object(ctl, 'Client') as factory, contextlib.redirect_stdout(out):
            factory.return_value.request.return_value = {'ok': True, 'role': 'collector', 'pid': 123}
            self.assertEqual(ctl.main(['health']), 0)
        factory.return_value.request.assert_called_once_with('/api/health')
        self.assertEqual(json.loads(out.getvalue())['pid'], 123)

    def test_background_copy_submits_both_device_generations_and_returns_task(self):
        with mock.patch.object(ctl, 'Client') as factory, contextlib.redirect_stdout(io.StringIO()):
            source, destination = mock.Mock(), mock.Mock()
            factory.side_effect = [source, destination]
            source.connection_id, destination.connection_id = 'source-connection', 'destination-connection'
            destination.key, destination.serial = 'destination', 'SN-DST'
            source.post.return_value = {'task': {'id': 'copy-task'}}
            self.assertEqual(ctl.main(['--device', 'source', 'file-copy', '--remote', '/source',
                '--to-device', 'destination', '--to-path', '/target', '--background', '--overwrite']), 0)
            source.post.assert_called_once_with('/api/task-start', kind='file-copy',
                connection_id='source-connection', to_key='destination', to_serial='SN-DST',
                to_connection_id='destination-connection', path='/source', to_path='/target', overwrite=True)
            destination.post.assert_not_called()

    def test_host_staging_chunk_limit_does_not_expand_serial_command_limit(self):
        client = ctl.Client('http://127.0.0.1:8898')
        payload = {'id': 'opaque', 'offset': 0, 'data_b64': 'x' * 100000}
        with mock.patch.object(ctl, 'urlopen', return_value=response({'ok': True})) as request:
            self.assertTrue(client.request('/api/artifact-append', payload)['ok'])
            self.assertGreater(len(request.call_args.args[0].data), 65536)
        with self.assertRaises(ctl.ClientError):
            client.request('/api/file-transfer/chunk', payload)

    def test_task_commands_preserve_id_pagination_and_connection(self):
        with mock.patch.object(ctl, 'Client') as factory, contextlib.redirect_stdout(io.StringIO()):
            client = factory.return_value
            client.get.return_value = {'tasks': []}
            self.assertEqual(ctl.main(['tasks', '--offset', '20']), 0)
            client.select.assert_not_called()
            client.get.assert_called_with('/api/tasks', limit=20, offset=20)
            self.assertEqual(ctl.main(['--device', 'board', 'task', 'task-id']), 0)
            client.get.assert_called_with('/api/task', id='task-id')
            client.post.return_value = {'ok': True, 'task': {'id': 'task-id'}}
            client.submit_task.return_value = {'ok': True, 'task': {'id': 'task-id'}}
            client.connection_id = 'connection'
            self.assertEqual(ctl.main(['--device', 'board', 'task-start', 'identify']), 0)
            client.submit_task.assert_called_with('identify', None, connection_id='connection')
            self.assertEqual(ctl.main(['--device', 'board', 'task-start', 'identify',
                                       '--request-id', 'platform-attempt-one']), 0)
            client.submit_task.assert_called_with('identify', 'platform-attempt-one', connection_id='connection')
            self.assertEqual(ctl.main(['--device', 'board', 'adb-command', 'uname -a', '--timeout', '12',
                                       '--request-id', 'adb-attempt-001']), 0)
            client.submit_task.assert_called_with('adb-command', 'adb-attempt-001', connection_id='connection',
                                                  command='uname -a', timeout=12)
            client.task_by_request.return_value = {'task': {'id': 'task-id'}}
            self.assertEqual(ctl.main(['task-request', 'platform-attempt-one']), 0)
            client.task_by_request.assert_called_with('platform-attempt-one')
            self.assertEqual(ctl.main(['--device', 'board', 'task-cancel', 'task-id']), 0)
            client.post.assert_called_with('/api/task-cancel', id='task-id')

    def test_flash_requests_pin_board_without_stale_uart_generation(self):
        client = ctl.Client('http://127.0.0.1:8898')
        client.key, client.serial, client.connection_id = 'board', 'SN-1', 'old-uart'
        with mock.patch.object(ctl, 'urlopen', side_effect=lambda *args, **kwargs: response({'ok': True})) as request:
            for route in ('/api/flash-capabilities', '/api/flash-events'):
                client.get(route, id='task')
                url = request.call_args.args[0].full_url
                self.assertIn('serial=SN-1', url)
                self.assertNotIn('connection_id=', url)
            for route, payload in (('/api/flash-plan', {'mode': 'full', 'artifact_id': 'image'}),
                                   ('/api/flash-selection', {'id': 'task', 'preview': True}),
                                   ('/api/flash-recovery', {'id': 'task', 'confirm_stopped': True}),
                                   ('/api/task-start', {'kind': 'flash', 'plan_id': 'plan'})):
                client.post(route, **payload)
                body = json.loads(request.call_args.args[0].data)
                self.assertEqual(body['serial'], 'SN-1')
                self.assertNotIn('connection_id', body)
            client.post('/api/task-start', kind='identify')
            self.assertEqual(json.loads(request.call_args.args[0].data)['connection_id'], 'old-uart')

    def test_flash_cli_preserves_explicit_plan_request_and_event_cursor(self):
        with mock.patch.object(ctl, 'Client') as factory, contextlib.redirect_stdout(io.StringIO()):
            client = factory.return_value
            client.get.return_value = {'ok': True}
            client.post.return_value = {'ok': True}
            self.assertEqual(ctl.main(['--device', 'board', 'flash-capabilities']), 0)
            client.get.assert_called_with('/api/flash-capabilities')
            self.assertEqual(ctl.main(['--device', 'board', 'flash-plan', '--mode', 'partitions',
                '--partition', 'emmc', 'rootfs', 'payload-1', '--partition', 'nvme', 'rootfs', 'payload-2',
                '--verify', 'required']), 0)
            client.post.assert_called_with('/api/flash-plan', mode='partitions', verify='required',
                artifact_id='payload-1', selections=[
                {'storage': 'emmc', 'partition': 'rootfs', 'artifact_id': 'payload-1'},
                {'storage': 'nvme', 'partition': 'rootfs', 'artifact_id': 'payload-2'}])
            self.assertEqual(ctl.main(['--device', 'board', 'flash-start', 'fixed-plan',
                '--binding-revision', '7', '--request-id', 'same-submission']), 0)
            client.post.assert_called_with('/api/task-start', kind='flash', plan_id='fixed-plan',
                binding_revision=7, request_id='same-submission')
            self.assertEqual(ctl.main(['--device', 'board', 'flash-events', 'task-id', '--after', '42']), 0)
            client.get.assert_called_with('/api/flash-events', id='task-id', after=42)

    def test_flash_preview_rejects_ambiguous_write_scope_without_submitting(self):
        invalid = [
            (None, 'full', []),
            ('image', 'full', [('emmc', 'rootfs', 'payload')]),
            (None, 'partitions', []),
        ]
        client = mock.Mock()
        for artifact, mode, selections in invalid:
            with self.subTest(mode=mode, selections=selections), self.assertRaises(ctl.ClientError):
                ctl.flash_plan(client, artifact, mode, selections, 'if-supported')
        client.post.assert_not_called()

    def test_flash_cli_prepares_then_selects_on_the_same_task(self):
        with mock.patch.object(ctl, 'Client') as factory, contextlib.redirect_stdout(io.StringIO()):
            client = factory.return_value
            client.post.return_value = {'ok': True}
            self.assertEqual(ctl.main(['--device', 'board', 'flash-plan', '--mode', 'partitions',
                                      '--artifact', 'image']), 0)
            client.post.assert_called_with('/api/flash-plan', mode='partitions', artifact_id='image',
                                           selections=[], verify='if-supported')
            self.assertEqual(ctl.main(['--device', 'board', 'flash-selection', 'original-task',
                '--layout-digest', 'actual-layout', '--partition', 'nvme', 'rootfs', 'payload']), 0)
            client.post.assert_called_with('/api/flash-selection', id='original-task',
                layout_digest='actual-layout', preview=True,
                selections=[{'storage': 'nvme', 'partition': 'rootfs', 'artifact_id': 'payload'}])
            self.assertEqual(ctl.main(['--device', 'board', 'flash-continue', 'original-task',
                '--layout-digest', 'actual-layout', '--plan-id', 'selected-plan', '--request-id', 'selection-001']), 0)
            client.post.assert_called_with('/api/flash-selection', id='original-task',
                layout_digest='actual-layout', plan_id='selected-plan', request_id='selection-001')
            self.assertFalse(any(call.kwargs.get('kind') == 'flash' for call in client.post.call_args_list))

    def test_flash_cli_pins_whole_disk_storage_and_original_recovery_attempt(self):
        with mock.patch.object(ctl, 'Client') as factory, contextlib.redirect_stdout(io.StringIO()):
            client = factory.return_value
            client.post.return_value = {'ok': True}
            self.assertEqual(ctl.main(['--device', 'board', 'flash-plan', '--artifact', 'disk-image',
                                      '--target-storage', 'nvme']), 0)
            client.post.assert_called_with('/api/flash-plan', artifact_id='disk-image', mode='full',
                selections=[], verify='if-supported', target_storage='nvme')
            self.assertEqual(ctl.main(['--device', 'board', '--actor', 'web', 'flash-recovery', 'original-task',
                '--attempt-id', 'original-attempt', '--reason', 'Checked stopped job', '--confirm-stopped']), 0)
            client.post.assert_called_with('/api/flash-recovery', id='original-task', attempt_id='original-attempt',
                reason='Checked stopped job', confirm_stopped=True)
            self.assertFalse(any(call.args[0] == '/api/task-start' for call in client.post.call_args_list))
        with self.assertRaises(ctl.ClientError):
            ctl.flash_plan(client, 'image', 'partitions', [('nvme', 'rootfs', 'payload')],
                           'if-supported', target_storage='emmc')

    def test_flash_upload_only_stages_and_verifies_without_starting_a_task(self):
        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory) / 'image.bin'
            path.write_bytes(b'image bytes')
            client = mock.Mock()
            client.post.side_effect = [
                {'artifact': {'id': 'image-id'}},
                {'artifact': {'received': path.stat().st_size}},
                {'artifact': {'size': path.stat().st_size,
                              'sha256': hashlib.sha256(path.read_bytes()).hexdigest()}},
            ]
            artifact = ctl.stage_upload_artifact(client, path)
            self.assertEqual(artifact['id'], 'image-id')
            self.assertEqual([call.args[0] for call in client.post.call_args_list],
                ['/api/artifact-create', '/api/artifact-append', '/api/artifact-seal'])

    def test_flash_submission_transport_loss_is_not_replayed(self):
        with mock.patch.object(ctl, 'Client') as factory, contextlib.redirect_stdout(io.StringIO()) as output:
            client = factory.return_value
            client.post.side_effect = ctl.ClientError('response lost')
            self.assertEqual(ctl.main(['--device', 'board', 'flash-start', 'fixed-plan',
                '--binding-revision', '7', '--request-id', 'same-submission']), 1)
            client.post.assert_called_once_with('/api/task-start', kind='flash', plan_id='fixed-plan',
                binding_revision=7, request_id='same-submission')
            self.assertIn('response lost', output.getvalue())

    def test_boot_marker_write_requires_explicit_cli_flag(self):
        for flag in ([], ['--init-boot-marker']):
            with self.subTest(flag=flag), mock.patch.object(ctl, 'Client') as factory, \
                    contextlib.redirect_stdout(io.StringIO()):
                client = factory.return_value
                client.post.return_value = {'ok': True}
                self.assertEqual(ctl.main(['--device', 'unprovisioned-test', 'identify'] + flag), 0)
                if flag:
                    client.post.assert_called_once_with('/api/identify', init_boot_marker=True)
                else:
                    client.post.assert_called_once_with('/api/identify')

    def test_device_selection_rejects_ambiguous_names_but_prefers_exact_key(self):
        client = ctl.Client(ctl.DEFAULT_URL)
        devices = [{'key': 'key1', 'label': 'same', 'hostname': 'host'},
                   {'key': 'key2', 'label': 'same', 'hostname': 'key1'}]
        with mock.patch.object(client, 'request', return_value={'devices': devices}):
            with self.assertRaises(ctl.ClientError):
                client.select('same')
            with self.assertRaises(ctl.ClientError):
                client.select('missing')
            client.select('key1')
            self.assertEqual(client.key, 'key1')

    def test_port_selector_is_case_insensitive_and_records_resolution(self):
        client = ctl.Client(ctl.DEFAULT_URL)
        row = {'key': 'board-a3', 'serial': 'SN-EXAMPLE-1', 'connection_id': 'connection-1',
               'alive': True, 'by_path': 'usb-0:1.1', 'port_alias': 'A3', 'port_addressable': True}
        with mock.patch.object(client, 'request', return_value={'devices': [row]}):
            selected = client.select('port: a3 ')
        self.assertIs(selected, row)
        self.assertEqual((client.key, client.serial, client.connection_id),
                         ('board-a3', 'SN-EXAMPLE-1', 'connection-1'))
        self.assertEqual(client.port_selection, {'selector': 'port: a3 ', 'port_alias': 'A3',
                                                 'key': 'board-a3', 'serial': 'SN-EXAMPLE-1',
                                                 'connection_id': 'connection-1'})

    def test_port_selector_never_uses_display_order(self):
        rows = [{'key': 'first', 'alive': True, 'by_path': 'usb-0:1.1',
                 'port_alias': 'A3', 'port_addressable': True},
                {'key': 'second', 'alive': True, 'by_path': 'usb-0:1.2',
                 'port_alias': 'B1', 'port_addressable': True}]
        for selector in ('port:0', 'port:a'):
            client = ctl.Client(ctl.DEFAULT_URL)
            with self.subTest(selector=selector), \
                    mock.patch.object(client, 'request', return_value={'devices': rows}), \
                    self.assertRaises(ctl.ClientError) as raised:
                client.select(selector)
            self.assertEqual(raised.exception.code, 'port-not-found')

    def test_port_selector_hides_empty_other_board_and_out_of_scope(self):
        messages = set()
        for devices in ([], [{'key': 'offline', 'alive': False, 'by_path': 'usb-0:1.1',
                              'port_alias': 'A3', 'port_addressable': True}],
                        [{'key': 'other', 'alive': True, 'by_path': 'usb-0:1.2',
                          'port_alias': 'B1', 'port_addressable': True}]):
            client = ctl.Client(ctl.DEFAULT_URL)
            with mock.patch.object(client, 'request', return_value={'devices': devices}), \
                    self.assertRaises(ctl.ClientError) as raised:
                client.select('port:a3')
            self.assertEqual(raised.exception.code, 'port-not-found')
            messages.add(str(raised.exception))
        self.assertEqual(messages, {'No board is currently attached to port a3 in this grant'})

    def test_port_selector_refuses_com_name_keyed_port(self):
        client = ctl.Client(ctl.DEFAULT_URL)
        row = {'key': 'windows', 'alive': True, 'by_path': 'COM7',
               'port_alias': 'A3', 'port_addressable': False}
        with mock.patch.object(client, 'request', return_value={'devices': [row]}), \
                self.assertRaises(ctl.ClientError) as raised:
            client.select('port:a3')
        self.assertEqual(raised.exception.code, 'port-not-addressable')

    def test_port_selector_ignores_offline_last_path(self):
        client = ctl.Client(ctl.DEFAULT_URL)
        row = {'key': 'offline', 'alive': False, 'last_path': 'usb-0:1.1',
               'port_alias': 'A3', 'port_addressable': True}
        with mock.patch.object(client, 'request', return_value={'devices': [row]}), \
                self.assertRaises(ctl.ClientError) as raised:
            client.select('port:a3')
        self.assertEqual(raised.exception.code, 'port-not-found')

    def test_port_selector_rejects_an_empty_alias_and_keeps_exact_keys(self):
        client = ctl.Client(ctl.DEFAULT_URL)
        rows = [{'key': 'port:a3', 'alive': True, 'by_path': 'usb-0:1.1',
                 'port_alias': 'other', 'port_addressable': True}]
        with mock.patch.object(client, 'request', return_value={'devices': rows}):
            self.assertEqual(client.select('port:a3')['key'], 'port:a3')
            with self.assertRaises(ctl.ClientError) as raised:
                client.select('port:')
        self.assertEqual(raised.exception.code, 'invalid-selector')

    def test_mcp_keeps_an_identical_copy_of_the_port_selector_helpers(self):
        # A Web component update ships decklab_mcp.py without decklabctl.py,
        # so the MCP module keeps its own copy. Both must answer alike.
        import decklab_mcp
        self.assertEqual(decklab_mcp.PORT_SELECTOR.pattern, ctl.PORT_SELECTOR.pattern)
        self.assertEqual(decklab_mcp.PORT_SELECTOR.flags, ctl.PORT_SELECTOR.flags)
        selectors = ('port:a3', 'PORT: A3 ', 'Port:b1', 'port:', 'port: ', 'port:\nA3', 'port:端口',
                     'ports:a3', ' port:a3', 'a3', '', 'port:a:b', None, 3, ['port:a3'])
        for selector in selectors:
            with self.subTest(selector=selector):
                self.assertEqual(decklab_mcp.port_selector_alias(selector), ctl.port_selector_alias(selector))
        live = {'key': 'k', 'alive': True, 'by_path': 'usb-0:1.1', 'port_alias': 'A3'}
        rows = (live, dict(live, alive=False), dict(live, alive='true'), dict(live, by_path=''),
                dict(live, by_path=None), dict(live, port_alias=None), dict(live, port_alias=3),
                dict(live, port_alias='a3'), dict(live, port_alias='ẞ'), dict(live, port_alias='ss'),
                dict(live, port_alias='B1'), dict(live, by_path='COM7', port_addressable=False),
                {'alive': True}, {}, None, 'A3', ['A3'])
        for row in rows:
            for alias in ('A3', 'a3', 'ss', 'SS', 'B1', '', None):
                with self.subTest(row=row, alias=alias):
                    try:
                        expected = ctl.port_alias_matches(row, alias)
                    except AttributeError:
                        with self.assertRaises(AttributeError):
                            decklab_mcp.port_alias_matches(row, alias)
                        continue
                    self.assertEqual(decklab_mcp.port_alias_matches(row, alias), expected)

    def test_resolved_receipt_adds_one_and_two_selections(self):
        one, two = mock.Mock(port_selection={'selector': 'port:a3'} ), mock.Mock(
            port_selection={'selector': 'port:b1'})
        self.assertEqual(ctl.with_resolved_devices([], [one]), [])
        self.assertEqual(ctl.with_resolved_devices({'ok': True}, [mock.Mock(port_selection=None)]), {'ok': True})
        self.assertEqual(ctl.with_resolved_devices({'ok': True}, [one]),
                         {'ok': True, 'resolved_device': {'selector': 'port:a3'}})
        self.assertEqual(ctl.with_resolved_devices({'ok': True}, [one, two]),
                         {'ok': True, 'resolved_devices': [{'selector': 'port:a3'}, {'selector': 'port:b1'}]})
        self.assertEqual(ctl.with_resolved_devices({'resolved_device': 'kept'}, [one]),
                         {'resolved_device': 'kept'})

    def test_post_is_json_and_never_retried_after_network_failure(self):
        client = ctl.Client(ctl.DEFAULT_URL)
        client.key = 'board-key'
        with mock.patch.object(ctl, 'urlopen', side_effect=TimeoutError('uncertain')) as open_url:
            with self.assertRaises(ctl.ClientError):
                client.post('/api/session-send', sid='serial', data='uname\r')
        self.assertEqual(open_url.call_count, 1)
        req = open_url.call_args.args[0]
        self.assertEqual(req.get_method(), 'POST')
        self.assertEqual(json.loads(req.data), {
            'key': 'board-key', 'sid': 'serial', 'data': 'uname\r', 'actor': 'agent'})

    def test_access_token_is_sent_as_bearer_header(self):
        client = ctl.Client(ctl.DEFAULT_URL, token='secret-token')
        with mock.patch.object(ctl, 'urlopen', return_value=response({'ok': True})) as open_url:
            client.request('/api/health')
        self.assertEqual(open_url.call_args.args[0].get_header('Authorization'),
                         'Bearer secret-token')

    def test_read_reports_gap_and_preserves_raw_bytes(self):
        client = ctl.Client(ctl.DEFAULT_URL)
        client.key = 'usb:path'
        payload = {'key': client.key, 'sid': 'serial', 'off': 102, 'alive': True,
                   'data_b64': base64.b64encode(b'\xff\x00').decode()}
        with mock.patch.object(ctl, 'urlopen', return_value=response(payload)) as open_url:
            result, data = client.read('serial', 50)
        self.assertTrue(result['gap'])
        self.assertEqual(data, b'\xff\x00')
        self.assertIn('key=usb%3Apath', open_url.call_args.args[0].full_url)

    def test_read_rejects_cross_session_and_regressed_offsets(self):
        client = ctl.Client(ctl.DEFAULT_URL)
        client.key = 'board'
        good = {'key': 'board', 'sid': 'ssh1', 'off': 10, 'alive': True, 'data_b64': ''}
        for changes in ({'key': 'other'}, {'sid': 'ssh2'}, {'off': 1},
                        {'data_b64': '!'}, {'off': '10'}):
            with self.subTest(changes=changes), \
                    mock.patch.object(client, 'request', return_value=dict(good, **changes)):
                with self.assertRaises(ctl.ClientError):
                    client.read('ssh1', 5)

    def test_service_level_failure_is_not_successful_http(self):
        with mock.patch.object(ctl, 'urlopen', return_value=response({'ok': False, 'error': 'busy'})):
            with self.assertRaisesRegex(ctl.ClientError, 'busy'):
                ctl.Client(ctl.DEFAULT_URL).post('/api/probe')

    def test_incomplete_http_body_becomes_client_error(self):
        stream = mock.MagicMock()
        stream.__enter__.return_value.read.side_effect = http.client.IncompleteRead(b'partial', 10)
        with mock.patch.object(ctl, 'urlopen', return_value=stream):
            with self.assertRaises(ctl.ClientError):
                ctl.Client(ctl.DEFAULT_URL).request('/api/devices')

    def test_cli_exec_end_to_end_over_fake_http(self):
        calls = []
        reads = 0
        offset = 0

        def serve(request, **kwargs):
            nonlocal reads, offset
            route = ctl.urlsplit(request.full_url).path
            payload = json.loads(request.data) if request.data else None
            calls.append((route, payload))
            if route == '/api/devices':
                return response({'devices': [{'key': 'board-key', 'label': 'board'}]})
            if route == '/api/ssh-connect':
                self.assertEqual(payload['key'], 'board-key')
                return response({'ok': True, 'sid': 'ssh3'})
            if route == '/api/session':
                reads += 1
                data = b'root@board:# ' if reads == 1 else (
                    '__SD_AGENT_B_' + NONCE + '__\nhello\n__SD_AGENT_E_' + NONCE + '__:0\n').encode()
                offset += len(data)
                return response({'key': 'board-key', 'sid': 'ssh3', 'off': offset,
                                 'alive': True, 'data_b64': base64.b64encode(data).decode()})
            self.assertIn(route, ('/api/session-send', '/api/session-result', '/api/session-close'))
            self.assertEqual(payload['key'], 'board-key')
            self.assertEqual(payload['sid'], 'ssh3')
            return response({'ok': True})

        out = io.StringIO()
        with mock.patch.object(ctl, 'urlopen', side_effect=serve), \
                mock.patch.object(ctl.secrets, 'token_hex', return_value=NONCE), \
                contextlib.redirect_stdout(out):
            status = ctl.main(['--device', 'board', 'exec', '--command', 'printf hello'])
        result = json.loads(out.getvalue())
        self.assertEqual(status, 0)
        self.assertEqual(result['output'], 'hello')
        self.assertEqual(result['exit_code'], 0)
        self.assertTrue(result['session_closed'])
        self.assertEqual([route for route, _ in calls], [
            '/api/devices', '/api/ssh-connect', '/api/session', '/api/session-send',
            '/api/session', '/api/session-result', '/api/session-close'])

    def test_large_send_is_rejected_before_network(self):
        with mock.patch.object(ctl, 'urlopen') as open_url:
            with self.assertRaises(ctl.ClientError):
                ctl.Client(ctl.DEFAULT_URL).post('/api/session-send', data='中' * 20000)
        open_url.assert_not_called()

    def test_cli_read_tail_has_exact_offsets_and_explicit_truncation(self):
        client = mock.Mock()
        client.read.return_value = ({'off': 12, 'gap': False}, b'hello world!')
        out = io.StringIO()
        with mock.patch.object(ctl, 'Client', return_value=client), contextlib.redirect_stdout(out):
            status = ctl.main(['--device', 'board', 'read', '--tail', '6'])
        result = json.loads(out.getvalue())
        self.assertEqual(status, 0)
        self.assertEqual(result['data'], 'world!')
        self.assertEqual(result['truncated_bytes'], 6)
        self.assertEqual(result['start_off'], 6)
        self.assertEqual(result['off'], 12)


class FramingTests(unittest.TestCase):
    @unittest.skipUnless(Path('/bin/sh').is_file(), 'requires a local POSIX shell')
    def test_reused_parent_shell_keeps_inherited_state_but_exec_changes_are_isolated(self):
        import shlex
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            changed = root / 'changed'
            changed.mkdir()
            first = ctl.frame_command('cd %s; export SD_CHILD=changed; printf first' % shlex.quote(str(changed)), NONCE)
            second_nonce = 'abcdef0123456789abcdef01'
            second = ctl.frame_command('printf "%s|%s|%s" "$PWD" "$SD_PARENT" "${SD_CHILD-unset}"', second_nonce)
            # This parent represents the reused SSH terminal. Both framed
            # commands inherit it; neither may alter its directory or exports.
            script = 'export SD_PARENT=inherited\n' + first.rstrip('\r') + '\n' + second.rstrip('\r') + '\n'
            result = subprocess.run(['/bin/sh'], input=script.encode(), cwd=directory,
                                    stdout=subprocess.PIPE, stderr=subprocess.STDOUT,
                                    env={'PATH': '/usr/bin:/bin'}, timeout=3, check=True)
            self.assertEqual(ctl.parse_frame(result.stdout, NONCE), (0, 'first'))
            self.assertEqual(ctl.parse_frame(result.stdout, second_nonce),
                             (0, str(root.resolve()) + '|inherited|unset'))

    @unittest.skipUnless(Path('/bin/sh').is_file(), 'requires a local POSIX shell')
    def test_child_shell_status_quotes_multiline_stderr_and_exit(self):
        for command, expected, code in (
                ("printf '%s' \"a'b\"", "a'b", 0),
                ("printf 'first\\n'\nprintf second", 'first\nsecond', 0),
                ("printf err >&2; exit 7", 'err', 7),
                ("set -e; false; printf unreachable", '', 1),
                ("printf '末尾\\n'", '末尾\n', 0)):
            with self.subTest(command=command):
                framed = ctl.frame_command(command, NONCE).rstrip('\r')
                self.assertNotIn('__SD_AGENT_B_' + NONCE, framed)
                self.assertNotIn('__SD_AGENT_E_' + NONCE, framed)
                proc = subprocess.run(['/bin/sh'], input=framed.encode(), stdout=subprocess.PIPE,
                                      stderr=subprocess.STDOUT, timeout=3, env={'PATH': '/usr/bin:/bin'})
                # Echo, old frames, and unrelated startup output cannot become the result.
                stream = framed.encode() + b'\r\nold output\r\n' + proc.stdout
                actual, output = ctl.parse_frame(stream, NONCE)
                self.assertEqual((actual, output), (code, expected))

    @unittest.skipUnless((shutil.which('busybox') or os.environ.get('DECKLAB_TEST_BUSYBOX_ARGV')) and os.name == 'posix', 'requires a local BusyBox shell and PTY')
    def test_execute_long_command_in_actual_busybox_interactive_pty(self):
        import pty
        # This is a local child shell, not a managed serial device. The entire
        # CLI execute path runs against its output and its real line editor.
        pid, fd = pty.fork()
        if pid == 0:
            os.environ.update(PS1='BUSYBOX# ', PS2='> ', ENV='')
            argv = json.loads(os.environ.get('DECKLAB_TEST_BUSYBOX_ARGV', 'null'))
            argv = argv or [shutil.which('busybox'), 'ash', '-i']
            os.execvp(argv[0], argv)

        class PTYClient:
            key, serial, actor, timeout = 'local-fixture', 'FIXTURE', 'test', 3
            connection_id = 'fixture-generation'
            ssh_user = ssh_password = None
            def __init__(self):
                self.buf = bytearray()
            def post(self, route, **payload):
                if route == '/api/ssh-connect':
                    return {'sid': 'ssh123', 'persistent': True}
                return {'ok': True}
            def request(self, route, payload=None, **kwargs):
                self.assert_route(route)
                data = payload['data'].encode()
                while data:
                    count = os.write(fd, data[:128])
                    data = data[count:]
                return {'ok': True}
            @staticmethod
            def assert_route(route):
                if route != '/api/session-send':
                    raise AssertionError(route)
            def read(self, sid, off, timeout=None):
                if select.select([fd], [], [], min(timeout or 1, 1))[0]:
                    self.buf.extend(os.read(fd, 65536))
                return {'off': len(self.buf), 'alive': True, 'gap': False}, bytes(self.buf[off:])

        try:
            value = 'x' * 1800
            command = "value='" + value + "'; printf '%s' \"${#value}\"; exit 7"
            framed = ctl.frame_command(command, NONCE)
            self.assertLessEqual(max(len(line.encode()) for line in framed.split('\n')), 512)
            result = ctl.execute(PTYClient(), command, 5)
            self.assertEqual((result['completed'], result['exit_code'], result['output']),
                             (True, 7, '1800'), result)
        finally:
            os.kill(pid, signal.SIGKILL)
            os.waitpid(pid, 0)
            os.close(fd)

    @unittest.skipUnless(Path('/bin/sh').is_file(), 'requires a local POSIX shell')
    def test_long_quote_and_unicode_frame_preserves_command_bytes(self):
        value = "'中" * 350
        command = 'printf %s ' + shlex.quote(value)
        # Use a byte-bounded value but force heavy shell quoting expansion.
        while len(command.encode()) > 2048:
            value = value[:-2]
            command = 'printf %s ' + shlex.quote(value)
        framed = ctl.frame_command(command, NONCE).rstrip('\r')
        self.assertLessEqual(max(len(line.encode()) for line in framed.split('\n')), 512)
        result = subprocess.run(['/bin/sh'], input=framed.encode(), stdout=subprocess.PIPE,
                                stderr=subprocess.STDOUT, timeout=3, env={'PATH': '/usr/bin:/bin'})
        self.assertEqual(ctl.parse_frame(result.stdout, NONCE), (0, value))

    def test_partial_end_marker_and_wrong_nonce_do_not_complete(self):
        begin = ('__SD_AGENT_B_' + NONCE + '__\nhello').encode()
        for end in (b'', b'\n__SD_AGENT_E_wrong__:0\n',
                    ('\n__SD_AGENT_E_' + NONCE + '__:0').encode()):
            self.assertIsNone(ctl.parse_frame(begin + end, NONCE)[0])

    def test_command_validation_precedes_session_creation(self):
        client = mock.Mock(key='board')
        for command in ('', 'a' * 2049, 'echo\x03bad', 'echo\rbad'):
            with self.assertRaises(ctl.ClientError):
                ctl.execute(client, command, 1)
        client.post.assert_not_called()


class ExecutionTests(unittest.TestCase):
    def client(self, body=b'output', code=0):
        client = mock.Mock(key='board-key', timeout=90)
        client.post.side_effect = lambda route, **kwargs: (
            {'ok': True, 'sid': 'ssh7'} if route == '/api/ssh-connect' else {'ok': True})
        self.prompt = ({'off': 10, 'alive': True, 'gap': False}, b'root@test:# ')
        framed = ('\n__SD_AGENT_B_' + NONCE + '__\n').encode() + body
        framed += ('\n__SD_AGENT_E_' + NONCE + '__:%d\n' % code).encode()
        client.read.side_effect = [self.prompt,
                                   ({'off': 100, 'alive': True, 'gap': False}, framed)]
        return client

    def run_command(self, client):
        with mock.patch.object(ctl.secrets, 'token_hex', return_value=NONCE):
            return ctl.execute(client, 'printf output', 1)

    def test_new_session_is_closed_and_nonzero_exit_is_reported(self):
        for code in (0, 7):
            client = self.client(code=code)
            result = self.run_command(client)
            self.assertEqual(result['exit_code'], code)
            self.assertEqual(result['ok'], code == 0)
            self.assertTrue(result['completed'])
            self.assertTrue(result['session_closed'])
            self.assertFalse(result['may_still_be_running'])
            self.assertEqual(result['output'], 'output')
            self.assertEqual(client.post.call_args_list, [mock.call('/api/ssh-connect', title='printf output'),
                             mock.call('/api/session-result', sid='ssh7', completed=True, exit_code=code),
                             mock.call('/api/session-close', sid='ssh7')])
            self.assertEqual(client.request.call_args.kwargs['payload']['sid'], 'ssh7')

    def test_timeout_retains_partial_output_and_closes_session(self):
        client = self.client()
        client.read.side_effect = [self.prompt, ({'off': 30, 'alive': True, 'gap': False},
            ('__SD_AGENT_B_' + NONCE + '__\npartial').encode()), ctl.ClientError('timeout')]
        result = self.run_command(client)
        self.assertFalse(result['completed'])
        self.assertIsNone(result['exit_code'])
        self.assertEqual(result['output'], 'partial')
        self.assertTrue(result['session_closed'])
        self.assertTrue(result['may_still_be_running'])

    def test_send_network_failure_never_claims_command_was_not_sent(self):
        client = self.client()
        client.request.side_effect = ctl.ClientError('connection lost')
        result = self.run_command(client)
        self.assertTrue(result['sent'])
        self.assertTrue(result['may_still_be_running'])
        self.assertEqual(client.request.call_count, 1)
        self.assertTrue(result['session_closed'])

    def test_output_gap_fails_instead_of_reporting_partial_success(self):
        client = self.client()
        client.read.side_effect = [self.prompt, ({'off': 1000, 'alive': True, 'gap': True}, b'gap')]
        result = self.run_command(client)
        self.assertFalse(result['ok'])
        self.assertIn('lost', result['error'])
        self.assertTrue(result['session_closed'])

    def test_login_failure_does_not_send_command(self):
        client = self.client()
        client.read.side_effect = [({'off': 20, 'alive': False, 'gap': False}, b'Permission denied')]
        result = self.run_command(client)
        self.assertFalse(result['sent'])
        self.assertFalse(result['may_still_be_running'])
        self.assertIn('Permission denied', result['output'])
        client.request.assert_not_called()
        self.assertTrue(result['session_closed'])

    def test_cleanup_failure_is_reported_even_after_command_completed(self):
        client = self.client()
        client.post.side_effect = [{'sid': 'ssh7'}, {'ok': True}, ctl.ClientError('close failed')]
        result = self.run_command(client)
        self.assertTrue(result['completed'])
        self.assertFalse(result['ok'])
        self.assertFalse(result['session_closed'])
        self.assertEqual(result['sid'], 'ssh7')
        self.assertIn('close failed', result['cleanup_error'])


class TaskFileTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.target = Path(self.tmp.name) / 'download.bin'
        self.data = bytes(range(256)) * 600
        self.sha = hashlib.sha256(self.data).hexdigest()
        self.client = ctl.Client('http://localhost:8898', token='secret')
        self.client.key, self.client.serial = '板子', 'SN-1'
        self.task = {'id': 'task', 'kind': 'file-download', 'state': 'completed',
            'result': {'size': len(self.data), 'sha256': self.sha, 'artifact_id': 'a' * 24}}
        self.client.get = mock.Mock(return_value={'task': self.task})

    def incoming(self, data=None):
        stream = io.BytesIO(self.data if data is None else data)
        stream.headers = {'Content-Length': str(len(self.data)), 'X-Checksum-SHA256': self.sha}
        return stream

    def test_streamed_save_pins_scope_token_and_checks_digest(self):
        stream = self.incoming()
        with mock.patch.object(ctl, 'urlopen', return_value=stream) as request:
            result = ctl.fetch_task_file(self.client, 'task', self.target)
        self.assertEqual(self.target.read_bytes(), self.data)
        self.assertEqual(result['sha256'], self.sha)
        self.client.get.assert_called_once_with('/api/task', id='task')
        query = ctl.urlsplit(request.call_args.args[0].full_url).query
        self.assertIn('serial=SN-1', query)
        self.assertIn('key=%E6%9D%BF%E5%AD%90', query)
        self.assertEqual(request.call_args.args[0].get_header('Authorization'), 'Bearer secret')
        self.assertTrue(stream.closed)
        self.assertEqual(list(self.target.parent.iterdir()), [self.target])

    def test_corrupt_truncated_or_excess_bytes_preserve_existing_target_and_remove_temp(self):
        for data in (self.data[:-1], self.data + b'x', b'x' * len(self.data)):
            self.target.write_bytes(b'original')
            with mock.patch.object(ctl, 'urlopen', return_value=self.incoming(data)):
                with self.assertRaises(ctl.ClientError):
                    ctl.fetch_task_file(self.client, 'task', self.target, overwrite=True)
            self.assertEqual(self.target.read_bytes(), b'original')
            self.assertEqual(list(self.target.parent.iterdir()), [self.target])

    def test_invalid_task_or_headers_do_not_create_local_files(self):
        for field, value in (('state', 'running'), ('kind', 'file-upload'), ('id', 'other')):
            old = self.task[field]; self.task[field] = value
            with mock.patch.object(ctl, 'urlopen') as request:
                with self.assertRaises(ctl.ClientError):
                    ctl.fetch_task_file(self.client, 'task', self.target)
                request.assert_not_called()
            self.task[field] = old
        for field in ('Content-Length', 'X-Checksum-SHA256'):
            stream = self.incoming(); stream.headers[field] = 'bad'
            with mock.patch.object(ctl, 'urlopen', return_value=stream):
                with self.assertRaises(ctl.ClientError):
                    ctl.fetch_task_file(self.client, 'task', self.target)
            self.assertEqual(list(self.target.parent.iterdir()), [])

    def test_existing_target_requires_overwrite_and_success_replaces_atomically(self):
        self.target.write_bytes(b'original')
        with mock.patch.object(ctl, 'urlopen') as request:
            with self.assertRaises(ctl.ClientError):
                ctl.fetch_task_file(self.client, 'task', self.target)
            request.assert_not_called()
        with mock.patch.object(ctl, 'urlopen', return_value=self.incoming()):
            ctl.fetch_task_file(self.client, 'task', self.target, overwrite=True)
        self.assertEqual(self.target.read_bytes(), self.data)

    def test_malformed_result_is_rejected_before_fetching_or_creating_files(self):
        for result in ([1], {'size': True}, {'size': -1}, {'size': 0, 'sha256': 'bad'}):
            self.task['result'] = result
            with mock.patch.object(ctl, 'urlopen') as request:
                with self.assertRaises(ctl.ClientError):
                    ctl.fetch_task_file(self.client, 'task', self.target)
                request.assert_not_called()
            self.assertEqual(list(self.target.parent.iterdir()), [])

    def test_empty_download_is_verified_and_saved(self):
        sha = hashlib.sha256(b'').hexdigest()
        self.task['result'].update(size=0, sha256=sha)
        incoming = self.incoming(b'')
        incoming.headers.update({'Content-Length': '0', 'X-Checksum-SHA256': sha})
        with mock.patch.object(ctl, 'urlopen', return_value=incoming):
            ctl.fetch_task_file(self.client, 'task', self.target)
        self.assertEqual(self.target.read_bytes(), b'')

    def test_creation_race_cannot_overwrite_another_local_file(self):
        stream = self.incoming()
        original_read = stream.read
        def read(length):
            self.target.write_bytes(b'created concurrently')
            self.assertEqual(length, 65536)
            return original_read(length)
        stream.read = read
        with mock.patch.object(ctl, 'urlopen', return_value=stream):
            with self.assertRaises(ctl.ClientError):
                ctl.fetch_task_file(self.client, 'task', self.target)
        self.assertEqual(self.target.read_bytes(), b'created concurrently')
        self.assertEqual(list(self.target.parent.iterdir()), [self.target])

    def test_revoked_request_returns_status_without_leaving_partial_files(self):
        error = ctl.HTTPError('http://localhost', 403, 'revoked', {}, io.BytesIO(b'secret response'))
        with mock.patch.object(ctl, 'urlopen', side_effect=error):
            with self.assertRaises(ctl.ClientError) as failure:
                ctl.fetch_task_file(self.client, 'task', self.target)
        self.assertEqual(failure.exception.status, 403)
        self.assertNotIn('secret', str(failure.exception))
        self.assertEqual(list(self.target.parent.iterdir()), [])

    def test_stream_disconnect_removes_partial_temp_and_preserves_existing_target(self):
        self.target.write_bytes(b'original')
        incoming = self.incoming()
        incoming.read = mock.Mock(side_effect=[self.data[:65536], OSError('connection lost')])
        with mock.patch.object(ctl, 'urlopen', return_value=incoming):
            with self.assertRaisesRegex(ctl.ClientError, 'connection lost'):
                ctl.fetch_task_file(self.client, 'task', self.target, overwrite=True)
        self.assertEqual(incoming.read.call_args_list, [mock.call(65536), mock.call(65536)])
        self.assertTrue(incoming.closed)
        self.assertEqual(self.target.read_bytes(), b'original')
        self.assertEqual(list(self.target.parent.iterdir()), [self.target])


if __name__ == '__main__':
    unittest.main()
