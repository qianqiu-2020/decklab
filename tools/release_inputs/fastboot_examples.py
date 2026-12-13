"""Stage reviewed installation examples for the internal channel."""
import base64
import hashlib
import json
from pathlib import Path
import re

from .updates import EDITION_FILE

FILENAME = 'fastboot-examples.json'
ROOT = Path(__file__).resolve().parents[2]
MAX_BYTES = 8 * 1024 * 1024


def _read(path):
    if path.is_symlink() or not path.is_file() or path.stat().st_size > MAX_BYTES:
        raise ValueError('Invalid bundled Fastboot examples file')
    catalogue = json.loads(path.read_bytes())
    if (not isinstance(catalogue, dict) or set(catalogue) != {'version', 'examples'}
            or catalogue['version'] != 1 or not isinstance(catalogue['examples'], list)
            or not 1 <= len(catalogue['examples']) <= 32):
        raise ValueError('Invalid bundled Fastboot examples catalogue')
    entries = {}
    for entry in catalogue['examples']:
        if not isinstance(entry, dict) or set(entry) != {'id', 'name', 'description', 'script', 'files'}:
            raise ValueError('Invalid bundled Fastboot example')
        example_id, name, description, script, files = (entry[key] for key in ('id', 'name', 'description', 'script', 'files'))
        if (not isinstance(example_id, str) or not re.fullmatch('[a-z0-9-]{1,64}', example_id) or example_id in entries
                or not isinstance(name, str) or not name.isprintable() or not 1 <= len(name.encode()) <= 240
                or not isinstance(description, str) or not description.isprintable() or len(description) > 500
                or not isinstance(files, dict) or len(files) != 1):
            raise ValueError('Invalid bundled Fastboot example fields')
        payloads = {}
        for filename, info in files.items():
            if (not re.fullmatch(r'[A-Za-z0-9_.-]{1,100}', filename) or filename in ('.', '..')
                    or not isinstance(info, dict) or set(info) != {'base64', 'sha256'}
                    or not isinstance(info['base64'], str)):
                raise ValueError('Invalid bundled Fastboot example file')
            data = base64.b64decode(info['base64'], validate=True)
            if not 0 < len(data) <= 1024 * 1024 or hashlib.sha256(data).hexdigest() != info['sha256']:
                raise ValueError('Bundled Fastboot example checksum mismatch')
            payloads[filename] = (data, info['sha256'])
        # The signed samples are deliberately narrower than the general sequence parser.
        # Allow only the optional version query and staging this one file into RAM.
        if not isinstance(script, str) or len(script.encode()) > 32 * 1024:
            raise ValueError('Invalid Fastboot script')
        commands = [line.removeprefix('fastboot ') for raw in script.split('\n')
                    if (line := raw.strip()) and not line.startswith('#')]
        if commands and commands[0] in ('getvar version', 'getvar:version'):
            commands.pop(0)
        filename = next(iter(payloads))
        if (len(commands) != 2 or commands[0] not in ('stage ' + filename, f'stage "{filename}"')
                or commands[1] != 'continue'):
            raise ValueError('Bundled Fastboot examples only support loading one diagnostic program into RAM')
        entries[example_id] = dict(id=example_id, name=name, description=description, script=script, files=payloads)
    return entries


def load_examples(root=None):
    root = ROOT if root is None else Path(root)
    path = root / FILENAME
    if not path.exists() and not path.is_symlink():
        return {}
    if (root / EDITION_FILE).read_text(encoding='ascii').strip() != 'internal':
        raise ValueError('Bundled Fastboot examples require the internal release channel')
    return _read(path)


def stage_examples(root, source=None):
    root = Path(root)
    target = root / FILENAME
    target.unlink(missing_ok=True)
    if source is not None:
        if (root / EDITION_FILE).read_text(encoding='ascii').strip() != 'internal':
            raise ValueError('Bundled Fastboot examples require the internal release channel')
        source = Path(source)
        _read(source)
        target.write_bytes(source.read_bytes())
