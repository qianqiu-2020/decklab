"""Report one second of USB completion byte counts without reading payloads."""
from collections import defaultdict
import ctypes
import fcntl
import json
import os
import select
import struct
import time


GET_ARG = struct.Struct('@PPP')
# Linux usbmon binary ABI, using the asm-generic ioctl layout.
MON_GET = (1 << 30) | (GET_ARG.size << 16) | (0x92 << 8) | 6
MON_STATS = (2 << 30) | (8 << 16) | (0x92 << 8) | 3
MON_RING_SIZE = (0x92 << 8) | 4


def count_completion(header, devices):
    kind, _, endpoint, address, bus = struct.unpack_from('=BBBBH', header, 8)
    status, length = struct.unpack_from('=iI', header, 28)
    if kind == ord('C') and status == 0 and length and bus and address > 1:
        devices[f'{bus}:{address}'][bool(endpoint & 0x80)] += length


def sample():
    fd = os.open('/dev/usbmon0', os.O_RDONLY | os.O_NONBLOCK | os.O_CLOEXEC)
    try:
        fcntl.ioctl(fd, MON_RING_SIZE, 512 * 1024)
        header = (ctypes.c_ubyte * 48)()
        # Payload pointer and allocation length are both zero.
        arg = bytearray(GET_ARG.pack(ctypes.addressof(header), 0, 0))
        counts = defaultdict(lambda: [0, 0])
        started = time.monotonic()
        deadline = started + 1
        while (remaining := deadline - time.monotonic()) > 0:
            if not select.select([fd], [], [], remaining)[0]:
                break
            while time.monotonic() < deadline:
                try:
                    fcntl.ioctl(fd, MON_GET, arg)
                except BlockingIOError:
                    break
                count_completion(header, counts)
        seconds = time.monotonic() - started
        stats = bytearray(8)
        fcntl.ioctl(fd, MON_STATS, stats)
        _, dropped = struct.unpack('=II', stats)
        return {'seconds': seconds, 'counts': counts, 'dropped': dropped}
    finally:
        os.close(fd)


if __name__ == '__main__':
    try:
        result = sample()
    except OSError:
        result = {'error': 'unavailable'}
    print(json.dumps(result, separators=(',', ':')))
