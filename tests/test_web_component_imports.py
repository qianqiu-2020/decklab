"""A Web component update must import only names an older station already has.

tools/build_web_assets.py --include-runtime ships the Web runtime modules onto
a station whose other files stay at the installed release. Every import those
modules make of a module that does not ship with them must therefore resolve
against that older release. The oldest release such a component must still
run on is BASELINE; the test reads its files with git and skips when the tag
is not in this checkout.
"""
import ast
from functools import lru_cache
from io import BytesIO
import os
from pathlib import Path
import subprocess
import sys
from tempfile import TemporaryDirectory
import unittest
from zipfile import ZipFile

from decklab_core.web_assets import WEB_MCP_MODULES, WEB_MODULES, WEB_RUNTIME_MODULES

ROOT = Path(__file__).resolve().parents[1]
BASELINE = 'v1.19.184'


def _git(*args):
    return subprocess.run(('git', *args), cwd=ROOT, capture_output=True, check=False)


@lru_cache(maxsize=None)
def baseline_files():
    try:
        listed = _git('ls-tree', '-r', '--name-only', BASELINE + '^{commit}')
    except OSError:
        return None
    if listed.returncode:
        return None
    return frozenset(listed.stdout.decode('utf-8').splitlines())


@lru_cache(maxsize=None)
def baseline_source(path):
    shown = _git('show', '%s:%s' % (BASELINE, path))
    if shown.returncode:
        raise AssertionError('cannot read %s at %s' % (path, BASELINE))
    return shown.stdout.decode('utf-8')


def module_path(name, files):
    """Return the file that defines dotted module name in files, or None."""
    base = name.replace('.', '/')
    for candidate in (base + '.py', base + '/__init__.py'):
        if candidate in files:
            return candidate
    return None


def _bound_names(statements, names):
    for node in statements:
        if isinstance(node, (ast.FunctionDef, ast.AsyncFunctionDef, ast.ClassDef)):
            names.add(node.name)
        elif isinstance(node, ast.Assign):
            for target in node.targets:
                names.update(n.id for n in ast.walk(target) if isinstance(n, ast.Name))
        elif isinstance(node, (ast.AnnAssign, ast.AugAssign)) and isinstance(node.target, ast.Name):
            names.add(node.target.id)
        elif isinstance(node, ast.Import):
            names.update((alias.asname or alias.name).split('.')[0] for alias in node.names)
        elif isinstance(node, ast.ImportFrom):
            for alias in node.names:
                names.add('*' if alias.name == '*' else alias.asname or alias.name)
        # Definitions guarded by if/try/with at module level still bind names.
        for field in ('body', 'orelse', 'finalbody'):
            if isinstance(node, (ast.If, ast.Try, ast.With, ast.For, ast.While)) and hasattr(node, field):
                _bound_names(getattr(node, field), names)
        if isinstance(node, ast.Try):
            for handler in node.handlers:
                _bound_names(handler.body, names)
    return names


@lru_cache(maxsize=None)
def baseline_names(path):
    return frozenset(_bound_names(ast.parse(baseline_source(path)).body, set()))


def imports(path):
    """Yield (line, module, attribute names) for every import in a source file.

    Imports inside functions count too: a lazy import that fails still breaks
    the route that runs it.
    """
    package = path.removesuffix('.py').split('/')[:-1]
    if path.endswith('/__init__.py'):
        package = path.removesuffix('/__init__.py').split('/')
    tree = ast.parse((ROOT / path).read_text(encoding='utf-8'))
    for node in ast.walk(tree):
        if isinstance(node, ast.Import):
            for alias in node.names:
                yield node.lineno, alias.name, ()
        elif isinstance(node, ast.ImportFrom):
            if node.level:
                anchor = package[:len(package) - node.level + 1]
                module = '.'.join(anchor + ([node.module] if node.module else []))
            else:
                module = node.module
            yield node.lineno, module, tuple(alias.name for alias in node.names)


def current_module_path(name):
    base = name.replace('.', '/')
    for candidate in (base + '.py', base + '/__init__.py'):
        if (ROOT / candidate).is_file():
            return candidate
    return None


def repository_module(name):
    """Only this repository's modules can be missing on an older station."""
    top = name.split('.')[0]
    return (ROOT / (top + '.py')).is_file() or (ROOT / top / '__init__.py').is_file()


def shipped_with(path):
    # A component built for a station without Web MCP carries only the Web
    # modules, so those must not depend on new MCP module contents either.
    return WEB_RUNTIME_MODULES if path in WEB_MCP_MODULES else WEB_MODULES


def missing_on_baseline(path, files, found=None):
    """List the imports in path that a BASELINE station could not satisfy."""
    shipped = shipped_with(path)
    problems = []
    for line, module, names in imports(path) if found is None else found:
        if not repository_module(module):
            continue
        if current_module_path(module) in shipped:
            continue
        source = module_path(module, files)
        if source is None:
            problems.append('%s:%d imports %s, which %s lacks' % (path, line, module, BASELINE))
            continue
        package = source.endswith('/__init__.py')
        for name in names:
            if name == '*':
                continue
            submodule = module + '.' + name
            if package and module_path(submodule, WEB_RUNTIME_MODULES) in shipped:
                continue
            if package and module_path(submodule, files):
                continue
            defined = baseline_names(source)
            if name not in defined and '*' not in defined:
                problems.append('%s:%d imports %s from %s, which %s lacks' % (path, line, name, module, BASELINE))
    return problems


class WebFilterTests(unittest.TestCase):
    def test_web_and_collector_filter_the_same_batch_receipts(self):
        # The old runtime allowlist cannot ship an updated collaboration.py.
        names = {'identification_batch', 'shared_task_page'}

        def rules(module):
            tree = ast.parse((ROOT / 'decklab_core' / module).read_text(encoding='utf-8'))
            return {node.name: ast.dump(node) for node in tree.body
                    if isinstance(node, ast.FunctionDef) and node.name in names}

        web = rules('control_server.py')
        self.assertEqual(set(web), names)
        self.assertEqual(web, rules('collaboration.py'))


class WebComponentImportTests(unittest.TestCase):
    def setUp(self):
        self.files = baseline_files()
        if self.files is None:
            self.skipTest('%s is not in this checkout' % BASELINE)

    def test_runtime_modules_import_only_names_the_baseline_station_has(self):
        for path in sorted(WEB_RUNTIME_MODULES):
            with self.subTest(module=path):
                self.assertEqual(missing_on_baseline(path, self.files), [])

    def test_web_only_upgrade_uses_the_installed_loader_and_collector(self):
        archive = _git('archive', '--format=zip', BASELINE, 'decklab_core', 'decklabctl.py', 'decklab_mcp.py')
        self.assertEqual(archive.returncode, 0, archive.stderr)
        with TemporaryDirectory() as directory:
            with ZipFile(BytesIO(archive.stdout)) as source:
                source.extractall(directory)
            program = """
from pathlib import Path
import sys
from types import SimpleNamespace
sys.path.insert(0, str(Path.cwd()))
from decklab_core.web_runtime import use_web_modules
from decklab_core.web_assets import WEB_MODULES, WEB_RUNTIME_MODULES
runtime = WEB_RUNTIME_MODULES if sys.argv[2] == 'full' else WEB_MODULES
root = Path(sys.argv[1])
use_web_modules(SimpleNamespace(root=root, runtime_files=runtime))
from decklab_core import control_server as web, collaboration
assert Path(web.__file__).resolve().parent == root / 'decklab_core'
assert Path(collaboration.__file__).resolve().parent == Path.cwd() / 'decklab_core'
parent = 'a' * 24
batch = {'kind': 'hardware-enter-download', 'result': {'operation': 'identify-batch'}}
child = {'kind': 'flash-inspect', 'flash': {'parent_task_id': parent},
         'request_id': 'identify-usb-' + parent + '-slot2'}
single = dict(child, request_id='single')
rows = [batch, child, single]
assert web.shared_task_page(lambda start: rows[start:start+1], 1, 0) == [single]
"""
            env = {k: v for k, v in os.environ.items() if not k.startswith('DECKLAB_')}
            env['DECKLAB_BASE'] = directory
            for mode in ('web', 'full'):
                with self.subTest(mode=mode):
                    result = subprocess.run([sys.executable, '-IB', '-c', program, str(ROOT), mode],
                                            cwd=directory, env=env, capture_output=True, timeout=30)
                    self.assertEqual(result.returncode, 0, result.stderr.decode(errors='replace'))

    def test_checker_reports_a_name_the_baseline_lacks(self):
        # Guards the checker itself: a new helper imported from a collector
        # module and a new collector module are reported; an unchanged import
        # and a submodule that ships with the component are not.
        fixture = ((1, 'decklabctl', ('ClientError', 'missing_in_baseline_fixture')),
                   (2, 'decklab_core.missing_module_fixture', ('value',)),
                   (3, 'decklabctl', ('Client',)),
                   (4, 'decklab_core.mcp_tools', ('bounded',)))
        problems = missing_on_baseline('decklab_mcp.py', self.files, fixture)
        self.assertEqual(len(problems), 2, problems)
        self.assertIn('missing_in_baseline_fixture', problems[0])
        self.assertIn('decklab_core.missing_module_fixture', problems[1])

    def test_relative_imports_resolve_to_package_modules(self):
        found = {(module, names) for _, module, names in imports('decklab_core/mcp_tools/archives.py')}
        self.assertIn(('decklab_core.mcp_tools', ('bounded',)), found)
        found = {(module, names) for _, module, names in imports('decklab_core/control_server.py')}
        self.assertIn(('decklab_core', ('__version__', 'browser_auth', 'maintainer_recovery', 'static_assets')), found)

if __name__ == '__main__':
    unittest.main()
