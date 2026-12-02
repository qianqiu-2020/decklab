"""Convert a privileged USB byte sample to generation-checked topology rates."""
import json
import socket
import sys
from threading import Lock
import time

from . import usb_topology


SOCKET = '/run/decklab-usb-throughput.sock'
MAX_REPLY = 256 * 1024
SAMPLE_UNAVAILABLE = {'available': False, 'reason': '当前控制机无法读取 USB 实时速率。'}
lock = Lock()
last_sample = (0, SAMPLE_UNAVAILABLE)


def read_sample():
    with socket.socket(socket.AF_UNIX, socket.SOCK_STREAM) as connection:
        connection.settimeout(4)
        connection.connect(SOCKET)
        with connection.makefile('rb') as stream:
            result = stream.readline(MAX_REPLY + 1)
    if len(result) > MAX_REPLY:
        return {}
    return json.loads(result)


def collect():
    before = {entry.name: current['generation'] for entry in usb_topology.USB_DEVICES.iterdir()
              if (current := usb_topology.usb_device(entry.name))}
    data = read_sample()
    seconds = data.get('seconds')
    if not isinstance(seconds, (int, float)) or not 0.9 <= seconds <= 2:
        return SAMPLE_UNAVAILABLE
    counts = data['counts']
    devices = {}
    for path, generation in before.items():
        if usb_topology.usb_device(path).get('generation') != generation:
            continue
        bus = path.split('-', 1)[0]
        tx, rx = counts.get(f'{bus}:{generation[1]}', (0, 0))
        devices[path] = {'instance': usb_topology.usb_instance(generation),
                         'tx_bytes_per_second': round(tx / seconds), 'rx_bytes_per_second': round(rx / seconds)}
    return {'available': True, 'devices': devices, 'dropped': data['dropped']}


def usb_throughput(manager):
    global last_sample
    if sys.platform not in ('linux', 'win32') or getattr(manager, 'simulated', False) is True:
        return SAMPLE_UNAVAILABLE
    if not lock.acquire(blocking=False):
        return {'available': True, 'pending': True}
    try:
        if time.monotonic() - last_sample[0] < 0.3:
            return last_sample[1]
        try:
            if sys.platform == 'win32':
                from .windows_usb_throughput import collect_windows
                result = collect_windows()
            else:
                result = collect()
        except (OSError, ValueError) as error:
            if sys.platform == 'win32' and getattr(error, 'winerror', None) == 5:
                result = {'available': False, 'reason': 'Windows 实时测速需要管理员或性能日志权限。'}
            else:
                result = SAMPLE_UNAVAILABLE
        last_sample = time.monotonic(), result
        return result
    finally:
        lock.release()
