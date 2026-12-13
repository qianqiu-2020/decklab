"""Construct historical Python archives for predecessor-reader regression tests."""
import hashlib
import json
from zipfile import ZipFile

from decklab_core.web_assets import (MANIFEST, WEB_MCP_MODULES, WEB_MODULES, installation_supports_web_mcp,
                                     release_binding)
from decklab_core.web_settings import _bytes
from tools.build_web_assets import build as build_static, write_entry


def build(source, installation, version, output, required, *, include_runtime=False, metadata_output=None,
          platform='linux'):
    fingerprint = build_static(source, installation, version, output, required, include_runtime=False,
                               metadata_output=metadata_output, platform=platform)
    if not include_runtime:
        return fingerprint
    with ZipFile(output) as archive:
        files = {name: archive.read(name) for name in archive.namelist()}
    manifest = json.loads(files.pop(MANIFEST))
    modules = set(WEB_MODULES)
    if installation_supports_web_mcp(installation):
        modules.update(WEB_MCP_MODULES)
    for name in modules:
        files[name] = (source / name).read_bytes()
        manifest['files'][name] = hashlib.sha256(files[name]).hexdigest()
    with ZipFile(output, 'w') as archive:
        for name, data in sorted(files.items()):
            write_entry(archive, name, data)
        write_entry(archive, MANIFEST, _bytes(manifest))
    fingerprint = hashlib.sha256(output.read_bytes()).hexdigest()
    if metadata_output is not None:
        item = {'sha256': fingerprint, 'size': output.stat().st_size}
        metadata_output.write_bytes(_bytes(release_binding(version, manifest, item, runtime=True, platform=platform)))
    return fingerprint
