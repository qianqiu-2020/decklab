"""Restartable TCP/static control plane that proxies API calls to the collector."""
import argparse
import base64
import hmac
import hashlib
import http.client
import http.server
import ipaddress
from io import BytesIO
import json
from pathlib import Path
import os
import signal
import re
import secrets
import socket
import ssl
import sqlite3
import stat
import sys
import threading
import time
from http.cookies import SimpleCookie
from contextlib import closing
from functools import partial
from urllib.parse import parse_qsl, urlencode, urlparse, urlunparse

from .compat import BEARER_GRANT_PREFIXES, GRANT_PREFIXES, LegacyRequest
from .config import AUTH_TOKEN, BASE, SOCKET, STATIC, SETTINGS, LAUNCH_ENVIRONMENT, SHARE_SECONDS, read_ui_language
from .web_settings import SettingsError
from .settings_restart import activation_status, configure_control, reexecute
from .agent_grants import AgentGrantStore, GrantRevoked
from .access_identity import resolve as access_identity
from .collaboration import (BOARD_METADATA_WRITES, FASTBOOT_PRESET_ACTIONS, FASTBOOT_SEQUENCE_ACTIONS,
                            allows as collaboration_allows)
from .artifact_actions import body_limit
from .web_tls import https_listener
from .httpd import TERMINAL_STREAM_LIMIT, WebTCPServer, admit_terminal_stream
from .terminal_access import terminal_channel
from .network import ip_address, lan_hosts, station_https_origin, url_host
from . import __version__, browser_auth, maintainer_recovery, static_assets
from .version import installation_version
from .results import response as api_response
from .request_json import load_object
from .request_client import CLIENT_ID_HEADER, read_client_id, valid_client_id
from .mcp_host import MCPHost, MCPResponseSocket, local_control_url, mcp_remaining
from .fleet_web import fleet_registration, fleet_settings, maintenance_exchange
from .fleet_maintenance import COOKIE as FLEET_COOKIE, persisted_maintenance_allowed, station_grant
from .fleet_node_execution import FleetError
from .backend_link import BackendLink
from .station_queries import collector_grant_headers, device_maintainer, read_station_query, scoped_device_directory


# A Web component update ships this module without the collector modules, so
# it must not import decklab_core.port_history, which older stations lack.
# tests/test_port_history.py keeps this text equal to the collector's copy.
PORT_HISTORY_DENIED = '接口历史查询未授权'

VISUAL_CASE_ARCHIVE_READS = frozenset(('/api/visual-case-run', '/api/visual-case-screenshot',
                                      '/api/visual-case-replay'))
VISUAL_CASE_ROUTES = VISUAL_CASE_ARCHIVE_READS | {'/api/visual-case-catalog'}
VISUAL_CASE_DEFINITION = '/api/visual-case-definition'
AGENT_GET_ROUTES = VISUAL_CASE_ROUTES | {'/api/device-agent', '/api/device-agent/chats', '/api/device-agent/frame'}
AGENT_POST_ROUTES = frozenset(('/api/device-agent', '/api/device-agent/config', '/api/device-agent/runtime', '/api/device-agent/check',
                              '/api/device-agent/step',
                              '/api/board-agent', '/api/board-visual-test', '/api/visual-case-run', VISUAL_CASE_DEFINITION))


# Web-only updates on v1.19.184 cannot import the collector's new filters.
# test_web_component_imports keeps these rules in sync with collaboration.py.
def identification_batch(task):
    # Each batch slot has a separate USB inspection. Its internal request
    # includes the batch ID and slot, unlike an ordinary single-board reader.
    result, flash = task.get('result'), task.get('flash')
    if task.get('kind') == 'flash-inspect' and isinstance(flash, dict):
        parent, request = flash.get('parent_task_id'), task.get('request_id')
        return (isinstance(parent, str) and isinstance(request, str)
                and re.fullmatch(r'identify-usb-' + re.escape(parent) + r'-slot[0-3]', request) is not None)
    return (task.get('kind') == 'hardware-enter-download' and
            (isinstance(result, dict) and result.get('operation') == 'identify-batch'
             or isinstance(flash, dict) and isinstance(flash.get('identify_batch'), dict)))


def shared_task_page(fetch, limit, offset):
    """Older readers paginate before filtering. Count only visible rows, one page at a time."""
    rows, start = [], 0
    while True:
        page = fetch(start)
        for task in page:
            if identification_batch(task):
                continue
            if offset:
                offset -= 1
            else:
                rows.append(task)
                if len(rows) == limit:
                    return rows
        if len(page) < limit:
            return rows
        start += len(page)


def _visual_account_revision(path):
    """Identify an atomic file replacement without hashing the stored password."""
    try:
        stat = path.stat()
    except FileNotFoundError:
        return ''
    identity = (stat.st_dev, stat.st_ino, stat.st_mtime_ns, stat.st_ctime_ns)
    return hashlib.sha256(repr(identity).encode('ascii')).hexdigest()


def configured_agent_tokens(path, primary_token):
    if not path:
        return {}
    with open(path, 'rb') as source:
        raw = source.read(65537)
    if len(raw) > 65536:
        raise ValueError('agent token configuration exceeds 64 KiB')
    tokens = load_object(raw)
    if (tokens and not primary_token or any(
            not re.fullmatch(r'[A-Za-z0-9][A-Za-z0-9._/-]{0,79}', actor) or actor == 'web'
            or not isinstance(token, str) or len(token) < 32 or token == primary_token
            for actor, token in tokens.items()) or len(set(tokens.values())) != len(tokens)):
        raise ValueError('invalid agent token configuration')
    return tokens


class UnixHTTPConnection(http.client.HTTPConnection):
    def __init__(self, path, timeout=30):
        super().__init__('localhost', timeout=timeout)
        self.unix_path = path

    def connect(self):
        self.sock = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        self.sock.settimeout(self.timeout)
        self.sock.connect(self.unix_path)


def collector_connection(target, link=None, timeout=30):
    if link is not None:
        return link.connection(timeout)
    return (http.client.HTTPConnection(*target, timeout=timeout) if isinstance(target, tuple)
            else UnixHTTPConnection(target, timeout=timeout))


def control_collector_link(server, remote_link):
    return getattr(server, 'local_station_link', None) or remote_link


def mcp_station_query(server, route, token, owner):
    config = server.RequestHandlerClass
    grant = None
    if owner:
        authorized = (bool(config.auth_token) and not token.startswith(GRANT_PREFIXES)
                      and hmac.compare_digest(token.encode('utf-8'), config.auth_token.encode('utf-8')))
    else:
        grant = station_grant(server, config.grant_store, token, 'mcp')
        authorized = grant is not None
    if not authorized:
        return api_response(401, {'error': 'A current agent grant or HTTPS owner Bearer is required'})

    link = control_collector_link(server, config.collector_link)
    return read_station_query(partial(collector_connection, config.collector_socket, link),
                              route, grant, remote=bool(config.collector_link))


def station_mcp_host(server, **options):
    return MCPHost(local_control_url(server), station_reader=partial(mcp_station_query, server), **options)


def deliver_revocation(grant_store, connection_factory, grant):
    """Only an exact backend stop receipt clears the durable pending record."""
    generation = grant['revocation_generation']
    body = json.dumps({'actor': grant['actor'], 'revocation_generation': generation}).encode()
    connection = None
    try:
        connection = connection_factory(5)
        connection.request('POST', '/api/agent-revoke', body=body,
                           headers={'Content-Type': 'application/json'})
        response = connection.getresponse()
        raw = response.read(65537)
        if response.status != 200 or len(raw) > 65536:
            return False
        reply = load_object(raw)
        if (reply.get('actor') != grant['actor'] or type(reply.get('revocation_generation')) is not int
                or reply['revocation_generation'] != generation or reply.get('sessions_closed') is not True):
            return False
        grant_store.confirm_revocation(grant['id'], generation)
        return True
    except (OSError, http.client.HTTPException, ValueError, UnicodeError, sqlite3.Error):
        return False
    finally:
        if connection is not None:
            connection.close()


class RevocationReconciler:
    """Retry only durable, idempotent stop notifications, never device actions."""
    def __init__(self, grant_store, connection_factory, interval=2):
        self.grant_store, self.connection_factory, self.interval = grant_store, connection_factory, interval
        self._stop, self._wake, self._delivery = threading.Event(), threading.Event(), threading.Lock()
        self._thread = threading.Thread(target=self._run, name='agent-revocations', daemon=True)

    def start(self):
        self._thread.start()
        return self

    def reconcile(self, grant=None):
        with self._delivery:
            pending = [grant] if grant is not None else self.grant_store.pending_revocations()
            confirmed = True
            for row in pending:
                if self._stop.is_set():
                    return False
                confirmed = deliver_revocation(self.grant_store, self.connection_factory, row) and confirmed
            return confirmed

    def notify(self):
        self._wake.set()

    def _run(self):
        while not self._stop.is_set():
            try:
                self.reconcile()
            except (sqlite3.Error, OSError):
                pass  # The pending row remains durable; a later pass retries it.
            self._wake.wait(self.interval)
            self._wake.clear()

    def close(self):
        self._stop.set()
        self._wake.set()
        if self._thread.is_alive():
            self._thread.join()


def _mcp_authority(value):
    if not isinstance(value, str) or not re.fullmatch(
            r'(?:[a-z0-9.-]+|\[[a-f0-9:.]+\])(?::[0-9]+)?', value, re.I | re.ASCII):
        raise ValueError('invalid public MCP authority')
    parsed = urlparse('//' + value)
    if parsed.username or parsed.password or parsed.path or parsed.query or parsed.fragment or not parsed.hostname:
        raise ValueError('invalid public MCP authority')
    host, port = parsed.hostname.lower(), parsed.port
    try:
        ipaddress.ip_address(host)
    except ValueError:
        if not re.fullmatch(r'[a-z0-9](?:[a-z0-9.-]*[a-z0-9])?', host):
            raise ValueError('invalid public MCP hostname')
    if port is not None and not 1 <= port <= 65535:
        raise ValueError('invalid public MCP port')
    return host, port


MCP_METADATA_DEADLINE = 60
MCP_TOOL_DEADLINE = 3660
MCP_BODY_LIMIT = 65536


def _mcp_request(body):
    limit = 8 * 1024 * 1024
    try:
        request = load_object(body)
    except ValueError:
        return {}, limit
    params = request.get('params')
    if (request.get('method') == 'tools/call' and isinstance(params, dict)
            and params.get('name') == 'run_board_visual_test'):
        args = params.get('arguments')
        if isinstance(args, dict) and args.get('include_screenshot') is True:
            from .device_agent import SCREEN_LIMIT
            # The final frame and the set of input observations each have this
            # limit. MCP carries them in both structuredContent and text.
            return request, limit + 4 * SCREEN_LIMIT
    return request, limit


def _mcp_response(connection, deadline, limit):
    def response(sock, *args, **kwargs):
        return http.client.HTTPResponse(MCPResponseSocket(sock, deadline), *args, **kwargs)

    connection.response_class = response
    with closing(connection.getresponse()) as result:
        mcp_remaining(deadline)
        if (result.getheader('Content-Type') or '').partition(';')[0].strip().lower() == 'text/event-stream':
            return result, None
        # Buffer before forwarding so an oversized reply fails atomically.
        data = bytearray()
        while len(data) <= limit:
            chunk = result.read1(min(65536, limit + 1 - len(data)))
            mcp_remaining(deadline)
            if not chunk:
                # read1 leaves the outstanding Content-Length on premature EOF.
                if result.length:
                    raise http.client.IncompleteRead(data, result.length)
                break
            data.extend(chunk)
        return result, data


PUBLIC_ORIGIN = station_https_origin(os.environ.get('DECKLAB_PUBLIC_ORIGIN', ''))


def _public_https_authority(authority):
    if not PUBLIC_ORIGIN:
        return False
    # HTTP authorities may spell out the default HTTPS port.
    host, port = _mcp_authority(authority)
    expected = urlparse(PUBLIC_ORIGIN)
    return (host, port or 443) == (expected.hostname, expected.port or 443)


def _managed_https_origins(server):
    managed = getattr(server, 'managed_web_certificate', None)
    active = managed.active if managed else None
    return active['origins'] if active and active['expires'] > time.time() else ()


def station_public_origin(server):
    if PUBLIC_ORIGIN:
        return PUBLIC_ORIGIN
    origins = _managed_https_origins(server)
    for origin in origins:
        try:
            ip_address(urlparse(origin).hostname)
        except ValueError:
            return origin
    return next(iter(origins), '')


def public_mcp_host_allowed(server, authority):
    """Keep SDK DNS-rebinding protection at the public reverse-proxy boundary."""
    if server is None:
        return False
    try:
        requested = _mcp_authority(authority)
        if _public_https_authority(authority):
            return True
        for origin in _managed_https_origins(server):
            address = urlparse(origin)
            if (address.hostname, address.port or 443) == (requested[0], requested[1] or 443):
                return True
    except ValueError:
        return False
    bind, port = getattr(server, 'server_address', ('127.0.0.1', 8898))[:2]
    tls_port = getattr(server, 'https_port', port)
    tls_bind = getattr(server, 'organization_https_bind', None)
    if tls_bind and tls_bind not in ('0.0.0.0', '::') and requested[0] == tls_bind and (
            requested[1] == tls_port or requested[1] is None and tls_port == 443):
        return True
    ports = {port, tls_port}
    # Local launchers and the Go gateway address the exact listener. Checking
    # these names needs neither a reverse DNS lookup nor a LAN adapter scan.
    fixed_names = {'localhost', '127.0.0.1', '::1'}
    if bind not in ('0.0.0.0', '::', ''):
        fixed_names.add(bind.lower())
    if requested[0] in fixed_names and (requested[1] in ports or (
            requested[1] is None and ports.intersection((80, 443)))):
        return True
    checked_at = time.monotonic()
    allowed = getattr(server, '_mcp_public_hosts', None)
    if checked_at - getattr(server, '_mcp_public_hosts_at', checked_at) >= 5:
        allowed = None
    if allowed is None:
        names = fixed_names | {socket.gethostname().lower(), socket.getfqdn().lower()}
        try:
            names.update(item[4][0].lower() for item in socket.getaddrinfo(
                socket.gethostname(), None, socket.AF_UNSPEC, socket.SOCK_STREAM))
        except OSError:
            pass
        names.update(lan_hosts())
        allowed = {(name, p) for name in names if name for p in ports}
        for value in os.environ.get('DECKLAB_MCP_ALLOWED_HOSTS', '').split(','):
            value = value.strip()
            if not value:
                continue
            try:
                if value.endswith(':*'):
                    host, specified = _mcp_authority(value[:-2])
                    if specified is not None:
                        continue
                    allowed.add((host, '*'))
                else:
                    host, specified = _mcp_authority(value)
                    allowed.add((host, specified))
                    if specified in (80, 443):
                        allowed.add((host, None))
            except ValueError:
                continue  # Invalid configured names never broaden the policy.
        if ports.intersection((80, 443)):
            allowed.update((name, None) for name in names if name)
        server._mcp_public_hosts = frozenset(allowed)
        server._mcp_public_hosts_at = checked_at
    return requested in allowed or (requested[0], '*') in allowed


class ControlHandler(LegacyRequest, http.server.SimpleHTTPRequestHandler):
    server_version = 'decklab-control/' + __version__
    collector_socket = SOCKET
    collector_link = None
    agent_socket = None
    static_root = STATIC
    web_assets = None
    web_assets_enabled = False
    web_runtime = None
    web_runtime_supported = False
    auth_token = AUTH_TOKEN
    agent_tokens = {}
    grant_store = None
    require_login = False
    organization_https = False
    share_seconds = SHARE_SECONDS
    default_language = ''
    settings = None
    allowed_static = frozenset((
        '/static/app.js', '/static/i18n.js', '/static/ui-common.js', '/static/flashing.js', '/static/board-tests.js',
        '/static/serial-progress.js', '/static/root-ssh-policy.sh',
        '/static/app.css', '/static/decklab.svg', '/static/decklab.png', '/static/icons.svg', '/static/icons-LICENSE.txt',
        '/static/wiring/com260-header.png', '/static/wiring/pico-overview.png', '/static/wiring/pico-uart.png',
        '/static/wiring/muse-pi-pro.jpg', '/static/wiring/controller-slots.png',
        '/vendor/markdown-it/markdown-it.min.js', '/vendor/preact/preact.umd.js', '/vendor/xterm.js',
        '/vendor/xterm.css', '/vendor/addon-fit.js', '/vendor/ace/ace.js', '/vendor/ace/mode-json.js',
        '/vendor/ace/mode-yaml.js', '/vendor/ace/theme-github.js', '/vendor/ace/theme-tomorrow_night.js',
    ))
    try:
        _novnc_manifest = json.loads((Path(__file__).resolve().parents[1] / 'vendor/novnc/source.json').read_text())
        allowed_static |= frozenset('/vendor/novnc/' + name for name in _novnc_manifest['files']
            if name and not name.startswith('/') and '..' not in name.split('/') and '\\' not in name)
        allowed_static |= frozenset(('/vendor/novnc/source.json',))
    except (OSError, ValueError, KeyError, TypeError):
        pass  # Other services remain usable; packaging verifies the asset set.
    agent_denied_posts = frozenset(('/api/switch-mode', '/api/rescue', '/api/ssh-enable',
                                    '/api/probe-settings', '/api/flash-calibrate'))
    session_handoff_routes = frozenset(('/api/session-takeover', '/api/session-release'))

    def parse_request(self):
        if not super().parse_request():
            return False
        if self.organization_https:
            authority = self.headers.get('Host', '')
            origin = self.headers.get('Origin')
            if (not public_mcp_host_allowed(self.server, authority)
                    or len(self.headers.get_all('Host', [])) != 1
                    or len(self.headers.get_all('Origin', [])) > 1
                    or origin is not None and origin.lower() != 'https://' + authority.lower()
                    or self.command != 'GET' and self.headers.get('Sec-Fetch-Site') == 'cross-site'):
                self.close_connection = True
                if self.command == 'POST':
                    self._discard_denied_body(4096)
                self._json(403, {'error': 'Request does not match this HTTPS origin'})
                return False
        return True

    def guess_type(self, path):
        route = urlparse(self.path).path
        if route.startswith('/vendor/novnc/') and route.endswith('.js'):
            return 'text/javascript; charset=utf-8'
        if route == '/decklabctl.py':
            return 'text/x-python; charset=utf-8'
        return super().guess_type(path)

    def _json(self, code, payload):
        payload = api_response(code, payload).payload
        body = json.dumps(payload, ensure_ascii=False).encode()
        self.send_response(code)
        self.send_header('Content-Type', 'application/json; charset=utf-8')
        self.send_header('Content-Length', str(len(body)))
        self.send_header('Cache-Control', 'no-store')
        try:
            self.end_headers()
            self.wfile.write(body)
        except (ConnectionAbortedError, ConnectionResetError, BrokenPipeError):
            self.close_connection = True

    def _owner_authorized(self):
        return access_identity(self).owner

    def _authorized(self):
        return access_identity(self).kind != 'anonymous'

    def _agent_share_authorized(self):
        """Human browser collaborators may delegate board access to agents."""
        identity = access_identity(self)
        return bool(identity.owner or identity.member and identity.member['delegate']
                    or identity.kind == 'legacy-share' and not self.require_login)

    def _cookie_value(self, name, legacy=None):
        cookie = SimpleCookie()
        try:
            cookie.load(self.headers.get('Cookie', ''))
            session = cookie.get(name) or (cookie.get(legacy) if legacy else None)
        except Exception:
            session = None
        return session.value if session else ''

    def _share_cookie(self):
        name = self._share_cookie_name()
        return self._cookie_value(name, name.replace('decklab_', 'seriald_', 1))

    def _tls_cookie(self):
        return isinstance(getattr(self, 'connection', None), ssl.SSLSocket) or (
            self.headers.get('X-Forwarded-Proto') == 'https' and self._configured_https_proxy())

    def _admin_cookie_name(self):
        return 'decklab_tls_admin' if self._tls_cookie() else 'decklab_admin'

    def _initialize_admin_password(self, password):
        if self.settings is None:
            raise SettingsError('系统配置暂不可用', 503)
        with self.settings.guard:
            before = self.settings.snapshot(secrets=True)
            if self.auth_token or before['configuration']['environment']['AUTH_TOKEN']:
                raise SettingsError('管理员密码已经设置，请登录。', 409)
            self.settings.save({'version':1, 'environment':{'AUTH_TOKEN':password}, 'documents':{}}, before['revision'])
            ControlHandler.auth_token = type(self).auth_token = password
            if getattr(self.server, 'settings_restart_revision', None) == before['restart_revision']:
                active = self.settings.snapshot()
                self.server.settings_revision = active['revision']
                self.server.settings_restart_revision = active['restart_revision']

    def _browser_share_token(self):
        token = self._share_cookie()
        return token if token and self._valid_share(token) else ''

    def _browser_share(self):
        return bool(self._browser_share_token())

    def _browser_collaborator(self):
        if hasattr(self, '_collaboration'):
            return self._collaboration
        return self._current_collaborator()

    def _current_collaborator(self):
        return access_identity(self).member

    def _collaboration_denied(self, method, route):
        self._collaboration = member = self._current_collaborator()
        grant = self._agent_grant()
        if grant and grant.get('role'):
            if collaboration_allows(dict(grant, delegate=False), method, route, agent=True):
                return False
            if method == 'POST':
                self.close_connection = True
                self._discard_denied_body(min(body_limit(route), 32768))
            self._json(403, {'code':'collaboration-permission-required',
                             'error':'此操作超出当前 Agent 的角色权限'})
            return True
        named = (not self.headers.get('Authorization') and not self._owner_authorized()
                 and self._share_cookie().startswith('member-'))
        if not named or member is not None and collaboration_allows(member, method, route):
            return False
        self._json(403, {'code':'collaboration-permission-required',
                         'error':'当前分享权限不包含此操作。请联系工位管理员调整协作权限。'})
        return True

    def _collaborators(self, *, write=False):
        if not self._owner_authorized() or not self.grant_store or not self.auth_token:
            return self._json(403, {'error':'工位管理员可在启用访问密码后管理协作'})
        if not write:
            return self._json(200, {'members':self.grant_store.collaborators()})
        if self.headers.get('Sec-Fetch-Site') == 'cross-site':
            return self._json(403, {'error':'请在同一工位页面管理协作'})
        try:
            payload = self._small_json_body()
            action = payload.get('action')
            if action == 'invite':
                role = payload.get('role')
                token, member = self.grant_store.invite_collaborator(payload.get('name'), role,
                    payload.get('delegate', role in ('operator', 'maintainer')), payload.get('ttl', self.share_seconds))
                return self._json(201, {'path':'/share/' + token, 'member':member})
            if action in ('update', 'revoke'):
                if not self.grant_store.change_collaborator(payload.get('id'), name=payload.get('name'),
                        role=payload.get('role'), delegate=payload.get('delegate', False), revoke=action == 'revoke'):
                    return self._json(404, {'error':'邀请不存在或已失效'})
                return self._json(200, {'members':self.grant_store.collaborators()})
            raise ValueError('无效的协作操作')
        except (ValueError, UnicodeDecodeError) as error:
            return self._json(400, {'error':str(error)})

    def _agent_actor(self):
        identity = access_identity(self)
        return identity.actor if identity.kind == 'service-agent' else ''

    def _agent_grant(self):
        return access_identity(self).grant

    def _new_share(self):
        body = '%d.%s' % (int(time.time()) + self.share_seconds, secrets.token_urlsafe(12))
        mac = hmac.new(self.auth_token.encode(), body.encode(), hashlib.sha256).hexdigest()
        return body + '.' + mac

    def _valid_share(self, token):
        if not self.auth_token or len(token) > 160:
            return False
        if token.startswith('member-'):
            return bool(self.grant_store and self.grant_store.collaborator(token))
        try:
            expiry, nonce, signature = token.split('.')
            if not expiry.isdigit() or not nonce or not signature or int(expiry) < time.time():
                return False
            body = expiry + '.' + nonce
            expected = hmac.new(self.auth_token.encode(), body.encode(), hashlib.sha256).hexdigest()
            return hmac.compare_digest(signature, expected)
        except (AttributeError, ValueError):
            return False

    def _share_cookie_name(self):
        tls = isinstance(getattr(self, 'connection', None), ssl.SSLSocket)
        try:
            tls = tls or _public_https_authority(self.headers.get('Host', ''))
        except ValueError:
            pass
        return 'decklab_tls_share' if tls else 'decklab_share'

    def _accept_share(self, token):
        named = token.startswith('member-')
        member = self.grant_store.collaborator(token) if named and self.auth_token and self.grant_store else None
        if not (member if named else self._valid_share(token)):
            return self._json(403, {'error': '分享链接无效或已过期'})
        self.send_response(303)
        self.send_header('Location', '/')
        name = self._share_cookie_name()
        expires = member['expires'] if member else int(token.split('.')[0])
        max_age = max(0, expires - int(time.time()))
        cookie = f'{name}={token}; Path=/; Max-Age={max_age}; HttpOnly; SameSite=Lax'
        self.send_header('Set-Cookie', cookie + ('; Secure' if name == 'decklab_tls_share' else ''))
        self.send_header('Cache-Control', 'no-store')
        self.send_header('Content-Length', '0')
        self.end_headers()

    def _require_auth(self, *, owner=False):
        if (self._owner_authorized() if owner else self._authorized()):
            return False
        if self.require_login and not self.auth_token:
            self._json(428, {'error':'请先在工位电脑设置管理员密码', 'code':'setup-required'})
            return True
        if not owner and self._share_cookie().startswith('member-') and self.command != 'HEAD':
            self._json(401, {'error':'协作邀请已撤销或过期，请联系工位管理员', 'code':'collaboration-inactive'})
            return True
        body = b'{"error":"authentication required","code":"unauthorized"}'
        self.send_response(401)
        if not self.require_login:
            self.send_header('WWW-Authenticate', 'Basic realm="decklab", charset="UTF-8"')
        self.send_header('Content-Type', 'application/json')
        self.send_header('Content-Length', str(len(body)))
        self.send_header('Cache-Control', 'no-store')
        self.end_headers()
        if getattr(self, 'command', '') != 'HEAD':
            self.wfile.write(body)
        return True

    def _manage_sign_in(self):
        if self.require_login:
            if not self.auth_token:
                return browser_auth.redirect(self, '/setup')
            if not self._owner_authorized():
                return browser_auth.redirect(self, '/login')
        if self._require_auth(owner=True):
            return
        self.send_response(303)
        self.send_header('Location', '/?manage=1')
        self.send_header('Cache-Control', 'no-store')
        self.send_header('Content-Length', '0')
        self.end_headers()

    def _copy_access_password(self):
        if self.require_login:
            return self._json(403, {'error':'请使用管理员登录或发放独立授权'})
        origin = self._direct_loopback_origin()
        if not origin or self.headers.get('Origin') != origin or not self._owner_authorized():
            return self._json(403, {'error': '请在控制机的本机地址复制访问密码'})
        if self.headers.get('Content-Type', '').split(';', 1)[0].strip().lower() != 'application/json':
            return self._json(400, {'error': '需要 application/json 请求'})
        try:
            if self._small_json_body() != {}:
                raise ValueError()
        except (ValueError, UnicodeError):
            return self._json(400, {'error': '无效的访问密码请求'})
        if not self.auth_token:
            return self._json(409, {'error': '当前工位未设置访问密码'})
        return self._json(200, {'password': self.auth_token})

    def _small_body_length(self, limit):
        if self.headers.get('Transfer-Encoding'):
            raise ValueError('transfer encoding unsupported')
        length = int(self.headers.get('Content-Length') or 0)
        if length < 0 or length > limit:
            raise ValueError('request body exceeds limit')
        return length

    def _small_json_body(self, limit=4096):
        length = self._small_body_length(limit)
        body = self.rfile.read(length)
        if len(body) != length:
            raise ValueError('incomplete body')
        return load_object(body)

    def _discard_denied_body(self, limit):
        # Closing on unread request bytes can reset TCP before the denial arrives.
        # Drain only a bounded body and keep the original socket timeout.
        if not isinstance(getattr(self, 'connection', None), socket.socket):
            return
        try:
            length = self._small_body_length(limit)
        except ValueError:
            return
        if not length:
            return
        timeout = self.connection.gettimeout()
        deadline = time.monotonic() + (min(timeout, 0.25) if timeout is not None else 0.25)
        try:
            while length:
                remaining = deadline - time.monotonic()
                if remaining <= 0:
                    return
                self.connection.settimeout(remaining)
                chunk = self.rfile.read1(length)
                if not chunk:
                    return
                length -= len(chunk)
        except (OSError, ValueError):
            pass
        finally:
            self.connection.settimeout(timeout)

    def _direct_loopback_origin(self):
        if (self.headers.get('Sec-Fetch-Site') == 'cross-site'
                or any(key.lower() == 'forwarded' or key.lower().startswith('x-forwarded-') for key in self.headers)):
            return None
        try:
            if not ip_address(self.client_address[0]).is_loopback:
                return None
            target, port = self.connection.getsockname()[:2]
            if not ip_address(target).is_loopback:
                return None
            authority = self.headers.get('Host', '')
            host, host_port = _mcp_authority(authority)
            scheme = 'https' if isinstance(self.connection, ssl.SSLSocket) else 'http'
            default_port = 443 if scheme == 'https' else 80
            if host not in ('localhost', '127.0.0.1', '::1') or (host_port or default_port) != port:
                return None
            origin = scheme + '://' + authority
            if self.headers.get('Origin', origin) != origin:
                return None
            return origin
        except (AttributeError, OSError, ValueError, IndexError):
            return None

    def _configured_https_proxy(self):
        if self.headers.get_all('X-Forwarded-Proto') != ['https']:
            return False
        authorities = self.headers.get_all('Host', [])
        try:
            return (len(authorities) == 1 and _public_https_authority(authorities[0])
                    and ip_address(self.client_address[0]).is_loopback
                    and ip_address(self.connection.getsockname()[0]).is_loopback)
        except (AttributeError, OSError, ValueError, IndexError):
            return False

    def _update_installer_available(self):
        available = getattr(self.server, 'update_installer_available', None)
        return (callable(getattr(self.server, 'open_update_installer', None))
                and (available is None or available()))

    def _local_update_origin(self):
        if self._owner_authorized() and self._update_installer_available():
            return self._direct_loopback_origin()
        return None

    def _local_package_install_available(self):
        return not getattr(self.server, 'web_update_only', False) and self._local_update_origin() is not None

    def _web_update_readiness(self, installer_available):
        enabled = installer_available and self.web_assets_enabled and not self.collector_link
        windows_status = getattr(self.server, 'windows_web_update_status', None)
        if callable(windows_status):
            status = windows_status()
            if status == 'ready' and not (enabled and self.web_runtime_supported):
                return 'split-unavailable'
            return status
        return 'ready' if enabled else 'unavailable'

    def _web_rollback_offer(self, readiness):
        read_offer = getattr(self.server, 'web_rollback_offer', None)
        rollback = getattr(self.server, 'open_web_rollback', None)
        if readiness != 'ready' or self.web_assets is None or not callable(rollback) or not callable(read_offer):
            return False, None
        from .updates import installation_root
        required = {'index.html'} | {path[1:] for path in self.allowed_static}
        windows_status = getattr(self.server, 'windows_web_update_status', None)
        installation = installation_root() if callable(windows_status) else self.static_root
        return True, read_offer(installation, required, self.web_assets.digest)

    def _update_receipts(self, *, include_error):
        failure = getattr(self.server, 'update_install_failure', None)
        read_status = getattr(self.server, 'update_install_status', None)
        receipts = {}
        if read_status is not None:
            receipt = read_status()
            if receipt.get('state') == 'failed':
                # Windows records Web updates on disk and Setup failures in
                # the live process. An older Web failure can remain on disk.
                if not failure or (failure.get('component'), failure.get('version')) == (
                        receipt.get('component'), receipt.get('version')):
                    failure = {key: receipt[key]
                               for key in ('version', 'exit_code', 'error', 'component', 'updated') if key in receipt}
            elif receipt:
                receipts['update_install_status'] = {
                    key: receipt[key] for key in ('version', 'state', 'component', 'updated') if key in receipt}
        if failure:
            if not include_error:
                failure = {key: failure[key] for key in ('version', 'exit_code', 'component', 'updated') if key in failure}
            receipts['update_install_failure'] = failure
        return receipts

    def _station_update_status(self):
        if not self._owner_authorized():
            return self._json(403, {'error': '需要主访问凭证才能读取更新状态'})
        installer = self._update_installer_available()
        readiness = self._web_update_readiness(installer)
        try:
            _, offer = self._web_rollback_offer(readiness)
        except ValueError:
            offer = None
        except OSError:
            return self._json(503, {'error': '无法读取网页组件的回滚状态'})
        return self._json(200, {'version': __version__,
                                'package_version': installation_version(self.static_root),
                                'web_component_version': self.web_assets.version if self.web_assets else None,
                                'web_update_status': readiness,
                                'web_rollback_version': offer['version'] if offer else None,
                                'local_web_actions': self._local_update_actions(installer, readiness, bool(offer)),
                                **self._update_receipts(include_error=False)})

    def _local_update_actions(self, installer, readiness, rollback_available):
        from .updates import UpdateError, desktop_installed, platform_name, station_profile, titanx_installed

        platform = platform_name()
        package = bool(installer and platform and not getattr(self.server, 'web_update_only', False))
        components = package and not self.collector_link
        desktop = titanx = False
        if components:
            try:
                desktop = station_profile() and not desktop_installed(platform)
                titanx = self._titanx_component_pending() and not titanx_installed(platform)
            except (OSError, UpdateError):
                desktop = titanx = None
        return {'install_package': package, 'update_web': readiness == 'ready', 'rollback_web': rollback_available,
                'install_desktop': desktop, 'install_titanx': titanx}

    def _web_rollback(self, *, write=False):
        origin = self._local_update_origin()
        if origin is None or write and self.headers.get('Origin') != origin:
            if write:
                self._discard_denied_body(128)
            return self._json(403, {'error': '请在控制机本机的 DeckLab 网页回滚'})
        if write:
            from .web_assets import SHA256
            try:
                if self.headers.get('Content-Type', '').split(';', 1)[0].strip().lower() != 'application/json':
                    raise ValueError('expected JSON')
                payload = self._small_json_body(limit=128)
                if (payload.keys() != {'token'} or not isinstance(payload['token'], str)
                        or not SHA256.fullmatch(payload['token'])):
                    raise ValueError('expected exact token')
            except (ValueError, UnicodeDecodeError):
                return self._json(400, {'error': '无效的网页回滚请求'})
        from .updates import UpdateError
        try:
            available, offer = self._web_rollback_offer(self._web_update_readiness(True))
            if not write:
                return self._json(200, offer or {})
            if not available:
                return self._json(409, {'error': '没有可回滚的 Web 组件'})
            if not offer or offer['token'] != payload['token']:
                raise UpdateError('已选网页组件已变化，请刷新页面后重新检查')
            self.server.open_web_rollback(offer['version'], offer['token'])
        except SettingsError as error:
            return self._json(error.status, {'error': str(error)})
        except ValueError as error:
            return self._json(409, {'error': str(error)}) if write else self._json(200, {})
        except OSError:
            return self._json(503, {'error': '无法读取网页组件或启动回滚'})
        return self._json(200, {'ok': True, 'state': 'install-started', 'component': 'web-rollback',
                                'version': offer['version']})

    def _open_update_installer(self, *, desktop=False, titanx=False):
        origin = self._local_update_origin()
        installer_body_limit = 128
        if (origin is None or self.headers.get('Origin') != origin
                or ((desktop or titanx) and getattr(self.server, 'web_update_only', False))):
            self._discard_denied_body(installer_body_limit)
            return self._json(403, {'error': '请在控制机本机的 DeckLab 网页更新'})
        try:
            if self.headers.get('Content-Type', '').split(';', 1)[0].strip().lower() != 'application/json':
                raise ValueError('expected JSON')
            payload = self._small_json_body(limit=installer_body_limit)
            web = (not desktop and not titanx and payload.keys() == {'version', 'component'}
                   and payload['component'] == 'web')
            if not web and payload.keys() != {'version'}:
                raise ValueError('expected exact version')
            from .updates import version_key
            version_key(payload['version'])
        except (ValueError, UnicodeDecodeError):
            return self._json(400, {'error': '无效的安装器版本'})
        from .updates import UpdateError
        try:
            if not web and getattr(self.server, 'web_update_only', False):
                raise UpdateError('请在控制机的 Windows 桌面运行完整安装器')
            if desktop:
                from .updates import desktop_installed, platform_name, station_profile
                if (self.collector_link or payload['version'] != __version__ or not station_profile()
                        or desktop_installed(platform_name())):
                    raise UpdateError('当前工位无需安装此桌面组件')
                state = self.server.open_update_installer(payload['version'], desktop=True)
            elif titanx:
                from .updates import platform_name, titanx_installed
                if (payload['version'] != __version__ or not self._titanx_component_pending()
                        or titanx_installed(platform_name())):
                    raise UpdateError('当前工位无需安装此 TitanX 组件')
                state = self.server.open_update_installer(payload['version'], titanx=True)
            elif web:
                if not self.web_assets_enabled or self.collector_link:
                    raise UpdateError('当前工位未启用独立 Web 更新')
                state = self.server.open_update_installer(payload['version'], web=True)
            else:
                state = self.server.open_update_installer(payload['version'])
        except SettingsError as error:
            failure = {'error': str(error)}
            if error.blocking_task_id:
                failure['blocking_task_id'] = error.blocking_task_id
            return self._json(error.status, failure)
        except UpdateError as error:
            return self._json(409, {'error': str(error)})
        except OSError:
            return self._json(503, {'error': '无法下载或启动自动更新，请下载安装包手动安装'})
        result = {'ok': True, 'state': state if isinstance(state, str) else 'installer-opened'}
        if web:
            result['component'] = 'web'
        return self._json(200, result)

    def _titanx_component_pending(self):
        from .updates import UpdateError, packaged_update_base, platform_name, station_profile
        try:
            return (not self.collector_link and platform_name() in ('linux', 'windows')
                    and station_profile() and bool(packaged_update_base()))
        except UpdateError:
            return False

    def _private_web_authorized(self):
        if not self._owner_authorized():
            return False
        if self.auth_token or self._direct_loopback_origin():
            return True
        return self._tailscale_owner_authorized()

    def _management_required(self, action):
        if not self.auth_token and self._owner_authorized():
            return self._json(403, {'error': f'远程{action}前，请先设置并应用主访问密码。',
                                    'code': 'owner-password-required'})
        return self._json(403, {'error': '请先登录工位管理账号', 'code': 'owner-sign-in-required'})

    def _tailscale_owner_authorized(self):
        """Opt-in private Web access over the direct Tailnet listener address."""
        if self.headers.get('Authorization') or self.headers.get('Sec-Fetch-Site') == 'cross-site':
            return False
        try:
            source = ip_address(self.client_address[0])
            target, port = self.connection.getsockname()[:2]
            target = ip_address(target)
            family = ipaddress.ip_network('100.64.0.0/10' if target.version == 4 else 'fd7a:115c:a1e0::/48')
            if source not in family or target not in family:
                return False
            scheme = 'https' if isinstance(self.connection, ssl.SSLSocket) else 'http'
            authority = url_host(str(target)) + (f':{port}' if port != (443 if scheme == 'https' else 80) else '')
            if self.headers.get('Host') != authority or (origin := self.headers.get('Origin')) and origin != f'{scheme}://{authority}':
                return False
            with (Path(BASE) / 'tailscale-owner.json').open('rb') as stream:
                owner = load_object(stream.read(2049))
            if owner.get('address') != str(target) or type(owner.get('user_id')) is not int or owner['user_id'] <= 0:
                return False
            connection = UnixHTTPConnection('/var/run/tailscale/tailscaled.sock', timeout=1)
            try:
                connection.request('GET', '/localapi/v0/whois?' + urlencode({'addr': str(source)}),
                                   headers={'Host': 'local-tailscaled.sock'})
                reply = connection.getresponse()
                if reply.status != 200:
                    return False
                identity = load_object(reply.read(256 * 1024 + 1))
            finally:
                connection.close()
            return identity.get('UserProfile', {}).get('ID') == owner['user_id'] and not identity.get('Node', {}).get('Tags')
        except (AttributeError, OSError, ValueError, http.client.HTTPException):
            return False

    def _has_separate_agent_runner(self):
        return self.agent_socket is not None or getattr(getattr(self, 'server', None), 'local_agent_link', None) is not None

    def _agent_execution_credential(self):
        if access_identity(self).credential == 'fleet-browser':
            return self._cookie_value(FLEET_COOKIE), 'web'
        return self.headers.get('Authorization', '').removeprefix('Bearer '), 'mcp'

    def _agent_execution_grant(self, token, purpose):
        return station_grant(self.server, self.grant_store, token, purpose)

    def _assistant_member(self):
        return self._current_collaborator()

    def _assistant_principal(self):
        """Who may use the browser device assistant, or None.

        The owner sees every chat and any board. A maintainer is pinned to its
        authorized boards ('serial' empty means station-wide) and its own chats.
        """
        if self._private_web_authorized():
            return {'id': 'web', 'owner': True, 'serial': '', 'name': '', 'collaborator': None}
        grant = self._agent_grant()
        if grant is not None:
            if grant.get('role') != 'maintainer' or grant['scope'] not in ('device', 'all'):
                return None
            name = (grant.get('name') or '').strip()[:64] or '板卡维护 Agent'
            return {'id': grant['actor'], 'owner': False, 'name': name,
                    'serial': grant['serial'] if grant['scope'] == 'device' else '',
                    'collaborator': {'id': grant['id'], 'name': name}}
        member = self._assistant_member()
        if member and member['role'] == 'maintainer':
            return {'id': 'collaborator/' + member['id'], 'owner': False, 'serial': '', 'name': member['name'],
                    'collaborator': {'id': member['id'], 'name': member['name']}}
        return None

    def _assistant_still_authorized(self, principal):
        current = self._assistant_principal()
        return bool(current and current['id'] == principal['id'] and current['serial'] == principal['serial'])

    def _agent_route(self, route, *, write=False):
        if write and access_identity(self).credential == 'fleet-browser' and not browser_auth.same_origin(self):
            self.close_connection = True
            self._discard_denied_body(32768)
            return self._json(403, {'error': '请从当前工位页面操作'})
        if route in ('/api/device-agent/chats', '/api/device-agent/frame'):
            return self._device_agent_chats(route)
        if not write and route in VISUAL_CASE_ARCHIVE_READS:
            return self._visual_case_runs(route)
        if self._has_separate_agent_runner():
            return self._agent_execution_proxy(write)
        if route in VISUAL_CASE_ROUTES or route == VISUAL_CASE_DEFINITION:
            return self._visual_case_runs(route, write=write)
        if route == '/api/device-agent/check':
            return self._device_agent_check()
        if route == '/api/device-agent/step':
            return self._device_agent_step()
        scope = {'/api/board-agent': 'diagnostics', '/api/board-visual-test': 'visual'}.get(route, 'owner')
        return self._device_agent_request(write=write, scope=scope, configure=route == '/api/device-agent/config',
                                          retry=route == '/api/device-agent/runtime')

    def _agent_execution_proxy(self, write):
        owner = self._private_web_authorized()
        grant = self._agent_grant()
        principal = None if owner or grant and grant['scope'] == 'device' else self._assistant_principal()
        if not owner and (not grant or grant['scope'] != 'device') and principal is None:
            if urlparse(self.path).path in VISUAL_CASE_ROUTES | {VISUAL_CASE_DEFINITION, '/api/board-visual-test'}:
                return self._management_required('运行图形用例')
            return self._json(403, {'error': '需要主访问凭证或板卡设备授权'})
        # The assertion is set here, never carried over from caller headers.
        # The private execution service authenticates the transport and
        # checks scoped grants again.
        if owner:
            headers = {'X-DeckLab-Runner-Owner': '1'}
        elif not grant:
            # A maintainer invitation: the runner verifies the same member token.
            headers = {'X-DeckLab-Runner-Member': self._share_cookie()}
        else:
            token, purpose = self._agent_execution_credential()
            headers = {'X-DeckLab-Runner-Fleet-Web': token} if purpose == 'web' else {'Authorization': 'Bearer ' + token}
        body = None
        if write:
            length = self.headers.get('Content-Length', '0')
            limit = 32768 if urlparse(self.path).path == VISUAL_CASE_DEFINITION else 16384
            if self.headers.get('Transfer-Encoding') or not length.isdecimal() or len(length) > 5 or int(length) > limit:
                return self._json(400, {'error': '设备助手请求大小无效'})
            try:
                body = self.rfile.read(int(length))
            except OSError:
                return self._json(400, {'error': '设备助手请求不完整'})
            if len(body) != int(length):
                return self._json(400, {'error': '设备助手请求不完整'})
            headers['Content-Type'] = self.headers.get('Content-Type', '')
        timeout = 145 if write else 20
        link = getattr(self.server, 'local_agent_link', None)
        if link is None:
            connection = UnixHTTPConnection(self.agent_socket, timeout=timeout)
        else:
            headers['X-DeckLab-Runner-Token'] = link.token
            connection = link.connection(timeout)
        started_reply = False
        try:
            connection.request(self.command, self.path, body=body, headers=headers)
            response = connection.getresponse()
            self.send_response(response.status)
            for name in ('Content-Type', 'Content-Length', 'Cache-Control'):
                if (value := response.getheader(name)) is not None:
                    self.send_header(name, value)
            started_reply = True
            self.end_headers()
            while chunk := response.read(64 * 1024):
                self.wfile.write(chunk)
        except (OSError, http.client.HTTPException):
            if started_reply:
                self.close_connection = True
            else:
                return self._json(503, {'error': '设备助手执行服务未返回结果，请查看原运行记录'})
        finally:
            connection.close()

    def _png(self, image):
        self.send_response(200)
        self.send_header('Content-Type', 'image/png')
        self.send_header('Content-Length', str(len(image)))
        self.send_header('Cache-Control', 'no-store')
        self.end_headers()
        try:
            self.wfile.write(image)
        except (ConnectionAbortedError, ConnectionResetError, BrokenPipeError):
            self.close_connection = True

    def _device_agent_chats(self, route):
        from .device_agent_chats import ChatError, chat_store
        from .visual_suites import visual_suites
        principal = self._assistant_principal()
        if principal is None:
            return self._json(403, {'error': '查看设备助手会话需要主访问凭证或板卡维护权限'})
        # The owner reviews every chat; a maintainer reads only chats it started.
        reader = None if principal['owner'] else principal['id']
        try:
            query = dict(parse_qsl(urlparse(self.path).query))
            chats = chat_store(BASE)
            archived = self._has_separate_agent_runner()
            if reader is not None and query.get('chat_id') and chats.principal(chat_id=query['chat_id']) != reader:
                raise ChatError('会话不存在', 404)
            if route == '/api/device-agent/frame':
                chat_id, turn_id, frame_id = (query.get(key) for key in ('chat_id', 'turn_id', 'frame_id'))
                try:
                    image = chats.frame(chat_id, turn_id, frame_id, reader)
                except ChatError as error:
                    if error.status != 404 or not chat_id or not turn_id or not frame_id or reader is not None:
                        raise
                    service = visual_suites(BASE)
                    _, frames = service.archive(chat_id, archived=archived)
                    evidence = frames.get(turn_id, {}).get(frame_id)
                    if not evidence:
                        raise
                    image = service.screenshot(chat_id, evidence['case_id'], 'web', evidence.get('before'))
                if query.get('format') == 'json':
                    return self._json(200, {'chat_id': chat_id, 'turn_id': turn_id, 'frame_id': frame_id,
                                            'png_base64': base64.b64encode(image).decode('ascii')})
                return self._png(image)
            before = query.get('before', '')
            if 'chat_id' not in query and 'turn_id' not in query:
                return self._json(200, chats.list(before, query.get('q', ''), query.get('source', ''), reader))
            chat_id = query.get('chat_id')
            # Read the suite first so its terminal state cannot arrive ahead of the final archived turn.
            run_state, saved = visual_suites(BASE).archive(chat_id, archived=archived)
            if 'turn_id' in query:
                source, turn = chats.turn_with_source(chat_id, query['turn_id'], reader)
                data = {'chat_id': chat_id, 'turn': turn}
                turns = [turn]
            else:
                data = chats.detail(chat_id, before, reader)
                source, turns = data['chat']['source'], data['turns']
            if run_state and source == 'visual':
                data['visual_run_state'] = run_state
                for turn in turns:
                    frames = saved.get(turn['id'])
                    if frames is not None:
                        turn['recorded_frames'] = {key: row['frame'] for key, row in frames.items()}
                    if run_state == 'interrupted' and turn['state'] == 'running':
                        turn['state'] = 'interrupted'
            return self._json(200, data)
        except ChatError as error:
            return self._json(error.status, {'error': str(error)})
        except (OSError, sqlite3.Error):
            return self._json(503, {'error': '设备助手会话记录暂不可用'})

    def _board_visual_test_result(self):
        from .device_agent_chats import ChatError, chat_store

        grant = self._agent_grant()
        if not grant or grant['scope'] != 'device':
            return self._json(403, {'error': '需要原图形测试的板卡设备授权'})
        query = dict(parse_qsl(urlparse(self.path).query, keep_blank_values=True))
        chat_id, turn_id = query.get('chat_id'), query.get('turn_id')
        try:
            chats = chat_store(BASE)
            turn = chats.visual_turn(chat_id, turn_id, grant['serial'], grant['actor'])
            frames = {event['replay_frame']: event['frame'] for event in turn['events'] if event.get('replay_frame')}
            frame_id = query.get('frame_id')
            if frame_id is None:
                return self._json(200, {'chat_id': chat_id, 'serial': grant['serial'], 'turn': turn, 'frames': frames})
            if frame_id not in frames:
                raise ChatError('找不到回放截图', 404)
            png = chats.frame(chat_id, turn_id, frame_id)
            if query.get('format') == 'png':
                return self._png(png)
            return self._json(200, {'chat_id': chat_id, 'turn_id': turn_id, 'frame': frames[frame_id],
                                    'png_base64': base64.b64encode(png).decode('ascii')})
        except ChatError as error:
            return self._json(error.status, {'error': str(error)})
        except (OSError, sqlite3.Error):
            return self._json(503, {'error': '图形测试回放暂不可用'})

    def _visual_case_replay(self, service, query, serial):
        from .device_agent_chats import ChatError
        from .visual_suites import recorded_images

        run_id, case_id, frame_id, before = (query.get(key) for key in ('run_id', 'case_id', 'frame_id', 'before'))
        raw, recorded = query.get('format') == 'png', query.get('recorded') == '1'
        if before is not None and (not recorded or frame_id is not None):
            raise ChatError('请选择帧编号或输入前截图序号', 400)
        separate = self._has_separate_agent_runner()
        if separate or recorded:
            # The independently updated Web can always read the stored run.
            # Keep this path on the original storage API of the installed runner.
            _, run = service._read(run_id, 'web')
            if ((serial is not None and run['board']['serial'] != serial)
                    or not any(case['id'] == case_id for case in run['cases'])):
                raise ChatError('找不到图形测试回放', 404)
            if recorded:
                result = next((row for row in run['results'] if row['id'] == case_id), {})
                if frame_id is not None:
                    evidence = recorded_images(result).get(frame_id)
                    if evidence is None:
                        raise ChatError('找不到归档截图', 404)
                    before, frame = evidence.get('before'), evidence['frame']
                elif before is None:
                    frame = result.get('screenshot')
                else:
                    image = case_id + '-before-' + before + '.png'
                    frame = next((row.get('frame') for row in result.get('input_observations', [])
                                  if row.get('image') == image), None)
                try:
                    png = service.screenshot(run_id, case_id, 'web', before)
                except FileNotFoundError as error:
                    raise ChatError('找不到图形测试截图', 404) from error
                if raw:
                    return self._png(png)
                return self._json(200, {'run_id': run_id, 'case_id': case_id,
                                        'frame': frame if isinstance(frame, dict) else {},
                                        'png_base64': base64.b64encode(png).decode('ascii')})
            if run['state'] == 'running':
                return self._agent_execution_proxy(False)
        reply = service.replay(run_id, case_id, serial, frame_id, raw=raw)
        return self._png(reply) if isinstance(reply, bytes) else self._json(200, reply)

    def _visual_case_runs(self, route, write=False, *, history=None):
        from .device_agent import AgentError, BoardTools, configuration
        from .device_agent_chats import ChatError
        from .visual_suites import catalogue, draft_case, visual_suites

        owner = self._private_web_authorized()
        grant = self._agent_grant()
        if not self.grant_store:
            return self._json(403, {'error': '需要主访问凭证或板卡设备授权'})
        if not owner and (not grant or grant['scope'] != 'device'):
            return self._management_required('运行图形用例')
        principal = 'web' if owner else grant['actor']
        read_serial = grant['serial'] if not owner and grant.get('role') == 'maintainer' else None
        reader = 'web' if read_serial is not None else principal
        service = visual_suites(BASE)
        try:
            if history is not None:
                serial = history['serial']
                if not owner and grant['serial'] != serial:
                    return self._json(403, {'error': '只能查看授权板卡的图形执行记录'})
                return self._json(200, service.history(serial, history.get('before'),
                                                       archived=self._has_separate_agent_runner()))
            query = dict(parse_qsl(urlparse(self.path).query, keep_blank_values=route == '/api/visual-case-replay'))
            if route == '/api/visual-case-catalog':
                result = catalogue(BASE)
                if not owner:
                    result['can_edit'] = False
                return self._json(200, result)
            if route == VISUAL_CASE_DEFINITION:
                if not owner:
                    return self._json(403, {'error': '需要主访问权限才能管理图形用例'})
                if self.headers.get('Content-Type', '').split(';', 1)[0].strip().lower() != 'application/json':
                    return self._json(400, {'error': '需要 application/json 请求'})
                payload = self._small_json_body(32768)
                if payload.get('action') == 'draft':
                    return self._json(200, draft_case(payload))
                if payload.get('action') == 'save':
                    return self._json(200, service.save_case(payload))
                return self._json(400, {'error': '未知的图形用例操作'})
            if route == '/api/visual-case-screenshot':
                image = service.screenshot(query.get('run_id'), query.get('case_id'), reader, query.get('before'), serial=read_serial)
                return self._png(image)
            if route == '/api/visual-case-replay':
                return self._visual_case_replay(service, query, None if owner else grant['serial'])
            if not write:
                if 'serial' in query:
                    if not owner:
                        return self._json(403, {'error': '需要主访问权限才能查看执行记录'})
                    return self._json(200, service.history(query['serial'], query.get('before')))
                run_id = query.get('run_id')
                if self._has_separate_agent_runner():
                    _, result = service._read(run_id, reader, serial=read_serial)
                    if result['state'] == 'running':
                        return self._agent_execution_proxy(False)
                    result.pop('principal', None)
                    result.pop('case_turns', None)
                else:
                    result = service.status(run_id, reader, serial=read_serial)
                return self._json(200, result)
            if self.headers.get('Content-Type', '').split(';', 1)[0].strip().lower() != 'application/json':
                return self._json(400, {'error': '需要 application/json 请求'})
            payload = self._small_json_body(4096)
            key, generation = payload.get('key'), payload.get('connection_id')
            if (not isinstance(key, str) or not 1 <= len(key) <= 256
                    or not isinstance(generation, str) or not 1 <= len(generation) <= 80):
                return self._json(400, {'error': '请选择在线板卡及当前连接'})
            tools = BoardTools(self._collector_connection, key, generation, False,
                               serial=grant['serial'] if grant else '')
            board = tools.selected_board()
            if not board or not board.get('serial'):
                return self._json(409, {'error': '板卡身份或当前连接已变化'})
            bearer, purpose = (None, None) if owner else self._agent_execution_credential()
            lookup = partial(self._agent_execution_grant, bearer, purpose) if not owner else None
            result = service.start(payload, principal, board, self._collector_connection, self.grant_store,
                                   bearer, self._close_revoked_sessions, configuration(), lookup_grant=lookup)
            return self._json(202, result)
        except (ChatError, AgentError) as error:
            return self._json(error.status, {'error': str(error)})
        except (ValueError, UnicodeError):
            return self._json(400, {'error': '图形用例请求无效'})
        except (OSError, sqlite3.Error):
            return self._json(503, {'error': '图形用例记录暂不可用'})

    def _visual_login_account(self, write=False):
        from .device_agent import AgentError, BoardTools
        from .visual_login import _account_path, load_account, public_account, save_account
        from .visual_suites import visual_suites

        owner = self._private_web_authorized()
        grant = self._agent_grant() if not owner else None
        if not owner and (write or not grant or grant['scope'] != 'device' or grant.get('role') != 'maintainer'):
            return self._json(403, {'error': '只有主访问凭证可以设置专用登录账号'})
        try:
            if write and self.headers.get('Content-Type', '').split(';', 1)[0].strip().lower() != 'application/json':
                return self._json(400, {'error': '需要 application/json 请求'})
            data = self._small_json_body() if write else dict(parse_qsl(urlparse(self.path).query))
            key, connection = data.get('key'), data.get('connection_id')
            if (not isinstance(key, str) or not 1 <= len(key) <= 256
                    or not isinstance(connection, str) or not 1 <= len(connection) <= 80):
                return self._json(400, {'error': '请选择在线板卡及当前连接'})
            board = BoardTools(self._collector_connection, key, connection, False,
                               serial=grant['serial'] if grant else '').selected_board()
            if not board or not board.get('serial'):
                return self._json(409, {'error': '板卡身份或当前连接已变化'})
            if write and data.get('password') and not (
                    isinstance(self.connection, ssl.SSLSocket) or self._direct_loopback_origin()):
                return self._json(403, {'error': '请通过 HTTPS 或控制机本机页面保存口令'})
            serial = board['serial']
            with visual_suites(BASE).lock:
                account = load_account(BASE, serial)
                if not owner:
                    return self._json(200, {'password_saved': bool(account),
                                            'allow_mcp': bool(account and account['allow_mcp']), 'can_edit': False})
                path = _account_path(BASE, serial)
                revision = _visual_account_revision(path)
                if write:
                    if 'expected_revision' in data and data['expected_revision'] != revision:
                        return self._json(409, {'error': '专用测试账号已变化，请重新打开读取',
                                                'code': 'visual-login-account-changed'})
                    action = data.get('action')
                    if action == 'remove':
                        expected = data.get('expected_username')
                        if expected is not None and (not isinstance(expected, str) or not expected):
                            return self._json(400, {'error': '请选择要移除的专用测试账号'})
                        if expected is not None and account and account['username'] != expected:
                            return self._json(409, {'error': '专用测试账号已变化，请重新读取'})
                        account = None
                    elif action == 'save':
                        username, password = data.get('username'), data.get('password')
                        if password == '' and account and username == account['username']:
                            password = account['password']
                        account = dict(username=username, password=password, allow_mcp=data.get('allow_mcp', False))
                    else:
                        return self._json(400, {'error': '请选择保存或移除账号'})
                    save_account(BASE, serial, account)
                    revision = _visual_account_revision(path)
            return self._json(200, dict(public_account(account), revision=revision))
        except AgentError as error:
            return self._json(error.status, {'error': str(error)})
        except (ValueError, UnicodeError):
            return self._json(400, {'error': '专用登录账号配置请求无效'})
        except (OSError, http.client.HTTPException):
            return self._json(503, {'error': '专用登录账号配置暂不可用'})

    def _device_agent_check(self):
        from .device_agent import (AgentError, BoardTools, ModelServiceError, check_visual_model,
                                   configuration, model_settings, runtime_state)

        grant = self._agent_grant()
        if not self._private_web_authorized() and (not grant or grant['scope'] != 'device'):
            return self._json(403, {'error': '需要主访问凭证或板卡设备授权'})
        if self.headers.get('Content-Type', '').split(';')[0].strip().lower() != 'application/json':
            return self._json(400, {'error': '需要 application/json 请求'})
        try:
            payload = self._small_json_body(2048)
            if grant:
                key, generation = payload.get('key'), payload.get('connection_id')
                if not isinstance(key, str) or not 1 <= len(key) <= 256 \
                        or not isinstance(generation, str) or not 1 <= len(generation) <= 80:
                    raise ValueError
        except (ValueError, UnicodeDecodeError):
            return self._json(400, {'error': '图形模型检查请求无效'})
        try:
            if grant:
                tools = BoardTools(self._collector_connection, key, generation, False, serial=grant['serial'],
                                   authorized=self._agent_grant)
                if tools.selected_board() is None:
                    return self._json(404, {'error': '板卡不在授权范围内或连接已变化'})
                tools.check_grant()
            config = configuration()
            runtime = runtime_state(config, wait=5) if config or model_settings()[1] else 'unconfigured'
            if runtime != 'ready':
                return self._json(200, {'ready': False, 'runtime': runtime,
                                        'answer': '设备助手的模型未配置，请核对模型设置'})
            check_visual_model(config)
        except ModelServiceError as error:
            return self._json(200, {'ready': False, 'runtime': 'ready', 'model_error': error.details,
                                    'answer': str(error)})
        except AgentError as error:
            return self._json(error.status, {'error': str(error)})
        return self._json(200, {'ready': True, 'runtime': 'ready', 'answer': '已验证图片读取和工具调用'})

    def _device_agent_step(self):
        from .device_agent import AgentError
        from .device_agent_chats import ChatError, checked_id

        principal = self._assistant_principal()
        if principal is None:
            return self._json(403, {'error': '使用设备助手需要主访问凭证或板卡维护权限'})
        if self.headers.get('Content-Type', '').split(';')[0].strip().lower() != 'application/json':
            return self._json(400, {'error': '需要 application/json 请求'})
        try:
            payload = self._small_json_body(512)
            turn_id = checked_id(payload.get('request_id'))
            step, method = payload.get('step'), payload.get('method')
            token = checked_id(payload.get('token'))
            if type(step) is not int or step < 0 or method not in ('model', 'tools/call'):
                raise ValueError
        except (ChatError, ValueError, UnicodeDecodeError):
            return self._json(400, {'error': '设备助手步骤无效'})
        # A Web component can be activated over an older station's Agent.
        try:
            from .agent_turn import browser_turn
        except ModuleNotFoundError as error:
            if error.name != 'decklab_core.agent_turn':
                raise
            return self._json(404, {'error': '当前工位的设备助手尚未提供分步执行'})
        entry = browser_turn(turn_id)
        if entry is None:
            return self._json(404, {'error': '本轮已结束，请查看原会话'})
        if not principal['owner']:
            from .device_agent_chats import chat_store
            try:
                started_by = chat_store(BASE).principal(turn_id=turn_id)
            except (OSError, sqlite3.Error):
                return self._json(503, {'error': '设备助手会话记录暂不可用'})
            if started_by != principal['id']:
                return self._json(404, {'error': '本轮已结束，请查看原会话'})
        if not hmac.compare_digest(token, entry.token):
            return self._json(403, {'error': '此浏览器未启动该设备助手会话'})
        try:
            status, result = entry.advance(step, method)
        except AgentError as error:
            return self._json(error.status, {'error': str(error)})
        return self._json(status, result)

    def _device_agent_request(self, write=False, *, scope='owner', configure=False, retry=False):
        from .device_agent import (AgentError, BoardTools, DESKTOP_MODES, DesktopTurn, ModelEndpointChanged, ModelServiceError,
                                   checked_input_limits, configuration, configuration_status, run, runtime_state,
                                   save_model_settings)

        delegated, reserved = scope != 'owner', scope == 'visual'
        grant = self._agent_grant() if delegated else None
        principal = None if delegated else self._assistant_principal()
        if delegated and (not grant or grant['scope'] != 'device'):
            return self._json(403, {'error': '此调用需要该板卡的设备授权'})
        if not delegated and principal is None:
            return self._json(403, {'error': '使用设备助手需要主访问凭证或板卡维护权限'})
        maintainer = principal is not None and not principal['owner']
        if not write:
            status = configuration_status(configuration())
            if maintainer:
                # Maintainers learn readiness only; the model endpoint stays with the owner.
                status = {key: status[key] for key in ('available', 'configured', 'runtime')}
            return self._json(200, {**status, 'board_commands': True, 'terminal_observe': True,
                                    **({'can_configure': False} if maintainer else {})})
        if maintainer and (configure or retry):
            return self._json(403, {'error': '只有主访问凭证可以修改设备助手的模型和运行配置'})
        if self.headers.get('Content-Type', '').split(';')[0].strip().lower() != 'application/json':
            return self._json(400, {'error': '需要 application/json 请求'})
        if retry:
            try:
                if self._small_json_body(128) != {}:
                    raise ValueError('retry does not accept configuration')
            except (ValueError, UnicodeDecodeError):
                return self._json(400, {'error': '重新准备运行环境时无需提交模型配置'})
        saved_revision = None
        if configure:
            try:
                saved_revision = save_model_settings(self._small_json_body(16 * 1024))
            except ModelEndpointChanged as error:
                return self._json(409, {'error': str(error), 'code': 'model-endpoint-changed'})
            except (ValueError, UnicodeDecodeError):
                return self._json(400, {'error': '请填写有效的 HTTPS 模型地址和 API Key。更换服务时请重新填写 Key。'})
            except OSError:
                return self._json(500, {'error': '控制机未能保存设备助手配置'})
        if configure or retry:
            status = configuration_status(configuration(), retry=True)
            if saved_revision and status['config_revision'] != saved_revision:
                return self._json(409, {'error': '模型配置已变化，请核对当前配置后再保存',
                                        'code': 'model-endpoint-changed'})
            return self._json(200, {**status, 'board_commands': True, 'terminal_observe': True})
        config = configuration()
        runtime = runtime_state(config, wait=5 if reserved else 0) if config else 'unavailable'
        runtime_result = None
        if runtime != 'ready':
            message = '控制机尚未配置设备助手模型'
            if not reserved:
                return self._json(503, {'error': message})
            runtime_result = {'verdict': 'INCONCLUSIVE', 'answer': message, 'tools': [],
                              'desktop_cleanup_confirmed': True, 'runtime_error': runtime}
        try:
            payload = self._small_json_body(16384)
            if runtime_result and payload.get('request_id') is None:
                return self._json(200, runtime_result)
            message = payload.get('message')
            key = payload.get('key', '')
            generation = payload.get('connection_id', '')
            share = payload.get('share_serial', False)
            desktop_mode = payload.get('desktop', 'none')
            allow_visual_cases = payload.get('allow_visual_cases', False)
            allow_board_commands = payload.get('allow_board_commands', False)
            share_terminal = payload.get('share_terminal', False)
            assertion = payload.get('assertion', '')
            chat_id = payload.get('chat_id')
            run_title = payload.get('run_title')
            turn_id = payload.get('request_id')
            include_screenshot = payload.get('include_screenshot', False)
            initial_setup = payload.get('initial_setup', False)
            stream_answer = payload.get('stream_answer', False)
            browser_execution = payload.get('browser_execution', False)
            proof = payload.get('execution_lease') if reserved else None
            if (not isinstance(message, str) or not 1 <= len(message.strip()) <= 2000
                    or not isinstance(key, str) or len(key) > 256
                    or not isinstance(generation, str) or len(generation) > 80 or type(share) is not bool
                    or not isinstance(desktop_mode, str) or desktop_mode not in DESKTOP_MODES
                    or type(allow_visual_cases) is not bool
                    or type(allow_board_commands) is not bool
                    or type(share_terminal) is not bool
                    or (allow_board_commands or share_terminal) and (delegated or assertion or not (key and generation))
                    or allow_visual_cases and (delegated or maintainer or assertion
                                               or not (key and generation and self.grant_store))
                    or (delegated or maintainer) and not (key and generation)
                    or scope == 'diagnostics' and (desktop_mode != 'none' or assertion)
                    or desktop_mode != 'none' and not (key and generation and self.grant_store)
                    or not isinstance(assertion, str) or len(assertion) > 2000
                    or assertion and (not assertion.strip() or desktop_mode == 'none')
                    or type(include_screenshot) is not bool or include_screenshot and not reserved
                    or type(initial_setup) is not bool or initial_setup and not reserved
                    or type(stream_answer) is not bool or stream_answer and (delegated or assertion)
                    or type(browser_execution) is not bool or browser_execution and (delegated or assertion)
                    or run_title is not None and (not reserved or chat_id is None or not isinstance(run_title, str)
                                                  or not 1 <= len(run_title.strip()) <= 80)
                    or delegated and not reserved and (turn_id is not None or chat_id is not None)
                    or reserved and turn_id is not None and chat_id is None
                    or reserved and (not isinstance(proof, dict) or not assertion or share)):
                raise ValueError
            input_limits = checked_input_limits(payload.get('input_limits'), desktop_mode)
            if input_limits is not None and not assertion:
                raise ValueError
        except (ValueError, UnicodeDecodeError):
            return self._json(400, {'error': '设备助手请求无效'})
        if maintainer:
            # Pin the turn to the maintainer's boards and re-check it before each tool.
            tools = BoardTools(self._collector_connection, key, generation, share, serial=principal['serial'],
                               authorized=partial(self._assistant_still_authorized, principal))
            tools.owner = False
        else:
            tools = BoardTools(self._collector_connection, key, generation, share,
                               serial=grant['serial'] if grant else '',
                               authorized=self._agent_grant if grant else None)
        from .device_agent_chats import ChatError, chat_store
        import uuid
        try:
            board = tools.selected_board() if key and generation else None
            if key and board is None:
                raise ChatError('原板卡连接已改变，请重新选择在线设备')
            if allow_board_commands:
                if not board.get('serial'):
                    raise ChatError('执行命令需要已识别的板卡')
                tools.command_serial = board['serial']
            if share_terminal:
                if not board.get('serial'):
                    raise ChatError('旁观终端需要已识别的板卡')
                tools.terminal_serial = board['serial']
            if allow_visual_cases and not board.get('serial'):
                raise ChatError('启动图形用例需要已识别的板卡')
            binding = (board.get('serial') or key + '@' + generation) if board else ''
            if reserved:
                binding = binding + ':' + grant['actor']
            target = (board.get('label') or board.get('hostname') or key) if board else ''
            chat_id = uuid.uuid4().hex if chat_id is None else chat_id
            turn_id = uuid.uuid4().hex if turn_id is None else turn_id
            chats = chat_store(BASE)
            source = 'visual' if assertion else 'diagnostics' if delegated else 'web'
            fingerprint = ''
            if source == 'web':
                arguments = (key, generation, share, desktop_mode, allow_visual_cases, allow_board_commands,
                             share_terminal, stream_answer)
                if browser_execution:
                    arguments += (browser_execution,)
                fingerprint = hashlib.sha256(json.dumps(arguments).encode()).hexdigest()
            # Delegated visual and diagnostic turns keep the archive's original
            # board binding; only a browser assistant turn carries a principal.
            started_by = principal or {'id': 'web', 'name': ''}
            existing, history = chats.begin(chat_id, turn_id, source, target, binding, message.strip(),
                                            title=run_title, request_fingerprint=fingerprint,
                                            principal=started_by['id'], principal_name=started_by['name'])
            if existing is not None:
                if reserved:
                    raise ChatError('图形测试已登记，请使用原会话和消息编号查看结果')
                if browser_execution and config[0] == 'builtin':
                    from .agent_turn import browser_turn

                    entry = browser_turn(turn_id)
                    if entry is not None:
                        return self._json(202, {'chat_id': chat_id, 'turn_id': turn_id,
                                                **entry.resume()})
                return self._json(202 if existing['state'] == 'running' else 200,
                                  {'chat_id': chat_id, 'turn_id': turn_id, 'turn': existing})
            if allow_board_commands:
                tools.command_actor = 'device-agent/' + chat_id
        except (ChatError, AgentError) as error:
            return self._json(error.status, {'error': str(error)})
        except (OSError, sqlite3.Error):
            return self._json(503, {'error': '设备助手会话记录暂不可用'})

        if allow_visual_cases:
            from .visual_suites import chat_tools
            tools.visual_library = chat_tools(BASE, board, turn_id, self._collector_connection, self.grant_store,
                                              self._close_revoked_sessions, config)
        if desktop_mode != 'none' and not runtime_result:
            tools.desktop = DesktopTurn(tools, desktop_mode, self.grant_store, self._close_revoked_sessions,
                                        grant=grant, execution_lease=proof, include_screenshot=include_screenshot,
                                        input_limits=input_limits,
                                        collaborator=principal['collaborator'] if maintainer else None)
        opened = False
        last_preview = 0

        def save_partial(text):
            nonlocal last_preview
            if not text:
                last_preview = 0
                return
            now = time.monotonic()
            if now - last_preview >= .18:
                last_preview = now
                chats.partial_answer(turn_id, text.replace(config[4], '…') if config[4] else text)

        def finish(result, status):
            try:
                chats.finish(turn_id, result, status)
            except (OSError, sqlite3.Error):
                result['history_error'] = '远程操作已结束，会话记录写入失败'
            result.update(chat_id=chat_id, turn_id=turn_id)
            return status, result

        if browser_execution and config[0] == 'builtin':
            from .agent_turn import AgentTurn, start_browser_turn

            def finish_browser(result, status):
                if tools.desktop:
                    result['desktop_cleanup_confirmed'] = tools.desktop.close()
                return finish(result, status)

            try:
                turn = AgentTurn(config, message.strip(), tools, history=history,
                                 on_event=lambda event: chats.event(turn_id, event),
                                 on_frame=lambda frame, image: chats.save_frame(turn_id, frame, image),
                                 on_output=save_partial if stream_answer else None)
            except AgentError as error:
                status, result = finish_browser({'error': str(error)}, error.status)
                return self._json(status, result)
            state = start_browser_turn(turn_id, turn, finish_browser)
            return self._json(202, {'chat_id': chat_id, 'turn_id': turn_id, **state})

        try:
            if runtime_result:
                result, status = runtime_result, 200
            else:
                if scope == 'diagnostics' and tools.selected_board() is None:
                    raise AgentError('板卡不在授权范围内或连接已变化', 404)
                if reserved:
                    tools.desktop.open_reserved(initial_setup)
                    opened = True
                result, status = run(config, message.strip(), tools, assertion.strip(), history=history,
                                     on_event=lambda event: chats.event(turn_id, event),
                                     on_frame=lambda frame, image: chats.save_frame(turn_id, frame, image),
                                     **({'on_output': save_partial} if stream_answer else {})), 200
        except AgentError as error:
            if opened:
                result, status = {'verdict': 'INCONCLUSIVE', 'answer': str(error), 'tools': tools.events}, 200
            else:
                result, status = {'error': str(error), 'tools': tools.events}, error.status
            if isinstance(error, ModelServiceError):
                result['model_error'] = error.details
        except (OSError, sqlite3.Error):
            result, status = {'error': '设备助手未能保存本轮工具回执', 'tools': tools.events}, 503
        finally:
            cleanup = tools.desktop.close() if tools.desktop else None
        if initial_setup and not opened and status == 409 and cleanup is True:
            result = {'verdict': 'INCONCLUSIVE', 'answer': result['error'], 'tools': tools.events}
            status = 200
        if cleanup is not None:
            result['desktop_cleanup_confirmed'] = cleanup
            if not cleanup and 'verdict' in result:
                result['verdict'] = 'INCONCLUSIVE'
        if reserved and config:
            if config[0] == 'builtin':
                from .visual_runner import ENGINE

                result['agent_runtime'] = {'model': config[2], 'engine': ENGINE}
            else:
                result['agent_runtime'] = {'model': config[2], 'image': config[1]}
        if input_limits is not None:
            result['input_limits'] = input_limits
        if reserved and tools.desktop and tools.desktop.include_screenshot:
            if tools.desktop.screenshot is not None:
                result['screenshot'] = tools.desktop.screenshot
            if tools.desktop.intermediate_screenshots:
                result['screenshots_before_input'] = tools.desktop.intermediate_screenshots
        status, result = finish(result, status)
        return self._json(status, result)

    def _settings_request(self, write=False):
        if not self._owner_authorized():
            return self._json(403, {'error': '请先登录工位管理账号', 'code': 'owner-sign-in-required'})
        if dict(parse_qsl(urlparse(self.path).query)).get('target') == 'backend':
            if self.collector_link is None:
                return self._json(409, {'error': '当前没有配置远程后端'})
            return self._proxy('/api/backend-settings')
        if self.settings is None:
            return self._json(503, {'error': '当前运行方式未启用系统配置'})
        with self.settings.guard:
            return self._settings_request_locked(write)

    def _board_driver_components(self, write=False):
        if not self._private_web_authorized():
            return self._management_required('安装插件')
        if write and self.headers.get('Content-Type', '').split(';')[0].strip().lower() != 'application/json':
            return self._json(400, {'error': '需要 application/json 请求'})
        route = '/api/plugins/board-control'
        try:
            with closing(self._collector_connection(5)) as connection:
                connection.request('GET', route)
                reply = connection.getresponse()
                raw = reply.read(16385)
                if len(raw) > 16384:
                    raise ValueError()
                status, payload = reply.status, load_object(raw)
        except (OSError, http.client.HTTPException, ValueError):
            return self._json(503, {'error': '无法读取采集器的板控插件目录'})
        if status == 404 and payload.get('code') == 'not-found':
            # A Web-only update can leave the previous same-host collector
            # running. Its shared data directory still supports local installs.
            # Probe with GET before submitting any installation request.
            if self.collector_link is None:
                try:
                    from .driver_components import market_request
                except ModuleNotFoundError as error:
                    if error.name != 'decklab_core.driver_components':
                        raise
                else:
                    result = market_request(BASE, self.headers, self.rfile if write else None)
                    return self._json(result.status, result.payload)
            reason = '当前工位版本尚未提供板控插件在线安装，请升级工位安装包。'
            if write:
                return self._json(409, {'error': reason})
            return self._json(200, {'available': False, 'plugins': [], 'unavailable_reason': reason})
        if status == 401 and self.collector_link:
            return self._json(503, {'error': '后端节点认证失败，请检查节点间访问密钥', 'code': 'backend-unavailable'})
        if write and status == 200:
            return self._proxy()
        return self._json(status, payload)

    def _settings_request_locked(self, write=False):
        try:
            if not write:
                if self.collector_link:
                    from .remote_settings import node_snapshot
                    result = node_snapshot(self.settings, 'web')
                    result['remote_backend'] = True
                else:
                    from .flash_discovery import executor_command
                    from .flash_runner import flash_features
                    result = self.settings.snapshot()
                    result['k3_usb_speed_supported'] = flash_features(executor_command())['k3_usb_speed_supported']
                result['active_revision'] = getattr(self.server, 'settings_revision', None)
                if result.get('restart_revision') == getattr(self.server, 'settings_restart_revision', False):
                    result['active_revision'] = result['revision']
                check_wiring = getattr(self.server, 'wiring_is_active', None)
                if check_wiring and result['active_revision'] != result['revision'] and check_wiring(result['revision']):
                    result['active_revision'] = result['revision']
                result['restart_available'] = callable(getattr(self.server, 'activate_settings', None))
                result['local_password_copy_available'] = bool(not self.require_login and self.auth_token and self._direct_loopback_origin())
                result['activation'] = activation_status(self.server)
                return self._json(200, result)
            if self.headers.get('Content-Type', '').split(';')[0].strip().lower() != 'application/json':
                raise SettingsError('需要 application/json 请求')
            payload = self._small_json_body(2 * 1024 ** 2)
            action = payload.get('action', 'preview')
            if (activation_status(self.server).get('state') == 'applying'
                    and action != 'export'):
                raise SettingsError('正在应用配置，请稍候', 409)
            if action in ('titanx-status', 'titanx-labs', 'titanx-initialize', 'titanx-add-board', 'titanx-maintain'):
                return self._titanx_settings(action, payload)
            if action == 'export':
                if type(payload.get('include_secrets', False)) is not bool:
                    raise SettingsError('include_secrets 必须为布尔值')
                if self.collector_link:
                    from .remote_settings import node_snapshot
                    return self._json(200, node_snapshot(self.settings, 'web', payload.get('include_secrets', False)))
                return self._json(200, self.settings.snapshot(payload.get('include_secrets', False)))
            if action == 'activate':
                if payload.get('revision') != self.settings.snapshot()['revision']:
                    raise SettingsError('配置已改变，请重新加载', 409)
                activate = getattr(self.server, 'activate_settings', None)
                if not callable(activate):
                    raise SettingsError('当前运行方式需要重启服务后生效', 409)
                result = activate(payload['revision'])
                try:
                    self._json(202, result)
                    self.wfile.flush()
                finally:
                    reply = getattr(self.server, 'activation_reply', None)
                    if reply is not None:
                        reply.set()
                return
            if action not in ('preview', 'save'):
                raise SettingsError('未知配置操作')
            incoming = payload.get('configuration')
            env = incoming.get('environment') if isinstance(incoming, dict) else None
            if self.require_login and isinstance(env, dict) and env.get('AUTH_TOKEN') == '':
                raise SettingsError('此工位需要管理员密码。请填写新密码或保留现有密码。')
            if isinstance(env, dict) and 'PUBLIC_ORIGIN' in env:
                if (env['PUBLIC_ORIGIN'] != self.settings.effective()['environment']['PUBLIC_ORIGIN']
                        and (not self._private_web_authorized() or
                             (not self.headers.get('Authorization') and self._browser_share()))):
                    raise SettingsError('请从工位本机或使用主访问凭证设置工位对外地址', 403)
            if self.collector_link:
                from .remote_settings import validate_scope
                validate_scope(self.settings, 'web', payload.get('configuration'))
            return self._json(200, self.settings.save(payload.get('configuration'),
                              payload.get('revision'), preview=action == 'preview'))
        except (ValueError, OSError, UnicodeError) as error:
            # Validators may contain user-supplied strings. Keep passwords and
            # helper arguments out of diagnostics at this owner API boundary.
            message = str(error) if isinstance(error, SettingsError) else '配置校验或读写失败，请检查字段和配置文档'
            return self._json(getattr(error, 'status', 400), {'error': message})

    def _titanx_settings(self, action, payload):
        from . import titanx_setup
        runtime = getattr(self.server, 'titanx_runtime', None)
        if getattr(self.server, 'local_station_link', None) is not None and sys.platform == 'win32':
            from .titanx_windows import addon_status
            from .updates import installation_root
            runtime = addon_status(installation_root(), BASE)
        if self.collector_link or not titanx_setup.available(runtime):
            if action == 'titanx-status' and self._titanx_component_pending():
                local = self._local_package_install_available()
                component = {'version': __version__, 'local_install': local}
                receipts = self._update_receipts(include_error=local)
                for name in ('update_install_status', 'update_install_failure'):
                    receipt = receipts.get(name, {})
                    if receipt.get('component') == 'titanx' and receipt.get('version') == __version__:
                        component['state'] = receipt.get('state', 'failed')
                        component.update({key: receipt[key] for key in ('updated', 'exit_code', 'error') if key in receipt})
                        break
                return self._json(200, {'component': component})
            raise SettingsError('此入口需要在单机 DeckLab 上安装含 TitanX 组件的工位包', 409)
        if action == 'titanx-labs':
            use_saved = payload.get('use_saved', False)
            if type(use_saved) is not bool or use_saved and any(key in payload for key in ('api_url', 'api_token')):
                raise SettingsError('读取实验室时请选择使用已保存配置或填写平台凭据')
            labs = titanx_setup.saved_labs() if use_saved else titanx_setup.labs(payload)
            return self._json(200, {'labs': labs})
        if action in ('titanx-add-board', 'titanx-maintain'):
            titanx_setup.update_station(payload, self._collector_connection)
        if action == 'titanx-initialize':
            titanx_setup.initialize(payload.get('configuration'), self._collector_connection)
        return self._json(200, titanx_setup.status(
            self._collector_connection, check_platform=action == 'titanx-status', runtime=runtime))

    def _collector_connection(self, timeout=30):
        link = control_collector_link(getattr(self, 'server', None), self.collector_link)
        return collector_connection(self.collector_socket, link, timeout)

    def _close_revoked_sessions(self, grant):
        if grant['backend_confirmed_generation'] >= grant['revocation_generation']:
            return True
        reconciler = getattr(self.server, 'revocation_reconciler', None)
        if reconciler is not None:
            closed = reconciler.reconcile(grant)
            reconciler.notify()
            return closed
        return deliver_revocation(self.grant_store, self._collector_connection, grant)

    def _live_connection(self, key, connection_id):
        """Validate the human-selected attachment without opening a serial device."""
        connection = self._collector_connection(5)
        try:
            connection.request('GET', '/api/devices')
            result = connection.getresponse()
            data = result.read(4 * 1024 * 1024 + 1)
            if result.status != 200 or len(data) > 4 * 1024 * 1024:
                raise ValueError('collector device list unavailable')
            payload = json.loads(data)
            if not isinstance(payload, dict) or not isinstance(payload.get('devices'), list):
                raise ValueError('collector returned invalid device list')
            return any(item.get('key') == key and item.get('connection_id') == connection_id
                       and item.get('alive') is True for item in payload['devices'] if isinstance(item, dict))
        finally:
            connection.close()

    def _mcp_status(self):
        host = getattr(getattr(self, 'server', None), 'mcp_host', None)
        if host is None:
            return {'mcp_enabled': False, 'mcp_url': '/mcp', 'mcp_error': '服务端 MCP 尚未启用'}
        return host.snapshot()

    def _mcp_proxy(self):
        """Forward MCP unchanged; the ordinary API actor rewrite is inapplicable.

        Shared credentials keep their grant scope. Native HTTPS also accepts
        an explicit configured owner Bearer. Browser cookies, open access and
        trusted loopback do not supply owner credentials for this endpoint.
        """
        identity = access_identity(self)
        owner = (identity.owner and identity.credential == 'bearer'
                 and isinstance(getattr(self, 'connection', None), ssl.SSLSocket))
        grant = identity.grant if identity.credential != 'fleet-browser' else None
        if grant and grant.get('fleet_maintenance') and not self._tls_cookie():
            grant = None

        def drain():
            self.close_connection = True
            if self.command == 'POST':
                self._discard_denied_body(MCP_BODY_LIMIT)

        def deny(status, payload):
            drain()
            return self._json(status, payload)

        if not owner and not grant:
            drain()
            self.send_response(401)
            self.send_header('WWW-Authenticate', 'Bearer')
            self.send_header('Content-Type', 'application/json')
            self.send_header('Cache-Control', 'no-store')
            body = b'{"error":"a current agent grant or HTTPS owner Bearer is required","code":"unauthorized"}'
            self.send_header('Content-Length', str(len(body)))
            self.end_headers()
            self.wfile.write(body)
            return
        parsed = urlparse(self.path)
        if parsed.query or parsed.fragment:
            return deny(400, {'error': 'MCP credentials belong in the Authorization header'})
        server = getattr(self, 'server', None)
        if not public_mcp_host_allowed(server, self.headers.get('Host', '')):
            return deny(403, {'error': 'MCP Host is not an allowed public service address'})
        origin = self.headers.get('Origin')
        if origin:
            try:
                source = urlparse(origin)
            except ValueError:
                return deny(403, {'error': 'invalid MCP Origin'})
            if (source.scheme not in ('http', 'https') or source.username or source.password
                    or source.netloc.lower() != self.headers.get('Host', '').lower()
                    or (_public_https_authority(source.netloc) and source.scheme != 'https')
                    or source.path not in ('', '/') or source.query or source.fragment):
                return deny(403, {'error': 'MCP Origin does not match the public service'})
        host = getattr(getattr(self, 'server', None), 'mcp_host', None)
        target = host.target if host is not None else None
        if not target:
            return deny(503, {'error': self._mcp_status()['mcp_error'], 'code': 'unavailable'})
        started = time.monotonic()
        method = self.headers.get('Mcp-Method')

        def note(event, status):
            report = getattr(host, 'note_proxy', None)
            if report:
                caller = 'owner' if owner else grant.get('id', '')[:8]
                report(event, method, status, time.monotonic() - started, caller)

        slots = getattr(host, 'requests', None)
        if slots is not None and not slots.acquire(blocking=False):
            note('busy', 429)
            return deny(429, {'error': 'MCP 并发槽位已满，请稍后重试。如果持续出现，可能有会话未释放槽位，请查看 mcp-worker.log',
                              'code': 'busy'})
        try:
            if self.headers.get('Transfer-Encoding'):
                self.close_connection = True
                return self._json(400, {'error': 'transfer encoding unsupported'})
            try:
                length = int(self.headers.get('Content-Length') or 0)
            except ValueError:
                self.close_connection = True
                return self._json(400, {'error': 'bad content length'})
            if length < 0 or length > MCP_BODY_LIMIT:
                self.close_connection = True
                return self._json(413, {'error': 'MCP request body must be at most 65536 bytes'})
            body = self.rfile.read(length) if length else None
            if length and len(body) != length:
                self.close_connection = True
                return self._json(400, {'error': 'incomplete body'})
            request, reply_limit = _mcp_request(body)
            method = request.get('method')
            if self.command == 'POST' and method == 'subscriptions/listen':
                if 'id' not in request:
                    note('listen-rejected', 202)
                    self.send_response(202)
                    self.send_header('Content-Length', '0')
                    self.send_header('Cache-Control', 'no-store')
                    self.end_headers()
                    return
                note('listen-rejected', 200)
                return self._json(200, {'jsonrpc': '2.0', 'id': request['id'], 'error': {
                    'code': -32601, 'data': {'code': 'subscriptions-unsupported'},
                    'message': 'DeckLab 工位不提供服务端通知订阅，工具目录在网关启动后固定。请继续调用 tools/list。'}})
            headers = {name: self.headers[name] for name in (
                'Authorization', 'Content-Type', 'Accept', 'MCP-Protocol-Version',
                'Mcp-Session-Id', 'Last-Event-ID', 'Mcp-Method', 'Mcp-Name') if self.headers.get(name) is not None}
            if owner:
                headers['X-DeckLab-MCP-Owner'] = '1'
            elif grant:
                headers['X-DeckLab-MCP-Grant-Scope'] = grant['scope'] + (':' + grant['role'] if grant.get('role') else '')
            if getattr(host, 'proxy_secret', ''):
                headers['X-DeckLab-Gateway-Key'] = host.proxy_secret
                # Derive the same process-local task marker for both adapters.
                # Never accept a caller marker from the incoming request.
                marker = getattr(getattr(host, '_bridge', None), 'caller', None)
                if marker and method == 'tools/call':
                    caller = marker(headers, owner)
                    if caller:
                        headers['X-DeckLab-MCP-Caller'] = caller
            if length:
                headers['Content-Length'] = str(length)
            budget = MCP_TOOL_DEADLINE if method == 'tools/call' else MCP_METADATA_DEADLINE
            deadline = time.monotonic() + budget
            sent = False
            try:
                with closing(http.client.HTTPConnection(*target, timeout=min(10, budget))) as connection:
                    connection.request(self.command, '/mcp', body=body, headers=headers)
                    sent = True
                    connection.sock.settimeout(mcp_remaining(deadline))
                    result, data = _mcp_response(connection, deadline, reply_limit)
            except (TimeoutError, socket.timeout):
                if sent:
                    note('gateway-timeout', 504)
                    return self._json(504, {'code': 'gateway-timeout',
                                            'error': f'MCP 网关响应超时（{budget} 秒），请先核对操作结果'})
                note('gateway-timeout', 503)
                return self._json(503, {'error': 'MCP 网关连接或发送超时，请查看 mcp-worker.log'})
            except (OSError, http.client.HTTPException):
                return self._json(503, {'error': 'MCP 网关不可用，请检查服务端 MCP 运行状态并查看 mcp-worker.log'})
            if data is None:
                note('event-stream', 502)
                return self._json(502, {'code': 'event-stream-unsupported',
                                        'error': 'MCP 网关返回了事件流，工位只接受无状态 JSON 响应'})
            if len(data) > reply_limit:
                return self._json(502, {'error': 'MCP 响应超过服务上限'})
            self.send_response(result.status)
            for name in ('Content-Type', 'WWW-Authenticate', 'Allow', 'Mcp-Session-Id',
                         'MCP-Protocol-Version'):
                value = result.getheader(name)
                if value:
                    self.send_header(name, value)
            self.send_header('Content-Length', str(len(data)))
            self.send_header('Cache-Control', 'no-store')
            self.end_headers()
            self.wfile.write(data)
        except OSError:
            self.close_connection = True
        finally:
            if slots is not None:
                slots.release()

    @staticmethod
    def _task_reply(upstream, field):
        limit = 32 << 20
        raw = upstream.read(limit + 1)
        if len(raw) > limit:
            raise OSError('task response too large')
        try:
            value = json.loads(raw)[field]
        except (ValueError, KeyError, TypeError, RecursionError):
            raise OSError('invalid task response') from None
        if field == 'task' and isinstance(value, dict):
            return value
        if field == 'tasks' and isinstance(value, list) and all(isinstance(row, dict) for row in value):
            return value
        raise OSError('invalid task response')

    def _legacy_task_read(self, upstream, path, headers):
        """A Web-only upgrade can still have a collector that ignores the owner header."""
        parsed = urlparse(path)
        if parsed.path == '/api/task':
            task = self._task_reply(upstream, 'task')
            if identification_batch(task):
                return api_response(404, {'error': 'task not found'})
            return api_response(200, {'task': task})
        first = self._task_reply(upstream, 'tasks')
        if not first:
            return api_response(200, {'tasks': []})
        query = parse_qsl(parsed.query)
        params = dict(reversed(query))  # Match the collector's first nonempty value.
        limit, offset = int(params.get('limit', 20)), int(params.get('offset', 0))
        filters = [(k, v) for k, v in query if k != 'offset']

        def fetch(start):
            if start == offset:
                return first
            target = urlunparse(parsed._replace(query=urlencode(filters + [('offset', start)])))
            with closing(self._collector_connection()) as conn:
                conn.request('GET', target, headers=headers)
                page = conn.getresponse()
                if page.status != 200:
                    raise OSError('task history unavailable')
                return self._task_reply(page, 'tasks')

        return api_response(200, {'tasks': shared_task_page(fetch, limit, offset)})

    def _shared_task_allowed(self, task_id):
        # A legacy collector could cancel or recover the task before returning
        # its receipt. Check the immutable task identity before forwarding.
        if not isinstance(task_id, str) or not re.fullmatch('[0-9a-f]{24}', task_id):
            return False
        with closing(self._collector_connection()) as conn:
            target = urlunparse(('', '', '/api/task', '', urlencode({'id': task_id}), ''))
            conn.request('GET', target,
                         headers={'X-DeckLab-Actor': 'web', 'X-DeckLab-Owner': '0'})
            reply = conn.getresponse()
            if reply.status == 404:
                return False
            if reply.status != 200:
                raise OSError('task unavailable')
            task = self._task_reply(reply, 'task')
            return task.get('id') == task_id and not identification_batch(task)

    def _proxy(self, target_override=None):
        connection = None
        headers_sent = False
        try:
            route = urlparse(self.path).path
            if (route in ('/api/backend-settings', '/api/settings-health', '/api/settings-activate', '/api/local-update-lease')
                    or route.startswith('/api/desktop/reserved-')):
                return self._json(404, {'error': 'not found'})
            grant = self._agent_grant()
            if self.headers.get('Authorization', '').startswith(BEARER_GRANT_PREFIXES) and grant is None:
                return self._json(401, {'error': 'Agent 授权已撤销或过期', 'code': 'unauthorized'})
            agent_actor = grant['actor'] if grant else self._agent_actor()
            allocation = (grant or {}).get('fleet_maintenance', {}).get('allocation_id')
            fleet_browser = access_identity(self).credential == 'fleet-browser'
            if fleet_browser and self.command == 'POST' and not browser_auth.same_origin(self):
                self.close_connection = True
                self._discard_denied_body(4096)
                return self._json(403, {'error': '请从当前工位页面操作'})
            try:
                tab = read_client_id(self.headers) if self.command == 'POST' and (not agent_actor or fleet_browser) else None
            except ValueError as error:
                return self._json(400, {'error': str(error)})
            if grant and grant['scope'] == 'connection' and route.startswith('/api/desktop/'):
                return self._json(403, {'error': '图形操作需要已登记板卡范围的授权'})
            if grant and grant['scope'] == 'connection' and route in ('/api/image-download', '/api/image-catalog', '/api/image-library'):
                return self._json(403, {'error': '镜像操作需要设备或全部设备范围的授权'})
            scoped_maintainer = device_maintainer(grant)
            scoped_image_workspace = scoped_maintainer and route in ('/api/image-workspace', '/api/image-prepare')
            if (self.command == 'POST' and agent_actor and route.removeprefix('/api/') in BOARD_METADATA_WRITES
                    and not scoped_maintainer):
                return self._json(403, {'error': '修改设备标签或日志别名需要单板维护授权'})
            scoped_flash_list = scoped_maintainer and route == '/api/flash-discover'
            if grant and grant['scope'] != 'all' and route == '/api/flash-discover' and not scoped_flash_list:
                return self._json(403, {'code': 'usb-discovery-scope-required',
                    'error': '当前 MCP 授权无法列出未核实的 USB 设备。请让同事在网页打开目标板的「刷机工作区」，'
                             '选择实际 USB 端口并读取板载身份。核对板号后，点「复制 USB 目标信息」并交给 AI。'
                             '也可以由主访问用户或持全部设备授权的 AI 执行 list_flash_targets。'})
            if agent_actor and route in ('/api/control-slots', '/api/identify-batch', '/api/usb-download-resolve'):
                return self._json(403, {'error': '只有管理员可以管理工位接线'})
            member = self._browser_collaborator()
            if route == '/api/port-history':
                # Primary access keeps working even when this browser still
                # carries a share or collaborator cookie from another visit.
                if not self._owner_authorized() and (member or self._browser_share()):
                    return self._json(403, {'error': PORT_HISTORY_DENIED})
                if not self._owner_authorized():
                    query = parse_qsl(urlparse(self.path).query, keep_blank_values=True)
                    if not (grant and grant['scope'] in ('device', 'connection')):
                        return self._json(403, {'error': PORT_HISTORY_DENIED})
                    if any(name not in ('serial', 'limit') for name, _ in query):
                        return self._json(403, {'error': PORT_HISTORY_DENIED})
                    serials = [value for name, value in query if name == 'serial']
                    if len(serials) != 1 or not serials[0]:
                        return self._json(403, {'error': PORT_HISTORY_DENIED})
                    if grant['scope'] == 'device' and serials[0] != grant['serial']:
                        return self._json(403, {'error': PORT_HISTORY_DENIED})
                    # A connection grant's serial is matched against the live
                    # attachment by the collector through X-DeckLab-Connection.
            desktop_setup = route in ('/api/desktop/quick-open', '/api/desktop/login-stage')
            if (desktop_setup and not (self._owner_authorized() or scoped_maintainer
                                      or member and collaboration_allows(member, 'POST', route))):
                return self._json(403, {'error': '自动连接需要网页操作权限或单板维护授权'})
            if route == '/api/desktop/preview' and not (self._private_web_authorized() or member or scoped_maintainer):
                return self._json(403, {'error': '旁观桌面需要网页协作权限或单板维护授权'})
            desktop_clipboard = route == '/api/desktop/clipboard'
            if desktop_clipboard:
                clipboard_authorized = scoped_maintainer or not agent_actor and (self._private_web_authorized() or member)
                if not clipboard_authorized or self.headers.get('Sec-Fetch-Site') == 'cross-site':
                    return self._json(403, {'error': '剪贴板仅限桌面主操作者'})
                if self.command == 'POST' and self.headers.get_content_type() != 'application/json':
                    return self._json(400, {'error': '需要 application/json 请求'})
            if route == '/api/desktop/configure' and (agent_actor or not self._owner_authorized()):
                return self._json(403, {'error': '配置桌面连接需要主访问身份'})
            if agent_actor and route == '/api/probe-settings':
                return self._json(403, {'error': '只有网页操作者可以管理探测命令'})
            if grant and self.command == 'POST' and route in self.agent_denied_posts:
                return self._json(403, {'error': 'Agent 分享令牌不能执行平台管理操作'})
            # The collector re-checks this maintainer's board scope and the center exclusion.
            recovery_maintainer = (None if self._owner_authorized()
                                   else maintainer_recovery.edge_principal(grant, member))
            if agent_actor and self.command == 'POST' and route == '/api/flash-recovery' and not (
                    grant and recovery_maintainer):
                return self._json(403, {'error': '确认板卡刷机恢复需要板卡维护权限'})
            if grant and self.command == 'POST' and route in self.session_handoff_routes and not (
                    grant['scope'] == 'device' and grant.get('role') == 'maintainer'):
                return self._json(403, {'error': '接管或交还共享终端需要单板维护授权'})
            if grant and grant['scope'] != 'all' and route in ('/api/health', '/api/diagnostics'):
                return self._json(403, {'error': '此令牌仅允许访问指定设备'})
            if grant and grant['scope'] == 'connection' and route == '/api/boot-compare':
                return self._json(403, {'error': '当前连接授权不允许比较其他设备的启动档案'})
            if self.headers.get('Transfer-Encoding'):
                return self._json(400, {'error': 'transfer encoding unsupported'})
            length = int(self.headers.get('Content-Length') or 0)
            limit = body_limit(route)
            if length < 0 or length > limit:
                return self._json(413, {'error': 'body must be at most %d bytes' % limit})
            body = self.rfile.read(length) if length else None
            if length and len(body) != length:
                return self._json(400, {'error': 'incomplete body'})
            if member and self.command == 'POST':
                if (self.headers.get('Sec-Fetch-Site') == 'cross-site'
                        or self.headers.get('Content-Type', '').split(';')[0].strip().lower() != 'application/json'):
                    return self._json(403, {'error':'请在同一工位页面操作'})
                operation = load_object(body or b'')
                if not collaboration_allows(member, 'POST', route, operation):
                    return self._json(403, {'code':'collaboration-permission-required', 'error':'当前分享权限不包含此操作'})
                operation['actor'] = 'web'
                body = json.dumps(operation, separators=(',', ':'), ensure_ascii=False).encode()
                length = len(body)
                if length > limit:
                    return self._json(413, {'error':'请求内容超出大小限制'})
            share_token = (self._browser_share_token() if self.command == 'POST'
                           and not self.headers.get('Authorization') and not self._owner_authorized() else '')
            share_client = None
            if share_token and route == '/api/adb-connect':
                return self._json(403, {'error': '请通过网页的「ADB 会话」新建共享终端'})
            if (self.command == 'POST' and route == '/api/desktop/discover'
                    and not self._owner_authorized()):
                try:
                    discovery = load_object(body or b'')
                except (ValueError, AttributeError):
                    return self._json(400, {'error': 'bad json'})
                if any(key in discovery for key in ('host', 'port', 'provider')):
                    return self._json(403, {'error': '手工指定桌面探测目标需要主访问身份'})
            sequence_preset = False
            if self.command == 'POST' and route == '/api/flash-target':
                try:
                    action = load_object(body or b'').get('action')
                    sequence_action = isinstance(action, str) and action in FASTBOOT_SEQUENCE_ACTIONS
                    sequence_preset = sequence_action and action in FASTBOOT_PRESET_ACTIONS
                    sequence_maintainer = (grant and grant.get('role') == 'maintainer'
                                           and grant['scope'] in ('device', 'all')
                                           or member and member['role'] == 'maintainer')
                    if not self._owner_authorized() and (action == 'eeprom-read' and not (share_token or scoped_maintainer)
                            or action == 'eeprom-save' or sequence_action and not sequence_maintainer):
                        return self._json(403, {'error': '此刷机操作需要主访问身份'})
                except (ValueError, AttributeError):
                    return self._json(400, {'error': 'bad json'})
            if (self.command == 'POST' and route == '/api/desktop/input'
                    and not self._private_web_authorized()):
                try:
                    if load_object(body or b'').get('action') == 'secret':
                        return self._json(403, {'error': '口令输入仅限控制机主访问身份'})
                except (ValueError, AttributeError):
                    return self._json(400, {'error': 'bad json'})
            if self.command == 'POST' and route == '/api/task-start' and not self._owner_authorized():
                try:
                    task_payload = load_object(body or b'')
                    kind = task_payload.get('kind')
                    if kind == 'board-test':
                        source = task_payload.get('source')
                        team = grant and grant['scope'] in ('device', 'all') and source == 'titanx'
                        local = scoped_maintainer and source is None
                        if not (team or local) or 'retry' in task_payload:
                            return self._json(403, {'error': '运行用例需要已登记板卡的维护授权'})
                    if kind == 'adb-connect' and 'recover_from' in task_payload:
                        return self._json(403, {'error': 'ADB 服务恢复仅限主访问身份'})
                    if kind == 'adb-connect' and share_token and not member:
                        share_client = tab or task_payload.get('client_id') or ''
                    elif kind in ('adb-command', 'ssh-command', 'serial-command', 'adb-connect') and not (grant or member):
                        return self._json(403, {'error': '板端命令需要主访问身份或 Agent 授权'})
                except (ValueError, AttributeError):
                    return self._json(400, {'error': 'bad json'})
            if (self.command == 'POST' and route == '/api/task-recovery' and not self._owner_authorized()
                    and recovery_maintainer is None):
                return self._json(403, {'error': '只有工位管理员或板卡维护者可以确认任务恢复'})
            if self.command == 'POST' and route == '/api/flash-calibrate' and not self._owner_authorized():
                return self._json(403, {'error': 'USB calibration requires the web owner'})
            if self.command == 'POST' and route == '/api/input-release' and not self._owner_authorized():
                try:
                    release = load_object(body or b'')
                except (ValueError, AttributeError):
                    return self._json(400, {'error': 'bad json'})
                if (release.get('scope') == 'board' and release.get('execution_lease') is None
                        and recovery_maintainer is None):
                    return self._json(403, {'error': '只有工位管理员或板卡维护者可以确认板卡占用恢复'})
            if self.command == 'POST' and route in (
                    '/api/send', '/api/session-send', '/api/session-resize', '/api/session-close',
                    '/api/session-takeover', '/api/session-release'):
                command = load_object(body or b'')
                if grant and route in self.session_handoff_routes:
                    revision, attachment = command.get('control_revision'), command.get('connection_id')
                    if (terminal_channel(command.get('sid')) not in ('adb', 'ssh') or type(revision) is not int
                            or not 0 <= revision < 2 ** 53 or not isinstance(attachment, str) or not attachment):
                        return self._json(400, {'error': '需要当前连接编号、共享终端编号和终端控制版本'})
                adb = str(command.get('sid', '')).startswith('adb')
                if member:
                    pass  # Collector input ownership still applies to every collaborator.
                elif adb and share_token and route != '/api/session-takeover':
                    share_client = tab or command.get('client_id') or ''
                elif route == '/api/session-release' and not (grant or self._owner_authorized()):
                    return self._json(403, {'error': '释放共享终端需要主访问身份或设备授权'})
                elif adb and ((not grant and not self._owner_authorized()) or grant and grant['scope'] == 'connection'):
                    return self._json(403, {'error': 'ADB 终端需要主访问身份或板卡授权'})
            share_creator = ''
            if share_client is not None:
                if self.headers.get('Sec-Fetch-Site') == 'cross-site':
                    return self._json(403, {'error': '请在同一工位页面操作共享 ADB 会话'})
                if not share_client or not valid_client_id(share_client):
                    return self._json(400, {'error': '请从原网页打开或操作分享的 ADB 会话'})
                share_creator = hmac.new(self.auth_token.encode(), (share_token + '\0' + share_client).encode(),
                                         hashlib.sha256).hexdigest()[:16]
            target_path = target_override or self.path
            if self.command == 'POST' and agent_actor:
                try:
                    payload = load_object(body or b'')
                except (UnicodeDecodeError, ValueError, AttributeError):
                    return self._json(400, {'error': 'bad json'})
                if grant and grant.get('role') and not collaboration_allows(
                        dict(grant, delegate=False), 'POST', route, payload, agent=True):
                    return self._json(403, {'code':'collaboration-permission-required',
                                            'error':'此操作超出当前 Agent 的角色权限'})
                if ('association' in payload and (route == '/api/identify'
                        or route == '/api/task-start')):
                    return self._json(403, {'error': 'Agent 令牌不能确认关联历史档案'})
                if (route == '/api/flash-selection' and payload.get('action') == 'skip-verification'
                        and not scoped_maintainer):
                    return self._json(403, {'error': '跳过剩余回读校验需要原任务的单板维护授权'})
                if grant and grant['scope'] == 'connection' and payload.get('target_id'):
                    return self._json(403, {'error': 'USB 刷机需要设备或全部设备范围的授权'})
                if grant and grant['scope'] == 'device':
                    if (not (sequence_preset or scoped_image_workspace or payload.get('key') or payload.get('target_id'))
                            and route not in ('/api/task-cancel', '/api/task-recovery',
                                              '/api/artifact-append', '/api/artifact-seal', '/api/artifact-delete')):
                        return self._json(403, {'error': '此令牌需要指定设备 key 或已核实的 USB 目标'})
                    copying_example = sequence_preset and payload.get('action') == 'sequence-save' and 'example_id' in payload
                    if not sequence_preset or copying_example:
                        payload['serial'] = grant['serial']
                if grant and grant['scope'] == 'connection':
                    terminal_task = route == '/api/task-start' and payload.get('kind') in ('adb-connect', 'ssh-connect')
                    if terminal_task or route in ('/api/adb-connect', '/api/ssh-connect'):
                        return self._json(403, {'error': '建立 SSH 或 ADB 会话需要板卡授权。请在设备页生成板卡授权。',
                                                'code': 'board-grant-required'})
                    if route == '/api/task-start' and payload.get('resolve_flash_target'):
                        return self._json(403, {'error': '检测刷机目标需要已登记板卡范围的授权'})
                    if route == '/api/task-start' and payload.get('kind') in ('adb-command', 'ssh-command', 'serial-command'):
                        return self._json(403, {'error': '板端命令需要已登记板卡范围的授权'})
                    if (route == '/api/task-start' and payload.get('kind') in ('file-upload', 'file-download')
                            and payload.get('channel', 'serial') != 'serial'):
                        return self._json(403, {'error': 'ADB 和 SSH 文件传输需要已登记板卡范围的授权'})
                    if (route in ('/api/flash-plan', '/api/flash-selection', '/api/flash-stream')
                            or route == '/api/task-start' and payload.get('kind') in ('flash', 'nor-backup', 'ram-boot')):
                        return self._json(403, {'error': '刷机需要已登记板卡范围的授权'})
                    if not payload.get('key') and route not in ('/api/task-cancel',
                            '/api/artifact-append', '/api/artifact-seal', '/api/artifact-delete'):
                        return self._json(403, {'error': '此令牌需要指定设备 key'})
                    payload.pop('serial', None)
                    payload['connection_id'] = grant['connection_id']
                if (grant and grant['scope'] != 'all' and route == '/api/task-start'
                        and payload.get('kind') == 'file-copy'):
                    return self._json(403, {'error': '板间复制需要所有设备范围的令牌'})
                if grant and route == '/api/identify' and payload.get('init_boot_marker'):
                    return self._json(403, {'error': 'Agent 分享令牌不能创建板端身份标记'})
                if grant and route == '/api/task-start' and (
                        payload.get('kind') == 'ssh-enable' or payload.get('init_boot_marker')):
                    return self._json(403, {'error': 'Agent 分享令牌不能执行此平台管理任务'})
                if allocation:
                    if route in ('/api/input-claim', '/api/input-renew', '/api/input-release') and (
                            route == '/api/input-renew' or payload.get('scope') == 'board'):
                        return self._json(409, {'code': 'maintenance-lease-managed-by-center',
                                                'error': '中心已为本次分配占用板卡。请在中心续租或释放。'})
                    try:
                        node = getattr(self.server, 'fleet_node', None)
                        if not node:
                            raise FleetError('工位无法确认当前中心租约', 503, 'maintenance-lease-unavailable')
                        lease, _ = node.maintenance_lease(grant['fleet_maintenance'], grant['serial'])
                    except FleetError as error:
                        return self._json(error.status, {'error': str(error), 'code': error.code})
                    if payload.get('key') and (payload['key'] != lease['key'] or
                            payload.get('connection_id') not in (None, '', lease['binding'])):
                        return self._json(409, {'error': '板卡连接与中心分配不一致', 'code': 'maintenance-binding-changed'})
                    if payload.get('key'):
                        payload['connection_id'] = lease['binding']
                    payload['execution_lease'] = {'id': lease['lease_id'], 'generation': lease['generation'],
                                                  'token': lease['token'], 'delegate': agent_actor}
                payload['actor'] = agent_actor
                body = json.dumps(payload, ensure_ascii=False).encode('utf-8')
                length = len(body)
                if length > limit:
                    return self._json(413, {'error': 'body must be at most %d bytes' % limit})
            elif grant and grant['scope'] != 'all' and not scoped_flash_list and route not in (
                    '/api/devices', '/api/capabilities', '/api/port-history'):
                parsed = urlparse(self.path)
                query = parse_qsl(parsed.query, keep_blank_values=True)
                if route == '/api/boot-compare':
                    left = [value for name, value in query if name == 'left_serial']
                    right = [value for name, value in query if name == 'right_serial']
                    if left != [grant['serial']] or right != [grant['serial']]:
                        return self._json(403, {'error': '此令牌只能比较同一授权设备的启动日志'})
                else:
                    if (not any(name == 'key' and value for name, value in query)
                            and not (route in ('/api/tasks', '/api/task', '/api/flash-events', '/api/artifact', '/api/artifact-download',
                                              '/api/image-catalog', '/api/image-library')
                                     or grant['scope'] == 'device' and any(name == 'target_id' and value for name, value in query))):
                        return self._json(403, {'error': '此令牌需要指定设备 key'})
                    binding = route == '/api/hardware' and (('adb_binding', '1') in query
                                                           or ('adb_discovery', 'start') in query)
                    if binding and grant['scope'] != 'device':
                        return self._json(403, {'error': '查询 ADB 接线需要已登记板卡范围的授权'})
                    if binding and [v for k, v in query if k == 'serial'] != [grant['serial']]:
                        return self._json(403, {'error': '板号与授权范围不符'})
                    capture = route == '/api/activity' and ('capture', '1') in query
                    terminal_read = route in ('/api/session', '/api/session-events', '/api/sessions') or (
                        route == '/api/input-owner' and ('scope', 'serial') in query)
                    verify_attachment = binding or route in ('/api/team-test-cases', '/api/board-test-cases') or (
                        (capture or terminal_read or route == '/api/desktop/preview') and grant['scope'] == 'device')
                    strip = ('serial',) if verify_attachment else ('serial', 'connection_id')
                    query = [(name, value) for name, value in query if name not in strip]
                    if grant['scope'] == 'device':
                        query.append(('serial', grant['serial']))
                    else:
                        query.append(('connection_id', grant['connection_id']))
                    target_path = urlunparse(parsed._replace(query=urlencode(query)))
            headers = {'Content-Type': self.headers.get('Content-Type', 'application/json'),
                       'Content-Length': str(length)} if length else {}
            if tab is not None:
                headers[CLIENT_ID_HEADER] = tab
            flash_routes = ('/api/flash-target', '/api/flash-capabilities', '/api/flash-discover', '/api/image-library')
            task_read = route in ('/api/tasks', '/api/task')
            task_action = route in ('/api/task-cancel', '/api/task-recovery', '/api/flash-recovery')
            flash_events = route == '/api/flash-events'
            window = (next((v for k, v in parse_qsl(urlparse(target_path).query) if k == 'task_window'), '')
                      if route == '/api/logs' else '')
            task_route = task_read or task_action or flash_events or bool(window)
            if task_route or route in ('/api/devices', '/api/task-start', '/api/rescue', '/api/identify',
                                       '/api/port-history', '/api/identify-batch', '/api/usb-download-resolve',
                                       '/api/port-aliases', *flash_routes):
                headers['X-DeckLab-Owner'] = '1' if self._owner_authorized() else '0'
            if share_creator:
                headers['X-DeckLab-ADB-Share-Creator'] = share_creator
            flash_browser_maintainer = member and member['role'] == 'maintainer' and route in flash_routes
            # Task admission records a center maintainer under their scoped actor.
            # The collaborator receipt is for browser actions run as actor 'web'.
            participant = grant if fleet_browser and route != '/api/task-start' else member
            if participant and (self.command == 'POST' or flash_browser_maintainer):
                headers['X-DeckLab-Collaborator'] = json.dumps({'id':participant['id'], 'name':participant['name']}, ensure_ascii=True)
            if flash_browser_maintainer:
                headers['X-DeckLab-Flash-Maintainer'] = '1'
            if recovery_maintainer and (self.command == 'POST' and route in maintainer_recovery.RECOVERY_ROUTES
                                        or self.command == 'GET' and route == '/api/task'):
                headers[maintainer_recovery.RECOVERY_HEADER] = maintainer_recovery.header_value(recovery_maintainer)
            if route == '/api/artifact-download' and self.headers.get('Range') is not None:
                headers['Range'] = self.headers['Range']
            if scoped_maintainer and route.startswith('/api/desktop/'):
                headers['X-DeckLab-Desktop-Maintainer'] = '1'
            if agent_actor or task_route or route in ('/api/artifact', '/api/artifact-download', '/api/hardware', '/api/board-test-cases', '/api/team-test-cases',
                                       '/api/flash-capabilities', '/api/flash-events', '/api/image-catalog', '/api/image-library',
                                       '/api/port-history', '/api/identify-batch', '/api/usb-download-resolve'):
                headers['X-DeckLab-Actor'] = agent_actor or 'web'
            headers.update(collector_grant_headers(grant))
            if allocation and self.command == 'POST':
                headers['X-DeckLab-Fleet-Delegate'] = '1'
            events = self.command == 'GET' and route == '/api/session-events'
            if events and self.headers.get('Last-Event-ID'):
                headers['Last-Event-ID'] = self.headers['Last-Event-ID']
            # Serial identification may wait for a complete framed response.
            # SSH enable can install packages, while SSH connect may configure
            # root access via the serial console after an auth failure.
            # Keep the control-plane socket open for those operations; a 30s
            # proxy timeout otherwise closes the browser request while the
            # collector is still working, leaving the board identified but the UI
            # showing a spurious "Failed to fetch".
            slow = self.command == 'POST' and urlparse(self.path).path in (
                '/api/identify', '/api/ssh-enable', '/api/ssh-connect', '/api/rescue',
                '/api/file-transfer/start', '/api/file-transfer/chunk', '/api/file-transfer/batch',
                '/api/file-transfer/finish', '/api/file-transfer/abort', '/api/artifact-seal', '/api/flash-plan',
                '/api/flash-selection', '/api/flash-target')
            timeout = 300 if slow else 30
            restricted_task = task_route and headers['X-DeckLab-Owner'] != '1'
            if (restricted_task and (window or task_action) and (not agent_actor or route in ('/api/task-recovery', '/api/flash-recovery'))
                    and not self._shared_task_allowed(window or load_object(body or b'').get('id'))):
                return self._json(404, {'error': 'task not found'})
            if grant and self._agent_grant() is None:
                return self._json(401, {'error': 'Agent 授权已撤销或过期', 'code': 'unauthorized'})
            if member:
                current = self._current_collaborator()
                if not current or not collaboration_allows(current, self.command, route,
                        operation if self.command == 'POST' else None):
                    return self._json(403, {'error':'协作权限已更改，请刷新页面', 'code':'collaboration-permission-required'})
            connection = self._collector_connection(timeout)
            connection.request(self.command, target_path, body=body, headers=headers)
            response = connection.getresponse()
            if grant and route == '/api/session' and self._agent_grant() is None:
                return self._json(401, {'error': 'Agent 授权已撤销或过期', 'code': 'unauthorized'})
            if self.collector_link and response.status == 401:
                return self._json(503, {'error': '后端节点认证失败，请检查节点间访问密钥', 'code': 'backend-unavailable'})
            if (restricted_task and flash_events and response.status == 200 and not agent_actor
                    and response.getheader('X-DeckLab-Task-Scope') != '2'):
                task_id = next((v for k, v in parse_qsl(urlparse(target_path).query) if k == 'id'), '')
                if not self._shared_task_allowed(task_id):
                    return self._json(404, {'error': 'flash task not found'})
            if (restricted_task and task_read and response.status == 200
                    and (not agent_actor or recovery_maintainer and route == '/api/task')
                    and response.getheader('X-DeckLab-Task-Scope') != '2'):
                result = self._legacy_task_read(response, target_path, headers)
                if member and not self._current_collaborator():
                    return self._json(403, {'error': '协作权限已更改，请刷新页面'})
                return self._json(result.status, result.payload)
            if grant and grant['scope'] != 'all' and route == '/api/devices' and response.status == 200:
                directory = scoped_device_directory(response, grant)
                return self._json(directory.status, directory.payload)
            if scoped_flash_list and response.status == 200:
                raw = response.read(4 * 1024 * 1024 + 1)
                if len(raw) > 4 * 1024 * 1024:
                    return self._json(503, {'error': 'USB 清单暂时不可用'})
                targets = load_object(raw).get('targets', [])
                if not isinstance(targets, list) or not self._agent_grant():
                    return self._json(403, {'error': '板卡授权已变更'})
                scoped = [row for row in targets if isinstance(row, dict) and row.get('serial') == grant['serial']
                          and (row.get('console_link') or {}).get('state') not in ('mismatch', 'ambiguous')]
                return self._json(200, {'targets': scoped})
            streaming = events and response.status == 200
            if streaming:
                if not admit_terminal_stream(self):
                    return self._json(503, TERMINAL_STREAM_LIMIT)
                self.close_connection = True
            self.send_response(response.status)
            for name in ('Content-Type', 'Cache-Control', 'Content-Disposition', 'X-Checksum-SHA256', 'Content-Range'):
                value = response.getheader(name)
                if value:
                    self.send_header(name, value)
            length = response.getheader('Content-Length')
            if length is not None:
                self.send_header('Content-Length', length)
            if streaming:
                self.send_header('Connection', 'close')
            self.end_headers()
            headers_sent = True
            if streaming:
                # A normal read(65536) waits for a full buffer or EOF; SSE must
                # forward each line immediately, including idle heartbeats.
                while True:
                    line = response.readline(65536)
                    if not line:
                        break
                    if (grant and not self._agent_grant() or member and not self._current_collaborator()):
                        break
                    self.wfile.write(line)
                    self.wfile.flush()
                return
            while True:
                chunk = response.read(65536)
                if not chunk:
                    break
                if ((route == '/api/artifact-download' and grant and not self._agent_grant())
                        or member and not self._current_collaborator()):
                    self.close_connection = True
                    break
                self.wfile.write(chunk)
        except ssl.SSLCertVerificationError:
            if not headers_sent:
                self._json(503, {'error': 'collector unavailable', 'code': 'backend-unavailable',
                                 'detail': 'backend TLS certificate verification failed'})
        except ValueError:
            if not headers_sent:
                self._json(400, {'error': 'bad content length'})
        except (OSError, http.client.HTTPException, TimeoutError) as error:
            if not headers_sent:
                self._json(503, {'error': 'collector unavailable', 'detail': 'backend connection failed' if self.collector_link else str(error)})
        finally:
            if connection is not None:
                connection.close()

    def _default_station_https(self):
        origins = _managed_https_origins(self.server)
        node = getattr(self.server, 'fleet_node', None)
        if not origins or not node or self._tls_cookie() or not node.snapshot().get('self_enrolled'):
            return ''
        if self._direct_loopback_origin():
            return origins[0]
        try:
            host, port = _mcp_authority(self.headers.get('Host', ''))
            address, listener_port = self.connection.getsockname()[:2]
            if (port or 80) == listener_port and ip_address(host) == ip_address(address):
                return next((origin for origin in origins if urlparse(origin).hostname == host), '')
        except (AttributeError, OSError, ValueError):
            pass
        return ''

    def do_GET(self):
        route = urlparse(self.path).path
        if route in ('/', '/index.html', '/login') and (destination := self._default_station_https()):
            return browser_auth.redirect(self, destination + route + browser_auth.setup_query(self.path))
        if route == '/mcp':
            return self._mcp_proxy()
        if route == '/fleet-maintenance':
            return maintenance_exchange(self)
        if route.startswith('/share/'):
            return self._accept_share(route[len('/share/'):])
        if route == '/manage':
            return self._manage_sign_in()
        if route in ('/login', '/setup'):
            if self.auth_token and self._owner_authorized():
                return browser_auth.redirect(self, '/' + browser_auth.setup_query(self.path))
            return browser_auth.page(self, 'setup' if self.require_login and not self.auth_token else 'login')
        if route == '/DeckLab-Root-CA.cer':
            ca = getattr(self.server, 'https_ca', None)
            if not ca:
                return self._json(404, {'error': 'no local CA'})
            self.send_response(200)
            self.send_header('Content-Type', 'application/pkix-cert')
            self.send_header('Content-Length', str(len(ca)))
            self.end_headers()
            self.wfile.write(ca)
            return
        if route == '/decklabctl.py':
            return super().do_GET()
        if route in ('/', '/index.html') and self.require_login and not self._authorized():
            return browser_auth.redirect(self, '/login' + browser_auth.setup_query(self.path) if self.auth_token else '/setup')
        if self._require_auth():
            return
        if route.startswith('/api/') and self._collaboration_denied('GET', route):
            return
        if route == '/api/collaborators':
            return self._collaborators()
        if route == '/api/desktop/stream':
            from .desktop_proxy import proxy
            return proxy(self)
        if route == '/api/settings':
            return self._settings_request()
        if route == '/api/plugins/board-control':
            return self._board_driver_components()
        if route == '/api/fleet-node':
            return fleet_settings(self)
        if route == '/api/board-visual-test':
            return self._board_visual_test_result()
        if route == '/api/visual-case-run':
            query = dict(parse_qsl(urlparse(self.path).query, keep_blank_values=True))
            if 'serial' in query:
                # History is a read of the saved run files. It is available even
                # while the independently deployed executor is on an older build.
                return self._visual_case_runs(route, history=query)
        if route in AGENT_GET_ROUTES:
            return self._agent_route(route)
        if route == '/api/visual-login-account':
            return self._visual_login_account()
        if route == '/api/components/desktop':
            if not self._owner_authorized():
                return self._json(403, {'error': '只有主访问身份可以管理工位组件'})
            if self.collector_link:
                return self._json(409, {'error': '请在运行采集器的工位安装同版本桌面组件'})
            from .updates import UpdateError, desktop_installed, desktop_package, platform_name, station_profile
            try:
                target = platform_name()
                if not station_profile() or desktop_installed(target):
                    return self._json(200, {'needed': False})
                if dict(parse_qsl(urlparse(self.path).query)).get('status') == '1':
                    return self._json(200, {'needed': True, 'version': __version__})
                package = desktop_package(__version__, target)
                return self._json(200, {'needed': True, 'version': __version__, 'platform': target,
                                        'local_install': self._local_package_install_available(), 'package': package})
            except UpdateError as error:
                return self._json(503, {'error': str(error)})
        if route == '/api/update-status':
            return self._station_update_status()
        if route == '/api/update-web-rollback':
            return self._web_rollback()
        if route == '/api/update-check':
            if not self._owner_authorized():
                return self._json(403, {'error': '需要主访问凭证才能检查更新'})
            from .updates import UpdateError, check_update, installation_root
            try:
                update = check_update()
                local_update = (update['platform'] in ('linux', 'windows')
                                and self._local_update_origin() is not None)
                update['local_install'] = local_update and not getattr(self.server, 'web_update_only', False)
                web_update = local_update and self.web_assets_enabled and not self.collector_link
                windows_status = getattr(self.server, 'windows_web_update_status', None)
                if update['platform'] == 'windows' and callable(windows_status) and self._direct_loopback_origin():
                    status = self._web_update_readiness(local_update)
                    update['web_update_status'] = status
                    web_update = status == 'ready'
                if web_update:
                    from .web_assets_update import compatible_release
                    try:
                        root = installation_root() if update['platform'] == 'windows' else self.static_root
                        binding = compatible_release(update, root,
                            active_version=self.web_assets.version if self.web_assets else None,
                            runtime_supported=self.web_runtime_supported, platform=update['platform'])
                    except (OSError, ValueError, http.client.HTTPException):
                        binding = None
                    if binding:
                        update['web_component'] = {'version': binding['version'], 'size': binding['size'], 'can_install': True}
                update.pop('web_package', None)
                update.pop('web_metadata', None)
                return self._json(200, update)
            except UpdateError as error:
                return self._json(503, {'error': str(error)})
        if route == '/api/team-test-cases':
            if not self._owner_authorized():
                grant = self._agent_grant()
                if not grant or grant['scope'] not in ('device', 'all'):
                    return self._json(403, {'error': '读取团队用例需要已登记板卡的授权'})
            return self._proxy()
        if route in ('/api/usb-topology', '/api/usb-throughput'):
            if not self._owner_authorized():
                return self._json(403, {'error': '查看控制机 USB 拓扑需要主访问凭证'})
            return self._proxy()
        if route == '/api/board-test-cases':
            if not (self._owner_authorized() or device_maintainer(self._agent_grant())):
                return self._json(403, {'error': '读取本地用例需要工位管理员或单板维护授权'})
            return self._proxy()
        if route in ('/api/device-preferences', '/api/control-slots', '/api/port-aliases'):
            if not self._owner_authorized():
                return self._json(403, {'error': '只有主访问凭证可以管理此配置'})
            return self._proxy()
        if route == '/api/settings-health':
            return self._json(404, {'error': 'not found'})
        if route == '/api/access':
            identity = access_identity(self)
            grant = identity.grant
            maintainer = identity.credential == 'fleet-browser'
            receipts = self._update_receipts(include_error=True) if self._local_update_origin() else {}
            tls = isinstance(getattr(self, 'connection', None), ssl.SSLSocket)
            scheme = 'https' if tls else 'http'
            listener_port = getattr(self.server, 'server_address', ('', 8898))[1]
            local_host = '127.0.0.1'
            if self.organization_https:
                local_host = url_host(self.server.server_address[0])
                scheme = 'http'  # The management URL always uses the private HTTP listener.
            elif tls:
                listener_port = getattr(self.server, 'https_port', listener_port)
            https = getattr(self.server, 'https_status', None) or {}
            native_bind = getattr(self.server, 'bind_host', getattr(self.server, 'server_address', ('',))[0])
            share_https_port = (https.get('port') if https.get('state') == 'active'
                                and native_bind not in ('127.0.0.1', '::1', 'localhost')
                                and not getattr(self.server, 'organization_https_bind', None) else None)
            return self._json(200, {'version': __version__,
                                    'package_version': installation_version(self.static_root),
                                    'web_component_version': self.web_assets.version if self.web_assets else None,
                                    'grant_scope': grant['scope'] if grant else None,
                                    'grant_role': grant.get('role') or None if grant else None,
                                    'grant_actor': grant['actor'] if grant and grant['scope'] == 'device'
                                                     and grant.get('role') == 'maintainer' else None,
                                    'grant_expires': grant['expires'] if grant else None,
                                    'fleet_allocation_id': (grant or {}).get('fleet_maintenance', {}).get('allocation_id'),
                                    'share_enabled': bool(self.auth_token and self._owner_authorized()),
                                    'collaboration_enabled': bool(self.auth_token and self._owner_authorized() and self.grant_store),
                                    'board_recovery_authorized': self._owner_authorized(),
                                    'maintainer_recovery_authorized': bool(not self._owner_authorized()
                                        and maintainer_recovery.edge_principal(grant, self._browser_collaborator())),
                                    'usb_topology_enabled': self._owner_authorized(),
                                    'desktop_preview_enabled': bool(self._private_web_authorized() or maintainer or self._browser_collaborator()),
                                    'desktop_quick_connect_enabled': bool(self._owner_authorized() or maintainer or self._browser_collaborator()
                                        and collaboration_allows(self._browser_collaborator(), 'POST', '/api/desktop/quick-open')),
                                    'collaborator': ({'id': grant['id'], 'name': grant['name'], 'role': grant['role'], 'delegate': False}
                                                     if maintainer else self._browser_collaborator()),
                                    'settings_enabled': bool(self.settings and self._owner_authorized()),
                                    'agent_share_enabled': bool(self._agent_share_authorized() and self.grant_store),
                                    'open_access': not bool(self.auth_token),
                                    'managed_auth': self.require_login,
                                    'loopback_open': False,
                                    'admin_signed_in': bool(self.auth_token and self._owner_authorized()),
                                    'admin_browser_session': bool(self._cookie_value(self._admin_cookie_name())
                                                                 and self._owner_authorized()),
                                    'maintenance_browser_session': maintainer,
                                    'default_language': self.default_language,
                                    'public_origin': station_public_origin(self.server),
                                    'managed_https_origins': _managed_https_origins(self.server),
                                    'share_https_port': share_https_port,
                                    'dedicated_https': bool(getattr(self.server, 'organization_https_bind', None)),
                                    'local_origin': f'{scheme}://{local_host}:{listener_port}',
                                    'share_host_allowed': public_mcp_host_allowed(self.server, self.headers.get('Host', '')),
                                    'lan_hosts': lan_hosts(), **self._mcp_status(), **receipts})
        if route == '/api/agent-grants':
            if not self._agent_share_authorized() or not self.grant_store:
                return self._json(403, {'error': '需要有效的网页访问凭证才能管理 Agent 授权'})
            member = self._browser_collaborator()
            return self._json(200, {'grants': self.grant_store.list(member['id'] if member else None)})
        if route == '/healthz':
            server = getattr(self, 'server', None)
            address = getattr(server, 'server_address', None)
            remote_transport = self.collector_link or getattr(server, 'local_station_link', None)
            assets = self.web_assets
            return self._json(200, {'ok': True, 'role': 'control', 'pid': os.getpid(),
                                    'version': __version__,
                                    'web_assets_supported': self.web_assets_enabled,
                                    'web_assets': {'version': assets.version, 'sha256': assets.digest} if assets else None,
                                    'web_runtime_supported': self.web_runtime_supported,
                                    'web_runtime': self.web_runtime,
                                    'collector_socket': self.collector_socket if not remote_transport else None,
                                    'backend_transport': 'https' if remote_transport else 'local',
                                    'listeners': {'http_port': address[1] if isinstance(address, tuple) else None,
                                                  'https': getattr(server, 'https_status', None)}})
        if route.startswith('/api/'):
            return self._proxy()
        if route in ('/', '/index.html'):
            self.path = '/index.html'
            return super().do_GET()
        if route in self.allowed_static:
            return super().do_GET()
        return self._json(404, {'error': 'not found'})

    def do_POST(self):
        route = urlparse(self.path).path
        if route == '/mcp':
            return self._mcp_proxy()
        if route == '/fleet-maintenance':
            return maintenance_exchange(self, write=True)
        if route in ('/login', '/setup', '/logout'):
            return browser_auth.post(self, route[1:])
        if self._require_auth():
            return
        if (not self.headers.get('Authorization') and self._cookie_value(self._admin_cookie_name())
                and self._owner_authorized() and not browser_auth.same_origin(self)):
            return self._json(403, {'error':'请从同一工位页面提交操作'})
        if route.startswith('/api/') and self._collaboration_denied('POST', route):
            return
        if route == '/api/collaborators':
            return self._collaborators(write=True)
        if route == '/api/components/desktop/install':
            return self._open_update_installer(desktop=True)
        if route == '/api/components/titanx/install':
            return self._open_update_installer(titanx=True)
        if route == '/api/update-install':
            return self._open_update_installer()
        if route == '/api/update-web-rollback':
            return self._web_rollback(write=True)
        if route == '/api/settings':
            return self._settings_request(write=True)
        if route == '/api/access-password':
            return self._copy_access_password()
        if route == '/api/plugins/board-control':
            return self._board_driver_components(write=True)
        if route == '/api/fleet-node':
            return fleet_settings(self, write=True)
        if route in AGENT_POST_ROUTES:
            grant = self._agent_grant()
            if (grant or {}).get('fleet_maintenance', {}).get('allocation_id'):
                return self._json(409, {'code': 'maintenance-lease-route-unavailable',
                                        'error': '此用例入口暂不支持中心租约。请通过中心提交用例任务。'})
            update_status = getattr(self.server, 'update_install_status', None)
            receipt = update_status() if update_status else {}
            if receipt.get('state') == 'installing' and receipt.get('component') not in ('web', 'web-rollback'):
                return self._json(423, {'error': 'DeckLab 正在安装更新'})
            return self._agent_route(route, write=True)
        if route == '/api/visual-login-account':
            return self._visual_login_account(write=True)
        board_metadata = route.removeprefix('/api/') in BOARD_METADATA_WRITES
        if board_metadata or route in ('/api/device-preferences', '/api/control-slots', '/api/port-aliases',
                                       '/api/board-test-cases', '/api/identify-batch', '/api/usb-download-resolve'):
            if not (self._owner_authorized() or board_metadata and device_maintainer(self._agent_grant())):
                self._discard_denied_body(body_limit(route))
                return self._json(403, {'error': '只有主访问凭证可以管理此配置'})
            if self.headers.get('Content-Type', '').split(';')[0].strip().lower() != 'application/json':
                self._discard_denied_body(body_limit(route))
                return self._json(400, {'error': '需要 application/json 请求'})
            return self._proxy()
        if route == '/api/settings-activate':
            return self._json(404, {'error': 'not found'})
        if route in ('/api/agent-share', '/api/agent-revoke'):
            if not self._agent_share_authorized() or not self.grant_store:
                return self._json(403, {'error': '需要有效的网页访问凭证才能管理 Agent 授权'})
            member = self._browser_collaborator()
            if member and self.headers.get('Sec-Fetch-Site') == 'cross-site':
                return self._json(403, {'error':'请在同一工位页面管理 Agent 授权'})
            try:
                payload = self._small_json_body()
            except (ValueError, UnicodeDecodeError):
                return self._json(400, {'error': '无效的授权请求'})
            if route == '/api/agent-share':
                scope, serial = payload.get('scope'), payload.get('serial', '')
                if scope not in ('all', 'device', 'connection') or not isinstance(serial, str) or len(serial) > 128 \
                        or (scope == 'device' and not serial):
                    return self._json(400, {'error': '请选择全部设备、设备序列号或当前连接'})
                key, connection_id = payload.get('key', ''), payload.get('connection_id', '')
                if scope == 'connection':
                    if (not isinstance(key, str) or not key or len(key) > 256
                            or not isinstance(connection_id, str) or not connection_id or len(connection_id) > 80):
                        return self._json(400, {'error': '当前连接需要有效的 key 和 connection_id'})
                    try:
                        if not self._live_connection(key, connection_id):
                            return self._json(409, {'error': '设备连接已变化或未在线，请刷新后重新授权'})
                    except (OSError, http.client.HTTPException, ValueError):
                        return self._json(503, {'error': '无法核对当前设备连接'})
                try:
                    default_role = 'operator' if self.require_login and not member else ''
                    role = payload.get('role') or default_role
                    token, grant = self.grant_store.issue(scope, serial, key=key, connection_id=connection_id,
                        name=payload.get('name', ''), issuer=member['id'] if member else '', role=role)
                except (ValueError, GrantRevoked) as error:
                    return self._json(getattr(error, 'status', 400), {'error':str(error)})
                return self._json(200, {'token': token, 'grant': grant})
            grant_id = payload.get('id')
            if not isinstance(grant_id, str) or not re.fullmatch(r'[0-9a-f]{16}', grant_id):
                return self._json(400, {'error': '无效的授权 ID'})
            grant = self.grant_store.revoke_request(grant_id, issuer=member['id'] if member else None)
            if not grant:
                return self._json(404, {'error': '授权不存在'})
            sessions_closed = self._close_revoked_sessions(grant)
            return self._json(200, {'ok': True, 'id': grant_id,
                                    'revocation_generation': grant['revocation_generation'],
                                    'sessions_closed': sessions_closed,
                                    'revocation_pending': not sessions_closed})
        if route == '/api/share-link':
            if not self.auth_token:
                return self._json(400, {'error': '当前服务未启用密码'})
            if not self._owner_authorized():
                return self._json(403, {'error': '只有主访问凭证可以创建分享链接'})
            return self._json(200, {'path': '/share/' + self._new_share(),
                                    'expires_in': self.share_seconds})
        if route.startswith('/api/'):
            return self._proxy()
        return self._json(404, {'error': 'not found'})

    def do_DELETE(self):
        if urlparse(self.path).path == '/mcp':
            return self._mcp_proxy()
        return self._json(404, {'error': 'not found'})

    def _web_asset(self, route):
        return route in ('', '/', '/index.html') or route in self.allowed_static

    def send_head(self):
        route = urlparse(self.path).path
        if not self._web_asset(route):
            return super().send_head()
        if getattr(self, 'command', '') == 'HEAD' and self._require_auth():
            return None
        # Chromium only stores a usable HTTP-cache ETag from an HTTP/1.1+
        # response. Keep static requests single-use on this threaded server.
        if getattr(self, 'request_version', '') == 'HTTP/1.1':
            self.protocol_version = 'HTTP/1.1'
        path = self.translate_path('/index.html' if route in ('', '/') else self.path)
        try:
            source = open(path, 'rb')
        except OSError:
            return self.send_error(404, 'File not found')
        try:
            info = os.fstat(source.fileno())
            limit = static_assets.MAX_ASSET_BYTES
            textual = route in ('', '/', '/index.html') or route.endswith(('.js', '.css', '.svg'))
            data = source.read(limit + 1) if textual and info.st_size <= limit else None
            small = data is not None and len(data) <= limit
            coding = static_assets.encoding(static_assets.header_list(self.headers, 'Accept-Encoding'),
                                            gzip_available=small and 'Range' not in self.headers)
            if coding is None:
                return self.send_error(406, 'No acceptable content encoding')
            # A package upgrade can replace a file while keeping its size and
            # mtime. Old timestamp-only requests must receive the current bytes.
            if small:
                key = hashlib.sha256(data).hexdigest()
            else:
                source.seek(0)
                digest = hashlib.sha256()
                for chunk in iter(lambda: source.read(64 * 1024), b''):
                    digest.update(chunk)
                key = digest.hexdigest()
                source.seek(0)
            etag = f'W/"{key}-{coding}"'
            if static_assets.matches(static_assets.header_list(self.headers, 'If-None-Match'), etag):
                self.send_response(304)
                self.send_header('ETag', etag)
                self.end_headers()
                return None
            body = data if small else None
            if coding == 'gzip':
                body = static_assets.gzip_body(key, data)
            self.send_response(200)
            self.send_header('ETag', etag)
            self.send_header('Content-Type', self.guess_type(path))
            if coding == 'gzip':
                self.send_header('Content-Encoding', coding)
            self.send_header('Content-Length', str(info.st_size if body is None else len(body)))
            self.send_header('Last-Modified', self.date_time_string(info.st_mtime))
            self.end_headers()
            if body is not None:
                return BytesIO(body)
            # SimpleHTTPRequestHandler owns and closes the returned descriptor.
            stream, source = source, None
            return stream
        finally:
            if source is not None:
                source.close()

    def translate_path(self, path):
        route = urlparse(path).path
        if self.web_assets and (route in ('/', '/index.html') or route in self.allowed_static):
            root = self.web_assets.root
        else:
            root = self.static_root
        return os.path.join(root, *route.lstrip('/').split('/'))

    def end_headers(self):
        if self._web_asset(urlparse(self.path).path):
            if self.protocol_version == 'HTTP/1.1':
                self.send_header('Connection', 'close')
            self.send_header('Cache-Control', 'no-cache, must-revalidate')
            self.send_header('Vary', 'Accept-Encoding')
        super().end_headers()

    def log_message(self, fmt, *args):
        pass


class AgentExecutionHandler(ControlHandler):
    """The private execution endpoint. Web credentials stay at the public edge."""

    def _private_web_authorized(self):
        return self.headers.get('X-DeckLab-Runner-Owner') == '1'

    def _agent_execution_credential(self):
        token = self.headers.get('X-DeckLab-Runner-Fleet-Web', '')
        if token and not self.headers.get('Authorization'):
            return token, 'web'
        return self.headers.get('Authorization', '').removeprefix('Bearer '), 'mcp'

    def _agent_execution_grant(self, token, purpose):
        return station_grant(self.server, self.grant_store, token, purpose,
                             maintenance_allowed=partial(persisted_maintenance_allowed, BASE))

    def _agent_grant(self):
        return self._agent_execution_grant(*self._agent_execution_credential())

    def _assistant_member(self):
        # The runner has no browser cookie; the Web asserts the invited member.
        return self._runner_member()

    def _runner_member(self):
        # The Web forwards a maintainer invitation as its token; verify it again
        # here so the runner attributes the turn to that member, never the owner.
        token = self.headers.get('X-DeckLab-Runner-Member', '')
        if (not token or not self.grant_store or self.headers.get('Authorization')
                or self.headers.get('X-DeckLab-Runner-Owner') or self.headers.get('X-DeckLab-Runner-Fleet-Web')):
            return None
        member = self.grant_store.collaborator(token)
        return member if member and member['role'] == 'maintainer' else None

    def _execute_request(self, routes, write=False):
        route = urlparse(self.path).path
        token = getattr(self.server, 'backend_token', None)
        if token is not None:
            presented = self.headers.get('X-DeckLab-Runner-Token', '')
            if not hmac.compare_digest(presented.encode('latin-1'), token.encode('ascii')):
                return self._json(403, {'error': 'private Agent execution transport required'})
            if route == '/healthz' and not write:
                return self._json(200, {'pid': os.getpid()})
        if route not in routes:
            return self._json(404, {'error': 'not found'})
        if not self._private_web_authorized() and not self._agent_grant() and not self._runner_member():
            return self._json(403, {'error': '需要主访问凭证或板卡设备授权'})
        return self._agent_route(route, write=write)

    def do_GET(self):
        return self._execute_request(AGENT_GET_ROUTES)

    def do_POST(self):
        return self._execute_request(AGENT_POST_ROUTES, write=True)

    def do_HEAD(self):
        return self.send_error(404)

    do_DELETE = do_HEAD


def serve_agent_execution(path):
    from .httpd import BoundedThreadingUnixServer

    address = Path(path)
    parent = address.parent.stat()
    if parent.st_uid != os.getuid() or parent.st_mode & 0o077:
        raise ValueError('the Agent socket directory must be private to the service user')
    try:
        existing = address.lstat()
    except FileNotFoundError:
        existing = None
    if existing is not None:
        if not stat.S_ISSOCK(existing.st_mode):
            raise ValueError('the Agent socket path contains a non-socket file')
        with socket.socket(socket.AF_UNIX, socket.SOCK_STREAM) as probe:
            probe.settimeout(1)
            try:
                probe.connect(str(address))
            except ConnectionRefusedError:
                address.unlink()
            else:
                raise RuntimeError('Agent execution service already active')
    with BoundedThreadingUnixServer(str(address), AgentExecutionHandler) as server:
        address.chmod(0o600)
        signal.signal(signal.SIGTERM, lambda *_: threading.Thread(target=server.shutdown, daemon=True).start())
        print('decklab Agent execution on unix:%s' % address, flush=True)
        try:
            server.serve_forever()
        except KeyboardInterrupt:
            pass
        finally:
            address.unlink(missing_ok=True)


def main(*, restart=None, ready=None, local_station=None, boot_assets=None, web_runtime_supported=False):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('port', nargs='?', type=int, default=int(os.environ.get('DECKLAB_PORT', '8898')))
    parser.add_argument('bind', nargs='?', default=os.environ.get('DECKLAB_BIND', '127.0.0.1'))
    parser.add_argument('--port', dest='named_port', type=int)
    parser.add_argument('--bind', dest='named_bind')
    parser.add_argument('--no-browser', action='store_true')
    parser.add_argument('--require-backend', action='store_true', help='require a remote HTTPS backend; never use a local collector')
    agent = parser.add_mutually_exclusive_group()
    agent.add_argument('--agent-socket', help='forward Agent execution requests to this private Unix socket')
    agent.add_argument('--serve-agent', help='serve only Agent execution requests on this private Unix socket')
    args = parser.parse_args()
    args.port = args.named_port or args.port
    args.bind = args.named_bind or args.bind
    saved_environment = SETTINGS.read().get('environment', {})
    args.port = int(saved_environment.get('PORT', args.port))
    args.bind = saved_environment.get('BIND', args.bind)
    SETTINGS.environment.update({'DECKLAB_PORT': str(args.port), 'DECKLAB_BIND': args.bind})
    if SETTINGS.path.exists():
        SETTINGS.validate(SETTINGS.effective())
    ControlHandler.collector_socket = SOCKET
    ControlHandler.agent_socket = args.agent_socket
    backend_url = os.environ.get('DECKLAB_BACKEND_URL', '')
    if args.require_backend and not backend_url and local_station is None:
        parser.error('Web node requires DECKLAB_BACKEND_URL')
    ControlHandler.collector_link = BackendLink(backend_url, os.environ.get('DECKLAB_BACKEND_TOKEN', ''),
        os.environ.get('DECKLAB_BACKEND_CA', '')) if backend_url and local_station is None else None
    ControlHandler.static_root = STATIC
    ControlHandler.web_assets = boot_assets
    ControlHandler.web_runtime_supported = web_runtime_supported
    ControlHandler.web_runtime = None
    if boot_assets and boot_assets.runtime_sha256:
        ControlHandler.web_runtime = hashlib.sha256(Path(__file__).read_bytes()).hexdigest()
        if ControlHandler.web_runtime != boot_assets.runtime_sha256:
            parser.error('the running Web server does not match the selected component')
    ControlHandler.web_assets_enabled = web_runtime_supported or (sys.platform.startswith('linux')
                                         and Path(STATIC) == Path(__file__).resolve().parents[1]
                                         and Path(STATIC, 'installation.json').is_file())
    if ControlHandler.web_assets_enabled and not web_runtime_supported and not args.serve_agent:
        from .web_assets import current_web_assets
        assets = current_web_assets(STATIC, {'index.html'} | {
            path[1:] for path in ControlHandler.allowed_static})
        if assets and not assets.runtime_sha256:
            ControlHandler.web_assets = assets
    ControlHandler.auth_token = AUTH_TOKEN
    ControlHandler.settings = SETTINGS
    ControlHandler.default_language = read_ui_language(BASE)
    ControlHandler.require_login = bool(getattr(sys, 'frozen', False)
                                        or installation_version(Path(__file__).resolve().parents[1])
                                        or installation_version(STATIC))
    ControlHandler.grant_store = AgentGrantStore(os.path.join(BASE, 'agent-grants.sqlite3'))
    tokens_path = os.environ.get('DECKLAB_AGENT_TOKENS_FILE', '')
    try:
        ControlHandler.agent_tokens = configured_agent_tokens(tokens_path, AUTH_TOKEN)
    except ValueError:
        parser.error('invalid DECKLAB_AGENT_TOKENS_FILE or missing DECKLAB_AUTH_TOKEN')
    try:
        if args.serve_agent:
            return serve_agent_execution(args.serve_agent)
        with WebTCPServer((args.bind, args.port), ControlHandler) as server:
            if local_station is not None:
                server.local_station_link = local_station.link
                server.local_agent_link = getattr(local_station, 'agent_link', None)
            def connection(timeout):
                return collector_connection(ControlHandler.collector_socket,
                    local_station.link if local_station is not None else ControlHandler.collector_link, timeout)
            reconciler = RevocationReconciler(ControlHandler.grant_store, connection).start()
            server.revocation_reconciler = reconciler
            if local_station is not None:
                configure_control(server, SETTINGS, SOCKET, lambda _: connection(5))
                local_station.configure_updates(server)
            elif ControlHandler.collector_link is None:
                configure_control(server, SETTINGS, SOCKET,
                                  lambda target: UnixHTTPConnection(target, timeout=5))
                from . import linux_update
                if SOCKET == linux_update.COLLECTOR_SOCKET:
                    server.open_update_installer = linux_update.request_install
                    server.update_installer_available = linux_update.installer_available
                    server.update_install_status = linux_update.status
                    server.web_rollback_offer = getattr(linux_update, 'web_rollback_offer', None)
                    server.open_web_rollback = getattr(linux_update, 'request_web_rollback', None)
            else:
                from .remote_settings import configure_remote_control
                configure_remote_control(server, SETTINGS)
            with station_mcp_host(server, background_start=True) as mcp:
                server.mcp_host = mcp
                signal.signal(signal.SIGTERM,
                    lambda *_: threading.Thread(target=server.shutdown, daemon=True).start())
                print('decklab control on http://%s:%d/' % (url_host(args.bind), server.server_address[1]), flush=True)
                try:
                    with fleet_registration(server, BASE, connection, maintenance_origin=lambda: station_public_origin(server)), \
                            https_listener(server, BASE):
                        if ready is not None:
                            ready(server)
                        server.serve_forever()
                except KeyboardInterrupt:
                    pass
    finally:
        if 'reconciler' in locals():
            reconciler.close()
        ControlHandler.grant_store.close()
    if server.restart_requested:
        if restart is not None:
            return restart()
        reexecute(LAUNCH_ENVIRONMENT, role='web' if ControlHandler.collector_link else None)


if __name__ == '__main__':
    main()
