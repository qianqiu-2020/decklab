"""Application and installation package versions."""
import json
from pathlib import Path
import re
import sys


__version__ = '1.19.150'

RELEASE_VERSION = re.compile(r'[0-9]{1,6}\.[0-9]{1,6}\.[0-9]{1,6}')


def installation_version(root):
    try:
        metadata = json.loads((Path(root) / 'installation.json').read_text(encoding='utf-8'))
    except (OSError, ValueError):
        return None
    version = metadata.get('version') if isinstance(metadata, dict) else None
    if isinstance(version, str) and re.fullmatch(r'[0-9][A-Za-z0-9.+~_-]{0,79}', version):
        return version
    return None


if getattr(sys, 'frozen', False) and sys.platform == 'win32':
    packaged_version = (Path(sys.executable).parent / 'package-version.txt').read_text(encoding='ascii').strip()
    if not RELEASE_VERSION.fullmatch(packaged_version):
        raise RuntimeError('Packaged DeckLab version is invalid')
    __version__ = packaged_version
elif sys.platform.startswith('linux'):
    # Installed releases share their Debian package identity. Local package
    # revisions with a Debian suffix keep the source release for update lookups.
    packaged_version = installation_version(Path(__file__).resolve().parents[1])
    if packaged_version and RELEASE_VERSION.fullmatch(packaged_version):
        __version__ = packaged_version
