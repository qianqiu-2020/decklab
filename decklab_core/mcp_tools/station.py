"""Owner tools for station configuration and local software maintenance."""
from typing import Any, Literal


OWNER_TOOLS = frozenset({
    'get_station_settings', 'preview_station_settings', 'save_station_settings', 'activate_station_settings',
    'check_station_update', 'get_station_update_status', 'get_desktop_component', 'get_station_diagnostics',
})


class StationAccess:
    def __init__(self, client):
        self.client = client

    def station_settings(self, target, token=None):
        return self.client(token).request('/api/settings', query={'target': target})

    def change_station_settings(self, target, action, revision, configuration=None, token=None):
        payload = {'action': action, 'revision': revision}
        if configuration is not None:
            payload['configuration'] = configuration
        return self.client(token).request('/api/settings', query={'target': target}, payload=payload)

    def check_station_update(self, token=None):
        update = self.client(token).request('/api/update-check')
        # The adapter's localhost connection does not give its caller local-browser access.
        update['local_install'] = False
        if isinstance(update.get('web_component'), dict):
            update['web_component']['can_install'] = False
        return update

    def update_status(self, token=None):
        return self.client(token).request('/api/update-status')

    def desktop_component(self, token=None):
        return self.client(token).request('/api/components/desktop', query={'status': 1})

    def diagnostics(self, token=None):
        client = self.client(token)
        report = client.request('/api/diagnostics')
        health = client.request('/healthz')
        listeners = health.get('listeners') or {}
        https = listeners.get('https') or {}
        return {**report, 'web': {
            'version': health.get('version'),
            'backend_transport': health.get('backend_transport'),
            'listeners': {
                'http_port': listeners.get('http_port'),
                'https': {key: https[key] for key in ('state', 'port', 'certificate', 'phase') if key in https},
            },
        }}


def register_station_tools(server, access, Context, read_only, write, owner_call):
    """Expose station maintenance through the same HTTP routes as the Web."""
    @server.tool(annotations=read_only, structured_output=True)
    def get_station_settings(ctx: Context, target: Literal['web', 'backend'] = 'web') -> dict[str, Any]:
        """Owner only. Read current workstation settings, field definitions, and saved and active revisions. The backend target is for split stations. Secret values are redacted."""
        return owner_call(ctx, access.station_settings, target=target)

    @server.tool(annotations=read_only, structured_output=True)
    def preview_station_settings(revision: str, configuration: dict[str, Any], ctx: Context,
                                 target: Literal['web', 'backend'] = 'web') -> dict[str, Any]:
        """Owner only. Validate a patch with version=1 and environment and/or documents from get_station_settings. Returns changed fields without saving. Omitted and redacted values are preserved."""
        return owner_call(ctx, access.change_station_settings, target=target, action='preview',
                          revision=revision, configuration=configuration)

    @server.tool(annotations=write, structured_output=True)
    def save_station_settings(revision: str, configuration: dict[str, Any], ctx: Context,
                              target: Literal['web', 'backend'] = 'web') -> dict[str, Any]:
        """Owner only. Save a reviewed patch against the revision from the same target. Returns the new saved revision. Review activation status before applying changes."""
        return owner_call(ctx, access.change_station_settings, target=target, action='save',
                          revision=revision, configuration=configuration)

    @server.tool(annotations=write, structured_output=True)
    def activate_station_settings(revision: str, ctx: Context,
                                  target: Literal['web', 'backend'] = 'web') -> dict[str, Any]:
        """Owner only. Apply a saved revision when restart_available is true. This can restart services and change access. If the response is lost, inspect active_revision and activation before retrying."""
        return owner_call(ctx, access.change_station_settings, target=target, action='activate', revision=revision)

    @server.tool(annotations=read_only, structured_output=True)
    def check_station_update(ctx: Context) -> dict[str, Any]:
        """Owner only. Check the configured release channel for this station's version, release notes and package metadata. Installation is handled from the station's local update interface."""
        return owner_call(ctx, access.check_station_update)

    @server.tool(annotations=read_only, structured_output=True)
    def get_station_update_status(ctx: Context) -> dict[str, Any]:
        """Owner only. Read the running Web and package versions, install or rollback progress, and the retained Web rollback version. Uses local state, including during a release-channel outage. Start updates from the station's local Web page."""
        return owner_call(ctx, access.update_status)

    @server.tool(annotations=read_only, structured_output=True)
    def get_desktop_component(ctx: Context) -> dict[str, Any]:
        """Check whether the same-version desktop component needs to be installed on this workstation. Start installation in the station's local Web page."""
        return owner_call(ctx, access.desktop_component)

    @server.tool(annotations=read_only, structured_output=True)
    def get_station_diagnostics(ctx: Context) -> dict[str, Any]:
        """Owner only. Read Web version, listener and backend connection status, plus the sanitized collector report with uptime, logging, disk usage and board status."""
        return owner_call(ctx, access.diagnostics)
