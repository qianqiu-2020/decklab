"""Private channels between the Go MCP gateway and the station's tool adapter."""
from dataclasses import fields, is_dataclass
from functools import partial
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import io
import hmac
import inspect
import json
import secrets
import threading
from types import SimpleNamespace, UnionType
from typing import Any, Literal, Union, get_args, get_origin

from decklab_mcp import (Adapter, ClientError, MCP_INSTRUCTIONS, MCP_OWNER, OWNER_TOOLS,
                         Settings, TOOL_EXCLUSIONS_BY_SCOPE, register_tools)
from decklabctl import Client
from .station_queries import STATION_QUERY_ROUTES
from .tool_dispatch import InvalidToolArguments, ToolUnavailable, dispatch_tool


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
                             'additionalProperties': False,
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
        self.schemas = {}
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
            schema = {'type': 'object', 'properties': properties, 'additionalProperties': False,
                      'title': func.__name__ + 'Arguments'}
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
            self.schemas[func.__name__] = schema
            return func
        return register

    def call(self, name, arguments, authorization, owner):
        if isinstance(name, str) and name in OWNER_TOOLS and not owner:
            raise ClientError('Tool unavailable for this credential')
        try:
            return dispatch_tool(self.schemas, name, arguments,
                                 lambda key, args: self._invoke(key, args, authorization, owner))
        except ToolUnavailable as error:
            raise ClientError('Tool unavailable for this credential') from error
        except InvalidToolArguments as error:
            raise ClientError('Invalid tool arguments') from error

    def _invoke(self, name, arguments, authorization, owner):
        params = {}
        for key, value in arguments.items():
            kind = self.parameters[name][key].annotation
            variants = get_args(kind)
            if (value is not None and get_origin(kind) in (UnionType, Union)
                    and len(variants) == 2 and type(None) in variants):
                kind = next(variant for variant in variants if variant is not type(None))
            if is_dataclass(kind):
                value = kind(**{field.name: value[field.name] for field in fields(kind) if field.name in value})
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

    def catalog(self):
        return {'instructions': MCP_INSTRUCTIONS, 'ownerTools': sorted(OWNER_TOOLS), 'tools': self.tools,
                'toolExclusions': {scope: sorted(names) for scope, names in TOOL_EXCLUSIONS_BY_SCOPE.items()}}

    def invoke(self, payload, authorization, owner):
        try:
            return self.call(payload['name'], payload['arguments'], authorization, owner)
        except ClientError as error:
            return tool_error(str(error))
        except (ValueError, TypeError, KeyError):
            return tool_error('Invalid tool arguments')
        except Exception:
            # A library exception may contain a credential or raw board output.
            return tool_error('Tool execution failed')


def tool_error(message):
    return {'isError': True, 'content': [{'type': 'text', 'text': message}]}


class StationQueryClient(Client):
    def __init__(self, url, timeout, token, *, station_reader):
        super().__init__(url, timeout, token)
        self.station_reader = station_reader

    def request(self, route, payload=None, query=None, timeout=None, *, exact_payload=False):
        if route not in STATION_QUERY_ROUTES or payload is not None or query:
            return super().request(route, payload, query, timeout, exact_payload=exact_payload)
        result = self.station_reader(route, self.token, MCP_OWNER.get())
        if result.status >= 400:
            raise ClientError(result.payload.get('error') or f'HTTP {result.status}',
                              status=result.status, code=result.payload.get('code'))
        if result.payload.get('ok') is False:
            raise ClientError(result.payload.get('error') or 'Service reported failure', code=result.payload.get('code'))
        return result.payload


def _tool_registry(control_url, station_reader=None):
    factory = partial(StationQueryClient, station_reader=station_reader) if station_reader else Client
    return ToolRegistry(Adapter(Settings(url=control_url), client_factory=factory))


class BridgeHandler(BaseHTTPRequestHandler):
    """Only the child holding this launch's secret may invoke a registered tool."""
    def do_POST(self):
        if not hmac.compare_digest(self.headers.get('X-DeckLab-Bridge-Key', '').encode(),
                                   self.server.secret.encode()):
            return self.answer(403, {})
        if self.path == '/catalog':
            return self.answer(200, self.server.registry.catalog())
        if self.path != '/call':
            return self.answer(404, {})
        try:
            length = int(self.headers['Content-Length'])
            if length <= 0 or length > 65536:
                return self.answer(413, {})
            payload = json.loads(self.rfile.read(length))
            result = self.server.registry.invoke(payload,
                    self.headers.get('Authorization', ''), self.headers.get('X-DeckLab-MCP-Owner') == '1')
        except (ValueError, TypeError, KeyError):
            result = tool_error('Invalid tool arguments')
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
    """Loopback compatibility for a Web-only upgrade over an older gateway."""
    def __init__(self, control_url, station_reader=None):
        self.registry = _tool_registry(control_url, station_reader)
        self.server = ThreadingHTTPServer(('127.0.0.1', 0), BridgeHandler)
        self.server.secret = secrets.token_urlsafe(32)
        self.server.registry = self.registry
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


class PipeToolBridge:
    """Run independent tool calls over inherited pipes, with one reply writer."""
    MAX_REQUEST = 96 << 10
    MAX_RESULT = 32 << 20

    def __init__(self, control_url, station_reader=None):
        self.registry = _tool_registry(control_url, station_reader)
        self.slots = threading.BoundedSemaphore(16)
        self.writer = threading.Lock()
        self.closed = threading.Event()
        self.thread = None

    def attach(self, process):
        self.thread = threading.Thread(target=self._read, args=(process,), name='mcp-tool-pipe', daemon=True)
        self.thread.start()

    def _read(self, process):
        try:
            with io.BufferedReader(process.stdout) as incoming:
                while not self.closed.is_set():
                    line = incoming.readline(self.MAX_REQUEST + 1)
                    if not line or len(line) > self.MAX_REQUEST or not line.endswith(b'\n'):
                        return
                    request = json.loads(line)
                    if not isinstance(request, dict) or type(request.get('id')) is not int or request['id'] <= 0:
                        return
                    if request.get('operation') == 'catalog':
                        self._reply(process.stdin, request['id'], self.registry.catalog())
                    elif request.get('operation') == 'call':
                        if self.slots.acquire(blocking=False):
                            threading.Thread(target=self._invoke, args=(process.stdin, request),
                                             name='mcp-tool-call', daemon=True).start()
                        else:
                            self._reply(process.stdin, request['id'], tool_error('Too many concurrent tool calls'))
                    else:
                        return
        except (OSError, ValueError):
            pass
        finally:
            self.closed.set()
            # Invalid framing or closed stdout invalidates all in-flight replies.
            if process.poll() is None:
                try:
                    process.terminate()
                except OSError:
                    pass

    def _invoke(self, target, request):
        try:
            result = self.registry.invoke(request.get('payload'), request.get('authorization', ''),
                                          request.get('owner') is True)
            self._reply(target, request['id'], result)
        finally:
            self.slots.release()

    def _reply(self, target, request_id, result):
        def encode(value):
            return json.dumps({'id': request_id, 'result': value}, ensure_ascii=False,
                              separators=(',', ':'), allow_nan=False).encode() + b'\n'

        try:
            frame = encode(result)
        except (TypeError, ValueError):
            frame = encode(tool_error('Invalid DeckLab control tool result'))
        if len(frame) > self.MAX_RESULT + 1024:
            frame = encode(tool_error('DeckLab control tool result exceeded the service limit'))
        with self.writer:
            if not self.closed.is_set():
                try:
                    remaining = memoryview(frame)
                    while remaining:
                        remaining = remaining[target.write(remaining):]
                except (OSError, ValueError):
                    self.closed.set()

    def close(self):
        self.closed.set()
        if self.thread is not None:
            self.thread.join(timeout=2)
