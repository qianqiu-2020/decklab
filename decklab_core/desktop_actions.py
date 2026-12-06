"""Shared desktop input fields and collector task handling."""

import time

CLIPBOARD_LIMIT = 32768

PUBLIC_INPUT_FIELDS = {
    'click': frozenset(('x', 'y', 'button')),
    'scroll': frozenset(('x', 'y', 'steps')),
    'drag': frozenset(('x', 'y', 'end_x', 'end_y', 'button')),
    'key': frozenset(('keys',)),
    'text': frozenset(('text',)),
}


def clipboard_text(text, encoding='utf-8'):
    if not isinstance(text, str) or len(text.encode('utf-8')) > CLIPBOARD_LIMIT:
        raise ValueError('desktop clipboard text exceeds limit')
    if encoding == 'latin-1':
        text.encode('latin-1')
    return text


def clipboard_result(result):
    if not isinstance(result, dict) or result.get('ok') is not True or type(result.get('available')) is not bool:
        raise ValueError('invalid desktop clipboard response')
    output = {'available': result['available']}
    if output['available']:
        output['text'] = clipboard_text(result.get('text'))
    if result.get('encoding') in ('latin-1', 'utf-8', 'unicode'):
        output['encoding'] = result['encoding']
    return output


class DesktopInputUnconfirmed(Exception):
    """The collector may have accepted input under the original request ID."""


def _input_task(result, request_id, task_id=None, *, recovered=False):
    task = result.get('task') if isinstance(result, dict) else None
    if (not isinstance(task, dict) or not isinstance(task.get('id'), str) or not task['id']
            or task.get('state') not in ('queued', 'running', 'completed', 'failed', 'cancelled', 'interrupted')
            or task.get('request_id', None if recovered else request_id) != request_id
            or task.get('kind', None if recovered else 'desktop-input') != 'desktop-input'
            or task_id is not None and task['id'] != task_id):
        raise ValueError('Mismatched desktop input task')
    return task


def submit_desktop_input(submit, read_task, payload, *, timeout, poll_interval, transport_errors):
    """Submit once and follow the original task, including after a lost response."""
    request_id = payload['request_id']
    errors = (*transport_errors, ValueError)
    try:
        task = _input_task(submit(payload), request_id)
    except errors as error:
        status = getattr(error, 'status', None)
        if status is not None and status < 500 and status != 408:
            raise
        try:
            task = _input_task(read_task({'request_id': request_id}), request_id, recovered=True)
        except errors as lookup_error:
            raise DesktopInputUnconfirmed(request_id) from lookup_error

    deadline = time.monotonic() + timeout
    while task['state'] in ('queued', 'running') and time.monotonic() < deadline:
        task_id = task['id']
        time.sleep(poll_interval)
        try:
            task = _input_task(read_task({'id': task_id}), request_id, task_id)
        except errors:
            try:
                return _input_task(read_task({'request_id': request_id}), request_id, task_id, recovered=True)
            except errors:
                return task
    return task
