"""Change the boot priority after a verified native storage inspection."""
import re
import secrets
import time

from .request_client import request_client_id
from .board_maintenance import check_local_attachment
from .board_ownership import ownership_for
from .flash_discovery import _diagnostic, _encoded, _selector
from .flash_runner import BoardControl, FlashBinding, SerialEndpoint, public_plan
from .flash_store import encode_document, validate_request
from .native_flash_probe import _evidence
from .results import response
from .tasks import TASK_ID, RegistryOutcomeUnknown, RegistryUnavailable, TaskCancelled, TaskError


def _submission(task):
    return response(202, {'ok': True, 'task': task, 'change': task['flash'].get('boot_priority_change')})


def start(actions, payload, actor):
    from .flash_tasks import _digest, _discovery

    if actor != 'web' and not actions.maintainer:
        raise TaskError('修改优先启动介质需要目标板维护权限', 403)
    source, target, generation = (payload.get(key) for key in ('id', 'target_id', 'target_generation'))
    if any(not isinstance(value, str) or not TASK_ID.fullmatch(value) for value in (source, target, generation)):
        raise TaskError('请选择当前 USB 连接对应的存储读取任务', 409)
    client_id = request_client_id(payload)
    if not isinstance(client_id, str) or client_id and not re.fullmatch(r'[A-Za-z0-9_-]{1,80}', client_id):
        raise TaskError('invalid flash client')
    expected, value = payload['expected'], payload['value']
    request_id, digest = payload.get('request_id'), _digest(payload)
    validate_request(request_id, digest)
    manager = actions.manager
    discovery = _discovery(manager)
    owner = discovery.registry_owner

    def replay():
        return owner.flash_prepare('priority-match', actor=actor, request_id=request_id, input_digest=digest)['task_id']

    original = replay()
    if original is not None:
        return _submission(manager.tasks.store.get(original))
    row = discovery.get(target, generation)
    serial, selector = row.get('serial'), _selector(row['document']['device'])
    if (not serial or payload.get('serial', serial) != serial or not discovery.argv or 'usb_address' not in selector
            or not callable(getattr(discovery.executor, 'set_boot_priority', None))):
        raise TaskError('请先读取已核实板卡的 USB 存储', 409)
    proof = ownership_for(manager).proof()
    task_id = secrets.token_hex(12)

    def call(action, **parameters):
        return owner.flash_prepare('priority-' + action, task_id=task_id, actor=actor, generation=generation, **parameters)

    def accept(capacity):
        check_local_attachment(manager, serial, actor, client_id)
        return call('accept', worker_capacity=capacity, parent_task_id=source, target_id=target, serial=serial, client_id=client_id, proof=proof,
                    selector=_encoded(selector), request_id=request_id, input_digest=digest, expected=expected, value=value,
                    maintainer=actions.maintainer)

    def run(context):
        next_check = 0.0

        def check(*, force=False):
            nonlocal next_check
            context.check()
            owner.flash_probe_checkpoint()
            now = time.monotonic()
            if force or now >= next_check:
                call('check', proof=proof)
                next_check = now + 0.5

        def event(document):
            document = public_plan(document)
            encode_document(document, 8192)
            call('event', event=document, proof=proof)

        try:
            check(force=True)
            observation = _evidence(discovery, row, selector, check)
            profile, identity = observation.get('profile') or {}, observation.get('identity') or {}
            if (observation.get('mode') != 'loader' or observation.get('supported') is not True
                    or profile.get('id') != 'auto-spacemit-gpt-v1' or profile.get('chip_family') != 'k3'
                    or profile.get('ram_loader_protocol') != 'spacemit-ram-v1' or profile.get('bootrom_identity')
                    or identity.get('serialno') != serial or identity.get('eeprom-serial') != serial):
                raise TaskError('优先启动介质修改需要确认此板卡的 K3 临时加载器', 409)
            bound = FlashBinding(serial, 1, profile['id'], profile, BoardControl(), SerialEndpoint('none'),
                                 'auto-' + target, discovery.argv, selector, target_id=target, target_generation=generation)
            observed = {'device': selector, 'mode': 'loader', 'supported': True,
                        'profile': {key: profile[key] for key in ('id', 'chip_family', 'ram_loader_protocol')},
                        'identity': {key: identity[key] for key in ('serialno', 'eeprom-serial')}}
            check(force=True)
            issued = call('issue', proof=proof, observation=observed)
            if (issued['generation'], issued['expected'], issued['value']) != (generation, expected, value):
                raise RegistryOutcomeUnknown(task_id, 'flash-boot-priority')
            event({'event': 'phase', 'phase': 'writing-boot-priority'})
            check(force=True)
            result = discovery.executor.set_boot_priority(bound, expected, value, check, on_event=event)
            if not isinstance(result, dict):
                raise TaskError('EEPROM 回读未确认', 502)
            result = {key: result[key] for key in ('ok', 'priority_source', 'verify_result', 'value', 'effective', 'changed')
                      if key in result}
            encode_document(result, 8192)
        except RegistryUnavailable:
            raise
        except (TaskError, TaskCancelled, OSError, TypeError, ValueError, KeyError) as error:
            detail = _diagnostic(str(error)) or 'EEPROM boot priority update failed'
            call('finish', cleanup=getattr(error, 'cleanup_confirmed', True) is True, error=detail,
                 cancelled=isinstance(error, TaskCancelled) or detail == 'task cancelled')
            return
        # The registry verifies the exact receipt with the held attachment. A
        # cancellation racing completed readback must not discard write evidence.
        call('finish', proof=proof, cleanup=True, result=result)

    def worker_not_started():
        call('finish', cleanup=True, error='EEPROM boot priority worker could not start')

    try:
        task = manager.tasks.start_native_flash_prepare(task_id, actor, accept, run, worker_not_started, replay)
    except RegistryOutcomeUnknown as error:
        return response(503, {'ok': False, 'error': str(error), 'task_id': error.task_id or task_id,
                              'request_id': request_id})
    return _submission(task)
