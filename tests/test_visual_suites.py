"""Validate the graphical case data staged for Linux and Windows builds."""
import json
from pathlib import Path
import tempfile
import unittest

from tools.release_inputs.visual_suites import load_catalogue


def write_desktop_catalogue(directory):
    # Shadow any organisation catalogue installed on the machine running the tests.
    row = dict(id='SCREEN', title='Desktop', session='desktop', desktop='observe',
               steps='Capture the desktop', assertion='The desktop is visible')
    (Path(directory) / 'visual-cases.json').write_text(json.dumps({'gui_checks': [row]}))


class VisualSuiteTests(unittest.TestCase):
    def setUp(self):
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        self.root = Path(directory.name)
        self.path = self.root / 'visual-cases.json'

    def catalogue(self, *rows, **options):
        self.path.write_bytes(json.dumps(dict(gui_checks=rows, **options)).encode())
        return load_catalogue(self.path, component_root=self.root)

    def test_catalogue_requires_explicit_login_primitives(self):
        base = dict(id='LOGIN-EXAMPLE', title='Sign in', session='login', desktop='interact',
                    steps='Use the dedicated account', assertion='Observe the new desktop')
        for fields in ({}, {'login_action': 'other'}, {'session': 'desktop', 'login_action': 'sign-in'}):
            with self.subTest(fields=fields):
                with self.assertRaises(ValueError) as failure:
                    self.catalogue({**base, **fields})
                self.assertIn('login_action', str(failure.exception.__cause__))
        revisions = set()
        for action in ('reject-password', 'sign-in', 'lock-unlock', 'logout-login'):
            loaded = self.catalogue(dict(base, login_action=action))
            self.assertEqual(loaded['cases'][0]['login_action'], action)
            revisions.add(loaded['revision'])
        self.assertEqual(len(revisions), 4)

    def test_catalogue_input_limits_cover_required_actions(self):
        case = dict(id='LIMITED-DEMO', title='Open menu', session='desktop', desktop='interact',
                    steps='Open the menu once', assertion='The menu is visible', required_inputs=['click_desktop'])
        for invalid in ({'press_desktop_key': 1}, {'click_desktop': True}, {'click_desktop': 21}):
            with self.subTest(invalid=invalid), self.assertRaises(ValueError):
                self.catalogue(dict(case, input_limits=invalid))
        limited = dict(case, input_limits={'click_desktop': 1})
        for fields in ({'desktop': 'observe'}, {'session': 'login', 'login_action': 'sign-in'},
                       {'required_inputs': ['click_desktop', 'click_desktop']}):
            with self.subTest(fields=fields), self.assertRaises(ValueError):
                self.catalogue({**limited, **fields})
        loaded = self.catalogue(limited)
        self.assertEqual(loaded['cases'][0]['input_limits'], {'click_desktop': 1})
        self.assertNotEqual(self.catalogue(case)['revision'], loaded['revision'])

    def test_media_references_and_catalogue_identity(self):
        row = dict(id='IMAGE', title='图片', session='desktop', desktop='observe',
                   steps='Open {sample}', assertion='Image visible', fixture='release-image.png')
        loaded = self.catalogue(row, media_test_user='fixture')
        self.assertEqual(loaded['cases'][0]['fixture'], row['fixture'])
        self.assertEqual(loaded['media_test_user'], 'fixture')
        self.assertNotEqual(loaded['revision'], self.catalogue(row, media_test_user='other')['revision'])
        with self.assertRaises(ValueError):
            self.catalogue(row, media_test_user='../other')
        with self.assertRaises(ValueError):
            self.catalogue(row, row)
        for fields in ({'fixture': '../release-image.png'}, {'steps': 'Open it'}, {'camera_test_card': 1}):
            with self.subTest(fields=fields), self.assertRaises(ValueError):
                self.catalogue({**row, **fields})

    def test_catalogue_file_and_case_limits(self):
        write_desktop_catalogue(self.root)
        raw = self.path.read_bytes()
        self.path.write_bytes(raw.ljust(512 * 1024))
        loaded = load_catalogue(self.path, component_root=self.root)
        self.assertEqual([row['id'] for row in loaded['cases']], ['SCREEN'])
        self.path.write_bytes(raw.ljust(512 * 1024 + 1))
        with self.assertRaises(ValueError):
            load_catalogue(self.path, component_root=self.root)
        row, = json.loads(raw)['gui_checks']
        with self.assertRaises(ValueError):
            self.catalogue(*(dict(row, id=str(i)) for i in range(101)))
