"""Private loopback bridge between the Go MCP transport and the existing tool adapters."""
from dataclasses import fields, is_dataclass
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import hmac
import inspect
import json
import secrets
import threading
from types import SimpleNamespace, UnionType
from typing import Any, Literal, Union, get_args, get_origin

from decklab_mcp import (Adapter, ClientError, MCP_INSTRUCTIONS, MCP_OWNER,
                         OWNER_TOOLS, Settings, register_tools)


def schema_for(annotation, definitions):
    origin, args = get_origin(annotation), get_args(annotation)
    if annotation is Any:
        return {}
    if origin in (UnionType, Union):
        return {'anyOf': [schema_for(arg, definitions) for arg in args]}
    if origin is Literal:
        return {'type': 'string', 'enum': list(args)}
    if origin is list:
        return {'type': 'array', 'items': schema_for(args[0], definitions)}
    if origin is dict and args[0] is str:
        return {'type': 'object', 'additionalProperties': schema_for(args[1], definitions) or True}
    if is_dataclass(annotation):
        name = annotation.__name__
        definitions[name] = {'type': 'object', 'title': name, 'description': inspect.getdoc(annotation),
                             'properties': {f.name: dict(schema_for(f.type, definitions),
                                default=f.default, title=f.name.replace('_', ' ').title())
                                for f in fields(annotation)}}
        return {'$ref': '#/$defs/' + name}
    return {'type': {str: 'string', bool: 'boolean', int: 'integer', float: 'number',
                     type(None): 'null'}[annotation]}


def annotations(read_only_hint, destructive_hint, idempotent_hint, open_world_hint):
    return {'readOnlyHint': read_only_hint, 'destructiveHint': destructive_hint,
            'idempotentHint': idempotent_hint, 'openWorldHint': open_world_hint}


def image_content(*, type, data, mime_type):
    return {'type': type, 'data': data, 'mimeType': mime_type}


class ToolRegistry:
    def __init__(self, adapter):
        self.tools = []
        self.functions = {}
        self.parameters = {}
        register_tools(self, adapter, SimpleNamespace, annotations, ClientError, dict, image_content)

    def tool(self, *, annotations, structured_output):
        def register(func):
            parameters = dict(inspect.signature(func).parameters)
            del parameters['ctx']
            properties, required, definitions = {}, [], {}
            for name, param in parameters.items():
                properties[name] = schema_for(param.annotation, definitions)
                if '$ref' not in properties[name]:
                    properties[name]['title'] = name.replace('_', ' ').title()
                if param.default is inspect.Parameter.empty:
                    required.append(name)
                else:
                    properties[name]['default'] = param.default
            schema = {'type': 'object', 'properties': properties, 'title': func.__name__ + 'Arguments'}
            if definitions:
                schema['$defs'] = definitions
            if required:
                schema['required'] = required
            info = {'name': func.__name__, 'description': func.__doc__.strip(),
                    'annotations': annotations, 'inputSchema': schema}
            if structured_output:
                info['outputSchema'] = {'type': 'object', 'additionalProperties': True,
                                        'title': func.__name__ + 'DictOutput'}
            self.tools.append(info)
            self.functions[func.__name__] = func
            self.parameters[func.__name__] = parameters
            return func
        return register

    def call(self, name, arguments, authorization, owner):
        if name not in self.functions or name in OWNER_TOOLS and not owner:
            raise ClientError('Tool unavailable for this credential')
        params = {}
        for key, value in arguments.items():
            parameter = self.parameters[name].get(key)
            if parameter is None:
                continue
            kind = parameter.annotation
            if is_dataclass(kind):
                value = kind(**{field.name: value[field.name] for field in fields(kind) if field.name in value})
            elif type(value) is float and value.is_integer() and (kind is int or int in get_args(kind)):
                value = int(value)
            params[key] = value
        marker = MCP_OWNER.set(owner)
        try:
            value = self.functions[name](ctx=SimpleNamespace(headers={'Authorization': authorization}), **params)
            if isinstance(value, list):
                return {'content': value}
            return {'structuredContent': value,
                    'content': [{'type': 'text', 'text': json.dumps(value, ensure_ascii=False)}]}
        finally:
            MCP_OWNER.reset(marker)


class BridgeHandler(BaseHTTPRequestHandler):
    """Only the child holding this launch's secret may invoke a registered tool."""
    def do_POST(self):
        if not hmac.compare_digest(self.headers.get('X-DeckLab-Bridge-Key', '').encode(),
                                   self.server.secret.encode()):
            return self.answer(403, {})
        if self.path == '/catalog':
            return self.answer(200, {'instructions': MCP_INSTRUCTIONS, 'ownerTools': sorted(OWNER_TOOLS),
                                     'tools': self.server.registry.tools})
        if self.path != '/call':
            return self.answer(404, {})
        try:
            length = int(self.headers['Content-Length'])
            if length <= 0 or length > 65536:
                return self.answer(413, {})
            payload = json.loads(self.rfile.read(length))
            result = self.server.registry.call(payload['name'], payload['arguments'],
                    self.headers.get('Authorization', ''), self.headers.get('X-DeckLab-MCP-Owner') == '1')
        except ClientError as error:
            result = {'isError': True, 'content': [{'type': 'text', 'text': str(error)}]}
        except (ValueError, TypeError, KeyError):
            result = {'isError': True, 'content': [{'type': 'text', 'text': 'Invalid tool arguments'}]}
        except Exception:
            # A library exception may contain a credential or raw board output.
            result = {'isError': True, 'content': [{'type': 'text', 'text': 'Tool execution failed'}]}
        return self.answer(200, result)

    def answer(self, status, value):
        payload = json.dumps(value, ensure_ascii=False, allow_nan=False).encode()
        self.send_response(status)
        self.send_header('Content-Type', 'application/json')
        self.send_header('Content-Length', str(len(payload)))
        try:
            self.end_headers()
            self.wfile.write(payload)
        except (ConnectionAbortedError, ConnectionResetError, BrokenPipeError):
            self.close_connection = True

    def log_message(self, *_):
        pass


class NativeBridge:
    def __init__(self, control_url):
        registry = ToolRegistry(Adapter(Settings(url=control_url)))
        self.server = ThreadingHTTPServer(('127.0.0.1', 0), BridgeHandler)
        self.server.secret = secrets.token_urlsafe(32)
        self.server.registry = registry
        self.thread = threading.Thread(name='mcp-bridge', target=self.server.serve_forever,
                                       kwargs={'poll_interval': .1}, daemon=True)
        self.thread.start()

    def environment(self):
        return {'DECKLAB_MCP_BRIDGE_URL': 'http://127.0.0.1:%d' % self.server.server_port,
                'DECKLAB_MCP_BRIDGE_KEY': self.server.secret}

    def close(self):
        self.server.shutdown()
        self.server.server_close()
        self.thread.join()
