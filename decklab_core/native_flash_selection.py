"""Review and confirm writes on the existing, protected ordinary flash workspace."""
import hashlib
import secrets
import time

from .flash_loaders import K1_NOR_PROTOCOL
from .flash_progress import PreviewProgress
from .flash_runner import public_plan
from .flash_store import AUDIT_EVENTS, encode_document
from .results import response
from .tasks import TaskError


def begin(native, task_id, record, details):
    layout = record['inspection']['layout_digest']
    encode_document(details)
    reply = native._call('begin-selection', task_id, generation=native.generation, proof=native.proof,
                         layout_digest=layout, input_digest=record['binding_digest'], details=details)
    return reply['deadline']


def _intent(actions, record, payload, actor):
    intent = dict(record['intent'], selections=payload.get('selections', []))
    for option in ('verify', 'reset_after', 'skip_ec'):
        if option in payload:
            intent[option] = payload[option]
    if payload.get('artifact_id'):
        intent.update(artifact_id=payload['artifact_id'], mode=payload.get('mode', 'partitions'),
                      target_storage=payload.get('target_storage', ''),
                      firmware_artifact_id=payload.get('firmware_artifact_id'),
                      firmware_table=payload.get('firmware_table'))
        return actions._intent(intent)
    if any(option in payload for option in ('firmware_artifact_id', 'firmware_table', 'mode', 'target_storage')):
        raise TaskError('companion firmware and target storage require a workspace image preview')
    chosen = intent['selections']
    if not isinstance(chosen, list) or not chosen or not isinstance(chosen[0], dict):
        raise TaskError('select at least one target partition')
    intent['artifact_id'] = chosen[0].get('artifact_id')
    intent = actions._intent(intent)
    for item in intent['selections']:
        candidate = actions.manager.artifacts.get(item['artifact_id'], actor)
        if candidate['name'].lower().endswith(('.tar.gz', '.tgz', '.tar', '.zip')):
            intent['artifact_id'] = candidate['id']
            break
    return intent


def _preview(actions, payload, actor, waiter, native, request, task_id):
    from dataclasses import replace
    from .flash_tasks import _selection_layout_matches

    operation, record = waiter['operation'], waiter['record']
    binding, executor = operation.binding, operation.executor
    intent = _intent(actions, record, payload, actor)
    if binding.profile_data.get('ram_loader_protocol') == K1_NOR_PROTOCOL:
        chosen = intent['selections']
        if (intent['mode'] != 'partitions' or intent['verify'] != 'required' or intent['target_storage']
                or len(chosen) != 1 or (chosen[0]['storage'], chosen[0]['partition']) != ('active', 'opensbi')):
            raise TaskError('K1 NOR 工作区仅支持 OpenSBI 单分区与强制回读校验', 409)
    source_record = record
    source_options = ('artifact_id', 'firmware_artifact_id', 'firmware_table', 'mode', 'verify', 'target_storage')
    if payload.get('artifact_id') and payload.get('plan_id'):
        source_record = native._call('selection-load', task_id, **request, plan_id=payload['plan_id'])['plan']
        if (any(source_record['intent'].get(key) != intent.get(key) for key in source_options)
                or bool(source_record['intent'].get('skip_ec')) != bool(intent.get('skip_ec'))):
            raise TaskError('source image preview changed or expired', 409)
    cached = (source_record if source_record['executor_plan'].get('image_type') in ('package', 'payload', 'payload.gz', 'bundle')
              and all(source_record['intent'].get(key) == intent.get(key) for key in source_options)
              and bool(source_record['intent'].get('skip_ec')) == bool(intent.get('skip_ec'))
              and all(item['artifact_id'] == intent['artifact_id'] for item in intent['selections']) else None)
    if not cached and source_record['executor_plan'].get('base_profile') is not None:
        binding = replace(binding, profile_data=source_record['executor_plan']['base_profile'])
    source = actions.manager.artifacts.get(intent['artifact_id'], actor)
    timing = PreviewProgress(native, task_id, source, binding.endpoint,
                             source['name'].lower().endswith(('.gz', '.tgz', '.zip')), records=[])

    def event(value):
        if value.get('event') in AUDIT_EVENTS:
            native.append_event(task_id, public_plan(value))
        else:
            timing.event(value)

    def publish(selected):
        operation.check()
        if selected['requires_prepare'] or not _selection_layout_matches(record, selected, request['layout_digest']):
            raise TaskError('flash target layout changed during preview', 409)
        document = encode_document(selected, 1024 * 1024)
        plan_id = secrets.token_hex(12)
        digest = hashlib.sha256(document.encode()).hexdigest()
        native._call('selection-plan', task_id, **request, plan_id=plan_id, plan_digest=digest, plan_document=document)
        return dict(selected, plan_id=plan_id, digest=digest)

    succeeded = False
    try:
        selected = actions._make_plan(binding, executor, intent, actor, record['serial'], operation.check,
                                      task_id, prepared=cached, baseline_record=record, on_event=event,
                                      put_plan=publish, read_details=native.details)
        succeeded = True
    except BaseException as error:
        if getattr(error, 'stage', None) in ('image-plan', 'check-plan'):
            native.append_event(task_id, {'event': 'error', 'phase': 'preview-failed', 'stage': error.stage,
                'message': '镜像预览失败（' + error.stage + '），未开始刷写；' + str(error)[:512]})
        if getattr(error, 'cleanup_confirmed', True) is False:
            waiter['failure'] = error
            try:
                actions._retain_sources(error, task_id, actor, record['serial'], waiter['claimed'])
                if getattr(error, 'workspace', None):
                    native.update_details(task_id, {'workspace': error.workspace})
            finally:
                waiter['event'].set()
        raise
    finally:
        timing.finish(succeeded)
    return response(200, {'ok': True, 'plan': actions._preview(selected),
                         'inspection': public_plan(selected.get('inspection') or {}),
                         'payload_candidates': public_plan(selected.get('payload_candidates') or [])})


def select(actions, payload, actor):
    from .flash_tasks import _selection_layout_matches, _services, _source_ids
    from .native_flash_workspace import matches_workspace_attachment

    if actor != 'web' and not actions.maintainer:
        raise TaskError('flash selection requires a board maintainer grant', 403)
    if not isinstance(payload, dict) or set(payload) - {
            'id', 'key', 'serial', 'actor', 'client_id', 'layout_digest', 'selections',
            'preview', 'plan_id', 'request_id', 'target_id', 'target_generation', 'artifact_id',
            'firmware_artifact_id', 'firmware_table', 'mode', 'target_storage',
            'verify', 'reset_after', 'skip_ec', 'retain_backup'}:
        raise TaskError('invalid flash selection request')
    task_id = payload.get('id')
    task = actions._owned_task(task_id, actor, payload.get('serial'))
    details = task.get('flash') or {}
    target, generation = payload.get('target_id'), payload.get('target_generation')
    if (not details.get('selection_workspace') or not target or not generation
            or not matches_workspace_attachment(task, target, generation)):
        raise TaskError('flash selection USB target changed', 409)
    retain = payload.get('retain_backup', False)
    if type(retain) is not bool or retain and payload.get('preview') is True:
        raise TaskError('retaining a backup requires a confirmed NOR snapshot')
    request = dict(target_id=target, generation=generation, layout_digest=payload.get('layout_digest'))
    manager = actions.manager
    if details.get('selection_request') and payload.get('preview') is not True:
        manager.tasks.registry_owner.flash_prepare('execute-select', task_id=task_id, actor=actor, **request,
            plan_id=payload.get('plan_id'), request_id=payload.get('request_id'), retain_backup=retain)
        return response(200, {'ok': True, 'task': manager.tasks.store.get(task_id)})
    _services(manager)
    with manager._flash_waiters_lock:
        waiter = manager._flash_waiters.get(task_id)
    if waiter is None:
        raise TaskError('flash task is not waiting for partition selection', 409)
    with waiter['lock']:
        if waiter.get('closed') or waiter['selected'] is not None or time.time() >= waiter['deadline']:
            raise TaskError('flash partition selection is no longer available', 409)
        operation, record = waiter['operation'], waiter['record']
        native = operation.native
        request['proof'] = native.proof
        operation.check()
        if request['layout_digest'] != record['inspection']['layout_digest']:
            raise TaskError('flash target layout changed; refresh selection', 409)
        if payload.get('preview') is True:
            return _preview(actions, payload, actor, waiter, native, request, task_id)
        selected = native._call('selection-load', task_id, **request, plan_id=payload.get('plan_id'))['plan']
        if not _selection_layout_matches(record, selected, request['layout_digest']):
            raise TaskError('flash selection layout differs from prepared target', 409)
        sources = sorted(_source_ids(selected['intent']))
        with manager.artifacts.recovery_claim_locks(sources):
            native._call('select', task_id, **request, plan_id=selected['plan_id'], plan_digest=selected['digest'],
                         request_id=payload.get('request_id'), retain_backup=retain, details=actions._preview(selected))
            waiter['claimed'].extend(source for source in sources if source not in waiter['claimed'])
            waiter['selected'] = selected
        waiter['event'].set()
    return response(200, {'ok': True, 'task': manager.tasks.store.get(task_id)})
