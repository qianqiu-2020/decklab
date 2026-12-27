"""Exercise the installed Web and HTTPS MCP image import paths in an isolated station."""
from hashlib import sha256
import json
from pathlib import Path
import ssl
import time
from urllib.error import HTTPError
from urllib.parse import urlencode
from urllib.request import HTTPSHandler, ProxyHandler, Request, build_opener
from zipfile import ZipFile


SOURCE_ROUTE = '/api/image-workspace'
SOURCE_TOOLS = {'list_controller_image_sources', 'import_controller_image', 'list_image_workspace'}


def check(url, owner_token, ca_pem, fixture, *, static_dir=Path('/usr/lib/decklab/static')):
    """Use one disposable controller directory visible to the installed collector."""
    fixture = Path(fixture)
    directory = fixture / 'extracted'
    directory.mkdir(mode=0o755)
    (directory / 'fastboot.yaml').write_text('version: 1.0\nsupport: [k3]\nactions: []\n')
    (directory / 'partition_universal.json').write_text('{"format":"gpt","partitions":[]}\n')
    archive = fixture / 'image.zip'
    with ZipFile(archive, 'w') as bundle:
        for path in sorted(directory.iterdir()):
            bundle.write(path, path.name)
    trust = ssl.create_default_context(cadata=ca_pem)
    opener = build_opener(ProxyHandler({}), HTTPSHandler(context=trust))

    def request(route, payload=None, bearer=owner_token, protocol=None):
        headers = {'Authorization': 'Bearer ' + bearer, 'Accept': 'application/json, text/event-stream'}
        if protocol is not None:
            headers['MCP-Protocol-Version'] = protocol
        if payload is not None:
            headers['Content-Type'] = 'application/json'
        message = Request(url + route, json.dumps(payload).encode() if payload is not None else None, headers)
        try:
            response = opener.open(message, timeout=5)
        except HTTPError as error:
            response = error
        with response:
            content_type = response.headers.get_content_type()
            body = response.read(2 * 1024 ** 2 + 1)
            assert len(body) <= 2 * 1024 ** 2, 'fixture response exceeds the size limit'
            if content_type == 'application/json' and body:
                value = json.loads(body)
            elif content_type == 'text/event-stream':
                frames = [json.loads(line[5:].strip()) for line in body.decode().splitlines() if line.startswith('data:')]
                value = next((item for item in frames if item.get('id') == payload.get('id')), None)
            else:
                value = body
            return response.code, value

    def rpc(method, params=None, bearer=owner_token, protocol='2025-11-25'):
        payload = {'jsonrpc': '2.0', 'id': 1, 'method': method}
        if params is not None:
            payload['params'] = params
        status, reply = request('/mcp', payload, bearer, protocol)
        assert status == 200 and reply.get('id') == 1 and 'result' in reply, f'MCP request failed: {method} ({status})'
        return reply['result']

    initialized = rpc('initialize', {'protocolVersion': '2025-11-25', 'capabilities': {},
                                    'clientInfo': {'name': 'installed-image-check', 'version': '1'}})
    version = initialized['protocolVersion']
    assert request('/mcp', {'jsonrpc': '2.0', 'method': 'notifications/initialized'}, protocol=version)[0] in (200, 202, 204)

    def tool(name, **arguments):
        result = rpc('tools/call', {'name': name, 'arguments': arguments}, protocol=version)
        assert not result.get('isError'), f'fixture tool failed: {name}'
        return result['structuredContent']

    def complete(task_id):
        until = time.monotonic() + 20
        while time.monotonic() < until:
            status, reply = request('/api/task?' + urlencode({'id': task_id}))
            assert status == 200
            task = reply['task']
            if task['state'] not in ('queued', 'running'):
                assert task['state'] == 'completed', f'controller image import finished as {task["state"]}'
                return task['result']['artifact']
            time.sleep(.1)
        raise AssertionError('controller image import did not finish')

    assert SOURCE_TOOLS <= {row['name'] for row in rpc('tools/list', protocol=version)['tools']}
    status, issued = request('/api/agent-share', {'scope': 'all'})
    assert status == 200
    try:
        scoped = rpc('tools/list', bearer=issued['token'], protocol=version)
        assert SOURCE_TOOLS.isdisjoint(row['name'] for row in scoped['tools'])
    finally:
        assert request('/api/agent-revoke', {'id': issued['grant']['id']})[0] == 200

    status, script = request('/static/app.js')
    assert status == 200 and b'import-status' in script
    assert script == (static_dir / 'app.js').read_bytes()
    status, directory_listing = request(SOURCE_ROUTE, {'action': 'directories', 'directory': str(fixture)})
    assert status == 200 and directory_listing == tool('list_controller_image_sources', directory=str(fixture))

    selection = {'path': str(directory), 'request_id': 'installed-image-directory'}
    status, submitted = request(SOURCE_ROUTE, {'action': 'import', **selection})
    assert status == 202
    task = submitted['task']
    assert tool('import_controller_image', **selection)['task']['id'] == task['id']
    status, original = request(SOURCE_ROUTE, {'action': 'import-status', **selection})
    assert status == 200 and original['task']['id'] == task['id']
    artifact = complete(task['id'])
    assert artifact['directory']
    workspace = tool('list_image_workspace', artifact_id=artifact['id'])
    assert {row['name'] for row in workspace['files']} == {item.name for item in directory.iterdir()}

    submitted = tool('import_controller_image', path=str(archive), request_id='installed-image-archive',
                     archive_only=True)
    status, original = request(SOURCE_ROUTE, {'action': 'import-status', 'path': str(archive),
        'request_id': 'installed-image-archive', 'archive_only': True})
    assert status == 200 and original['task']['id'] == submitted['task']['id']
    artifact = complete(submitted['task']['id'])
    assert artifact['sha256'] == sha256(archive.read_bytes()).hexdigest()
    print('PASS: installed HTTPS MCP and Web share owner authorization, directory imports, task IDs and archive checksums', flush=True)
