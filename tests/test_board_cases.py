import base64
import json
from pathlib import Path
from subprocess import TimeoutExpired
import sys
import tempfile
from types import SimpleNamespace
import threading
import unittest
from unittest.mock import Mock, mock_open, patch

from decklab_core.board_cases import AdbDiscoveryScans, BoardCase, RebootSerialEvidence, SerialEvidence, adb_binding, adb_listing, config, find_transport, library, resolve_connection, rtc_wake_observation, save_case, select_transport, verify_boot
from decklab_core import board_case_target
from decklab_core.board_case_target import run_command
from decklab_core.board_maintenance import maintenance_for
from decklab_core.device import Device
from decklab_core.devices import Manager
from decklab_core.hardware import HardwareBook
from decklab_core.storage import Store
from decklab_core.task_actions import TaskActions
from decklab_core.tasks import TaskError


BOOT1 = '11111111-1111-4111-8111-111111111111'
BOOT2 = '22222222-2222-4222-8222-222222222222'
SERIAL = 'FIXTURE-BOARD'


class AdbLookupTests(unittest.TestCase):
    def setUp(self):
        self.manager = SimpleNamespace(store=SimpleNamespace(has_conflict=lambda serial: False),
            hardware=SimpleNamespace(board_tests={SERIAL: {'usb_port': '2-1'}}), adb_usb_paths={SERIAL: '2-4'},
            remember_adb_usb_path=Mock())
        self.device = SimpleNamespace(serial=SERIAL, connection_id='original', present=True)
        self.listing = '\n'.join(f'clone device usb:2-{i} transport_id:{i}' for i in range(1, 5))
        self.serials = ['B', 'C', 'D', SERIAL]
        self.probes = []
        self.instances = {f'2-{i}': i for i in range(1, 5)}
        for mock in (patch('decklab_core.platform_tools.adb_executable', return_value='adb'),
                     patch('decklab_core.usb_topology.usb_device', side_effect=lambda p: {'generation': self.instances[p]}),
                     patch('decklab_core.board_cases.adb_listing', return_value=self.listing)):
            mock.start()
            self.addCleanup(mock.stop)

    def identify(self, executable, endpoint, timeout):
        self.probes.append(endpoint)
        return {'serial': self.serials[int(endpoint) - 1], 'boot_id': BOOT1}

    def lookup(self, **options):
        return find_transport('adb', SERIAL, self.manager.hardware.board_tests[SERIAL],
                              allow_relocation=True, manager=self.manager, **options)[0]

    def test_current_peer_displaces_the_hint_but_does_not_exclude_a_candidate(self):
        self.serials = [SERIAL, 'B', 'C', 'D']
        peer = SimpleNamespace(serial='D', connection_id='peer', present=True,
            adb_wiring={'serial': 'D', 'connection_id': 'peer', 'path': '2-4', 'generation': 4})
        self.manager.boards = {'D': SimpleNamespace(connection=peer)}
        self.manager.lock = threading.Lock()
        self.manager.adb_usb_paths['D'] = '2-4'
        stage = Mock()
        with patch('decklab_core.board_cases.transport_identity', self.identify):
            for _ in range(3):
                self.assertEqual(self.lookup(on_stage=stage), '2-1')
            self.assertEqual(stage.call_args_list[0].args, ('listing-adb-usb', '2-1'))
            self.assertEqual(self.probes, ['1'] * 3)
            self.serials[3] = SERIAL
            with self.assertRaisesRegex(ConnectionError, '多个 USB'):
                self.lookup(require_unique=True)
            for connection, generation in [('old', 4), ('peer', 5)]:
                peer.connection_id = connection
                self.instances['2-4'] = generation
                self.probes.clear()
                with self.assertRaisesRegex(ConnectionError, '多个 USB'):
                    self.lookup()
                self.assertEqual(self.probes, ['4', '1'])

    def test_disproved_hint_is_corrected_only_for_the_current_connection(self):
        self.serials = [SERIAL, 'B', 'C', 'D']
        self.device.adb_wiring = {}
        self.manager.boards = {SERIAL: SimpleNamespace(connection=self.device)}
        self.manager.lock = threading.Lock()
        with patch('decklab_core.board_cases.transport_identity', self.identify):
            self.assertEqual(self.lookup(), '2-1')
            self.assertEqual(self.lookup(), '2-1')
            self.assertEqual(self.probes, ['4', '1', '1'])
            self.instances['2-1'] = 7
            self.assertEqual(self.lookup(), '2-1')
            self.assertEqual(self.probes[-2:], ['4', '1'])
        self.manager.remember_adb_usb_path.assert_not_called()
        self.assertEqual(self.manager.adb_usb_paths[SERIAL], '2-4')

    def test_late_hint_correction_does_not_replace_a_newer_observation(self):
        self.device.adb_wiring = {}
        self.manager.boards = {SERIAL: SimpleNamespace(connection=self.device)}
        self.serials = [SERIAL, 'B', 'C', 'D']
        def identify(*args):
            self.device.adb_wiring = {'path': '2-3'}
            return self.identify(*args)
        with patch('decklab_core.board_cases.transport_identity', identify):
            self.assertEqual(self.lookup(), '2-1')
        self.assertEqual(self.device.adb_wiring, {'path': '2-3'})

    def test_unanswered_hint_allows_only_a_direct_registered_match(self):
        def identify(executable, endpoint, timeout):
            return {} if endpoint == '4' else self.identify(executable, endpoint, timeout)
        with patch('decklab_core.board_cases.transport_identity', identify):
            self.serials = [SERIAL, 'B', 'C', 'D']
            self.assertEqual(self.lookup(), '2-1')
            with self.assertRaises(ConnectionError):
                self.lookup(require_unique=True)
            self.serials = ['B', SERIAL, 'C', 'D']
            with self.assertRaises(ConnectionError):
                self.lookup()

    def test_only_direct_registration_can_skip_failed_usb_enumeration(self):
        self.serials = [SERIAL, 'B', 'C', 'D']
        self.manager.adb_usb_paths.clear()
        extra = Mock(side_effect=ConnectionError('enumeration failed'))
        with patch('decklab_core.board_cases.adb_listing', return_value=self.listing + '\nnetwork device transport_id:5'), \
                patch('decklab_core.board_cases.transport_identity', self.identify):
            self.assertEqual(self.lookup(usb_endpoints=extra), '2-1')
            extra.assert_not_called()
            with self.assertRaises(ConnectionError):
                self.lookup(require_unique=True, usb_endpoints=extra)
            self.serials = ['B', SERIAL, 'C', 'D']
            with self.assertRaises(ConnectionError):
                self.lookup(usb_endpoints=extra)
        self.assertEqual(extra.call_count, 2)
        self.assertNotIn('5', self.probes)

    def test_strict_probe_rejects_whitespace_in_shell_serial(self):
        def command(executable, *args, timeout):
            serial = SERIAL if args[1] == '4' else padded
            return SimpleNamespace(returncode=0, stdout=f'serial={serial}\nboot_id={BOOT1}\n')
        with patch('decklab_core.board_cases.adb_command', command):
            for padded in (SERIAL + ' ', ' ' + SERIAL):
                with self.assertRaisesRegex(ConnectionError, '板号和启动编号'):
                    self.lookup(require_unique=True)

    def test_registered_hit_is_direct_but_strict_checks_for_duplicates(self):
        self.serials = [SERIAL, SERIAL, 'C', 'D']
        with patch('decklab_core.board_cases.transport_identity', self.identify):
            self.manager.adb_usb_paths[SERIAL] = '2-1'
            for _ in range(2):
                result = adb_binding(self.manager, self.device)
                self.assertNotIn('usb_generation', result)
            self.assertEqual(self.probes, ['1', '1'])
            self.probes.clear()
            with self.assertRaisesRegex(TaskError, '多个 USB'):
                adb_binding(self.manager, self.device, require_unique=True)
            self.assertEqual(self.probes, ['1', '2'])

    def test_last_probe_timeout_cannot_exclude_a_duplicate(self):
        self.manager.hardware.board_tests[SERIAL]['usb_port'] = '2-3'
        self.serials = [SERIAL, SERIAL, 'B', 'C']
        def command(executable, *args, timeout):
            endpoint = args[1]
            facts = self.identify(executable, endpoint, timeout)
            delay = [.02, 2.5, 2.9, 2.9][int(endpoint) - 1]
            clock.now += min(delay, timeout)
            if delay > timeout:
                raise TimeoutExpired(executable, timeout)
            return SimpleNamespace(returncode=0, stdout=f"serial={facts['serial']}\nboot_id={BOOT1}\n")
        clock = SimpleNamespace(monotonic=lambda: clock.now)
        with patch('decklab_core.board_cases.adb_command', command), patch('decklab_core.board_cases.time', clock):
            for strict in (False, True):
                self.probes.clear()
                clock.now = 0
                with self.assertRaises(TaskError):
                    adb_binding(self.manager, self.device, require_unique=strict)
                self.assertEqual(self.probes, ['4', '3', '1', '2'])
                self.assertAlmostEqual(clock.now, 8)
        self.manager.remember_adb_usb_path.assert_not_called()

    def test_relocation_cannot_exclude_an_unidentified_peer(self):
        for unknown in ({}, {'serial': 'unknown', 'boot_id': BOOT1}, {'serial': 'B', 'boot_id': 'bad'}):
            with patch('decklab_core.board_cases.transport_identity',
                       side_effect=[{'serial': SERIAL, 'boot_id': BOOT1}, unknown]):
                with self.assertRaises(TaskError):
                    adb_binding(self.manager, self.device)
        self.manager.remember_adb_usb_path.assert_not_called()

    def test_target_replaced_during_peer_probe_is_not_remembered(self):
        def identify(executable, endpoint, timeout):
            if endpoint == '2':
                self.instances['2-4'] = replacement
            return self.identify(executable, endpoint, timeout)
        with patch('decklab_core.board_cases.transport_identity', identify):
            for replacement in (None, 9):
                for strict in (False, True):
                    self.instances['2-4'] = 4
                    with self.assertRaisesRegex(TaskError, 'USB 连接已变化'):
                        adb_binding(self.manager, self.device, require_unique=strict)
                    self.assertFalse(self.device.adb_wiring)
        self.manager.remember_adb_usb_path.assert_not_called()

    def test_strict_binding_carries_the_probed_instance_and_rejects_missing_evidence(self):
        with patch('decklab_core.board_cases.transport_identity', self.identify):
            binding = adb_binding(self.manager, self.device, require_unique=True)
            self.assertEqual(binding['usb_generation'], 4)
            self.assertEqual(self.device.adb_wiring['generation'], 4)
            self.instances['2-4'] = None
            with self.assertRaises(TaskError):
                adb_binding(self.manager, self.device, require_unique=True)
        self.manager.remember_adb_usb_path.assert_called_once_with(SERIAL, '2-4')

    def test_binding_rechecks_after_lookup_before_recording(self):
        with patch('decklab_core.board_cases.transport_identity', self.identify), \
                patch('decklab_core.usb_topology.usb_device', side_effect=[{'generation': n} for n in (1, 1, 2)]):
            self.manager.adb_usb_paths.clear()
            self.serials[0] = SERIAL
            with self.assertRaisesRegex(TaskError, 'USB 连接已变化'):
                adb_binding(self.manager, self.device)
        self.manager.remember_adb_usb_path.assert_not_called()

    def test_strict_lookup_checks_pathless_usb_but_not_network_transports(self):
        listing = ('clone device usb:2-1 transport_id:1\nclone device transport_id:2\n'
                   'network device transport_id:3')
        self.serials[:2] = [SERIAL, SERIAL]
        with patch('decklab_core.board_cases.adb_listing', return_value=listing), \
                patch('decklab_core.adb_session.usb_endpoints', return_value=[('USB', '1'), ('USB', '2')]), \
                patch('decklab_core.board_cases.transport_identity', self.identify):
            with self.assertRaisesRegex(TaskError, '多个 USB'):
                adb_binding(self.manager, self.device, require_unique=True)
            self.assertEqual(self.probes, ['1', '2'])
            self.serials[0] = 'B'
            with self.assertRaisesRegex(TaskError, '无法核实实时'):
                adb_binding(self.manager, self.device, require_unique=True)
        self.manager.remember_adb_usb_path.assert_not_called()

    def test_scan_cannot_reuse_a_cached_identity_after_reenumeration(self):
        with patch('decklab_core.board_cases.transport_identity', self.identify):
            scans = AdbDiscoveryScans()
            scan = scans.get(scans.start())
            self.assertEqual(adb_binding(self.manager, self.device, scan)['usb_port'], '2-4')
            self.instances['2-4'] = 9
            with self.assertRaisesRegex(TaskError, 'USB 连接已变化'):
                adb_binding(self.manager, self.device, scan)
        self.assertEqual(self.probes, ['4', '1', '2', '3'])


class BoardCasesTests(unittest.TestCase):
    def test_library_shows_builtin_commands_and_only_edits_saved_shell_cases(self):
        with tempfile.TemporaryDirectory() as directory:
            store = Store(Path(directory) / 'registry.sqlite3')
            self.addCleanup(store.close)
            cases = {item['id']: item for item in library(store)['cases']}
            self.assertIn('systemctl --no-block reboot', cases['reboot-aging']['script'])
            self.assertIn('rtcwake -m no -s 35', cases['rtc-wake']['script'])
            self.assertTrue(cases['rtc-wake']['steps'])
            self.assertTrue(cases['rtc-wake']['mechanisms'])
            fields = {'name': ' 检查测试 ', 'script': 'printf "中文"\r\nexit 0', 'timeout': 10}
            case = save_case(store, fields)
            self.assertEqual((case['kind'], case['name'], case['revision']), ('shell', '检查测试', 1))
            self.assertEqual(case['script'], 'printf "中文"\nexit 0')
            self.assertIn(case, library(store)['cases'])
            edit = dict(fields, id=case['id'], revision=1, script='exit 3')
            self.assertEqual(save_case(store, edit)['revision'], 2)
            with self.assertRaises(TaskError) as caught:
                save_case(store, edit)
            self.assertEqual(caught.exception.status, 409)
            with self.assertRaises(TaskError):
                save_case(store, dict(edit, id='rtc-wake'))
            for invalid in ({'timeout': True}, {'timeout': 181},
                            {'script': '\x00exit'}, {'script': '中' * 8192}):
                with self.assertRaises(TaskError):
                    save_case(store, dict(fields, **invalid))
            steps = [{'command':'printf "中文"', 'expected':'中文'}, {'command':'true'}]
            structured = save_case(store, {'name':'逐条核对', 'commands':steps, 'timeout':10})
            self.assertEqual(structured['commands'], [steps[0], dict(steps[1], expected='')])
            self.assertIn(structured, library(store)['cases'])
            with self.assertRaises(TaskError):
                save_case(store, {'name':'逐条核对', 'commands':[dict(steps[0], expected='a\nb')], 'timeout':10})

    def test_shell_runs_with_real_sh_and_logs_output_and_exit_code(self):
        for script, timeout, expected in [
                ("printf '中文输出\\n'; printf 'stderr here\\n' >&2; exit 0", 2, 0),
                ('exit 7', 2, 7),
                ('sleep 30 & wait', 1, 124)]:
            with self.subTest(expected=expected):
                uart = mock_open()
                with tempfile.TemporaryDirectory() as directory:
                    serial_path, boot_path = Path(directory) / 'serial', Path(directory) / 'boot'
                    serial_path.write_text(SERIAL + '\n')
                    boot_path.write_text(BOOT1 + '\n')
                    with patch('builtins.open', uart), patch.object(board_case_target, 'SERIAL', str(serial_path)), \
                            patch.object(board_case_target, 'BOOT', str(boot_path)):
                        board_case_target.main('shell', '/dev/ttyS0', 'CASE', SERIAL, BOOT1,
                                               base64.b64encode(script.encode()).decode(), str(timeout))
                output = b''.join(call.args[0] for call in uart().write.call_args_list).decode()
                self.assertIn('CASE CMD /bin/sh -c ', output)
                self.assertIn(f'CASE EXIT {expected}', output)
                result = next(line.removeprefix('CASE RESULT ') for line in output.splitlines()
                              if line.startswith('CASE RESULT '))
                self.assertEqual(json.loads(result)['status'], 'failed' if expected else 'passed')
                if expected == 0:
                    self.assertIn('CASE stdout\n中文输出', output)
                    self.assertIn('CASE stderr\nstderr here', output)

    def test_step_target_forwards_both_streams_inside_serial_markers_without_line_buffering(self):
        uart = mock_open()
        with tempfile.TemporaryDirectory() as directory:
            serial_path, boot_path = Path(directory) / 'serial', Path(directory) / 'boot'
            serial_path.write_text(SERIAL + '\n')
            boot_path.write_text(BOOT1 + '\n')
            script = base64.b64encode(b"printf 'abc'; printf 'def' >&2; exit 0").decode()
            with patch('builtins.open', uart), patch.object(board_case_target, 'SERIAL', str(serial_path)), \
                    patch.object(board_case_target, 'BOOT', str(boot_path)):
                board_case_target.main('shell-step', '/dev/ttyS0', 'CASE', SERIAL, BOOT1, script, '2')
        output = b''.join(call.args[0] for call in uart().write.call_args_list)
        self.assertIn(b'CASE OUTPUT\nabcdef\nCASE OUTPUT-END\n', output)
        self.assertIn(b'CASE EXIT 0\n', output)

    def test_rtc_wake_waits_for_journal_after_time_spent_suspended(self):
        entry = 'PM: suspend entry (deep)\n'
        journal = iter(('', entry, entry + 'PM: suspend exit\n'))
        interrupts = iter((0, 0, 1, 1))

        def run(argv, _timeout, _emit):
            if argv[:2] == ['journalctl', '-k']:
                if '--show-cursor' in argv:
                    return 0, '-- cursor: s=abcd;i=123\n'
                return 0, next(journal)
            if argv == ['cat', '/proc/interrupts']:
                return 0, f'33: {next(interrupts)} 0 rtc@pmic\n'
            if argv[:2] == ['systemctl', 'show']:
                return 0, 'Result=success\nExecMainStatus=0\n'
            return 0, {
                '/sys/power/mem_sleep': 's2idle [deep]\n',
                '/sys/power/pm_test': '[none]\n',
                '/sys/module/printk/parameters/console_suspend': 'Y\n',
            }.get(argv[-1], '')

        uart = mock_open()
        with patch('builtins.open', uart), \
                patch.object(board_case_target, 'run_command', side_effect=run), \
                patch.object(board_case_target, 'identity', return_value={'serial': SERIAL, 'boot_id': BOOT1}), \
                patch.object(board_case_target.time, 'sleep'), \
                patch.object(board_case_target.time, 'monotonic', side_effect=[100, 101, 104]), \
                patch.object(board_case_target.time, 'clock_gettime', side_effect=[100, 101, 140]):
            board_case_target.main('rtc-wake', '/dev/ttyS0', 'CASE', SERIAL, BOOT1)
        output = b''.join(call.args[0] for call in uart().write.call_args_list).decode()
        result = next(line.removeprefix('CASE RESULT ') for line in output.splitlines()
                      if line.startswith('CASE RESULT '))
        result = json.loads(result)
        self.assertEqual(result['status'], 'passed')
        self.assertEqual(result['rtc_wake'], {
            'counter_source': 'RTC 专用中断', 'counter_before': 0, 'counter_after': 1,
            'deep_entries': 1, 'deep_exits': 1, 'service_result': 'success',
            'service_exit_code': 0, 'alarm_cleared': True})
        row = dict(armed=True, round_finished=True, boot_after=BOOT1, rtc_wake=result['rtc_wake'])
        self.assertEqual(rtc_wake_observation(row, SERIAL, 'passed', True)['wake'], result['rtc_wake'])
        self.assertIsNone(rtc_wake_observation(row, SERIAL, 'passed', False))
        self.assertIsNone(rtc_wake_observation(dict(row, rtc_wake=dict(result['rtc_wake'], alarm_cleared=False)),
                                               SERIAL, 'passed', True))

    def test_subprocess_output_is_emitted_before_command_completion(self):
        with tempfile.TemporaryDirectory() as directory:
            released = Path(directory) / 'released'
            script = ('import pathlib, sys, time\n'
                      'print("step running", flush=True)\n'
                      'while not pathlib.Path(sys.argv[1]).exists(): time.sleep(0.01)\n'
                      'print("command stderr", file=sys.stderr)\n'
                      'sys.exit(7)\n')
            output = []

            def emit(channel, chunk):
                output.append((channel, chunk))
                if channel == 'stdout':
                    released.touch()

            self.assertEqual(run_command([sys.executable, '-c', script, str(released)], 3, emit), (7, 'step running\n'))
            self.assertEqual(output, [('stdout', b'step running\n'), ('stderr', b'command stderr\n')])

    def test_duplicate_android_serial_uses_only_current_transport_at_the_configured_port(self):
        listing = ('cloned device usb:2-1.2 transport_id:81\n'
                   'cloned device usb:2-1.3 transport_id:82\n')
        self.assertEqual(select_transport(listing, '2-1.3'), '82')
        for value in ('', listing.replace('usb:2-1.2', 'usb:2-1.3'),
                      listing.replace('device usb:2-1.3', 'offline usb:2-1.3'),
                      listing + 'cloned device usb:2-1.3\n'):
            with self.assertRaises(ConnectionError):
                select_transport(value, '2-1.3')

    def test_registered_usb_diagnostics_distinguish_visible_interface_and_duplicate(self):
        with patch('decklab_core.board_cases.usb_adb_interface', return_value=True):
            with self.assertRaisesRegex(ConnectionError, '已枚举 ADB 接口'):
                select_transport('', '2-1.3')
        with patch('decklab_core.board_cases.usb_adb_interface', return_value=False):
            with self.assertRaisesRegex(ConnectionError, '已登记的 USB 路径'):
                select_transport('', '2-1.3')
        with self.assertRaisesRegex(ConnectionError, '多个在线'):
            select_transport('A device usb:2-1.3 transport_id:1\nB device usb:2-1.3 transport_id:2', '2-1.3')

    def test_auto_discovery_matches_the_board_identity_not_the_adb_serial(self):
        listing = ('cloned device usb:2-1.2 transport_id:81\n'
                   'cloned device usb:2-1.3 transport_id:82\n'
                   'third offline usb:2-1.4 transport_id:83\n')
        def execute(_executable, *args, **_kwargs):
            if args[0] == 'devices':
                return SimpleNamespace(returncode=0, stdout=listing)
            self.assertIn(args[1], ('81','82'))
            serial = SERIAL if args[1] == '82' else 'OTHER-BOARD'
            return SimpleNamespace(returncode=0, stdout=f'serial={serial}\nboot_id={BOOT1}\nuid=0\nconsoles=ttyS0 tty0\n')
        with patch('decklab_core.board_cases.adb_command', side_effect=execute):
            self.assertEqual(resolve_connection('/fixture/adb', SERIAL, None),
                             {'usb_port':'2-1.3','uart':'/dev/ttyS0','cases':['rtc-wake']})
            with self.assertRaisesRegex(ConnectionError, '未找到'):
                resolve_connection('/fixture/adb', 'OFFLINE-BOARD', None)
            registered = {'usb_port':'2-1.3','uart':'/dev/ttyS0','cases':['reboot-aging']}
            self.assertEqual(resolve_connection('/fixture/adb', SERIAL, registered)['cases'], ['reboot-aging', 'rtc-wake'])

    def test_windows_discovery_has_a_cold_start_budget_without_slowing_live_lookup(self):
        def listing(executable, *args, timeout):
            if timeout <= 3:
                raise TimeoutExpired(executable, timeout)
            return SimpleNamespace(returncode=0, stdout='fixture device transport_id:3')

        with patch('decklab_core.board_cases.sys.platform', 'win32'), \
                patch('decklab_core.platform_tools.adb_executable', return_value='adb.exe'), \
                patch('decklab_core.board_cases.adb_command', side_effect=listing) as execute:
            scans = AdbDiscoveryScans()
            scan = scans.get(scans.start())
            self.assertEqual(scan.listing, 'fixture device transport_id:3')
            execute.assert_called_once_with('adb.exe', 'devices', '-l', timeout=8)
            with self.assertRaises(TimeoutExpired):
                adb_listing('adb.exe')
            execute.assert_called_with('adb.exe', 'devices', '-l', timeout=3)

    @patch('decklab_core.usb_topology.usb_device', return_value={'generation': 'fixture'})
    def test_two_boards_share_one_discovery_scan_but_live_lookup_reads_again(self, usb):
        from collections import Counter
        from concurrent.futures import ThreadPoolExecutor
        scans = AdbDiscoveryScans()
        manager = SimpleNamespace(store=SimpleNamespace(has_conflict=lambda serial: False),
                                  hardware=SimpleNamespace(board_tests={}))
        devices = [SimpleNamespace(serial=serial, connection_id='gen-' + serial, present=True)
                   for serial in ('A', 'B')]
        reported = {'81': 'A', '82': 'B'}
        calls = Counter()
        def execute(executable, *args, **options):
            if args == ('devices', '-l'):
                calls['list'] += 1
                output = 'clone device usb:1-1 transport_id:81\nclone device usb:1-2 transport_id:82'
            else:
                endpoint = args[1]
                calls[endpoint] += 1
                output = f'serial={reported[endpoint]}\nboot_id={BOOT1}'
            return SimpleNamespace(returncode=0, stdout=output)
        with patch('decklab_core.board_cases.adb_command', side_effect=execute), \
                patch('decklab_core.platform_tools.adb_executable', return_value='adb'):
            for round_number in (1, 2):
                scan = scans.get(scans.start())
                with ThreadPoolExecutor(2) as pool:
                    rows = list(pool.map(lambda device: adb_binding(manager, device, scan), devices))
                self.assertEqual([(r['serial'], r['usb_port']) for r in rows], [('A', '1-1'), ('B', '1-2')])
                self.assertEqual(calls, {'list': round_number, '81': round_number, '82': round_number})
            reported['81'] = 'replacement'
            with self.assertRaises(TaskError):
                adb_binding(manager, devices[0])
            self.assertEqual(calls['list'], 3)
            with self.assertRaises(TaskError):
                scans.get('unknown')
            self.assertEqual(calls['list'], 3)

    @patch('decklab_core.usb_topology.usb_device', return_value={'generation': 'fixture'})
    def test_new_adb_operation_follows_unique_board_identity_after_usb_move(self, usb):
        listing = ('cloned device usb:2-3.2 transport_id:81\n'
                   'cloned device usb:2-3.3 transport_id:82\n')
        reported = {'81': 'OTHER-BOARD', '82': SERIAL}

        def execute(_executable, *args, **_kwargs):
            output = listing if args[0] == 'devices' else f'serial={reported[args[1]]}\nboot_id={BOOT1}\nuid=0\n'
            return SimpleNamespace(returncode=0, stdout=output)

        registered = {'usb_port': '2-1.2.3', 'uart': '/dev/ttyS0', 'cases': ['reboot-aging']}
        stages = []
        with patch('decklab_core.board_cases.adb_command', side_effect=execute), \
                patch('decklab_core.board_cases.usb_adb_interface', return_value=False):
            self.assertEqual(find_transport('/fixture/adb', SERIAL, registered, allow_relocation=True,
                                            on_stage=lambda *step: stages.append(step))[:2], ('2-3.3', '82'))
            self.assertEqual(stages, [('listing-adb-usb', '2-1.2.3'), ('matching-adb-board',),
                                      ('verified-moved-adb-port', '2-3.3')])
            with self.assertRaisesRegex(ConnectionError, '已登记的 USB 路径'):
                find_transport('/fixture/adb', SERIAL, registered)
            row = resolve_connection('/fixture/adb', SERIAL, registered)
            self.assertEqual(row, {'usb_port': '2-3.3', 'uart': '/dev/ttyS0', 'cases': ['reboot-aging', 'rtc-wake']})
            self.assertEqual(registered['usb_port'], '2-1.2.3')
            manager = SimpleNamespace(store=SimpleNamespace(has_conflict=lambda serial: False),
                                      hardware=SimpleNamespace(board_tests={SERIAL: registered}),
                                      remember_adb_usb_path=Mock())
            device = SimpleNamespace(serial=SERIAL, connection_id='fixture', present=True)
            with patch('decklab_core.platform_tools.adb_executable', return_value='/fixture/adb'):
                self.assertEqual(adb_binding(manager, device)['usb_port'], '2-3.3')
            manager.remember_adb_usb_path.assert_called_once_with(SERIAL, '2-3.3')
            reported['81'] = SERIAL
            with self.assertRaisesRegex(ConnectionError, '多个 USB 调试连接'):
                find_transport('/fixture/adb', SERIAL, registered, allow_relocation=True)

    @patch('decklab_core.usb_topology.usb_device', return_value={'generation': 'fixture'})
    def test_binding_probes_remembered_port_first_but_requires_one_live_identity(self, usb):
        registered = {'usb_port': '2-1'}
        manager = SimpleNamespace(store=SimpleNamespace(has_conflict=lambda serial: False),
                                  hardware=SimpleNamespace(board_tests={SERIAL: registered}),
                                  adb_usb_paths={SERIAL: '2-9'})
        device = SimpleNamespace(serial=SERIAL, connection_id='fixture', present=True)
        scan = Mock(listing='A device usb:2-1 transport_id:1\nB device usb:2-9 transport_id:9')
        facts = {'serial': SERIAL, 'boot_id': BOOT1}
        with patch('decklab_core.platform_tools.adb_executable', return_value='adb'):
            for strict in (False, True):
                scan.identity.reset_mock()
                scan.identity.side_effect = lambda endpoint, timeout, **kwargs: facts if endpoint == '1' else dict(facts, serial='OTHER')
                self.assertEqual(adb_binding(manager, device, scan, require_unique=strict)['usb_port'], '2-1')
                self.assertEqual([call.args[0] for call in scan.identity.call_args_list], ['9', '1'])
                scan.identity.side_effect = [facts, facts]
                with self.assertRaisesRegex(TaskError, '多个 USB 调试连接'):
                    adb_binding(manager, device, scan, require_unique=strict)
        scan.identity.side_effect = lambda endpoint, timeout, **kwargs: facts if endpoint == '9' else dict(facts, serial='OTHER')
        with self.assertRaisesRegex(ConnectionError, '未找到'):
            find_transport('adb', SERIAL, registered, manager=manager, scan=scan)
        self.assertEqual(scan.identity.call_args.args[0], '1')

    def test_adb_failure_only_checks_the_boards_own_path(self):
        manager = SimpleNamespace(adb_usb_paths={'OTHER': '2-8'})
        scan = SimpleNamespace(listing='A offline usb:2-8')
        for hint, visible, expected in [('2-9', True, '最近核实的 USB 路径 2-9 已枚举'),
                                        ('bad', False, '已登记的 USB 路径 2-1')]:
            manager.adb_usb_paths[SERIAL] = hint
            with patch('decklab_core.board_cases.usb_adb_interface', return_value=visible) as interface:
                with self.assertRaisesRegex(ConnectionError, expected) as error:
                    find_transport('adb', SERIAL, {'usb_port': '2-1'}, allow_relocation=True, manager=manager, scan=scan)
                interface.assert_called_once_with('2-9' if visible else '2-1')
                self.assertIn('adbd', str(error.exception))
                self.assertNotIn('2-8', str(error.exception))
        scan.listing = 'A device usb:2-8 transport_id:1\nB device usb:2-8 transport_id:2'
        with self.assertRaisesRegex(ConnectionError, '多个在线') as error:
            find_transport('adb', SERIAL, None, allow_relocation=True, manager=manager, scan=scan)
        self.assertNotIn('2-8', str(error.exception))

    def test_remembered_path_does_not_hide_usb_transports_without_bus_paths(self):
        manager = SimpleNamespace(adb_usb_paths={SERIAL: '2-9'})
        scan = Mock(listing='A device transport_id:1')
        scan.identity.return_value = {'serial': SERIAL, 'boot_id': BOOT1}
        self.assertEqual(find_transport('adb', SERIAL, None, manager=manager, scan=scan,
                                        allow_relocation=True, usb_endpoints=lambda: [('USB', '1')])[:2], ('USB', '1'))

    def test_rpmi_clock_uses_its_wakeup_event_counter_instead_of_the_shared_irq(self):
        with tempfile.TemporaryDirectory() as directory, patch.object(board_case_target, 'RTC', directory):
            count_file = Path(directory) / 'device/wakeup/wakeup11/event_count'
            count_file.parent.mkdir(parents=True)
            count_file.write_text('10\n')
            def step(args):
                source = Path(args[-1])
                if source.name == 'name':
                    return 0, 'riscv-rpmi-rtc soc:rpmi_rtc@0\n'
                self.assertEqual(source, count_file)
                return 0, source.read_text()
            label, read_count, before = board_case_target.rtc_evidence(step)
            self.assertEqual(label, 'RTC 设备唤醒事件')
            self.assertEqual(before, 10)
            count_file.write_text('11\n')
            self.assertEqual(read_count(), 11)
            count_file.unlink()
            self.assertIsNone(board_case_target.rtc_evidence(step))

    def test_config_rejects_duplicate_ports_and_arbitrary_commands(self):
        row = {'usb_port': '2-1.2', 'uart': '/dev/ttyS0', 'cases': ['rtc-wake']}
        self.assertEqual(config({SERIAL:row}), {SERIAL:row})
        for options in ({SERIAL:dict(row, uart='/tmp/unsafe')},
                        {SERIAL:dict(row, cases=['arbitrary'])},
                        {SERIAL:row, 'ANOTHER':row}):
            with self.assertRaises(ValueError):
                config(options)

    def test_k3_checks_efi_and_actual_root_and_baseline(self):
        facts = {'model':'SpacemiT K3 Pico-ITX', 'multi_user':'active', 'distribution':'debian',
                 'firmware':'0.0.1', 'root':BOOT1+' ext4 rw,noatime', 'root_path':'/fixture/c0e00000.ufshc/host0',
                 'disk_model':'TY7B-128 ', 'esp_partuuid':BOOT2, 'entry':'KINGSTON /UFS(0,0x00){auto_created_boot_option}'}
        baseline = verify_boot(facts)
        self.assertEqual(verify_boot(facts, baseline), baseline)
        for changed in ({'root_path':'/fixture/nvme'}, {'entry':'UEFI NVMe'}, {'root':BOOT1+' ext4 ro'},
                        {'firmware':'0.0.2'}, {'esp_partuuid':BOOT1}):
            with self.assertRaises(ValueError):
                verify_boot(dict(facts, **changed), baseline)

    def test_com260_ifx_discovers_reboot_case_and_keeps_its_ufs_identity(self):
        model = 'SpacemiT K3 CoM260 IFX'
        identity = {'serial': SERIAL, 'boot_id': BOOT1, 'uid': '0', 'consoles': 'tty0 ttyS0', 'model': model}
        with patch('decklab_core.board_cases.find_transport', return_value=('2-3.3', '3', identity)):
            row = resolve_connection('/fixture/adb', SERIAL, None)
        self.assertEqual(row, {'usb_port': '2-3.3', 'uart': '/dev/ttyS0', 'cases': ['reboot-aging','rtc-wake']})
        facts = {'model': model, 'multi_user': 'active', 'distribution': 'debian',
                 'firmware': '0.0.56', 'root': BOOT1+' ext4 rw', 'root_path': '/fixture/c0e00000.ufshc/host0',
                 'disk_model': 'YMTC', 'esp_partuuid': BOOT2,
                 'entry': 'UEFI YMTCMemoryMapped(11,0xc0e00000,0xc0e3ffff)/UFS(0,0x00)'}
        baseline = verify_boot(facts)
        self.assertEqual(verify_boot(facts, baseline), baseline)
        for changed in ({'model': 'SpacemiT K3 BS01DCMA'}, {'disk_model': 'different UFS'},
                        {'entry': 'UEFI NVMe'}, {'root_path': '/fixture/nvme'}):
            with self.subTest(changed=changed), self.assertRaises(ValueError):
                verify_boot(dict(facts, **changed), baseline)

    def fake_case(self):
        def now_off():
            return device.base + len(device.buf)
        device = SimpleNamespace(connection_id='conn1', present=True, stop=threading.Event(),
                                 base=0, buf=bytearray(b'previous\n'), cv=threading.Condition(), now_off=now_off)
        row = {'usb_port':'2-1.2', 'uart':'/dev/ttyS0', 'cases':['rtc-wake']}
        case = BoardCase.__new__(BoardCase)
        case.device, case.connection, case.serial = device, device.connection_id, SERIAL
        case.board = SimpleNamespace(connection=device)
        case.manager = SimpleNamespace(store=Mock(), hardware=SimpleNamespace(board_tests={SERIAL:row}),
                                       artifacts=SimpleNamespace(policy=SimpleNamespace(max_file=8192)))
        case.row, case.case, case.rounds, case.seconds = row, 'rtc-wake', 2, None
        case.registered = row
        case.maintenance = Mock()
        case.endpoint = Mock(return_value='82')
        case.facts = Mock(return_value={'serial':SERIAL,'boot_id':BOOT1})
        case.artifact = Mock(return_value='artifact')
        context = Mock(id='a'*24, cancelled=threading.Event())
        return case, context

    def test_lost_trigger_reply_observes_original_and_never_starts_second_round_on_failure(self):
        case, context = self.fake_case()
        def submit(*args):
            case.device.buf.extend(b'<raw line>\n')
            raise ConnectionError('no receipt')
        case.command = Mock(side_effect=submit)

        def observe(tag, before, baseline, evidence, row):
            evidence.read(case.device)
            self.assertEqual(bytes(evidence.data), b'<raw line>\n')
            return 'uncertain', 'no evidence of a wake'

        case.observe = Mock(side_effect=observe)
        with patch('decklab_core.board_cases.FlashStore') as flash, self.assertRaisesRegex(TaskError, 'no evidence'):
            case.run(context)
        case.command.assert_called_once()
        self.assertEqual(case.command.call_args.args[:3], ('-t','82','shell'))
        last = context.store.update.call_args.kwargs['result']
        self.assertEqual(last['first_issue']['trigger'], 'unknown')
        self.assertEqual(last['first_issue']['serial_lines'], 1)
        self.assertEqual(last['serial_artifact_id'], 'artifact')
        self.assertEqual(last['first_issue']['serial_offset'], 0)
        self.assertEqual(last['first_issue']['serial_size'], len(b'<raw line>\n'))
        case.maintenance.release.assert_not_called()
        case.maintenance.keep_recovery.assert_called_once_with(context.id)
        flash.return_value.update_details.assert_called_once_with(context.id, {'recovery_required': True})

    def test_step_matching_reads_split_utf8_without_newline_and_stops_at_first_mismatch(self):
        case, context = self.fake_case()
        case.case, case.rounds = 'shell-fixture', 1
        case.custom = {'name': 'fixture', 'revision': 2, 'timeout': 10, 'commands': [
            {'command':'printf "中文通过"', 'expected':'中文通过'},
            {'command':'true # 中文通过', 'expected':'中文通过'},
            {'command':'never execute', 'expected':''}]}
        tail = b''
        def submit(*args):
            nonlocal tail
            index = case.command.call_count
            tag = f'DECKLAB-CASE {context.id} 1 STEP {index}'.encode()
            raw = '中文通过'.encode() if index == 1 else b'wrong'
            case.device.buf.extend(tag + ' CMD 中文通过\n'.encode() + tag + b' ISSUED\r\n' + tag + b' OUTPUT\r\n' + raw[:2])
            receipt = json.dumps({'serial': SERIAL, 'boot_id': BOOT1, 'status':'passed', 'reason':'exit 0'}).encode()
            tail = raw[2:] + b'\r\n' + tag + b' OUTPUT-END\r\n' + tag + b' RESULT ' + receipt + b'\r\n'
            return SimpleNamespace(returncode=0, stdout='', stderr='')
        def finish_chunk(_seconds):
            case.device.buf.extend(tail)
        case.command = Mock(side_effect=submit)
        with patch('decklab_core.board_cases.time.sleep', side_effect=finish_chunk), \
                self.assertRaisesRegex(TaskError, '第 2 条命令 · 未看到预期串口输出'):
            case.run(context)
        self.assertEqual(case.command.call_count, 2)
        result = context.store.update.call_args.kwargs['result']['first_issue']
        self.assertEqual(result['command_results'], [
            {'index':1,'status':'passed','expected_matched':True}, {'index':2,'status':'failed','expected_matched':False}])
        self.assertEqual(result['failed_expected'], '中文通过')
        case.maintenance.release.assert_called_once_with(context.id, confirmed=True)

    def test_passing_and_failing_rounds_are_ranges_in_one_serial_archive(self):
        case, context = self.fake_case()
        case.command = Mock(return_value=SimpleNamespace(returncode=0, stdout='', stderr=''))
        logs = [b'first command and output\n', b'second command, error and UART\n']
        def observe(tag, before, baseline, evidence, row):
            index = row['round'] - 1
            case.device.buf.extend(logs[index])
            evidence.read(case.device)
            row.update(round_finished=True, boot_after=BOOT1)
            return ('failed', 'fixture failure') if index else ('passed', 'fixture pass')
        case.observe = Mock(side_effect=observe)
        saved = {}
        def archive(context, name, source):
            source.seek(0)
            saved[name] = source.read()
            return name
        case.artifact = archive
        with self.assertRaisesRegex(TaskError, 'fixture failure'):
            case.run(context)
        result = context.store.update.call_args.kwargs['result']
        self.assertEqual(saved[result['serial_artifact_id']], b''.join(logs))
        for row, raw in zip(result['recent_rounds'], logs):
            start = row['serial_offset']
            self.assertEqual(saved[result['serial_artifact_id']][start:start+row['serial_size']], raw)

    def test_systemd_rejection_ends_without_waiting_or_holding_board(self):
        case, context = self.fake_case()
        stderr = 'Failed to start transient service unit: Cannot set property JobTimeoutUSec, or unknown property.'
        case.command = Mock(return_value=SimpleNamespace(returncode=1, stdout='', stderr=stderr))
        case.observe = Mock()
        with self.assertRaisesRegex(TaskError, '临时服务启动失败.*JobTimeoutUSec'):
            case.run(context)
        args = case.command.call_args.args[3]
        self.assertIn('--property=RuntimeMaxSec=230s', args)
        self.assertNotIn('--property=JobTimeoutSec', args)
        case.observe.assert_not_called()
        context.mark_outcome.assert_called_once_with('not-issued')
        self.assertEqual(context.store.update.call_args.kwargs['result']['first_issue']['trigger'], 'not-issued')
        case.maintenance.release.assert_called_once_with(context.id, confirmed=True)
        case.maintenance.keep_recovery.assert_not_called()

    def test_systemd_missing_dbus_reply_still_observes_the_original_round(self):
        case, context = self.fake_case()
        stderr = 'Failed to start transient service unit: Connection timed out'
        case.command = Mock(return_value=SimpleNamespace(returncode=1, stdout='', stderr=stderr))
        case.observe = Mock(return_value=('uncertain', 'no evidence of a wake'))
        with patch('decklab_core.board_cases.FlashStore'), self.assertRaisesRegex(TaskError, 'no evidence'):
            case.run(context)
        case.command.assert_called_once()
        case.observe.assert_called_once()
        case.maintenance.keep_recovery.assert_called_once_with(context.id)
        case.maintenance.release.assert_not_called()

    def test_rtc_receipt_requires_same_boot_and_an_armed_marker(self):
        case, context = self.fake_case()
        evidence = SerialEvidence(case.device)
        tag = 'DECKLAB-CASE ' + context.id + ' 1'
        receipt = json.dumps(dict(status='passed', reason='rtc', serial=SERIAL, boot_id=BOOT1))
        case.device.buf.extend((tag+' ARMED\r\n'+tag+' RESULT '+receipt+'\r\n').encode())
        row = {}
        self.assertEqual(case.observe(tag, {'boot_id':BOOT1}, None, evidence, row), ('passed','rtc'))
        self.assertEqual(row['boot_after'], BOOT1)
        evidence = SerialEvidence(case.device)
        case.device.buf.extend((tag+' ARMED\n'+tag+' RESULT '+receipt.replace(BOOT1,BOOT2)+'\n').encode())
        self.assertEqual(case.observe(tag, {'boot_id':BOOT1}, None, evidence, {})[0], 'uncertain')

    def test_reboot_handoff_archives_two_uart_windows_without_accepting_unrelated_capture(self):
        board = object()

        def device(generation, path, base, data):
            captured = SimpleNamespace(board=board, serial=SERIAL, present=True, by_path=path,
                                       connection_id=generation, stop=threading.Event(), cv=threading.Condition(),
                                       base=base, buf=bytearray(data), bytes=len(data))
            captured.now_off = lambda: captured.base + len(captured.buf)
            return captured

        old = device('uart-before', '/test/slot-1', 800, b'')
        evidence = RebootSerialEvidence(old, 'CASE')
        old.buf.extend(b'nor m:0x1 d:0x2\nCASE ISSUED\n')
        evidence.read(old)
        self.assertFalse(evidence.boot_marker())
        old.present = False
        old.stop.set()

        new = device('uart-after', '/test/slot-1', 1200, b'nor m:0xa d:0xb\n')
        evidence.read(new)
        self.assertTrue(evidence.boot_marker())
        captured, windows = evidence.archive()
        self.assertEqual(captured, old.buf + new.buf)
        self.assertEqual(windows, [
            {'connection_id': 'uart-before', 'offset': 800, 'size': len(old.buf)},
            {'connection_id': 'uart-after', 'offset': 1200, 'size': len(new.buf)},
        ])
        evidence.read(device('uart-foreign', '/test/slot-9', 1400, b'nor m:0x1 d:0x2\n'))
        self.assertFalse(evidence.boot_marker())
        self.assertTrue(evidence.incomplete)

    def test_reboot_waits_for_current_transport_and_checks_new_boot_against_nor_and_ufs(self):
        case, context = self.fake_case()
        case.case = 'reboot-aging'
        facts = {'model':'SpacemiT K3 Pico-ITX', 'multi_user':'active', 'distribution':'debian',
                 'firmware':'0.0.1', 'root':BOOT1+' ext4 rw', 'root_path':'/fixture/ufshc.ufshc/host0',
                 'disk_model':'TY7B-128', 'esp_partuuid':BOOT2, 'entry':'KINGSTON /UFS(0,0x00)'}
        baseline = verify_boot(facts)
        case.endpoint.side_effect = [ConnectionError('USB temporarily missing'), '91']
        case.facts.return_value = dict(facts, boot_id=BOOT2)
        tag = 'DECKLAB-CASE ' + context.id + ' 1'
        evidence = SerialEvidence(case.device)
        case.device.buf.extend((tag+' ISSUED\nnor m:0x1 d:0x1\n').encode())
        result = {}
        with patch('decklab_core.board_cases.time.sleep'):
            self.assertEqual(case.observe(tag, {'boot_id':BOOT1}, baseline, evidence, result)[0], 'passed')
        case.facts.assert_called_once_with('91', {})
        self.assertEqual(result['boot_after'], BOOT2)
        self.assertTrue(result['round_finished'])

    def test_real_task_admission_deduplicates_and_reserves_across_uart_generations(self):
        with tempfile.TemporaryDirectory() as directory:
            store = Store(Path(directory) / 'registry.sqlite3')
            self.addCleanup(store.close)
            store.bind({'serial':SERIAL,'serial_source':'device-tree','identity_status':'confirmed','ok':True},
                       'fixture-port', '/fixture/tty')
            manager = Manager(store)
            self.addCleanup(manager.close)
            board = manager.boards[SERIAL]
            device = Device('fixture-port', '/fixture/tty', manager, board=board)
            board.attach(device)
            device.present = True
            manager.hardware = HardwareBook({'board_tests':{
                SERIAL:{'usb_port':'2-1.2','uart':'/dev/ttyS0','cases':['rtc-wake']}}})
            started, release = threading.Event(), threading.Event()
            cases_executed = []

            def run(operation, context):
                cases_executed.append(operation.custom)
                started.set()
                try:
                    release.wait(2)
                    return {'case':'rtc-wake','completed_rounds':1}
                finally:
                    operation.maintenance.release(context.id, confirmed=True)

            fields = {'name': 'Read version', 'script': 'test -r /etc/os-release', 'timeout': 20}
            custom = save_case(store, fields)
            payload = {'kind':'board-test','serial':SERIAL,'connection_id':device.connection_id,
                       'case':custom['id'],'case_revision':1,'rounds':1,'request_id':'test-request-1'}
            actions = TaskActions(manager)
            with patch('decklab_core.board_cases.BoardCase.run', run), \
                    patch('decklab_core.platform_tools.adb_executable', return_value='/fixture/adb'), \
                    patch('decklab_core.board_cases.find_transport', return_value=('2-3.3', '82', {'uid': '0'})) as transport:
                first = actions.start(payload, device, 'web')
                self.assertEqual(first.status, 202, first.payload)
                self.assertTrue(started.wait(2))
                self.assertEqual(manager.tasks.store.get(first.payload['task']['id'])['outcome'], 'not-issued')
                self.assertTrue(maintenance_for(manager).holds(SERIAL))
                transport.assert_called_once_with('/fixture/adb', SERIAL, manager.hardware.board_tests[SERIAL],
                                                  manager=manager, allow_relocation=True)
                self.assertEqual(cases_executed[0]['script'], fields['script'])
                save_case(store, dict(fields, id=custom['id'], revision=1, script='exit 1'))
                duplicate = actions.start(payload, device, 'web')
                self.assertEqual(first.payload['task']['id'], duplicate.payload['task']['id'])
                self.assertEqual(actions.start(dict(payload, request_id='test-request-2'), device, 'web').status, 409)
                self.assertEqual(actions.start(dict(payload, case_revision=2, request_id='test-request-3'), device, 'web').status, 423)
                self.assertEqual(actions.start(payload, device, 'agent').status, 403)
                release.set()
                self.assertTrue(manager.tasks.close())
            self.assertFalse(maintenance_for(manager).holds(SERIAL))
