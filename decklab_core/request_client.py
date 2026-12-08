"""Browser tab metadata for terminal and task ownership."""
from contextlib import contextmanager
from contextvars import ContextVar
import re


CLIENT_ID_HEADER = 'X-DeckLab-Client-Id'
_current_tab = ContextVar('decklab_request_tab', default=None)


def valid_client_id(client_id):
    return isinstance(client_id, str) and re.fullmatch(r'[A-Za-z0-9_-]{0,80}', client_id) is not None


def read_client_id(headers):
    client_id = headers.get(CLIENT_ID_HEADER)
    if client_id is None:
        return None
    if (not client_id or not valid_client_id(client_id)
            or hasattr(headers, 'get_all') and len(headers.get_all(CLIENT_ID_HEADER)) != 1):
        raise ValueError('invalid ' + CLIENT_ID_HEADER)
    return client_id


@contextmanager
def client_scope(tab):
    token = _current_tab.set(tab)
    try:
        yield
    finally:
        _current_tab.reset(token)


def request_client_id(payload):
    # Older Web assets and API clients still provide an explicit body field.
    return _current_tab.get() or payload.get('client_id', '')


def request_with_legacy_client_field(payload):
    """Preserve existing request fingerprints for operations that hashed the whole body."""
    tab = _current_tab.get()
    return dict(payload, client_id=tab) if tab is not None else payload
