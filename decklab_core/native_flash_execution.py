"""Run a reviewed ordinary flash through the collector's native task owner."""
import time

from .board_maintenance import check_local_attachment
from .board_ownership import ownership_for
from .flash_discovery import _diagnostic, _encoded
from .flash_store import encode_document
from .results import response
from .tasks import RegistryOutcomeUnknown, RegistryUnavailable, TaskCancelled, TaskError


class NativeFlashJournal:
    operation = ''

    def __init__(self, manager, actor, binding):
        self.owner = manager.tasks.registry_owner
        self.actor = actor
        self.generation = binding.target_generation
        self.proof = ownership_for(manager).proof()
        self.next_check = 0.0

    def _call(self, action, task_id, **parameters):
        return self.owner.flash_prepare(self.operation + '-' + action, actor=self.actor, task_id=task_id, **parameters)

    def check(self, task_id):
        self.owner.flash_probe_checkpoint()
        now = time.monotonic()
        if now >= self.next_check:
            self._call('check', task_id, generation=self.generation, proof=self.proof)
            self.next_check = now + 0.5

    def issue(self, task_id):
        self._call('issue', task_id, generation=self.generation, proof=self.proof)

    def append_event(self, task_id, event):
        encode_document(event, 8192)
        self._call('event', task_id, event=event)

    def progress(self, task_id, done, total, phase, **details):
        self._call('progress', task_id, progress=dict(details, done=done, total=total, phase=phase))


class NativeFlashExecution(NativeFlashJournal):
    operation = 'execute'

    def __init__(self, manager, actor, binding):
        super().__init__(manager, actor, binding)
        self.next_skip_check = 0.0
        self.skip_requested = False
        self.failure = {}
        self.cleanup = True

    def details(self, task_id):
        return self.owner.query(task_id=task_id, actor=self.actor)['task']['flash']

    def skip_verification(self, task_id):
        now = time.monotonic()
        if not self.skip_requested and now >= self.next_skip_check:
            self.skip_requested = self.details(task_id).get('verify_skip_requested') is True
            self.next_skip_check = now + 0.5
        return self.skip_requested

    def update_details(self, task_id, values):
        encode_document(values)
        self._call('details', task_id, details=values)

    def finish(self, task_id, result=None, error=None):
        if error is None:
            self._call('finish', task_id, cleanup=True, result=result)
        else:
            detail = _diagnostic(str(error)) or 'flash executor failed'
            self._call('finish', task_id, cleanup=self.cleanup, result=self.failure, error=detail,
                       cancelled=isinstance(error, TaskCancelled) or detail == 'task cancelled')


def match(owner, actor, request_id, input_digest):
    return owner.flash_prepare('execute-match', actor=actor, request_id=request_id,
                               input_digest=input_digest)['task_id']


def start(actions, payload, operation, details, client, input_digest):
    binding, actor = operation.initial_binding, operation.actor
    if (not binding.target_id or not binding.serial or not binding.argv
            or not binding.device or 'usb_address' not in binding.device):
        raise TaskError('ordinary flashing requires an already verified local USB board', 409)
    record = operation.record
    plan = record['executor_plan']
    if (record.get('operation') or record.get('selection_task_id') or record['requires_prepare']
            or plan.get('ready') is False or not plan.get('writes')
            or record['intent']['mode'] == 'partitions' and not record['intent']['selections']):
        raise TaskError('ordinary flashing requires the original ready write preview', 409)

    manager = actions.manager
    native = operation.native = NativeFlashExecution(manager, actor, binding)
    task_id = operation.attempt_id
    request_id = payload['request_id']
    details = {key: details[key] for key in ('plan', 'retain_backup', 'temporary_snapshot')}
    encode_document(details, 48 * 1024)

    def accept(capacity):
        check_local_attachment(manager, binding.serial, actor, client)
        return native._call('accept', task_id, worker_capacity=capacity, client_id=client, serial=binding.serial,
                            maintainer=actions.maintainer,
                            target_id=binding.target_id, generation=binding.target_generation, proof=native.proof,
                            request_id=request_id, input_digest=input_digest, plan_id=record['plan_id'],
                            plan_digest=record['digest'], binding_revision=record['binding_revision'],
                            selector=_encoded(binding.device), details=details)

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
        native.finish(task_id, error=TaskError('USB flash worker could not start'))

    try:
        task = manager.tasks.start_native_flash_prepare(task_id, actor, accept, run, worker_not_started,
                                                        lambda: match(native.owner, actor, request_id, input_digest))
    except RegistryOutcomeUnknown as error:
        return response(503, {'ok': False, 'error': str(error), 'task_id': error.task_id or task_id,
                              'request_id': request_id})
    return response(202, {'ok': True, 'task': task})


def recover(manager, task_id, options, *, preview=False):
    artifacts = manager.artifacts
    if artifacts is None:
        raise TaskError('flash artifact service unavailable', 503)
    owner = manager.tasks.registry_owner
    call = owner.flash_preview if preview else owner.flash_prepare
    prefix = '' if preview else 'execute-'
    authority = {key: options[key] for key in ('actor', 'maintainer', 'serial') if key in options}
    claims = call(prefix + 'claims', task_id=task_id, **authority)['claims']
    with artifacts.recovery_claim_locks(claims):
        artifacts.require_no_recovery_readers(claims)
        result = call(prefix + 'recover', **options, claims=claims)
    pins = getattr(manager, '_flash_recovery_pins', {}).pop(task_id, None)
    if pins is not None:
        pins.close()
    return result
