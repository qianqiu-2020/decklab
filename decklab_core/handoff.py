"""Short-lived collector handoff; never a durable source of board identity."""
from dataclasses import dataclass
import json
import os
import sys
import time


def _boot_id():
    if sys.platform == 'win32':
        import ctypes
        clock = ctypes.windll.kernel32.GetTickCount64
        clock.restype = ctypes.c_ulonglong
        return 'windows:%d' % int(time.time() - clock() / 1000)
    try:
        with open('/proc/sys/kernel/random/boot_id', encoding='ascii') as source:
            return source.read().strip()
    except OSError:
        return ''


def write(path, connections):
    """Atomically publish connections observed immediately before a clean shutdown."""
    if not connections and os.path.exists(path):
        return  # Do not erase an unconsumed hint on another empty shutdown.
    data = {'version': 1, 'created': time.time(), 'boot_id': _boot_id(),
            'connections': connections, 'monotonic': time.monotonic()}
    _publish(path, data)


def _publish(path, data):
    path = os.fspath(path)
    os.makedirs(os.path.dirname(os.path.abspath(path)), exist_ok=True)
    temporary = path + '.tmp-%d' % os.getpid()
    try:
        with open(temporary, 'x', encoding='utf-8') as target:
            json.dump(data, target, ensure_ascii=False)
            target.flush()
            os.fsync(target.fileno())
        os.chmod(temporary, 0o660)
        os.replace(temporary, path)
    finally:
        try:
            os.unlink(temporary)
        except FileNotFoundError:
            pass


@dataclass
class Handoff:
    connections: list
    created: float = 0
    fresh: bool = False
    identity: object = None
    expires: float = 0
    wall_expires: float = 0

    def eligible(self):
        return (self.fresh and time.monotonic() <= self.expires
                and self.created <= time.time() <= self.wall_expires)

    def commit(self, path):
        if self.fresh:
            try:
                if os.path.samestat(self.identity, os.stat(path)):
                    os.unlink(path)
            except FileNotFoundError:
                pass


def valid_entry(entry):
    return (isinstance(entry, dict)
            and all(isinstance(entry.get(k), str) and entry[k] for k in ('by_path', 'dev', 'serial'))
            and isinstance(entry.get('identity'), list) and len(entry['identity']) == 3
            and all(type(value) is int for value in entry['identity']))


def consume(path, max_age=120):
    """Only a recent same-boot handoff may be adopted. Commit after manager construction."""
    try:
        with open(path, encoding='utf-8') as source:
            identity = os.fstat(source.fileno())
            data = json.load(source)
    except (OSError, ValueError, TypeError, RecursionError):
        return Handoff([])
    now = time.time()
    current_boot = _boot_id()
    saved_boot = data.get('boot_id') if isinstance(data, dict) else None
    same_boot = saved_boot == current_boot
    if (sys.platform == 'win32' and isinstance(saved_boot, str)
            and saved_boot.startswith('windows:') and current_boot.startswith('windows:')):
        try:
            same_boot = abs(int(saved_boot[8:]) - int(current_boot[8:])) <= 30
        except ValueError:
            same_boot = False
    if (not isinstance(data, dict) or data.get('version') not in (1, 2)
            or not isinstance(saved_boot, str) or not saved_boot
            or type(data.get('created')) not in (int, float)
            or not 0 <= data['created'] <= sys.float_info.max
            or not isinstance(data.get('connections'), list)
            or not all(map(valid_entry, data['connections']))):
        return Handoff([])
    created = data['created']
    tick = time.monotonic()
    # Version 1 from older collectors has only a wall clock. Never extend its
    # remaining lifetime once loaded, even if that clock moves backwards.
    age = now - created
    stamp = data.get('monotonic', tick - age)
    fresh = (data['version'] == 1 and same_boot and 0 <= age <= max_age
             and type(stamp) in (float, int) and tick - max_age <= stamp <= tick)
    if not fresh and data['version'] == 1 and data['connections']:
        # Version 2 is permanently display-only, including for legacy readers
        # which accept only version 1. Keep the original evidence.
        if os.path.samestat(identity, os.stat(path)):
            _publish(path, dict(data, version=2))
    return Handoff(data['connections'], created, fresh, identity,
                   min(stamp, tick - age) + max_age if fresh else 0, created + max_age)
