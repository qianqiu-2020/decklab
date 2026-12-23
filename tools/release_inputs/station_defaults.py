"""Validate the organization defaults before packaging a workstation."""
import json
import os
from pathlib import Path
import re
from urllib.parse import urlsplit, unquote

from .request_json import load_object

FILENAME = 'station-defaults.json'
MODEL_URL = 'DECKLAB_DEVICE_AGENT_URL'
IMAGE_BROWSE = 'DECKLAB_IMAGE_INTERNAL_BROWSE'
TITANX_URL = 'DECKLAB_TITANX_API_URL'
TITANX_BROKER = 'DECKLAB_TITANX_BROKER'
ALLOWED = {MODEL_URL, IMAGE_BROWSE, TITANX_URL, TITANX_BROKER}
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


def _validate(path, *, require_titanx=False):
    defaults = _read(path) if path is not None else {}
    if MODEL_URL in defaults:
        model_url(defaults[MODEL_URL])
    if IMAGE_BROWSE in defaults:
        _image_repository(defaults[IMAGE_BROWSE].strip())
    for key in (TITANX_URL, TITANX_BROKER):
        if require_titanx and key not in defaults:
            # Only the two public-facing endpoints are build inputs. Never
            # import a user's personal profile or broker credentials.
            if not os.environ.get(key):
                raise ValueError(f'Internal station release requires {key} in station defaults or the build environment')
            defaults[key] = os.environ[key]
        if key not in defaults:
            continue
        value = defaults[key]
        url = urlsplit(value)
        if (len(value) > 2048 or re.search(r'[\x00-\x20\x7f\\?#%]', value)
                or not url.hostname or url.username is not None or url.password is not None
                or url.port == 0 or url.netloc.endswith(':')
                or key == TITANX_URL and (url.scheme != 'https' or url.path not in ('', '/'))
                or key == TITANX_BROKER and (url.scheme not in ('ssl', 'tcp') or not url.port or url.path)):
            raise ValueError('Invalid TitanX endpoint')
    return defaults


def check_packaged_defaults(root):
    path = Path(root) / FILENAME
    if path.is_symlink():
        raise ValueError('Station defaults must be a regular packaged file')
    if path.exists():
        _validate(path)


def write_packaged_defaults(root, source=None, *, require_titanx=False):
    root = Path(root)
    target = root / FILENAME
    if source is None and not require_titanx:
        target.unlink(missing_ok=True)
        return
    from .updates import EDITION_FILE
    if (root / EDITION_FILE).read_text(encoding='ascii').strip() != 'internal':
        raise ValueError('Packaged station defaults require an internal release channel')
    defaults = _validate(Path(source) if source is not None else None, require_titanx=require_titanx)
    encoded = json.dumps(defaults, sort_keys=True) + '\n'
    if len(encoded) > MAX_BYTES:
        raise ValueError('Station defaults exceed the size limit')
    target.unlink(missing_ok=True)
    target.write_bytes(encoded.encode('utf-8'))


def _image_repository(value):
    """The packaged setting supplies only the origin or a Nexus browse directory."""
    url = urlsplit(value)
    if (not value or len(value) > 2048 or re.search(r'[\x00-\x20\x7f\\?#]', value)
            or url.scheme != 'https' or not url.hostname or url.username is not None
            or url.password is not None or url.port == 0 or unquote(url.path) != url.path
            or any(part in ('.', '..') for part in url.path.split('/'))
            or url.path not in ('', '/') and
            not re.fullmatch(r'/service/rest/repository/browse/[A-Za-z0-9_.-]+/', url.path)):
        raise ValueError('Invalid organization HTTPS image repository')
    url.hostname.encode('idna')
