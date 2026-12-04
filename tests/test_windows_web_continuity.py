import base64
from copy import deepcopy
import unittest

from tools.windows_web_continuity import PHASES, collect, verify


BOARD = {'key': 'fixture-board', 'serial': 'QA-BOARD-1', 'connection_id': 'connection-1',
         'dev': 'COM9', 'capture_started': 12}
TASK = 'a' * 24
MARKER = 'decklab-web-fixture'
BOOT = '00000000-0000-0000-0000-000000000001'
BASE = {'station_version': '1.19.119', 'edition': 'internal',
        'collector_build_id': '1' * 64, 'agent_build_id': '1' * 64}
DIGEST = '2' * 64


class Station:
    def __init__(self, index):
        self.index = index
        self.web_pid = (101, 102, 103, 103)[index]
        self.component = {'version': '1.19.120', 'sha256': DIGEST} if index == 1 else None
        self.board = dict(BOARD, alive=True)
        self.file = 'serial-20260101.log'
        self.serial = b'previous\r\n'
        self.archive = b'2026-01-01 00:00:00  previous\r\n'
        for seq in range(index + 1):
            line = f'{MARKER} {seq + 1} {BOOT}\r\n'.encode('ascii')
            self.serial += line
            self.archive += b'2026-01-01 00:00:00  ' + line

    def record(self):
        return {'run_id': 'run-one', 'state': 'running', 'web_pid': self.web_pid,
                'backend_pid': 120, 'agent_pid': 130, 'supervisor_pid': 140,
                'web_compatibility': BASE, 'web_component': self.component}

    def read(self, route, **args):
        if route == '/healthz':
            return {'ok': True, 'role': 'control', 'pid': self.web_pid,
                    'web_runtime_supported': True, 'web_assets': self.component}
        if route == '/api/health':
            return {'ok': True, 'role': 'collector', 'pid': 120,
                    'registry_owner': 'go', 'logging_ok': True, 'started': 10}
        if route == '/api/devices':
            return {'devices': [self.board]}
        assert args.get('serial') == BOARD['serial'] and args.get('connection_id') == BOARD['connection_id']
        if route == '/api/task':
            assert args['id'] == TASK
            phase = ('completed', 'observed') if self.index == 3 else ('running', 'issued')
            receipt = {'serial_window': {'connection_id': BOARD['connection_id'], 'start_off': len(b'previous\r\n')},
                       'reservation_id': 'lease-one', 'started_at': 20}
            if self.index == 3:
                receipt['exit_code'] = 0
            return {'task': {'id': TASK, 'request_id': 'original-request', 'kind': 'serial-command',
                             'targets': [BOARD], 'state': phase[0], 'outcome': phase[1],
                             'result': {'serial_receipt': receipt, 'cleanup_confirmed': self.index == 3}}}
        if route == '/api/input-owner':
            return {'input_owner': None if self.index == 3 else {'state': 'active', 'id': 'lease-one', 'generation': 80}}
        if route == '/api/logs':
            return {'current_serial_log': self.file}
        if route == '/api/log':
            assert args['file'] == self.file
            cursor = max(0, args['off'])
            return {'file': self.file, 'start_off': cursor, 'off': len(self.archive),
                    'data_b64': base64.b64encode(self.archive[cursor:]).decode('ascii'), 'more': False}
        if route == '/api/serial':
            return {'off': len(self.serial), 'alive': True, 'key': BOARD['key'], 'dev': BOARD['dev'],
                    'data_b64': base64.b64encode(self.serial[args['off']:]).decode('ascii'), 'more': False}
        raise AssertionError(route)


def sample(station, previous):
    return collect(station.read, station.record, phase=PHASES[station.index], serial=BOARD['serial'],
                   port=BOARD['dev'], task_id=TASK, marker=MARKER, previous=previous)


class WindowsWebContinuityTests(unittest.TestCase):
    def samples(self):
        values = []
        for index in range(4):
            values.append(sample(Station(index), values[-1] if values else None))
        return values

    def test_collects_three_live_web_generations_and_the_original_completion(self):
        samples = self.samples()
        self.assertEqual(verify(samples, '1.19.120', DIGEST)['web_pids'], [101, 102, 103])
        self.assertEqual(verify(samples, '1.19.120', DIGEST)['witness_count'], 3)
        self.assertNotIn('previous', str(samples))

    def test_rejects_missed_data_and_reused_task_or_process_ids(self):
        faults = [('station', 'collector_started', 11, 'collector'),
                  ('board', 'connection_id', 'generation-2', 'board'),
                  ('task', 'reservation_id', 'new-operation', 'task'),
                  ('task', 'state', 'completed', 'task or board lease'),
                  ('archive', 'prefix_sha256', 'f' * 64, 'prefix'),
                  ('live', 'from', 1, 'cursor'),
                  ('archive', 'marks', [], 'witness')]
        original = self.samples()
        for section, key, wrong, message in faults:
            with self.subTest(section=section, key=key):
                changed = deepcopy(original)
                changed[1][section][key] = wrong
                with self.assertRaisesRegex(ValueError, message):
                    verify(changed, '1.19.120', DIGEST)
        with self.assertRaisesRegex(ValueError, 'Approved Web ZIP'):
            verify(original, '1.19.120', 'f' * 64)
        changed = deepcopy(original)
        for source in ('live', 'archive'):
            changed[2][source]['marks'][0][0] += 1
        with self.assertRaisesRegex(ValueError, 'Witness sequence'):
            verify(changed, '1.19.120', DIGEST)

    def test_rejects_wrong_com_and_installation_change_while_reading(self):
        station = Station(0)
        station.board['dev'] = 'COM7'
        with self.assertRaisesRegex(ValueError, 'specified COM'):
            sample(station, None)
        station = Station(0)
        snapshots = iter([station.record(), dict(station.record(), web_pid=501)])
        with self.assertRaisesRegex(ValueError, 'changed while reading'):
            collect(station.read, lambda: next(snapshots), phase='before', serial=BOARD['serial'],
                    port=BOARD['dev'], task_id=TASK, marker=MARKER, previous=None)

    def test_rejects_an_active_lease_unrelated_to_the_task_receipt(self):
        station = Station(0)

        def read(route, **args):
            if route == '/api/input-owner':
                return {'input_owner': {'state': 'active', 'id': 'unrelated', 'generation': 81}}
            return station.read(route, **args)

        with self.assertRaisesRegex(ValueError, 'task board lease'):
            collect(read, station.record, phase='before', serial=BOARD['serial'], port=BOARD['dev'],
                    task_id=TASK, marker=MARKER, previous=None)
