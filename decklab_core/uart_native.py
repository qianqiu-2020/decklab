"""Collector adapters for bundled UART discovery and capture."""
import atexit
import json
import os
from pathlib import Path
import re
import subprocess
import sys
import threading

from .native_binary import bundled_gateway
from .adb_native import NativeComCapture, NativeUartCapture


MAX_FRAME = 1024 * 1024


class UartDiscoveryError(OSError):
    pass


class UartDiscoveryWorker:
    def __init__(self, max_frame=MAX_FRAME):
        self.max_frame = max_frame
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
        if len(raw) >= self.max_frame:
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
                    line = process.stdout.readline(self.max_frame + 1)
                finally:
                    timer.cancel()
                if len(line) > self.max_frame or not line.endswith(b'\n'):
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
        binary = bundled_gateway()
    except RuntimeError:
        raise UartDiscoveryError('本机设备发现组件不可执行') from None
    if binary is None and (getattr(sys, 'frozen', False) or (Path(__file__).resolve().parents[1] / 'installation.json').is_file()):
        raise UartDiscoveryError('安装目录缺少本机设备发现组件')
    return binary


def open_capture(path, identity, settings):
    binary = station_gateway() if sys.platform.startswith('linux') else None
    return None if binary is None else NativeUartCapture.open(binary, path=path, identity=identity, settings=settings)


def open_com(port, settings, verify, *, passive_modem=False):
    if sys.platform != 'win32' or not re.fullmatch(r'COM[1-9][0-9]{0,7}', port, flags=re.I):
        return None
    try:
        binary = bundled_gateway()
    except RuntimeError:
        return None
    if binary is None:
        return None
    options = {'passive_modem':True} if passive_modem else {}
    return NativeComCapture.open(binary, port=port, settings=settings, verify=verify, **options)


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


def native_windows_snapshot():
    if sys.platform != 'win32':
        return None
    binary = station_gateway()
    if binary is None:
        return None
    result = _worker.request(binary, {'mode': 'windows-enumerate'})
    if 'windows_enumeration' not in result and result.get('error') == 'UART discovery unavailable':
        return None  # Older gateways still project a Python enumeration.
    if result.get('windows_enumeration') is not True or 'error' in result:
        raise UartDiscoveryError('本机设备发现组件未能核实 Windows 串口')
    return _snapshot_ports(result)


def windows_snapshot(ports):
    windows = [{key: str(getattr(port, name, '') or '') for key, name in (
        ('device', 'device'), ('vendor', 'vid'), ('product', 'pid'), ('serial', 'serial_number'),
        ('location', 'location'), ('interface', 'interface'), ('hardware_id', 'hwid'))} for port in ports]
    return _snapshot(mode='windows-snapshot', windows=windows)


def linux_snapshot(directory, preferred):
    return _snapshot(mode='linux-snapshot', directory=os.path.abspath(directory), preferred=list(preferred))


def _native_usb(mode, field, **parameters):
    binary = station_gateway()
    if binary is None:
        return None
    # The topology reads many system properties. Do not hold the UART worker's
    # lock or keep a second Go process resident between diagnostics requests.
    worker = UartDiscoveryWorker(max_frame=8 * MAX_FRAME)
    try:
        result = worker.request(binary, {'mode': mode, **parameters})
    finally:
        worker.close()
    if field not in result and result.get('error') == 'UART discovery unavailable':
        return None  # Older gateways used by a compatible collector.
    observed = result.get(field)
    if ('error' in result or not isinstance(observed, dict)
            or not all(isinstance(observed.get(name), list) for name in ('buses', 'devices'))):
        raise UartDiscoveryError('本机设备发现组件未能读取 USB 拓扑')
    return observed


def native_linux_usb(directory):
    return _native_usb('linux-usb', 'linux_usb', directory=os.path.abspath(directory))


def native_linux_download_ports(directory, usb_port):
    if not sys.platform.startswith('linux'):
        return None
    binary = station_gateway()
    if binary is None:
        return None
    result = _worker.request(binary, {'mode': 'linux-download-ports',
                                     'directory': os.path.abspath(directory), 'usb_port': usb_port})
    if 'download_ports' not in result and result.get('error') == 'UART discovery unavailable':
        return None  # Older gateways used by a compatible collector.
    ports = result.get('download_ports')
    if 'error' in result or not isinstance(ports, list):
        raise UartDiscoveryError('本机设备发现组件未能核实下载口')
    return ports


def native_windows_usb(*, include_protocols):
    if sys.platform != 'win32':
        return None
    return _native_usb('windows-usb', 'windows_usb', usb_protocols=include_protocols)


def linux_matches(directory, key, identity):
    if identity is None:
        return False
    result = _request(mode='linux-match', directory=os.path.abspath(directory), key=key, identity=identity)
    return None if result is None else result['matches']


def choose_board_identity(binary, evidence):
    result = _exchange(binary, {'mode': 'choose-identity', 'identity_evidence': evidence}).get('board_identity')
    if not isinstance(result, dict):
        raise UartDiscoveryError('本机设备组件没有返回板卡身份')
    return result


def reconcile_attachments(binary, observations):
    decisions = {}
    for offset in range(0, len(observations), 64):
        batch = observations[offset:offset + 64]
        result = _exchange(binary, {'mode': 'reconcile-attachments', 'attachments': batch}).get('attachment_plan')
        if not isinstance(result, list) or len(result) != len(batch):
            raise UartDiscoveryError('本机设备组件返回的串口协调记录不完整')
        for evidence, step in zip(batch, result):
            if evidence['found'] is None:
                choices = ('none',)
            elif evidence['existing'] is None:
                choices = ('create',)
            else:
                choices = ('replace', 'reuse')
            if (not isinstance(step, dict) or set(step) != {'key', 'retire', 'next'}
                    or step['key'] != evidence['key'] or type(step['retire']) is not bool
                    or step['retire'] and (evidence['existing'] is None or step['next'] == 'reuse')
                    or step['next'] not in choices):
                raise UartDiscoveryError('本机设备组件返回的串口协调记录无效')
            decisions[step['key']] = (step['retire'], step['next'])
    return decisions


def choose_attachment_archive(binary, evidence):
    choice = _exchange(binary, {'mode': 'choose-attachment-archive', 'archive_evidence': evidence}).get('attachment_archive')
    if choice not in ('previous', 'handoff', 'unidentified'):
        raise UartDiscoveryError('本机设备组件未确认新连接的档案')
    return choice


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
    return None if result is None else _snapshot_ports(result)


def _snapshot_ports(result):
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
