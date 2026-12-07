#!/usr/bin/env python3
"""Run DeckLab with simulated boards in an isolated temporary directory."""
import argparse
from contextlib import ExitStack, closing
from html import escape
from io import BytesIO
import json
import os
from pathlib import Path
import tempfile
import threading
import signal
from time import time_ns
from urllib.parse import urlsplit


def development_handler(base, source, assets):
    revision_route = '/__decklab_dev__/revision'
    backend = str(time_ns())

    def revision():
        try:
            state = json.loads((assets / 'revision.json').read_bytes())
        except (FileNotFoundError, json.JSONDecodeError):
            state = {'watcher': '', 'reload': 0, 'styles': {}}
        state['backend'] = backend
        return json.dumps(state, separators=(',', ':'))

    class DevelopmentHandler(base):
        allowed_static = base.allowed_static | {revision_route}

        def translate_path(self, path):
            route = urlsplit(path).path
            if route.startswith('/static/') and route in self.allowed_static:
                generated = assets / route.removeprefix('/')
                if generated.is_file():
                    return str(generated)
            return super().translate_path(path)

        def send_head(self):
            route = urlsplit(self.path).path
            if route not in ('/', '/index.html', revision_route):
                if self._web_asset(route):
                    del self.headers['If-None-Match']
                    del self.headers['If-Modified-Since']
                return super().send_head()
            if self.command == 'HEAD' and self._require_auth():
                return None
            if route == revision_route:
                data, content_type = revision().encode(), 'application/json'
            else:
                page = (source / 'index.html').read_text(encoding='utf-8')
                try:
                    client = (assets / 'reload-client.js').read_text(encoding='utf-8')
                except FileNotFoundError:
                    client = None
                if client:
                    script = f'<script data-revision="{escape(revision(), quote=True)}">{client}</script>'
                    page = page.replace('</head>', script + '</head>', 1)
                data = page.encode()
                content_type = 'text/html; charset=utf-8'
            self.send_response(200)
            self.send_header('Content-Type', content_type)
            self.send_header('Content-Length', str(len(data)))
            self.end_headers()
            return BytesIO(data)

        def end_headers(self):
            if self._web_asset(urlsplit(self.path).path):
                self.send_header('Cache-Control', 'no-store')
            super().end_headers()

    return DevelopmentHandler


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--port', type=int, default=8899)
    parser.add_argument('--native-gateway', type=Path, metavar='FILE',
                        help='run a locally built Go gateway with the simulated station')
    parser.add_argument('--native-registry', action='store_true',
                        help='let the Go gateway own the simulated registry')
    parser.add_argument('--dev-assets', type=Path, help='Serve incremental assets and reload the local browser')
    args = parser.parse_args()
    source = Path(__file__).resolve().parent
    gateway = args.native_gateway.resolve() if args.native_gateway else None
    if gateway is not None and (not gateway.is_file() or not os.access(gateway, os.X_OK)):
        parser.error('--native-gateway must be an executable file')
    if args.native_registry and gateway is None:
        parser.error('--native-registry requires --native-gateway')
    if args.dev_assets is None and (source / 'frontend/build.mjs').is_file():
        from tools.frontend_assets import prepare_frontend

        prepare_frontend(source)
    # Set paths before importing modules whose constants read the environment.
    with tempfile.TemporaryDirectory(prefix='decklab-demo-') as temporary:
        os.environ['DECKLAB_BASE'] = temporary
        os.environ['DECKLAB_STATIC'] = str(source)
        os.environ['DECKLAB_AUTH_TOKEN'] = ''
        for key in list(os.environ):
            if key.startswith('DECKLAB_') and key not in ('DECKLAB_BASE', 'DECKLAB_STATIC', 'DECKLAB_AUTH_TOKEN',
                                                        'DECKLAB_MCP_ENABLED', 'DECKLAB_MCP_PYTHON'):
                del os.environ[key]
        from decklab_core import web
        from decklab_core.config import SETTINGS, STATIC
        from decklab_core.control_server import ControlHandler, RevocationReconciler, collector_connection, station_mcp_host
        from decklab_core.collector_lock import CollectorLock
        from decklab_core.collector_runtime import monitor_registry, station_registry
        from decklab_core.demo import DemoManager
        from decklab_core.httpd import BoundedThreadingTCPServer
        from decklab_core.storage import Store
        from decklab_core.agent_grants import AgentGrantStore, attach_agent_grants
        from decklab_core.fleet_web import fleet_registration

        handler = ControlHandler
        if args.dev_assets:
            handler = development_handler(ControlHandler, source, args.dev_assets.resolve())
        with BoundedThreadingTCPServer(('127.0.0.1', args.port), handler) as control, \
                station_mcp_host(control, demo_gateway=gateway) as mcp:
            control.mcp_host = mcp
            with BoundedThreadingTCPServer(('127.0.0.1', 0), web.Handler) as collector, ExitStack() as resources:
                if args.native_registry:
                    guard = resources.enter_context(CollectorLock(temporary, native_attachment=True))
                    store, registry_owner = resources.enter_context(station_registry(guard, gateway=gateway))
                else:
                    store = resources.enter_context(closing(Store(os.path.join(temporary, 'registry.sqlite3'))))
                    registry_owner = None
                grants = resources.enter_context(closing(AgentGrantStore(os.path.join(temporary, 'agent-grants.sqlite3'))))
                manager = DemoManager(store, registry_owner=registry_owner)
                attach_agent_grants(manager, grants)
                collector.manager = manager
                ControlHandler.collector_socket = collector.server_address
                ControlHandler.collector_link = None
                ControlHandler.static_root = STATIC
                ControlHandler.settings = SETTINGS
                control.settings_revision = SETTINGS.snapshot()['revision']
                ControlHandler.auth_token = ''
                ControlHandler.grant_store = grants
                worker = threading.Thread(target=collector.serve_forever, daemon=True)
                worker.start()
                reconciler = RevocationReconciler(grants,
                    lambda timeout: collector_connection(collector.server_address, timeout=timeout)).start()
                control.revocation_reconciler = reconciler
                signal.signal(signal.SIGTERM, lambda *_:
                              threading.Thread(target=control.shutdown, daemon=True).start())
                print('DeckLab DEMO: http://127.0.0.1:%d/ (simulated boards; temporary data)' %
                      control.server_address[1], flush=True)
                try:
                    with fleet_registration(control, temporary, lambda timeout: collector_connection(
                            collector.server_address, timeout=timeout)), \
                            monitor_registry(registry_owner, control.shutdown):
                        control.serve_forever()
                except KeyboardInterrupt:
                    pass
                finally:
                    mcp.close()
                    reconciler.close()
                    manager.close()
                    collector.shutdown()
                    worker.join(timeout=6)


if __name__ == '__main__':
    main()
