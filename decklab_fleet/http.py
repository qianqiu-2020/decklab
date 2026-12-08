"""HTTP boundary for outbound station connections and project requests."""
import json
import re
import socket
import ssl
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from urllib.parse import urlsplit

from . import __version__
from .store import FleetError


class FleetHTTP(ThreadingHTTPServer):
    daemon_threads = True

    def __init__(self, address, store, public_origin=None, secure=False, station_issuer=None):
        self.store = store
        self.secure = secure
        self.station_issuer = station_issuer
        if ':' in address[0]:
            self.address_family = socket.AF_INET6
        super().__init__(address, FleetHandler)
        port = self.server_address[1]
        scheme = 'https' if secure else 'http'
        self.origins = {f'{scheme}://127.0.0.1:{port}', f'{scheme}://localhost:{port}', f'{scheme}://[::1]:{port}'}
        if public_origin:
            origin = urlsplit(public_origin)
            if (origin.scheme != 'https' or not origin.hostname or origin.username is not None
                    or origin.password is not None or origin.path not in ('', '/') or origin.query or origin.fragment):
                self.server_close()
                raise ValueError('public origin must be a complete HTTPS origin without path or credentials')
            self.origins.add(f'https://{origin.netloc.lower()}')
        self.hosts = {urlsplit(origin).netloc for origin in self.origins}


class FleetHandler(BaseHTTPRequestHandler):
    server_version = 'DeckLab-Center'

    def setup(self):
        super().setup()
        self.connection.settimeout(15)

    def log_request(self, code='-', size='-'):
        # URLs may contain accidental credentials; do not record arbitrary client paths.
        self.log_message('%s %s', self.command, str(code))

    def token(self):
        value = self.headers.get_all('Authorization') or []
        if len(value) != 1 or not value[0].startswith('Bearer '):
            raise FleetError(401, 'bearer-required')
        return value[0][7:]

    def body(self, limit=1024 * 1024):
        if self.headers.get_content_type() != 'application/json':
            raise FleetError(415, 'json-required')
        sizes = self.headers.get_all('Content-Length') or []
        if self.headers.get('Transfer-Encoding') or len(sizes) != 1 or not re.fullmatch('[0-9]{1,9}', sizes[0]):
            raise FleetError(400, 'invalid-content-length')
        size = int(sizes[0])
        if size > limit:
            raise FleetError(413, 'body-too-large')
        try:
            def reject(_):
                raise ValueError('invalid number')

            obj = json.loads(self.rfile.read(size).decode('utf-8'), parse_constant=reject)
            json.dumps(obj, ensure_ascii=False, allow_nan=False).encode('utf-8')
        except (ValueError, RecursionError):
            raise FleetError(400, 'invalid-json') from None
        if not isinstance(obj, dict):
            raise FleetError(400, 'invalid-json')
        return obj

    def json_response(self, status, value):
        data = json.dumps(value, ensure_ascii=False, separators=(',', ':')).encode()
        self.send_response(status)
        if status == 401:
            self.send_header('WWW-Authenticate', 'Bearer realm="DeckLab Fleet"')
        self.send_header('Content-Type', 'application/json; charset=utf-8')
        self.send_header('Cache-Control', 'no-store')
        self.send_header('X-Content-Type-Options', 'nosniff')
        self.send_header('Content-Length', str(len(data)))
        self.end_headers()
        if self.command != 'HEAD':
            self.wfile.write(data)

    def empty_response(self, status, allow=None):
        self.send_response(status)
        if allow:
            self.send_header('Allow', allow)
        self.send_header('Content-Length', '0')
        self.end_headers()

    def _handle(self):
        store = self.server.store
        try:
            host = self.headers.get_all('Host') or []
            origin = self.headers.get_all('Origin') or []
            if len(host) != 1 or host[0].lower() not in self.server.hosts:
                raise FleetError(421, 'invalid-host')
            if origin and (len(origin) != 1 or origin[0].lower() not in self.server.origins
                           or urlsplit(origin[0]).netloc.lower() != host[0].lower()):
                raise FleetError(403, 'invalid-origin')
            path = self.path
            if path == '/mcp':
                from .mcp import handle_mcp
                handle_mcp(self, self.command)
                return
            if path == '/' or path.startswith('/ui/'):
                from .frontend import handle_frontend
                handle_frontend(self, self.command, path)
                return
            if path == '/healthz' and self.command == 'GET':
                self.json_response(200, {'service': 'decklab-fleet', 'api_version': 1, 'version': __version__})
                return
            token = self.token()
            method = self.command
            if path == '/api/fleet/enroll' and method == 'POST':
                response = store.enroll(token, self.body())
            elif path == '/api/fleet/unenroll' and method == 'POST':
                response = store.unenroll(token, self.body())
            elif path == '/api/fleet/station-certificate' and method == 'POST':
                issuer = self.server.station_issuer
                if issuer is None:
                    raise FleetError(404, 'station-certificate-service-disabled')
                if not isinstance(self.connection, ssl.SSLSocket):
                    raise FleetError(403, 'station-certificate-requires-tls')
                response = store.station_certificate(token, self.body(limit=10000), issuer)
            elif path == '/api/fleet/sync' and method == 'POST':
                versions = self.headers.get_all('X-DeckLab-Station-Version') or []
                response = store.sync(token, self.body(limit=8 * 1024 * 1024),
                                      version=versions[0] if len(versions) == 1 else None)
            elif path == '/api/fleet/resources' and method == 'GET':
                response = store.resources(token)
            elif path == '/api/fleet/nodes' and method == 'GET':
                response = store.nodes(token)
            elif path == '/api/fleet/allocations' and method == 'POST':
                response = store.allocate(token, self.body())
            elif path == '/api/fleet/allocations' and method == 'GET':
                response = store.allocations(token)
            else:
                match = re.fullmatch(r'/api/fleet/allocations/([a-f0-9]{32})(?:/(commands)(?:/([a-f0-9]{32}))?)?', path)
                if not match:
                    raise FleetError(404, 'not-found')
                aid, commands, cid = match.groups()
                if method == 'GET' and cid:
                    response = store.result(token, aid, cid)
                elif method == 'GET' and commands:
                    response = store.commands(token, aid)
                elif method == 'POST' and commands and not cid:
                    response = store.command(token, aid, self.body())
                elif method == 'GET' and not commands:
                    response = store.allocation(token, aid)
                else:
                    raise FleetError(405, 'method-not-allowed')
            self.json_response(200, response)
        except FleetError as exc:
            self.json_response(exc.status, {'error': exc.code})

    do_GET = do_POST = do_DELETE = do_HEAD = _handle
