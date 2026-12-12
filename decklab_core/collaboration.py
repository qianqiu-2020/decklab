"""Admission rules shared by the browser and its live desktop tunnel."""

import json
import re
import unicodedata


COLLABORATOR_FIELDS = 'id,name,role,delegate,created,expires,revoked'
ROLES = ('observer', 'operator', 'maintainer')

VIEW = frozenset((
    'access', 'capabilities', 'devices', 'health', 'hardware', 'input-owner', 'operation', 'board-usage-history',
    'port-history',
    'serial', 'session', 'sessions', 'session-events', 'activity', 'commands', 'logs', 'log', 'boot-log', 'boot-search',
    'boot-compare', 'tasks', 'task', 'desktop/sessions', 'desktop/frame', 'desktop/preview', 'desktop/stream',
))
OPERATOR_READ = frozenset(('desktop/clipboard', 'artifact', 'artifact-download'))
MAINTAINER_READ = frozenset(('flash-discover', 'flash-capabilities', 'flash-events', 'image-library', 'image-catalog'))

OPERATE = frozenset((
    'send', 'input-claim', 'input-release', 'input-renew', 'operation-cancel',
    'session-send', 'session-resize', 'session-close', 'session-takeover', 'session-release',
    'desktop/open', 'desktop/quick-open', 'desktop/login-stage', 'desktop/input', 'desktop/close', 'desktop/clipboard',
    'artifact-create', 'artifact-append', 'artifact-seal', 'artifact-delete', 'task-cancel',
))
MAINTAIN = frozenset((
    'flash-target', 'flash-plan', 'flash-stream', 'flash-selection', 'flash-recovery',
    'image-download', 'image-prepare', 'image-workspace', 'task-recovery',
))
OPERATE_TASKS = frozenset((
    'adb-connect', 'ssh-connect', 'file-upload', 'file-download', 'file-copy',
    'hardware-power-on', 'hardware-power-off', 'hardware-wake', 'hardware-reset', 'hardware-enter-download',
))
MAINTAIN_TASKS = frozenset(('flash', 'ram-boot', 'nor-backup', 'flash-inspect', 'flash-preview', 'identify'))
BOARD_METADATA_WRITES = frozenset(('label', 'log-alias'))
BOARD_IMAGE_WORKSPACE_ACTIONS = frozenset(('list', 'read', 'stage', 'save', 'replace', 'fork', 'select-table'))
FASTBOOT_PRESET_ACTIONS = frozenset(('sequence-list', 'sequence-save', 'sequence-delete'))
FASTBOOT_SEQUENCE_ACTIONS = FASTBOOT_PRESET_ACTIONS | {'sequence-run'}
FASTBOOT_SEQUENCE_TOOLS = frozenset(('list_fastboot_sequences', 'save_fastboot_sequence',
                                     'delete_fastboot_sequence', 'run_fastboot_sequence'))
MAINTAINER_FLASH_TOOLS = FASTBOOT_SEQUENCE_TOOLS | {'inspect_flash_disks', 'set_boot_priority',
                                                   'prepare_stream_flash', 'confirm_prepared_stream_flash',
                                                   'reboot_to_bootrom'}
OWNER_OR_DEVICE_MAINTAINER_TOOLS = frozenset({'manage_terminal_input', 'get_visual_login_account',
                                           'skip_flash_verification', 'watch_desktop',
                                           'quick_open_desktop', 'get_desktop_login_stage', 'read_board_eeprom',
                                           'read_desktop_clipboard', 'write_desktop_clipboard',
                                           'rename_device', 'set_log_alias',
                                           'list_image_workspace', 'read_image_workspace_text',
                                           'stage_image_workspace_file', 'edit_image_workspace',
                                           'prepare_cached_image', 'select_image_partition_table',
                                           'list_local_test_cases', 'get_local_test_round', 'run_local_test_case'})
# A board maintainer confirms recovery of any hold on the boards of its grant.
# The collector re-checks the board scope and keeps center-allocation holds.
MAINTAINER_RECOVERY_TOOLS = frozenset(('confirm_task_recovery', 'confirm_flash_recovery',
                                       'confirm_image_preparation_recovery', 'recover_board_lease'))
MAINTAINER_VISUAL_TOOLS = frozenset((
    'list_visual_cases', 'start_visual_case_run', 'get_visual_case_run', 'list_visual_case_runs',
    'get_visual_case_replay', 'check_board_visual_agent', 'diagnose_board', 'run_board_visual_test', 'get_board_visual_test',
))
MAINTAINER_TEAM_TOOLS = frozenset(('list_team_test_cases', 'get_team_test_case',
                                  'get_team_test_round', 'run_team_test_case'))
BOARD_VISUAL_READ = frozenset(('visual-case-catalog', 'visual-case-run', 'visual-case-screenshot',
                               'visual-case-replay', 'visual-login-account', 'board-visual-test'))
BOARD_VISUAL_WRITE = frozenset(('visual-case-run', 'device-agent/check', 'board-agent', 'board-visual-test'))
# The browser device assistant; its handler pins a maintainer to the authorized
# boards and to its own chats. Model and runtime configuration stay owner-only.
ASSISTANT_READ = frozenset(('device-agent', 'device-agent/chats', 'device-agent/frame'))
ASSISTANT_WRITE = frozenset(('device-agent', 'device-agent/step'))

OBSERVE_TOOLS = frozenset('''
    get_workbench_access get_capabilities list_devices hardware_actions get_input_owner get_board_usage_history
    list_terminal_sessions read_terminal read_command_serial read_terminal_screen get_serial_capture_events
    get_activity list_tasks get_task list_logs read_boot search_boots compare_boots read_archive_log read_log_preview
    read_live_log_preview read_task_serial_log get_log_download create_log_line_link list_archived_commands
    list_recorded_commands list_desktop_sessions capture_desktop
'''.split())
OPERATE_TOOLS = OBSERVE_TOOLS | frozenset('''
    claim_board renew_board release_board open_desktop desktop_input close_desktop resize_terminal send_input
    execute_command execute_adb_command execute_terminal_command close_ssh close_adb close_terminal_sessions
    start_task create_file_artifact upload_file download_file copy_file cancel_task append_artifact seal_artifact
    get_artifact read_download_artifact delete_artifact
'''.split())
MAINTAIN_TOOLS = OPERATE_TOOLS | frozenset('''
    list_flash_targets probe_flash_target flash_capabilities read_device_storage preview_flash start_flash boot_ram
    stream_flash confirm_stream_flash_layout preview_flash_selection confirm_flash_selection get_flash_events
    create_flash_artifact download_image list_images list_downloaded_images verify_adb_wiring get_board_stage
'''.split()) | MAINTAINER_FLASH_TOOLS | OWNER_OR_DEVICE_MAINTAINER_TOOLS | MAINTAINER_VISUAL_TOOLS | MAINTAINER_TEAM_TOOLS
MAINTAIN_TOOLS |= MAINTAINER_RECOVERY_TOOLS
ROLE_TOOLS = dict(zip(ROLES, (OBSERVE_TOOLS, OPERATE_TOOLS, MAINTAIN_TOOLS)))


def identification_batch(task):
    # Each batch slot has a separate USB inspection. Its internal request
    # includes the batch ID and slot, unlike an ordinary single-board reader.
    result, flash = task.get('result'), task.get('flash')
    if task.get('kind') == 'flash-inspect' and isinstance(flash, dict):
        parent, request = flash.get('parent_task_id'), task.get('request_id')
        return (isinstance(parent, str) and isinstance(request, str)
                and re.fullmatch(r'identify-usb-' + re.escape(parent) + r'-slot[0-3]', request) is not None)
    return (task.get('kind') == 'hardware-enter-download' and
            (isinstance(result, dict) and result.get('operation') == 'identify-batch'
             or isinstance(flash, dict) and isinstance(flash.get('identify_batch'), dict)))


def shared_task_page(fetch, limit, offset):
    """Older readers paginate before filtering. Count only visible rows, one page at a time."""
    rows, start = [], 0
    while True:
        page = fetch(start)
        for task in page:
            if identification_batch(task):
                continue
            if offset:
                offset -= 1
            else:
                rows.append(task)
                if len(rows) == limit:
                    return rows
        if len(page) < limit:
            return rows
        start += len(page)


def collaboration_name(value, *, required=True):
    if (not isinstance(value, str) or len(value.strip()) > 64 or required and not value.strip()
            or any(unicodedata.category(char).startswith('C') for char in value)):
        raise ValueError('备注名应为 1 到 64 个可显示字符')
    return value.strip()


def collaboration_role(role, delegate):
    if role not in ROLES or type(delegate) is not bool:
        raise ValueError('请选择有效的协作角色')
    return role, delegate


def allows(member, method, route, payload=None, *, agent=False):
    """Grant the same board capabilities to a named member or their Agent."""
    if not route.startswith('/api/'):
        return False
    name = route.removeprefix('/api/')
    role = member['role']
    operator = role in ('operator', 'maintainer')
    maintainer = role == 'maintainer'
    if method == 'GET':
        return (name in VIEW or operator and name in OPERATOR_READ or maintainer and name in MAINTAINER_READ
                or maintainer and name in ASSISTANT_READ
                or agent and maintainer and (name in BOARD_VISUAL_READ or name in ('team-test-cases', 'board-test-cases'))
                or member['delegate'] and name == 'agent-grants')
    if name in ('agent-share', 'agent-revoke'):
        return member['delegate']
    if not operator:
        return False
    if maintainer and name in ASSISTANT_WRITE:
        return True
    if agent and maintainer and name in BOARD_VISUAL_WRITE:
        return True
    if agent and maintainer and name in BOARD_METADATA_WRITES:
        return True
    if name == 'task-start':
        if payload is None:
            return True  # The Web proxy checks the parsed task before forwarding.
        kind = payload.get('kind')
        command = agent and kind in ('serial-command', 'ssh-command', 'adb-command')
        board_case = (agent and maintainer and kind == 'board-test'
                      and payload.get('source') in (None, 'titanx') and 'retry' not in payload)
        return isinstance(kind, str) and (kind in OPERATE_TASKS or command or maintainer and kind in MAINTAIN_TASKS or board_case) and not (
            payload.get('recover_from') or payload.get('association') or payload.get('init_boot_marker'))
    if name == 'flash-target' and payload is not None:
        action = payload.get('action')
        return maintainer and (action in (None, 'eeprom-read') or isinstance(action, str)
                               and action in FASTBOOT_SEQUENCE_ACTIONS)
    if name == 'image-workspace' and payload is not None:
        action = payload.get('action', 'list')
        return maintainer and (action == 'stage' or agent and isinstance(action, str)
                               and action in BOARD_IMAGE_WORKSPACE_ACTIONS)
    if agent and name in ('adb-connect', 'ssh-connect', 'session-result'):
        return True
    return name in OPERATE or maintainer and name in MAINTAIN


def collaborator_receipt(header):
    if not header:
        return None
    value = json.loads(header)
    if not isinstance(value, dict) or not re.fullmatch(r'[0-9a-f]{16}', value.get('id', '')):
        raise ValueError('invalid collaborator')
    return {'id':value['id'], 'name':collaboration_name(value.get('name'))}
