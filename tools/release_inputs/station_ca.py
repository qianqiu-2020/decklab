"""Pin the internal workstation's HTTPS root at package creation, never at enrolment."""
from functools import lru_cache
from hashlib import sha256
import os
from pathlib import Path
import ssl
import subprocess

from . import fleet_defaults, updates

FILENAME = 'station-root-ca.cer'
LIMIT = 128 * 1024


def _single(pem):
    if not updates.PEM_CERTIFICATES.fullmatch(pem) or pem.count(b'-----BEGIN CERTIFICATE-----') != 1:
        raise ValueError('Select a single organization root CA, not a chain')
    return ssl.PEM_cert_to_DER_cert(pem.strip().decode('ascii'))


def _default(root):
    # Never promote an arbitrary center or mirror override to a system root.
    # The standard internal build pins the same root on both services.
    _, fleet = fleet_defaults.deployment_center(root, environ={})
    update = root / updates.NEXUS_CA_FILE
    if not fleet or not update.exists():
        return None
    ca = _single(fleet.encode('ascii'))
    if ca != _single(update.read_bytes()):
        raise ValueError('Different endpoint CAs. Supply the approved station root separately.')
    return ca


@lru_cache(maxsize=8)
def _check(raw):
    # Go is already a build prerequisite on all three builders. Use its
    # X.509 parser even where the openssl command isn't available.
    if not raw or len(raw) > LIMIT:
        raise ValueError('Invalid station root CA size')
    env = os.environ.copy()
    for key in ('GOOS', 'GOARCH', 'GOARM', 'GOARM64', 'GOAMD64'):
        env.pop(key, None)
    env.update(GOWORK='off', GOFLAGS='', CGO_ENABLED='0')
    run = subprocess.run(['go', 'run', './cmd/check-station-ca'],
                         cwd=fleet_defaults.ROOT / 'native/mcp-gateway', env=env, input=raw, capture_output=True)
    if run.returncode:
        raise ValueError('Expected a current self-signed organization root CA suitable for HTTPS')
    return sha256(raw).hexdigest()


def stage(root, pem_file=None):
    root = Path(root)
    dest = root / FILENAME
    if dest.is_symlink():
        raise ValueError('Refusing to stage a station root through a symbolic link')
    if (root / updates.EDITION_FILE).read_text(encoding='ascii').strip() != 'internal':
        if pem_file:
            raise ValueError('The community edition cannot install a private CA')
        dest.unlink(missing_ok=True)
        return None
    if pem_file:
        with Path(pem_file).open('rb') as f:
            pem = f.read(LIMIT + 1)
        if len(pem) > LIMIT:
            raise ValueError('Station root CA is too large')
        raw = _single(pem)
    else:
        raw = _default(root)
    if raw is None:
        raise ValueError('Internal installers require an approved station root CA. '
                         'Supply --station-root-ca (-StationRootCA on Windows) or pin the same '
                         'organization root on the resource center and update channel.')
    pin = _check(raw)
    dest.unlink(missing_ok=True)
    dest.write_bytes(raw)
    dest.chmod(0o644)
    return pin


def fingerprint(root):
    path = Path(root) / FILENAME
    if not os.path.lexists(path):
        return None
    if (path.is_symlink() or not path.is_file() or path.stat().st_size > LIMIT
            or (path.parent / updates.EDITION_FILE).read_text(encoding='ascii').strip() != 'internal'):
        raise ValueError('Unexpected station root CA')
    return _check(path.read_bytes())
