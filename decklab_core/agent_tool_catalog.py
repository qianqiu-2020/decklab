"""Build the scoped MCP tool catalogue on the station for a Hermes turn."""
from .desktop_actions import PUBLIC_INPUT_FIELDS


DESKTOP_INPUTS = {'click_desktop': 'click', 'press_desktop_key': 'key',
                  'drag_desktop': 'drag', 'scroll_desktop': 'scroll', 'type_desktop_text': 'text'}
EMPTY = {'type': 'object', 'properties': {}, 'additionalProperties': False}
FRAME_ID = {'type': 'string', 'minLength': 1, 'maxLength': 200}
COORDINATE = {'type': 'integer', 'minimum': 0, 'maximum': 8191}
DESKTOP_PARAMETERS = {
    **dict.fromkeys(('x', 'y', 'end_x', 'end_y'), COORDINATE),
    'keys': {'type': 'array', 'minItems': 1, 'maxItems': 4, 'items': {'type': 'string', 'maxLength': 40}},
    'steps': {'type': 'integer', 'minimum': -20, 'maximum': 20},
    'text': {'type': 'string', 'minLength': 1, 'maxLength': 256},
}


def schema(**fields):
    return {'type': 'object', 'properties': fields, 'required': list(fields), 'additionalProperties': False}


def desktop_schema(action):
    # The host supplies the primary button. The model supplies only the selected action's fields.
    fields = PUBLIC_INPUT_FIELDS[action] - {'button'}
    return schema(frame_id=FRAME_ID, **{field: DESKTOP_PARAMETERS[field] for field in sorted(fields)})


def tool_catalog(mode, test, visual_library=False, board_commands=False, observe_terminal=False, input_limits=None):
    tools = {} if test else {
        'list_devices': ('List device availability in this DeckLab instance.', EMPTY),
        'get_device_status': ('Read cached identity, OS and capture status for the selected board.', EMPTY),
        'read_serial': ('Read recent serial output explicitly shared for this turn.', EMPTY),
    }
    if mode != 'none':
        tools['capture_desktop'] = ('Read the selected board screenshot and its original pixel dimensions.', EMPTY)
    if mode == 'interact':
        tools['click_desktop'] = ('Click one pixel position in the latest screenshot.', desktop_schema('click'))
        tools['press_desktop_key'] = ('Send a key combination based on the latest screenshot. Use separate key names, '
                                       'for example ["Control_L", "a"], or ["Escape"] for one key.',
                                       desktop_schema('key'))
        tools['drag_desktop'] = ('Drag the primary mouse button between two points in the latest screenshot.',
                                 desktop_schema('drag'))
        tools['scroll_desktop'] = ('Scroll at the given point, positive down and negative up.',
                                    desktop_schema('scroll'))
        tools['type_desktop_text'] = ('Type short non-secret test text into the focused GUI field. Never use credentials.',
                                       desktop_schema('text'))
        if input_limits is not None:
            for name in DESKTOP_INPUTS:
                if name not in input_limits:
                    del tools[name]
                else:
                    description, params = tools[name]
                    tools[name] = (f'{description} This test may call this input at most {input_limits[name]} times.',
                                   params)
    if test:
        tools['report_test_result'] = ('Report a verdict after verifying a final screenshot.', schema(
            verdict={'enum': ['PASS', 'FAIL', 'INCONCLUSIVE']},
            reason={'type': 'string', 'minLength': 1, 'maxLength': 600}))
    if board_commands and not test:
        arguments = schema(command={'type': 'string', 'minLength': 1, 'maxLength': 2048})
        arguments['properties']['channel'] = {'enum': ['auto', 'ssh', 'adb', 'serial'],
            'description': 'Default auto tries SSH, ADB, then serial. Use a specific channel when requested.'}
        tools['run_board_command'] = (
            'Run a POSIX shell command on the selected board through DeckLab. Use only for the current user request. '
            'Returns the channel, exit code, output and the terminal session or task ID. Never use credentials in commands. '
            'If results are unconfirmed, report the original session or task and do not resend.', arguments)
        tools['manage_terminal_input'] = (
            'Claim input for the selected serial, ADB or SSH terminal only when a command is essential to the current '
            'user request, or release your claim to return control. For a claim, explain what requires taking over.',
            schema(session_id={'type': 'string', 'maxLength': 40}, action={'enum': ['claim', 'release']}))
    if observe_terminal and not test:
        tools['read_shared_terminal'] = (
            'Read the last output and controller of a live serial, ADB or SSH session on the selected board. '
            'Use this for human-led debugging. When several sessions match, choose one before reading.',
            {'type': 'object', 'additionalProperties': False, 'properties': {
                'session_id': {'type': 'string', 'maxLength': 40},
                'channel': {'enum': ['serial', 'adb', 'ssh']}}})
    if visual_library and not test:
        tools['list_visual_cases'] = ('Read the registered graphical cases and exact catalogue revision.', EMPTY)
        tools['start_visual_case_run'] = ('Start an explicitly requested registered graphical case or stage. '
                                          'Use the exact catalogue revision. An empty case_id runs the stage. '
                                          'Use post-setup with an empty case_id for login and desktop together.',
                                          schema(revision={'type': 'string', 'maxLength': 64},
                                                 stage={'enum': ['setup', 'desktop', 'login', 'post-setup']},
                                                 case_id={'type': 'string', 'maxLength': 40}))
        tools['get_visual_case_run'] = ('Read the original graphical run using its returned ID.',
                                       schema(run_id={'type': 'string', 'maxLength': 32}))
    for name, (description, params) in tools.items():
        if name != 'report_test_result':
            tools[name] = (description, {**params, 'properties': {**params['properties'], 'reason': {
                'type': 'string', 'maxLength': 200, 'description': 'Brief user-facing purpose of this step.'}}})
    return tools

