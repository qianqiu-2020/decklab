"""Station presets and Go-owned execution of explicit Fastboot sequences."""
from contextlib import ExitStack, suppress
from functools import lru_cache
import hashlib
import json
from pathlib import Path
import re
import secrets
import threading

from .request_client import request_client_id
from .flash_discovery import _diagnostic, _selector
from .fastboot_examples import load_examples
from .flash_runner import _COMMAND_PRIVATE, flash_features
from .flash_store import encode_document, validate_request
from .board_ownership import ownership_for
from .results import response
from .tasks import TASK_ID, RegistryOutcomeUnknown, RegistryUnavailable, TaskCancelled, TaskError
from .web_settings import _atomic


_LOCK = threading.RLock()
_SCRIPT_MAX = 32 * 1024
_DIGEST = re.compile(r'[a-f0-9]{64}\Z')
_COMMAND = re.compile(r'[ -~]{1,256}\Z')
_WAIT = re.compile(r'wait-usb (?:0x)?([0-9a-fA-F]{1,4}) ([A-Za-z0-9,._-]{1,100})(?: ([0-9]{1,2}))?\Z')
_HOST_PATH = re.compile(r'(?:[A-Za-z]:\\|(?:^|\s)/)[^ ]+')
# Verbs that write board storage. The remaining verbs this parser produces are
# RAM-only (stage, continue, getvar, wait-usb, download) or do not touch the
# boot media; oem is kept conservative because its payload is board-defined.
_STORAGE_WRITE_VERBS = frozenset((
    'flash', 'erase', 'format', 'wipe', 'resize', 'create-logical-partition',
    'delete-logical-partition', 'set_active', 'set-active',
))
_RAM_VERBS = frozenset(('stage', 'continue', 'getvar', 'wait-usb', 'download', 'reboot', 'reboot-bootloader'))


def _digest(value):
    return hashlib.sha256(json.dumps(value, ensure_ascii=False, sort_keys=True, separators=(',', ':')).encode()).hexdigest()


def _file_name(value):
    if (not isinstance(value, str) or not value or len(value.encode()) > 240 or not value.isprintable()
            or any(part in ('', '.', '..') or part != part.strip() for part in value.split('/'))
            or any(char in value for char in '\\:"<>|?*') or _COMMAND_PRIVATE.search(value)):
        raise TaskError('Fastboot 文件引用须使用工作区内的相对名称')
    return value


def _file_refs(files):
    if not isinstance(files, dict) or len(files) > 100 or any(
            not isinstance(artifact, str) or not TASK_ID.fullmatch(artifact) for artifact in files.values()):
        raise TaskError('Fastboot 文件清单无效')
    return {_file_name(name): artifact for name, artifact in files.items()}


def parse_script(script, files=None):
    if not isinstance(script, str) or len(script.encode()) > _SCRIPT_MAX:
        raise TaskError('Fastboot 命令序列过长或格式无效')
    files = {} if files is None else files
    steps, commands = [], []
    for index, value in enumerate(script.split('\n'), start=1):
        line = value.strip()
        if not line or line.startswith('#'):
            continue
        wire = line.removeprefix('fastboot ')
        verb = re.split('[: ]', wire.lower(), maxsplit=1)[0]
        if verb == 'download':
            artifact = wire.removeprefix('download ')
            if not TASK_ID.fullmatch(artifact):
                raise TaskError(f'第 {index} 行需要 download 和已上传的文件编号')
            step = {'artifact_id': artifact}
        elif verb == 'stage':
            name = wire.removeprefix('stage ')
            if name.startswith('"') and name.endswith('"') and len(name) > 2:
                name = name[1:-1]
            if wire == 'stage' or name not in files:
                raise TaskError(f'第 {index} 行引用的文件不在工作区，请先添加文件')
            step = {'artifact_id': files[name]}
        elif verb == 'wait-usb':
            wait = _WAIT.fullmatch(wire)
            if not steps or not wait or not int(wait[1], 16) or not 1 <= int(wait[3] or 20) <= 60:
                raise TaskError(f'第 {index} 行需要前序命令、USB 产品编号、芯片和 1–60 秒超时')
            step = {'wait_usb': {'product_id': int(wait[1], 16), 'version_ic': wait[2], 'seconds': int(wait[3] or 20)}}
        else:
            if match := re.fullmatch(r'getvar ([^ :]+)', wire):
                wire = 'getvar:' + match[1]
            if verb == 'upload' or wire.startswith('-') or not _COMMAND.fullmatch(wire) or _COMMAND_PRIVATE.search(wire):
                raise TaskError(f'第 {index} 行不是可记录的 Fastboot 命令，请勿填写凭据或主机文件路径')
            step = {'command': wire}
        steps.append(step)
        commands.append(line)
    if not 1 <= len(steps) <= 100:
        raise TaskError('Fastboot 命令序列需要 1–100 步')
    return steps, '\n'.join(commands)


def sequence_storage_writes(script):
    """Classify whether a Fastboot sequence can write board storage.

    Returns 'none' when every step only loads or continues from RAM,
    'possible' when a known write verb is present, and 'unknown' otherwise.
    The classification is advisory; the executor's receipt remains the proof.
    """
    if not isinstance(script, str):
        return 'unknown'
    verdict = 'none'
    for value in script.split('\n'):
        line = value.strip()
        if not line or line.startswith('#'):
            continue
        wire = line.removeprefix('fastboot ')
        verb = re.split('[: ]', wire.lower(), maxsplit=1)[0]
        if verb in _STORAGE_WRITE_VERBS or verb == 'oem':
            return 'possible'
        if verb not in _RAM_VERBS and verdict == 'none':
            verdict = 'unknown'
    return verdict


def _visible_text(value):
    if not isinstance(value, str) or _COMMAND_PRIVATE.search(value):
        return ''
    return _HOST_PATH.sub(' [路径已隐藏]', _diagnostic(value))


def _public_selector(value):
    if value is None:
        return None
    return {key: entry for key, entry in _selector(value).items() if key != 'usb_serial'}


def public_step(value):
    if (not isinstance(value, dict) or type(value.get('step')) is not int or not 1 <= value['step'] <= 100
            or value.get('state') not in ('running', 'completed', 'failed')
            or value.get('operation') not in ('command', 'download', 'wait-usb')):
        raise TaskError('Fastboot 执行器返回了无效的步骤记录', 502)
    record = {'event': 'sequence-step', 'step': value['step'], 'step_kind': value['operation'], 'status': value['state']}
    for key in ('selector', 'observed_selector'):
        if value.get(key) is not None:
            record[key] = _public_selector(value[key])
    if value['operation'] == 'command':
        command = value.get('command')
        if isinstance(command, str) and _COMMAND.fullmatch(command) and not _COMMAND_PRIVATE.search(command):
            record['command'] = command
    elif value['operation'] == 'download':
        artifact = value.get('artifact') or {}
        size, digest = artifact.get('size'), artifact.get('sha256')
        if type(size) is int and 0 < size <= 1 << 30 and isinstance(digest, str) and _DIGEST.fullmatch(digest):
            record['artifact'] = {'name': _visible_text(artifact.get('name')), 'size': size, 'sha256': digest}
    else:
        expected = value.get('expected') or {}
        product, chip, timeout = (expected.get(key) for key in ('product_id', 'version_ic', 'seconds'))
        if (type(product) is int and 1 <= product <= 65535 and isinstance(chip, str) and
                re.fullmatch(r'[A-Za-z0-9,._-]{1,100}', chip) and type(timeout) is int and 1 <= timeout <= 60):
            record['expected'] = {'product_id': product, 'version_ic': chip, 'seconds': timeout}
    for key in ('reply', 'error'):
        if text := _visible_text(value.get(key)):
            record[key] = text
    duration = value.get('elapsed_ms')
    if type(duration) is int and 0 <= duration <= 1800 * 1000:
        record['step_elapsed_ms'] = duration
    return record


def _presets(path):
    try:
        with path.open(encoding='utf-8') as source:
            value = json.load(source)
    except FileNotFoundError:
        return {}
    if not isinstance(value, dict):
        raise TaskError('Fastboot 命令库文件无效', 503)
    return value


@lru_cache(maxsize=8)
def _preset_references(path, identity):
    return frozenset(artifact for value in _presets(path).values() for artifact in value.get('artifact_ids', []))


def retained_payload(root, artifact_id):
    path = Path(root).parent / 'fastboot-sequences.json'
    try:
        info = path.stat()
    except FileNotFoundError:
        return False
    return artifact_id in _preset_references(path, (info.st_ino, info.st_mtime_ns, info.st_ctime_ns, info.st_size))


def workspace_catalogue(root, owner):
    presets = _presets(Path(root).parent / 'fastboot-sequences.json').values()
    members = set()
    directories = []
    for preset in presets:
        artifact_ids = preset.get('artifact_ids', [])
        members.update(artifact_ids)
        if owner is None or preset.get('owner', '') != owner:
            continue
        files = preset.get('files', {})
        directories.append({key: preset[key] for key in ('id', 'name', 'revision', 'script')}
                           | {'files': sorted(files), 'legacy_files': len(set(artifact_ids) - set(files.values()))})
    return members, sorted(directories, key=lambda item: (item['name'].casefold(), item['id']))


def _copy_example(artifacts, path, example_id, actor, sequence_owner, serial, presets):
    example = load_examples().get(example_id) if isinstance(example_id, str) else None
    if example is None:
        raise TaskError('此工位没有该 Fastboot 示例', 404)
    if actor != 'web' and (not isinstance(serial, str) or not serial):
        raise TaskError('请提供将运行此示例的板卡序列号')
    files = example['files']
    for preset in presets.values():
        if (preset.get('owner', '') == sequence_owner and preset['name'] == example['name']
                and preset['script'] == example['script'] and files.keys() == preset.get('files', {}).keys()
                and all(artifacts.get(artifact, actor)['sha256'] == files[name][1] for name, artifact in preset['files'].items())):
            if actor == 'web' or all(artifacts.get(artifact, actor)['serial'] == serial for artifact in preset['files'].values()):
                return response(200, {'ok': True, 'preset': preset})
    refs = {}
    try:
        for name, (data, digest) in files.items():
            artifact_id = artifacts.create('upload', name, len(data), actor, serial if actor != 'web' else '')['id']
            refs[name] = artifact_id
            artifacts.append(artifact_id, 0, data, actor)
            artifacts.seal(artifact_id, actor, expected_sha256=digest)
        return _edit(artifacts, path, {'action': 'sequence-save', 'name': example['name'],
                     'script': example['script'], 'files': refs}, actor, sequence_owner)
    except (OSError, TaskError, RegistryUnavailable):
        for artifact_id in refs.values():
            with suppress(OSError, TaskError, RegistryUnavailable):
                artifacts.remove(artifact_id, actor)
        raise


def _edit(artifacts, path, payload, actor='web', sequence_owner=''):
    action = payload['action']
    with _LOCK:
        presets = _presets(path)
        if action == 'sequence-list':
            if set(payload) - {'action', 'actor'}:
                raise TaskError('invalid sequence list request')
            visible = (preset for preset in presets.values() if preset.get('owner', '') == sequence_owner)
            examples = [dict(id=example['id'], name=example['name'], description=example['description'],
                             script=example['script'], files=sorted(example['files'])) for example in load_examples().values()]
            return response(200, {'ok': True, 'presets': sorted(visible, key=lambda value: value['name'].casefold()),
                                  'examples': examples})
        if action == 'sequence-save' and 'example_id' in payload:
            if set(payload) - {'action', 'actor', 'example_id', 'serial'}:
                raise TaskError('导入示例时请勿同时修改已有序列')
            return _copy_example(artifacts, path, payload['example_id'], actor, sequence_owner, payload.get('serial'), presets)
        preset_id = payload.get('id')
        if preset_id is not None and (not isinstance(preset_id, str) or not TASK_ID.fullmatch(preset_id)):
            raise TaskError('invalid Fastboot preset ID')
        previous = presets.get(preset_id)
        if preset_id is not None and (not previous or previous.get('owner', '') != sequence_owner
                                      or previous['revision'] != payload.get('revision')):
            raise TaskError('命令序列已被修改或删除，请重新读取', 409)
        if action == 'sequence-delete':
            if previous is None or set(payload) - {'action', 'actor', 'id', 'revision'}:
                raise TaskError('invalid Fastboot delete request')
            del presets[preset_id]
            result = {}
        else:
            if set(payload) - {'action', 'actor', 'id', 'revision', 'name', 'script', 'files'}:
                raise TaskError('invalid Fastboot save request')
            name, script = payload.get('name'), payload.get('script')
            if (not isinstance(name, str) or not name.strip() or len(name.strip().encode()) > 240
                    or not name.isprintable() or _COMMAND_PRIVATE.search(name)):
                raise TaskError('请输入名称，在名称中不要填写凭据')
            files = _file_refs(payload.get('files', (previous or {}).get('files', {})))
            steps, _ = parse_script(script, files)
            if preset_id is None and len(presets) >= 100:
                raise TaskError('命令库已达到 100 条', 409)
            preset_id = preset_id or secrets.token_hex(12)
            artifact_ids = sorted(set(files.values()) | {step['artifact_id'] for step in steps if 'artifact_id' in step})
            value = {'id': preset_id, 'name': name.strip(), 'script': script, 'artifact_ids': artifact_ids}
            if sequence_owner:
                value['owner'] = sequence_owner
            if files:
                value['files'] = files
            presets[preset_id] = dict(value, revision=_digest(value))
            result = {'preset': presets[preset_id]}
        with artifacts.recovery_claim_locks((result.get('preset') or {}).get('artifact_ids', [])):
            for artifact_id in (result.get('preset') or {}).get('artifact_ids', []):
                artifact = artifacts.get(artifact_id) if actor == 'web' else artifacts.get(artifact_id, actor)
                if (artifact['state'] not in ('ready', 'claimed') or artifact['direction'] != 'upload'
                        or not 0 < artifact['size'] <= 1 << 30 or not _DIGEST.fullmatch(artifact.get('sha256') or '')):
                    raise TaskError(f'请重新选取文件 {artifact_id}', 409)
            _atomic(path, json.dumps(presets, ensure_ascii=False, separators=(',', ':')).encode())
        return response(200, dict(result, ok=True))


def handle(manager, discovery, payload, actor, *, sequence_owner=''):
    if sequence_owner is None or actor != 'web' and sequence_owner != actor:
        raise TaskError('自定义 Fastboot 需要主访问身份或维护者授权', 403)
    artifacts, owner = manager.artifacts, discovery.registry_owner
    if owner is None or not owner.supports_board:
        raise TaskError('自定义 Fastboot 需要 Go 工位后端', 409)
    path = Path(artifacts.root).parent / 'fastboot-sequences.json'
    if payload['action'] != 'sequence-run':
        # The browser adds its per-tab identity to JSON POSTs. Preset operations
        # are scoped by the authenticated owner, while runs use the tab lease.
        request = dict(payload)
        request.pop('client_id', None)
        return _edit(artifacts, path, request, actor, sequence_owner)
    if set(payload) - {'action', 'actor', 'client_id', 'id', 'revision', 'target_id', 'target_generation', 'serial', 'request_id'}:
        raise TaskError('invalid Fastboot run request')
    target, generation, preset_id = (payload.get(key) for key in ('target_id', 'target_generation', 'id'))
    if not all(isinstance(value, str) and TASK_ID.fullmatch(value) for value in (target, generation, preset_id)):
        raise TaskError('请选择 USB 下载设备和已保存的命令序列', 409)
    client, request_id = request_client_id(payload), payload.get('request_id')
    if not isinstance(client, str) or client and not re.fullmatch(r'[A-Za-z0-9_-]{1,80}', client):
        raise TaskError('invalid flash client')
    digest = _digest({key: payload.get(key) for key in ('id', 'revision', 'target_id', 'target_generation', 'serial')})
    validate_request(request_id, digest)
    request = dict(actor=actor, request_id=request_id, input_digest=digest)

    def replay():
        return owner.flash_probe('sequence-match', **request)

    if original := replay():
        return response(202, {'ok': True, 'task': manager.tasks.store.get(original)})
    with _LOCK:
        preset = _presets(path).get(preset_id)
    if not preset or preset.get('owner', '') != sequence_owner or preset['revision'] != payload.get('revision'):
        raise TaskError('命令序列已被修改或删除，请重新读取', 409)
    row = discovery.get(target, generation)
    device, serial = _selector(row['document']['device']), row.get('serial') or ''
    if sequence_owner and not serial:
        raise TaskError('维护者只能在已核实板载身份的 USB 目标上运行自定义 Fastboot', 403)
    if payload.get('serial') not in (None, serial) or not all(device.get(key) for key in ('usb_address', 'vendor_id', 'product_id')):
        raise TaskError('USB 连接已变化，请重新选择此设备', 409)
    if not getattr(discovery.executor, 'features', flash_features)(discovery.argv).get('custom_fastboot_sequence'):
        raise TaskError('请安装支持自定义 Fastboot 的刷机执行器', 409)
    steps, script = parse_script(preset['script'], preset.get('files'))
    sources, rows = {}, {}
    for artifact_id in {step['artifact_id'] for step in steps if 'artifact_id' in step}:
        row = artifacts.get(artifact_id, actor, serial or None)
        if (row['state'] != 'ready' or row['direction'] != 'upload' or not 0 < row['size'] <= 1 << 30
                or not _DIGEST.fullmatch(row.get('sha256') or '')):
            raise TaskError(f'文件 {artifact_id} 不可下载，请重新选取已上传的文件', 409)
        sources[artifact_id] = {'artifact_id': artifact_id, 'size': row['size'], 'sha256': row['sha256']}
        rows[artifact_id] = row
    task_id = secrets.token_hex(12)
    scope = dict(actor=actor, task_id=task_id, target_id=target, generation=generation, serial=serial, client_id=client)
    sequence = dict(name=preset['name'], revision=preset['revision'], script=script, step_count=len(steps),
                    sources=list(sources.values()))
    ownership = ownership_for(manager)
    proof = ownership.proof() if ownership else None

    def accept(capacity):
        return owner.flash_probe('accept', **scope, worker_capacity=capacity, request_id=request_id,
                                 input_digest=digest, fastboot_sequence=sequence, proof=proof)

    def finish(**values):
        owner.flash_probe('finish', **scope, **values)

    def run(context):
        def check():
            context.check()
            owner.flash_probe_checkpoint()

        def event(value):
            owner.flash_probe('sequence-event', **scope, document=json.loads(encode_document(value, 8192)))

        try:
            with ExitStack() as readers:
                for artifact_id in sorted(rows):
                    readers.enter_context(artifacts.open(artifact_id, actor, serial or None, task_id))
                wire = [step if 'artifact_id' not in step else {'download': {
                    'path': str(artifacts._path(step['artifact_id'], '.bin')),
                    **{key: rows[step['artifact_id']][key] for key in ('name', 'size', 'sha256')},
                }} for step in steps]
                check()
                owner.flash_probe('issue', **scope, proof=proof)
                result = discovery.executor.fastboot_sequence(discovery.argv, device, wire, check, on_event=event)
            if not isinstance(result, dict) or type(result.get('steps_completed')) is not int or result['steps_completed'] != len(steps):
                raise TaskError('刷机执行器未确认全部 Fastboot 步骤', 502)
        except RegistryUnavailable:
            raise
        except (TaskError, TaskCancelled, OSError, TypeError, ValueError, KeyError) as error:
            message = _visible_text(str(error)) or 'Fastboot 执行未完成，请查看原任务的步骤记录'
            finish(error=message, cleanup=getattr(error, 'cleanup_confirmed', True) is True,
                   cancelled=isinstance(error, TaskCancelled) or message == 'task cancelled')
            return
        finish(document={'steps_completed': result['steps_completed']}, cleanup=True)

    try:
        task = manager.tasks.start_native_workflow(task_id, actor, accept, run,
            lambda: finish(error='Fastboot 执行进程未启动', cleanup=True), replay,
            operation='fastboot-sequence', worker_name='Fastboot sequence')
    except RegistryOutcomeUnknown as error:
        return response(503, {'ok': False, 'error': str(error), 'task_id': error.task_id or task_id, 'request_id': request_id})
    return response(202, {'ok': True, 'task': task})
