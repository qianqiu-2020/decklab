"""Shared terminal commands and observation published through remote MCP."""
import base64
import re
import secrets
import time
from typing import Any, Literal

from decklabctl import ClientError, OUTPUT_LIMIT, frame_command, parse_frame
from decklab_core.tasks import TASK_ID
from decklab_core.terminal_access import InvalidTerminalOutput, TerminalAccess, terminal_channel

from . import bounded


COMMAND_RECEIPTS = {'serial-command': 'serial_receipt', 'adb-command': 'adb_receipt', 'ssh-command': 'ssh_receipt'}


def run_shared_command(sid, command, deadline, read, send, *, transport_errors=()):
    """Frame one command in an existing shell and read its receipt from that session."""
    result = {'sid': sid, 'channel': terminal_channel(sid), 'outcome': 'not-issued'}
    errors = (ClientError, OSError, ValueError, KeyError, TypeError, *transport_errors)
    try:
        nonce = secrets.token_hex(12)
        framed = frame_command(command, nonce)
        head = read(2**63 - 1)
        off = head['off']
        if head.get('alive') is not True or type(off) is not int or not 0 <= off < 2**63 - 1:
            raise InvalidTerminalOutput('终端已断开或输出位置无效')
        result['start_off'] = result['off'] = off
        if time.monotonic() >= deadline:
            raise TimeoutError('等待终端超时，命令未下发')
        result['outcome'] = 'unknown'
        if send(framed).get('ok') is not True:
            raise InvalidTerminalOutput('未收到终端输入回执，请查看原会话')
        captured = bytearray()
        while time.monotonic() < deadline:
            packet = read(off)
            data = base64.b64decode(packet['data_b64'], validate=True)
            if (packet.get('gap') or packet.get('start_off', off) != off
                    or type(packet.get('off')) is not int or packet['off'] != off + len(data)):
                raise InvalidTerminalOutput('命令输出有缺口，请查看原会话')
            off = result['off'] = packet['off']
            captured.extend(data)
            if len(captured) > OUTPUT_LIMIT:
                raise InvalidTerminalOutput('命令输出超过读取上限，请查看原会话')
            code, output = parse_frame(captured, nonce)
            if code is not None:
                return {**result, 'outcome': 'observed', 'exit_code': code, 'stdout': output[:8192],
                        'output_truncated': len(output) > 8192}
            if not packet.get('alive'):
                raise InvalidTerminalOutput('终端已断开，命令结果待核对')
            if not packet.get('more'):
                time.sleep(min(.15, max(0, deadline - time.monotonic())))
        raise TimeoutError('等待命令回显超时，请查看原会话')
    except errors as error:
        return {**result, 'error': str(error) or '无法读取终端，请查看原会话'}


def read_output(client, sid, offset, limit, *, mode, wait_seconds=0, **caller):
    try:
        return TerminalAccess(client.get).output(client.key, sid, offset, limit, mode=mode,
                                                 wait_seconds=wait_seconds, **caller)
    except InvalidTerminalOutput as error:
        raise ClientError(str(error), code='terminal-output-invalid') from error


def execute_in_session(client, sid, command, timeout, **caller):
    deadline = time.monotonic() + timeout
    scope = {'key': client.key, 'sid': sid, 'connection_id': client.connection_id, **caller}
    read_only = {}

    def remaining():
        duration = deadline - time.monotonic()
        if duration <= 0:
            raise TimeoutError('Terminal command deadline elapsed')
        return min(client.timeout, duration)

    def read(offset):
        packet = client.request('/api/session', query={**scope, 'off': offset, 'wait': 0,
            'window': 'page', 'max_bytes': 65536}, timeout=remaining())
        if packet.get('key') != client.key or packet.get('sid') != sid:
            raise InvalidTerminalOutput('Output belongs to a different terminal')
        if offset == 2**63 - 1 and packet.get('terminal_writable') is not True:
            read_only['terminal_access'] = 'observe'
            read_only['controller'] = (packet.get('terminal_state') or {}).get('controller')
            raise ClientError('Use the current input controller or observe this terminal')
        return packet

    result = run_shared_command(sid, command, deadline, read,
        lambda data: client.request('/api/session-send', payload={**scope, 'data': data}, timeout=remaining()))
    return {**result, **read_only, 'connection_id': client.connection_id}


def close_sessions(client, sids, **caller):
    results = []
    for sid in sids:
        try:
            reply = client.post('/api/session-close', sid=sid, connection_id=client.connection_id, **caller)
        except ClientError as error:
            if error.status is None or error.status == 408 or error.status >= 500:
                results.append({'sid': sid, 'outcome': 'unknown', 'http_status': error.status, 'code': error.code})
                break
            results.append({'sid': sid, 'outcome': 'rejected', 'http_status': error.status, 'code': error.code,
                            'error': str(error)})
        else:
            if reply.get('ok') is not True:
                results.append({'sid': sid, 'outcome': 'unknown'})
                break
            results.append({'sid': sid, 'outcome': 'closed'})
    results.extend({'sid': sid, 'outcome': 'not-issued'} for sid in sids[len(results):])
    return {'connection_id': client.connection_id, 'sessions': results}


def command_serial_page(client, task_id, offset, limit):
    if not isinstance(task_id, str) or not TASK_ID.fullmatch(task_id):
        raise ClientError('Use the original command task ID from get_task')
    bounded(limit, 1, 65536, 'limit')
    task = client.get('/api/task', id=task_id, serial=client.serial).get('task') or {}
    receipt_key = COMMAND_RECEIPTS.get(task.get('kind'))
    if task.get('id') != task_id or not receipt_key:
        raise ClientError('Use a serial, ADB or SSH command task', code='command-serial-unavailable')
    receipt = (task.get('result') or {}).get(receipt_key) or {}
    window = receipt.get('serial_window') or {}
    start = window.get('start_off')
    connection = window.get('connection_id')
    if type(start) is not int or not 0 <= start < 2 ** 63 or not connection:
        raise ClientError('This command receipt has no saved serial cursor', code='command-serial-unavailable')
    if connection != client.connection_id or not any(
            row.get('connection_id') == connection and row.get('serial') == client.serial
            for row in task.get('targets') or []):
        raise ClientError('The original capture is unavailable. Use read_task_serial_log for its archive.',
                          status=409, code='stale')
    if offset is None:
        offset = start
    bounded(offset, start, 2 ** 63 - 1, 'offset')
    result = read_output(client, 'serial', offset, limit, mode='page')
    return {**result, 'task_id': task_id, 'connection_id': connection, 'command_start_off': start}


def register_terminal_tools(server, adapter, Context, read_only, write, call):
    @server.tool(annotations=read_only, structured_output=True)
    def list_terminal_sessions(device: str, ctx: Context) -> dict[str, Any]:
        """List the live serial, ADB and SSH sessions shown in the browser, including the connection ID and current input owners. Observe one with read_terminal."""
        return call(ctx, adapter.terminal_sessions, device=device)

    @server.tool(annotations=write, structured_output=True)
    def manage_terminal_input(device: str, sid: str, action: Literal['claim', 'release'], connection_id: str,
                              observed: int | str, ctx: Context, control_id: str = '',
                              execution_lease: dict[str, Any] | None = None) -> dict[str, Any]:
        """Claim or give back shared terminal input with a station owner or single-board maintainer credential. Station owners use a random 32-character lowercase hex control_id per MCP client and pass it to read_terminal and send_input. Maintainers have one controller per grant and omit control_id. Use list_terminal_sessions first. Supply its connection_id and the observed terminal_state.control_revision for ADB or SSH, or serial_input_owner.id (empty when free) for serial. Release with the post-claim value. confirmation=observed means the original session was read after a lost claim reply. Inspect before acting when the result is unconfirmed."""
        return call(ctx, adapter.terminal_control, device=device, sid=sid, action=action, connection_id=connection_id,
                    control_id=control_id, observed=observed, execution_lease=execution_lease)

    @server.tool(annotations=read_only, structured_output=True)
    def read_terminal(device: str, ctx: Context, sid: str = 'serial', offset: int = 0,
                      limit: int = 16384, control_id: str = '', mode: Literal['tail', 'page'] = 'tail',
                      connection_id: str = '', wait_seconds: int = 0) -> dict[str, Any]:
        """Observe a shared terminal without sending input.

        Tail returns the latest text and reports truncated_bytes. Page returns consecutive bytes
        as data_b64. Continue at off, using the original connection_id. Drain more=true immediately.
        Gap means the requested bytes have left the buffer. With a nonzero cursor, wait_seconds
        (0–5) can wait for new bytes. Check get_capabilities for bounded_terminal_wait. Serial
        output includes the public input_owner when the collector supports it, or null when
        unowned. Older collectors can be queried with list_terminal_sessions. Owners can pass
        control_id to check input control.
        """
        return call(ctx, adapter.read, device=device, sid=sid, offset=offset, limit=limit, control_id=control_id,
                    mode=mode, connection_id=connection_id, wait_seconds=wait_seconds)

    @server.tool(annotations=read_only, structured_output=True)
    def read_command_serial(device: str, task_id: str, ctx: Context,
                            offset: int | None = None, limit: int = 16384,
                            connection_id: str = '') -> dict[str, Any]:
        """Read serial output from the saved cursor of a serial, ADB or SSH command task, as in the Web command receipt. Use the original task ID from get_task. To continue, pass the previous off as offset and reuse the returned connection_id. Output may include later serial activity. If gap is true or the capture was replaced, use read_task_serial_log for archived output."""
        return call(ctx, adapter.read_command_serial, device=device, task_id=task_id, offset=offset, limit=limit,
                    connection_id=connection_id)

    @server.tool(annotations=read_only, structured_output=True)
    def read_terminal_screen(device: str, connection_id: str, ctx: Context,
                             sid: str = 'serial', control_id: str = '') -> dict[str, Any]:
        """Read the current serial, SSH or ADB screen and input ownership as seen in Web. Pass the original connection_id and listed session. Replay terminal_snapshot.data and pending as base64-encoded VT terminal bytes using its geometry. An unavailable screen can still have raw output in read_terminal. Reading does not take control or send input."""
        return call(ctx, adapter.read_terminal_screen, device=device, sid=sid, connection_id=connection_id,
                    control_id=control_id)

    @server.tool(annotations=write, structured_output=True)
    def resize_terminal(device: str, sid: str, connection_id: str, cols: int, rows: int, ctx: Context,
                        control_id: str = '', observed_off: int | None = None,
                        execution_lease: dict[str, Any] | None = None) -> dict[str, Any]:
        """Resize a shared terminal through the same operation as the Web. Use the current input controller's control_id. For serial, use the observed idle shell output offset. A skipped response leaves the current size in place."""
        return call(ctx, adapter.resize_terminal, device=device, sid=sid, connection_id=connection_id,
                    cols=cols, rows=rows, control_id=control_id, observed_off=observed_off,
                    execution_lease=execution_lease)

    @server.tool(annotations=write, structured_output=True)
    def send_input(device: str, data: str, ctx: Context, sid: str = 'serial', enter: bool = False,
                   connection_id: str = '', execution_lease: dict[str, Any] | None = None,
                   control_id: str = '') -> dict[str, Any]:
        """Send literal terminal input. For unidentified devices supply the current connection_id. After a handoff supply the original connection_id and the same control_id. enter appends CR."""
        return call(ctx, adapter.send, device=device, data=data, sid=sid, enter=enter,
                    connection_id=connection_id, execution_lease=execution_lease, control_id=control_id)

    @server.tool(annotations=write, structured_output=True)
    def execute_command(device: str, command: str, ctx: Context, timeout: float = 60,
                        connection_id: str = '', execution_lease: dict[str, Any] | None = None) -> dict[str, Any]:
        """Run a POSIX-shell command over SSH with exit/completion status. Opening SSH may probe device metadata but never changes root passwords or sshd policy."""
        return call(ctx, adapter.command, device=device, command=command, timeout=timeout,
                    connection_id=connection_id, execution_lease=execution_lease)

    @server.tool(annotations=write, structured_output=True)
    def execute_adb_command(device: str, command: str, request_id: str, ctx: Context, timeout: int = 60,
                            connection_id: str = '', execution_lease: dict[str, Any] | None = None) -> dict[str, Any]:
        """Run one audited USB ADB command. On a direct workstation, claim_board first. A center allocation uses its managed lease. Use the current connection_id and a unique request_id. Check get_task by request_id for output and confirmed exit, including after a lost reply. Do not resubmit. After completion release_board only for your own claim."""
        return call(ctx, adapter.adb_command, device=device, command=command, request_id=request_id,
                    timeout=timeout, connection_id=connection_id, execution_lease=execution_lease)

    @server.tool(annotations=write, structured_output=True)
    def execute_terminal_command(device: str, sid: str, connection_id: str, command: str, ctx: Context,
                                 control_id: str = '', timeout: int = 30,
                                 execution_lease: dict[str, Any] | None = None) -> dict[str, Any]:
        """Run one POSIX shell command inside the existing ADB or SSH tab that a person can watch. Use the listed session and connection, and the same control_id used for an owner session. Verify the shell is ready. No new session is opened and control is never taken automatically. A verified frame returns its exit code and byte range. If outcome is unknown, read the original session from start_off before any retry."""
        return call(ctx, adapter.execute_terminal_command, device=device, sid=sid, connection_id=connection_id,
                    command=command, control_id=control_id, timeout=timeout, execution_lease=execution_lease)

    @server.tool(annotations=read_only, structured_output=True)
    def get_activity(device: str, ctx: Context, session_offset: int = 0, event_offset: int = 0,
                     limit: int = 20, session_kind: Literal['', 'adb', 'ssh'] = '',
                     connection_id: str = '') -> dict[str, Any]:
        """Read persisted sessions and operation events with independent cursors. Use session_kind to filter sessions to ADB or SSH, as in Web history. Supply the original connection_id to restrict the lookup to that attachment."""
        return call(ctx, adapter.activity, device=device, session_offset=session_offset,
                    event_offset=event_offset, limit=limit, session_kind=session_kind, connection_id=connection_id)

    @server.tool(annotations=write, structured_output=True)
    def close_ssh(device: str, sid: str, ctx: Context, connection_id: str = '',
                  execution_lease: dict[str, Any] | None = None, control_id: str = '') -> dict[str, Any]:
        """Close this grant's SSH or USB ADB session; never closes the collector's serial port."""
        return call(ctx, adapter.session_close, device=device, sid=sid, connection_id=connection_id,
                    execution_lease=execution_lease, control_id=control_id)

    @server.tool(annotations=write, structured_output=True)
    def close_adb(device: str, sid: str, ctx: Context, connection_id: str = '',
                  execution_lease: dict[str, Any] | None = None, control_id: str = '') -> dict[str, Any]:
        """Close an interactive USB shell opened by start_task(adb-connect)."""
        if not re.fullmatch(r'adb[0-9a-f]+', sid):
            raise ClientError('sid must identify an ADB session')
        return call(ctx, adapter.session_close, device=device, sid=sid, connection_id=connection_id,
                    execution_lease=execution_lease, control_id=control_id)

    @server.tool(annotations=write, structured_output=True)
    def close_terminal_sessions(device: str, connection_id: str, sids: list[str], ctx: Context,
                                execution_lease: dict[str, Any] | None = None,
                                control_id: str = '') -> dict[str, Any]:
        """Close selected ADB and SSH sessions in one call, as in the workbench's close-all action. Use the exact connection and session IDs returned by list_terminal_sessions. Each retains its original input-owner check. An unknown result stops the batch; inspect the original sessions before making any further close request. The serial capture and archives remain available."""
        return call(ctx, adapter.close_terminal_sessions, device=device, connection_id=connection_id, sids=sids,
                    execution_lease=execution_lease, control_id=control_id)
