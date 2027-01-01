"""Build a non-executable plan index from the release team's reviewed catalogue.

Only references, not scripts, board names, inventories, test accounts, URLs or
release inputs, may cross this boundary. The workstation still checks the live
case identity and digest before dispatch.
"""
import argparse
import json
from pathlib import Path
import re

from .request_json import load_object


# An opt-in extension, independent of the ordinary post-login suite. A
# station without these reviewed references keeps its three local checks.
BASICS = ('GUI-04', 'GUI-07', 'GUI-14')
PROBES = {f'GUI-{n}': probe for n, probe in enumerate((
    'codium', 'keyboard', 'wallpaper', 'image', 'solid', 'mute', 'volume',
    'balance', 'music', 'mpv', 'firefox', 'writer', 'about',
), 29)}
FIXTURES = {'image': 'release-image.png', 'music': 'release-tone.ogg', 'mpv': 'release-av.mp4'}
PROFILE_FIELDS = ('id', 'title', 'session', 'desktop', 'steps', 'assertion', 'required_inputs',
                  'fixture', 'pixel_check', 'input_limits', 'camera_test_card', 'login_action')


def desktop_profiles(source):
    rows = source.get('desktop_checks', [])
    if not any('station_visual' in row for row in rows):
        return []
    if (len(rows) != len(PROBES) or {r['id'] for r in rows} != PROBES.keys()
            or any(r.get('probe') != PROBES[r['id']] or 'station_visual' not in r for r in rows)):
        raise ValueError('Incomplete desktop references')
    return [{k: row[k] for k in PROFILE_FIELDS if k in row} for row in rows]


def check_desktop(check, row):
    key = check['id']
    probe = PROBES.get(key)
    if 'desktop_probe' in check or probe:
        if (not probe or check.get('desktop_probe') != probe or not check.get('both')
                or check['mode'] != 'desktop' or row['desktop'] != 'interact' or 'input_proof' in check
                or row.get('fixture', '') != FIXTURES.get(probe, '') or not row.get('required_inputs')):
            raise ValueError('Invalid desktop probe')
        for field, needed in (('file', probe in ('codium', 'keyboard', 'writer')),
                              ('sample', probe in FIXTURES), ('url', probe == 'firefox')):
            if row['steps'].count('{' + field + '}') != int(needed):
                raise ValueError('Unexpected desktop placeholder')
    if key in BASICS and (check['mode'] != 'desktop' or 'k1' in check or 'k3' in check
                          or row['desktop'] != ('observe' if key == 'GUI-04' else 'interact')):
        raise ValueError('Invalid basic desktop check')


def extend_desktop(visual, source):
    """Bind new team references without importing source controls into the previous package."""
    base = [row for row in source['gui_checks'] if row['id'] in BASICS]
    extra = desktop_profiles(source)
    if not extra and not any('station_visual' in r for r in base):
        return
    profiles = {row['id']: row for row in visual['gui_checks']}
    checks = {row['id']: row for row in visual['release_plan']['checks']}
    if len(base) != len(BASICS) or {r['id'] for r in base} != set(BASICS) or not extra:
        raise ValueError('Incomplete desktop overlay')
    for row in base:
        key = row['id']
        if any(row.get(k) != profiles[key].get(k) for k in PROFILE_FIELDS):
            raise ValueError('Unexpected change to a basic desktop definition')
        checks[key]['both'] = reference(row['station_visual'], 'desktop')
    for profile, item in zip(extra, source['desktop_checks']):
        key = profile['id']
        if key in profiles or key in checks:
            if profiles.get(key) != profile or checks.get(key, {}).get('desktop_probe') != item['probe']:
                raise ValueError('Unexpected change to an existing desktop definition')
        else:
            checks[key] = dict(id=key, mode='desktop', title=profile['title'], desktop_probe=item['probe'])
            visual['gui_checks'].append(profile)
            visual['release_plan']['checks'].append(checks[key])
        checks[key]['both'] = reference(item['station_visual'], 'desktop')
    validate_index(visual['release_plan'], visual['gui_checks'])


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
    allowed = {'id', 'mode', 'title', 'k1', 'k3', 'both', 'input_proof', 'desktop_probe'}
    for check in index['checks']:
        key, mode, title = check['id'], check['mode'], check['title']
        if (set(check) - allowed or key in checks or not re.fullmatch(r'[A-Z]{2,8}-[0-9]{2,3}', key)
                or not 0 < len(title) <= 140 or not title.strip() or not title.isprintable() or '://' in title):
            raise ValueError('Invalid or repeated release check')
        checks[key] = check
        graphical = key.startswith('GUI-')
        if graphical:
            row = gui.pop(key)
            check_desktop(check, row)
            if title != row['title'] or mode != ('manual' if row.get('camera_test_card') else row['session']):
                raise ValueError('Graphical profile mismatch')
        elif 'desktop_probe' in check or mode not in {'host', 'board', 'serial', 'flash', 'reboot', 'decklab', 'manual', 'titanx'}:
            raise ValueError('Invalid release mode')
        targets = set(check) & {'k1', 'k3', 'both'}
        if 'both' in targets and len(targets) != 1:
            raise ValueError('Ambiguous chip reference')
        if 'input_proof' in check:
            if (key not in ('GUI-07', 'GUI-14') or mode != 'desktop' or row['desktop'] != 'interact'
                    or check['input_proof'] not in ('open-window', 'edit-document')):
                raise ValueError('Invalid proof requirement')
        if key in ('GUI-07', 'GUI-14'):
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
    supplemental = set(PROBES).intersection(checks) | {k for k in BASICS if checks.get(k, {}).get('both')}
    if supplemental and supplemental != set(PROBES).union(BASICS):
        raise ValueError('Incomplete desktop extension')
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
    extra = desktop_profiles(source)
    for item in source['cases'] + source['gui_checks'] + (source['desktop_checks'] if extra else []):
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
            if key in PROBES:
                check['desktop_probe'] = item['probe']
            if key in ('GUI-07', 'GUI-14'):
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
    validate_index(index, source['gui_checks'] + extra)
    return index


BATCH_FILE = 'release-batch.json'
ANCHORS = ('SYS-08', 'SYS-09', 'SYS-11')


def batch_index(source):
    """Project the reviewed sequence onto board script references only."""
    smoke = [row for row in source['cases'] if row['mode'] == 'titanx']
    extras = source.get('batch_checks')
    if ([row['id'] for row in smoke] != list(ANCHORS) or not isinstance(extras, list) or len(extras) != 5):
        raise ValueError('Expected the original smoke checks and five additional board scripts')
    pins = []
    for i, row in enumerate(smoke + extras):
        if (row['mode'] != 'titanx' or not isinstance(row['titanx'], list) or len(row['titanx']) != 1 or
                any(key in row for key in ('station_scripts', 'station_visual', 'visual_sha256', 'script_sha256'))):
            raise ValueError('Expected a single board script per check')
        ref = reference(dict(row, case_id=row['titanx_case_id'], case_code=row['titanx'][0]), 'board')
        if i >= len(ANCHORS) and row['id'] != 'TX-' + ref['id']:
            raise ValueError('Additional check does not match its case')
        pins.append(ref)
    result = {'version': 1, 'pins': pins}
    if 'selection' in source:
        result['selection'] = source['selection']
    return result


def validate_batch(doc, original):
    """Bind to the bundled release catalogue, without modifying its revision."""
    if (set(doc) - {'selection'} != {'version', 'pins'} or type(doc['version']) is not int or doc['version'] != 1 or
            not isinstance(doc['pins'], list) or len(doc['pins']) != 8):
        raise ValueError('Invalid batch index')
    checks = {row['id']: row for row in original['checks']}
    ids, codes = set(), set()
    for key, row in checks.items():
        for platform in ('k1', 'k3', 'both'):
            if platform in row and key not in ANCHORS:
                ids.add(row[platform]['id'])
                codes.add(row[platform]['code'].lower())
    for i, ref in enumerate(doc['pins']):
        if (not isinstance(ref, dict) or set(ref) != {'id', 'code', 'target', 'sha256'} or
                not all(isinstance(value, str) for value in ref.values()) or
                not re.fullmatch(r'[1-9][0-9]{0,14}', ref['id']) or
                reference(dict(case_id=int(ref['id']), case_code=ref['code'],
                               board_script_sha256=ref['sha256']), 'board') != ref or
                ref['id'] in ids or ref['code'].lower() in codes):
            raise ValueError('Invalid or repeated batch reference')
        if i < len(ANCHORS) and checks.get(ANCHORS[i], {}).get('both') != ref:
            raise ValueError('Batch and original smoke references differ')
        ids.add(ref['id'])
        codes.add(ref['code'].lower())

    if 'selection' in doc:
        from .selftest_layers import validate_selection
        validate_selection(doc['selection'], checks, ids, codes, doc['pins'])


def check_packaged_batch(root):
    path = Path(root) / BATCH_FILE
    if path.is_symlink():
        raise ValueError('Batch references must be bundled')
    if path.exists():
        original = load_object((path.parent / 'visual-cases.json').read_bytes())['release_plan']
        validate_batch(load_object(path.read_bytes()), original)


def stage_batch(root, source=None):
    path = Path(root) / BATCH_FILE
    if not source:
        path.unlink(missing_ok=True)
        return
    data = load_object(Path(source).read_bytes())
    # Development builds inherit the approved index from a verified package.
    # Both input formats must bind to the same three checks in this catalogue.
    doc = data if 'pins' in data else batch_index(data)
    original = load_object((path.parent / 'visual-cases.json').read_bytes())['release_plan']
    validate_batch(doc, original)
    with path.open('x', encoding='utf-8', newline='\n') as out:
        json.dump(doc, out, sort_keys=True, separators=(',', ':'))
        out.write('\n')


def with_release_plan(visual, source):
    # Keep the packaging input's existing approved GUI steps and permissions.
    # Never import arbitrary fields from the release harness.
    if 'gui_checks' not in visual or set(visual) - {'gui_checks', 'media_test_user', 'release_plan'}:
        raise ValueError('Expected a standalone visual suite')
    extra = desktop_profiles(source)
    original = {row['id']: row for row in source['gui_checks'] + extra}
    rows = visual['gui_checks']
    if extra and not any(row['id'] in PROBES for row in rows):
        rows = rows + extra
    if len(rows) != len(original) or set(original) != {row['id'] for row in rows}:
        raise ValueError('The graphical catalogue has changed')
    for row in rows:
        for name in PROFILE_FIELDS:
            if row.get(name) != original[row['id']].get(name):
                raise ValueError(f"{row['id']} does not match the approved {name}")
    return dict(visual, gui_checks=rows, release_plan=plan_index(source))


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
