"""Offline staging checks for the pinned community disk image."""
from hashlib import sha256
import io
import json
from pathlib import Path
from tempfile import TemporaryDirectory
import unittest
from unittest.mock import patch
from zipfile import ZipFile

from tools import macos_community as mac


class CommunityInputTests(unittest.TestCase):
    def test_cache_hit_never_downloads_and_bad_inputs_stop(self):
        raw = b'public source'
        with TemporaryDirectory() as directory, patch.object(mac, 'SHA256', sha256(raw).hexdigest()), \
                patch.object(mac, 'urlopen', return_value=io.BytesIO(raw)) as fetch:
            cache = Path(directory)
            image = mac.checked_image(cache)
            fetch.assert_called_once_with(f'{mac.updates.PROJECT}/releases/download/v{mac.BASE}/{image.name}', timeout=90)
            self.assertEqual(mac.checked_image(cache), image)
            image.write_bytes(b'unexpected')
            with self.assertRaises(ValueError):
                mac.checked_image(cache)
            fetch.assert_called_once()
            image.unlink()
            fetch.return_value = io.BytesIO(b'unexpected')
            with self.assertRaises(ValueError):
                mac.checked_image(cache)
            self.assertFalse(image.exists())

    @staticmethod
    def sample(changed='', private=False):
        def go_version(module):
            return 'go' + next(line[3:] for line in (module / 'go.mod').read_text().splitlines()
                               if line.startswith('go '))

        desktop = mac.desktop
        terminal = mac.terminal
        notices = mac.macos_flash.NOTICES
        components = mac.macos_flash.COMPONENTS
        files = {f: b'binary' for f in (mac.macos_flash.PROGRAM, mac.macos_flash.LIBRARY,
                                         mac.macos_flash.IMPORTER, *mac.macos_cases.PUBLIC)}
        for name in json.loads((components / 'linux-amd64/manifest.json').read_bytes())['notices']['files']:
            files[notices + '/' + name] = b'license'
        libusb = json.loads((components / 'macos/manifest.json').read_bytes())['libusb']
        files[notices + '/' + Path(libusb['source']).name] = b'source'
        files['release-edition.txt'] = b'community\n'
        files['installation.json'] = json.dumps(dict(version=mac.BASE, platform=mac.PLATFORM, profile='macos-complete',
                                                      offline_updates=True, titanx_worker=False)).encode()
        files['terminal-worker/source.json'] = json.dumps(dict(
            go_version=go_version(terminal.SOURCE), source=terminal.terminal_source_digests(),
            xterm_go_revision='old' if changed == 'terminal' else terminal.XTERM_GO_REVISION)).encode()
        files['desktop-worker/' + desktop.MANIFEST] = json.dumps(dict(
            go_version=go_version(desktop.SOURCE), source_files={} if changed == 'desktop' else desktop.sources())).encode()
        files['desktop-worker/' + desktop.RESOURCE_PATH + '/sdk'] = b'sdk'
        files[mac.visual.NOTICES + '/source.json'] = json.dumps(dict(
            sources=mac.visual.source_digests(), rust='old' if changed == 'visual' else mac.visual.RUST)).encode()
        files['unrelated.txt'] = b'not an input'
        if private:
            files['titanx/edge'] = b'private'
        data = io.BytesIO()
        rows = {n: dict(size=len(b), sha256=sha256(b).hexdigest(), kind='resource') for n, b in files.items()}
        with ZipFile(data, 'w') as archive:
            archive.writestr('DeckLab/bundle-manifest.json', json.dumps(dict(
                schema=1, scope='complete-distribution-files', files=rows)))
            for name, content in files.items():
                archive.writestr('DeckLab/' + name, content)
        return data

    def test_only_rebuild_the_changed_worker_and_keep_its_sdk(self):
        for changed in ('', 'terminal', 'desktop', 'visual'):
            with self.subTest(changed=changed), TemporaryDirectory() as root, ZipFile(self.sample(changed)) as archive:
                target = Path(root) / 'inputs'
                flags = mac.stage(archive, target)
                executor = target / mac.PLATFORM / 'decklab-flash'
                pins = json.loads((mac.macos_flash.COMPONENTS / 'macos/manifest.json').read_bytes())
                self.assertEqual(mac.dmg.digest(executor), pins['targets'][mac.PLATFORM]['decklab-flash'])
                self.assertNotEqual(mac.dmg.digest(executor), pins['internal_executors'][mac.PLATFORM])
                self.assertEqual((target / mac.PLATFORM / 'decklab-import').read_bytes(), b'binary')
                self.assertEqual(flags, {name: name != changed for name in ('desktop', 'terminal', 'visual')})
                self.assertEqual((target / 'terminal-worker').exists(), changed != 'terminal')
                self.assertEqual((target / 'desktop-worker').exists(), changed != 'desktop')
                self.assertEqual((target / 'sdk/sdk').exists(), changed == 'desktop')
                self.assertEqual((target / 'cases').exists(), changed != 'visual')
                self.assertFalse((target / 'unrelated.txt').exists())
                self.assertFalse((target / 'notices/BUILD-INFO.txt').exists())
                with self.assertRaises(FileExistsError):
                    mac.stage(archive, target)

    def test_wrong_executor_does_not_fall_back_to_old_image(self):
        with TemporaryDirectory() as root, ZipFile(self.sample()) as archive:
            components = Path(root) / 'components'
            (components / mac.PLATFORM).mkdir(parents=True)
            (components / mac.PLATFORM / 'decklab-flash').write_bytes(b'unreviewed')
            (components / 'macos').mkdir()
            manifest = 'macos/manifest.json'
            (components / manifest).write_bytes((mac.macos_flash.COMPONENTS / manifest).read_bytes())
            with patch.object(mac.macos_flash, 'COMPONENTS', components), self.assertRaisesRegex(ValueError, 'digest'):
                mac.stage(archive, Path(root) / 'inputs')

    def test_private_payload_never_enters_staging(self):
        with TemporaryDirectory() as root, ZipFile(self.sample(private=True)) as archive:
            target = Path(root) / 'inputs'
            with self.assertRaisesRegex(ValueError, 'community'):
                mac.stage(archive, target)
            self.assertFalse(target.exists())
