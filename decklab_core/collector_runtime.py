"""Start the hardware role with one registry owner and keep it through shutdown."""
from contextlib import closing, contextmanager
import json
import os
import stat
import threading

from .collector_lock import CollectorLock
from .native_binary import installation_root
from .storage import Store


def _packaged_registry_owner():
    try:
        metadata = json.loads((installation_root() / 'installation.json').read_text(encoding='utf-8-sig'))
    except FileNotFoundError:
        return 'python'
    except (OSError, ValueError) as error:
        raise RuntimeError('Cannot read DeckLab installation metadata; repair the installation') from error
    if not isinstance(metadata, dict):
        raise RuntimeError('Cannot read DeckLab installation metadata; repair the installation')
    return metadata.get('registry_owner_default', 'python')


def station_lock(base, *, demo=False):
    owner = os.environ.get('DECKLAB_REGISTRY_OWNER')
    if owner is None:
        owner = 'python' if demo else _packaged_registry_owner()
    if owner not in ('python', 'go'):
        raise ValueError('The station registry owner must be python or go')
    return CollectorLock(base, native_attachment=owner == 'go' and not demo)


def _registry_file(path):
    try:
        metadata = path.lstat()
    except FileNotFoundError:
        return None
    if not stat.S_ISREG(metadata.st_mode):
        raise RuntimeError('DeckLab registry requires a regular local file: ' + path.name)
    return metadata


@contextmanager
def station_registry(lock, *, gateway=None):
    path = lock.path.with_name('registry.sqlite3')
    if not lock.native_attachment:
        with closing(Store.for_collector(path)) as store:
            store.recover_sessions()
            yield store, None
        return

    from .native_binary import bundled_gateway
    from .native_registry_owner import NativeRegistryOwner, production_registry_identity
    from .tasks import TaskStore

    binary = gateway if gateway is not None else bundled_gateway()
    if binary is None:
        raise RuntimeError('Go station registry requires the installed native gateway')
    before = production_registry_identity(path) if _registry_file(path) is not None else None
    for suffix in ('-wal', '-shm', '-journal'):
        _registry_file(path.with_name(path.name + suffix))
    if not NativeRegistryOwner._guard_adapter().guard_matches(lock.file, lock.path):
        raise RuntimeError('Go station registry lost its collector lock before initialization')

    # Reuse the existing schema updater. Close its connection before starting
    # the Go worker and keep the same outer lock across the handoff.
    with closing(Store.for_collector(path)) as bootstrap:
        schema = bootstrap.db.execute('PRAGMA user_version').fetchone()[0]
        initialized = production_registry_identity(path)
        if before is not None and before != initialized:
            raise RuntimeError('DeckLab registry file changed during initialization')
        TaskStore(bootstrap).request_key()
    with NativeRegistryOwner(binary, lock, schema, original_identity=initialized, runtime='production') as owner:
        yield None, owner


@contextmanager
def monitor_registry(owner, shutdown):
    """Stop the hardware role if its sole registry owner is lost."""
    if owner is None:
        yield
        return
    from .native_registry_owner import _journal
    stop = threading.Event()
    loss_reason = None

    def watch():
        nonlocal loss_reason
        while not stop.wait(.25):
            if not owner.available():
                loss_reason = owner.loss_reason()
                shutdown()
                _journal(f"注册库工作进程已退出或连接已断开（{loss_reason}）")
                return

    watch_thread = threading.Thread(target=watch, name='station-registry-watch', daemon=True)
    watch_thread.start()
    try:
        yield
    finally:
        stop.set()
        watch_thread.join()
    if loss_reason is not None:
        raise RuntimeError(f'Go station registry was lost. The collector has stopped. Registry state: {loss_reason}')
