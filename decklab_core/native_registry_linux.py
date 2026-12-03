"""Pass only the Linux collector's flock and exact process lifetime to Go."""

import os
import stat
import subprocess


def guard_matches(file, path):
    current = path.stat(follow_symlinks=False)
    return stat.S_ISREG(current.st_mode) and os.path.samestat(os.fstat(file.fileno()), current)


def start_worker(binary, base, guard_file):
    guard = guard_file.fileno()
    parent = os.getpid()
    if not hasattr(os, 'pidfd_open'):
        raise OSError('native registry requires Linux pidfd support')
    watch = os.pidfd_open(parent)
    try:
        process = subprocess.Popen([str(binary), 'station-registry-service', str(base)],
                                   stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL,
                                   close_fds=True, pass_fds=(guard, watch))
        return process, {'parent_pid': parent, 'guard_handle': guard, 'parent_watch': watch}
    finally:
        os.close(watch)
