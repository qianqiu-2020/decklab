"""Exercise the shipped local importer without a workstation, devices or network."""
import gzip
import hashlib
import io
import json
import os
from pathlib import Path
import platform
import shutil
import subprocess
import sys
import tarfile
import tempfile
import unittest

from tools.install_components import ROOT, image_import_files


def archive(payload, filename="root.img"):
    files = {
        "fastboot.yaml": (b"version: 1.0\nsupport: [k3]\nactions:\n  - multi_flash:\n"
                          b"      relate_partition: ['partition_{size1}.json']\n"),
        "partition_universal.json": json.dumps({
            "version": "1.0", "format": "gpt", "partitions": [
                {"name": "rootfs", "offset": "1M", "size": "-", "image": filename}
            ]
        }).encode(),
        filename: payload,
    }
    buf = io.BytesIO()
    with tarfile.open(mode="w", fileobj=buf) as bundle:
        for name, body in files.items():
            member = tarfile.TarInfo(name)
            member.size = len(body)
            bundle.addfile(member, io.BytesIO(body))
    return gzip.compress(buf.getvalue(), mtime=0)


class ImportInputs(unittest.TestCase):
    def test_both_packages_pin_native_helpers(self):
        for target in ("linux-amd64", "windows-amd64"):
            with self.subTest(target=target), tempfile.TemporaryDirectory() as td:
                image_import_files(td, target, stage=True)
                image_import_files(td, target)
                with next(Path(td).glob("decklab-rapidgzip*")).open("ab") as stream:
                    stream.write(b"altered")
                with self.assertRaisesRegex(ValueError, "checksum mismatch"):
                    image_import_files(td, target)


MAC_IMPORT = os.environ.get("DECKLAB_TEST_MAC_IMPORTER") if sys.platform == "darwin" else None


@unittest.skipUnless(MAC_IMPORT or (sys.platform in ("linux", "win32") and
                                    platform.machine().lower() in ("amd64", "x86_64")),
                     "native local import")
class LocalImageImport(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.root = Path(temp.name).resolve()
        target = "windows-amd64" if sys.platform == "win32" else "linux-amd64"
        self.bin = ROOT / "packaging/image-import" / target
        self.exe = self.bin / ("decklab-import.exe" if sys.platform == "win32" else "decklab-import")
        if MAC_IMPORT:
            self.exe = Path(MAC_IMPORT).resolve(strict=True)
        self.decoder = "pgzip" if MAC_IMPORT else "rapidgzip"
        self.payload = b"import-only" * 4096
        self.data = archive(self.payload)

    def prepare(self, data, *, name="disk.tar.gz", limit=8 << 20, op="prepare-image", success=True,
                program=None, sha=None):
        src = self.root / "upload.bin"
        if not src.exists() or src.read_bytes() != data:
            src.write_bytes(data)
        digest = sha or hashlib.sha256(data).hexdigest()
        work = self.root / digest
        request = self.root / "request.json"
        request.write_text(json.dumps({"version": 1, "workspace": str(work), "max_expanded_bytes": limit,
                                       "max_cache_bytes": 128 << 20, "artifact": {"name": name, "path": str(src),
                                       "size": len(data), "sha256": digest}}))
        run = subprocess.run([program or self.exe, op, "--request", request], cwd=self.root,
                             capture_output=True, timeout=20, check=False)
        events = [json.loads(row) for row in run.stdout.splitlines()]
        self.assertTrue(events, run.stderr)
        last = events[-1]
        self.assertEqual(run.returncode == 0, success, last)
        receipt = work / ("prepared-" + digest + ".json")
        if success:
            self.assertEqual(last["event"], "result")
            self.assertEqual(last["result"]["artifact_sha256"], digest)
            self.assertEqual(Path(last["result"]["receipt_path"]), receipt)
            self.assertTrue(receipt.is_file())
            if not last["result"]["reused"]:
                self.assertTrue(any(e.get("phase") == "expanding-image" and e.get("done") == len(data)
                                    for e in events))
            return last["result"]
        self.assertEqual(last["event"], "error")
        self.assertFalse(receipt.exists())

    def test_accelerated_tar_and_cache(self):
        result = self.prepare(self.data, name="local.TAR.GZ")
        self.assertEqual(result["decoder"], self.decoder)
        self.assertNotIn("parallel_readback", result)
        receipt = json.loads(Path(result["receipt_path"]).read_bytes())
        self.assertEqual((Path(receipt["root_path"]) / "root.img").read_bytes(), self.payload)
        again = self.prepare(self.data)
        self.assertTrue(again["reused"])
        self.assertNotIn("decoder", again)
        self.assertNotIn("parallel_readback", again)

    @unittest.skipIf(MAC_IMPORT, "no external decoder on Apple silicon")
    def test_decoder_missing_or_modified_before_input(self):
        private = self.root / self.exe.name
        shutil.copy2(self.exe, private)
        self.assertEqual(self.prepare(self.data, program=private)["decoder"], "pgzip")
        helper = next(self.bin.glob("decklab-rapidgzip*"))
        replacement = self.root / helper.name
        replacement.write_bytes(b"invalid")
        replacement.chmod(0o755)
        another = archive(b"changed" * 1024)
        self.assertEqual(self.prepare(another, program=private)["decoder"], "pgzip")

    def test_sparse_readback_and_padded_hashes(self):
        # Include both a seek followed by a write and a trailing hole created by truncate.
        payload = (b"abc12345" * (1 << 20) + bytes(12 << 20) +
                   b"12345678" * (1 << 20) + bytes((5 << 20) + 31))
        data = archive(payload)
        result = self.prepare(data, limit=40 << 20)
        self.assertEqual(result["decoder"], self.decoder)
        receipt = json.loads(Path(result["receipt_path"]).read_bytes())
        if MAC_IMPORT:
            self.assertIs(result.get("parallel_readback"), True)
            reused = self.prepare(data, limit=40 << 20)
            self.assertTrue(reused["reused"])
            self.assertNotIn("parallel_readback", reused)
            self.assertNotIn("decoder", reused)
        root = next(item for item in receipt["files"] if item["name"] == "root.img")
        self.assertEqual(root["size"], len(payload))
        self.assertEqual((Path(receipt["root_path"]) / "root.img").read_bytes(), payload)
        digest = hashlib.sha256(payload)
        self.assertEqual(root["sha256"], digest.hexdigest())
        for sector in (512, 4096):
            padded = digest.copy()
            padded.update(bytes(-len(payload) % sector))
            self.assertEqual(root["padded_sha256"][str(sector)], padded.hexdigest())
        # Failure after extraction must never publish the otherwise valid readback.
        self.prepare(data[:-8], limit=40 << 20, success=False)

    def test_invalid_import_never_seals_a_receipt(self):
        for cut in (1, 8, 15):
            with self.subTest(cut=cut):
                self.prepare(self.data[:-cut], success=False)
        for offset in (-8, -4):
            damaged = bytearray(self.data)
            damaged[offset] ^= 1
            self.prepare(damaged, success=False)
        self.prepare(self.data, sha="0" * 64, success=False)
        self.prepare(self.data, limit=4096, success=False)
        self.prepare(archive(self.payload, "../outside"), success=False)
        self.assertFalse((self.root / "outside").exists())

    def test_helper_rejects_all_other_operations_and_formats(self):
        for operation in ("stream-flash", "prepare-directory", "execute", "inspect"):
            self.prepare(self.data, op=operation, success=False)
        for name in ("disk.img.gz", "a.zip", "a.tgz", "a.tar.gz.bak"):
            self.prepare(self.data, name=name, success=False)
