"""Time the first verified Web and MCP archive reads inside an installation fixture."""
import argparse
import hashlib
import http.client
import ipaddress
import json
from pathlib import Path
import sys
import time
from urllib.parse import urlencode, urlsplit


PROTOCOL = '2025-11-25'
MAX_RESPONSE = 8 * 1024 * 1024


class CheckFailed(Exception):
    """Contains only fixed diagnostics suitable for the benchmark report."""


def loopback_endpoint(url):
    parts = urlsplit(url)
    if (parts.scheme != 'http' or not parts.hostname or parts.username is not None
            or parts.password is not None or parts.query or parts.fragment or parts.path not in ('', '/')):
        raise CheckFailed('expected a loopback HTTP base URL')
    host = '127.0.0.1' if parts.hostname == 'localhost' else parts.hostname
    if not ipaddress.ip_address(host).is_loopback:
        raise CheckFailed('expected a loopback HTTP base URL')
    return host, parts.port or 80


def read_event(response, identifier):
    # Some workers keep streaming notifications after sending the requested result.
    remaining = MAX_RESPONSE
    data = []
    while remaining:
        raw = response.readline(remaining + 1)
        if not raw or len(raw) > remaining:
            break
        remaining -= len(raw)
        line = raw.rstrip(b'\r\n')
        if line.startswith(b'data:'):
            data.append(line[5:].lstrip(b' '))
        elif not line and data:
            event = json.loads(b'\n'.join(data))
            if event.get('id') == identifier:
                return event
            data.clear()
    raise CheckFailed('MCP event stream ended without the requested response')


def check(config):
    return check_at_endpoint(config, loopback_endpoint(config['url']))


def check_at_endpoint(config, endpoint, *, phases=None):
    """Read via the installed Web; the caller supplies a trusted fixture endpoint."""
    owner = config['owner']

    def record_phase(name):
        if phases is not None:
            phases[name] = time.monotonic_ns()

    def request(path, token, payload=None, headers=None):
        conn = http.client.HTTPConnection(*endpoint, timeout=10)
        try:
            conn.request('GET' if payload is None else 'POST', path,
                         body=json.dumps(payload).encode() if payload is not None else None,
                         headers={'Authorization': 'Bearer ' + token, 'Content-Type': 'application/json',
                                  'Accept': 'application/json, text/event-stream', **(headers or {})})
            response = conn.getresponse()
            if response.status not in (200, 202, 204):
                if path == '/api/devices' and response.status in (502, 503):
                    raise ConnectionError()
                raise CheckFailed(f'Web returned HTTP {response.status} on {path.partition("?")[0]}')
            if response.headers.get_content_type() == 'text/event-stream' and payload and 'id' in payload:
                value = read_event(response, payload['id'])
            else:
                raw = response.read(MAX_RESPONSE + 1)
                if len(raw) > MAX_RESPONSE:
                    raise CheckFailed('response exceeds benchmark bounds')
                value = json.loads(raw) if raw else {}
            return value, response.headers
        finally:
            conn.close()

    def confirm_device(data):
        matches = [row for row in data['devices'] if row['key'] == config['key']]
        if (len(matches) != 1 or matches[0].get('alive') is not True
                or matches[0].get('serial') != config['serial']
                or matches[0].get('connection_id') != config['connection_id']):
            raise CheckFailed('device identity or connection changed')

    def confirm_archive(data):
        anchor = config['anchor']
        if (data.get('key') != config['key'] or data.get('file') != config['archive']
                or data.get('focus') != anchor):
            raise CheckFailed('archive identity or focus changed')
        hits = [row for row in data['lines'] if row.get('off') == anchor]
        if len(hits) != 1:
            raise CheckFailed('expected exactly one matching archive line')
        raw = hits[0]['text'].encode('utf-8')
        if (not raw or len(raw) != config['utf8_bytes']
                or hashlib.sha256(raw).hexdigest() != config['sha256']):
            raise CheckFailed('archive content changed')
        return time.monotonic_ns()

    deadline = time.monotonic() + 40
    while True:
        try:
            devices, _ = request('/api/devices', owner)
            break
        except (ConnectionError, http.client.RemoteDisconnected):
            if time.monotonic() >= deadline:
                raise CheckFailed('installed Web did not start in time') from None
            time.sleep(0.05)
    confirm_device(devices)
    record_phase('web_device_verified')
    query = urlencode(dict(key=config['key'], serial=config['serial'], file=config['archive'],
                           view='lines', off=config['anchor']))
    archive, _ = request('/api/log?' + query, owner)
    web_ns = confirm_archive(archive)
    access, _ = request('/api/agent-share', owner, {'scope': 'device', 'serial': config['serial']})
    grant = access['grant']
    grant_id = grant['id']
    headers = {}

    def rpc(identifier, method, params):
        body = {'jsonrpc': '2.0', 'method': method, 'params': params}
        if identifier is not None:
            body['id'] = identifier
        reply, response_headers = request('/mcp', access['token'], body, headers)
        if identifier is None:
            return
        if reply.get('jsonrpc') != '2.0' or reply.get('id') != identifier or 'error' in reply:
            raise CheckFailed('MCP protocol request failed')
        session = response_headers.get('Mcp-Session-Id')
        if session:
            headers['Mcp-Session-Id'] = session
        return reply['result']

    def call_tool(identifier, name, arguments):
        result = rpc(identifier, 'tools/call', {'name': name, 'arguments': arguments})
        if result.get('isError'):
            raise CheckFailed('MCP archive benchmark tool failed')
        return result['structuredContent']

    try:
        if grant.get('scope') != 'device' or grant.get('serial') != config['serial']:
            raise CheckFailed('Web issued an unexpected grant scope')
        record_phase('mcp_grant_verified')
        initialized = rpc(1, 'initialize', {'protocolVersion': PROTOCOL, 'capabilities': {},
                                            'clientInfo': {'name': 'decklab-benchmark', 'version': '1'}})
        headers['MCP-Protocol-Version'] = initialized['protocolVersion']
        rpc(None, 'notifications/initialized', {})
        record_phase('mcp_initialized')
        confirm_device(call_tool(2, 'list_devices', {}))
        record_phase('mcp_device_verified')
        archive = call_tool(3, 'read_archive_log', {'device': config['key'], 'file': config['archive'],
                                                    'offset': config['anchor']})
        mcp_ns = confirm_archive(archive)
    finally:
        revoked, _ = request('/api/agent-revoke', owner, {'id': grant_id})
        if revoked.get('ok') is not True or revoked.get('id') != grant_id:
            raise CheckFailed('Web failed to revoke the temporary device grant')
    return {'web_ns': web_ns, 'mcp_ns': mcp_ns}


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('config', type=Path)
    args = parser.parse_args()
    try:
        times = check(json.loads(args.config.read_bytes()))
    except CheckFailed as error:
        sys.exit(str(error))
    except (ValueError, OSError, TypeError, AttributeError, KeyError, http.client.HTTPException):
        sys.exit('invalid benchmark configuration or unavailable service response')
    print(json.dumps(times))


if __name__ == '__main__':
    main()
