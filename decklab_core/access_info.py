"""Print browser access links from the existing local Web service.

This is an installer/administrator entry point, not a second service or a node
pairing protocol. Share links use the existing API and browser session cookie.
"""
import argparse
import http.client
import ipaddress
import json
from pathlib import Path
import re
import shlex
import time
from urllib.error import HTTPError
from urllib.request import HTTPRedirectHandler, ProxyHandler, Request, build_opener

from .web_settings import WebSettings
from .network import station_https_origin


class _LocalRequests(HTTPRedirectHandler):
    def redirect_request(self, req, fp, code, msg, headers, newurl):
        raise ValueError('local access API returned a redirect')


def read_environment(path):
    raw = Path(path).read_text(encoding='utf-8-sig')
    if len(raw.encode()) > 65536:
        raise ValueError('configuration exceeds size limit')
    values = {}
    for line in raw.splitlines():
        words = shlex.split(line, comments=True)
        if len(words) == 1 and words[0].startswith('DECKLAB_') and '=' in words[0]:
            key, value = words[0].split('=', 1)
            values[key] = value
    return values


def links(environment, opener=None):
    base = environment.get('DECKLAB_BASE', '/data/decklab-data')
    effective = WebSettings(Path(base) / 'web-settings.json', environment).effective()['environment']
    bind, port, token = effective['BIND'], int(effective['PORT']), effective['AUTH_TOKEN']
    host = '127.0.0.1' if bind in ('0.0.0.0', '::', 'localhost') else bind
    authority = ('[' + host + ']' if ':' in host else host) + ':' + str(port)
    opener = opener or build_opener(ProxyHandler({}), _LocalRequests())
    headers = {'Authorization': 'Bearer ' + token} if token else {}
    def request(path, post=False):
        with opener.open(Request('http://' + authority + path, data=b'' if post else None, headers=headers), timeout=2) as response:
            raw = response.read(65537)
        if len(raw) > 65536:
            raise ValueError('local access response exceeds size limit')
        return json.loads(raw)
    try:
        access = request('/api/access')
    except HTTPError as error:
        if error.code != 428 or token:
            raise
        error.close()
        return {'urls':['http://' + authority + '/'], 'expires_in':None, 'browser_only':True, 'setup_required':True}
    # Only advertise the running configuration, including during a pending Web restart.
    public = station_https_origin(access.get('public_origin', ''))
    path, expires = '/', None
    if not access.get('open_access'):
        share = request('/api/share-link', True)
        path, expires = share.get('path'), share.get('expires_in')
        if not isinstance(path, str) or not re.fullmatch(r'/share/[A-Za-z0-9_.-]+', path):
            raise ValueError('invalid local share response')
    hosts = [host]
    if bind in ('0.0.0.0', '::'):
        for item in access.get('lan_hosts', []):
            try:
                address = ipaddress.ip_address(item)
            except ValueError:
                continue
            if not address.is_loopback and not address.is_unspecified and not address.is_link_local:
                hosts.append(str(address))
    tls_port = access.get('share_https_port')
    has_tls = type(tls_port) is int and 1 <= tls_port <= 65535
    urls = []
    for address in dict.fromkeys(hosts):
        try:
            loopback = ipaddress.ip_address(address).is_loopback
        except ValueError:
            loopback = address.lower() == 'localhost'
        secure = has_tls and not loopback
        url_host = '[' + address + ']' if ':' in address else address
        urls.append(f'{"https" if secure else "http"}://{url_host}:{tls_port if secure else port}{path}')
    return {'urls': [public + path] if public else urls, 'expires_in': expires, 'browser_only': True}


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--config', type=Path, default=Path('/etc/decklab/decklab.env'))
    parser.add_argument('--json', action='store_true')
    parser.add_argument('--wait', type=float, default=0, metavar='SECONDS',
                        help='wait up to 60 seconds for the installed Web service')
    args = parser.parse_args(argv)
    if not 0 <= args.wait <= 60:
        parser.error('--wait must be between 0 and 60 seconds')
    try:
        environment = read_environment(args.config)
    except (OSError, ValueError):
        parser.exit(1, '无法读取 DeckLab 配置；请使用 sudo decklab-access。\n')
    deadline = time.monotonic() + args.wait
    while True:
        try:
            result = links(environment)
            break
        except HTTPError as error:
            if error.code in (401, 403):
                parser.exit(1, 'DeckLab 访问凭证与运行服务不一致；请核对服务配置。\n')
            if error.code < 500:
                parser.exit(1, 'DeckLab 访问地址请求失败；请核对服务配置。\n')
        except ValueError:
            parser.exit(1, 'DeckLab 访问配置或响应无效；请核对服务配置。\n')
        except (OSError, http.client.HTTPException):
            pass
        remaining = deadline - time.monotonic()
        if remaining <= 0:
            parser.exit(1, 'DeckLab 服务未就绪；请查看 systemctl status decklab 和 journalctl -u decklab。\n')
        time.sleep(min(.25, remaining))
    if args.json:
        print(json.dumps(result))
    else:
        print('请在控制机打开以下地址设置管理员密码。' if result.get('setup_required') else '在浏览器打开以下链接即可访问工位：')
        for url in result['urls']:
            print('  ' + url)
        if result['expires_in']:
            print('访问授权有效期：%s 小时；需要新链接时运行 sudo decklab-access。' % (result['expires_in'] / 3600))


if __name__ == '__main__':
    main()
