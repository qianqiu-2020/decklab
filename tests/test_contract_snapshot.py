import copy
import hashlib
import json
import sys
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
from tools import contract_snapshot, native_catalog  # noqa: E402
from tools.contract_snapshot import FLASH_SKILL, SNAPSHOT, assembled_catalog, compare, current, tool_catalog  # noqa: E402


class ContractSnapshotTest(unittest.TestCase):
    def test_flash_prompt_matches_the_client_guide_and_pinned_release_source(self):
        data = json.loads(native_catalog.content())
        guide = (SNAPSHOT.parents[2] / FLASH_SKILL).read_text(encoding='utf-8')
        self.assertEqual(data['flashPrompt']['text'], guide.split('\n---\n', 1)[1].strip())
        self.assertNotIn('---\nname:', data['flashPrompt']['text'])
        files = {'native/mcp-gateway/mcp-catalog.json': b'{"tools":[]}'}
        self.assertEqual(assembled_catalog(files.__getitem__), {'tools':[]})
        files['native/mcp-gateway/mcp-catalog.json'] = b'{"flashPrompt":{"name":"decklab-flash"}}'
        files[FLASH_SKILL] = b'---\r\nname: decklab-flash\r\n---\r\nPinned guide\r\n'
        self.assertEqual(assembled_catalog(files.__getitem__)['flashPrompt']['text'], 'Pinned guide')
        files[FLASH_SKILL] = b'---\nname: decklab-flash\n---\n'
        with self.assertRaisesRegex(ValueError, 'Invalid decklab-flash'):
            assembled_catalog(files.__getitem__)

    def test_packaged_catalog_preserves_reviewed_multiline_descriptions(self):
        data = native_catalog.content()
        recorded = json.loads(SNAPSHOT.read_text(encoding='utf-8'))
        self.assertEqual(hashlib.sha256(data).hexdigest(), recorded['catalog_sha256'])
        tools = {tool['name']: tool for tool in json.loads(data)['tools']}
        self.assertIn('\n\n        Category file-transfer', tools['list_tasks']['description'])
        self.assertIn('\n        Select media system', tools['stream_flash']['description'])

    def test_visual_case_save_accepts_legacy_text_and_ordered_pairs(self):
        catalog = tool_catalog()
        self.assert_case_managers(catalog, {'save_visual_case'})
        tool = next(tool for tool in catalog['tools'] if tool['name'] == 'save_visual_case')
        schema = tool['inputSchema']
        self.assertEqual(schema['type'], 'object')
        self.assertFalse({'oneOf', 'anyOf', 'allOf'} & schema.keys())
        self.assertFalse(schema['additionalProperties'])
        self.assertEqual(schema['required'], ['title'])
        for field in ('title', 'steps', 'assertion'):
            self.assertEqual(schema['properties'][field]['type'], 'string')
        pairs = schema['properties']['step_pairs']
        self.assertEqual((pairs['type'], pairs['minItems'], pairs['maxItems']), ('array', 2, 16))
        item = pairs['items']
        self.assertEqual(item['type'], 'object')
        self.assertFalse(item['additionalProperties'])
        self.assertEqual(set(item['required']), {'command', 'expected'})
        self.assertEqual(set(item['properties']), set(item['required']))
        for field in item['properties'].values():
            self.assertEqual((field['type'], field['minLength']), ('string', 1))

    def test_visual_case_run_accepts_a_reviewed_team_reference(self):
        tools = {t['name']: t for t in tool_catalog()['tools']}
        schema = tools['start_visual_case_run']['inputSchema']
        self.assertFalse(schema['additionalProperties'])
        fields = schema['properties']
        self.assertEqual(set(fields['stage']['enum']), {
            'setup', 'desktop', 'login', 'post-setup', 'login-desktop', 'initial-user',
            'team-setup', 'team-desktop', 'team-login', 'team-login-desktop',
        })
        self.assertEqual(fields['login_account_revision']['pattern'], '^[a-f0-9]{64}$')
        self.assertEqual(fields['visual_sha256']['pattern'], '^[a-f0-9]{64}$')
        self.assertEqual(fields['preferred_app']['maxLength'], 80)
        self.assertNotIn('team_case', fields)
        for name in ('preferred_app', 'visual_sha256', 'login_account_revision'):
            self.assertNotIn(name, schema['required'])

    def test_first_user_creation_is_separate_from_plan_login(self):
        tools = {t['name']: t['inputSchema'] for t in tool_catalog()['tools']}
        start = tools['start_visual_case_run']
        account = tools['get_visual_login_account']
        step = tools['run_test_plan']['properties']['plan']['properties']['steps']['items']
        boot = '^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$'
        self.assertEqual(start['properties']['boot_id']['pattern'], boot)
        self.assertEqual(account['properties']['initial_setup_boot_id']['pattern'], boot)
        self.assertNotIn('initial_user_run_id', start['properties'])
        self.assertNotIn('initial-user', step['properties']['stage']['enum'])
        for schema in (step, account):
            self.assertEqual(schema['properties']['initial_user_run_id']['pattern'], '^[0-9a-f]{32}$')
        for schema in (start, step, account):
            self.assertFalse(schema['additionalProperties'])
            self.assertFalse({'boot_id', 'initial_user_run_id', 'initial_setup_boot_id'} & set(schema['required']))
            self.assertFalse({'username', 'password', 'secret'} & schema['properties'].keys())

    def assert_case_managers(self, catalog, names):
        self.assertTrue(names.isdisjoint(catalog['ownerTools']))
        excluded = catalog['toolExclusions']
        for key in ('owner', 'all:maintainer', 'device:maintainer'):
            self.assertTrue(names.isdisjoint(excluded[key]), key)
        for scope in ('all', 'device', 'connection'):
            for key in (scope, scope + ':observer', scope + ':operator'):
                self.assertTrue(names <= set(excluded[key]), key)
        self.assertTrue(names <= set(excluded['connection:maintainer']))

    def test_team_authoring_requires_board_maintenance_or_owner(self):
        catalog = tool_catalog()
        tools = {tool['name']: tool for tool in catalog['tools']}
        read = 'get_team_test_case_authoring'
        writes = {
            'create_team_test_case': 'create',
            'update_team_test_case': 'update',
            'submit_team_test_case_review': 'submit_review',
            'self_review_team_test_case': 'self_review',
            'submit_team_test_case_script': 'submit_script',
        }
        names = {read, *writes}
        self.assert_case_managers(catalog, names)
        views = tools[read]['inputSchema']['properties']['view']['enum']
        self.assertEqual(set(views), {'options', 'case', 'reviewers', 'guide', 'script',
                                      'devices', 'verification', 'receipt'})
        devices = tools[read]['inputSchema']
        self.assertEqual(set(devices['properties']['source']['enum']), {'room', 'personal'})
        self.assertNotIn('source', devices['required'])
        for name in names:
            tool = tools[name]
            schema = tool['inputSchema']
            self.assertEqual(schema['type'], 'object')
            self.assertFalse(schema['additionalProperties'])
            self.assertTrue({'action', 'device', 'connection_id', 'execution_lease'}.isdisjoint(schema['properties']))
            self.assertEqual(tool['annotations']['readOnlyHint'], name == read)
            self.assertEqual(tool['annotations']['idempotentHint'], name == read)
            if name == read:
                continue
            self.assertIn('request_id', schema['required'])
            self.assertEqual(schema['properties']['request_id']['pattern'], '^[0-9a-f]{32}$')
            output = tool['outputSchema']
            self.assertEqual(set(output['required']), {'request_id', 'action', 'state'})
            self.assertEqual(output['properties']['action']['enum'], [writes[name]])
            self.assertEqual(set(output['properties']['state']['enum']), {'accepted', 'rejected', 'pending', 'unknown'})
        self_review = tools['self_review_team_test_case']
        schema = self_review['inputSchema']
        self.assertEqual(set(schema['required']), {'request_id', 'case_code', 'revision', 'decision'})
        self.assertEqual(set(schema['properties']), {*schema['required'], 'comment'})
        self.assertEqual(schema['properties']['revision']['pattern'], '^[0-9a-f]{64}$')
        self.assertEqual(schema['properties']['decision']['enum'], ['pass', 'reject'])
        self.assertNotIn('default', schema['properties']['decision'])
        self.assertEqual(schema['properties']['comment']['maxLength'], 256)
        self.assertTrue(self_review['annotations']['destructiveHint'])
        self.assertEqual(self_review['outputSchema']['properties']['review_status']['enum'], [2, 3])
        steps = tools['create_team_test_case']['inputSchema']['properties']['steps']
        self.assertEqual(steps['minItems'], 1)
        self.assertFalse(steps['items']['additionalProperties'])
        self.assertEqual(set(steps['items']['required']), {'command', 'expected'})
        update = tools['update_team_test_case']['inputSchema']
        self.assertEqual(set(update['required']), {'case_code', 'revision', 'request_id'})
        self.assertEqual(set(update['properties']), {*update['required'], 'name', 'prerequisite',
                                                    'creation_request_id', 'steps'})
        self.assertEqual(update['properties']['steps'], steps)
        for tool in (read, 'submit_team_test_case_script', 'update_team_test_case'):
            source = tools[tool]['inputSchema']
            self.assertNotIn('creation_request_id', source['required'])
            self.assertEqual(source['properties']['creation_request_id']['pattern'], '^[0-9a-f]{32}$')
        script = tools['submit_team_test_case_script']['inputSchema']
        self.assertTrue({'script', 'guide_commit', 'device_code', 'target', 'case_code'} <= set(script['required']))
        self.assertEqual(script['properties']['script']['maxLength'], 61440)
        self.assertEqual(script['properties']['board_sn']['maxLength'], 128)
        self.assertNotIn('board_sn', script['required'])
        run = tools['run_team_test_case']['inputSchema']
        self.assertEqual(run['properties']['rounds']['minimum'], 1)
        self.assertEqual(run['properties']['rounds']['maximum'], 1000)
        receipt = tools['get_team_test_round']['inputSchema']
        self.assertTrue({'page_size', 'log_cursor'}.isdisjoint(receipt['required']))
        self.assertEqual(receipt['properties']['page_size']['maximum'], 100)
        self.assertEqual(receipt['properties']['log_cursor']['type'], 'string')
        self.assertNotIn('script_sha256', run['required'])
        self.assertEqual(run['properties']['script_sha256']['pattern'], '^[0-9a-f]{64}$')
        self.assertNotIn('project', run['required'])
        self.assertEqual(run['properties']['project']['pattern'], '^[A-Za-z0-9][A-Za-z0-9_-]{0,31}$')

    def test_long_run_receipt_options_are_explicit_and_read_only(self):
        tools = {tool['name']: tool for tool in tool_catalog()['tools']}
        for name in ('list_tasks', 'get_task', 'get_team_test_round', 'get_flash_events'):
            tool = tools[name]
            self.assertTrue(tool['annotations']['readOnlyHint'])
            schema = tool['inputSchema']
            flag = 'compact' if name == 'get_flash_events' else 'status_only'
            self.assertNotIn(flag, schema.get('required', []))
            self.assertEqual(schema['properties'][flag]['type'], 'boolean')
            self.assertIs(schema['properties'][flag]['default'], False)
        for name, field in (('get_flash_events', 'limit'), ('get_team_test_round', 'page_size')):
            schema = tools[name]['inputSchema']
            self.assertNotIn(field, schema.get('required', []))
            page = schema['properties'][field]
            self.assertEqual((page['type'], page['minimum'], page['maximum']), ('integer', 1, 100))

    def test_flash_guide_hints_are_optional_and_limited_to_planning_tools(self):
        catalog = tool_catalog()
        uri = 'decklab://guides/flash'
        hints = {t['name']: t['description'] for t in catalog['tools'] if uri in t['description']}
        self.assertEqual(set(hints), {'flash_capabilities', 'inspect_flash_disks', 'read_device_storage',
                                      'preview_flash', 'prepare_stream_flash', 'stream_flash'})
        for name, description in hints.items():
            with self.subTest(tool=name):
                self.assertIn('once per session if available', description)
                self.assertNotIn(catalog['flashPrompt']['text'], description)

    def test_flash_target_shape_is_visible_without_schema_references(self):
        tools = {t['name']: t for t in tool_catalog()['tools']}
        for name, tool in tools.items():
            target = tool['inputSchema'].get('properties', {}).get('target', {})
            if 'FlashTarget' not in json.dumps(target):
                continue
            with self.subTest(tool=name):
                if name == 'get_flash_events':
                    target = target['anyOf'][0]
                self.assertEqual(target['type'], 'object')
                self.assertIn('target_generation', tool['description'])
                self.assertIn('target_id', tool['description'])
                for field in ('target_id', 'target_generation'):
                    self.assertEqual(target['properties'][field]['type'], 'string')
        for name in ('stream_flash', 'prepare_stream_flash'):
            schema = tools[name]['inputSchema']
            self.assertIn('stream_nor_supported', tools[name]['description'])
            self.assertIn('["system","nor"]', schema['properties']['media']['description'])
            self.assertIn('["nor"]', schema['properties']['media']['description'])
            self.assertNotIn('system media only on K1', tools[name]['description'])
            self.assertNotIn('system_storage', schema['required'])
            self.assertIn('default_storage', schema['properties']['system_storage']['description'])
            self.assertIn('stream_active_only', schema['properties']['system_storage']['description'])
            self.assertEqual(set(schema['properties']['target']['required']),
                             {'target_id', 'target_generation'})
        preparation = tools['prepare_stream_flash']['description']
        for name in ('inspect_flash_disks', 'preview_flash', 'prepare_stream_flash', 'stream_flash'):
            self.assertIn('k1_disk_write', tools[name]['description'])
        for field in ('K1', 'K3', 'stream_prepare_only', 'flash.storage_inventory', 'target_generation'):
            self.assertIn(field, preparation)
        self.assertIn('stream_nor_supported', tools['flash_capabilities']['description'])
        guide = tool_catalog()['flashPrompt']['text']
        for field in ('stream_nor_supported', 'k1_disk_write', 'physical_storage', 'firmware_artifact_id', 'media=["nor"]'):
            self.assertIn(field, guide)

    def test_packaged_catalog_rejects_description_only_changes(self):
        catalog = tool_catalog()
        tool = next(tool for tool in catalog['tools'] if tool['name'] == 'list_tasks')
        tool['description'] = tool['description'].replace('\n        Category', '\nCategory')
        with patch('tools.contract_snapshot.tool_catalog', return_value=catalog):
            with self.assertRaisesRegex(ValueError, 'refresh the contract snapshot'):
                native_catalog.content()

    def test_cli_rejects_unreviewed_guide_before_export(self):
        catalog = tool_catalog()
        catalog['flashPrompt']['text'] += '\nChanged instructions.'
        with tempfile.TemporaryDirectory() as temp:
            dest = Path(temp) / 'catalog.json'
            with patch.object(contract_snapshot, 'tool_catalog', return_value=catalog), \
                    patch.object(sys, 'argv', ['contract_snapshot.py', '--catalog', str(dest)]):
                self.assertEqual(contract_snapshot.main(), 1)
                self.assertFalse(dest.exists())

    def test_station_contract_matches_snapshot(self):
        recorded = json.loads(SNAPSHOT.read_text(encoding='utf-8'))
        breaking, additions = compare(recorded, current())
        self.assertEqual(breaking, [], 'Existing clients depend on these routes and tools. '
                         'Keep them, or record an explicit decision with '
                         'python3 tools/contract_snapshot.py --write --allow-breaking')
        self.assertEqual(additions, [], 'Record intended additions with python3 tools/contract_snapshot.py --write')

    def test_compare_separates_additions_from_breaking_changes(self):
        old = {'api_routes': ['/api/a'],
               'mcp': {'tools': {'read': {'inputSchema': {'type': 'object'}}, 'flash': {'inputSchema': {}}},
                       'owner_tools': ['flash'], 'tool_exclusions': {'device': ['flash']}}}
        new = copy.deepcopy(old)
        new['api_routes'].append('/api/b')
        new['mcp']['tools']['list'] = {'inputSchema': {}}
        self.assertEqual(compare(old, new), ([], ['API route added: /api/b', 'MCP tool added: list']))

        new = copy.deepcopy(old)
        new['mcp']['tools']['read']['inputSchema'] = {'type': 'object', 'required': ['port']}
        new['mcp']['owner_tools'] = []
        new['mcp']['tool_exclusions']['device'] = []
        del new['mcp']['tools']['flash']
        new['api_routes'] = []
        breaking, _ = compare(old, new)
        self.assertIn('API route removed: /api/a', breaking)
        self.assertIn('MCP tool removed: flash', breaking)
        self.assertIn('MCP tool read: inputSchema changed', breaking)

        new = copy.deepcopy(old)
        new['mcp']['owner_tools'] = []
        new['mcp']['tool_exclusions']['device'] = []
        breaking, _ = compare(old, new)
        self.assertEqual(breaking, ['Owner-only tool opened to other credentials: flash',
                                    'Tool flash now visible to grant scope device'])


if __name__ == '__main__':
    unittest.main()
