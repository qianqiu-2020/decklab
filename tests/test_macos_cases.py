"""Exercise the same catalogue and bundle validators as the macOS build."""
import hashlib
import json
import os
from pathlib import Path
import socket
import struct
import tempfile
import unittest
from unittest import mock
from urllib.error import HTTPError
import zipfile

from test_selftest_inputs import inputs
from tools import build_visual_runner as runner, macos_cases as cases
from tools.check_macos_cases import _check_addresses, check_cases
from tools.release_inputs import selftest, visual_fixtures


HEADER = struct.pack('<IIII', 0xFEEDFACF, 0x0100000C, 0, 2).ljust(64, b'\0')


def write_runner(root):
    program = root / cases.RUNNER
    program.write_bytes(HEADER)
    program.chmod(0o755)
    notices = root / runner.NOTICES
    notices.mkdir(parents=True)
    archive = notices / runner.LICENSE_ARCHIVE
    license_file = runner.PRAISON_LICENSE.read_bytes()
    with zipfile.ZipFile(archive, 'w') as bundle:
        bundle.writestr('praisonai-0.2.0/LICENSE', license_file)
    record = {'schema': 1, 'engine': 'praisonai-rust', 'rust': runner.RUST, 'platform': cases.PLATFORM,
              'target': runner.TARGETS[cases.PLATFORM], 'binary_sha256': runner.sha256(program),
              'licenses_sha256': runner.sha256(archive), 'sources': runner.source_digests(),
              'dependencies': {'praisonai-0.2.0': {'files': {'LICENSE': hashlib.sha256(license_file).hexdigest()}}}}
    (notices / 'source.json').write_text(json.dumps(record))


def write_team(root):
    visual, source = inputs()
    source['batch_checks'] = [
        dict(id=f'TX-{n}', mode='titanx', titanx=[f'board_{n}'], titanx_case_id=n,
             board_script_sha256=f'{n:064x}') for n in range(10, 15)]
    catalogue = selftest.with_release_plan(visual, source)
    (root / 'legacy-components.json').write_text('{}')
    (root / 'visual-cases.json').write_text(json.dumps(catalogue))
    (root / selftest.BATCH_FILE).write_text(json.dumps(selftest.batch_index(source)))
    (root / 'visual-fixtures').mkdir()
    for name in visual_fixtures.NAMES:
        (root / 'visual-fixtures' / name).write_bytes(b'fixture')
    (root / 'titanx').mkdir()
    files = {}
    for name, marker in [('edge', b'decklab-personal'), ('case-cli', b'managed_board')]:
        program = root / 'titanx' / name
        program.write_bytes(HEADER + marker)
        program.chmod(0o755)
        files[name] = runner.sha256(program)
    manifest = {'schema': 1, 'component': 'titanx', 'platform': cases.PLATFORM,
                'edition': 'internal', 'files': files}
    (root / 'titanx/manifest.json').write_text(json.dumps(manifest))
    return files


@unittest.skipUnless(os.name == 'posix', 'Unix execute permissions required')
class MacCasesTests(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.source = Path(temp.name) / 'reviewed inputs'
        self.output = Path(temp.name) / 'test bundle'
        self.source.mkdir()
        write_runner(self.source)

    def stage(self, internal=False):
        return cases.stage(self.source, self.output, internal=internal)

    def test_standalone(self):
        self.assertEqual(cases.executables({'decklab': {}, 'index.html': {}}), ())
        with self.assertRaises(ValueError):
            self.stage(internal=True)
        self.assertFalse(self.output.exists())
        result = self.stage()
        self.assertFalse(result['titanx_worker'])
        self.assertEqual(result['visual_cases'], 0)
        self.assertEqual(runner.verify(self.output, cases.PLATFORM), result['visual_runner'])
        self.assertEqual(cases.executables(cases.PUBLIC), (cases.RUNNER,))
        self.assertEqual({p.relative_to(self.output).as_posix() for p in self.output.rglob('*') if p.is_file()},
                         cases.PUBLIC)
        with self.assertRaises(ValueError):
            self.stage()

    def test_team_explicit_and_complete(self):
        files = write_team(self.source)
        with self.assertRaises(ValueError):
            self.stage()
        self.assertFalse(self.output.exists())
        result = self.stage(internal=True)
        self.assertTrue(result['titanx_worker'])
        self.assertEqual(result['titanx_files'], files)
        self.assertEqual(result['visual_cases'], 3)
        inventory = cases.PUBLIC | cases.TEAM | cases.WORKER
        self.assertEqual(cases.executables(inventory), (cases.RUNNER, *cases.PROGRAMS))
        for path in inventory:
            self.assertEqual((self.output / path).read_bytes(), (self.source / path).read_bytes())
            with self.subTest(path=path), self.assertRaises(ValueError):
                cases.executables(inventory - {path})

    def test_reject_mixed_unknown_and_linked_inputs(self):
        write_team(self.source)
        for path in ('device-agent.json', 'titanx/titanx-personal.json', 'third-party/visual-runner/extra'):
            with self.subTest(path=path), self.assertRaises(ValueError):
                (self.source / path).write_text('{}')
                self.stage(internal=True)
            (self.source / path).unlink()
        program = self.source / cases.RUNNER
        program.chmod(0o644)
        with self.assertRaises(ValueError):
            runner.verify(self.source, cases.PLATFORM)
        program.unlink()
        program.symlink_to('titanx/edge')
        with self.assertRaises(ValueError):
            self.stage(internal=True)

    def test_reject_stale_and_incompatible(self):
        manifest = self.source / runner.NOTICES / 'source.json'
        doc = json.loads(manifest.read_text())
        for key, value in [('rust', '0.1'), ('target', 'x86_64-apple-darwin'), ('sources', {})]:
            manifest.write_text(json.dumps({**doc, key: value}))
            with self.subTest(key=key), self.assertRaises(ValueError):
                runner.verify(self.source, cases.PLATFORM)
        write_team(self.source)
        for name in cases.PROGRAMS:
            program = self.source / name
            original = program.read_bytes()
            for payload in (original + b'wrong digest', HEADER, b'ELF' + original):
                program.write_bytes(payload)
                with self.subTest(name=name), self.assertRaises(ValueError):
                    cases.verify_worker(self.source)
            program.write_bytes(original)
            program.chmod(0o644)
            with self.assertRaises(ValueError):
                cases.verify_worker(self.source)
            program.chmod(0o755)

    def test_reject_ambiguous_input(self):
        manifest = self.source / runner.NOTICES / 'source.json'
        original = manifest.read_text()
        for raw in [original.replace('{', '{"schema":1,', 1),
                    original.replace('{', '{"unknown":1,', 1),
                    original.replace('"schema": 1', '"schema": true')]:
            manifest.write_text(raw)
            with self.assertRaises(ValueError):
                self.stage()
            self.assertFalse(self.output.exists())

    def test_reject_unknown_catalogue_and_stale_batch(self):
        write_team(self.source)
        for name in ('visual-cases.json', selftest.BATCH_FILE):
            path = self.source / name
            data = path.read_bytes()
            path.write_text('{"unknown":true}')
            with self.subTest(name=name), self.assertRaises((ValueError, KeyError)):
                self.stage(internal=True)
            path.write_bytes(data)
            self.output = self.output.with_name('other')


@unittest.skipUnless(os.name == 'posix', 'Agent socket required')
class MacFixtureTests(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory(dir='/tmp')
        self.addCleanup(temp.cleanup)
        self.root = Path(temp.name)
        self.base = self.root / 'Station Data'
        self.ports = self.root / 'ports'
        self.base.mkdir()
        self.ports.mkdir()
        self.metadata = self.root / 'installation.json'
        self.metadata.write_text(json.dumps(dict(platform='darwin-arm64', profile='macos-complete',
                                                 visual_cases=0, titanx_worker=False)))
        agent = socket.socket(socket.AF_UNIX)
        self.addCleanup(agent.close)
        agent.bind(str(self.base / 'agent.sock'))
        self.snapshot = dict(by_path=str(self.ports), devices=[dict(by_path='fixture', alive=True)])
        self.revoked = False
        self.saved = None
        self.graphics = dict(visual_cases=True, desktop_available=True)
        self.maintainer = dict(can_configure=False, case_tools=False, visual_cases=False,
                               desktop_available=True, board_commands=True, terminal_observe=True)
        self.requests = []
        self.calls = []
        self.catalog = dict(cases=[], revision='', desktop_available=True,
                            debian_release_template=False, initial_user_supported=True,
                            local_login_sequence_supported=True, pinyin_input_supported=True,
                            desktop_usb_supported=True, session_handoff_supported=True)
        self.mcp_catalog = self.catalog.copy()

    def api(self, path, data=None, auth=None):
        self.calls.append(path)
        if path == '/api/devices':
            return self.snapshot
        if path == '/api/visual-case-catalog':
            return self.catalog
        if path == '/api/device-agent':
            if auth:
                self.assertEqual(auth, 'test')
                return self.maintainer
            return self.saved or dict(self.graphics, case_tools=True, model_url_guard=True,
                                      configured=False, config_revision='1' * 32)
        if path == '/api/device-agent/config':
            self.requests.append(data['request_id'])
            if self.saved and data['expected_revision'] != self.saved['config_revision']:
                raise HTTPError(path, 409, 'stale', None, None)
            target = self.base / 'device-agent.json'
            target.touch(mode=0o600)
            self.saved = dict(self.graphics, url=data['url'], config_revision=data['request_id'], model_url_guard=True,
                              configured=True, available=True, runtime='ready', case_tools=True)
            return self.saved
        if path == '/api/agent-share':
            return dict(token='test', grant=dict(id='one'))
        if path == '/mcp':
            self.assertEqual(auth, 'test')
            self.assertEqual(data['params']['name'], 'list_visual_cases')
            if self.revoked:
                raise HTTPError(path, 401, 'revoked', None, None)
            return dict(result=dict(structuredContent=self.mcp_catalog))
        if path == '/api/agent-revoke':
            self.assertEqual(data, dict(id='one'))
            self.revoked = True
            return dict(ok=True)
        self.fail('Unexpected request ' + path)

    def test_only_validated_team_defaults_reach_first_setup(self):
        addresses = dict(DECKLAB_DEVICE_AGENT_URL='https://model.example.test/v1',
                         DECKLAB_TITANX_API_URL='https://cases.example.test/',
                         DECKLAB_TITANX_BROKER='ssl://broker.example.test:8883',
                         DECKLAB_IMAGE_INTERNAL_BROWSE='https://images.example.test/')
        (self.root / 'station-defaults.json').write_text(json.dumps(addresses))
        access = dict(internal_image_catalog=True, prefer_internal_images=True)
        team = dict(api_url='https://cases.example.test', broker=addresses['DECKLAB_TITANX_BROKER'])

        def status(path):
            self.assertEqual(path, '/api/access')
            return access

        self.assertEqual(_check_addresses(status, self.root, team), 'https://model.example.test/v1/chat/completions')
        for invalid in (None, dict(team, broker=''), dict(team, api_url='')):
            with self.assertRaises(RuntimeError):
                _check_addresses(status, self.root, invalid)
        access['prefer_internal_images'] = False
        with self.assertRaises(RuntimeError):
            _check_addresses(status, self.root, team)
        with self.assertRaisesRegex(RuntimeError, 'Only internal'):
            check_cases(self.api, self.root, self.base)
        self.assertFalse(self.requests)

    def test_reopen_keeps_the_first_model_revision(self):
        revision = check_cases(self.api, self.root, self.base)
        self.assertEqual(self.requests[0], revision)
        self.assertEqual(len(set(self.requests)), 2)
        self.assertTrue(self.revoked)
        self.assertEqual(check_cases(self.api, self.root, self.base, revision=revision), revision)
        self.assertEqual(len(self.requests), 2)
        with self.assertRaises(RuntimeError):
            check_cases(self.api, self.root, self.base, revision='rev-changed')

    def test_assistant_rejects_wrong_tools_before_configuring(self):
        for status, flag in [(self.graphics, 'desktop_available'), (self.graphics, 'visual_cases'),
                             (self.maintainer, 'visual_cases'), (self.maintainer, 'board_commands')]:
            with self.subTest(flag=flag):
                status[flag] = not status[flag]
                self.revoked = False
                with self.assertRaisesRegex(RuntimeError, 'assistant'):
                    check_cases(self.api, self.root, self.base)
                self.assertTrue(self.revoked)
                self.assertFalse(self.requests)
                status[flag] = not status[flag]

    def test_graphical_catalogues_agree_before_configuring(self):
        for channel, catalog in [('Web', self.catalog), ('MCP', self.mcp_catalog)]:
            for key, value in [('desktop_available', False), ('desktop_available', None),
                               ('desktop_usb_supported', False), ('revision', None)]:
                with self.subTest(channel=channel, key=key, value=value):
                    self.revoked = False
                    with mock.patch.dict(catalog, {key: value}):
                        with self.assertRaisesRegex(RuntimeError, 'catalogue'):
                            check_cases(self.api, self.root, self.base)
                    self.assertEqual(self.revoked, channel == 'MCP')
                    self.assertFalse(self.requests)
        self.revoked = False
        self.mcp_catalog['revision'] = 'b' * 64
        with self.assertRaisesRegex(RuntimeError, 'catalogue'):
            check_cases(self.api, self.root, self.base)
        self.assertTrue(self.revoked)
        self.assertFalse(self.requests)

    def test_reject_real_or_foreign_station_before_writes(self):
        for snapshot in [dict(by_path='/dev', devices=[]),
                         dict(by_path=str(self.ports), devices=[dict(alive=True, by_path='other')])]:
            self.snapshot = snapshot
            with self.subTest(snapshot=snapshot), self.assertRaises(RuntimeError):
                check_cases(self.api, self.root, self.base)
        self.assertEqual(self.calls, ['/api/devices', '/api/devices'])

    def test_legacy_preview_does_not_access_the_station(self):
        for profile in ('macos-preview', 'macos-usb-preview'):
            self.metadata.write_text(json.dumps(dict(profile=profile, platform='darwin-arm64')))
            self.assertIsNone(check_cases(self.api, self.root, self.base))
        self.assertFalse(self.calls)


if __name__ == '__main__':
    unittest.main()
