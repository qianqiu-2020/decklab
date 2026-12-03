"""Produce an ordinary write preview under a native, read-only USB reservation."""
from contextlib import contextmanager
import hashlib
import re
import secrets
import time

from .board_maintenance import check_local_attachment
from .board_ownership import ownership_for
from .flash_discovery import _diagnostic, _encoded
from .flash_progress import PreviewProgress
from .flash_runner import public_plan
from .flash_store import AUDIT_EVENTS, encode_document, validate_request
from .results import response
from .tasks import RegistryOutcomeUnknown, RegistryUnavailable, TaskCancelled, TaskError


def ready_loader(binding):
    return (bool(binding.serial and binding.argv and binding.device and 'usb_address' in binding.device)
            and not binding.profile_data.get('bootrom_identity'))


class Preview:
    def __init__(self, actions, binding, executor, actor, intent):
        self.actions, self.binding, self.executor, self.intent = actions, binding, executor, intent
        self.manager, self.actor = actions.manager, actor
        self.owner = self.manager.tasks.registry_owner
        self.task_id = secrets.token_hex(12)
        self.proof = ownership_for(self.manager).proof()

    def call(self, action, **parameters):
        return self.owner.flash_preview(action, actor=self.actor, task_id=self.task_id, **parameters)

    def update_details(self, task_id, values):
        encode_document(values)
        self.call('details', details=values)

    def run(self, context):
        from .flash_tasks import _source_ids

        generation = dict(generation=self.binding.target_generation, proof=self.proof)
        claimed, timing, receipt = [], None, None
        next_check, issued = 0.0, False
        stopped, cancelled, error = True, False, ''

        def check(*, force=False):
            nonlocal next_check
            context.check()
            self.owner.flash_probe_checkpoint()
            now = time.monotonic()
            if force or now >= next_check:
                self.call('check', **generation)
                next_check = now + 0.5

        @contextmanager
        def inspect():
            nonlocal issued
            check(force=True)
            if not issued:
                self.call('issue', **generation)
                issued = True
            yield

        def event(value):
            value = public_plan(value)
            encode_document(value, 8192)
            self.call('event', event=value)
            if value.get('event') not in AUDIT_EVENTS:
                timing.event(value)

        def seal(document):
            encoded = encode_document(document, 1024 * 1024)
            return dict(document, plan_id=secrets.token_hex(12), digest=hashlib.sha256(encoded.encode()).hexdigest())

        try:
            check(force=True)
            artifacts = {}
            for artifact_id in sorted(_source_ids(self.intent)):
                artifacts[artifact_id] = self.manager.artifacts.claim(artifact_id, self.task_id, self.actor)
                claimed.append(artifact_id)
            source = artifacts[self.intent['artifact_id']]
            workspace = str(self.executor.image_workspace(source))
            other_workspaces = sorted({str(self.executor.image_workspace(artifact)) for artifact in artifacts.values()}
                                      - {workspace})
            self.update_details(self.task_id, {'workspace': workspace, 'source_workspaces': other_workspaces,
                                               'preview_intent': self.intent,
                                               'preview_source': {key: source[key] for key in ('id', 'name', 'size', 'sha256')}})
            recent = self.owner.query(actor=self.actor, flash_history=True, limit=20)['tasks']
            timing = PreviewProgress(self, self.task_id, source, self.binding.endpoint,
                                     source['name'].lower().endswith(('.gz', '.tgz', '.zip')),
                                     records=[row.get('flash', {}) for row in recent if row['state'] == 'completed'])
            record = self.actions._make_plan(self.binding, self.executor, self.intent, self.actor,
                self.binding.serial, check, inspection_scope=inspect, on_event=event, put_plan=seal,
                artifact_task_id=self.task_id)
            if (not issued or record['requires_prepare'] or record['executor_plan'].get('ready') is False
                    or not record['executor_plan'].get('writes')):
                raise TaskError('the selected loader did not provide a ready write preview', 409)
            check(force=True)
            document = {key: value for key, value in record.items() if key not in ('plan_id', 'digest')}
            receipt = dict(plan_id=record['plan_id'], plan_document=encode_document(document, 1024 * 1024),
                           result={'ok': True, 'plan': self.actions._preview(record), 'requires_prepare': False,
                                   'inspection': public_plan(record.get('inspection') or {}),
                                   'pending_checks': record['pending_checks']},
                           workspace=record.get('workspace') or '', source_workspaces=record.get('source_workspaces') or [])
        except RegistryUnavailable:
            raise
        except Exception as failure:
            stopped = getattr(failure, 'cleanup_confirmed', True) is True
            error = _diagnostic(str(failure)) or 'write preview failed'
            cancelled = isinstance(failure, TaskCancelled) or error == 'task cancelled'
            if not stopped:
                self.actions._retain_sources(failure, self.task_id, self.actor, self.binding.serial, claimed)

        if timing is not None:
            timing.finish(receipt is not None)
        if receipt is not None:
            try:
                self.call('finish', cleanup=True, **generation, **receipt)
            except TaskError as failure:
                if failure.status not in (400, 409, 413):
                    raise
                self.call('finish', cleanup=True, cancelled=str(failure) == 'task cancelled', error=str(failure))
        else:
            self.call('finish', cleanup=stopped, cancelled=cancelled, error=error)


def start(actions, payload, actor):
    from .flash_tasks import _digest

    if actor != 'web' or not payload.get('target_id'):
        raise TaskError('a ready local USB loader is required for this preview', 409)
    owner = actions.manager.tasks.registry_owner
    request_id = payload.get('request_id')
    requested = {key: value for key, value in payload.items() if key not in ('request_id', 'client_id', 'key', 'actor')}
    digest = _digest({'kind': 'flash-preview', 'input': requested})
    validate_request(request_id, digest)

    def replay():
        return owner.flash_preview('match', actor=actor, request_id=request_id, input_digest=digest)['task_id']

    original = replay()
    if original is not None:
        return response(202, {'ok': True, 'task': owner.query(task_id=original, actor=actor)['task']})

    device = actions._device(None, payload, actor)
    binding, executor = actions._target(device, actor, payload)
    if (not ready_loader(binding) or device.row['document'].get('mode') == 'bootrom'
            or type(payload.get('binding_revision')) is not int or payload['binding_revision'] != binding.binding_revision):
        raise TaskError('the verified USB loader or binding changed; refresh capabilities', 409)
    client = payload.get('client_id', '')
    if not isinstance(client, str) or client and not re.fullmatch(r'[A-Za-z0-9_-]{1,80}', client):
        raise TaskError('invalid flash client')
    intent = actions._intent(payload)
    if intent['mode'] == 'partitions' and not intent['selections']:
        raise TaskError('select at least one target partition', 409)
    preview = Preview(actions, binding, executor, actor, intent)

    def accept():
        check_local_attachment(actions.manager, binding.serial, actor, client)
        return preview.call('accept', request_id=request_id, input_digest=digest, client_id=client,
                            serial=binding.serial, target_id=binding.target_id, generation=binding.target_generation,
                            proof=preview.proof, selector=_encoded(binding.device), binding_revision=binding.binding_revision)

    def worker_not_started():
        preview.call('finish', cleanup=True, error='USB preview worker could not start')

    try:
        task = actions.manager.tasks.start_native_flash_prepare(preview.task_id, actor, accept, preview.run,
                                                                worker_not_started, replay)
    except RegistryOutcomeUnknown as error:
        return response(503, {'ok': False, 'error': str(error), 'task_id': error.task_id or preview.task_id,
                              'request_id': request_id})
    return response(202, {'ok': True, 'task': task})
