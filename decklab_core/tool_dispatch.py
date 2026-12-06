"""Host-side dispatch for the tool schemas published by DeckLab's MCP entries."""
import math


class ToolUnavailable(ValueError):
    pass


class InvalidToolArguments(ValueError):
    pass


def dispatch_tool(schemas, name, arguments, execute):
    """Check the caller's tool catalogue and arguments before invoking a handler."""
    if not isinstance(name, str) or name not in schemas:
        raise ToolUnavailable('Tool unavailable for this credential or turn')
    schema = schemas[name]
    return execute(name, _arguments(schema, arguments, schema.get('$defs', {})))


def _arguments(schema, value, definitions):
    # The station generates these schemas. Only the caller's argument values
    # cross the transport. No third-party schema evaluation is needed here.
    if '$ref' in schema:
        return _arguments(definitions[schema['$ref'].removeprefix('#/$defs/')], value, definitions)
    if 'anyOf' in schema:
        for alternative in schema['anyOf']:
            try:
                return _arguments(alternative, value, definitions)
            except InvalidToolArguments:
                continue
        raise InvalidToolArguments()
    if 'enum' in schema and not any(type(value) is type(choice) and value == choice for choice in schema['enum']):
        raise InvalidToolArguments()

    kind = schema.get('type')
    if kind == 'object':
        if not isinstance(value, dict) or not set(schema.get('required', ())) <= value.keys():
            raise InvalidToolArguments()
        properties = schema.get('properties', {})
        extra = schema.get('additionalProperties', True)
        if extra is False and value.keys() - properties.keys():
            raise InvalidToolArguments()
        return {key: _arguments(properties.get(key, extra if isinstance(extra, dict) else {}), item, definitions)
                for key, item in value.items()}
    if kind == 'array':
        if not isinstance(value, list) or not schema.get('minItems', 0) <= len(value) <= schema.get('maxItems', math.inf):
            raise InvalidToolArguments()
        return [_arguments(schema.get('items', {}), item, definitions) for item in value]
    if kind == 'string':
        if not isinstance(value, str) or not schema.get('minLength', 0) <= len(value) <= schema.get('maxLength', math.inf):
            raise InvalidToolArguments()
    if kind in ('integer', 'number'):
        if type(value) not in (int, float) or isinstance(value, float) and not math.isfinite(value):
            raise InvalidToolArguments()
        if kind == 'integer' and isinstance(value, float):
            if not value.is_integer():
                raise InvalidToolArguments()
            value = int(value)
        if not schema.get('minimum', -math.inf) <= value <= schema.get('maximum', math.inf):
            raise InvalidToolArguments()
    if kind == 'boolean' and type(value) is not bool or kind == 'null' and value is not None:
        raise InvalidToolArguments()
    return value
