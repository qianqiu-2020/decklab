"""Read and update board EEPROM under the Go USB task owner."""
from dataclasses import replace
import hashlib
import json
import re
import secrets
import time
from types import SimpleNamespace

from .board_maintenance import check_local_attachment
from .board_ownership import ownership_for
from .request_client import request_client_id, request_with_legacy_client_field
from .flash_discovery import _diagnostic, _encoded, _profile, _selector
from .flash_identity import validate_change
from .flash_runner import BoardControl, FlashBinding, SerialEndpoint, executor_capabilities, public_plan
from .flash_store import encode_document, validate_request
from .native_flash_prepare import _cleanup_workspace
from .results import response
from .tasks import TASK_ID, RegistryOutcomeUnknown, RegistryUnavailable, TaskCancelled, TaskError


class EEPROMTask:
    def __init__(self, discovery, binding, actor, operation='eeprom-read', field=None, value=None, *,
                 link_probe=None, expected_serial=None):
        self.discovery, self.binding, self.actor = discovery, binding, actor
        self.owner, self.executor = discovery.registry_owner, discovery.executor
        self.operation, self.field, self.value = operation, field, value
        self.task_id = secrets.token_hex(12)
        self.generation = binding.target_generation
        self.workspace = None
        self.link_probe = link_probe
        self.expected_serial = expected_serial
        self.next_check = 0.0

    def call(self, action, **params):
        return self.owner.flash_eeprom(action, task_id=self.task_id, actor=self.actor, **params)

    def with_available_serial(self, action, **params):
        if self.field != 'serial':
            return self.call(action, **params)
        manager = self.discovery.manager
        with manager.lock:
            board = manager.boards.get(self.value)
            if board and board.connection and board.connection.present:
                raise TaskError('此序列号已用于其他在线板卡，请核对新编号', 409)
            return self.call(action, live_serial_available=True, **params)

    def save(self, check, event):
        # The EEPROM helper compares the exact prior digest before it can write.
        # The Go owner first replaces the generation, atomically invalidating older approvals.
        confirmation = self.with_available_serial('issue', generation=self.generation, eeprom_operation=self.operation)
        changed = confirmation['generation']
        if changed == self.generation or confirmation['field'] != self.field or confirmation['value'] != self.value:
            raise RegistryOutcomeUnknown(self.task_id, 'flash-eeprom-save')
        self.generation = changed
        selected = replace(self.binding, target_generation=changed)
        event({'event': 'phase', 'phase': 'saving-eeprom'})
        check(force=True)
        return self.executor.board_eeprom(selected, self.field, self.value, confirmation['expected_digest'], check,
                                          on_event=event)

    def run(self, context):
        def check(*, force=False, transition=False):
            context.check()
            self.owner.flash_probe_checkpoint()
            now = time.monotonic()
            if force or now >= self.next_check:
                self.call('checkpoint' if transition else 'check', generation=self.generation)
                self.next_check = now + 0.5

        def event(document):
            document = public_plan(document)
            encode_document(document, 8192)
            self.call('event', generation=self.generation, event=document)

        def workspace_ready(workspace):
            self.workspace = str(self.executor._owned_workspace(workspace))
            self.call('workspace', generation=self.generation, workspace=self.workspace)

        try:
            context.check()
            self.owner.flash_probe_checkpoint()
            writing = self.operation == 'eeprom-save'
            if writing:
                read, linked = self.save(check, event), None
            else:
                read, linked = self.read(check, event, workspace_ready)
            check(force=True)
            if (not isinstance(read, dict) or read.get('ok', True) is not True
                    or not isinstance(read.get('serial'), str) or not isinstance(read.get('mac'), str)
                    or not isinstance(read.get('digest'), str) or not re.fullmatch(r'[0-9a-f]{64}', read['digest'])):
                raise TaskError('EEPROM 回读未确认，请重新读取', 502)
            result = {key: read[key] for key in ('serial', 'mac', 'digest')}
            if self.expected_serial is not None and result['serial'] != self.expected_serial:
                raise TaskError('USB 读到的板载序列号与当前开发板不一致，请核对接线。', 409)
            result['ok'] = True
            evidence = {}
            if writing:
                if read.get('verify_result') != 'verified':
                    raise TaskError('EEPROM 写入结果未确认', 502)
                result['verify_result'] = 'verified'
            if linked is not None:
                selected, probed_serial = linked
                if not read['serial'] or probed_serial not in (None, '', read['serial']):
                    raise TaskError('最终下载连接的 EEPROM 身份不一致，未关联串口', 409)
                evidence['observation'] = {'serial': read['serial'], 'device': selected,
                                           'connection_id': self.link_probe.connection_id}
        except RegistryUnavailable:
            raise
        except (TaskCancelled, TaskError, OSError, TypeError, ValueError, KeyError) as error:
            cleanup = getattr(error, 'cleanup_confirmed', True) is True
            detail = _diagnostic(str(error)) or 'USB EEPROM operation failed'
            if not cleanup and self.workspace is None:
                try:
                    self.workspace = str(self.executor._owned_workspace(getattr(error, 'workspace', None)))
                except (OSError, TaskError, TypeError):
                    pass
            retained = {'workspace': self.workspace} if not cleanup and self.workspace else {}
            self.call('finish', generation=self.generation, cleanup=cleanup, error=detail,
                      cancelled=isinstance(error, TaskCancelled) or detail == 'task cancelled', **retained)
            if cleanup:
                _cleanup_workspace(self.executor, self.workspace)
            return
        try:
            self.call('finish', generation=self.generation, cleanup=True, result=result, **evidence)
        except RegistryUnavailable:
            raise
        except TaskError as rejected:
            if rejected.status not in (400, 409, 413):
                raise
            self.call('finish', generation=self.generation, cleanup=True, error='EEPROM verification receipt was rejected')
        _cleanup_workspace(self.executor, self.workspace)

    def read(self, check, event, workspace_ready):
        # Pin the selected physical connection before the first active USB probe.
        self.call('issue', generation=self.generation)
        check(force=True)
        binding = self.binding
        if self.link_probe is None:
            probe = self.executor.discover(self.discovery.argv, probe=True, device=binding.device, check=check)
        else:
            probe = {'devices': [self.link_probe(binding, check, allow_bootrom=True)]}
        candidates = probe.get('devices') if isinstance(probe, dict) else None
        if (not isinstance(candidates, list) or len(candidates) != 1 or not isinstance(candidates[0], dict)
                or _selector(candidates[0].get('device')) != binding.device):
            raise TaskError('USB 连接已变化，请重新读取', 409)
        candidate = candidates[0]
        if candidate.get('mode') == 'bootrom':
            profile = _profile(candidate.get('profile'))
            binding = replace(binding, profile=profile['id'], profile_data=profile)
            binding = self.prepare_reader(binding, candidate, check, event, workspace_ready)
        elif candidate.get('mode') != 'loader':
            raise TaskError('当前 USB 设备没有可读取 EEPROM 的下载加载器', 409)
        linked = None
        if self.link_probe is not None:
            verified = self.link_probe(binding, check) if candidate.get('mode') == 'bootrom' else candidate
            if verified.get('mode') != 'loader' or not isinstance(verified.get('identity', {}), dict):
                raise TaskError('无法核实最终 USB 加载器的串口回显', 409)
            self.link_probe.record_verified()
            linked = binding.device, verified.get('identity', {}).get('eeprom-serial')
        event({'event': 'phase', 'phase': 'reading-eeprom'})
        check(force=True)
        return self.executor.board_eeprom(binding, None, None, None, check, on_event=event), linked

    def prepare_reader(self, binding, candidate, check, event, workspace_ready):
        profile = binding.profile_data
        self.call('bootrom', generation=self.generation, observation={
            'device': binding.device, 'mode': 'bootrom', 'profile': profile, 'supported': candidate.get('supported') is True,
            'preparable': candidate.get('preparable') is True or candidate.get('can_prepare_from_image') is True})
        event({'event': 'phase', 'phase': 'preparing-loader'})
        check(force=True)

        def preparing_check():
            check(transition=True)

        prepared = self.executor.prepare_identity_reader(binding, SimpleNamespace(id=self.task_id, check=preparing_check),
                                                        self.task_id, on_event=event, workspace_ready=workspace_ready)
        if not isinstance(prepared, dict):
            raise TaskError('USB loader did not report its final connection', 502)
        final = _selector(prepared.get('final_device'))
        if final['port_path'] != binding.device['port_path']:
            raise TaskError('下载设备已重新枚举到其他 USB 位置，请重新选择端口', 409)
        if final == binding.device:
            raise TaskError('准备后的 USB 连接代次未确认，请重新选择端口', 409)
        passive = self.executor.discover(self.discovery.argv, probe=False, check=preparing_check)
        devices = passive.get('devices') if isinstance(passive, dict) else None
        if (not isinstance(devices, list) or len(devices) > 128
                or any(not isinstance(candidate, dict) for candidate in devices)):
            raise TaskError('USB discovery returned an invalid device list', 502)
        ports = [_selector(candidate.get('device')) for candidate in devices]
        if [selected for selected in ports if selected['port_path'] == final['port_path']] != [final]:
            raise TaskError('准备后的 USB 连接已变化，请重新读取', 409)
        check(force=True, transition=True)
        handoff = {key: prepared[key] for key in ('prepared', 'final_checked', 'final_identity', 'write_result')
                   if key in prepared}
        handoff['final_device'] = final
        receipt = self.call('handoff', generation=self.generation, selector=_encoded(final), result=handoff)
        final_generation = receipt.get('generation')
        if (not isinstance(final_generation, str) or not TASK_ID.fullmatch(final_generation)
                or final_generation == self.generation):
            raise RegistryOutcomeUnknown(self.task_id, 'flash-eeprom-handoff')
        self.generation = final_generation
        check(force=True)
        return replace(binding, device=final, target_generation=final_generation)


def start(actions, discovery, payload, actor):
    operation = payload['action']
    writing = operation == 'eeprom-save'
    scoped = actor != 'web'
    if scoped and (writing or not actions.maintainer):
        raise TaskError('读取已核实板卡的身份需要单板维护授权，修改需要主访问身份', 403)
    fields = {'action', 'target_id', 'target_generation', 'client_id', 'actor', 'request_id'}
    if writing:
        fields.update(('read_id', 'field', 'value'))
    else:
        fields.add('serial' if scoped else 'expected_serial')
    if set(payload) - fields:
        raise TaskError('invalid EEPROM request')
    target, generation, client = payload.get('target_id'), payload.get('target_generation'), request_client_id(payload)
    if any(not isinstance(value, str) or not TASK_ID.fullmatch(value) for value in (target, generation)):
        raise TaskError('请重新选择物理 USB 端口', 409)
    if not isinstance(client, str) or client and not re.fullmatch(r'[A-Za-z0-9_-]{1,80}', client):
        raise TaskError('invalid flash client')
    # Keep requests accepted before the Go cutover replayable on the same ID.
    digest = hashlib.sha256(json.dumps(request_with_legacy_client_field(payload), sort_keys=True).encode()).hexdigest()
    request_id = payload.get('request_id')
    validate_request(request_id, digest)
    owner = discovery.registry_owner
    runtime = actions.manager.tasks

    def replay():
        return owner.flash_eeprom('match', actor=actor, request_id=request_id, input_digest=digest,
                                  eeprom_operation=operation)['task_id']

    old = replay()
    if old:
        return response(202, {'ok': True, 'task': runtime.store.get(old)})
    field, value = payload.get('field'), payload.get('value')
    if writing:
        validate_change(field, value)
        if not isinstance(payload.get('read_id'), str) or not TASK_ID.fullmatch(payload['read_id']):
            raise TaskError('请先读取此 USB 端口的当前 EEPROM 内容', 409)
        if field == 'mac':
            value = value.lower()
    row = discovery.get(target, generation)
    device = _selector(row['document']['device'])
    expected = payload.get('serial' if scoped else 'expected_serial')
    if scoped and (not expected or row.get('serial') != expected):
        raise TaskError('读取板载身份前，请先核对授权板卡的当前 USB 连接', 403)
    if scoped or 'expected_serial' in payload:
        if not isinstance(expected, str) or not re.fullmatch(r'[A-Za-z0-9][A-Za-z0-9_.:-]{3,99}', expected):
            raise TaskError('invalid expected board serial')
        registry = discovery.manager.board_registry
        if not registry.get(expected) or registry.has_conflict(expected) or row.get('serial') not in (None, '', expected):
            raise TaskError('USB 设备身份与当前开发板不一致，请核对接线。', 409)
    if not discovery.argv or 'eeprom_identity' not in (executor_capabilities(discovery.argv) or ()):
        raise TaskError('请安装支持板载身份维护的刷机执行器', 409)
    if not device.get('usb_address') or device.get('vendor_id') != 0x361c:
        raise TaskError('请选择带 USB 位置的进迭时空下载设备', 409)
    # A duplicate or missing EEPROM serial is exactly why this action exists.
    # Board membership and ownership cannot be inferred from this USB reader.
    binding = FlashBinding('', 1, '', {}, BoardControl(), SerialEndpoint('none'), 'auto-' + target, discovery.argv,
                           device, target_id=target, target_generation=generation)
    job = EEPROMTask(discovery, binding, actor, operation, field, value, expected_serial=expected)
    proof = ownership_for(discovery.manager).proof() if expected else None

    def accept(capacity):
        mutation = {'read_id': payload['read_id'], 'field': field, 'value': value} if writing else {}
        if expected is not None:
            check_local_attachment(discovery.manager, expected, actor, client)
        return job.with_available_serial('accept', worker_capacity=capacity, client_id=client, target_id=target,
                                         generation=generation, selector=_encoded(device), request_id=request_id,
                                         input_digest=digest, eeprom_operation=operation, serial=expected or '',
                                         maintainer=scoped, proof=proof, **mutation)

    def worker_not_started():
        job.call('finish', generation=generation, cleanup=True, error='USB EEPROM worker could not start')

    try:
        task = runtime.start_native_flash_prepare(job.task_id, actor, accept, job.run, worker_not_started, replay)
    except RegistryOutcomeUnknown as error:
        return response(503, {'ok': False, 'error': str(error), 'task_id': error.task_id or job.task_id,
                              'request_id': request_id})
    return response(202, {'ok': True, 'task': task})
