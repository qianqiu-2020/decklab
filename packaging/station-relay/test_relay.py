import asyncio
import hashlib
import json
import os
from pathlib import Path
import ssl
import stat
import subprocess
import sys
import tempfile
import unittest
from unittest.mock import AsyncMock, MagicMock, patch
from urllib.parse import quote

import aiohttp
from aiohttp import web
from aiohttp.test_utils import TestServer

import display_flow
import relay


ORIGIN = "https://station.example.test"
HOST = {"Host": "station.example.test"}
HERE = Path(__file__).resolve().parent


def mcp_call(name, arguments):
    return {"jsonrpc": "2.0", "method": "tools/call", "id": 7,
            "params": {"name": name, "arguments": arguments}}


class Policy(unittest.TestCase):
    def test_log_preview_and_share_remain_read_only(self):
        for path in ("/api/logs?key=pico", "/api/log?key=pico&view=lines",
                     "/api/boot-log?key=pico&id=boot-01", "/share/2000000000.fixture." + "a" * 64):
            with self.subTest(path=path):
                self.assertTrue(relay.allowed("GET", path, b""))
                self.assertFalse(relay.allowed("POST", path, b"{}"))
        self.assertFalse(relay.allowed("POST", "/api/share-link", b"{}"))
        self.assertFalse(relay.allowed("POST", "/api/log-alias", b"{}"))
        self.assertFalse(relay.allowed("GET", "/api/logs/../task-start", b""))

    def test_mcp_reads_and_parameter_bounds(self):
        for name, arguments in (
                ("list_devices", {}),
                ("list_devices", {"device": "pico", "compact": False}),
                ("list_devices", {"device": "", "compact": True}),
                ("read_terminal", {"device": "pico", "sid": "serial", "limit": 65536, "offset": 2 ** 63 - 1}),
                ("read_terminal", {"device": "pico", "mode": "tail", "connection_id": "link", "offset": 19, "wait_seconds": 5}),
                ("list_logs", {"device": "pico"}),
                ("list_logs", {"device": "pico", "offset": 10, "limit": 50, "compact": False, "archive_connection": ""}),
                ("read_boot", {"device": "pico", "boot_id": "boot-01"}),
                ("read_boot", {"device": "pico", "boot_id": "boot-01", "tail": True, "limit": 2048}),
                ("read_boot", {"device": "pico", "boot_id": "boot-01", "connection_id": "link", "include_status": True, "archive_connection": ""}),
                ("read_archive_log", {"device": "pico", "file": "console.log", "offset": 0})):
            with self.subTest(name=name):
                self.assertTrue(relay.allowed("POST", "/mcp", json.dumps(mcp_call(name, arguments)).encode()))
        for name, arguments in (
                ("list_devices", {"token": "fixture"}),
                ("list_devices", {"compact": 1}),
                ("list_logs", {"device": "pico", "compact": 0}),
                ("list_logs", {"device": "pico", "offset": 2 ** 31}),
                ("list_logs", {"device": "pico", "limit": 51}),
                ("list_logs", {"device": "pico", "archive_connection": "other"}),
                ("list_tasks", {"device": "pico", "compact": True}),
                ("read_terminal", {"device": "pico", "offset": -1}),
                ("read_terminal", {"device": "pico", "mode": "send"}),
                ("read_terminal", {"device": "pico", "wait_seconds": 1}),
                ("read_terminal", {"device": "pico", "wait_seconds": 6, "connection_id": "link"}),
                ("read_terminal", {"device": "pico", "wait_seconds": True, "connection_id": "link"}),
                ("read_terminal", {"device": "pico", "control_id": "fixture"}),
                ("read_terminal", {"device": "pico", "offset": True}),
                ("read_terminal", {"device": "pico", "limit": 65537}),
                ("read_terminal", {"device": "pico", "data": "reset"}),
                ("read_boot", {"device": "pico"}),
                ("read_boot", {"device": "pico", "boot_id": "boot-01", "tail": "true"}),
                ("read_boot", {"device": "pico", "boot_id": "boot-01", "include_status": 1}),
                ("read_boot", {"device": "pico", "boot_id": "boot-01", "archive_connection": "other"}),
                ("read_archive_log", {"device": "pico", "file": "../other.log"}),
                ("send_input", {"device": "pico", "data": "reset"})):
            with self.subTest(name=name, arguments=arguments):
                self.assertFalse(relay.allowed("POST", "/mcp", json.dumps(mcp_call(name, arguments)).encode()))
        self.assertFalse(relay.allowed("POST", "/mcp", (
            b'{"jsonrpc":"2.0","method":"tools/call","params":'
            b'{"name":"read_terminal","name":"send_input","arguments":{"device":"pico"}}}'
        )))
        self.assertFalse(relay.allowed("POST", "/mcp", (
            b'{"jsonrpc":"2.0","method":"tools/list","METHOD":"tools/call","params":'
            b'{"name":"send_input","arguments":{"device":"pico"}}}'
        )))
        call = mcp_call("read_terminal", {"device": "pico"})
        call["params"]["_meta"] = {"progressToken": 1}
        self.assertTrue(relay.allowed("POST", "/mcp", json.dumps(call).encode()))
        self.assertFalse(relay.allowed("POST", "/mcp?", json.dumps(call).encode()))


class Runtime(unittest.IsolatedAsyncioTestCase):
    @classmethod
    def setUpClass(cls):
        cls.keys = tempfile.TemporaryDirectory()
        cls.addClassCleanup(cls.keys.cleanup)
        cls.leaves = []
        for index in (1, 2):
            cert = Path(cls.keys.name) / f"leaf-{index}.pem"
            subprocess.run(["openssl", "req", "-new", "-newkey", "ec", "-pkeyopt", "ec_paramgen_curve:P-256",
                            "-nodes", "-x509", "-days", "1", "-subj", f"/CN=fixture-{index}",
                            "-keyout", str(cert.with_suffix(".key")), "-out", str(cert)],
                           check=True, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
            cls.leaves.append(cert.read_text())

    async def asyncSetUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        directory = Path(self.temp.name)
        self.fingerprint = hashlib.sha256(ssl.PEM_cert_to_DER_cert(self.leaves[0])).hexdigest()
        self.env = dict(os.environ, DECKLAB_RELAY_SOCKET_DIR=str(directory),
                        DECKLAB_RELAY_PUBLIC_ORIGIN=ORIGIN, DECKLAB_CONNECTOR_LEAF_SHA256=self.fingerprint)
        self.process = await asyncio.create_subprocess_exec(sys.executable, str(HERE / "relay.py"), "broker",
                                                            env=self.env)
        self.addAsyncCleanup(self.shutdown)
        for _ in range(100):
            if (directory / "reader.sock").exists():
                break
            if self.process.returncode is not None:
                self.fail("broker failed before readiness")
            await asyncio.sleep(.02)
        for name in ("reader", "enroll"):
            path = directory / (name + ".sock")
            self.assertEqual(stat.S_IMODE(path.stat().st_mode), 0o660)
            session = aiohttp.ClientSession(connector=aiohttp.UnixConnector(path=str(path)))
            setattr(self, name, session)
            self.addAsyncCleanup(session.close)
        self.good = {"X-DeckLab-Connector-Cert": quote(self.leaves[0], safe="")}

    async def shutdown(self):
        if self.process.returncode is None:
            self.process.terminate()
        await asyncio.wait_for(self.process.wait(), 5)

    async def test_two_listeners_and_leaf_binding(self):
        cases = (
            (self.reader, "/api/devices", HOST, 503),
            (self.reader, "/api/devices", {"Host": "fleet.example.test"}, 403),
            (self.reader, "/api/devices", dict(HOST, Origin="https://other.example.test"), 403),
            (self.enroll, "/api/devices", self.good, 404),
            (self.reader, relay.LINK, dict(HOST, **self.good), 403),
        )
        for session, path, headers, expected in cases:
            async with session.get("http://localhost" + path, headers=headers) as res:
                self.assertEqual(res.status, expected, path)
        wrong = quote(self.leaves[1], safe="")
        for path in (relay.LINK, relay.FLOW + "f" * 32):
            for headers in ({}, {"X-DeckLab-Connector-Cert": wrong},
                            [*self.good.items(), *self.good.items()]):
                async with self.enroll.get("http://localhost" + path, headers=headers) as res:
                    self.assertEqual(res.status, 403, path)
        async with self.enroll.get("http://localhost" + relay.FLOW + "f" * 32, headers=self.good) as res:
            self.assertEqual(res.status, 404)

    async def test_one_enrolled_read_and_no_replay(self):
        async with self.enroll.ws_connect("http://localhost" + relay.LINK, headers=self.good) as control:
            # One station actor at a time.
            with self.assertRaises(aiohttp.WSServerHandshakeError) as caught:
                await self.enroll.ws_connect("http://localhost" + relay.LINK, headers=self.good)
            self.assertEqual(caught.exception.status, 409)
            request = asyncio.create_task(self.reader.get("http://localhost/api/devices",
                                                           headers=dict(HOST, Authorization="Bearer fixture")))
            notice = await control.receive_json(timeout=2)
            self.assertFalse(notice["desktop"])
            address = "http://localhost" + relay.FLOW + notice["flow"]
            with self.assertRaises(aiohttp.WSServerHandshakeError) as caught:
                await self.enroll.ws_connect(address)
            self.assertEqual(caught.exception.status, 403)
            async with self.enroll.ws_connect(address, headers=self.good) as flow:
                query = await flow.receive_json(timeout=2)
                self.assertEqual((query["method"], query["path"], query["origin"]), ("GET", "/api/devices", ORIGIN))
                self.assertEqual(query["headers"].get("Authorization"), "Bearer fixture")
                self.assertNotIn("X-DeckLab-Connector-Cert", query["headers"])
                await flow.send_json({"status": 200, "headers": {"Content-Type": "application/json"}})
                await flow.send_bytes(b'{"devices":[]}')
                await flow.send_str("end")
                async with await request as result:
                    self.assertEqual(result.status, 200)
                    self.assertEqual(await result.json(), {"devices": []})
            async with self.reader.post("http://localhost/mcp", headers=HOST,
                                        json={"jsonrpc": "2.0", "method": "tools/call",
                                              "params": {"name": "write", "arguments": {}}}) as denied:
                self.assertEqual(denied.status, 403)
        async with self.reader.get("http://localhost/api/devices", headers=HOST) as res:
            self.assertEqual(res.status, 503)
        async with self.enroll.get(address, headers=self.good) as res:
            self.assertEqual(res.status, 404)

    async def test_native_preflight_denies_anonymous_success(self):
        local = MagicMock()
        result = local.get.return_value.__aenter__.return_value
        result.status = 200
        public = MagicMock()
        with self.assertRaisesRegex(relay.NativeAuthError, "native-auth-challenge-failed"):
            await relay.connect(public, local, ORIGIN, "https://enroll.example.test", "https://127.0.0.1:9999")
        public.ws_connect.assert_not_called()
        self.assertEqual(local.get.call_args.kwargs["headers"], {"Host": HOST["Host"], "Origin": ORIGIN})

    async def test_mcp_discovery_aligns_with_station_read_policy(self):
        reached = []

        async def access(request):
            return web.json_response({"code": "unauthorized"}, status=401,
                                     headers={"WWW-Authenticate": 'Basic realm="decklab"'})

        async def mcp(request):
            if request.headers.get("Authorization") != "Bearer fixture":
                return web.json_response({"code": "unauthorized"}, status=401,
                                         headers={"WWW-Authenticate": "Bearer"})
            row = await request.json()
            reached.append(row["method"])
            if row["method"] == "tools/list":
                tools = [{"name": name, "inputSchema": {"type": "object"}}
                         for name in ("read_boot", "send_input", "read_terminal", "list_logs",
                                      "list_devices", "read_archive_log", "write_board")]
                result = {"tools": tools, "nextCursor": "another-page"}
            else:
                result = {"structuredContent": {"data": "marker\n"}}
            return web.json_response({"jsonrpc": "2.0", "id": row["id"], "result": result})

        app = web.Application()
        app.router.add_get("/api/access", access)
        app.router.add_post("/mcp", mcp)
        self.enroll.headers.update(self.good)
        async with TestServer(app) as native, aiohttp.ClientSession() as direct:
            url = str(native.make_url("/")).rstrip("/")
            running = asyncio.create_task(relay.connect(self.enroll, direct, ORIGIN, "http://localhost", url))
            try:
                for _ in range(100):
                    async with self.reader.get("http://localhost/api/access", headers=HOST) as res:
                        if res.status == 401:
                            break
                    await asyncio.sleep(.02)
                else:
                    self.fail("control not established")
                request = {"jsonrpc": "2.0", "method": "tools/list", "id": 5}
                address = "http://localhost/mcp"
                agent = dict(HOST, Authorization="Bearer fixture")
                async with self.reader.post(address, headers=agent, json=request) as catalog:
                    self.assertEqual(catalog.status, 200)
                    result = (await catalog.json())["result"]
                    self.assertEqual({item["name"] for item in result["tools"]}, relay.MCP_READ_TOOLS.keys())
                    self.assertEqual(result["tools"][0]["inputSchema"], {"type": "object"})
                    self.assertEqual(result["nextCursor"], "another-page")
                async with self.reader.post(address, headers=HOST, json=request) as denied:
                    self.assertEqual(denied.status, 401)
                    self.assertEqual(denied.headers["WWW-Authenticate"], "Bearer")
                command = mcp_call("read_terminal", {"device": "pico"})
                async with self.reader.post(address, headers=agent, json=command) as read:
                    self.assertEqual(read.status, 200)
                    self.assertEqual((await read.json())["result"]["structuredContent"]["data"], "marker\n")
                command = mcp_call("send_input", {"device": "pico"})
                async with self.reader.post(address, headers=agent, json=command) as denied:
                    self.assertEqual(denied.status, 403)
                self.assertEqual(reached, ["tools/list", "tools/call"])
            finally:
                running.cancel()
                await asyncio.gather(running, return_exceptions=True)

    async def test_auth_challenge_format_and_size(self):
        normal = b'{"code":"unauthorized"}'
        for header, data, accepted in (
                ('Basic realm="decklab", charset="UTF-8"', normal, True),
                ('Basic realm="another"', normal, False),
                ('Basic realm="decklab"', b'{"code":"other"}', False),
                ('Basic realm="decklab"', b'not json', False),
                ('Basic realm="decklab"', b' ' * 8192 + normal, False)):
            async def chunks(*args):
                for index in range(0, len(data), 2000):
                    yield data[index:index + 2000]
            station = MagicMock()
            reply = station.get.return_value.__aenter__.return_value
            reply.status = 401
            reply.headers = {"WWW-Authenticate": header}
            reply.content.iter_chunked = chunks
            if accepted:
                await relay.check_native(station, ORIGIN, "https://127.0.0.1:8444")
            else:
                with self.assertRaisesRegex(relay.NativeAuthError, "native-auth-challenge-failed"):
                    await relay.check_native(station, ORIGIN, "https://127.0.0.1:8444")

    async def test_open_native_auth_closes_existing_sse(self):
        # The application under test talks to the real two-socket broker. Only
        # the native server and edge TLS validation are simulated in this test.
        active = asyncio.Event()
        stop = asyncio.Event()
        open_mode = False
        checks = []
        async def access(request):
            checks.append(1)
            self.assertNotIn("Authorization", request.headers)
            if open_mode:
                return web.json_response({})
            return web.json_response({"code": "unauthorized"}, status=401,
                                     headers={"WWW-Authenticate": 'Basic realm="decklab"'})
        async def events(request):
            self.assertEqual(request.headers["Host"], HOST["Host"])
            self.assertEqual(request.headers["Authorization"], "Bearer fixture")
            response = web.StreamResponse(headers={"Content-Type": "text/event-stream"})
            await response.prepare(request)
            await response.write(b"data: marker\n\n")
            active.set()
            await stop.wait()
            return response
        app = web.Application()
        app.router.add_get("/api/access", access)
        app.router.add_get("/api/session-events", events)
        self.enroll.headers.update(self.good)
        async with TestServer(app) as native, aiohttp.ClientSession() as direct:
            url = str(native.make_url("/")).rstrip("/")
            with patch.object(relay, "AUTH_RECHECK_SECONDS", .15):
                running = asyncio.create_task(relay.connect(self.enroll, direct, ORIGIN, "http://localhost", url))
                try:
                    for _ in range(100):
                        if not checks:
                            await asyncio.sleep(.02)
                            continue
                        probe = await self.reader.get("http://localhost/api/access", headers=HOST)
                        async with probe:
                            if probe.status == 401:
                                self.assertEqual(probe.headers.get("WWW-Authenticate"), 'Basic realm="decklab"')
                                break
                        await asyncio.sleep(.02)
                    else:
                        self.fail("control not established")
                    async with self.reader.get("http://localhost/api/session-events",
                                               headers=dict(HOST, Authorization="Bearer fixture")) as stream:
                        self.assertEqual(await stream.content.readline(), b"data: marker\n")
                        self.assertTrue(active.is_set())
                        open_mode = True
                        with self.assertRaises((aiohttp.ClientError, asyncio.IncompleteReadError)):
                            await asyncio.wait_for(stream.content.readexactly(100), 3)
                    await asyncio.wait_for(asyncio.shield(running), 3)
                finally:
                    stop.set()
                    if not running.done():
                        running.cancel()
                    await asyncio.gather(running, return_exceptions=True)
        async with self.reader.get("http://localhost/api/devices", headers=HOST) as closed:
            self.assertEqual(closed.status, 503)

    async def test_input_and_unconfirmed_desktop_frame_are_dropped(self):
        self.assertTrue(display_flow.viewing('{"type":"heartbeat"}'))
        self.assertFalse(display_flow.viewing('{"type":"key","key":"Enter"}'))
        self.assertFalse(display_flow.viewing('{"type":"clipboard","text":"example"}'))
        late = asyncio.Event()
        async def waiting():
            await late.wait()
            yield None
        async def before_ready():
            for item in ({"type": "frame", "sample": True}, {"type": "ready", "view_only": True}):
                yield aiohttp.WSMessage(aiohttp.WSMsgType.TEXT, json.dumps(item), None)
        viewer = MagicMock()
        viewer.__aiter__.side_effect = waiting
        viewer.send_str = AsyncMock()
        source = MagicMock()
        source.__aiter__.side_effect = before_ready
        await asyncio.wait_for(display_flow.transfer(viewer, source), 1)
        viewer.send_str.assert_not_awaited()

    async def test_duplicate_broker_preserves_active_sockets(self):
        p = await asyncio.create_subprocess_exec(sys.executable, str(HERE / "relay.py"), "broker", env=self.env,
                                                 stderr=asyncio.subprocess.DEVNULL)
        self.assertNotEqual(await asyncio.wait_for(p.wait(), timeout=5), 0)
        async with self.reader.get("http://localhost/api/devices", headers=HOST) as res:
            self.assertEqual(res.status, 503)


if __name__ == "__main__":
    unittest.main()
