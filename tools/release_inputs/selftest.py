"""Build a non-executable plan index from the release team's reviewed catalogue.

Only references, not scripts, board names, inventories, test accounts, URLs or
release inputs, may cross this boundary. The workstation still checks the live
case identity and digest before dispatch.
"""
import argparse
import json
from pathlib import Path
import re


def validate_index(index, profiles):
    """Reject unexpected release inputs before either installer copies them."""
    if (not isinstance(index, dict) or set(index) != {'id', 'version', 'checks'}
            or index['id'] != 'debian-release' or type(index['version']) is not int or index['version'] != 1
            or not isinstance(index['checks'], list) or not 1 <= len(index['checks']) <= 256):
        raise ValueError('Invalid release index')
    gui = {row['id']: row for row in profiles}
    if len(gui) != len(profiles):
        raise ValueError('Repeated graphical profile')
    checks, identifiers, codes = {}, set(), set()
    allowed = {'id', 'mode', 'title', 'k1', 'k3', 'both', 'input_proof'}
    for check in index['checks']:
        key, mode, title = check['id'], check['mode'], check['title']
        if (set(check) - allowed or key in checks or not re.fullmatch(r'[A-Z]{2,8}-[0-9]{2,3}', key)
                or not 0 < len(title) <= 140 or not title.strip() or not title.isprintable() or '://' in title):
            raise ValueError('Invalid or repeated release check')
        checks[key] = check
        graphical = key.startswith('GUI-')
        if graphical:
            row = gui.pop(key)
            if title != row['title'] or mode != ('manual' if row.get('camera_test_card') else row['session']):
                raise ValueError('Graphical profile mismatch')
        elif mode not in {'host', 'board', 'serial', 'flash', 'reboot', 'decklab', 'manual', 'titanx'}:
            raise ValueError('Invalid release mode')
        targets = set(check) & {'k1', 'k3', 'both'}
        if 'both' in targets and len(targets) != 1:
            raise ValueError('Ambiguous chip reference')
        if 'input_proof' in check:
            if (not graphical or mode != 'desktop' or targets or row['desktop'] != 'interact'
                    or check['input_proof'] not in ('open-window', 'edit-document')):
                raise ValueError('Invalid proof requirement')
        if key in ('GUI-07', 'GUI-14') and not targets:
            expected = 'open-window' if key == 'GUI-07' else 'edit-document'
            if check.get('input_proof') != expected:
                raise ValueError('Missing proof requirement')
        target = 'desktop' if graphical else {'titanx': 'board', 'reboot': 'pc'}.get(mode)
        for chip in targets:
            ref = check[chip]
            if (not target or set(ref) != {'id', 'code', 'sha256', 'target'} or ref['target'] != target
                    or not re.fullmatch(r'[1-9][0-9]{0,14}', ref['id'])
                    or not re.fullmatch(r'[A-Za-z0-9_-]{1,100}', ref['code'])
                    or not re.fullmatch(r'[a-f0-9]{64}', ref['sha256'])
                    or ref['id'] in identifiers or ref['code'] in codes):
                raise ValueError('Invalid or repeated reference')
            codes.add(ref['code'])
            identifiers.add(ref['id'])
    expected = {'SYS-08': {'both'}, 'SYS-09': {'both'}, 'SYS-11': {'both'},
                'RBT-01': {'k1', 'k3'}, 'PWR-02': {'both'}}
    if gui or any(not required.issubset(checks.get(key, {})) or
                  checks[key]['mode'] != ('titanx' if key.startswith('SYS-') else 'reboot')
                  for key, required in expected.items()):
        raise ValueError('Incomplete release index')


def reference(item, target):
    key = {'pc': 'script_sha256', 'desktop': 'visual_sha256', 'board': 'board_script_sha256'}[target]
    identifier = item['case_id']
    if (type(identifier) is not int or not 0 < identifier < 10**15 or
            not re.fullmatch(r'[A-Za-z0-9_-]{1,100}', item['case_code']) or
            not re.fullmatch(r'[a-f0-9]{64}', item[key])):
        raise ValueError('Invalid team case reference')
    return {'id': str(identifier), 'code': item['case_code'], 'sha256': item[key], 'target': target}


def plan_index(source):
    checks = []
    for item in source['cases'] + source['gui_checks']:
        key = item['id']
        title = item['title'].strip()
        if (not re.fullmatch(r'[A-Z]{2,8}-[0-9]{2,3}', key) or not 0 < len(title) <= 140
                or not title.isprintable() or '://' in title):
            raise ValueError('Invalid release check')
        check = {'id': key, 'title': title}
        if key.startswith('GUI-'):
            check['mode'] = item['session']
            if item.get('camera_test_card'):
                check['mode'] = 'manual'
            if 'station_visual' in item:
                check['both'] = reference(item['station_visual'], 'desktop')
            elif key in ('GUI-07', 'GUI-14'):
                if check['mode'] != 'desktop' or item['desktop'] != 'interact':
                    raise ValueError(f'{key} requires an interactive desktop')
                # Additional evidence checks do not grant input or alter the
                # catalogue definition, action budget or stored test text.
                check['input_proof'] = 'open-window' if key == 'GUI-07' else 'edit-document'
        else:
            check['mode'] = item['mode']
            if item['mode'] == 'titanx':
                check['both'] = reference(dict(item, case_id=item['titanx_case_id'],
                                               case_code=item['titanx'][0]), 'board')
            for chip, fields in item.get('station_scripts', {}).items():
                if chip not in ('k1', 'k3', 'both') or fields['case_code'] not in item['titanx']:
                    raise ValueError('Unexpected chip or host script')
                check[chip] = reference(fields, 'pc')
        checks.append(check)
    index = {'id': 'debian-release', 'version': 1, 'checks': checks}
    validate_index(index, source['gui_checks'])
    return index


def with_release_plan(visual, source):
    # Keep the packaging input's existing approved GUI steps and permissions.
    # Never import arbitrary fields from the release harness.
    if 'gui_checks' not in visual or set(visual) - {'gui_checks', 'media_test_user', 'release_plan'}:
        raise ValueError('Expected a standalone visual suite')
    original = {row['id']: row for row in source['gui_checks']}
    if len(visual['gui_checks']) != len(original) or set(original) != {row['id'] for row in visual['gui_checks']}:
        raise ValueError('The graphical catalogue has changed')
    for row in visual['gui_checks']:
        for name in ('title', 'session', 'desktop', 'steps', 'assertion', 'login_action',
                     'camera_test_card', 'required_inputs', 'fixture', 'pixel_check', 'input_limits'):
            if row.get(name) != original[row['id']].get(name):
                raise ValueError(f"{row['id']} does not match the approved {name}")
    return dict(visual, release_plan=plan_index(source))


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--source', type=Path, required=True)
    parser.add_argument('--visual-cases', type=Path, required=True)
    parser.add_argument('--output', type=Path, required=True)
    parser.add_argument('--component-root', type=Path)
    args = parser.parse_args()
    from .visual_suites import load_catalogue

    catalogue = load_catalogue(args.visual_cases, component_root=args.component_root)
    visual = json.loads(args.visual_cases.read_text())
    # Carry the exact actions validated by the existing compatibility reader.
    actions = {row['id']: row['login_action'] for row in catalogue['cases'] if row.get('login_action')}
    for row in visual['gui_checks']:
        if row['id'] in actions:
            row['login_action'] = actions[row['id']]
    suite = with_release_plan(visual, json.loads(args.source.read_text()))
    data = json.dumps(suite, ensure_ascii=False, indent=2) + '\n'
    if len(data.encode()) > 512 * 1024:
        raise ValueError('The catalogue exceeds the station limit')
    with args.output.open('x', encoding='utf-8') as stream:
        stream.write(data)
    print(f"Debian release plan, {len(suite['release_plan']['checks'])} checks")


if __name__ == '__main__':
    main()
