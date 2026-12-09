"""Deployment defaults for workstation registration. Only the configured origin gets extra trust."""
import ipaddress
import json
import os
from pathlib import Path
import ssl
from urllib.parse import urlsplit

from .fleet_node_execution import FleetError
from .updates import EDITION_FILE, PEM_CERTIFICATES

CONFIG_FILE = 'fleet-center.json'
ROOT = Path(__file__).resolve().parents[1]


def packaged_internal(root=None):
    try:
        return ((ROOT if root is None else Path(root)) / EDITION_FILE).read_text(encoding='ascii').strip() == 'internal'
    except (OSError, UnicodeError):
        return False


def center_origin(url):
    if not isinstance(url, str) or any(c.isspace() or ord(c) < 32 or c == '\\' for c in url):
        raise FleetError('中心地址格式无效')
    try:
        parsed = urlsplit(url)
        host = parsed.hostname
        port = parsed.port
        if (not host or parsed.scheme not in ('https', 'http') or parsed.path not in ('', '/')
                or parsed.username is not None or parsed.password is not None or parsed.query or parsed.fragment
                or port is not None and not 1 <= port <= 65535):
            raise ValueError()
        if parsed.scheme == 'http' and host != 'localhost' and not ipaddress.ip_address(host).is_loopback:
            raise ValueError()
    except ValueError:
        raise FleetError('请输入受信 HTTPS 中心地址，本机测试可以使用回环 HTTP') from None
    return parsed.geturl().rstrip('/')


class CenterCAError(FleetError):
    def __init__(self, origin):
        super().__init__('中心 CA 需为可读取的有效 PEM 证书，并配有 HTTPS 地址')
        self.origin = origin


def same_origin(first, second):
    a, b = urlsplit(first), urlsplit(second)
    port = 443 if a.scheme == 'https' else 80
    return a.scheme == b.scheme and a.hostname == b.hostname and (a.port or port) == (b.port or port)


def _checked(url, pem=None):
    if not url and pem is None:
        return '', None
    origin = center_origin(url)
    if pem is not None:
        try:
            data = pem.encode('ascii')
            if (not origin.startswith('https://') or len(data) > 128 * 1024
                    or not PEM_CERTIFICATES.fullmatch(data)):
                raise ValueError()
            ssl.SSLContext(ssl.PROTOCOL_TLS_CLIENT).load_verify_locations(cadata=pem)
        except (AttributeError, UnicodeError, ValueError, ssl.SSLError):
            raise CenterCAError(origin) from None
    return origin, pem


def _read_ca(url, ca_file):
    if not ca_file:
        return None
    try:
        with Path(ca_file).open('rb') as src:
            return src.read(128 * 1024 + 1).decode('ascii')
    except (UnicodeError, OSError):
        raise CenterCAError(center_origin(url)) from None


def write_packaged_center(root, url=None, ca_file=None):
    path = Path(root) / CONFIG_FILE
    if not url and not ca_file:
        path.unlink(missing_ok=True)
        return
    if (path.parent / EDITION_FILE).read_text(encoding='ascii').strip() != 'internal':
        raise FleetError('社区安装包不能预置组织中心配置')
    url, pem = _checked(url, _read_ca(url, ca_file))
    data = {'url': url}
    if pem is not None:
        data['ca_pem'] = pem
    path.write_text(json.dumps(data) + '\n', encoding='utf-8')


def deployment_center(root=None, environ=None):
    env = os.environ if environ is None else environ
    if 'DECKLAB_FLEET_CENTER_URL' in env or env.get('DECKLAB_FLEET_CENTER_CA'):
        url = env.get('DECKLAB_FLEET_CENTER_URL')
        return _checked(url, _read_ca(url, env.get('DECKLAB_FLEET_CENTER_CA')))
    root = ROOT if root is None else Path(root)
    path = root / CONFIG_FILE
    if not path.exists():
        return '', None
    try:
        if (root / EDITION_FILE).read_text(encoding='ascii').strip() != 'internal':
            return '', None
        with path.open('rb') as src:
            raw = src.read(256 * 1024 + 1)
        if len(raw) > 256 * 1024:
            raise ValueError()
        data = json.loads(raw)
        if not isinstance(data, dict) or not data.get('url') or data.keys() - {'url', 'ca_pem'}:
            raise ValueError()
        return _checked(data['url'], data.get('ca_pem'))
    except CenterCAError:
        raise
    except (OSError, ValueError, UnicodeError):
        raise FleetError('无法读取随包安装的中心地址或 CA 证书') from None


def center_tls_context(origin, defaults):
    context = ssl.create_default_context()
    if defaults[1] is not None and same_origin(origin, defaults[0]):
        context.load_verify_locations(cadata=defaults[1])
    return context
