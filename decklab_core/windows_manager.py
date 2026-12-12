"""Windows collector with a single COM handle for both input and output."""
import hashlib
import re
import threading
import time

import serial
from serial.tools import list_ports

from . import uart_native
from .devices import Manager
from .esphome_detection import windows_candidate
from .tasks import RegistryUnavailable


def port_key(port):
    # USB topology survives COM-number changes.  If Windows cannot expose it,
    # the COM name is the only available temporary attachment anchor.
    location = (getattr(port, 'location', None) or '').strip()
    interface = re.sub(r'\s*\(COM\d+\)', '',
                       (getattr(port, 'interface', None) or '').strip(), flags=re.I)
    return 'usb-' + location + ('-' + interface if interface else '') if location else port.device


def port_identity(port):
    interface = re.sub(r'\s*\(COM\d+\)', '',
                       (getattr(port, 'interface', None) or '').strip(), flags=re.I)
    details = '|'.join(str(value or '') for value in (
        port.vid, port.pid, port.serial_number, port.location,
        interface, port.hwid))
    digest = hashlib.sha256(details.encode()).digest()
    return tuple(int.from_bytes(digest[n:n + 4], 'big') for n in (0, 4, 8))


class WindowsManager(Manager):
    _console_handoff = None

    @staticmethod
    def _handoff_matches(entry, dev, identity):
        # A stable USB topology + adapter identity survives COM renumbering.
        return tuple(entry['identity']) == identity

    def _discover(self):
        found = uart_native.native_windows_snapshot()
        if found is not None:
            return found
        ports = list(list_ports.comports())
        found = uart_native.windows_snapshot(ports)
        return self._legacy_snapshot(ports) if found is None else found

    @staticmethod
    def _legacy_snapshot(ports):
        ports.sort(key=lambda item: item.device)
        found = {}
        keys = [port_key(port) for port in ports]
        for port, base_key in zip(ports, keys):
            # If topology cannot distinguish ports on one adapter, keep *all*
            # of them provisional by COM name instead of arbitrarily pinning one.
            key = port.device if keys.count(base_key) > 1 else base_key
            found[key] = (port.device, port_identity(port))
        return found

    def _matches(self, device):
        try:
            found = self._discover()
        except uart_native.UartDiscoveryError:
            # Verify with fresh SetupAPI evidence while the worker restarts.
            ports = list(list_ports.comports())
            if sum(port.device.upper() == device.dev.upper() for port in ports) != 1:
                return False
            found = self._legacy_snapshot(ports)
        return found.get(device.by_path) == (device.dev, device.identity)

    def release_ports(self, budget=3.0):
        """Free every COM handle quickly, e.g. before the console window closes.

        Cancel pending I/O so each reader can close before the budget expires.
        Native capture owns the socket read side and drains its own final frames.
        """
        self.stopping.set()
        with self.lock:
            if self._console_handoff is None:
                # COM readers mark their devices absent as soon as cancellation
                # completes, before normal shutdown publishes the handoff.
                self._console_handoff = [
                    (entry['device'].connection_id, entry) for entry in super()._handoff_entries()
                    if not entry['device'].stop.is_set()
                ]
            views = [self._board_view(board) for board in self.boards.values()]
            devices = list({id(d): d for d in list(self.devices.values()) + views}.values())
        for device in devices:
            device.stop_capture()
            handle = device.fd
            for cancel in ('cancel_read', 'cancel_write'):
                try:
                    getattr(handle, cancel, lambda: None)()
                except (OSError, serial.SerialException, AttributeError):
                    pass
        deadline = time.monotonic() + budget
        for device in devices:
            thread = device.thread
            if thread is not None and thread is not threading.current_thread():
                thread.join(max(0.0, deadline - time.monotonic()))
        released = 0
        for device in devices:
            handle, thread = device.fd, device.thread
            if (thread is not None and thread.is_alive()
                    and (handle is None or isinstance(handle, uart_native.NativeComCapture))):
                # The native stop signal already releases the COM handle in Go.
                # Leave the socket and log to the thread that may be mid-frame.
                continue
            if handle is not None:
                self._close_reader(device)
            released += 1
            try:
                device.close_log()
            except OSError:
                pass
        return released

    def _handoff_entries(self):
        if self._console_handoff is None:
            return super()._handoff_entries()
        entries = []
        for connection_id, entry in self._console_handoff:
            device = entry['device']
            if (self.devices.get(entry['by_path']) is device and device.connection_id == connection_id
                    and device.serial == entry['serial'] and device.dev == entry['dev']
                    and device.identity == tuple(entry['identity'])
                    and self.armed_paths.get(device.by_path, 0) < time.monotonic()):
                entries.append(dict(entry))
        return entries

    @staticmethod
    def _close_reader(device):
        Manager._close_reader(device, lambda handle: handle.close())

    def _capture(self, device):
        opened = False
        try:
            if device.stop.is_set() or device.capture_paused.is_set() or not self._matches(device):
                return
            try:
                with device.write_lock:
                    if device.stop.is_set() or device.capture_paused.is_set() or not self._matches(device):
                        return
                    profile = device.local_profile
                    with device.cv:
                        device.console_tail = ''
                        device.terminal.reset_input()
                        device.newline = profile.line_ending
                    settings = profile.serial
                    candidate = None
                    if not device.serial:
                        try:
                            candidate = windows_candidate(device.dev, list_ports.comports())
                        except (OSError, serial.SerialException):
                            pass
                    passive_modem = candidate is not None
                    device.fd = uart_native.open_com(device.dev, settings, lambda: self._matches(device),
                                                     passive_modem=passive_modem)
                    if device.fd is None:
                        options = settings.pyserial_options()
                        if passive_modem:
                            options['rtscts'] = False
                            handle = serial.Serial(timeout=0.25, write_timeout=5, **options)
                            handle.dtr = False
                            handle.rts = False
                            handle.port = device.dev
                            handle.open()
                            device.fd = handle
                        else:
                            device.fd = serial.Serial(device.dev, timeout=0.25, write_timeout=5, **options)
                    device.serial_settings = settings
                device.fail_count = 0
                opened = True
                device.capture_event('serial-capture-started')
                device._say('decklab 已接入 %s' % device.dev)
                device.flush_capture_events()
                if not device.serial:
                    device.set_controller_candidate(candidate)
            except (OSError, serial.SerialException) as error:
                device.fail_count += 1
                device._say('打不开 %s: %s' % (device.dev, error))
                return
            while not device.stop.is_set() and not device.capture_paused.is_set():
                handle = device.fd
                if handle is None:
                    break
                try:
                    native = isinstance(handle, uart_native.NativeComCapture)
                    if native:
                        data, _ = handle.receive()
                    else:
                        data = handle.read(min(max(handle.in_waiting, 1), 65536))
                    if data:
                        device.append(data)
                        device.flush_capture_events()
                        device.last_health_check = time.time()
                    elif time.time() - device.last_health_check >= 30:
                        if (not native and not handle.is_open) or not self._matches(device):
                            device._say('%s 串口已断开，等待重新枚举' % device.dev)
                            break
                        device.last_health_check = time.time()
                    device.probe_controller()
                except (OSError, serial.SerialException) as error:
                    if not device.stop.is_set() and not device.capture_paused.is_set():
                        device._say('%s 读取中断: %s' % (device.dev, error))
                    break
        finally:
            device.transactions.interrupt_guarded_write()
            self._close_reader(device)
            if opened:
                device.capture_event('serial-collector-stopped' if self.stopping.is_set()
                                     else 'serial-capture-paused' if device.capture_paused.is_set()
                                     else 'serial-reader-disconnected')
                device.flush_capture_events()
            if not device.capture_paused.is_set() or device.stop.is_set():
                device.stop_capture()
                device.dead = True
                device.present = False
                device.close_log()
                if self.board_registry and device.serial:
                    try:
                        device.record['last_seen'] = self.board_registry.touch(device.serial)
                    except RegistryUnavailable:
                        # The registry monitor owns shutdown and reports the original loss.
                        pass
