"""Supervise Windows Web and hardware hosts with an authenticated loopback link."""
import argparse
from contextlib import ExitStack, contextmanager
import hashlib
import http.client
import ipaddress
import json
import os
from pathlib import Path
import secrets
import signal
import socket
import subprocess
import sys
import tempfile
import threading
import time

from .collector_lock import CollectorLock
from .backend_link import BackendLink
from .network import url_host
from .web_settings import SettingsError, WebSettings, _atomic


RECEIPT = 'station-processes.json'
RELOAD = 'station-web-reload.json'
SHUTDOWN = 'station-shutdown.json'
RESTART = 75
LEGACY = '.windows-legacy-launch'


def _remembered_split(base):
    try:
        return _read_record(base / RECEIPT).get('preferred_launch') == 'split'
    except (OSError, ValueError):
        return False


def default_start(installation, base):
    try:
        metadata = _read_record(Path(installation) / 'installation.json', maximum=1024 * 1024)
    except (OSError, ValueError):
        return False
    base = Path(base)
    if (base / LEGACY).exists():
        return False
    if metadata.get('profile') == 'complete':
        return metadata.get('process_model') == 'split' or _remembered_split(base)
    return (metadata.get('profile') == 'station' and metadata.get('process_model') == 'split'
            and not metadata.get('titanx_worker')
            and ((base / RECEIPT).is_file() or not (base / 'registry.sqlite3').exists()))


def select_legacy(base):
    _atomic(Path(base) / LEGACY, b'1\n')


def _titanx_origin(bind, port):
    try:
        address = ipaddress.ip_address(bind)
    except ValueError:
        return None
    if address.is_unspecified:
        address = ipaddress.ip_address('::1' if address.version == 6 else '127.0.0.1')
    if address.is_loopback:
        return 'http://%s:%d' % (url_host(str(address)), port)
    return None


def grant_update_lease(handler):
    from .settings_restart import idle_collector

    if handler.client_address[0] != '127.0.0.1':
        return handler._json(403, {'error': 'local system updater required'})
    server = handler.server
    tasks = server.manager.tasks
    try:
        with idle_collector(server, task_message='后台任务仍在运行，请结束后再升级'):
            server.update_installing = True
            tasks._closing = True
    except SettingsError as error:
        return handler._json(error.status, {'error': str(error)})
    try:
        handler._json(200, {'ok': True})
        handler.connection.settimeout(25 * 60)
        handler.connection.recv(1)
    except OSError:
        pass
    finally:
        with server.configuration_gate, tasks._lock:
            server.update_installing = False
            if not server.manager.stopping.is_set():
                tasks._closing = False


@contextmanager
def _update_lease(link):
    with socket.create_connection((link.host, link.port), timeout=5) as stream:
        with link.context.wrap_socket(stream, server_hostname=link.host) as connection:
            headers = 'GET /api/local-update-lease HTTP/1.0\r\nAuthorization: Bearer %s\r\n\r\n' % link.token
            connection.sendall(headers.encode('ascii'))
            with http.client.HTTPResponse(connection) as reply:
                reply.begin()
                body = reply.read(4096)
                if reply.status != 200:
                    try:
                        message = json.loads(body).get('error')
                    except (ValueError, AttributeError):
                        message = None
                    raise SettingsError(message or '采集器拒绝升级，请检查在途任务', reply.status)
            yield


class _AgentLink(BackendLink):
    def connection(self, timeout=30):
        # Keep the board-scoped Authorization header independent of the
        # supervisor token that authenticates this private loopback hop.
        return http.client.HTTPSConnection(self.host, self.port, context=self.context, timeout=timeout)


class _LocalStationWeb:
    def __init__(self, link, agent_link=None, *, web_updates=False):
        self.link = link
        self.agent_link = agent_link
        self.web_updates = agent_link is not None and web_updates

    def web_update_status(self):
        from .windows_web_update import windows_has_admin_token

        if windows_has_admin_token():
            return 'administrator-token'
        agent = self.agent_link
        if self.web_updates:
            try:
                health = _request(agent.connection(1), '/healthz', headers={'X-DeckLab-Runner-Token': agent.token})
                pid = health.get('pid') if isinstance(health, dict) else None
                if type(pid) is int and pid > 0:
                    return 'ready'
            except (OSError, ValueError, http.client.HTTPException):
                pass
        return 'split-unavailable'

    def configure_updates(self, server):
        from . import updates
        from .config import BASE, SETTINGS, read_ui_language
        from .windows_web_update import browser_status, launch_browser_rollback, launch_browser_update, windows_assets

        if not getattr(sys, 'frozen', False):
            return
        server.windows_web_update_status = self.web_update_status
        interactive = updates.interactive_windows_desktop()
        if not interactive and not self.web_updates:
            return
        install_root = Path(sys.executable).resolve().parent
        update_lock = threading.Lock()

        def open_installer(version, *, desktop=False, titanx=False, web=False, launch_rollback=None):
            if not interactive and not web:
                raise updates.UpdateError('请在控制机的 Windows 桌面运行完整安装器')
            if web and not self.web_updates:
                raise updates.UpdateError('当前工位未启用独立 Web 更新')
            if self.web_updates and browser_status(BASE).get('state') in ('downloading', 'installing'):
                raise SettingsError('已有更新正在下载或安装', 409)
            if not update_lock.acquire(blocking=False):
                raise SettingsError('已有更新正在下载或安装', 409)
            try:
                server.update_install_failure = None
                if titanx:
                    updates.install_windows_titanx(updates.titanx_package(version, 'windows'), version)
                    update_lock.release()
                    return 'installed'
                if web:
                    setup = launch_rollback() if launch_rollback else launch_browser_update(version)
                else:
                    package = (updates.desktop_package(version, 'windows') if desktop else
                               updates.package_for_version(updates.check_update(target='windows'), version))
                    if desktop and package['name'].endswith('.zip'):
                        updates.install_windows_desktop(package, version)
                        update_lock.release()
                        return 'installed'

                    @contextmanager
                    def check_collector():
                        # The installer asks the supervisor to stop. Keeping this
                        # lease open in Web would prevent the supervisor acquiring it.
                        with _update_lease(self.link):
                            pass
                        yield

                    setup = updates.install_windows(package, install_dir=install_root, language=read_ui_language(BASE),
                                                    launch_context=check_collector, station_base=SETTINGS.path.parent)
            except BaseException:
                update_lock.release()
                raise

            def wait_for_setup():
                try:
                    code = setup.wait()
                    if code:
                        failure = {'version': version, 'exit_code': code, 'updated': time.time()}
                        if web:
                            failure['component'] = 'web-rollback' if launch_rollback else 'web'
                        if desktop:
                            failure['component'] = 'desktop'
                        server.update_install_failure = failure
                finally:
                    update_lock.release()

            threading.Thread(target=wait_for_setup, daemon=True).start()
            if web:
                return 'install-started'

        server.open_update_installer = open_installer
        server.web_update_only = not interactive
        if self.web_updates:
            def open_web_rollback(version, token):
                if self.web_update_status() != 'ready':
                    raise updates.UpdateError('当前工位未启用独立 Web 回滚')
                return open_installer(version, web=True, launch_rollback=lambda: launch_browser_rollback(version, token))

            server.web_rollback_offer = lambda installation, required, active_digest: (
                windows_assets(installation).rollback_offer(required, active_digest))
            server.open_web_rollback = open_web_rollback
            server.update_install_status = lambda: browser_status(BASE)


def _write_record(path, record):
    data = json.dumps(record, ensure_ascii=False).encode('utf-8')
    for attempt in range(5):
        try:
            _atomic(path, data)
            return
        except PermissionError:
            if os.name != 'nt' or attempt == 4:
                raise
            time.sleep(.05)


def _read_record(path, *, maximum=8192, open_deadline=None):
    # A Windows receipt replacement can briefly deny opening the old file.
    for attempt in range(5):
        try:
            source = path.open('rb')
            break
        except PermissionError:
            if os.name != 'nt' or open_deadline is None or attempt == 4:
                raise
            if time.monotonic() + .05 >= open_deadline:
                raise
            time.sleep(.05)
            if time.monotonic() >= open_deadline:
                raise
    with source:
        raw = source.read(maximum + 1)
    if len(raw) > maximum:
        raise ValueError('invalid station record')
    record = json.loads(raw)
    if not isinstance(record, dict):
        raise ValueError('invalid station record')
    return record


def _asset_root(value):
    if not isinstance(value, (str, os.PathLike)) or not value:
        raise ValueError('Web asset directory is required')
    root = Path(value).expanduser().resolve(strict=True)
    if not (root / 'index.html').is_file() or not (root / 'static' / 'app.js').is_file():
        raise ValueError('select an extracted Web asset directory with index.html and static/app.js')
    return root


def _available_port():
    with socket.socket() as listener:
        listener.bind(('127.0.0.1', 0))
        return listener.getsockname()[1]


def _launcher():
    if getattr(sys, 'frozen', False):
        return [sys.executable, 'station-child']
    return [sys.executable, '-m', 'decklab_core.windows_station', 'station-child']


class _StationChild:
    def __init__(self, process, ready_file, stop_file):
        self.process = process
        self.ready_file = ready_file
        self.stop_file = stop_file

    @property
    def pid(self):
        # A venv interpreter on Windows can be a redirector. Report the PID
        # written by the process that actually owns the bound service.
        pid = _read_record(self.ready_file)['pid']
        if type(pid) is not int or pid <= 0:
            raise ValueError('invalid station service process identifier')
        return pid

    @property
    def returncode(self):
        return self.process.returncode

    def poll(self):
        return self.process.poll()


def _start(launcher, role, environment, overrides, runtime, *arguments, web_update=None):
    # The loopback token enters the process through its inherited pipe, not via
    # the Windows process command line or through a file beside the installation.
    flags = subprocess.CREATE_NEW_PROCESS_GROUP if os.name == 'nt' else 0
    child_root = Path(tempfile.mkdtemp(prefix=role + '-', dir=runtime))
    process = subprocess.Popen([*launcher, role, *arguments], stdin=subprocess.PIPE, env=environment,
                               creationflags=flags)
    child = _StationChild(process, child_root / 'ready.json', child_root / 'stop.json')
    try:
        with process.stdin:
            document = {'environment': overrides, 'private_state': str(child_root)}
            if web_update is not None:
                document['web_update'] = web_update
            process.stdin.write(json.dumps(document).encode('utf-8') + b'\n')
    except BaseException:
        _stop(child)
        raise
    return child


def _stop(child):
    if child is None or child.poll() is not None:
        return
    process = child.process
    try:
        _write_record(child.stop_file, {'stop': True})
        process.wait(6)
        return
    except (OSError, subprocess.TimeoutExpired):
        pass
    # Each child has its own handle. Closing Web never closes the hardware process tree.
    if os.name == 'nt':
        try:
            process.send_signal(signal.CTRL_BREAK_EVENT)
        except OSError:
            process.terminate()
    else:
        process.terminate()
    try:
        process.wait(8)
    except subprocess.TimeoutExpired:
        process.kill()
        process.wait(5)


def _request(connection, path, token='', *, headers=None):
    try:
        request_headers = dict(headers or {})
        if token:
            request_headers['Authorization'] = 'Bearer ' + token
        connection.request('GET', path, headers=request_headers)
        response = connection.getresponse()
        if response.status != 200:
            return {}
        return json.loads(response.read(65536))
    finally:
        connection.close()


def _ready(process, probe):
    deadline = time.monotonic() + 20
    while time.monotonic() < deadline:
        if process.poll() is not None:
            raise RuntimeError('station process exited during startup: %s' % process.returncode)
        try:
            if probe():
                return
        except (OSError, ValueError, http.client.HTTPException):
            pass
        time.sleep(.1)
    raise RuntimeError('station process did not become ready')


def _run_station(options, launcher, settings, runtime, base, *, components=None):
    from .web_assets import compatibility
    from .web_tls import local_certificate
    from ssl import DER_cert_to_PEM_cert

    packaged = getattr(sys, 'frozen', False)
    separate_agent = components is not None or (packaged and not options.demo)
    web_port = options.port or _available_port()
    # All roles validate the shared settings. Give the backend the same HTTP
    # bind as the Web child before either validates explicit HTTPS listeners.
    environment = dict(os.environ, DECKLAB_BASE=str(settings.path.parent),
                       DECKLAB_BIND=options.bind, DECKLAB_PORT=str(web_port))
    if options.demo:
        environment.update(DECKLAB_DEMO='1', DECKLAB_HTTPS_PORT='0', DECKLAB_MCP_ENABLED='0')
    current = _asset_root(settings.effective()['environment']['STATIC'])
    live_assets = None
    identity = compatibility(components.installation, 'windows') if components else None
    if components:
        try:
            live_assets = components.selected(None)
        except (OSError, ValueError) as error:
            print(f'DeckLab Web component unavailable: {error}', file=sys.stderr, flush=True)
    backend_port = _available_port()
    while backend_port == web_port:
        backend_port = _available_port()
    backend_url = 'https://127.0.0.1:%d' % backend_port
    backend_token = secrets.token_urlsafe(48)
    certificate, ca = local_certificate(runtime, {'127.0.0.1'})
    trust_root = runtime / 'ca.pem'
    trust_root.write_text(DER_cert_to_PEM_cert(ca), encoding='ascii')
    link = BackendLink(backend_url, backend_token, str(trust_root))
    agent_overrides = {}
    if separate_agent:
        agent_port = _available_port()
        while agent_port in (web_port, backend_port):
            agent_port = _available_port()
        agent_url = 'https://127.0.0.1:%d' % agent_port
        agent_token = secrets.token_urlsafe(48)
        agent_link = _AgentLink(agent_url, agent_token, str(trust_root))
        agent_overrides = {'agent_url': agent_url, 'agent_token': agent_token}
    token = settings.effective()['environment']['AUTH_TOKEN']
    run_id = secrets.token_hex(16)
    backend = web = agent = None
    receipt = base / RECEIPT
    record = {'run_id': run_id, 'state': 'starting', 'supervisor_pid': os.getpid(),
              'bind': options.bind, 'web_port': web_port, 'backend_port': backend_port, 'web_compatibility': identity}
    if not options.demo and _remembered_split(base):
        record['preferred_launch'] = 'split'
    if separate_agent:
        record['agent_port'] = agent_link.port

    def write_status(*, required=False, **changes):
        record.update(changes)
        try:
            _write_record(receipt, record)
        except OSError:
            if required:
                raise
            print('could not write Windows station process receipt', file=sys.stderr, flush=True)

    def component_status(asset):
        return {'version': asset.version, 'sha256': asset.digest} if asset else None

    def start_web(root, asset=None):
        saved = settings.read().get('environment', {})
        bind = saved.get('BIND', options.bind)
        port = int(saved.get('PORT', web_port))
        update = {'digest': asset.digest if asset else None, 'installation': str(components.installation),
                  'cache': str(components.root.parent)} if components else None
        child = _start(launcher, 'web', environment, {**agent_overrides, 'DECKLAB_BACKEND_URL': backend_url,
            'DECKLAB_BACKEND_TOKEN': backend_token, 'DECKLAB_BACKEND_CA': str(trust_root),
            'DECKLAB_STATIC': str(root)}, runtime, '--bind', bind, '--port', str(port), '--no-browser',
            web_update=update)
        local = {'0.0.0.0': '127.0.0.1', '::': '::1'}.get(bind, bind)
        try:
            expected = None
            if components:
                page = (asset.root if asset else root) / 'index.html'
                with page.open('rb') as incoming:
                    expected = incoming.read(2 * 1024 * 1024 + 1)
                if not expected or len(expected) > 2 * 1024 * 1024:
                    raise ValueError('invalid component index.html')
                expected = hashlib.sha256(expected).digest()

            def probe():
                pid = child.pid  # The new child must bind before we send credentials.
                active_token = settings.read().get('environment', {}).get('AUTH_TOKEN', token)
                if not active_token:
                    connection = http.client.HTTPConnection(local, port, timeout=1)
                    try:
                        connection.request('GET', '/index.html')
                        response = connection.getresponse()
                        if response.status == 303 and response.getheader('Location') == '/setup':
                            return True
                    finally:
                        connection.close()
                health = _request(http.client.HTTPConnection(local, port, timeout=1), '/healthz', active_token)
                if health.get('pid') != pid:
                    return False
                if components is None:
                    return True
                if (health.get('web_assets', False) != component_status(asset)
                        or health.get('web_runtime') != (asset.runtime_sha256 if asset else None)
                        or not health.get('web_runtime_supported')):
                    return False
                connection = http.client.HTTPConnection(local, port, timeout=1)
                try:
                    headers = {'Authorization': 'Bearer ' + active_token} if active_token else {}
                    connection.request('GET', '/index.html', headers=headers)
                    response = connection.getresponse()
                    return response.status == 200 and hashlib.sha256(response.read(2 * 1024 * 1024 + 1)).digest() == expected
                finally:
                    connection.close()

            _ready(child, probe)
            write_status(bind=bind, web_port=port)
            return child
        except BaseException:
            _stop(child)
            raise

    launch_backend = {'DECKLAB_BACKEND_URL': '', 'DECKLAB_BACKEND_BIND': '127.0.0.1',
                      'DECKLAB_BACKEND_PORT': str(backend_port), 'DECKLAB_BACKEND_TOKEN': backend_token,
                      'DECKLAB_BACKEND_CERT': str(certificate), 'DECKLAB_BACKEND_KEY': str(certificate)}
    boot_arguments = ('--demo',) if options.demo else ()

    def start_backend():
        child = _start(launcher, 'backend', environment, launch_backend, runtime, *boot_arguments)
        try:
            _ready(child, lambda: child.pid and bool(_request(link.connection(1), '/api/settings-health')))
            return child
        except BaseException:
            _stop(child)
            raise

    def start_agent():
        child = _start(launcher, 'agent', environment, {**agent_overrides, 'DECKLAB_BACKEND_URL': backend_url,
            'DECKLAB_BACKEND_TOKEN': backend_token, 'DECKLAB_BACKEND_CA': str(trust_root),
            'agent_certificate': str(certificate)}, runtime)
        try:
            _ready(child, lambda: child.pid == _request(agent_link.connection(1), '/healthz',
                          headers={'X-DeckLab-Runner-Token': agent_token}).get('pid'))
            return child
        except BaseException:
            _stop(child)
            raise

    titanx = None
    if packaged and not options.demo:
        from .titanx_windows import StationTitanX
        titanx = StationTitanX(Path(sys.executable).resolve().parent, base, link.connection)
    titanx_check = 0
    last_reload = None
    last_shutdown = None
    shutdown_lease = ExitStack()
    try:
        write_status(required=True)
        backend = start_backend()
        write_status(backend_pid=backend.pid)
        if separate_agent:
            agent = start_agent()
            write_status(agent_pid=agent.pid)
        try:
            web = start_web(current, live_assets)
        except (OSError, RuntimeError, ValueError):
            if live_assets is None:
                raise
            live_assets = None
            web = start_web(current)
        ready = {'state': 'running', 'web_pid': web.pid, 'web_root': str(current),
                 'web_component': component_status(live_assets)}
        remember = separate_agent and not options.demo
        if remember:
            # The complete package can use the normal shortcuts after a first
            # successful split start. A failed first attempt keeps the old mode.
            ready['preferred_launch'] = 'split'
        write_status(required=remember, **ready)
        if not options.demo:
            (base / LEGACY).unlink(missing_ok=True)
        if not options.no_browser:
            import webbrowser
            webbrowser.open('http://127.0.0.1:%d/' % record['web_port'])
        while True:
            if agent is not None and agent.poll() is not None:
                write_status(agent_pid=None)
                try:
                    agent = start_agent()
                    write_status(agent_pid=agent.pid)
                except (OSError, RuntimeError, ValueError):
                    agent = None
            status = backend.poll()
            if status == RESTART:
                write_status(state='backend-restarting')
                backend = start_backend()
                write_status(state='running' if web else 'web-exited', backend_pid=backend.pid)
            elif status is not None:
                raise RuntimeError('Windows hardware process exited: %s' % status)

            try:
                shutdown = _read_record(base / SHUTDOWN)
            except (OSError, ValueError):
                shutdown = {}
            shutdown_id = shutdown.get('id')
            if (shutdown.get('run_id') == run_id and isinstance(shutdown_id, str)
                    and len(shutdown_id) == 32 and shutdown_id != last_shutdown):
                last_shutdown = shutdown_id
                try:
                    shutdown_lease.enter_context(_update_lease(link))
                except (OSError, SettingsError, http.client.HTTPException) as error:
                    write_status(shutdown_id=shutdown_id, shutdown_result='denied',
                                 shutdown_error=str(error) if isinstance(error, SettingsError) else
                                 '无法取得采集器的停止许可')
                else:
                    write_status(state='stopping', shutdown_id=shutdown_id, shutdown_result='accepted',
                                 shutdown_error=None)
                    break

            try:
                request = _read_record(base / RELOAD)
            except (OSError, ValueError):
                request = {}
            reload_id = request.get('id')
            if (request.get('run_id') == run_id and isinstance(reload_id, str)
                    and len(reload_id) == 32 and reload_id != last_reload):
                last_reload = reload_id
                try:
                    if packaged or components is not None:
                        if (components is None or request.get('selection') is not True
                                or compatibility(components.installation, 'windows') != identity):
                            raise ValueError('unverified Web components cannot be loaded by this station')
                        candidate, updated = current, components.selected(None)
                    else:
                        candidate, updated = _asset_root(request.get('web_root', '')), None
                    _stop(web)
                    web = None
                    web = start_web(candidate, updated)
                except (OSError, RuntimeError, ValueError):
                    if web is None or web.poll() is not None:
                        try:
                            web = start_web(current, live_assets)
                        except (OSError, RuntimeError, ValueError):
                            web = None
                    write_status(state='running' if web else 'web-exited', web_pid=web.pid if web else None,
                                 web_root=str(current), reload_id=last_reload, reload_result='failed')
                else:
                    current, live_assets = candidate, updated
                    write_status(state='running', web_pid=web.pid, web_root=str(current),
                                 web_component=component_status(live_assets), reload_id=last_reload, reload_result='applied')
            elif web is not None and web.poll() is not None:
                should_restart = web.returncode == RESTART
                web = None
                if should_restart:
                    try:
                        web = start_web(current, live_assets)
                    except (OSError, RuntimeError, ValueError):
                        pass
                write_status(state='running' if web else 'web-exited', web_pid=web.pid if web else None)
            if titanx is not None and web is not None and time.monotonic() >= titanx_check:
                titanx_check = time.monotonic() + 2
                state = titanx.tick(_titanx_origin(record['bind'], record['web_port']))
                if state != record.get('titanx_state'):
                    write_status(titanx_state=state)
            time.sleep(.1)
    except KeyboardInterrupt:
        pass
    finally:
        try:
            if titanx is not None:
                titanx.close()
        finally:
            try:
                _stop(web)
                _stop(agent)
                _stop(backend)
                write_status(state='stopped', web_pid=None, agent_pid=None, backend_pid=None, titanx_state='inactive')
            finally:
                shutdown_lease.close()


def _settings(base):
    return WebSettings(Path(base) / 'web-settings.json', dict(os.environ, DECKLAB_BASE=str(base)))


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--bind', default=os.environ.get('DECKLAB_BIND', '0.0.0.0'))
    parser.add_argument('--port', type=int, default=int(os.environ.get('DECKLAB_PORT', '8898')))
    parser.add_argument('--no-browser', action='store_true')
    parser.add_argument('--demo', type=Path, metavar='FRESH_DATA_DIR',
                        help='use only simulated boards and a fresh data directory')
    options = parser.parse_args(argv)
    settings = _settings(options.demo.resolve() if options.demo else os.environ['DECKLAB_BASE'])
    configured = settings.effective()['environment']
    if configured['BACKEND_URL']:
        parser.error('station owns local hardware. To use a remote backend choose the web role.')
    base = Path(configured['BASE'])
    saved = settings.read().get('environment', {})
    options.bind = saved.get('BIND', options.bind)
    options.port = int(saved.get('PORT', options.port))
    if options.demo and (base.resolve() != options.demo.resolve() or (base / 'registry.sqlite3').exists()):
        parser.error('demo station requires a fresh data directory')
    _configure_stop_signal()
    components = None
    if os.name == 'nt' and getattr(sys, 'frozen', False) and not options.demo:
        from .windows_web_update import windows_assets
        try:
            components = windows_assets()
        except (OSError, ValueError) as error:
            print(f'DeckLab Web component unavailable: {error}', file=sys.stderr, flush=True)
    with tempfile.TemporaryDirectory(prefix='decklab-station-') as directory, CollectorLock(base / '.station'):
        _run_station(options, _launcher(), settings, Path(directory), base, components=components)


def reload_main(argv=None):
    parser = argparse.ArgumentParser(description='Reload only the running station Web process from staged assets')
    parser.add_argument('web_root')
    options = parser.parse_args(argv)
    if getattr(sys, 'frozen', False):
        parser.exit(1, 'DeckLab installations require a verified Web component. Use update-web.\n')
    root = _asset_root(options.web_root)
    settings = _settings(os.environ['DECKLAB_BASE'])
    base = Path(settings.effective()['environment']['BASE'])
    with CollectorLock(base / '.station-reload'):
        _reload(base, root)


def stop_main(argv=None):
    parser = argparse.ArgumentParser(description='Stop the current split station after its collector confirms it is idle')
    parser.parse_args(argv)
    base = Path(_settings(os.environ['DECKLAB_BASE']).effective()['environment']['BASE'])
    try:
        with CollectorLock(base / '.station-shutdown'):
            _request_shutdown(base)
    except (OSError, RuntimeError, ValueError) as error:
        parser.exit(1, f'DeckLab station-stop: {error}\n')


def _request_shutdown(base):
    station = _read_record(base / RECEIPT)
    state = station.get('state')
    if state == 'stopped':
        return
    if state not in ('running', 'web-exited') or not station.get('backend_pid'):
        raise RuntimeError('no ready split station')
    run_id = station['run_id']
    shutdown_id = secrets.token_hex(16)
    _write_record(base / SHUTDOWN, {'id': shutdown_id, 'run_id': run_id})
    deadline = time.monotonic() + 40
    while time.monotonic() < deadline:
        current = _read_record(base / RECEIPT)
        if current.get('run_id') != run_id:
            raise RuntimeError('station was replaced while requesting shutdown')
        if current.get('shutdown_id') == shutdown_id:
            if current.get('shutdown_result') == 'denied':
                raise RuntimeError(current.get('shutdown_error') or 'collector refused to stop')
            if current.get('state') == 'stopped':
                return
        time.sleep(.1)
    raise RuntimeError('station stop has not been confirmed; inspect the station process receipt')


def _reload(base, root=None):
    station = _read_record(base / RECEIPT)
    if station.get('state') not in ('running', 'web-exited') or not station.get('backend_pid'):
        raise RuntimeError('no running split station')
    reload_id = secrets.token_hex(16)
    request = {'selection': True} if root is None else {'web_root': str(root)}
    _write_record(base / RELOAD, {'id': reload_id, 'run_id': station['run_id'], **request})
    deadline = time.monotonic() + 45
    while time.monotonic() < deadline:
        current = _read_record(base / RECEIPT, open_deadline=deadline)
        if current.get('run_id') != station['run_id'] or current.get('state') == 'stopped':
            raise RuntimeError('station stopped during Web reload')
        if current.get('reload_id') == reload_id:
            if current.get('reload_result') != 'applied':
                raise RuntimeError('staged Web did not start; inspect the station process receipt')
            return current
        time.sleep(.1)
    raise RuntimeError('Web reload has not been confirmed; inspect the station process receipt')


def _configure_stop_signal():
    if os.name == 'nt':
        signal.signal(signal.SIGBREAK, signal.default_int_handler)


def _serve_agent(link, agent_address, certificate, ready):
    from .agent_grants import AgentGrantStore
    from .backend_link import server_context
    from .backend_server import BackendServer
    from .config import BASE
    from .control_server import AgentExecutionHandler

    AgentExecutionHandler.grant_store = grant_store = AgentGrantStore(os.path.join(BASE, 'agent-grants.sqlite3'))
    try:
        with BackendServer((agent_address.host, agent_address.port), server_context(certificate, certificate),
                           agent_address.token, AgentExecutionHandler) as server:
            server.local_station_link = link
            ready(server)
            server.serve_forever()
    finally:
        grant_store.close()


def child_main(argv=None):
    role, *arguments = list(argv if argv is not None else sys.argv[1:])
    raw = sys.stdin.buffer.readline(16385)
    if len(raw) > 16384:
        raise RuntimeError('station launch settings exceed limit')
    document = json.loads(raw)
    if (not isinstance(document, dict) or set(document) - {'web_update'} != {'private_state', 'environment'}
            or not isinstance(document['private_state'], str)):
        raise RuntimeError('invalid station launch envelope')
    overrides = document['environment']
    backend_link_keys = {'DECKLAB_BACKEND_URL', 'DECKLAB_BACKEND_TOKEN', 'DECKLAB_BACKEND_CA'}
    agent_link_keys = {'agent_url', 'agent_token'}
    change = document.get('web_update')
    if not isinstance(overrides, dict):
        raise RuntimeError('invalid station launch settings')
    allowed = {'web': backend_link_keys | {'DECKLAB_STATIC'} | (agent_link_keys if agent_link_keys & overrides.keys() else set()),
               'agent': backend_link_keys | agent_link_keys | {'agent_certificate'},
               'backend': {'DECKLAB_BACKEND_URL', 'DECKLAB_BACKEND_BIND', 'DECKLAB_BACKEND_PORT',
                           'DECKLAB_BACKEND_TOKEN', 'DECKLAB_BACKEND_CERT', 'DECKLAB_BACKEND_KEY'}}
    if role not in allowed or set(overrides) != allowed[role]:
        raise RuntimeError('invalid station launch settings')
    if change is not None and (role != 'web' or not isinstance(change, dict)
            or set(change) != {'digest', 'installation', 'cache'} or not agent_link_keys.issubset(overrides)
            or not all(isinstance(change[key], str) for key in ('installation', 'cache'))):
        raise RuntimeError('invalid Web component selection')
    if role == 'backend':
        os.environ.update(overrides)
    _configure_stop_signal()
    from . import config
    sys.argv[1:] = arguments

    def ready(server):
        state = Path(document['private_state'])
        if role == 'backend':
            server.windows_station_local = True

        def shutdown_when_requested():
            stop_file = state / 'stop.json'
            while not stop_file.is_file():
                time.sleep(.1)
            server.shutdown()

        threading.Thread(target=shutdown_when_requested, daemon=True, name='station-shutdown').start()
        _write_record(state / 'ready.json', {'pid': os.getpid()})

    if role in ('web', 'agent'):
        link = BackendLink(overrides['DECKLAB_BACKEND_URL'], overrides['DECKLAB_BACKEND_TOKEN'],
                           overrides['DECKLAB_BACKEND_CA'])
        agent_link = (_AgentLink(overrides['agent_url'], overrides['agent_token'],
                                 overrides['DECKLAB_BACKEND_CA']) if 'agent_url' in overrides else None)
        if role == 'agent':
            return _serve_agent(link, agent_link, overrides['agent_certificate'], ready)
        # Provisioned static assets and the authenticated link are chosen by
        # this station generation, independently of saved Web settings.
        os.environ['DECKLAB_STATIC'] = overrides['DECKLAB_STATIC']
        config.STATIC = overrides['DECKLAB_STATIC']
        station = _LocalStationWeb(link, agent_link, web_updates=change is not None)
        asset = None
        if change is not None:
            from .windows_web_update import use_web_modules, windows_assets
            if getattr(sys, 'frozen', False):
                # Resolve the trusted per-user path again inside the Web child.
                components = windows_assets()
                if Path(change['installation']) != components.installation or Path(change['cache']) != components.root.parent:
                    raise RuntimeError('Web component directory does not match this Windows installation')
            else:
                components = windows_assets(change['installation'], cache=change['cache'])
            asset = components._asset(change['digest'], None)
            use_web_modules(asset)
        from .control_server import main as run
        return run(restart=lambda: RESTART, ready=ready, local_station=station, boot_assets=asset,
                   web_runtime_supported=change is not None)
    else:
        configured = config.SETTINGS.effective()['environment']
        if any(configured[key.removeprefix('DECKLAB_')] != value for key, value in overrides.items()):
            raise RuntimeError('saved backend settings conflict with the station loopback connection')
        from .backend_server import main as run
    return run(restart=lambda: RESTART, ready=ready)


if __name__ == '__main__':
    role, *arguments = sys.argv[1:]
    raise SystemExit({'station': main, 'station-child': child_main,
                      'station-reload-web': reload_main}[role](arguments))
