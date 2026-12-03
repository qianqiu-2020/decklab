import json
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch

from tools.build_native_gateway import gateway_source_inputs, verify_gateway, sha256


def package_gateway_fixture(platform, output, notices, *, ubuntu=False):
    output.parent.mkdir(parents=True, exist_ok=True)
    output.write_bytes(b'\x7fELF\x02\x01' + bytes(12) + b'\x3e\x00' + bytes(64))
    output.chmod(0o755)
    files = {}
    for module in ('Go', 'example.test/sdk'):
        path = notices / module / 'LICENSE'
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text('Test fixture\n')
        files[path.relative_to(notices).as_posix()] = sha256(path)
    (notices / 'inventory.json').write_text(json.dumps({'platform': platform, 'sha256': sha256(output),
        'go_version': 'go1.25.0', 'modules': {'example.test/sdk': 'v1.0.0'}, 'notices': files}))
    return output


class GatewayPackageTests(unittest.TestCase):
    def test_prebuilt_gateway_requires_source_provenance_matching_the_checkout(self):
        with tempfile.TemporaryDirectory() as work:
            root = Path(work)
            exe, notices = root / 'gateway', root / 'notices'
            package_gateway_fixture('linux-amd64', exe, notices)
            manifest = notices / 'inventory.json'
            source = root / 'native'
            adb = source / 'internal/stationadb/terminal.go'
            adb.parent.mkdir(parents=True)
            adb.write_bytes(b'package stationadb\n')
            (source / 'go.mod').write_bytes(b'module example.test/native\n')
            (source / 'go.sum').write_bytes(b'')
            with patch('tools.build_native_gateway.SOURCE', source):
                verify_gateway(exe, 'linux-amd64', notices)
                with self.assertRaisesRegex(ValueError, 'unrecorded source'):
                    verify_gateway(exe, 'linux-amd64', notices, require_current_source=True)
                metadata = json.loads(manifest.read_text())
                metadata['source'] = gateway_source_inputs()
                self.assertIn('native/mcp-gateway/internal/stationadb/terminal.go', metadata['source']['files'])
                manifest.write_text(json.dumps(metadata))
                verify_gateway(exe, 'linux-amd64', notices, require_current_source=True)
                adb.write_bytes(b'package stationadb\r\n')
                verify_gateway(exe, 'linux-amd64', notices, require_current_source=True)
                adb.write_bytes(b'package stationadb\nvar changed = true\n')
                with self.assertRaisesRegex(ValueError, 'different or unrecorded source'):
                    verify_gateway(exe, 'linux-amd64', notices, require_current_source=True)
                verify_gateway(exe, 'linux-amd64', notices)
                metadata['source']['sha256'] = '0' * 64
                manifest.write_text(json.dumps(metadata))
                with self.assertRaisesRegex(ValueError, 'Invalid source fingerprint'):
                    verify_gateway(exe, 'linux-amd64', notices)

    def test_rejects_stale_or_incomplete_gateway_inventory(self):
        with tempfile.TemporaryDirectory() as work:
            root = Path(work)
            exe, notices = root / 'gateway', root / 'notices'
            package_gateway_fixture('linux-amd64', exe, notices)
            verify_gateway(exe, 'linux-amd64', notices)
            with self.assertRaisesRegex(ValueError, 'architecture mismatch'):
                verify_gateway(exe, 'linux-arm64', notices)
            (notices / 'Go/LICENSE').unlink()
            with self.assertRaisesRegex(ValueError, 'notices differ'):
                verify_gateway(exe, 'linux-amd64', notices)
            exe.write_bytes(exe.read_bytes() + b'changed')
            with self.assertRaisesRegex(ValueError, 'inventory differs'):
                verify_gateway(exe, 'linux-amd64', notices)
