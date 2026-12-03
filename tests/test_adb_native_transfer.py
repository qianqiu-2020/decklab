"""Real station gateway and synthetic ADB shell v2 peer, isolated from host ADB."""
from contextlib import ExitStack
import hashlib
import os
from pathlib import Path
from queue import Empty, Queue
import shutil
import socket
import struct
import subprocess
import sys
import tempfile
import threading
import unittest
from unittest.mock import patch

from decklab_core import adb_native
from decklab_core.adb_protocol import read_exact
from decklab_core.binary_file_transfer import BinaryFileTransfer
from decklab_core.file_transfer import TransferError
from decklab_core.tasks import TaskCancelled, TaskError
import test_transfer_shell


ROOT = Path(__file__).resolve().parents[1]
FRAME = struct.Struct('<BI')


class AdbPeer:
    def __init__(self, features):
        self.features = features.encode()
        self.socket = socket.socket()
        self.socket.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
        self.socket.bind(('127.0.0.1', 5037))
        self.socket.listen()
        self.socket.settimeout(.1)
        self.closing = threading.Event()
        self.running = threading.Event()
        self.release_reader = threading.Event()
        self.peer_closed = threading.Event()
        self.shells_started = threading.Semaphore(0)
        self.modes, self.errors = Queue(), Queue()
        self.requests = []
        self.shells = []
        self.prefixes = []
        self.children = []
        self.thread = threading.Thread(target=self.accept, daemon=True)
        self.thread.start()

    def accept(self):
        while not self.closing.is_set():
            try:
                conn, _ = self.socket.accept()
            except TimeoutError:
                continue
            except OSError:
                return
            worker = threading.Thread(target=self.serve, args=(conn,), daemon=True)
            self.children.append(worker)
            worker.start()

    @staticmethod
    def service(conn):
        return read_exact(conn, int(read_exact(conn, 4), 16)).decode()

    def serve(self, conn):
        with conn:
            conn.settimeout(5)
            try:
                request = self.service(conn)
                self.requests.append(request)
                if request == 'host-transport-id:7:features':
                    conn.sendall(b'OKAY' + ('%04x' % len(self.features)).encode() + self.features)
                    return
                assert request == 'host:transport-id:7', request
                conn.sendall(b'OKAY')
                invocation = self.service(conn)
                assert invocation.startswith('shell,v2,') and 'raw:' in invocation, invocation
                wrapper = invocation.split('raw:', 1)[1]
                self.shells.append(wrapper)
                try:
                    mode = self.modes.get_nowait()
                except Empty:
                    mode = 'normal'
                self.shells_started.release()
                if mode == 'blocked-input':
                    conn.setsockopt(socket.SOL_SOCKET, socket.SO_RCVBUF, 4096)
                    conn.sendall(b'OKAY')
                    self.running.set()
                    if self.release_reader.wait(5):
                        self.await_close(conn)
                    return
                conn.sendall(b'OKAY')
                self.run_shell(conn, wrapper, mode)
            except (AssertionError, OSError, ValueError, subprocess.SubprocessError) as error:
                self.errors.put(repr(error))

    def await_close(self, conn):
        try:
            while conn.recv(65536):
                pass
        except ConnectionResetError:
            pass
        self.peer_closed.set()

    def run_shell(self, conn, wrapper, mode):
        lock = threading.Lock()
        prefix = bytearray()

        def send(channel, data):
            if mode == 'lost-receipt':
                return
            with lock:
                conn.sendall(FRAME.pack(channel, len(data)) + data)

        serial = 'REPLACEMENT' if mode == 'replacement' else 'FIXTURE'
        with subprocess.Popen(['/bin/sh', '-c', wrapper], stdin=subprocess.PIPE,
                              stdout=subprocess.PIPE, stderr=subprocess.PIPE,
                              env={**os.environ, 'TEST_BOARD': serial}) as process:
            def input_worker():
                try:
                    with process.stdin:
                        while True:
                            channel, size = FRAME.unpack(read_exact(conn, FRAME.size))
                            assert size <= 1024 * 1024
                            data = read_exact(conn, size)
                            if channel == 4 and not data:
                                return
                            assert channel == 0
                            prefix.extend(data[:65536 - len(prefix)])
                            process.stdin.write(data)
                except (BrokenPipeError, ConnectionError):
                    pass
                except (AssertionError, OSError) as error:
                    self.errors.put(repr(error))

            def output_worker(stream, channel):
                try:
                    while data := stream.read1(65536):
                        send(channel, data)
                except OSError as error:
                    self.errors.put(repr(error))

            stdin = threading.Thread(target=input_worker, daemon=True)
            outputs = [threading.Thread(target=output_worker, args=(stream, channel), daemon=True)
                       for stream, channel in ((process.stdout, 1), (process.stderr, 2))]
            for worker in (stdin, *outputs):
                worker.start()
            try:
                status = process.wait(7)
            except subprocess.TimeoutExpired:
                process.kill()
                raise
            for worker in (stdin, *outputs):
                worker.join(3)
            self.prefixes.append(bytes(prefix))
            send(3, bytes([status]))

    def close(self):
        self.release_reader.set()
        self.closing.set()
        self.socket.close()
        self.thread.join(2)
        for thread in self.children:
            thread.join(3)


def isolated_suite(gateway):
    class TransferTests(unittest.TestCase):
        def setUp(self):
            self.context = ExitStack()
            self.addCleanup(self.context.close)
            fixture = self.fixture = test_transfer_shell.TransferShellTests()
            fixture.setUp()
            self.context.callback(fixture.doCleanups)
            self.context.enter_context(patch('decklab_core.transfer_shell.find_transport',
                                             return_value=('2-1', '7', {'boot_id': fixture.boot_id})))
            self.context.enter_context(patch('decklab_core.adb_transfer_native.bundled_gateway', return_value=gateway))
            self.context.enter_context(patch.dict(os.environ, DECKLAB_NATIVE_ADB_COMMAND='1'))
            station = adb_native.StationAdbWorker()
            self.context.callback(station.close)
            self.context.enter_context(patch.object(adb_native, '_worker', station))

        def peer(self, features='shell_v2,sync_v2'):
            peer = AdbPeer(features)
            self.context.callback(peer.close)
            return peer

        def assert_native(self, peer, count):
            self.assertEqual(peer.requests.count('host-transport-id:7:features'), count)
            self.assertEqual(peer.requests.count('host:transport-id:7'), count)
            self.assertEqual(len(peer.shells), count)
            self.assertFalse((self.fixture.root / 'commands').exists())
            self.assertTrue(peer.errors.empty(), list(peer.errors.queue))

        def test_multistep_upload_download_over_one_verified_transport(self):
            peer = self.peer()
            content = bytes(range(256)) * 5000
            digest = hashlib.sha256(content).hexdigest()
            target = self.fixture.root / 'round-trip.bin'
            with self.fixture.link() as run:
                upload = BinaryFileTransfer(run, self.fixture.check)
                upload.start('upload', str(target), size=len(content))
                upload.write(0, content[:1048576])
                upload.write(1048576, content[1048576:])
                self.assertEqual(upload.finish()['sha256'], digest)
                download = BinaryFileTransfer(run, self.fixture.check)
                download.start('download', str(target))
                got = download.read(0, 1048576) + download.read(1048576, len(content) - 1048576)
                self.assertEqual(download.finish()['sha256'], digest)
            self.assertEqual(got, content)
            self.assertEqual(target.read_bytes(), content)
            self.assert_native(peer, 6)
            self.assertTrue(all('SD_OK=1' not in wrapper for wrapper in peer.shells))

        def test_duplex_binary_stream_over_one_shell(self):
            peer = self.peer()
            content = (bytes(range(256)) + b'\x1eDECKLAB-TRANSFER-data:untrusted\r\n') * 5000
            output = bytearray()
            with self.fixture.link() as run, run.open_stream('cat; printf "diagnostic\\n" >&2', timeout=5) as pipe:
                def read():
                    while data := pipe.read(65536):
                        output.extend(data)
                consumer = threading.Thread(target=read, daemon=True)
                consumer.start()
                for start in range(0, len(content), 130000):
                    pipe.write(content[start:start + 130000])
                pipe.close_input()
                consumer.join(5)
                self.assertFalse(consumer.is_alive())
                pipe.finish()
                self.assertIn(b'diagnostic\n', pipe.stderr_tail)
            self.assertEqual(output, content)
            self.assert_native(peer, 1)

        def test_empty_download_completes_and_replacement_never_receives_a_write(self):
            peer = self.peer()
            empty = self.fixture.root / 'empty.bin'
            empty.touch()
            untouched = self.fixture.root / 'replacement.bin'
            with self.fixture.link() as run:
                download = BinaryFileTransfer(run, self.fixture.check)
                self.assertEqual(download.start('download', str(empty))['size'], 0)
                self.assertEqual(download.finish()['sha256'], hashlib.sha256(b'').hexdigest())
                peer.modes.put('replacement')
                with self.assertRaisesRegex(TaskError, '启动编号已变化'):
                    run('touch ' + str(untouched), 4)
            self.assertFalse(untouched.exists())
            self.assert_native(peer, 4)

        def test_lost_publish_receipt_uses_readback_without_replaying_write(self):
            peer = self.peer()
            content = b'known file fixture'
            target = self.fixture.root / 'publish-once.bin'
            with self.fixture.link() as run:
                upload = BinaryFileTransfer(run, self.fixture.check)
                upload.start('upload', str(target), size=len(content))
                self.assertTrue(peer.shells_started.acquire(timeout=3))  # Prepare staging.
                upload.write(0, content)
                self.assertTrue(peer.shells_started.acquire(timeout=3))  # Stream has selected its mode.
                peer.modes.put('lost-receipt')
                self.assertEqual(upload.finish()['sha256'], hashlib.sha256(content).hexdigest())
            self.assertEqual(target.read_bytes(), content)
            self.assertEqual(sum(prefix.count(b'ln -Tn --') for prefix in peer.prefixes), 1)
            self.assertTrue(any(b'wc -c' in prefix and b'ln -Tn --' not in prefix for prefix in peer.prefixes))
            self.assert_native(peer, 4)

        def test_lost_stream_receipt_never_publishes_and_cleans_owned_staging(self):
            peer = self.peer()
            target = self.fixture.root / 'unpublished.bin'
            untouched = self.fixture.root / 'existing.bin'
            untouched.write_bytes(b'unrelated')
            with self.fixture.link() as run:
                upload = BinaryFileTransfer(run, self.fixture.check)
                upload.start('upload', str(target), size=4)
                peer.modes.put('lost-receipt')
                upload.write(0, b'data')
                with self.assertRaisesRegex(TransferError, '未确认本次操作'):
                    upload.finish()
                self.assertFalse(target.exists())
                self.assertTrue(list(self.fixture.root.glob('.decklab-*.part')))
                upload.abort()
            self.assertFalse(list(self.fixture.root.glob('.decklab-*.part')))
            self.assertEqual(untouched.read_bytes(), b'unrelated')
            self.assertFalse(any(b'ln -Tn --' in prefix for prefix in peer.prefixes))
            self.assert_native(peer, 3)

        def test_cancel_closes_exact_adb_socket_while_peer_stops_reading(self):
            peer = self.peer()
            peer.modes.put('blocked-input')
            stop = threading.Event()

            def check():
                if stop.is_set():
                    raise TaskCancelled('fixture cancel')

            with self.fixture.link() as run, self.assertRaises(TaskCancelled):
                with run.open_stream('cat', timeout=5, check=check) as pipe:
                    self.assertTrue(peer.running.wait(3))
                    timer = threading.Timer(.2, stop.set)
                    timer.start()
                    try:
                        block = bytes(1024 * 1024)
                        while True:
                            pipe.write(block)
                    finally:
                        timer.cancel()
            # The peer deliberately hadn't drained stdin when the worker
            # received the stop request. Draining now must end at EOF.
            peer.release_reader.set()
            self.assertTrue(peer.peer_closed.wait(4))
            self.assert_native(peer, 1)

        def test_no_further_file_step_after_unconfirmed_socket_close(self):
            peer = self.peer()
            peer.modes.put('lost-receipt')
            request = adb_native.NativeAdbTerminal._request

            def lose_stop_ack(binary, operation, **fields):
                transport, channel, data = request(binary, operation, **fields)
                if operation == 'stop-adb-transfer':
                    transport.close()
                    raise ConnectionError('fixture lost stop acknowledgment')
                return transport, channel, data

            with patch.object(adb_native.NativeAdbTerminal, '_request', side_effect=lose_stop_ack), self.fixture.link() as run:
                with self.assertRaisesRegex(TransferError, '未确认本次操作'):
                    run('true', 4)
                with self.assertRaisesRegex(TransferError, '未确认关闭'):
                    run('true', 4)
            self.assert_native(peer, 1)

        def test_legacy_shell_falls_back_before_any_native_command(self):
            peer = self.peer('sync_v2')
            with self.fixture.link() as run:
                self.assertEqual(run('printf legacy', 4), 'legacy')
            self.assertEqual(peer.requests, ['host-transport-id:7:features'])
            self.assertEqual(peer.shells, [])
            self.assertEqual(len((self.fixture.root / 'commands').read_text().splitlines()), 1)

        def test_worker_without_file_stream_capability_keeps_legacy_pipes(self):
            peer = self.peer()
            old = self.fixture.root / 'legacy-gateway'
            old.write_text('#!/usr/bin/env python3\nimport json,sys\n'
                           'print(json.dumps(dict(version=1,port=1,key="a"*64,adb_command=True)),flush=True)\n'
                           'sys.stdin.read()\n')
            old.chmod(0o700)
            with patch('decklab_core.adb_transfer_native.bundled_gateway', return_value=old), self.fixture.link() as run:
                self.assertEqual(run('printf legacy', 4), 'legacy')
            self.assertEqual(peer.requests, [])
            self.assertEqual(len((self.fixture.root / 'commands').read_text().splitlines()), 1)

    return unittest.defaultTestLoader.loadTestsFromTestCase(TransferTests)


def run_in_namespace(gateway, host_namespace):
    if os.readlink('/proc/self/ns/net') == host_namespace or {name for _, name in socket.if_nameindex()} != {'lo'}:
        raise RuntimeError('ADB fixture requires a dedicated network namespace with only loopback')
    result = unittest.TextTestRunner(verbosity=2).run(isolated_suite(Path(gateway)))
    raise SystemExit(0 if result.wasSuccessful() else 1)


@unittest.skipUnless(sys.platform.startswith('linux') and all(shutil.which(tool) for tool in ('go', 'unshare', 'ip')),
                     'native ADB transfer fixture needs a Linux network namespace and Go')
class NativeAdbTransferTests(unittest.TestCase):
    def test_native_gateway_with_an_isolated_adb_peer(self):
        probe = subprocess.run(['unshare', '-Urn', 'true'], capture_output=True, timeout=5)
        if probe.returncode:
            self.skipTest('unprivileged network namespaces are unavailable')
        with tempfile.TemporaryDirectory() as directory:
            gateway = Path(directory) / 'gateway'
            subprocess.run(['go', 'build', '-trimpath', '-o', str(gateway), '.'],
                           cwd=ROOT / 'native/mcp-gateway', check=True)
            code = ('import sys; sys.path.insert(0,"tests"); '
                    'from test_adb_native_transfer import run_in_namespace; run_in_namespace(*sys.argv[1:])')
            result = subprocess.run(['unshare', '-Urn', 'sh', '-c', 'ip link set lo up && exec "$@"', 'sh',
                                     sys.executable, '-c', code, str(gateway), os.readlink('/proc/self/ns/net')],
                                    cwd=ROOT, capture_output=True, text=True, timeout=45)
            self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
