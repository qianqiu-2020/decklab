"""Resolve every public station credential to one identity before checking permissions."""

import base64
import binascii
from dataclasses import dataclass
import hmac

from .compat import BEARER_GRANT_PREFIXES, FLEET_GRANT_PREFIXES
from .fleet_maintenance import COOKIE, station_grant


@dataclass(frozen=True)
class Identity:
    kind: str = 'anonymous'
    credential: str = ''
    grant: dict | None = None
    member: dict | None = None
    actor: str = ''

    @property
    def owner(self):
        return self.kind == 'administrator'


def resolve(handler):
    auth = handler.headers.get('Authorization', '')
    password, store = handler.auth_token, handler.grant_store
    if handler.require_login and not password:
        return Identity()
    if auth.startswith(BEARER_GRANT_PREFIXES):
        if auth[7:].startswith(FLEET_GRANT_PREFIXES) and not (handler._tls_cookie() or handler._direct_loopback_origin()):
            return Identity()
        grant = station_grant(getattr(handler, 'server', None), store, auth[7:], 'mcp')
        return Identity('agent', 'grant', grant=grant, actor=grant['actor']) if grant else Identity()
    if not password:
        return Identity('administrator', 'open-development') if not handler.require_login else Identity()
    if auth.startswith('Bearer '):
        supplied = auth[7:]
        if hmac.compare_digest(supplied.encode(), password.encode()):
            return Identity('administrator', 'bearer')
        for actor, expected in handler.agent_tokens.items():
            if hmac.compare_digest(supplied.encode(), expected.encode()):
                return Identity('service-agent', 'bearer', actor=actor)
        if not supplied.startswith('member-') and handler._valid_share(supplied):
            return Identity('legacy-share', 'bearer')
    elif auth.startswith('Basic '):
        try:
            user, supplied = base64.b64decode(auth[6:], validate=True).decode().split(':', 1)
        except (binascii.Error, UnicodeDecodeError, ValueError):
            return Identity()
        if user in ('decklab', 'seriald') and hmac.compare_digest(supplied.encode(), password.encode()):
            return Identity('administrator', 'basic')
    elif not auth:
        admin = handler._cookie_value(handler._admin_cookie_name())
        if admin and store and store.admin_session(admin, password):
            return Identity('administrator', 'session')
        secure = getattr(handler, '_tls_cookie', None)
        fleet_token = handler._cookie_value(COOKIE) if secure and secure() else ''
        if fleet_token:
            grant = station_grant(getattr(handler, 'server', None), store, fleet_token, 'web')
            if grant:
                return Identity('board-maintainer', 'fleet-browser', grant=grant, actor=grant['actor'])
        token = handler._share_cookie()
        if token.startswith('member-'):
            member = store.collaborator(token) if store else None
            if member:
                return Identity('collaborator', 'invitation', member=member)
        elif token and handler._valid_share(token):
            return Identity('legacy-share', 'cookie')
    return Identity()
