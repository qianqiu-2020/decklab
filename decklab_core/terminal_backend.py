"""Shared terminal parser RPC. Owns no hardware; transport failures stay isolated."""
import atexit
import base64
from collections import deque
from concurrent.futures import Future, TimeoutError as ReplyTimeout
from copy import deepcopy
import json
import os
from pathlib import Path
from queue import SimpleQueue
import secrets
import shutil
import subprocess
import sys
import threading

from .adb_native import decide_terminal_control
from .config import SCROLLBACK, STATIC

PROCESS_FACTORY = subprocess.Popen
IDLE_WORKER_SECONDS = 10
REPLY_TIMEOUT_SECONDS = 2


def node_binary():
    root = Path(STATIC)
    for candidate in (root / 'runtime/node.exe', root / 'build/terminal-runtime/node.exe'):
        if sys.platform == 'win32' and candidate.is_file():
            return str(candidate)
    return shutil.which('node') or shutil.which('nodejs')


def packaged_worker():
    # Web assets can change independently of the installed collector.
    installed = getattr(sys, '_MEIPASS', None) or Path(__file__).resolve().parents[1]
    folder = Path(installed) / 'terminal-worker'
    name = 'decklab-terminal-worker.exe' if sys.platform == 'win32' else 'decklab-terminal-worker'
    worker = folder / name
    return str(worker) if worker.is_file() else ''


class TerminalEngine:
    def __init__(self):
        self.go_worker = os.environ.get('DECKLAB_TERMINAL_GO_WORKER') or packaged_worker()
        self.lock = threading.Lock()
        self.outgoing = None
        self.process = None
        self.pending = {}
        self.sequence = 0
        self.idle_timer = None

    def _writer(self, process, outgoing):
        try:
            while True:
                request = outgoing.get()
                if request is None:
                    return
                process.stdin.write(json.dumps(request) + '\n')
                process.stdin.flush()
        except (OSError, ValueError):
            self._stop(process, 'terminal worker write failed')

    def _reader(self, process):
        reason = 'terminal worker exited'
        try:
            for line in process.stdout:
                answer = json.loads(line)
                if (not isinstance(answer, dict) or type(answer.get('id')) is not int
                        or not (isinstance(answer.get('result'), dict) or
                                isinstance(answer.get('error'), str) and answer['error'])):
                    raise ValueError('invalid terminal reply')
                with self.lock:
                    if process is not self.process:
                        return
                    reply = self.pending.pop(answer['id'], None)
                    if reply is None:
                        raise ValueError('unknown terminal request')
                    reply.set_result(answer)
        except (OSError, ValueError):
            reason = 'terminal worker protocol failed'
        finally:
            self._stop(process, reason)

    def _stop(self, process, reason, idle_sequence=None):
        with self.lock:
            if process is None or process is not self.process:
                return
            if idle_sequence is not None and self.sequence != idle_sequence:
                return
            if self.idle_timer:
                self.idle_timer.cancel()
                self.idle_timer = None
            self.process = None
            self.outgoing.put(None)
            self.outgoing = None
            for reply in self.pending.values():
                reply.set_exception(RuntimeError(reason))
            self.pending.clear()
        # Closing a full pipe can wait for the writer. Terminate the child first.
        if process.poll() is None:
            process.terminate()
        try:
            process.wait(timeout=1)
        except subprocess.TimeoutExpired:
            process.kill()
            process.wait()
        for pipe in (process.stdin, process.stdout):
            try:
                pipe.close()
            except BrokenPipeError:
                pass

    def call(self, action, sid, **values):
        # The single pipe writer serializes frames. Callers may have independent
        # requests in flight, including while a large write waits for pipe space.
        with self.lock:
            if self.idle_timer:
                self.idle_timer.cancel()
                self.idle_timer = None
            if self.process is None:
                if action != 'create':
                    raise RuntimeError('terminal worker exited')
                if self.go_worker:
                    worker = Path(self.go_worker)
                    if not worker.is_absolute() or not worker.is_file():
                        raise RuntimeError('DECKLAB_TERMINAL_GO_WORKER must be an absolute path to an installed worker')
                    command = [str(worker)]
                else:
                    node = node_binary()
                    if not node:
                        raise RuntimeError('Node.js terminal runtime is unavailable')
                    command = [node, str(Path(STATIC) / 'decklab_core/terminal_worker.js')]
                self.process = PROCESS_FACTORY(command,
                    stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL,
                    text=True, encoding='utf-8', bufsize=1,
                    creationflags=0x08000000 if sys.platform == 'win32' else 0)
                self.outgoing = SimpleQueue()
                threading.Thread(target=self._reader, args=(self.process,), daemon=True).start()
                threading.Thread(target=self._writer, args=(self.process, self.outgoing), daemon=True).start()
            process = self.process
            self.sequence += 1
            request_id = self.sequence
            reply = self.pending[request_id] = Future()
            self.outgoing.put(dict(values, action=action, sid=sid, id=request_id))
        try:
            answer = reply.result(timeout=REPLY_TIMEOUT_SECONDS)
        except ReplyTimeout:
            self._stop(process, 'terminal worker timed out')
            raise RuntimeError('terminal worker timed out') from None
        if answer.get('error'):
            return {'error': answer['error']}
        result = answer['result']
        if action == 'dispose' and result.pop('worker_idle', False):
            with self.lock:
                if self.process is process and self.sequence == request_id:
                    self.idle_timer = threading.Timer(IDLE_WORKER_SECONDS, self._stop,
                        args=(process, 'terminal worker idle', request_id))
                    self.idle_timer.daemon = True
                    self.idle_timer.start()
        return result

    def close(self):
        with self.lock:
            process = self.process
        self._stop(process, 'terminal worker closed')


ENGINE = TerminalEngine()
atexit.register(ENGINE.close)


class SharedTerminal:
    """A single canonical screen and protocol responder for one live stream."""
    def __init__(self, kind, cols=80, rows=24):
        self.sid = secrets.token_hex(12)
        self.kind, self.cols, self.rows = kind, cols, rows
        self.lock = threading.RLock()
        self.controller = None
        self.return_controller = None
        self.control_revision = 0
        self.state = None
        self.deltas = deque()
        self.delta_bytes = 0
        self.error = ''
        self.closed = False

    def _call(self, action, **values):
        if self.error or self.closed:
            return None
        try:
            if self.state is None:
                self.state = ENGINE.call('create', self.sid, kind=self.kind, cols=self.cols, rows=self.rows)
            result = ENGINE.call(action, self.sid, **values)
            if result.get('error'):
                raise RuntimeError(result['error'])
            self.state = result
            self.cols, self.rows = result['geometry']['cols'], result['geometry']['rows']
            return result
        except (OSError, RuntimeError) as error:
            self.error = str(error)
            return None

    def feed(self, data, off, live=True, *, raw_length=None):
        data = bytes(data)
        raw_length = len(data) if raw_length is None else raw_length
        with self.lock:
            state = self._call('feed', data=base64.b64encode(data).decode('ascii'), off=off, live=live,
                               reuse_input=True)
            if state:
                if state.pop('render_original', False):
                    rendered = data
                else:
                    rendered = base64.b64decode(state.pop('render_data', ''))
                self.deltas.append((off - raw_length, off, rendered))
                self.delta_bytes += len(rendered)
                while self.deltas and (self.delta_bytes > SCROLLBACK or len(self.deltas) > 4096):
                    self.delta_bytes -= len(self.deltas.popleft()[2])
            return state.get('replies', []) if state else []

    def resize(self, cols, rows, *, presentation=False):
        with self.lock:
            return self._call('resize', cols=cols, rows=rows, presentation=presentation) is not None

    def begin_internal(self):
        with self.lock:
            state = self._call('begin_internal')
            return bool(state and state.get('internal_output'))

    def end_internal(self, output='', discard=False, *, restore_prompt=True):
        with self.lock:
            state = self._call('end_internal', output=output, discard=discard, restore_prompt=restore_prompt)
            self.deltas.clear()
            self.delta_bytes = 0
            return state.pop('log_prompt', '') if state else ''

    def metadata(self):
        with self.lock:
            result = dict(self.state or {})
            for key in ('data', 'pending', 'replies', 'render_data', 'adapter_state'):
                result.pop(key, None)
            result.update(managed=bool(self.state and not self.error), controller=self.controller,
                          return_controller=self.return_controller,
                          control_revision=self.control_revision, release_supported=True, error=self.error)
            return result

    def snapshot(self):
        with self.lock:
            if self.state is None:
                return None
            # Every operation that feeds, restores or resizes the parser replaces
            # self.state. Successive observers can share the last serialized screen.
            result = self.state
            if self.error and not self.closed:
                return None
            if 'data' not in result:
                result = self._call('snapshot')
            if result:
                return dict(deepcopy(result), controller=self.controller, control_revision=self.control_revision)
            return None

    def _control_plan(self, action, target, revision, *, takeover=False):
        try:
            decision = decide_terminal_control({
                'action': action, 'target': target, 'revision': self.control_revision,
                'expected_revision': revision, 'controller': self.controller,
                'return_controller': self.return_controller, 'closed': self.closed, 'takeover': takeover,
            })
        except (OSError, RuntimeError, ValueError):
            return 'denied'
        if decision is not None:
            return decision
        if action == 'release':
            return 'release'
        if takeover:
            if target == self.return_controller:
                return 'clear-return'
            current = self.controller
            if self.return_controller is None and current and (current['actor'] != 'web' or current['client_id']):
                return 'remember-current'
        return 'change'

    def control(self, actor, client_id='', takeover=False, revision=None):
        with self.lock:
            if revision is not None and revision != self.control_revision:
                return False
            target = {'actor': actor, 'client_id': client_id}
            # Writes and resizes by the current controller do not change ownership.
            if self.controller == target:
                return True
            if self.controller is not None and not takeover:
                return False
            plan = self._control_plan('control', target, revision, takeover=takeover)
            if plan == 'clear-return':
                self.return_controller = None
            elif plan == 'remember-current':
                self.return_controller = self.controller
            elif plan != 'change':
                return False
            self.controller = target
            self.control_revision += 1
            return True

    def release_control(self, actor, client_id, revision):
        with self.lock:
            target = {'actor': actor, 'client_id': client_id}
            if self.closed or self.controller != target or revision != self.control_revision:
                return False
            if self._control_plan('release', target, revision) != 'release':
                return False
            self.controller, self.return_controller = self.return_controller, None
            self.control_revision += 1
            return True

    def presentation(self, off, revision):
        """Atomically return a screen or complete canonical chunks since its cursor.

        Raw byte offsets remain the public cursor. A chunk boundary is required
        because an APT correction can have a different length than UART bytes.
        Unknown/evicted cursors recover from a snapshot, never partial replay.
        """
        with self.lock:
            if not self.state or self.error:
                return None
            current = self.state['off']
            chunks = [chunk for chunk in self.deltas if chunk[1] > off]
            complete = off == current or chunks and chunks[0][0] == off
            if off <= 0 or revision != self.state['revision'] or not complete:
                snapshot = self.snapshot()
                if not snapshot:
                    return None
                result = {'off': snapshot['off'], 'data_b64': '', 'data': '', 'terminal_snapshot': snapshot}
                if 0 < off < current and revision == self.state['revision'] and not complete:
                    result['terminal_gap'] = {'from':off, 'to':current}
                return result
            return {'off': current, 'data_b64': base64.b64encode(b''.join(c[2] for c in chunks)).decode('ascii'), 'data': ''}

    def restore(self, snapshot):
        """Clean same-connection handoff only; replay never sends protocol input."""
        if not isinstance(snapshot, dict):
            return False
        geometry = snapshot.get('geometry')
        if (not isinstance(geometry, dict) or type(geometry.get('cols')) is not int
                or type(geometry.get('rows')) is not int
                or not 20 <= geometry['cols'] <= 500 or not 2 <= geometry['rows'] <= 200
                or type(snapshot.get('off')) is not int or not 0 <= snapshot['off'] < 2 ** 63):
            return False
        try:
            for field in ('data', 'pending'):
                value = snapshot.get(field, '')
                if not isinstance(value, str) or len(value) > 32 * 1024 ** 2:
                    return False
                base64.b64decode(value, validate=True)
        except ValueError:
            return False
        with self.lock:
            self.cols, self.rows = snapshot['geometry']['cols'], snapshot['geometry']['rows']
            return self._call('restore', snapshot=snapshot) is not None

    def close(self):
        with self.lock:
            if self.closed:
                return
            if self.state:
                if not self.error and 'data' not in self.state:
                    self._call('snapshot')
                try:
                    ENGINE.call('dispose', self.sid)
                except (OSError, RuntimeError):
                    pass
            self.closed = True


def screen_for(stream):
    terminal = getattr(stream, 'terminal', None)
    return getattr(terminal, 'screen', terminal)


def control_session(stream, actor, client_id='', takeover=False):
    terminal = screen_for(stream)
    return not isinstance(terminal, SharedTerminal) or terminal.control(actor, client_id, takeover)


def terminal_payload(stream, payload, requested_off, screen=False, revision=0,
                     actor='web', client_id=''):
    """Attach canonical state; raw CLI cursors retain their existing contract."""
    terminal = screen_for(stream)
    if not isinstance(terminal, SharedTerminal):
        return payload
    with terminal.lock:
        if screen:
            presentation = terminal.presentation(requested_off, revision)
            if presentation:
                payload.update(presentation)
        state = terminal.metadata()
    if hasattr(getattr(stream, 'terminal', None), 'prompt'):
        state['serial_ready'] = stream.terminal.prompt() and not stream.terminal.input_pending
        state['serial_configured'] = (stream.terminal.geometry is not None
                                      and stream.terminal.attempted
                                      and not stream.terminal.environment_pending)
    payload['terminal_state'] = state
    if getattr(stream, 'sid', None):
        allowed = actor == stream.actor or actor in stream.takeovers
        controller = state.get('controller')
        payload['terminal_writable'] = allowed and controller == {
            'actor': actor, 'client_id': client_id if actor == 'web' else ''}
    return payload
