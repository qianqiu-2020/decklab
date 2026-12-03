"""Bounded HTTP servers for TCP control traffic and the local Unix API."""
import os
import socket
import socketserver
import threading


class _BoundedMixIn:
    daemon_threads = True
    max_workers = 64
    # Queue bursts of local proxy connections while workers are being scheduled.
    request_queue_size = max_workers
    request_timeout = 20.0

    def _init_workers(self):
        self._workers = threading.BoundedSemaphore(self.max_workers)

    def process_request(self, request, client_address):
        if not self._workers.acquire(blocking=False):
            self.shutdown_request(request)
            return
        try:
            request.settimeout(self.request_timeout)
            super().process_request(request, client_address)
        except BaseException:
            self._workers.release()
            self.shutdown_request(request)
            raise

    def process_request_thread(self, request, client_address):
        try:
            super().process_request_thread(request, client_address)
        finally:
            self._workers.release()


class BoundedThreadingTCPServer(_BoundedMixIn, socketserver.ThreadingTCPServer):
    allow_reuse_address = True

    def __init__(self, *args, **kwargs):
        self._init_workers()
        super().__init__(*args, **kwargs)


class WebTCPServer(BoundedThreadingTCPServer):
    """Share one Web listener across IPv4 and IPv6 in all-interface mode."""

    def __init__(self, address, handler):
        host, port = address
        self.bind_host = host
        self.dual_stack = host in ('0.0.0.0', '::') and socket.has_dualstack_ipv6()
        if self.dual_stack:
            host = '::'
        self.address_family = socket.AF_INET6 if ':' in host else socket.AF_INET
        if host == '::' and not self.dual_stack:
            host = '0.0.0.0'
            self.address_family = socket.AF_INET
        super().__init__((host, port), handler)

    def server_bind(self):
        if self.address_family == socket.AF_INET6:
            self.socket.setsockopt(socket.IPPROTO_IPV6, socket.IPV6_V6ONLY, int(not self.dual_stack))
        super().server_bind()


if hasattr(socketserver, 'ThreadingUnixStreamServer'):
    class BoundedThreadingUnixServer(_BoundedMixIn, socketserver.ThreadingUnixStreamServer):
        def __init__(self, path, handler):
            self._init_workers()
            super().__init__(path, handler)
            os.chmod(path, 0o660)
