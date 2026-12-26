"""Complete install inputs are offline, architecture checked and hash pinned."""
import json
from pathlib import Path
import struct
import tempfile
import unittest
from unittest.mock import patch
from tools.install_components import (INTERNAL_FLASH_CAPABILITIES, digest, executor_metadata, load,
                                      tree_inventory, verify_internal_flash_executor)


class ComponentTests(unittest.TestCase):
    def test_k1_gpt_probe_and_maintenance_loader_pin_ship_together(self):
        components = Path(__file__).resolve().parents[1] / 'packaging/flash-components'
        kit = components / 'common/flash-loaders'
        k1 = json.loads((kit / 'manifest.json').read_bytes())['families']['k1']
        receipt = json.loads((kit / 'k1/BUILD-INFO.txt').read_bytes())
        self.assertEqual(receipt['components']['uboot']['sha256'], k1['uboot']['sha256'])
        self.assertEqual(digest(kit / 'k1' / receipt['uboot_patch']), receipt['uboot_patch_sha256'])
        self.assertEqual(digest(kit / 'k1' / receipt['identity_patch']), receipt['identity_patch_sha256'])
        version = ('U-Boot 2022.10spacemit' + receipt['uboot_scmversion']).encode('ascii')
        query = b'decklab-eeprom-serial'
        ordinary = (kit / k1['uboot']['file']).read_bytes()
        self.assertIn(version + b'\0', ordinary)
        self.assertIn(query + b'\0', ordinary)
        disk_version = b'U-Boot 2022.10-disk-decklab-k1-nor'
        maintenance = (kit / k1['nor']['uboot']['file']).read_bytes()
        self.assertIn(disk_version + b'\0', maintenance)
        self.assertIn(b'invalid Fastboot buffer range\0', maintenance)
        self.assertIn(b'mmc%d blocks: %llu x %lu\n\0', maintenance)
        self.assertNotIn(disk_version, ordinary)
        self.assertIn(b'deckmedia\0', maintenance)
        self.assertNotIn(b'deckmedia\0', ordinary)
        for desc in [kit / 'BUILD-INFO.txt', kit / 'k1-nor/BUILD-INFO.txt']:
            self.assertIn(digest(kit / 'patches/deckmedia.c'), desc.read_text())
        probe = b'__decklab_raw_disk_partition_table_probe__'
        for loader in (k1['uboot'], k1['nor']['uboot']):
            image = kit / loader['file']
            self.assertEqual(digest(image), loader['sha256'])
            self.assertTrue(probe + b'\0' in image.read_bytes(), loader['file'])
        # A mismatched executor would refuse to prepare the maintenance FIT.
        for platform in ('linux-amd64', 'windows-amd64'):
            with self.subTest(platform=platform):
                host = components / platform
                executor = json.loads((host / 'manifest.json').read_bytes())['executor']
                binary = host / executor['path']
                self.assertEqual(executor_metadata(binary, platform)['sha256'], executor['sha256'])
                data = binary.read_bytes()
                self.assertTrue(version in data and query in data)
                self.assertTrue(disk_version in data and b'k1_disk_write' in data)
                for feature in (b'eeprom_identity_read', b'removable_media', b'media-inventory',
                                b'media-plan', b'media-execute', b'deckmedia scan'):
                    self.assertTrue(feature in data, feature)
                self.assertTrue(probe in data)
                self.assertTrue(k1['nor']['uboot']['sha256'].encode('ascii') in data)

    def test_both_hosts_pin_the_same_published_ram_loaders(self):
        from tools.package_flash_loaders import publish

        components = Path(__file__).resolve().parents[1] / 'packaging/flash-components'
        with tempfile.TemporaryDirectory() as directory:
            destination = Path(directory) / 'flash-loaders'
            publish(components / 'common/flash-loaders', destination)
            inventory = tree_inventory(destination)
            for platform in ('linux-amd64', 'windows-amd64'):
                with self.subTest(platform=platform):
                    manifest = json.loads((components / platform / 'manifest.json').read_bytes())
                    self.assertEqual(manifest['loaders']['files'], inventory)

    def bundle(self, directory):
        root = Path(directory)
        executor = root/'decklab-flash'
        executor.write_bytes(b'\x7fELF\x02\x01'+bytes(12)+struct.pack('<H',62))
        value = {'version':1,'platform':'linux-amd64','executor':{'path':executor.name,'sha256':digest(executor)}}
        for name in ('loaders','notices'):
            folder=root/name;folder.mkdir();(folder/'file').write_text('fixture')
            value[name]={'path':name,'files':tree_inventory(folder)}
        manifest=root/'manifest.json';manifest.write_text(json.dumps(value))
        return manifest

    def test_inventory_pins_every_file_and_executor_architecture(self):
        with tempfile.TemporaryDirectory() as directory:
            manifest=self.bundle(directory)
            self.assertEqual(set(load(manifest,'linux-amd64')), {'executor','loaders','notices'})
            with self.assertRaisesRegex(ValueError,'architecture'): executor_metadata(Path(directory)/'decklab-flash','linux-arm64')
            (Path(directory)/'notices/extra').write_text('unreviewed')
            with self.assertRaisesRegex(ValueError,'inventory changed'): load(manifest,'linux-amd64')

    def test_checksum_escape_and_symlink_rejected(self):
        with tempfile.TemporaryDirectory() as directory:
            manifest=self.bundle(directory)
            binary=Path(directory)/'decklab-flash';binary.write_bytes(binary.read_bytes()+b'tampered')
            with self.assertRaisesRegex(ValueError,'checksum'):load(manifest,'linux-amd64')
            value=json.loads(manifest.read_text());value['executor']['path']='../outside';manifest.write_text(json.dumps(value))
            with self.assertRaisesRegex(ValueError,'relative'):load(manifest,'linux-amd64')
            try: (Path(directory)/'notices/link').symlink_to(binary)
            except OSError: return  # Windows without CreateSymbolicLink privilege
            with self.assertRaisesRegex(ValueError,'symbolic'):tree_inventory(Path(directory)/'notices')

    def test_internal_release_requires_the_native_executor_capabilities(self):
        with tempfile.TemporaryDirectory() as directory, patch('tools.install_components.subprocess.run') as run:
            root = self.bundle(directory).parent
            executor = root / 'decklab-flash'
            run.return_value.stdout = b'{"ram_boot":true,"ram_boot_k1":true}'
            with self.assertRaisesRegex(ValueError, 'eeprom_identity, k1_disk_inventory, k1_disk_write, k1_stream_nor, k3_usb_speed, ram_boot_k3_stock, removable_media, stream_flash_v2'):
                verify_internal_flash_executor(executor, 'linux-amd64', root)
            self.assertEqual(run.call_args.args[0], [str(executor.resolve()), '--capabilities'])

            declared = dict.fromkeys(INTERNAL_FLASH_CAPABILITIES - {'stream_flash_v2'}, True)
            run.return_value.stdout = json.dumps(declared).encode()
            with self.assertRaisesRegex(ValueError, 'missing stream_flash_v2'):
                verify_internal_flash_executor(executor, 'linux-amd64', root)

            (root / 'legacy-components.json').write_text(json.dumps({'stream_v2_executors': [digest(executor)]}))
            self.assertEqual(verify_internal_flash_executor(executor, 'linux-amd64', root),
                             {'sha256': digest(executor), 'capabilities': sorted(INTERNAL_FLASH_CAPABILITIES)})
            run.return_value.stdout = json.dumps({**declared, 'stream_flash_v2': False}).encode()
            with self.assertRaisesRegex(ValueError, 'missing stream_flash_v2'):
                verify_internal_flash_executor(executor, 'linux-amd64', root)

    def test_archive_rejects_traversal_links_and_unreviewed_payloads(self):
        import io
        import zipfile
        from tools.fetch_install_components import extract
        for name, mode in (('../outside', 0o100644), ('/absolute', 0o100644), ('link', 0o120777)):
            with self.subTest(name=name), tempfile.TemporaryDirectory() as directory:
                archive=io.BytesIO()
                with zipfile.ZipFile(archive,'w') as out:
                    entry=zipfile.ZipInfo(name);entry.external_attr=mode << 16;out.writestr(entry,b'payload')
                archive.seek(0)
                with self.assertRaisesRegex(ValueError,'unsafe'):extract(archive,Path(directory)/'inputs','linux-amd64')
                self.assertFalse((Path(directory)/'inputs').exists())
        with tempfile.TemporaryDirectory() as directory:
            root=Path(directory);manifest=self.bundle(root)
            archive=io.BytesIO()
            with zipfile.ZipFile(archive,'w') as out:
                for path in root.rglob('*'):
                    if path.is_file():out.write(path,path.relative_to(root))
            archive.seek(0);extract(archive,root/'accepted','linux-amd64')
            self.assertEqual(set(load(root/'accepted/manifest.json','linux-amd64')),{'executor','loaders','notices'})
