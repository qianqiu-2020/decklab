"""Run the independent Go Web listener with an isolated simulated collector."""
import argparse
from contextlib import ExitStack, closing, contextmanager
import json
import os
from pathlib import Path
import signal
import subprocess
import sys
import tempfile
import threading

ROOT = Path(__file__).resolve().parents[1]


@contextmanager
def web_process(gateway, base, *, tls=()):
    from tools.contract_snapshot import tool_catalog

    root = Path(base)
    catalog = root / 'catalog.json'
    catalog.write_text(json.dumps(tool_catalog(), ensure_ascii=False), encoding='utf-8')
    argv = [gateway, 'station-web', '--port', '0', '--base', root, '--static', ROOT,
            '--catalog', catalog, *tls]
    env = {k: v for k, v in os.environ.items() if not k.startswith(('DECKLAB_', 'SERIALD_'))}
    with subprocess.Popen(argv, env=env, stdin=subprocess.DEVNULL, stdout=subprocess.PIPE) as proc:
        try:
            event = json.loads(proc.stdout.readline(4096))
            yield proc, event
        finally:
            if proc.poll() is None:
                proc.terminate()
                try:
                    proc.wait(6)
                except subprocess.TimeoutExpired:
                    proc.kill()
                    proc.wait()


def serve(gateway):
    # This is a separate demo process. Clear real device settings before
    # importing the collector and use a private, short Unix socket path.
    with tempfile.TemporaryDirectory(prefix='decklab-native-') as base, ExitStack() as stack:
        for key in list(os.environ):
            if key.startswith(('DECKLAB_', 'SERIALD_')):
                del os.environ[key]
        os.environ.update(DECKLAB_BASE=base, DECKLAB_STATIC=str(ROOT))
        from decklab_core import web
        from decklab_core.agent_grants import AgentGrantStore, attach_agent_grants
        from decklab_core.collector_lock import CollectorLock
        from decklab_core.collector_runtime import monitor_registry, station_registry
        from decklab_core.demo import DemoManager
        from decklab_core.httpd import BoundedThreadingUnixServer

        guard = stack.enter_context(CollectorLock(base, native_attachment=True))
        store, owner = stack.enter_context(station_registry(guard, gateway=gateway))
        grants = stack.enter_context(closing(AgentGrantStore(os.path.join(base, 'agent-grants.sqlite3'))))
        manager = stack.enter_context(closing(DemoManager(store, registry_owner=owner)))
        attach_agent_grants(manager, grants)
        listener = stack.enter_context(BoundedThreadingUnixServer(os.path.join(base, 'decklab.sock'), web.Handler))
        listener.manager = manager
        worker = threading.Thread(target=listener.serve_forever, daemon=True)
        worker.start()
        stack.callback(worker.join, 6)
        stack.callback(listener.shutdown)
        process, event = stack.enter_context(web_process(gateway, base))
        stop = threading.Event()
        signal.signal(signal.SIGTERM, lambda *_: stop.set())
        stack.enter_context(monitor_registry(owner, stop.set))
        print('DeckLab native Web DEMO: http://127.0.0.1:%d/' % event['port'], flush=True)
        while not stop.wait(0.25):
            if process.poll() is not None:
                raise RuntimeError('native Web process exited')


if __name__ == '__main__':
    sys.path.insert(0, str(ROOT))
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--native-gateway', required=True, type=Path)
    serve(parser.parse_args().native_gateway.resolve(strict=True))
