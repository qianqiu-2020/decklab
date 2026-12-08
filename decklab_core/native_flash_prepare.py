"""Read a selected board's storage under one native task reservation."""
from dataclasses import replace
import logging
import re
import secrets
import time

from .request_client import request_client_id
from .board_maintenance import check_local_attachment
from .board_ownership import ownership_for
from .flash_discovery import _diagnostic, _encoded, _selector, _strong_serial
from .flash_loaders import K1_NOR_PROTOCOL
from .flash_runner import public_plan
from .flash_store import encode_document, validate_request
from .results import response
from .tasks import TASK_ID, RegistryOutcomeUnknown, RegistryUnavailable, TaskCancelled, TaskError


_LOG = logging.getLogger(__name__)


def _prepared_selector(executor, discovery, binding, prepared, check):
    """Confirm the executor's handoff proof against a passive enumeration."""
    if not isinstance(prepared, dict):
        raise TaskError('automatic loader preparation returned an invalid receipt', 502)
    final = _selector(prepared.get('final_device'))
    identity = prepared.get('final_identity')
    serial = binding.serial
    if not _strong_serial({'serial': serial, 'serial_source': 'eeprom',
                           'strong_serial': True, 'identity': identity}):
        raise TaskError('prepared loader did not confirm the original EEPROM board identity', 409)
    if 'usb_address' not in final:
        raise TaskError('prepared USB connection generation is unavailable', 409)
    if (final['port_path'] != binding.device['port_path']
            and final.get('usb_serial') and final['usb_serial'] != serial):
        raise TaskError('prepared loader moved to another USB address without the board serial', 409)
    observed = executor.discover(discovery.argv, probe=False, check=check)
    devices = observed.get('devices') if isinstance(observed, dict) else None
    if (not isinstance(devices, list) or len(devices) > 128
            or any(not isinstance(candidate, dict) for candidate in devices)):
        raise TaskError('flashing discovery returned an invalid device list', 502)
    selectors = [_selector(candidate.get('device')) for candidate in devices]
    matches = [selector for selector in selectors if selector['port_path'] == final['port_path']]
    if matches != [final]:
        raise TaskError('prepared USB target changed before its transition was recorded', 409)
    return final


def stage_prepared_loader(discovery, executor, original, prepared, generation, checkpoint, call,
                          *, task_id, same_port=False):
    final = _prepared_selector(executor, discovery, original, prepared, checkpoint)
    if same_port and final['port_path'] != original.device['port_path']:
        raise TaskError('prepared RAM loader moved from the original USB port', 409)
    checkpoint()
    accepted = call('handoff', **generation, selector=_encoded(final), serial=original.serial)
    final_generation = accepted.get('generation')
    if (not isinstance(final_generation, str) or not TASK_ID.fullmatch(final_generation)
            or final_generation == original.target_generation):
        raise RegistryOutcomeUnknown(task_id, 'prepared-loader-handoff')
    generation['generation'] = final_generation
    return final


def adopt_prepared_loader(discovery, executor, original, prepared, generation, checkpoint, check, call,
                          *, task_id, protocol=None):
    """Bind a prepared USB generation to the existing task, then verify the EEPROM."""
    from .native_flash_probe import _evidence

    final = stage_prepared_loader(discovery, executor, original, prepared, generation, checkpoint, call, task_id=task_id)
    final_generation = generation['generation']
    check(force=True)

    row = discovery.get(original.target_id, final_generation)
    observed = _evidence(discovery, row, final, check)
    profile = observed.get('profile') or {}
    identity = observed.get('identity') or {}
    if (observed.get('mode') != 'loader' or observed.get('supported') is not True
            or identity.get('serialno') != original.serial or identity.get('eeprom-serial') != original.serial
            or profile.get('chip_family') != original.profile_data.get('chip_family') or profile.get('bootrom_identity')):
        raise TaskError('ready loader did not verify the original EEPROM board identity and chip', 409)
    if protocol == K1_NOR_PROTOCOL:
        # Current K1 discovery returns a generic GPT profile. The approved
        # NOR loader is independently identified by its Fastboot version.
        version = identity.get('version-bootloader')
        if not isinstance(version, str) or not version.strip().endswith('-decklab-k1-nor'):
            raise TaskError('ready loader did not confirm the K1 NOR RAM loader', 409)
    elif protocol is not None and profile.get('ram_loader_protocol') != protocol:
        raise TaskError('ready loader did not expose the approved RAM boot protocol', 409)
    call('loader-observation', **generation, observation=observed)
    check(force=True)
    return discovery.binding(original.target_id, final_generation)


def _cleanup_workspace(executor, workspace):
    if workspace is not None:
        try:
            executor.cleanup_plan(workspace)
        except (TaskError, OSError):
            # The reference remains in the task details for cache maintenance.
            _LOG.warning('Could not remove the stopped USB storage inspection workspace')


def _read_inventory(discovery, binding, task_id, actor, proof, include_versions, context):
    executor, owner = discovery.executor, discovery.registry_owner
    command = {'task_id': task_id, 'actor': actor}
    workspace = None

    def checkpoint():
        context.check()
        owner.flash_probe_checkpoint()

    def event(document):
        if not isinstance(document, dict):
            raise TaskError('invalid flashing event', 502)
        owner.flash_prepare('event', **command, event=public_plan(document))

    try:
        checkpoint()
        # Record dispatch before the first invocation of a device adapter.
        owner.flash_prepare('issue', **command, proof=proof)
        prepared = executor.nor_workspace(binding, checkpoint)
        workspace = str(executor._owned_workspace(prepared['workspace']))
        owner.flash_prepare('workspace', **command, workspace=workspace)
        execution = executor.execution_binding(binding, prepared['execution_profile'], workspace, checkpoint)
        if execution.profile_data.get('bootrom_identity'):
            prepared = executor.prepare(execution, event, checkpoint, task_id=task_id, attempt_id=task_id)
            final = _prepared_selector(executor, discovery, execution, prepared, checkpoint)
            checkpoint()
            accepted = owner.flash_prepare('handoff', **command, selector=_encoded(final), serial=binding.serial)
            generation = accepted.get('generation')
            if (not isinstance(generation, str) or not TASK_ID.fullmatch(generation)
                    or generation == execution.target_generation):
                raise RegistryOutcomeUnknown(task_id, 'flash-prepare-handoff')
            execution = replace(execution, device=final, target_generation=generation)

        next_check = 0.0

        def check_inventory(*, force=False):
            nonlocal next_check
            checkpoint()
            now = time.monotonic()
            if force or now >= next_check:
                owner.flash_prepare('check', **command, generation=execution.target_generation, proof=proof)
                next_check = now + 0.5

        check_inventory(force=True)
        result = executor.storage_inventory(execution, check_inventory, event, geometry_only=not include_versions)
        check_inventory(force=True)
        if not isinstance(result, dict) or result.get('read_only') is not True or result.get('full_backup') is not False:
            raise TaskError('invalid live system storage inventory', 502)
        result = dict(result, boot_priority_editable=(result.get('boot_priority_editable') is True
                      and execution.profile_data.get('ram_loader_protocol') == 'spacemit-ram-v1'
                      and callable(getattr(executor, 'set_boot_priority', None))))
        encode_document(result, 64 * 1024)
    except RegistryUnavailable:
        # The native owner will recover the original durable receipt. Do not
        # guess which stage committed or remove files a child may still use.
        raise
    except BaseException as error:
        cleanup = getattr(error, 'cleanup_confirmed', True) is True
        detail = _diagnostic(str(error)) or 'USB storage inspection failed'
        cancelled = isinstance(error, TaskCancelled) or detail == 'task cancelled'
        retained = {}
        if not cleanup and workspace is None:
            try:
                workspace = str(executor._owned_workspace(getattr(error, 'workspace', None)))
            except (OSError, TaskError):
                pass
            if workspace is not None:
                retained['workspace'] = workspace
        owner.flash_prepare('finish', **command, cleanup=cleanup, error=detail, cancelled=cancelled, **retained)
        if cleanup:
            _cleanup_workspace(executor, workspace)
        return
    try:
        owner.flash_prepare('finish', **command, cleanup=True, inventory=result)
    except TaskError as error:
        # Bounded receipt validation rejects before commit. Only that known
        # rejection permits recording a smaller failure for the stopped worker.
        if error.status not in (400, 413):
            raise
        owner.flash_prepare('finish', **command, cleanup=True, error=str(error))
    _cleanup_workspace(executor, workspace)


def prepare_inventory(actions, payload, actor, input_digest):
    """Admit the original read-only inventory request or replay its receipt."""
    from .flash_tasks import _discovery

    manager = actions.manager
    discovery = _discovery(manager)
    owner = discovery.registry_owner
    request_id = payload.get('request_id')
    validate_request(request_id, input_digest)

    def replay():
        return owner.flash_prepare('match', actor=actor, request_id=request_id, input_digest=input_digest)['task_id']

    original = replay()
    if original is not None:
        return response(202, {'ok': True, 'task': owner.query(actor=actor, task_id=original)['task']})

    target_id, generation = payload.get('target_id'), payload.get('target_generation')
    if not isinstance(generation, str) or not generation:
        raise TaskError('USB target generation is required')
    binding = discovery.binding(target_id, generation)
    serial = binding.serial
    if not serial or payload.get('serial') is not None and payload['serial'] != serial:
        raise TaskError('USB storage inspection requires the previously verified board', 409)
    if (not binding.argv or 'usb_address' not in binding.device
            or binding.profile_data.get('id') != 'auto-spacemit-gpt-v1'
            or binding.profile_data.get('chip_family') != 'k3'
            or not getattr(discovery.executor, 'supports_storage_metadata', False)
            or not getattr(discovery.executor, 'supports_nor_snapshot', False)):
        raise TaskError('disk inventory requires a detected K3 USB target and its managed NOR loader', 409)
    if type(payload.get('binding_revision')) is not int or payload['binding_revision'] != binding.binding_revision:
        raise TaskError('flash binding changed; refresh capabilities', 409)
    client = request_client_id(payload)
    if not isinstance(client, str) or client and not re.fullmatch(r'[A-Za-z0-9_-]{1,80}', client):
        raise TaskError('invalid flash client')
    proof = ownership_for(manager).proof()
    task_id = secrets.token_hex(12)
    include_versions = payload.get('include_versions', False)

    def accept(capacity):
        check_local_attachment(manager, serial, actor, client)
        return owner.flash_prepare('accept', worker_capacity=capacity, task_id=task_id, actor=actor, client_id=client, serial=serial,
                                   target_id=target_id, generation=generation, proof=proof, request_id=request_id,
                                   input_digest=input_digest, include_versions=include_versions,
                                   maintainer=actions.maintainer)

    def run(context):
        _read_inventory(discovery, binding, task_id, actor, proof, include_versions, context)

    def worker_not_started():
        owner.flash_prepare('finish', task_id=task_id, actor=actor, cleanup=True,
                            error='USB storage inspection worker could not start')

    try:
        task = manager.tasks.start_native_flash_prepare(task_id, actor, accept, run, worker_not_started, replay)
    except RegistryOutcomeUnknown as error:
        return response(503, {'ok': False, 'error': str(error), 'task_id': error.task_id or task_id,
                              'request_id': request_id})
    return response(202, {'ok': True, 'task': task})
