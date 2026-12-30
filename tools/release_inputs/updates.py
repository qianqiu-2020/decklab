"""Validate release metadata and verify downloads for the publishing tools."""
import hashlib
import json
from pathlib import Path
import re
import ssl
import time
from urllib.parse import urlsplit
from urllib.request import HTTPRedirectHandler, HTTPSHandler, Request, build_opener

from .version import __version__

VERSION = re.compile(r'[0-9]{1,6}\.[0-9]{1,6}\.[0-9]{1,6}')
PROJECT = 'https://github.com/qianqiu-2020/decklab'
LATEST = 'https://api.github.com/repos/qianqiu-2020/decklab/releases/latest'
MAX_RELEASE_NOTES = 24000
MAX_PACKAGE = 512 * 1024 * 1024
LEGACY_ATTACHMENTS_THROUGH = (1, 19, 216)  # Standalone Mac ZIP and public Windows install receipt.
MODBUS_COMPONENTS = ('linux-modbus-driver', 'windows-modbus-driver')
ESPHOME_BOARD_COMPONENTS = ('linux-esphome-board-driver', 'windows-esphome-board-driver')
GITHUB_INSTALLER_ALIASES = {
    'linux': 'decklab_latest_amd64.deb',
    'windows': 'decklab-windows-x64-setup.exe',
    'linux-station': 'decklab-station_latest_amd64.deb',
    'windows-station': 'decklab-station-windows-x64-setup.exe',
}
UPDATE_CONFIG_ROOT = Path(__file__).resolve().parents[2]
UPDATE_CHANNEL = 'update-channel.json'
EDITION_FILE = 'release-edition.txt'
NEXUS_CA_FILE = 'update-nexus-ca.pem'
PEM_CERTIFICATES = re.compile(rb'(?:\s*-----BEGIN CERTIFICATE-----\s+[A-Za-z0-9+/=\r\n]+'
                              rb'-----END CERTIFICATE-----\s*)+')


class UpdateError(ValueError):
    pass


def version_key(value):
    if not isinstance(value, str) or not VERSION.fullmatch(value):
        raise UpdateError('无法识别发布版本号')
    return tuple(map(int, value.split('.')))


def nexus_update_base(value):
    """Validate the raw repository directory supplied to the private build."""
    if not isinstance(value, str):
        raise UpdateError('Invalid Nexus update directory')
    url = urlsplit(value.rstrip('/'))
    if (url.scheme != 'https' or not url.hostname or url.username or url.password
            or url.query or url.fragment or not re.fullmatch(r'/repository(?:/[A-Za-z0-9_-]+){2,}', url.path)):
        raise UpdateError('Invalid Nexus update directory')
    return url.geturl()


def write_packaged_update_channel(directory, base=None, ca_file=None):
    directory = Path(directory)
    if not base:
        if ca_file:
            raise UpdateError('Nexus CA needs a private update directory')
        (directory / UPDATE_CHANNEL).unlink(missing_ok=True)
        (directory / NEXUS_CA_FILE).unlink(missing_ok=True)
        (directory / EDITION_FILE).write_text('community\n', encoding='ascii')
        return
    config = {'nexus_base': nexus_update_base(base)}
    if ca_file:
        data = Path(ca_file).read_bytes()
        if len(data) > 128 * 1024 or not PEM_CERTIFICATES.fullmatch(data):
            raise UpdateError('Nexus CA file must contain only PEM certificates')
        try:
            ssl.create_default_context(cadata=data.decode('ascii'))
        except (ssl.SSLError, ValueError) as error:
            raise UpdateError('Invalid Nexus CA certificate') from error
        (directory / NEXUS_CA_FILE).write_bytes(data)
        config['nexus_ca'] = True
    else:
        (directory / NEXUS_CA_FILE).unlink(missing_ok=True)
    (directory / UPDATE_CHANNEL).write_text(json.dumps(config) + '\n', encoding='utf-8')
    (directory / EDITION_FILE).write_text('internal\n', encoding='ascii')


def packaged_update_channel(directory=None):
    installed = directory is not None
    root = Path(directory) if installed else UPDATE_CONFIG_ROOT
    try:
        edition = (root / EDITION_FILE).read_text(encoding='ascii').strip()
    except FileNotFoundError:
        # The marker is mandatory for packaged installations, including a
        # damaged internal install that has lost both of its update files.
        if (installed or root == Path('/usr/lib/decklab')
                or (root / 'installation.json').exists()):
            raise UpdateError('缺少 DeckLab 发行版标识，请使用原渠道安装包修复') from None
        edition = None  # Source checkout, outside the installer lifecycle.
    except (OSError, ValueError) as error:
        raise UpdateError('无法读取 DeckLab 发行版标识') from error
    if edition not in (None, 'community', 'internal'):
        raise UpdateError('DeckLab 发行版标识无效，请使用原渠道安装包修复')
    config = root / UPDATE_CHANNEL
    try:
        with config.open(encoding='utf-8') as source:
            data = json.load(source)
    except FileNotFoundError:
        if edition == 'internal' or (root / NEXUS_CA_FILE).exists():
            raise UpdateError('内部版更新配置缺失，请使用内部安装包修复') from None
        return None
    except (OSError, ValueError) as error:
        raise UpdateError('无法读取随包安装的更新源') from error
    if edition == 'community':
        raise UpdateError('开源版发行标识与内部更新配置不一致，请使用原渠道安装包修复')
    if (not isinstance(data, dict) or 'nexus_base' not in data
            or data.keys() - {'nexus_base', 'nexus_ca'}
            or ('nexus_ca' in data and data['nexus_ca'] is not True)):
        raise UpdateError('无法识别随包安装的更新源')
    return {'nexus_base': nexus_update_base(data['nexus_base']), 'nexus_ca': data.get('nexus_ca', False)}


def arch_package_name(version, internal=False):
    name = 'decklab-internal' if internal else 'decklab'
    return f'{name}-{version}-1-x86_64.pkg.tar.zst'


def package_name(platform_id, version):
    return {'linux': f'decklab_{version}_amd64.deb',
            'windows': f'decklab-{version}-windows-x64-setup.exe',
            'darwin': f'decklab-{version}-macos-arm64.dmg'}.get(platform_id)


def component_name(kind, version):
    version_key(version)
    return {
        'linux-station': f'decklab-station_{version}_amd64.deb',
        'linux-desktop': f'decklab-desktop_{version}_amd64.deb',
        'linux-titanx': f'decklab-titanx_{version}_amd64.deb',
        'windows-station': f'decklab-{version}-station-windows-x64-setup.exe',
        'windows-desktop': f'decklab-{version}-desktop-windows-amd64.zip',
        'windows-titanx': f'decklab-{version}-titanx-windows-amd64.zip',
        'linux-modbus-driver': f'decklab-modbus-driver-{version}-linux-amd64.tar.gz',
        'windows-modbus-driver': f'decklab-modbus-driver-{version}-windows-amd64.zip',
        'linux-esphome-board-driver': f'decklab-esphome-board-driver-{version}-linux-amd64.tar.gz',
        'windows-esphome-board-driver': f'decklab-esphome-board-driver-{version}-windows-amd64.zip',
    }[kind]


class GitHubRedirects(HTTPRedirectHandler):
    def redirect_request(self, req, fp, code, msg, headers, newurl):
        url = urlsplit(newurl)
        if (url.scheme != 'https' or url.netloc not in (
                'api.github.com', 'github.com', 'release-assets.githubusercontent.com', 'objects.githubusercontent.com')):
            raise UpdateError('GitHub 返回了不受支持的下载跳转')
        return super().redirect_request(req, fp, code, msg, headers, newurl)


def open_github(url):
    request = Request(url, headers={'User-Agent': 'DeckLab/' + __version__,
                                   'Accept': 'application/vnd.github+json' if url == LATEST else '*/*'})
    return build_opener(GitHubRedirects()).open(request, timeout=12)


class NexusRedirects(HTTPRedirectHandler):
    def __init__(self, directory):
        self.directory = directory + '/'

    def allows(self, url):
        if not url.startswith(self.directory):
            return False
        path = url[len(self.directory):]
        return (re.fullmatch(r'[A-Za-z0-9_.-]+(?:/[A-Za-z0-9_.-]+)*', path) is not None
                and all(part not in ('.', '..') for part in path.split('/')))

    def redirect_request(self, req, fp, code, msg, headers, newurl):
        if not self.allows(newurl):
            raise UpdateError('Nexus 返回了更新目录以外的跳转')
        return super().redirect_request(req, fp, code, msg, headers, newurl)


def open_nexus(url, base, *, config_root=None):
    handler = NexusRedirects(base)
    if not handler.allows(url):
        raise UpdateError('安装包不在配置的 Nexus 更新目录下')
    request = Request(url, headers={'User-Agent': 'DeckLab/' + __version__})
    channel = packaged_update_channel(config_root) if config_root is not None else packaged_update_channel()
    if channel and channel['nexus_base'] == base and channel['nexus_ca']:
        try:
            root = UPDATE_CONFIG_ROOT if config_root is None else Path(config_root)
            context = ssl.create_default_context(cafile=str(root / NEXUS_CA_FILE))
        except (OSError, ValueError) as error:
            raise UpdateError('无法读取随包安装的 Nexus CA 证书') from error
        return build_opener(handler, HTTPSHandler(context=context)).open(request, timeout=12)
    return build_opener(handler).open(request, timeout=12)


def release_package(data, version, base, target, component=None):
    name = component_name(component, version) if component else package_name(target, version)
    if target == 'arch' and not component:
        name = arch_package_name(version, internal=bool(base))
    if not name:
        return None
    if not base:
        return github_release_asset(data, version, name)
    items = data.get('components' if component else 'packages', {})
    entry = items.get(component or target) if isinstance(items, dict) else None
    if isinstance(entry, dict) and entry.get('name') == name:
        return _package_metadata(name, f'{base}/v{version}/{name}', entry.get('size'), entry.get('sha256'))


def github_release_asset(data, version, name):
    url = f'{PROJECT}/releases/download/v{version}/{name}'
    assets = data.get('assets')
    if not isinstance(assets, list):
        return None
    matches = [asset for asset in assets if isinstance(asset, dict) and asset.get('name') == name]
    if len(matches) != 1:
        return None
    entry = matches[0]
    if entry.get('state') != 'uploaded' or entry.get('browser_download_url') != url:
        return None
    digest = entry.get('digest')
    if isinstance(digest, str) and digest.startswith('sha256:'):
        return _package_metadata(name, url, entry.get('size'), digest[7:])


def _package_metadata(name, url, size, digest):
    if type(size) is int and 0 < size <= MAX_PACKAGE and isinstance(digest, str) and re.fullmatch(r'[0-9a-f]{64}', digest):
        return {'name': name, 'url': url, 'size': size, 'sha256': digest}


def verify_package_stream(response, package, *, output=None, deadline=None):
    digest = hashlib.sha256()
    size = 0
    if deadline is None:
        deadline = time.monotonic() + 900
    while block := response.read(1024 * 1024):
        size += len(block)
        if size > package['size'] or time.monotonic() > deadline:
            raise UpdateError('安装包超过公布的大小或下载超时')
        digest.update(block)
        if output is not None:
            output.write(block)
    sha256 = digest.hexdigest()
    if size != package['size'] or sha256 != package['sha256']:
        raise UpdateError('安装包 SHA-256 或大小与发布记录不一致')
    return {'size': size, 'sha256': sha256}
