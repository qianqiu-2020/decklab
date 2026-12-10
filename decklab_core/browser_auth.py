"""Administrator sign-in and first-run setup at the station Web boundary."""

import hmac
import html
import sqlite3
from urllib.parse import parse_qs, urlsplit

from .agent_grants import ADMIN_SESSION_SECONDS
from .fleet_maintenance import COOKIE


SETUP_STEPS = ('workstation', 'wiring')


def setup_query(path):
    """Carry the onboarding step through sign-in and the HTTPS redirect."""
    step = parse_qs(urlsplit(path).query).get('setup', [''])[0]
    return f'?setup={step}' if step in SETUP_STEPS else ''


def page(handler, mode, *, message='', status=200):
    setup = mode == 'setup'
    local = not setup or bool(handler._direct_loopback_origin())
    title = '设置管理员密码' if setup else '管理员登录'
    label = '设置密码并登录' if setup else '登录'
    field = ''
    if local:
        verify = ('<label>确认密码<input name="confirm" type="password" autocomplete="new-password" '
                  'required minlength="12" maxlength="256"></label>') if setup else ''
        autocomplete = 'new-password' if setup else 'current-password'
        minimum = ' minlength="12"' if setup else ''
        field = (f'<form method="post" action="/{mode}{setup_query(handler.path)}"><label>管理员密码'
                 f'<input name="password" type="password" autocomplete="{autocomplete}" required{minimum} '
                 f'maxlength="256" autofocus></label>{verify}<button>{label}</button></form>')
    hint = ('至少 12 个字符。设置后可以在局域网使用此密码登录。' if local else
            f'请在运行 DeckLab 的电脑打开 http://127.0.0.1:{handler.server.server_address[1]}/ 完成首次设置。') if setup else ''
    body = f'''<!doctype html><html lang="zh-CN"><meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1"><title>DeckLab · {title}</title>
<style>
*{{box-sizing:border-box}}body{{margin:0;min-height:100dvh;display:grid;place-items:center;padding:24px;
font:16px/1.55 system-ui,sans-serif;background:#eef2f8;color:#17253a}}main{{width:min(100%,420px);
padding:30px;background:#fff;border:1px solid #d5deea;border-radius:12px}}h1{{font-size:24px;margin:0 0 12px}}
p{{color:#45566e}}label{{display:block;margin:16px 0}}input,button{{display:block;font:inherit;width:100%;
padding:10px 12px;margin-top:6px;border:1px solid #a9b8ce;border-radius:7px}}button{{background:#214f80;
color:white;border-color:#214f80;cursor:pointer}}[role=alert]{{color:#a22430}}
</style><main><h1>DeckLab · {title}</h1><p>{hint}</p>
{f'<p role="alert">{html.escape(message)}</p>' if message else ''}{field}</main></html>'''.encode()
    handler.send_response(status)
    handler.send_header('Content-Type', 'text/html; charset=utf-8')
    handler.send_header('Cache-Control', 'no-store')
    handler.send_header('Referrer-Policy', 'same-origin')
    handler.send_header('Content-Security-Policy', "default-src 'none'; style-src 'unsafe-inline'; form-action 'self'; frame-ancestors 'none'")
    handler.send_header('Content-Length', str(len(body)))
    handler.end_headers()
    handler.wfile.write(body)


def same_origin(handler):
    if handler.headers.get('Sec-Fetch-Site') in ('cross-site', 'same-site'):
        return False
    scheme = 'https' if handler._tls_cookie() else 'http'
    host = handler.headers.get('Host', '')
    return bool(host and handler.headers.get('Origin') == f'{scheme}://{host}')


def credentials(handler):
    if handler.headers.get('Content-Type', '').split(';', 1)[0].strip() != 'application/x-www-form-urlencoded':
        raise ValueError('无效的表单')
    length = handler._small_body_length(4096)
    body = handler.rfile.read(length)
    if len(body) != length:
        raise ValueError('请求不完整')
    fields = parse_qs(body.decode('ascii'), keep_blank_values=True, max_num_fields=2, errors='strict')
    if any(len(values) != 1 for values in fields.values()):
        raise ValueError('表单字段重复')
    return {key: values[0] for key, values in fields.items()}


def redirect(handler, path, *, token=None, clear=False):
    handler.send_response(303)
    handler.send_header('Location', path)
    if token is not None or clear:
        cookie = f'{handler._admin_cookie_name()}={token or ""}; Path=/; HttpOnly; SameSite=Strict'
        cookie += f'; Max-Age={ADMIN_SESSION_SECONDS if token else 0}'
        handler.send_header('Set-Cookie', cookie + ('; Secure' if handler._tls_cookie() else ''))
    if clear and handler._tls_cookie():
        handler.send_header('Set-Cookie', f'{COOKIE}=; Path=/; Secure; HttpOnly; SameSite=Strict; Max-Age=0')
    handler.send_header('Cache-Control', 'no-store')
    handler.send_header('Content-Length', '0')
    handler.end_headers()


def post(handler, mode):
    if not same_origin(handler):
        return handler._json(403, {'error':'请从工位登录页提交表单'})
    store = handler.grant_store
    if store is None:
        return handler._json(503, {'error':'登录服务尚未就绪'})
    if mode == 'logout':
        store.close_admin_session(handler._cookie_value(handler._admin_cookie_name()))
        return redirect(handler, '/login', clear=True)
    setup = mode == 'setup'
    if setup and (not handler.require_login or not handler._direct_loopback_origin() or handler.auth_token):
        return handler._json(403, {'error':'首次设置仅可在工位电脑进行'})
    try:
        fields = credentials(handler)
        password = fields.get('password', '')
        if setup:
            if (not 12 <= len(password) <= 256 or password != fields.get('confirm')
                    or not password.strip() or any(ord(char) < 32 for char in password)):
                raise ValueError('请填写一致的密码，两次均至少 12 个字符。')
            handler._initialize_admin_password(password)
        elif (not handler.auth_token or not password or len(password) > 256
              or not hmac.compare_digest(password.encode(), handler.auth_token.encode())):
            return page(handler, 'login', status=401, message='管理员密码不正确。')
        return redirect(handler, '/?setup=workstation' if setup else '/' + setup_query(handler.path), token=store.open_admin_session(password))
    except (ValueError, UnicodeError) as error:
        return page(handler, mode, status=getattr(error, 'status', 400), message=str(error))
    except (OSError, sqlite3.Error):
        return page(handler, mode, status=503, message='无法保存登录状态，请稍后再试。')
