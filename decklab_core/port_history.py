"""Shared read-only rules for the interface (physical port) history.

The control plane owns grant and share authorization, while the collector also
checks the same request shape. Both use the one denial text so a scoped caller
cannot learn whether another serial or port exists.
"""
HISTORY_DENIED = '接口历史查询未授权'
HISTORY_UNAVAILABLE = '接口历史需要 Go 工位后端'
DEFAULT_LIMIT = 200
MAX_LIMIT = 500


def single(query, name):
    """Return one query value; repeated values are ambiguous and rejected."""
    values = query.get(name)
    if not values:
        return ''
    if len(values) != 1:
        raise ValueError('repeated query parameter')
    return values[0]


def parse_limit(values):
    if not values:
        return DEFAULT_LIMIT
    if len(values) != 1:
        raise ValueError('repeated limit')
    raw = values[0]
    if not raw.isascii() or not raw.isdecimal() or len(raw) > 4:
        raise ValueError('invalid limit')
    limit = int(raw)
    if not 1 <= limit <= MAX_LIMIT:
        raise ValueError('limit out of range')
    return limit


def resolve_alias(aliases, alias):
    """Resolve a current alias case-insensitively; unknown aliases have no port."""
    wanted = alias.casefold()
    matches = sorted(port for port, value in aliases.items() if value.casefold() == wanted)
    return matches[0] if matches else ''
