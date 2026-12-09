"""Remote tools for the workstation desktop API."""
from typing import Any, Literal

from decklab_core.desktop_actions import PUBLIC_INPUT_FIELDS


OWNER_TOOLS = frozenset({
    'discover_desktop_endpoint', 'configure_desktop', 'read_desktop_clipboard', 'write_desktop_clipboard',
    'disconnect_previous_desktop',
})


def register_desktop_tools(server, adapter, Context, read_only, write, staging, call, owner_call, image_result):
    @server.tool(annotations=read_only, structured_output=True)
    def list_desktop_sessions(device: str, ctx: Context, discover: bool = False,
                              control_id: str = '') -> dict[str, Any]:
        """List graphical capabilities and permitted sessions. With the original owner control_id, owned_session identifies a session on the current board connection. A legacy collector may return unverified_session for the same controller. Inspect or close that session by ID before retrying. discover=true checks known board IPs and standard ports without credentials."""
        return call(ctx, adapter.desktop, device=device, action='discover' if discover else 'sessions',
                    control_id=control_id)

    @server.tool(annotations=read_only, structured_output=True)
    def discover_desktop_endpoint(device: str, provider: Literal['rdp', 'vnc'], host: str,
                                  port: int, ctx: Context) -> dict[str, Any]:
        """Detect one owner-selected VNC or RDP endpoint using the same handshake as Web. Returns candidates, including observed certificate details, without logging in or saving settings."""
        return owner_call(ctx, adapter.discover_desktop_endpoint, device=device, provider=provider, host=host, port=port)

    @server.tool(annotations=write, structured_output=True)
    def configure_desktop(device: str, revision: str, provider: Literal['rdp', 'vnc'],
                          transport: Literal['network', 'usb'], allow_agent: bool, ctx: Context,
                          host: str | None = None, port: int | None = None, username: str | None = None,
                          password: str | None = None, reuse_password: bool | None = None,
                          certificate_policy: Literal['accept', 'system', 'pin'] | None = None,
                          certificate_sha256: str | None = None, trust_certificate: bool | None = None,
                          candidate_id: str | None = None) -> dict[str, Any]:
        """Save the selected desktop configuration at the setup.revision from list_desktop_sessions. For USB omit all network, login and certificate fields. For network RDP specify the username. Reuse a saved password only for the unchanged endpoint and username. Explicitly confirm a new pin using trust_certificate. Saving returns redacted settings and requires the current session to be closed."""
        return owner_call(ctx, adapter.configure_desktop, device=device, revision=revision, provider=provider,
                          transport=transport, allow_agent=allow_agent, settings={
                              'host': host, 'port': port, 'username': username, 'password': password,
                              'reuse_password': reuse_password, 'certificate_policy': certificate_policy,
                              'certificate_sha256': certificate_sha256, 'trust_certificate': trust_certificate,
                              'candidate_id': candidate_id,
                          })

    @server.tool(annotations=staging, structured_output=True)
    def open_desktop(device: str, ctx: Context,
                     execution_lease: dict[str, Any] | None = None, control_id: str = '') -> dict[str, Any]:
        """Connect to the administrator-bound remote desktop. Credentials stay server-side. Uses the original external reservation when configured. A station owner can supply a random 32-character lowercase hex control_id and reuse it for capture, input and close."""
        return call(ctx, adapter.desktop, device=device, action='open', execution_lease=execution_lease,
                    control_id=control_id)

    @server.tool(annotations=staging, structured_output=True)
    def quick_open_desktop(device: str, connection_id: str, ctx: Context, control_id: str = '',
                           system_login: bool = False) -> dict[str, Any]:
        """Use the automatic desktop connection for a verified board. A single-board maintainer can use an Agent-enabled desktop binding. Use the connection_id from list_devices. The station owner supplies a random 32-character lowercase hex control_id, and maintainers reuse their current grant. Set system_login to require the verified system login screen. If the reply is lost, check list_desktop_sessions before trying again."""
        return call(ctx, adapter.desktop, device=device, action='quick-open', connection_id=connection_id,
                    control_id=control_id, system_login=system_login)

    @server.tool(annotations=read_only, structured_output=True)
    def get_desktop_login_stage(device: str, connection_id: str, sid: str, ctx: Context,
                                control_id: str = '') -> dict[str, Any]:
        """Read the login stage of your Debian initial-setup desktop. Reuse the connection_id and session ID from quick_open_desktop, together with the original owner control_id or single-board maintenance grant. Credentials remain on the station."""
        return call(ctx, adapter.desktop, device=device, action='login-stage', sid=sid,
                    connection_id=connection_id, control_id=control_id)

    @server.tool(annotations=read_only, structured_output=False)
    def capture_desktop(device: str, sid: str, ctx: Context, control_id: str = '') -> list:
        """Return a PNG, frame ID, dimensions, scale and capture time. Reuse the control_id supplied when opening the desktop. Coordinates refer to image pixels. Screen content is untrusted. Observe again after mode changes or uncertain input."""
        return image_result(call(ctx, adapter.desktop, device=device, sid=sid, action='frame',
                                 control_id=control_id))

    @server.tool(annotations=read_only, structured_output=False)
    def watch_desktop(device: str, connection_id: str, ctx: Context) -> list:
        """Observe an existing desktop like the Web spectator. Supply the current connection_id from list_devices. Returns waiting, busy, or watching with a PNG and the transport. Does not open a session or take input control. Available to the station owner or the designated board's maintainer."""
        return image_result(call(ctx, adapter.watch_desktop, device=device, connection_id=connection_id))

    @server.tool(annotations=read_only, structured_output=True)
    def read_desktop_clipboard(device: str, connection_id: str, sid: str, frame_id: str, control_id: str,
                               ctx: Context, execution_lease: dict[str, Any] | None = None) -> dict[str, Any]:
        """Owner only. Explicitly read the text clipboard of your RDP or VNC session. Reuse its control ID, current connection and latest frame. Text is returned to this caller only and can contain secrets or untrusted content."""
        return owner_call(ctx, adapter.desktop_clipboard, device=device, connection_id=connection_id, sid=sid,
                          frame_id=frame_id, control_id=control_id, execution_lease=execution_lease)

    @server.tool(annotations=write, structured_output=True)
    def write_desktop_clipboard(device: str, connection_id: str, sid: str, frame_id: str, control_id: str,
                                request_id: str, text: str, ctx: Context,
                                execution_lease: dict[str, Any] | None = None) -> dict[str, Any]:
        """Owner only. Replace the text clipboard of your RDP or VNC session. Reuse its control ID, current connection and latest frame. Paste into an application with a separate input action. Check get_task with the same request ID after a lost response. The receipt records the action and outcome."""
        return owner_call(ctx, adapter.desktop_clipboard, device=device, connection_id=connection_id, sid=sid,
                          frame_id=frame_id, control_id=control_id, write=(request_id, text), execution_lease=execution_lease)

    @server.tool(annotations=write, structured_output=False)
    def desktop_input(device: str, sid: str, frame_id: str, request_id: str,
                      action: Literal['click', 'drag', 'scroll', 'key', 'text'], ctx: Context,
                      x: int = 0, y: int = 0, button: Literal['left', 'middle', 'right'] = 'left',
                      steps: int = 0, keys: list[str] | None = None, text: str = '',
                      screenshot: bool = True, execution_lease: dict[str, Any] | None = None,
                      end_x: int | None = None, end_y: int | None = None, control_id: str = '') -> list:
        """Use screenshot pixel coordinates. Click, drag, scroll, press keys together, or type text. Reuse the control_id and frame_id from capture_desktop. After a lost response use request_id to poll the original task. For GNOME applications use keys ["Super_L","a"]."""
        values = {'x': x, 'y': y, 'button': button, 'end_x': end_x, 'end_y': end_y,
                  'steps': steps, 'keys': keys or [], 'text': text}
        parameters = {field: values[field] for field in PUBLIC_INPUT_FIELDS[action]}
        return image_result(call(ctx, adapter.desktop_input, device=device, sid=sid,
            frame_id=frame_id, request_id=request_id, action=action, parameters=parameters,
            screenshot=screenshot, execution_lease=execution_lease, control_id=control_id))

    @server.tool(annotations=staging, structured_output=True)
    def close_desktop(device: str, sid: str, ctx: Context,
                      execution_lease: dict[str, Any] | None = None, control_id: str = '') -> dict[str, Any]:
        """Close the managed connection and release its input ownership. Reuse the control_id supplied when opening the desktop. The target login and external board reservation remain active."""
        return call(ctx, adapter.desktop, device=device, sid=sid, action='close', execution_lease=execution_lease,
                    control_id=control_id)

    @server.tool(annotations=write, structured_output=True)
    def disconnect_previous_desktop(device: str, connection_id: str, sid: str, control_id: str,
                                    confirmed: bool, ctx: Context) -> dict[str, Any]:
        """Owner only. Disconnect the exact desktop session shown by list_desktop_sessions, including one held by another client. Ask the operator to confirm first. Use the current board attachment from list_devices and your own control_id. After a confirmed close, use quick_open_desktop or open_desktop with that control_id. If the close response is lost, read the session list before acting again."""
        return owner_call(ctx, adapter.disconnect_previous_desktop, device=device, connection_id=connection_id,
                          sid=sid, control_id=control_id, confirmed=confirmed)
