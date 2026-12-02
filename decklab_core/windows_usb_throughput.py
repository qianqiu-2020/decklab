"""Measure completed Windows UCX transfers in a short, header-only ETW session."""
from collections import defaultdict
import ctypes as c
import struct
from threading import Thread
import time
import uuid

from .windows_usb_topology import bind, device_interface_id, read_inventory


UCX = uuid.UUID('36da592d-e43a-4e28-af6f-4bc57c5a11e8').bytes_le
COMPLETIONS = {21, 24, 27, 31}


class Sample:
    def __init__(self):
        self.controllers = {}
        self.devices = {}
        self.removed = set()
        self.counts = defaultdict(lambda: [0, 0])

    def add(self, event, version, data):
        if event == 3 and version == 0 and len(data) >= 38:
            # Controller rundown ends in three ANSI strings and a UTF-16 path.
            fields = data[36:].split(b'\0', 3)
            if len(fields) == 4:
                path = fields[3][:len(fields[3]) & ~1].decode('utf-16-le', 'replace').partition('\0')[0]
                self.controllers[struct.unpack_from('<Q', data)[0]] = device_interface_id(path)
        elif event == 5 and version == 0 and len(data) >= 56:
            controller, _, device, _, depth = struct.unpack_from('<QQQII', data)
            ports = struct.unpack_from('<6I', data, 32)[:depth]
            if 1 <= depth <= 6 and all(1 <= port <= 255 for port in ports):
                self.devices[device] = (controller, ports)
        elif event in (14, 15) and len(data) >= 24:
            # Device create/delete mid-sample invalidates that rundown identity.
            self.removed.add(struct.unpack_from('<Q', data, 16)[0])
        elif event in COMPLETIONS and version <= 1:
            header = 42 if event == 31 else 40   # Isochronous events add a USHORT count.
            if len(data) < header + 40 or struct.unpack_from('<I', data, header + 4)[0]:
                return
            flags, length = struct.unpack_from('<II', data, header + 32)
            if event == 31:
                count = struct.unpack_from('<H', data, 40)[0]
                start = header + 140
                if start + 12 * count > len(data) - 4:
                    return
                length = sum(size for _, size, status in struct.iter_unpack(
                    '<III', data[start:start + 12 * count]) if not status)
            controller, device = struct.unpack_from('<QQ', data)
            self.counts[(controller, device)][flags & 1] += length

    def rates(self, before, after, controllers, seconds):
        indexes = {identity: index for index, identity in controllers.items() if identity}
        mapped = {}
        for device, (handle, ports) in self.devices.items():
            bus = indexes.get(self.controllers.get(handle, ''))
            if bus is None or device in self.removed:
                continue
            path = f'{bus}-' + '.'.join(map(str, ports))
            if path not in before or before[path] != after.get(path):
                continue
            tx, rx = self.counts.get((handle, device), (0, 0))
            if path in mapped:
                mapped[path] = {'instance': before[path], 'supported': False}
                continue
            mapped[path] = {'instance': before[path],
                            'tx_bytes_per_second': round(tx / seconds), 'rx_bytes_per_second': round(rx / seconds)}
        for path, instance in before.items():
            if after.get(path) == instance:
                mapped.setdefault(path, {'instance': instance, 'supported': False})
        return mapped


def trace_sample():
    if c.sizeof(c.c_void_p) != 8:
        raise OSError('Windows ETW collector needs x64')
    dll = c.WinDLL('advapi32')
    P, U, Q = c.c_void_p, c.c_uint32, c.c_uint64
    start = bind(dll, 'StartTraceW', U, P, c.c_wchar_p, P)
    stop = bind(dll, 'ControlTraceW', U, Q, c.c_wchar_p, P, U)
    enable = bind(dll, 'EnableTraceEx2', U, Q, P, U, c.c_ubyte, Q, Q, U, P)
    open_trace = bind(dll, 'OpenTraceW', Q, P)
    process = bind(dll, 'ProcessTrace', U, P, U, P, P)
    close = bind(dll, 'CloseTrace', U, Q)

    name = c.create_unicode_buffer('DeckLabUSB-' + uuid.uuid4().hex)
    provider = (c.c_ubyte * 16).from_buffer_copy(UCX)
    # EVENT_TRACE_PROPERTIES and EVENT_TRACE_LOGFILEW layouts from the x64 SDK.
    props = c.create_string_buffer(120 + c.sizeof(name))
    struct.pack_into('<I', props, 0, len(props))           # Wnode.BufferSize
    struct.pack_into('<II', props, 40, 2, 0x20000)        # system clock, WNODE_FLAG_TRACED_GUID
    struct.pack_into('<III', props, 48, 64, 8, 64)          # ETW buffer sizes/counts
    struct.pack_into('<II', props, 64, 0x100, 1)           # real-time mode and 1 s flush
    struct.pack_into('<I', props, 116, 120)                # LoggerNameOffset
    session = Q()
    result = start(c.byref(session), name, props)
    if result:
        raise c.WinError(result)

    sample = Sample()
    callback_failed = []
    @c.WINFUNCTYPE(None, P)
    def receive(record):
        try:
            raw = c.string_at(record, 112)                 # EVENT_RECORD
            if raw[24:40] != UCX or not struct.unpack_from('<H', raw, 4)[0] & 0x40:
                return
            event, version = struct.unpack_from('<HB', raw, 40)
            if event not in (3, 5, 14, 15) and event not in COMPLETIONS:
                return
            length = struct.unpack_from('<H', raw, 86)[0]
            address = struct.unpack_from('<Q', raw, 96)[0]
            if address and length:
                sample.add(event, version, c.string_at(address, length))
        except (ValueError, struct.error):
            callback_failed.append(True)

    handle = None
    stopped = False
    worker = None
    try:
        logfile = c.create_string_buffer(448)
        struct.pack_into('<Q', logfile, 8, c.addressof(name))  # LoggerName
        struct.pack_into('<I', logfile, 28, 0x10000100)        # real-time, EVENT_RECORD
        struct.pack_into('<Q', logfile, 424, c.cast(receive, P).value)
        handle = open_trace(logfile)
        if handle == (1 << 64) - 1:
            handle = None
            raise c.WinError()
        result = enable(session, provider, 1, 5, 0x41, 0, 1200, None)
        if result:
            raise c.WinError(result)
        # Rundown supplies stable controller/interface and device/port mappings.
        result = enable(session, provider, 2, 5, 0x41, 0, 1200, None)
        if result:
            raise c.WinError(result)
        started = time.monotonic()

        def finish():
            nonlocal stopped
            time.sleep(1)
            stopped = not stop(session, name, props, 1)
            if not stopped:
                close(handle)

        worker = Thread(target=finish, daemon=True)
        worker.start()
        result = process(c.byref(Q(handle)), 1, None, None)
        worker.join(2)
        if result or not stopped or callback_failed or not sample.controllers:
            raise OSError('Incomplete Windows USB trace')
        lost = struct.unpack_from('<I', props, 88)[0] + struct.unpack_from('<I', props, 100)[0]
        return sample, time.monotonic() - started, lost
    finally:
        if worker is not None and worker.is_alive():
            worker.join(2)
        if not stopped:
            stop(session, name, props, 1)
        if handle is not None:
            close(handle)


def collect_windows():
    _, before, _, controllers = read_inventory()
    sample, seconds, lost = trace_sample()
    _, after, _, final_controllers = read_inventory()
    if final_controllers != controllers:
        return {'available': True, 'devices': {}, 'dropped': 1}
    instances = lambda nodes: {path: node['instance'] for path, (node, _) in nodes.items()}
    return {'available': True, 'devices': sample.rates(instances(before), instances(after), controllers, seconds),
            'dropped': lost}
