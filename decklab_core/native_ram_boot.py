"""Start an uploaded OS in RAM on an identified USB target."""
from dataclasses import replace
from pathlib import Path
import re
import secrets
import tempfile
import time

from .request_client import request_client_id
from .board_maintenance import check_local_attachment
from .board_ownership import ownership_for
from .flash_discovery import _diagnostic, _encoded
from .flash_loaders import K1_RAM_BOOT_PROTOCOL, k3_dedicated_ram_loader_installed
from .flash_runner import public_plan
from .flash_store import AUDIT_EVENTS, encode_document, validate_request
from .native_flash_prepare import _cleanup_workspace, adopt_prepared_loader, stage_prepared_loader
from .native_flash_preview import bootrom_preview_supported, ready_loader
from .ramboot_prepare import K1_MUSE_PI_PRO_MODEL, K3_PICO_MODEL
from .results import response
from .tasks import RegistryOutcomeUnknown, RegistryUnavailable, TaskCancelled, TaskError


_K3_RAM_PROTOCOL = 'spacemit-ram-v1'
_K1_RAM_BYTES = 16653082624


def ready_ram_boot(binding, document):
    profile = binding.profile_data
    return (ready_loader(binding) and document.get('supported') is True and document.get('mode') != 'bootrom'
            and profile.get('id') == 'auto-spacemit-gpt-v1' and profile.get('chip_family') == 'k3'
            and profile.get('ram_loader_protocol') == _K3_RAM_PROTOCOL)


def ram_boot_reason(binding, document, actor):
    from .ramboot_tasks import availability

    if ready_ram_boot(binding, document):
        return availability(binding.profile_data, actor, binding.argv)
    if not bootrom_preview_supported(binding, document):
        return None
    if binding.profile_data.get('chip_family') == 'k3' and not k3_dedicated_ram_loader_installed():
        return '控制机需要安装配套的 K3 临时内存加载器'
    return availability(binding.profile_data, actor, binding.argv)


def start(actions, payload, actor, input_digest):
    manager = actions.manager
    owner = manager.tasks.registry_owner
    request_id = payload.get('request_id')
    validate_request(request_id, input_digest)

    def replay():
        return owner.flash_prepare('ram-match', actor=actor, request_id=request_id, input_digest=input_digest)['task_id']

    original = replay()
    if original is not None:
        return response(202, {'ok': True, 'task': owner.query(task_id=original, actor=actor)['task']})
    if not payload.get('target_id'):
        raise TaskError('内存启动需要检测到的 USB 下载目标', 409)
    device = actions._device(None, payload, actor)
    binding, executor = actions._target(device, actor, payload)
    reason = ram_boot_reason(binding, device.row['document'], actor)
    if reason != '':
        raise TaskError(reason or '此平台不支持内存启动', 503 if reason else 409)
    if type(payload.get('binding_revision')) is not int or payload['binding_revision'] != binding.binding_revision:
        raise TaskError('flash binding changed; refresh capabilities', 409)
    client = request_client_id(payload)
    if not isinstance(client, str) or client and not re.fullmatch(r'[A-Za-z0-9_-]{1,80}', client):
        raise TaskError('invalid flash client')
    proof = ownership_for(manager).proof()
    task_id = secrets.token_hex(12)
    artifact_id = payload.get('artifact_id')

    def call(phase, **values):
        if phase == 'loader-observation':
            # Storage inventory is outside this task's receipt. On large disks
            # it can exceed the bounded loader verification frame.
            values['observation'] = {key: value for key, value in values['observation'].items()
                                     if key != 'inspection'}
        return owner.flash_prepare('ram-' + phase, actor=actor, task_id=task_id, **values)

    def accept(capacity):
        check_local_attachment(manager, binding.serial, actor, client)
        return call('accept', worker_capacity=capacity, client_id=client, serial=binding.serial, target_id=binding.target_id,
                    generation=binding.target_generation, proof=proof, request_id=request_id, input_digest=input_digest,
                    selector=_encoded(binding.device), artifact_id=artifact_id, binding_revision=binding.binding_revision)

    def run(context):
        _run(manager, executor, binding, actor, call, proof, artifact_id, context)

    def worker_not_started():
        call('finish', cleanup=True, error='USB RAM boot worker could not start')

    try:
        task = manager.tasks.start_native_flash_prepare(task_id, actor, accept, run, worker_not_started, replay)
    except RegistryOutcomeUnknown as error:
        return response(503, {'ok': False, 'error': str(error), 'task_id': error.task_id or task_id,
                              'request_id': request_id})
    return response(202, {'ok': True, 'task': task})


def _run(manager, executor, binding, actor, call, proof, artifact_id, context):
    from .flash_tasks import _discovery
    from .ramboot_tasks import _prepare

    owner = manager.tasks.registry_owner
    generation = dict(generation=binding.target_generation, proof=proof)
    artifact_serial = None if actor == 'web' else binding.serial
    last_check = 0.0
    handoff_started = False
    family = binding.profile_data.get('chip_family')
    k1 = family == 'k1'
    workspace = None

    def checkpoint():
        context.check()
        owner.flash_probe_checkpoint()

    def check(*, force=False):
        nonlocal last_check
        checkpoint()
        now = time.monotonic()
        if force or now >= last_check + 0.5:
            call('check', **generation)
            last_check = now

    def phase(name):
        event({'event': 'phase', 'phase': name, 'done': 0, 'total': 0})

    def event(value):
        nonlocal handoff_started
        if (value.get('phase') not in ('preparing-loader', 'ramboot-identify', 'ramboot-prepare', 'ramboot-transfer', 'ramboot-handoff')
                and value.get('event') not in AUDIT_EVENTS):
            return
        document = public_plan(value)
        document.setdefault('event', 'phase')
        encode_document(document, 8192)
        call('event', event=document)
        if value.get('phase') == 'ramboot-handoff':
            handoff_started = True

    def transfer_check():
        if handoff_started:
            checkpoint()
        else:
            check()

    try:
        row = manager.artifacts.get(artifact_id, actor, artifact_serial)
        with manager.artifacts.open(artifact_id, actor, artifact_serial, task_id=context.id):
            check(force=True)
            call('issue', **generation)
            pending_k1_proof = False
            if binding.profile_data.get('bootrom_identity'):
                phase('preparing-loader')
                staged = executor.ram_boot_workspace(binding, check)
                workspace = str(executor._owned_workspace(staged['workspace']))
                call('workspace', workspace=workspace)
                execution = executor.execution_binding(binding, staged['execution_profile'], workspace, check)
                protocol = K1_RAM_BOOT_PROTOCOL if k1 else _K3_RAM_PROTOCOL
                if execution.profile_data.get('ram_loader_protocol') != protocol:
                    raise TaskError(f'预备加载器没有提供已审核的 {family.upper()} RAM 启动能力', 409)
                check(force=True)
                call('loader-issue', **generation)
                prepared = executor.prepare(execution, event, checkpoint, task_id=context.id, attempt_id=context.id)
                discovery = _discovery(manager)
                if k1:
                    if (not isinstance(prepared, dict) or prepared.get('prepared') is not True
                            or prepared.get('final_checked') is not True or prepared.get('write_result') != 'not-started'):
                        raise TaskError('K1 临时加载器未确认准备完成', 409)
                    final = stage_prepared_loader(discovery, executor, execution, prepared, generation,
                                                  checkpoint, call, task_id=context.id, same_port=True)
                    # K1's read-only RAM boot probe accepts the pinned BootROM
                    # profile and confirms EEPROM and DRAM on the new selector.
                    binding = replace(execution, device=final, target_generation=generation['generation'])
                    check(force=True)
                    pending_k1_proof = True
                else:
                    binding = adopt_prepared_loader(discovery, executor, execution, prepared, generation,
                                                    checkpoint, check, call, task_id=context.id, protocol=protocol)
            phase('ramboot-identify')
            board = executor.ram_boot(binding, binding.serial, check=check)
            model = K1_MUSE_PI_PRO_MODEL if k1 else K3_PICO_MODEL
            if board.get('serial') != binding.serial or board.get('model') != model:
                raise TaskError('内存启动加载器报告的板型或序列号与已核实设备不符', 409)
            ram_bytes = board.get('ram_bytes')
            if type(ram_bytes) is not int or not 4 << 30 <= ram_bytes <= 128 << 30 or k1 and ram_bytes != _K1_RAM_BYTES:
                raise TaskError('无法确认板卡可用内存容量', 409)
            if pending_k1_proof:
                call('loader-observation', **generation, observation={
                    'device': binding.device, 'protocol': K1_RAM_BOOT_PROTOCOL,
                    'board': {'serial': binding.serial, 'model': model, 'ram_bytes': ram_bytes},
                })
                check(force=True)
            phase('ramboot-prepare')
            if workspace is None:
                cache = executor._directory(executor.root / 'cache')
                workspace = str(executor._owned_workspace(tempfile.mkdtemp(prefix='plan-', dir=cache)))
                call('workspace', workspace=workspace)
            output = Path(workspace) / 'ram-payload'
            path = manager.artifacts._path(artifact_id, '.bin')
            receipt = _prepare([str(path), '--board-model', board['model'], '--ram-bytes', str(ram_bytes),
                                '--output', str(output), '--expected-sha256', row['sha256'], '--task-result'], context)
            receipt['image'] = row['name']
            encode_document(receipt, 64 * 1024)
            check(force=True)
            call('transfer', result=receipt, **generation)
            handoff = executor.ram_boot(binding, binding.serial, output, receipt['files'], event, transfer_check,
                                        image_sha256=row['sha256'])
            if handoff.get('handoff') != 'acknowledged':
                raise TaskError('没有收到内存启动的交接确认', 502)
            if k1 and (handoff.get('serial'), handoff.get('model'), handoff.get('ram_bytes')) != (
                    binding.serial, model, ram_bytes):
                raise TaskError('K1 内存启动交接的板卡身份或内存容量不符', 409)
    except RegistryUnavailable:
        raise
    except Exception as error:
        cleanup = getattr(error, 'cleanup_confirmed', True) is True
        detail = _diagnostic(str(error)) or 'USB RAM boot failed'
        if not cleanup and workspace is None and getattr(error, 'workspace', None):
            try:
                workspace = str(executor._owned_workspace(error.workspace))
                call('workspace', workspace=workspace)
            except (OSError, TaskError):
                pass
        call('finish', cleanup=cleanup, cancelled=isinstance(error, TaskCancelled) or detail == 'task cancelled',
             error=detail)
        if cleanup:
            _cleanup_workspace(executor, workspace)
        return
    call('finish', cleanup=True, result={'handoff': handoff['handoff']})
    _cleanup_workspace(executor, workspace)
