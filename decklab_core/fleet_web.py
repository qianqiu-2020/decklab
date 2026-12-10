"""Personal workstation registration and sharing controls."""
from contextlib import contextmanager
import ssl


@contextmanager
def fleet_registration(server, base, connection_factory, *, maintenance_origin=None):
    from .fleet_node import FleetNode

    node = FleetNode(base, connection_factory, maintenance_origin=maintenance_origin)
    node.start()
    server.fleet_node = node
    try:
        yield
    finally:
        node.close()


def fleet_settings(handler, write=False):
    from .fleet_node import FleetError

    https = isinstance(handler.connection, ssl.SSLSocket) or handler._configured_https_proxy()
    local = handler._direct_loopback_origin()
    authorization = handler.headers.get('Authorization')
    if handler.require_login:
        owner = bool(handler.auth_token and handler._owner_authorized())
    elif authorization:
        owner = handler.auth_token and handler._owner_authorized()
        if owner and not (https or local):
            return handler._json(403, {'error': '工位未确认此连接使用 HTTPS。请使用工位本机地址，或检查工位的 HTTPS 入口配置。'})
    else:
        owner = (not handler._browser_share() and handler._owner_authorized()
                 and (local or handler._tailscale_owner_authorized()))
    if not owner:
        return handler._json(403, {'error': '请从工位本机或已认证的 HTTPS 管理页面设置资源共享'})
    bearer_owner = bool(authorization and authorization.startswith('Bearer '))
    node = getattr(handler.server, 'fleet_node', None)
    if node is None:
        return handler._json(503, {'error': '此节点未运行工位注册服务'})
    if not write:
        state = node.snapshot()
        https_status = getattr(handler.server, 'https_status', {})
        state['certificate_status'] = https_status.get('certificate_status')
        return handler._json(200, state)
    origins = handler.headers.get_all('Origin', [])
    expected_origin = ('https://' if https else 'http://') + handler.headers.get('Host', '').lower()
    same_origin = len(origins) == 1 and origins[0].lower() == expected_origin
    explicit_client = not origins and bearer_owner
    if handler.headers.get('Sec-Fetch-Site') == 'cross-site' or not (same_origin or explicit_client):
        return handler._json(403, {'error': '请从当前工位页面提交共享设置'})
    if handler.headers.get_content_type() != 'application/json':
        return handler._json(415, {'error': '需要 JSON 请求'})
    try:
        body = handler._small_json_body(65536)
        if bearer_owner and body.get('actor') == 'web':
            del body['actor']
        action = body.pop('action', None)
        if action == 'enroll' and set(body) == {'center_url', 'registration_code', 'name'}:
            state = node.enroll(**body)
        elif action == 'self-enroll' and set(body) == {'name'}:
            if not (local or https):
                return handler._json(403, {'error': '请在工位本机或已认证的 HTTPS 页面登记工位'})
            state = node.self_enroll(**body)
            certificate = getattr(handler.server, 'managed_web_certificate', None)
            if certificate:
                certificate.request_refresh()
        elif action == 'configure' and set(body) in (
                {'revision', 'paused', 'share_all', 'shared_serials'},
                {'revision', 'paused', 'share_all', 'shared_serials', 'maintenance_serials'}):
            state = node.configure(**body)
        elif action == 'unenroll' and set(body) == {'revision'}:
            state = node.unenroll(**body)
        elif action == 'rename' and set(body) == {'name', 'revision'}:
            state = node.rename(**body)
            certificate = getattr(handler.server, 'managed_web_certificate', None)
            if certificate:
                certificate.request_refresh()
        else:
            return handler._json(400, {'error': '工位配置字段无效'})
    except FleetError as error:
        return handler._json(error.status, {'error': str(error)})
    except (TypeError, ValueError, UnicodeError):
        return handler._json(400, {'error': '工位配置格式无效'})
    except OSError:
        return handler._json(503, {'error': '无法读取或保存工位注册信息'})
    return handler._json(200, state)


def maintenance_exchange(handler, *, write=False):
    """Redeem a ticket only at its intended HTTPS workstation."""
    import json
    import secrets
    import sqlite3
    from urllib.parse import quote

    from . import browser_auth
    from .agent_grants import GrantRevoked
    from .fleet_maintenance import COOKIE, SESSION_SECONDS
    from .fleet_node import FleetError
    from .network import station_https_origin

    node = getattr(handler.server, 'fleet_node', None)
    try:
        origin = station_https_origin('https://' + handler.headers.get('Host', ''))
    except ValueError:
        origin = ''
    if not origin or not handler._tls_cookie():
        return handler._json(403, {'error': '请通过工位的 HTTPS 入口打开维护链接', 'code': 'maintenance-requires-https'})
    if not node or not node.maintenance_origin_is(origin):
        return handler._json(403, {'error': '当前地址与工位登记的维护地址不一致，请从中心重新打开',
                                   'code': 'maintenance-address-mismatch'})
    if not write:
        nonce = secrets.token_urlsafe(18)
        body = _MAINTENANCE_PAGE.replace('SCRIPT_NONCE', nonce).encode('utf-8')
        handler.send_response(200)
        handler.send_header('Content-Type', 'text/html; charset=utf-8')
        handler.send_header('Content-Length', str(len(body)))
        handler.send_header('Cache-Control', 'no-store')
        handler.send_header('Referrer-Policy', 'no-referrer')
        handler.send_header('Content-Security-Policy',
                            f"default-src 'none'; script-src 'nonce-{nonce}'; style-src 'nonce-{nonce}'; "
                            "connect-src 'self'; base-uri 'none'; frame-ancestors 'none'; form-action 'none'")
        handler.end_headers()
        return handler.wfile.write(body)
    if (handler.headers.get('Origin') and not browser_auth.same_origin(handler)
            or handler.headers.get('Sec-Fetch-Site') in ('cross-site', 'same-site')):
        return handler._json(403, {'error': '请在当前工位打开维护链接'})
    if not handler.grant_store or not handler.auth_token:
        return handler._json(403, {'error': '工位管理员需先配置访问密码'})
    if handler.headers.get_content_type() != 'application/json':
        return handler._json(415, {'error': '需要 JSON 请求'})
    try:
        payload = handler._small_json_body(8192)
        if payload.keys() != {'ticket', 'purpose'} or payload['purpose'] not in ('web', 'mcp'):
            raise FleetError('无效的维护授权请求')
        purpose = payload['purpose']
        if purpose == 'web' and not browser_auth.same_origin(handler):
            raise FleetError('请在当前工位打开维护链接', 403)
        if purpose == 'mcp' and not handler._mcp_status().get('mcp_enabled'):
            raise FleetError('该工位的 MCP 服务尚未启用', 503)
        token, grant = node.redeem_maintenance(payload['ticket'], purpose, origin, handler.grant_store)
    except (FleetError, GrantRevoked) as error:
        return handler._json(error.status, {'error': str(error), 'code': error.code})
    except (TypeError, ValueError):
        return handler._json(400, {'error': '无效的维护授权请求'})
    except (ImportError, OSError, sqlite3.Error):
        return handler._json(503, {'error': '暂时无法兑换维护票据，请回中心重新获取'})
    if purpose == 'mcp':
        return handler._json(200, {'url': origin + '/mcp', 'token': token, 'serial': grant['serial'],
                                   'expires': grant['expires'], 'role': grant['role']})
    board_url = '/#device=' + quote(grant['serial'], safe='')
    body = json.dumps({'url': board_url, 'serial': grant['serial'], 'expires': grant['expires']}).encode()
    handler.send_response(200)
    handler.send_header('Content-Type', 'application/json; charset=utf-8')
    handler.send_header('Content-Length', str(len(body)))
    handler.send_header('Cache-Control', 'no-store')
    handler.send_header('Set-Cookie', f'{COOKIE}={token}; Path=/; Secure; HttpOnly; SameSite=Strict; Max-Age={SESSION_SECONDS}')
    handler.end_headers()
    handler.wfile.write(body)


_MAINTENANCE_PAGE = '''<!doctype html>
<html lang="zh-CN"><meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>DeckLab · 板卡维护</title>
<style nonce="SCRIPT_NONCE">
body {margin: 0; min-height: 100dvh; display: grid; place-items: center; background: #eef2f8;
color: #17253a; font: 16px/1.5 system-ui, sans-serif}
main {width: min(34rem, calc(100% - 3rem)); background: white; border: 1px solid #d5deea;
padding: 1.5rem; border-radius: .7rem; box-sizing: border-box}
label {display: block; margin: .75rem 0} input {width: 100%; box-sizing: border-box; padding: .45rem}
</style>
<main><h1>板卡维护</h1><p id="status" role="status">正在核对维护权限…</p>
<section id="credentials" hidden>
<label>MCP 地址<input id="url" readonly></label>
<label>Bearer 令牌<input id="token" readonly></label>
<button type="button" id="copy">复制连接配置</button>
</section></main>
<script nonce="SCRIPT_NONCE">
const status = document.querySelector('#status');
const query = new URLSearchParams(location.hash.slice(1));
history.replaceState(null, '', location.pathname);
const ticket = query.get('ticket');
const purpose = query.get('purpose');
async function exchange() {
  if (!ticket || !['web', 'mcp'].includes(purpose)) throw new Error('请从中心获取板卡维护链接。');
  const response = await fetch(location.pathname, {method:'POST', cache:'no-store',
    headers:{'Content-Type':'application/json'}, body:JSON.stringify({ticket,purpose})});
  const reply = await response.json();
  if (!response.ok) throw new Error(reply.error);
  if (purpose === 'web') { location.replace(reply.url); return; }
  status.textContent = '已获得 ' + reply.serial + ' 的 MCP 维护权限，有效至 ' +
    new Date(reply.expires * 1000).toLocaleTimeString() + '。';
  document.querySelector('#url').value = reply.url;
  document.querySelector('#token').value = reply.token;
  document.querySelector('#credentials').hidden = false;
  document.querySelector('#copy').addEventListener('click', async event => {
    await navigator.clipboard.writeText(JSON.stringify({url:reply.url,
      headers:{Authorization:'Bearer ' + reply.token}}, null, 2));
    event.target.textContent = '已复制';
  });
}
exchange().catch(error => { status.textContent = error.message || '无法获取维护权限。'; });
</script></html>'''
