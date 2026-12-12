"""Serial archive writer; owns text state but never opens or reads a UART."""
import codecs
from collections import deque
from datetime import datetime
import os
import re
import threading
import time

from .archive import log_kind
from .config import ANSI, DATE_FMT
from .archive_io import open_archive
from .log_archive import STAMP


SERIAL_ARCHIVE = re.compile(r'(?:[0-9a-f]{12}(?:[0-9a-f]{12})?-)*serial-(?:.+-)?(\d{8})\.log')
PREVIEW_TAIL_BYTES = 16 * 1024


def serial_archive(name):
    # Legacy connection-prefixed SSH and ADB sessions also start with serial-.
    return SERIAL_ARCHIVE.fullmatch(name) if log_kind(name) == 'serial' else None


class SerialLog:
    def __init__(self, directory, opener=None):
        self.directory = directory
        self.opener = opener if opener is not None else self.open
        self.log_lock = threading.RLock()
        self.decoder = codecs.getincrementaldecoder('utf-8')('replace')
        self.log_pending = ''
        self.preview_lines = deque(maxlen=3)
        self.preview_at = 0
        self.preview_snapshot = ()
        self.archive_cache = ('', 0, [])
        self.logf = None
        self.logpath = None
        self.log_error = ''

    def open(self):
        with self.log_lock:
            path = os.path.join(self.directory(), 'serial-%s.log' % time.strftime(DATE_FMT))
            if self.logf and self.logpath == path:
                return
            if self.logf:
                self.logf.close()
                self.logf = None
            self.logf = open(path, 'a', encoding='utf-8', buffering=1)
            self.logpath = path
            self.log_error = ''

    def text(self, text):
        with self.log_lock:
            try:
                self.opener()
                stamp = time.strftime('%Y-%m-%d %H:%M:%S')
                for raw in text.split('\n'):
                    line = ANSI.sub('', raw.rstrip('\r').split('\r')[-1]).rstrip()
                    if line:
                        # File-transfer shell echo and SD_DATA responses can contain
                        # whole file chunks. Keep the action visible, not the payload.
                        line = self.without_transfer_payload(line)
                        if line:
                            self.logf.write('%s  %s\n' % (stamp, line))
            except (OSError, ValueError) as error:
                # 磁盘满/目录不可写不能杀死唯一采集线程,内存扇出仍要继续。
                self.log_error = str(error)
                if self.logf:
                    try:
                        self.logf.close()
                    except OSError:
                        pass
                self.logf = None

    def display(self, text):
        """Append presentation text without touching the raw UTF-8 decoder."""
        with self.log_lock:
            if not text:
                return
            self.log_pending += text
            lines = self.log_pending.split('\n')
            self.log_pending = lines.pop()
            self.preview_at = time.time()
            recent = []
            for raw in reversed(lines):
                if line := self.preview_line(raw):
                    recent.append((line, self.preview_at))
                    if len(recent) == 3:
                        break
            self.preview_lines.extend(reversed(recent))
            if lines:
                self.text('\n'.join(lines))
            if len(self.log_pending) > 8192:
                self.text(self.log_pending)
                self.log_pending = ''
            self.update_preview()

    @staticmethod
    def without_transfer_payload(line):
        if ('__decklab_transfer=' in line or '__decklab_transfer_nl=' in line
                or 'eval "$__decklab_transfer"' in line):
            return ''
        line = re.sub(r'(printf %s )[A-Za-z0-9+/=]{80,}( \| base64 -d)', r'\1[base64 omitted]\2', line)
        return re.sub(r'^(SD_DATA=)[A-Za-z0-9+/=]+', r'\1[base64 omitted]', line)

    @staticmethod
    def preview_line(raw):
        line = ANSI.sub('', raw.rstrip('\r').split('\r')[-1]).strip()
        if line == '--- 历史结束 ---' or line.startswith('--- 以下为历史串口日志('):
            return ''
        return SerialLog.without_transfer_payload(line)[:240]

    def update_preview(self):
        lines = list(self.preview_lines)
        if pending := self.preview_line(self.log_pending):
            lines.append((pending, self.preview_at))
        self.preview_snapshot = tuple(lines[-3:])

    def recent_output(self):
        return [{'text': text, 'at': at} for text, at in self.preview_snapshot]

    def archived_output(self, directory):
        cached_path, valid_until, preview = self.archive_cache
        now = time.monotonic()
        if cached_path == directory and valid_until > now:
            return preview
        preview = self._archive_tail(directory)
        self.archive_cache = directory, now + 30, preview
        return preview

    @classmethod
    def _archive_tail(cls, directory):
        candidates = []
        try:
            with os.scandir(directory) as entries:
                for entry in entries:
                    match = serial_archive(entry.name)
                    if not match:
                        continue
                    try:
                        if entry.is_file(follow_symlinks=False):
                            candidates.append((match[1], entry.stat(follow_symlinks=False).st_mtime_ns, entry.path))
                    except OSError:
                        continue
        except OSError:
            return []
        preview = []
        for _, _, path in sorted(candidates, reverse=True)[:4]:
            try:
                with open_archive(path) as source:
                    start = max(0, source.seek(0, os.SEEK_END) - PREVIEW_TAIL_BYTES)
                    source.seek(start)
                    lines = source.read(PREVIEW_TAIL_BYTES).splitlines()
            except OSError:
                continue
            for raw in reversed(lines[bool(start):]):
                if not (stamp := STAMP.match(raw)):
                    continue
                text = cls.preview_line(raw[stamp.end():].decode('utf-8', 'replace'))
                if not text or (text.startswith('*** ') and text.endswith(' ***')):
                    continue
                try:
                    at = datetime.fromisoformat(stamp[1].decode('ascii')).timestamp()
                except (ValueError, OSError, OverflowError):
                    continue
                preview.append({'text': text, 'at': at, 'archived': True})
                if len(preview) == 3:
                    return preview[::-1]
        return preview[::-1]

    def clear_preview(self):
        with self.log_lock:
            self.preview_lines.clear()
            self.preview_at = 0
            self.preview_snapshot = ()

    def consume(self, data, received=True, internal=False):
        with self.log_lock:
            if not received:
                self.text(data.decode('utf-8', 'replace'))
                return None
            text = self.decoder.decode(data)
            if not internal:
                self.display(text)
            return text

    def close(self):
        with self.log_lock:
            self.log_pending += self.decoder.decode(b'', final=True)
            if self.log_pending:
                self.text(self.log_pending)
                if line := self.preview_line(self.log_pending):
                    self.preview_lines.append((line, self.preview_at or time.time()))
            self.log_pending = ''
            self.update_preview()
            self.decoder.reset()
            if self.logf:
                try:
                    self.logf.close()
                except OSError:
                    pass
                self.logf = None
