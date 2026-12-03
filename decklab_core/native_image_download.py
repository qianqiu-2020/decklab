"""Adapter for the existing host download worker's durable image receipts."""
from .native_desktop_tasks import NativeDesktopTaskStore
from .tasks import TaskError


class NativeImageDownloadStore(NativeDesktopTaskStore):
    def accept(self, actor, client_id, targets, request_id, input_digest, active, limit, closing):
        if (len(targets) != 1 or targets[0].get('connection_id') != 'image-downloads'
                or set(targets[0]) != {'serial', 'connection_id'}):
            raise TaskError('invalid image download target')
        result = self.owner.image_download('accept', actor=actor, client_id=client_id,
            serial=targets[0]['serial'], request_id=request_id, input_digest=input_digest,
            active=active, limit=limit, closing=closing)
        return result['task_id'], bool(result.get('replayed'))

    def update(self, task_id, *, result=None, outcome=None, progress=None):
        return self._state(task_id, 'update', result=result, outcome=outcome, progress=progress)

    def _state(self, task_id, event, **fields):
        error = fields.get('error')
        if isinstance(error, str) and len(error.encode('utf-8', 'replace')) > 2048:
            fields['error'] = 'image download failed'
        return self.owner.image_download('transition', task_id=task_id, event=event,
            **{key: value for key, value in fields.items() if value is not None})['changed']
