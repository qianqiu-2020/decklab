"""Record exact shared component inputs and artifact hashes for a downstream build."""
import argparse
import hashlib
import json
from pathlib import Path
import re
import subprocess

COMPONENTS = {
    'fleet-center': ('decklab_fleet/__init__.py', 'decklab_fleet/__main__.py',
                    'decklab_fleet/store.py', 'decklab_fleet/http.py', 'decklab_fleet/frontend.py', 'decklab_fleet/mcp.py',
                    'decklab_fleet/ui/index.html', 'decklab_fleet/ui/style.css', 'decklab_fleet/ui/app.js',
                    'decklab_core/tool_dispatch.py', 'vendor/preact/preact.umd.js',
                    'vendor/preact/LICENSE', 'vendor/preact/source.json',
                    'tools/build_fleet_center.py', 'LICENSE', 'NOTICE'),
    'mcp-gateway': ('native/mcp-gateway/go.mod', 'native/mcp-gateway/go.sum',
                   'native/mcp-gateway/registry-slice.mod', 'native/mcp-gateway/registry-slice.sum',
                   'native/mcp-gateway/main.go', 'native/mcp-gateway/main_test.go',
                   'tools/build_native_gateway.py'),
}

GO_CENTER_RECIPE = 'tools/build_go_fleet_center.py'
GO_CENTER_BUNDLE = 'native/fleet-center/ui/app.js'


def sha(data):
    return hashlib.sha256(data).hexdigest()


def file_sha(path):
    result = hashlib.sha256()
    with path.open('rb') as src:
        for block in iter(lambda: src.read(1024 * 1024), b''):
            result.update(block)
    return result.hexdigest()


def build_record(repo, commit, tree, artifacts):
    if not re.fullmatch('[a-f0-9]{40}|[a-f0-9]{64}', commit):
        raise ValueError('Supply the full reviewed Git commit ID')
    def git(*args):
        return subprocess.check_output(('git', '-C', str(repo), *args))
    if git('rev-parse', '--verify', commit + '^{commit}').decode().strip() != commit:
        raise ValueError('Supply a commit object')
    def native_sources(package):
        # Go compiles all matching files, including platform-specific and embedded inputs.
        known = set(git('ls-tree', '-r', '--name-only', commit, '--', package).decode().splitlines())
        actual = {p.relative_to(tree).as_posix() for p in (tree / package).rglob('*') if p.is_file() or p.is_symlink()}
        actual.discard(GO_CENTER_BUNDLE)
        if known != actual:
            raise ValueError(package + ' package file set differs from reviewed commit')
        return sorted(known)

    native_sources('native/mcp-gateway')
    inputs = dict(COMPONENTS)
    native_center = bool(git('ls-tree', '--name-only', commit, '--', GO_CENTER_RECIPE))
    if native_center:
        center_sources = native_sources('native/fleet-center')
        old_ui = (() if 'native/fleet-center/ui/index.html' in center_sources
                  else ('decklab_fleet/ui/index.html', 'decklab_fleet/ui/style.css'))
        inputs['fleet-center'] = (GO_CENTER_RECIPE, *center_sources, *old_ui, 'packaging/decklab-center-go.service',
                                  'vendor/preact/preact.umd.js', 'vendor/preact/LICENSE', 'vendor/preact/source.json',
                                  'LICENSE', 'NOTICE')
    components = {}
    for component, items in inputs.items():
        if component == 'fleet-center' and (native_center or not git('ls-tree', '--name-only', commit, '--', 'decklab_fleet/ui/app.js')):
            # New releases derive the bundle from the reviewed frontend tree.
            frontend = git('ls-tree', '-r', '--name-only', commit, '--', 'frontend').decode().splitlines()
            if 'frontend/package-lock.json' not in frontend:
                raise ValueError('The reviewed fleet build has no locked frontend inputs')
            items = (*(name for name in items if name != 'decklab_fleet/ui/app.js'),
                     'index.html', 'tools/frontend_assets.py', *frontend)
        sources = {}
        for item in items:
            expected = sha(git('show', commit + ':' + item))
            if expected != file_sha(tree / item):
                raise ValueError('Shared input differs from the reviewed commit: ' + item)
            sources[item] = expected
        components[component] = sources
    files = {}
    for artifact in artifacts:
        if artifact.name in files:
            raise ValueError('Duplicate artifact filename: ' + artifact.name)
        files[artifact.name] = file_sha(artifact)
    return {'format': 1, 'reviewed_component_commit': commit, 'components': components,
            'build_version_source_sha256': file_sha(tree / 'decklab_core/version.py'), 'artifacts': files}


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--review-repo', required=True, type=Path)
    parser.add_argument('--commit', required=True)
    parser.add_argument('--build-tree', required=True, type=Path)
    parser.add_argument('--artifact', required=True, action='append', type=Path)
    options = parser.parse_args()
    print(json.dumps(build_record(options.review_repo, options.commit, options.build_tree, options.artifact),
                     indent=2, sort_keys=True))
