"""Remote graphical case definitions, scoped execution and review."""

import re
from typing import Any, Literal

from decklabctl import ClientError

from . import bounded


OWNER_TOOLS = frozenset({
    'draft_visual_case', 'save_visual_case', 'get_visual_login_account',
    'save_visual_login_account', 'set_visual_login_access', 'remove_visual_login_account',
})


class VisualCaseAccess:
    def __init__(self, client, writing):
        self.client = client
        self.writing = writing

    def visual_case_catalog(self, token=None):
        return self.client(token).request('/api/visual-case-catalog')

    def start_visual_case_run(self, device, connection_id, run_id, revision, stage, case_id=None,
                              camera_test_card=False, token=None):
        if not connection_id:
            raise ClientError('Use the current connection_id returned by list_devices')
        client = self.client(token, device, connection_id=connection_id, writing=True)
        if not client.serial:
            raise ClientError('Graphical runs require an identified board')
        payload = {
            'key': client.key, 'connection_id': connection_id, 'run_id': run_id,
            'revision': revision, 'stage': stage, 'case_id': case_id, 'camera_test_card': camera_test_card}
        expected = {key: payload[key] for key in ('run_id', 'revision', 'stage', 'case_id', 'camera_test_card')}
        identity = {'key': client.key, 'serial': client.serial, 'connection_id': connection_id}
        proof = client.execution_lease
        lease = {key: proof[key] for key in ('id', 'generation')} if proof else None

        def checked_run(result):
            if (result.get('board') != identity or result.get('external_lease') != lease
                    or any(result.get(key) != value for key, value in expected.items())):
                raise ClientError('Graphical run receipt does not match the original request')
            return result

        with self.writing(client):
            try:
                return checked_run(client.request('/api/visual-case-run', payload=payload))
            except ClientError as error:
                if error.status is not None and error.status < 500 and error.status != 408:
                    raise
                try:
                    return checked_run(self.visual_case_run(run_id, token=client.token))
                except ClientError as lookup_error:
                    raise ClientError(f'Graphical run {run_id} could not be confirmed. Inspect that run before submitting again.',
                                      code='visual-run-unconfirmed') from lookup_error

    def visual_case_run(self, run_id, token=None):
        return self.client(token).get('/api/visual-case-run', run_id=run_id)

    def visual_case_runs(self, device, before='', token=None):
        client = self.client(token, device)
        if not client.serial:
            raise ClientError('Visual case history requires an identified board')
        return client.request('/api/visual-case-run', query={'serial': client.serial, 'before': before})

    def draft_visual_case(self, description, current=None, token=None):
        return self.client(token).request('/api/visual-case-definition', payload={
            'action': 'draft', 'description': description, 'current': current or {}})

    def save_visual_case(self, title, steps, assertion, case_id=None, version=None, token=None, input_limits=None,
                         desktop=None):
        if case_id is not None and (not case_id or type(version) is not int or version < 1):
            raise ClientError('Provide the custom case ID and its current version when updating')
        if case_id is None and version is not None:
            raise ClientError('A version requires a custom case ID')
        payload = {'action': 'save', 'title': title, 'steps': steps, 'assertion': assertion}
        if case_id is not None:
            payload.update(case_id=case_id, version=version)
        if desktop is not None:
            payload['desktop'] = desktop
        if desktop is not None or input_limits is not None:
            payload['input_limits'] = input_limits
        return self.client(token).request('/api/visual-case-definition', payload=payload)

    def visual_case_replay(self, run_id, case_id, frame_id=None, token=None, *, recorded=False, before_input=None):
        query = {'run_id': run_id, 'case_id': case_id}
        if frame_id is not None:
            query['frame_id'] = frame_id
        if before_input is not None:
            bounded(before_input, 1, 4, 'before_input')
            if not recorded or frame_id is not None:
                raise ClientError('Use before_input with recorded=true and omit frame_id')
            query['before'] = str(before_input)
        if recorded:
            query['recorded'] = '1'
        return self.client(token).get('/api/visual-case-replay', **query)

    def visual_login_account(self, device, connection_id, change=None, token=None):
        if not connection_id:
            raise ClientError('Use the current connection_id returned by list_devices')
        client = self.client(token, device, connection_id=connection_id)
        if not client.serial:
            raise ClientError('Graphical login requires an identified board')
        scope = {'key': client.key, 'connection_id': connection_id}
        path = '/api/visual-login-account'
        if change is None:
            return client.request(path, query=scope)
        try:
            return client.request(path, payload={**scope, **change})
        except ClientError as error:
            if error.status is not None and error.status < 500 and error.status != 408:
                raise
            raise ClientError('The graphical login account change could not be confirmed. '
                              'Read get_visual_login_account before making a new change.',
                              code='visual-login-change-unconfirmed') from error


def register_visual_case_tools(server, access, Context, read_only, write, staging,
                               call, owner_call, image_result, ToolError):
    @server.tool(annotations=read_only, structured_output=True)
    def list_visual_cases(ctx: Context) -> dict[str, Any]:
        """Find registered GUI cases and their exact catalogue revision."""
        return call(ctx, access.visual_case_catalog)

    @server.tool(annotations=write, structured_output=True)
    def start_visual_case_run(device: str, connection_id: str, run_id: str, revision: str,
                              stage: Literal['setup', 'desktop', 'login', 'post-setup'], ctx: Context,
                              case_id: str | None = None, camera_test_card: bool = False,
                              execution_lease: dict[str, Any] | None = None) -> dict[str, Any]:
        """Start a registered graphical case or stage. Use post-setup without a case_id for login and desktop together. Supply the current attachment, catalogue revision and a fresh 32-character lowercase hex run_id. Poll get_visual_case_run with the same ID after a lost receipt. A device grant can reuse its execution lease for one selected desktop case. Set camera_test_card only after confirming a connected camera aimed solely at the test card."""
        return call(ctx, access.start_visual_case_run, device=device, connection_id=connection_id,
                    run_id=run_id, revision=revision, stage=stage, case_id=case_id,
                    camera_test_card=camera_test_card, execution_lease=execution_lease)

    @server.tool(annotations=read_only, structured_output=True)
    def get_visual_case_run(run_id: str, ctx: Context) -> dict[str, Any]:
        """Read the state and evidence from the original graphical case run."""
        return call(ctx, access.visual_case_run, run_id=run_id)

    @server.tool(annotations=read_only, structured_output=True)
    def list_visual_case_runs(device: str, ctx: Context, before: str = '') -> dict[str, Any]:
        """List recent graphical runs for this identified board, with verdict summaries and case IDs for replay. Pass the returned next cursor as before. HTTP requires a grant for this board."""
        return call(ctx, access.visual_case_runs, device=device, before=before)

    @server.tool(annotations=read_only, structured_output=False)
    def get_visual_case_replay(run_id: str, case_id: str, ctx: Context, frame_id: str | None = None,
                               recorded: bool = False, before_input: int | None = None):
        """Review a running or archived GUI case with the owner credential or a grant for its board.

        Pass a replay_frame ID for the original screenshot. Use recorded=true to read the saved result
        image, optionally by its frame_id or by before_input (1–4). Omit both for the final image.
        """
        return image_result(call(ctx, access.visual_case_replay, run_id=run_id, case_id=case_id,
                                 frame_id=frame_id, recorded=recorded, before_input=before_input))

    @server.tool(annotations=staging, structured_output=True)
    def draft_visual_case(description: str, ctx: Context, current: dict[str, str] | None = None) -> dict[str, Any]:
        """Owner only. Send a test description and optional title, steps and assertion to the configured model for an editable draft. Does not save or execute a case; leave credentials out of the description."""
        return owner_call(ctx, access.draft_visual_case, description=description, current=current)

    @server.tool(annotations=write, structured_output=True)
    def save_visual_case(title: str, steps: str, assertion: str, ctx: Context,
                         case_id: str | None = None, version: int | None = None,
                         input_limits: dict[str, int] | None = None,
                         desktop: Literal['observe', 'interact'] | None = None) -> dict[str, Any]:
        """Owner only. Save a reviewed custom graphical case. Use the catalogue case_id and version to update. Set desktop=observe for screenshot-only execution or desktop=interact with input_limits to grant specific inputs and counts. Explicit desktop=interact without input_limits grants desktop input without per-tool limits. Omit both policy fields to keep the saved policy on an edit."""
        return owner_call(ctx, access.save_visual_case, title=title, steps=steps, assertion=assertion,
                    case_id=case_id, version=version, input_limits=input_limits, desktop=desktop)

    @server.tool(annotations=read_only, structured_output=True)
    def get_visual_login_account(device: str, connection_id: str, ctx: Context) -> dict[str, Any]:
        """Read the graphical test account name, whether a password is saved, whether agents can run login cases, and the current revision. The password is never returned."""
        return owner_call(ctx, access.visual_login_account, device=device, connection_id=connection_id)

    @server.tool(annotations=write, structured_output=True)
    def save_visual_login_account(device: str, connection_id: str, username: str, password: str,
                                  allow_mcp: bool, expected_revision: str, ctx: Context) -> dict[str, Any]:
        """Owner only. Save or rotate a dedicated graphical test credential in DeckLab using the revision from get_visual_login_account. The empty revision means no account is saved. The password is never returned. This updates station configuration and does not create a board user or run a case."""
        if not password:
            raise ToolError('Supply the new password for the board test account')
        if expected_revision and not re.fullmatch(r'[0-9a-f]{64}', expected_revision):
            raise ToolError('Use revision from get_visual_login_account')
        return owner_call(ctx, access.visual_login_account, device=device, connection_id=connection_id,
                          change={'action': 'save', 'username': username, 'password': password,
                                  'allow_mcp': allow_mcp, 'expected_revision': expected_revision})

    @server.tool(annotations=write, structured_output=True)
    def set_visual_login_access(device: str, connection_id: str, username: str, allow_mcp: bool,
                                ctx: Context) -> dict[str, Any]:
        """Allow or deny device assistant and MCP graphical login cases for the existing dedicated test account. Read get_visual_login_account first and supply its username. Uses the existing station password."""
        return owner_call(ctx, access.visual_login_account, device=device, connection_id=connection_id,
                          change={'action': 'save', 'username': username, 'password': '', 'allow_mcp': allow_mcp})

    @server.tool(annotations=write, structured_output=True)
    def remove_visual_login_account(device: str, connection_id: str, username: str, ctx: Context) -> dict[str, Any]:
        """Remove the saved graphical test account from the station, which prevents its login cases from running. Read get_visual_login_account first and supply its username. Leaves the actual board account alone."""
        return owner_call(ctx, access.visual_login_account, device=device, connection_id=connection_id,
                          change={'action': 'remove', 'expected_username': username})
