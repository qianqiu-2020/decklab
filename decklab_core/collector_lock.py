"""One collector or offline administrator per runtime data directory."""
import os
from pathlib import Path
import tempfile


class CollectorLock:
    def __init__(self, base, *, native_attachment=False):
        self.path = Path(base) / '.collector-owner.lock'
        self.file = None
        self.native_attachment = native_attachment

    def __enter__(self):
        self.path.parent.mkdir(parents=True, exist_ok=True)
        if os.name == 'nt' and self.native_attachment:
            from .native_registry_windows import open_guard
            try:
                self.file = open_guard(self.path)
            except OSError:
                raise RuntimeError('cannot acquire native collector guard for this runtime data directory') from None
            return self
        try:
            self.file = self._open()
        except PermissionError:
            if os.name == 'nt':
                from .native_registry_windows import guard_sharing_conflict
                if guard_sharing_conflict(self.path):
                    raise RuntimeError('another collector already owns this runtime data directory') from None
            raise
        try:
            if os.name == 'nt':
                import msvcrt
                if self.path.stat().st_size == 0:
                    self.file.write(b'0'); self.file.flush()
                self.file.seek(0)
                msvcrt.locking(self.file.fileno(), msvcrt.LK_NBLCK, 1)
            else:
                import fcntl
                fcntl.flock(self.file.fileno(), fcntl.LOCK_EX | fcntl.LOCK_NB)
        except OSError:
            self.file.close(); self.file = None
            raise RuntimeError('another collector already owns this runtime data directory') from None
        return self

    def _open(self):
        if os.name != 'posix' or os.geteuid() != 0:
            return self.path.open('a+b')
        try:
            return self.path.open('r+b')
        except FileNotFoundError:
            pass
        try:
            owner = (self.path.parent / 'registry.sqlite3').stat()
        except FileNotFoundError:
            owner = self.path.parent.stat()
        if owner.st_uid == 0:
            return self.path.open('a+b')

        # A sudo maintenance command may be first to create this lock. Set
        # its service ownership before publishing it without replacing a peer.
        fd, staged = tempfile.mkstemp(prefix='.collector-lock-', dir=self.path.parent)
        try:
            with os.fdopen(fd, 'r+b') as file:
                os.fchown(file.fileno(), owner.st_uid, owner.st_gid)
                os.fchmod(file.fileno(), 0o600)
                try:
                    os.link(staged, self.path)
                except FileExistsError:
                    pass
            return self.path.open('r+b')
        finally:
            os.unlink(staged)

    def __exit__(self, *_):
        if self.file:
            self.file.close(); self.file = None
