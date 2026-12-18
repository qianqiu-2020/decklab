"""Read-only station relay. Run one broker per enrolled station."""

import argparse
import asyncio
import base64
from contextlib import AsyncExitStack
import hashlib
import hmac
from http.cookies import CookieError, SimpleCookie
import json
import os
from pathlib import Path
import re
import secrets
import signal
import ssl
import stat
import sys
import time
from urllib.parse import unquote, urlsplit

import aiohttp
from aiohttp import WSMsgType, web
from yarl import URL

import display_flow as display

LINK = "/__station/read-link"
FLOW = "/__station/flow/"
BLOCK = 16 * 1024
MCP_RESPONSE_LIMIT = 8 * 1024 * 1024  # Same as the station's native MCP proxy.
MAX_FLOWS = 32
AUTH_RECHECK_SECONDS = 15
HEADERS = ("Accept", "Authorization", "Content-Type", "Mcp-Session-Id",
           "MCP-Protocol-Version", "Last-Event-ID", "Cookie")
RESULT = ("Content-Type", "Content-Disposition", "Cache-Control", "Mcp-Session-Id",
          "MCP-Protocol-Version", "Location", "Set-Cookie", "WWW-Authenticate", "Allow")
READ = {"/", "/api/access", "/api/devices", "/api/session", "/api/session-events",
        "/api/sessions", "/api/desktop/sessions", "/api/health", "/api/input-owner",
        "/api/terminal-settings", "/api/tasks", "/api/ssh-sessions", "/api/logs",
        "/api/log", "/api/boot-log", "/mcp"}
MCP_READ_TOOLS = {
    "list_devices": (set(), {"device", "compact"}),
    "read_terminal": ({"device"}, {"sid", "offset", "limit", "mode", "connection_id", "wait_seconds"}),
    "list_logs": ({"device"}, {"offset", "limit", "compact", "archive_connection"}),
    "read_boot": ({"device", "boot_id"}, {"offset", "limit", "tail", "connection_id", "include_status", "archive_connection"}),
    "read_archive_log": ({"device", "file"}, {"offset"}),
}
SHARE = re.compile(r"[0-9]{1,12}\.[A-Za-z0-9_-]{1,64}\.[0-9a-f]{64}\Z")
ASSET = re.compile(r"/(?:static|vendor)/(?:[A-Za-z0-9_-]+/)*[A-Za-z0-9_.-]+\.(?:js|css|woff2?|ttf|svg|png|ico)\Z")
IDENTIFIER = re.compile(r"[a-zA-Z0-9_.:-]{1,128}\Z")


class NativeAuthError(RuntimeError):
    pass


class Lifecycle:
    """Publish status transitions without including exceptions, targets, or credentials."""
    def __init__(self, role):
        self.role = role
        self.last = None

    def record(self, event):
        if event != self.last:
            print(f"relay {self.role} {event}", flush=True, file=sys.stderr)
            self.last = event


def origin_env(name, *, native=False):
    value = os.environ[name]
    u = urlsplit(value)
    if (not value.isascii() or any(ord(c) <= 32 for c in value) or "\\" in value or
            u.scheme != "https" or not u.hostname or u.username is not None or
            u.password is not None or u.path or u.query or u.fragment or
            value != "https://" + u.netloc or u.port == 0):
        raise ValueError(f"{name} requires an HTTPS origin")
    if native and (u.hostname != "127.0.0.1" or u.port is None):
        raise ValueError(f"{name} requires the numeric loopback address and explicit port")
    return value


def unique_keys(pairs):
    result = {}
    for key, value in pairs:
        if key in result:
            raise ValueError("duplicate JSON member")
        result[key] = value
    return result


def mcp_read_call(params):
    if (not isinstance(params, dict) or params.keys() - {"name", "arguments", "_meta"} or
            not isinstance(params.get("name"), str) or params["name"] not in MCP_READ_TOOLS):
        return False
    arguments = params.get("arguments", {})
    required, optional = MCP_READ_TOOLS[params["name"]]
    if not isinstance(arguments, dict) or not required <= arguments.keys() <= required | optional:
        return False
    for key, value in arguments.items():
        if key == "archive_connection":
            # Clients may supply the schema default. The relay does not
            # select a previous capture on behalf of the caller.
            if value != "":
                return False
        elif key in {"compact", "tail", "include_status"}:
            if type(value) is not bool:
                return False
        elif key == "mode":
            if value not in ("tail", "page"):
                return False
        elif key == "wait_seconds":
            if type(value) is not int or not 0 <= value <= 5 or (value and not arguments.get("connection_id")):
                return False
        elif key in {"offset", "limit"}:
            lower, upper = (0, 2 ** 63 - 1) if key == "offset" else (1, 65536)
            if params["name"] == "list_logs":
                upper = 2 ** 31 - 1 if key == "offset" else 50
            if type(value) is not int or not lower <= value <= upper:
                return False
        elif key in optional and value == "":
            # Some MCP clients materialize the schema's empty string defaults.
            if key not in {"device", "connection_id"}:
                return False
        elif (not isinstance(value, str) or not 1 <= len(value) <= 255 or
              any(ord(c) < 32 or ord(c) == 127 or c in "/\\" for c in value)):
            return False
    return True


def allowed(method, target, body):
    if (not isinstance(target, str) or len(target) > 2048 or not target.startswith("/") or
            target.startswith("//") or "#" in target or "\\" in target or
            not target.isascii() or any(ord(c) <= 32 or ord(c) == 127 for c in target)):
        return False
    parts = urlsplit(target)
    path = parts.path
    if method == "POST" and target in ("/api/desktop/open", "/mcp"):
        try:
            row = json.loads(body, object_pairs_hook=unique_keys)
        except (UnicodeError, ValueError, RecursionError):
            return False
        if not isinstance(row, dict):
            return False
        if path == "/api/desktop/open":
            return (row.keys() == {"key", "serial", "client_id"} and
                    all(isinstance(v, str) and IDENTIFIER.fullmatch(v) for v in row.values()))
        if row.keys() - {"jsonrpc", "method", "id", "params"} or row.get("jsonrpc") != "2.0":
            return False
        return (row.get("method") in ("initialize", "notifications/initialized", "tools/list") or
                (row.get("method") == "tools/call" and mcp_read_call(row.get("params"))))
    if method != "GET" or body:
        return False
    return bool(path in READ or ASSET.fullmatch(path) or
                (path.startswith("/share/") and not parts.query and SHARE.fullmatch(path[7:])))


def signed_expiry(headers):
    """Native DeckLab verifies signatures. This can only shorten a granted stream."""
    value = headers.get("Authorization", "").removeprefix("Bearer ")
    if not SHARE.fullmatch(value):
        cookie = SimpleCookie()
        try:
            cookie.load(headers.get("Cookie", ""))
        except CookieError:
            return None
        for name in ("decklab_tls_share", "seriald_tls_share"):
            if name in cookie:
                value = cookie[name].value
                break
    return int(value.split(".")[0]) if SHARE.fullmatch(value) else None


def connector_allowed(request, fingerprint):
    certs = request.headers.getall("X-DeckLab-Connector-Cert", [])
    if len(certs) != 1 or len(certs[0]) > 20000:
        return False
    try:
        pem = unquote(certs[0], errors="strict")
        if pem.count("-----BEGIN CERTIFICATE-----") != 1 or pem.count("-----END CERTIFICATE-----") != 1:
            return False
        actual = hashlib.sha256(ssl.PEM_cert_to_DER_cert(pem)).hexdigest()
    except (ValueError, UnicodeError):
        return False
    return hmac.compare_digest(actual, fingerprint)


class State:
    def __init__(self, owner, desktop):
        self.owner = owner
        self.desktop = desktop
        self.connected = asyncio.get_running_loop().create_future()
        self.done = asyncio.Event()
        self.ws = None


class Broker:
    def __init__(self, origin, fingerprint):
        if not re.fullmatch("[a-fA-F0-9]{64}", fingerprint):
            raise ValueError("DECKLAB_CONNECTOR_LEAF_SHA256 requires a SHA-256 hex digest")
        self.fingerprint = fingerprint.lower()
        self.origin = origin
        self.authority = urlsplit(origin).netloc
        self.active = {}
        self.control = None
        self.lifecycle = Lifecycle("broker")

    async def control_link(self, request):
        if not connector_allowed(request, self.fingerprint):
            raise web.HTTPForbidden()
        if self.control is not None:
            raise web.HTTPConflict()
        ws = web.WebSocketResponse(heartbeat=10, max_msg_size=1024, compress=False)
        self.control = ws
        try:
            await ws.prepare(request)
            self.lifecycle.record("connector-online")
            async for message in ws:
                if message.type not in (WSMsgType.PING, WSMsgType.PONG):
                    break
        finally:
            self.control = None
            self.lifecycle.record("connector-offline")
            for state in list(self.active.values()):
                if state.owner is ws:
                    if not state.connected.done():
                        state.connected.set_result(None)
                    if state.ws is not None:
                        await state.ws.close()
        return ws

    async def flow_link(self, request):
        if not connector_allowed(request, self.fingerprint):
            raise web.HTTPForbidden()
        state = self.active.get(request.match_info["id"])
        if not state or self.control is not state.owner or state.connected.done() or state.done.is_set():
            raise web.HTTPNotFound()
        ws = web.WebSocketResponse(max_msg_size=display.DISPLAY_MAX if state.desktop else 2 * BLOCK,
                                   compress=False)
        await ws.prepare(request)
        if state.done.is_set() or state.connected.done() or self.control is not state.owner:
            await ws.close()
            return ws
        state.ws = ws
        state.connected.set_result(ws)
        await state.done.wait()
        return ws

    async def serve(self, request):
        if request.headers.getall("Host", []) != [self.authority]:
            raise web.HTTPForbidden()
        origins = request.headers.getall("Origin", [])
        if origins and origins != [self.origin]:
            raise web.HTTPForbidden()
        body = await request.read()
        desktop = request.path == display.DESKTOP
        if desktop:
            if request.method != "GET" or body or not display.valid_url(request.raw_path):
                raise web.HTTPBadRequest()
            if origins != [self.origin]:
                raise web.HTTPForbidden()
            if (request.headers.get("Sec-WebSocket-Protocol") != display.PROTOCOL or
                    not web.WebSocketResponse(protocols=[display.PROTOCOL]).can_prepare(request).ok):
                raise web.HTTPBadRequest()
        elif not allowed(request.method, request.raw_path, body):
            raise web.HTTPForbidden()
        if request.path == "/api/desktop/open" and origins != [self.origin]:
            raise web.HTTPForbidden()
        control = self.control
        if control is None or not control.prepared or control.closed:
            raise web.HTTPServiceUnavailable()
        if len(self.active) >= MAX_FLOWS or desktop and sum(v.desktop for v in self.active.values()) >= 2:
            raise web.HTTPTooManyRequests()
        identifier = secrets.token_hex(16)
        state = self.active[identifier] = State(control, desktop)
        external = None
        try:
            await control.send_json({"flow": identifier, "desktop": desktop})
            ws = await asyncio.wait_for(state.connected, 5)
            if ws is None:
                raise ConnectionError("station disconnected")
            await ws.send_json(dict(method=request.method, origin=self.origin, path=request.raw_path,
                                    headers={k: request.headers[k] for k in HEADERS if k in request.headers},
                                    body=base64.b64encode(body).decode("ascii")))
            head = await ws.receive(timeout=8)
            if head.type != WSMsgType.TEXT:
                raise ConnectionError("missing response")
            meta = json.loads(head.data)
            if desktop:
                return await display.browser_flow(request, ws, meta, signed_expiry(request.headers))
            headers = {k: meta["headers"][k] for k in RESULT if k in meta["headers"]}
            if headers.get("Location", "/") != "/":
                raise ValueError("refusing an external redirect")
            if "Set-Cookie" in headers and not headers["Set-Cookie"].startswith("decklab_tls_share="):
                raise ValueError("unexpected cookie")
            external = web.StreamResponse(status=meta["status"], headers=headers)
            await external.prepare(request)
            while request.transport and not request.transport.is_closing():
                try:
                    frame = await ws.receive(timeout=1)
                except asyncio.TimeoutError:
                    continue
                if frame.type == WSMsgType.TEXT and frame.data == "end":
                    return external
                if frame.type != WSMsgType.BINARY or len(frame.data) > BLOCK:
                    break
                await asyncio.wait_for(external.write(frame.data), 6)
            if request.transport:
                request.transport.close()
            return external
        except (aiohttp.ClientError, ConnectionError, asyncio.TimeoutError, ValueError, KeyError):
            if external is not None and external.prepared:
                if request.transport:
                    request.transport.close()
                return external
            raise web.HTTPServiceUnavailable()
        finally:
            self.active.pop(identifier, None)
            state.done.set()
            if state.ws is not None and not state.ws.closed:
                await state.ws.close()


def no_broker_dial(event, args):
    if event == "socket.connect":
        raise PermissionError("the relay broker accepts inbound connections only")


async def serve():
    import fcntl  # Only the Linux broker uses file locks.

    sys.addaudithook(no_broker_dial)
    broker = Broker(origin_env("DECKLAB_RELAY_PUBLIC_ORIGIN"), os.environ["DECKLAB_CONNECTOR_LEAF_SHA256"])
    directory = Path(os.environ.get("DECKLAB_RELAY_SOCKET_DIR", "/run/decklab-relay"))
    enroll = web.Application(client_max_size=BLOCK)
    reader = web.Application(client_max_size=BLOCK)
    enroll.router.add_get(LINK, broker.control_link, allow_head=False)
    enroll.router.add_get(FLOW + "{id:[a-f0-9]{32}}", broker.flow_link, allow_head=False)
    reader.router.add_route("*", "/{other:.*}", broker.serve)
    stopping = asyncio.Event()
    loop = asyncio.get_running_loop()
    for sig in (signal.SIGINT, signal.SIGTERM):
        loop.add_signal_handler(sig, stopping.set)
    async with AsyncExitStack() as resources:
        lockfd = os.open(directory / "broker.lock", os.O_NOFOLLOW | os.O_CREAT | os.O_RDWR, 0o660)
        resources.callback(os.close, lockfd)
        fcntl.flock(lockfd, fcntl.LOCK_EX | fcntl.LOCK_NB)
        for app, name in ((enroll, "enroll.sock"), (reader, "reader.sock")):
            path = directory / name
            if path.exists() and not stat.S_ISSOCK(path.lstat().st_mode):
                raise ValueError(f"{name} is not a Unix socket")
            runner = web.AppRunner(app, access_log=None)
            await runner.setup()
            resources.push_async_callback(runner.cleanup)
            await web.UnixSite(runner, str(path), shutdown_timeout=2).start()
            os.chmod(path, 0o660)
            resources.callback(path.unlink, missing_ok=True)
        broker.lifecycle.record("listening")
        await stopping.wait()
        if broker.control is not None:
            await broker.control.close()
        broker.lifecycle.record("stopping")


async def mcp_read_catalog(response):
    if response.content_type != "application/json":
        raise ValueError("unexpected native MCP catalog content type")
    body = bytearray()
    async for chunk in response.content.iter_chunked(BLOCK):
        body.extend(chunk)
        if len(body) > MCP_RESPONSE_LIMIT:
            raise ValueError("native MCP catalog exceeded the response limit")
    catalog = json.loads(body, object_pairs_hook=unique_keys)
    if not isinstance(catalog, dict) or catalog.get("jsonrpc") != "2.0":
        raise ValueError("invalid native MCP catalog")
    if "error" not in catalog:
        result = catalog.get("result")
        if not isinstance(result, dict) or not isinstance(result.get("tools"), list):
            raise ValueError("invalid native MCP tools")
        result["tools"] = [tool for tool in result["tools"] if isinstance(tool, dict)
                           and isinstance(tool.get("name"), str) and tool["name"] in MCP_READ_TOOLS]
    return json.dumps(catalog, separators=(",", ":")).encode("utf-8")


async def station_flow(public, station, origin, enroll, native, identifier, desktop):
    async with public.ws_connect(enroll + FLOW + identifier, max_msg_size=display.DISPLAY_MAX if desktop
                                 else 2 * BLOCK, compress=0) as ws:
        message = await ws.receive(timeout=6)
        if message.type != WSMsgType.TEXT:
            return
        query = json.loads(message.data)
        if not isinstance(query, dict) or query.get("origin") != origin:
            return
        await check_native(station, origin, native)
        headers = {k: query["headers"][k] for k in HEADERS if k in query["headers"]}
        expires = signed_expiry(headers)
        if desktop:
            if query.get("method") != "GET" or query.get("body"):
                return
            await display.native(ws, station, origin, native, query, expires)
            return
        body = base64.b64decode(query["body"], validate=True)
        if len(body) > BLOCK or not allowed(query["method"], query["path"], body):
            return
        catalog = (query["method"] == "POST" and query["path"] == "/mcp"
                   and json.loads(body)["method"] == "tools/list")
        headers["Accept-Encoding"] = "identity"
        headers["Host"] = urlsplit(origin).netloc
        headers["Origin"] = origin

        async def copy():
            url = URL(native + query["path"], encoded=True)
            async with station.request(query["method"], url, headers=headers, data=body or None,
                                       allow_redirects=False,
                                       timeout=aiohttp.ClientTimeout(total=None, sock_connect=5, sock_read=30)) as res:
                filtered = await mcp_read_catalog(res) if catalog and res.status == 200 else None
                await ws.send_json(dict(status=res.status, headers={k: res.headers[k] for k in RESULT
                                                                    if k in res.headers}))
                if filtered is None:
                    async for data in res.content.iter_chunked(BLOCK):
                        await asyncio.wait_for(ws.send_bytes(data), 8)
                else:
                    for start in range(0, len(filtered), BLOCK):
                        await asyncio.wait_for(ws.send_bytes(filtered[start:start + BLOCK]), 8)
                await ws.send_str("end")

        tasks = [asyncio.create_task(copy()), asyncio.create_task(ws.receive())]
        if expires is not None:
            tasks.append(asyncio.create_task(asyncio.sleep(max(0, expires - time.time()))))
        try:
            await asyncio.wait(tasks, return_when=asyncio.FIRST_COMPLETED)
        finally:
            for task in tasks:
                task.cancel()
            await asyncio.gather(*tasks, return_exceptions=True)


def forbid_redirects():
    # ClientSession.ws_connect follows redirects by default, including for mTLS.
    trace = aiohttp.TraceConfig()

    async def deny(session, context, params):
        raise ValueError("unexpected WebSocket redirect")

    trace.on_request_redirect.append(deny)
    return trace


def station_session(context, limit):
    return aiohttp.ClientSession(connector=aiohttp.TCPConnector(ssl=context, limit=limit),
                                 cookie_jar=aiohttp.DummyCookieJar(), trust_env=False,
                                 trace_configs=[forbid_redirects()], read_bufsize=BLOCK,
                                 auto_decompress=False,
                                 timeout=aiohttp.ClientTimeout(total=12, sock_connect=5))


async def check_native(station, origin, native):
    try:
        await verify_native_challenge(station, origin, native)
    except aiohttp.ClientSSLError:
        raise NativeAuthError("native-tls-failed") from None
    except (aiohttp.ClientError, OSError, asyncio.TimeoutError):
        raise NativeAuthError("native-unavailable") from None


async def verify_native_challenge(station, origin, native):
    async with station.get(native + "/api/access",
                           headers={"Host": urlsplit(origin).netloc, "Origin": origin},
                           allow_redirects=False) as challenge:
        valid = (challenge.status == 401 and
                 challenge.headers.get("WWW-Authenticate", "").startswith('Basic realm="decklab"'))
        if valid:
            body = bytearray()
            async for chunk in challenge.content.iter_chunked(4096):
                body.extend(chunk)
                if len(body) > 8192:
                    break
            try:
                parsed = json.loads(body) if len(body) <= 8192 else None
            except (ValueError, UnicodeError, RecursionError):
                parsed = None
            valid = isinstance(parsed, dict) and parsed.get("code") == "unauthorized"
        if not valid:
            raise NativeAuthError("native-auth-challenge-failed")


async def connect(public, station, origin, enroll, native, record=lambda event: None):
    await check_native(station, origin, native)
    flows = set()

    def finished(task):
        flows.discard(task)
        if not task.cancelled():
            task.exception()  # A failed flow has no retry. The caller sees a closed response.

    async with public.ws_connect(enroll + LINK, heartbeat=10, compress=0,
                                 max_msg_size=1024) as control:
        record("connector-online")
        async def guard_station_auth():
            while True:
                await asyncio.sleep(AUTH_RECHECK_SECONDS)
                try:
                    await check_native(station, origin, native)
                except NativeAuthError as exc:
                    record(str(exc))
                    await control.close()
                    return

        monitor = asyncio.create_task(guard_station_auth())
        try:
            async for message in control:
                if message.type != WSMsgType.TEXT:
                    break
                notice = json.loads(message.data)
                if not isinstance(notice, dict):
                    break
                identifier = notice.get("flow")
                if (not isinstance(identifier, str) or not re.fullmatch("[a-f0-9]{32}", identifier)
                        or len(flows) >= MAX_FLOWS or type(notice.get("desktop")) is not bool):
                    break
                task = asyncio.create_task(station_flow(public, station, origin, enroll, native,
                                                        identifier, notice["desktop"]))
                flows.add(task)
                task.add_done_callback(finished)
        finally:
            pending = [monitor, *flows]
            for task in pending:
                task.cancel()
            await asyncio.gather(*pending, return_exceptions=True)


async def station_main():
    origin = origin_env("DECKLAB_RELAY_PUBLIC_ORIGIN")
    enroll = origin_env("DECKLAB_RELAY_ENROLL_ORIGIN")
    if urlsplit(origin).hostname == urlsplit(enroll).hostname:
        raise ValueError("enrollment requires a separate hostname")
    native = origin_env("DECKLAB_RELAY_NATIVE_ORIGIN", native=True)
    enrollment_ctx = ssl.create_default_context(cafile=os.environ["DECKLAB_RELAY_ENROLL_CA"])
    enrollment_ctx.load_cert_chain(os.environ["DECKLAB_RELAY_CLIENT_CERT"], os.environ["DECKLAB_RELAY_CLIENT_KEY"])
    native_ctx = ssl.create_default_context(cafile=os.environ["DECKLAB_RELAY_NATIVE_CA"])
    async with station_session(enrollment_ctx, MAX_FLOWS + 1) as public, station_session(native_ctx, MAX_FLOWS + 1) as station:
        delay = 1
        state = Lifecycle("station")
        state.record("starting")
        while True:
            since = time.monotonic()
            try:
                await connect(public, station, origin, enroll, native, state.record)
                if state.last == "connector-online":
                    state.record("connector-offline")
            except NativeAuthError as exc:
                # NativeAuthError carries only static event names defined above.
                state.record(str(exc))
            except aiohttp.ClientSSLError:
                state.record("enrollment-tls-failed")
            except aiohttp.WSServerHandshakeError:
                state.record("enrollment-handshake-denied")
            except (aiohttp.ClientError, OSError, asyncio.TimeoutError, ValueError):
                state.record("enrollment-unavailable")
            if time.monotonic() - since >= 30:
                delay = 1
            await asyncio.sleep(delay + secrets.randbelow(1000) / 1000)
            delay = min(30, delay * 2)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("role", choices=("broker", "station"))
    args = parser.parse_args()
    try:
        asyncio.run(serve() if args.role == "broker" else station_main())
    except (KeyError, ValueError, RuntimeError, OSError) as exc:
        # Configuration/preflight errors are fatal; never print request URLs or credentials.
        print(f"relay {args.role}: configuration or listener check failed ({type(exc).__name__})",
              file=sys.stderr)
        return 1
    except KeyboardInterrupt:
        pass
    return 0


if __name__ == "__main__":
    sys.exit(main())
