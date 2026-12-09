"""Workbench access, station configuration and software maintenance tools."""
from typing import Any, Literal

from decklabctl import ClientError


OWNER_TOOLS = frozenset({
    'get_station_settings', 'preview_station_settings', 'save_station_settings', 'activate_station_settings',
    'export_station_settings', 'get_device_preferences', 'change_device_preferences',
    'check_station_update', 'get_station_update_status', 'get_desktop_component', 'get_station_diagnostics',
    'list_board_control_plugins', 'install_board_control_plugin',
})


class StationAccess:
    def __init__(self, client):
        self.client = client

    def workbench_access(self, token=None):
        access = self.client(token).request('/api/access')
        # Return version and UI permissions. The Web response also carries listener addresses,
        # local update receipts, and other fields that remote clients do not need.
        fields = {
            'station_settings': 'settings_enabled',
            'agent_grant_management': 'agent_share_enabled',
            'usb_topology': 'usb_topology_enabled',
            'desktop_sidebar_preview': 'desktop_preview_enabled',
            'board_recovery': 'board_recovery_authorized',
        }
        actions = {name: access[field] for name, field in fields.items() if field in access}
        if 'open_access' in access or 'share_enabled' in access:
            actions['web_sharing'] = bool(access.get('open_access') or access.get('share_enabled'))
        return {
            'version': access.get('version'),
            'package_version': access.get('package_version') or access.get('version'),
            'web_component_version': access.get('web_component_version'),
            'grant_scope': access.get('grant_scope'),
            'grant_expires': access.get('grant_expires'),
            'fleet_allocation_id': access.get('fleet_allocation_id'),
            'workbench_actions': actions,
        }

    def station_settings(self, target, token=None):
        return self.client(token).request('/api/settings', query={'target': target})

    def change_station_settings(self, target, action, revision, configuration=None, token=None):
        payload = {'action': action, 'revision': revision}
        if configuration is not None:
            payload['configuration'] = configuration
        return self.client(token).request('/api/settings', query={'target': target}, payload=payload)

    def device_preferences(self, token=None):
        return self.client(token).request('/api/device-preferences')

    def change_device_preferences(self, action, revision, configuration, token=None):
        if action not in ('preview', 'save'):
            raise ClientError('Choose preview or save for device preferences')
        return self.client(token).request('/api/device-preferences',
                                          payload={'action': action, 'revision': revision,
                                                   'configuration': configuration})

    def export_station_settings(self, target, include_preferences=False, token=None):
        client = self.client(token)
        settings = client.request('/api/settings', query={'target': target},
                                  payload={'action': 'export', 'include_secrets': False})
        pack = {'format': 'decklab-settings', 'version': 1, 'configuration': settings['configuration']}
        if include_preferences:
            pack['preferences'] = client.request('/api/device-preferences')['configuration']
        return pack

    def check_station_update(self, token=None):
        update = self.client(token).request('/api/update-check')
        # The adapter's localhost connection does not give its caller local-browser access.
        update['local_install'] = False
        if isinstance(update.get('web_component'), dict):
            update['web_component']['can_install'] = False
        return update

    def update_status(self, token=None):
        return self.client(token).request('/api/update-status')

    def desktop_component(self, include_package=False, token=None):
        query = None if include_package else {'status': 1}
        result = self.client(token).request('/api/components/desktop', query=query)
        if 'local_install' in result:
            result['local_install'] = False
        return result

    def board_control_plugins(self, token=None):
        return self.client(token).request('/api/plugins/board-control')

    def install_board_control_plugin(self, plugin_id, token=None):
        return self.client(token).request('/api/plugins/board-control', payload={'id': plugin_id}, exact_payload=True)

    def diagnostics(self, token=None):
        client = self.client(token)
        errors = {}

        def read(name, path):
            try:
                return client.request(path, timeout=min(client.timeout, 5))
            except ClientError as error:
                if error.status in (401, 403):
                    raise
                errors[name] = {'http_status': error.status}
                return {}

        health = read('web', '/healthz')
        listeners = health.get('listeners') or {}
        https = listeners.get('https') or {}
        web = {
            'version': health.get('version'), 'backend_transport': health.get('backend_transport'),
            'listeners': {
                'http_port': listeners.get('http_port'),
                'https': {key: https[key] for key in ('state', 'port', 'certificate', 'phase') if key in https},
            },
        } if 'web' not in errors else {}
        collector = read('collector', '/api/health')
        collector_health = {key: collector[key] for key in (
            'version', 'started', 'uptime', 'registry_owner', 'online', 'pending', 'offline', 'logging_ok'
        ) if key in collector}
        if isinstance(collector.get('storage'), dict):
            collector_health['storage'] = {key: collector['storage'][key]
                                           for key in ('free', 'total') if key in collector['storage']}
        if isinstance(collector.get('log_errors'), list):
            collector_health['log_error_count'] = len(collector['log_errors'])
        report = read('summary', '/api/diagnostics')
        return {**report, 'web': web, 'collector_health': collector_health, 'read_errors': errors}


def register_station_tools(server, access, Context, read_only, write, call, owner_call):
    """Expose station maintenance through the same HTTP routes as the Web."""
    @server.tool(annotations=read_only, structured_output=True)
    def get_workbench_access(ctx: Context) -> dict[str, Any]:
        """Read the installed and running versions, grant expiry and allowed Web actions. When fleet_allocation_id is set, use the existing lease directly without claim_board and renew or release from the center. Use tools/list and list_devices to discover available access."""
        return call(ctx, access.workbench_access)

    @server.tool(annotations=read_only, structured_output=True)
    def get_station_settings(ctx: Context, target: Literal['web', 'backend'] = 'web') -> dict[str, Any]:
        """Owner only. Read current workstation settings, field definitions, and saved and active revisions. The backend target is for split stations. Secret values are redacted."""
        return owner_call(ctx, access.station_settings, target=target)

    @server.tool(annotations=read_only, structured_output=True)
    def export_station_settings(ctx: Context, target: Literal['web', 'backend'] = 'web',
                                include_preferences: bool = False) -> dict[str, Any]:
        """Owner only. Export a redacted configuration pack that Web can import. Optionally include the collector's board labels and port probe preferences. Review custom commands before sharing. Web also offers local browser preferences and a private backup."""
        return owner_call(ctx, access.export_station_settings, target=target,
                          include_preferences=include_preferences)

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
    def get_device_preferences(ctx: Context) -> dict[str, Any]:
        """Read station board labels and pending UART port preferences with their configuration revision and connection proofs."""
        return owner_call(ctx, access.device_preferences)

    @server.tool(annotations=write, structured_output=True)
    def change_device_preferences(action: Literal['preview', 'save'], revision: str,
                                  configuration: dict[str, Any], ctx: Context) -> dict[str, Any]:
        """Preview or save a patch from get_device_preferences. Provide version=1, boards keyed by serial and ports keyed by attachment. The revision also covers the observed connections. Omitted entries are preserved."""
        return owner_call(ctx, access.change_device_preferences, action=action,
                          revision=revision, configuration=configuration)

    @server.tool(annotations=read_only, structured_output=True)
    def check_station_update(ctx: Context) -> dict[str, Any]:
        """Owner only. Check the configured release channel for this station's version, release notes and package metadata. Installation is handled from the station's local update interface."""
        return owner_call(ctx, access.check_station_update)

    @server.tool(annotations=read_only, structured_output=True)
    def get_station_update_status(ctx: Context) -> dict[str, Any]:
        """Owner only. Read the running Web and package versions, install or rollback progress, and the retained Web rollback version. local_web_actions reports which package, Web, rollback, desktop and TitanX actions can be offered on the station's local Web page. null means unknown. This status uses local state; check_station_update can check the release channel separately. Installation and rollback require the station's local Web page."""
        return owner_call(ctx, access.update_status)

    @server.tool(annotations=read_only, structured_output=True)
    def get_desktop_component(ctx: Context, include_package: bool = False) -> dict[str, Any]:
        """Owner only. Check whether the workstation needs the matching desktop component. Set include_package to resolve the Web download and its SHA-256 from the release channel. Start installation on the workstation and read its receipt with get_station_update_status."""
        return owner_call(ctx, access.desktop_component, include_package=include_package)

    @server.tool(annotations=read_only, structured_output=True)
    def list_board_control_plugins(ctx: Context) -> dict[str, Any]:
        """Owner only. List the same optional board control plugins and installation states shown by the Web plugin market."""
        return owner_call(ctx, access.board_control_plugins)

    @server.tool(annotations=write, structured_output=True)
    def install_board_control_plugin(plugin_id: Literal['modbus-driver', 'esphome-board-driver'],
                                     ctx: Context) -> dict[str, Any]:
        """Owner only. Queue one fixed plugin from this station's current release channel and version. Check list_board_control_plugins for its installation state and manifest before binding a controller."""
        return owner_call(ctx, access.install_board_control_plugin, plugin_id=plugin_id)

    @server.tool(annotations=read_only, structured_output=True)
    def get_station_diagnostics(ctx: Context) -> dict[str, Any]:
        """Owner only. Read Web and collector health, the sanitized board summary, and verification states for configured management targets, including targets not registered as boards yet. If a route is unavailable, read_errors reports which part failed."""
        return owner_call(ctx, access.diagnostics)
