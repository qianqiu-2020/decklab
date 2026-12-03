#!/usr/bin/env python3
"""Read-only workbench HTTPS acceptance from a remote computer."""
import argparse
from contextlib import contextmanager
from datetime import datetime, timezone
import hashlib
import http.client
import json
from pathlib import Path
import ssl
import time
from urllib.parse import urlencode, urlsplit


MCP_VERSION = '2025-11-25'
READ_LIMIT = 8 * 1024 * 1024


class CheckError(Exception):
    pass


def require(condition, message):
    if not condition:
        raise CheckError(message)


def load_token(path):
    token = path.read_text(encoding='utf-8').strip()
    require(token and all('!' <= char <= '~' for char in token),
            'Credential file must contain one token')
    return token


def read_json(response):
    raw = response.read(READ_LIMIT + 1)
    require(len(raw) <= READ_LIMIT, 'JSON response exceeded the probe limit')
    return json.loads(raw) if raw else {}


def read_events(response):
    remaining, data = READ_LIMIT, []
    deadline = time.monotonic() + 12
    while remaining and time.monotonic() < deadline:
        line = response.readline(remaining + 1)
        if not line or len(line) > remaining:
            return
        remaining -= len(line)
        line = line.rstrip(b'\r\n')
        if line.startswith(b'data:'):
            data.append(line[5:].lstrip(b' '))
        elif not line and data:
            yield json.loads(b'\n'.join(data))
            data.clear()


class StationProbe:
    def __init__(self, origin, ca_file=None):
        parts = urlsplit(origin)
        require(parts.scheme == 'https' and parts.hostname and parts.username is None
                and parts.password is None and parts.path in ('', '/') and not parts.query
                and not parts.fragment and parts.port != 0,
                'Station address must be a bare HTTPS origin')
        self.origin = origin.rstrip('/')
        self.host, self.port = parts.hostname, parts.port or 443
        self.context = ssl.create_default_context()
        if ca_file is not None:
            self.context.load_verify_locations(cafile=ca_file)
        self.leaf_sha256 = None

    @contextmanager
    def request(self, path, token=None, payload=None, extra_headers=()):
        headers = {'Origin': self.origin, **dict(extra_headers)}
        if token is not None:
            headers['Authorization'] = 'Bearer ' + token
        body = None
        if payload is not None:
            headers['Content-Type'] = 'application/json'
            body = json.dumps(payload).encode('utf-8')
        conn = http.client.HTTPSConnection(self.host, self.port, context=self.context, timeout=12)
        try:
            conn.connect()
            if self.leaf_sha256 is None:
                self.leaf_sha256 = hashlib.sha256(conn.sock.getpeercert(binary_form=True)).hexdigest()
            conn.request('GET' if body is None else 'POST', path, body=body, headers=headers)
            with conn.getresponse() as response:
                yield response
        finally:
            conn.close()

    def access(self, owner):
        with self.request('/api/access', owner) as response:
            require(response.status == 200, f'Station access API returned HTTP {response.status}')
            access = read_json(response)
        require(access.get('public_origin') == self.origin and access.get('share_host_allowed') is True,
                'Station public origin or Host allowlist does not match the HTTPS address')
        require(access.get('mcp_enabled') is True and access.get('mcp_url') == '/mcp',
                'Station MCP is not ready at /mcp')
        require(access.get('open_access') is False, 'Station gateway must use a configured Web owner credential')
        require(isinstance(access.get('version'), str) and access['version'], 'Station access API must report its version')
        # Empty JSON cannot select an installer even if the admission rule regresses.
        with self.request('/api/update-install', owner, {}) as response:
            require(response.status == 403, f'Remote owner installer request returned HTTP {response.status}, expected 403')
        return access.get('version')

    def scoped_board(self, device_token, serial):
        headers = {'Accept': 'application/json, text/event-stream'}

        def rpc(method, params, identifier=None):
            query = {'jsonrpc': '2.0', 'method': method, 'params': params}
            if identifier is not None:
                query['id'] = identifier
            with self.request('/mcp', device_token, query, headers) as response:
                session = response.getheader('Mcp-Session-Id')
                if session:
                    headers['Mcp-Session-Id'] = session
                if identifier is None:
                    require(response.status in (200, 202, 204), 'MCP rejected client initialization')
                    return None
                require(response.status == 200, f'MCP {method} returned HTTP {response.status}')
                if response.headers.get_content_type() == 'text/event-stream':
                    result = next((row for row in read_events(response) if row.get('id') == identifier), {})
                else:
                    result = read_json(response)
            require(result.get('jsonrpc') == '2.0' and result.get('id') == identifier and 'result' in result,
                    f'MCP {method} failed')
            return result['result']

        with self.request('/mcp', payload={'jsonrpc': '2.0', 'id': 0, 'method': 'tools/list'}) as response:
            require(response.status == 401, 'Anonymous MCP did not require a credential')
        ready = rpc('initialize', {'protocolVersion': MCP_VERSION, 'capabilities': {},
                                    'clientInfo': {'name': 'decklab-station-https-check', 'version': '1'}}, 1)
        protocol = ready.get('protocolVersion')
        require(isinstance(protocol, str) and protocol.isascii() and protocol,
                'MCP did not negotiate a protocol version')
        headers['MCP-Protocol-Version'] = protocol
        rpc('notifications/initialized', {})
        result = rpc('tools/call', {'name': 'list_devices', 'arguments': {}}, 2)
        devices = (result.get('structuredContent') or {}).get('devices')
        require(not result.get('isError') and isinstance(devices, list) and len(devices) == 1,
                'MCP device grant did not expose exactly one board')
        board = devices[0]
        require(board.get('serial') == serial and board.get('alive') is True and board.get('key'),
                'MCP did not return the expected online board')
        return board['key'], protocol

    def terminal(self, owner, key, serial):
        path = '/api/session-events?' + urlencode({'key': key, 'serial': serial, 'sid': 'serial', 'off': 0})
        with self.request(path, owner) as response:
            require(response.status == 200 and response.headers.get_content_type() == 'text/event-stream',
                    'Terminal event stream did not open through the gateway')
            event = next(read_events(response), {})
        require(event.get('key') == key and event.get('sid') == 'serial' and type(event.get('off')) is int,
                'Terminal stream did not deliver a board event through the gateway')


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('origin')
    parser.add_argument('--owner-token-file', type=Path, required=True)
    parser.add_argument('--device-token-file', type=Path, required=True)
    parser.add_argument('--serial', required=True)
    parser.add_argument('--ca-file', type=Path, help='Optional organization client CA PEM')
    args = parser.parse_args()
    try:
        probe = StationProbe(args.origin, args.ca_file)
        owner = load_token(args.owner_token_file)
        device = load_token(args.device_token_file)
        version = probe.access(owner)
        key, protocol = probe.scoped_board(device, args.serial)
        probe.terminal(owner, key, args.serial)
    except CheckError as error:
        parser.exit(1, f'{error}\n')
    except ssl.SSLCertVerificationError:
        parser.exit(1, 'Station certificate or hostname did not verify\n')
    except (ValueError, OSError, AttributeError, TypeError, http.client.HTTPException):
        parser.exit(1, 'Station request failed or returned invalid data\n')
    print(json.dumps({'origin': probe.origin, 'version': version,
                      'observed_at': datetime.now(timezone.utc).isoformat(),
                      'leaf_sha256': probe.leaf_sha256, 'mcp_protocol': protocol,
                      'scoped_board': True, 'terminal_event': True, 'remote_install_denied': True}))


if __name__ == '__main__':
    main()
