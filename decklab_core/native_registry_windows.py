"""Windows-only custody of the private station registry attachment handles."""

import ctypes as C
import msvcrt
import os
import subprocess


HANDLE = C.c_void_p
DWORD = C.c_uint32
BOOL = C.c_int32
INVALID_HANDLE = HANDLE(-1).value
GENERIC_READ_WRITE = 0xC0000000
FILE_READ_ATTRIBUTES = 0x80
SHARE_READ_WRITE_DELETE = 7
ERROR_SHARING_VIOLATION = 32
OPEN_EXISTING = 3
OPEN_ALWAYS = 4
FILE_ATTRIBUTE_NORMAL = 0x80
FILE_FLAG_OPEN_REPARSE_POINT = 0x00200000
FILE_TYPE_DISK = 1
NOT_REGULAR = 0x10 | 0x40 | 0x400  # Directory, device, reparse point.
FILE_ATTRIBUTE_TAG_INFO = 9
FILE_ID_INFO = 18
PROCESS_WATCH = 0x00100000 | 0x1000  # SYNCHRONIZE | PROCESS_QUERY_LIMITED_INFORMATION
DUPLICATE_SAME_ACCESS = 2


class AttributeTag(C.Structure):
    _fields_ = [('attributes', DWORD), ('tag', DWORD)]


class FileIdentity(C.Structure):
    _fields_ = [('volume', C.c_uint64), ('identifier', C.c_ubyte * 16)]


def _kernel():
    dll = C.WinDLL('kernel32', use_last_error=True)
    for name, restype, args in (
        ('CreateFileW', HANDLE, [C.c_wchar_p, DWORD, DWORD, HANDLE, DWORD, DWORD, HANDLE]),
        ('GetFileType', DWORD, [HANDLE]),
        ('GetFileInformationByHandleEx', BOOL, [HANDLE, C.c_int, HANDLE, DWORD]),
        ('GetCurrentProcess', HANDLE, []),
        ('DuplicateHandle', BOOL, [HANDLE, HANDLE, HANDLE, C.POINTER(HANDLE), DWORD, BOOL, DWORD]),
        ('OpenProcess', HANDLE, [DWORD, BOOL, DWORD]),
        ('CloseHandle', BOOL, [HANDLE]),
    ):
        method = getattr(dll, name)
        method.restype, method.argtypes = restype, args
    return dll


def _open(kernel, path, access, share, disposition):
    handle = kernel.CreateFileW(os.fspath(path), access, share, None, disposition,
                                FILE_ATTRIBUTE_NORMAL | FILE_FLAG_OPEN_REPARSE_POINT, None)
    if handle in (None, INVALID_HANDLE):
        raise C.WinError(C.get_last_error())
    return handle


def _identity(kernel, handle):
    if kernel.GetFileType(handle) != FILE_TYPE_DISK:
        raise OSError('the collector guard is not a disk file')
    attributes, identity = AttributeTag(), FileIdentity()
    for kind, result in ((FILE_ATTRIBUTE_TAG_INFO, attributes), (FILE_ID_INFO, identity)):
        if not kernel.GetFileInformationByHandleEx(handle, kind, C.byref(result), C.sizeof(result)):
            raise C.WinError(C.get_last_error())
    if attributes.attributes & NOT_REGULAR or not any(identity.identifier):
        raise OSError('the collector guard is not a regular file with stable identity')
    return identity.volume, bytes(identity.identifier)


def open_guard(path):
    """Acquire the existing collector lock path with exclusive Win32 data access."""
    kernel = _kernel()
    handle = _open(kernel, path, GENERIC_READ_WRITE, 0, OPEN_ALWAYS)
    try:
        _identity(kernel, handle)
        descriptor = msvcrt.open_osfhandle(handle, os.O_RDWR | os.O_BINARY | os.O_NOINHERIT)
    except BaseException:
        kernel.CloseHandle(handle)
        raise
    try:
        return os.fdopen(descriptor, 'r+b')
    except BaseException:
        os.close(descriptor)
        raise


def guard_sharing_conflict(path):
    """Distinguish a Win32 share denial from an ordinary file permission error."""
    kernel = _kernel()
    try:
        handle = _open(kernel, path, GENERIC_READ_WRITE, SHARE_READ_WRITE_DELETE, OPEN_EXISTING)
    except OSError as error:
        return error.winerror == ERROR_SHARING_VIOLATION
    kernel.CloseHandle(handle)
    return False


def guard_matches(file, path):
    """Compare file identities using a metadata-only open compatible with share zero."""
    if file is None or file.closed:
        return False
    kernel = _kernel()
    try:
        held = _identity(kernel, msvcrt.get_osfhandle(file.fileno()))
        observed = _open(kernel, path, FILE_READ_ATTRIBUTES, SHARE_READ_WRITE_DELETE, OPEN_EXISTING)
        try:
            return held == _identity(kernel, observed)
        finally:
            kernel.CloseHandle(observed)
    except (OSError, ValueError):
        return False


def registry_identity(path):
    """Read a stable ID without requesting SQLite data access."""
    kernel = _kernel()
    observed = _open(kernel, path, FILE_READ_ATTRIBUTES, SHARE_READ_WRITE_DELETE, OPEN_EXISTING)
    try:
        return _identity(kernel, observed)
    finally:
        kernel.CloseHandle(observed)


def start_worker(binary, base, guard_file):
    """Transfer only two exact capabilities in the child's explicit handle list."""
    kernel = _kernel()
    process = kernel.GetCurrentProcess()
    guard = HANDLE()
    # Duplicate only for CreateProcess. The original lock is never inheritable.
    if not kernel.DuplicateHandle(process, msvcrt.get_osfhandle(guard_file.fileno()), process, C.byref(guard),
                                 0, True, DUPLICATE_SAME_ACCESS):
        raise C.WinError(C.get_last_error())
    parent_pid = os.getpid()
    watch = None
    try:
        watch = kernel.OpenProcess(PROCESS_WATCH, True, parent_pid)
        if not watch:
            raise C.WinError(C.get_last_error())
        startup = subprocess.STARTUPINFO(lpAttributeList={'handle_list': [guard.value, watch]})
        # The collector must drain writes and release its COM handles after Ctrl+Break.
        # This pipe-controlled worker must stay alive throughout that shutdown.
        child = subprocess.Popen([os.fspath(binary), 'station-registry-service', os.fspath(base)],
                                 stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL,
                                 close_fds=True, startupinfo=startup, creationflags=subprocess.CREATE_NO_WINDOW)
        return child, {'parent_pid': parent_pid, 'guard_handle': guard.value, 'parent_watch': watch}
    finally:
        if watch:
            kernel.CloseHandle(watch)
        kernel.CloseHandle(guard)
