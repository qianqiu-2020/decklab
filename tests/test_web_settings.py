"""Web settings use temporary storage and never start a board collector."""
from copy import deepcopy
import io
import json
import os
import re
from pathlib import Path
import stat
import subprocess
import sys
import tempfile
import unittest
from unittest import mock
from types import SimpleNamespace

from decklab_core.web_settings import WebSettings, SettingsError, REDACTED, DEFAULTS, _atomic, load_environment
from decklab_core.control_server import ControlHandler
from decklab_core.agent_grants import AgentGrantStore
from decklab_core.hardware import HardwareBook


SCOPED_HA = 'https://scoped.example.test'
OTHER_SCOPED_HA = 'https://second-scoped.example.test'
LEGACY_HA = 'https://legacy.example.test'
SCOPE_TOKEN = 'fixture-controller-a-token'


def ha_downgrade_fixture():
    def slot(serial, controller):
        return {'serial': serial, 'name': controller, 'area': 'fixture', 'allow_agent': False,
                'entities': {'reset': f'button.{controller}_board_0_reset'}}

    return {'version': 1, 'environment': {'BAUD': '9600'}, 'documents': {'hardware': {'home_assistant': {
        SCOPED_HA: {'secret_token': 'fixture-disabled-legacy-token',
                    'controller_tokens': {'controllera': SCOPE_TOKEN, 'controllerb': 'fixture-controller-b-token'},
                    'slots': {'controllera/0': slot('TEST-A', 'controllera'),
                              'controllerb/0': slot('TEST-B', 'controllerb'),
                              'controllerd/0': slot('TEST-D', 'controllerd')}},
        OTHER_SCOPED_HA: {'controller_tokens': {'controllere': 'fixture-unbound-controller-token'}, 'slots': {}},
        LEGACY_HA: {'secret_token': 'fixture-legacy-token', 'slots': {'controllerc/0': slot('TEST-C', 'controllerc')}},
    }}}}


class SettingsTests(unittest.TestCase):
    def setUp(self):
        self.folder = tempfile.TemporaryDirectory()
        self.addCleanup(self.folder.cleanup)
        self.path = Path(self.folder.name) / 'web-settings.json'
        self.settings = WebSettings(self.path, {'DECKLAB_BASE': self.folder.name})

    def patch(self, **environment):
        return {'version': 1, 'environment': environment}

    def save(self, document, preview=False):
        return self.settings.save(document, self.settings.snapshot()['revision'], preview)

    def test_os_credentials_are_masked_and_retained_when_saving_an_existing_row(self):
        profiles = {'login_defaults': {'debian': {'ssh_user':'test-board', 'ssh_password':'fixture-password'}}}
        self.save({'version': 1, 'documents': {'profiles': profiles}})
        public = self.settings.snapshot()
        editable = public['configuration']['documents']['profiles']
        self.assertEqual(editable['login_defaults']['debian']['ssh_password'], REDACTED)
        editable['login_defaults']['debian']['ssh_user'] = 'another-user'
        self.save({'version': 1, 'documents': {'profiles': editable}})
        with mock.patch.dict(os.environ, {}, clear=True):
            from decklab_core.profiles import ProfileBook
            load_environment(self.path)
            book = ProfileBook.from_env()
            profile = book.login_profile(book.resolve(), 'debian')
            self.assertEqual((profile.ssh_user, profile.ssh_password), ('another-user', 'fixture-password'))

    def test_team_catalogue_is_live_and_token_stays_private(self):
        from decklab_core.team_cases import TeamCases
        origin = 'https://platform.example.test'
        before = self.settings.snapshot()
        self.save(self.patch(TEAM_CATALOGUE_URL=origin, TEAM_CATALOGUE_TOKEN='dummy-key'))
        after = self.settings.snapshot()
        self.assertEqual(after['restart_revision'], before['restart_revision'])
        self.assertNotEqual(after['revision'], before['revision'])
        self.assertEqual(after['configuration']['environment']['TEAM_CATALOGUE_TOKEN'], REDACTED)
        with mock.patch('decklab_core.config.SETTINGS', self.settings):
            self.assertEqual(TeamCases.configured().host, 'platform.example.test')
        with mock.patch.dict(os.environ, {}, clear=True):
            load_environment(self.path)
            self.assertNotIn('DECKLAB_TEAM_CATALOGUE_TOKEN', os.environ)
        with self.assertRaises(SettingsError):
            self.save(self.patch(TEAM_CATALOGUE_URL='https://other.example.test'))
        with self.assertRaises(SettingsError):
            self.save(self.patch(TEAM_CATALOGUE_URL='http://other.example.test', TEAM_CATALOGUE_TOKEN='dummy'))
        self.save(self.patch(BAUD='9600'))
        self.assertNotEqual(after['restart_revision'], self.settings.snapshot()['restart_revision'])

    def test_browser_groups_render_every_field_offered_by_server(self):
        catalog = Path(__file__).parents[1] / 'frontend/src/browser-modules/settings/catalog.ts'
        source = catalog.read_text(encoding='utf-8')
        groups = source.split('const groups:', 1)[1].split('const labels:', 1)[0]
        names = re.findall(r"'([A-Z][A-Z0-9_]*)'", groups)
        self.assertEqual(len(names), len(set(names)), 'a field must have one settings location')
        self.assertEqual(set(names), {field['name'] for field in self.settings.snapshot()['fields']})

    def test_public_origin_accepts_only_https_origins_and_is_web_scoped(self):
        from decklab_core.network import station_https_origin
        field = next(item for item in self.settings.snapshot()['fields'] if item['name'] == 'PUBLIC_ORIGIN')
        self.assertEqual(field['restart'], 'control')
        self.assertEqual(station_https_origin(''), '')
        for configured, expected in [('https://Station.example.test:443/', 'https://station.example.test'),
                                     ('https://[2001:db8::1]:9443', 'https://[2001:db8::1]:9443')]:
            self.assertEqual(station_https_origin(configured), expected)
            self.save(self.patch(PUBLIC_ORIGIN=configured))
        for invalid in ('http://station.example.test', 'https://station.example.test/a', 'https://user@host',
                        'https://host/#', 'https://host/?', 'https://bad host', 'https://host:0',
                        'https://host:99999', 'https://x..test', 'https://0x7f000001', 'https://host\\other'):
            with self.subTest(invalid=invalid), self.assertRaises(SettingsError):
                self.save(self.patch(PUBLIC_ORIGIN=invalid))

    def test_k3_usb_speed_is_a_live_hardware_setting(self):
        before = self.settings.snapshot()
        self.assertEqual(before['configuration']['environment']['FLASH_K3_USB_SPEED'], 'auto')
        self.save(self.patch(FLASH_K3_USB_SPEED='usb2'))
        after = self.settings.snapshot()
        self.assertEqual(after['configuration']['environment']['FLASH_K3_USB_SPEED'], 'usb2')
        self.assertEqual(after['restart_revision'], before['restart_revision'])
        self.assertNotEqual(after['revision'], before['revision'])
        with self.assertRaises(SettingsError):
            self.save(self.patch(FLASH_K3_USB_SPEED='usb3-only'))

    def test_redacted_round_trip_preserves_all_secrets_and_changes_other_values(self):
        self.save({'version': 1, 'environment': {'AUTH_TOKEN': 'owner-password'}, 'documents': {
            'agent_tokens': {'codex': 'x' * 32}, 'profiles': {'profiles': {'test': {'ssh_password': 'private'}}}}})
        public = self.settings.snapshot()
        self.assertEqual(public['configuration']['environment']['AUTH_TOKEN'], REDACTED)
        self.assertEqual(public['configuration']['documents']['agent_tokens'], {'codex': REDACTED})
        self.assertNotIn('owner-password', json.dumps(public))
        self.assertNotIn('private', json.dumps(public))
        public['configuration']['environment']['PORT'] = '9000'
        self.save(public['configuration'])
        private = self.settings.snapshot(True)['configuration']
        self.assertEqual(private['environment']['AUTH_TOKEN'], 'owner-password')
        self.assertEqual(private['documents']['agent_tokens']['codex'], 'x' * 32)
        self.assertEqual(private['documents']['profiles']['profiles']['test']['ssh_password'], 'private')
        self.assertEqual(private['environment']['PORT'], '9000')
        if os.name == 'posix':
            self.assertEqual(stat.S_IMODE(self.path.stat().st_mode), 0o600)

    def test_scoped_ha_can_be_hidden_from_older_collectors_and_restored_after_an_old_settings_edit(self):
        document = ha_downgrade_fixture()
        self.save(document)
        projected = json.loads(self.path.read_text())
        hardware = projected['documents']['hardware']['home_assistant']
        self.assertEqual(hardware[LEGACY_HA], document['documents']['hardware']['home_assistant'][LEGACY_HA])
        self.assertEqual(len(hardware), 2)
        placeholder = next(value for origin, value in hardware.items() if origin != LEGACY_HA)
        self.assertEqual(set(placeholder), {'secret_token', 'slots'})
        self.assertEqual(placeholder['slots'], {})
        for secret in (SCOPE_TOKEN, 'fixture-controller-b-token', 'fixture-disabled-legacy-token',
                       'fixture-unbound-controller-token'):
            self.assertNotIn(secret, self.path.read_text())
        if os.name == 'posix':
            self.assertEqual(stat.S_IMODE(self.settings._ha_scope_path.stat().st_mode), 0o600)
        projected['environment']['BAUD'] = '19200'
        _atomic(self.path, json.dumps(projected).encode())
        self.assertEqual(self.settings.read(), document | {'environment': {'BAUD': '19200'}})
        public = self.settings.snapshot()['configuration']['documents']['hardware']
        self.assertEqual(public['home_assistant'][SCOPED_HA]['controller_tokens'], REDACTED)
        with mock.patch.dict(os.environ, {}, clear=True):
            load_environment(self.path)
            self.assertEqual(HardwareBook.from_env().command('TEST-A', 'reset', 'web').token, SCOPE_TOKEN)
        self.save({'version': 1, 'documents': {'hardware': {}}})
        self.assertFalse(self.settings._ha_scope_path.exists())

    def test_failed_settings_commit_keeps_the_previous_scoped_binding(self):
        document = ha_downgrade_fixture()
        self.save(document)
        committed = self.path.read_bytes()
        rotated = 'fixture-new-controller-a-token'
        updated = deepcopy(document)
        updated['documents']['hardware']['home_assistant'][SCOPED_HA]['controller_tokens']['controllera'] = rotated

        def fail_main_file(path, data):
            if path == self.path:
                raise OSError('fixture replace failure')
            _atomic(path, data)

        with mock.patch('decklab_core.web_settings._atomic', side_effect=fail_main_file):
            with self.assertRaisesRegex(OSError, 'replace failure'):
                self.save(updated)
        self.assertEqual(self.path.read_bytes(), committed)
        self.assertEqual(self.settings.read(), document)
        self.save(updated)
        self.assertEqual(self.settings.read(), updated)
        self.assertEqual(len(json.loads(self.settings._ha_scope_path.read_text())['scopes']), 2)

    def test_scoped_ha_sidecar_must_match_the_committed_origin(self):
        self.save(ha_downgrade_fixture())
        sidecar = self.settings._ha_scope_path
        uncommitted = json.loads(sidecar.read_text())
        first = next(iter(uncommitted['scopes'].values()))
        first['origin'] = 'https://other.example.test'
        _atomic(sidecar, json.dumps(uncommitted).encode())
        with self.assertRaisesRegex(SettingsError, '凭据与配置不匹配'):
            self.settings.read()
        sidecar.unlink()
        with self.assertRaisesRegex(SettingsError, '凭据档案无法读取'):
            self.settings.read()

    def test_existing_inline_scoped_ha_migrates_only_when_settings_are_saved(self):
        document = ha_downgrade_fixture()
        _atomic(self.path, json.dumps(document).encode())
        self.assertEqual(self.settings.read(), document)
        self.assertFalse(self.settings._ha_scope_path.exists())
        self.save(self.patch())
        self.assertTrue(self.settings._ha_scope_path.exists())
        self.assertEqual(self.settings.read(), document)
        self.assertNotIn(SCOPE_TOKEN, self.path.read_text())

    def test_patch_and_explicit_empty_clear_are_distinct(self):
        self.save({'version': 1, 'environment': {'PORT': '9000'}, 'documents': {'profiles': {'profiles': {'one': {}}}}})
        self.save(self.patch(BAUD='9600'))
        private = self.settings.effective()
        self.assertEqual(private['environment']['PORT'], '9000')
        self.assertIn('one', private['documents']['profiles']['profiles'])
        self.save({'version': 1, 'documents': {'profiles': {}}})
        self.assertEqual(self.settings.effective()['documents']['profiles'], {})

    def test_save_preserves_environment_defaults_and_external_documents(self):
        path = self.path.parent / 'profiles.json'
        path.write_text('{"profiles":{"original":{}}}', encoding='utf-8')
        self.settings.environment.update(DECKLAB_PROFILES=str(path), DECKLAB_SHARE_SECONDS='7200')
        self.save(self.patch(BAUD='9600'))
        self.assertEqual(self.settings.read(), {
            'version': 1, 'environment': {'BAUD': '9600'}, 'documents': {},
        })
        self.settings.environment['DECKLAB_SHARE_SECONDS'] = '3600'
        path.write_text('{"profiles":{"updated":{}}}', encoding='utf-8')
        effective = self.settings.effective()
        self.assertEqual(effective['environment']['SHARE_SECONDS'], '3600')
        self.assertEqual(effective['documents']['profiles'], {'profiles': {'updated': {}}})

    def test_configuration_path_is_checked_before_save_and_changes_effective_document(self):
        missing = self.path.parent / 'missing.json'
        with self.assertRaisesRegex(SettingsError, '无法读取配置文档'):
            self.save(self.patch(PROFILES=str(missing)))
        self.assertFalse(self.path.exists())
        path = self.path.parent / 'available.json'
        path.write_text('{"profiles":{"ready":{}}}', encoding='utf-8')
        self.assertEqual(self.save(self.patch(PROFILES=str(path)), preview=True)['changes'],
                         ['PROFILES', 'document:profiles'])
        self.save(self.patch(PROFILES=str(path)))
        self.assertEqual(self.settings.read()['documents'], {})
        self.assertEqual(self.settings.effective()['documents']['profiles'], {'profiles': {'ready': {}}})

    def test_control_provider_preview_and_save_never_read_credentials_or_send_requests(self):
        document = {'version': 1, 'documents': {'hardware': {'boards': {'SN': {'control': {
            'provider': 'bmc', 'url': 'https://bmc.example', 'board': 'test-board-b',
            'module_index': 47, 'usb_port': '1-8.3',
            'credentials_file': str(self.path.parent / 'missing-credentials.json'), 'actions': ['reset']}}}}}}
        with mock.patch('decklab_core.board_control._credentials', side_effect=AssertionError('must not execute')), \
                mock.patch('decklab_core.board_control.build_opener', side_effect=AssertionError('must not connect')):
            self.save(document, preview=True)
            self.save(document)
        self.assertEqual(self.settings.effective()['documents']['hardware'], document['documents']['hardware'])

    def test_retention_days_and_marked_archive_choice_can_be_saved_together(self):
        document = self.patch(LOG_RETENTION_DAYS='30', LOG_RETENTION_KEEP_MARKED='0')
        self.save(document)
        active = self.settings.effective()['environment']
        self.assertEqual(active['LOG_RETENTION_DAYS'], '30')
        self.assertEqual(active['LOG_RETENTION_KEEP_MARKED'], '0')

    def test_invalid_input_and_preview_leave_original_file_unchanged(self):
        self.save(self.patch(PORT='9000'))
        before = self.path.read_bytes()
        for document in [self.patch(PORT='0'), self.patch(HTTPS_PORT='65536'), self.patch(BAUD='49'), self.patch(BASE='relative'),
                         self.patch(STOP_BITS='3'), self.patch(MCP_ENABLED='no'),
                         self.patch(PROBE='custom', PROBE_COMMAND='echo x', AUTO_CONFIGURE_SSH='1'),
                         self.patch(SSH_USER='-bad'), self.patch(LOG_RETENTION_DAYS='36501'),
                         self.patch(LOG_RETENTION_KEEP_MARKED='2'),
                         self.patch(TRANSFER_MAX_FILES='0'), self.patch(UNKNOWN='x'),
                         {'version': 1, 'documents': {'hardware': {'boards': {'test': {'unknown': {}}}}}},
                         {'version': 1, 'documents': {'flash': {'boards': {'test': {}}}}},
                         {'version': 1, 'documents': {'profiles': {'default': 'missing'}}}]:
            with self.subTest(document=document), self.assertRaises((ValueError, SettingsError)):
                self.save(document)
            self.assertEqual(self.path.read_bytes(), before)
        result = self.save(self.patch(PORT='9001'), preview=True)
        self.assertEqual(result['changes'], ['PORT'])
        self.assertEqual(self.path.read_bytes(), before)

    def test_https_port_can_be_disabled_for_an_external_proxy(self):
        self.assertEqual(self.settings.effective()['environment']['HTTPS_PORT'], '8443')
        self.save(self.patch(HTTPS_PORT='0'))
        with mock.patch.dict(os.environ):
            load_environment(self.path)
            self.assertEqual(os.environ['DECKLAB_HTTPS_PORT'], '0')

    def test_proposed_environment_validates_profiles_without_mutating_process(self):
        with mock.patch.dict(os.environ, {'DECKLAB_PROBE': 'linux', 'DECKLAB_BAUD': '115200'}):
            with self.assertRaises(ValueError):
                self.save({'version': 1, 'environment': {'PROBE': 'manual', 'AUTO_CONFIGURE_SSH': '0'},
                           'documents': {'profiles': {'profiles': {'automatic': {'auto_configure_ssh': True}}}}})
            self.save(self.patch(PROBE='manual', AUTO_CONFIGURE_SSH='0'))
            self.assertEqual(os.environ['DECKLAB_PROBE'], 'linux')
            self.assertEqual(os.environ['DECKLAB_BAUD'], '115200')

    def test_stale_revision_cannot_overwrite_newer_configuration(self):
        revision = self.settings.snapshot()['revision']
        self.save(self.patch(PORT='9000'))
        with self.assertRaises(SettingsError) as context:
            self.settings.save(self.patch(PORT='9001'), revision)
        self.assertEqual(context.exception.status, 409)
        self.assertEqual(self.settings.effective()['environment']['PORT'], '9000')

    def test_external_document_changes_invalidate_preview_revision(self):
        profile = Path(self.folder.name) / 'profiles.json'
        profile.write_text('{}')
        settings = WebSettings(self.path, {'DECKLAB_BASE': self.folder.name, 'DECKLAB_PROFILES': str(profile)})
        revision = settings.snapshot()['revision']
        profile.write_text('{"profiles":{"new":{}}}')
        with self.assertRaises(SettingsError) as context:
            settings.save(self.patch(PORT='9000'), revision)
        self.assertEqual(context.exception.status, 409)

    def test_parallel_processes_cannot_both_commit_the_same_revision(self):
        revision = self.settings.snapshot()['revision']
        source = '''import sys,time
from decklab_core.web_settings import WebSettings,SettingsError
class DelayedSettings(WebSettings):
    def _validate_effective(self, document):
        time.sleep(0.2)
        return super()._validate_effective(document)
settings=DelayedSettings(sys.argv[1], {'DECKLAB_BASE':sys.argv[2]})
sys.stdin.read(1)
try:
    settings.save({'version':1,'environment':{'PORT':sys.argv[4]}},sys.argv[3])
    print(200)
except SettingsError as error:
    print(error.status)
'''
        processes = [subprocess.Popen([sys.executable, '-c', source, str(self.path), self.folder.name, revision, port],
                                      stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True)
                     for port in ('9011', '9012')]
        try:
            for process in processes:
                process.stdin.write('x')
                process.stdin.flush()
            results = [process.communicate(timeout=5) for process in processes]
            self.assertEqual([process.returncode for process in processes], [0, 0], results)
            self.assertEqual(sorted(int(result[0]) for result in results), [200, 409])
        finally:
            for process in processes:
                if process.poll() is None:
                    process.kill()
                    process.wait()

    def test_saved_documents_override_external_paths_at_startup(self):
        self.save({'version': 1, 'documents': {'profiles': {'profiles': {'demo': {'ssh_password': 'keep-private'}}}}})
        with mock.patch.dict(os.environ, {}, clear=True):
            load_environment(self.path)
            target = Path(os.environ['DECKLAB_PROFILES'])
            self.assertEqual(json.loads(target.read_bytes())['profiles']['demo']['ssh_password'], 'keep-private')
            if os.name == 'posix':
                self.assertEqual(stat.S_IMODE(target.stat().st_mode), 0o600)

    def test_duplicate_keys_and_corrupt_record_fail_closed(self):
        for value in ('{"version":1,"version":1}', '{"version":2}', '{"version":true}', '{"version":1,"environment":{"UNKNOWN":"x"}}', '{"version":1,"environment":{"AUTH_TOKEN":null}}'):
            self.path.write_text(value)
            with mock.patch.dict(os.environ, {'DECKLAB_AUTH_TOKEN': 'existing'}):
                with self.assertRaises(ValueError):
                    load_environment(self.path)
                self.assertEqual(os.environ['DECKLAB_AUTH_TOKEN'], 'existing')

    def test_new_redacted_secret_has_to_be_supplied(self):
        with self.assertRaises(SettingsError):
            self.save({'version': 1, 'documents': {'profiles': {'profiles': {'new': {'ssh_password': REDACTED}}}}})

    def test_startup_overlay_applies_before_config_constants(self):
        self.save(self.patch(PORT='9123', BASE=str(Path(self.folder.name) / 'new-data'), BAUD='9600'))
        environment = dict(os.environ, DECKLAB_BASE=self.folder.name)
        source = ('from decklab_core.config import BASE, SETTINGS_PATH; '
                  'from decklab_core.profiles import SerialSettings; import os,json; '
                  'print(json.dumps([BASE,SETTINGS_PATH,os.environ["DECKLAB_PORT"],SerialSettings.from_env().baud]))')
        result = subprocess.run([sys.executable, '-c', source], env=environment, text=True, capture_output=True, check=True)
        self.assertEqual(json.loads(result.stdout), [str(Path(self.folder.name) / 'new-data'), str(self.path), '9123', 9600])


class SettingsHTTPTests(unittest.TestCase):
    setUp = SettingsTests.setUp
    patch = SettingsTests.patch
    def handler(self, action=None, authorization='Bearer owner', content_type='application/json'):
        handler = ControlHandler.__new__(ControlHandler)
        handler.settings, handler.auth_token = self.settings, 'owner'
        handler.grant_store = AgentGrantStore(':memory:')
        self.addCleanup(handler.grant_store.close)
        handler.client_address = ('192.0.2.5', 12345)
        handler.server = SimpleNamespace(settings_revision='active')
        handler.path = '/api/settings'
        body = json.dumps(action).encode() if action is not None else b''
        handler.headers = {'Authorization': authorization, 'Content-Type': content_type, 'Content-Length': str(len(body))}
        handler.rfile, handler.wfile = io.BytesIO(body), io.BytesIO()
        handler.send_response, handler.send_header, handler.end_headers = mock.Mock(), mock.Mock(), mock.Mock()
        return handler

    def result(self, handler):
        return handler.send_response.call_args.args[0], json.loads(handler.wfile.getvalue())

    def test_public_origin_needs_admin_even_on_an_open_lan(self):
        handler = self.handler({'action': 'save', 'revision': self.settings.snapshot()['revision'],
                                'configuration': self.patch(PUBLIC_ORIGIN='https://station.example.test')},
                               authorization='')
        handler.auth_token = ''
        handler.do_POST()
        self.assertEqual(self.result(handler)[0], 403)
        self.assertEqual(self.settings.effective()['environment']['PUBLIC_ORIGIN'], '')

    def test_get_exposes_only_advertised_executor_speed_selection(self):
        for flags, expected in (({'ram_boot'}, False), ({'k3_usb_speed'}, True)):
            with self.subTest(flags=flags), mock.patch('decklab_core.flash_runner.executor_capabilities', return_value=flags):
                handler = self.handler()
                handler.do_GET()
                code, data = self.result(handler)
                self.assertEqual(code, 200)
                self.assertIs(data['k3_usb_speed_supported'], expected)

    def test_owner_can_preview_save_export_and_see_restart_state(self):
        handler = self.handler()
        handler.do_GET()
        code, data = self.result(handler)
        self.assertEqual(code, 200)
        self.assertEqual(data['active_revision'], 'active')
        for action in ('preview', 'save'):
            handler = self.handler({'action': action, 'revision': data['revision'], 'configuration': self.patch(PORT='9012')})
            handler.do_POST()
            self.assertEqual(self.result(handler)[0], 200)
        handler = self.handler({'action': 'export', 'include_secrets': True})
        handler.do_POST()
        self.assertEqual(self.result(handler)[1]['configuration']['environment']['PORT'], '9012')

    def test_agents_and_share_collaborators_cannot_read_or_write_settings(self):
        handler = self.handler()
        token, _ = handler.grant_store.issue('all')
        share = handler._new_share()
        for credential in ('Bearer ' + token, 'Bearer ' + share):
            for route in ('/api/settings', '/api/device-preferences', '/api/port-aliases'):
                for write in (False, True):
                    candidate = self.handler({'action': 'export', 'include_secrets': True}, authorization=credential)
                    candidate.path = route
                    candidate.grant_store = handler.grant_store
                    candidate.do_POST() if write else candidate.do_GET()
                    self.assertIn(self.result(candidate)[0], (401, 403))
                    self.assertNotIn(b'bianbu', candidate.wfile.getvalue())

    def test_non_json_write_and_oversized_body_are_rejected(self):
        handler = self.handler({'action': 'export'}, content_type='text/plain')
        handler.do_POST()
        self.assertEqual(self.result(handler)[0], 400)
        handler = self.handler({'action': 'export'})
        handler.headers['Content-Length'] = str(2 * 1024 ** 2 + 1)
        handler.do_POST()
        self.assertEqual(self.result(handler)[0], 400)
