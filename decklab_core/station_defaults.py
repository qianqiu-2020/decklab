"""Station installer defaults and shared model endpoint validation."""
import json
import os
from pathlib import Path
import re
from urllib.parse import urlsplit

from .request_json import load_object


FILENAME = 'station-defaults.json'
ROOT = Path(__file__).resolve().parents[1]
MODEL_URL = 'DECKLAB_DEVICE_AGENT_URL'
IMAGE_BROWSE = 'DECKLAB_IMAGE_INTERNAL_BROWSE'
ALLOWED = {MODEL_URL, IMAGE_BROWSE}
MAX_BYTES = 32 * 1024


def model_url(value):
    if not isinstance(value, str) or len(value) > 2048 or re.search(r'[\x00-\x20\x7f\\]', value):
        raise ValueError('invalid model URL')
    url = urlsplit(value)
    if (url.scheme != 'https' or not url.hostname or url.username is not None or url.password is not None
            or url.query or url.fragment or url.port == 0):
        raise ValueError('invalid model URL')
    path = url.path.rstrip('/')
    if not path.endswith('/chat/completions'):
        path += '/chat/completions'
    return url._replace(path=path).geturl()


def _read(path):
    with path.open('rb') as source:
        raw = source.read(MAX_BYTES + 1)
    if len(raw) > MAX_BYTES:
        raise ValueError('Station defaults exceed the size limit')
    defaults = load_object(raw.removeprefix(b'\xef\xbb\xbf'))
    if (not defaults or defaults.keys() - ALLOWED
            or any(not isinstance(value, str) or not value or '\0' in value for value in defaults.values())):
        raise ValueError('Invalid station defaults fields')
    return defaults


def _validate(path):
    defaults = _read(path)
    if MODEL_URL in defaults:
        model_url(defaults[MODEL_URL])
    if IMAGE_BROWSE in defaults:
        from .image_catalog import configured_sources
        if 'internal' not in configured_sources(defaults):
            raise ValueError('Missing organization image repository')
    return defaults


def check_packaged_defaults(root):
    path = Path(root) / FILENAME
    if path.is_symlink():
        raise ValueError('Station defaults must be a regular packaged file')
    if path.exists():
        _validate(path)


def write_packaged_defaults(root, source=None):
    root = Path(root)
    target = root / FILENAME
    if source is None:
        target.unlink(missing_ok=True)
        return
    from .updates import EDITION_FILE
    if (root / EDITION_FILE).read_text(encoding='ascii').strip() != 'internal':
        raise ValueError('Packaged station defaults require an internal release channel')
    defaults = _validate(Path(source))
    target.unlink(missing_ok=True)
    target.write_text(json.dumps(defaults, sort_keys=True) + '\n', encoding='utf-8')


def apply_packaged_defaults(root=None, environment=None):
    root = ROOT if root is None else Path(root)
    path = root / FILENAME
    if not path.is_file() or path.is_symlink():
        return
    from .updates import EDITION_FILE
    try:
        if (root / EDITION_FILE).read_text(encoding='ascii').strip() != 'internal':
            return
        defaults = _read(path)
    except (OSError, ValueError):
        return
    environment = os.environ if environment is None else environment
    for name, value in defaults.items():
        environment.setdefault(name, value)
