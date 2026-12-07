"""Fast mode (stream-flash) over real HTTP with a simulated executor; no USB or network."""
import copy
import threading
import unittest
from unittest.mock import Mock

from decklab_core.flash_runner import FlashRunnerError
from decklab_core.native_flash_stream import NativeFlashStream
import test_flash_discovery_integration as usb_fixture


class NativeStreamReceiptTests(unittest.TestCase):
    def test_completed_stream_forwards_written_media_to_the_registry(self):
        journal = NativeFlashStream.__new__(NativeFlashStream)
        journal._call = Mock()
        media_written = {'nor': {'target': 'nor0', 'partition_table': 'partition_4M.json',
                                 'writes': [{'partition': 'uboot', 'payload': 'uboot.bin',
                                             'extents': [{'offset': 0, 'size': 100}]}]}}
        result = {'ok': True, 'write_result': 'completed', 'media_written': media_written}

        journal.complete('fixture-task', dict(result, workspace='/tmp/flash-fixture'))

        journal._call.assert_called_once_with('finish', 'fixture-task', cleanup=True, result=result)


class StreamExecutor(usb_fixture.FakeDiscoveryExecutor):
    supports_stream_flash = True
    LAYOUT = {'name': 'Debian-system.tar.gz', 'family': 'debian', 'archive_sha256': 'a' * 64}

    def features(self, argv):
        return {'stream_flash_extended': True, 'eeprom_identity_supported': False, 'k3_usb_speed_supported': False}

    def __init__(self, root):
        super().__init__()
        self.root = root
        self.stream_layout_offer = False
        self.preflight_failure = None
        self.streams, self.stream_failure = [], None
        candidate = usb_fixture.usb_candidate()
        candidate['profile'] = {'id': 'auto-spacemit-gpt-v1', 'chip_family': 'k3', 'identity': {},
            'ram_loader_protocol': 'spacemit-ram-v1',
            'storages': [{'id': 'active', 'layout_source': 'spacemit-gpt', 'size_getvar': '__decklab_gpt_capacity',
                          'sector_size': 512, 'sparse': True, 'partitions': []}]}
        self.candidates = [candidate]

    def stream_loader_workspace(self):
        return self.root

    def stream_flash(self, binding, request, on_event=None, check=lambda: None):
        self.streams.append(copy.deepcopy(request))
        on_event({'event': 'progress', 'phase': 'streaming-image', 'done': 10, 'total': 100})
        if self.preflight_failure:
            raise self.preflight_failure
        if self.stream_layout_offer and not request.get('use_builtin_layout'):
            raise FlashRunnerError('partition table follows a large file', code='stream-layout-builtin-available',
                outcome={'system_disk': request['system_storage'], 'builtin_layouts': [self.LAYOUT],
                         'recommended_layout': self.LAYOUT['archive_sha256']})
        on_event({'event': 'progress', 'phase': 'writing-gpt', 'storage': 'nvme:0'})
        on_event({'event': 'progress', 'phase': 'writing', 'storage': 'nvme:0', 'partition': 'rootfs', 'done': 5, 'total': 50})
        if self.stream_failure:
            raise self.stream_failure
        return {'ok': True, 'write_result': 'completed', 'verify_result': 'package-digests',
                'boot_result': 'reset-command-acknowledged', 'system_disk': 'nvme:0'}


class FlashStreamTests(usb_fixture.FlashDiscoveryHTTPIntegrationTests):
    URL = 'https://images.example/k3/Debian-13-GNOME-K3.tar.gz'

    def setUp(self):
        import tempfile
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)

    def target(self, fixture):
        fixture.manager.flash_executor = fixture.executor = StreamExecutor(self.tmp.name)
        result = self.probe(fixture, self.discover(fixture)[0])
        self.assertTrue(result['capabilities']['stream_flash_supported'], result['capabilities'])
        return result['target']

    def test_legacy_http_rejects_extended_intent_before_starting_and_preserves_tar_disk_request(self):
        from unittest.mock import patch
        with usb_fixture.automatic_flashing() as fixture:
            target = self.target(fixture)
            executor = fixture.executor
            features = dict(executor.features(()), stream_flash_extended=False)
            with patch.object(executor, 'features', return_value=features):
                row = self.discover(fixture)[0]
                self.assertFalse(row['stream_flash_extended'])
                self.assertFalse(row['eeprom_identity_supported'])
                probed = self.probe(fixture, row)
                self.assertFalse(probed['capabilities']['stream_flash_extended'])
                target = probed['target']
                base = dict(self.scope(target), url=self.URL, system_storage='nvme:0')
                for i, options in enumerate(({'media': ['nor']}, {'media': ['system', 'nor']},
                                             {'url': 'https://images.example/buildroot.ZIP?download=true'},
                                             {'verify_archive': True}, {'system_storage': 'usb:4'})):
                    with self.subTest(options=options):
                        code, result = self.request(fixture, '/api/flash-stream',
                            dict(base, **options, request_id='legacy-denied-%s' % i))
                        self.assertIn(code, (400, 409), result)
                        self.assertNotIn('task', result)
                self.assertEqual(executor.streams, [])
                code, response = self.request(fixture, '/api/flash-stream', dict(base, system_storage='usb:3',
                    request_id='legacy-tar-system', media=['system'], verify_archive=False, sha256='e' * 64))
                self.assertEqual(code, 202, response)
                self.assertEqual(self.terminal(fixture, response['task']['id'])['state'], 'completed')
                sent, = executor.streams
                self.assertEqual(set(sent), {'version', 'device', 'chip_family', 'source_url', 'system_storage',
                                             'reset_after', 'memory_budget', 'archive_sha256'})
                self.assertEqual(sent['system_storage'], 'usb:3')
                self.assertEqual(sent['archive_sha256'], 'e' * 64)

    def test_human_operator_streams_package_and_records_results(self):
        with usb_fixture.automatic_flashing() as fixture:
            target = self.target(fixture)
            body = dict(self.scope(target), url=self.URL, system_storage='nvme:0', reset_after=True,
                        request_id='fast-flash-001')
            code, result = self.request(fixture, '/api/flash-stream', body)
            self.assertEqual(code, 202, result)
            task = self.terminal(fixture, result['task']['id'])
            self.assertEqual(task['state'], 'completed', task)
            self.assertEqual(task['flash']['operation'], 'stream')
            self.assertEqual((task['flash']['write_result'], task['flash']['verify_result']), ('completed', 'package-digests'))
            request = fixture.executor.streams[0]
            self.assertEqual((request['source_url'], request['system_storage'], request['chip_family']), (self.URL, 'nvme:0', 'k3'))
            self.assertNotIn('loader', request)  # already in the RAM loader
            code, events = self.request(fixture, '/api/flash-events', query={'id': task['id'], 'after': 0})
            self.assertEqual(code, 200, events)
            self.assertEqual([e['phase'] for e in events['events']], ['streaming-image', 'writing-gpt', 'writing'])
            # A lost response is recovered by the same request, never a second write.
            code, again = self.request(fixture, '/api/flash-stream', body)
            self.assertEqual((code, again['task']['id']), (202, task['id']))
            self.assertEqual(len(fixture.executor.streams), 1)

    def test_url_from_bootrom_stages_the_shared_k3_uboot(self):
        from pathlib import Path
        from unittest.mock import patch
        import os
        manifest = (Path(os.environ['DECKLAB_FLASH_LOADERS']) if os.environ.get('DECKLAB_FLASH_LOADERS') else
                    Path(__file__).resolve().parents[1] / 'packaging/flash-components/common/flash-loaders/manifest.json')
        with usb_fixture.automatic_flashing() as fixture, patch.dict(os.environ, {'DECKLAB_FLASH_LOADERS': str(manifest)}):
            executor = StreamExecutor(self.tmp.name)
            executor.candidates = usb_fixture.FakeBootROMExecutor(self.tmp.name).candidates
            fixture.manager.flash_executor = fixture.executor = executor
            target = self.probe(fixture, self.discover(fixture)[0])['target']
            code, result = self.request(fixture, '/api/flash-stream', dict(self.scope(target), url=self.URL,
                system_storage='nvme:0', request_id='url-stock-bootrom'))
            self.assertEqual(code, 202, result)
            task = self.terminal(fixture, result['task']['id'])
            self.assertEqual(task['state'], 'completed', task)
            loader = executor.streams[0]['loader']
            self.assertEqual(Path(loader['uboot']['path']).read_bytes(), (manifest.parent / 'k3/u-boot.itb').read_bytes())
            self.assertEqual(Path(loader['fsbl']['path']).read_bytes(), (manifest.parent / 'k3/FSBL.bin').read_bytes())

    def test_http_forwards_the_confirmed_media_to_the_stream_executor(self):
        with usb_fixture.automatic_flashing() as fixture:
            target = self.target(fixture)
            for index, (media, disk) in enumerate(((['nor'], 'auto'), (['nor', 'system'], 'nvme:0'))):
                with self.subTest(media=media):
                    code, result = self.request(fixture, '/api/flash-stream', dict(self.scope(target), url=self.URL,
                        system_storage='nvme:0', media=media, request_id='stream-media-%d' % index))
                    self.assertEqual(code, 202, result)
                    task = self.terminal(fixture, result['task']['id'])
                    self.assertEqual(task['state'], 'completed', task)
                    expected = [item for item in ('system', 'nor') if item in media]
                    self.assertEqual(task['flash']['media'], expected)
                    self.assertEqual(fixture.executor.streams[-1]['media'], expected)
                    self.assertEqual(fixture.executor.streams[-1]['system_storage'], disk)
                    self.assertEqual(fixture.executor.streams[-1]['memory_budget'], (1280 if len(media) == 2 else 1024) << 20)

    def test_mixed_archive_keeps_explicit_budget_and_zip_default(self):
        with usb_fixture.automatic_flashing() as fixture:
            target = self.target(fixture)
            for index, (options, budget) in enumerate((
                    ({'url': self.URL, 'memory_budget': 384 << 20}, 384 << 20),
                    ({'url': 'https://images.example/Buildroot-next.zip'}, 1 << 30))):
                with self.subTest(options=options):
                    body = dict(self.scope(target), system_storage='nvme:0', media=['system', 'nor'],
                                request_id='mixed-archive-budget-%d' % index, **options)
                    code, result = self.request(fixture, '/api/flash-stream', body)
                    self.assertEqual(code, 202, result)
                    task = self.terminal(fixture, result['task']['id'])
                    self.assertEqual(task['state'], 'completed', task)
                    self.assertEqual(fixture.executor.streams[-1]['memory_budget'], budget)

    def test_first_flash_request_after_start_is_answered_not_crashed(self):
        with usb_fixture.automatic_flashing() as fixture:
            for name in ('_flash_waiters', '_flash_waiters_lock', '_flash_plans_lock', '_flash_recovery_pins'):
                if hasattr(fixture.manager, name):
                    delattr(fixture.manager, name)
            code, result = self.request(fixture, '/api/flash-stream', {'target_id': '0' * 24,
                'target_generation': 'missing', 'url': self.URL, 'request_id': 'fast-first'})
            self.assertIn(code, (404, 409), result)
            self.assertNotEqual(result.get('code'), 'unavailable', result)

    def test_failure_after_writing_started_is_reported_partial(self):
        with usb_fixture.automatic_flashing() as fixture:
            target = self.target(fixture)
            fixture.executor.stream_failure = FlashRunnerError('fixture stream failure')
            code, result = self.request(fixture, '/api/flash-stream', dict(self.scope(target), url=self.URL,
                request_id='fast-flash-002'))
            self.assertEqual(code, 202, result)
            task = self.terminal(fixture, result['task']['id'])
            self.assertEqual(task['state'], 'failed', task)
            self.assertEqual(task['flash']['write_result'], 'partial-or-unknown')
            self.assertEqual(task['progress']['stream']['read']['done'], 10)
            self.assertEqual(task['progress']['stream']['write']['partition'], 'rootfs')

    def test_nor_write_failure_does_not_claim_nothing_was_written(self):
        with usb_fixture.automatic_flashing() as fixture:
            target = self.target(fixture)

            def interrupted(binding, request, emit, check):
                emit({'event': 'progress', 'phase': 'writing-nor', 'partition': 'fsbl', 'done': 0, 'total': 4096})
                import time
                time.sleep(0.3)
                emit({'event': 'progress', 'phase': 'writing-nor', 'partition': 'fsbl', 'done': 1024, 'total': 4096})
                raise FlashRunnerError('NOR write acknowledgement lost')

            fixture.executor.stream_flash = interrupted
            code, result = self.request(fixture, '/api/flash-stream',
                dict(self.scope(target), url=self.URL, media=['nor'], request_id='nor-write-interrupted'))
            self.assertEqual(code, 202, result)
            task = self.terminal(fixture, result['task']['id'])
            self.assertEqual(task['flash']['write_result'], 'partial-or-unknown')
            write = task['progress']['stream']['write']
            self.assertEqual(write['partition'], 'fsbl')
            self.assertEqual(write['done'], 1024)
            self.assertGreater(write['step_started_ms'], 0)
            self.assertNotIn('bytes_per_second', write)

    def test_unregistered_zip_and_optional_archive_checksum(self):
        with usb_fixture.automatic_flashing() as fixture:
            target = self.target(fixture)
            body = dict(self.scope(target), url='https://images.example/Buildroot-next.zip')
            code, result = self.request(fixture, '/api/flash-stream', dict(body, request_id='zip-stream-first'))
            self.assertEqual(code, 202, result)
            self.assertEqual(self.terminal(fixture, result['task']['id'])['state'], 'completed')
            self.assertNotIn('verify_archive', fixture.executor.streams[-1])
            self.assertNotIn('use_builtin_layout', fixture.executor.streams[-1])
            code, result = self.request(fixture, '/api/flash-stream',
                dict(body, request_id='zip-stream-checked', verify_archive=True))
            self.assertEqual(code, 202, result)
            self.assertTrue(self.terminal(fixture, result['task']['id'])['flash']['verify_archive'])
            self.assertTrue(fixture.executor.streams[-1]['verify_archive'])
            code, _ = self.request(fixture, '/api/flash-stream',
                dict(body, request_id='zip-stream-checked', verify_archive=False))
            self.assertEqual(code, 409)

    def test_zip_server_without_ranges_does_not_start_writing(self):
        with usb_fixture.automatic_flashing() as fixture:
            target = self.target(fixture)
            fixture.executor.preflight_failure = FlashRunnerError('range not supported', code='stream-range-unsupported')
            code, result = self.request(fixture, '/api/flash-stream', dict(self.scope(target),
                url='https://images.example/Buildroot-next.zip', request_id='zip-range-unavailable'))
            self.assertEqual(code, 202, result)
            task = self.terminal(fixture, result['task']['id'])
            self.assertEqual(task['state'], 'failed')
            self.assertEqual(task['flash']['write_result'], 'not-started')
            self.assertTrue(task['error'].endswith('stream-range-unsupported'))
            self.assertNotIn('builtin_layout', task['flash'])

    def test_builtin_layout_retry_uses_only_original_image_disk_and_usb_generation(self):
        with usb_fixture.automatic_flashing() as fixture:
            target = self.target(fixture)
            fixture.executor.stream_layout_offer = True
            scope = self.scope(target)
            code, result = self.request(fixture, '/api/flash-stream', dict(scope, url=self.URL,
                reset_after=False, system_storage='nvme:0', memory_budget=256 << 20, request_id='layout-probe'))
            self.assertEqual(code, 202, result)
            original = self.terminal(fixture, result['task']['id'])
            self.assertEqual(original['state'], 'failed')
            self.assertEqual(original['flash']['write_result'], 'not-started')
            self.assertEqual(original['flash']['builtin_layout'], {'system_disk': 'nvme:0',
                'choices': [StreamExecutor.LAYOUT], 'recommended_sha256': 'a' * 64})
            retry = dict(scope, request_id='layout-confirmed', builtin_layout_from=original['id'],
                         builtin_layout_sha256='a' * 64)
            for change in ({'target_generation': '0' * 24}, {'url': self.URL}, {'system_storage': 'mmc:0'},
                           {'builtin_layout_sha256': 'b' * 64}):
                code, _ = self.request(fixture, '/api/flash-stream', dict(retry, **change))
                self.assertIn(code, (400, 409))
            self.assertEqual(len(fixture.executor.streams), 1)
            code, result = self.request(fixture, '/api/flash-stream', retry)
            self.assertEqual(code, 202, result)
            task = self.terminal(fixture, result['task']['id'])
            self.assertEqual(task['state'], 'completed', task)
            self.assertEqual(task['flash']['builtin_layout_from'], original['id'])
            self.assertEqual(fixture.executor.streams[1], dict(fixture.executor.streams[0],
                use_builtin_layout=True, archive_sha256='a' * 64))
            code, again = self.request(fixture, '/api/flash-stream', retry)
            self.assertEqual((code, again['task']['id']), (202, task['id']))
            self.assertEqual(len(fixture.executor.streams), 2)
            from decklab_core.flash_store import FlashStore
            FlashStore(fixture.manager.store).update_details(original['id'], {'media': ['system', 'nor']})
            code, mixed = self.request(fixture, '/api/flash-stream', dict(retry, request_id='mixed-layout-confirm'))
            self.assertEqual(code, 202, mixed)
            mixed_task = self.terminal(fixture, mixed['task']['id'])
            self.assertEqual(mixed_task['state'], 'completed')
            self.assertEqual(fixture.executor.streams[-1]['media'], ['system', 'nor'])

    def test_invalid_inputs_are_refused_and_agent_uses_restricted_source(self):
        with usb_fixture.automatic_flashing() as fixture:
            target = self.target(fixture)
            for change in ({'url': 'file:///tmp/a.tar.gz'}, {'url': 'https://u:p@images.example/a.tar.gz'},
                           {'url': 'https://images.example/a.img'}, {'system_storage': 'nvme:0;reset'},
                           {'memory_budget': 1}, {'reset_after': 'yes'}, {'artifact_id': 'x'}):
                with self.subTest(change=change):
                    body = dict(self.scope(target), url=self.URL, request_id='fast-invalid')
                    body.update(change)
                    code, result = self.request(fixture, '/api/flash-stream', body)
                    self.assertIn(code, (400, 403, 409), result)
            self.assertEqual(fixture.executor.streams, [])
            token, _ = fixture.grants.issue('all')
            code, result = self.request(fixture, '/api/flash-stream', dict(self.scope(target), url=self.URL,
                request_id='fast-agent'), token=token)
            self.assertEqual(code, 202, result)
            self.assertEqual(self.terminal(fixture, result['task']['id'])['state'], 'completed')
            self.assertTrue(fixture.executor.streams[0]['restrict_source'])

    def test_finished_fast_flash_releases_the_board_and_unconfirmed_stop_keeps_recovery(self):
        from decklab_core.board_maintenance import maintenance_for
        with usb_fixture.automatic_flashing() as fixture:
            target = self.target(fixture)
            body = dict(self.scope(target), url=self.URL, system_storage='nvme:0', request_id='fast-release-001')
            code, result = self.request(fixture, '/api/flash-stream', body)
            self.assertEqual(self.terminal(fixture, result['task']['id'])['state'], 'completed')
            self.assertEqual(maintenance_for(fixture.manager).holds(), [])
            target = self.probe(fixture, target)['target']
            fixture.executor.stream_failure = FlashRunnerError('executor stop unknown', cleanup_confirmed=False)
            code, result = self.request(fixture, '/api/flash-stream', dict(body, request_id='fast-release-002'))
            task = self.terminal(fixture, result['task']['id'])
            self.assertEqual(task['state'], 'failed')
            holds = maintenance_for(fixture.manager).holds()
            self.assertTrue(holds and all(hold['state'] == 'recovery' for hold in holds), holds)
            self.assertTrue(task['flash'].get('recovery_required'), task['flash'])


# The base class's own tests are not repeated here.
for name in list(vars(usb_fixture.FlashDiscoveryHTTPIntegrationTests)):
    if name.startswith('test_') and name not in vars(FlashStreamTests):
        setattr(FlashStreamTests, name, None)


if __name__ == '__main__':
    unittest.main()
