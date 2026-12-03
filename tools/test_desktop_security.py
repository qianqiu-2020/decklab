"""Reject legacy RDP with the frozen worker, using loopback and dummy credentials."""
import argparse
import base64
import hashlib
import json
import os
from pathlib import Path
import socket
import struct
import subprocess
import sys
import threading
import tempfile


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
        command = [str(executable), 'desktop-worker' if sys.platform == 'win32' else '--desktop-worker']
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
    with socket.socket() as listener, tempfile.TemporaryDirectory(prefix='decklab-vnc-frame-') as folder:
        listener.bind(('127.0.0.1', 0))
        listener.listen(1)
        listener.settimeout(12)
        config = {'provider': 'vnc', 'secret_url': 'vnc+plain://127.0.0.1:%d' % listener.getsockname()[1]}
        environment = {k: v for k, v in os.environ.items() if not k.startswith('DECKLAB_')
                       and k not in ('PYTHONHOME', 'PYTHONPATH')}
        environment['DECKLAB_BASE'] = folder
        command = [str(executable), 'desktop-worker' if sys.platform == 'win32' else '--desktop-worker']
        with subprocess.Popen(command, stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.PIPE,
                              env=environment) as worker:
            try:
                worker.stdin.write((json.dumps({'id': 1, 'config': config}) + '\n' +
                                    json.dumps({'id': 2, 'action': 'screenshot'}) + '\n').encode())
                worker.stdin.flush()
                try:
                    peer, _ = listener.accept()
                except TimeoutError as error:
                    status = worker.poll()
                    if status is None:
                        worker.kill()
                    output, errors = worker.communicate(timeout=3)
                    diagnostic = (output[-2000:] + b'\n' + errors[-2000:]).decode(errors='replace').strip()
                    state = 'still running' if status is None else f'exited with code {status}'
                    raise AssertionError(f'VNC worker did not reach the loopback test peer ({state}).\n{diagnostic}') from error
                with peer, peer.makefile('rb') as received:
                    peer.settimeout(10)
                    peer.sendall(b'RFB 003.008\n')
                    assert received.read(12) == b'RFB 003.008\n'
                    peer.sendall(b'\x01\x01')
                    assert received.read(1) == b'\x01'
                    peer.sendall(bytes(4))
                    assert received.read(1) in (b'\0', b'\x01')
                    name = b'fixture'
                    format_32 = struct.pack('!BBBBHHHBBBxxx', 32, 24, 0, 1, 255, 255, 255, 16, 8, 0)
                    peer.sendall(struct.pack('!HH', 8, 4) + format_32 + struct.pack('!I', len(name)) + name)
                    updates = 0
                    pixel_size = 4
                    while updates < 2:
                        message = received.read(1)
                        if message == b'\x00':  # SetPixelFormat
                            pixel_size = received.read(19)[3] // 8
                        elif message == b'\x02':  # SetEncodings
                            count = int.from_bytes(received.read(3)[1:], 'big')
                            assert len(received.read(4 * count)) == 4 * count
                        elif message == b'\x03':  # FramebufferUpdateRequest
                            received.read(9)
                            rectangle = struct.pack('!HHHHi', 0, 0, 8, 4, 0)
                            peer.sendall(b'\x00\x00\x00\x01' + rectangle + bytes([63]) * (8 * 4 * pixel_size))
                            updates += 1
                        else:
                            raise ValueError('unexpected RFB request: ' + repr(message))
                    output, errors = worker.communicate(timeout=12)
                replies = {msg['id']: msg for line in output.splitlines() if (msg := json.loads(line))['type'] == 'reply'}
                assert replies[1]['ok'] and replies[2]['ok'], errors.decode(errors='replace')[-2000:]
                png = base64.b64decode(replies[2]['png_base64'], validate=True)
                assert png[:8] == b'\x89PNG\r\n\x1a\n' and struct.unpack('!II', png[16:24]) == (8, 4)
                return {'protocol': 'vnc', 'width': 8, 'height': 4, 'png_bytes': len(png)}
            finally:
                if worker.poll() is None:
                    worker.kill()
                    worker.communicate()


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
