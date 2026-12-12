#!/usr/bin/env python3
"""Windows COM-port host for the DeckLab Web and agent API."""
import os
import sys
import time

if sys.platform != 'win32':
    raise SystemExit('This launcher runs on Windows only')

from pathlib import Path

from decklab_core.station_defaults import apply_packaged_defaults

ROOT = Path(sys.executable).resolve().parent if getattr(sys, 'frozen', False) else Path(__file__).resolve().parent
os.environ.setdefault('DECKLAB_BASE', str(ROOT / 'data'))
os.environ.setdefault('DECKLAB_STATIC', str(getattr(sys, '_MEIPASS', ROOT)))

# The service supervisor also uses these defaults before config is imported.
apply_packaged_defaults()

# Demo chooses isolated storage before application configuration is imported.
if len(sys.argv) > 1 and sys.argv[1] == 'demo':
    import decklab_demo
    sys.argv.pop(1)
    raise SystemExit(decklab_demo.main())

# Offline administration must not start HTTP servers or discover COM ports.
if len(sys.argv) > 1 and sys.argv[1] == 'admin':
    from decklab_core.admin import main as admin_main
    sys.argv.pop(1)
    raise SystemExit(admin_main())

if len(sys.argv) > 1 and sys.argv[1] == 'update':
    from decklab_core.updates import main as update_main
    raise SystemExit(update_main(sys.argv[2:]))

if len(sys.argv) > 1 and sys.argv[1] == 'update-web':
    from decklab_core.windows_web_update import main as update_web
    raise SystemExit(update_web(sys.argv[2:]))

# The Windows station supervisor and its children dispatch before opening COM.
if len(sys.argv) > 1 and sys.argv[1] in ('station', 'station-child', 'station-reload-web', 'station-stop'):
    from decklab_core import windows_station
    role = sys.argv[1]
    method = {'station': windows_station.main, 'station-child': windows_station.child_main,
              'station-reload-web': windows_station.reload_main, 'station-stop': windows_station.stop_main}[role]
    raise SystemExit(method(sys.argv[2:]))

# A desktop worker shares the host interpreter without starting a COM collector.
if len(sys.argv) > 1 and sys.argv[1] == 'desktop-worker':
    if getattr(sys, 'frozen', False):
        libraries = ROOT / 'desktop-component' / '_internal'
        if not libraries.is_dir():
            raise SystemExit('The DeckLab desktop component is missing; install the matching desktop package.')
        from decklab_core.desktop_component import activate_windows_libraries
        activate_windows_libraries(libraries)
    from decklab_core.desktop_providers import worker_main
    raise SystemExit(worker_main())

# Split-node roles dispatch before importing or constructing WindowsManager.
if len(sys.argv) > 1 and sys.argv[1] in ('web', 'backend'):
    role = sys.argv.pop(1)
    if role == 'web':
        if not os.environ.get('DECKLAB_BACKEND_URL') and not any(arg in ('-h', '--help') for arg in sys.argv[1:]):
            # Saved Web settings are loaded by the common control entry point.
            from decklab_core.config import SETTINGS
            if not SETTINGS.effective()['environment'].get('BACKEND_URL'):
                raise SystemExit('Web role requires DECKLAB_BACKEND_URL')
        from decklab_core.control_server import main as role_main
    else:
        from decklab_core.backend_server import main as role_main
    raise SystemExit(role_main())

import argparse
from contextlib import contextmanager
import threading
import webbrowser

from decklab_core import web
from decklab_core.config import AUTH_TOKEN, BASE, HANDOFF, LOG_ROOT, STATIC, read_ui_language, SETTINGS, LAUNCH_ENVIRONMENT
if SETTINGS.effective()['environment'].get('BACKEND_URL'):
    # A saved remote topology must never silently open a local COM collector
    # when an operator uses the ordinary desktop shortcut.
    from decklab_core.control_server import main as remote_main
    raise SystemExit(remote_main())
if len(sys.argv) > 1 and sys.argv[1] == '--legacy-single-process':
    from decklab_core.windows_station import select_legacy
    sys.argv.pop(1)
    if not any(value in ('-h', '--help') for value in sys.argv[1:]):
        select_legacy(BASE)
elif getattr(sys, 'frozen', False) and (len(sys.argv) == 1 or sys.argv[1] != 'ctl'):
    from decklab_core import windows_station
    if windows_station.default_start(ROOT, BASE):
        raise SystemExit(windows_station.main(sys.argv[1:]))
from decklab_core.settings_restart import SettingsActivation, configure_collector, idle_collector, preflight_listener, preflight_storage, reexecute
from decklab_core.control_server import (ControlHandler, configured_agent_tokens,
                                         RevocationReconciler, collector_connection, station_mcp_host, station_public_origin)
from decklab_core.agent_grants import AgentGrantStore, attach_agent_grants
from decklab_core.collector_runtime import monitor_registry, station_lock, station_registry
from decklab_core.handoff import consume as consume_handoff, write as write_handoff
from decklab_core.web_tls import https_listener
from decklab_core.httpd import BoundedThreadingTCPServer, WebTCPServer
from decklab_core.windows_manager import WindowsManager
from decklab_core.profiles import ProfileBook
from decklab_core.web_settings import SettingsError
from decklab_core.mcp_host import local_control_url
from decklab_core.fleet_web import fleet_registration


def main():
    if len(sys.argv) > 1 and sys.argv[1] == 'ctl':
        import decklabctl
        sys.argv.pop(1)
        return decklabctl.main()
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--port', type=int, default=int(os.environ.get('DECKLAB_PORT', '8898')))
    parser.add_argument('--bind', default=os.environ.get('DECKLAB_BIND', '0.0.0.0'))
    parser.add_argument('--no-browser', action='store_true')
    args = parser.parse_args()
    saved_environment = SETTINGS.read().get('environment', {})
    args.port = int(saved_environment.get('PORT', args.port))
    args.bind = saved_environment.get('BIND', args.bind)
    SETTINGS.environment.update({'DECKLAB_PORT': str(args.port), 'DECKLAB_BIND': args.bind})
    if SETTINGS.path.exists():
        SETTINGS.validate(SETTINGS.effective())
    profiles = ProfileBook.from_env()
    # Bind the public port first, so a second copy never takes ownership of COM ports.
    with WebTCPServer((args.bind, args.port), ControlHandler) as control, \
            station_mcp_host(control) as mcp, station_lock(BASE) as lock, station_registry(lock) as registry:
        control.mcp_host = mcp
        os.makedirs(LOG_ROOT, exist_ok=True)
        store, owner = registry
        grants = AgentGrantStore(os.path.join(BASE, 'agent-grants.sqlite3'))
        try:
            with BoundedThreadingTCPServer(('127.0.0.1', 0), web.Handler) as collector:
                handoff = consume_handoff(HANDOFF)
                manager = WindowsManager(store, handoff, profiles=profiles, registry_owner=owner)
                handoff.commit(HANDOFF)
                attach_agent_grants(manager, grants)
                collector.manager = manager
                configure_collector(collector, SETTINGS)
                from decklab_core.updates import interactive_windows_desktop
                if getattr(sys, 'frozen', False):
                    from decklab_core.windows_web_update import legacy_web_update_status
                    control.windows_web_update_status = legacy_web_update_status
                if getattr(sys, 'frozen', False) and interactive_windows_desktop():
                    from decklab_core.updates import (check_update, desktop_package, install_windows,
                                                      install_windows_desktop, install_windows_titanx,
                                                      package_for_version, titanx_package)
                    update_lock = threading.Lock()

                    @contextmanager
                    def start_update_when_idle():
                        with idle_collector(collector, task_message='后台任务仍在运行，请结束后再升级'):
                            yield
                            collector.update_installing = True
                            manager.tasks._closing = True

                    def wait_for_setup(setup, version, desktop):
                        try:
                            code = setup.wait()
                            if code:
                                failure = {'version': version, 'exit_code': code, 'updated': time.time()}
                                if desktop:
                                    failure['component'] = 'desktop'
                                control.update_install_failure = failure
                        finally:
                            # Setup can be cancelled while this instance is still running.
                            with collector.configuration_gate, manager.tasks._lock:
                                collector.update_installing = False
                                if not manager.stopping.is_set():
                                    manager.tasks._closing = False
                            update_lock.release()

                    def open_update_installer(version, *, desktop=False, titanx=False):
                        if not update_lock.acquire(blocking=False):
                            raise SettingsError('已有更新正在下载或安装', 409)
                        try:
                            control.update_install_failure = None
                            if titanx:
                                install_windows_titanx(titanx_package(version, 'windows'), version)
                                from decklab_core import titanx_windows
                                control.titanx_runtime = titanx_windows.start(
                                    ROOT, BASE, local_control_url(control), grants,
                                    lambda timeout: collector_connection(collector.server_address, timeout=timeout))
                                update_lock.release()
                                return 'installed'
                            package = (desktop_package(version, 'windows') if desktop else
                                       package_for_version(check_update(target='windows'), version))
                            if desktop and package['name'].endswith('.zip'):
                                install_windows_desktop(package, version)
                                update_lock.release()
                                return 'installed'
                            with idle_collector(collector, task_message='后台任务仍在运行，请结束后再升级'):
                                pass
                            setup = install_windows(package, install_dir=ROOT,
                                                    language=read_ui_language(BASE),
                                                    launch_context=start_update_when_idle)
                        except BaseException:
                            update_lock.release()
                            raise
                        threading.Thread(target=wait_for_setup, args=(setup, version, desktop), daemon=True).start()

                    control.open_update_installer = open_update_installer
                control.settings_revision = collector.settings_revision
                control.settings_restart_revision = collector.settings_restart_revision
                receipt = control.settings_activation_log = SettingsActivation(SETTINGS, 'web', control.settings_revision)
                def activate_settings(revision):
                    with receipt.attempt(revision, 'windows'):
                        environment = SETTINGS.validate(SETTINGS.effective())['environment']
                        receipt.phase('checking-web-listener')
                        preflight_listener(control, environment)
                        receipt.phase('checking-service-paths')
                        preflight_storage(environment)
                        with collector.configuration_gate:
                            receipt.phase('checking-collector-idle')
                            if collector.configuration_posts:
                                raise SettingsError('还有 API 操作未完成，请稍后重试', 423)
                            result = collector.activate_settings(revision)
                            collector.activation_reply.set()
                            control.activation_reply = threading.Event()
                        def shutdown():
                            receipt.phase('restarting-windows')
                            control.activation_reply.wait(2)
                            control.shutdown()
                        threading.Thread(target=shutdown, daemon=True).start()
                        return result
                control.activate_settings = activate_settings
                ControlHandler.collector_link = None
                ControlHandler.collector_socket = ('127.0.0.1', collector.server_address[1])
                ControlHandler.static_root = STATIC
                ControlHandler.auth_token = AUTH_TOKEN
                ControlHandler.settings = SETTINGS
                ControlHandler.agent_tokens = configured_agent_tokens(
                    os.environ.get('DECKLAB_AGENT_TOKENS_FILE', ''), AUTH_TOKEN)
                ControlHandler.default_language = read_ui_language(BASE)
                ControlHandler.grant_store = grants
                ControlHandler.require_login = bool(getattr(sys, 'frozen', False))
                # Closing the console window must not leave COM handles busy.
                from decklab_core.console_close_windows import install as install_close_handler
                install_close_handler(manager.release_ports, after=control.shutdown)
                scanner = threading.Thread(target=manager.loop, daemon=True)
                scanner.start()
                worker = threading.Thread(target=collector.serve_forever, daemon=True)
                worker.start()
                reconciler = RevocationReconciler(grants,
                    lambda timeout: collector_connection(collector.server_address, timeout=timeout)).start()
                control.revocation_reconciler = reconciler
                from decklab_core import titanx_windows
                control.titanx_runtime = titanx_windows.start(
                    ROOT, BASE, local_control_url(control), grants,
                    lambda timeout: collector_connection(collector.server_address, timeout=timeout))
                url = 'http://127.0.0.1:%d/' % args.port
                print('decklab Windows COM host: %s' % url, flush=True)
                if not args.no_browser:
                    webbrowser.open(url)
                try:
                    with fleet_registration(control, BASE, lambda timeout: collector_connection(
                            collector.server_address, timeout=timeout),
                            maintenance_origin=lambda: station_public_origin(control)), https_listener(control, BASE), \
                            monitor_registry(owner, control.shutdown):
                        control.serve_forever()
                except KeyboardInterrupt:
                    pass
                finally:
                    try:
                        if control.titanx_runtime is not None:
                            control.titanx_runtime.close()
                        mcp.close()
                        reconciler.close()
                    finally:
                        connections = manager.close()
                    write_handoff(HANDOFF, connections)
                    collector.shutdown()
                    worker.join(timeout=6)
                    scanner.join(timeout=6)
        finally:
            grants.close()
    if collector.restart_requested:
        reexecute(LAUNCH_ENVIRONMENT)


if __name__ == '__main__':
    main()
