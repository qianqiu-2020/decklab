"""Typed task-store adapter for the native desktop-input runtime."""
import hashlib
import hmac

from .tasks import TaskCancelled, TaskError, TaskStore, _encode_request_document, _read_private_request_key


class NativeDesktopTaskStore:
    visible_serial = staticmethod(TaskStore.visible_serial)

    def __init__(self, owner):
        self.owner = owner

    def request_digest(self, document):
        encoded = _encode_request_document(document)
        # The existing collector key file remains the HMAC authority. The
        # desktop slice can read it but cannot initialize a missing old key.
        key = _read_private_request_key(self.owner.request_key_path)
        return hmac.new(key, encoded, hashlib.sha256).hexdigest()

    def accept(self, actor, client_id, targets, request_id, input_digest, active, limit, closing):
        if (not isinstance(targets, list) or len(targets) != 1 or not isinstance(targets[0], dict)
                or set(targets[0]) != {'serial', 'connection_id'}):
            raise TaskError('desktop tasks require one connection target')
        return self.owner.accept_desktop(actor=actor, client_id=client_id, request_id=request_id,
                                         input_digest=input_digest, active=active, limit=limit, closing=closing,
                                         serial=targets[0]['serial'], connection_id=targets[0]['connection_id'])

    def get(self, task_id):
        return self.owner.query(actor='web', task_id=task_id)['task']

    def claim(self, task_id, tracks=False):
        return self.owner.transition('claim', task_id, '', tracks_outcome=tracks)

    def request_cancel(self, task_id, actor='web'):
        return self.owner.transition('cancel', task_id, actor)

    def issue(self, task_id, result=None):
        try:
            if not self._state(task_id, 'issue', result=result):
                raise TaskError('task changed before dispatch', 409)
        except TaskError as error:
            if error.status == 409 and str(error) == 'task cancelled':
                raise TaskCancelled('task cancelled') from error
            raise

    def update(self, task_id, *, result=None, outcome=None):
        return self._state(task_id, 'update', result=result, outcome=outcome)

    def advance(self, task_id, event, *, result=None, error='', cancelled=False, entered=False):
        return self._state(task_id, event, result=result, error=error, cancelled=cancelled, entered=entered)

    def _state(self, task_id, event, **document):
        return self.owner.desktop_state(task_id, event, **{key: value for key, value in document.items()
                                                            if value is not None})
