"""Fields accepted by the collector for public desktop input actions."""

PUBLIC_INPUT_FIELDS = {
    'click': frozenset(('x', 'y', 'button')),
    'scroll': frozenset(('x', 'y', 'steps')),
    'drag': frozenset(('x', 'y', 'end_x', 'end_y', 'button')),
    'key': frozenset(('keys',)),
    'text': frozenset(('text',)),
}
