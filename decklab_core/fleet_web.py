"""Personal workstation registration and sharing controls."""
from contextlib import contextmanager
import ssl


@contextmanager
def fleet_registration(server, base, connection_factory):
    from .fleet_node import FleetNode

    node = FleetNode(base, connection_factory)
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
        return handler._json(200, node.snapshot())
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
        elif action == 'configure' and set(body) == {'revision', 'paused', 'share_all', 'shared_serials'}:
            state = node.configure(**body)
        elif action == 'unenroll' and set(body) == {'revision'}:
            state = node.unenroll(**body)
        else:
            return handler._json(400, {'error': '工位配置字段无效'})
    except FleetError as error:
        return handler._json(error.status, {'error': str(error)})
    except (TypeError, ValueError, UnicodeError):
        return handler._json(400, {'error': '工位配置格式无效'})
    except OSError:
        return handler._json(503, {'error': '无法读取或保存工位注册信息'})
    return handler._json(200, state)
