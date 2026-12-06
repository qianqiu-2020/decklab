"""Run registered graphical cases independently of the calling browser or MCP client."""
from base64 import b64decode, b64encode
from collections import Counter
from functools import lru_cache
import hashlib
import http.client
import json
import os
from pathlib import Path
import re
import sqlite3
import threading
import time
import uuid

from .agent_tool_catalog import DESKTOP_INPUTS
from .device_agent import (DEFAULT_MODEL, AgentError, BoardTools, DesktopTurn, check_visual_model,
                           checked_input_limits, model_request, model_settings, read_json, run, runtime_state)
from .device_agent_chats import ChatError, chat_store, checked_id
from .visual_fixtures import ACCOUNT, BOOT_ID, DIGEST, NAMES, FixtureBoard, FixtureOutcomeUnknown, prepare_samples
from .legacy_components import read_legacy_components
from .visual_login import LOGIN_ACTIONS, REJECT, LoginRun, load_account

POST_SETUP = 'post-setup'
RUN_TITLES = {'setup': '首次设置图形自测', 'login': '登录与锁屏自测', 'desktop': '桌面图形自测',
              POST_SETUP: '登录与桌面图形自测'}
RELEASE_IDENTITY_COMMAND = (
    "set -eu; export LC_ALL=C; "
    "rows=$(dpkg-query -W -f='${Package} ${Version} ${Architecture} ${db:Status-Abbrev}\\n'); "
    "printf '%s\\n' \"$rows\" | awk '$4 ~ /^ii/ {print $1, $2, $3}' | sort | sha256sum; "
    "uname -r; cat /proc/sys/kernel/random/boot_id"
)


def release_identity(backend, phase):
    lines = backend.command(RELEASE_IDENTITY_COMMAND, 'verify-release-' + phase).splitlines()
    if len(lines) != 3 or not lines[0].split() or not DIGEST.fullmatch(lines[0].split()[0]) \
            or not 0 < len(lines[1]) <= 256 or not BOOT_ID.fullmatch(lines[2]):
        raise AgentError('候选版本读回格式无效')
    return {'package_set_sha256': lines[0].split()[0], 'kernel_release': lines[1], 'boot_id': lines[2]}


def save_before_images(directory, case_id, screens):
    observations = []
    for screen in screens:
        pixels = b64decode(screen['png_base64'], validate=True)
        if pixels.startswith(b'\x89PNG\r\n\x1a\n'):
            name = f'{case_id}-before-{len(observations) + 1}.png'
            (directory / name).write_bytes(pixels)
            observations.append({'image': name, 'frame': screen['frame']})
    return observations


def recorded_images(result):
    frames = {}
    for index, item in enumerate(result.get('input_observations', []), 1):
        frame = item.get('frame')
        if isinstance(frame, dict) and frame.get('id'):
            frames[frame['id']] = {'frame': frame, 'case_id': result['id'], 'before': str(index)}
    frame = result.get('screenshot')
    if isinstance(frame, dict) and frame.get('id'):
        frames[frame['id']] = {'frame': frame, 'case_id': result['id']}
    return frames


def archive_login_frame(chats, turn, capture, decision):
    frame = capture['frame']
    if chats.save_frame(turn, frame, capture['image']):
        chats.event(turn, dict(tool='capture_desktop', step='frame-' + frame['id'], phase='tool-end',
                               ok=True, frame=frame, replay_frame=frame['id'], decision=decision))


def catalogue(base):
    from .config import STATIC
    roots = (Path(base), Path(STATIC)) if os.name == 'nt' else (Path(base), Path('/etc/decklab'), Path(STATIC))
    data = {'revision': '', 'cases': [], 'media_test_user': ''}
    for root in roots:
        path = root / 'visual-cases.json'
        if path.is_file():
            data = load_catalogue(path)
            break
    custom = custom_cases(base)
    if custom:
        data['cases'] += custom
        data['revision'] = hashlib.sha256(json.dumps([data['revision'], custom], sort_keys=True,
                                                     ensure_ascii=False).encode()).hexdigest()
    return data


def custom_cases(base):
    try:
        return json.loads((Path(base) / 'visual-custom-cases.json').read_bytes())
    except FileNotFoundError:
        return []


def case_definition(fields):
    fields = {name: fields.get(name) for name in ('title', 'steps', 'assertion')}
    for name, limit in (('title', 120), ('steps', 2000), ('assertion', 2000)):
        value = fields[name]
        if not isinstance(value, str) or not 1 <= len(value.strip()) <= limit or '\0' in value:
            raise ChatError('请填写用例名称、执行步骤和判据，并核对长度', 400)
        fields[name] = value.strip()
    return fields


def draft_case(payload):
    description = payload.get('description', '')
    if not isinstance(description, str) or len(description) > 3000:
        raise ChatError('测试描述无效', 400)
    current = payload.get('current', {})
    if not isinstance(current, dict) or set(current) - {'title', 'steps', 'assertion'} or any(
            not isinstance(value, str) or len(value) > 2000 for value in current.values()):
        raise ChatError('当前草稿格式无效', 400)
    if not description.strip() and not any(value.strip() for value in current.values()):
        raise ChatError('请先填写测试描述或用例草稿', 400)
    endpoint, key = model_settings()
    if not key:
        raise ChatError('请先在设备助手保存模型设置，也可以手动编写用例', 503)
    model = os.environ.get('DECKLAB_DEVICE_AGENT_MODEL') or DEFAULT_MODEL
    fields = {name: {'type': 'string'} for name in ('title', 'steps', 'assertion')}
    body = {'model': model,
        'messages': [{'role': 'system', 'content': (
            '为已登录桌面的图形测试生成可复现的中文用例。用 record_case_definition 返回名称、步骤和判据。'
            '写清起始条件、可操作步骤、画面证据和通过、失败、环境阻塞判据。可操作对象只限截图、鼠标、滚轮和键盘。'
            '网页用例写清站点、搜索词、找不到指定内容时的结果、用两次观察确认播放进度。'
            '遇到可关闭的验证码弹窗可点关闭；验证挡住且无法关闭时记录并判无结论。'
            '缺失的专用账号、内容链接、样例或依赖写为前置条件，不编造。不要加入密码，不执行任何操作。')},
            {'role': 'user', 'content': json.dumps({'description': description, 'current': current}, ensure_ascii=False)}],
        'tools': [{'type': 'function', 'function': {'name': 'record_case_definition',
            'description': 'Return one editable graphical test case draft',
            'parameters': {'type': 'object', 'properties': fields, 'required': list(fields)}}}],
        'max_tokens': 4096}
    if model.lower().startswith('deepseek-'):
        body['thinking'] = {'type': 'disabled'}
    answer = model_request(endpoint, key, model, body)
    try:
        message = answer['body']['choices'][0]['message']
        calls = message.get('tool_calls') or []
        if calls:
            call, = calls
            function = call['function']
            if function['name'] != 'record_case_definition':
                raise ValueError('unexpected case tool')
            return case_definition(json.loads(function['arguments']))
        return case_definition(json.loads(message['content']))
    except (AttributeError, KeyError, TypeError, IndexError, ValueError) as error:
        raise ChatError('模型未返回完整的用例草稿，请重试或手动填写', 502) from error


def load_catalogue(path, *, component_root=None):
    try:
        with path.open('rb') as stream:
            raw = stream.read(512 * 1024 + 1)
    except FileNotFoundError:
        return {'revision': '', 'cases': []}
    try:
        if len(raw) > 512 * 1024:
            raise ValueError
        document = json.loads(raw)
        rows = document['gui_checks']
        media_user = document.get('media_test_user', '')
        if not isinstance(media_user, str) or media_user and not ACCOUNT.fullmatch(media_user):
            raise ValueError
        if not isinstance(rows, list) or not 1 <= len(rows) <= 100:
            raise ValueError
        cases = []
        legacy_actions = None
        ids = set()
        for row in rows:
            key = row['id']
            if not isinstance(key, str) or not re.fullmatch(r'[A-Z0-9_-]{1,40}', key) or key in ids:
                raise ValueError
            ids.add(key)
            if row['session'] not in ('setup', 'login', 'desktop') or row['desktop'] not in ('observe', 'interact'):
                raise ValueError
            for field, limit in (('title', 120), ('steps', 2000), ('assertion', 2000)):
                if not isinstance(row[field], str) or not 1 <= len(row[field].strip()) <= limit:
                    raise ValueError
            action = row.get('login_action')
            if row['session'] == 'login':
                if 'login_action' not in row:
                    if legacy_actions is None:
                        legacy_actions = read_legacy_components(component_root)['login_actions']
                    action = legacy_actions.get(key)
                if action not in LOGIN_ACTIONS:
                    raise ChatError('登录用例需要有效的 login_action', 503)
            elif 'login_action' in row:
                raise ChatError('login_action 仅适用于登录用例', 503)
            required = row.get('required_inputs', [])
            if not isinstance(required, list) or any(tool not in DESKTOP_INPUTS for tool in required):
                raise ValueError
            input_limits = checked_input_limits(row.get('input_limits'), row['desktop'])
            if input_limits is not None and (row['session'] == 'login' or Counter(required) - Counter(input_limits)):
                raise ValueError
            fixture, camera = row.get('fixture', ''), row.get('camera_test_card', False)
            if (not isinstance(fixture, str) or fixture and (fixture not in NAMES or '{sample}' not in row['steps'])
                    or type(camera) is not bool):
                raise ValueError
            requirement = ('需要已保存的专用 GNOME 登录账号' if row['session'] == 'login'
                           else '使用专用测试账号和固定媒体样例' if fixture
                           else '需要相机和测试卡' if camera else '')
            cases.append({key: row[key] for key in ('id', 'title', 'session', 'desktop', 'steps', 'assertion')}
                         | ({'login_action': action} if action else {})
                         | ({'input_limits': input_limits} if input_limits is not None else {})
                         | {'required_inputs': required, 'requirement': requirement,
                            'pixel_check': row.get('pixel_check', ''), 'fixture': fixture, 'camera_test_card': camera})
        encoded = json.dumps([media_user, cases], sort_keys=True, ensure_ascii=False).encode()
        return {'revision': hashlib.sha256(encoded).hexdigest(), 'cases': cases, 'media_test_user': media_user}
    except ChatError:
        raise
    except (AttributeError, KeyError, TypeError, ValueError) as error:
        raise ChatError('图形用例目录格式无效', 503) from error


class VisualSuites:
    def __init__(self, base):
        self.base = Path(base)
        self.root = self.base / 'visual-runs'
        self.lock = threading.RLock()
        self.active = set()
        self.active_boards = set()

    def save_case(self, payload):
        from .web_settings import _atomic

        definition = case_definition(payload)
        if 'input_limits' in payload:
            try:
                definition['input_limits'] = checked_input_limits(payload['input_limits'], 'interact')
            except ValueError as error:
                raise ChatError('图形输入类型或次数无效', 400) from error
        case_id = payload.get('case_id')
        with self.lock:
            cases = custom_cases(self.base)
            if case_id is None:
                if len(cases) >= 100:
                    raise ChatError('自定义图形用例已达 100 项上限', 409)
                case = {'id': 'CASE-' + uuid.uuid4().hex.upper(), 'version': 1, 'session': 'desktop',
                        'desktop': 'interact', 'required_inputs': [], 'requirement': '', 'custom': True,
                        'pixel_check': '', 'fixture': '', 'camera_test_card': False, **definition}
                cases.append(case)
            else:
                case = next((item for item in cases if item['id'] == case_id), None)
                if case is None:
                    raise ChatError('找不到可修改的自定义图形用例', 404)
                if case['version'] != payload.get('version'):
                    raise ChatError('用例已修改，请刷新目录后重新编辑', 409)
                case.update(definition, version=case['version'] + 1)
            _atomic(self.base / 'visual-custom-cases.json', json.dumps(cases, ensure_ascii=False).encode())
            return case

    def _write(self, directory, record):
        tmp = directory / 'run.tmp'
        # Windows cannot replace run.json while a status request still has it open.
        with self.lock:
            tmp.write_text(json.dumps(record, ensure_ascii=False) + '\n', encoding='utf-8')
            tmp.replace(directory / 'run.json')

    def _read(self, run_id, principal):
        directory = self.root / checked_id(run_id)
        try:
            data = json.loads((directory / 'run.json').read_bytes())
        except FileNotFoundError as error:
            raise ChatError('找不到图形测试运行', 404) from error
        if principal != 'web' and data['principal'] != principal:
            raise ChatError('找不到图形测试运行', 404)
        return directory, data

    def _status(self, run_id, principal, *, archived=False):
        with self.lock:
            _, result = self._read(run_id, principal)
            # A separate Web process cannot infer interruption from its own active set.
            if not archived and result['state'] == 'running' and run_id not in self.active:
                result['state'] = 'interrupted'
                result['error'] = '控制服务已重启，请核对原板卡占用'
        result.pop('principal', None)
        return result

    def status(self, run_id, principal, *, archived=False):
        result = self._status(run_id, principal, archived=archived)
        result.pop('case_turns', None)
        return result

    def history(self, serial, before, *, archived=False):
        if not isinstance(serial, str) or not 1 <= len(serial) <= 256:
            raise ChatError('请选择要查看执行记录的板卡', 400)
        cursor = None
        if before:
            stamp, _, run_id = before.partition(':')
            cursor = float(stamp), checked_id(run_id)
        rows = []
        if self.root.is_dir():
            for directory in self.root.iterdir():
                try:
                    record = self.status(directory.name, 'web', archived=archived)
                except (ChatError, ValueError, OSError):
                    continue
                if record['board']['serial'] != serial or cursor and (record['created'], record['run_id']) >= cursor:
                    continue
                cases = record['cases']
                row = {key: record[key] for key in ('run_id', 'title', 'stage', 'state', 'created')}
                if len(cases) == 1:
                    row['title'] = cases[0]['title']
                row['completed'] = len(record['results'])
                row['total'] = len(cases)
                row['case_ids'] = [case['id'] for case in cases]
                row['verdicts'] = dict(Counter(item['verdict'] for item in record['results']))
                rows.append(row)
        rows.sort(key=lambda item: (item['created'], item['run_id']), reverse=True)
        next_page = f"{rows[19]['created']}:{rows[19]['run_id']}" if len(rows) > 20 else ''
        return {'runs': rows[:20], 'next': next_page}

    def _saved_screenshot(self, run_id, case_id, principal, before):
        if not re.fullmatch(r'[A-Z0-9_-]{1,40}', case_id or ''):
            raise ChatError('找不到图形测试截图', 404)
        if before is not None and before not in ('1', '2', '3', '4'):
            raise ChatError('找不到图形测试截图', 404)
        with self.lock:
            directory, data = self._read(run_id, principal)
            result = next((row for row in data['results'] if row['id'] == case_id), {})
            if before is None:
                name = case_id + '.png'
                frame = found = result.get('screenshot')
            else:
                name = f'{case_id}-before-{before}.png'
                found = next((row for row in result.get('input_observations', []) if row.get('image') == name), None)
                frame = found.get('frame') if found else None
            if not found:
                raise ChatError('找不到图形测试截图', 404)
            try:
                return (directory / name).read_bytes(), frame if isinstance(frame, dict) else {}
            except FileNotFoundError as error:
                raise ChatError('找不到图形测试截图', 404) from error

    def screenshot(self, run_id, case_id, principal, before=None):
        return self._saved_screenshot(run_id, case_id, principal, before)[0]

    def archive(self, run_id, *, archived=False):
        try:
            run = self.status(run_id, 'web', archived=archived)
        except ChatError as error:
            if error.status != 404:
                raise
            return None, {}
        return run['state'], {row['turn_id']: recorded_images(row) for row in run['results'] if row.get('turn_id')}

    def replay(self, run_id, case_id, serial, frame_id=None, *, raw=False, recorded=False, before=None,
               archived=False):
        if before is not None and (not recorded or frame_id is not None):
            raise ChatError('请选择帧编号或输入前截图序号', 400)
        run = self._status(run_id, 'web', archived=archived)
        case = next((row for row in run['cases'] if row['id'] == case_id), None)
        if not case or serial is not None and serial != run['board']['serial']:
            raise ChatError('找不到图形测试回放', 404)
        # Only the separate runner can distinguish a live run from an interrupted one.
        if archived and run['state'] == 'running' and not recorded:
            return None
        result = next((row for row in run['results'] if row['id'] == case_id), {})
        archives = recorded_images(result)

        def recorded_frame(index):
            png, frame = self._saved_screenshot(run_id, case_id, 'web', index)
            if raw:
                return png
            return {'run_id': run_id, 'case_id': case_id, 'frame': frame,
                    'png_base64': b64encode(png).decode('ascii')}

        if recorded:
            if frame_id is None:
                return recorded_frame(before)
            if frame_id not in archives:
                raise ChatError('找不到归档截图', 404)
            return recorded_frame(archives[frame_id].get('before'))

        replay = {'run_id': run_id, 'case_id': case_id, 'case_title': case['title'],
                  'steps_expected': case['steps'], 'assertion': case['assertion'],
                  'catalogue_revision': run.get('revision'), 'board': run['board'],
                  'run_state': run['state'], 'result': result}
        if case['session'] != 'login' and 'agent_runtime' in run:
            replay['agent_runtime'] = run['agent_runtime']
        chats = chat_store(str(self.base))
        finished_turn = result.get('turn_id')
        turn_id = finished_turn or run.get('case_turns', {}).get(case_id)
        turn = None
        if turn_id:
            try:
                turn = chats.turn(run_id, turn_id)
            except ChatError as error:
                # The binding is written before Chats.begin. An early read or an
                # interruption between those writes can find no turn yet.
                if finished_turn or error.status != 404:
                    raise
        if turn is not None:
            replay['steps'] = list({event['step']: event for event in turn['events']}.values())
            replay['started'], replay['completed'] = turn['started'], turn['completed']
        else:
            replay['steps'] = []
        frames = {event['replay_frame']: event['frame'] for event in replay['steps'] if event.get('replay_frame')}
        if frame_id is not None:
            if frame_id in frames:
                png = chats.frame(run_id, turn_id, frame_id)
                frame = frames[frame_id]
            elif frame_id in archives:
                return recorded_frame(archives[frame_id].get('before'))
            else:
                raise ChatError('找不到回放截图', 404)
            if raw:
                return png
            return {'run_id': run_id, 'case_id': case_id, 'frame': frame,
                    'png_base64': b64encode(png).decode('ascii')}
        replay['frames'] = {key: row['frame'] for key, row in archives.items()} | frames
        return replay

    def _record_release_identity(self, backend, phase):
        try:
            backend.record[phase] = release_identity(backend, phase)
            if phase == 'after' and backend.record['after'] != backend.record.get('before'):
                backend.record['error'] = '运行前后的包集、内核或启动编号发生变化'
        except FixtureOutcomeUnknown:
            raise
        except (AgentError, OSError, ValueError, KeyError, http.client.HTTPException):
            backend.record['error'] = '未读取到完整的板上包集、内核和启动编号'
        backend.checkpoint()

    def start(self, request, principal, board, connect, grants, bearer, revoke, config, *, from_agent=False):
        run_id = checked_id(request.get('run_id'))
        selection, stage = request.get('case_id'), request.get('stage')
        camera = request.get('camera_test_card', False)
        combined = stage == POST_SETUP
        external_lease = request.get('execution_lease')
        if (not isinstance(stage, str) or stage not in RUN_TITLES
                or selection is not None and (combined or not isinstance(selection, str))):
            raise ChatError('请选择图形用例阶段', 400)
        if type(camera) is not bool or camera and stage not in ('desktop', POST_SETUP):
            raise ChatError('相机用例需要在已登录桌面确认测试卡', 400)
        if external_lease is not None:
            from .board_ownership import BoardInputOwnership
            from .transactions import TransactionError
            if not bearer or stage != 'desktop' or not selection:
                raise ChatError('复用占用需要板卡设备授权及指定的桌面用例', 403)
            try:
                external_lease = BoardInputOwnership._proof(external_lease)
            except TransactionError as error:
                raise ChatError(str(error), error.status) from error
        lease_identity = ({key: external_lease[key] for key in ('id', 'generation')} if external_lease else None)
        identity = dict(key=board['key'], serial=board['serial'], connection_id=board['connection_id'])
        catalog = catalogue(self.base)
        stages = ('login', 'desktop') if combined else (stage,)
        cases = [row for row in catalog['cases'] if row['session'] in stages
                 and (not row.get('custom') if selection is None else selection == row['id'])]
        if 'login' in stages:
            # Login prerequisites run first. Desktop cases keep their catalogue order.
            cases.sort(key=lambda row: LOGIN_ACTIONS.index(row['login_action']) if row['session'] == 'login'
                       else len(LOGIN_ACTIONS))
        with self.lock:
            try:
                _, previous = self._read(run_id, principal)
            except ChatError as error:
                if error.status != 404:
                    raise
            else:
                if (previous['principal'], previous['board'], previous['stage'], previous['case_id'],
                    previous['revision'], previous.get('camera_test_card', False), previous.get('external_lease')) != (
                        principal, identity, stage, selection, request.get('revision'), camera, lease_identity):
                    raise ChatError('运行编号已用于另一份图形测试')
                previous.pop('principal')
                previous.pop('case_turns', None)
                if previous['state'] == 'running' and run_id not in self.active:
                    previous.update(state='interrupted', error='控制服务已重启，请核对原板卡占用')
                return previous
            if {row['session'] for row in cases} != set(stages) or catalog['revision'] != request.get('revision'):
                raise ChatError('图形用例已变更，请重新读取目录')
            account = None
            if 'login' in stages:
                login_cases = [row for row in cases if row['session'] == 'login']
                if combined and all(row['login_action'] == REJECT for row in login_cases):
                    raise ChatError('整组自测需要一个能够建立 GNOME 会话的登录用例')
                account = load_account(self.base, identity['serial'])
                if not account:
                    raise ChatError('请先在图形用例页保存这块板的专用登录账号')
                if (from_agent or principal != 'web') and not account['allow_mcp']:
                    raise ChatError('板卡操作者尚未允许通过 MCP 启动此板的登录用例', 403)
                if combined and any(row['fixture'] for row in cases) and account['username'] != catalog.get('media_test_user'):
                    raise ChatError('整组自测的专用登录账号须与工位媒体用例账号一致')
            if len(self.active) >= 2:
                raise ChatError('已有图形测试运行中，请稍后再试', 429)
            if identity['serial'] in self.active_boards:
                raise ChatError('这块板已有图形用例正在运行', 409)
            self.root.mkdir(mode=0o700, parents=True, exist_ok=True)
            directory = self.root / run_id
            directory.mkdir(mode=0o700)
            record = dict(run_id=run_id, principal=principal, board=identity, stage=stage, case_id=selection,
                          title=RUN_TITLES[stage],
                          revision=catalog['revision'], cases=cases, results=[], state='running',
                          created=time.time(), lease_released=None, camera_test_card=camera,
                          media_test_user=catalog.get('media_test_user', ''))
            if lease_identity:
                record['external_lease'] = lease_identity
            self._write(directory, record)
            self.active.add(run_id)
            self.active_boards.add(identity['serial'])
            response = {key: value for key, value in record.items() if key not in ('principal', 'results')}
            response['results'] = []
            worker = threading.Thread(target=self._execute, args=(directory, record, board, connect, grants, bearer,
                                                                 revoke, config, account, external_lease), daemon=True)
            try:
                worker.start()
            except RuntimeError:
                self.active.discard(run_id)
                self.active_boards.discard(identity['serial'])
                record.update(state='failed', error='图形测试后台线程未启动')
                self._write(directory, record)
                raise ChatError(record['error'], 503) from None
            return response

    def _execute(self, directory, record, board, connect, grants, bearer, revoke, config, account, external_lease=None):
        grant = own_grant = proof = None
        login = None
        safe_to_release = True
        run_id, identity = record['run_id'], record['board']
        visual_cases = [case for case in record['cases'] if case['session'] != 'login']
        def requirement(case):
            if case['fixture'] and record['media_test_user']:
                return ''
            if case['camera_test_card'] and record['camera_test_card']:
                return ''
            return case['requirement']

        try:
            if not account and not any(not requirement(row) for row in record['cases']):
                record['results'] = [dict(id=row['id'], verdict='INCONCLUSIVE', answer=requirement(row))
                                     for row in record['cases']]
                return
            if visual_cases:
                if not config:
                    raise AgentError('请先在设备助手配置模型')
                if runtime_state(config, wait=5) != 'ready':
                    raise AgentError('设备助手运行环境尚未就绪')
                check_visual_model(config)
                record['agent_runtime'] = {'model': config[2], 'image': config[1]}
            if bearer is None:
                bearer, own_grant = grants.issue('device', identity['serial'], ttl=7200)
            grant = grants.lookup(bearer)
            if grant is None:
                raise AgentError('板卡授权已过期', 403)
            authorized = lambda: grants.lookup(bearer)
            tools = BoardTools(connect, identity['key'], identity['connection_id'], False,
                               serial=identity['serial'], authorized=authorized)
            if tools.selected_board() is None:
                raise AgentError('板卡连接已变化')
            safe_to_release = False
            try:
                if external_lease:
                    proof = collector_lease(connect, 'renew', identity, grant, external_lease)['execution_lease']
                    if proof != external_lease:
                        raise AgentError('板卡占用与调度方提交的占用不一致')
                else:
                    proof = collector_lease(connect, 'claim', identity, grant)['execution_lease']
            except AgentError as error:
                safe_to_release = error.status in (400, 401, 403, 404, 409, 423)
                raise
            safe_to_release = True
            record['lease'] = {key: proof[key] for key in ('id', 'generation')}
            release_backend = None
            if record['stage'] in ('setup', POST_SETUP):
                release = record['release_identity'] = {'tasks': []}
                release_backend = FixtureBoard(connect, identity, grant, proof, tools.check_grant, release,
                                               lambda: self._write(directory, record))
                safe_to_release = False
                self._record_release_identity(release_backend, 'before')
                safe_to_release = True
            session_id = ''
            expected_session = None
            if account:
                activity = record['login'] = {'executor': 'GNOME', 'tasks': []}
                backend = FixtureBoard(connect, identity, grant, proof, tools.check_grant, activity,
                                       lambda: self._write(directory, record))
                login = LoginRun(account, DesktopTurn(tools, 'interact', None, None, grant=grant,
                                                     execution_lease=proof), backend)
                self._run_login(directory, record, board, grant, login)
                if not visual_cases:
                    return
                expected_session = login.checked_desktop()
                session_id = login.desktop.session_id
                activity['desktop_handoff'] = {'boot_id': expected_session[0], 'session': expected_session[1]}
                record.pop('current_case', None)
                self._write(directory, record)
            record['model'] = {'name': config[2], 'image': config[1]}
            fixtures = {case['fixture'] for case in visual_cases if case['fixture'] and not requirement(case)}
            media_paths, media_errors = {}, {}
            if fixtures:
                media = record['media'] = {'tasks': [], 'state': 'preparing'}
                self._write(directory, record)
                backend = FixtureBoard(connect, identity, grant, proof, tools.check_grant, media,
                                       lambda: self._write(directory, record))
                try:
                    media_paths, media_errors = prepare_samples(self.base, backend, record['media_test_user'], fixtures,
                                                               expected_session=expected_session)
                except FixtureOutcomeUnknown:
                    safe_to_release = False
                    media['state'] = 'unconfirmed'
                    raise
                except (AgentError, OSError, ValueError, KeyError, http.client.HTTPException) as error:
                    media_errors = {name: str(error) if isinstance(error, AgentError) else '读取工位媒体样例失败'
                                    for name in fixtures}
                media.update(state='prepared', errors=media_errors)
            for case in visual_cases:
                record['current_case'] = case['id']
                self._write(directory, record)
                missing = requirement(case) or media_errors.get(case['fixture'])
                if missing:
                    record['results'].append(dict(id=case['id'], verdict='INCONCLUSIVE', answer=missing))
                    continue
                if case['fixture']:
                    case = dict(case, steps=case['steps'].replace('{sample}', media_paths[case['fixture']]))
                tools.check_grant()
                if tools.selected_board() is None:
                    raise AgentError('板卡连接已变化')
                collector_lease(connect, 'renew', identity, grant, proof)
                if login:
                    login.checked_desktop()
                safe_to_release = False
                result = self._run_case(directory, record, board, tools, case, grant, proof, config, session_id)
                safe_to_release = not result.get('input_unconfirmed') and (
                    bool(session_id) or result['desktop_cleanup_confirmed'])
                record['results'].append(result)
                if not safe_to_release:
                    raise AgentError('原桌面操作待核对，已停止后续用例')
                if result.get('model_error'):
                    raise AgentError('模型服务失败，已停止后续用例')
            if release_backend and release_backend.record.get('before'):
                safe_to_release = False
                self._record_release_identity(release_backend, 'after')
                safe_to_release = True
        except (AgentError, ChatError) as error:
            record['error'] = str(error)
        except (OSError, ValueError, KeyError, sqlite3.Error, http.client.HTTPException):
            record['error'] = '运行结果待核对，请检查原板卡占用和桌面会话'
        finally:
            if login:
                closed = False
                try:
                    login.close_session()
                    closed = True
                except AgentError as error:
                    record.setdefault('error', str(error))
                safe_to_release = safe_to_release and closed and not login.unconfirmed
                record['login']['desktop_cleanup_confirmed'] = closed
                if login.boot:
                    record['login']['boot_id'] = login.boot
            if external_lease:
                record['lease_reusable'] = safe_to_release
            elif proof and safe_to_release:
                try:
                    record['lease_released'] = collector_lease(connect, 'release', identity, grant, proof).get('ok') is True
                except (AgentError, OSError, ValueError, http.client.HTTPException):
                    record['lease_released'] = False
            if not external_lease and not safe_to_release:
                record['lease_released'] = False
            if own_grant and safe_to_release and (not proof or record['lease_released']):
                try:
                    revoke(grants.revoke_request(own_grant['id']))
                except (AgentError, OSError, ValueError, http.client.HTTPException):
                    record['error'] = record.get('error') or '临时授权回收待核对'
            if record.get('error') and record.get('current_case'):
                record['stopped_at'] = record['current_case']
            record.pop('current_case', None)
            record['state'] = 'failed' if record.get('error') or proof and not (
                record.get('lease_reusable') if external_lease else record['lease_released']) else 'completed'
            with self.lock:
                try:
                    self._write(directory, record)
                finally:
                    self.active.discard(run_id)
                    self.active_boards.discard(identity['serial'])

    def _begin_case_turn(self, directory, record, board, case, grant, chats):
        turn = uuid.uuid4().hex
        record.setdefault('case_turns', {})[case['id']] = turn
        # Commit the case reference before the runner can record any steps or frames.
        self._write(directory, record)
        chats.begin(record['run_id'], turn, 'visual', board.get('label') or board['key'],
                    board['serial'] + ':' + grant['actor'], case['title'] + '\n' + case['steps'],
                    title=record['title'])
        return turn

    def _run_login(self, directory, record, board, grant, login):
        chats = chat_store(str(self.base))
        for case in (row for row in record['cases'] if row['session'] == 'login'):
            case_id = case['id']
            record['current_case'] = case_id
            turn = self._begin_case_turn(directory, record, board, case, grant, chats)
            login.event = lambda event: chats.event(turn, event)
            login.observe = lambda capture, decision: archive_login_frame(chats, turn, capture, decision)
            login.event(dict(tool='gnome_login', step='login', phase='tool-start'))
            result = {'id': case_id, 'turn_id': turn, 'verdict': 'INCONCLUSIVE',
                      'answer': '登录操作未完成，请核对原任务'}
            try:
                frame, answer = login.execute(case['login_action'])
                pixels = b64decode(frame['image'], validate=True)
                if not pixels.startswith(b'\x89PNG\r\n\x1a\n'):
                    raise AgentError('登录用例缺少可核对的截图')
                (directory / (case_id + '.png')).write_bytes(pixels)
                result.update(verdict='PASS', answer=answer, screenshot=frame['frame'])
                login.observe(frame, answer)
                if login.before:
                    result['input_observations'] = save_before_images(directory, case_id, [
                        {'frame': login.before['frame'], 'png_base64': login.before['image']}])
            except AgentError as error:
                result['answer'] = str(error)
                raise
            finally:
                login.event(dict(tool='gnome_login', step='login', phase='tool-end', ok=result['verdict'] == 'PASS'))
                record['results'].append(result)
                chats.finish(turn, result, 200)
                self._write(directory, record)

    def _run_case(self, directory, record, board, tools, case, grant, proof, config, session_id):
        chats = chat_store(str(self.base))
        turn = self._begin_case_turn(directory, record, board, case, grant, chats)
        message = case['steps']
        tools.events = []
        desktop = tools.desktop = DesktopTurn(tools, case['desktop'], None, None, grant=grant,
                                              execution_lease=proof, include_screenshot=True,
                                              input_limits=case.get('input_limits'))
        desktop.session_id = session_id
        try:
            if not session_id:
                desktop.open_reserved(case['session'] == 'setup')
            result = run(config, message, tools, case['assertion'],
                         on_event=lambda event: chats.event(turn, event),
                         on_frame=lambda frame, image: chats.save_frame(turn, frame, image))
        except AgentError as error:
            result = {'verdict': 'INCONCLUSIVE', 'answer': str(error)}
            if getattr(error, 'details', None):
                result['model_error'] = error.details
        finally:
            cleanup = None if session_id else desktop.close()
        result['desktop_cleanup_confirmed'] = cleanup
        if desktop.connection:
            result['desktop_connection'] = desktop.connection
        if desktop.input_unconfirmed:
            result['input_unconfirmed'] = True
        observed = Counter(event['tool'] for event in tools.events if event.get('ok') and event.get('id')
                           and event.get('outcome') == 'acknowledged')
        ready = (bool(session_id) or cleanup is True) and not desktop.input_unconfirmed
        if not ready or result['verdict'] == 'PASS' and Counter(case['required_inputs']) - observed:
            result.update(verdict='INCONCLUSIVE', answer='缺少已确认的图形输入或桌面清理回执')
        screen = desktop.screenshot
        if screen:
            pixels = b64decode(screen['png_base64'], validate=True)
            if pixels.startswith(b'\x89PNG\r\n\x1a\n'):
                (directory / (case['id'] + '.png')).write_bytes(pixels)
                result['screenshot'] = screen['frame']
        if result['verdict'] in ('PASS', 'FAIL') and 'screenshot' not in result:
            result.update(verdict='INCONCLUSIVE', answer='缺少本轮最终截图')
        elif case['pixel_check'] and 'screenshot' in result:
            try:
                from .visual_frames import nonblack
                ratio = nonblack(pixels)
                result['nonblack_ratio'] = ratio
                if ready and ratio <= .02:
                    result.update(verdict='FAIL', answer=f'桌面非黑像素占 {ratio:.1%}。')
            except (ImportError, OSError, ValueError):
                result.update(verdict='INCONCLUSIVE', answer='无法独立校验本轮截图的像素')
        if desktop.intermediate_screenshots:
            result['input_observations'] = save_before_images(directory, case['id'], desktop.intermediate_screenshots)
        result.pop('tools', None)
        chats.finish(turn, result, 200)
        return dict(result, id=case['id'], turn_id=turn)


def collector_lease(connect, action, identity, grant, proof=None):
    payload = dict(identity, scope='board', actor=grant['actor'])
    if action in ('claim', 'renew'):
        payload['ttl'] = 300
    if proof:
        payload['execution_lease'] = proof
    connection = connect(10)
    try:
        connection.request('POST', '/api/input-' + action, body=json.dumps(payload).encode(),
                           headers={'Content-Type': 'application/json', 'X-DeckLab-Actor': grant['actor'],
                                    'X-DeckLab-Connection': identity['connection_id'],
                                    'X-DeckLab-Grant-Generation': str(grant['revocation_generation'])})
        response = connection.getresponse()
        data = read_json(response)
        if response.status != 200 or data.get('ok') is not True:
            raise AgentError(data.get('error') or '板卡占用结果未确认', response.status)
        return data
    finally:
        connection.close()


def chat_tools(base, board, turn_id, connect, grants, revoke, config):
    service = visual_suites(base)

    def invoke(name, args):
        try:
            if name == 'list_visual_cases':
                data = catalogue(base)
                return {'revision': data['revision'],
                        'cases': [{key: case[key] for key in ('id', 'title', 'session', 'requirement')}
                                  for case in data['cases']]}
            if name == 'start_visual_case_run':
                request = {key: args.get(key) for key in ('revision', 'stage', 'case_id')}
                request['case_id'] = request['case_id'] or None
                identity = json.dumps([turn_id, request], sort_keys=True).encode()
                request['run_id'] = hashlib.sha256(identity).hexdigest()[:32]
                data = service.start(request, 'web', board, connect, grants, None, revoke, config, from_agent=True)
            else:
                data = service.status(args.get('run_id'), 'web')
                if data['board']['serial'] != board['serial']:
                    raise ChatError('找不到这块板的图形测试运行', 404)
            return {key: data[key] for key in ('run_id', 'title', 'state', 'results', 'error') if key in data}
        except (ChatError, AgentError) as error:
            return {'error': str(error)}
        except (TypeError, ValueError, OSError):
            return {'error': '无法读取或启动图形用例'}

    return invoke


@lru_cache(maxsize=4)
def visual_suites(base):
    return VisualSuites(base)
