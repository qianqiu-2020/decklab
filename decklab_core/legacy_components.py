"""Compatibility data shipped with the installation for pre-capability inputs."""
import json
from pathlib import Path
import re


FILENAME = 'legacy-components.json'
LOGIN_ACTIONS = ('reject-password', 'sign-in', 'lock-unlock', 'logout-login')


def read_legacy_components(root=None):
    if root is None:
        from .config import STATIC
        root = Path(STATIC)
    try:
        with (Path(root) / FILENAME).open('rb') as stream:
            data = json.load(stream)
    except FileNotFoundError:
        return {'stream_v2_executors': [], 'login_actions': {}}
    return _validate(data)


def _validate(data):
    if not isinstance(data, dict) or data.keys() - {'stream_v2_executors', 'login_actions'}:
        raise ValueError('invalid legacy component configuration')
    executors = data.get('stream_v2_executors', [])
    actions = data.get('login_actions', {})
    if (not isinstance(executors, list) or
            any(not isinstance(sha, str) or not re.fullmatch('[0-9a-f]{64}', sha) for sha in executors)):
        raise ValueError('expected flash executor SHA-256 values')
    if (not isinstance(actions, dict) or
            any(not re.fullmatch('[A-Z0-9_-]{1,40}', key) or action not in LOGIN_ACTIONS
                for key, action in actions.items())):
        raise ValueError('invalid legacy login action mapping')
    return {'stream_v2_executors': executors, 'login_actions': actions}


def stage_legacy_components(destination, edition, source=None):
    target = Path(destination) / FILENAME
    if source is not None and edition != 'internal':
        raise ValueError('Legacy organization inputs require the internal channel')
    if edition == 'internal':
        default = Path(__file__).resolve().parents[1] / FILENAME
        if source is not None or default.is_file():
            raw = (Path(source) if source is not None else default).read_bytes()
            _validate(json.loads(raw))
            target.write_bytes(raw)
            return
    target.unlink(missing_ok=True)
