"""Check loader packaging and boot targets without connecting to a board."""
import hashlib
import json
from pathlib import Path
import shutil
import subprocess
import tempfile
import unittest

from tools.build_ram_loaders import check_download_fit
from tools.package_flash_loaders import publish


class K3DownloadTests(unittest.TestCase):
    kit = Path(__file__).resolve().parents[1] / 'packaging/flash-components/common/flash-loaders'

    def test_both_speed_policies_publish_one_download_image(self):
        with tempfile.TemporaryDirectory() as directory:
            target = Path(directory)
            k3 = publish(self.kit, target)['families']['k3']
            self.assertEqual(k3['uboot'], k3['usb2_uboot'])
            self.assertNotEqual(k3['uboot']['file'], k3['ram_boot']['uboot']['file'])
            self.assertEqual(list((target / 'k3').glob('*.itb')), [target / k3['uboot']['file']])

    @unittest.skipUnless(all(shutil.which(tool) for tool in ('fdtget', 'dumpimage', 'lzop')),
                         'requires FIT and LZO tools')
    def test_k3_download_loader_includes_raw_gpt_probe(self):
        k3 = json.loads((self.kit / 'manifest.json').read_bytes())['families']['k3']
        fit = self.kit / k3['uboot']['file']
        names = subprocess.check_output(['fdtget', '-l', fit, '/images'], text=True).split()
        with tempfile.TemporaryDirectory() as directory:
            compressed = Path(directory) / 'uboot.lzo'
            subprocess.run(['dumpimage', '-T', 'flat_dt', '-p', str(names.index('uboot')),
                            '-o', compressed, fit], check=True, stdout=subprocess.DEVNULL)
            image = subprocess.check_output(['lzop', '-dc', compressed])
        self.assertTrue(b'__decklab_raw_disk_partition_table_probe__\0' in image)

    @unittest.skipUnless(shutil.which('fdtget'), 'requires device tree tools')
    def test_spl_starts_uboot_directly_only_for_downloads(self):
        k3 = json.loads((self.kit / 'manifest.json').read_text())['families']['k3']
        check_download_fit(self.kit / k3['uboot']['file'])
        linux = self.kit / k3['ram_boot']['uboot']['file']
        images = subprocess.check_output(['fdtget', '-l', linux, '/images'], text=True)
        self.assertIn('opensbi', images.split())
        with self.assertRaises(ValueError):
            check_download_fit(linux)

    @unittest.skipUnless(shutil.which('fdtget') and shutil.which('fdtput'), 'requires device tree tools')
    def test_rejects_firmware_in_a_single_board_configuration(self):
        with tempfile.TemporaryDirectory() as directory:
            image = Path(directory) / 'u-boot.itb'
            shutil.copyfile(self.kit / 'k3/u-boot.itb', image)
            configs = subprocess.check_output(['fdtget', '-l', image, '/configurations'], text=True).split()
            node = '/configurations/' + configs[-1]
            subprocess.run(['fdtput', '-t', 's', image, node, 'firmware', 'opensbi'], check=True)
            with self.assertRaises(ValueError) as caught:
                check_download_fit(image)
            self.assertIn(configs[-1], str(caught.exception))


class FlashLoaderTests(unittest.TestCase):
    def bundle(self, root):
        root.mkdir()
        family = {'protocol': 'spacemit-ram-v1'}
        for key in ('fsbl', 'uboot'):
            payload = ('RAM only ' + key).encode()
            (root / (key + '.bin')).write_bytes(payload)
            family[key] = {'file': key + '.bin', 'sha256': hashlib.sha256(payload).hexdigest()}
        (root / 'manifest.json').write_text(json.dumps({'version': 1, 'families': {'k3': family}}))
        (root / 'BUILD-INFO.txt').write_text('public offline fixture')
        (root / 'COPYING.txt').write_text('test fixture; no actual firmware')
        return root / 'manifest.json'

    def test_chip_specific_loaders_are_copied_and_checked_without_firmware_package(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            manifest = self.bundle(root / 'bundle')
            logging = 'CONFIG_LOGLEVEL=8\nCONFIG_SPL_LOGLEVEL=7\n'
            (manifest.parent / 'LOGGING.config').write_text(logging)
            (manifest.parent / 'unrelated.config').write_text('unreviewed build input')
            publish(manifest.parent, root / 'installed')
            self.assertEqual((root / 'installed/uboot.bin').read_bytes(), b'RAM only uboot')
            self.assertEqual((root / 'installed/LOGGING.config').read_text(), logging)
            self.assertFalse((root / 'installed/unrelated.config').exists())

    def test_k1_nor_loader_is_copied_and_kept_separate_from_stock_loader(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            manifest = self.bundle(root / 'bundle')
            document = json.loads(manifest.read_bytes())
            document['families']['k1'] = dict(document['families']['k3'], protocol='stock')
            nor = {'protocol': 'spacemit-k1-nor-v1'}
            for key in ('fsbl', 'uboot'):
                payload = ('K1 NOR ' + key).encode()
                name = 'nor-' + key + '.bin'
                (manifest.parent / name).write_bytes(payload)
                nor[key] = {'file': name, 'sha256': hashlib.sha256(payload).hexdigest()}
            document['families']['k1']['nor'] = nor
            manifest.write_text(json.dumps(document))
            installed = root / 'installed'
            publish(manifest.parent, installed)
            self.assertEqual(json.loads((installed / manifest.name).read_bytes()), document)
            for key in ('fsbl', 'uboot'):
                self.assertEqual((installed / nor[key]['file']).read_bytes(), ('K1 NOR ' + key).encode())
                self.assertEqual((installed / (key + '.bin')).read_bytes(), ('RAM only ' + key).encode())
            (manifest.parent / nor['uboot']['file']).unlink()
            with self.assertRaises(ValueError):
                publish(manifest.parent, root / 'incomplete')
            self.assertFalse((root / 'incomplete').exists())

    def test_usb2_loader_stays_separate_and_requires_k3(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            manifest = self.bundle(root / 'bundle')
            document = json.loads(manifest.read_bytes())
            family = document['families']['k3']
            family['ram_boot'] = dict(family, protocol='spacemit-k3-ramboot-v1')
            payload = b'usb2 compatible'
            (manifest.parent / 'usb2.itb').write_bytes(payload)
            family['usb2_uboot'] = {'file': 'usb2.itb', 'sha256': hashlib.sha256(payload).hexdigest()}
            manifest.write_text(json.dumps(document))
            publish(manifest.parent, root / 'installed')
            installed = root / 'installed'
            self.assertEqual(json.loads((installed / manifest.name).read_bytes()), document)
            self.assertEqual((installed / 'usb2.itb').read_bytes(), payload)
            self.assertEqual((installed / 'uboot.bin').read_bytes(), b'RAM only uboot')
            document['families']['k1'] = dict(family, protocol='stock')
            manifest.write_text(json.dumps(document))
            with self.assertRaisesRegex(ValueError, 'requires K3'):
                publish(manifest.parent, root / 'invalid')

    def test_old_url_loader_is_ignored_and_omitted_from_new_packages(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            manifest = self.bundle(root / 'bundle')
            legacy = b'old URL U-Boot'
            (manifest.parent / 'url.itb').write_bytes(legacy)
            document = json.loads(manifest.read_text())
            document['families']['k3']['stream_uboot'] = {
                'file': 'url.itb', 'sha256': hashlib.sha256(legacy).hexdigest()}
            manifest.write_text(json.dumps(document))
            publish(manifest.parent, root / 'installed')
            installed = json.loads((root / 'installed/manifest.json').read_text())
            self.assertNotIn('stream_uboot', installed['families']['k3'])
            self.assertFalse((root / 'installed/url.itb').exists())
            self.assertEqual((root / 'installed/uboot.bin').read_bytes(), b'RAM only uboot')

    def test_invalid_bundles_are_rejected_before_copying(self):
        for failure in ('checksum', 'family', 'path', 'protocol', 'notice', 'empty', 'training'):
            with self.subTest(failure=failure), tempfile.TemporaryDirectory() as directory:
                root = Path(directory)
                manifest = self.bundle(root / 'bundle')
                document = json.loads(manifest.read_bytes())
                family = document['families']['k3']
                if failure == 'checksum':
                    (manifest.parent / 'uboot.bin').write_bytes(b'changed')
                elif failure == 'family':
                    document['families'] = {'unknown': family}
                elif failure == 'path':
                    family['uboot']['file'] = '../outside.bin'
                    (root / 'outside.bin').write_bytes(b'RAM only uboot')
                elif failure == 'protocol':
                    family['protocol'] = 'unsupported'
                elif failure == 'notice':
                    (manifest.parent / 'COPYING.txt').unlink()
                elif failure == 'empty':
                    (manifest.parent / 'fsbl.bin').write_bytes(b'')
                    family['fsbl']['sha256'] = hashlib.sha256(b'').hexdigest()
                else:
                    family['fsbl']['training_slots'] = {'lpddr5': {'offset': 0, 'size': 1}}
                manifest.write_text(json.dumps(document))
                with self.assertRaises(ValueError):
                    publish(manifest.parent, root / 'invalid')
                self.assertFalse((root / 'invalid').exists())

    def test_ram_boot_pairs_are_chip_specific_and_keep_storage_loaders(self):
        for chip, protocol in [('k1', 'stock'), ('k3', 'spacemit-ram-v1')]:
            with self.subTest(chip=chip), tempfile.TemporaryDirectory() as directory:
                root = Path(directory)
                manifest = self.bundle(root / 'bundle')
                document = json.loads(manifest.read_bytes())
                family = dict(document['families']['k3'], protocol=protocol)
                document['families'][chip] = family
                payload = b'RAM boot FIT'
                (manifest.parent / 'ram.itb').write_bytes(payload)
                family['ram_boot'] = {
                    'protocol': f'spacemit-{chip}-ramboot-v1', 'fsbl': family['fsbl'],
                    'uboot': {'file': 'ram.itb', 'sha256': hashlib.sha256(payload).hexdigest()}}
                manifest.write_text(json.dumps(document))
                installed = root / 'installed'
                publish(manifest.parent, installed)
                self.assertEqual(json.loads((installed / manifest.name).read_bytes()), document)
                self.assertEqual((installed / 'uboot.bin').read_bytes(), b'RAM only uboot')
                self.assertEqual((installed / 'ram.itb').read_bytes(), payload)
                other = 'k1' if chip == 'k3' else 'k3'
                family['ram_boot']['protocol'] = f'spacemit-{other}-ramboot-v1'
                manifest.write_text(json.dumps(document))
                with self.assertRaisesRegex(ValueError, 'protocol'):
                    publish(manifest.parent, root / 'invalid')
