"""TaskManager adapter for file transfers using the station registry owner."""
from .native_desktop_tasks import NativeDesktopTaskStore


class NativeTransferTaskStore(NativeDesktopTaskStore):
    @property
    def finalizes_transfer_outcome(self):
        return self.owner.ready.get('atomic_transfer_results') is True

    def accept(self, kind, actor, client_id, targets, request_id, input_digest, active, limit, closing):
        return self.owner.accept_transfer(kind=kind, actor=actor, client_id=client_id, targets=targets,
                                          request_id=request_id, input_digest=input_digest,
                                          active=active, limit=limit, closing=closing)

    def find_request(self, actor, request_id, input_digest):
        return self.owner.match_transfer_request(actor, request_id, input_digest)

    def update(self, task_id, *, progress=None, outcome=None):
        return self._state(task_id, 'update', progress=progress, outcome=outcome)

    def _state(self, task_id, event, **document):
        error = document.get('error')
        if isinstance(error, str) and len(error.encode('utf-8', 'replace')) > 2048:
            document['error'] = 'file transfer failed'
        return self.owner.transfer_state(task_id, event, **{key: value for key, value in document.items()
                                                           if value is not None})
