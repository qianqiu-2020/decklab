"""The Python and Go placeholder-serial tables must stay one table."""
import ast
from pathlib import Path
import re
import unittest

from decklab_core.flash_discovery import placeholder_serial

ROOT = Path(__file__).resolve().parents[1]
PYTHON_SOURCE = ROOT / 'decklab_core' / 'flash_discovery.py'
GO_SOURCE = ROOT / 'native' / 'mcp-gateway' / 'internal' / 'stationtask' / 'flash_sequence.go'


def go_function_body():
    text = GO_SOURCE.read_text(encoding='utf-8')
    match = re.search(r'func sequenceBoardSerial\(value string\) string \{(.*?)\n\}', text, re.S)
    if not match:
        raise AssertionError('sequenceBoardSerial is missing from %s' % GO_SOURCE)
    return match.group(1)


def go_placeholder_table():
    body = go_function_body()
    match = re.search(r'switch compact \{\s*case\s+(.*?):', body, re.S)
    if not match:
        raise AssertionError('the switch table is missing from sequenceBoardSerial')
    return re.findall(r'"([^"]*)"', match.group(1))


def python_placeholder_table():
    tree = ast.parse(PYTHON_SOURCE.read_text(encoding='utf-8'))
    for node in ast.walk(tree):
        if not isinstance(node, ast.FunctionDef) or node.name != 'placeholder_serial':
            continue
        for child in ast.walk(node):
            if (isinstance(child, ast.Compare) and len(child.ops) == 1
                    and isinstance(child.ops[0], ast.In) and isinstance(child.left, ast.Name)
                    and child.left.id == 'compact' and isinstance(child.comparators[0], ast.Tuple)):
                return [value.value for value in child.comparators[0].elts]
    raise AssertionError('placeholder_serial has no compact-in-tuple table in %s' % PYTHON_SOURCE)


def go_equivalent_placeholder(value, table):
    """The classification sequenceBoardSerial applies, transcribed from the Go source."""
    compact = value.strip().lower().replace('-', '').replace(':', '')
    if compact in table:
        return True
    return not compact or all(char == compact[0] for char in compact)


class PlaceholderSerialTableTests(unittest.TestCase):
    def test_go_and_python_tables_are_identical(self):
        self.assertEqual(go_placeholder_table(), python_placeholder_table())

    def test_matching_semantics_agree(self):
        body = go_function_body()
        self.assertIn('strings.ToLower(strings.TrimSpace(value))', body)
        self.assertIn('strings.NewReplacer("-", "", ":", "")', body)
        self.assertIn('for _, char := range compact', body)
        self.assertIn('rune(compact[0])', body)

        table = go_placeholder_table()
        values = list(table)
        values += [value.upper() for value in table] + [value.title() for value in table]
        values += [' %s ' % value for value in table]
        values += ['01234567-89', '0123:456789', ' 0123456789abcdef ', 'Unknown', 'Unknow']
        values += ['0' * 8, 'a' * 16, 'a', '-', ':', ' ', '---', '']
        values += ['K1-BOARD-0001', 'REAL-BOARD', '123456789ABC', 'abcdeg', 'fastboot1',
                   '0123456789abcde', 'device-1', 'null-board']
        for value in values:
            with self.subTest(value=value):
                self.assertEqual(placeholder_serial(value), go_equivalent_placeholder(value, table))


if __name__ == '__main__':
    unittest.main()
