"""One-round-at-a-time board tests supervised by the collector."""
import base64
from contextlib import nullcontext
import hashlib
import json
import math
import os
from pathlib import Path
import re
import secrets
import shlex
import subprocess
import sys
import tempfile
import threading
import time

from .request_client import request_client_id
from . import platform_tools
from .board_case_rounds import round_summary
from .board_maintenance import maintenance_for
from .board_ownership import ownership_for
from .flash_store import FlashStore, validate_request
from .identity import usable_serial
from .tasks import TaskCancelled, TaskError

PICO_ITX_MODEL = 'SpacemiT K3 Pico-ITX'
COM260_IFX_MODEL = 'SpacemiT K3 CoM260 IFX'

BUILTIN_CASES = (
    {'id': 'reboot-aging', 'name': '软件重启老化（NOR → UFS → Debian）', 'kind': 'builtin',
     'description': '每轮软件重启一次，检查新启动编号和 NOR → UFS → Debian 启动路径。',
     'steps': [
         '执行前核对板卡序列号、启动编号、固件版本、EFI 启动项、ESP 和实际 UFS 根盘。',
         '在板上执行 systemctl --no-block reboot，通过串口观察 NOR 启动记录。',
         '重新连接后确认 Linux 启动编号改变、multi-user.target 已启动，且固件、EFI 启动项、ESP 与实际根盘仍匹配起始记录。',
     ],
     'mechanisms': [
         '控制机按已登记的 USB 路径找到当前 ADB 连接，启动前核对板卡序列号和 Linux 启动编号。',
         '控制机最多观察 180 秒。通过条件包括新启动编号、从串口捕获的 NOR 启动标记，以及重连后读取的启动项与根盘。退出码 0 只说明重启命令已提交。',
     ]},
    {'id': 'rtc-wake', 'name': '深度挂起与 RTC 唤醒', 'kind': 'builtin',
     'description': '每轮设置 35 秒 RTC 闹钟，进入深度挂起后通过串口核对唤醒。',
     'steps': [
         '检查 deep、pm_test、串口挂起策略和已有闹钟，记录当前 RTC 的唤醒证据计数和内核日志游标。',
         '用 rtcwake 在 rtc0 设置 35 秒闹钟，向串口写入布防标记，再执行 systemctl suspend。',
         '同一次启动内必须出现一次 deep 进入和一次退出，RTC 中断增加，systemd-suspend 成功，闹钟清除。',
     ],
     'mechanisms': [
         'K1 读取专用 RTC 中断，K3 核对 RTC 设备自身的唤醒事件。板端用内核日志、计数变化、挂起服务状态和闹钟共同判定。',
         '控制机通过串口等待同一次启动的布防标记和结果，观察上限为 235 秒。证据不足的轮次记为无结果。',
     ]},
)
CASES = tuple(case['id'] for case in BUILTIN_CASES)
BUILTIN_COMMANDS = {
    'reboot-aging': 'systemctl --no-block reboot',
    'rtc-wake': 'rtcwake -m no -s 35 -d rtc0\nsystemctl suspend',
}
CUSTOM_CASE = re.compile(r'shell-[0-9a-f]{24}')
RTC_WAKE_CASE = 'rtc-wake'
REBOOT_CASE = 'reboot-aging'
MAX_SERIAL = 8 * 1024 * 1024
BOOT_ID = re.compile(r'[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}')
USB_PORT = re.compile(r'[1-9]\d*-[1-9]\d*(?:\.[1-9]\d*)*')
WINDOWS_ADB_BINDING = re.compile(r'win-[0-9a-f]{32}')
WINDOWS_ADB_START_TIMEOUT = 8
UART = re.compile(r'ttyS\d{1,3}')
START_REJECTED = re.compile(
    r'^Failed to start transient service unit: (?:Cannot set property\b.*|Unknown property\b.*|'
    r'Access denied\.?|Permission denied\.?|Invalid argument\.?)$', re.MULTILINE | re.IGNORECASE)
READ_IDENTITY = r"""
serial=$(cat /sys/class/dmi/id/product_serial 2>/dev/null)
case "$(printf '%s' "$serial" | tr '[:upper:]' '[:lower:]')" in
    ''|'to be filled by o.e.m.'|'unknown'|'none') serial=$(tr -d '\000' 2>/dev/null </proc/device-tree/serial-number) ;;
esac
""" + 'if [ -z "$serial" ]; then serial=$(python3 -I -c ' + shlex.quote(
    Path(__file__).with_name('onie_target.py').read_text(encoding='utf-8')) + ' 2>/dev/null); fi\n'
IDENTITY = READ_IDENTITY + r"""
printf 'serial=%s\n' "$serial"
printf 'boot_id='; cat /proc/sys/kernel/random/boot_id
"""
BOOT_FACTS = r"""
printf 'model='; tr -d '\000' </proc/device-tree/model; printf '\n'
printf 'firmware='; cat /sys/class/dmi/id/bios_version
printf 'distribution='; sed -n 's/^ID=//p' /etc/os-release
printf 'multi_user='; systemctl is-active multi-user.target
printf 'root='; findmnt -n -o UUID,FSTYPE,OPTIONS /
rootdev=$(lsblk -no PKNAME "$(findmnt -n -o SOURCE /)")
printf 'root_path='; readlink -f "/sys/class/block/$rootdev/device"
printf 'disk_model='; cat "/sys/class/block/$rootdev/device/model"
printf 'esp_partuuid='; lsblk -no PARTUUID "$(findmnt -n -o SOURCE /boot/efi)"
efi=$(efibootmgr -v)
current=$(printf '%s\n' "$efi" | sed -n 's/^BootCurrent: //p')
printf '%s\n' "$efi" | sed -n "s/^Boot${current}[* ]/entry=/p"
"""


def saved_case(row):
    return dict(row, kind='shell', commands=json.loads(row['commands']))


def library(store, *, registry_owner=None, include_definitions=True):
    if registry_owner is not None:
        custom = [dict(row, kind='shell') for row in registry_owner.board_case_library('list')]
    else:
        with store.lock:
            custom = [saved_case(row) for row in store.db.execute(
                'SELECT * FROM board_test_cases ORDER BY name, id')]
    if not include_definitions:
        return {'cases': list(BUILTIN_CASES) + [
            {key: row[key] for key in ('id', 'kind', 'name', 'timeout', 'revision')} for row in custom]}
    return {'cases': [dict(case, script=BUILTIN_COMMANDS[case['id']]) for case in BUILTIN_CASES] + custom}


def rtc_wake_observation(row, serial, status, complete):
    if not complete or not row.get('round_finished'):
        return None
    evidence = row.get('rtc_wake')
    report = {'serial': serial, 'boot_id': row['boot_after'], 'status': status,
              'armed': row['armed'], 'preflight': row.get('rtc_preflight', False)}
    if report['preflight'] and not report['armed'] and evidence is None and status in ('failed', 'uncertain'):
        return report
    if not report['armed'] or report['preflight'] or status != 'passed' or not isinstance(evidence, dict):
        return None
    before, after = evidence.get('counter_before'), evidence.get('counter_after')
    if (type(before) is int and type(after) is int and 0 <= before < after < 1 << 64
            and evidence.get('counter_source') in ('RTC 专用中断', 'RTC 设备唤醒事件')
            and type(evidence.get('deep_entries')) is int and evidence['deep_entries'] == 1
            and type(evidence.get('deep_exits')) is int and evidence['deep_exits'] == 1
            and evidence.get('service_result') == 'success' and type(evidence.get('service_exit_code')) is int
            and evidence['service_exit_code'] == 0 and evidence.get('alarm_cleared') is True):
        return dict(report, wake=evidence)
    return None


def shell_text(value):
    if (not isinstance(value, str) or not value.strip() or len(value.encode()) > 8192
            or any(ord(char) < 32 and char not in '\n\r\t' for char in value)):
        raise TaskError('请填写不超过 8 KiB 的 Shell 命令')
    return value.replace('\r\n', '\n').replace('\r', '\n')


def command_steps(value):
    if not isinstance(value, list) or not 1 <= len(value) <= 16:
        raise TaskError('请填写 1 到 16 条命令')
    steps = []
    for step in value:
        if not isinstance(step, dict) or set(step) - {'command', 'expected'}:
            raise TaskError('无法识别命令字段')
        command = shell_text(step.get('command'))
        expected = step.get('expected', '')
        if (not isinstance(expected, str) or len(expected.encode()) > 256
                or any(ord(char) < 32 and char != '\t' for char in expected)):
            raise TaskError('每条预期串口输出须为不超过 256 字节的单行文本')
        steps.append({'command':command, 'expected':expected})
    if sum(len((step['command'] + step['expected']).encode()) for step in steps) > 8192:
        raise TaskError('全部命令和预期输出合计不得超过 8 KiB')
    return steps


def save_case(store, payload, *, registry_owner=None):
    if set(payload) - {'id', 'name', 'script', 'commands', 'timeout', 'revision'}:
        raise TaskError('无法识别用例字段')
    name = payload.get('name')
    timeout, revision = payload.get('timeout'), payload.get('revision')
    if not isinstance(name, str) or not name.strip() or len(name.strip()) > 80 or not name.isprintable():
        raise TaskError('请填写最多 80 字符的用例名称')
    if ('script' in payload) == ('commands' in payload):
        raise TaskError('请提供命令列表或一段 Shell 脚本')
    commands = command_steps(payload['commands']) if 'commands' in payload else []
    script = '' if commands else shell_text(payload.get('script'))
    if type(timeout) is not int or not 1 <= timeout <= 180:
        raise TaskError('每轮超时须为 1 到 180 秒')
    name = name.strip()
    case_id = payload.get('id')
    create = case_id is None and revision is None
    if not create and (not isinstance(case_id, str) or not CUSTOM_CASE.fullmatch(case_id)
                       or type(revision) is not int or not 1 <= revision < (1 << 63) - 1):
        raise TaskError('请选择要编辑的 Shell 用例')
    if registry_owner is not None:
        row = registry_owner.board_case_library('save', id=case_id, revision=revision, name=name,
                                               script=script, timeout=timeout, commands=commands)
        return dict(row, kind='shell')
    document = json.dumps(commands, ensure_ascii=False)
    with store.lock, store.db:
        if create:
            case_id, revision = 'shell-' + secrets.token_hex(12), 1
            store.db.execute('INSERT INTO board_test_cases (id,name,script,timeout,revision,commands) VALUES (?,?,?,?,?,?)',
                             (case_id, name, script, timeout, revision, document))
        else:
            changed = store.db.execute('UPDATE board_test_cases SET name=?, script=?, timeout=?, commands=?, revision=revision+1 '
                                       'WHERE id=? AND revision=?', (name, script, timeout, document, case_id, revision))
            if changed.rowcount != 1:
                raise TaskError('用例已更新，请重新打开后编辑', 409)
            revision += 1
    return saved_case(dict(id=case_id, name=name, script=script, timeout=timeout, revision=revision, commands=document))


def delete_case(store, payload, *, registry_owner=None):
    case_id, revision = payload.get('id'), payload.get('revision')
    if (set(payload) != {'action', 'id', 'revision'} or payload['action'] != 'delete'
            or not isinstance(case_id, str) or not CUSTOM_CASE.fullmatch(case_id)
            or type(revision) is not int or not 1 <= revision < (1 << 63)):
        raise TaskError('请选择要删除的 Shell 用例及其版本')
    if registry_owner is not None:
        return registry_owner.board_case_library('delete', id=case_id, revision=revision)
    with store.lock, store.db:
        deleted = store.db.execute('DELETE FROM board_test_cases WHERE id=? AND revision=?', (case_id, revision))
        if deleted.rowcount != 1:
            raise TaskError('用例已更新或移除，请刷新用例库', 409)
    return {'id': case_id, 'revision': revision}


def config(document):
    if not isinstance(document, dict):
        raise ValueError('board_tests must map board serials to test configuration')
    ports = set()
    for serial, row in document.items():
        if (not isinstance(serial, str) or not serial or len(serial.encode()) > 100
                or not isinstance(row, dict) or set(row) != {'usb_port', 'uart', 'cases'}
                or not isinstance(row['usb_port'], str) or not USB_PORT.fullmatch(row['usb_port'])
                or not isinstance(row['uart'], str) or not row['uart'].startswith('/dev/') or not UART.fullmatch(row['uart'][5:])
                or not isinstance(row['cases'], list) or not row['cases']
                or any(case not in CASES for case in row['cases'])
                or len(set(row['cases'])) != len(row['cases']) or row['usb_port'] in ports):
            raise ValueError('board_tests requires distinct USB ports, a board UART and supported case IDs')
        ports.add(row['usb_port'])
    return document


def usb_adb_interface(port):
    # An enumerated USB function can survive loss of its adbd transport.
    if not USB_PORT.fullmatch(port):
        return False
    for interface in Path('/sys/bus/usb/devices').glob(port + ':*'):
        try:
            if tuple((interface / field).read_text().strip().lower() for field in
                     ('bInterfaceClass', 'bInterfaceSubClass', 'bInterfaceProtocol')) == ('ff', '42', '01'):
                return True
        except OSError:
            continue
    return False


def select_transport(output, port):
    matches = []
    for line in output.splitlines():
        fields = line.split()
        if len(fields) >= 2 and fields[1] == 'device' and 'usb:' + port in fields[2:]:
            ids = [value.split(':')[1] for value in fields[2:] if re.fullmatch(r'transport_id:[1-9]\d*', value)]
            if len(ids) != 1:
                raise ConnectionError('USB 调试连接缺少唯一的 transport_id')
            matches.append(ids[0])
    if not matches:
        if usb_adb_interface(port):
            raise ConnectionError(f'USB {port} 已枚举 ADB 接口，但控制机没有在线调试连接。请在板端串口'
                                  '检查 systemctl status adbd；在 Debian 上可执行 systemctl restart adbd 后重试。')
        raise ConnectionError(f'ADB 未在已登记的 USB 路径 {port} 发现在线设备。请检查调试线和板端 adbd；'
                              '如果换过 USB 口，请核对登记的路径。')
    if len(matches) > 1:
        raise ConnectionError('同一 USB 端口报告了多个在线 ADB 连接，请核对控制机的 adb devices -l。')
    return matches[0]

def adb_command(executable, *args, timeout=10):
    return subprocess.run([executable, *args], capture_output=True, text=True, errors='replace', timeout=timeout,
                          env={**os.environ, 'ADB_SERVER_SOCKET': platform_tools.LOCAL_ADB_SOCKET})


class AdbTransportUnavailable(ConnectionError):
    """No online transport could be identified for the requested board."""


def adb_listing(executable, *, timeout=3):
    result = adb_command(executable, 'devices', '-l', timeout=timeout)
    if result.returncode:
        raise ConnectionError('无法读取控制机的 USB 调试连接')
    return result.stdout


def transport_identity(executable, endpoint, timeout, *, usage_serials=()):
    extra = ''
    if usage_serials:
        from .board_usage import COMMAND, HOST_KEYS
        patterns = '|'.join(map(shlex.quote, usage_serials))
        extra = f'\ncase "$serial" in {patterns})\n{COMMAND}{HOST_KEYS};;\nesac'
    try:
        response = adb_command(executable, '-t', endpoint, 'shell',
            IDENTITY + "printf 'uid='; id -u; printf 'consoles='; cat /sys/class/tty/console/active; "
            "if [ -r /proc/device-tree/model ]; then printf 'model='; "
            "tr -d '\\000' </proc/device-tree/model; printf '\\n'; fi" + extra,
            timeout=timeout)
    except (OSError, subprocess.TimeoutExpired):
        return {}
    return {} if response.returncode else dict(line.split('=', 1) for line in response.stdout.splitlines() if '=' in line)


class AdbDiscoveryScan:
    """One discovery pass. Each ADB transport in its listing is probed at most once."""
    def __init__(self, executable):
        # The discovery pass may start adb.exe and initialize WinUSB before it
        # can return its first listing. Live command revalidation stays short.
        self.listing = adb_listing(executable, timeout=WINDOWS_ADB_START_TIMEOUT if sys.platform == 'win32' else 3)
        self.executable = executable
        self._lock = threading.Lock()
        self._endpoint_locks = {}
        self._facts = {}
        self._windows_endpoints = None

    def windows_usb_endpoints(self, discover):
        with self._lock:
            if self._windows_endpoints is None:
                self._windows_endpoints = discover()
            return self._windows_endpoints

    def identity(self, endpoint, timeout, *, generation=None):
        with self._lock:
            lock = self._endpoint_locks.setdefault(endpoint, threading.Lock())
        with lock:
            if endpoint not in self._facts:
                self._facts[endpoint] = generation, transport_identity(self.executable, endpoint, timeout)
            original, facts = self._facts[endpoint]
            if generation != original:
                raise ConnectionError('USB 连接已变化，请重新检测')
            return facts


class AdbDiscoveryScans:
    def __init__(self):
        self._lock = threading.Lock()
        self._scans = {}

    def start(self):
        executable = platform_tools.adb_executable()
        if not executable:
            raise TaskError('控制机缺少 adb', 503)
        try:
            scan = AdbDiscoveryScan(executable)
        except (OSError, subprocess.TimeoutExpired) as error:
            raise TaskError('控制机暂时无法读取 USB 调试连接', 503) from error
        key = secrets.token_hex(16)
        with self._lock:
            now = time.monotonic()
            self._scans = {k: v for k, v in self._scans.items() if v[0] > now}
            if len(self._scans) >= 16:
                del self._scans[next(iter(self._scans))]
            self._scans[key] = (now + 300, scan)
        return key

    def get(self, key):
        with self._lock:
            expires, scan = self._scans.get(key, (0, None))
            if expires <= time.monotonic():
                raise TaskError('ADB 发现轮次已结束', 409)
            return scan


def _registered_adb_evidence(manager, serial, registered_port, remembered):
    """Snapshot live connections under the manager lock, then check USB instances outside it."""
    from .usb_topology import usb_device
    evidence = []
    target = None
    with getattr(manager, 'lock', nullcontext()):
        for key, board in getattr(manager, 'boards', {}).items():
            device = board.connection
            if not device or not device.present or device.serial != key or not device.connection_id:
                continue
            wiring = getattr(device, 'adb_wiring', None)
            if wiring is None:
                continue
            if key == serial:
                target = device, device.connection_id, wiring
            path = registered_port if key == serial else remembered
            if (wiring.get('path') == path and wiring.get('serial') == key
                    and wiring.get('connection_id') == device.connection_id and wiring.get('generation')):
                evidence.append((path, wiring['generation']))
    return any(usb_device(path).get('generation') == generation for path, generation in evidence), target


def _correct_adb_hint(manager, target, serial, port, remembered, generation):
    """Only repair the current connection's hint. A later discovery owns persistent wiring."""
    from .usb_topology import remember_adb_wiring
    device, connection, wiring = target
    with getattr(manager, 'lock', nullcontext()):
        board = manager.boards.get(serial)
        if (board and board.connection is device and device.present and device.serial == serial
                and device.connection_id == connection and device.adb_wiring is wiring
                and manager.hardware.board_tests.get(serial, {}).get('usb_port') == port
                and manager.adb_usb_paths.get(serial) == remembered
                and not (getattr(manager, 'board_registry', None) or manager.store).has_conflict(serial)):
            remember_adb_wiring(manager, device, serial, connection, port, generation, persist=False)


def _adb_candidates(listing, ports, discover):
    known = set()
    for port in ports:
        endpoint = select_transport(listing, port)
        known.add(endpoint)
        yield port, endpoint
    if discover:
        # Pathless rows may be network devices. Only the USB enumerator can supply extra endpoints.
        try:
            extra = discover()
        except (OSError, subprocess.TimeoutExpired, ValueError) as error:
            raise ConnectionError('无法读取控制机的 USB 调试连接') from error
        for port, endpoint in extra:
            if endpoint not in known:
                known.add(endpoint)
                yield port, endpoint


def _verified_adb_identity(facts):
    serial = facts.get('serial')
    return usable_serial(serial) and serial == serial.strip() and BOOT_ID.fullmatch(facts.get('boot_id', ''))


def find_transport(executable, serial, registered, *, usb_endpoints=None, allow_relocation=False,
                   manager=None, on_stage=None, scan=None, require_unique=False):
    registered_port = registered['usb_port'] if registered else None
    stage = on_stage or (lambda *args: None)
    preferred = registered_port
    target = None
    source = '已登记的 USB 路径'
    if allow_relocation and sys.platform != 'win32':
        remembered = getattr(manager, 'adb_usb_paths', {}).get(serial)
        if isinstance(remembered, str) and USB_PORT.fullmatch(remembered):
            use_registered = False
            if registered_port and registered_port != remembered and not require_unique:
                use_registered, target = _registered_adb_evidence(manager, serial, registered_port, remembered)
            if not use_registered:
                preferred = remembered
                source = '最近核实的 USB 路径'
    stage('listing-adb-usb', preferred)
    if sys.platform == 'win32' and (registered_port is None or WINDOWS_ADB_BINDING.fullmatch(registered_port)):
        from .adb_session import usb_endpoints as local_usb_endpoints
        # Windows ADB may omit the bus path. Enumerate only USB transports,
        # then identify each board through its shell, including cloned ADB serials.
        binding = 'win-' + hashlib.sha256(serial.encode('utf-8')).hexdigest()[:32]
        if registered_port not in (None, binding):
            raise ConnectionError('Windows ADB 绑定与当前板号不一致')
        discover = usb_endpoints or local_usb_endpoints
        try:
            if scan is None:
                # Direct operations may be the first request after Windows starts.
                adb_listing(executable, timeout=WINDOWS_ADB_START_TIMEOUT)
                endpoints = discover()
            else:
                endpoints = scan.windows_usb_endpoints(discover)
        except (OSError, subprocess.TimeoutExpired, ValueError) as error:
            raise ConnectionError('无法读取 Windows 控制机的 USB 调试连接') from error
        matches = []
        deadline = time.monotonic() + 8
        stage('matching-adb-board')
        for endpoint in dict.fromkeys(endpoint for _, endpoint in endpoints):
            remaining = deadline - time.monotonic()
            if remaining <= 0:
                raise ConnectionError('Windows USB 调试连接探测超时')
            timeout = min(3, remaining)
            facts = scan.identity(endpoint, timeout) if scan else transport_identity(executable, endpoint, timeout)
            if time.monotonic() >= deadline or not _verified_adb_identity(facts):
                raise ConnectionError('无法唯一确认 Windows USB 调试连接对应的板号')
            if facts['serial'] == serial:
                matches.append((binding, endpoint, facts))
                if len(matches) > 1:
                    raise ConnectionError('无法唯一确认 Windows USB 调试连接对应的板号')
        if not matches:
            raise AdbTransportUnavailable('无法唯一确认 Windows USB 调试连接对应的板号')
        stage('verified-adb-port', binding)
        return matches[0]
    listing = scan.listing if scan is not None else adb_listing(executable)
    online_ports = {
        field[4:] for fields in map(str.split, listing.splitlines()) if len(fields) >= 2 and fields[1] == 'device'
        for field in fields[2:]
        if field.startswith('usb:') and USB_PORT.fullmatch(field[4:])}
    # A running operation stays on its original port. A remembered path
    # changes probe order, never the registered port or the identity checks.
    ports = online_ports if allow_relocation or not registered else {registered_port}
    rows = [fields for fields in map(str.split, listing.splitlines()) if len(fields) >= 2
            and (fields[1] in ('device', 'offline', 'unauthorized') or fields[1:3] == ['no', 'permissions'])]
    relevant = [row for row in rows if not preferred or 'usb:' + preferred in row[2:]]
    path = f'{source} {preferred}'
    discover = None
    if (allow_relocation or not registered) and any(row[1] == 'device' and not any(
            field.startswith('usb:') and USB_PORT.fullmatch(field[4:]) for field in row[2:]) for row in rows):
        from .adb_session import usb_endpoints as local_usb_endpoints
        discover = usb_endpoints or local_usb_endpoints
    ordered = sorted(ports, key=lambda p: (p != preferred, p != registered_port, p))
    candidates = _adb_candidates(listing, ordered, discover)
    if not ordered:
        # Only an empty bus-path list needs enumeration before offline diagnostics.
        candidates = list(candidates)
    if allow_relocation and preferred and not relevant and not candidates:
        if usb_adb_interface(preferred):
            raise AdbTransportUnavailable(f'{path} 已枚举 ADB 接口，但没有在线调试连接。请在板端串口检查 systemctl status adbd。')
        raise AdbTransportUnavailable(f'还没有看到这块板卡的 USB 调试连接（{path}）。请等待板端 adbd 启动后重试，或核对 USB 接线。')
    if not registered and not rows:
        raise AdbTransportUnavailable('控制机 ADB 列表为空，请检查 USB 调试线和板端 ADB 服务。')
    inspect_other_ports = allow_relocation and bool(candidates)
    if relevant and not inspect_other_ports:
        if all(row[1] == 'no' for row in relevant):
            raise ConnectionError('控制机没有访问 ADB USB 设备的权限，请检查 USB 设备权限。')
        if all(row[1] == 'unauthorized' for row in relevant):
            raise ConnectionError('USB 调试未授权，请在板端授权控制机的 ADB 密钥')
        if registered and not allow_relocation and all(row[1] == 'offline' for row in relevant):
            raise AdbTransportUnavailable('登记端口的 USB 调试连接离线')
    from .usb_topology import usb_device
    match = None
    generations = {}
    unknown_hint = False
    deadline = time.monotonic() + 8
    if candidates:
        stage('matching-adb-board')
    for port, endpoint in candidates:
        generation = None
        if USB_PORT.fullmatch(port):
            generation = usb_device(port).get('generation')
            if require_unique and generation is None:
                raise ConnectionError('无法核实实时 ADB USB 连接，请重新检测')
            generations[port] = generation
        remaining = deadline - time.monotonic()
        if remaining <= 0:
            raise ConnectionError('USB 调试连接探测超时，请检查接线或登记板卡 USB 路径')
        timeout = min(3, remaining)
        facts = (scan.identity(endpoint, timeout, generation=generation) if scan is not None
                 else transport_identity(executable, endpoint, timeout))
        if time.monotonic() >= deadline:
            raise ConnectionError('USB 调试连接探测超时，请检查接线或登记板卡 USB 路径')
        if not _verified_adb_identity(facts):
            # An unanswered hint can only be followed by a direct registered hit.
            if (not facts and not require_unique and port == preferred != registered_port
                    and registered_port in online_ports):
                unknown_hint = True
                continue
            raise ConnectionError('无法核实在线 USB 调试连接的板号和启动编号，请重新检测')
        if facts['serial'] != serial:
            if unknown_hint:
                raise ConnectionError('无法核实在线 USB 调试连接的板号和启动编号，请重新检测')
            continue
        if match is not None:
            raise ConnectionError('多个 USB 调试连接报告同一板卡身份，请核对接线')
        match = port, endpoint, dict(facts, usb_generation=generation)
        # Only an explicit registration can select a live board directly.
        # A moved board or a strict binding requires a complete unique match.
        if port == registered_port and not require_unique:
            if usb_device(port).get('generation') != generation:
                raise ConnectionError('USB 连接已变化，请重新检测')
            if (target and scan is None and not unknown_hint and preferred != registered_port
                    and generations.get(preferred) is not None and generation is not None
                    and usb_device(preferred).get('generation') == generations[preferred]):
                _correct_adb_hint(manager, target, serial, port, preferred, generation)
            stage('verified-adb-port', port)
            return match
    if time.monotonic() >= deadline:
        raise ConnectionError('USB 调试连接探测超时，请检查接线或登记板卡 USB 路径')
    if any(usb_device(path).get('generation') != original for path, original in generations.items()):
        raise ConnectionError('USB 连接已变化，请重新检测')
    if match is None:
        if relevant and all(row[1] == 'offline' for row in relevant):
            raise AdbTransportUnavailable(f'{path} 的调试连接离线' if preferred else '控制机只发现离线的 USB 调试连接')
        raise AdbTransportUnavailable('未找到与当前板卡匹配的在线 USB 调试连接，请检查数据线和板端 ADB 服务')
    port, endpoint, facts = match
    if port == 'USB' and (require_unique or not usb_endpoints):
        raise ConnectionError('无法核实实时 ADB USB 连接，请重新检测')
    moved = registered_port and port != registered_port
    stage('verified-moved-adb-port' if moved else 'verified-adb-port', port)
    return match


def resolve_connection(executable, serial, registered, *, manager=None):
    port, _, facts = find_transport(executable, serial, registered, manager=manager, allow_relocation=True)
    if facts.get('uid') != '0':
        raise ConnectionError('当前板卡的 USB 调试连接缺少 root 权限')
    if registered:
        return dict(registered, usb_port=port, cases=list(dict.fromkeys([*registered['cases'], 'rtc-wake'])))
    consoles = [name for name in facts.get('consoles', '').split() if UART.fullmatch(name)]
    if len(consoles) != 1:
        raise ConnectionError('无法唯一确认板端串口控制台，请在硬件配置中登记接线')
    cases = ['reboot-aging', 'rtc-wake'] if facts.get('model') == COM260_IFX_MODEL else ['rtc-wake']
    return {'usb_port':port, 'uart':'/dev/' + consoles[0], 'cases':cases}


def adb_binding(manager, device, scan=None, *, require_unique=False):
    """Return the currently verified USB path for a board."""
    serial, generation = device.serial, device.connection_id
    if getattr(device, 'simulated', False) is True:
        raise TaskError('演示设备没有物理 USB 接线', 409)
    registry = getattr(manager, 'board_registry', manager.store)
    if not serial or not device.present or registry.has_conflict(serial):
        raise TaskError('板卡尚未在线或身份有冲突', 409)
    executable = platform_tools.adb_executable()
    if not executable:
        raise TaskError('控制机缺少 adb', 503)
    previous_wiring = getattr(device, 'adb_wiring', None)
    try:
        # Strict Windows discovery needs the full USB transport list even with a configured bus path.
        registered = None if require_unique and sys.platform == 'win32' else manager.hardware.board_tests.get(serial)
        port, _, facts = find_transport(executable, serial, registered, manager=manager, allow_relocation=True,
                                        scan=scan, require_unique=require_unique)
    except ConnectionError as error:
        if (scan is None and device.connection_id == generation
                and getattr(device, 'adb_wiring', None) is previous_wiring):
            device.adb_wiring = {}
        raise TaskError(str(error), 409) from error
    except (OSError, subprocess.TimeoutExpired) as error:
        raise TaskError('控制机暂时无法读取 USB 调试连接', 503) from error
    if (not (USB_PORT.fullmatch(port) or sys.platform == 'win32' and WINDOWS_ADB_BINDING.fullmatch(port))
            or device.serial != serial or device.connection_id != generation
            or not device.present or registry.has_conflict(serial)):
        raise TaskError('USB 连接已变化，请重新检测', 409)
    from .usb_topology import remember_adb_wiring, usb_device
    instance = facts.get('usb_generation')
    if USB_PORT.fullmatch(port) and (instance is None or usb_device(port).get('generation') != instance):
        raise TaskError('USB 连接已变化，请重新检测', 409)
    if scan is None:
        remember_adb_wiring(manager, device, serial, generation, port, instance)
    binding = {'serial': serial, 'connection_id': generation, 'usb_port': port, 'boot_id': facts['boot_id']}
    if require_unique:
        binding['usb_generation'] = instance
    return binding


def case_availability(manager, device):
    executable = platform_tools.adb_executable()
    if not executable:
        return {'test_cases': [], 'test_cases_reason': '控制机缺少 adb'}
    if not device.present or not device.serial:
        return {'test_cases': [], 'test_cases_reason': '请先连接并识别当前板卡的串口'}
    registered = manager.hardware.board_tests.get(device.serial)
    try:
        row = resolve_connection(executable, device.serial, registered, manager=manager)
    except ConnectionError as error:
        return {'test_cases': [], 'test_cases_reason': str(error)}
    except (OSError, subprocess.TimeoutExpired):
        return {'test_cases': [], 'test_cases_reason': 'USB 调试连接暂时不可用，请重试检测'}
    return {'test_cases': row['cases'], 'test_case_connection': {key: row[key] for key in ('usb_port', 'uart')}}


def verify_boot(facts, expected=None):
    root = facts.get('root', '').split()
    entry, esp = facts.get('entry', ''), facts.get('esp_partuuid', '')
    model = facts.get('model')
    disk_model = facts.get('disk_model', '').strip()
    if (model not in (PICO_ITX_MODEL, COM260_IFX_MODEL) or facts.get('multi_user') != 'active'
            or facts.get('distribution', '').strip('"') != 'debian' or not facts.get('firmware')
            or len(root) != 3 or root[1] != 'ext4' or 'rw' not in root[2].split(',')
            or not re.search(r'(?:\.ufshc|/ufs@[^/]*)(?:/|$)', facts.get('root_path', ''))
            or not disk_model or model == PICO_ITX_MODEL and disk_model != 'TY7B-128'
            or '/UFS(' not in entry or not BOOT_ID.fullmatch(esp.lower())
            or not BOOT_ID.fullmatch(root[0].lower())
            or '/HD(' in entry and esp.lower() not in entry.lower()):
        raise ValueError('未确认从预期的 UFS 启动项和根盘进入 Debian 多用户状态')
    identity = (model, facts['firmware'], root[0], esp, entry, disk_model)
    if expected is not None and identity != expected:
        raise ValueError('固件、EFI 启动项、ESP 或根盘与起始基线不一致')
    return identity


class SerialEvidence:
    def __init__(self, device, start=None):
        self.device = device
        self.offset = device.now_off() if start is None else start
        self.start = self.offset
        self.connection = device.connection_id
        self.data = bytearray()
        self.incomplete = False

    def read(self, current, *, allow_closed=False, limit=MAX_SERIAL):
        if (current is not self.device or self.connection != self.device.connection_id
                or not self.device.present and not allow_closed):
            self.incomplete = True
        with self.device.cv:
            end = self.device.base + len(self.device.buf)
            start = max(0, self.offset - self.device.base)
            self.incomplete |= self.offset < self.device.base
            left = max(0, limit - len(self.data))
            data = self.device.buf[start:start + left]
            self.data.extend(data)
            self.incomplete |= len(data) < end - max(self.offset, self.device.base)
            self.offset = end


class RebootSerialEvidence(SerialEvidence):
    """Keep the original dispatch window and at most one new UART capture."""

    def __init__(self, device, tag):
        super().__init__(device)
        self.issue_marker = re.compile(rb'(?m)^' + re.escape((tag + ' ISSUED').encode()) + rb'\r?$')
        self.nor_marker = re.compile(rb'(?m)^nor m:0x[0-9a-f]+ d:0x[0-9a-f]+')
        self.reopened = None
        self.active = None

    def read(self, current):
        self.active = None
        if self.device.connection_id != self.connection:
            self.incomplete = True
            return
        budget = MAX_SERIAL - (len(self.reopened.data) if self.reopened is not None else 0)
        super().read(self.device, allow_closed=True, limit=budget)
        if current is None or not current.present or current.stop.is_set():
            return
        if current is self.device and self.reopened is None:
            self.active = self
            return
        if (self.device.present or not self.device.stop.is_set() or current.board is not self.device.board
                or current.serial != self.device.serial or not self.device.by_path
                or current.by_path != self.device.by_path or current.connection_id == self.connection):
            self.incomplete = True
            return
        if self.reopened is None:
            if self.issue_marker.search(self.data) is None:
                self.incomplete = True
                return
            with current.cv:
                start = current.base + len(current.buf) - current.bytes
            self.reopened = SerialEvidence(current, start=start)
        if current is not self.reopened.device or current.connection_id != self.reopened.connection:
            self.incomplete = True
            return
        self.reopened.read(current, limit=MAX_SERIAL - len(self.data))
        self.incomplete |= self.reopened.incomplete
        self.active = self.reopened

    def boot_marker(self):
        issued = self.issue_marker.search(self.data)
        if self.incomplete or self.active is None or not issued:
            return False
        capture = self.reopened.data if self.reopened is not None else self.data[issued.end():]
        return self.nor_marker.search(capture) is not None

    def archive(self):
        captures = [self, self.reopened] if self.reopened is not None else [self]
        return b''.join(capture.data for capture in captures), [
            {'connection_id': capture.connection, 'offset': capture.start, 'size': len(capture.data)}
            for capture in captures]


def reboot_media(verified):
    return dict(zip(('model', 'firmware', 'root_uuid', 'esp', 'entry', 'disk'), verified))


class BoardCase:
    def __init__(self, manager, device, row, case, rounds, seconds, executable, custom=None, *, actor='web'):
        self.manager, self.device, self.serial = manager, device, device.serial
        self.row, self.case, self.rounds, self.seconds = row, case, rounds, seconds
        self.adb = executable
        self.maintenance = maintenance_for(manager)
        self.connection = device.connection_id
        self.board = device.board
        self.custom = custom
        self.actor = actor
        self.registered = manager.hardware.board_tests.get(self.serial)

    def command(self, *args):
        return adb_command(self.adb, *args)

    def endpoint(self):
        listing = self.command('devices', '-l')
        if listing.returncode:
            raise ConnectionError('无法读取本机 USB 调试设备')
        return select_transport(listing.stdout, self.row['usb_port'])

    def facts(self, endpoint, record):
        response = self.command('-t', endpoint, 'shell', IDENTITY + (BOOT_FACTS if self.case == 'reboot-aging' else ''))
        record.update({'transport_id': endpoint, 'usb_port': self.row['usb_port'],
                       'stdout': response.stdout[:8192], 'stderr': response.stderr[:2048],
                       'exit_code': response.returncode})
        values = dict(line.split('=', 1) for line in response.stdout.splitlines() if '=' in line)
        if response.returncode or not values.get('serial') or not BOOT_ID.fullmatch(values.get('boot_id', '')):
            raise ConnectionError('板卡身份回读尚未完成')
        if values['serial'] != self.serial:
            raise ValueError('USB 路径上的板卡序列号与任务目标不同')
        return values

    def artifact(self, context, name, source):
        size = source.tell()
        if not size:
            return None
        artifacts = self.manager.artifacts
        row = artifacts.create('download', name, size, self.actor, self.serial, context.id)
        try:
            source.seek(0)
            offset = 0
            while chunk := source.read(65536):
                artifacts.append(row['id'], offset, chunk, self.actor, self.serial, context.id)
                offset += len(chunk)
            return artifacts.seal(row['id'], self.actor, self.serial, context.id)['id']
        except Exception:
            artifacts.fail(row['id'], context.id)
            raise

    def preflight(self, context, row):
        deadline = time.monotonic() + 20
        while True:
            context.check()
            try:
                endpoint = self.endpoint()
                return endpoint, self.facts(endpoint, row['preflight'])
            except (ConnectionError, OSError, subprocess.TimeoutExpired):
                if time.monotonic() >= deadline:
                    raise ConnectionError('板卡 USB 调试连接未恢复，未触发本轮') from None
                if context.cancelled.wait(1):
                    context.check()

    def observe(self, tag, before, baseline, evidence, row, *, step_timeout=None, expected=''):
        timeout = 235 if self.case == 'rtc-wake' else 180
        if self.case not in CASES:
            timeout = (step_timeout if step_timeout is not None else self.custom['timeout']) + 25
        deadline = time.monotonic() + timeout
        result_line = re.compile(re.escape(tag.encode()) + rb' RESULT (\{[^\n]*\})\r*\n')
        while time.monotonic() < deadline:
            evidence.read(getattr(self.board, 'connection', None))
            row['armed'] = (tag + ' ARMED').encode() in evidence.data
            row['issued_on_board'] = (tag + ' ISSUED').encode() in evidence.data
            row['suspend_exit_seen'] = b'PM: suspend exit' in evidence.data
            match = result_line.search(evidence.data)
            if match:
                try:
                    result = json.loads(match[1])
                    if (result['serial'] != self.serial or result['boot_id'] != before['boot_id']
                            or result['status'] not in ('passed', 'failed', 'uncertain')):
                        return 'uncertain', '串口结果的身份无法核对'
                    if (result['status'] != 'passed' or (self.case == 'rtc-wake' and row['armed'])
                            or (self.case not in CASES and row['issued_on_board'])):
                        row['boot_after'] = result['boot_id']
                        row['round_finished'] = True
                        if self.case == RTC_WAKE_CASE:
                            row['rtc_preflight'] = result.get('rtc_preflight') is True
                            if isinstance(result.get('rtc_wake'), dict):
                                row['rtc_wake'] = result['rtc_wake']
                        if step_timeout is not None and result['status'] == 'passed' and expected:
                            marker = re.compile(re.escape(tag.encode()) + rb' OUTPUT\r*\n')
                            start = marker.search(evidence.data, 0, match.start())
                            end = evidence.data.rfind(tag.encode() + b' OUTPUT-END', 0, match.start())
                            if not start or end < start.end() or evidence.incomplete:
                                return 'uncertain', '本条命令的串口输出记录不完整'
                            row['expected_matched'] = evidence.data.find(expected.encode(), start.end(), end) >= 0
                            if not row['expected_matched']:
                                return 'failed', '未看到预期串口输出'
                        return result['status'], result['reason'][:256]
                except (ValueError, KeyError, TypeError):
                    pass
            if self.case == 'reboot-aging':
                readback = {}
                try:
                    after = self.facts(self.endpoint(), readback)
                    if after['boot_id'] != before['boot_id'] and after.get('multi_user') == 'active':
                        row['boot_after'] = after['boot_id']
                        row['round_finished'] = True
                        verified = verify_boot(after, baseline)
                        if isinstance(evidence, RebootSerialEvidence):
                            evidence.read(getattr(self.board, 'connection', None))
                            if evidence.boot_marker():
                                row['reboot_observation'] = {
                                    'serial': self.serial, 'usb_port': self.row['usb_port'], 'boot_id': after['boot_id'],
                                    'media': reboot_media(verified), 'uart_before': evidence.connection,
                                    'uart_after': evidence.active.connection, 'issued': True, 'nor': True}
                                return 'passed', '已核对新启动编号、NOR、UFS 和 Debian'
                        elif row['issued_on_board'] and re.search(rb'(?m)^nor m:0x[0-9a-f]+ d:0x[0-9a-f]+', evidence.data):
                            return 'passed', '已核对新启动编号、NOR、UFS 和 Debian'
                except (ConnectionError, OSError, subprocess.TimeoutExpired):
                    pass
                except ValueError as error:
                    return ('failed' if row.get('boot_after') else 'uncertain'), str(error)
                finally:
                    if readback:
                        row['last_readback'] = readback
            time.sleep(1)
        row['timeout_seconds'] = timeout
        return 'uncertain', '观察超时，本轮证据不足'

    def run(self, context):
        from .native_board_tasks import NativeShellCaseTaskStore
        native = isinstance(context.store, NativeShellCaseTaskStore)
        native_rtc = native and self.case == RTC_WAKE_CASE
        native_reboot = native and self.case == REBOOT_CASE
        recent, completed = [], 0
        result = {'case': self.case, 'completed_rounds': 0, 'recent_rounds': recent}
        if self.case not in CASES:
            result.update(case_name=self.custom['name'], case_revision=self.custom['revision'])
        first_issue = None
        report = serial_log = None
        in_flight = False
        try:
            report = tempfile.TemporaryFile()
            serial_log = tempfile.TemporaryFile()
            if not self.device.present or self.device.stop.is_set() or self.device.connection_id != self.connection:
                raise TaskError('板卡串口连接已改变', 409)
            if self.manager.hardware.board_tests.get(self.serial) != self.registered:
                raise TaskError('板卡用例接线已变化', 409)
            script = Path(__file__).with_name('board_case_target.py').read_text(encoding='utf-8')
            start = time.monotonic()
            baseline = None
            expected_boot = None
            for number in range(1, (self.rounds or 10000) + 1):
                if context.cancelled.is_set():
                    break
                if number > 1 and self.seconds and time.monotonic() - start >= self.seconds:
                    break
                context.progress(completed, self.rounds or 0, 'board-test-round')
                row = {'round': number, 'trigger': 'not-issued', 'preflight': {}}
                evidence = None
                try:
                    device = getattr(self.board, 'connection', None)
                    if device is None or not device.present:
                        raise ValueError('未确认目标板串口连接')
                    if self.manager.hardware.board_tests.get(self.serial) != self.registered:
                        raise ValueError('板卡用例接线已变化')
                    endpoint, before = self.preflight(context, row)
                    row['boot_before'] = before['boot_id']
                    if expected_boot is not None and before['boot_id'] != expected_boot:
                        raise ValueError('轮次之间出现未经本任务确认的启动')
                    if self.case == 'reboot-aging':
                        baseline = verify_boot(before, baseline)
                    if native_reboot:
                        if getattr(self.board, 'connection', None) is not device or not device.present or device.stop.is_set():
                            raise ValueError('重启准备期间串口连接已变化，未触发本轮')
                        evidence = RebootSerialEvidence(device, f'DECKLAB-CASE {context.id} {number}')
                    else:
                        evidence = SerialEvidence(device)
                    steps = self.custom.get('commands', []) if self.case not in CASES else []
                    if steps:
                        row['commands'] = []
                        deadline = time.monotonic() + self.custom['timeout']
                    for index, step in enumerate(steps or [None], 1):
                        context.check()
                        tag = f'DECKLAB-CASE {context.id} {number}'
                        unit = f'decklab-case-{context.id}-{number}'
                        current = row
                        target_case, arguments, observation = self.case, [], {}
                        if step is not None:
                            remaining = deadline - time.monotonic()
                            if remaining <= 0:
                                row.update(status='failed', reason=f'第 {index} 条命令开始前已达到本轮超时')
                                break
                            tag += f' STEP {index}'
                            unit += f'-{index}'
                            current = {'index': index, 'expected': step['expected']}
                            target_case = 'shell-step'
                            timeout = math.ceil(remaining)
                            arguments = [base64.b64encode(step['command'].encode()).decode(), str(timeout)]
                            observation = {'step_timeout': timeout, 'expected': step['expected']}
                        elif self.case not in CASES:
                            target_case = 'shell'
                            arguments = [base64.b64encode(self.custom['script'].encode()).decode(), str(self.custom['timeout'])]
                        payload = 'LC_ALL=C ' + shlex.join(['systemd-run', '--no-block', '--collect', '--unit=' + unit,
                                                           '--property=RuntimeMaxSec=230s', '/usr/bin/python3', '-c', script,
                                                           target_case, self.row['uart'], tag, self.serial, before['boot_id'],
                                                           *arguments])
                        if not native:
                            context.issued()
                        if step is not None:
                            row['commands'].append(current)
                            result.update(current_command=index, total_commands=len(steps))
                        current.update(trigger='unknown', service=unit)
                        result.update(in_flight=number, service=unit)
                        receipt = {'command': payload, 'started_at': time.time(), 'state': 'running',
                                   'usb_port': self.row['usb_port'], 'transport_id': endpoint,
                                   'round': number, 'exit_code': None,
                                   'serial_window': {'connection_id': evidence.connection, 'start_off': evidence.offset}}
                        result['adb_receipt'] = receipt
                        if native_rtc:
                            result.pop('rtc_observation', None)
                            receipt['rtc_boot'] = before['boot_id']
                        if native_reboot:
                            result.pop('reboot_observation', None)
                            receipt.update(reboot_boot=before['boot_id'], reboot_media=reboot_media(baseline))
                        if native:
                            context.issued(result)
                        else:
                            context.store.update(context.id, result=result)
                        in_flight = True
                        try:
                            submitted = self.command('-t', endpoint, 'shell', payload)
                            current['submit'] = {'exit_code': submitted.returncode, 'stdout': submitted.stdout[:2048],
                                                 'stderr': submitted.stderr[:2048]}
                            receipt.update(adb_exit_code=submitted.returncode, finished_at=time.time())
                            for name in ('stdout', 'stderr'):
                                data = getattr(submitted, name).encode()
                                receipt[name] = data[:1024].decode(errors='replace')
                                receipt[name + '_truncated_bytes'] = max(0, len(data) - 1024)
                            if submitted.returncode == 0:
                                current['trigger'] = 'acknowledged'
                                receipt.update(state='exited', exit_code=0)
                            elif rejected := START_REJECTED.search(submitted.stderr[:2048]):
                                current.update(trigger='not-issued', status='failed',
                                               reason='临时服务启动失败：' + rejected[0][:220])
                                in_flight = False
                                receipt.update(state='rejected', exit_code=submitted.returncode)
                                if not native:
                                    context.mark_outcome('not-issued' if index == 1 else 'observed')
                            else:
                                receipt['state'] = 'unconfirmed'
                        except (OSError, subprocess.TimeoutExpired) as error:
                            current['submit'] = {'error': '触发回执未收到，继续观察原轮次'}
                            receipt.update(state='unconfirmed', finished_at=time.time())
                            if isinstance(error, subprocess.TimeoutExpired):
                                for name in ('stdout', 'stderr'):
                                    data = getattr(error, name) or b''
                                    if isinstance(data, str):
                                        data = data.encode()
                                    receipt[name] = data[:1024].decode(errors='replace')
                                    receipt[name + '_truncated_bytes'] = max(0, len(data) - 1024)
                        context.store.update(context.id, result=result)
                        if in_flight:
                            current['status'], current['reason'] = self.observe(tag, before, baseline, evidence, current, **observation)
                            in_flight = not current.get('round_finished', False)
                            if native_rtc:
                                wake = rtc_wake_observation(current, self.serial, current['status'], not evidence.incomplete)
                                in_flight = wake is None
                                if wake is not None:
                                    result['rtc_observation'] = wake
                                elif current['status'] == 'passed':
                                    current.update(status='uncertain', reason='RTC 唤醒证据不完整，需确认板端服务和闹钟状态')
                            if native_reboot:
                                verified = current.get('reboot_observation')
                                in_flight = verified is None
                                if verified is not None:
                                    result['reboot_observation'] = verified
                        if native and not in_flight:
                            context.store.observed_case_step(context.id, result)
                        if evidence.incomplete and current['status'] == 'passed':
                            current.update(status='uncertain', reason='原串口证据有缺口')
                        if step is not None:
                            if current.get('round_finished') and not native:
                                context.mark_outcome('observed')
                            row.update(status=current['status'], reason=current['reason'], service=unit,
                                       trigger=current['trigger'], boot_after=current.get('boot_after'))
                            if current['status'] != 'passed':
                                row['reason'] = f"第 {index} 条命令 · {current['reason']}"
                                if current.get('expected_matched') is False:
                                    row['failed_expected'] = step['expected']
                            elif index == len(steps):
                                row['reason'] = '全部命令及预期串口输出通过'
                        if current['status'] != 'passed':
                            break
                except (ConnectionError, OSError, ValueError, subprocess.TimeoutExpired) as error:
                    row.update(status='uncertain', reason=str(error)[:256])
                except TaskCancelled:
                    if not row.get('commands'):
                        break
                    row.update(status='cancelled', reason='已停止，剩余命令未执行')
                if evidence:
                    row['serial_incomplete'] = evidence.incomplete
                    captured = evidence.data
                    if native_reboot:
                        captured, row['serial_segments'] = evidence.archive()
                    if captured:
                        offset = serial_log.tell()
                        if offset + len(captured) <= self.manager.artifacts.policy.max_file:
                            try:
                                serial_log.write(captured)
                                row.update(serial_offset=offset, serial_size=len(captured),
                                           serial_lines=captured.count(b'\n') + int(not captured.endswith(b'\n')))
                            except OSError as error:
                                row['serial_artifact_error'] = str(error)
                        else:
                            row['serial_artifact_error'] = '本次串口归档已达到文件大小上限'
                if row['status'] == 'passed':
                    completed += 1
                    expected_boot = row.get('boot_after')
                    if not native:
                        context.mark_outcome('observed')
                else:
                    first_issue = row
                report.write((json.dumps(row, ensure_ascii=False) + '\n').encode())
                summary = round_summary(row)
                if first_issue:
                    result['first_issue'] = summary
                recent.append(summary)
                del recent[:-20]
                result.update(completed_rounds=completed, in_flight=None)
                result.pop('current_command', None)
                context.store.update(context.id, result=result)
                if first_issue or context.cancelled.is_set():
                    break
            if serial_log.tell():
                try:
                    result['serial_artifact_id'] = self.artifact(context, f'{context.id}-serial.log', serial_log)
                except (OSError, TaskError) as error:
                    result['serial_artifact_error'] = str(error)
            if report.tell():
                try:
                    result['report_artifact_id'] = self.artifact(context, f'{context.id}-rounds.jsonl', report)
                except (OSError, TaskError) as error:
                    result['report_artifact_error'] = str(error)
            context.store.update(context.id, result=result)
            context.check()
            if first_issue:
                raise TaskError(first_issue['reason'], 502)
            context.progress(completed, self.rounds or 0, 'board-test-completed')
            return result
        finally:
            if report:
                report.close()
            if serial_log:
                serial_log.close()
            if native:
                context.store.finish_case_cleanup(context.id)
            elif in_flight:
                self.maintenance.keep_recovery(context.id)
                FlashStore(self.manager.store).update_details(context.id, {'recovery_required': True})
            else:
                self.maintenance.release(context.id, confirmed=True)


def start(manager, device, payload, actor, *, maintainer=False):
    registry_owner = getattr(manager.tasks, 'registry_owner', None)
    if actor != 'web':
        fleet = actor.startswith('fleet/')
        if not fleet and not (maintainer and registry_owner is not None and registry_owner.supports_board
                              and re.fullmatch(r'shared-agent/[a-f0-9]{16}', actor)):
            raise TaskError('板卡用例需要主访问身份、单板维护授权或中心分配授权', 403)
        ownership = ownership_for(manager)
        if ownership is None:
            raise TaskError('板卡执行权限暂不可核对', 503)
        ownership.check(device.serial, actor, required=fleet)
    if set(payload) - {'kind', 'key', 'serial', 'actor', 'client_id', 'connection_id', 'request_id',
                       'case', 'case_revision', 'rounds', 'seconds'}:
        raise TaskError('用例仅接受已保存的用例和轮数或时长')
    case, rounds, seconds = payload.get('case'), payload.get('rounds'), payload.get('seconds')
    if ((rounds is None) == (seconds is None) or
            (rounds is not None and (type(rounds) is not int or not 1 <= rounds <= 10000)) or
            (seconds is not None and (type(seconds) is not int or not 1 <= seconds <= 7 * 86400))):
        raise TaskError('请填写轮数或时长')
    registered = manager.hardware.board_tests.get(device.serial)
    executable = platform_tools.adb_executable()
    revision = payload.get('case_revision')
    custom_case = isinstance(case, str) and CUSTOM_CASE.fullmatch(case) is not None
    if ((custom_case and (type(revision) is not int or revision < 1))
            or (not custom_case and 'case_revision' in payload)):
        raise TaskError('请重新选择所保存的用例版本')
    if case not in CASES and not custom_case:
        raise TaskError('未知板卡用例')
    request_id = payload.get('request_id')
    inputs = {'serial': device.serial, 'case': case, 'rounds': rounds, 'seconds': seconds}
    if custom_case:
        inputs['case_revision'] = revision
    digest = manager.tasks.store.request_digest(inputs)
    validate_request(request_id, digest)
    if registry_owner is None:
        previous = FlashStore(manager.store).find_request(actor, request_id, digest)
    else:
        previous = registry_owner.match_board_request(actor, request_id, digest, kind='board-test')
    if previous is not None:
        return manager.tasks.store.get(previous)
    if not executable:
        raise TaskError('控制机缺少 adb', 409)
    try:
        row = resolve_connection(executable, device.serial, registered, manager=manager)
    except ConnectionError as error:
        raise TaskError(str(error), 409) from error
    except (OSError, subprocess.TimeoutExpired) as error:
        raise TaskError('USB 调试连接暂时不可用，请重试检测', 409) from error
    if case == 'reboot-aging' and case not in row['cases']:
        raise TaskError('软件重启老化用例需要配置预期的启动环境', 409)
    custom = None
    if custom_case:
        if registry_owner is not None:
            custom = dict(registry_owner.board_case_library('lookup', id=case, revision=revision), kind='shell')
        else:
            with manager.store.lock:
                saved = manager.store.db.execute('SELECT * FROM board_test_cases WHERE id=? AND revision=?', (case, revision)).fetchone()
            if saved is None:
                raise TaskError('用例已更新，重新选择后再运行', 409)
            custom = saved_case(saved)
    if not device.present or device.connection_id != payload['connection_id']:
        raise TaskError('板卡串口连接已变化', 409)
    if manager.hardware.board_tests.get(device.serial) != registered:
        raise TaskError('板卡用例接线已变化', 409)
    operation = BoardCase(manager, device, row, case, rounds, seconds, executable, custom=custom,
                          actor=actor if maintainer else 'web')
    case_fields = {}
    if registry_owner is not None:
        if custom_case:
            case_fields['case_run'] = {'id': case, 'revision': revision, 'rounds': rounds, 'seconds': seconds}
        elif case in (RTC_WAKE_CASE, REBOOT_CASE):
            case_fields['case_run'] = {'id': case, 'builtin': True, 'rounds': rounds, 'seconds': seconds}
        if maintainer and actor != 'web':
            case_fields['case_run']['maintainer'] = True
    return manager.tasks.start_board('board-test', actor, request_client_id(payload), device.serial, operation.run,
        request_id=request_id, input_digest=digest, details={'attempt_id': request_id}, resources=['board-test-usb:' + row['usb_port']],
        maintenance=operation.maintenance, connection_id=device.connection_id, tracks_outcome=True, **case_fields)
