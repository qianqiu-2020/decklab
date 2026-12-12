"""Collision-safe archive staging used by live promotion and offline administration."""
import hashlib
import os
import re
import secrets
import shutil


class ArchiveConflict(ValueError):
    """A staged file would replace an unrelated archive entry."""


def log_kind(name):
    # Older moves prepended connection IDs and collision hashes to session
    # names. Such sessions must never appear in the board's UART history.
    match = re.match(r'^(?:serial-[0-9a-f]{24}-)?(?:[0-9a-f]{12}(?:[0-9a-f]{12})?-)*(ssh|adb)-', name)
    return match[1] if match else 'serial'


def digest(path):
    value = hashlib.sha256()
    with open(path, 'rb') as source:
        for chunk in iter(lambda: source.read(65536), b''):
            value.update(chunk)
    return value.digest()


def same_file(left, right):
    return os.path.getsize(left) == os.path.getsize(right) and digest(left) == digest(right)


def copy_atomic(source, target):
    """Copy one file atomically; identical existing content makes retries harmless."""
    os.makedirs(os.path.dirname(target), exist_ok=True)
    if os.path.lexists(target):
        if os.path.islink(target) or not os.path.isfile(target) or not same_file(source, target):
            raise ArchiveConflict('目标文件已存在且不同，拒绝覆盖: ' + target)
        return False
    temporary = target + '.tmp-' + secrets.token_hex(6)
    try:
        shutil.copyfile(source, temporary)
        os.replace(temporary, target)
        return True
    finally:
        try:
            os.unlink(temporary)
        except FileNotFoundError:
            pass


def _different_log(path, destination):
    # Leave non-regular entries to copy_atomic to reject without reading them.
    return os.path.isfile(destination) and not os.path.islink(destination) and not same_file(path, destination)


def _destination(target, prefix, name):
    legacy = os.path.join(target, prefix + name)
    kind = log_kind(name) + '-'
    if not prefix or prefix.startswith(kind) or os.path.lexists(legacy):
        return legacy
    return os.path.join(target, kind + prefix + name)


def _file_version(path):
    meta = os.stat(path, follow_symlinks=False)
    return meta.st_dev, meta.st_ino, meta.st_size, meta.st_mtime_ns, meta.st_ctime_ns


def _undo_copy(source, destination, created):
    # Writers are paused. Only discard our own unchanged copy if its original
    # still exists. A failed rollback must not hide the database exception.
    try:
        if (os.path.isfile(source) and not os.path.islink(source) and not os.path.islink(destination)
                and _file_version(destination) == created and same_file(source, destination)):
            os.unlink(destination)
    except OSError:
        pass


def stage_logs(source, target, prefix='', *, rollback=None):
    """Stage regular log files without deleting the authoritative source."""
    if source == target or not os.path.isdir(source) or os.path.islink(source):
        return []
    try:
        os.makedirs(target, exist_ok=True)
    except (FileExistsError, NotADirectoryError) as error:
        raise ArchiveConflict('日志归档目录被文件占用') from error
    if os.path.islink(target):
        raise ArchiveConflict('日志归档目录不可为符号链接')
    staged = []
    for name in sorted(os.listdir(source)):
        path = os.path.join(source, name)
        if not name.endswith('.log') or not os.path.isfile(path) or os.path.islink(path):
            continue
        destination = _destination(target, prefix, name)
        if _different_log(path, destination):
            destination = _destination(target, prefix + hashlib.sha256(path.encode()).hexdigest()[:12] + '-', name)
            # A later promotion can reuse the same provisional path and day.
            # Keep the legacy name for retries of the first collision, then
            # distinguish subsequent fragments by content, also retry-safe.
            if _different_log(path, destination):
                destination = _destination(target, prefix + digest(path).hex()[:24] + '-', name)
        if copy_atomic(path, destination) and rollback is not None:
            rollback.callback(_undo_copy, path, destination, _file_version(destination))
        staged.append((path, destination))
    return staged


def finish_staged(staged, sources):
    """Remove sources only after the caller commits its registry transaction."""
    for source, _ in staged:
        try:
            os.unlink(source)
        except FileNotFoundError:
            pass
    removed = 0
    for source in sorted(set(sources), key=lambda path: len(path.split(os.sep)), reverse=True):
        try:
            os.rmdir(source)
            removed += 1
        except OSError:
            pass
    return removed
