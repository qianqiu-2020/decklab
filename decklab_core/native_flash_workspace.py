"""Run an ordinary protected NOR workspace on the selected native USB target."""
from dataclasses import replace
import re

from .request_client import request_client_id
from .board_maintenance import check_local_attachment
from .flash_discovery import _encoded
from .flash_loaders import K1_NOR_PROTOCOL, k1_nor_installed, k3_dedicated_ram_loader_installed
from .flash_store import encode_document, validate_request
from .native_flash_execution import NativeFlashExecution, match
from .native_flash_prepare import adopt_prepared_loader
from .results import response
from .tasks import RegistryOutcomeUnknown, RegistryUnavailable, TaskError


def workspace_supported(binding, executor):
    profile = binding.profile_data
    family, bootrom = profile.get('chip_family'), profile.get('bootrom_identity')
    can_prepare = callable(getattr(executor, 'prepare', None))
    return bool(binding.target_id and binding.serial and binding.argv and 'usb_address' in binding.device
                and profile.get('id') == 'auto-spacemit-gpt-v1'
                and getattr(executor, 'supports_nor_snapshot', False)
                and (family == 'k3' and (not bootrom or can_prepare and k3_dedicated_ram_loader_installed())
                     or family == 'k1' and bootrom and can_prepare and k1_nor_installed()))


def matches_workspace_attachment(task, target, generation):
    details = task.get('flash') or {}
    origin = generation
    if details.get('native_execute') == 'native-ready-flash-v1' and details.get('bootrom_workspace') is True:
        if (details.get('prepared_loader_observed') is not True or details.get('target_id') != target
                or not generation or details.get('prepared_target_generation') != generation):
            return False
        origin = details.get('target_generation')
    return any(row['target_id'] == target and row['generation'] == origin for row in task.get('flash_targets', ()))


class NativeFlashWorkspace(NativeFlashExecution):
    def prepare_workspace(self, execution, executor, manager, context, event, check):
        from .flash_tasks import _discovery

        k1 = execution.profile_data.get('chip_family') == 'k1'
        protocol = K1_NOR_PROTOCOL if k1 else 'spacemit-ram-v1'
        if execution.profile_data.get('ram_loader_protocol') != protocol:
            raise TaskError('NOR backup requires the managed RAM loader for this chip', 409)
        original = dict(generation=self.generation, proof=self.proof)
        generation = dict(original)

        def checkpoint():
            context.check()
            self.owner.flash_probe_checkpoint()
            self._call('workspace-checkpoint', context.id, **original)

        def check_ready(*, force=False):
            context.check()
            self.owner.flash_probe_checkpoint()
            self._call('check', context.id, **generation)

        def call(action, **parameters):
            return self._call('workspace-' + action, context.id, **parameters)

        event({'event': 'phase', 'phase': 'preparing-loader'})
        check()
        call('prepare', **original)
        prepared = executor.prepare(execution, event, checkpoint, task_id=context.id, attempt_id=context.id)
        ready = adopt_prepared_loader(_discovery(manager), executor, execution, prepared, generation,
                                      checkpoint, check_ready, call, task_id=context.id, protocol=protocol)
        self.generation = ready.target_generation
        self.next_check = 0.0
        if k1:
            # The K1 executor verifies the original FSBL and FIT digests for
            # every NOR operation. A generic live discovery has neither path.
            return replace(execution, device=ready.device, target_generation=ready.target_generation)
        return ready

    def record_snapshot(self, task_id, backup, inspection):
        details = {'nor_before': backup, 'inspection': inspection}
        encode_document(details)
        self._call('workspace-snapshot', task_id, generation=self.generation, proof=self.proof, details=details)


def start(actions, payload, actor, input_digest):
    from .flash_tasks import FlashOperation, _new_workspace_record

    if actor != 'web' and not actions.maintainer:
        raise TaskError('opening the USB storage workspace requires a board maintainer grant', 403)
    manager = actions.manager
    owner = manager.tasks.registry_owner
    request_id = payload.get('request_id')
    validate_request(request_id, input_digest)

    def replay():
        return match(owner, actor, request_id, input_digest)

    original = replay()
    if original is not None:
        return response(202, {'ok': True, 'task': owner.query(actor=actor, task_id=original)['task']})

    binding, executor = actions._target(None, actor, payload)
    if not workspace_supported(binding, executor):
        raise TaskError('NOR backup requires a verified USB target with its managed NOR loader', 409)
    if type(payload.get('binding_revision')) is not int or payload['binding_revision'] != binding.binding_revision:
        raise TaskError('flash binding changed; refresh capabilities', 409)
    read_system = payload.get('read_system', False)
    if read_system and (binding.profile_data.get('chip_family') == 'k1'
                        or not getattr(executor, 'supports_storage_metadata', False)):
        raise TaskError('system storage metadata requires an updated executor', 409)
    client = request_client_id(payload)
    if not isinstance(client, str) or client and not re.fullmatch(r'[A-Za-z0-9_-]{1,80}', client):
        raise TaskError('invalid flash client')
    record = _new_workspace_record(binding, actor, read_system=read_system)
    operation = FlashOperation(actions, binding, executor, record, actor)
    native = operation.native = NativeFlashWorkspace(manager, actor, binding)
    task_id = operation.attempt_id

    def accept(capacity):
        check_local_attachment(manager, binding.serial, actor, client)
        return native._call('accept-workspace', task_id, client_id=client, serial=binding.serial,
                            maintainer=actions.maintainer,
                            worker_capacity=capacity, target_id=binding.target_id,
                            generation=binding.target_generation, proof=native.proof,
                            request_id=request_id, input_digest=input_digest, binding_revision=binding.binding_revision,
                            selector=_encoded(binding.device), details={
                                'read_system': read_system, 'temporary_snapshot': payload.get('temporary_snapshot', False),
                            })

    def run(context):
        try:
            result = operation.run(context)
        except RegistryUnavailable:
            raise
        except Exception as error:
            native.finish(task_id, error=error)
        else:
            native.finish(task_id, result=result)

    def worker_not_started():
        native.finish(task_id, error=TaskError('USB storage workspace worker could not start'))

    try:
        task = manager.tasks.start_native_flash_prepare(task_id, actor, accept, run, worker_not_started, replay)
    except RegistryOutcomeUnknown as error:
        return response(503, {'ok': False, 'error': str(error), 'task_id': error.task_id or task_id,
                              'request_id': request_id})
    return response(202, {'ok': True, 'task': task})
