"""Private, versioned Web configuration layered over the launch environment."""
from copy import deepcopy
from contextlib import contextmanager, suppress
import hashlib
import json
import os
from pathlib import Path
import re
import secrets
import stat
import sys
import tempfile
import threading

from .request_json import load_object
from .network import https_listen_addresses, station_https_origin


class SettingsError(ValueError):
    def __init__(self, message, status=400, *, blocking_task_id=None):
        super().__init__(message)
        self.status = status
        self.blocking_task_id = blocking_task_id


DEFAULTS = {
    'BACKEND_URL': '', 'BACKEND_TOKEN': '', 'BACKEND_CA': '',
    'BACKEND_BIND': '127.0.0.1', 'BACKEND_PORT': '8899', 'BACKEND_CERT': '', 'BACKEND_KEY': '',
    'BASE': '', 'STATIC': '', 'SOCKET': '', 'HANDOFF': '', 'BY_PATH': '',
    'RESCUE_BIN': '/usr/local/sbin/decklab-rescue.sh', 'PORT': '8898', 'HTTPS_PORT': '8443',
    'HTTPS_CERT_MODE': 'auto', 'HTTPS_CERT': '', 'HTTPS_KEY': '', 'HTTPS_LISTEN_ADDRESSES': '',
    'BIND': '127.0.0.1', 'PUBLIC_ORIGIN': '', 'AUTH_TOKEN': '', 'AGENT_TOKENS_FILE': '',
    'TRUST_LOOPBACK': '0', 'MCP_ENABLED': '1', 'MCP_PYTHON': '',
    'MCP_ALLOWED_HOSTS': '', 'BAUD': '115200', 'DATA_BITS': '8', 'PARITY': 'N',
    'STOP_BITS': '1', 'FLOW_CONTROL': 'none', 'NEWLINE': 'auto',
    'SSH_USER': 'root', 'SSH_PASSWORD': 'bianbu', 'CONSOLE_USER': '',
    'CONSOLE_PASSWORD': '', 'PROBE': 'linux', 'PROBE_COMMAND': '',
    'AUTO_CONFIGURE_SSH': '1', 'PROFILES': '', 'HARDWARE': '', 'FLASH': '', 'DESKTOP': '',
    'FLASH_EXECUTOR': '', 'FLASH_LOADERS': '', 'FLASH_K3_USB_SPEED': 'auto', 'FLASH_USB2_PORTS': '',
    'LOG_RETENTION_DAYS': '0', 'LOG_RETENTION_KEEP_MARKED': '1', 'DISK_MIN_FREE_MB': '1024',
    'TEAM_CATALOGUE_URL': '', 'TEAM_CATALOGUE_TOKEN': '',
    'IMAGE_INTERNAL_BROWSE': '', 'IMAGE_INTERNAL_DOWNLOAD': '',
    'DISK_MIN_FREE_PERCENT': '5', 'TRANSFER_MAX_FILES': '128',
    'TRANSFER_MAX_FILE_BYTES': str(8 * 1024 ** 3),
    'TRANSFER_MAX_TOTAL_BYTES': str(32 * 1024 ** 3),
    'TRANSFER_MIN_FREE_BYTES': str(256 * 1024 ** 2),
    'TRANSFER_IDLE_SECONDS': '3600', 'TRANSFER_RETENTION_SECONDS': str(7 * 86400),
    'UI_LANGUAGE': 'auto', 'SCROLLBACK': str(256 * 1024), 'SSH_LIMIT': '8',
    'SSH_IDLE': '1800', 'SHARE_SECONDS': '86400',
}
DOCUMENTS = {'profiles': 'PROFILES', 'hardware': 'HARDWARE', 'flash': 'FLASH', 'desktop': 'DESKTOP',
             'agent_tokens': 'AGENT_TOKENS_FILE'}
DOCUMENT_LIMITS = {'profiles': 65536, 'hardware': 512 * 1024, 'desktop': 65536,
                   'flash': 1024 ** 2, 'agent_tokens': 65536}
CHOICES = {'PARITY': ['N', 'E', 'O'], 'DATA_BITS': ['5', '6', '7', '8'],
           'STOP_BITS': ['1', '2'], 'FLOW_CONTROL': ['none', 'rtscts', 'xonxoff'],
           'NEWLINE': ['auto', 'cr', 'lf', 'crlf'], 'PROBE': ['linux', 'custom', 'manual'],
           'MCP_ENABLED': ['0', '1'], 'TRUST_LOOPBACK': ['0', '1'], 'LOG_RETENTION_KEEP_MARKED': ['0', '1'],
           'AUTO_CONFIGURE_SSH': ['0', '1', 'false', 'true'], 'FLASH_K3_USB_SPEED': ['auto', 'usb2']}
CHOICES['UI_LANGUAGE'] = ['auto', 'en', 'zh-CN']
CHOICES['HTTPS_CERT_MODE'] = ['auto', 'center-issued', 'provided', 'self-signed']
LIVE_FIELDS = {'TEAM_CATALOGUE_URL', 'TEAM_CATALOGUE_TOKEN', 'FLASH_K3_USB_SPEED', 'FLASH_USB2_PORTS'}
SENSITIVE = {'TEAM_CATALOGUE_TOKEN', 'BACKEND_TOKEN', 'AUTH_TOKEN', 'SSH_PASSWORD', 'CONSOLE_PASSWORD'}
CONTROL = {'BACKEND_URL', 'BACKEND_TOKEN', 'BACKEND_CA', 'PORT', 'HTTPS_PORT', 'BIND', 'PUBLIC_ORIGIN', 'AUTH_TOKEN', 'AGENT_TOKENS_FILE', 'TRUST_LOOPBACK',
           'HTTPS_CERT_MODE', 'HTTPS_CERT', 'HTTPS_KEY', 'HTTPS_LISTEN_ADDRESSES', 'MCP_ENABLED', 'MCP_PYTHON', 'MCP_ALLOWED_HOSTS',
           'STATIC', 'UI_LANGUAGE', 'SHARE_SECONDS'}
SHARED = {'BASE', 'SOCKET'}
PATHS = {'BACKEND_CA', 'BACKEND_CERT', 'BACKEND_KEY', 'BASE', 'STATIC', 'SOCKET', 'HANDOFF', 'BY_PATH', 'RESCUE_BIN',
         'AGENT_TOKENS_FILE', 'MCP_PYTHON', 'PROFILES', 'HARDWARE', 'FLASH', 'DESKTOP', 'FLASH_EXECUTOR',
         'FLASH_LOADERS', 'HTTPS_CERT', 'HTTPS_KEY'}
REDACTED = {'$redacted': True}
_HA_SCOPE_REF = re.compile(r'decklab-local-ha-scope-v1-[0-9a-f]{32}')
_HA_SCOPE_LIMIT = 2 * DOCUMENT_LIMITS['hardware'] + 128 * 1024
_LOCK = threading.RLock()


@contextmanager
def _disk_lock(path):
    """Serialize CAS commits even when two control processes share storage."""
    path.parent.mkdir(mode=0o700, parents=True, exist_ok=True)
    descriptor = os.open(str(path) + '.lock', os.O_RDWR | os.O_CREAT, 0o600)
    try:
        if os.name == 'nt':
            import msvcrt
            # Windows permits locking a byte past EOF. Writing to an empty
            # lock file here would race another writer's lock acquisition.
            os.lseek(descriptor, 0, os.SEEK_SET)
            msvcrt.locking(descriptor, msvcrt.LK_LOCK, 1)
        else:
            import fcntl
            fcntl.flock(descriptor, fcntl.LOCK_EX)
        yield
    finally:
        os.close(descriptor)


def _bytes(document):
    return json.dumps(document, ensure_ascii=False, sort_keys=True, allow_nan=False).encode('utf-8')


def _revision_source(saved, document):
    return {'saved': saved, 'external_documents': {key: value for key, value in document['documents'].items()
                                                   if key not in saved.get('documents', {})}}


def _ha_connections(record):
    hardware = record.get('documents', {}).get('hardware', {})
    connections = hardware.get('home_assistant', {}) if isinstance(hardware, dict) else {}
    return connections if isinstance(connections, dict) else {}


def _ha_scope_ref(record):
    reference = None
    for origin, connection in _ha_connections(record).items():
        token = connection.get('secret_token') if isinstance(connection, dict) else None
        if isinstance(token, str) and _HA_SCOPE_REF.fullmatch(token):
            if reference or connection != {'secret_token': token, 'slots': {}}:
                raise SettingsError('Home Assistant 兼容配置已变化，请恢复原控制器配置')
            reference = (origin, token)
    return reference


def _inline_ha_scopes(record):
    return {origin: connection for origin, connection in _ha_connections(record).items()
            if isinstance(connection, dict) and 'controller_tokens' in connection}


def _redact(value, key=''):
    if any(word in key.lower() for word in ('password', 'token', 'secret', 'private_key')):
        return deepcopy(REDACTED) if value else value
    if isinstance(value, dict):
        return {name: _redact(item, name) for name, item in value.items()}
    if isinstance(value, list):
        return [_redact(item) for item in value]
    return value


def _restore(value, old):
    if value == REDACTED:
        if old is None:
            raise SettingsError('隐藏字段没有现有值，请填写后再导入')
        return deepcopy(old)
    if isinstance(value, dict):
        previous = old if isinstance(old, dict) else {}
        return {key: _restore(item, previous.get(key)) for key, item in value.items()}
    if isinstance(value, list):
        previous = old if isinstance(old, list) else []
        return [_restore(item, previous[index] if index < len(previous) else None)
                for index, item in enumerate(value)]
    return value


def _atomic(path, data, *, mode=0o600):
    path = Path(path)
    path.parent.mkdir(mode=0o700, parents=True, exist_ok=True)
    descriptor, temporary = tempfile.mkstemp(prefix='.settings-', dir=path.parent)
    try:
        with os.fdopen(descriptor, 'wb') as target:
            if mode != 0o600:
                os.fchmod(target.fileno(), mode)
            target.write(data)
            target.flush()
            os.fsync(target.fileno())
        os.replace(temporary, path)
    finally:
        if os.path.exists(temporary):
            os.unlink(temporary)


def _shape(record):
    if (not isinstance(record, dict) or type(record.get('version')) is not int or record.get('version') != 1
            or set(record) - {'version', 'environment', 'documents'}):
        raise SettingsError('配置格式必须为 version 1')
    env, docs = record.get('environment', {}), record.get('documents', {})
    if (not isinstance(env, dict) or set(env) - set(DEFAULTS)
            or not isinstance(docs, dict) or set(docs) - set(DOCUMENTS)):
        raise SettingsError('存在未知配置项')
    for name, value in env.items():
        if not isinstance(value, str) or len(value.encode('utf-8')) > 16384 or '\x00' in value:
            raise SettingsError('配置值无效：' + name)
        if name != 'PROBE_COMMAND' and ('\r' in value or '\n' in value):
            raise SettingsError('配置必须为单行：' + name)
        if name == 'FLASH_USB2_PORTS' and value and any(
                not re.fullmatch(r'[0-9]{1,3}(?:\.[0-9]{1,3})*', port.strip()) for port in value.split(',')):
            raise SettingsError('USB 路径请按设备列表中的数字填写，多个路径用逗号分隔')
        if name in CHOICES and value not in CHOICES[name]:
            raise SettingsError('选项无效：' + name)
    for name, document in docs.items():
        if not isinstance(document, dict) or len(_bytes(document)) > DOCUMENT_LIMITS[name]:
            raise SettingsError('配置文档类型或大小无效：' + name)
    return env, docs


def default_environment(environment):
    env = {name: environment.get('DECKLAB_' + name, value) for name, value in DEFAULTS.items()}
    root = str(Path(__file__).resolve().parents[1])
    env['BASE'] = environment.get('DECKLAB_BASE', str(Path(sys.executable).parent / 'data')
                                  if sys.platform == 'win32' else root)
    env['STATIC'] = environment.get('DECKLAB_STATIC') or str(getattr(sys, '_MEIPASS', root))
    env['SOCKET'] = environment.get('DECKLAB_SOCKET', str(Path(env['BASE']) / 'decklab.sock'))
    env['HANDOFF'] = environment.get('DECKLAB_HANDOFF', str(Path(env['BASE']) / 'collector-handoff.json'))
    env['BY_PATH'] = environment.get('DECKLAB_BY_PATH', 'Windows COM' if sys.platform == 'win32'
                                     else '/dev/serial/by-path')
    env['RESCUE_BIN'] = environment.get('DECKLAB_RESCUE_BIN', '' if sys.platform == 'win32'
                                       else DEFAULTS['RESCUE_BIN'])
    env['CONSOLE_USER'] = environment.get('DECKLAB_CONSOLE_USER', env['SSH_USER'])
    env['CONSOLE_PASSWORD'] = environment.get('DECKLAB_CONSOLE_PASSWORD', env['SSH_PASSWORD'])
    env['AUTO_CONFIGURE_SSH'] = environment.get('DECKLAB_AUTO_CONFIGURE_SSH', '1' if env['PROBE'] == 'linux' else '0')
    return env


class WebSettings:
    guard = _LOCK

    def __init__(self, path, environment=None):
        self.path = Path(path)
        self.environment = dict(os.environ if environment is None else environment)

    @property
    def _ha_scope_path(self):
        return self.path.with_name(self.path.name + '.ha-scopes')

    @property
    def _serial_controller_path(self):
        return self.path.with_name(self.path.name + '.serial-controller-numbers')

    def serial_controller_numbers(self):
        from .esphome_control import IDENTITY
        try:
            with self._serial_controller_path.open('rb') as source:
                raw = source.read(2 * 1024 ** 2 + 1)
            if len(raw) > 2 * 1024 ** 2:
                raise ValueError()
            numbers = load_object(raw)
            if (any(not IDENTITY.fullmatch(identity) or type(number) is not int or not 1 <= number <= 9999
                    for identity, number in numbers.items()) or len(set(numbers.values())) != len(numbers)):
                raise ValueError()
            return numbers
        except FileNotFoundError:
            return {}
        except (OSError, ValueError):
            raise SettingsError('串口控制器编号无法读取，请恢复原配置') from None

    def save_serial_controller_number(self, identity, number):
        from .tasks import TaskError
        # Keep control-board labels apart from board wiring that existing
        # releases must still accept when the workstation is rolled back.
        with _LOCK, _disk_lock(self._serial_controller_path):
            numbers = self.serial_controller_numbers()
            if any(other != identity and used == number for other, used in numbers.items()):
                raise TaskError('此编号已用于另一块控制器', 409)
            if numbers.get(identity) != number:
                numbers[identity] = number
                _atomic(self._serial_controller_path, _bytes(numbers))
            return numbers

    def _read_saved(self):
        try:
            with self.path.open('rb') as source:
                raw = source.read(2 * 1024 ** 2 + 1)
            if len(raw) > 2 * 1024 ** 2:
                raise SettingsError('配置超过 2 MiB')
            record = load_object(raw)
        except FileNotFoundError:
            record = {'version': 1, 'environment': {}, 'documents': {}}
        _shape(record)
        return record

    def _read_ha_scopes(self):
        try:
            flags = os.O_RDONLY | getattr(os, 'O_NOFOLLOW', 0) | getattr(os, 'O_NONBLOCK', 0)
            fd = os.open(self._ha_scope_path, flags)
            with os.fdopen(fd, 'rb') as source:
                info = os.fstat(source.fileno())
                if (not stat.S_ISREG(info.st_mode) or info.st_size > _HA_SCOPE_LIMIT
                        or os.name == 'posix' and info.st_mode & 0o077):
                    raise ValueError()
                raw = source.read(_HA_SCOPE_LIMIT + 1)
                if len(raw) > _HA_SCOPE_LIMIT:
                    raise ValueError()
            value = load_object(raw)
            if (set(value) != {'version', 'scopes'} or type(value['version']) is not int or value['version'] != 1
                    or not isinstance(value['scopes'], dict)):
                raise ValueError()
            return value['scopes']
        except (OSError, ValueError):
            raise SettingsError('Home Assistant 控制器凭据档案无法读取，请恢复原配置') from None

    def _ha_scope_row(self, reference):
        origin, key = reference
        row = self._read_ha_scopes().get(key)
        if (not isinstance(row, dict) or row.get('origin') != origin or not isinstance(row.get('connections'), dict)
                or origin not in row['connections'] or any(not isinstance(connection, dict)
                    or 'controller_tokens' not in connection for connection in row['connections'].values())):
            raise SettingsError('Home Assistant 控制器凭据与配置不匹配，请恢复原配置')
        return row

    def read(self):
        for attempt in range(3):
            record = self._read_saved()
            reference = _ha_scope_ref(record)
            if reference is None:
                return record
            try:
                scoped = self._ha_scope_row(reference)['connections']
            except SettingsError:
                # The file lock serializes writers. Another writer can finish
                # two revisions while a reader holds the older commit pointers.
                if attempt == 2 or self._read_saved() == record:
                    raise
                continue
            connections = _ha_connections(record)
            del connections[reference[0]]
            if connections.keys() & scoped.keys():
                raise SettingsError('Home Assistant 接线在旧版上发生变更，请恢复原控制器配置')
            connections.update(scoped)
            return record

    def _write_saved(self, record, previous):
        reference = _ha_scope_ref(previous)
        inline = _inline_ha_scopes(record)
        if not inline and reference is None:
            _atomic(self.path, _bytes(record))
            return
        projected = deepcopy(record)
        connections = _ha_connections(projected)
        old = self._ha_scope_row(reference) if reference is not None else None
        scopes = {reference[1]: old} if old is not None else {}
        if inline:
            origin = min(inline)
            if old is not None and old['connections'] == inline:
                key = reference[1]
            else:
                key = 'decklab-local-ha-scope-v1-' + secrets.token_hex(16)
                scopes[key] = {'origin': origin, 'connections': inline}
            # Older collectors accept this shape and have no effective HA
            # actions or owner credentials for the disabled origins.
            for disabled in inline:
                del connections[disabled]
            connections[origin] = {'secret_token': key, 'slots': {}}
        _shape(projected)
        data = _bytes({'version': 1, 'scopes': scopes})
        if len(data) > _HA_SCOPE_LIMIT:
            raise SettingsError('Home Assistant 控制器凭据档案过大')
        # Keep this revision and the previous committed entries in one file.
        # The usual settings replacement is the only commit point.
        _atomic(self._ha_scope_path, data)
        _atomic(self.path, _bytes(projected))
        if not inline:
            # The committed settings no longer point at the old credentials.
            with suppress(OSError):
                self._ha_scope_path.unlink()

    def effective(self, record=None):
        saved = self.read() if record is None else record
        # Calculate dependent defaults from the proposed environment, without
        # changing process-global os.environ while another request is running.
        source = dict(self.environment)
        source.update({'DECKLAB_' + key: value for key, value in saved.get('environment', {}).items()})
        env = default_environment(source)
        documents = deepcopy(saved.get('documents', {}))
        for name, variable in DOCUMENTS.items():
            if name not in documents and env[variable]:
                try:
                    with open(env[variable], 'rb') as source:
                        raw = source.read(DOCUMENT_LIMITS[name] + 1)
                    if len(raw) > DOCUMENT_LIMITS[name]:
                        raise SettingsError('配置文档过大：' + name)
                    documents[name] = load_object(raw[3:] if raw.startswith(b'\xef\xbb\xbf') else raw)
                except (OSError, ValueError) as error:
                    raise SettingsError('无法读取配置文档：' + name) from error
        return {'version': 1, 'environment': env, 'documents': documents}

    def snapshot(self, secrets=False):
        saved = self.read()
        document = self.effective(saved)
        source_revision = _revision_source(saved, document)
        revision = hashlib.sha256(_bytes(source_revision)).hexdigest()
        startup = deepcopy(source_revision)
        for key in LIVE_FIELDS:
            startup['saved'].get('environment', {}).pop(key, None)
        restart_revision = hashlib.sha256(_bytes(startup)).hexdigest()
        if not secrets:
            docs = document['documents']
            document['environment'] = {key: deepcopy(REDACTED) if key in SENSITIVE and value else value
                                       for key, value in document['environment'].items()}
            document['documents'] = {key: ({actor: deepcopy(REDACTED) for actor in value}
                if key == 'agent_tokens' else _redact(value)) for key, value in docs.items()}
        return {'revision': revision, 'restart_revision': restart_revision, 'configuration': document,
                'fields': [{'name': name, 'secret': name in SENSITIVE, 'path': name in PATHS,
                            'choices': CHOICES.get(name), 'restart': 'live' if name in LIVE_FIELDS else 'both' if name in SHARED else
                            'control' if name in CONTROL else 'collector'} for name in DEFAULTS],
                'apply': 'restart-required'}

    def _patched_record(self, incoming, saved, current):
        env, docs = _shape(_restore(incoming, current))
        for name in env.keys() & (PATHS - {'BY_PATH'}):
            if env[name] and not os.path.isabs(env[name]):
                raise SettingsError('路径必须为服务端绝对路径：' + name)
        if ('TEAM_CATALOGUE_URL' in env and env['TEAM_CATALOGUE_URL'] != current['environment']['TEAM_CATALOGUE_URL']
                and current['environment']['TEAM_CATALOGUE_TOKEN'] and
                not isinstance(incoming['environment'].get('TEAM_CATALOGUE_TOKEN'), str)):
            raise SettingsError('更换团队用例平台地址时，请重新填写令牌')
        return {'version': 1, 'environment': dict(saved.get('environment', {}), **env),
                'documents': dict(saved.get('documents', {}), **docs)}

    def validate(self, incoming):
        saved = self.read()
        proposed = self._patched_record(incoming, saved, self.effective(saved))
        return self._validate_effective(self.effective(proposed))

    def _validate_effective(self, document):
        merged, docs = document['environment'], document['documents']
        from .image_catalog import configured_sources
        from .tasks import TaskError
        try:
            station_https_origin(merged['PUBLIC_ORIGIN'])
            https_listen_addresses(merged['HTTPS_LISTEN_ADDRESSES'], merged['BIND'])
        except ValueError as error:
            raise SettingsError(str(error)) from error
        if merged['HTTPS_CERT_MODE'] in ('auto', 'provided') and (
                bool(merged['HTTPS_CERT']) != bool(merged['HTTPS_KEY']) or
                merged['HTTPS_CERT_MODE'] == 'provided' and not merged['HTTPS_CERT']):
            raise SettingsError('请同时填写 HTTPS 证书和私钥文件路径')
        try:
            if merged['TEAM_CATALOGUE_URL'] or merged['TEAM_CATALOGUE_TOKEN']:
                from .team_cases import TeamCases
                TeamCases(merged['TEAM_CATALOGUE_URL'], merged['TEAM_CATALOGUE_TOKEN'])
            configured_sources({'DECKLAB_IMAGE_INTERNAL_BROWSE': merged['IMAGE_INTERNAL_BROWSE'],
                                'DECKLAB_IMAGE_INTERNAL_DOWNLOAD': merged['IMAGE_INTERNAL_DOWNLOAD']})
        except TaskError as error:
            raise SettingsError(str(error)) from error
        integer_limits = {'BACKEND_PORT': (1, 65535), 'PORT': (1, 65535), 'HTTPS_PORT': (0, 65535), 'LOG_RETENTION_DAYS': (0, 36500),
                          'DISK_MIN_FREE_MB': (0, 1048576), 'DISK_MIN_FREE_PERCENT': (0, 100),
                          'SCROLLBACK': (4096, 16 * 1024 ** 2), 'SSH_LIMIT': (1, 128),
                          'SSH_IDLE': (60, 86400), 'SHARE_SECONDS': (60, 30 * 86400)}
        for name, (minimum, maximum) in integer_limits.items():
            value = merged[name]
            if not re.fullmatch(r'[0-9]+', value) or not minimum <= int(value) <= maximum:
                raise SettingsError('数值范围无效：' + name)
        for name in PATHS - {'BY_PATH'}:
            if merged[name] and not os.path.isabs(merged[name]):
                raise SettingsError('路径必须为服务端绝对路径：' + name)
        if any(not merged[name] for name in ('BASE', 'STATIC', 'SOCKET', 'HANDOFF', 'BIND', 'BY_PATH')):
            raise SettingsError('服务路径和监听地址不能为空')
        if merged['BACKEND_URL']:
            from .backend_link import BackendLink
            try:
                BackendLink(merged['BACKEND_URL'], merged['BACKEND_TOKEN'], merged['BACKEND_CA'])
            except ValueError as error:
                raise SettingsError('后端 HTTPS 连接配置无效') from error
        from .profiles import BoardProfile, ProfileBook
        from .hardware import HardwareBook
        from .desktop import DesktopBook
        from .flash_runner import FlashBook
        from .transfer_artifacts import ArtifactPolicy
        full_environment = {'DECKLAB_' + key: value for key, value in merged.items()}
        base = BoardProfile.from_env(full_environment)
        ProfileBook(docs.get('profiles', {}), base=base)
        HardwareBook(docs.get('hardware', {}))
        DesktopBook(docs.get('desktop', {}))
        FlashBook(docs.get('flash', {}))
        ArtifactPolicy.from_env(full_environment)
        if 'agent_tokens' in docs:
            tokens = docs['agent_tokens']
            if (tokens and not merged['AUTH_TOKEN'] or any(
                    not re.fullmatch(r'[A-Za-z0-9][A-Za-z0-9._/-]{0,79}', key) or key == 'web'
                    or not isinstance(value, str) or len(value) < 32 or value == merged['AUTH_TOKEN']
                    for key, value in tokens.items()) or len(set(tokens.values())) != len(tokens)):
                raise SettingsError('Agent 令牌配置无效')
        if len(_bytes(document)) > 2 * 1024 ** 2:
            raise SettingsError('配置超过 2 MiB')
        return document

    def save(self, incoming, revision, preview=False, *, commit=None):
        with _LOCK, _disk_lock(self.path):
            before = self.snapshot(secrets=True)
            if revision != before['revision']:
                raise SettingsError('配置已被修改，请重新加载后再保存', 409)
            saved = self.read()
            proposed = self._patched_record(incoming, saved, before['configuration'])
            document = self._validate_effective(self.effective(proposed))
            changes = [name for name, value in document['environment'].items()
                       if before['configuration']['environment'].get(name) != value]
            old_docs, new_docs = before['configuration']['documents'], document['documents']
            changes += ['document:' + name for name in dict.fromkeys((*old_docs, *new_docs))
                        if old_docs.get(name) != new_docs.get(name)]
            if not preview:
                revision = hashlib.sha256(_bytes(_revision_source(proposed, document))).hexdigest()
                previous = self._read_saved()
                write = proposed != saved or bool(_inline_ha_scopes(previous))

                def persist():
                    if write:
                        self._write_saved(proposed, previous)
                    return revision

                if commit is None:
                    persist()
                else:
                    commit(persist)
            return {'ok': True, 'changes': changes, 'apply': 'restart-required',
                    'preview': preview, 'revision': revision}


def load_environment(path):
    """Run before configuration imports; corrupt saved configuration fails closed."""
    record = WebSettings(path).read()
    for key, value in record.get('environment', {}).items():
        if key not in LIVE_FIELDS:
            os.environ['DECKLAB_' + key] = value
    documents = record.get('documents', {})
    if documents:
        revision = hashlib.sha256(_bytes(record)).hexdigest()
        directory = Path(path).parent / 'web-settings' / revision
        for name, document in documents.items():
            target = directory / (name + '.json')
            data = _bytes(document)
            if not target.exists() or target.read_bytes() != data:
                _atomic(target, data)
            os.environ['DECKLAB_' + DOCUMENTS[name]] = str(target)
    return record
