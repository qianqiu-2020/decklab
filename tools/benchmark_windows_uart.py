"""Observe the installed collector's COM reader without opening the serial port."""
import argparse
from contextlib import contextmanager
import ctypes as C
from ctypes import wintypes as W
from dataclasses import dataclass
import json
import re
import sys
import time


PORT = re.compile(r'COM[1-9][0-9]*', re.I)
INSTANCE = re.compile(r'(?:USB|FTDIBUS|PCI|ACPI)\\[A-Z0-9_&.{}+\-]+\\[A-Z0-9_&.{}+\-]+', re.I)
FILE_READ_DATA = 1
HANDLE = W.HANDLE
SIZE = C.c_size_t


@dataclass(frozen=True)
class OpenFile:
    pid: int
    handle: int
    object_id: int


def reader(rows, owners, port_path, describe):
    matches = [row for row in rows if row.pid in owners and describe(row).casefold() == port_path.casefold()]
    if len(matches) != 1 or not matches[0].object_id:
        raise ValueError('expected exactly one identified COM reader in the collector process tree')
    selected = matches[0]
    if [row for row in rows if row.object_id == selected.object_id] != [selected]:
        raise ValueError('the COM reader has a duplicate or inherited read handle')
    return selected


def evidence(api, port, instance, collector, connection, digest):
    """Check the attachment around both system handle snapshots."""
    port = port.upper()
    instance = instance.upper()
    if (not PORT.fullmatch(port) or not INSTANCE.fullmatch(instance) or type(collector) is not int
            or collector <= 4 or not connection or not re.fullmatch(r'[a-f0-9]{64}', digest)):
        raise ValueError('provide a specific COM device, collector, connection and package digest')
    attachment = api.port_path(port, instance)
    parent = api.process_start(collector)
    boot = api.boot_id()
    owners = api.descendants(collector)
    selected = reader(api.file_handles(), owners, attachment, api.describe)
    start = api.process_start(selected.pid)
    rows = api.file_handles()
    if ([row for row in rows if row.object_id == selected.object_id] != [selected]
            or api.port_path(port, instance) != attachment
            or selected.pid not in api.descendants(collector)
            or api.process_start(collector) != parent or api.process_start(selected.pid) != start
            or api.boot_id() != boot or start < parent):
        raise ValueError('COM attachment or reader changed while being inspected')
    # Windows communications resources require exclusive CreateFile access.
    # The handle table additionally rejects shortcuts through a duplicated handle.
    return dict(source='windows-com-handle', pnp_instance_id=instance, com_port=port,
                uart_id=instance, connection_id=connection, pid=selected.pid,
                process_start_id=str(start), collector_pid=collector, collector_start_id=str(parent),
                read_handles=1, share_mode=0, observed_ns=time.monotonic_ns(),
                package_sha256=digest, boot_id=boot)


class HandleEntry(C.Structure):
    _fields_ = [('object', C.c_void_p), ('pid', SIZE), ('handle', SIZE),
                ('access', W.DWORD), ('trace', W.WORD), ('type', W.WORD),
                ('attributes', W.DWORD), ('reserved', W.DWORD)]


class ProcessEntry(C.Structure):
    _fields_ = [('size', W.DWORD), ('usage', W.DWORD), ('pid', W.DWORD), ('heap', SIZE),
                ('module', W.DWORD), ('threads', W.DWORD), ('parent', W.DWORD),
                ('priority', W.LONG), ('flags', W.DWORD), ('exe', W.WCHAR * 260)]


class ObjectName(C.Structure):
    _fields_ = [('size', W.WORD), ('maximum', W.WORD), ('buffer', C.c_void_p)]


class Windows:
    def __init__(self):
        if sys.platform != 'win32' or C.sizeof(SIZE) != 8:
            raise ValueError('this witness requires native 64-bit Python on Windows')
        self.kernel = C.WinDLL('kernel32', use_last_error=True)
        self.nt = C.WinDLL('ntdll')
        self.config = C.WinDLL('cfgmgr32')
        signatures = (
            (self.kernel, 'OpenProcess', HANDLE, (W.DWORD, W.BOOL, W.DWORD)),
            (self.kernel, 'GetCurrentProcess', HANDLE, ()),
            (self.kernel, 'GetCurrentProcessId', W.DWORD, ()),
            (self.kernel, 'CloseHandle', W.BOOL, (HANDLE,)),
            (self.kernel, 'GetProcessTimes', W.BOOL, (HANDLE, *(C.POINTER(W.FILETIME),) * 4)),
            (self.kernel, 'DuplicateHandle', W.BOOL,
             (HANDLE, HANDLE, HANDLE, C.POINTER(HANDLE), W.DWORD, W.BOOL, W.DWORD)),
            (self.kernel, 'GetFileType', W.DWORD, (HANDLE,)),
            (self.kernel, 'QueryDosDeviceW', W.DWORD, (W.LPCWSTR, W.LPWSTR, W.DWORD)),
            (self.kernel, 'CreateToolhelp32Snapshot', HANDLE, (W.DWORD, W.DWORD)),
            (self.kernel, 'Process32FirstW', W.BOOL, (HANDLE, C.POINTER(ProcessEntry))),
            (self.kernel, 'Process32NextW', W.BOOL, (HANDLE, C.POINTER(ProcessEntry))),
            (self.config, 'CM_Locate_DevNodeW', W.DWORD, (C.POINTER(W.DWORD), W.LPCWSTR, W.DWORD)),
            (self.config, 'CM_Get_DevNode_Status', W.DWORD,
             (C.POINTER(W.DWORD), C.POINTER(W.DWORD), W.DWORD, W.DWORD)),
            (self.nt, 'NtQuerySystemInformation', W.LONG,
             (W.DWORD, C.c_void_p, W.DWORD, C.POINTER(W.DWORD))),
            (self.nt, 'NtQueryObject', W.LONG,
             (HANDLE, W.DWORD, C.c_void_p, W.DWORD, C.POINTER(W.DWORD))),
        )
        for dll, name, result, args in signatures:
            function = getattr(dll, name)
            function.argtypes, function.restype = args, result

    @contextmanager
    def handle(self, handle):
        if not handle or handle == C.c_void_p(-1).value:
            raise C.WinError(C.get_last_error())
        try:
            yield handle
        finally:
            self.kernel.CloseHandle(handle)

    def system(self, kind, limit):
        data_size = min(1 << 20, limit)
        size = W.DWORD()
        while data_size <= limit:
            data = C.create_string_buffer(data_size)
            status = self.nt.NtQuerySystemInformation(kind, data, data_size, C.byref(size)) & 0xffffffff
            if status == 0:
                if not size.value or size.value > data_size:
                    raise ValueError('invalid kernel information length')
                return data, size.value
            if status != 0xc0000004:
                raise ValueError(f'Windows kernel information is unavailable ({status:#x})')
            data_size = max(data_size * 2, size.value)
        raise ValueError(f'Windows information class {kind} exceeded the witness limit')

    def boot_id(self):
        data = C.create_string_buffer(48)  # SystemTimeOfDayInformation
        status = self.nt.NtQuerySystemInformation(3, data, len(data), None)
        if status:
            raise ValueError('Windows boot information is unavailable')
        boot = C.c_int64.from_buffer(data).value
        if boot <= 0:
            raise ValueError('invalid Windows boot time')
        return str(boot)

    def process_start(self, pid):
        times = (W.FILETIME * 4)()
        with self.handle(self.kernel.OpenProcess(0x1000, False, pid)) as process:
            if not self.kernel.GetProcessTimes(process, *[C.byref(stamp) for stamp in times]):
                raise C.WinError(C.get_last_error())
        return times[0].dwHighDateTime << 32 | times[0].dwLowDateTime

    def descendants(self, collector):
        parents = {}
        with self.handle(self.kernel.CreateToolhelp32Snapshot(2, 0)) as snapshot:
            item = ProcessEntry(size=C.sizeof(ProcessEntry))
            good = self.kernel.Process32FirstW(snapshot, C.byref(item))
            while good:
                parents[item.pid] = item.parent
                good = self.kernel.Process32NextW(snapshot, C.byref(item))
            if C.get_last_error() != 18 or collector not in parents:
                raise ValueError('Windows process snapshot could not identify the collector')
        owners = {collector}
        while True:
            expanded = owners | {pid for pid, parent in parents.items() if parent in owners}
            if expanded == owners:
                return owners
            owners = expanded

    def port_path(self, port, instance):
        import winreg

        node, status, problem = W.DWORD(), W.DWORD(), W.DWORD()
        if (self.config.CM_Locate_DevNodeW(C.byref(node), instance, 0)
                or self.config.CM_Get_DevNode_Status(C.byref(status), C.byref(problem), node, 0)
                or not status.value & 8):  # DN_STARTED
            raise ValueError('the pinned PnP instance is no longer started')
        registry = 'SYSTEM\\CurrentControlSet\\Enum\\' + instance + '\\Device Parameters'
        with winreg.OpenKey(winreg.HKEY_LOCAL_MACHINE, registry) as key:
            configured, kind = winreg.QueryValueEx(key, 'PortName')
        if kind != winreg.REG_SZ or configured.upper() != port:
            raise ValueError('the pinned PnP instance no longer owns this COM name')
        buf = C.create_unicode_buffer(4096)
        if not self.kernel.QueryDosDeviceW(port, buf, len(buf)):
            raise C.WinError(C.get_last_error())
        if not buf.value.startswith('\\Device\\'):
            raise ValueError('the COM name has no Windows device object mapping')
        return buf.value

    def file_handles(self):
        import msvcrt

        # Learn the OS-specific File type index from this process and a regular file.
        with open(__file__, 'rb') as known:
            pid, handle = self.kernel.GetCurrentProcessId(), msvcrt.get_osfhandle(known.fileno())
            data, length = self.system(64, 64 << 20)  # SystemExtendedHandleInformation
            count, offset = SIZE.from_buffer(data).value, C.sizeof(SIZE) * 2
            if offset + C.sizeof(HandleEntry) * count > length:
                raise ValueError('truncated Windows handle table')
            entries = (HandleEntry * count).from_buffer(data, offset)
            types = {row.type for row in entries if (row.pid, row.handle) == (pid, handle)}
            if len(types) != 1:
                raise ValueError('could not determine the Windows File handle type')
            rows = [OpenFile(row.pid, row.handle, row.object or 0) for row in entries
                    if row.type in types and row.access & FILE_READ_DATA]
        return rows

    def describe(self, row):
        with self.handle(self.kernel.OpenProcess(0x0040, False, row.pid)) as process:
            handle = HANDLE()
            if not self.kernel.DuplicateHandle(process, row.handle, self.kernel.GetCurrentProcess(),
                                               C.byref(handle), 0, False, 2):
                # A transient File handle can disappear between the two OS snapshots.
                error = C.get_last_error()
                if error == 6 and row not in self.file_handles():
                    return ''
                raise C.WinError(error)
            with self.handle(handle.value) as copy:
                if self.kernel.GetFileType(copy) != 2:  # FILE_TYPE_CHAR
                    return ''
                size = W.DWORD()
                buf = C.create_string_buffer(8192)
                status = self.nt.NtQueryObject(copy, 1, buf, len(buf), C.byref(size))
                if status or size.value > len(buf):
                    raise ValueError('cannot determine the object name of a character handle')
                name = ObjectName.from_buffer(buf)
                if not name.size:
                    return ''
                start = C.addressof(buf)
                if (not name.buffer or name.size % 2 or not start <= name.buffer
                        or name.buffer + name.size > start + len(buf)):
                    raise ValueError('invalid Windows character object name')
                return C.string_at(name.buffer, name.size).decode('utf-16-le')


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--com-port', required=True)
    parser.add_argument('--pnp-instance', required=True)
    parser.add_argument('--collector-pid', required=True, type=int)
    parser.add_argument('--connection', required=True)
    parser.add_argument('--package-sha256', required=True)
    args = parser.parse_args()
    try:
        row = evidence(Windows(), args.com_port, args.pnp_instance, args.collector_pid,
                       args.connection, args.package_sha256)
    except (OSError, ValueError) as error:
        parser.exit(1, str(error) + '\n')
    print(json.dumps(row, sort_keys=True))


if __name__ == '__main__':
    main()
