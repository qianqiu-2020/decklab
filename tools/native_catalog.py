"""Build the station's platform-independent MCP catalogue from the checked contract."""
import hashlib
import json
from pathlib import Path


def content():
    from tools.contract_snapshot import SNAPSHOT, catalog_bytes, current, tool_catalog

    reference = json.loads(SNAPSHOT.read_text(encoding='utf-8'))
    if current()['mcp'] != reference['mcp']:
        raise ValueError('The station MCP catalogue must match the reviewed contract')
    data = catalog_bytes(tool_catalog())
    if reference.get('catalog_sha256') != hashlib.sha256(data).hexdigest():
        raise ValueError('Review the updated MCP catalogue and refresh the contract snapshot')
    return data


def stage(directory):
    destination = Path(directory) / 'mcp-catalog.json'
    data = content()
    with destination.open('xb') as output:
        output.write(data)
    return destination
