import json
import struct
from pathlib import Path
from tempfile import TemporaryDirectory
import unittest

from tools.build_modbus_driver import (COMMON_FILES, ESPHOME, MODBUS, PLATFORMS, archive_name, executable_name,
                                       manifest, verify_archive, write_archive)


class ModbusDriverPackageTests(unittest.TestCase):
    def files(self, platform, driver=MODBUS):
        linux = platform == 'linux-amd64'
        binary = bytearray(70)
        if linux:
            binary[:6] = b'\x7fELF\x02\x01'
            binary[18:20] = (62).to_bytes(2, 'little')
        elif platform == 'darwin-arm64':
            struct.pack_into('<II4xI', binary, 0, 0xFEEDFACF, 0x0100000C, 2)
        else:
            binary[:2] = b'MZ'
            binary[60:64] = (64).to_bytes(4, 'little')
            binary[64:70] = b'PE\0\0\x64\x86'
        return {**dict.fromkeys(COMMON_FILES, b'packaged text'),
                'manifest.example.json': json.dumps(manifest(platform, driver=driver)).encode(),
                executable_name(platform, driver=driver): bytes(binary)}

    def test_archives_verify_and_rebuild_to_same_bytes(self):
        with TemporaryDirectory() as folder:
            for driver in (MODBUS, ESPHOME):
                for platform in PLATFORMS:
                    with self.subTest(driver=driver.id, platform=platform):
                        name = archive_name(platform, '1.19.117', driver=driver)
                        first, second = Path(folder) / name, Path(folder) / ('second-' + name)
                        files = self.files(platform, driver)
                        write_archive(first, platform, files, driver=driver)
                        write_archive(second, platform, files, driver=driver)
                        verify_archive(first, platform, driver=driver)
                        self.assertEqual(first.read_bytes(), second.read_bytes())

    def test_esphome_archive_rejects_a_modbus_manifest(self):
        with TemporaryDirectory() as folder:
            for platform in PLATFORMS:
                with self.subTest(platform=platform):
                    files = self.files(platform, ESPHOME)
                    path = Path(folder) / archive_name(platform, '1.19.117', driver=ESPHOME)
                    files['manifest.example.json'] = json.dumps(manifest(platform)).encode()
                    write_archive(path, platform, files, driver=ESPHOME)
                    with self.assertRaisesRegex(ValueError, 'example manifest differs'):
                        verify_archive(path, platform, driver=ESPHOME)

    def test_missing_license_changed_manifest_or_wrong_cpu_are_rejected(self):
        with TemporaryDirectory() as folder:
            for platform in PLATFORMS:
                path = Path(folder) / archive_name(platform, '1.19.117')
                other = 'windows-amd64' if platform == 'linux-amd64' else 'linux-amd64'
                files = self.files(platform)
                damaged = (
                    ({k: v for k, v in files.items() if k != 'licenses/Go-LICENSE'}, 'invalid Modbus'),
                    ({**files, 'manifest.example.json': b'{}'}, 'example manifest differs'),
                    ({**files, executable_name(platform): self.files(other)[executable_name(other)]},
                     'driver architecture mismatch'),
                )
                for contents, error in damaged:
                    with self.subTest(platform=platform, error=error):
                        write_archive(path, platform, contents)
                        with self.assertRaisesRegex(ValueError, error):
                            verify_archive(path, platform)
