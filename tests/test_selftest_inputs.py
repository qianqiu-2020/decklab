"""Exercise release input generation and both installers' catalogue reader."""
from copy import deepcopy
import json
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest

from tools.release_inputs.selftest import (
    BASICS, BATCH_FILE, FIXTURES, PROBES, batch_index, check_packaged_batch, extend_desktop,
    stage_batch, validate_batch, validate_index, with_release_plan,
)
from tools.release_inputs.visual_suites import load_catalogue


def inputs():
    smoke = [dict(id=key, title=key, mode='titanx', titanx=['EXAMPLE_' + str(n)],
                  titanx_case_id=n, board_script_sha256=str(n) * 64)
             for n, key in enumerate(('SYS-08', 'SYS-09', 'SYS-11'), 1)]

    def host(number):
        return dict(case_id=number, case_code=f'EXAMPLE_{number}', script_sha256=str(number) * 64)

    reboot = dict(id='RBT-01', title='Restart', mode='reboot', titanx=['EXAMPLE_4', 'EXAMPLE_5'],
                  station_scripts=dict(k1=host(4), k3=host(5)))
    wake = dict(id='PWR-02', title='Wake', mode='reboot', titanx=['EXAMPLE_6'],
                station_scripts=dict(both=host(6)))
    gui = [dict(id='GUI-' + key, title=title, desktop='interact', session='desktop',
                steps='Open editor', assertion='Window is visible')
           for key, title in (('07', 'Open'), ('14', 'Type'), ('21', 'Camera'))]
    gui[-1]['camera_test_card'] = True
    visual = {'gui_checks': deepcopy(gui)}
    gui[-1]['station_visual'] = dict(case_id=7, case_code='EXAMPLE_7', visual_sha256='7' * 64)
    return visual, {'cases': smoke + [reboot, wake], 'gui_checks': gui}


class ReleaseInputTests(unittest.TestCase):
    def setUp(self):
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        self.root = Path(directory.name)
        self.original, self.source = inputs()
        self.path = self.root / 'visual-cases.json'

    def read(self, data):
        self.path.write_text(json.dumps(data), encoding='utf-8')
        return load_catalogue(self.path, component_root=self.root)

    def batch_source(self):
        self.source['batch_checks'] = [
            dict(id=f'TX-{n}', mode='titanx', titanx=[f'board_{n}'],
                 titanx_case_id=n, board_script_sha256=f'{n:064x}',
                 steps='inventory detail excluded') for n in range(10, 15)]
        return self.source

    def desktop_source(self):
        screen = dict(id='GUI-04', title='Desktop', steps='Observe', assertion='Visible',
                      desktop='observe', session='desktop')
        self.original['gui_checks'].insert(0, screen)
        self.source['gui_checks'].insert(0, deepcopy(screen))
        source = deepcopy(self.source)
        extra = source['desktop_checks'] = []
        for key, probe in PROBES.items():
            row = dict(id=key, title=probe, steps='Inspect', assertion='Confirmed',
                       desktop='interact', session='desktop', probe=probe,
                       required_inputs=['click_desktop'], internal_note='excluded')
            if probe in FIXTURES:
                row.update(fixture=FIXTURES[probe], steps='Open {sample}')
            elif probe in ('keyboard', 'writer', 'codium'):
                row['steps'] = 'Save {file}'
            elif probe == 'firefox':
                row['steps'] = 'Play {url}'
            extra.append(row)
        for n, row in enumerate(source['gui_checks'][:3] + extra, 100):
            row['station_visual'] = dict(case_id=n, case_code=f'EXAMPLE_{n}', visual_sha256=f'{n:064x}')
        return source

    def test_desktop_from_source_and_packaged_input_match(self):
        source = self.desktop_source()
        old = with_release_plan(self.original, self.source)
        self.assertFalse(any(c.get('both') for c in old['release_plan']['checks'] if c['id'] in BASICS))
        new = with_release_plan(self.original, source)
        extend_desktop(old, source)
        self.assertEqual(old, new)
        extend_desktop(old, source)
        self.assertEqual(old, new)
        self.assertNotIn('internal_note', json.dumps(new))
        self.assertEqual(17, len(self.read(new)['cases']))
        checks = {c['id']: c for c in new['release_plan']['checks']}
        self.assertEqual('open-window', checks['GUI-07']['input_proof'])
        self.assertEqual('edit-document', checks['GUI-14']['input_proof'])
        for key in (*BASICS, *PROBES):
            self.assertEqual('desktop', checks[key]['both']['target'])
            self.assertEqual(PROBES.get(key), checks[key].get('desktop_probe'))

    def test_partial_or_changed_desktop_extension_is_rejected(self):
        source = self.desktop_source()
        for change in (lambda r: r.pop(), lambda r: r[0].pop('station_visual'),
                       lambda r: r[1].update(probe='writer'), lambda r: r[0].update(steps='Save'),
                       lambda r: r[3].update(fixture='release-document.pdf'),
                       lambda r: r[-1].update(required_inputs=[])):
            altered = deepcopy(source)
            change(altered['desktop_checks'])
            with self.assertRaises(ValueError):
                with_release_plan(self.original, altered)
        new = with_release_plan(self.original, source)
        for key in ('GUI-04', 'GUI-14', 'GUI-39'):
            plan = deepcopy(new['release_plan'])
            next(row for row in plan['checks'] if row['id'] == key).pop('both')
            with self.assertRaises(ValueError):
                validate_index(plan, new['gui_checks'])
        source['gui_checks'][1]['steps'] = 'Changed'
        with self.assertRaises(ValueError):
            extend_desktop(new, source)

    def test_batch_keeps_the_existing_catalogue(self):
        source = self.batch_source()
        self.read(with_release_plan(self.original, source))
        before = self.path.read_bytes()
        raw = self.root / 'source.json'
        raw.write_text(json.dumps(source))
        stage_batch(self.root, raw)
        check_packaged_batch(self.root)
        output = self.root / BATCH_FILE
        self.assertEqual(before, self.path.read_bytes())
        self.assertNotIn('inventory detail', output.read_text())
        data = json.loads(output.read_text())
        self.assertEqual(data, batch_index(source))
        self.assertEqual(data['pins'][-1]['code'], 'board_14')
        data['pins'][0]['sha256'] = 'a' * 64
        output.write_text(json.dumps(data))
        with self.assertRaises(ValueError):
            check_packaged_batch(self.root)
        stage_batch(self.root)
        self.assertFalse(output.exists())

    def test_packaged_batch_is_revalidated_against_destination_catalogue(self):
        source = self.batch_source()
        self.read(with_release_plan(self.original, source))
        pins = batch_index(source)
        packaged = self.root / 'baseline.json'
        packaged.write_text(json.dumps(pins))
        stage_batch(self.root, packaged)
        destination = self.root / BATCH_FILE
        self.assertEqual(json.loads(destination.read_bytes()), pins)
        stage_batch(self.root)
        for edit in (lambda data: data['pins'][0].update(sha256='0' * 64),
                     lambda data: data['pins'][-1].update(target='pc'),
                     lambda data: data.update(cases=[])):
            bad = deepcopy(pins)
            edit(bad)
            packaged.write_text(json.dumps(bad))
            with self.assertRaises(ValueError):
                stage_batch(self.root, packaged)
            self.assertFalse(destination.exists())

    def test_optional_layer_packaging_keeps_original_order_and_targets(self):
        source = self.batch_source()
        board_ids = {
            'kernel': ['FW-01'], 'io': ['STO-01'], 'system': ['PKG-01'], 'media': ['GPU-01'],
            'desktop': ['PKG-05', 'SVC-01', 'SVC-02', 'USR-02', 'DSK-01', 'DSK-02', 'DSK-03', 'APP-01', 'APP-02'],
        }
        suites = {'system': ['system'], 'power': ['aging'],
                  'desktop': ['setup', 'login', 'desktop-basics', 'desktop', 'pinyin', 'applications',
                              'appearance', 'sound', 'camera', 'video-site']}
        groups = {'smoke': 21}
        layers = []

        def pin(n, target='board'):
            return dict(id=str(n), code=f'EXAMPLE_{n}', target=target, sha256=f'{n:064x}')

        for k in ['delivery', *board_ids, 'power']:
            layer = dict(key=k, title=k)
            layers.append(layer)
            if k in board_ids:
                layer.update(group_id=100 + len(layers), board=[])
                for key in board_ids[k]:
                    source['cases'].append(dict(id=key, title=key, mode='board'))
                    layer['board'].append(dict(check=key, ref=pin(len(source['cases']) + 100)))
            if k in suites:
                layer['station'] = suites[k]
                for name in suites[k]:
                    if name != 'video-site':
                        groups[name] = 21 + len(groups)
        layers[1]['daily'] = ['SYS-08', 'SYS-09', 'SYS-11', 'TX-13', 'TX-14']
        layers[4]['daily'] = ['TX-10', 'TX-11', 'TX-12']
        source['selection'] = dict(groups=groups, layers=layers, batch_titles=list('ABCDE'),
                                   rounds={'RBT-01': 3, 'PWR-02': 10, 'aging': 500},
                                   system=[dict(title='First', ref=pin(300)), dict(title='Then', ref=pin(301, 'pc'))])
        self.read(with_release_plan(self.original, source))
        original = self.path.read_bytes()
        raw = self.root / 'source.json'
        raw.write_text(json.dumps(source))
        stage_batch(self.root, raw)
        check_packaged_batch(self.root)
        self.assertEqual(original, self.path.read_bytes())
        self.assertEqual(source['selection'], json.loads((self.root / BATCH_FILE).read_bytes())['selection'])
        stage_batch(self.root)
        for alter in (lambda r: r['system'].reverse(),
                      lambda r: r.pop('rounds'),
                      lambda r: r['rounds'].update({'PWR-02': 500}),
                      lambda r: r['rounds'].update({'RBT-01': True}),
                      lambda r: r['rounds'].update(aging=10),
                      lambda r: r['layers'][1]['daily'].append('RBT-01'),
                      lambda r: r['layers'][4]['board'][0]['ref'].update(id='10'),
                      lambda r: r['layers'][5]['board'].pop(),
                      lambda r: r['layers'][5]['board'].reverse(),
                      lambda r: r['layers'][1].update(group_id=21),
                      lambda r: r['layers'][2]['board'][0].update(script='example'),
                      lambda r: r['groups'].update(smoke=True)):
            changed = deepcopy(source)
            alter(changed['selection'])
            raw.write_text(json.dumps(changed))
            with self.assertRaises(ValueError):
                stage_batch(self.root, raw)
            self.assertFalse((self.root / BATCH_FILE).exists())

    def test_batch_rejects_mismatched_or_non_board_references(self):
        source = self.batch_source()
        original = with_release_plan(self.original, source)['release_plan']
        for change in (lambda s: s['batch_checks'].pop(),
                       lambda s: s['cases'].reverse(),
                       lambda s: s['batch_checks'][0].update(titanx=['a', 'b']),
                       lambda s: s['batch_checks'][1].update(station_scripts={}),
                       lambda s: s['batch_checks'][2].update(mode='manual'),
                       lambda s: s['batch_checks'][3].update(titanx=['BOARD_10']),
                       lambda s: s['batch_checks'][3].update(id='TX-4', titanx_case_id=4),
                       lambda s: s['batch_checks'][4].update(board_script_sha256='x' * 64),
                       lambda s: s['cases'][1].update(titanx=['DIFFERENT'])):
            bad = deepcopy(source)
            change(bad)
            with self.assertRaises(ValueError):
                validate_batch(batch_index(bad), original)
        doc = batch_index(source)
        doc['pins'][4]['script'] = 'forbidden'
        with self.assertRaises(ValueError):
            validate_batch(doc, original)

    def test_pinned_inputs_and_revision(self):
        self.source['cases'][0]['command'] = 'ignored source field'
        old = self.read(self.original)
        suite = with_release_plan(self.original, self.source)
        self.assertNotIn('ignored source field', json.dumps(suite))
        self.assertEqual(suite['gui_checks'], self.original['gui_checks'])
        checks = suite['release_plan']['checks']
        self.assertEqual([checks[3][key]['id'] for key in ('k1', 'k3')], ['4', '5'])
        self.assertEqual(checks[-1]['mode'], 'manual')
        self.assertEqual(checks[-1]['both']['target'], 'desktop')
        new = self.read(suite)
        self.assertNotEqual(old['revision'], new['revision'])
        self.assertEqual([c.get('input_proof') for c in new['cases']], ['open-window', 'edit-document', None])
        self.assertTrue(all(c['required_system'] == 'debian' for c in new['cases']))
        checks[3]['k1']['sha256'] = 'a' * 64
        self.assertNotEqual(self.read(suite)['revision'], new['revision'])
        self.assertEqual(self.read(self.original), old)

    def test_never_import_unchecked_actions_or_ambiguous_references(self):
        for mutate in (
            lambda c: c[0].update(command='unexpected'),
            lambda c: c[0]['both'].update(steps=[]),
            lambda c: c[0]['both'].update(target='pc'),
            lambda c: c[0]['both'].update(sha256='a' * 63),
            lambda c: c[1]['both'].update(id='1'),
            lambda c: c[1]['both'].update(code='EXAMPLE_1'),
            lambda c: c[3].pop('k1'),
            lambda c: c[3].update(both=c[3]['k3']),
            lambda c: c[4].update(mode='manual'),
            lambda c: c[-1].update(mode='desktop'),
            lambda c: c[-2].pop('input_proof'),
            lambda c: c[-2].update(input_proof='open-window'),
            lambda c: c.pop(),
            lambda c: c.append(c[-1]),
        ):
            with self.subTest(line=mutate.__code__.co_firstlineno):
                suite = with_release_plan(self.original, self.source)
                mutate(suite['release_plan']['checks'])
                with self.assertRaises(ValueError):
                    self.read(suite)
        for field in ('steps', 'session', 'required_inputs', 'input_limits', 'login_action'):
            with self.subTest(field=field):
                bad = deepcopy(self.source)
                bad['gui_checks'][0][field] = 'changed'
                with self.assertRaises(ValueError):
                    with_release_plan(self.original, bad)

    def test_cli_does_not_modify_or_replace_either_source(self):
        self.read(self.original)
        src = self.root / 'source.json'
        src.write_text(json.dumps(self.source), encoding='utf-8')
        original = src.read_bytes(), self.path.read_bytes()
        output = self.root / 'generated.json'
        argv = [sys.executable, '-m', 'tools.release_inputs.selftest', '--source', src,
                '--visual-cases', self.path, '--output', output]
        result = subprocess.run(argv, capture_output=True, check=True)
        self.assertIn(b'8 checks', result.stdout)
        self.assertEqual(len(load_catalogue(output)['cases']), 3)
        data = output.read_bytes()
        self.assertNotEqual(subprocess.run(argv, capture_output=True).returncode, 0)
        self.assertEqual(data, output.read_bytes())
        self.assertEqual(original, (src.read_bytes(), self.path.read_bytes()))
