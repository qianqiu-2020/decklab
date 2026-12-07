"""Check and install a versioned DeckLab package from its packaged release channel."""
import argparse
from contextlib import nullcontext
import hashlib
import json
import os
from pathlib import Path
import platform
import re
import ssl
import subprocess
import sys
import tempfile
import time
from zipfile import BadZipFile
from urllib.error import URLError
from urllib.parse import urlsplit
from urllib.request import HTTPRedirectHandler, HTTPSHandler, Request, build_opener

from . import __version__
from .version import RELEASE_VERSION as VERSION


PROJECT = 'https://github.com/qianqiu-2020/decklab'
LATEST = 'https://api.github.com/repos/qianqiu-2020/decklab/releases/latest'
MAX_PACKAGE = 512 * 1024 * 1024
MAX_RELEASE_NOTES = 24000
MODBUS_COMPONENTS = ('linux-modbus-driver', 'windows-modbus-driver')
ESPHOME_BOARD_COMPONENTS = ('linux-esphome-board-driver', 'windows-esphome-board-driver')
GITHUB_INSTALLER_ALIASES = {
    'linux': 'decklab_latest_amd64.deb',
    'windows': 'decklab-windows-x64-setup.exe',
    'linux-station': 'decklab-station_latest_amd64.deb',
    'windows-station': 'decklab-station-windows-x64-setup.exe',
}
UPDATE_CONFIG_ROOT = Path(__file__).resolve().parents[1]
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


def platform_name():
    if platform.machine().lower() not in ('amd64', 'x86_64'):
        return ''
    if sys.platform == 'win32':
        return 'windows'
    if sys.platform.startswith('linux'):
        return 'linux'
    return ''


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
        if (installed or getattr(sys, 'frozen', False) or root == Path('/usr/lib/decklab')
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


def packaged_update_base():
    channel = packaged_update_channel()
    return channel['nexus_base'] if channel else None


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


def package_name(platform_id, version):
    return {'linux': f'decklab_{version}_amd64.deb',
            'windows': f'decklab-{version}-windows-x64-setup.exe'}.get(platform_id)


def component_name(kind, version):
    version_key(version)
    return {
        'linux-station': f'decklab-station_{version}_amd64.deb',
        'linux-web-assets': f'decklab-web-assets_{version}_amd64.zip',
        'linux-web-assets-metadata': f'decklab-web-assets_{version}_amd64.json',
        'linux-desktop': f'decklab-desktop_{version}_amd64.deb',
        'linux-titanx': f'decklab-titanx_{version}_amd64.deb',
        'windows-station': f'decklab-{version}-station-windows-x64-setup.exe',
        'windows-desktop': f'decklab-{version}-desktop-windows-amd64.zip',
        'windows-titanx': f'decklab-{version}-titanx-windows-amd64.zip',
        'windows-web-assets': f'decklab-{version}-web-windows-amd64.zip',
        'windows-web-assets-metadata': f'decklab-{version}-web-windows-amd64.json',
        'linux-modbus-driver': f'decklab-modbus-driver-{version}-linux-amd64.tar.gz',
        'windows-modbus-driver': f'decklab-modbus-driver-{version}-windows-amd64.zip',
        'linux-esphome-board-driver': f'decklab-esphome-board-driver-{version}-linux-amd64.tar.gz',
        'windows-esphome-board-driver': f'decklab-esphome-board-driver-{version}-windows-amd64.zip',
    }[kind]


def installation_root():
    return UPDATE_CONFIG_ROOT.parent if UPDATE_CONFIG_ROOT.name == '_internal' else UPDATE_CONFIG_ROOT


def station_profile():
    try:
        data = json.loads((installation_root() / 'installation.json').read_text(encoding='utf-8-sig'))
    except FileNotFoundError:
        return False
    except (ValueError, OSError) as error:
        raise UpdateError('安装配置损坏，请使用原渠道安装包修复') from error
    if not isinstance(data, dict) or data.get('profile') not in ('core', 'complete', 'station'):
        raise UpdateError('无法识别已安装的工位类型')
    return data['profile'] == 'station'


def desktop_installed(target):
    if target == 'windows':
        return (installation_root() / 'desktop-component/component-manifest.json').is_file()
    return (installation_root() / 'mcp-runtime/decklab-mcp-worker').is_file()


def titanx_installed(target='linux'):
    if target == 'windows':
        from .titanx_component import DIRECTORY, EDGE
        return any((installation_root() / folder / EDGE).is_file() for folder in ('titanx', DIRECTORY))
    return (installation_root() / '../../libexec/decklab/titanx/edge').is_file()


def release_package(data, version, base, target, component=None):
    name = component_name(component, version) if component else package_name(target, version)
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


def upgrade_package(data, version, base, target):
    if target not in ('linux', 'windows') or not station_profile():
        return release_package(data, version, base, target)
    if target == 'windows' and (desktop_installed(target) or titanx_installed(target)):
        # A complete installer preserves Windows add-ons across native setup.
        return release_package(data, version, base, target)
    package = release_package(data, version, base, target, target + '-station')
    if package is None:
        return release_package(data, version, base, target)
    if package and target == 'linux' and desktop_installed(target):
        desktop = release_package(data, version, base, target, 'linux-desktop')
        if not desktop:
            return None
        package['desktop'] = desktop
    if package and target == 'linux' and titanx_installed():
        titanx = release_package(data, version, base, target, 'linux-titanx') if base else None
        if not titanx:
            return None
        package['titanx'] = titanx
    return package


def component_release(version, base):
    try:
        with (open_nexus(f'{base}/v{version}/release.json', base) if base else
              open_github(LATEST.rsplit('/', 1)[0] + '/tags/v' + version)) as response:
            data = json.loads(response.read(1024 * 1024))
    except (OSError, ValueError) as error:
        raise UpdateError('无法读取此版本的组件清单，可使用同版本的离线安装包') from error
    if not isinstance(data, dict):
        raise UpdateError('无法识别组件发布清单')
    if base:
        if data.get('schema') != 1 or data.get('edition') != 'internal' or data.get('version') != version:
            raise UpdateError('组件清单的版本或渠道与当前工位不一致')
    elif data.get('tag_name') != 'v' + version or data.get('draft') is not False or data.get('prerelease') is not False:
        raise UpdateError('组件清单与当前开源版本不一致')
    return data


def desktop_package(version, target):
    """Resolve only the installed station's version on its own release channel."""
    version_key(version)
    if target not in ('linux', 'windows') or version != __version__ or not station_profile():
        raise UpdateError('请在已安装的精简工位上选择当前版本的桌面组件')
    base = packaged_update_base()
    data = component_release(version, base)
    package = release_package(data, version, base, target, target + '-desktop')
    # Setup is the elevation path for read-only installations and the offline
    # fallback for releases shipping only the complete Windows installer.
    if target == 'windows' and (not package or not os.access(installation_root(), os.W_OK)):
        package = release_package(data, version, base, target)
    if not package:
        raise UpdateError('此渠道未发布可校验的配套安装包，请使用同渠道同版本的离线安装包')
    return package


def titanx_package(version, target='linux'):
    version_key(version)
    base = packaged_update_base()
    if not base or version != __version__ or not station_profile() or target not in ('linux', 'windows'):
        raise UpdateError('TitanX 组件须与当前内部工位的版本一致')
    package = release_package(component_release(version, base), version, base, target, target + '-titanx')
    if not package:
        raise UpdateError('内部渠道尚未发布可校验的同版 TitanX 组件')
    return package


def release_notes(value):
    return value.strip()[:MAX_RELEASE_NOTES] if isinstance(value, str) else ''


def _web_release_files(data, version, base, target):
    if target not in ('linux', 'windows'):
        return {}
    package = release_package(data, version, base, target, target + '-web-assets')
    metadata = release_package(data, version, base, target, target + '-web-assets-metadata')
    return {'web_package': package, 'web_metadata': metadata} if package and metadata else {}


def check_nexus(current, target, base):
    try:
        with open_nexus(base + '/latest.json', base) as response:
            data = json.loads(response.read(1024 * 1024))
    except (OSError, ValueError) as error:
        raise UpdateError('无法读取 Nexus 内部版本，请检查控制机网络后重试') from error
    if (not isinstance(data, dict) or data.get('schema') != 1 or data.get('edition', 'internal') != 'internal'
            or not isinstance(data.get('packages'), dict)):
        raise UpdateError('无法识别 Nexus 发布清单')
    latest = data.get('version')
    newer = version_key(latest) > version_key(current)
    release = base + '/v' + latest + '/'
    result = {'current': current, 'latest': latest, 'available': newer, 'platform': target,
              'channel': 'nexus', 'release_url': release + 'release.json',
              'notes': release_notes(data.get('notes')), 'package': None}
    result['package'] = upgrade_package(data, latest, base, target)
    result.update(_web_release_files(data, latest, base, target))
    return result


def check_update(current=__version__, target=None):
    target = platform_name() if target is None else target
    nexus_base = packaged_update_base()
    if nexus_base:
        return check_nexus(current, target, nexus_base)
    try:
        with open_github(LATEST) as response:
            release = json.loads(response.read(1024 * 1024))
    except (OSError, URLError, ValueError) as error:
        raise UpdateError('无法读取 GitHub 正式版本，请检查控制机网络后重试') from error
    if not isinstance(release, dict) or release.get('draft') is not False or release.get('prerelease') is not False:
        raise UpdateError('GitHub 未返回正式版本')
    tag = release.get('tag_name')
    if not isinstance(tag, str) or not tag.startswith('v'):
        raise UpdateError('无法识别 GitHub 发布标签')
    latest = tag[1:]
    available = version_key(latest) > version_key(current)
    result = {'current': current, 'latest': latest, 'available': available, 'platform': target,
              'channel': 'github', 'release_url': PROJECT + '/releases/tag/' + tag,
              'notes': release_notes(release.get('body')), 'package': None}
    result['package'] = upgrade_package(release, latest, None, target)
    result.update(_web_release_files(release, latest, None, target))
    return result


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


def download_package(package, destination):
    deadline = time.monotonic() + 900
    base = packaged_update_base()
    url = package['url']
    if base and not url.startswith(base + '/'):
        raise UpdateError('安装包不在配置的 Nexus 更新目录下')
    if not base and not url.startswith(PROJECT + '/releases/download/'):
        raise UpdateError('安装包不在 GitHub 正式发布目录下')
    stream = open_nexus(url, base) if base else open_github(url)
    with stream as response, destination.open('xb') as output:
        verify_package_stream(response, package, output=output, deadline=deadline)


def install_linux(package, version, *, install_context=nullcontext(), desktop_only=False, titanx_only=False):
    station = station_profile()
    base_name = 'decklab-station' if station else 'decklab'
    installed = subprocess.check_output(
        ['/usr/bin/dpkg-query', '-W', '-f=${Version}', base_name], text=True).strip()
    migrate = station and not (desktop_only or titanx_only) and package['name'] == package_name('linux', version)
    if desktop_only or titanx_only:
        if not station or installed != version or version != __version__:
            raise UpdateError('组件须与已安装工位的版本一致')
        packages = [('decklab-titanx' if titanx_only else 'decklab-desktop', package)]
    else:
        subprocess.run(['/usr/bin/dpkg', '--compare-versions', version, 'gt', installed], check=True)
        packages = [('decklab' if migrate else base_name, package)]
        if station and not migrate and desktop_installed('linux'):
            if not package.get('desktop'):
                raise UpdateError('缺少已安装桌面组件的配套更新')
            packages.append(('decklab-desktop', package['desktop']))
        if station and not migrate and titanx_installed():
            if not package.get('titanx'):
                raise UpdateError('缺少已安装 TitanX 组件的配套更新')
            # The matching addon must own the files before the station preinst
            # runs, including for older stations that included Edge in the deb.
            packages.insert(0, ('decklab-titanx', package['titanx']))
    edition = 'internal' if packaged_update_base() else 'community'
    if any(name == 'decklab-titanx' for name, _ in packages) and edition != 'internal':
        raise UpdateError('仅内部发行版可安装 TitanX 组件')
    with tempfile.TemporaryDirectory(prefix='decklab-update-', dir='/var/tmp') as directory:
        files = []
        for name, item in packages:
            if item['name'] != f'{name}_{version}_amd64.deb':
                raise UpdateError('安装包与已选组件不符')
            destination = Path(directory) / item['name']
            download_package(item, destination)
            for field, expected in (('Package', name), ('Version', version), ('Architecture', 'amd64'),
                                    ('DeckLab-Edition', edition)):
                actual = subprocess.check_output(['/usr/bin/dpkg-deb', '-f', str(destination), field], text=True).strip()
                if actual != expected:
                    raise UpdateError('Debian 包名、版本、架构或发行渠道与所选更新不符')
            files.append(str(destination))
        with install_context:
            if migrate:
                obsolete = {'decklab-station', 'decklab-desktop', 'decklab-titanx'}
                apt = ['/usr/bin/apt-get', '-y', '--no-purge', '--no-install-recommends',
                       '-o', 'Dpkg::Options::=--force-confold']
                env = {**os.environ, 'DEBIAN_FRONTEND': 'noninteractive', 'LC_ALL': 'C'}
                plan = subprocess.check_output([*apt, '-s', 'install', files[0]], text=True, env=env)
                removals = {row.split()[1].split(':')[0] for row in plan.splitlines() if row.startswith('Remv ')}
                if ('decklab-station' not in removals or removals - obsolete
                        or any(row.startswith('Purg ') for row in plan.splitlines())):
                    raise UpdateError('APT 迁移计划与预期不同，请检查待移除的软件包')
                subprocess.run([*apt, 'install', files[0]], check=True, env=env)
            elif len(files) == 1:
                subprocess.run(
                    ['/usr/bin/apt-get', '-y', '--no-remove', '--no-install-recommends',
                     '-o', 'Dpkg::Options::=--force-confold', 'install', files[0]],
                    check=True, env={**os.environ, 'DEBIAN_FRONTEND': 'noninteractive'})
            else:
                # A TitanX addon can need to take ownership of files before the station preinst.
                subprocess.run(['/usr/bin/dpkg', '-i', *files], check=True)


def install_windows_desktop(package, version):
    from .desktop_component import install_windows_archive
    edition = 'internal' if packaged_update_base() else 'community'
    if package['name'] != component_name('windows-desktop', version):
        raise UpdateError('安装包与已选组件不符')
    with tempfile.TemporaryDirectory(prefix='decklab-desktop-') as directory:
        archive = Path(directory) / package['name']
        download_package(package, archive)
        try:
            install_windows_archive(archive, installation_root(), version=version, edition=edition, sha256=package['sha256'])
        except (BadZipFile, KeyError, OSError, ValueError) as error:
            if isinstance(error, UpdateError):
                raise
            raise UpdateError('桌面组件安装失败，请核对安装目录权限或使用同渠道完整安装器') from error


def install_windows_titanx(package, version):
    from .titanx_component import install_archive

    if package['name'] != component_name('windows-titanx', version):
        raise UpdateError('安装包与已选组件不符')
    with tempfile.TemporaryDirectory(prefix='decklab-titanx-') as directory:
        archive = Path(directory) / package['name']
        download_package(package, archive)
        try:
            install_archive(archive, installation_root(), version=version, sha256=package['sha256'])
        except (BadZipFile, KeyError, OSError, ValueError) as error:
            if isinstance(error, (UpdateError, ValueError)):
                raise UpdateError(str(error)) from error
            raise UpdateError('TitanX 组件安装失败，请核对安装目录权限或使用同渠道完整安装器') from error

def interactive_windows_desktop():
    if sys.platform != 'win32':
        return False
    import ctypes
    from ctypes import wintypes

    class WindowStationFlags(ctypes.Structure):
        _fields_ = [('inherit', wintypes.BOOL), ('reserved', wintypes.BOOL), ('flags', wintypes.DWORD)]

    station = ctypes.windll.user32.GetProcessWindowStation
    station.restype = wintypes.HANDLE
    read = ctypes.windll.user32.GetUserObjectInformationW
    read.argtypes = (wintypes.HANDLE, ctypes.c_int, wintypes.LPVOID, wintypes.DWORD, wintypes.LPDWORD)
    flags = WindowStationFlags()
    length = wintypes.DWORD()
    handle = station()
    # UOI_FLAGS=1, WSF_VISIBLE=1. Service sessions cannot present Setup.
    return bool(handle and read(handle, 1, ctypes.byref(flags), ctypes.sizeof(flags), ctypes.byref(length))
                and flags.flags & 1)


def package_for_version(result, version):
    version_key(version)
    if not result['available'] or version != result['latest'] or not result['package']:
        raise UpdateError('该版本无法安装，请重新检查更新')
    return result['package']


def install_windows(package, *, install_dir=None, language='en', launch_context=nullcontext, station_base=None):
    # The downloaded installer must survive replacement of the running host.
    directory = Path(tempfile.mkdtemp(prefix='decklab-update-'))
    destination = directory / package['name']
    try:
        download_package(package, destination)
        with launch_context():
            if install_dir is None:
                os.startfile(str(destination), 'runas')
                return
            setup_language = 'chinesesimplified' if language == 'zh-CN' else 'english'
            environment = dict(os.environ, PYINSTALLER_RESET_ENVIRONMENT='1')
            if station_base is not None:
                environment['DECKLAB_BASE'] = str(station_base)
            return subprocess.Popen([
                str(destination), '/SILENT', '/SP-', '/NORESTART',
                '/MERGETASKS=!usbdriver', '/DECKLABUPDATE=1',
                '/DIR=' + str(install_dir), '/LANG=' + setup_language,
            ], cwd=directory, env=environment)
    except BaseException:
        destination.unlink(missing_ok=True)
        directory.rmdir()
        raise


def _print_update_message(message, *, file=None, fallback=None):
    # Frozen Windows commands inherit the legacy locale when redirected.
    try:
        print(message, file=file)
    except UnicodeEncodeError:
        if fallback is None:
            fallback = message.encode('ascii', errors='backslashreplace').decode('ascii')
        print(fallback, file=file)


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('version', nargs='?', help='install this exact version, or omit to check')
    parser.add_argument('--desktop-archive', type=Path, help='install an offline Windows desktop component archive')
    parser.add_argument('--titanx-archive', type=Path, help='install an offline Windows TitanX component archive')
    parser.add_argument('--hermes-image', type=Path, help='load the verified offline Hermes Docker image')
    parser.add_argument('--install-titanx', action='store_true', help='install the current internal station TitanX component')
    parser.add_argument('--sha256', help='SHA-256 from the official release entry for the offline archive')
    args = parser.parse_args(argv)
    if args.hermes_image:
        if (args.version is not None or args.desktop_archive or args.titanx_archive or args.install_titanx
                or not args.sha256 or not re.fullmatch(r'[a-fA-F0-9]{64}', args.sha256)):
            parser.error('--hermes-image requires one offline archive and its published --sha256')
        from tarfile import TarError
        from .hermes_component import load
        try:
            image_id = load(args.hermes_image, args.sha256.lower())
            print('Hermes 镜像已就绪 ' + image_id)
            return 0
        except (OSError, ValueError, TarError, subprocess.SubprocessError) as error:
            print(f'DeckLab: {error}', file=sys.stderr)
            return 1
    if args.install_titanx:
        target = platform_name()
        if (args.version is not None or args.desktop_archive or args.titanx_archive or args.sha256
                or target not in ('linux', 'windows')):
            parser.error('--install-titanx requires a Linux or Windows station and no other arguments')
        try:
            if target == 'linux' and os.geteuid() != 0:
                raise UpdateError('请在控制机上运行 sudo decklab-update --install-titanx')
            if titanx_installed(target):
                print('TitanX 组件已安装')
                return 0
            package = titanx_package(__version__, target)
            if target == 'linux':
                install_linux(package, __version__, titanx_only=True)
            else:
                install_windows_titanx(package, __version__)
            print('TitanX 组件已安装，可在工位网页配置接入')
            return 0
        except (OSError, UpdateError, subprocess.CalledProcessError) as error:
            print(f'DeckLab: {error}', file=sys.stderr)
            return 1
    if args.desktop_archive or args.titanx_archive or args.sha256:
        archive = args.desktop_archive or args.titanx_archive
        if (args.version is not None or not archive or not args.sha256 or (args.desktop_archive and args.titanx_archive)
                or not re.fullmatch(r'[a-fA-F0-9]{64}', args.sha256) or platform_name() != 'windows'):
            parser.error('offline components require a Windows station, one archive and the published --sha256')
        try:
            if args.titanx_archive:
                from .titanx_component import install_archive
                install_archive(archive, installation_root(), version=__version__, sha256=args.sha256.lower())
                message, fallback = 'TitanX 组件已安装', 'TitanX component installed'
            else:
                from .desktop_component import install_windows_archive
                edition = 'internal' if packaged_update_base() else 'community'
                install_windows_archive(archive, installation_root(), version=__version__,
                                        edition=edition, sha256=args.sha256.lower())
                message, fallback = '桌面组件已安装', 'Desktop component installed'
        except (OSError, KeyError, ValueError, BadZipFile) as error:
            _print_update_message(f'DeckLab: {error}', file=sys.stderr)
            return 1
        _print_update_message(message, fallback=fallback)
        return 0
    try:
        result = check_update()
        if args.version is None:
            print(json.dumps(result, ensure_ascii=False, indent=2))
            return 0
        package = package_for_version(result, args.version)
        if result['platform'] == 'linux':
            if os.geteuid() != 0:
                raise UpdateError('请在控制机上使用 sudo decklab-update 安装')
            install_linux(package, args.version)
        elif result['platform'] == 'windows':
            install_windows(package)
            print('已打开安装器，请在本机确认 Windows 安装提示。')
        return 0
    except (OSError, UpdateError, subprocess.CalledProcessError) as error:
        print(f'DeckLab: {error}', file=sys.stderr)
        return 1
