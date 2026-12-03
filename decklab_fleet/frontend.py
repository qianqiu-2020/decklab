"""The fleet dashboard and its stateless Streamable HTTP MCP endpoint."""
import base64
import binascii
import json
from importlib.resources import files

from . import __version__
from .store import FleetError

PACKAGE = files('decklab_fleet')
UI = PACKAGE.joinpath('ui')
PREACT = PACKAGE.parent.joinpath('vendor', 'preact')
ASSETS = {'/': (UI.joinpath('index.html'), 'text/html; charset=utf-8'),
          '/ui/app.js': (UI.joinpath('app.js'), 'text/javascript; charset=utf-8'),
          '/ui/style.css': (UI.joinpath('style.css'), 'text/css; charset=utf-8'),
          '/ui/preact.umd.js': (PREACT.joinpath('preact.umd.js'), 'text/javascript; charset=utf-8'),
          '/ui/preact-license.txt': (PREACT.joinpath('LICENSE'), 'text/plain; charset=utf-8')}
LEGACY_PROTOCOLS = ('2025-03-26', '2025-06-18', '2025-11-25')
MODERN_PROTOCOL = '2026-07-28'


def handle_frontend(handler, method, path):
    if path not in ASSETS:
        return handler.send_error(404)
    if method not in ('GET', 'HEAD'):
        return empty_response(handler, 405, 'GET, HEAD')
    resource, media_type = ASSETS[path]
    content = resource.read_bytes()
    handler.send_response(200)
    handler.send_header('Content-Type', media_type)
    handler.send_header('Content-Length', str(len(content)))
    handler.send_header('Cache-Control', 'no-store')
    handler.send_header('Referrer-Policy', 'no-referrer')
    handler.send_header('X-Content-Type-Options', 'nosniff')
    handler.send_header('Content-Security-Policy', "default-src 'none'; script-src 'self'; style-src 'self'; "
                        "connect-src 'self'; base-uri 'none'; frame-ancestors 'none'; form-action 'none'")
    handler.end_headers()
    if method == 'GET':
        handler.wfile.write(content)


def empty_response(handler, status, allow=None):
    handler.send_response(status)
    if allow:
        handler.send_header('Allow', allow)
    handler.send_header('Content-Length', '0')
    handler.end_headers()


def string(description):
    return {'type': 'string', 'minLength': 1, 'description': description}


REQUEST = string('Stable request ID. Reuse it for the same attempt.')
ALLOCATION = string('Allocation ID returned by the fleet.')
SESSION = string('Session ID returned by the node.')
TTL = {'type': 'integer', 'minimum': 30, 'maximum': 3600, 'description': 'Requested lease duration in seconds.'}


def tool(description, properties=None, required=()):
    return {'description': description, 'inputSchema': {'type': 'object', 'properties': properties or {},
            'required': list(required), 'additionalProperties': False}}


TOOLS = {
    'list_nodes': tool('List the registered nodes visible to this project, including nodes with no shared devices.'),
    'list_resources': tool('List resources shared with this project, their capabilities and availability.'),
    'list_allocations': tool('List resource requests and confirmed leases belonging to this project.'),
    'request_allocation': tool('Queue a resource request. Wait for node confirmation before submitting operations.',
        {'request_id': REQUEST, 'model': string('Board or server model.'), 'ttl': TTL,
         'capabilities': {'type': 'array', 'items': {'type': 'string'}, 'description': 'Required capabilities.'}},
        ['request_id']),
    'get_allocation': tool('Read the current state of a resource request or lease.',
        {'allocation_id': ALLOCATION}, ['allocation_id']),
    'list_operations': tool('List recent operation IDs and statuses for a resource request.',
        {'allocation_id': ALLOCATION}, ['allocation_id']),
    'get_operation': tool('Read the original operation and its node receipt by command ID.',
        {'allocation_id': ALLOCATION, 'command_id': string('Command ID returned when submitted.')},
        ['allocation_id', 'command_id']),
}

# Every operation is sent through FleetStore.command, including terminal reads.
# This keeps project scope, the original request IDs and node receipts identical to REST.
OPERATIONS = {
    'renew_allocation': ('renew', 'Renew the lease before it expires.', {'ttl': TTL}, ['ttl']),
    'release_allocation': ('release', 'Cancel a queued request or ask the node to release its lease.', {}, []),
    'get_flash_capabilities': ('flash-capabilities', 'Inspect available images and flash binding for the allocated board.', {}, []),
    'select_flash': ('flash-selection', 'Preview a selection on the original waiting flash task. After reviewing the plan, '
                     'confirm it with its layout digest and plan ID.', {
        'task_id': string('Original flash task ID.'), 'layout_digest': string('Current layout digest from the task.'),
        'preview': {'type': 'boolean', 'description': 'True to preview. False to confirm the reviewed plan.'},
        'selections': {'type': 'array', 'items': {'type': 'object'}, 'description': 'Partition selections for preview.'},
        'plan_id': string('Reviewed plan ID for confirmation.')}, ['task_id', 'layout_digest', 'preview']),
    'start_task': ('task-start', 'Submit an authorized task on the allocated resource.',
                   {'kind': string('Task kind supported by the node.'), 'params': {'type': 'object'}}, ['kind']),
    'get_task': ('task-get', 'Read a previously submitted task on this allocation.',
                 {'task_id': string('Original node task ID.')}, ['task_id']),
    'open_terminal': ('terminal-open', 'Open a shared terminal on the allocated resource.',
                      {'channel': {'type': 'string', 'enum': ['serial', 'ssh', 'adb']}}, ['channel']),
    'read_terminal': ('terminal-read', 'Read terminal output from a prior cursor.',
                      {'session_id': SESSION, 'offset': {'type': 'integer', 'minimum': 0}}, ['session_id']),
    'write_terminal': ('terminal-write', 'Send the exact input to a shared terminal. Do not replay unknown writes.',
                       {'session_id': SESSION, 'text': string('Exact input, including any newline.')},
                       ['session_id', 'text']),
    'close_terminal': ('terminal-close', 'Close the selected terminal session.', {'session_id': SESSION},
                       ['session_id']),
}
for name, (kind, description, fields, required) in OPERATIONS.items():
    TOOLS[name] = tool(description + ' Query get_operation with the returned command ID.',
                       {'allocation_id': ALLOCATION, 'request_id': REQUEST, **fields},
                       ['allocation_id', 'request_id', *required])


def call(store, token, name, args):
    if name == 'list_nodes':
        return store.nodes(token)
    if name == 'list_resources':
        return store.resources(token)
    if name == 'list_allocations':
        return store.allocations(token)
    if name == 'request_allocation':
        return store.allocate(token, args)
    if name == 'get_allocation':
        return store.allocation(token, args['allocation_id'])
    if name == 'list_operations':
        return store.commands(token, args['allocation_id'])
    if name == 'get_operation':
        return store.result(token, args['allocation_id'], args['command_id'])
    command = {'kind': OPERATIONS[name][0], 'request_id': args['request_id'],
               'args': {k: v for k, v in args.items() if k not in ('allocation_id', 'request_id')}}
    return store.command(token, args['allocation_id'], command)


def valid_arguments(schema, args):
    if not isinstance(args, dict) or set(args) - schema['properties'].keys() or not set(schema['required']) <= args.keys():
        return False
    types = {'string': str, 'array': list, 'integer': int, 'object': dict, 'boolean': bool}
    for key, value in args.items():
        spec = schema['properties'][key]
        if type(value) is not types[spec['type']]:
            return False
        if 'enum' in spec and value not in spec['enum']:
            return False
        if 'minimum' in spec and value < spec['minimum'] or 'maximum' in spec and value > spec['maximum']:
            return False
        if 'minLength' in spec and len(value) < spec['minLength']:
            return False
        if spec['type'] == 'array' and not all(type(item) is types[spec['items']['type']] for item in value):
            return False
    return True


def handle_mcp(handler, method, path):
    store = handler.server.store
    token = handler.token()
    store.project(token)
    if method != 'POST':
        return empty_response(handler, 405, 'POST')
    if handler.headers.get_content_type() != 'application/json':
        return handler.json_response(415, {'error': 'expected-application-json'})
    accepted = {part.split(';', 1)[0].strip() for part in handler.headers.get('Accept', '').split(',')}
    if not {'application/json', 'text/event-stream'} <= accepted:
        return handler.json_response(406, {'error': 'expected-mcp-accept-types'})
    version = handler.headers.get('MCP-Protocol-Version')
    try:
        message = handler.body()
    except FleetError as exc:
        if exc.code != 'invalid-json':
            raise
        return handler.json_response(400, {'jsonrpc': '2.0', 'id': None,
                                     'error': {'code': -32700, 'message': 'Invalid JSON message'}})
    identifier = message.get('id')
    base = {'jsonrpc': '2.0', 'id': identifier if type(identifier) in (int, str) else None}

    def error(code, description, status=200):
        return handler.json_response(status, dict(base, error={'code': code, 'message': description}))

    operation = message.get('method')
    params = message.get('params', {})
    if message.get('jsonrpc') != '2.0' or not isinstance(operation, str):
        return error(-32600, 'Invalid JSON-RPC request', 400)
    if 'id' not in message and operation.startswith('notifications/'):
        return empty_response(handler, 202)
    if type(identifier) not in (str, int):
        return error(-32600, 'A request ID is required', 400)
    if not isinstance(params, dict):
        return error(-32602, 'Expected object parameters')
    modern = version == MODERN_PROTOCOL
    if version and version not in (*LEGACY_PROTOCOLS, MODERN_PROTOCOL):
        return handler.json_response(400, dict(base, error={'code': -32022, 'message': 'Unsupported protocol version',
            'data': {'supported': [MODERN_PROTOCOL, *reversed(LEGACY_PROTOCOLS)], 'requested': version}}))
    meta = params.get('_meta', {})
    if not isinstance(meta, dict):
        return error(-32602, 'Invalid request metadata')
    body_version = meta.get('io.modelcontextprotocol/protocolVersion')
    if body_version and body_version != version:
        return error(-32020, 'Protocol header and body differ', 400)
    if modern:
        if (body_version != version or handler.headers.get_all('Mcp-Method') != [operation]
                or len(handler.headers.get_all('Mcp-Protocol-Version', [])) != 1):
            return error(-32020, 'Missing or inconsistent MCP request headers', 400)
        if operation == 'tools/call':
            names = handler.headers.get_all('Mcp-Name', [])
            name = names[0] if len(names) == 1 else None
            if name and name.startswith('=?base64?') and name.endswith('?='):
                try:
                    name = base64.b64decode(name[len('=?base64?'):-2], validate=True).decode()
                except (ValueError, binascii.Error):
                    name = None
            if name is None or name != params.get('name'):
                return error(-32020, 'Missing or inconsistent Mcp-Name', 400)
        if not isinstance(meta.get('io.modelcontextprotocol/clientCapabilities'), dict):
            return error(-32602, 'Missing client capabilities', 400)
    if modern and operation == 'server/discover':
        result = {'supportedVersions': [MODERN_PROTOCOL], 'capabilities': {'tools': {}}}
    elif not modern and operation == 'initialize':
        requested = params.get('protocolVersion')
        if not isinstance(requested, str):
            return error(-32602, 'Expected protocolVersion')
        result = {'protocolVersion': requested if requested in LEGACY_PROTOCOLS else LEGACY_PROTOCOLS[-1],
                  'capabilities': {'tools': {}}, 'serverInfo': {'name': 'DeckLab Fleet', 'version': __version__}}
    elif not modern and operation == 'ping':
        result = {}
    elif operation == 'tools/list':
        result = {'tools': [{'name': name, **definition} for name, definition in TOOLS.items()]}
    elif operation == 'tools/call':
        name = params.get('name')
        args = params.get('arguments', {})
        if not isinstance(name, str) or name not in TOOLS:
            return error(-32602, 'Unknown tool')
        if not valid_arguments(TOOLS[name]['inputSchema'], args):
            return error(-32602, 'Invalid tool arguments')
        try:
            value = call(store, token, name, args)
        except FleetError as exc:
            if exc.status in (401, 403):
                raise
            result = {'isError': True, 'content': [{'type': 'text', 'text': exc.code}]}
        else:
            result = {'structuredContent': value, 'content': [{'type': 'text',
                      'text': json.dumps(value, ensure_ascii=False, separators=(',', ':'))}]}
    else:
        return error(-32601, 'Method not found')
    if modern:
        result['resultType'] = 'complete'
        if operation in ('server/discover', 'tools/list'):
            result.update(ttlMs=0, cacheScope='private')
    return handler.json_response(200, dict(base, result=result))
