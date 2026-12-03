"""Background uploads/downloads exercise actual framing on fake serial boards."""
import base64
import hashlib
import io
import json
import os
import subprocess
from pathlib import Path
import tempfile
import threading
import unittest
from unittest import mock

from decklab_core.demo import DemoManager
from decklab_core.storage import Store
from decklab_core.task_actions import TaskActions
from decklab_core.artifact_actions import ArtifactActions, body_limit
from decklab_core.transfer_artifacts import ArtifactPolicy
from decklab_core import web


class FileTaskTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.path = Path(self.tmp.name)
        self.store = Store(str(self.path / 'registry.sqlite3'))
        self.addCleanup(self.store.close)
        for module in ('device', 'devices'):
            patcher = mock.patch('decklab_core.' + module + '.LOG_ROOT', str(self.path / 'logs'))
            patcher.start()
            self.addCleanup(patcher.stop)
        with mock.patch('decklab_core.device.LOG_ROOT', str(self.path / 'logs')):
            self.manager = DemoManager(self.store)
        self.addCleanup(self.manager.close)
        self.device = self.manager.resolve('demo-k1')
        self.artifacts, self.actions = self.manager.artifacts, TaskActions(self.manager)
        self.data = bytes(range(256)) * 500

    def stage(self, data=None, actor='web', serial=None):
        data = self.data if data is None else data
        row = self.artifacts.create('upload', 'test.bin', len(data), actor, serial or self.device.serial)
        if data:
            self.artifacts.append(row['id'], 0, data, actor)
        return self.artifacts.seal(row['id'], actor)

    def start(self, kind='file-download', actor='web', **payload):
        request = dict(kind=kind, connection_id=self.device.connection_id, path='/root/log.txt')
        request.update(payload)
        return self.actions.start(request, self.device, actor)

    def finish(self, response):
        self.assertEqual(response.status, 202, response.payload)
        task_id = response.payload['task']['id']
        with self.manager.tasks._lock:
            entry = self.manager.tasks._active.get(task_id)
        if entry:
            entry[1].join(3)
            self.assertFalse(entry[1].is_alive(), 'file task did not stop')
        return self.manager.tasks.store.get(task_id)

    def http(self, route, body=None, actor='web'):
        handler = web.Handler.__new__(web.Handler)
        raw = json.dumps(body).encode() if body is not None else b''
        handler.path = route
        handler.headers = {'Content-Length': str(len(raw)), 'X-DeckLab-Actor': actor}
        handler.rfile, handler.wfile = io.BytesIO(raw), io.BytesIO()
        handler.send_response, handler.send_header, handler.end_headers = mock.Mock(), mock.Mock(), mock.Mock()
        with mock.patch.object(web, 'MGR', self.manager):
            handler.do_GET() if body is None else handler.do_POST()
        return handler.send_response.call_args.args[0], handler.wfile.getvalue(), handler

    def test_upload_validates_and_consumes_host_file_after_remote_commit(self):
        row = self.stage()
        task = self.finish(self.start('file-upload', artifact_id=row['id'], path='/tmp/upload'))
        self.assertEqual(task['state'], 'completed', task)
        self.assertEqual(self.device.files['/tmp/upload'], self.data)
        self.assertEqual(task['result']['sha256'], hashlib.sha256(self.data).hexdigest())
        self.assertEqual(self.artifacts.get(row['id'])['state'], 'consumed')
        self.assertEqual(list(self.artifacts.root.iterdir()), [])
        self.assertFalse(self.device.file_transfer.active)
        self.assertNotIn('data_b64', json.dumps(task))
        receipt = task['result']['transfer']
        self.assertEqual(receipt, task['progress']['transfer'])
        self.assertEqual((receipt['direction'], receipt['source']['kind'], receipt['source']['name']),
                         ('upload', 'host', 'test.bin'))
        self.assertEqual(receipt['destination']['path'], '/tmp/upload')
        self.assertEqual(receipt['destination']['verified_bytes'], len(self.data))
        self.assertNotIn(str(self.artifacts.root), json.dumps(receipt))

    @unittest.skipUnless(os.name == 'posix', 'actual board shell fixture requires /bin/sh')
    def test_collector_upload_splits_incompressible_data_with_no_board_gzip(self):
        data = os.urandom(13312)
        row = self.stage(data)
        destination = self.path / 'uploaded.bin'
        commands = []
        def shell(command, timeout, ensure_shell=True):
            commands.append(command)
            command = command.replace('command -v gzip >/dev/null 2>&1', 'false')
            result = subprocess.run(['/bin/sh', '-c', command], capture_output=True,
                                    text=True, timeout=timeout)
            return True, result.stdout + result.stderr
        with mock.patch.object(self.device, '_run_cmd_locked', side_effect=shell):
            task = self.finish(self.start('file-upload', artifact_id=row['id'], path=str(destination)))
        self.assertEqual(task['state'], 'completed', task)
        self.assertEqual(destination.read_bytes(), data)
        self.assertGreater(sum(command.count('base64 -d') for command in commands), 2)

    def test_corrupted_staging_never_promotes_or_overwrites_target(self):
        row = self.stage(b'correct')
        self.device.files['/tmp/upload'] = b'original'
        (self.artifacts.root / (row['id'] + '.bin')).write_bytes(b'changed')
        task = self.finish(self.start('file-upload', artifact_id=row['id'], path='/tmp/upload', overwrite=True))
        self.assertEqual(task['state'], 'failed')
        self.assertEqual(self.device.files['/tmp/upload'], b'original')
        self.assertEqual(self.artifacts.get(row['id'])['state'], 'failed')
        self.assertFalse(any('.decklab-' in path for path in self.device.files))

    def test_download_result_is_durable_and_scoped_stream_matches_hash(self):
        task = self.finish(self.start(actor='agent-one'))
        self.assertEqual(task['state'], 'completed', task)
        artifact_id = task['result']['artifact_id']
        code, content, handler = self.http('/api/artifact-download?id=' + artifact_id, actor='agent-one')
        self.assertEqual(code, 200)
        self.assertEqual(content, self.device.files['/root/log.txt'])
        headers = dict(call.args for call in handler.send_header.call_args_list)
        self.assertEqual(headers['Content-Length'], str(len(content)))
        self.assertEqual(headers['X-Checksum-SHA256'], hashlib.sha256(content).hexdigest())
        self.assertEqual(self.artifacts._readers, {})
        self.assertEqual(self.http('/api/artifact-download?id=' + artifact_id, actor='agent-two')[0], 404)
        self.assertEqual(self.http('/api/artifact-download?id=' + artifact_id + '&serial=other', actor='agent-one')[0], 404)
        self.assertEqual(self.http('/api/artifact-download?id=' + artifact_id)[0], 200)
        self.assertEqual(self.artifacts.get(artifact_id)['state'], 'available')

    def test_pending_download_follows_confirmed_connection_and_remains_actor_scoped(self):
        self.device.record = None
        task = self.finish(self.start(actor='agent-one'))
        self.assertEqual(task['state'], 'completed', task)
        artifact_id = task['result']['artifact_id']
        unstaged = self.artifacts.create('upload', 'unsubmitted', 0, 'agent-one', '')
        self.manager.identify(self.device, {'serial': 'NEW-EEPROM', 'hostname': 'new-board'})
        self.assertEqual(self.device.serial, 'NEW-EEPROM')
        resolved = self.manager.tasks.store.get(task['id'])
        self.assertEqual(resolved['targets'][0]['serial'], '')
        self.assertEqual(resolved['targets'][0]['resolved_serial'], 'NEW-EEPROM')
        self.assertEqual(self.actions.query(task['id'], 'agent-one', 'NEW-EEPROM').status, 200)
        self.assertEqual(self.actions.query(task['id'], 'agent-two', 'NEW-EEPROM').status, 404)
        self.assertEqual(self.http('/api/artifact-download?id=' + artifact_id + '&serial=NEW-EEPROM',
                                   actor='agent-one')[0], 200)
        self.assertEqual(self.http('/api/artifact-download?id=' + artifact_id + '&serial=OTHER',
                                   actor='agent-one')[0], 404)
        self.assertEqual(self.artifacts.get(unstaged['id'])['serial'], '')

    def test_identity_rebinding_without_tty_change_cannot_target_the_replacement_board(self):
        row = self.stage()
        original = self.artifacts.claim
        def rebind(*args, **kwargs):
            claimed = original(*args, **kwargs)
            # Drop the previous identity as a real replacement does, while
            # deliberately preserving tty/generation to exercise the SN guard.
            self.device.record = None
            self.device.bind_board(self.manager.resolve('demo-k3').board)
            return claimed
        with mock.patch.object(self.artifacts, 'claim', side_effect=rebind), \
             mock.patch.object(self.device, '_run_cmd_locked') as commands:
            task = self.finish(self.start('file-upload', artifact_id=row['id']))
        self.assertEqual(task['state'], 'failed')
        commands.assert_not_called()
        self.assertEqual(self.artifacts.get(row['id'])['state'], 'ready')

    def test_failed_remote_upload_returns_original_stage_for_retry(self):
        row = self.stage()
        self.device.files['/tmp/upload'] = b'original'
        failed = self.finish(self.start('file-upload', artifact_id=row['id'], path='/tmp/upload'))
        self.assertEqual(failed['state'], 'failed')
        self.assertIn('目标已存在', failed['error'])
        self.assertEqual(self.artifacts.get(row['id'])['state'], 'ready')
        done = self.finish(self.start('file-upload', artifact_id=row['id'], path='/tmp/upload', overwrite=True))
        self.assertEqual(done['state'], 'completed', done)

    def test_transfer_failures_do_not_persist_remote_output_or_private_artifact_paths(self):
        marker = 'private-fixture-content'
        invalid_size = 'SD_SIZE=²\nSD_SHA=' + 'a' * 64
        for success, output in ((True, 'SD_ERROR=' + marker), (True, marker), (False, marker), (True, invalid_size)):
            with self.subTest(success=success, output=output), mock.patch.object(
                    self.device, '_run_cmd_locked', return_value=(success, output)):
                task = self.finish(self.start())
                self.assertEqual(task['state'], 'failed')
                self.assertNotIn(marker, task['error'])
                self.assertNotIn('²', task['error'])
        with mock.patch.object(self.artifacts, 'create', side_effect=OSError(marker)):
            task = self.finish(self.start())
            self.assertEqual(task['state'], 'failed')
            self.assertEqual(task['error'], '文件传输 I/O 失败')
        self.assertNotIn(marker, '\n'.join(self.store.db.iterdump()))

    def test_actor_and_board_scope_rejected_before_starting_upload(self):
        for row in (self.stage(actor='other-agent'), self.stage(actor='agent-one', serial='other-board')):
            response = self.start('file-upload', actor='agent-one', artifact_id=row['id'])
            self.assertEqual(response.status, 404)
        self.assertEqual(self.manager.tasks.store.list(), [])
        self.assertFalse(self.device.file_transfer.active)

    def test_cancel_download_wakes_serial_and_removes_partial_artifact(self):
        ready = threading.Event()
        original = self.device._run_cmd_locked
        def waiting(command, timeout, ensure_shell=True):
            if 'SD_DATA=' in command:
                ready.set()
                lease = self.device.transactions._local.lease
                with self.device.cv:
                    self.device.cv.wait_for(lease.is_set, timeout=2)
                lease.check()
            return original(command, timeout, ensure_shell)
        with mock.patch.object(self.device, '_run_cmd_locked', side_effect=waiting):
            response = self.start()
            self.assertTrue(ready.wait(2))
            self.manager.tasks.cancel(response.payload['task']['id'], 'web')
            task = self.finish(response)
        self.assertEqual(task['state'], 'cancelled', task)
        self.assertFalse(self.device.file_transfer.active)
        self.assertEqual(list(self.artifacts.root.iterdir()), [])
        self.assertEqual(self.store.db.execute('SELECT state FROM transfer_artifacts').fetchone()[0], 'failed')

    def test_cancel_upload_retains_valid_stage_and_never_commits_destination(self):
        artifact = self.stage()
        entered = threading.Event()
        original = self.device._run_cmd_locked
        def waiting(command, timeout, ensure_shell=True):
            if 'base64 -d' in command:
                entered.set()
                lease = self.device.transactions._local.lease
                with self.device.cv:
                    self.device.cv.wait_for(lease.is_set, timeout=2)
                lease.check()
            return original(command, timeout, ensure_shell)
        with mock.patch.object(self.device, '_run_cmd_locked', side_effect=waiting):
            response = self.start('file-upload', artifact_id=artifact['id'], path='/tmp/cancelled')
            self.assertTrue(entered.wait(2))
            self.manager.tasks.cancel(response.payload['task']['id'], 'web')
            task = self.finish(response)
        self.assertEqual(task['state'], 'cancelled', task)
        self.assertNotIn('/tmp/cancelled', self.device.files)
        self.assertFalse(any('.decklab-' in path for path in self.device.files))
        self.assertEqual(self.artifacts.get(artifact['id'])['state'], 'ready')
        self.assertEqual(self.artifacts._readers, {})
        with self.artifacts.open(artifact['id']) as source:
            self.assertEqual(source.read(), self.data)

    def test_cancel_during_host_verification_never_publishes_download(self):
        entered = threading.Event()
        original = self.artifacts.seal
        def waiting(*args, **kwargs):
            entered.set()
            with self.manager.tasks._lock:
                context = next(iter(self.manager.tasks._active.values()))[0]
            self.assertTrue(context.cancelled.wait(2))
            return original(*args, **kwargs)
        with mock.patch.object(self.artifacts, 'seal', side_effect=waiting):
            response = self.start()
            self.assertTrue(entered.wait(2))
            self.manager.tasks.cancel(response.payload['task']['id'], 'web')
            task = self.finish(response)
        self.assertEqual(task['state'], 'cancelled', task)
        self.assertEqual(list(self.artifacts.root.iterdir()), [])
        self.assertFalse(self.device.file_transfer.active)
        receipt = task['progress']['transfer']
        self.assertEqual((receipt['direction'], receipt['destination']['kind'], receipt['destination']['name']),
                         ('download', 'host', 'log.txt'))
        self.assertEqual((receipt['failed_side'], receipt['failed_operation']), ('destination', 'verifying'))
        self.assertEqual(receipt['source']['state'], 'complete')
        self.assertEqual(receipt['source']['verified_bytes'], receipt['total_bytes'])
        self.assertEqual(receipt['destination']['bytes'], receipt['total_bytes'])
        self.assertEqual(receipt['destination']['verified_bytes'], 0)

    def test_zero_length_transfers_and_host_quota_failure_release_uart(self):
        row = self.stage(b'')
        self.assertEqual(self.finish(self.start('file-upload', artifact_id=row['id'], path='/tmp/empty'))['state'], 'completed')
        self.device.files['/empty'] = b''
        task = self.finish(self.start(path='/empty'))
        self.assertEqual(task['state'], 'completed', task)
        self.assertEqual(task['result']['size'], 0)
        self.artifacts.policy = ArtifactPolicy(max_file=1, max_total=1, reserve_free=0)
        failed = self.finish(self.start())
        self.assertEqual(failed['state'], 'failed')
        self.assertFalse(self.device.file_transfer.active)

    def test_history_api_filters_transfers_and_keeps_receipt_after_artifact_deletion(self):
        task = self.finish(self.start())
        self.artifacts.remove(task['result']['artifact_id'], 'web')
        self.manager.tasks.store.create('identify', 'web', '', task['targets'])
        status, body, _ = self.http('/api/tasks?category=file-transfer&limit=1&target_serial=' + self.device.serial)
        self.assertEqual(status, 200)
        self.assertEqual([record['id'] for record in json.loads(body)['tasks']], [task['id']])
        status, body, _ = self.http('/api/task?id=' + task['id'])
        self.assertEqual(status, 200)
        self.assertEqual(json.loads(body)['task']['progress']['transfer'], task['result']['transfer'])

    def test_http_staging_allows_large_host_chunks_and_keeps_serial_free(self):
        code, raw, _ = self.http('/api/artifact-create', {'key': self.device.key,
            'name': '固件.bin', 'size': len(self.data), 'actor': 'web'})
        self.assertEqual(code, 200)
        artifact_id = json.loads(raw)['artifact']['id']
        code, _, _ = self.http('/api/artifact-append', {'id': artifact_id, 'offset': 0,
            'data_b64': base64.b64encode(self.data).decode()})
        self.assertEqual(code, 200)
        self.assertEqual(body_limit('/api/artifact-append'), 2 * 1024 ** 2)
        self.assertEqual(body_limit('/api/file-transfer/chunk'), 65536)
        self.assertFalse(self.device.file_transfer.active)
        code, raw, _ = self.http('/api/artifact-seal', {'id': artifact_id})
        self.assertEqual(code, 200)
        self.assertEqual(json.loads(raw)['artifact']['sha256'], hashlib.sha256(self.data).hexdigest())
        self.assertEqual(self.http('/api/artifact?id=' + artifact_id)[0], 200)
        self.assertEqual(self.http('/api/artifact-download?id=' + artifact_id)[0], 409)
        self.assertEqual(self.http('/api/artifact-delete', {'id': artifact_id})[0], 200)

    def test_download_cannot_be_published_with_changed_host_content(self):
        original = self.artifacts.seal
        def corrupt(artifact_id, *args, **kwargs):
            path = self.artifacts.root / (artifact_id + '.part')
            path.write_bytes(b'x' * path.stat().st_size)
            return original(artifact_id, *args, **kwargs)
        with mock.patch.object(self.artifacts, 'seal', side_effect=corrupt):
            task = self.finish(self.start())
        self.assertEqual(task['state'], 'failed')
        self.assertEqual(list(self.artifacts.root.iterdir()), [])
        self.assertEqual(self.store.db.execute('SELECT state FROM transfer_artifacts').fetchone()[0], 'failed')
