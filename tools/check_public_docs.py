"""Offline documentation inventory check; never imports host/collector modules.

This checks name coverage, not parameter semantics, defaults or platform behavior.
Those still require review and contract tests.
"""
from pathlib import Path
import re


ROOT = Path(__file__).resolve().parents[1]
ENVIRONMENT = re.compile(r'\bDECKLAB_[A-Z0-9_]+\b')
GUIDES = ('reference/environment', 'operations/install-linux', 'operations/install-windows',
          'operations/log-operations', 'modules/file-transfer', 'modules/hardware-control',
          'modules/flashing', 'modules/agent-access')


STRING = r'"([a-z][a-z0-9_/-]*)"'
ABSOLUTE_ROUTE = re.compile(r'["\x60](/api/[a-zA-Z0-9_/-]+|/healthz)[?"\x60]')
CASES = re.compile(r'\bcase\s+((?:"[a-z][a-z0-9_/-]*"\s*,?\s*)+):')


def inventory(root):
    """Scan the native dispatchers without starting a station or importing its runtime.

    Some handlers receive a full request, others receive a path stripped of
    /api/ or /api/desktop/. Center calls use a separate /api/fleet/ prefix.
    Count Home Assistant endpoints used by its client, excluding test servers.
    """
    gateway = Path(root) / 'native/mcp-gateway'
    environment, routes = set(), {'/healthz'}
    for source in gateway.rglob('*.go'):
        if source.name.endswith('_test.go') or {'vendor', 'testdata'} & set(source.parts):
            continue
        code = source.read_text(encoding='utf-8')
        code = re.sub(r'(?m)^\s*//.*$', '', code)
        file = source.relative_to(gateway).as_posix()
        environment.update(name for name in ENVIRONMENT.findall(code) if not name.endswith('_'))
        if file == 'internal/stationsettings/fields.go':
            fields = code.partition('var fields =')[2].partition('\n}')[0]
            environment.update('DECKLAB_' + key for key in re.findall(r'\{"([A-Z0-9_]+)",', fields))
        routes.update(s for s in ABSOLUTE_ROUTE.findall(code) if not s.endswith(('/', '-')))
        if file == 'internal/stationcore/http.go':
            for group in CASES.findall(code):
                routes.update('/api/' + s for s in re.findall(STRING, group))
            routes.update('/api/' + s for s in re.findall(r'r\.path\s*[!=]=\s*' + STRING, code))
        elif file == 'internal/stationcore/visual.go':
            routes.update('/api/desktop/' + s for s in re.findall(r'"(reserved-[a-z-]+)"', code))
        elif file in ('internal/stationweb/update.go', 'internal/stationweb/sharing.go'):
            routes.update('/api/' + s for s in re.findall(r'\bpath\s*==\s*' + STRING, code))
            for group in re.findall(r'\bone\(n,([^)]*)\)', code):
                routes.update('/api/' + s for s in re.findall(STRING, group))
        elif file.startswith('internal/stationfleet/'):
            routes.update('/api/fleet/' + s for s in re.findall(r'\.(?:center|centerRequest|releaseRequest)\([^,]+,[^,]+,\s*' + STRING + r'\s*,', code))
    if not gateway.is_dir():
        raise ValueError('Missing native workstation sources')
    return environment, routes



def check(root=ROOT):
    root = Path(root)
    environment, routes = inventory(root)
    api = (root / 'docs/reference/http-api.md').read_text(encoding='utf-8')
    configuration = '\n'.join((root / ('docs/' + guide + '.md')).read_text(encoding='utf-8')
                              for guide in GUIDES)
    documented_environment = set(ENVIRONMENT.findall(configuration))
    documented_routes = set(re.findall(r'/(?:api/[a-zA-Z0-9_/-]+|healthz)\b', api))
    missing = ['Undocumented environment variable: ' + name
               for name in sorted(environment - documented_environment)]
    missing += ['Undocumented API route: ' + route for route in sorted(routes - documented_routes)]
    return environment, routes, missing


if __name__ == '__main__':
    environment, routes, missing = check()
    for failure in missing:
        print(failure)
    if missing:
        raise SystemExit(1)
    print('Documented inventory: %d host variables, %d API routes; semantic review remains separate.'
          % (len(environment), len(routes)))
