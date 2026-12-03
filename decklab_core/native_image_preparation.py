"""Host-only image preparation tasks backed by the exclusive station registry."""
from .native_desktop_tasks import NativeDesktopTaskStore
from .tasks import RegistryUnavailable, TASK_ID, TaskCancelled, TaskError


def image_preparation(owner, action, actor, **params):
    owner._require_board_runtime()
    admission = action in ('accept', 'accept-import', 'accept-workspace')
    mutates = admission or action in ('state', 'recover')
    reply = owner._call('image-prepare', dict(params, action=action, actor=actor), mutates=mutates).get('image_prepare')
    if not isinstance(reply, dict) or type(reply.get('changed')) is not bool or type(reply.get('replayed')) is not bool:
        raise RegistryUnavailable()
    task_id = reply.get('task_id')
    if (admission or task_id is not None) and (not isinstance(task_id, str) or not TASK_ID.fullmatch(task_id)):
        raise RegistryUnavailable()
    return reply


class NativeImagePreparationStore(NativeDesktopTaskStore):
    def accept(self, actor, client_id, targets, request_id, input_digest, active, limit, closing):
        if (not isinstance(targets, list) or len(targets) != 1 or not isinstance(targets[0], dict)
                or set(targets[0]) != {'serial', 'connection_id'}):
            raise TaskError('image preparation requires one artifact target')
        target = targets[0]
        connection = target['connection_id']
        if connection == 'image-import':
            action, artifact_id = 'accept-import', ''
        elif isinstance(connection, str) and connection.startswith(('image-prepare:', 'image-workspace:')):
            target_kind, artifact_id = connection.split(':', 1)
            action = 'accept-workspace' if target_kind == 'image-workspace' else 'accept'
        else:
            raise TaskError('image preparation requires a controller import or artifact target')
        self.actor = actor
        reply = image_preparation(self.owner, action, actor, client_id=client_id,
            serial=target['serial'], artifact_id=artifact_id, request_id=request_id,
            input_digest=input_digest, active=active, limit=limit, closing=closing)
        return reply['task_id'], reply['replayed']

    def update(self, task_id, *, result=None, progress=None):
        return self._state(task_id, 'update', result=result, progress=progress)

    def begin_image(self, task_id, workspace):
        try:
            self._require_state(task_id, 'begin', workspace=workspace)
        except TaskError as error:
            if error.status == 409 and str(error) == 'task cancelled':
                raise TaskCancelled('task cancelled') from error
            raise

    def bind_import_output(self, task_id, artifact_id):
        try:
            self._require_state(task_id, 'bind-import-output', artifact_id=artifact_id)
        except TaskError as error:
            if error.status == 409 and str(error) == 'task cancelled':
                raise TaskCancelled('task cancelled') from error
            raise

    def bind_workspace_output(self, task_id, artifact_id):
        self._require_state(task_id, 'bind-workspace-output', artifact_id=artifact_id)

    def discard_workspace_output(self, task_id, artifact_id):
        self._require_state(task_id, 'discard-workspace-output', artifact_id=artifact_id)

    def advance(self, task_id, event, *, result=None, error='', cancelled=False, entered=False):
        return self._state(task_id, event, result=result, error=error, cancelled=cancelled, entered=entered,
                           stopped=event == 'fail')

    def retain_image(self, task_id):
        self._require_state(task_id, 'retain')

    def release_image(self, task_id):
        self._require_state(task_id, 'release')

    def _require_state(self, task_id, event, **details):
        if not self._state(task_id, event, **details):
            raise TaskError('image preparation task or artifact changed', 409)

    def _state(self, task_id, event, **document):
        return image_preparation(self.owner, 'state', self.actor, task_id=task_id, event=event,
                                 **{key: value for key, value in document.items() if value is not None})['changed']
