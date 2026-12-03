import unittest
from unittest.mock import Mock

from tools.benchmark_windows_uart import OpenFile, evidence


COM_PATH = r'\Device\Serial0'
DEVICE = r'USB\VID_1234&PID_5678\EXAMPLE'
READER = OpenFile(51, 44, 800)


class WindowsReaderTests(unittest.TestCase):
    def setUp(self):
        self.api = Mock()
        self.api.port_path.return_value = COM_PATH
        self.api.boot_id.return_value = '72647194'
        self.api.descendants.return_value = {50, 51}
        self.api.process_start.side_effect = lambda pid: {50: 1000, 51: 1010}[pid]
        self.api.file_handles.return_value = [OpenFile(40, 64, 700), OpenFile(51, 92, 701), READER]
        self.api.describe.side_effect = lambda file: COM_PATH if file == READER else ''

    def capture(self, instance=DEVICE):
        return evidence(self.api, 'com7', instance, 50, 'generation-17', 'a' * 64)

    def test_finds_the_reader_and_rechecks_the_same_attachment(self):
        result = self.capture()
        self.assertEqual(result['source'], 'windows-com-handle')
        self.assertEqual((result['pid'], result['process_start_id'], result['collector_pid']), (51, '1010', 50))
        self.assertEqual(result['com_port'], 'COM7')
        self.assertEqual(result['pnp_instance_id'], DEVICE)
        self.assertEqual(result['connection_id'], 'generation-17')
        self.assertEqual(self.api.file_handles.call_count, 2)
        self.assertEqual(self.api.port_path.call_count, 2)
        self.assertEqual(self.api.describe.call_count, 2)

    def test_refuses_a_second_readable_handle_to_the_same_kernel_file(self):
        for pid in (51, 52):
            with self.subTest(pid=pid):
                self.api.file_handles.return_value = [READER, OpenFile(pid, 45, READER.object_id)]
                with self.assertRaisesRegex(ValueError, 'duplicate or inherited'):
                    self.capture()

    def test_refuses_a_recycled_handle_or_remapped_port(self):
        self.api.file_handles.side_effect = [[READER], [OpenFile(READER.pid, READER.handle, 801)]]
        with self.assertRaisesRegex(ValueError, 'changed'):
            self.capture()
        self.api.file_handles.side_effect = None
        self.api.port_path.side_effect = [COM_PATH, r'\Device\Serial2']
        with self.assertRaisesRegex(ValueError, 'changed'):
            self.capture()

    def test_refuses_a_recycled_pid(self):
        self.api.process_start.side_effect = [1000, 1010, 1000, 1500]
        with self.assertRaisesRegex(ValueError, 'changed'):
            self.capture()

    def test_refuses_invalid_or_nonhardware_instance_syntax_before_opening_a_process(self):
        for name in ('ROOT\\PORTS\\0000', 'USB\\..\\Device Parameters', '\\Device\\Serial0', ''):
            with self.subTest(name=name), self.assertRaisesRegex(ValueError, 'specific COM device'):
                self.capture(name)
        self.api.process_start.assert_not_called()
