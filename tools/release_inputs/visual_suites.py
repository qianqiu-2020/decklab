"""Check the graphical case catalogue before adding it to an installation."""
from collections import Counter
import hashlib
import json
import re

from .legacy_components import LOGIN_ACTIONS, read_legacy_components
from .visual_fixtures import ACCOUNT, AV, NAMES
from .selftest import validate_index

DESKTOP_INPUTS = {'click_desktop': 'click', 'press_desktop_key': 'key',
                  'drag_desktop': 'drag', 'scroll_desktop': 'scroll', 'type_desktop_text': 'text'}


def checked_input_limits(value, mode):
    if value is None:
        return None
    if (mode != 'interact' or not isinstance(value, dict) or not value
            or any(name not in DESKTOP_INPUTS or type(limit) is not int or not 1 <= limit <= 20
                   for name, limit in value.items())):
        raise ValueError('invalid visual input limits')
    return dict(value)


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
                    raise ValueError('登录用例需要有效的 login_action')
            elif 'login_action' in row:
                raise ValueError('login_action 仅适用于登录用例')
            required = row.get('required_inputs', [])
            if not isinstance(required, list) or any(tool not in DESKTOP_INPUTS for tool in required):
                raise ValueError
            input_limits = checked_input_limits(row.get('input_limits'), row['desktop'])
            if input_limits is not None and (row['session'] == 'login' or Counter(required) - Counter(input_limits)):
                raise ValueError
            fixture, camera = row.get('fixture', ''), row.get('camera_test_card', False)
            if (not isinstance(fixture, str) or fixture and (fixture not in NAMES | {AV} or '{sample}' not in row['steps'])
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
        # Keep the legacy revision when no release index is installed.
        # New revisions include exactly the metadata used by the Go runner.
        identity = [media_user, cases]
        if 'release_plan' in document:
            if set(document) - {'release_plan', 'media_test_user', 'gui_checks'}:
                raise ValueError('Unexpected release catalogue fields')
            index = document['release_plan']
            validate_index(index, cases)
            by_id = {entry['id']: entry for entry in index['checks']}
            for case in cases:
                check = by_id[case['id']]
                case['required_system'] = 'debian'
                for key in ('input_proof', 'desktop_probe'):
                    if key in check:
                        case[key] = check[key]
            identity.append(index)
        encoded = json.dumps(identity, sort_keys=True, ensure_ascii=False).encode()
        return {'revision': hashlib.sha256(encoded).hexdigest(), 'cases': cases, 'media_test_user': media_user}
    except (AttributeError, KeyError, TypeError, ValueError) as error:
        raise ValueError('图形用例目录格式无效') from error
