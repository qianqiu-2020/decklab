import hashlib
import io
from pathlib import Path
import tarfile
import tempfile
import unittest
from unittest.mock import Mock, patch

from decklab_core.device_agent import AgentError
from decklab_core.visual_fixtures import (FixtureBoard, FixtureOutcomeUnknown, FixtureTaskRejected,
                                         prepare_samples, sample_archive)


class VisualFixtureTests(unittest.TestCase):
    def test_preparation_installs_only_missing_bytes_and_checks_readback(self):
        image, pdf, video, audio = ('release-image.png', 'release-document.pdf',
                                    'release-video.mp4', 'release-tone.ogg')
        contents = {name: name.encode() for name in (image, pdf, video, audio)}
        manifest = {name: hashlib.sha256(data).hexdigest() for name, data in contents.items()}
        folder = '/home/debian/音乐/DeckLabReleaseSelftest'
        boot = 'b' * 8 + '-0000-0000-0000-' + 'c' * 12
        board = Mock(record={})
        with tempfile.TemporaryDirectory() as name:
            root = Path(name) / 'visual-fixtures'
            root.mkdir()
            for key, data in contents.items():
                (root / key).write_bytes(data)
            with (
                patch('decklab_core.visual_fixtures.check_account', return_value=(boot, '7')),
                patch('decklab_core.visual_fixtures.inspect_samples', side_effect=[
                    (folder, {image: manifest[image], pdf: 'occupied', audio: manifest[audio]}, False),
                    (folder, dict(manifest, **{pdf: 'occupied'}), True),
                ]) as verify,
                patch('decklab_core.visual_fixtures.upload_samples', return_value=('/tmp/synth.tar.gz', 'd' * 64)) as upload,
                patch('decklab_core.visual_fixtures.install_samples') as install,
            ):
                paths, errors = prepare_samples(root.parent, board, 'debian', set(contents))
        upload.assert_called_once_with(board, {video: contents[video]})
        install.assert_called_once_with(board, 'debian', boot, '7', folder, '/tmp/synth.tar.gz', 'd' * 64,
                                        {video: manifest[video]})
        self.assertTrue(verify.call_args.kwargs['wait_index'])
        self.assertEqual(paths, {name: folder + '/' + name for name in (image, video, audio)})
        self.assertEqual(errors.keys(), {pdf})
        self.assertEqual(board.record['observed_sha256'][video], manifest[video])
        self.assertEqual(board.record['boot_id'], boot)

    def test_media_writes_are_rejected_after_a_session_change(self):
        samples = {'release-image.png': b'sample'}
        boot = 'b' * 8 + '-0000-0000-0000-' + 'c' * 12
        with (
            patch('decklab_core.visual_fixtures.load_samples', return_value=samples),
            patch('decklab_core.visual_fixtures.check_account', return_value=(boot, '8')),
            patch('decklab_core.visual_fixtures.inspect_samples') as inspect,
            patch('decklab_core.visual_fixtures.upload_samples') as upload,
        ):
            with self.assertRaisesRegex(AgentError, '与本轮登录的桌面不一致'):
                prepare_samples('.', Mock(record={}), 'debian', set(samples), expected_session=(boot, '7'))
        inspect.assert_not_called()
        upload.assert_not_called()

    def test_unavailable_adb_falls_back_only_on_first_read(self):
        command = 'test fixture'
        board = FixtureBoard(None, {}, {}, {}, None, {'tasks': []}, lambda: None)
        board.task = Mock(side_effect=[FixtureTaskRejected('USB ADB unavailable', 409), {
            'cleanup_confirmed': True, 'serial_receipt': {'exit_code': 0, 'stdout': 'observed'},
        }])
        self.assertEqual(board.command(command, 'verify-media-desktop'), 'observed')
        self.assertEqual(board.record['command_transport'], 'UART')
        self.assertEqual([call.kwargs['kind'] for call in board.task.call_args_list],
                         ['adb-command', 'serial-command'])
        board = FixtureBoard(None, {}, {}, {}, None, {'tasks': []}, lambda: None)
        board.task = Mock(side_effect=FixtureTaskRejected('USB ADB unavailable', 409))
        with self.assertRaises(FixtureTaskRejected):
            board.command(command, 'install-media-files')
        board.task.assert_called_once_with('install-media-files', kind='adb-command', command=command, timeout=40)

    def test_lost_submit_queries_original_request_without_resubmitting(self):
        record = {'tasks': []}
        board = FixtureBoard(None, {}, {}, {}, None, record, lambda: None)
        board.request = Mock(side_effect=[{}, OSError('reply lost'), OSError('lookup unavailable')])
        with self.assertRaises(FixtureOutcomeUnknown):
            board.task('install-media-files', kind='adb-command', command='test fixture')
        request_id = record['tasks'][0]['request_id']
        self.assertEqual(board.request.call_count, 3)
        self.assertEqual(board.request.call_args_list[1].args[1]['request_id'], request_id)
        board.request.assert_called_with('task', request_id=request_id)

    def test_generated_archive_is_deterministic_and_has_only_regular_samples(self):
        data = {'release-image.png': b'test', 'release-document.pdf': b'paper'}
        first = sample_archive(data)
        self.assertEqual(first, sample_archive(dict(reversed(tuple(data.items())))))
        with tarfile.open(fileobj=io.BytesIO(first), mode='r:gz') as archive:
            self.assertEqual(archive.getnames(), sorted(data))
            self.assertTrue(all(member.isfile() for member in archive.getmembers()))
