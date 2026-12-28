"""Record exact shared component inputs and artifact hashes for a downstream build."""
import argparse
import hashlib
import json
from pathlib import Path
import re
import subprocess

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

    frontend = git('ls-tree', '-r', '--name-only', commit, '--', 'frontend').decode().splitlines()
    shared = git('ls-tree', '-r', '--name-only', commit, '--', 'examples/serial-drivers',
                 'native/mcp-gateway/internal/desktopentry').decode().splitlines()
    frontend.extend(name for name in shared if name.endswith(('.json', '/open.js', '/open.d.ts')))
    if 'frontend/package-lock.json' not in frontend:
        raise ValueError('The reviewed fleet build has no locked frontend inputs')
    inputs = {
        'mcp-gateway': ('tools/build_native_gateway.py', 'packaging/visual-static-linux-amd64.json',
                        *native_sources('native/mcp-gateway')),
        'fleet-center': (GO_CENTER_RECIPE, *native_sources('native/fleet-center'),
                         'packaging/decklab-center-go.service', 'vendor/preact/preact.umd.js',
                         'vendor/preact/LICENSE', 'vendor/preact/source.json', 'LICENSE', 'NOTICE',
                         'index.html', 'tools/frontend_assets.py', *frontend),
    }
    components = {}
    for component, items in inputs.items():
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
            'build_version_source_sha256': file_sha(tree / 'tools/release_inputs/version.py'), 'artifacts': files}


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--review-repo', required=True, type=Path)
    parser.add_argument('--commit', required=True)
    parser.add_argument('--build-tree', required=True, type=Path)
    parser.add_argument('--artifact', required=True, action='append', type=Path)
    options = parser.parse_args()
    print(json.dumps(build_record(options.review_repo, options.commit, options.build_tree, options.artifact),
                     indent=2, sort_keys=True))
