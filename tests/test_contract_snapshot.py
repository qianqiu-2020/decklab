import copy
import json
import sys
import unittest
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
from tools.contract_snapshot import SNAPSHOT, compare, current  # noqa: E402


class ContractSnapshotTest(unittest.TestCase):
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
