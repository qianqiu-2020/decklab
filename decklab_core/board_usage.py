"""Collect resource samples on a verified board without claiming its console."""
from collections import deque
import logging
import re
import shlex
import sqlite3
import subprocess
import sys
from threading import Lock, Thread
import time

from .tasks import RegistryUnavailable, TaskError


COMMAND = r"""
sample_cpu() {
    awk -v tag="$1" '
      /^cpu([0-9]+)?[[:space:]]/ {
        ticks=0
        for(i=2;i<=9;i++) ticks+=$i
        if ($1=="cpu") {total=ticks; idle=$5+$6}
        else {
          cores++
          printf "%s_core_%s=%.0f %.0f\n", tag, substr($1,4), ticks, $5+$6
        }
      }
      END {if (cores>0 && total>0) printf "%s=%.0f %.0f %d\n", tag, total, idle, cores}
    ' /proc/stat 2>/dev/null
}
sample_cpu cpu_before
awk '/^MemTotal:/ {total=$2} /^MemAvailable:/ {available=$2}
     END {if(total>0 && available!="") printf "mem=%.0f %.0f\n", total, available}' /proc/meminfo 2>/dev/null
LC_ALL=C df -Pk / 2>/dev/null | awk '$NF=="/" && NF>=6 {printf "disk=%s %s\n", $2, $3}'
sleep 0.25 2>/dev/null || sleep 1
sample_cpu cpu_after
awk -F: '
    /^processor[[:space:]]*:/ { core=$2+0; have_core=1; next }
    /^(uarch|model name)[[:space:]]*:/ {
        if (!have_core) next
        value=toupper($2)
        if (value !~ /SPACEMIT/) next
        sub(/[[:space:]]+$/, "", value)
        sub(/^.*[,[:space:]]/, "", value)
        if (value !~ /^(X100|A100|X60)$/) next
        seen[core]=1
        if ($1 ~ /^uarch/) uarch[core]=value
        else model[core]=value
    }
    END {
        for (core in seen) {
            name=(core in uarch) ? uarch[core] : model[core]
            count[name]++
            printf "cpu_type_%d=%s\n", core, name
        }
        n=split("X100 A100 X60", models, " ")
        printf "cpu_models="
        for (i=1;i<=n;i++) {
            name=models[i]
            if (count[name]>0) printf "%s:%d ", name, count[name]
        }
        printf "\n"
    }
' /proc/cpuinfo 2>/dev/null
true
"""

USAGE_WINDOWS = {'hour': 3600, 'day': 86400, 'week': 7 * 86400}
LOGGER = logging.getLogger(__name__)
CPU_MODELS = ('X100', 'A100', 'X60')
HOST_KEYS = r"""
i=0
for key in /etc/ssh/ssh_host_*_key.pub; do
    if [ -r "$key" ]; then
        i=$((i+1))
        printf 'host_key_%s=%s\n' "$i" "$(cat "$key")"
    fi
done
true
"""


def usage_sample(facts, at, source='adb'):
    def values(key, lengths=(2,)):
        fields = facts.get(key, '').split()
        return tuple(map(int, fields)) if len(fields) in lengths and all(
            field.isascii() and field.isdecimal() and len(field) <= 20 for field in fields) else None

    def percentage(used, total):
        return round(100 * used / total, 2) if total > 0 and 0 <= used <= total else None

    def cluster_usage(models, aggregate):
        busy = {row['name']: [] for row in models}
        for key, name in facts.items():
            core = key.removeprefix('cpu_type_')
            if core == key or not core.isascii() or not core.isdecimal() or name not in busy:
                continue
            start, end = values('cpu_before_core_' + core), values('cpu_after_core_' + core)
            if not start or not end:
                continue
            total, idle = end[0] - start[0], end[1] - start[1]
            if total > 0 and 0 <= idle <= total:
                busy[name].append((total - idle) / total)
        for row in models:
            cores = busy[row['name']]
            # A single model covers exactly the same online CPUs as the aggregate.
            if len(cores) == row['count'] or len(models) == 1:
                used = sum(cores) if len(cores) == row['count'] else aggregate
                row.update(used=round(used, 2), percent=round(100 * used / row['count'], 2))

    sample = {}
    before, after = values('cpu_before', (2, 3)), values('cpu_after', (2, 3))
    if before and after and before[2:] == after[2:] and after[1] >= before[1]:
        total, idle = after[0] - before[0], after[1] - before[1]
        if (value := percentage(total - idle, total)) is not None:
            sample['cpu'] = value
            online = after[2] if len(after) == 3 else 0
            if 0 < online <= 4096:
                counts = dict(re.findall(r'\b(X100|A100|X60):([1-9][0-9]{0,3})\b', facts.get('cpu_models', '')))
                if not counts and online <= 8 and re.search(r'\bK1\b', facts.get('model', ''), re.I):
                    counts = {'X60': str(online)}
                models = [{'name': model, 'count': int(counts[model])} for model in CPU_MODELS if model in counts]
                if sum(row['count'] for row in models) != online:
                    models = []
                used = online * (total - idle) / total
                cluster_usage(models, used)
                sample['cpu_cores'] = {'used': round(used, 2),
                                       'total': online, 'models': models}
    for key, field in (('mem', 'memory'), ('disk', 'disk')):
        if pair := values(key):
            total, used = pair
            if key == 'mem':
                used = total - used
            if (value := percentage(used, total)) is not None:
                sample[field] = {'percent': value, 'used_kib': used, 'total_kib': total}
    return dict(sample, sampled_at=at, source=source) if sample else {}


def ssh_identity(facts):
    key_text = '\n'.join(value for key, value in facts.items() if key.startswith('host_key_'))
    return (facts['boot_id'], key_text) if key_text else None


def sample_over_serial(device, serial, connection, *, read_keys):
    from .board_cases import BOOT_ID, IDENTITY

    command = ('(\n' + IDENTITY + '\n[ "$serial" = ' + shlex.quote(serial) +
               ' ] || exit 1\n' + (HOST_KEYS if read_keys else '') + COMMAND + '\n)')
    ok, output = device.console.run_idle_command(command, expected_connection=connection, private=True)
    facts = dict(line.split('=', 1) for line in output.splitlines() if '=' in line)
    boot = facts.get('boot_id', '')
    if not ok or facts.get('serial') != serial or not BOOT_ID.fullmatch(boot):
        return {}, None
    return usage_sample(facts, time.time(), 'serial'), ssh_identity(facts)


def sample_over_ssh(manager, device, serial, address, identity, check):
    from .board_cases import IDENTITY
    from .ssh_command import board_login, verified_channel

    boot, key_text = identity
    command = (IDENTITY + '\n[ "$serial" = ' + shlex.quote(serial) + ' ] && [ "$(cat /proc/sys/kernel/random/boot_id)" = ' +
               shlex.quote(boot) + ' ] || exit 1\n' + COMMAND)
    try:
        check()
        credentials = board_login(manager, device, serial)
        with verified_channel(address, key_text, credentials, check) as argv:
            check()
            response = subprocess.run([*argv, command], stdin=subprocess.DEVNULL,
                                      capture_output=True, text=True, errors='replace', timeout=5)
    except (TaskError, OSError, subprocess.TimeoutExpired):
        return {}
    if response.returncode != 0:
        return {}
    facts = dict(line.split('=', 1) for line in response.stdout.splitlines() if '=' in line)
    if facts.get('serial') != serial or facts.get('boot_id') != boot:
        return {}
    return usage_sample(facts, time.time(), 'ssh')


class BoardUsageSampler:
    interval = 60

    def __init__(self, store=None):
        self.store = store
        self.next_at = 0
        self.prune_at = 0
        self.worker = None
        self.lock = Lock()
        self.history = {}
        self.ssh_identity = {}

    def record(self, serial, sample):
        with self.lock:
            cache = self._recent(serial, sample['sampled_at'])
            if self.store is not None:
                try:
                    self.store.record_board_usage(serial, sample)
                except RegistryUnavailable:
                    pass  # The owner reports timeouts once per incident.
                except (sqlite3.Error, TaskError):
                    LOGGER.exception('Could not persist a board resource sample')
            if cache and cache[-1]['sampled_at'] == sample['sampled_at']:
                cache[-1] = sample
            else:
                cache.append(sample)

    def _recent(self, serial, now):
        if serial not in self.history:
            samples = ()
            if self.store is not None:
                try:
                    samples = self.store.board_usage_samples(serial, now - USAGE_WINDOWS['hour'], now, 64)
                except RegistryUnavailable:
                    pass  # The owner reports timeouts once per incident.
                except (sqlite3.Error, TaskError):
                    LOGGER.exception('Could not restore board resource samples')
            self.history[serial] = deque(samples, maxlen=64)
        return self.history[serial]

    def remember_ssh(self, device, serial, connection, identity):
        from .session_base import ssh_address

        address = ssh_address(device.probe_info)
        if address and identity:
            self.ssh_identity[serial] = (connection, address, identity)
        else:
            self.ssh_identity.pop(serial, None)

    def snapshot(self, serial):
        now = time.time()
        with self.lock:
            samples = [sample for sample in self._recent(serial, now)
                       if now - USAGE_WINDOWS['hour'] <= sample['sampled_at'] <= now]
        return self._summarize(samples)

    def history_window(self, serial, window, *, end=None):
        now = time.time()
        retained_since = now - USAGE_WINDOWS['week']
        end = now if end is None else end
        if not retained_since <= end <= now:
            raise ValueError('invalid performance history end time')
        start = end - USAGE_WINDOWS[window]
        available_since = max(start, retained_since)
        if self.store is None:
            with self.lock:
                samples = [sample for sample in self.history.get(serial, ())
                           if available_since <= sample['sampled_at'] <= end]
        else:
            limit = USAGE_WINDOWS[window] // self.interval + 64
            samples = self.store.board_usage_samples(serial, available_since, end, limit)
        return {'start': start, 'end': end, 'usage': self._summarize(samples)}

    @staticmethod
    def _summarize(samples):
        if not samples:
            return {}

        def point(sample):
            cpu = sample.get('cpu_cores')
            busy = round(100 * cpu['used'] / cpu['total'], 2) if cpu else sample.get('cpu')
            row = [sample['sampled_at'], busy, sample.get('memory', {}).get('percent'),
                   sample.get('disk', {}).get('percent')]
            clusters = {model['name']: model['percent'] for model in cpu.get('models', ())
                        if 'percent' in model} if cpu else {}
            if clusters:
                row.append(clusters)
            return row

        return dict(samples[-1], trend=[point(sample) for sample in samples])

    def tick(self, manager, devices):
        now = time.monotonic()
        if self.store is not None and now >= self.prune_at:
            self.prune_at = now + USAGE_WINDOWS['hour']
            try:
                self.store.prune_board_usage(time.time() - USAGE_WINDOWS['week'])
            except RegistryUnavailable:
                pass
            except (sqlite3.Error, TaskError):
                LOGGER.exception('Could not prune board resource samples')
        if (sys.platform != 'linux' or self.store is None or now < self.next_at
                or (self.worker and self.worker.is_alive())):
            return
        if not any(device.present and device.serial for device in devices):
            return
        self.next_at = now + self.interval
        self.worker = Thread(target=self.collect, args=(manager, devices), name='decklab-board-usage', daemon=True)
        self.worker.start()

    def collect(self, manager, devices):
        from .board_cases import usb_adb_interface
        from .usb_topology import USB_DEVICES, USB_PATH, usb_device

        started = time.time()
        boards = {device.serial: (device, device.connection_id) for device in devices
                  if device.present and device.serial}
        self.ssh_identity = {serial: entry for serial, entry in self.ssh_identity.items()
                             if serial in boards and boards[serial][1] == entry[0]}
        try:
            entries = list(USB_DEVICES.iterdir())
        except OSError:
            entries = ()
        paths = {entry.name: current['generation'] for entry in entries
                 if USB_PATH.fullmatch(entry.name) and usb_adb_interface(entry.name)
                 and (current := usb_device(entry.name))}
        if paths and not manager.stopping.is_set():
            manager.adb_wiring_discovery.refresh(manager, devices, paths, collect_usage=True)
        for serial, (device, connection) in boards.items():
            with self.lock:
                history = self.history.get(serial)
                sampled = history and history[-1]['sampled_at'] >= started
            if not sampled:
                self.collect_fallback(manager, device, serial, connection)

    def collect_fallback(self, manager, device, serial, connection):
        from .session_base import ssh_address
        legacy = getattr(manager, 'store', None)
        registry = getattr(manager, 'board_registry', None) or legacy
        owner = getattr(getattr(manager, 'tasks', None), 'registry_owner', None)
        ssh_available = legacy is not None or callable(getattr(owner, 'board_ssh_login', None))

        def check():
            if (manager.stopping.is_set() or device.stop.is_set() or not device.present
                    or device.serial != serial or device.connection_id != connection
                    or getattr(device.board, 'connection', None) is not device
                    or registry.has_conflict(serial)):
                raise TaskError('板卡连接已变化，跳过资源采样', 409)

        try:
            check()
            address = ssh_address(device.probe_info) if ssh_available else ''
            cached = self.ssh_identity.get(serial)
            identity = cached[2] if cached and cached[:2] == (connection, address) else None
            ssh = sample_over_ssh(manager, device, serial, address, identity, check) if identity else {}
            if not ssh:
                check()
                uart, fresh = sample_over_serial(device, serial, connection, read_keys=bool(address))
                if address and fresh and fresh != identity:
                    ssh = sample_over_ssh(manager, device, serial, address, fresh, check)
                    check()
                    self.remember_ssh(device, serial, connection, fresh)
                if not ssh and uart:
                    check()
                    self.record(serial, uart)
            if ssh:
                check()
                self.record(serial, ssh)
        except TaskError:
            pass
