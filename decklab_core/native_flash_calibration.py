"""Measure one USB connection under the Go owner's flash reservation."""
import re
import secrets
import time

from .board_maintenance import check_local_attachment
from .board_ownership import ownership_for
from .flash_discovery import _diagnostic, _encoded
from .flash_loaders import k3_dedicated_ram_loader_installed
from .flash_runner import public_plan
from .flash_store import encode_document, validate_request
from .native_flash_prepare import _cleanup_workspace, adopt_prepared_loader
from .native_flash_preview import bootrom_preview_supported, ready_loader
from .results import response
from .tasks import RegistryOutcomeUnknown, RegistryUnavailable, TaskCancelled, TaskError


def supported(binding, document, executor):
    profile = binding.profile_data
    return (profile.get('id') == 'auto-spacemit-gpt-v1' and profile.get('chip_family') == 'k3'
            and getattr(executor, 'supports_calibrate', False)
            and (document.get('mode') == 'loader' and ready_loader(binding)
                 or bootrom_preview_supported(binding, document) and k3_dedicated_ram_loader_installed()))


def _validate_result(result, serial, storage, measure_write):
    if not isinstance(result, dict):
        raise TaskError('invalid USB calibration result', 502)
    identity = result.get('identity')
    disk = result.get('system_disk')
    prediction = result.get('predicted')
    if (result.get('ok') is not True or not isinstance(identity, dict)
            or (identity.get('eeprom-serial') or identity.get('serialno')) != serial
            or not isinstance(disk, str) or not re.fullmatch(r'(nvme|scsi|mmc|usb):[0-3]', disk)
            or storage not in ('auto', disk)
            or not isinstance(prediction, dict) or prediction.get('write_measured') is not measure_write):
        raise TaskError('USB calibration result did not match the confirmed board, disk or write option', 502)


def _observation(value):
    # Large partition inventories are unrelated to the calibration proof.
    return {key: entry for key, entry in value.items() if key != 'inspection'}


def _run(discovery, original, call, proof, storage, measure_write, forget, context):
    from .native_flash_probe import _evidence

    executor, owner = discovery.executor, discovery.registry_owner
    generation = dict(generation=original.target_generation, proof=proof)
    next_check = 0.0
    workspace = None
    cleanup = True

    def checkpoint():
        context.check()
        owner.flash_probe_checkpoint()

    def check(*, force=False):
        nonlocal next_check
        checkpoint()
        now = time.monotonic()
        if force or now >= next_check:
            call('check', **generation)
            next_check = now + 0.5

    def event(value):
        document = public_plan(value)
        encode_document(document, 8192)
        call('event', event=document)

    def loader_call(action, **params):
        if action == 'loader-observation':
            params['observation'] = _observation(params['observation'])
        return call(action, **params)

    try:
        check(force=True)
        call('issue', **generation)
        if forget:
            check(force=True)
            executor.forget_tuning(original)
            receipt = {'configuration': executor.tuning(original)}
        else:
            binding = original
            if binding.profile_data.get('bootrom_identity'):
                staged = executor.nor_workspace(binding, check)
                workspace = str(executor._owned_workspace(staged['workspace']))
                call('workspace', workspace=workspace)
                execution = executor.execution_binding(binding, staged['execution_profile'], workspace, check)
                if execution.profile_data.get('ram_loader_protocol') != 'spacemit-ram-v1':
                    raise TaskError('USB calibration requires the managed K3 loader', 409)
                check(force=True)
                event({'event': 'phase', 'phase': 'preparing-loader'})
                prepared = executor.prepare(execution, event, checkpoint, task_id=context.id, attempt_id=context.id)
                binding = adopt_prepared_loader(discovery, executor, execution, prepared, generation,
                    checkpoint, check, loader_call, task_id=context.id, protocol='spacemit-ram-v1')
                observation = {}
            else:
                row = discovery.get(binding.target_id, binding.target_generation)
                observation = _observation(_evidence(discovery, row, binding.device, check))

            def validate(result):
                _validate_result(result, original.serial, storage, measure_write)

            check(force=True)
            call('measure', **generation, observation=observation)
            request = {'version': 1, 'device': binding.device, 'chip_family': 'k3',
                       'system_storage': storage, 'measure_write': measure_write}
            result = executor.calibrate(binding, request, event, check, validate=validate,
                                        configuration_binding=original)
            receipt = {'ok': True, 'configuration': result['configuration']}
        encode_document(receipt, 16 * 1024)
        call('finish', cleanup=True, result=receipt, **generation)
    except RegistryUnavailable:
        raise
    except Exception as error:
        cleanup = getattr(error, 'cleanup_confirmed', True) is True
        if not cleanup and workspace is None and getattr(error, 'workspace', None):
            try:
                workspace = str(executor._owned_workspace(error.workspace))
                call('workspace', workspace=workspace)
            except (OSError, TaskError):
                pass
        detail = _diagnostic(str(error)) or 'USB calibration failed'
        call('finish', cleanup=cleanup, error=detail, cancelled=isinstance(error, TaskCancelled) or detail == 'task cancelled')
        # The registry retains the workspace too if a disk write is uncertain.
        cleanup = not owner.query(task_id=context.id, actor='web')['task']['flash']['recovery_required']
    if cleanup:
        _cleanup_workspace(executor, workspace)


def start(actions, payload, actor, action, storage, measure_write, client, digest):
    from .flash_tasks import _discovery

    if actor != 'web':
        raise TaskError('USB calibration requires the web owner', 403)
    manager = actions.manager
    runtime = manager.tasks
    discovery = _discovery(manager)
    owner = discovery.registry_owner
    forget = action == 'forget'
    task_id = secrets.token_hex(12)
    request_id = f'forget-{task_id}' if forget else payload.get('request_id')
    validate_request(request_id, digest)

    def replay():
        return owner.flash_prepare('calibrate-match', actor=actor, request_id=request_id, input_digest=digest)['task_id']

    original = replay()
    if original is not None:
        return response(202, {'ok': True, 'task': runtime.store.get(original)})
    device = actions._device(None, payload, actor)
    binding, executor = actions._target(device, actor, payload)
    if not supported(binding, device.row['document'], executor):
        raise TaskError('flash calibration requires a detected K3 USB target and updated executor', 409)
    proof = ownership_for(manager).proof()

    def call(phase, **parameters):
        return owner.flash_prepare('calibrate-' + phase, actor=actor, task_id=task_id, **parameters)

    def accept(capacity):
        check_local_attachment(manager, binding.serial, actor, client)
        return call('accept', worker_capacity=capacity, target_id=binding.target_id, generation=binding.target_generation,
                    serial=binding.serial, selector=_encoded(binding.device), proof=proof, client_id=client,
                    request_id=request_id, input_digest=digest, binding_revision=binding.binding_revision,
                    details={'system_storage': storage, 'measure_write': measure_write, 'forget': forget})

    def run(context):
        _run(discovery, binding, call, proof, storage, measure_write, forget, context)

    def worker_not_started():
        call('finish', cleanup=True, error='USB calibration worker could not start')

    try:
        if forget:
            runtime.run_native_flash_probe(task_id, actor, accept, run, worker_not_started)
            task = runtime.store.get(task_id)
            if task['state'] != 'completed':
                raise TaskError(task['error'] or 'USB calibration settings could not be cleared', 409)
            return response(200, {'ok': True, 'configuration': task['flash']['configuration']})
        task = runtime.start_native_flash_prepare(task_id, actor, accept, run, worker_not_started, replay)
    except RegistryOutcomeUnknown as error:
        return response(503, {'ok': False, 'error': str(error), 'task_id': error.task_id or task_id,
                              'request_id': request_id})
    return response(202, {'ok': True, 'task': task})
