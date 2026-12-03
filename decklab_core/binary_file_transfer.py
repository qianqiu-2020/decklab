"""Stream file bytes over an already identified ADB or SSH connection."""
import hashlib
import secrets
import shlex

from .file_transfer import MAX_FILE_SIZE, TransferError, _field, _fingerprint, _protocol_error, _remote_path


BINARY_CHUNK_SIZE = 1024 * 1024
STREAM_TIMEOUT = 120
METADATA_TIMEOUT = 300


def _stats(path):
    return (
        f'size=$(wc -c < {path}) && checksum=$(sha256sum < {path}) && '
        'printf "SD_SIZE=%s\\nSD_SHA=%s\\n" "$size" "${checksum%% *}"'
    )


class BinaryFileTransfer:
    """One task-private stream with task-scoped staging and publication."""

    def __init__(self, run, check):
        self.run = run
        self.check = check
        self.state = None
        self.stream = None
        self.stream_context = None

    def start(self, direction, path, size=None, overwrite=False):
        self.check()
        if self.state is not None:
            raise TransferError('此开发板已有文件传输', 409)
        path = _remote_path(path)
        if direction not in ('upload', 'download'):
            raise TransferError('direction 必须是 upload 或 download')
        transfer_id = secrets.token_hex(12)
        state = dict(id=transfer_id, direction=direction, path=path,
                     offset=0, hasher=hashlib.sha256())
        if direction == 'download':
            size, digest = self._metadata(path)
            state.update(size=size, sha256=digest)
        else:
            if type(size) is not int or not 0 <= size <= MAX_FILE_SIZE:
                raise TransferError('上传文件大小无效')
            parent, _, name = path.rpartition('/')
            if not name or name in ('.', '..'):
                raise TransferError('板端目标必须是文件', 409)
            parent = parent or '/'
            stage = parent.rstrip('/') + '/.decklab-' + transfer_id + '.part'
            proof_name = '.owner' if name != '.owner' else '.owner-proof'
            state.update(size=size, sha256=None, stage=stage, temp=stage + '/' + name,
                         directory=parent.rstrip('/') + '/', overwrite=bool(overwrite),
                         proof=stage + '/' + proof_name, cookie=secrets.token_hex(12))
            destination = shlex.quote(path)
            # Keep the candidate path for cleanup after an ambiguous creation
            # receipt. The independent cookie distinguishes owned staging.
            self.state = state
            output = self.run(
                f'umask 077; if {self._target_conflict(state, destination)}; then '
                'printf "SD_ERROR=exists\\n"; '
                f'elif mkdir -- {shlex.quote(stage)}; then '
                f'(set -C; printf %s {state["cookie"]} > {shlex.quote(state["proof"])}) '
                '&& printf "SD_OK=1\\n"; '
                'else printf "SD_ERROR=create\\n"; fi', 30)
            if _field(output, 'SD_OK') != '1':
                raise TransferError('无法准备板端上传目录：' + (_protocol_error(output) or '未确认'), 409)
        self.state = state
        return {key: state[key] for key in ('id', 'direction', 'path', 'size', 'sha256', 'offset')} | {
            'chunk_size': BINARY_CHUNK_SIZE, 'batch_size': BINARY_CHUNK_SIZE}

    @staticmethod
    def _target_conflict(state, path):
        if state['overwrite']:
            return f'[ -d {path} ] || {{ [ ! -L {path} ] && [ -e {path} ] && [ ! -f {path} ]; }}'
        return f'[ -e {path} ] || [ -L {path} ]'

    @staticmethod
    def _stage_owned(state):
        stage = shlex.quote(state['stage'])
        proof = shlex.quote(state['proof'])
        return (f'[ -d {stage} ] && [ ! -L {stage} ] && [ -f {proof} ] && [ ! -L {proof} ] '
                f'&& [ "$(head -c 25 < {proof})" = {state["cookie"]} ]')

    def _metadata(self, path):
        path = shlex.quote(path)
        output = self.run(f'if [ -f {path} ] && [ -r {path} ]; then {_stats(path)}; fi', METADATA_TIMEOUT)
        fingerprint = _fingerprint(output)
        if fingerprint is None:
            raise TransferError('板端文件不可读，或缺少 wc/sha256sum', 409)
        return fingerprint

    def _active(self, *, direction=None, offset=None):
        self.check()
        state = self.state
        if state is None or (direction is not None and state['direction'] != direction):
            raise TransferError('文件传输已结束', 409)
        if offset is not None and (type(offset) is not int or offset != state['offset']):
            raise TransferError('文件传输偏移不匹配', 409)
        return state

    def _open(self, state):
        if self.stream is None:
            if state['direction'] == 'download':
                path = shlex.quote(state['path'])
                command = f'test -f {path} && test -r {path} && cat < {path}'
            else:
                temporary = shlex.quote(state['temp'])
                command = f'umask 077; {self._stage_owned(state)} && (set -C; cat > {temporary})'
            stream_context = self.run.open_stream(command, timeout=STREAM_TIMEOUT, check=self.check)
            self.stream = stream_context.__enter__()
            self.stream_context = stream_context
            if state['direction'] == 'download':
                self.stream.close_input()
        return self.stream

    def read(self, offset, size):
        state = self._active(direction='download', offset=offset)
        if type(size) is not int or size <= 0 or offset == state['size']:
            raise TransferError('文件读取长度无效', 409)
        length = min(size, BINARY_CHUNK_SIZE, state['size'] - offset)
        stream = self._open(state)
        data = bytearray()
        while len(data) < length:
            block = stream.read(length - len(data))
            if not block:
                raise TransferError('板端文件在传输期间中断或变短', 502)
            data.extend(block)
        state['hasher'].update(data)
        state['offset'] += len(data)
        return bytes(data)

    def write(self, offset, data):
        state = self._active(direction='upload', offset=offset)
        if not data or len(data) > BINARY_CHUNK_SIZE or offset + len(data) > state['size']:
            raise TransferError('文件写入长度无效', 413)
        self._open(state).write(data)
        state['hasher'].update(data)
        state['offset'] += len(data)
        return {'id': state['id'], 'offset': state['offset'], 'size': state['size'], 'bytes': len(data)}

    def _publish(self, state, digest):
        temporary = shlex.quote(state['temp'])
        destination = shlex.quote(state['path'])
        stage = shlex.quote(state['stage'])
        proof = shlex.quote(state['proof'])
        # The source basename equals the destination basename. Giving mv the
        # parent directory avoids interpreting a raced destination as a directory.
        if state['overwrite']:
            promote = 'mv -f -- ' + temporary + ' ' + shlex.quote(state['directory'])
        else:
            promote = f'ln -Tn -- {temporary} {destination} && rm -f -- {temporary}'
        command = (
            f'if ! {{ {self._stage_owned(state)} && [ -f {temporary} ] && [ ! -L {temporary} ]; }}; '
            'then printf "SD_ERROR=stage\\n"; '
            f'elif {self._target_conflict(state, destination)}; then printf "SD_ERROR=exists\\n"; '
            f'elif size=$(wc -c < {temporary}) && checksum=$(sha256sum < {temporary}) && '
            f'[ "$size" = {state["size"]} ] && [ "${{checksum%% *}}" = {shlex.quote(digest)} ]; then '
            f'if {promote}; then rm -f -- {proof}; rmdir -- {stage} 2>/dev/null; printf "SD_OK=1\\n"; '
            'else printf "SD_ERROR=promote\\n"; fi; '
            'else printf "SD_ERROR=checksum\\n"; fi'
        )
        try:
            output = self.run(command, METADATA_TIMEOUT)
        except TransferError as error:
            # Resolve a lost final receipt without writing or renaming again.
            if error.status != 502:
                raise
            read_back = self.run(
                f'if [ ! -e {temporary} ] && [ ! -L {temporary} ] && [ -f {destination} ] && '
                f'[ ! -L {destination} ]; then {_stats(destination)}; fi', METADATA_TIMEOUT)
            if _fingerprint(read_back) != (state['size'], digest):
                raise
            return
        if _field(output, 'SD_OK') != '1':
            raise TransferError('板端校验或落盘失败：' + (_protocol_error(output) or '未确认'), 502)

    def finish(self, expected_sha256=None):
        state = self._active()
        if state['offset'] != state['size']:
            raise TransferError('文件尚未完整传输', 409)
        digest = state['hasher'].hexdigest()
        if expected_sha256 is not None and digest != expected_sha256:
            raise TransferError('文件 SHA-256 校验失败', 502)
        stream = self._open(state)
        if state['direction'] == 'upload':
            stream.close_input()
        stream.finish()
        self.close()
        if state['direction'] == 'upload':
            self._publish(state, digest)
        elif digest != state['sha256'] or self._metadata(state['path']) != (state['size'], digest):
            raise TransferError('板端文件在传输期间发生变化', 409)
        self.state = None
        return {key: state[key] for key in ('id', 'path', 'size', 'direction')} | {'sha256': digest}

    def abort(self, *, check=None):
        self.close()
        state, self.state = self.state, None
        if state is not None and state['direction'] == 'upload':
            stage, temporary, proof = (shlex.quote(state[key]) for key in ('stage', 'temp', 'proof'))
            self.run(f'if {self._stage_owned(state)}; then '
                     f'rm -f -- {temporary} {proof}; rmdir -- {stage}; fi', 10,
                     check=self.check if check is None else check)
        return {'aborted': True}

    def close(self):
        if self.stream_context is not None:
            stream_context, self.stream_context = self.stream_context, None
            self.stream = None
            stream_context.__exit__(None, None, None)
