"""DeckLab's wait-usb follows one board by its USB port chain or its board serial."""
import unittest
from unittest import mock

from decklab_core import native_flash_sequence
from decklab_core.flash_discovery import FlashDiscovery
from decklab_core.native_flash_sequence import _UsbWait, board_stage, parse_script, public_step, run_steps, wait_stages
from decklab_core.tasks import TaskError
from test_flash_discovery_integration import FakeDiscoveryExecutor


SERIAL = 'FIXTURE-BOARD-01'
PORT, MOVED = [3, 4, 1], [2, 3, 1]


def candidate(device, stage, board=SERIAL, eeprom=True, strong=True):
    """A probe answer shaped like the executor's read-only discovery."""
    identity = {'version-IC': 'SPA3609' if stage == 'bootrom' else 'spacemit,k3'}
    if stage == 'bootrom':
        identity['version-brom'] = '1.0'
    else:
        if eeprom:
            identity['eeprom-serial'] = board
        if strong:
            identity['serialno'] = board
        if stage == 'uboot':
            identity['version-bootloader'] = 'U-Boot 2022.10-example-ram'
    return {'device': dict(device), 'mode': 'bootrom' if stage == 'bootrom' else 'loader',
            'preparable': stage == 'bootrom', 'serial': board if strong else '',
            'strong_serial': strong, 'serial_source': 'eeprom', 'identity': identity,
            'supported': True, 'profile': None}


class FakeStation:
    """Discovery rows, a probe executor and the registry journal, all in memory."""

    def __init__(self):
        self.rows, self.journal, self.ids = {}, [], {}
        self.executor = FakeDiscoveryExecutor()
        self.executor.candidates = []
        self.argv = ('decklab-flash',)
        self.manager = mock.Mock(boards={}, board_registry=mock.Mock(get=lambda serial: {}))
        self.manager.console_links.begin.return_value = 'nonce'
        self.manager.console_links.finish.return_value = []
        self.registry_owner = mock.Mock()
        self.registry_owner.flash_probe.side_effect = lambda action, **fields: self.journal.append((action, fields))
        self._link_document = FlashDiscovery._link_document
        self.later = []

    def attach(self, port, address, stage, generation, *, board=SERIAL, usb_serial=None, **probe):
        """Plug in one enumeration; a repeated path replaces its row and generation."""
        device = {'port_path': list(port), 'vendor_id': 0x361c, 'product_id': 0x1001, 'usb_address': address}
        if usb_serial:
            device['usb_serial'] = usb_serial
        target = self.ids.setdefault(tuple(port), f'{len(self.ids) + 1:024x}')
        row = self.rows[target] = {'id': target, 'generation': generation, 'serial': None,
                                   'document': {'device': device, 'endpoint': '.'.join(map(str, port)),
                                                'mode': 'bootrom' if stage == 'bootrom' else 'loader'}}
        self.executor.candidates = [value for value in self.executor.candidates
                                    if value['device']['port_path'] != list(port)] + [
                                        candidate(device, stage, board, **probe)]
        return row

    def refresh(self):
        # One discovery round runs only the changes queued before it began.
        pending, self.later = self.later, []
        for change in pending:
            change()
        return {'available': True, 'targets': [
            {'target_id': row['id'], 'target_generation': row['generation'], 'present': True,
             'usb': row['document']['device']} for row in self.rows.values()]}

    def get(self, target_id, generation):
        row = self.rows[target_id]
        if row['generation'] != generation:
            raise TaskError('USB flash connection changed; detect the device again', 409)
        return row


class WaitStageTests(unittest.TestCase):
    def test_stage_names_are_the_only_accepted_argument(self):
        for stage in ('bootrom', 'spl', 'uboot', 'SPL', 'UBoot'):
            self.assertEqual(wait_stages(stage), (stage.lower(),), stage)
        steps, _ = parse_script('fastboot continue\nwait-usb 1001 spl 60\nwait-usb 0x1001 uboot')
        self.assertEqual(steps[1]['wait_usb'], {'product_id': 0x1001, 'version_ic': 'spl', 'stage': 'spl',
                                                'seconds': 60, 'stages': ['spl']})
        self.assertEqual(steps[2]['wait_usb']['stages'], ['uboot'])
        # The old field keeps its value and stage carries the same boot stage.
        self.assertEqual((steps[1]['wait_usb']['version_ic'], steps[1]['wait_usb']['stage']), ('spl', 'spl'))
        # Chip names cannot tell SPL from U-Boot, so they are no longer accepted.
        for legacy in ('k3', 'K3', 'spacemit,k3', 'k1', 'SPA3609', 'spa3609', 'x86'):
            with self.subTest(stage=legacy):
                self.assertIsNone(wait_stages(legacy))
                with self.assertRaisesRegex(TaskError, '启动阶段（bootrom、spl 或 uboot）'):
                    parse_script(f'fastboot continue\nwait-usb 1001 {legacy} 20')

    def test_public_wait_receipts_return_stage_and_version_ic_together(self):
        legacy = public_step({'step': 2, 'operation': 'wait-usb', 'state': 'completed',
                              'expected': {'product_id': 0x1001, 'version_ic': 'spl', 'seconds': 20}})
        self.assertEqual(legacy['expected'], {'product_id': 0x1001, 'version_ic': 'spl', 'stage': 'spl',
                                              'seconds': 20})
        current = public_step({'step': 2, 'operation': 'wait-usb', 'state': 'completed',
                               'expected': {'product_id': 0x1001, 'version_ic': 'uboot', 'stage': 'uboot',
                                            'seconds': 20}})
        self.assertEqual(current['expected'], {'product_id': 0x1001, 'version_ic': 'uboot', 'stage': 'uboot',
                                               'seconds': 20})

    def test_stage_comes_from_the_probe_variables(self):
        device = {'port_path': PORT, 'vendor_id': 0x361c, 'product_id': 0x1001, 'usb_address': 5}
        self.assertEqual(board_stage(candidate(device, 'bootrom')), 'bootrom')
        self.assertEqual(board_stage(candidate(device, 'spl')), 'spl')
        self.assertEqual(board_stage(candidate(device, 'uboot')), 'uboot')
        spl_banner = candidate(device, 'spl')
        spl_banner['identity']['version-bootloader'] = 'U-Boot SPL 2022.10-example-ram'
        self.assertEqual(board_stage(spl_banner), 'spl')
        self.assertEqual(board_stage({'mode': 'unknown', 'identity': {}}), 'unknown')

    def test_the_ram_spl_answers_the_same_bootloader_string_as_uboot(self):
        # The field failure: FSBL.bin contains "U-Boot 2022.10-decklab-ram", so
        # version-bootloader alone said U-Boot while the board was in SPL. The
        # SPL answers no serial; U-Boot proper does.
        device = {'port_path': PORT, 'vendor_id': 0x361c, 'product_id': 0x1001, 'usb_address': 6}
        ram_spl = candidate(device, 'spl', eeprom=False, strong=False)
        ram_spl['identity']['version-bootloader'] = 'U-Boot 2022.10-decklab-ram'
        self.assertEqual(board_stage(ram_spl), 'spl')
        uboot = candidate(device, 'uboot')
        uboot['identity']['version-bootloader'] = 'U-Boot 2022.10-decklab-ram'
        self.assertEqual(board_stage(uboot), 'uboot')


class UsbWaitTests(unittest.TestCase):
    def setUp(self):
        self.station = FakeStation()

    def wait(self, script_stage, *, seconds=1, port=PORT):
        """Start on BootROM at one port, run the leading segment, then wait."""
        original = self.station.attach(port, 5, 'bootrom', 'c' * 24)
        scope = {'actor': 'web', 'task_id': 'd' * 24, 'target_id': original['id'],
                 'generation': original['generation'], 'serial': SERIAL, 'client_id': ''}
        waiter = _UsbWait(self.station, scope, SERIAL, lambda: None, lambda seconds: None)
        seen = waiter.baseline()
        return waiter, original, seen, {'product_id': 0x1001, 'version_ic': script_stage, 'seconds': seconds,
                                        'stages': list(wait_stages(script_stage))}

    def test_the_same_port_chain_reappearing_is_matched_and_pinned(self):
        waiter, original, seen, expected = self.wait('spl')
        # The executor's continue removed BootROM; SPL came back on the same port.
        self.station.later.append(lambda: self.station.attach(PORT, 6, 'spl', 'e' * 24))
        row, selected, stage = waiter.run(original, seen, expected)
        self.assertEqual((row['id'], row['generation'], selected['port_path'], selected['usb_address'], stage),
                         (original['id'], 'e' * 24, PORT, 6, 'spl'))
        (action, fields), = self.station.journal
        self.assertEqual(action, 'sequence-retarget')
        self.assertEqual((fields['target_id'], fields['generation']), (original['id'], original['generation']))
        self.assertEqual((fields['next_target_id'], fields['next_generation']), (original['id'], 'e' * 24))
        self.assertEqual(fields['document']['identity']['eeprom-serial'], SERIAL)

    def test_a_move_to_another_path_is_matched_by_the_usb_descriptor_serial(self):
        waiter, original, seen, expected = self.wait('uboot')
        self.station.later.append(lambda: self.station.attach(MOVED, 9, 'uboot', 'e' * 24,
                                                             usb_serial=SERIAL, eeprom=False))
        row, selected, stage = waiter.run(original, seen, expected)
        self.assertEqual((row['id'], selected['port_path'], stage), ('000000000000000000000002', MOVED, 'uboot'))
        (action, fields), = self.station.journal
        self.assertEqual((action, fields['next_target_id'], fields['next_generation']),
                         ('sequence-retarget', row['id'], 'e' * 24))

    def test_k1_spl_answers_the_default_serial_on_the_same_port(self):
        # Field record: K1 SPL answers serialno 0123456789ABCDEF, U-Boot's
        # default, a version-bootloader without "SPL", and no EEPROM serial.
        waiter, original, seen, expected = self.wait('spl')

        def k1_spl():
            row = self.station.attach(PORT, 6, 'spl', 'e' * 24, eeprom=False, strong=False, usb_serial='dfu-device')
            self.station.executor.candidates[-1]['identity'].update({
                'version-IC': 'spacemit,k1x', 'serialno': '0123456789ABCDEF',
                'version-bootloader': 'U-Boot 2022.10spacemit-g4a312b0027'})
            return row
        self.station.later.append(k1_spl)
        self.assertEqual(waiter.run(original, seen, expected)[2], 'spl')
        self.assertEqual(len(self.station.journal), 1)

    def test_the_loader_that_received_continue_is_not_probed_as_the_next_stage(self):
        # Field record: after SPL took continue, discovery listed the same
        # port and address under a new generation while U-Boot never came up.
        # The wait must not probe that attachment; it is not a re-enumeration.
        waiter, original, seen, expected = self.wait('uboot')
        self.station.later.append(lambda: self.station.attach(PORT, 5, 'spl', 'e' * 24, eeprom=False, strong=False))
        probes = len(self.station.executor.discoveries)
        with mock.patch.object(native_flash_sequence.time, 'monotonic', side_effect=[0, 0, 0, 5]):
            with self.assertRaisesRegex(TaskError, 'no matching USB re-enumeration'):
                waiter.run(original, seen, expected)
        self.assertEqual([value for value in self.station.executor.discoveries[probes:] if value['probe']], [])

    def test_a_loader_that_answers_nothing_yet_is_probed_again(self):
        # K1 SPL enumerates about 150 ms after continue and answers no
        # variable until its Fastboot handler starts.
        waiter, original, seen, expected = self.wait('spl')

        def early_spl():
            row = self.station.attach(PORT, 6, 'spl', 'e' * 24, eeprom=False, strong=False)
            early = self.station.executor.candidates[-1]
            early['identity'] = {}
            early['mode'] = 'unknown'
            self.station.later.append(lambda: early['identity'].update({'version-IC': 'spacemit,k1'}))
            return row
        self.station.later.append(early_spl)
        row, selected, stage = waiter.run(original, seen, expected)
        self.assertEqual((selected['port_path'], stage), (PORT, 'spl'))
        self.assertEqual(len(self.station.journal), 1)

    def test_a_loader_that_never_reports_its_stage_times_out(self):
        waiter, original, seen, expected = self.wait('spl')

        def silent():
            row = self.station.attach(PORT, 6, 'spl', 'e' * 24, eeprom=False, strong=False)
            self.station.executor.candidates[-1].update(identity={}, mode='unknown')
            return row
        self.station.later.append(silent)
        with mock.patch.object(native_flash_sequence.time, 'monotonic', side_effect=[0, 0, 0, 5]):
            with self.assertRaisesRegex(TaskError, 'did not report its boot stage'):
                waiter.run(original, seen, expected)
        self.assertEqual(self.station.journal, [])

    def test_a_lower_case_descriptor_serial_names_the_same_board(self):
        # Linux reported the board's iSerialNumber in lower case on the real
        # station; the wait and the probe must not read it as another board.
        waiter, original, seen, expected = self.wait('uboot')
        self.station.later.append(lambda: self.station.attach(MOVED, 9, 'uboot', 'e' * 24,
                                                             usb_serial=SERIAL.lower(), eeprom=False))
        row, selected, stage = waiter.run(original, seen, expected)
        self.assertEqual((selected['port_path'], stage), (MOVED, 'uboot'))

    def test_a_lower_case_descriptor_serial_proves_a_loader_that_answers_no_serial(self):
        # _same_serial ignores case; when the probe answers no serial, the
        # lower-case descriptor is the only proof on another path.
        waiter, original, seen, expected = self.wait('spl')
        self.station.later.append(lambda: self.station.attach(MOVED, 9, 'spl', 'e' * 24,
                                                             usb_serial=SERIAL.lower(), eeprom=False,
                                                             strong=False))
        row, selected, stage = waiter.run(original, seen, expected)
        self.assertEqual((selected['port_path'], stage), (MOVED, 'spl'))

    def test_a_move_to_another_path_is_matched_by_the_probed_eeprom_serial(self):
        waiter, original, seen, expected = self.wait('uboot')
        self.station.later.append(lambda: self.station.attach(MOVED, 9, 'uboot', 'e' * 24))
        row, selected, stage = waiter.run(original, seen, expected)
        self.assertEqual((selected['port_path'], stage), (MOVED, 'uboot'))
        self.assertEqual(self.station.journal[0][1]['document']['identity']['eeprom-serial'], SERIAL)

    def test_a_same_port_enumeration_is_matched_even_with_a_stale_descriptor_serial(self):
        waiter, original, seen, expected = self.wait('spl')
        self.station.later.append(lambda: self.station.attach(PORT, 6, 'spl', 'e' * 24,
                                                             usb_serial='DEFAULT-SERIAL'))
        self.assertEqual(waiter.run(original, seen, expected)[2], 'spl')

    def test_a_same_port_enumeration_without_a_serial_is_matched_by_the_port(self):
        # SPL answers neither a strong serial nor an EEPROM serial; the task's
        # exclusive hold on this port chain is the proof.
        waiter, original, seen, expected = self.wait('spl')
        self.station.later.append(lambda: self.station.attach(PORT, 6, 'spl', 'e' * 24,
                                                             eeprom=False, strong=False))
        row, selected, stage = waiter.run(original, seen, expected)
        self.assertEqual((selected['port_path'], stage), (PORT, 'spl'))
        self.assertEqual(self.station.journal[0][1]['next_generation'], 'e' * 24)

    def test_a_uboot_on_the_same_port_is_told_from_spl_by_the_serial_it_answers(self):
        # The SPL also fills the USB descriptor serial from the EEPROM, so only
        # the serialno that U-Boot proper answers from its environment counts.
        waiter, original, seen, expected = self.wait('uboot')
        self.station.later.append(lambda: self.station.attach(PORT, 6, 'uboot', 'e' * 24,
                                                             usb_serial=SERIAL, eeprom=False))
        self.assertEqual(waiter.run(original, seen, expected)[2], 'uboot')
        self.station = FakeStation()
        waiter, original, seen, expected = self.wait('uboot')

        def ram_spl():
            row = self.station.attach(PORT, 6, 'spl', 'e' * 24, usb_serial=SERIAL, eeprom=False, strong=False)
            self.station.executor.candidates[-1]['identity']['version-bootloader'] = 'U-Boot 2022.10-example-ram'
            return row
        self.station.later.append(ram_spl)
        with self.assertRaisesRegex(TaskError, 'spl stage, not uboot'):
            waiter.run(original, seen, expected)

    def test_a_move_to_another_path_without_a_serial_fails(self):
        waiter, original, seen, expected = self.wait('uboot')
        self.station.later.append(lambda: self.station.attach(MOVED, 9, 'uboot', 'e' * 24,
                                                             eeprom=False, strong=False))
        with mock.patch.object(native_flash_sequence.time, 'monotonic', side_effect=[0, 0, 5]):
            with self.assertRaisesRegex(TaskError, 'did not verify the selected board serial'):
                waiter.run(original, seen, expected)
        self.assertEqual(self.station.journal, [])

    def test_a_move_to_another_path_that_reports_another_serial_fails(self):
        waiter, original, seen, expected = self.wait('uboot')
        self.station.later.append(lambda: self.station.attach(MOVED, 9, 'uboot', 'e' * 24, board='OTHER-BOARD-02'))
        with mock.patch.object(native_flash_sequence.time, 'monotonic', side_effect=[0, 0, 5]):
            with self.assertRaisesRegex(TaskError, 'did not verify the selected board serial'):
                waiter.run(original, seen, expected)
        # A descriptor naming another board is rejected without probing it.
        self.station = FakeStation()
        waiter, original, seen, expected = self.wait('uboot')
        self.station.executor.discoveries.clear()
        self.station.later.append(lambda: self.station.attach(MOVED, 9, 'uboot', 'f' * 24,
                                                             board='OTHER-BOARD-02', usb_serial='OTHER-BOARD-02'))
        with mock.patch.object(native_flash_sequence.time, 'monotonic', side_effect=[0, 0, 5]):
            with self.assertRaisesRegex(TaskError, 'another board serial'):
                waiter.run(original, seen, expected)
        self.assertEqual([value for value in self.station.executor.discoveries if value['probe']], [])

    def test_a_board_that_fell_back_to_bootrom_never_satisfies_a_loader_wait(self):
        for script_stage in ('uboot', 'spl'):
            with self.subTest(stage=script_stage):
                self.station = FakeStation()
                waiter, original, seen, expected = self.wait(script_stage)
                self.station.later.append(lambda: self.station.attach(PORT, 6, 'bootrom', 'e' * 24))
                with self.assertRaisesRegex(TaskError, 'bootrom stage') as caught:
                    waiter.run(original, seen, expected)
                self.assertEqual(caught.exception.observed[1], 'bootrom')
                self.assertEqual(self.station.journal, [])

    def test_another_board_on_the_same_port_fails(self):
        waiter, original, seen, expected = self.wait('uboot')
        self.station.later.append(lambda: self.station.attach(PORT, 6, 'uboot', 'e' * 24, board='OTHER-BOARD-02'))
        with self.assertRaisesRegex(TaskError, 'another board serial'):
            waiter.run(original, seen, expected)
        self.assertEqual(self.station.journal, [])

    def test_two_new_enumerations_that_both_prove_the_board_are_ambiguous(self):
        waiter, original, seen, expected = self.wait('uboot')

        def both():
            self.station.attach(PORT, 6, 'uboot', 'e' * 24)
            self.station.attach(MOVED, 9, 'uboot', 'f' * 24)
        self.station.later.append(both)
        with self.assertRaisesRegex(TaskError, 'multiple USB re-enumerations'):
            waiter.run(original, seen, expected)
        self.assertEqual(self.station.journal, [])

    def test_an_enumeration_already_present_before_the_segment_is_not_new(self):
        self.station.attach(MOVED, 8, 'uboot', 'e' * 24)
        waiter, original, seen, expected = self.wait('uboot')
        with mock.patch.object(native_flash_sequence.time, 'monotonic', side_effect=[0, 0, 5]):
            with self.assertRaisesRegex(TaskError, 'no matching USB re-enumeration'):
                waiter.run(original, seen, expected)

    def test_an_unrelated_device_is_ignored(self):
        waiter, original, seen, expected = self.wait('uboot')

        def unrelated():
            row = self.station.attach(MOVED, 9, 'uboot', 'e' * 24, board='OTHER-BOARD-02')
            row['document']['device']['product_id'] = 0x2002
        self.station.later.append(unrelated)
        with mock.patch.object(native_flash_sequence.time, 'monotonic', side_effect=[0, 0, 5]):
            with self.assertRaisesRegex(TaskError, 'no matching USB re-enumeration'):
                waiter.run(original, seen, expected)
        self.assertEqual(self.station.journal, [])

    def test_a_silent_loader_on_the_same_port_needs_no_console_echo(self):
        # SPL answers no serial and its link query is not echoed; the wait used
        # to insist on one of them and timed out on every real board.
        waiter, original, seen, expected = self.wait('spl')
        self.station.manager.boards[SERIAL] = mock.Mock(connection=mock.Mock(fd=3, connection_id='console-1'))

        def silent_spl():
            row = self.station.attach(PORT, 6, 'spl', 'e' * 24, eeprom=False, strong=False)
            self.station.executor.candidates[-1]['link_sent'] = True
            return row
        self.station.later.append(silent_spl)
        self.assertEqual(waiter.run(original, seen, expected)[2], 'spl')
        self.assertEqual(self.station.manager.console_links.finish.return_value, [])


class SegmentTests(unittest.TestCase):
    def test_waits_split_the_script_and_receipts_keep_script_step_numbers(self):
        steps, _ = parse_script('fastboot getvar version-brom\nfastboot continue\nwait-usb 1001 spl 60\n'
                                'fastboot getvar version-IC\nfastboot continue\nwait-usb 1001 uboot 60\n'
                                'fastboot getvar version-bootloader')
        events, calls = [], []
        first = {'port_path': PORT, 'vendor_id': 0x361c, 'product_id': 0x1001, 'usb_address': 5}
        spl, uboot = dict(first, usb_address=6), dict(first, port_path=MOVED, usb_address=7)

        def fastboot_sequence(argv, selector, wire, check, *, on_event):
            calls.append((selector, wire))
            for index, step in enumerate(wire, start=1):
                on_event({'event': 'sequence-step', 'step': index, 'step_kind': 'command', 'status': 'completed',
                          'command': step['command']})
            return {'steps_completed': len(wire)}

        discovery = mock.Mock(argv=('decklab-flash',))
        discovery.executor.fastboot_sequence.side_effect = fastboot_sequence
        waiter = mock.Mock()
        waiter.baseline.return_value = set()
        waiter.run.side_effect = [({'id': 'spl'}, spl, 'spl'), ({'id': 'uboot'}, uboot, 'uboot')]
        run_steps(discovery, steps, lambda step: step, {'id': 'rom'}, first, waiter, lambda: None, events.append)
        self.assertEqual([selector for selector, _ in calls], [first, spl, uboot])
        self.assertEqual([[step['command'] for step in wire] for _, wire in calls],
                         [['getvar:version-brom', 'continue'], ['getvar:version-IC', 'continue'],
                          ['getvar:version-bootloader']])
        self.assertTrue(all('wait_usb' not in step for _, wire in calls for step in wire))
        self.assertEqual([(event['step'], event['status']) for event in events],
                         [(1, 'completed'), (2, 'completed'), (3, 'running'), (3, 'completed'), (4, 'completed'),
                          (5, 'completed'), (6, 'running'), (6, 'completed'), (7, 'completed')])
        wait = events[7]
        self.assertEqual((wait['step_kind'], wait['observed_stage'], wait['usb_path']), ('wait-usb', 'uboot', '2-3.1'))
        self.assertNotIn('watched_paths', wait)
        self.assertEqual(wait['expected'], {'product_id': 0x1001, 'version_ic': 'uboot', 'stage': 'uboot',
                                            'seconds': 60, 'stages': ['uboot']})
        self.assertIsInstance(wait['step_elapsed_ms'], int)
        self.assertEqual(wait['observed_selector']['port_path'], MOVED)

    def test_a_failed_wait_records_the_observed_stage_and_stops(self):
        steps, _ = parse_script('fastboot continue\nwait-usb 1001 uboot 30\nfastboot getvar version-bootloader')
        first = {'port_path': PORT, 'vendor_id': 0x361c, 'product_id': 0x1001, 'usb_address': 5}
        discovery = mock.Mock(argv=('decklab-flash',))
        discovery.executor.fastboot_sequence.return_value = {'steps_completed': 1}
        error = TaskError('USB re-enumerated in the bootrom stage, not uboot', 409)
        error.observed = dict(first, port_path=MOVED, usb_address=9), 'bootrom'
        waiter = mock.Mock()
        waiter.baseline.return_value = set()
        waiter.run.side_effect = error
        events = []
        with self.assertRaises(TaskError):
            run_steps(discovery, steps, lambda step: step, {'id': 'rom'}, first, waiter, lambda: None, events.append)
        self.assertEqual(discovery.executor.fastboot_sequence.call_count, 1)
        failed = events[-1]
        self.assertEqual((failed['step'], failed['status'], failed['observed_stage'], failed['usb_path']),
                         (2, 'failed', 'bootrom', '2-3.1'))
        self.assertIn('bootrom stage', failed['error'])


if __name__ == '__main__':
    unittest.main()
