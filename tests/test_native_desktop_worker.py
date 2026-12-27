"""Offline validation of native desktop workers and their SDKs."""
import json
from pathlib import Path
import shutil
import struct
import tempfile
import unittest
from unittest.mock import patch
from tools import build_desktop_worker as worker
from tools import package_desktop_runtime as desktop_sdk


def prepare_desktop_runtime_fixture(destination):
    """Use the production manifest schema and source lock with inert ELF bytes."""
    destination.mkdir(parents=True)
    binary = b'\x7fELF\x02\x01' + bytes(10) + struct.pack('<HHI', 3, 62, 1) + bytes(40)
    for name in ('libdecklab-freerdp.so', 'libfreerdp3.so.3'):
        (destination / name).write_bytes(binary)
    sources = desktop_sdk.reviewed_sources()
    notices = {}
    for component in sources:
        relative = 'third-party/' + component + '/LICENSE.txt'
        path = destination / relative
        path.parent.mkdir(parents=True)
        path.write_text(component + ' notice fixture')
        notices[component] = [relative]
    manifest = {'schema': 1, 'platform': 'linux-amd64', 'abi': 1,
                'wrapper': 'libdecklab-freerdp.so', 'sources': sources,
                'source_files': {name: desktop_sdk.digest(desktop_sdk.ROOT / name) for name in desktop_sdk.SOURCES},
                'notices': notices, 'files': desktop_sdk.tree_inventory(destination)}
    (destination / desktop_sdk.MANIFEST).write_text(json.dumps(manifest))
    return manifest


def prepare_native_worker_fixture(test, runtime):
    """Use the checked worker layout with inert ELF files, Go metadata and test notices."""
    sdk = runtime / desktop_sdk.RESOURCE_PATH
    prepare_desktop_runtime_fixture(sdk)
    binary = runtime / worker.EXECUTABLE
    shutil.copyfile(sdk / 'libdecklab-freerdp.so', binary)
    binary.chmod(0o755)
    (runtime / 'third-party').mkdir()
    notices = {}
    for name in worker.NOTICES:
        notice = runtime / 'third-party' / ('Go-' + name)
        notice.write_bytes(name.encode())
        notices[name] = desktop_sdk.digest(notice)
    patcher = patch.object(worker, 'NOTICES', notices)
    patcher.start()
    test.addCleanup(patcher.stop)
    info = {'Path': 'decklab/desktop-worker', 'GoVersion': 'go1.26.12',
             'Settings': [{'Key': k, 'Value': v} for k, v in
                          [('GOOS', 'linux'), ('GOARCH', 'amd64'),
                           ('CGO_ENABLED', '1'), ('-trimpath', 'true')]]}
    inventory = {'schema': 3, 'platform': 'linux-amd64', 'architecture': 'amd64',
                  'role': 'desktop-worker', 'executable': binary.name,
                  'go_version': info['GoVersion'], 'source_files': worker.sources()}
    return info, inventory


class NativeWorkerTests(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.runtime = Path(temp.name)
        self.info, self.inventory = prepare_native_worker_fixture(self, self.runtime)
        self.publish()

    def publish(self):
        manifest = self.runtime / worker.MANIFEST
        manifest.unlink(missing_ok=True)
        self.inventory['files'] = worker.tree_inventory(self.runtime)
        manifest.write_text(json.dumps(self.inventory))

    def verify(self):
        with patch.object(worker, 'go', return_value=json.dumps(self.info)):
            return worker.verify(self.runtime, 'linux-amd64')

    def test_native_provenance_and_architecture(self):
        self.assertEqual(self.verify(), self.inventory)
        with self.assertRaises(ValueError):
            worker.verify(self.runtime, 'windows-amd64')
        self.inventory['source_files'].pop('native/freerdp/decklab_rdp.h')
        self.publish()
        with self.assertRaisesRegex(ValueError, 'sources'):
            self.verify()

    def test_apple_silicon_worker_and_self_contained_sdk(self):
        def macho(kind, cpu=0x0100000C):
            return struct.pack('<IIII', 0xFEEDFACF, cpu, 0, kind) + bytes(48)

        target = 'darwin-arm64'
        self.inventory.update(platform=target, architecture='arm64')
        self.info['Settings'][0]['Value'] = 'darwin'
        self.info['Settings'][1]['Value'] = 'arm64'
        libdir = self.runtime / desktop_sdk.RESOURCE_PATH
        manifest = libdir / desktop_sdk.MANIFEST
        sdk = json.loads(manifest.read_text())
        sdk.update(platform=target, wrapper=desktop_sdk.WRAPPERS[target])
        sdk['source_files'] = {name: desktop_sdk.digest(desktop_sdk.ROOT / name)
                               for name in desktop_sdk.source_paths(target)}
        (libdir / 'libdecklab-freerdp.so').unlink()
        (libdir / 'libfreerdp3.so.3').unlink()
        (libdir / sdk['wrapper']).write_bytes(macho(6))

        def verify():
            manifest.unlink()
            sdk['files'] = desktop_sdk.tree_inventory(libdir)
            manifest.write_text(json.dumps(sdk))
            self.publish()
            with patch.object(worker, 'go', return_value=json.dumps(self.info)):
                return worker.verify(self.runtime, target)

        exe = self.runtime / worker.EXECUTABLE
        for header in (macho(2, 0x01000007), macho(6), macho(2)[:32]):
            exe.write_bytes(header)
            with self.assertRaisesRegex(ValueError, 'architecture'):
                verify()
        exe.write_bytes(macho(2))
        self.assertEqual(verify(), self.inventory)
        (libdir / 'extra.dylib').write_bytes(macho(6))
        with self.assertRaisesRegex(ValueError, 'self-contained'):
            verify()

    def test_repacked_extra_files_and_changed_notices(self):
        for name in ['extra.dll', 'python3', 'bootstrap.pyc', 'third-party/Go-LICENSE']:
            with self.subTest(name=name):
                item = self.runtime / name
                item.write_bytes(b'changed')
                self.publish()
                with self.assertRaises(ValueError):
                    self.verify()
                item.unlink()

    def test_wrong_executable_or_disabled_rdp(self):
        original = self.info
        for update in [{'Deps': [{'Path': 'example.test/extra'}]}, {'Path': 'example.test/other'},
                       {'Settings': original['Settings'][:2] + original['Settings'][3:]},
                       {'GoVersion': 'go1.20'}]:
            with self.subTest(update=update):
                self.info = {**original, **update}
                with self.assertRaisesRegex(ValueError, 'native Go build'):
                    self.verify()
