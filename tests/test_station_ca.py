"""Distribution trust is selected only at build time, independently of live settings."""
from hashlib import sha256
import os
from pathlib import Path
import ssl
import subprocess
import sys
import tempfile
import unittest
from unittest.mock import patch

from station_ca_fixture import station_root, synthetic_pem
from tools.build_deb import postinst_script
from tools.release_inputs import fleet_defaults, station_ca, updates
from tools.verify_release import inspect_edition


MIRROR = 'https://mirror.example.test/repository/software/release'
CENTER = 'https://center.example.test'


class StationRootTests(unittest.TestCase):
    def setUp(self):
        work = tempfile.TemporaryDirectory()
        self.addCleanup(work.cleanup)
        self.path = Path(work.name)
        self.root = self.path / 'bundle'
        self.root.mkdir()
        self.pem = station_root(self.path)
        self.der = ssl.PEM_cert_to_DER_cert(self.pem.read_text())
        self.output = self.root / station_ca.FILENAME
        self.pin = sha256(self.der).hexdigest()
        updates.write_packaged_update_channel(self.root, MIRROR, self.pem)

    def test_common_packaged_root_all_formats_ignore_environment(self):
        # CRLF in one package and LF in another represent the same DER.
        self.pem.write_bytes(self.pem.read_bytes().replace(b'\r\n', b'\n').replace(b'\n', b'\r\n'))
        fleet_defaults.write_packaged_center(self.root, CENTER, self.pem)
        with patch.dict(os.environ, DECKLAB_FLEET_CENTER_URL='https://other.example.test',
                        DECKLAB_FLEET_CENTER_CA='absent', GOOS='unused', GOARCH='unused'):
            self.assertEqual(station_ca.stage(self.root), self.pin)
        self.assertEqual(self.output.read_bytes(), self.der)
        self.assertEqual(station_ca.fingerprint(self.root), self.pin)
        self.assertEqual(station_ca.stage(self.root), self.pin)
        self.output.write_bytes(self.der[:-2] + b'!?')
        with self.assertRaises(ValueError):
            station_ca.fingerprint(self.root)

    def test_unrelated_endpoint_or_bundle_requires_explicit_root(self):
        with self.assertRaisesRegex(ValueError, 'approved station root'):
            station_ca.stage(self.root)
        other = self.path / 'other.pem'
        for data in (synthetic_pem('Other test root'), synthetic_pem() + synthetic_pem('Other test root')):
            other.write_bytes(data)
            fleet_defaults.write_packaged_center(self.root, CENTER, other)
            with self.assertRaises(ValueError):
                station_ca.stage(self.root)
            self.assertEqual(station_ca.stage(self.root, self.pem), self.pin)

    def test_reject_chain_leaf_wrong_signature_and_trailing_material(self):
        for data in (b'', b'junk', self.pem.read_bytes() * 2, self.pem.read_bytes() + b'not a certificate',
                     synthetic_pem(ca=False), self.der, b'x' * (station_ca.LIMIT + 1),
                     ssl.DER_cert_to_PEM_cert(self.der + self.der).encode(),
                     ssl.DER_cert_to_PEM_cert(self.der[:-1] + bytes([self.der[-1] ^ 1])).encode()):
            with self.subTest(size=len(data)), self.assertRaises(ValueError):
                self.pem.write_bytes(data)
                station_ca.stage(self.root, self.pem)
        self.assertFalse(self.output.exists())

    def test_community_never_inherits_and_never_imports(self):
        station_ca.stage(self.root, self.pem)
        updates.write_packaged_update_channel(self.root)
        with self.assertRaises(ValueError):
            inspect_edition(self.root)
        with self.assertRaises(ValueError):
            station_ca.stage(self.root, self.pem)
        self.assertIsNone(station_ca.stage(self.root))
        self.assertFalse(self.output.exists())
        self.assertEqual(inspect_edition(self.root), 'community')
        self.assertNotIn('install_station_ca', postinst_script(manages_edge=True))
        self.assertNotIn('install_station_ca', postinst_script(manages_edge=True, addon=True, root_pin=self.pin))

    @unittest.skipUnless(sys.platform == 'win32', 'requires Windows PowerShell')
    def test_windows_trust_scope_and_readback(self):
        # Load only the decision functions. Neither a real store nor a Windows
        # trust dialog is accessible to this fixture.
        command = r"""
$ErrorActionPreference = 'Stop'
$source = [Management.Automation.Language.Parser]::ParseFile($env:TEST_SOURCE, [ref]$null, [ref]$null)
foreach ($fn in $source.EndBlock.Statements) {
    if ($fn -is [Management.Automation.Language.FunctionDefinitionAst] -and
        $fn.Name -in 'Get-StationTrust', 'Install-StationRoot') {
        if ($fn.Extent.Text.Contains('X509Store')) { throw 'unexpected store in decision function' }
        . ([ScriptBlock]::Create($fn.Extent.Text))
    }
}
$bytes = [IO.File]::ReadAllBytes($env:TEST_DER)
$Sha256 = (Get-FileHash -LiteralPath $env:TEST_DER -Algorithm SHA256).Hash
function Test-StationCertificate($store, $location, [byte[]]$der) {
    if (-not [Linq.Enumerable]::SequenceEqual($der, $bytes)) { throw 'wrong certificate' }
    $script:reads++
    return $script:entries -contains "$location/$store"
}
function Add-StationCertificate($cert) {
    $script:adds++
    if (-not [Linq.Enumerable]::SequenceEqual([byte[]]$cert.RawData, $bytes)) { throw 'wrong import' }
    if ($case -in 'install', 'lost') { $script:entries += 'CurrentUser/Root' }
    if ($case -in 'cancel', 'lost') { throw 'no response' }
}
function Check($case, $entriesAtStart, $status, $expectedAdds) {
    $script:entries = @($entriesAtStart)
    $script:adds = $script:reads = 0
    $result = Install-StationRoot $bytes ($case -ne 'unattended')
    if ($result -ne $status -or $adds -ne $expectedAdds -or ($adds -and $reads -ne 8)) {
        throw "unexpected result for $case ($result, $adds, $reads)"
    }
}
Check 'domain' 'LocalMachine/Root' 0 0
Check 'user' 'CurrentUser/Root' 0 0
Check 'denied' @('CurrentUser/Disallowed', 'LocalMachine/Root') 2 0
Check 'policy' @('LocalMachine/Disallowed', 'CurrentUser/Root') 2 0
Check 'unattended' @() 2 0
Check 'install' @() 0 1
Check 'lost' @() 0 1
Check 'cancel' @() 2 1
Check 'unconfirmed' @() 2 1
$Sha256 = '0' * 64
Check 'changed' @() 1 0
if ($reads) { throw 'store access before pin verification' }
"""
        self.output.write_bytes(self.der)
        script = Path(__file__).resolve().parents[1] / 'packaging/windows-station-ca.ps1'
        subprocess.run(['powershell.exe', '-NoProfile', '-NonInteractive', '-Command', command],
                       env={**os.environ, 'TEST_DER': str(self.output), 'TEST_SOURCE': str(script)},
                       check=True, timeout=30)

    @unittest.skipUnless(os.name == 'posix', 'symbolic links and POSIX shell')
    def test_unsafe_destination_and_postinst(self):
        self.output.symlink_to(self.pem)
        with self.assertRaises(ValueError):
            station_ca.stage(self.root, self.pem)
        with self.assertRaises(ValueError):
            station_ca.fingerprint(self.root)
        self.assertEqual(ssl.PEM_cert_to_DER_cert(self.pem.read_text()), self.der)
        text = postinst_script(manages_edge=True, root_pin=self.pin)
        self.assertEqual(text.count(self.pin), 1)
        self.assertLess(text.index('sha256sum -c'), text.index('update-ca-certificates'))
        self.assertNotIn('@STATION_ROOT_CA@', text)
        subprocess.run(['sh', '-n'], input=text, text=True, check=True)
