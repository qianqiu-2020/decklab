"""Guard the existing URL flash executor with a durable native reservation."""
import secrets

from .board_maintenance import check_local_attachment
from .flash_discovery import _diagnostic, _encoded
from .flash_runner import FlashRunnerError, public_plan
from .flash_store import encode_document
from .native_flash_execution import NativeFlashJournal
from .native_flash_preview import ready_loader
from .results import response
from .tasks import RegistryOutcomeUnknown, RegistryUnavailable, TaskCancelled, TaskError


_RESULT_FIELDS = frozenset('''ok write_result verify_result boot_result ec_result system_disk system_os archive_sha256
    archive_md5 archive_bytes written_bytes verified_bytes confirmed_bytes readback_bytes image_bytes bytes_written
    verification_scope layout_source media flash_configuration loader_version partitions payload_bytes transferred_bytes
    compressed_bytes zero_bytes device_commands device_timing digest_checked elapsed_seconds digest_kind
    nor_device nor_partitions nor_bytes'''.split())


class NativeFlashStream(NativeFlashJournal):
    operation = 'stream'

    def start(self, manager, binding, client, request_id, input_digest, details, run):
        if not ready_loader(binding) or self.actor != 'web':
            raise TaskError('URL flash requires a verified local USB loader', 409)
        task_id = secrets.token_hex(12)
        encode_document(details)

        def accept():
            check_local_attachment(manager, binding.serial, self.actor, client)
            return self._call('accept', task_id, client_id=client, serial=binding.serial,
                              target_id=binding.target_id, generation=binding.target_generation, proof=self.proof,
                              selector=_encoded(binding.device), binding_revision=binding.binding_revision,
                              request_id=request_id, input_digest=input_digest, details=details)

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
