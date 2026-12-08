"""Install shipped plugins into an isolated station data directory."""
from hashlib import sha256
from io import BytesIO
import json
from pathlib import Path
import sys
from tempfile import TemporaryDirectory
import threading
import unittest
from unittest.mock import patch

from decklab_core import driver_components as drivers, updates
from decklab_core.board_control import CONTROL_ACTIONS
from decklab_core.external_control import ExternalDriver
from tools.build_modbus_driver import COMMON_FILES, ESPHOME, manifest, write_archive


@unittest.skipUnless(sys.platform.startswith('linux'), 'Linux driver installation fixture')
class DriverComponentsTests(unittest.TestCase):
    def test_windows_builtin_esphome_is_distinct_from_optional_installation(self):
        with TemporaryDirectory() as root, patch.object(updates, 'platform_name', return_value='windows'):
            report = drivers.market_request(root, {})
        plugins = {row['id']: row for row in report.payload['plugins']}
        self.assertTrue(plugins['esphome-board-driver']['built_in'])
        self.assertFalse(plugins['modbus-driver']['built_in'])
        self.assertEqual(plugins['esphome-board-driver']['state'], 'available')

    def test_installs_only_verified_same_version_archive_and_keeps_original_binding(self):
        name = ESPHOME.command
        binary = 'decklab-' + name
        with TemporaryDirectory() as folder:
            base = Path(folder)
            existing = base / 'board-drivers' / name / 'older-version'
            existing.mkdir(parents=True)
            prior = existing / 'manifest.json'
            prior.write_text('existing binding')
            version = drivers.__version__
            filename = updates.component_name('linux-' + name, version)
            archive = base / filename
            example = json.dumps(manifest('linux-amd64', driver=ESPHOME)).encode()
            write_archive(archive, 'linux-amd64',
                          {**dict.fromkeys(COMMON_FILES, b'notice'), binary: b'executable fixture',
                           'manifest.example.json': example}, driver=ESPHOME)
            data = archive.read_bytes()
            release = {'assets': [{'name': filename, 'state': 'uploaded',
                        'browser_download_url': f'{updates.PROJECT}/releases/download/v{version}/{filename}',
                        'size': len(data), 'digest': 'sha256:' + sha256(data).hexdigest()}]}
            ready = threading.Event()
            install = drivers._install
            observed = []

            def observe(base, name, target, progress):
                def record(phase):
                    progress(phase)
                    observed.append((drivers.status(base)[0]['state'], drivers.status(base)[0]['phase']))
                install(base, name, target, record)
                ready.set()

            with patch.object(updates, 'packaged_update_base', return_value=None), \
                    patch.object(updates, 'component_release', return_value=release) as metadata, \
                    patch.object(updates, 'open_github', return_value=BytesIO(data)) as download, \
                    patch.object(drivers, '_install', side_effect=observe):
                pending = drivers.install(base, name, 'linux')
                self.assertEqual((pending['state'], pending['phase']), ('installing', 'preparing'))
                drivers.install(base, name, 'linux')
                self.assertTrue(ready.wait(3))
                row = drivers.install(base, name, 'linux')
                self.assertEqual(row['state'], 'installed')
                self.assertEqual(row['phase'], '')
                self.assertEqual(observed, [('installing', phase) for phase in ('downloading', 'unpacking', 'installing')])
                installed = ExternalDriver.load(row['manifest'], CONTROL_ACTIONS)
                self.assertEqual(installed.id, ESPHOME.id)
                self.assertEqual(Path(installed.argv[0]).read_bytes(), b'executable fixture')
                self.assertEqual(prior.read_text(), 'existing binding')
                metadata.assert_called_once_with(version, None)
                download.assert_called_once()

    def test_unknown_plugins_cannot_select_a_download(self):
        with TemporaryDirectory() as root:
            with self.assertRaises(ValueError):
                drivers.install(root, '../other', 'linux')
