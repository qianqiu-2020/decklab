"""Snapshot the station contract that existing clients depend on.

The snapshot holds the collector and control API route paths, and for every
MCP tool its name, annotations and argument schema, together with the owner
tool list and the tools hidden from each grant scope and role. Tool
descriptions and server instructions affect the release digest but do
not change the interface compatibility analysis.

Changes may only add routes or tools. Removing or renaming a route or a tool,
changing an existing tool's annotations or schema, or exposing a tool to a
scope that could not see it before needs --allow-breaking and a recorded
decision (see the non-regression gate in docs/development/workstation-performance.md).
"""
import argparse
import hashlib
import json
from pathlib import Path
import sys

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT))
SNAPSHOT = ROOT / 'tests' / 'contracts' / 'station-contract.json'
FLASH_SKILL = '.claude/skills/decklab-flash/SKILL.md'


def assembled_catalog(read):
    """Use one copy of the guide for source clients, offline docs and MCP.

    Release comparisons pass a Git blob reader so older commits never read
    the guide from the current working tree.
    """
    catalog = json.loads(read('native/mcp-gateway/mcp-catalog.json'))
    if 'flashPrompt' in catalog:
        prompt = catalog['flashPrompt']
        source = read(FLASH_SKILL).decode('utf-8').replace('\r\n', '\n')
        header, separator, body = source.partition('\n---\n')
        if (not separator or not header.startswith('---\n') or not body.strip()
                or prompt['name'] != 'decklab-flash' or 'name: decklab-flash' not in header.splitlines()):
            raise ValueError('Invalid decklab-flash skill')
        prompt['text'] = body.strip()
    return catalog


def tool_catalog():
    """Read the reviewed tool definitions shared by every station build."""
    catalog = assembled_catalog(lambda name: (ROOT / name).read_bytes())
    names = [tool['name'] for tool in catalog['tools']]
    if not names or len(names) != len(set(names)):
        raise ValueError('Missing or duplicate MCP tool names')
    for group in [catalog['ownerTools'], *catalog['toolExclusions'].values()]:
        if len(group) != len(set(group)) or set(group).difference(names):
            raise ValueError('Unknown or duplicate restricted MCP tool')
    return catalog


def catalog_bytes(catalog):
    """Exact resource used by the installed Go service, including tool descriptions."""
    return json.dumps(catalog, ensure_ascii=False, separators=(',', ':'), sort_keys=True).encode('utf-8')


def current():
    from tools.check_public_docs import inventory

    catalog = tool_catalog()
    tools = {}
    for tool in catalog['tools']:
        row = {'annotations': tool['annotations'], 'inputSchema': tool['inputSchema']}
        if 'outputSchema' in tool:
            row['outputSchema'] = tool['outputSchema']
        tools[tool['name']] = row
    return {
        'schema': 1,
        'catalog_sha256': hashlib.sha256(catalog_bytes(catalog)).hexdigest(),
        'api_routes': sorted(inventory(ROOT)[1]),
        'mcp': {
            'tools': dict(sorted(tools.items())),
            'owner_tools': sorted(catalog['ownerTools']),
            'tool_exclusions': {scope: sorted(names) for scope, names in sorted(catalog['toolExclusions'].items())},
        },
    }


def compare(old, new):
    """Return (breaking, additions) as human-readable lines."""
    breaking, additions = [], []
    old_routes, new_routes = set(old['api_routes']), set(new['api_routes'])
    breaking += ['API route removed: ' + route for route in sorted(old_routes - new_routes)]
    additions += ['API route added: ' + route for route in sorted(new_routes - old_routes)]
    old_tools, new_tools = old['mcp']['tools'], new['mcp']['tools']
    breaking += ['MCP tool removed: ' + name for name in sorted(old_tools.keys() - new_tools.keys())]
    additions += ['MCP tool added: ' + name for name in sorted(new_tools.keys() - old_tools.keys())]
    for name in sorted(old_tools.keys() & new_tools.keys()):
        for key in sorted(old_tools[name].keys() | new_tools[name].keys()):
            if old_tools[name].get(key) != new_tools[name].get(key):
                breaking.append(f'MCP tool {name}: {key} changed')
    old_owner, new_owner = set(old['mcp']['owner_tools']), set(new['mcp']['owner_tools'])
    breaking += ['Owner-only tool opened to other credentials: ' + name
                 for name in sorted((old_owner - new_owner) & new_tools.keys())]
    additions += ['Owner-only tool added: ' + name for name in sorted(new_owner - old_owner)]
    old_hidden, new_hidden = old['mcp']['tool_exclusions'], new['mcp']['tool_exclusions']
    for scope in sorted(old_hidden.keys() | new_hidden.keys()):
        if scope not in new_hidden:
            breaking.append('Grant scope removed: ' + scope)
            continue
        if scope not in old_hidden:
            additions.append('Grant scope added: ' + scope)
            continue
        # A tool that existed before and is now visible to a scope widens that grant.
        opened = (set(old_hidden[scope]) - set(new_hidden[scope])) & old_tools.keys() & new_tools.keys()
        breaking += [f'Tool {name} now visible to grant scope {scope}' for name in sorted(opened)]
        narrowed = (set(new_hidden[scope]) - set(old_hidden[scope])) & old_tools.keys()
        breaking += [f'Tool {name} now hidden from grant scope {scope}' for name in sorted(narrowed)]
    return breaking, additions


def main():
    cli = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    cli.add_argument('--write', action='store_true', help='record additions and reviewed catalogue changes')
    cli.add_argument('--allow-breaking', action='store_true',
                     help='also record removals and changes after an explicit decision')
    cli.add_argument('--catalog', type=Path, help='export the verified tool schemas and instructions for the native station')
    args = cli.parse_args()
    new = current()
    old = json.loads(SNAPSHOT.read_text(encoding='utf-8')) if SNAPSHOT.exists() else None
    breaking, additions = compare(old, new) if old else ([], ['new snapshot'])
    for line in breaking:
        print('BREAKING ' + line)
    for line in additions:
        print('added    ' + line)
    # Text-only changes affect the packaged catalogue, even when every
    # existing client can continue to use the same schemas and permissions.
    catalog_changed = old is not None and old.get('catalog_sha256') != new['catalog_sha256']
    if catalog_changed:
        print('MCP catalogue changed. Review the tools and flash guide before running --write.')
    changed = breaking or additions or catalog_changed
    if args.catalog and not changed:
        args.catalog.write_bytes(catalog_bytes(tool_catalog()))
    if not args.write:
        return 1 if changed else 0
    if breaking and not args.allow_breaking:
        print('Refusing to record breaking changes without --allow-breaking.', file=sys.stderr)
        return 1
    SNAPSHOT.parent.mkdir(parents=True, exist_ok=True)
    SNAPSHOT.write_text(json.dumps(new, ensure_ascii=False, indent=1, sort_keys=False) + '\n', encoding='utf-8')
    print('Wrote ' + str(SNAPSHOT.relative_to(ROOT)))
    return 0


if __name__ == '__main__':
    raise SystemExit(main())
