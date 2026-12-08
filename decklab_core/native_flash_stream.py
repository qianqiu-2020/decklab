"""Guard the existing URL flash executor with a durable native reservation."""
import secrets
import time

from .board_maintenance import check_local_attachment
from .flash_discovery import _diagnostic, _encoded
from .flash_runner import FlashRunnerError, public_plan
from .flash_store import encode_document, validate_request
from .native_flash_execution import NativeFlashJournal
from .native_flash_prepare import _cleanup_workspace
from .native_flash_preview import Preview, bootrom_preview_supported, ready_loader
from .results import response
from .tasks import RegistryOutcomeUnknown, RegistryUnavailable, TaskCancelled, TaskError


_RESULT_FIELDS = frozenset('''ok write_result verify_result boot_result ec_result system_disk system_os archive_sha256
    archive_md5 archive_bytes written_bytes verified_bytes confirmed_bytes readback_bytes image_bytes bytes_written
    verification_scope layout_source media media_written flash_configuration loader_version partitions payload_bytes transferred_bytes
    compressed_bytes zero_bytes device_commands device_timing digest_checked elapsed_seconds digest_kind
    nor_device nor_partitions nor_bytes'''.split())


def bootrom_stream_supported(binding, document, executor):
    from .flash_loaders import installed_for

    return (bootrom_preview_supported(binding, document) and binding.profile_data.get('chip_family') == 'k3'
            and getattr(executor, 'supports_nor_snapshot', False) and installed_for('k3'))


class NativeStreamPreparation(Preview):
    def run(self, context):
        generation = dict(generation=self.binding.target_generation, proof=self.proof)
        workspace = None
        next_check = 0.0

        def checkpoint():
            context.check()
            self.owner.flash_probe_checkpoint()

        def check(*, force=False):
            nonlocal next_check
            checkpoint()
            now = time.monotonic()
            if force or now >= next_check:
                self.call('check', **generation)
                next_check = now + 0.5

        def event(value):
            value = public_plan(value)
            encode_document(value, 8192)
            self.call('event', event=value)
            if value.get('event') in ('phase', 'progress') and value.get('phase') == 'preparing-loader':
                self.call('details', details={'preview_progress': dict(
                    active=True, phase='preparing-loader', done=value.get('done', 0), total=value.get('total', 0))})

        try:
            check()
            self.call('issue', **generation)
            # The managed K3 NOR profile supplies the fixed RAM loader sequence
            # without fetching the selected image or calling its write helper.
            prepared = self.executor.nor_workspace(self.binding, check)
            workspace = str(self.executor._owned_workspace(prepared['workspace']))
            self.call('details', details={'workspace': workspace})
            record = dict(prepared, requires_prepare=True, executor_plan={'ready': False})
            self.prepare_loader(record, generation, checkpoint, check, event)
        except RegistryUnavailable:
            raise
        except Exception as error:
            stopped = getattr(error, 'cleanup_confirmed', True) is True
            if not stopped and workspace is None:
                try:
                    workspace = str(self.executor._owned_workspace(getattr(error, 'workspace', None)))
                except (OSError, TaskError):
                    pass
            detail = _diagnostic(str(error)) or 'URL flash loader preparation failed'
            retained = {'workspace': workspace} if not stopped and workspace else {}
            self.call('finish', cleanup=stopped, error=detail, cancelled=isinstance(error, TaskCancelled),
                      **generation, **retained)
            if stopped:
                _cleanup_workspace(self.executor, workspace)
            return
        self.call('finish', cleanup=True, **generation)
        _cleanup_workspace(self.executor, workspace)


def match_preparation(owner, actor, request_id, input_digest):
    validate_request(request_id, input_digest)
    return owner.flash_preview('match', actor=actor, request_id=request_id, input_digest=input_digest)['task_id']


def prepare(actions, binding, executor, actor, client, request_id, input_digest, details):
    preparation = NativeStreamPreparation(actions, binding, executor, actor, None, True)
    task_id = preparation.task_id

    def accept(capacity):
        check_local_attachment(actions.manager, binding.serial, actor, client)
        return preparation.call('accept', worker_capacity=capacity, request_id=request_id, input_digest=input_digest, client_id=client,
                                serial=binding.serial, target_id=binding.target_id, generation=binding.target_generation,
                                proof=preparation.proof, selector=_encoded(binding.device),
                                maintainer=actions.maintainer,
                                binding_revision=binding.binding_revision, stream_options=details)

    def worker_not_started():
        preparation.call('finish', cleanup=True, error='USB loader preparation worker could not start')

    try:
        task = actions.manager.tasks.start_native_flash_prepare(task_id, actor, accept, preparation.run,
            worker_not_started, lambda: match_preparation(preparation.owner, actor, request_id, input_digest))
    except RegistryOutcomeUnknown as error:
        return response(503, {'ok': False, 'error': str(error), 'task_id': error.task_id or task_id,
                              'request_id': request_id})
    return response(202, {'ok': True, 'task': task})


class NativeFlashStream(NativeFlashJournal):
    operation = 'stream'

    def start(self, manager, binding, client, request_id, input_digest, details, run, *, maintainer):
        if not ready_loader(binding):
            raise TaskError('URL flash requires a verified local USB loader', 409)
        task_id = secrets.token_hex(12)
        encode_document(details)

        def accept(capacity):
            check_local_attachment(manager, binding.serial, self.actor, client)
            return self._call('accept', task_id, worker_capacity=capacity, client_id=client, serial=binding.serial,
                              target_id=binding.target_id, generation=binding.target_generation, proof=self.proof,
                              selector=_encoded(binding.device), binding_revision=binding.binding_revision,
                              request_id=request_id, input_digest=input_digest, details=details, maintainer=maintainer)

        def worker_not_started():
            self._call('finish', task_id, cleanup=True, error='URL flash worker could not start')

        try:
            task = manager.tasks.start_native_flash_prepare(task_id, self.actor, accept, run, worker_not_started,
                lambda: match(self.owner, self.actor, request_id, input_digest))
        except RegistryOutcomeUnknown as error:
            return response(503, {'ok': False, 'error': str(error), 'task_id': error.task_id or task_id,
                                  'request_id': request_id})
        return response(202, {'ok': True, 'task': task})

    def fail(self, task_id, error, writing, offer):
        stopped = getattr(error, 'cleanup_confirmed', True) is True
        detail = _diagnostic(str(error)) or 'URL flash executor failed'
        result, code = {}, ''
        if isinstance(error, FlashRunnerError):
            code = error.code
            result = {key: value for key, value in error.outcome.items()
                      if key in _RESULT_FIELDS and key not in ('ok', 'write_result')}
            if stopped and not writing:
                if offer is not None:
                    result['builtin_layout'] = offer
                elif error.outcome.get('write_result') == 'not-started':
                    result['write_result'] = 'not-started'
        params = dict(cleanup=stopped, error=detail, cancelled=isinstance(error, TaskCancelled) or detail == 'task cancelled')
        if result:
            params.update(result=result, failure_code=code)
        try:
            self._call('finish', task_id, **params)
        except TaskError as rejected:
            if not result or rejected.status not in (400, 409, 413):
                raise
            # The ledger did not accept the no-write evidence. Preserve a
            # conservative result without permitting a built-in retry.
            self._call('finish', task_id, cleanup=stopped, error=detail, cancelled=params['cancelled'])

    def complete(self, task_id, result):
        try:
            if not isinstance(result, dict) or result.get('ok') is not True or result.get('write_result') != 'completed':
                raise TaskError('URL flash executor did not confirm all writes', 502)
            result = public_plan({key: value for key, value in result.items() if key in _RESULT_FIELDS})
            try:
                encode_document(result, 48 << 10)
            except TaskError:
                # Keep the write and digest receipts even when a helper lists
                # more per-member diagnostics than the task can retain.
                result.pop('digest_checked', None)
                result.pop('device_timing', None)
                encode_document(result, 48 << 10)
            self._call('finish', task_id, cleanup=True, result=result)
        except RegistryUnavailable:
            raise
        except TaskError as error:
            if error.status not in (400, 409, 413, 502):
                raise
            self.fail(task_id, error, True, None)


def match(owner, actor, request_id, input_digest):
    return owner.flash_prepare('stream-match', actor=actor, request_id=request_id,
                               input_digest=input_digest)['task_id']
