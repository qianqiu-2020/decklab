#!/usr/bin/env python3
"""Windows COM-port host for the DeckLab Web and agent API."""
import os
import sys

if sys.platform != 'win32':
    raise SystemExit('This launcher runs on Windows only')

from pathlib import Path

ROOT = Path(sys.executable).resolve().parent if getattr(sys, 'frozen', False) else Path(__file__).resolve().parent
os.environ.setdefault('DECKLAB_BASE', str(ROOT / 'data'))
os.environ.setdefault('DECKLAB_STATIC', str(getattr(sys, '_MEIPASS', ROOT)))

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

# The bundled MCP worker is a separate process and must never discover COM
# ports or create a second collector. The public host proxies /mcp to it.
if len(sys.argv) > 1 and sys.argv[1] == 'mcp':
    import decklab_mcp
    sys.argv.pop(1)
    raise SystemExit(decklab_mcp.main())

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
import threading
import webbrowser

from decklab_core import web
from decklab_core.config import AUTH_TOKEN, BASE, HANDOFF, LOG_ROOT, STATIC, read_ui_language, SETTINGS, LAUNCH_ENVIRONMENT
if SETTINGS.effective()['environment'].get('BACKEND_URL'):
    # A saved remote topology must never silently open a local COM collector
    # when an operator uses the ordinary desktop shortcut.
    from decklab_core.control_server import main as remote_main
    raise SystemExit(remote_main())
from decklab_core.settings_restart import SettingsActivation, configure_collector, preflight_listener, preflight_storage, reexecute
from decklab_core.control_server import (ControlHandler, configured_agent_tokens,
                                         RevocationReconciler, collector_connection)
from decklab_core.agent_grants import AgentGrantStore, attach_agent_grants
from decklab_core.collector_lock import CollectorLock
from decklab_core.handoff import consume as consume_handoff, write as write_handoff
from decklab_core.web_tls import https_listener
from decklab_core.httpd import BoundedThreadingTCPServer, WebTCPServer
from decklab_core.storage import Store
from decklab_core.windows_manager import WindowsManager
from decklab_core.profiles import ProfileBook
from decklab_core.mcp_host import MCPHost, local_control_url


def main():
    if len(sys.argv) > 1 and sys.argv[1] == 'ctl':
        import decklabctl
        sys.argv.pop(1)
        return decklabctl.main()
    if SETTINGS.path.exists():
        SETTINGS.validate(SETTINGS.effective())
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--port', type=int, default=int(os.environ.get('DECKLAB_PORT', '8898')))
    parser.add_argument('--bind', default=os.environ.get('DECKLAB_BIND', '127.0.0.1'))
    parser.add_argument('--no-browser', action='store_true')
    args = parser.parse_args()
    saved_environment = SETTINGS.read().get('environment', {})
    args.port = int(saved_environment.get('PORT', args.port))
    args.bind = saved_environment.get('BIND', args.bind)
    SETTINGS.environment.update({'DECKLAB_PORT': str(args.port), 'DECKLAB_BIND': args.bind})
    profiles = ProfileBook.from_env()
    # Bind the public port first, so a second copy never takes ownership of COM ports.
    with WebTCPServer((args.bind, args.port), ControlHandler) as control, \
            MCPHost(local_control_url(control)) as mcp, CollectorLock(BASE):
        control.mcp_host = mcp
        os.makedirs(LOG_ROOT, exist_ok=True)
        store = Store(os.path.join(BASE, 'registry.sqlite3'))
        grants = AgentGrantStore(os.path.join(BASE, 'agent-grants.sqlite3'))
        store.recover_sessions()
        try:
            with BoundedThreadingTCPServer(('127.0.0.1', 0), web.Handler) as collector:
                manager = WindowsManager(store, consume_handoff(HANDOFF), profiles=profiles)
                attach_agent_grants(manager, grants)
                collector.manager = manager
                configure_collector(collector, SETTINGS)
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
                                from decklab_core.web_settings import SettingsError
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
                ControlHandler.trust_loopback = os.environ.get('DECKLAB_TRUST_LOOPBACK') == '1'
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
                    with https_listener(control, BASE):
                        control.serve_forever()
                except KeyboardInterrupt:
                    pass
                finally:
                    if control.titanx_runtime is not None:
                        control.titanx_runtime.close()
                    mcp.close()
                    reconciler.close()
                    connections = manager.close()
                    write_handoff(HANDOFF, connections)
                    collector.shutdown()
                    worker.join(timeout=6)
                    scanner.join(timeout=6)
        finally:
            store.close()
            grants.close()
    if collector.restart_requested:
        reexecute(LAUNCH_ENVIRONMENT)


if __name__ == '__main__':
    main()
