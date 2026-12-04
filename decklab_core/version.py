"""Application and installation package versions."""
import json
from pathlib import Path
import re
import sys


__version__ = '1.19.124'

if getattr(sys, 'frozen', False) and sys.platform == 'win32':
    packaged_version = (Path(sys.executable).parent / 'package-version.txt').read_text(encoding='ascii').strip()
    if not re.fullmatch(r'[0-9]+\.[0-9]+\.[0-9]+', packaged_version):
        raise RuntimeError('Packaged DeckLab version is invalid')
    __version__ = packaged_version


def installation_version(root):
    try:
        metadata = json.loads((Path(root) / 'installation.json').read_text(encoding='utf-8'))
    except (OSError, ValueError):
        return None
    version = metadata.get('version') if isinstance(metadata, dict) else None
    if isinstance(version, str) and re.fullmatch(r'[0-9][A-Za-z0-9.+~_-]{0,79}', version):
        return version
    return None
