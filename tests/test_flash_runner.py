"""No USB or UART: configured flashing runs only temporary local fixtures."""
import json
from contextlib import contextmanager
from dataclasses import replace
import hashlib
import os
from pathlib import Path
import stat
import sys
import tempfile
import time
import unittest
from unittest import mock

from decklab_core.flash_runner import (FlashBook, FlashRunnerError, LocalFlashExecutor,
                                       public_plan, safe_event)
from decklab_core.tasks import TaskCancelled, TaskError


def configuration(argv=None):
    return {'boards': {'board-a': {'binding_revision': 7, 'profile': 'test-board',
        'profile_data': {'id': 'test-board', 'identity': {'product': 'test-board'}},
        'control': {'provider': 'manual'}, 'console': {'provider': 'none'},
        'flash': {'endpoint': 'slot-4', 'argv': argv or [sys.executable],
                  'device': {'port_path': [1, 4], 'vendor_id': 0x1234}, 'timeout': 2}}}}


class FlashBookTests(unittest.TestCase):
    def test_default_disabled_and_agents_need_explicit_grant(self):
        self.assertFalse(FlashBook().available('board-a')['supported'])
        book = FlashBook(configuration())
        self.assertFalse(book.available('board-a', 'agent/alice')['supported'])
        with self.assertRaises(TaskError) as error:
            book.binding('board-a', 'agent/alice')
        self.assertEqual(error.exception.status, 403)
        public = book.available('board-a')
        self.assertEqual(public['binding_revision'], 7)
        self.assertEqual(public['control']['provider'], 'manual')
        self.assertNotIn('argv', json.dumps(public))
        self.assertNotIn('port_path', json.dumps(public))
        self.assertNotIn('profile_data', public)
        self.assertEqual(book.binding('board-a').resources, ['flash:local:slot-4', 'flash-usb:local:1.4'])

    def test_resources_include_final_download_and_intermediate_physical_usb_ports(self):
        config = configuration()
        config['boards']['board-a']['profile_data'].update(
            download_device={'port_path': [3, 2, 1]},
            prepare=[{'kind': 'continue', 'port_path': [1, 4]},
                     {'kind': 'continue', 'port_path': [2, 7]}])
        self.assertEqual(FlashBook(config).binding('board-a').resources,
            ['flash:local:slot-4', 'flash-usb:local:1.4', 'flash-usb:local:2.7', 'flash-usb:local:3.2.1'])

    def test_capability_reports_missing_or_nonexecutable_executor_without_host_path(self):
        with tempfile.TemporaryDirectory() as directory:
            missing = str(Path(directory) / 'private-executor')
            config = configuration([missing])
            with mock.patch('subprocess.Popen') as spawn:
                result = FlashBook(config).available('board-a')
            spawn.assert_not_called()
            self.assertFalse(result['supported'])
            self.assertIn('missing', result['reason'])
            self.assertNotIn(directory, json.dumps(result))
            executable = Path(missing)
            executable.write_text('fixture')
            with mock.patch('decklab_core.flash_runner.os.access', return_value=False):
                result = FlashBook(config).available('board-a')
            self.assertFalse(result['supported'])
            self.assertIn('not executable', result['reason'])
            self.assertNotIn(directory, json.dumps(result))
            config['boards']['board-a']['flash']['argv'] = [directory]
            self.assertFalse(FlashBook(config).available('board-a')['supported'])

    def test_rejects_ambiguous_paths_remote_nodes_commands_and_invalid_limits(self):
        mutations = [
            lambda v: v['flash'].update(argv=['relative/goflash']),
            lambda v: v['flash'].update(device={'usb_serial': 'x'}),
            lambda v: v['flash'].update(device={'port_path': [True, 1]}),
            lambda v: v['flash'].update(node='remote-node'),
            lambda v: v['flash'].update(timeout=True),
            lambda v: v['flash'].update(allow_agent=1),
            lambda v: v['flash'].update(max_cache_bytes=1),
            lambda v: v.update(binding_revision=0),
            lambda v: v.update(control={'provider': 'shell', 'argv': ['rm']}),
        ]
        for mutation in mutations:
            value = configuration()
            mutation(value['boards']['board-a'])
            with self.subTest(value=value), self.assertRaises(ValueError):
                FlashBook(value)

    def test_env_loading_rejects_duplicate_keys(self):
        with tempfile.TemporaryDirectory() as directory:
            config = Path(directory) / 'flash.json'
            config.write_text('{"boards":{},"boards":{}}')
            with mock.patch.dict(os.environ, {'DECKLAB_FLASH': str(config)}), self.assertRaises(ValueError):
                FlashBook.from_env()

    def test_preview_removes_all_host_path_fields_and_executor_configuration(self):
        value = {'digest': 'abc', 'mode': 'full', 'artifact': {'id': 'image', 'path': '/private/image'},
                 'profile': {'prepare': [{'path': '/loader'}]}, 'device': {'port_path': [1, 4]},
                 'writes': [{'storage': 'mmc', 'partition': 'rootfs', 'size': 123,
                             'path': '/private/cache/payload', 'cache_path': '/cache'}]}
        result = public_plan(value)
        self.assertNotIn('/private', json.dumps(result))
        self.assertNotIn('profile', result)
        self.assertEqual(result['writes'], [{'storage': 'mmc', 'partition': 'rootfs', 'size': 123}])


class FlashRunnerTests(unittest.TestCase):
    def test_safe_command_evidence_keeps_wire_status_without_raw_reply(self):
        event = {'event': 'command', 'command': 'UCmd:mmc write 0x100 0x200 0x1',
                 'status': 'OKAY', 'message': 'raw board output'}
        self.assertEqual(safe_event(event), {k: v for k, v in event.items() if k != 'message'})
        event['command'] = 'UCmd:echo password'
        self.assertTrue(safe_event(event)['redacted'])
        self.assertNotIn('command', safe_event(event))

    def setUp(self):
        self.temporary = tempfile.TemporaryDirectory()
        self.root = Path(self.temporary.name).resolve()
        self.helper = self.root / 'helper.py'
        self.runner = LocalFlashExecutor(self.root / 'workspace')

    def tearDown(self):
        self.temporary.cleanup()

    def test_usb2_only_is_forwarded_to_every_k3_bootrom_entry_point(self):
        original = self.binding(
            "print(json.dumps({'event':'result','result':{'usb2_only':request.get('skip_usb3', False)}}))\n")
        profile = {'id': 'auto-spacemit-gpt-v1', 'chip_family': 'k3', 'bootrom_identity': {'version-brom': '1'}}
        target = replace(original, profile_data=profile)
        cases = [
            (target, {}, {}, False),
            (target, {}, {'DECKLAB_FLASH_K3_USB_SPEED': 'usb2'}, True),
            (target, {'FLASH_K3_USB_SPEED': 'usb2'}, {}, True),
            (target, {'FLASH_K3_USB_SPEED': 'auto'}, {'DECKLAB_FLASH_K3_USB_SPEED': 'usb2'}, False),
            (target, {'FLASH_USB2_PORTS': '1.4'}, {}, True),
            (target, {'FLASH_USB2_PORTS': '1.40'}, {}, False),
            (replace(target, profile_data=dict(profile, chip_family='k1')), {'FLASH_K3_USB_SPEED': 'usb2'}, {}, False),
            (replace(target, profile_data=dict(profile, bootrom_identity={})), {'FLASH_K3_USB_SPEED': 'usb2'}, {}, False),
        ]
        for binding, saved, launch, expected in cases:
            environment = {'DECKLAB_FLASH_K3_USB_SPEED': 'auto', 'DECKLAB_FLASH_USB2_PORTS': '', **launch}
            with (self.subTest(saved=saved, launch=launch, profile=binding.profile_data),
                  mock.patch.dict(os.environ, environment),
                  mock.patch('decklab_core.config.SETTINGS.read', return_value={'environment': saved}),
                  mock.patch('decklab_core.flash_runner.executor_capabilities', return_value={'k3_usb_speed'})):
                for operation in ('prepare', 'stream-flash', 'calibrate'):
                    self.assertEqual(self.runner._run(binding, operation, {})['usb2_only'], expected)

    def test_a_newer_unrelated_capability_never_authorizes_extended_streaming(self):
        binding = self.binding("raise AssertionError('unsupported operation was started')")
        with (mock.patch('decklab_core.flash_runner.executor_capabilities',
                         return_value={'eeprom_identity', 'k3_usb_speed', 'ram_boot_k3_stock'}),
              mock.patch.object(self.runner, '_run') as send):
            for options in ({'media': ['nor']}, {'chip_family': 'k1', 'system_storage': 'usb:0'},
                            {'use_builtin_layout': True}, {'source_url': 'https://images.example.test/a.zip'},
                            {'verify_archive': True}, {'unrecognized_option': True}):
                with self.subTest(options=options), self.assertRaises(TaskError):
                    self.runner.stream_flash(binding, dict(version=1, **options))
            send.assert_not_called()
            self.runner.stream_flash(binding, {'version': 1, 'media': ['system'], 'verify_archive': False,
                    'use_builtin_layout': False, 'archive_sha256': '1' * 64, 'restrict_source': True})
            self.assertEqual(send.call_args.args[2], {'version': 1, 'archive_sha256': '1' * 64, 'restrict_source': True})

    def test_eeprom_without_the_feature_does_not_touch_the_board_or_training(self):
        binding = self.binding("raise AssertionError('eeprom-identity was started')")
        with (mock.patch('decklab_core.flash_runner.executor_capabilities', return_value={'ram_boot'}),
              mock.patch('decklab_core.flash_loaders.discard_training') as discard,
              mock.patch.object(self.runner, '_run') as send):
            for field in (None, 'serial'):
                with self.assertRaises(TaskError):
                    self.runner.board_eeprom(binding, field, 'board-b', 'board-a', lambda: None)
            discard.assert_not_called()
            send.assert_not_called()

    def test_k3_usb2_rejects_an_executor_without_speed_selection(self):
        binding = self.binding("assert 'skip_usb3' not in request\n"
                               "print(json.dumps({'event':'result','result':{'ok':True}}))\n")
        binding = replace(binding, profile_data={
            'id': 'auto-spacemit-gpt-v1', 'chip_family': 'k3', 'bootrom_identity': {'version-brom': '1'},
        })
        with (mock.patch('decklab_core.config.SETTINGS.read', return_value={'environment': {'FLASH_K3_USB_SPEED': 'usb2'}}),
              mock.patch('decklab_core.flash_runner.executor_capabilities', return_value={'ram_boot'}) as capabilities):
            with self.assertRaisesRegex(FlashRunnerError, '无法确认执行器支持仅 USB 2.0'):
                self.runner._run(binding, 'prepare', {})
            capabilities.return_value = None
            with self.assertRaisesRegex(FlashRunnerError, '无法确认执行器支持仅 USB 2.0'):
                self.runner._run(binding, 'prepare', {})

    def binding(self, body, timeout=2):
        self.helper.write_text('import json,os,sys,time\nfrom pathlib import Path\n'
                               'request=json.loads(Path(sys.argv[-1]).read_text())\n' + body)
        config = configuration([sys.executable, str(self.helper)])
        config['boards']['board-a']['flash']['timeout'] = timeout
        return FlashBook(config).binding('board-a')

    def prepared_image_fixture(self, argv, artifact, *args, **kwargs):
        # Plan tests below isolate the live-check coordinator. The dedicated
        # preparation tests exercise the host-only import/cache contract.
        workspace = self.runner._directory(self.runner.image_workspace(artifact))
        return {'artifact_sha256': artifact['sha256'], 'workspace': str(workspace)}

    def test_nor_snapshot_uses_only_its_managed_workspace_and_fixed_identity(self):
        workspace = self.runner._directory(self.runner.root / 'cache' / 'plan-nor-test')
        binding = self.binding("assert sys.argv[-3]=='snapshot-nor'\n"
            "assert request['mode']=='partitions' and request['task_id']=='task-fixed' and request['attempt_id']=='attempt-fixed'\n"
            "print(json.dumps({'event':'result','result':{'ok':True,'write_result':'not-started'}}))\n")
        result = self.runner.snapshot(binding, workspace, task_id='task-fixed', attempt_id='attempt-fixed')
        self.assertEqual(result['write_result'], 'not-started')
        for path in (self.root, workspace / 'missing', self.root / 'foreign'):
            with self.assertRaises((TaskError, OSError)):
                self.runner.snapshot(binding, path, task_id='task-fixed', attempt_id='attempt-fixed')

    def test_snapshot_failure_distinguishes_invalid_length_from_interrupted_upload(self):
        workspace = self.runner._directory(self.runner.root / 'cache' / 'plan-nor-failure')
        for diagnostic, expected in [
            ('planned storage read returned an invalid or excessive byte count', 'NOR 读取长度无效或与预期不符'),
            ('planned storage upload stopped after 0 of 8388608 bytes: /private/host-path', 'NOR 读取未完成'),
        ]:
            with self.subTest(diagnostic=diagnostic):
                event = {'event': 'error', 'code': 'nor-read-failed', 'message': 'NOR read stopped; no retry: ' + diagnostic}
                binding = self.binding('print(json.dumps(%r))' % event)
                with self.assertRaises(FlashRunnerError) as error:
                    self.runner.snapshot(binding, workspace, task_id='task-nor', attempt_id='attempt-nor')
                self.assertEqual(error.exception.code, 'nor-read-failed')
                self.assertIn(expected, str(error.exception))
                self.assertIn('本次未写入', str(error.exception))
                self.assertNotIn('/private/host-path', str(error.exception))

    def test_snapshot_accepts_flash_audit_events_from_executor_process(self):
        audit = [
            {'event': 'loader-material', 'partition': 'factory/FSBL.bin'},
            {'event': 'command', 'command': 'getvar:mtd-size', 'status': 'issuing'},
            {'event': 'command', 'command': 'getvar:mtd-size', 'status': 'OKAY'},
            {'event': 'command-limit'},
            {'event': 'firmware-skipped', 'partition': 'partition_nor.json'},
            {'event': 'usb-link', 'usb_link_speed': 4},
        ]
        binding = self.binding('for event in %r:\n    print(json.dumps(event))\n' % audit
                               + "print(json.dumps({'event':'result','result':{'ok':True,'write_result':'not-started'}}))")
        workspace = self.runner._directory(self.runner.root / 'cache' / 'plan-audit-snapshot')
        observed = []
        result = self.runner.snapshot(binding, workspace, on_event=observed.append)
        start, *records, end = observed
        self.assertEqual(start['event'], 'executor-start')
        self.assertEqual(end['event'], 'executor-end')
        self.assertRegex(start['executor_sha256'], r'^[0-9a-f]{64}$')
        for expected, recorded in zip(audit, records, strict=True):
            self.assertEqual(recorded, dict(expected, operation='snapshot-nor', invocation=start['invocation'],
                                           received_ms=recorded['received_ms'], elapsed_ms=recorded['elapsed_ms']))
            self.assertGreaterEqual(recorded['elapsed_ms'], start['elapsed_ms'])
        self.assertEqual(result['write_result'], 'not-started')

    def test_flash_evidence_keeps_usb_stages_and_omits_private_executor_diagnostics(self):
        from decklab_core.flash_usb_events import receive_usb_event

        packet = (b'ACTION=add\0DEVPATH=/devices/usb2/2-3/2-3.4\0SUBSYSTEM=usb\0DEVTYPE=usb_device\0'
                  b'PRODUCT=361c/1001/100\0DEVNUM=025\0SERIAL=private-value\0')
        self.assertIsNone(receive_usb_event(packet, {'2-3.5'}))
        self.assertIsNone(receive_usb_event(packet.replace(b'usb_device', b'usb_interface'), {'2-3.4'}))
        self.assertEqual(receive_usb_event(packet, {'2-3.4'}), {'event': 'host-usb', 'status': 'add',
            'usb_port': '2-3.4', 'usb_address': 25, 'vendor_id': 0x361c, 'product_id': 0x1001})

        error = {'event': 'error', 'code': 'loader-fsbl-timeout',
                 'message': 'RAM U-Boot did not start after the FSBL loaded it: /private/host-file'}
        binding = self.binding('print(json.dumps(%r))' % error)
        observed = []
        with self.assertRaises(FlashRunnerError):
            self.runner._run(binding, 'inspect', {'device': {'port_path': [2, 3, 4], 'usb_address': 24,
                'usb_serial': 'private-serial'}, 'boot_materials': {'fsbl': {'sha256': 'a' * 64,
                'path': '/private/fsbl'}}}, observed.append)
        self.assertEqual(observed[0]['usb_port'], '2-3.4')
        self.assertEqual(observed[0]['fsbl_sha256'], 'a' * 64)
        self.assertEqual(observed[-1]['boundary'], 'waiting-for-uboot-usb')
        self.assertRegex(observed[-1]['diagnostic_id'], r'^[0-9a-f]{12}$')
        self.assertNotIn('private', json.dumps(observed))

    def test_execute_passes_snapshot_reference_without_changing_the_fixed_plan(self):
        workspace = self.runner._directory(self.runner.root / 'cache' / 'plan-nor-execute')
        source = workspace / 'nor-before.bin'
        source.write_bytes(b'private-baseline')
        baseline = dict(id='backup-id', path=str(source), size=source.stat().st_size,
                        sha256=hashlib.sha256(source.read_bytes()).hexdigest())
        binding = self.binding("assert request['nor_baseline']['id']=='backup-id'\n"
            "assert request['plan']=={'verify':'required'}\n"
            "print(json.dumps({'event':'result','result':{'ok':True,'write_result':'completed','verify_result':'verified','verified_bytes':8388608}}))\n")
        result = self.runner.execute(binding, {'verify': 'required'}, workspace=workspace, nor_baseline=baseline)
        self.assertEqual(result['verified_bytes'], 8388608)
        with self.assertRaises(TaskError):
            self.runner.execute(binding, {'verify': 'required'}, workspace=workspace,
                                nor_baseline=dict(baseline, path=str(self.root / 'foreign.bin')))

    def test_failed_verification_keeps_private_readback_receipt_separate_from_public_outcome(self):
        binding = self.binding("print(json.dumps({'event':'error','code':'verify-failed','result':"
            "{'write_result':'completed','verify_result':'failed','nor_after':{'path':'/private/readback.bin'}}}))\n")
        with self.assertRaises(FlashRunnerError) as caught:
            self.runner.execute(binding, {'verify': 'required'})
        self.assertEqual(caught.exception.outcome['write_result'], 'completed')
        self.assertEqual(caught.exception.outcome['verify_result'], 'failed')
        self.assertEqual(caught.exception.nor_snapshots['nor_after']['path'], '/private/readback.bin')
        self.assertNotIn('private', str(caught.exception))
        self.assertNotIn('path', str(caught.exception.outcome))

    def test_nor_workspace_prepares_fixed_materials_without_any_image_or_usb_operation(self):
        binding = self.automatic_binding()
        self.helper.write_text("import json,sys\nfrom pathlib import Path\n"
            "request=json.loads(Path(sys.argv[-1]).read_text())\n"
            "assert sys.argv[-3]=='nor-read-profile' and 'artifact' not in request\n"
            "profile=request['profile'];profile['ram_loader_protocol']='spacemit-ram-v1';profile['prepare']=[]\n"
            "for name in ('fsbl','uboot'):\n"
            " loader=request['boot_materials'][name]\n"
            " profile['prepare'].extend([{'kind':'stage','path':loader['path'],'sha256':loader['sha256']},{'kind':'continue'}])\n"
            "print(json.dumps({'event':'result','result':profile}))\n")
        def materials(binding, workspace, check, root=None):
            result = {'protocol': 'spacemit-ram-v1', 'chip_family': 'k3'}
            for key, member in [('fsbl', 'factory/FSBL.bin'), ('uboot', 'u-boot.itb')]:
                path = Path(workspace) / 'ram-loaders' / member
                path.parent.mkdir(parents=True, exist_ok=True)
                path.write_bytes(b'fixed temporary test loader')
                result[key] = dict(path=str(path), sha256=hashlib.sha256(path.read_bytes()).hexdigest(),
                                   size=path.stat().st_size, name=path.name, id=key)
            return result
        with mock.patch('decklab_core.flash_loaders.prepare_materials', side_effect=materials):
            result = self.runner.nor_workspace(binding)
        self.assertEqual(result['execution_profile']['ram_loader_protocol'], 'spacemit-ram-v1')
        self.assertEqual(len(result['execution_profile']['prepare']), 4)
        self.assertTrue(Path(result['workspace']).is_dir())

    def test_payload_content_metadata_is_separate_from_immutable_plan_and_rejects_foreign_paths(self):
        workspace = self.runner._directory(self.runner.root / 'cache' / 'plan-metadata')
        payload = workspace / 'FSBL.bin'
        payload.write_bytes(b'U-Boot SPL 2022.10-test\0')
        write = dict(storage='active', partition='fsbl', path=str(payload), size=payload.stat().st_size,
                     sha256=hashlib.sha256(payload.read_bytes()).hexdigest())
        result = {'plan': {'writes': [write], 'digest': 'fixed'}, 'payload_candidates': [write]}
        original = json.dumps(result, sort_keys=True)
        info = self.runner._payload_metadata(result, workspace)
        self.assertEqual(len(info), 1)
        self.assertEqual(info[0]['content']['version'], 'U-Boot SPL 2022.10-test')
        self.assertEqual(json.dumps(result, sort_keys=True), original)
        self.assertNotIn(str(workspace), str(info))
        write['path'] = str(self.root / 'foreign.bin')
        with self.assertRaises(FlashRunnerError):
            self.runner._payload_metadata(result, workspace)

    def test_os_payload_metadata_reads_filesystem_facts_without_rehashing(self):
        import gzip
        disk = gzip.decompress((Path(__file__).parent / 'fixtures' / 'os-disk.img.gz').read_bytes())
        workspace = self.runner._directory(self.runner.root / 'cache' / 'plan-os-metadata')
        rootfs = workspace / 'rootfs.ext4'
        rootfs.write_bytes(disk[12288 * 512:28672 * 512])
        image = workspace / 'disk.img'
        image.write_bytes(disk)
        executor_digest = 'e' * 64
        writes = [dict(storage='mmc', partition='rootfs', kind='partition', path=str(rootfs),
                       size=rootfs.stat().st_size, sha256=executor_digest),
                  dict(storage='mmc', partition='', target='mmc', kind='disk', path=str(image),
                       size=image.stat().st_size, sha256='d' * 64)]
        result = {'plan': {'writes': writes, 'digest': 'fixed'}, 'payload_candidates': writes[:1]}
        info = self.runner._payload_metadata(result, workspace)
        self.assertEqual([item['kind'] for item in info], ['partition', 'disk'])
        self.assertEqual(info[0]['content']['version'], 'Bianbu 2.3.5 · 20260908194336')
        self.assertEqual(info[0]['content']['kernels'][0]['release'], '6.6.63')
        self.assertEqual(info[0]['content']['sha256'], executor_digest)
        self.assertEqual(info[1]['content']['format'], 'gpt')
        # Cached OS-only selection previews must retain filesystem descriptions,
        # even when there are no NOR payloads in the selected scope.
        binding = self.binding('pass')
        cached = {'artifact': {}, 'mode': 'partitions', 'writes': writes}
        with mock.patch.object(self.runner, '_run', return_value={'plan': cached}):
            checked = self.runner.check_plan(binding, cached)
        self.assertEqual(checked['payload_metadata'][0]['content']['version'], info[0]['content']['version'])
        self.assertNotIn(str(workspace), str(info))
        writes[0]['size'] += 1
        with self.assertRaises(FlashRunnerError):
            self.runner._payload_metadata(result, workspace)
        writes[0].update(size=rootfs.stat().st_size, path=str(self.root / 'foreign.ext4'))
        info = self.runner._payload_metadata(result, workspace)
        self.assertEqual([item['kind'] for item in info], ['disk'], 'unmanaged OS payloads are skipped, not fatal')

    def automatic_binding(self):
        profile = {'id': 'auto-spacemit-gpt-v1', 'chip_family': 'k3', 'identity': {},
                   'bootrom_identity': {'version-IC': 'K3', 'version-brom': '1.0'},
                   'storages': [{'id': 'active', 'layout_source': 'spacemit-gpt',
                                 'size_getvar': '__decklab_gpt_capacity', 'sector_size': 512,
                                 'partitions': [], 'sparse': True}]}
        return replace(self.binding('pass'), profile='auto-spacemit-gpt-v1', profile_data=profile,
                       target_id='a' * 24, target_generation='b' * 24,
                       device={'port_path': [1, 4], 'usb_address': 3})

    def prepared_profile(self, binding, workspace):
        package = Path(workspace) / 'payloads' / 'image'
        (package / 'factory').mkdir(parents=True)
        fsbl, loader = package / 'factory' / 'FSBL.bin', package / 'u-boot.itb'
        fsbl.write_bytes(b'fixed-fsbl')
        loader.write_bytes(b'fixed-u-boot')
        profile = json.loads(json.dumps(binding.profile_data))
        profile['storages'][0]['package_tables'] = ['partition_universal.json']
        profile['prepare'] = [
            {'kind': 'stage', 'path': str(fsbl), 'sha256': hashlib.sha256(fsbl.read_bytes()).hexdigest()},
            {'kind': 'continue'},
            {'kind': 'stage', 'path': str(loader), 'sha256': hashlib.sha256(loader.read_bytes()).hexdigest()},
            {'kind': 'continue'}]
        return profile

    def test_imported_loader_profile_is_private_and_used_for_target_check(self):
        binding = self.automatic_binding()
        artifact = {'id': 'image', 'sha256': 'a' * 64, 'size': 1, 'path': '/managed/image', 'name': 'image.zip'}
        derived = {}
        def run(current, operation, request, **options):
            if operation == 'image-plan':
                derived.update(self.prepared_profile(binding, request['workspace']))
                return {'plan': {'ready': False}, 'execution_profile': derived}
            self.assertEqual(operation, 'check-plan')
            self.assertEqual(current.profile_data, derived)
            self.assertEqual(request['profile'], derived)
            return {'plan': {'ready': False}, 'requires_prepare': True}
        with mock.patch.object(self.runner, '_run', side_effect=run), \
                mock.patch.object(self.runner, 'prepare_image', side_effect=self.prepared_image_fixture):
            result = self.runner.plan(binding, artifact, 'partitions')
        self.assertEqual(result['execution_profile'], derived)
        self.assertNotIn('prepare', binding.profile_data, 'the source binding must remain fixed')
        self.assertNotIn('execution_profile', public_plan(result))
        self.assertNotIn(str(self.root), json.dumps(public_plan(result)))

    def test_imported_loaders_cannot_escape_cache_change_identity_or_expand_steps(self):
        binding = self.automatic_binding()
        workspace = self.runner._directory(self.root / 'workspace' / 'cache') / 'plan-abcdefgh'
        workspace.mkdir()
        original = self.prepared_profile(binding, workspace)
        accepted = self.runner.execution_binding(binding, original, workspace)
        self.assertEqual(accepted.profile_data, original)
        mutations = [
            lambda p: p['identity'].update(product='different-board'),
            lambda p: p['storages'][0].update(select_oem='erase all'),
            lambda p: p['storages'][0].update(package_tables=['different.json']),
            lambda p: p['prepare'][0].update(sha256='0' * 64),
            lambda p: p['prepare'][0].update(path='/private/factory/FSBL.bin'),
            lambda p: p['prepare'][1].update(port_path=[9, 9]),
            lambda p: p['prepare'].append({'kind': 'continue'}),
        ]
        for mutation in mutations:
            profile = json.loads(json.dumps(original))
            mutation(profile)
            with self.subTest(profile=profile), self.assertRaises(FlashRunnerError):
                self.runner.execution_binding(binding, profile, workspace)
        if os.name == 'posix':
            fsbl = Path(original['prepare'][0]['path'])
            target = fsbl.with_name('original.bin')
            fsbl.rename(target)
            fsbl.symlink_to(target)
            with self.assertRaisesRegex(FlashRunnerError, 'symbolic link'):
                self.runner.execution_binding(binding, original, workspace)

    def test_system_catalogue_reuses_only_exact_pinned_loaders_from_managed_workspace(self):
        initial = self.automatic_binding()
        cache = self.runner._directory(self.runner.root / 'cache')
        old = cache / 'plan-oldstage'
        new = cache / 'plan-newimage'
        old.mkdir(); new.mkdir()
        profile = self.prepared_profile(initial, old)
        profile['ram_loader_protocol'] = 'spacemit-ram-v1'
        binding = self.runner.execution_binding(initial, profile, old)
        candidate = json.loads(json.dumps(profile))
        candidate['system_storage'] = 'scsi:0'
        candidate['storages'][0]['sparse'] = True
        self.assertEqual(self.runner.execution_binding(binding, candidate, new).profile_data, candidate)
        for mutate in (
                lambda p: p.update(system_storage='scsi:0;erase'),
                lambda p: p['identity'].update(product='another-board'),
                lambda p: p['prepare'][0].update(sha256='0' * 64),
                lambda p: p['storages'][0].update(package_tables=['partition_nor.json'])):
            broken = json.loads(json.dumps(candidate)); mutate(broken)
            with self.assertRaises(FlashRunnerError):
                self.runner.execution_binding(binding, broken, new)

    def test_nor_package_catalogue_accepts_pinned_loaders_and_live_ram_without_adding_steps(self):
        initial = self.automatic_binding()
        workspace = self.runner._directory(self.root / 'workspace/cache') / 'plan-abcdefgh'
        workspace.mkdir()
        profile = self.prepared_profile(initial, workspace)
        profile['ram_loader_protocol'] = 'spacemit-ram-v1'
        profile['storages'] = [{'id': 'active', 'label': 'NOR (package payload catalogue)',
            'layout_source': 'spacemit-gpt', 'size_getvar': '__decklab_gpt_capacity',
            'sector_size': 512, 'partitions': [], 'package_tables': ['partition_nor.json'], 'sparse': False}]
        self.assertEqual(self.runner.execution_binding(initial, profile, workspace).profile_data, profile)
        live_data = json.loads(json.dumps(initial.profile_data))
        live_data.pop('bootrom_identity')
        live_data['ram_loader_protocol'] = 'spacemit-ram-v1'
        live = replace(initial, profile_data=live_data)
        live_profile = json.loads(json.dumps(profile))
        live_profile.pop('bootrom_identity'); live_profile.pop('prepare')
        self.assertEqual(self.runner.execution_binding(live, live_profile, workspace).profile_data, live_profile)
        for mutation in (lambda p: p['storages'][0].update(layout_target='mtd'),
                         lambda p: p['storages'][0].update(package_tables=['different.json']),
                         lambda p: p['identity'].update(product='different-board'),
                         lambda p: p.update(ram_loader_protocol='stock'),
                         lambda p: p.update(prepare=[{'kind': 'continue'}])):
            changed = json.loads(json.dumps(live_profile)); mutation(changed)
            with self.subTest(profile=changed), self.assertRaises(FlashRunnerError):
                self.runner.execution_binding(live, changed, workspace)

    def test_nor_execution_profile_accepts_only_fixed_host_import_template(self):
        binding = self.automatic_binding()
        workspace = self.runner._directory(self.root / 'workspace' / 'cache') / 'plan-abcdefgh'
        workspace.mkdir()
        profile = self.prepared_profile(binding, workspace)
        profile['storages'] = [{'id': 'active', 'label': 'MTD (NOR firmware package)',
            'layout_source': 'spacemit-nor', 'size_getvar': 'mtd-size', 'sector_size': 512,
            'partitions': None, 'package_tables': ['partition_nor.json'], 'layout_target': 'mtd', 'sparse': False}]
        self.assertEqual(self.runner.execution_binding(binding, profile, workspace).profile_data, profile)
        absent = replace(binding, profile_data=dict(binding.profile_data))
        absent.profile_data.pop('identity')
        go_profile = json.loads(json.dumps(profile))
        go_profile['identity'] = None
        self.assertEqual(self.runner.execution_binding(absent, go_profile, workspace).profile_data, go_profile)
        for field, value in [('size_getvar', 'blk-size'), ('sparse', True), ('layout_target', 'gpt'),
                             ('select_oem', 'erase-all'), ('partitions', [{'name': 'rootfs'}])]:
            broken = json.loads(json.dumps(profile))
            broken['storages'][0][field] = value
            with self.subTest(field=field), self.assertRaises(FlashRunnerError):
                self.runner.execution_binding(binding, broken, workspace)

    def test_prepared_connection_transition_is_explicit_and_only_for_unready_plan(self):
        initial = self.automatic_binding()
        workspace = self.runner._directory(self.root / 'workspace' / 'cache') / 'plan-abcdefgh'
        workspace.mkdir()
        prepared = self.runner.execution_binding(initial, self.prepared_profile(initial, workspace), workspace)
        final = replace(prepared, device=dict(initial.device, usb_address=4))
        plan = {'artifact': {'id': 'image'}, 'mode': 'partitions', 'ready': False, 'selections': []}
        with mock.patch.object(self.runner, '_run', return_value={'plan': dict(plan, ready=True)}) as run:
            self.runner.check_plan(final, plan, previous_device=initial.device)
        self.assertEqual(run.call_args.args[2]['previous_device'], initial.device)
        self.assertEqual(run.call_args.args[2]['device']['usb_address'], 4)
        for invalid in (dict(plan, ready=True), dict(plan, ready=None)):
            with self.subTest(plan=invalid), self.assertRaises(TaskError):
                self.runner.check_plan(final, invalid, previous_device=initial.device)
        with self.assertRaises(TaskError):
            self.runner.check_plan(final, plan, previous_device={'port_path': [9, 9], 'usb_address': 3})
        with self.assertRaises(TaskError):
            self.runner.check_plan(initial, plan, previous_device=initial.device)

    def test_progress_and_result_with_private_request_and_no_stderr_exposure(self):
        binding = self.binding("print('password=host-secret',file=sys.stderr)\n"
            "print(json.dumps({'event':'progress','phase':'write','done':4,'total':4,'message':'host-secret'}))\n"
            "print(json.dumps({'event':'result','result':{'write_result':'completed','verify_result':'verified',"
            "'private_mode':os.stat(sys.argv[-1]).st_mode & 511}}))\n")
        events = []
        result = self.runner.execute(binding, {'verify': 'required'}, events.append, task_id='task', attempt_id='attempt')
        self.assertEqual(result['write_result'], 'completed')
        if os.name == 'posix':
            self.assertEqual(result['private_mode'], 0o600)
        self.assertEqual([event['event'] for event in events], ['executor-start', 'progress', 'executor-end'])
        self.assertEqual(events[1], {'event': 'progress', 'phase': 'write', 'done': 4, 'total': 4})
        self.assertEqual(list((self.root / 'workspace' / 'requests').iterdir()), [])

    def test_skip_control_preserves_required_plan_and_cleans_private_sidecar(self):
        binding = self.binding("control=Path(sys.argv[-1]+'.skip-verification')\n"
            "print(json.dumps({'event':'progress','phase':'verifying-system','done':0,'total':32}),flush=True)\n"
            "deadline=time.monotonic()+1\n"
            "while not control.exists() and time.monotonic()<deadline: time.sleep(.01)\n"
            "assert control.exists() and control.read_bytes()==b''\n"
            "assert request['plan']=={'verify':'required'}\n"
            "print(json.dumps({'event':'result','result':{'ok':True,'write_result':'completed','verify_result':'skipped'}}))\n")
        requested = []
        result = self.runner.execute(binding, {'verify': 'required'},
            on_event=lambda value: requested.append(value), skip_verification=lambda: bool(requested))
        self.assertEqual(result['verify_result'], 'skipped')
        self.assertEqual(list((self.runner.root / 'requests').iterdir()), [])

    def test_executor_cannot_claim_skip_without_an_operator_request(self):
        binding = self.binding("print(json.dumps({'event':'result','result':"
            "{'ok':True,'write_result':'completed','verify_result':'skipped'}}))\n")
        with self.assertRaisesRegex(FlashRunnerError, 'without an operator request') as error:
            self.runner.execute(binding, {'verify': 'if-supported'})
        self.assertEqual(error.exception.outcome['verify_result'], 'unavailable')

    def test_error_and_failed_result_keep_only_confirmed_domain_outcomes(self):
        report = {'write_result': 'completed', 'verify_result': 'failed', 'boot_result': 'not-requested',
                  'written_bytes': 4096, 'password': 'host-secret', 'argv': ['/private/helper'],
                  'confirmed_bytes': True, 'plan_digest': 'd' * 64}
        for kind in ('error', 'result'):
            value = dict(report)
            if kind == 'result':
                value['ok'] = False
            event = {'event': kind, 'result': value, 'code': 'verify-failed'}
            binding = self.binding('print(%r,flush=True)\nsys.exit(3)' % json.dumps(event))
            with self.subTest(kind=kind), self.assertRaises(FlashRunnerError) as error:
                self.runner.execute(binding, {'verify': 'required'})
            self.assertEqual(error.exception.outcome, {
                'write_result': 'completed', 'verify_result': 'failed', 'boot_result': 'not-requested',
                'written_bytes': 4096, 'plan_digest': 'd' * 64})
            self.assertNotIn('host-secret', str(error.exception))
            if kind == 'error':
                self.assertEqual(error.exception.code, 'verify-failed')
                self.assertIn('verify-failed', str(error.exception))

    def test_error_code_is_available_without_raw_helper_message(self):
        binding = self.binding("print(json.dumps({'event':'error','code':'unsupported-raw-image',"
                               "'message':'host-secret /private/image'}))")
        with self.assertRaises(FlashRunnerError) as error:
            self.runner.inspect(binding)
        self.assertEqual(error.exception.code, 'unsupported-raw-image')
        self.assertIn('unsupported-raw-image', str(error.exception))
        self.assertNotIn('host-secret', str(error.exception))
        self.assertNotIn('/private', str(error.exception))
        self.assertEqual(FlashRunnerError('failure', code='/private/secret').code, '')
        self.assertNotIn('/private', str(FlashRunnerError('failure', code='/private/secret')))

    def test_nor_package_error_explains_missing_adapter_without_helper_details(self):
        binding = self.binding("print(json.dumps({'event':'error','code':'nor-package-unsupported',"
                               "'message':'host-secret /private/image'}))")
        with self.assertRaises(FlashRunnerError) as error:
            self.runner.inspect(binding)
        self.assertEqual(error.exception.code, 'nor-package-unsupported')
        self.assertIn('NOR 固件刷机包', str(error.exception))
        self.assertIn('尚未支持', str(error.exception))
        self.assertNotIn('host-secret', str(error.exception))
        self.assertNotIn('/private', str(error.exception))

    def test_stream_layout_order_failure_explains_the_standard_flash_route(self):
        error_event = {
            'event': 'error', 'code': 'image-invalid',
            'message': ('package stores rootfs.ext4 before partition_universal.json; '
                        'fast mode needs the partition table first, use the normal flashing path'),
        }
        binding = self.binding('print(json.dumps(%r))' % error_event)
        with self.assertRaises(FlashRunnerError) as error:
            self.runner.stream_flash(binding, {'version': 1})
        self.assertEqual(error.exception.code, 'stream-layout-order')
        self.assertIn('读齐所选介质的分区表前，已超出预读缓冲上限', str(error.exception))
        self.assertIn('本次未写入', str(error.exception))
        self.assertEqual(error.exception.outcome['write_result'], 'not-started')

    @mock.patch('decklab_core.flash_runner.executor_capabilities', return_value={'stream_flash_v2'})
    def test_stream_missing_table_names_the_requested_medium(self, capabilities):
        event = {'event': 'error', 'code': 'image-invalid',
                 'message': 'package is missing the requested system or NOR partition table'}
        for request, expected in [
            ({}, '缺少系统盘分区表'),
            ({'media': ['nor']}, '缺少 NOR 分区表'),
            ({'media': ['system', 'nor']}, '缺少所选的一类分区表'),
        ]:
            with self.subTest(request=request):
                binding = self.binding('print(json.dumps(%r))' % event)
                with self.assertRaises(FlashRunnerError) as error:
                    self.runner.stream_flash(binding, dict(request, version=1))
                self.assertEqual(error.exception.code, 'stream-layout-media-mismatch')
                self.assertIn(expected, str(error.exception))
                self.assertIn('本次未写入', str(error.exception))

    def test_target_not_found_explains_the_operation_without_exposing_the_usb_address(self):
        for operation, expected in [
            ('storage-metadata', '读取系统盘版本信息时失去原 USB 刷机连接'),
            ('execute', '找不到本次操作绑定的 USB 刷机设备'),
        ]:
            with self.subTest(operation=operation):
                event = {'event': 'error', 'code': 'target-not-found', 'message': 'no fastboot device at /private/endpoint'}
                binding = self.binding('print(json.dumps(%r))' % event)
                with self.assertRaises(FlashRunnerError) as error:
                    self.runner._run(binding, operation, {})
                self.assertEqual(error.exception.code, 'target-not-found')
                self.assertIn(expected, str(error.exception))
                self.assertNotIn('/private/endpoint', str(error.exception))

    def test_loader_failure_discards_the_embedded_training_result_of_that_port(self):
        from decklab_core import flash_loaders
        binding = self.binding("print(json.dumps({'event':'error','code':'device-ram-unstable',"
                               "'message':'device RAM is unreliable: 2 of 6 on-board checks of 16 MiB random data failed'}))")
        port = tuple(binding.device['port_path'])
        with mock.patch.dict(flash_loaders._EMBEDDED, {port: True}, clear=True), \
                mock.patch.object(flash_loaders, 'discard_training', wraps=flash_loaders.discard_training) as discard:
            with self.assertRaises(FlashRunnerError) as error:
                self.runner.inspect(binding)
            self.assertEqual(error.exception.code, 'device-ram-unstable')
            self.assertIn('已作废', str(error.exception))
            self.assertIn('尚未写入', str(error.exception))
            discard.assert_called_once()
            # The failed comparison does not identify which part of the data path failed.
            with self.assertRaises(FlashRunnerError) as error:
                self.runner.inspect(binding)
            self.assertIn('下载样本计算的 CRC 与控制机不一致', str(error.exception))

    def test_loader_timeout_reports_which_usb_stage_was_expected(self):
        for diagnostic, expected in [
                ('RAM FSBL did not reach its download stage', '等待 SPL'),
                ('download stage timed out', '等待下一阶段')]:
            binding = self.binding("print(json.dumps({'event':'error','code':'loader-fsbl-timeout',"
                                   "'message':%r}))" % diagnostic)
            with self.assertRaises(FlashRunnerError) as error:
                self.runner.inspect(binding)
            self.assertIn(expected, str(error.exception))
            self.assertNotIn('板子已接受 U-Boot 启动命令', str(error.exception))

    def test_uboot_reconnect_timeout_reports_observed_facts_with_or_without_cached_training(self):
        binding = self.binding("print(json.dumps({'event':'error','code':'loader-fsbl-timeout',"
                               "'message':'RAM U-Boot did not start after the FSBL loaded it'}))")
        for embedded in (False, True):
            with self.subTest(embedded=embedded), mock.patch(
                    'decklab_core.flash_loaders.discard_training', return_value=embedded) as discard:
                with self.assertRaises(FlashRunnerError) as error:
                    self.runner.inspect(binding)
                discard.assert_called_once()
                self.assertEqual(error.exception.code, 'loader-fsbl-timeout')
                message = str(error.exception)
                self.assertIn('板子已接受 U-Boot 启动命令，控制机尚未发现新的 USB 刷机接口。尚未写盘。', message)
                self.assertIn('复位开发板', message)
                self.assertIn('重新进入下载模式', message)
                self.assertNotIn('DDR', message)

    def test_legacy_executor_usb_timeout_does_not_cache_speed(self):
        binding = self.binding("print(json.dumps({'event':'error','code':'loader-superspeed-failed',"
                               "'message':'RAM U-Boot did not enumerate after requesting SuperSpeed'}))")
        with self.assertRaises(FlashRunnerError) as error:
            self.runner.inspect(binding)
        self.assertEqual(error.exception.code, 'loader-superspeed-failed')
        self.assertFalse((self.runner.root / 'usb-speed.json').exists())

    def test_corrupt_on_board_expansion_stops_with_an_explicit_reason(self):
        binding = self.binding("print(json.dumps({'event':'error','code':'device-data-corrupt',"
                               "'message':'on-board decompression of a 33554432-byte run failed'}))")
        with self.assertRaises(FlashRunnerError) as error:
            self.runner.inspect(binding)
        self.assertEqual(error.exception.code, 'device-data-corrupt')
        self.assertIn('板上解压命令失败', str(error.exception))
        self.assertIn('此前的分段可能已写入', str(error.exception))

    def test_training_result_events_are_kept_and_not_forwarded(self):
        from decklab_core import flash_loaders
        events = []
        binding = self.binding("print(json.dumps({'event':'ddr-training','result':{'data':'AAAA'}}))\n"
                               "print(json.dumps({'event':'result','result':{'ok':True}}))")
        with mock.patch.object(flash_loaders, 'record_training') as record:
            self.runner.inspect(binding, on_event=events.append) if 'on_event' in self.runner.inspect.__code__.co_varnames else self.runner.inspect(binding)
        record.assert_called_once()
        self.assertEqual(record.call_args.args[2], {'data': 'AAAA'})
        self.assertFalse([e for e in events if e.get('event') == 'ddr-training'])

    def test_required_verification_failure_keeps_completed_write_evidence(self):
        binding = self.binding("print(json.dumps({'event':'result','result':{'write_result':'completed',"
                               "'verify_result':'unavailable','confirmed_bytes':8192}}))")
        with self.assertRaises(FlashRunnerError) as error:
            self.runner.execute(binding, {'verify': 'required'})
        self.assertEqual(error.exception.outcome['write_result'], 'completed')
        self.assertEqual(error.exception.outcome['verify_result'], 'unavailable')
        self.assertEqual(error.exception.outcome['written_bytes'], 8192)

    def test_failures_never_report_success_or_expose_raw_diagnostics(self):
        bodies = [
            "print(json.dumps({'event':'error','code':'write-failed','message':'password=host-secret'}))",
            "print(json.dumps({'event':'result','result':{'write_result':'completed'}}));sys.exit(2)",
            "print(json.dumps({'event':'result','result':{'write_result':'failed'}}))",
            "print(json.dumps({'event':'result','result':{'write_result':'completed','verify_result':'unavailable'}}))",
            "print('not-json host-secret')",
            "print(json.dumps({'event':'arbitrary-event','message':'host-secret'}))",
            "print(json.dumps({'event':'progress','done':8,'total':4}))",
            "print(json.dumps({'event':'result','result':{'write_result':'completed'}}));print(json.dumps({'event':'progress','done':1}))",
            "pass",
        ]
        for body in bodies:
            with self.subTest(body=body):
                binding = self.binding(body)
                with self.assertRaises(FlashRunnerError) as error:
                    self.runner.execute(binding, {'verify': 'required'})
                self.assertNotIn('host-secret', str(error.exception))
                self.assertTrue(error.exception.cleanup_confirmed)

    def test_plan_workspace_is_shared_by_image_and_survives_live_check_failure(self):
        binding = self.binding("print(json.dumps({'event':'result','result':{'workspace':request['workspace'],"
                               "'mode':request['mode'],'budget':request['max_cache_bytes'],"
                               "'target':request.get('target_storage'),'plan':{'mode':request['mode']}}}))")
        artifact = {'id': 'image', 'sha256': 'a' * 64, 'size': 1, 'path': '/managed/image', 'name': 'image.raw'}
        with mock.patch.object(self.runner, 'prepare_image', side_effect=self.prepared_image_fixture):
            first = self.runner.plan(binding, artifact, 'full', target_storage='nvme')
            second = self.runner.plan(binding, artifact, 'full')
        self.assertEqual(first['workspace'], second['workspace'])
        self.assertEqual(Path(first['workspace']).name, artifact['sha256'])
        self.assertTrue(Path(first['workspace']).is_dir())
        self.assertGreater(first['budget'], 0)
        self.assertEqual(first['target'], 'nvme')
        self.assertFalse(self.runner.cleanup_plan(first))
        self.assertTrue(Path(first['workspace']).is_dir())
        binding = self.binding('sys.exit(1)')
        with mock.patch.object(self.runner, 'prepare_image', side_effect=self.prepared_image_fixture), self.assertRaises(FlashRunnerError):
            self.runner.plan(binding, artifact, 'partitions')
        self.assertTrue(Path(first['workspace']).is_dir())
        self.assertFalse(self.runner.cleanup_plan(first))
        self.assertTrue(Path(second['workspace']).exists())

    def test_native_system_storage_ids_reach_executor_but_arbitrary_colon_values_do_not(self):
        binding = self.binding("print(json.dumps({'event':'result','result':{'target':request['target_storage'],'plan':{}}}))")
        artifact = {'id': 'image', 'sha256': 'a' * 64, 'size': 1, 'path': '/managed/image', 'name': 'os.tar.gz'}
        for name in ('scsi:0', 'nvme:1', 'mmc:2', 'usb:3'):
            with mock.patch.object(self.runner, 'prepare_image', side_effect=self.prepared_image_fixture):
                result = self.runner.plan(binding, artifact, 'partitions', target_storage=name)
            self.assertEqual(result['target'], name)
            self.runner.cleanup_plan(result)
        for name in ('scsi:4', 'scsi:-1', 'scsi:0;erase', 'host:0', 'scsi:0/../1'):
            with self.assertRaisesRegex(TaskError, 'invalid flash target storage'):
                self.runner.plan(binding, artifact, 'partitions', target_storage=name)

    def test_image_preparation_precedes_short_usb_inspection_scope(self):
        binding = self.binding('pass')
        artifact = {'id': 'image', 'sha256': 'a' * 64, 'size': 1, 'path': '/managed/image', 'name': 'image.raw'}
        events, held = [], False
        @contextmanager
        def scope():
            nonlocal held
            held = True
            events.append('enter')
            try:
                yield
            finally:
                events.append('leave')
                held = False
        def run(binding, operation, request, **options):
            events.append((operation, held))
            if operation == 'check-plan':
                self.assertEqual(request['plan'], {'digest': 'fixed'})
                self.assertEqual(request['payload_candidates'], [{'partition': 'rootfs'}])
            return {'plan': {'digest': 'fixed'}, 'payload_candidates': [{'partition': 'rootfs'}]}
        with mock.patch.object(self.runner, '_run', side_effect=run), \
                mock.patch.object(self.runner, 'prepare_image', side_effect=self.prepared_image_fixture) as prepare:
            self.runner.plan(binding, artifact, 'full', inspection_scope=scope)
        prepare.assert_called_once()
        self.assertEqual(events, [('image-plan', False), 'enter', ('check-plan', True), 'leave'])

    def test_unknown_plan_process_identifies_which_resources_need_recovery(self):
        binding = self.binding('pass')
        artifact = {'id': 'image', 'sha256': 'a' * 64, 'size': 1, 'path': '/managed/image', 'name': 'image.raw'}
        for failed in ('image-plan', 'check-plan'):
            def run(binding, operation, request, **options):
                if operation == failed:
                    raise FlashRunnerError('cleanup could not be confirmed', 503, False)
                return {'plan': {'digest': 'fixed'}, 'payload_candidates': []}
            with self.subTest(failed=failed), mock.patch.object(self.runner, '_run', side_effect=run), \
                    mock.patch.object(self.runner, 'prepare_image', side_effect=self.prepared_image_fixture), \
                    self.assertRaises(FlashRunnerError) as error:
                self.runner.plan(binding, artifact, 'full')
            self.assertEqual(error.exception.operation, failed)
            self.assertEqual(error.exception.stage, failed)
            self.assertTrue(Path(error.exception.workspace).exists())
            self.runner.cleanup_plan(error.exception.workspace)

    def test_cached_plan_rechecks_target_without_importing_or_reallocating_cache(self):
        binding = self.binding('pass')
        artifact = {'id': 'image', 'sha256': 'a' * 64, 'size': 1, 'path': '/managed/image', 'name': 'image.raw'}
        selected = [{'storage': 'mmc', 'partition': 'rootfs'}]
        plan = {'artifact': artifact, 'mode': 'partitions', 'verify': 'required',
                'target_storage': 'mmc', 'selections': selected, 'digest': 'd' * 64}
        candidates = [{'storage': 'mmc', 'partition': 'rootfs', 'path': '/managed/cached/rootfs'}]
        result = {'plan': dict(plan, ready=True)}
        with mock.patch.object(self.runner, '_run', return_value=result) as run:
            self.assertIs(self.runner.check_plan(binding, plan, candidates), result)
        operation = run.call_args.args[1]
        request = run.call_args.args[2]
        self.assertEqual(operation, 'check-plan')
        self.assertEqual(request['artifact'], artifact)
        self.assertEqual(request['selections'], selected)
        self.assertEqual(request['payload_candidates'], candidates)
        self.assertEqual(request['target_storage'], 'mmc')
        self.assertEqual(request['verify'], 'required')
        self.assertNotIn('selection_update', request)
        self.assertFalse((self.root / 'workspace').exists())
        new_selection = [{'storage': 'mmc', 'partition': 'bootfs'}]
        with mock.patch.object(self.runner, '_run', return_value=result) as run:
            self.runner.check_plan(binding, plan, candidates, selections=new_selection)
        self.assertEqual(run.call_args.args[2]['selections'], new_selection)
        self.assertTrue(run.call_args.args[2]['selection_update'])
        self.assertEqual(plan['selections'], selected)

    def test_unconfirmed_plan_cleanup_retains_workspace_for_recovery(self):
        binding = self.binding('pass')
        artifact = {'id': 'image', 'sha256': 'a' * 64, 'size': 1, 'path': '/managed/image', 'name': 'image.raw'}
        failure = FlashRunnerError('cleanup could not be confirmed', 503, False)
        with mock.patch.object(self.runner, '_run', side_effect=failure), self.assertRaises(FlashRunnerError) as error:
            self.runner.plan(binding, artifact, 'full')
        workspace = Path(error.exception.workspace)
        self.assertTrue(workspace.is_dir())
        self.assertEqual(workspace.parent, self.root / 'workspace' / 'images')
        self.assertEqual(self.runner._cache_reserved, 0)
        # Explicit cleanup is only allowed after the coordinator has proved
        # there are no active processes or recovery references.
        self.assertFalse(self.runner.cleanup_plan(workspace), 'a task cleanup cannot remove a shared image')

    def test_workspace_cleanup_rejects_foreign_path_and_link(self):
        foreign = self.root / 'plan-abcdefgh'
        foreign.mkdir()
        with self.assertRaises(TaskError):
            self.runner.cleanup_plan(str(foreign))
        cache = self.root / 'workspace' / 'cache'
        cache.mkdir(parents=True)
        if os.name == 'posix':
            link = cache / 'plan-abcdefgh'
            link.symlink_to(foreign, target_is_directory=True)
            with self.assertRaises(TaskError):
                self.runner.cleanup_plan(str(link))
            self.assertTrue(foreign.exists())

    def test_timeout_and_cancellation_kill_owned_process(self):
        for cancel in (False, True):
            marker = self.root / ('cancel.pid' if cancel else 'timeout.pid')
            binding = self.binding('Path(%r).write_text(str(os.getpid()))\ntime.sleep(30)' % str(marker), timeout=1)
            def check():
                if cancel and marker.exists():
                    raise TaskCancelled('cancelled')
            started = time.monotonic()
            with self.subTest(cancel=cancel), self.assertRaises(TaskCancelled if cancel else FlashRunnerError):
                self.runner.execute(binding, {}, check=check)
            self.assertLess(time.monotonic() - started, 5)
            if os.name == 'posix':
                with self.assertRaises(ProcessLookupError):
                    os.kill(int(marker.read_text()), 0)

    def test_process_cleanup_failure_retains_recovery_requirement(self):
        binding = self.binding("print(json.dumps({'event':'result','result':{'write_result':'completed'}}))")
        from decklab_core.flash_runner import stream_process
        process = stream_process([sys.executable, str(self.helper), '--request', self._request_fixture()])
        original = process.close
        def close():
            original()
            raise OSError('cannot confirm cleanup')
        with mock.patch('decklab_core.flash_runner.stream_process', return_value=process), \
                mock.patch.object(process, 'close', side_effect=close), self.assertRaises(FlashRunnerError) as error:
            self.runner.execute(binding, {})
        self.assertFalse(error.exception.cleanup_confirmed)

    @unittest.skipUnless(os.name == 'posix', 'requires process groups and /proc')
    def test_success_cleans_lingering_descendants_and_closes_tree_once(self):
        marker = self.root / 'child.pid'
        child = 'import os,time;from pathlib import Path;Path(%r).write_text(str(os.getpid()));time.sleep(30)' % str(marker)
        binding = self.binding('import subprocess\nsubprocess.Popen([sys.executable,"-c",%r])\n'
            'while not Path(%r).exists():time.sleep(.01)\n'
            'print(json.dumps({"event":"result","result":{"write_result":"completed"}}),flush=True)' % (child, str(marker)))
        from decklab_core.flash_runner import stream_process
        closed = []
        def create(argv):
            process = stream_process(argv)
            original = process.close
            def close():
                closed.append(1)
                original()
            process.close = close
            return process
        started = time.monotonic()
        with mock.patch('decklab_core.flash_runner.stream_process', side_effect=create):
            self.runner.execute(binding, {})
        self.assertEqual(closed, [1])
        self.assertLess(time.monotonic() - started, 5)
        status = Path('/proc') / marker.read_text() / 'stat'
        if status.exists():
            self.assertIn(status.read_text().rpartition(')')[2].split()[0], ('Z', 'X'))

    def _request_fixture(self):
        path = self.root / 'request-fixture.json'
        path.write_text('{}')
        return str(path)

    def test_oversized_output_is_bounded_and_stopped(self):
        binding = self.binding("print('x' * 3000,flush=True);time.sleep(30)")
        with mock.patch('decklab_core.flash_runner.MAX_LINE', 1024), self.assertRaisesRegex(FlashRunnerError, 'limit'):
            self.runner.inspect(binding)


if __name__ == '__main__':
    unittest.main()
