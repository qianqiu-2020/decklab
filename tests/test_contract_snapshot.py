import copy
import hashlib
import json
import sys
import unittest
from pathlib import Path
from unittest.mock import patch

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
from tools import native_catalog  # noqa: E402
from tools.contract_snapshot import SNAPSHOT, compare, current, tool_catalog  # noqa: E402


class ContractSnapshotTest(unittest.TestCase):
    def test_packaged_catalog_preserves_reviewed_multiline_descriptions(self):
        data = native_catalog.content()
        recorded = json.loads(SNAPSHOT.read_text(encoding='utf-8'))
        self.assertEqual(hashlib.sha256(data).hexdigest(), recorded['catalog_sha256'])
        tools = {tool['name']: tool for tool in json.loads(data)['tools']}
        self.assertIn('\n\n        Category file-transfer', tools['list_tasks']['description'])
        self.assertIn('\n        Select media system', tools['stream_flash']['description'])

    def test_packaged_catalog_rejects_description_only_changes(self):
        catalog = tool_catalog()
        tool = next(tool for tool in catalog['tools'] if tool['name'] == 'list_tasks')
        tool['description'] = tool['description'].replace('\n        Category', '\nCategory')
        with patch('tools.contract_snapshot.tool_catalog', return_value=catalog):
            with self.assertRaisesRegex(ValueError, 'refresh the contract snapshot'):
                native_catalog.content()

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
