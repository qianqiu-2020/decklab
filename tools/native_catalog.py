"""Build the station's platform-independent MCP catalogue from the checked contract."""
import json
from pathlib import Path


def content():
    from tools.contract_snapshot import SNAPSHOT, current, tool_catalog

    reference = json.loads(SNAPSHOT.read_text(encoding='utf-8'))
    if current()['mcp'] != reference['mcp']:
        raise ValueError('The station MCP catalogue must match the reviewed contract')
    return json.dumps(tool_catalog(), ensure_ascii=False, separators=(',', ':')).encode('utf-8')


def stage(directory):
    destination = Path(directory) / 'mcp-catalog.json'
    data = content()
    with destination.open('xb') as output:
        output.write(data)
    return destination
