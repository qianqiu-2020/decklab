"""Retention and diagnostic redaction use temporary archives and fake sessions."""
from datetime import datetime
import json
import os
from pathlib import Path
import tempfile
import shutil
import threading
import types
import unittest
from unittest import mock

from decklab_core.device import Device
from decklab_core.maintenance import MaintenancePolicy, LogMaintenance, disk_status, diagnostic_summary, usb_serial_warnings
from decklab_core.storage import Store


class MaintenanceTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.root = Path(self.tmp.name)
        self.now = datetime(2026, 10, 12, 12).timestamp()
        self.device = Device('secret-usb', '/secret/tty')
        self.manager = types.SimpleNamespace(lock=threading.RLock(), all_devices=lambda: [self.device])
        self.manager.maintenance = LogMaintenance(MaintenancePolicy(retention_days=7))

    def old(self, name, days=30):
        path = self.root / name
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text('private board output\n')
        os.utime(path, (self.now - days * 86400, self.now - days * 86400))
        return path

    @unittest.skipIf(os.name == 'nt', 'Linux sysfs and udev filenames contain colons')
    def test_usb_serial_warnings_follow_driver_and_per_device_udev_match(self):
        usb, udev = self.root / 'usb', self.root / 'udev'
        usb.mkdir()
        udev.mkdir()
        (udev / 'c189:7').write_text('E:BRLTTY_BRAILLE_DRIVER=bm\n')
        for port, dev, product, driver in [('2-1', '189:7', '1a86/7523/1', ''),
                                           ('2-2', '189:8', '403/6001/1', 'DRIVER=usbfs'),
                                           ('2-3', '189:9', '123/456/1', '')]:
            (usb / port).mkdir()
            (usb / port / 'dev').write_text(dev)
            interface = usb / (port + ':1.0')
            interface.mkdir()
            (interface / 'uevent').write_text('PRODUCT=' + product + '\n' + driver)
        with mock.patch('decklab_core.maintenance.sys.platform', 'linux'):
            self.assertEqual(usb_serial_warnings(usb, udev), [
                {'port': '2-1', 'chip': 'CH340', 'brltty_rule': True},
                {'port': '2-2', 'chip': 'FTDI FT232', 'brltty_rule': False}])
            with (usb / '2-1:1.0' / 'uevent').open('a') as event:
                event.write('DRIVER=ch341\n')
            (usb / '2-2' / 'dev').unlink()
            self.assertEqual(usb_serial_warnings(usb, udev), [])

    def test_windows_skips_linux_usb_serial_diagnostics(self):
        usb = mock.Mock(spec=Path)
        with mock.patch('decklab_core.maintenance.sys.platform', 'win32'):
            self.assertEqual(usb_serial_warnings(usb, self.root), [])
        usb.glob.assert_not_called()

    def test_disabled_policy_never_enumerates_or_deletes(self):
        maintenance = LogMaintenance(MaintenancePolicy())
        with mock.patch('decklab_core.maintenance.os.walk', side_effect=AssertionError('disabled retention')):
            self.assertEqual(maintenance.prune(self.manager, self.root)['removed'], 0)
            maintenance.run_due(self.manager, self.root)

    def test_old_daily_logs_removed_but_recent_unknown_and_current_files_kept(self):
        old = self.old('SN1/serial-20260901.log')
        ssh = self.old('_provisional/soc/SN2/ssh-sid-20260901.log')
        current = self.old('SN1/serial-20261012.log')
        recently_modified = self.old('SN1/serial-20260902.log', days=1)
        unknown = self.old('SN1/notes.log')
        invalid = self.old('SN1/serial-20269999.log')
        result = self.manager.maintenance.prune(self.manager, self.root, now=self.now)
        self.assertEqual(result['removed'], 2)
        self.assertFalse(old.exists())
        self.assertFalse(ssh.exists())
        for path in (current, recently_modified, unknown, invalid):
            self.assertTrue(path.exists(), path)

    def test_active_serial_and_ssh_handles_are_kept_even_with_old_dates(self):
        serial = self.old('SN1/serial-20260901.log')
        ssh = self.old('SN1/ssh-sid-20260901.log')
        self.device.logpath, self.device.logf = str(serial), serial.open('a')
        session = types.SimpleNamespace(sid='sid', _log_lock=threading.RLock(),
                                        logpath=str(ssh), logf=ssh.open('a'))
        self.device.ssh_sessions['sid'] = session
        try:
            result = self.manager.maintenance.prune(self.manager, self.root, now=self.now)
            self.assertEqual(result['removed'], 0)
            self.device.logf.write('still writable\n')
            session.logf.write('still writable\n')
        finally:
            self.device.logf.close()
            session.logf.close()
        self.assertTrue(serial.exists())
        self.assertTrue(ssh.exists())

    def test_archive_fragments_keep_their_type_for_previews_and_retention(self):
        from decklab_core.archive import finish_staged, stage_logs
        from decklab_core.serial_log import SerialLog
        source, target = self.root / 'pending', self.root / 'confirmed'
        source.mkdir()
        for i in range(3):
            for kind in ('serial', 'ssh', 'adb'):
                name = kind + '-test-20260901.log'
                (source / name).write_text(f'2026-09-01 12:00:0{i}  {kind} line {i}\n')
            staged = stage_logs(str(source), str(target))
            finish_staged(staged, [])
            for _, path in staged:
                os.utime(path, (self.now - 30 * 86400 + i,) * 2)
        self.assertEqual([p['text'] for p in SerialLog._archive_tail(target)],
                         ['serial line 0', 'serial line 1', 'serial line 2'])
        self.assertEqual(self.manager.maintenance.prune(self.manager, self.root, now=self.now)['removed'], 9)

    def test_retention_can_skip_a_marked_file_and_every_day_of_a_marked_boot(self):
        from decklab_core.devices import Manager

        store = Store(self.root / 'registry.sqlite3')
        self.addCleanup(store.close)
        store.bind({'serial': 'SN1', 'serial_source': 'verified-manual'}, '/test', '/test', label='board-test')
        manager = Manager(store)
        device = manager.all_devices()[0]
        standalone = self.old('SN1/serial-20260901.log')
        boot_start = self.old('SN1/serial-20260902.log')
        boot_next = self.old('SN1/serial-20260903.log')
        unmarked = self.old('SN1/serial-20260904.log')
        for path, text in (
                (boot_start, '2026-09-02 20:00:00  U-Boot 2026.01\n'),
                (boot_next, '2026-09-03 01:00:00  continuing boot\n'),
                (unmarked, '2026-09-04 08:00:00  U-Boot 2026.01\n')):
            path.write_text(text)
            os.utime(path, (self.now - 30 * 86400,) * 2)
        with mock.patch('decklab_core.device.LOG_ROOT', str(self.root)):
            boot = device.boot_epochs()[-1]
            self.assertEqual([part['file'] for part in boot['parts']], [boot_start.name, boot_next.name])
            store.set_log_alias(device.serial, 'file', standalone.name, 'Keep this file')
            store.set_log_alias(device.serial, 'boot', boot['id'], 'Keep this boot')

            from decklab_core.tasks import RegistryUnavailable

            maintenance = LogMaintenance(MaintenancePolicy(retention_days=7, keep_marked=True))
            with mock.patch.object(manager, 'store', None):
                with mock.patch.object(manager.board_registry, 'log_aliases', side_effect=RegistryUnavailable):
                    unavailable = maintenance.prune(manager, self.root, now=self.now)
                self.assertEqual(unavailable, {'removed': 0, 'bytes': 0, 'errors': 4})
                self.assertEqual(maintenance.prune(manager, self.root, now=self.now)['removed'], 1)
            self.assertTrue(standalone.exists() and boot_start.exists() and boot_next.exists())
            self.assertFalse(unmarked.exists())
            self.assertTrue(maintenance.snapshot()['keep_marked'])

            maintenance = LogMaintenance(MaintenancePolicy(retention_days=7, keep_marked=False))
            self.assertEqual(maintenance.prune(manager, self.root, now=self.now)['removed'], 3)
            self.assertFalse(standalone.exists() or boot_start.exists() or boot_next.exists())

    def test_links_and_outside_archives_are_never_followed(self):
        outside = Path(self.tmp.name).parent / (self.root.name + '-outside')
        outside.mkdir()
        self.addCleanup(lambda: shutil.rmtree(outside))
        target = outside / 'serial-20260901.log'
        target.write_text('outside')
        os.utime(target, (0, 0))
        (self.root / 'directory-link').symlink_to(outside, target_is_directory=True)
        (self.root / 'serial-20260901.log').symlink_to(target)
        self.assertEqual(self.manager.maintenance.prune(self.manager, self.root, now=self.now)['removed'], 0)
        self.assertEqual(target.read_text(), 'outside')

    def test_deletion_failure_is_reported_and_does_not_remove_history(self):
        path = self.old('serial-20260901.log')
        with mock.patch('decklab_core.maintenance.os.unlink', side_effect=PermissionError('denied')):
            result = self.manager.maintenance.prune(self.manager, self.root, now=self.now)
        self.assertEqual(result['errors'], 1)
        self.assertTrue(path.exists())
        self.assertEqual(self.manager.maintenance.snapshot()['errors'], 1)

    def test_cross_day_running_boot_keeps_its_old_parts(self):
        start = self.old('serial-20260901.log')
        old_boot = self.old('serial-20260801.log')
        self.device.present, self.device.fd = True, 98765
        with mock.patch.object(self.device, 'stable_dir', return_value=str(self.root)), \
                mock.patch.object(self.device, 'boot_epochs', return_value=[{'parts': [{'file': start.name}]}]):
            result = self.manager.maintenance.prune(self.manager, self.root, now=self.now)
        self.assertEqual(result['removed'], 1)
        self.assertTrue(start.exists())
        self.assertFalse(old_boot.exists())

    def test_replacement_during_scan_is_not_deleted(self):
        path = self.old('serial-20260901.log')
        original = os.lstat(path)
        replacement = types.SimpleNamespace(st_mode=original.st_mode, st_dev=original.st_dev,
                                           st_ino=original.st_ino + 1, st_mtime=original.st_mtime)
        with mock.patch('decklab_core.maintenance.os.lstat', side_effect=[original, replacement]):
            result = self.manager.maintenance.prune(self.manager, self.root, now=self.now)
        self.assertEqual(result['removed'], 0)
        self.assertTrue(path.exists())

    def test_unknown_active_archive_location_prevents_cleanup(self):
        path = self.old('serial-20260901.log')
        self.device.present, self.device.fd = True, 98765
        with mock.patch.object(self.device, 'stable_dir', side_effect=PermissionError('private path')):
            result = self.manager.maintenance.prune(self.manager, self.root, now=self.now)
        self.assertEqual(result, {'removed': 0, 'bytes': 0, 'errors': 1})
        self.assertTrue(path.exists())
        self.assertEqual(self.manager.maintenance.snapshot()['last_run'], self.now)

    def test_disk_thresholds_and_unavailable_disk_are_structured(self):
        policy = MaintenancePolicy(min_free_mb=1, min_free_percent=5)
        with mock.patch('decklab_core.maintenance.shutil.disk_usage', return_value=types.SimpleNamespace(total=100000000, free=3000000)):
            self.assertEqual(disk_status(self.root, policy)['reason'], 'low-space')
        with mock.patch('decklab_core.maintenance.shutil.disk_usage', side_effect=OSError('secret path')):
            result = disk_status(self.root, policy)
        self.assertFalse(result['available'])
        self.assertNotIn('secret', json.dumps(result))

    def test_diagnostic_export_uses_allowlist_not_raw_records_or_errors(self):
        self.device.hostname = 'secret-host'
        self.device.probe_info = {'password': 'secret-password', 'ips': ['secret-ip'],
                                  'model': 'secret-model', 'identity_status': 'confirmed'}
        self.device.log_error = 'secret-token /private/data'
        self.device.ssh_sessions['sid'] = types.SimpleNamespace(log_error='secret-ssh-password')
        management = [('secret-slot', 'bmc', {'reachable': False, 'error': 'secret-token /private/data'})]
        with mock.patch.object(self.manager, 'management_diagnostics', create=True, return_value=management):
            result = diagnostic_summary(self.manager, str(self.root), self.now)
        encoded = json.dumps(result)
        for secret in ('secret', '/private/data', 'private board output', '/secret/tty'):
            self.assertNotIn(secret, encoded)
        self.assertFalse(result['boards'][0]['serial_logging_ok'])
        self.assertEqual(result['boards'][0]['ssh_log_errors'], 1)
        self.assertEqual(len(result['boards'][0]['id']), 16)
        self.assertEqual(result['management'][0]['state'], 'read-failed')

    def test_policy_rejects_invalid_values_before_running(self):
        for value in ('-1', 'nan', '1.5', '36501', ''):
            with mock.patch.dict(os.environ, {'DECKLAB_LOG_RETENTION_DAYS': value}):
                with self.assertRaises(ValueError):
                    MaintenancePolicy.from_env()
        self.assertTrue(MaintenancePolicy.from_env({}).keep_marked)
        self.assertFalse(MaintenancePolicy.from_env({'DECKLAB_LOG_RETENTION_KEEP_MARKED': '0'}).keep_marked)
        with self.assertRaises(ValueError):
            MaintenancePolicy.from_env({'DECKLAB_LOG_RETENTION_KEEP_MARKED': '2'})


if __name__ == '__main__':
    unittest.main()
