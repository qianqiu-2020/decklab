"""Wiring evidence and diagnosis for slot identification.

While a board is identified at a control slot, the collector records what it
can observe: whether the controller acknowledged, which collected UART printed
boot output, which new USB targets appeared, whether the loader came up, where
the link echo returned and what the EEPROM said. WiringEvidence holds these as
normalised states. The Go registry owner classifies them into one stable code
(native/mcp-gateway/internal/stationtask/wiring_diagnosis.go).

Diagnosis is best effort. Without a Go owner, or when the owner rejects the
evidence or answers with an unknown shape, the identification keeps its
normal outcome and simply has no ``diagnosis`` field.
"""
import json
import time

from .boot_stage import BOARD_STAGE_MARKERS, BOARD_STAGE_NOISE
from .esphome_control import controller_role
from .flash_discovery import placeholder_serial
from .tasks import ControllerUnreachable, RegistryUnavailable, TaskError, task_cancelled
from .transactions import TransactionError

VERSION = 1
MAX_EVIDENCE_BYTES = 15 * 1024      # the Go request limit is 16 KiB with the header
MAX_DIAGNOSIS_BYTES = 4096
MAX_BOOT_OUTPUTS = 8
MAX_NEW_USB = 4
MAX_CONSOLES = 8
MAX_PATH = 4096
MAX_REASON = 512
MAX_SERIAL = 100
MAX_IDENTIFIER = 256
# New console text examined per port and poll. Boot banners arrive within the
# first lines after reset; a busy port cannot make one poll expensive.
MAX_POLL_TEXT = 64 * 1024

# Stable codes the Go classifier may return (docs/modules/hardware-control.md).
CODES = frozenset((
    'ok', 'ready', 'ready-pair-only', 'pair-only-pending-serial', 'controller-offline',
    'control-not-sent', 'controller-not-acknowledged', 'no-boot-output', 'boot-output-unmarked', 'no-new-usb',
    'ambiguous-new-usb',
    'loader-unavailable', 'loader-prepare-failed', 'uart-not-wired', 'uart-not-collected', 'uart-ambiguous',
    'echo-from-other-uart', 'serial-mismatch', 'eeprom-empty', 'eeprom-placeholder', 'eeprom-i2c-failure',
    'eeprom-conflict', 'executor-unavailable', 'uart-already-identified', 'cancelled', 'unknown',
))
_DIAGNOSIS_FIELDS = frozenset((
    'version', 'code', 'severity', 'step', 'mode', 'identity_status', 'serial', 'uart_port', 'usb_path',
    'target_id', 'target_generation', 'checks', 'actions', 'rotation',
))

# Inference, not observation: these strings exist in the public executor
# binary, but which EEPROM fault emits which one has not been confirmed on a
# real board. Real-board acceptance must confirm the mapping.
_EEPROM_FAILURES = (
    ('RAM boot EEPROM identity differs', 'mismatch', ''),
    ('ambiguous EEPROM bus', 'unreadable', 'i2c-bus-ambiguous'),
    ('invalid physical EEPROM TLV/CRC', 'unreadable', 'eeprom-corrupt'),
    ('EEPROM capacity exhausted', 'unreadable', 'eeprom-full'),
    ('eeprom-unavailable', 'unreadable', 'eeprom-unavailable'),
)


def _text(value, limit):
    """One line of at most ``limit`` UTF-8 bytes without control characters."""
    text = ''.join(ch for ch in str(value or '') if ch.isprintable())
    encoded = text.encode('utf-8')
    if len(encoded) <= limit:
        return text
    return encoded[:limit].decode('utf-8', 'ignore')


def _port(device=None, **fields):
    source = fields if device is None else {
        'connection_id': getattr(device, 'connection_id', ''), 'dev': getattr(device, 'dev', ''),
        'by_path': getattr(device, 'by_path', ''), 'serial': getattr(device, 'serial', ''),
    }
    return {'connection_id': _text(source.get('connection_id'), MAX_IDENTIFIER),
            'dev': _text(source.get('dev'), MAX_PATH), 'by_path': _text(source.get('by_path'), MAX_PATH),
            'serial': _text(source.get('serial'), MAX_SERIAL)}


def boot_marker(text):
    """First boot-stage marker in new console text, or ''.

    Uses the same banners and noise filter as get_board_stage, so command
    echoes such as the link probe's getvar never count as a boot.
    """
    for line in text.splitlines():
        line = line.lstrip('\x00 \t')
        if BOARD_STAGE_NOISE.search(line):
            continue
        for stage, pattern in BOARD_STAGE_MARKERS:
            if pattern.match(line):
                return stage
    return ''


class ConsoleBootWatch:
    """Observe one reset on the bound connection, starting at dispatch."""

    def __init__(self, device, connection_id):
        self.device, self.connection_id = device, connection_id
        self.path = device.by_path
        self.carry = ''
        self.unavailable = self.status()
        self.offset = device.now_off() if not self.unavailable else 0

    def status(self):
        device = self.device
        if not device.present or device.stop.is_set() or device.connection_id != self.connection_id:
            return 'uart-changed'
        if device.fd is None or device.capture_paused.is_set():
            return 'not-watched'
        return ''

    def poll(self, manager):
        if self.unavailable:
            return self.unavailable
        device = self.device
        with manager.lock:
            if manager.devices.get(self.path) is not device:
                return 'uart-changed'
            status = self.status()
            if status:
                return status
            # Snapshot offset and bytes together so the next poll cannot
            # duplicate a partial line appended between the two calls.
            with device.cv:
                end = device.now_off()
                if end == self.offset:
                    return ''
                start = max(self.offset, end - MAX_POLL_TEXT, device.base)
                if start != self.offset:
                    self.carry = ''
                text = device._since(start)
                self.offset = end
        lines = (self.carry + text).split('\n')
        self.carry = lines[-1][-512:]
        return 'linux' if any(boot_marker(line) == 'linux' for line in lines) else ''


class BootOutputObserver:
    """Watch every collected, non-controller, physical UART for new output.

    It reads only the existing Device buffer accessors, ``now_off`` and
    ``_since``: no new reader, no termios change and no write. The receive
    buffer holds only received bytes, so the collector's own status lines
    (``append(..., received=False)``) never count as boot output.
    """

    def __init__(self):
        self.ports = []
        self.started = None

    def begin(self, manager, exclude_connections=()):
        self.ports, self.started = [], time.monotonic()
        with manager.lock:
            devices = list(manager.devices.values())
        for device in devices:
            if (not getattr(device, 'present', False) or getattr(device, 'fd', None) is None
                    or getattr(device, 'simulated', False) is True or controller_role(device)
                    or device.connection_id in exclude_connections):
                continue
            self.ports.append({'device': device, 'port': _port(device), 'off': device.now_off(),
                               'received': device.bytes, 'marker': '', 'elapsed_ms': None, 'carry': ''})

    def poll(self, manager):
        """Read new text from each watched port; return the evidence rows so far."""
        if self.started is None:
            return []
        elapsed = int((time.monotonic() - self.started) * 1000)
        for port in self.ports:
            device = port['device']
            if port.get('ignored'):
                continue
            with manager.lock:
                current = manager.devices.get(device.by_path)
            if (current is not device or not device.present
                    or device.connection_id != port['port']['connection_id']):
                # A reconnected port may replay or keep text from its new
                # connection; none of it is boot output of this reset.
                port['ignored'] = True
                continue
            if device.bytes == port['received'] or port['marker']:
                continue
            port['received'] = device.bytes
            end = device.now_off()
            text = device._since(max(port['off'], end - MAX_POLL_TEXT))
            port['off'] = end
            if port['elapsed_ms'] is None:
                port['elapsed_ms'] = elapsed
            lines = (port['carry'] + text).split('\n')
            port['carry'] = lines[-1][-512:]
            marker = boot_marker('\n'.join(lines))
            if marker:
                port['marker'], port['elapsed_ms'] = marker, elapsed
        return self.rows()

    def rows(self):
        found = [port for port in self.ports if not port.get('ignored') and port['elapsed_ms'] is not None]
        found.sort(key=lambda port: (not port['marker'], port['elapsed_ms']))
        return [dict(port['port'], marker=port['marker'], elapsed_ms=port['elapsed_ms'])
                for port in found[:MAX_BOOT_OUTPUTS]]

    def stop(self):
        self.started = None


def echo_status(consoles, selected):
    """Normalise the consoles that echoed one link nonce.

    ``selected`` None means no UART was preselected: one echo is unique.
    """
    if not consoles:
        return 'none'
    if len(consoles) > 1:
        return 'ambiguous'
    return 'unique' if selected is None or consoles[0] is selected else 'other'


def raise_registry_failure(error):
    """Keep a failed serial lease's registry loss on the task settlement path."""
    if isinstance(error, RegistryUnavailable):
        raise error
    if isinstance(error, TransactionError) and isinstance(error.__cause__, RegistryUnavailable):
        # Keep the lease exception and its original cause for investigation.
        raise RegistryUnavailable() from error


class WiringEvidence:
    """Evidence for the Go wiring classifier (see wiring_diagnosis.go).

    ``mode`` is identity, pair-only or verify. ``any_uart`` means no UART was
    preselected: the UART that uniquely echoes the link nonce is the target,
    so the evidence has no ``uart`` until that echo; a verification always
    starts this way.
    """

    def __init__(self, mode='identity', *, any_uart=False):
        self.document = {'version': VERSION, 'mode': mode}
        if any_uart or mode == 'verify':
            self.document['any_uart'] = True

    def controller(self, *, present, provider='', key='', connection_id='', identity='', transport=''):
        self.document['controller'] = {
            'provider': _text(provider, MAX_IDENTIFIER), 'key': _text(key, MAX_IDENTIFIER),
            'connection_id': _text(connection_id, MAX_IDENTIFIER), 'identity': _text(identity, MAX_IDENTIFIER),
            'present': bool(present), 'transport': transport if transport in ('serial', 'home-assistant') else ''}

    def executor(self, *, available, capabilities):
        names = sorted(name for name in (capabilities or ()) if isinstance(name, str) and name)[:16]
        self.document['executor'] = {'available': bool(available), 'eeprom_identity': 'eeprom_identity' in names,
                                     'capabilities': [_text(name, 64) for name in names]}

    def uart(self, device, connection_id):
        self.document['uart'] = dict(_port(device), connection_id=_text(connection_id, MAX_IDENTIFIER),
                                     collecting=getattr(device, 'fd', None) is not None)

    def control(self, receipt, *, issued):
        result = ('acknowledged' if receipt.get('acknowledged') else
                  'not-acknowledged' if issued or receipt.get('serial_written') else 'not-sent')
        self.document['control'] = {'result': result, 'serial_written': receipt.get('serial_written') is True}

    def send_failure(self, error, receipt, *, issued, code=''):
        """Record only a failure inside send; return the slot failure code.

        A specific earlier refusal (e.g. prior-board-busy) takes precedence.
        Cancellation and loss of the journal are never dispatch evidence.
        """
        if task_cancelled(error):
            raise error
        raise_registry_failure(error)
        if (code and code not in ('ok', 'ready', 'ready-pair-only', 'unknown')
                and not (issued or receipt.get('serial_written') or receipt.get('acknowledged'))):
            return code
        self.control(receipt, issued=issued)
        self.error(str(error))
        controller = self.document['controller']
        if receipt.get('transport'):
            controller['transport'] = receipt['transport']
        if self.document['control']['result'] != 'not-sent':
            return '' if receipt.get('acknowledged') else 'controller-not-acknowledged'
        if isinstance(error, ControllerUnreachable):
            controller['present'] = False
            return 'controller-offline'
        return 'control-not-sent'

    def boot_output(self, rows):
        self.document['boot_output'] = [dict(_port(**row), marker=row['marker'] or '',
                                             elapsed_ms=max(0, min(int(row['elapsed_ms']), 600000)))
                                        for row in rows[:MAX_BOOT_OUTPUTS]]

    def new_usb(self, rows):
        self.document['new_usb'] = [{
            'target_id': _text(row.get('target_id'), MAX_IDENTIFIER),
            'target_generation': _text(row.get('target_generation'), MAX_IDENTIFIER),
            'endpoint': _text(row.get('endpoint'), MAX_PATH),
            'mode': row.get('mode') if row.get('mode') in ('bootrom', 'loader') else ('unknown' if row.get('mode') else ''),
            'serial': _text(row.get('serial'), MAX_SERIAL),
            'appeared_before_ack': row.get('appeared_before_ack') is True,
            'rejected': _text(row.get('rejected'), MAX_REASON),
        } for row in rows[-MAX_NEW_USB:]]

    def loader(self, *, prepared, mode='', reason=''):
        self.document['loader'] = {'prepared': bool(prepared),
                                   'mode': mode if mode in ('bootrom', 'loader') else '',
                                   'reason': '' if prepared else reason}

    def echo(self, *, sent, status, consoles=()):
        self.document['echo'] = {'sent': bool(sent) and status != 'not-sent', 'status': status,
                                 'consoles': [_port(device) for device in consoles][:MAX_CONSOLES]}

    def identity(self, status, serial='', reason=''):
        self.document['identity'] = {'status': status, 'serial': _text(serial, MAX_SERIAL),
                                     'source': 'eeprom' if serial else '', 'reason': _text(reason, MAX_REASON)}

    def binding(self, status):
        self.document['binding'] = {'status': status}

    def error(self, text):
        self.document['error'] = _text(text, MAX_REASON)

    def encoded(self):
        """The evidence dictionary, trimmed to the request limit, or None."""
        document = json.loads(json.dumps(self.document))
        for _ in range(MAX_BOOT_OUTPUTS + MAX_CONSOLES + 1):
            if len(json.dumps(document, ensure_ascii=False).encode()) <= MAX_EVIDENCE_BYTES:
                return document
            # Long by-path names are the only large fields; drop them first.
            for row in [document.get('uart') or {}, *(document.get('boot_output') or ()),
                        *((document.get('echo') or {}).get('consoles') or ())]:
                row['by_path'] = ''
            if document.get('boot_output'):
                document['boot_output'].pop()
        return None


def valid_diagnosis(diagnosis):
    """Shape check of a classifier reply before it enters a task result."""
    return (isinstance(diagnosis, dict) and set(diagnosis) == _DIAGNOSIS_FIELDS
            and diagnosis['version'] == VERSION and diagnosis['code'] in CODES
            and isinstance(diagnosis['checks'], list) and len(diagnosis['checks']) == 8
            and len(json.dumps(diagnosis, ensure_ascii=False).encode()) <= MAX_DIAGNOSIS_BYTES)


def classify(owner, evidence, *, propagate_errors=False):
    """Return the Go owner's diagnosis for ``evidence``, or None.

    None means no diagnosis: no Go owner (Python registry mode), evidence
    too large, or an error or unknown reply from the owner.
    """
    method = getattr(owner, 'wiring_diagnosis', None) if getattr(owner, 'supports_board', False) is True else None
    document = evidence.encoded()
    if method is None or document is None:
        return None
    try:
        diagnosis = method('classify', evidence=document)
    except TaskError:
        if propagate_errors:
            raise
        return None
    return diagnosis if valid_diagnosis(diagnosis) else None


def control_result(receipt):
    """The control_result the Go journal expects next to this receipt."""
    return 'acknowledged' if receipt.get('acknowledged') else 'written' if receipt.get('serial_written') else ''


def record_diagnosis(context, owner, evidence, receipt):
    """Classify ``evidence`` and store it as the task result's ``diagnosis``.

    Used on the success and failure paths. It never raises: a diagnosis that
    cannot be classified or stored is skipped, so it never changes whether
    the identification succeeds.
    """
    diagnosis = classify(owner, evidence)
    if diagnosis is None:
        return None
    try:
        context.store.update(context.id, result={'control': receipt, 'control_result': control_result(receipt),
                                                 'diagnosis': diagnosis})
    except TaskError:
        if propagate_errors:
            raise
        return None
    return diagnosis


def identity_status(reader, *, registry=None, target_id='', targets=(), expected_serial='', link_verified=False):
    """Normalise one EEPROM reader receipt into an identity state and reason.

    States: confirmed, empty, placeholder, unreadable, conflict, mismatch or
    not-read. Mapping a failed reader to ``unreadable`` or ``mismatch`` from
    its error text is an inference (see _EEPROM_FAILURES); a reader that
    failed after the loader link was verified is also reported unreadable.
    """
    reader = reader or {}
    if reader.get('state') != 'completed':
        error = str(reader.get('error') or '')
        for needle, status, reason in _EEPROM_FAILURES:
            if needle in error:
                return status, reason
        return ('unreadable', '') if link_verified else ('not-read', '')
    serial = (reader.get('result') or {}).get('serial')
    if not isinstance(serial, str) or not serial:
        return 'empty', ''
    if placeholder_serial(serial):
        return 'placeholder', ''
    has_conflict = getattr(registry, 'has_conflict', None)
    if (callable(has_conflict) and has_conflict(serial)) or any(
            row.get('serial') == serial and row.get('target_id') != target_id for row in targets):
        return 'conflict', ''
    if expected_serial and expected_serial != serial:
        return 'mismatch', ''
    return 'confirmed', ''
