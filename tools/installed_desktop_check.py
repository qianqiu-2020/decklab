"""Verify a packaged VNC worker against a loopback framebuffer, without a board or system VNC libraries."""
import argparse
import base64
import json
import json
import socket
import struct
import subprocess
import sys
import threading
import zlib
from pathlib import Path


WIDTH, HEIGHT = 640, 360
COLOR = (48, 144, 224)


def gray_fixture(level, width=16, height=16):
    def chunk(kind, data):
        return (struct.pack('>I', len(data)) + kind + data
                + struct.pack('>I', zlib.crc32(kind + data)))

    header = struct.pack('>2I5B', width, height, 8, 0, 0, 0, 0)
    rows = (b'\0' + bytes([level]) * width) * height
    return (b'\x89PNG\r\n\x1a\n' + chunk(b'IHDR', header)
            + chunk(b'IDAT', zlib.compress(rows)) + chunk(b'IEND', b''))


def check_pixel_executable(executable):
    def framed(data):
        return struct.pack('!I', len(data)) + data

    dark, bright = framed(gray_fixture(0)), framed(gray_fixture(255))
    checks = [
        (['nonblack'], dark, 0), (['nonblack'], bright, 1),
        (['prompt-changed', '0.25'], dark + bright, True),
        (['prompt-changed', '0.25', 'identical'], bright, False),
        (['nonblack'], framed(gray_fixture(0, 3840, 2160)), 0),
        (['nonblack'], framed(gray_fixture(0, 3840, 2161)), None),
        (['nonblack'], struct.pack('!I', (64 << 20) + 1), None),
        (['nonblack'], framed(b'invalid PNG bytes' * 5), None),
        (['prompt-changed', '0.25'], dark, None),
    ]
    for args, request, expected in checks:
        result = subprocess.run([str(executable), '--check-visual-frame', *args], input=request,
                                stdout=subprocess.PIPE, stderr=subprocess.PIPE, timeout=20)
        if expected is None:
            assert result.returncode != 0 and not result.stdout, args
        else:
            result.check_returncode()
            assert json.loads(result.stdout) == expected, args
    return len(checks)


def check_pixel_assertions(code):
    sys.path.insert(0, str(code.resolve()))
    from decklab_core import visual_frames
    assert visual_frames.bundled_gateway() is not None, 'installed pixel checks need the packaged executable'

    dark, bright = gray_fixture(0), gray_fixture(255)
    assert visual_frames.nonblack(dark) == 0 and visual_frames.nonblack(bright) == 1
    assert visual_frames.prompt_changed(dark, bright, 0.25)
    assert not visual_frames.prompt_changed(bright, bright, 0.25)
    print('PASS: installed native login and desktop pixel assertions')


def serve(listener):
    with listener.accept()[0] as connection, connection.makefile('rb') as reader:
        connection.settimeout(12)
        def read(size):
            data = reader.read(size)
            if len(data) != size:
                raise EOFError
            return data
        connection.sendall(b'RFB 003.008\n')
        version = read(12)
        if version == b'RFB 003.003\n':
            connection.sendall(struct.pack('>I', 1))
        else:
            connection.sendall(b'\x01\x01')
            assert read(1) == b'\x01'
            connection.sendall(bytes(4))
        read(1)
        pixel_format = struct.Struct('>BBBBHHHBBBxxx')
        format_data = pixel_format.pack(32, 24, 0, 1, 255, 255, 255, 16, 8, 0)
        connection.sendall(struct.pack('>HH', WIDTH, HEIGHT) + format_data + struct.pack('>I', 7) + b'DeckLab')
        while True:
            message = read(1)[0]
            if message == 0:
                read(3)
                format_data = read(16)
            elif message == 2:
                _, count = struct.unpack('>BH', read(3))
                read(4 * count)
            elif message == 3:
                read(9)
                bits, _, big_endian, _, *channels = pixel_format.unpack(format_data)
                maximum, shifts = channels[:3], channels[3:]
                pixel = sum((value * limit // 255) << shift for value, limit, shift in zip(COLOR, maximum, shifts))
                sample = pixel.to_bytes(bits // 8, 'big' if big_endian else 'little')
                header = struct.pack('>BBHHHHHi', 0, 0, 1, 0, 0, WIDTH, HEIGHT, 0)
                connection.sendall(header + sample * WIDTH * HEIGHT)
            else:
                raise AssertionError('unexpected VNC client message: %s' % message)


def native_screenshot(executable, config):
    with subprocess.Popen([str(executable), '--desktop-worker'], stdin=subprocess.PIPE,
                          stdout=subprocess.PIPE) as worker:
        try:
            for number, body in enumerate(({'config': config}, {'action': 'screenshot'}), 1):
                worker.stdin.write(json.dumps(dict(body, id=number)).encode() + b'\n')
                worker.stdin.flush()
                for line in worker.stdout:
                    result = json.loads(line)
                    if result.get('type') == 'reply':
                        assert result['id'] == number and result['ok'] is True
                        break
                else:
                    raise AssertionError('native desktop worker closed before replying')
            worker.stdin.close()
            assert worker.wait(timeout=10) == 0
            return base64.b64decode(result['png_base64'], validate=True)
        finally:
            if worker.poll() is None:
                worker.kill()


def check(code, native_worker=None):
    with socket.socket() as listener:
        listener.bind(('127.0.0.1', 0))
        listener.listen(1)
        listener.settimeout(16)
        problems = []
        def peer():
            try:
                serve(listener)
            except EOFError:
                pass
            except Exception as error:
                problems.append(error)
        thread = threading.Thread(target=peer, daemon=True)
        thread.start()
        config = {'provider': 'vnc', 'secret_url': 'vnc+plain://127.0.0.1:%d' % listener.getsockname()[1]}
        if native_worker:
            assert native_worker == code.resolve() / 'desktop-worker/decklab-mcp-worker'
            payload = native_screenshot(native_worker, config)
        else:
            sys.path.insert(0, str(code.resolve()))
            from decklab_core.desktop_providers import DesktopWorker
            worker = DesktopWorker(config)
            try:
                expected = code.resolve() / 'mcp-runtime/decklab-mcp-worker'
                assert Path(worker.process.args[0]) == expected, worker.process.args
                payload = base64.b64decode(worker.screenshot()['png_base64'], validate=True)
            finally:
                worker.close()
        thread.join(5)
        assert not thread.is_alive() and not problems, problems
    assert payload.startswith(b'\x89PNG\r\n\x1a\n')
    assert struct.unpack('>II', payload[16:24]) == (WIDTH, HEIGHT)
    offset, compressed = 8, bytearray()
    while offset + 12 <= len(payload):
        size = int.from_bytes(payload[offset:offset + 4], 'big')
        if payload[offset + 4:offset + 8] == b'IDAT':
            compressed.extend(payload[offset + 8:offset + 8 + size])
        offset += size + 12
    if zlib.decompress(compressed)[1:4] != bytes(COLOR):
        raise AssertionError('VNC screenshot differs from the synthetic framebuffer')
    print(f'PASS: packaged VNC worker returned {WIDTH} x {HEIGHT} PNG, first pixel RGB {COLOR}')


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--code-root', type=Path, default=Path('/usr/lib/decklab'))
    parser.add_argument('--native-pixels', type=Path, help='check this installed gateway executable only')
    parser.add_argument('--native-worker', type=Path, help='check the installed Go desktop worker directly')
    parser.add_argument('--pixels-only', action='store_true')
    options = parser.parse_args()
    if options.native_worker and (options.native_pixels or options.pixels_only):
        parser.error('--native-worker checks VNC separately from pixel assertions')
    if options.native_pixels:
        count = check_pixel_executable(options.native_pixels.resolve())
        print(f'PASS: {count} installed screenshot assertions and frame bounds')
        raise SystemExit(0)
    if not options.native_worker:
        check_pixel_assertions(options.code_root)
    if not options.pixels_only:
        check(options.code_root, options.native_worker)
