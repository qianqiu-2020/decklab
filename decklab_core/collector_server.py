"""Long-lived serial/SSH collector exposed only through a local Unix socket."""
import argparse
from contextlib import contextmanager
import os
import signal
import socket
import stat
import threading

from .config import BASE, HANDOFF, LOG_ROOT, SOCKET, SETTINGS, LAUNCH_ENVIRONMENT
from .settings_restart import configure_collector, reexecute
from .devices import Manager
from .handoff import consume as consume_handoff, write as write_handoff
from .httpd import BoundedThreadingUnixServer
from . import web
from .profiles import ProfileBook
from .collector_runtime import monitor_registry, station_lock, station_registry
from .agent_grants import attach_agent_grants


def _unlink_socket(path, identity):
    try:
        if os.path.samestat(identity, os.lstat(path)):
            os.unlink(path)
    except FileNotFoundError:
        pass


@contextmanager
def _local_listener(path):
    """The caller holds CollectorLock through socket creation and removal."""
    try:
        previous = os.lstat(path)
    except FileNotFoundError:
        previous = None
    if previous is not None:
        if not stat.S_ISSOCK(previous.st_mode):
            raise RuntimeError('collector path is not a Unix socket: ' + path)
        with socket.socket(socket.AF_UNIX, socket.SOCK_STREAM) as probe:
            probe.settimeout(1)
            try:
                probe.connect(path)
            except ConnectionRefusedError:
                _unlink_socket(path, previous)
            except FileNotFoundError:
                pass
            else:
                raise RuntimeError('collector socket already active: ' + path)

    identity = None
    try:
        with BoundedThreadingUnixServer(path, web.Handler) as listener:
            identity = os.lstat(path)
            yield listener
    finally:
        if identity is not None:
            _unlink_socket(path, identity)


def main():
    if SETTINGS.path.exists():
        SETTINGS.validate(SETTINGS.effective())
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--socket', default=SOCKET)
    args = parser.parse_args()
    args.socket = SETTINGS.read().get('environment', {}).get('SOCKET', args.socket)
    profiles = ProfileBook.from_env()
    os.makedirs(BASE, exist_ok=True)
    os.makedirs(LOG_ROOT, exist_ok=True)
    os.makedirs(os.path.dirname(os.path.abspath(args.socket)), exist_ok=True)
    with station_lock(BASE) as lock, _local_listener(args.socket) as httpd, station_registry(lock) as registry:
        store, owner = registry
        handoff = consume_handoff(HANDOFF)
        manager = Manager(store, handoff, profiles=profiles, registry_owner=owner)
        handoff.commit(HANDOFF)
        grants = attach_agent_grants(manager, os.path.join(BASE, 'agent-grants.sqlite3'))
        httpd.manager = manager
        configure_collector(httpd, SETTINGS)
        from .linux_update import COLLECTOR_SOCKET
        httpd.local_package_updates = args.socket == COLLECTOR_SOCKET
        scanner = threading.Thread(target=manager.loop, daemon=True)
        scanner.start()
        signal.signal(signal.SIGTERM,
                      lambda *_: threading.Thread(target=httpd.shutdown, daemon=True).start())
        print('decklab collector on unix:%s' % args.socket, flush=True)
        try:
            with monitor_registry(owner, httpd.shutdown):
                httpd.serve_forever()
        except KeyboardInterrupt:
            pass
        finally:
            connections = manager.close()
            try:
                write_handoff(HANDOFF, connections)
            except OSError as error:
                print('decklab handoff: %s' % error, flush=True)
            scanner.join(timeout=6)
            grants.close()
    if httpd.restart_requested:
        reexecute(LAUNCH_ENVIRONMENT)


if __name__ == '__main__':
    main()
