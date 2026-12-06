"""Web device information and USB diagnostics exposed to remote callers."""
from typing import Any, Literal

from decklabctl import ClientError, SubmissionUnconfirmed
from decklab_core.storage import IdentityError, validate_conflict_reason
from decklab_core.tasks import TASK_ID

from . import bounded

OWNER_TOOLS = frozenset({'get_usb_diagnostics', 'confirm_device_archive_association'})


class BoardInformation:
    def __init__(self, client):
        self.client = client

    def hardware(self, device, connection_id='', token=None):
        client = self.client(token, device, connection_id=connection_id)
        result = client.get('/api/hardware')
        if client.connection_id:
            result['connection_id'] = client.connection_id
        return result

    def verify_adb_wiring(self, device, connection_id, token=None):
        if not connection_id:
            raise ClientError('Use the current connection_id returned by list_devices')
        client = self.client(token, device, connection_id=connection_id)
        if not client.serial:
            raise ClientError('ADB wiring verification requires an identified board')
        reply = client.get('/api/hardware', adb_binding=1)
        binding = reply.get('adb_binding')
        if (not isinstance(binding, dict) or binding.get('serial') != client.serial
                or binding.get('connection_id') != connection_id or not binding.get('usb_port')):
            raise ClientError('ADB wiring receipt does not match the selected board attachment', code='stale')
        return reply

    def serial_capture_events(self, device, connection_id='', token=None):
        return self.client(token, device, connection_id=connection_id).get('/api/activity', capture=1)

    def board_usage_history(self, device, window='hour', offset=0, limit=120, token=None, *, end=None):
        bounded(offset, 0, 2 ** 31 - 1, 'offset')
        bounded(limit, 1, 500, 'limit')
        query = {'range': window}
        if end is not None:
            query['end'] = end
        result = self.client(token, device).get('/api/board-usage-history', **query)
        usage = dict(result['usage'])
        trend = usage.pop('trend', [])
        # Page newest first to expose the most useful data without a week of
        # samples in every tool response. The server returns chronological rows.
        rows = trend[::-1][offset:offset + limit]
        end = offset + len(rows)
        return dict(result, usage=usage, samples=rows, total=len(trend),
                    offset=offset, next_offset=end if end < len(trend) else None)

    def usb_diagnostics(self, view, token=None):
        route = '/api/usb-topology' if view == 'topology' else '/api/usb-throughput'
        return self.client(token).request(route)

    def confirm_archive_association(self, device, connection_id, task_id, serial, request_id, confirmed, reason,
                                    token=None):
        if confirmed is not True or not connection_id or not serial or not TASK_ID.fullmatch(task_id):
            raise ClientError('Confirm the archive identity and supply the original identify task and connection')
        try:
            reason = validate_conflict_reason(reason)
        except IdentityError as error:
            raise ClientError(str(error)) from error
        client = self.client(token, device, connection_id=connection_id, writing=True)
        if client.serial:
            raise ClientError('Archive association requires a pending serial connection')
        task = client.get('/api/task', id=task_id)['task']
        result = task.get('result') or {}
        offer = result.get('identity_confirmation') or {}
        if (task.get('id') != task_id or task.get('kind') != 'identify' or task.get('actor') != 'web'
                or task.get('state') != 'failed' or result.get('code') != 'identity-confirmation-required'
                or offer.get('connection_id') != connection_id or offer.get('serial') != serial or not offer.get('nonce')):
            raise ClientError('The original identify task does not offer this archive on this connection',
                              status=409, code='stale-identity-offer')
        submitted = client.submit_task('identify', request_id, connection_id=connection_id,
                                       association={'nonce': offer['nonce'], 'serial': serial, 'reason': reason})
        receipt = submitted['task']
        targets = receipt.get('targets')
        if (receipt.get('kind') != 'identify' or receipt.get('actor') != 'web' or not isinstance(targets, list)
                or len(targets) != 1 or not isinstance(targets[0], dict) or targets[0].get('connection_id') != connection_id):
            raise SubmissionUnconfirmed(request_id, 'the returned task does not match the reviewed attachment',
                                        receipt.get('id'))
        return submitted


def register_board_information_tools(server, access, Context, read_only, write, call, owner_call):
    @server.tool(annotations=read_only, structured_output=True)
    def hardware_actions(device: str, ctx: Context, connection_id: str = '') -> dict[str, Any]:
        """Read board control actions, configured routes, wiring revision and the latest stored management observation. Pass connection_id from list_devices to check the same attachment before starting a task. Does not trigger hardware calls."""
        return call(ctx, access.hardware, device=device, connection_id=connection_id)

    @server.tool(annotations=write, structured_output=True)
    def verify_adb_wiring(device: str, connection_id: str, ctx: Context) -> dict[str, Any]:
        """Verify and record the current USB ADB port, like Verify ADB in Web device information. Requires the current attachment from list_devices and the owner credential or a grant for that identified board. Returns the physical USB port and observed boot ID."""
        return call(ctx, access.verify_adb_wiring, device=device, connection_id=connection_id)

    @server.tool(annotations=read_only, structured_output=True)
    def get_serial_capture_events(device: str, ctx: Context, connection_id: str = '') -> dict[str, Any]:
        """Read serial capture starts, stops and archive failures from Web Device Diagnostics. Pass the current connection_id to verify the attachment. With board access the timeline includes older captures of that board. A connection grant sees only its live attachment."""
        return call(ctx, access.serial_capture_events, device=device, connection_id=connection_id)

    @server.tool(annotations=read_only, structured_output=True)
    def get_board_usage_history(device: str, ctx: Context, window: Literal['hour', 'day', 'week'] = 'hour',
                                offset: int = 0, limit: int = 120, end: float | None = None) -> dict[str, Any]:
        """Read retained performance for an identified board, including offline boards. Samples are newest first: [Unix time, CPU %, memory %, disk %, optional CPU model percentages]. Usage contains the newest measurement in the selected range. For older pages, pass the same window, the response's end and its next_offset. Omit end to read a fresh range."""
        return call(ctx, access.board_usage_history, device=device, window=window, offset=offset, limit=limit, end=end)

    @server.tool(annotations=read_only, structured_output=True)
    def get_usb_diagnostics(view: Literal['topology', 'throughput'], ctx: Context) -> dict[str, Any]:
        """Owner only. Read the collector's physical wiring and USB buses, or sample one second of USB traffic. Join rates by path and enumeration instance. Topology may verify already available ADB bindings."""
        return owner_call(ctx, access.usb_diagnostics, view=view)

    @server.tool(annotations=write, structured_output=True)
    def confirm_device_archive_association(device: str, connection_id: str, task_id: str, serial: str,
                                           request_id: str, confirmed: bool, reason: str, ctx: Context) -> dict[str, Any]:
        """Owner only. After a human verifies that the physical board owns the historical archive and duplicate boards have distinct serials, confirm the association offered by a failed identify task. Pass the pending device key and original connection, that task's ID, the reviewed archive serial, and the operator's reason. Supply a new request_id, then use get_task with that ID for the result. The collector rechecks the serial and any live conflict before associating logs."""
        return owner_call(ctx, access.confirm_archive_association, device=device, connection_id=connection_id,
                          task_id=task_id, serial=serial, request_id=request_id, confirmed=confirmed, reason=reason)
