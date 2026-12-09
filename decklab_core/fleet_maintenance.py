"""Verify one center-issued authorization against the current station binding."""
import base64
import binascii
from contextlib import closing
from dataclasses import dataclass
import json
from pathlib import Path
import re
import sqlite3
import time

from .fleet_defaults import same_origin
from .fleet_node_execution import FleetError, valid_id
from .network import station_https_origin
from .request_json import load_object


CAPABILITY = 'board-maintainer'
LEASE_CAPABILITY = 'board-lease-maintainer'
COOKIE = '__Host-decklab_fleet'
SESSION_SECONDS = 15 * 60
STATION_STATE = 'fleet-node.sqlite3'
TICKET_SECONDS = 120
TOKEN_PART = re.compile(r'[A-Za-z0-9_-]+\Z')
FIELDS = {'version', 'issuer', 'project', 'node_id', 'resource_id', 'serial', 'connection_id',
          'station_origin', 'purpose', 'role', 'nonce', 'issued', 'expires'}


@dataclass(frozen=True)
class Ticket:
    node: str
    serial: str
    resource: str
    connection: str
    project: str
    purpose: str
    nonce: str
    expires: int
    allocation: str = ''


def _decode(encoded, size=None):
    if not isinstance(encoded, str) or not TOKEN_PART.fullmatch(encoded):
        raise ValueError('invalid base64url')
    decoded = base64.b64decode(encoded + '=' * (-len(encoded) % 4), altchars=b'-_', validate=True)
    if (size is not None and len(decoded) != size
            or base64.urlsafe_b64encode(decoded).rstrip(b'=').decode() != encoded):
        raise ValueError('invalid base64url')
    return decoded


def verify_ticket(value, key, center, station, node, purpose, now=None):
    from cryptography.exceptions import InvalidSignature
    from cryptography.hazmat.primitives.asymmetric.ed25519 import Ed25519PublicKey

    if not isinstance(value, str) or len(value) > 4096:
        raise FleetError('维护票据无效', 400, 'invalid-maintenance-ticket')
    try:
        version, claims, signature = value.split('.')
        formats = {'decklab-fleet-v1': (1, FIELDS), 'decklab-fleet-v2': (2, FIELDS | {'allocation_id'})}
        if version not in formats:
            raise ValueError()
        schema, fields = formats[version]
        verifier = Ed25519PublicKey.from_public_bytes(_decode(key, 32))
        verifier.verify(_decode(signature, 64), f'{version}.{claims}'.encode('ascii'))
        data = load_object(_decode(claims))
        if (data.keys() != fields or type(data['version']) is not int or data['version'] != schema
                or data['role'] != 'maintainer' or data['purpose'] != purpose or purpose not in ('web', 'mcp')
                or not valid_id(data['node_id']) or data['node_id'] != node):
            raise ValueError()
        if schema == 2 and not valid_id(data['allocation_id']):
            raise ValueError()
        for field in ('issuer', 'station_origin'):
            if not isinstance(data[field], str) or not station_https_origin(data[field]):
                raise ValueError()
        if not same_origin(data['issuer'], center) or not same_origin(data['station_origin'], station):
            raise ValueError()
        for field, limit in (('serial', 128), ('connection_id', 128), ('resource_id', 128), ('project', 128)):
            if (not isinstance(data[field], str) or not 1 <= len(data[field]) <= limit
                    or not data[field].strip() or not data[field].isprintable()):
                raise ValueError()
        _decode(data['nonce'], 24)
        issued, expires = data['issued'], data['expires']
        if type(issued) is not int or type(expires) is not int or not 0 < expires - issued <= TICKET_SECONDS:
            raise ValueError()
    except (InvalidSignature, ValueError, UnicodeError, binascii.Error):
        raise FleetError('维护票据无效或属于其他工位', 403, 'invalid-maintenance-ticket') from None
    now = time.time() if now is None else now
    if not issued - 15 <= now < expires:
        raise FleetError('维护票据已过期，请回中心重新获取', 403, 'maintenance-ticket-expired')
    return Ticket(node, data['serial'], data['resource_id'], data['connection_id'],
                  data['project'], purpose, data['nonce'], expires, data.get('allocation_id', ''))


def enabled(config, serial):
    return (config.get('enrolled') and not config.get('paused') and serial in config.get('maintenance_serials', ())
            and (config.get('share_all') or serial in config.get('shared_serials', ())))


def persisted_maintenance_allowed(base, node, serial):
    """Read the public Web's current policy from a private runner process."""
    path = (Path(base).resolve() / STATION_STATE).as_uri() + '?mode=ro'
    try:
        with closing(sqlite3.connect(path, uri=True, timeout=1)) as connection:
            row = connection.execute('SELECT data FROM settings WHERE id=1').fetchone()
        config = json.loads(row[0]) if row else {}
        return isinstance(config, dict) and config.get('node_id') == node and enabled(config, serial)
    except (sqlite3.Error, OSError, TypeError, ValueError):
        return False


def station_grant(server, store, token, purpose, *, maintenance_allowed=None):
    grant = store.lookup(token) if store else None
    if not grant:
        return None
    fleet = grant.get('fleet_maintenance')
    if not fleet:
        return grant if purpose != 'web' else None
    if maintenance_allowed is None:
        maintenance_allowed = getattr(getattr(server, 'fleet_node', None), 'maintenance_allowed', None)
    if not maintenance_allowed or fleet['purpose'] != purpose or not maintenance_allowed(fleet['node_id'], grant['serial']):
        return None
    return grant
