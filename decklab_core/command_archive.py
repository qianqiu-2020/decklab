"""Index commands echoed after a recognised shell prompt in retained archives."""
from collections import Counter
from datetime import datetime
import os
import re
import threading

from .archive_io import open_archive
from .log_archive import ANSI


_PROMPT = re.compile(
    r'^(?:(\d{4}-\d\d-\d\d \d\d:\d\d:\d\d)  )?'
    r'((?:[\w.-]+@[^\s]+[#$%]|[\w.-]+:[^\s]*[ \t]?[#$]|[~/.][\w./~-]*[ \t]?[#$]|\$|#|=>))'
    r'[ \t]([^\s].*)$')
_PROMPT_HINT = re.compile(br'[#$%][ \t]|=>[ \t]')
_SECRET = re.compile(
    r'(?i)(?:\b(?:password|passwd|passphrase|token|secret|api[_-]?key)\s*[:=]'
    r'|--(?:password|passwd|passphrase|token|secret|api[_-]?key)(?:\s|=|$)'
    r'|\b(?:authorization\s*:\s*(?:bearer|basic)|sshpass\s+-p)\b'
    r'|://[^/@\s:]+:[^/@\s]+@)')
_INTERNAL = re.compile(
    r'__(?:sd_|decklab_)|\bSERIALD_(?:BEGIN|END)\b', re.I)
_TERMINAL_SETUP = re.compile(
    r"^(?:stty echoctl(?: -ixon -ixoff)? rows \d+ cols \d+ && printf '\\033\[8;"
    r'|if command -v infocmp >/dev/null 2>&1 && infocmp xterm-256color\b)')
_SHELL_DELIMITERS = {'{', '}', '(', ')', 'then', 'do', 'else', 'fi', 'done', 'esac', ';;'}


def reusable_command(text):
    return (bool(text) and len(text.encode('utf-8')) <= 2048
            and not any(ord(char) < 32 and char != '\t' for char in text)
            and not _SECRET.search(text)
            and not _INTERNAL.search(text)
            and not _TERMINAL_SETUP.match(text)
            and text.strip() not in _SHELL_DELIMITERS)


def _command_line(raw, name, kind, offset, day):
    if len(raw) > 8192 or not _PROMPT_HINT.search(raw):
        return None
    text = ANSI.sub('', raw.decode('utf-8', 'replace')).rstrip('\r\n')
    match = _PROMPT.match(text)
    if not match:
        return None
    stamp, prompt, command = match.groups()
    command = command.rstrip()
    if _PROMPT.match(command) or not reusable_command(command):
        return None
    return {'command': command, 'prompt': prompt, 'at': stamp or day,
            'file': name, 'off': offset, 'kind': kind}


class CommandArchive:
    def __init__(self):
        self._lock = threading.Lock()
        self._cache = {}

    def _read_one(self, path, file):
        stat = os.stat(path)
        fingerprint = (stat.st_dev, stat.st_ino, stat.st_size, stat.st_mtime_ns)
        cached = self._cache.get(path)
        if cached and cached[0] == fingerprint:
            return cached[2]
        growing = cached and fingerprint[:2] == cached[0][:2] and fingerprint[2] > cached[0][2]
        offset, rows = (cached[1], cached[2].copy()) if growing else (0, [])
        with open_archive(path) as source:
            source.seek(offset)
            while offset < stat.st_size:
                raw = source.readline(stat.st_size - offset)
                if not raw.endswith(b'\n'):
                    break
                row = _command_line(raw, file['name'], file['kind'], offset, file.get('date', ''))
                if row:
                    rows.append(row)
                offset += len(raw)
        self._cache[path] = fingerprint, offset, rows
        return rows

    def read(self, root, files):
        """Return a snapshot of retained serial, SSH and ADB command lines."""
        selected = {os.path.join(root, file['name']): file for file in files
                    if file.get('kind') in ('serial', 'ssh', 'adb')}
        with self._lock:
            for path in self._cache.keys() - selected.keys():
                del self._cache[path]
            entries = []
            for path, file in selected.items():
                try:
                    entries.extend(self._read_one(path, file))
                except FileNotFoundError:
                    self._cache.pop(path, None)
        return sorted(entries, key=lambda row: (row['at'], row['file'], row['off']), reverse=True)


def group_consecutive_commands(entries):
    """Retain the newest location for each consecutive run in the same log."""
    rows = []
    for entry in entries:
        last = rows[-1] if rows else None
        if last and last['file'] == entry['file'] and last['command'] == entry['command']:
            last['repeat_count'] += 1
        else:
            rows.append(dict(entry, repeat_count=1))
    return rows


def frequent_commands(entries, recorded, limit=20):
    """Use both observations without double-counting a command echoed and submitted."""
    overlap, distinct = Counter(), Counter()
    result = {row['command']: dict(row) for row in recorded if reusable_command(row['command'])}
    ranges = {name: (datetime.fromtimestamp(row['first_used']).date().isoformat(),
                     datetime.fromtimestamp(row['last_used']).date().isoformat())
              for name, row in result.items()}
    for row in entries:
        command = row['command']
        bounds = ranges.get(command)
        day = row['at'][:10]
        if bounds and len(day) == 10 and not bounds[0] <= day <= bounds[1]:
            distinct[command] += 1
        else:
            overlap[command] += 1
        if command not in result:
            try:
                stamp = datetime.fromisoformat(row['at']).timestamp()
            except (ValueError, OSError, OverflowError):
                stamp = 0
            result[command] = {'command': command, 'first_used': stamp, 'last_used': stamp, 'use_count': 0}
    for command, row in result.items():
        row['use_count'] = distinct[command] + max(row['use_count'], overlap[command])
    return sorted(result.values(), key=lambda row: (row['use_count'], row.get('last_used', 0), row['command']),
                  reverse=True)[:limit]
