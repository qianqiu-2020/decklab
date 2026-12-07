#!/usr/bin/env python3
"""Read-only workbench HTTPS acceptance from a remote computer."""
import argparse
from contextlib import contextmanager
from datetime import datetime, timezone
import hashlib
import http.client
from ipaddress import ip_address
import json
from pathlib import Path
import socket
import ssl
import time
from urllib.parse import urlencode, urlsplit


MCP_VERSION = '2025-11-25'
READ_LIMIT = 8 * 1024 * 1024
RELAY_READ_TOOLS = {'list_devices', 'read_terminal', 'list_logs', 'read_boot', 'read_archive_log'}


class CheckError(Exception):
    pass


def require(condition, message):
    if not condition:
        raise CheckError(message)


def verify_upstream_challenge(status, header, body):
    require(status == 401, f'Upstream access returned HTTP {status}, expected 401')
    try:
        error = json.loads(body)
    except (UnicodeError, ValueError):
        error = None
    require(isinstance(error, dict) and error.get('code') == 'unauthorized'
            and header.startswith('Basic realm="decklab"'),
            'Upstream did not return the DeckLab credential challenge')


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
    def __init__(self, origin, ca_file=None, *, upstream=None, upstream_name=None):
        parts = urlsplit(origin)
        require(parts.scheme == 'https' and parts.hostname and parts.username is None
                and parts.password is None and parts.path in ('', '/') and not parts.query
                and not parts.fragment and parts.port != 0,
                'Station address must be a bare HTTPS origin')
        self.origin = origin.rstrip('/')
        self.host, self.port = parts.hostname, parts.port or 443
        self.upstream, self.upstream_name = upstream, upstream_name
        if upstream:
            require(ca_file and upstream_name, 'Upstream check requires its CA file and TLS name')
            self.context = ssl.SSLContext(ssl.PROTOCOL_TLS_CLIENT)
        else:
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
            if self.upstream:
                try:
                    transport = socket.create_connection(self.upstream, timeout=5)
                except OSError as error:
                    raise CheckError(f'Upstream TCP connection failed: {error}') from None
                with transport:
                    conn.sock = self.context.wrap_socket(transport, server_hostname=self.upstream_name)
            else:
                conn.connect()
            if self.leaf_sha256 is None:
                self.leaf_sha256 = hashlib.sha256(conn.sock.getpeercert(binary_form=True)).hexdigest()
            conn.request('GET' if body is None else 'POST', path, body=body, headers=headers)
            with conn.getresponse() as response:
                yield response
        finally:
            conn.close()

    def credential_challenge(self, extra_headers=()):
        with self.request('/api/access', extra_headers=extra_headers) as response:
            body = response.read(8193)
            require(len(body) <= 8192, 'Upstream authentication response exceeded the probe limit')
            verify_upstream_challenge(response.status, response.getheader('WWW-Authenticate', ''), body)

    def upstream_access(self):
        self.credential_challenge({'Host': urlsplit(self.origin).netloc, 'X-Forwarded-Proto': 'https'})

    def external_challenge(self):
        try:
            self.credential_challenge()
        except CheckError as challenge_error:
            health = None
            try:
                with self.request('/healthz') as response:
                    if response.status == 200 and response.headers.get_content_type() == 'application/json':
                        body = response.read(4097)
                        if len(body) <= 4096:
                            health = json.loads(body)
            except (OSError, ValueError, http.client.HTTPException):
                pass
            if isinstance(health, dict) and health.get('service') == 'decklab-fleet':
                raise CheckError('This HTTPS origin serves the DeckLab scheduling center. Use the station HTTPS address.') from None
            raise challenge_error from None

    def access(self, owner, *, read_only_relay=False):
        # A valid organization certificate also covers an origin routed to Fleet.
        self.external_challenge()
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
            if not read_only_relay:
                require(read_json(response).get('code') == 'forbidden', 'Remote owner installer denial was incomplete')
        return access.get('version')

    def scoped_board(self, device_token, serial, *, read_only_relay=False):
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
        identifier = 2
        if read_only_relay:
            names, seen, params = set(), set(), {}
            for identifier in range(2, 18):
                catalog = rpc('tools/list', params, identifier)
                tools = catalog.get('tools')
                require(isinstance(tools, list) and all(isinstance(tool, dict)
                        and isinstance(tool.get('name'), str) for tool in tools), 'Invalid relay MCP catalog')
                names.update(tool['name'] for tool in tools)
                require(names <= RELAY_READ_TOOLS, 'Relay exposed a tool outside the read-only catalog')
                cursor = catalog.get('nextCursor')
                if cursor is None:
                    break
                require(isinstance(cursor, str) and 0 < len(cursor) <= 2048 and cursor not in seen,
                        'Invalid relay MCP catalog cursor')
                seen.add(cursor)
                params = {'cursor': cursor}
            else:
                raise CheckError('Relay MCP catalog exceeded the probe page limit')
            require(names == RELAY_READ_TOOLS, 'Relay MCP catalog did not expose all workstation reads')
            identifier += 1
            # The empty arguments cannot carry a destination or terminal input.
            denied = {'jsonrpc': '2.0', 'id': identifier, 'method': 'tools/call',
                      'params': {'name': 'send_input', 'arguments': {}}}
            with self.request('/mcp', device_token, denied, headers) as response:
                require(response.status == 403, 'Relay did not reject the MCP input request')
            identifier += 1
        result = rpc('tools/call', {'name': 'list_devices', 'arguments': {}}, identifier)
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
    parser.add_argument('--owner-token-file', type=Path)
    parser.add_argument('--device-token-file', type=Path)
    parser.add_argument('--serial')
    parser.add_argument('--check-origin', action='store_true', help='Verify external TLS and the station credential challenge without credentials')
    parser.add_argument('--read-only-relay', action='store_true', help='Check an outbound read-only relay')
    parser.add_argument('--ca-file', type=Path, help='Client CA PEM, or the pinned upstream CA in upstream mode')
    parser.add_argument('--upstream-ip', type=ip_address, help='Station address as reached by the gateway')
    parser.add_argument('--upstream-port', type=int, help='Native station HTTPS port (default: 8444)')
    parser.add_argument('--upstream-name', help='Station certificate name checked by the gateway')
    args = parser.parse_args()
    credentials = (args.owner_token_file, args.device_token_file, args.serial)
    if args.check_origin and (any(credentials) or args.upstream_ip or args.upstream_name
                              or args.upstream_port is not None or args.read_only_relay):
        parser.error('--check-origin checks the external URL without credentials or upstream options')
    if args.upstream_ip:
        if args.read_only_relay:
            parser.error('--read-only-relay only applies to an external relay origin')
        if any(credentials) or not args.upstream_name or not args.ca_file:
            parser.error('upstream mode requires --upstream-name and --ca-file, and takes no credentials')
        port = 8444 if args.upstream_port is None else args.upstream_port
        if not 1 <= port <= 65535:
            parser.error('--upstream-port must be between 1 and 65535')
    elif not args.check_origin and (args.upstream_name or args.upstream_port is not None or not all(credentials)):
        parser.error('external mode requires --owner-token-file, --device-token-file and --serial')
    try:
        if args.upstream_ip:
            probe = StationProbe(args.origin, args.ca_file, upstream=(str(args.upstream_ip), port),
                                 upstream_name=args.upstream_name)
            probe.upstream_access()
            result = {'upstream_ip': str(args.upstream_ip), 'upstream_port': port,
                      'verified_name': args.upstream_name, 'upstream_http_status': 401}
        elif args.check_origin:
            probe = StationProbe(args.origin, args.ca_file)
            probe.external_challenge()
            result = {'external_http_status': 401, 'station_authentication_required': True}
        else:
            probe = StationProbe(args.origin, args.ca_file)
            owner = load_token(args.owner_token_file)
            device = load_token(args.device_token_file)
            version = probe.access(owner, read_only_relay=args.read_only_relay)
            key, protocol = probe.scoped_board(device, args.serial, read_only_relay=args.read_only_relay)
            probe.terminal(owner, key, args.serial)
            result = {'version': version, 'mcp_protocol': protocol, 'scoped_board': True,
                      'terminal_event': True, 'remote_install_denied': True}
            if args.read_only_relay:
                result.update(relay_mcp_read_only=True, relay_mcp_input_denied=True)
    except CheckError as error:
        parser.exit(1, f'{error}\n')
    except ssl.SSLCertVerificationError:
        parser.exit(1, 'Station certificate or hostname did not verify\n')
    except (ValueError, OSError, AttributeError, TypeError, http.client.HTTPException):
        parser.exit(1, 'Station request failed or returned invalid data\n')
    print(json.dumps({'origin': probe.origin, 'observed_at': datetime.now(timezone.utc).isoformat(),
                      'leaf_sha256': probe.leaf_sha256, **result}))


if __name__ == '__main__':
    main()
