import hashlib
from io import BytesIO
import json
from pathlib import Path
import tarfile
import tempfile
import unittest

from tools.stage_titanx_tools import stage


class StageTitanXToolsTest(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.root = Path(temporary.name)
        self.source = self.root / 'input'
        self.source.mkdir()
        self.bundle = self.root / 'bundle'
        (self.source / 'edge.exe').write_bytes(b'reviewed Edge')

    def write_manifest(self, *names):
        hashes = {name: hashlib.sha256((self.source / name).read_bytes()).hexdigest() for name in names}
        (self.source / 'manifest.json').write_text(json.dumps(hashes), encoding='utf-8')

    def test_edge_only_package(self):
        self.write_manifest('edge.exe')
        stage(self.source, self.bundle)
        self.assertEqual((self.bundle / 'titanx' / 'edge.exe').read_bytes(), b'reviewed Edge')
        self.assertFalse((self.bundle / 'titanx' / 'shell').exists())

    def test_case_cli_requires_reviewed_shell_archive(self):
        (self.source / 'case-cli.exe').write_bytes(b'case cli')
        self.write_manifest('edge.exe', 'case-cli.exe')
        with self.assertRaisesRegex(ValueError, 'Missing reviewed digest for shell.tar.bz2'):
            stage(self.source, self.bundle)
        self.assertFalse(self.bundle.exists())

    def test_pc_shell_package_stages_native_case_cli_at_the_shell_contract_path(self):
        (self.source / 'case-cli.exe').write_bytes(b'case cli')
        with tarfile.open(self.source / 'shell.tar.bz2', 'w:bz2') as archive:
            for name in ('sh.exe', 'msys-2.0.dll', 'ln.exe', 'tar.exe', 'gzip.exe', 'mktemp.exe', 'base64.exe'):
                member = tarfile.TarInfo('usr/bin/' + name)
                content = name.encode()
                member.size = len(content)
                archive.addfile(member, BytesIO(content))
        self.write_manifest('edge.exe', 'case-cli.exe', 'shell.tar.bz2')
        stage(self.source, self.bundle)
        shell = self.bundle / 'titanx' / 'shell'
        self.assertEqual((shell / 'usr/bin/sh.exe').read_bytes(), b'sh.exe')
        self.assertEqual((shell / 'usr/libexec/decklab/titanx/case-cli').read_bytes(), b'case cli')
