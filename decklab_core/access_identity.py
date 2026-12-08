"""Resolve every public station credential to one identity before checking permissions."""

import base64
import binascii
from dataclasses import dataclass
import hmac

from .compat import BEARER_GRANT_PREFIXES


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
        grant = store.lookup(auth[7:]) if store else None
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
        token = handler._share_cookie()
        if token.startswith('member-'):
            member = store.collaborator(token) if store else None
            if member:
                return Identity('collaborator', 'invitation', member=member)
        elif token and handler._valid_share(token):
            return Identity('legacy-share', 'cookie')
    return Identity()
