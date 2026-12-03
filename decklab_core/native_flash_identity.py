"""Read board EEPROM on the selected USB port under the Go task owner."""
from dataclasses import replace
import hashlib
import json
import re
import secrets
import time
from types import SimpleNamespace

from .flash_discovery import _diagnostic, _encoded, _profile, _selector
from .flash_runner import BoardControl, FlashBinding, SerialEndpoint, executor_capabilities, public_plan
from .flash_store import encode_document, validate_request
from .native_flash_prepare import _cleanup_workspace
from .results import response
from .tasks import TASK_ID, RegistryOutcomeUnknown, RegistryUnavailable, TaskCancelled, TaskError


class EEPROMRead:
    def __init__(self, discovery, binding, actor):
        self.discovery, self.binding, self.actor = discovery, binding, actor
        self.owner, self.executor = discovery.registry_owner, discovery.executor
        self.task_id = secrets.token_hex(12)
        self.generation = binding.target_generation
        self.workspace = None
        self.next_check = 0.0

    def call(self, action, **params):
        return self.owner.flash_eeprom(action, task_id=self.task_id, actor=self.actor, **params)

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
            # Bind this task to the original port and its USB generation before
            # any running adapter can communicate with the target.
            self.call('issue', generation=self.generation)
            check(force=True)
            binding = self.binding
            probe = self.executor.discover(self.discovery.argv, probe=True, device=binding.device, check=check)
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
            event({'event': 'phase', 'phase': 'reading-eeprom'})
            check(force=True)
            read = self.executor.board_eeprom(binding, None, None, None, check, on_event=event)
            check(force=True)
            if (not isinstance(read, dict) or read.get('ok', True) is not True
                    or not isinstance(read.get('serial'), str) or not isinstance(read.get('mac'), str)
                    or not isinstance(read.get('digest'), str) or not re.fullmatch(r'[0-9a-f]{64}', read['digest'])):
                raise TaskError('EEPROM 回读未确认，请重新读取', 502)
            result = {key: read[key] for key in ('serial', 'mac', 'digest')}
            result['ok'] = True
        except RegistryUnavailable:
            raise
        except (TaskCancelled, TaskError, OSError, TypeError, ValueError, KeyError) as error:
            cleanup = getattr(error, 'cleanup_confirmed', True) is True
            detail = _diagnostic(str(error)) or 'USB EEPROM read failed'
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
            self.call('finish', generation=self.generation, cleanup=True, result=result)
        except RegistryUnavailable:
            raise
        except TaskError as rejected:
            if rejected.status not in (400, 409, 413):
                raise
            self.call('finish', generation=self.generation, cleanup=True, error='EEPROM read receipt was rejected')
        _cleanup_workspace(self.executor, self.workspace)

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
    if actor != 'web':
        raise TaskError('读取板载身份需要主访问身份', 403)
    if payload['action'] != 'eeprom-read':
        raise TaskError('当前工位仅支持读取板载身份', 409)
    if set(payload) - {'action', 'target_id', 'target_generation', 'client_id', 'actor', 'request_id'}:
        raise TaskError('invalid EEPROM read request')
    target, generation, client = payload.get('target_id'), payload.get('target_generation'), payload.get('client_id', '')
    if any(not isinstance(value, str) or not TASK_ID.fullmatch(value) for value in (target, generation)):
        raise TaskError('请重新选择物理 USB 端口', 409)
    if not isinstance(client, str) or client and not re.fullmatch(r'[A-Za-z0-9_-]{1,80}', client):
        raise TaskError('invalid flash client')
    # Keep requests accepted before the Go cutover replayable on the same ID.
    digest = hashlib.sha256(json.dumps(payload, sort_keys=True).encode()).hexdigest()
    request_id = payload.get('request_id')
    validate_request(request_id, digest)
    owner = discovery.registry_owner
    runtime = actions.manager.tasks

    def replay():
        return owner.flash_eeprom('match', actor=actor, request_id=request_id, input_digest=digest)['task_id']

    old = replay()
    if old:
        return response(202, {'ok': True, 'task': runtime.store.get(old)})
    row = discovery.get(target, generation)
    device = _selector(row['document']['device'])
    if not discovery.argv or 'eeprom_identity' not in (executor_capabilities(discovery.argv) or ()):
        raise TaskError('请安装支持板载身份维护的刷机执行器', 409)
    if not device.get('usb_address') or device.get('vendor_id') != 0x361c:
        raise TaskError('请选择带 USB 位置的进迭时空下载设备', 409)
    # A duplicate or missing EEPROM serial is exactly why this action exists.
    # Board membership and ownership cannot be inferred from this USB reader.
    binding = FlashBinding('', 1, '', {}, BoardControl(), SerialEndpoint('none'), 'auto-' + target, discovery.argv,
                           device, target_id=target, target_generation=generation)
    job = EEPROMRead(discovery, binding, actor)

    def accept():
        return job.call('accept', client_id=client, target_id=target, generation=generation, selector=_encoded(device),
                        request_id=request_id, input_digest=digest)

    def worker_not_started():
        job.call('finish', generation=generation, cleanup=True, error='USB EEPROM reader worker could not start')

    try:
        task = runtime.start_native_flash_prepare(job.task_id, actor, accept, job.run, worker_not_started, replay)
    except RegistryOutcomeUnknown as error:
        return response(503, {'ok': False, 'error': str(error), 'task_id': error.task_id or job.task_id,
                              'request_id': request_id})
    return response(202, {'ok': True, 'task': task})
