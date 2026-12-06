"""Owner tools for the same TitanX setup and maintenance used by Web."""
import re
from typing import Any, Literal

from decklabctl import ClientError


OWNER_TOOLS = frozenset({
    'get_titanx_station', 'list_titanx_labs', 'initialize_titanx_station', 'add_titanx_board',
    'set_titanx_board_participation', 'configure_titanx_station', 'retry_titanx_registration',
})


class TitanXAccess:
    def __init__(self, client):
        self.client = client

    def status(self, token=None):
        state = self.client(token).request('/api/settings', payload={'action': 'titanx-status'})
        if isinstance(state.get('component'), dict):
            state['component']['local_install'] = False
            state['component'].pop('error', None)
        return state

    def labs(self, api_url=None, api_token=None, token=None):
        if api_url is None and api_token is None:
            connection = {'use_saved': True}
        elif api_url and api_token:
            connection = {'api_url': api_url, 'api_token': api_token}
        else:
            raise ClientError('Provide both TitanX HTTPS URL and platform token, or omit both to use saved settings')
        return self.client(token).request('/api/settings', payload={'action': 'titanx-labs', **connection})

    def initialize(self, configuration, token=None):
        return self._submit({'action': 'titanx-initialize', 'configuration': configuration}, token)

    def change(self, action, revision, token=None, **fields):
        if not isinstance(revision, str) or not re.fullmatch(r'[a-f0-9]{64}', revision):
            raise ClientError('Use the station revision returned by get_titanx_station')
        return self._submit({'action': action, 'revision': revision, **fields}, token)

    def _submit(self, payload, token):
        try:
            return self.client(token).request('/api/settings', payload=payload)
        except ClientError as error:
            if error.status is not None and error.status < 500 and error.status != 408:
                raise
            raise ClientError('TitanX change could not be confirmed. Read get_titanx_station and inspect the '
                              'requested change before submitting again.', code='titanx-change-unconfirmed') from error

    def configure(self, revision, project=None, accept_dispatch=None,
                  broker=None, username=None, api_url=None, lab_id=None, api_token=None, password=None, token=None):
        changes = {name: value for name, value in (
            ('project', project), ('accept_dispatch', accept_dispatch), ('broker', broker), ('username', username),
            ('api_url', api_url), ('lab_id', lab_id), ('api_token', api_token), ('password', password),
        ) if value is not None}
        if not changes:
            raise ClientError('Supply at least one station setting to change')
        return self.change('titanx-maintain', revision, token=token,
                           operation='connection', connection=changes)


def register_titanx_tools(server, access, Context, read_only, write, owner_call):
    @server.tool(annotations=read_only, structured_output=True)
    def get_titanx_station(ctx: Context) -> dict[str, Any]:
        """Read the TitanX setup state shown in Web. If the component is missing, observe its installation state, time and failure exit code. Otherwise inspect board candidates, configuration revision, enrollment and slots. Start component installation from local Web."""
        return owner_call(ctx, access.status)

    @server.tool(annotations=read_only, structured_output=True)
    def list_titanx_labs(ctx: Context, api_url: str | None = None,
                        api_token: str | None = None) -> dict[str, Any]:
        """List accessible TitanX labs. Omit both arguments to use the saved connection or provide its HTTPS URL and platform token for first setup. The result contains only lab IDs and names."""
        return owner_call(ctx, access.labs, api_url=api_url, api_token=api_token)

    @server.tool(annotations=write, structured_output=True)
    def initialize_titanx_station(node_id: str, lab_id: int, first_com: int, slots: dict[str, str],
                                  project: str, broker: str, api_url: str, api_token: str, ctx: Context,
                                  projects: dict[str, str] | None = None, username: str | None = None,
                                  password: str | None = None, accept_dispatch: bool = False) -> dict[str, Any]:
        """First-time setup for a standalone station with the TitanX component installed. Use get_titanx_station and list_titanx_labs, then confirm the lab, board serials and COM assignments. Slots are keyed by their one-based numbers as strings; projects optionally overrides a slot's project. Saves once, refuses an existing configuration and returns no credentials. Read get_titanx_station to follow external registration or recover a lost reply."""
        configuration = {
            'node_id': node_id, 'lab_id': lab_id, 'first_com': first_com, 'slots': slots, 'project': project,
            'broker': broker, 'api_url': api_url, 'api_token': api_token, 'accept_dispatch': accept_dispatch,
        }
        configuration.update({name: value for name, value in (
            ('projects', projects), ('username', username), ('password', password),
        ) if value is not None})
        return owner_call(ctx, access.initialize, configuration=configuration)

    @server.tool(annotations=write, structured_output=True)
    def add_titanx_board(revision: str, node_id: str, lab_id: int, serial: str, project: str, slot: int,
                         com: int, ctx: Context) -> dict[str, Any]:
        """Save a confirmed board, slot and COM assignment to the current TitanX station revision. Use get_titanx_station to check the available board and slot first, then monitor registration. Busy stations reject changes."""
        return owner_call(ctx, access.change, action='titanx-add-board', revision=revision,
                          node_id=node_id, lab_id=lab_id, serial=serial, project=project, slot=slot, com=com)

    @server.tool(annotations=write, structured_output=True)
    def set_titanx_board_participation(revision: str, slot: int, serial: str, operation: Literal['pause', 'resume'],
                                       ctx: Context) -> dict[str, Any]:
        """Pause or resume the selected TitanX board on its original slot. Use the current station revision, slot and serial. Preserves the board assignment and its history."""
        return owner_call(ctx, access.change, action='titanx-maintain', revision=revision,
                          operation=operation, slot=slot, serial=serial)

    @server.tool(annotations=write, structured_output=True)
    def configure_titanx_station(revision: str, ctx: Context, project: str | None = None,
                                 accept_dispatch: bool | None = None, broker: str | None = None,
                                 username: str | None = None, password: str | None = None,
                                 api_url: str | None = None, api_token: str | None = None,
                                 lab_id: int | None = None) -> dict[str, Any]:
        """Save connection settings at the supplied TitanX revision. Omitted fields are preserved. Existing lab and platform bindings cannot be moved. The response never returns tokens or passwords."""
        return owner_call(ctx, access.configure, revision=revision, project=project,
                          accept_dispatch=accept_dispatch, broker=broker, username=username, password=password,
                          api_url=api_url, api_token=api_token, lab_id=lab_id)

    @server.tool(annotations=write, structured_output=True)
    def retry_titanx_registration(revision: str, ctx: Context) -> dict[str, Any]:
        """Request the same registration reconciliation as Web. Permission-rejected registrations are checked against the original node or slot. Unconfirmed writes are resolved by readback."""
        return owner_call(ctx, access.change, action='titanx-maintain',
                          revision=revision, operation='retry')
