import concurrent.futures
import http.client
import shutil
import socket
import struct
import subprocess
import sys
import tempfile
import time
import unittest
from contextlib import contextmanager
from pathlib import Path


MIRROR = Path(__file__).resolve().parents[1] / "tools" / "benchmark_apt_mirror.pl"
URL = "http://packages.example.test/pool/demo_1%2b1_amd64.deb"
FILENAME = "demo_2%3a1+1_amd64.deb"


@unittest.skipUnless(sys.platform.startswith("linux") and shutil.which("perl"), "requires Linux Perl")
class BenchmarkAptMirrorTest(unittest.TestCase):
    def setUp(self):
        temp_dir = tempfile.TemporaryDirectory()
        self.addCleanup(temp_dir.cleanup)
        self.root = Path(temp_dir.name)
        self.cache = self.root / "cache"
        self.cache.mkdir()
        self.file = self.cache / FILENAME
        self.file.write_bytes(bytes(range(256)) * 16)
        self.receipts = self.root / "receipts"
        self.port_file = self.root / "port"
        self.plan = self.root / "plan"
        self.write_plan()

    def write_plan(self, name=FILENAME, size=4096, url=URL):
        self.plan.write_text(
            "Reading package lists...\n"
            "'file:/tmp/local.deb' local.deb 1234\n"
            f"'{url}' {name} {size} MD5Sum:unused\n",
            encoding="utf-8",
        )

    def command(self, rate=100_000_000):
        return [
            "perl", str(MIRROR), str(self.plan), str(self.cache),
            str(self.port_file), str(self.receipts), str(rate),
        ]

    @contextmanager
    def mirror(self, rate=100_000_000):
        with subprocess.Popen(self.command(rate), stderr=subprocess.PIPE, text=True) as process:
            try:
                deadline = time.monotonic() + 5
                while time.monotonic() < deadline:
                    if process.poll() is not None:
                        self.fail(process.stderr.read())
                    if self.port_file.exists() and self.port_file.stat().st_size:
                        yield int(self.port_file.read_text(encoding="ascii"))
                        return
                    time.sleep(0.01)
                self.fail("mirror did not publish its port")
            finally:
                process.terminate()

    def fetch(self, port, url=URL, method="GET"):
        client = http.client.HTTPConnection("127.0.0.1", port, timeout=12)
        try:
            client.request(method, url)
            response = client.getresponse()
            return response.status, response.read()
        finally:
            client.close()

    def test_proxy_requests_are_limited_to_planned_gets(self):
        with self.mirror() as port:
            self.assertEqual(self.fetch(port, URL.replace("%2b", "+")), (200, self.file.read_bytes()))
            self.assertEqual(self.fetch(port, URL.replace("packages.", "unknown.")), (404, b""))
            self.assertEqual(self.fetch(port, method="POST"), (405, b""))
            self.assertEqual(self.fetch(port, method="HEAD"), (405, b""))
            self.assertEqual(self.receipts.read_text(encoding="ascii"), f"{FILENAME} 4096\n")

    def test_invalid_plan_fails_before_readiness(self):
        target = self.root / "outside.deb"
        target.write_bytes(self.file.read_bytes())
        (self.cache / "link.deb").symlink_to(target)
        for name, size, url in (
            ("../outside.deb", 4096, URL),
            ("link.deb", 4096, URL),
            (FILENAME, 4095, URL),
            ("missing.deb", 4096, URL),
            (FILENAME, 4096, URL.replace("http:", "https:")),
        ):
            with self.subTest(name=name, size=size, url=url):
                self.write_plan(name, size, url)
                failed = subprocess.run(self.command(), capture_output=True, timeout=3)
                self.assertNotEqual(failed.returncode, 0)
                self.assertFalse(self.port_file.exists())
                self.assertFalse(self.receipts.exists())

    def test_rate_covers_all_connections(self):
        with self.mirror(rate=131_072) as port:
            started = time.monotonic()
            with concurrent.futures.ThreadPoolExecutor(max_workers=2) as clients:
                requests = [clients.submit(self.fetch, port) for _ in range(2)]
                for request in requests:
                    self.assertEqual(request.result(), (200, self.file.read_bytes()))
            # 2 * 4096 bytes at 131072 bits per second take at least 0.5 seconds.
            self.assertGreaterEqual(time.monotonic() - started, 0.48)
            self.assertEqual(self.receipts.read_text(encoding="ascii"), f"{FILENAME} 4096\n" * 2)

    def test_incomplete_request_times_out_before_next_client(self):
        with self.mirror() as port, socket.create_connection(("127.0.0.1", port), timeout=12) as stalled:
            stalled.sendall(b"GET / HTTP/1.1\r\n")
            self.assertEqual(self.fetch(port), (200, self.file.read_bytes()))
            self.assertEqual(stalled.recv(1), b"")

    def test_abandoned_transfer_records_only_payload_accepted(self):
        with self.mirror(rate=8192) as port:
            with socket.create_connection(("127.0.0.1", port), timeout=5) as abandoned:
                abandoned.sendall(f"GET {URL} HTTP/1.1\r\n\r\n".encode("ascii"))
                response = b""
                while b"\r\n\r\n" not in response or not response.split(b"\r\n\r\n", 1)[1]:
                    part = abandoned.recv(2048)
                    self.assertTrue(part)
                    response += part
                received = len(response.split(b"\r\n\r\n", 1)[1])
                abandoned.setsockopt(socket.SOL_SOCKET, socket.SO_LINGER, struct.pack("ii", 1, 0))
            # This response is sent after the serialized previous request's receipt.
            self.assertEqual(self.fetch(port, method="HEAD"), (405, b""))
            name, count = self.receipts.read_text(encoding="ascii").split()
            self.assertEqual(name, FILENAME)
            self.assertGreaterEqual(int(count), received)
            self.assertLess(int(count), self.file.stat().st_size)
