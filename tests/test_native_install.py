from hashlib import sha256
import io
import json
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch
import zipfile

from tools import check_native_install as gate
from tools.installed_mcp_check import check_pending_ports


class WindowsFixtureTests(unittest.TestCase):
    def test_only_matching_unassigned_builtin_ports_are_allowed(self):
        row = {'dev': 'COM1', 'connection_id': 'first', 'state': 'pending', 'serial': ''}
        ports = {'COM1'}
        check_pending_ports([], [], set())
        check_pending_ports([row], [row.copy()], ports)
        for other in ([], [row, row], [dict(row, connection_id='second')], None):
            with self.subTest(other=other), self.assertRaises(AssertionError):
                check_pending_ports([row], other, ports)
        for change in (dict(dev='COM2'), dict(state='online'), dict(serial='BOARD-1'),
                       dict(reported_serial='BOARD-1'), dict(connection_id='')):
            devices = [dict(row, **change)]
            with self.subTest(change=change), self.assertRaises(AssertionError):
                check_pending_ports(devices, devices, ports)


class NativeInstallTests(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name)
        (self.root / 'decklab.exe').write_bytes(b'MZ\0native')
        (self.root / 'NOTICE.md').write_text('Produced by python3 on the build host.', encoding='utf-8')

    def test_runtime_launchers_and_renamed_payloads(self):
        self.assertEqual(gate.inventory(self.root), {'schema': 1, 'files': 2, 'findings': {}})
        for path, data in (
            ('core', b'#!/usr/bin/env -S python3 -I\n'),
            ('start.ps1', '& python.exe entry'.encode('utf-16')),
            ('unit.service', b'ExecStart=/usr/bin/python3.11 -m app'),
            ('legacy.dll', b'MZ\0Python312.DLL\0'), ('core.so', b'\x7fELF\0libpython3.11.so.1.0\0'),
            ('engine', b'\x7fELF\0Py_Initialize\0'), ('app.exe', b'MZ\0MEI\014\013\012\013\016'),
            ('libpython3.11.so.1.0', b''), ('python3.dll', b''), ('ext.pyd', b''),
            ('code.pyc', b''), ('tools.whl', b''), ('boot.py', b''), ('python312.zip', b''),
        ):
            with self.subTest(path=path):
                file = self.root / path
                file.write_bytes(data)
                self.assertTrue(gate.inventory(self.root)['findings'])
                file.unlink()

    def test_dynamic_symbols_have_the_same_boundaries_with_or_without_a_folded_copy(self):
        for limit in (0, 12, 22, 1024):
            for symbol in (b'LibPython3.13t.So.1.0', b'PYTHON312D.DLL', b'Py_Initialize',
                           b'py_INITIALIZEex', b'Py_InitializeFromConfig', b'pYrUn_sImPlEsTrInGfLaGs'):
                with self.subTest(limit=limit, symbol=symbol), patch.object(gate, 'FOLD_LIMIT', limit):
                    data = b'\xff\x00prefix' + symbol
                    self.assertTrue(gate._has_python_symbols(data + b'\0tail'))
                    self.assertFalse(gate._has_python_symbols(data))
                    self.assertFalse(gate._has_python_symbols(data + b'.other\0'))
            with patch.object(gate, 'FOLD_LIMIT', limit):
                self.assertFalse(gate._has_python_symbols(b'python.dll\0python3.so\0PyRun_SimpleString\0'))

    def test_long_imports_and_adjacent_strings_across_every_block_boundary(self):
        for symbol in (b'PYTHON314T.DLL', b'Py_InitializeEx', b'libPython3.11.so.' + b'1.' * 80):
            for offset in range(32):
                prefix = b'MZ\0' * 25 + b'\0' * offset
                with self.subTest(offset=offset, symbol=symbol), patch.object(gate, 'FOLD_LIMIT', 32):
                    self.assertTrue(gate._has_python_symbols(prefix + symbol + b'\0unrelated\0'))
                    self.assertFalse(gate._has_python_symbols(prefix + symbol + b'.other\0'))
                    self.assertFalse(gate._has_python_symbols(prefix + symbol[:5] + b'\0' + symbol[5:] + b'\0'))
                    self.assertFalse(gate._has_python_symbols(prefix + symbol))

    def test_metadata_and_symlink(self):
        metadata = self.root / 'metadata'
        metadata.mkdir()
        (metadata / 'control').write_bytes(
            b'Pre-Depends: python3-minimal\nDepends: libc6,\n python3-cryptography\nDescription: python example')
        self.assertEqual(gate.inventory(self.root, control=metadata)['findings'], {'package_dependency': 2})
        try:
            (self.root / 'interpreter').symlink_to('/usr/bin/python3')
        except OSError:
            self.skipTest('Symbolic links unavailable')
        self.assertEqual(gate.inventory(self.root)['findings'], {'runtime_link': 1})

    def test_nested_archive(self):
        inner = io.BytesIO()
        with zipfile.ZipFile(inner, 'w') as archive:
            archive.writestr('private/main.pyc', b'')
        with zipfile.ZipFile(self.root / 'payload.bin', 'w') as archive:
            archive.writestr('inner.zip', inner.getvalue())
        self.assertEqual(gate.inventory(self.root)['findings'], {'python_module': 1})

    def test_first_release_checks_the_actual_predecessor_and_the_upgrade_inventory(self):
        clean = gate.inventory(self.root)
        report = {'version': '1.19.186', 'bundle_files': clean['files'], 'sha256': 'b' * 64}
        upgrade = dict(version=report['version'], https_same_port_before_and_after=True,
                       saved_tls_configuration_retained=True, verified_direct_and_proxy=True,
                       https_restart_with_launch_bind=True, previous_version='1.19.185',
                       previous_setup_sha256='a' * 64, python_inventory=clean)
        with self.assertRaises(ValueError):
            gate.upgraded_windows(report, migrating=True)
        for patch in ({'version': '1.19.185'}, {'previous_version': '1.19.186'},
                      {'previous_setup_sha256': report['sha256']}, {'previous_setup_sha256': None},
                      {'https_restart_with_launch_bind': False}, {'python_inventory': None},
                      {'python_inventory': dict(clean, findings={'runtime': 1})},
                      {'python_inventory': dict(clean, files=clean['files'] - 1)}):
            with self.subTest(patch=patch), self.assertRaises(ValueError):
                gate.upgraded_windows(dict(report, running_upgrade=dict(upgrade, **patch)), migrating=True)
        self.assertEqual(gate.upgraded_windows(dict(report, running_upgrade=upgrade), migrating=True), clean)

    def test_requires_both_matching_inspections(self):
        clean = gate.inventory(self.root)
        args = (self.root, {'windows': {'sha256': 'a' * 64},
                           'linux': {'name': 'station.deb', 'sha256': sha256(b'deb').hexdigest()}},
                '1.2.3', 'community', 'receipt.json')
        (self.root / 'station.deb').write_bytes(b'deb')
        record = {'version': '1.2.3', 'edition': 'community', 'sha256': 'a' * 64, 'bundle_files': 2,
                  'python_inventory': clean}
        receipt = self.root / 'receipt.json'
        with patch.object(gate, 'deb_inventory', return_value=clean) as scan:
            for changes in ({'edition': 'internal'}, {'sha256': 'b'*64}, {'python_inventory': None},
                            {'bundle_files': 3}, {'python_inventory': dict(clean, findings={'launcher': 1})}):
                with self.subTest(changes=changes), self.assertRaises(ValueError):
                    receipt.write_text(json.dumps(dict(record, **changes)))
                    gate.check_release(*args)
            scan.assert_not_called()
            for version in ('1.19.186', '1.19.187'):
                with self.subTest(version=version), self.assertRaisesRegex(ValueError, 'running upgrade'):
                    receipt.write_text(json.dumps(dict(record, version=version)))
                    gate.check_release(args[0], args[1], version, *args[3:])
            scan.assert_not_called()
            receipt.write_text(json.dumps(record))
            self.assertEqual(gate.check_release(*args), {'windows': clean, 'linux': clean})
            scan.return_value = dict(clean, findings={'package_dependency': 1})
            with self.assertRaises(ValueError):
                gate.check_release(*args)
            (self.root / 'station.deb').write_bytes(b'different')
            with self.assertRaisesRegex(ValueError, 'changed'):
                gate.check_release(*args)
