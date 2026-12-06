"""Web device information and USB diagnostics exposed to remote callers."""
from typing import Any, Literal

from decklabctl import ClientError

from . import bounded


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

    def board_usage_history(self, device, window='hour', offset=0, limit=120, token=None):
        bounded(offset, 0, 2 ** 31 - 1, 'offset')
        bounded(limit, 1, 500, 'limit')
        result = self.client(token, device).get('/api/board-usage-history', range=window)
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
                                offset: int = 0, limit: int = 120) -> dict[str, Any]:
        """Read retained performance for an identified board, including offline boards. Samples are newest first: [Unix time, CPU %, memory %, disk %, optional CPU model percentages]. Usage contains the latest full measurement. Follow next_offset for older samples."""
        return call(ctx, access.board_usage_history, device=device, window=window, offset=offset, limit=limit)

    @server.tool(annotations=read_only, structured_output=True)
    def get_usb_diagnostics(view: Literal['topology', 'throughput'], ctx: Context) -> dict[str, Any]:
        """Owner only. Read the collector's physical wiring and USB buses, or sample one second of USB traffic. Join rates by path and enumeration instance. Topology may verify already available ADB bindings."""
        return owner_call(ctx, access.usb_diagnostics, view=view)
