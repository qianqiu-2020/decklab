"""Prepare pinned graphical test samples through the board's current execution lease."""
import base64
import gzip
import hashlib
import http.client
import io
import json
from pathlib import Path, PurePosixPath
import re
import shlex
import tarfile
import time
from urllib.parse import urlencode
import uuid

from .device_agent import AgentError, read_json

NAMES = frozenset(('release-image.png', 'release-document.pdf', 'release-video.mp4', 'release-tone.ogg'))
LIMIT = 1024 * 1024
DIGEST = re.compile(r'[0-9a-f]{64}')
ACCOUNT = re.compile(r'[a-z_][a-z0-9_-]{0,31}')
BOOT_ID = re.compile(r'[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}')
ACTIVE = ('queued', 'waiting', 'running', 'cancelling')


class FixtureOutcomeUnknown(AgentError):
    pass


class FixtureTaskRejected(AgentError):
    pass


class FixtureBoard:
    def __init__(self, connect, identity, grant, proof, check_grant, record, checkpoint):
        self.connect, self.identity, self.grant, self.proof = connect, identity, grant, proof
        self.check_grant, self.record, self.checkpoint = check_grant, record, checkpoint
        self.transport = 'adb'

    def request(self, route, payload=None, **query):
        self.check_grant()
        connect = self.connect(12)
        headers = {'X-DeckLab-Actor': self.grant['actor'],
                   'X-DeckLab-Connection': self.identity['connection_id'],
                   'X-DeckLab-Grant-Generation': str(self.grant['revocation_generation'])}
        try:
            path = '/api/' + route
            if payload is None:
                connect.request('GET', path + '?' + urlencode(dict(self.identity, **query)), headers=headers)
            else:
                headers['Content-Type'] = 'application/json'
                body = dict(self.identity, actor=self.grant['actor'], execution_lease=self.proof, **payload)
                connect.request('POST', path, body=json.dumps(body).encode(), headers=headers)
            response = connect.getresponse()
            data = read_json(response)
            if response.status >= 400:
                raise AgentError(data.get('error') or '板上任务请求失败', response.status)
            return data
        finally:
            connect.close()

    def task(self, label, **payload):
        self.request('input-renew', {'scope': 'board', 'ttl': 300})
        operation = {'step': label, 'request_id': uuid.uuid4().hex}
        self.record['tasks'].append(operation)
        self.checkpoint()
        try:
            task = self.request('task-start', dict(payload, request_id=operation['request_id']))['task']
        except (AgentError, OSError, ValueError, KeyError, http.client.HTTPException) as error:
            if isinstance(error, AgentError) and error.status in (400, 401, 403, 404, 409, 413, 422, 423):
                operation.update(state='rejected', http_status=error.status, error=str(error))
                self.checkpoint()
                raise FixtureTaskRejected(str(error), error.status) from error
            try:
                task = self.request('task', request_id=operation['request_id'])['task']
            except (AgentError, OSError, ValueError, KeyError, http.client.HTTPException):
                raise FixtureOutcomeUnknown('板上任务提交未确认，请核对原请求 ' + operation['request_id']) from None
        try:
            if task['request_id'] != operation['request_id']:
                raise ValueError('request mismatch')
            task_id = operation['task_id'] = task['id']
            self.checkpoint()
            deadline = time.monotonic() + 110
            while task['state'] in ACTIVE and time.monotonic() < deadline:
                time.sleep(.35)
                try:
                    task = self.request('task', id=task_id)['task']
                except (OSError, http.client.HTTPException):
                    continue
            operation['state'] = task['state']
            self.checkpoint()
            if task['id'] != task_id or task['state'] in ACTIVE or task.get('outcome') == 'unknown':
                raise ValueError('unconfirmed task')
        except (AgentError, OSError, ValueError, KeyError, http.client.HTTPException):
            raise FixtureOutcomeUnknown('板上任务未确认，请核对原任务 ' + str(operation.get('task_id') or operation['request_id'])) from None
        if task['state'] != 'completed':
            raise AgentError(task.get('error') or '板上任务未完成')
        return task['result'] or {}

    def command(self, script, label):
        if not 0 < len(script.encode()) <= 2048:
            raise ValueError('fixture command length')
        try:
            result = self.task(label, kind=self.transport + '-command', command=script, timeout=40)
        except FixtureTaskRejected as error:
            # Only the read-only first probe can choose a different transport.
            # Both paths use the same board snapshot and execution lease.
            if label != 'verify-media-desktop' or self.transport != 'adb' or error.status != 409:
                raise
            self.transport = 'serial'
            result = self.task(label, kind='serial-command', command=script, timeout=40)
        self.record['command_transport'] = 'ADB' if self.transport == 'adb' else 'UART'
        receipt = result.get(self.transport + '_receipt') or {}
        if result.get('cleanup_confirmed') is not True:
            raise FixtureOutcomeUnknown('板上命令清理待核对')
        if receipt.get('exit_code') != 0 or receipt.get('stdout_truncated_bytes'):
            raise AgentError('板上命令未通过，见原任务')
        return receipt.get('stdout', '')


def read_samples(root, names):
    samples, size = {}, 0
    for name in sorted(names):
        if name not in NAMES:
            raise ValueError('invalid fixture name')
        try:
            with (root / name).open('rb') as stream:
                payload = stream.read(LIMIT + 1)
        except FileNotFoundError:
            continue
        size += len(payload)
        if not payload or size > LIMIT:
            raise AgentError('工位媒体样例大小无效')
        samples[name] = payload
    return samples


def load_samples(base, names):
    from .config import STATIC
    root = Path(base) / 'visual-fixtures'
    return read_samples(root if root.is_dir() else Path(STATIC) / 'visual-fixtures', names)


def stage_samples(source, destination):
    samples = read_samples(Path(source), NAMES)
    if samples.keys() != NAMES:
        raise ValueError('visual fixtures must contain all four release samples')
    destination = Path(destination)
    destination.mkdir(parents=True, exist_ok=True)
    for name, data in samples.items():
        (destination / name).write_bytes(data)


def check_account(board, user):
    if not ACCOUNT.fullmatch(user or ''):
        raise AgentError('尚未配置专用媒体测试账号')
    script = (
        'set -eu\n' f'user={shlex.quote(user)}\n'
        'test "$(id -u "$user")" -ge 1000\n'
        'cat /proc/sys/kernel/random/boot_id\n'
        'for sid in $(loginctl list-sessions --no-legend | awk \'{print $1}\'); do\n'
        '  test "$(loginctl show-session "$sid" -p Name --value)" = "$user" || continue\n'
        '  test "$(loginctl show-session "$sid" -p Class --value)" = user || continue\n'
        '  test "$(loginctl show-session "$sid" -p Type --value)" = wayland || continue\n'
        '  test "$(loginctl show-session "$sid" -p Remote --value)" = yes || continue\n'
        '  test "$(loginctl show-session "$sid" -p Active --value)" = yes || continue\n'
        '  test "$(loginctl show-session "$sid" -p LockedHint --value)" = no || continue\n'
        '  printf "%s\\n" "$sid"\n'
        'done\n'
    )
    rows = board.command(script, 'verify-media-desktop').splitlines()
    if (len(rows) != 2 or not BOOT_ID.fullmatch(rows[0])
            or not re.fullmatch(r'[A-Za-z0-9_-]{1,40}', rows[1])):
        raise AgentError('专用测试账号尚无已登录、未锁定的远程桌面')
    return rows[0], rows[1]


def account_shell(user, boot, session, script):
    return (f'set -eu; user={shlex.quote(user)}; sid={shlex.quote(session)}; uid=$(id -u "$user"); '
            f'test "$(cat /proc/sys/kernel/random/boot_id)" = {shlex.quote(boot)}; '
            'test "$uid" -ge 1000; '
            'test "$(loginctl show-session "$sid" -p Name --value)" = "$user"; '
            'test "$(loginctl show-session "$sid" -p Active --value)" = yes; '
            'test "$(loginctl show-session "$sid" -p LockedHint --value)" = no; '
            'runuser -u "$user" -- env LC_ALL=C.UTF-8 XDG_RUNTIME_DIR="/run/user/$uid" '
            'DBUS_SESSION_BUS_ADDRESS="unix:path=/run/user/$uid/bus" sh -c ' + shlex.quote(script))


def inspect_samples(board, user, boot, session, names, wait_index=False):
    script = (
        'set -eu; home=$(realpath -- "$HOME"); dir=$(realpath -m -- "$(xdg-user-dir MUSIC)/DeckLabReleaseSelftest"); '
        'case "$dir" in "$home"/*) ;; *) exit 1 ;; esac; '
        'printf "%s\\n" "$dir"; '
        f'for name in {shlex.join(sorted(names))}; do '
        'f="$dir/$name"; '
        'if [ -L "$f" ]; then printf "%s occupied\\n" "$name"; '
        'elif [ -f "$f" ] && [ -r "$f" ] && [ -s "$f" ]; then '
        'hash=$(sha256sum < "$f"); printf "%s %s\\n" "$name" "${hash%% *}"; '
        'elif [ -e "$f" ]; then printf "%s occupied\\n" "$name"; fi; done; '
    )
    if 'release-tone.ogg' in names:
        attempts = '1 2 3 4 5 6 7 8' if wait_index else '1'
        script += ('if command -v localsearch >/dev/null && [ -r "$dir/release-tone.ogg" ]; then '
                   f'for i in {attempts}; do '
                   'if timeout 2 localsearch info "$dir/release-tone.ogg" 2>/dev/null | '
                   'grep -q "nie:title: DeckLab Tone 42$"; then printf "indexed\\n"; break; fi; '
                   'sleep 1; done; fi')
    lines = board.command(account_shell(user, boot, session, script), 'verify-media-files').splitlines()
    if (not lines or not re.fullmatch(r'/[\w./-]{1,180}', lines[0])
            or '..' in PurePosixPath(lines[0]).parts):
        raise AgentError('板上媒体目录无效')
    existing = {}
    for line in lines[1:]:
        if line == 'indexed':
            continue
        name, _, value = line.partition(' ')
        if name not in names or name in existing or not (value == 'occupied' or DIGEST.fullmatch(value)):
            raise AgentError('板上媒体摘要回执无效')
        existing[name] = value
    return lines[0], existing, 'indexed' in lines[1:]


def sample_archive(samples):
    stream = io.BytesIO()
    with gzip.GzipFile(fileobj=stream, mode='wb', mtime=0) as compressed:
        with tarfile.open(fileobj=compressed, mode='w') as archive:
            for name, data in sorted(samples.items()):
                info = tarfile.TarInfo(name)
                info.size = len(data)
                archive.addfile(info, io.BytesIO(data))
    return stream.getvalue()


def upload_samples(board, samples):
    bundle = sample_archive(samples)
    digest = hashlib.sha256(bundle).hexdigest()
    destination = '/tmp/decklab-visual-' + uuid.uuid4().hex + '.tar.gz'
    artifact = board.request('artifact-create', {'name': 'visual-samples.tar.gz', 'size': len(bundle)})['artifact']['id']
    board.record['upload'] = {'artifact_id': artifact, 'sha256': digest, 'path': destination, 'transport': 'UART'}
    board.checkpoint()
    started = False
    try:
        board.request('artifact-append', {'id': artifact, 'offset': 0,
                                          'data_b64': base64.b64encode(bundle).decode('ascii')})
        sealed = board.request('artifact-seal', {'id': artifact})['artifact']
        if sealed['sha256'] != digest or sealed['size'] != len(bundle):
            raise AgentError('暂存媒体样例摘要不匹配')
        started = True
        result = board.task('upload-media-files', kind='file-upload', artifact_id=artifact, path=destination)
        if result.get('ok') is not True or result.get('sha256') != digest or result.get('path') != destination:
            raise AgentError('板上媒体上传回执未确认')
    finally:
        if not started:
            try:
                board.request('artifact-delete', {'id': artifact})
            except (AgentError, OSError, ValueError, http.client.HTTPException):
                pass
    return destination, digest


def install_samples(board, user, boot, session, directory, path, digest, expected):
    save = ('set -eu; umask 077; dir=$(realpath -m -- "$1"); home=$(realpath -- "$HOME"); '
            'case "$dir" in "$home"/*) ;; *) exit 1 ;; esac; '
            'mkdir -p -- "$dir"; tmp=$(mktemp -- "$dir/.decklab-media.XXXXXXXX"); '
            'trap \'rm -f -- "$tmp"\' EXIT; cat > "$tmp"; hash=$(sha256sum < "$tmp"); '
            'test "${hash%% *}" = "$3"; ln -T -- "$tmp" "$dir/$2"')
    run = ('set -eu; '
           f'user={shlex.quote(user)}; sid={shlex.quote(session)}; file={shlex.quote(path)}; '
           f'test "$(cat /proc/sys/kernel/random/boot_id)" = {shlex.quote(boot)}; '
           'test "$(id -u "$user")" -ge 1000; '
           'test "$(loginctl show-session "$sid" -p Name --value)" = "$user"; '
           'test "$(loginctl show-session "$sid" -p Active --value)" = yes; '
           'test "$(loginctl show-session "$sid" -p LockedHint --value)" = no; '
           'test -f "$file"; test ! -L "$file"; hash=$(sha256sum < "$file"); '
           f'test "${{hash%% *}}" = {shlex.quote(digest)}; trap \'rm -f -- "$file"\' EXIT; '
           f'dir={shlex.quote(directory)}; save={shlex.quote(save)}; '
           f'for item in {shlex.join(f"{name}:{value}" for name, value in expected.items())}; do '
           'name=${item%%:*}; hash=${item#*:}; '
           'tar -xOzf "$file" -- "$name" | runuser -u "$user" -- sh -c "$save" _ "$dir" "$name" "$hash"; done')
    board.command(run, 'install-media-files')


def prepare_samples(base, board, user, names, *, expected_session=None):
    samples = load_samples(base, names)
    problems = {name: '工位尚未安装此项的媒体样例' for name in names - samples.keys()}
    if not samples:
        return {}, problems
    expected = {name: hashlib.sha256(data).hexdigest() for name, data in samples.items()}
    board.record['expected_sha256'] = expected
    boot, session = check_account(board, user)
    if expected_session is not None and (boot, session) != expected_session:
        raise AgentError('媒体用例的会话与本轮登录的桌面不一致')
    board.record.update(boot_id=boot, session=session)
    folder, existing, indexed = inspect_samples(board, user, boot, session, samples)
    missing = {name: data for name, data in samples.items() if name not in existing}
    if missing:
        path, digest = upload_samples(board, missing)
        install_samples(board, user, boot, session, folder, path, digest, {name: expected[name] for name in missing})
        folder, existing, indexed = inspect_samples(board, user, boot, session, samples, wait_index=True)
    elif 'release-tone.ogg' in samples and not indexed:
        folder, existing, indexed = inspect_samples(board, user, boot, session, samples, wait_index=True)
    board.record.update(directory=folder, observed_sha256=existing, music_indexed=indexed)
    paths = {}
    for name, digest in expected.items():
        if existing.get(name) != digest:
            problems[name] = '同名媒体文件已存在或摘要不匹配，请核对原文件'
        elif name == 'release-tone.ogg' and not indexed:
            problems[name] = 'GNOME 音乐尚未索引测试音轨'
        else:
            paths[name] = folder + '/' + name
    return paths, problems
