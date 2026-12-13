"""Reject legacy RDP with the packaged worker, using loopback and dummy credentials."""
import argparse
import base64
import hashlib
import json
import os
from pathlib import Path
import queue
import socket
import struct
import subprocess
import sys
import threading
import tempfile
import time

# This check also runs from /tmp in a disconnected native installation.
DESKTOP_WORKER_REQUEST_TIMEOUT = 28


def worker_command(executable):
    if sys.platform != 'win32':
        return [str(executable), '--desktop-worker']
    root = executable.parent
    layout = root / 'installation.json'
    if layout.is_file() and json.loads(layout.read_text(encoding='utf-8-sig')).get('web_runtime') == 'go-v1':
        for parent in (root, root / 'desktop-component'):
            worker = parent / '_internal/desktop-runtime/worker/decklab-mcp-worker.exe'
            if worker.is_file() and not worker.is_symlink():
                return [str(worker), '--desktop-worker']
        raise ValueError('Installed native desktop worker is missing')
    return [str(executable), 'desktop-worker']


def read_packet(connection):
    data = b''
    while len(data) < 4:
        part = connection.recv(4 - len(data))
        if not part:
            return data
        data += part
    if data[:2] != b'\x03\0':
        return data
    length = int.from_bytes(data[2:4], 'big')
    if not 4 <= length <= 65535:
        raise ValueError('invalid test-peer packet length')
    while len(data) < length:
        part = connection.recv(length - len(data))
        if not part:
            break
        data += part
    return data


def probe(executable, pinned, negotiation):
    # X.224 Connection Confirm, either selecting standard RDP (0), or omitting
    # negotiation data as old servers do. No MCS reply or certificate is sent.
    reply = bytes.fromhex('030000130ed000001234000200080000000000' if negotiation
                          else '0300000b06d00000123400')
    finished = threading.Event()
    connections, errors = [], []
    with tempfile.TemporaryDirectory(prefix='decklab-rdp-security-') as directory, socket.socket() as listener:
        listener.bind(('127.0.0.1', 0))
        listener.listen(3)
        listener.settimeout(.2)
        port = listener.getsockname()[1]
        def serve():
            try:
                while not finished.is_set():
                    try:
                        connection, _ = listener.accept()
                    except socket.timeout:
                        continue
                    with connection:
                        connection.settimeout(2)
                        first = read_packet(connection)
                        connection.sendall(reply)
                        try:
                            following = read_packet(connection)
                        except (socket.timeout, ConnectionResetError):
                            following = b''
                        connections.append({'request_bytes': len(first),
                            'next_packet_bytes': len(following),
                            'next_packet_prefix': following[:16].hex(),
                            'legacy_mcs': following[7:9] == b'\x7f\x65'})
            except Exception as error:
                errors.append(type(error).__name__)
        thread = threading.Thread(target=serve, daemon=True)
        thread.start()
        config = {'provider': 'rdp', 'engine': 'freerdp', 'width': 1280, 'height': 800,
                  'secret_url': 'rdp+ntlm-password://probe-user:dummy-only@127.0.0.1:' + str(port)}
        if pinned:
            config['certificate_sha256'] = '00' * 32
        environment = {key: value for key, value in os.environ.items()
                       if not key.startswith('DECKLAB_') and key not in ('PYTHONPATH', 'PYTHONHOME')}
        environment['DECKLAB_BASE'] = directory
        command = worker_command(executable)
        process = subprocess.Popen(command, env=environment,
            stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.PIPE)
        try:
            output, _ = process.communicate((json.dumps({'id': 1, 'config': config}) + '\n').encode(), timeout=15)
        finally:
            if process.poll() is None:
                process.kill()
                process.communicate()
            finished.set()
            thread.join(3)
        assert not thread.is_alive() and not errors, errors
        assert process.returncode == 0, 'worker failed instead of rejecting the peer'
        response = json.loads(output.decode('utf-8').strip())
        assert response.get('id') == 1 and response.get('ok') is False and response.get('error'), response
        assert connections, 'no native connection occurred; missing SDK must not pass this test'
        assert all(row['request_bytes'] >= 11 for row in connections), connections
        assert not any(row['legacy_mcs'] for row in connections), 'legacy RDP bypassed certificate policy: ' + json.dumps(connections)
        return {'pinned': pinned, 'negotiation_data': negotiation,
                'connections': connections, 'legacy_rejected': True}


def vnc_frame(executable):
    """Exercise the optional RFB client and PNG encoding with a tiny raw framebuffer."""
    with (socket.socket() as listener, tempfile.TemporaryDirectory(prefix='decklab-vnc-frame-') as folder,
          tempfile.TemporaryFile() as stderr):
        listener.bind(('127.0.0.1', 0))
        listener.listen(1)
        config = {'provider': 'vnc', 'secret_url': 'vnc+plain://127.0.0.1:%d' % listener.getsockname()[1]}
        environment = {k: v for k, v in os.environ.items() if not k.startswith('DECKLAB_')
                       and k not in ('PYTHONHOME', 'PYTHONPATH')}
        environment['DECKLAB_BASE'] = folder
        command = worker_command(executable)
        started = time.monotonic()
        deadline = started + DESKTOP_WORKER_REQUEST_TIMEOUT
        phase = 'TCP connection'
        replies = queue.Queue()
        last_output = b''
        pixel_size = 4

        def remaining():
            delay = deadline - time.monotonic()
            if delay <= 0:
                raise TimeoutError('desktop worker request deadline expired')
            return delay

        def receive(size):
            result = bytearray()
            while len(result) < size:
                peer.settimeout(remaining())
                block = peer.recv(size - len(result))
                if not block:
                    raise ConnectionError('RFB peer closed during the test')
                result.extend(block)
            return bytes(result)

        def send(data):
            peer.settimeout(remaining())
            peer.sendall(data)

        def send_frame():
            nonlocal pixel_size
            while True:
                message = receive(1)
                if message == b'\x00':  # SetPixelFormat
                    pixel_size = receive(19)[3] // 8
                elif message == b'\x02':  # SetEncodings
                    receive(4 * int.from_bytes(receive(3)[1:], 'big'))
                elif message == b'\x03':  # FramebufferUpdateRequest
                    receive(9)
                    rectangle = struct.pack('!HHHHi', 0, 0, 8, 4, 0)
                    send(b'\x00\x00\x00\x01' + rectangle + bytes([63]) * (8 * 4 * pixel_size))
                    return
                else:
                    raise ValueError('unexpected RFB request: ' + repr(message))

        def read_replies():
            nonlocal last_output
            try:
                for line in worker.stdout:
                    last_output = line[-2000:]
                    reply = json.loads(line)
                    if reply.get('type') == 'reply':
                        replies.put(reply)
            except (OSError, ValueError, AttributeError) as error:
                replies.put(error)
            finally:
                replies.put(None)

        def request(value):
            worker.stdin.write(json.dumps(value).encode() + b'\n')
            worker.stdin.flush()

        def read_reply(identifier):
            try:
                reply = replies.get(timeout=remaining())
            except queue.Empty as error:
                raise TimeoutError('desktop worker reply timed out') from error
            remaining()
            if isinstance(reply, Exception):
                raise reply
            if not reply or reply.get('id') != identifier or reply.get('ok') is not True:
                raise ValueError(f'invalid desktop worker reply to request {identifier}: {reply!r}')
            return reply

        with subprocess.Popen(command, stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=stderr,
                              env=environment) as worker:
            reader = threading.Thread(target=read_replies, daemon=True)
            reader.start()
            try:
                request({'id': 1, 'config': config})
                listener.settimeout(remaining())
                peer, _ = listener.accept()
                tcp_ms = round((time.monotonic() - started) * 1000)
                phase = 'RFB configuration and worker reply'
                with peer:
                    send(b'RFB 003.008\n')
                    assert receive(12) == b'RFB 003.008\n'
                    send(b'\x01\x01')
                    assert receive(1) == b'\x01'
                    send(bytes(4))
                    assert receive(1) in (b'\0', b'\x01')
                    name = b'fixture'
                    format_32 = struct.pack('!BBBBHHHBBBxxx', 32, 24, 0, 1, 255, 255, 255, 16, 8, 0)
                    send(struct.pack('!HH', 8, 4) + format_32 + struct.pack('!I', len(name)) + name)
                    send_frame()
                    read_reply(1)
                    configured = time.monotonic()

                    phase = 'screenshot and PNG'
                    deadline = configured + DESKTOP_WORKER_REQUEST_TIMEOUT
                    request({'id': 2, 'action': 'screenshot'})
                    send_frame()
                    png = base64.b64decode(read_reply(2)['png_base64'], validate=True)
                    assert png[:8] == b'\x89PNG\r\n\x1a\n' and struct.unpack('!II', png[16:24]) == (8, 4)
                    screenshot_ms = round((time.monotonic() - configured) * 1000)
                    worker.stdin.close()
                    assert worker.wait(timeout=12) == 0
                return {'protocol': 'vnc', 'width': 8, 'height': 4, 'png_bytes': len(png),
                        'request_timeout_seconds': DESKTOP_WORKER_REQUEST_TIMEOUT, 'tcp_connect_ms': tcp_ms,
                        'config_reply_ms': round((configured - started) * 1000), 'screenshot_ms': screenshot_ms}
            except Exception as error:
                status = worker.poll()
                if status is None:
                    worker.kill()
                worker.wait(timeout=3)
                reader.join(timeout=1)
                stderr.seek(max(0, stderr.seek(0, os.SEEK_END) - 2000))
                diagnostic = (last_output + b'\n' + stderr.read()).decode(errors='replace').strip()
                state = 'still running' if status is None else f'exited with code {status}'
                elapsed = time.monotonic() - started
                raise AssertionError(f'VNC {phase} failed after {elapsed:.3f}s ({state}): {error}.\n{diagnostic}') from error
            finally:
                if worker.poll() is None:
                    worker.kill()
                    worker.wait(timeout=3)
                reader.join(timeout=1)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--executable', type=Path, required=True)
    parser.add_argument('--receipt', type=Path)
    args = parser.parse_args()
    executable = args.executable.resolve()
    record = {'scope': 'frozen desktop worker; loopback dummy peer, no target or graphical input',
              'executable_sha256': hashlib.sha256(executable.read_bytes()).hexdigest(),
              'vnc': vnc_frame(executable),
              'cases': [probe(executable, pinned, negotiation)
                        for pinned in (True, False) for negotiation in (True, False)]}
    if args.receipt:
        args.receipt.write_text(json.dumps(record, indent=2) + '\n')
    print(json.dumps(record))


if __name__ == '__main__':
    main()
