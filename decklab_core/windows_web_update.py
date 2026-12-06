"""Install a verified Web component for the current Windows split station."""
import argparse
from contextlib import contextmanager, nullcontext
import hashlib
import importlib.abc
import importlib.machinery
import importlib.util
import json
import os
from pathlib import Path
import stat
import subprocess
import sys
import time
from zipfile import BadZipFile

from .collector_lock import CollectorLock
from .updates import UpdateError, check_update, installation_root, version_key
from .web_assets import WEB_MODULES, WebAssets, _trusted, _valid_digest, compatibility
from .web_assets_update import _activate_online, compatible_release


STATUS_FILE = 'windows-web-update.json'


def browser_status(base):
    from .windows_station import _read_record

    try:
        record = _read_record(Path(base) / STATUS_FILE, maximum=4096)
        version_key(record.get('version'))
        state = record['state']
        component = record.get('component', 'web')
        if component not in ('web', 'web-rollback') or component == 'web-rollback' and state == 'downloading':
            return {}
        if state in ('downloading', 'installing') and time.time() - record['updated'] > 25 * 60:
            state = 'failed'
            message = ('网页回滚进程已中断，请刷新页面检查当前版本' if component == 'web-rollback'
                       else '网页更新进程已中断，请检查更新后重试')
            record.update(exit_code=1, error=message)
        if state in ('downloading', 'installing', 'installed', 'failed'):
            return dict({key: record[key] for key in ('version', 'error', 'exit_code', 'updated') if key in record},
                        state=state, component=component)
    except (KeyError, OSError, TypeError, ValueError):
        pass
    return {}


def launch_browser_update(version):
    version_key(version)
    return _launch_update('--version', version)


def _rollback_target(version, token):
    version_key(version)
    if not _valid_digest(token):
        raise UpdateError('无效的网页回滚请求')
    return {'version': version, 'token': token}


def launch_browser_rollback(version, token):
    _rollback_target(version, token)
    return _launch_update('--rollback', '--rollback-version', version, '--rollback-token', token)


def _launch_update(*arguments):
    return subprocess.Popen([sys.executable, 'update-web', *arguments],
                            stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL,
                            env=dict(os.environ, PYINSTALLER_RESET_ENVIRONMENT='1'),
                            creationflags=subprocess.CREATE_NO_WINDOW | subprocess.CREATE_NEW_PROCESS_GROUP)


@contextmanager
def _browser_progress(base, version, *, component='web'):
    from .windows_station import _write_record

    def update(state, **fields):
        _write_record(base / STATUS_FILE, dict(version=version, state=state, updated=time.time(),
                                              component=component, **fields))

    rollback = component == 'web-rollback'
    update('installing' if rollback else 'downloading')
    try:
        yield update
    except (BadZipFile, OSError, RuntimeError, ValueError) as error:
        message = str(error) if isinstance(error, UpdateError) else (
            '网页组件回滚失败，请在本机查看诊断' if rollback else '未能下载或安装网页组件，请在本机查看诊断')
        update('failed', exit_code=1, error=message)
        raise
    else:
        update('installed')


class _WebSource(importlib.machinery.SourceFileLoader):
    def get_code(self, fullname):
        return self.source_to_code(self.get_data(self.path), self.path)


class _WebModules(importlib.abc.MetaPathFinder):
    def __init__(self, root):
        self.root = root
        self.modules = {name.removesuffix('.py').replace('/', '.'): name for name in WEB_MODULES}

    def find_spec(self, fullname, path=None, target=None):
        source = self.modules.get(fullname)
        if source is not None:
            filename = str(self.root / source)
            return importlib.util.spec_from_file_location(fullname, filename, loader=_WebSource(fullname, filename))


def use_web_modules(asset):
    if asset is not None and asset.runtime_sha256:
        # Put the reviewed source before the frozen loader, only in the Web
        # process. Do not consult or create bytecode in an update slot.
        if any(name in sys.modules for name in _WebModules(asset.root).modules):
            raise UpdateError('Web 组件加载前已导入网页代码')
        sys.meta_path.insert(0, _WebModules(asset.root))


def windows_has_admin_token():
    from ctypes import windll

    return bool(windll.shell32.IsUserAnAdmin())


def legacy_web_update_status():
    return 'administrator-token' if windows_has_admin_token() else 'single-process'


def windows_assets(installation=None, *, cache=None):
    installation = Path(installation or installation_root()).resolve()
    if cache is None:
        if os.name != 'nt' or not getattr(sys, 'frozen', False):
            raise UpdateError('独立 Web 更新需要已安装的 Windows 工位')
        if windows_has_admin_token():
            raise UpdateError('请以启动工位的普通 Windows 用户更新网页')
        local = os.environ.get('LOCALAPPDATA')
        if not local or not Path(local).is_absolute():
            raise UpdateError('无法定位当前 Windows 用户的本地应用数据目录')
        local = Path(local)
        _trusted(local, 0, stat.S_IFDIR, 'windows')
        cache = local / 'DeckLab'
        if os.path.lexists(cache):
            _trusted(cache, 0, stat.S_IFDIR, 'windows')
    fingerprint = hashlib.sha256(os.path.normcase(str(installation)).encode('utf-8')).hexdigest()
    return WebAssets(installation, Path(cache) / ('web-' + fingerprint), getattr(os, 'getuid', lambda: 0)(),
                     platform='windows')


def required_assets():
    from .control_server import ControlHandler
    return {'index.html'} | {route[1:] for route in ControlHandler.allowed_static}


def change(args, assets, base, *, expected_rollback=None):
    from .windows_station import RECEIPT, _read_record, _reload

    if args.status:
        return assets.selection()
    progress = (_browser_progress(base, expected_rollback['version'], component='web-rollback')
                if expected_rollback else nullcontext())
    with CollectorLock(base / '.station-reload'), progress:
        assets.root.parent.mkdir(mode=0o700, exist_ok=True)
        assets._trusted(assets.root.parent, stat.S_IFDIR)
        required = required_assets()
        identity = compatibility(assets.installation, 'windows')
        station = _read_record(base / RECEIPT)
        if (station.get('state') not in ('running', 'web-exited') or station.get('web_compatibility') != identity
                or not station.get('agent_pid')):
            raise UpdateError('当前进程未启用独立 Web 更新，请使用普通用户启动已安装的分离工位')

        def activate(target):
            if compatibility(assets.installation, 'windows') != identity:
                raise UpdateError('操作期间工位安装已变化')
            try:
                observed = _reload(base)
            except RuntimeError as error:
                raise UpdateError(str(error)) from error
            expected = {'version': target.version, 'sha256': target.digest} if target else None
            if (observed.get('backend_pid') != station.get('backend_pid')
                    or observed.get('agent_pid') != station.get('agent_pid')
                    or observed.get('web_component') != expected or not observed.get('web_pid')):
                raise UpdateError('网页未加载预期版本，或采集器、Agent 进程已变化')

        if args.rollback:
            selected = assets.rollback(activate, required, expected=expected_rollback)
        elif args.archive:
            staged = assets.stage(args.archive, args.sha256, required)
            selected = assets.change(staged.digest, activate, required)
        else:
            with _browser_progress(base, args.version) as report:
                release = check_update(target='windows')
                if args.version != release['latest']:
                    raise UpdateError('Web 组件版本已变化，请重新检查更新')
                active = station.get('web_component') or {}
                binding = compatible_release(release, assets.installation, active_version=active.get('version'),
                                             runtime_supported=True, platform='windows')
                if binding is None:
                    raise UpdateError('没有与当前工位匹配的新版 Web 组件')
                assets.initialize()
                selected = _activate_online(assets, activate, required, release['web_package'], args.version,
                                            before_activate=lambda: report('installing'), binding=binding)
    return {'active': selected.digest, 'web_version': selected.version} if selected else {'active': None}


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    mode = parser.add_mutually_exclusive_group(required=True)
    mode.add_argument('--version', help='install the latest compatible Web release from this station channel')
    mode.add_argument('--archive', type=Path, help='install an offline Web component')
    mode.add_argument('--rollback', action='store_true', help='restore the previous Web component')
    mode.add_argument('--status', action='store_true', help='show the current selection')
    parser.add_argument('--sha256', help='published SHA-256 of --archive')
    parser.add_argument('--rollback-version', help=argparse.SUPPRESS)
    parser.add_argument('--rollback-token', help=argparse.SUPPRESS)
    args = parser.parse_args(argv)
    if bool(args.archive) != (args.sha256 is not None):
        parser.error('--archive and --sha256 must be supplied together')
    expected = None
    if args.rollback_version is not None or args.rollback_token is not None:
        if not args.rollback or args.rollback_version is None or args.rollback_token is None:
            parser.error('--rollback-version and --rollback-token require each other and --rollback')
        try:
            expected = _rollback_target(args.rollback_version, args.rollback_token)
        except UpdateError as error:
            parser.error(str(error))
    from .windows_station import _settings

    try:
        assets = windows_assets()
        base = Path(_settings(os.environ['DECKLAB_BASE']).effective()['environment']['BASE'])
        print(json.dumps(change(args, assets, base, expected_rollback=expected)))
    except (BadZipFile, OSError, RuntimeError, ValueError) as error:
        parser.exit(1, 'decklab update-web: ' + str(error) + '\n')
    return 0
