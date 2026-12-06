"""Remote MCP feature registration and argument validation."""

from decklabctl import ClientError


def bounded(value, minimum, maximum, name):
    if type(value) is not int or not minimum <= value <= maximum:
        raise ClientError('%s must be an integer between %d and %d' % (name, minimum, maximum))
