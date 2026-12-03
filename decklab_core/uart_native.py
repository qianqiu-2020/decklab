"""Private UART discovery worker using the bundled Go executable."""
import atexit
import json
import os
import subprocess
import threading

from .native_binary import bundled_gateway


MAX_FRAME = 1024 * 1024


class UartDiscoveryError(OSError):
    pass


class UartDiscoveryWorker:
    def __init__(self):
        self.lock = threading.Lock()
        self.process = None
        self.binary = None

    def _close(self):
        process, self.process, self.binary = self.process, None, None
        if process is None:
            return
        try:
            try:
                process.stdin.close()
            except OSError:
                pass
            try:
                process.wait(timeout=1)
            except subprocess.TimeoutExpired:
                process.kill()
                process.wait(timeout=1)
        finally:
            process.stdout.close()

    def close(self):
        with self.lock:
            self._close()

    def request(self, binary, document):
        raw = json.dumps(document, separators=(',', ':')).encode() + b'\n'
        if len(raw) >= MAX_FRAME:
            raise UartDiscoveryError('本机串口发现请求过大')
        with self.lock:
            try:
                if self.process is None or self.binary != binary or self.process.poll() is not None:
                    self._close()
                    self.process = subprocess.Popen([str(binary), 'station-uart-discovery'], stdin=subprocess.PIPE,
                        stdout=subprocess.PIPE, stderr=subprocess.DEVNULL,
                        creationflags=getattr(subprocess, 'CREATE_NO_WINDOW', 0))
                    self.binary = binary
                process = self.process
                timer = threading.Timer(2, process.kill)
                timer.daemon = True
                timer.start()
                try:
                    process.stdin.write(raw)
                    process.stdin.flush()
                    line = process.stdout.readline(MAX_FRAME + 1)
                finally:
                    timer.cancel()
                if len(line) > MAX_FRAME or not line.endswith(b'\n'):
                    raise ValueError()
                result = json.loads(line.decode('utf-8'))
                if (not isinstance(result, dict) or type(result.get('version')) is not int or result['version'] != 1
                        or type(result.get('matches')) is not bool or not isinstance(result.get('ports'), list)):
                    raise ValueError()
                return result
            except (ValueError, OSError, subprocess.SubprocessError):
                self._close()
                raise UartDiscoveryError('本机串口发现组件没有返回有效结果') from None


_worker = UartDiscoveryWorker()
atexit.register(_worker.close)


def station_gateway():
    try:
        return bundled_gateway()
    except RuntimeError:
        raise UartDiscoveryError('本机设备发现组件不可执行') from None


def _exchange(binary, document):
    result = _worker.request(binary, document)
    if 'error' in result:
        raise UartDiscoveryError('本机设备发现组件未能核实设备')
    return result


def _request(**document):
    binary = station_gateway()
    if binary is None:
        return None
    return _exchange(binary, document)


def windows_snapshot(ports):
    windows = [{key: str(getattr(port, name, '') or '') for key, name in (
        ('device', 'device'), ('vendor', 'vid'), ('product', 'pid'), ('serial', 'serial_number'),
        ('location', 'location'), ('interface', 'interface'), ('hardware_id', 'hwid'))} for port in ports]
    return _snapshot(mode='windows-snapshot', windows=windows)


def linux_snapshot(directory, preferred):
    return _snapshot(mode='linux-snapshot', directory=os.path.abspath(directory), preferred=list(preferred))


def linux_matches(directory, key, identity):
    if identity is None:
        return False
    result = _request(mode='linux-match', directory=os.path.abspath(directory), key=key, identity=identity)
    return None if result is None else result['matches']


def link_snapshots(binary, evidence):
    collected = []
    for offset in range(0, len(evidence), 64):
        batch = evidence[offset:offset + 64]
        result = _exchange(binary, {'mode': 'link-snapshots', 'evidence': batch}).get('links')
        if (not isinstance(result, list) or len(result) != len(batch)
                or any(not isinstance(links, dict) or set(links) != (
                    {'serial'} if row['serial_only'] else {'serial', 'adb', 'fastboot', 'ssh', 'control'})
                       for row, links in zip(batch, result))):
            raise UartDiscoveryError('本机设备发现组件返回的能力范围无效')
        collected.extend(result)
    return collected


def _snapshot(**document):
    result = _request(**document)
    if result is None:
        return None
    found = {}
    for port in result['ports']:
        if not isinstance(port, dict) or set(port) != {'key', 'device', 'identity'}:
            raise UartDiscoveryError('本机串口发现组件返回了无效端口数据')
        key, device, identity = port['key'], port['device'], port['identity']
        if (not isinstance(key, str) or not key or '\x00' in key or not isinstance(device, str) or not device
                or '\x00' in device or not isinstance(identity, list) or len(identity) != 3
                or any(type(value) is not int or not 0 <= value <= 2**64 - 1 for value in identity)):
            raise UartDiscoveryError('本机串口发现组件返回了无效端口数据')
        found[key] = (device, tuple(identity))
    return found
