"""One station, native DeckLab desktop only. No arbitrary network targets or device input."""
import asyncio
import json
import re
import time
from urllib.parse import parse_qsl, urlsplit

import aiohttp
from yarl import URL
from aiohttp import WSMsgType, web

PROTOCOL = 'decklab-desktop-v1'
NATIVE_VIEW = 'decklab-desktop-view-v1'
DISPLAY_MAX = 4 * 1024 * 1024
DESKTOP = '/api/desktop/stream'
OUTPUT_TYPES = {'ready', 'frame', 'observed', 'heartbeat', 'closed', 'reset', 'error'}


def valid_url(path):
    if not isinstance(path, str) or not path.isascii() or any(ord(c) <= 32 or ord(c) == 127 for c in path):
        return False
    parts = urlsplit(path)
    if (len(path) > 1600 or parts.path != DESKTOP or parts.fragment or parts.netloc or parts.scheme
            or not path.startswith(DESKTOP + '?')):
        return False
    try:
        fields = parse_qsl(parts.query, strict_parsing=True, max_num_fields=4, keep_blank_values=True)
    except ValueError:
        return False
    return len(fields) == 4 and {k for k, v in fields} == {'key', 'serial', 'sid', 'client_id'} and all(
        re.fullmatch(r'[a-zA-Z0-9_.:-]{1,128}', v) for k, v in fields)


def viewing(text):
    if len(text) > 1024:
        return False
    try:
        item = json.loads(text)
    except ValueError:
        return False
    if not isinstance(item, dict):
        return False
    if item == {'type': 'heartbeat'}:
        return True
    return (set(item) == {'type', 'frame_id', 'sequence'} and item.get('type') == 'observed'
            and isinstance(item.get('frame_id'), str)
            and re.fullmatch(r'[a-f0-9]{32}', item['frame_id']) is not None
            and type(item.get('sequence')) is int and 0 <= item['sequence'] < 2**53)


async def transfer(viewer, source, expires=None):
    # Both broker and station enforce exactly the same allowlist. Frames with
    # native clipboard/input/release/lease data are never forwarded.
    async def outputs():
        ready = False
        async for msg in source:
            if expires is not None and time.time() >= expires:
                break
            if msg.type != WSMsgType.TEXT or len(msg.data) > DISPLAY_MAX:
                break
            try:
                item = json.loads(msg.data)
            except ValueError:
                break
            if not isinstance(item, dict) or item.get('type') not in OUTPUT_TYPES:
                break
            kind = item['type']
            if kind == 'ready':
                if item.get('view_only') is not True:
                    break
                ready = True
            elif not ready and kind not in {'closed', 'error'}:
                break
            await asyncio.wait_for(viewer.send_str(msg.data), 6)

    async def observations():
        async for msg in viewer:
            if msg.type != WSMsgType.TEXT or not viewing(msg.data):
                # Never deliver the attempted input, even if the native actor is
                # authorized to control. Closing requires the native session to
                # perform its normal held-key cleanup.
                await viewer.close(code=1008, message=b'view-only')
                return
            await asyncio.wait_for(source.send_str(msg.data), 6)

    tasks = [asyncio.create_task(outputs()), asyncio.create_task(observations())]
    if expires is not None:
        tasks.append(asyncio.create_task(asyncio.sleep(max(0, expires - time.time()))))
    try:
        await asyncio.wait(tasks, return_when=asyncio.FIRST_COMPLETED)
    finally:
        for task in tasks:
            if not task.done():
                task.cancel()
        await asyncio.gather(*tasks, return_exceptions=True)


async def native(sock, session, origin, base, query, expiry):
    # Public authority is deployment configuration, never a header forwarded
    # verbatim. Only the enrolled station Service and the native TLS CA are used.
    authority = urlsplit(origin).netloc
    if not valid_url(query['path']) or query.get('origin') != origin:
        await sock.send_json({'status': 403})
        return
    headers = {k: v for k, v in query['headers'].items() if k in ('Authorization', 'Cookie')}
    headers['Host'] = authority
    try:
        url = URL(base + query['path'], encoded=True)
        peer = await session.ws_connect(url, headers=headers, origin=origin, protocols=[NATIVE_VIEW],
                                        max_msg_size=DISPLAY_MAX, compress=0, timeout=5, autoping=True)
    except aiohttp.WSServerHandshakeError as exc:
        status = exc.status if exc.status in (400, 401, 403, 404, 409, 429, 503) else 502
        await sock.send_json({'status': status})
        return
    try:
        if peer.protocol != NATIVE_VIEW:
            await sock.send_json({'status': 502})
            return
        await sock.send_json({'status': 101, 'protocol': PROTOCOL})
        await transfer(sock, peer, expiry)
    finally:
        await peer.close()


async def browser_flow(request, ws, meta, expires):
    if meta.get('status') != 101 or meta.get('protocol') != PROTOCOL:
        return web.json_response({'error': 'native desktop handshake denied'}, status=meta.get('status', 502))
    viewer = web.WebSocketResponse(protocols=[PROTOCOL], compress=False, max_msg_size=1024)
    await viewer.prepare(request)
    try:
        await transfer(viewer, ws, expires)
    finally:
        if not viewer.closed:
            await viewer.close()
    return viewer
