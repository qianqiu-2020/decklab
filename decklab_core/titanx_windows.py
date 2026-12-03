"""Run the optional TitanX worker with the standalone Windows host."""
import ipaddress
import json
from pathlib import Path
import sqlite3
import threading
from types import SimpleNamespace
from urllib.parse import urlsplit

from . import titanx_setup, titanx_workbench
from .agent_grants import AgentGrantStore
from .process_windows import WindowsProcess
from .tasks import TaskError
from .titanx_enroll import enroll
from .web_settings import SettingsError
from .version import __version__


class TitanXRuntime:
    def __init__(self, executable, base, origin, grants, connect):
        self.executable, self.base, self.origin = executable, base, origin
        self.grants, self.connect = grants, connect
        self.state = 'inactive'
        self.settings = None
        self.process = None
        self.registered = False
        self.stopping = threading.Event()
        self.process_lock = threading.Lock()
        self.thread = threading.Thread(target=self.run, name='titanx-worker', daemon=True)

    def start(self):
        titanx_workbench.gui_config_path().parent.mkdir(parents=True, exist_ok=True)
        self.thread.start()
        return self

    def stop_process(self):
        with self.process_lock:
            if self.process is not None:
                process, self.process = self.process, None
                process.close()

    def close(self):
        self.stopping.set()
        try:
            self.stop_process()
        finally:
            self.thread.join(timeout=3)

    def apply(self, settings):
        if not ipaddress.ip_address(urlsplit(self.origin).hostname).is_loopback:
            raise ValueError('TitanX requires a loopback DeckLab listener')
        if self.settings is not None:
            boards = titanx_setup.inventory(self.connect)
            titanx_setup.idle_station(settings, boards, titanx_setup.affected_boards(settings))
        self.stop_process()
        with self.process_lock:
            if not self.stopping.is_set():
                content = titanx_workbench.prepare(
                    settings, self.base / 'titanx-worker.json', self.origin, self.grants, lambda: [])
                titanx_workbench.write_private(self.base / 'titanx' / 'edge.yaml', content)
                self.settings, self.registered = settings, not content

    def reconcile(self):
        try:
            settings = titanx_workbench.read_config()
        except FileNotFoundError:
            # Preserve a running worker if its configuration is temporarily unavailable.
            self.state = 'inactive' if self.settings is None else 'failed'
            return
        if settings != self.settings:
            self.apply(settings)
        if not titanx_setup.applied_slots():
            self.state = 'inactive'
            return
        with self.process_lock:
            if self.stopping.is_set():
                return
            if self.process is not None and self.process.poll() is not None:
                process, self.process = self.process, None
                process.close()
                self.state = 'failed'
                return
            if self.process is None:
                self.process = WindowsProcess([str(self.executable), str(self.base / 'titanx' / 'edge.yaml')])
                self.registered = False
        self.state = 'active'
        if not self.registered and not self.stopping.is_set():
            self.registered = enroll(
                settings, titanx_setup.applied_slots(), titanx_setup.platform(settings),
                self.base / 'titanx-enroll-pending.json')

    def run(self):
        while not self.stopping.is_set():
            try:
                self.reconcile()
            except SettingsError as error:
                self.state = 'active' if self.process and error.status == 409 else 'failed'
            except (TaskError, ValueError, OSError, titanx_workbench.BoardPending):
                self.state = 'active' if self.process else 'failed'
            self.stopping.wait(5 if self.state != 'failed' else 20)


def _runtime_executable(root):
    from .titanx_component import installed

    root = Path(root)
    try:
        installation = json.loads((root / 'installation.json').read_text(encoding='utf-8-sig'))
    except (OSError, ValueError):
        return None
    if not isinstance(installation, dict):
        return None
    if installation.get('titanx_worker') is True:
        edge = root / 'titanx' / 'edge.exe'
        return edge if edge.is_file() else None
    return installed(root, __version__)


def start(executable_root, base, origin, grants, connect):
    executable = _runtime_executable(executable_root)
    if executable is not None:
        return TitanXRuntime(executable, Path(base), origin, grants, connect).start()
    return None


def addon_status(root, base):
    if _runtime_executable(root) is None:
        return None
    try:
        receipt = json.loads((Path(base) / 'station-processes.json').read_text(encoding='utf-8'))
        state = receipt.get('titanx_state', 'inactive')
    except (AttributeError, OSError, ValueError):
        state = 'inactive'
    return SimpleNamespace(state=state)


class StationTitanX:
    """Hold the TitanX worker in the supervisor while Windows Web is replaced."""
    def __init__(self, root, base, connect):
        self.root, self.base, self.connect = root, Path(base), connect
        self.grants = self.runtime = None

    def tick(self, origin):
        if origin is None:
            if self.runtime is not None:
                self.close()
            return 'inactive'
        if self.runtime is None:
            edge = _runtime_executable(self.root)
            if edge is None:
                return 'inactive'
            try:
                self.grants = AgentGrantStore(self.base / 'agent-grants.sqlite3')
                self.runtime = TitanXRuntime(edge, self.base, origin, self.grants, self.connect).start()
            except (OSError, sqlite3.Error, RuntimeError, ValueError):
                self.close()
                return 'failed'
        elif origin != self.runtime.origin:
            self.close()
            return 'activating'
        return self.runtime.state

    def close(self):
        try:
            if self.runtime is not None:
                self.runtime.close()
        finally:
            if self.grants is not None:
                self.grants.close()
            self.runtime = self.grants = None
