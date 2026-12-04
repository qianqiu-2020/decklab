"""Authenticated Web UART input over a simulated station COM write channel."""
from contextlib import contextmanager
import os
import socket
import threading
from types import SimpleNamespace
import unittest
from unittest import mock

from decklab_core import adb_native as native, device as devices, web
from decklab_core.transactions import ConsoleLease
from test_connection_access import api_request, protected_connection


_OPERATION = b'test-operation-1'


def send_frame(sock, channel, payload):
    sock.sendall(native._HEADER.pack(channel, len(payload)) + payload)


def read_input(sock):
    parser = native.NativeAdbTerminal(sock)
    return parser._read_frame()


def challenge(sock, attempt, prefix):
    data = native._COM_CHALLENGE_FIELDS.pack(bytes([attempt]) * 16, attempt, prefix)
    send_frame(sock, native._COM_CHALLENGE, data)
    return data


def receipt(sock, prefix, status):
    send_frame(sock, native._COM_RESULT, native._COM_RECEIPT.pack(_OPERATION, prefix, status))


class GuardedCOMWebTests(unittest.TestCase):
    @contextmanager
    def web_com(self, *, advertised=True, enabled=True):
        client, worker = socket.socketpair()
        with client, worker, protected_connection() as fixture, \
                mock.patch.dict(os.environ, {'DECKLAB_NATIVE_COM_GUARDED_WRITE': str(int(enabled))}), \
                mock.patch.object(devices, 'sys', SimpleNamespace(platform='win32')), \
                mock.patch.object(web, 'sys', SimpleNamespace(platform='win32')), \
                mock.patch.object(native.NativeAdbTerminal, '_connect') as connect:
            client.settimeout(2)
            worker.settimeout(2)
            recorder = mock.Mock(com_guarded_write=advertised, com_endpoint=(41234, 'a' * 64))
            capture = native.NativeComCapture(recorder, 'fixture-worker', 'b' * 64)
            connect.return_value = native.NativeAdbTerminal(client)
            fixture.device.fd = capture
            fixture.send.side_effect = devices.Device.send.__get__(fixture.device)
            with mock.patch.object(capture, 'write', side_effect=len) as old_write, \
                    mock.patch.object(fixture.device, 'record_input', wraps=fixture.device.record_input) as audit:
                yield fixture, worker, connect, old_write, audit
            recorder.close.assert_not_called()
            recorder._sock.shutdown.assert_not_called()

    def request(self, fixture, data='hello', route='/api/session-send', **fields):
        device = fixture.device
        return api_request(fixture.url, route, fixture.owner_token, {
            'key': device.key, 'serial': device.serial, 'sid': 'serial', 'data': data,
            'client_id': 'page-a', **fields,
        })

    def launch(self, function):
        completed = []
        thread = threading.Thread(target=lambda: completed.append(function()), daemon=True)
        thread.start()
        self.addCleanup(thread.join, 3)
        return thread, completed

    def test_support_is_pinned_to_the_worker_that_captured_the_port(self):
        with self.web_com() as (fixture, worker, connect, old_write, audit):
            thread, results = self.launch(lambda: self.request(fixture))
            send_frame(worker, native._READY, _OPERATION)
            self.assertEqual(read_input(worker), (native._INPUT, b'hello'))
            proof = challenge(worker, 1, 0)
            self.assertEqual(read_input(worker), (native._COM_ANSWER, proof + b'\x01'))
            receipt(worker, 5, 0)
            thread.join(3)
            self.assertEqual(results, [(200, {'ok': True, 'error': '', 'key': fixture.device.key})])
            args, kwargs = connect.call_args
            self.assertEqual(args, ('fixture-worker', 'write-com-guarded'))
            self.assertEqual(kwargs['com_endpoint'], (41234, 'a' * 64))
            self.assertEqual(kwargs['com_session'], 'b' * 64)
            connect.assert_called_once()
            old_write.assert_not_called()
            audit.assert_called_once()

    def test_old_worker_or_disabled_host_uses_the_original_write(self):
        for advertised, enabled in ((False, True), (True, False)):
            with self.subTest(advertised=advertised, enabled=enabled):
                with self.web_com(advertised=advertised, enabled=enabled) as (fixture, _, connect, old_write, audit):
                    self.assertEqual(self.request(fixture), (200, {'ok': True, 'error': '', 'key': fixture.device.key}))
                    old_write.assert_called_once_with(b'hello')
                    connect.assert_not_called()
                    audit.assert_called_once()

    def test_unconfirmed_result_is_never_reissued_or_recorded_as_success(self):
        with self.web_com() as (fixture, worker, connect, old_write, audit):
            thread, results = self.launch(lambda: self.request(fixture))
            send_frame(worker, native._READY, _OPERATION)
            self.assertEqual(read_input(worker), (native._INPUT, b'hello'))
            proof = challenge(worker, 1, 0)
            self.assertEqual(read_input(worker), (native._COM_ANSWER, proof + b'\x01'))
            challenge(worker, 2, 2)
            read_input(worker)
            worker.shutdown(socket.SHUT_WR)
            thread.join(3)
            status, body = results[0]
            self.assertEqual((status, body['code'], body['written_bytes'], body['operation_id']),
                             (503, 'com-write-unknown', 2, _OPERATION.hex()))
            connect.assert_called_once()
            old_write.assert_not_called()
            audit.assert_not_called()

    def test_explicit_generation_cancel_interrupts_inflight_authorization(self):
        with self.web_com() as (fixture, worker, connect, old_write, audit):
            waiting, resume = threading.Event(), threading.Event()
            count = 0
            original = ConsoleLease.check

            def check(lease, *, recheck_registry=False):
                nonlocal count
                if recheck_registry:
                    count += 1
                    if count == 3:
                        waiting.set()
                        self.assertTrue(resume.wait(3))
                return original(lease, recheck_registry=recheck_registry)

            with mock.patch.object(ConsoleLease, 'check', check):
                thread, results = self.launch(lambda: self.request(fixture))
                try:
                    send_frame(worker, native._READY, _OPERATION)
                    self.assertEqual(read_input(worker), (native._INPUT, b'hello'))
                    proof = challenge(worker, 1, 0)
                    self.assertEqual(read_input(worker), (native._COM_ANSWER, proof + b'\x01'))
                    challenge(worker, 2, 2)
                    self.assertTrue(waiting.wait(2))
                    lease_id = fixture.device.transactions.snapshot()['id']
                    with mock.patch.object(fixture.device.transactions, 'check_context',
                                           side_effect=AssertionError('cancel entered registry preflight')):
                        status, _ = self.request(fixture, route='/api/operation-cancel', id=lease_id,
                                                 connection_id=fixture.device.connection_id)
                    self.assertEqual(status, 200)
                    self.assertEqual(worker.recv(1), b'')
                    receipt(worker, 2, 2)
                finally:
                    resume.set()
                thread.join(3)
            status, body = results[0]
            self.assertEqual((status, body['code'], body['written_bytes']),
                             (503, 'com-write-cancelled', 2))
            self.assertFalse(fixture.device.stop.is_set())
            connect.assert_called_once()
            old_write.assert_not_called()
            audit.assert_not_called()

    def test_retiring_capture_cancels_before_approval_and_keeps_the_result(self):
        with self.web_com() as (fixture, worker, connect, old_write, audit):
            thread, results = self.launch(lambda: self.request(fixture))
            send_frame(worker, native._READY, _OPERATION)
            self.assertEqual(read_input(worker), (native._INPUT, b'hello'))
            fixture.device.stop_capture()
            self.assertEqual(worker.recv(1), b'')
            receipt(worker, 0, 2)
            thread.join(3)
            status, body = results[0]
            self.assertEqual((status, body['code'], body['written_bytes']),
                             (503, 'com-write-cancelled', 0))
            connect.assert_called_once()
            old_write.assert_not_called()
            audit.assert_not_called()

    def test_invalid_ready_never_sends_input_or_downgrades(self):
        with self.web_com() as (fixture, worker, connect, old_write, audit):
            thread, results = self.launch(lambda: self.request(fixture))
            send_frame(worker, native._READY, b'')
            self.assertEqual(worker.recv(1), b'')
            thread.join(3)
            status, body = results[0]
            self.assertEqual((status, body['code'], body['written_bytes']),
                             (503, 'com-write-not-started', 0))
            connect.assert_called_once()
            old_write.assert_not_called()
            audit.assert_not_called()

    def test_wrong_operation_receipt_cannot_confirm_an_approved_write(self):
        with self.web_com() as (fixture, worker, connect, old_write, audit):
            thread, results = self.launch(lambda: self.request(fixture))
            send_frame(worker, native._READY, _OPERATION)
            self.assertEqual(read_input(worker), (native._INPUT, b'hello'))
            proof = challenge(worker, 1, 0)
            self.assertEqual(read_input(worker), (native._COM_ANSWER, proof + b'\x01'))
            other = native._COM_RECEIPT.pack(bytes(16), 5, 0)
            send_frame(worker, native._COM_RESULT, other)
            thread.join(3)
            status, body = results[0]
            self.assertEqual((status, body['code'], body['written_bytes']),
                             (503, 'com-write-unknown', 0))
            connect.assert_called_once()
            old_write.assert_not_called()
            audit.assert_not_called()
