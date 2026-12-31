"""Check shipped relative links in every release layout, without installation."""
from pathlib import Path
import base64
import hashlib
import json
import re
import subprocess
import sys
import tempfile
import unittest
from urllib.parse import unquote, urlsplit

from tools.package_docs import LINK, publish, render


class PackageDocsTests(unittest.TestCase):
    def test_browser_assets_match_the_pinned_distributions(self):
        root = Path(__file__).resolve().parents[1]
        for name, license_id in [('ace', 'BSD-3-Clause'), ('preact', 'MIT')]:
            with self.subTest(component=name):
                directory = root / 'vendor' / name
                source = json.loads((directory / 'source.json').read_text())
                self.assertEqual(source['license'], license_id)
                self.assertIn('LICENSE', source['files'])
                self.assertEqual(set(source['files']), {path.name for path in directory.iterdir() if path.name != 'source.json'})
                for filename, expected in source['files'].items():
                    self.assertEqual(hashlib.sha256((directory / filename).read_bytes()).hexdigest(), expected, filename)

    def test_desktop_vendor_sources_cover_exact_hashes_and_complete_module_closure(self):
        root = Path(__file__).resolve().parents[1]
        directory = root / 'vendor/novnc'
        source = json.loads((directory / 'source.json').read_text())
        self.assertEqual((source['version'], source['license'], source['transform']), ('1.7.0', 'MPL-2.0', None))
        self.assertEqual(set(source['files']), {
            path.relative_to(directory).as_posix() for path in directory.rglob('*')
            if path.is_file() and path.name != 'source.json'})
        for name, expected in source['files'].items():
            self.assertEqual(hashlib.sha256((directory / name).read_bytes()).hexdigest(), expected['sha256'], name)
        imports = re.compile(r'\b(?:import|export)\s+(?:[^\"\']*?\s+from\s+)?[\"\']([^\"\']+)[\"\']')
        pending, visited = list(source['entry_points']), set()
        while pending:
            name = pending.pop()
            if name in visited:
                continue
            visited.add(name)
            path = directory / name
            for specifier in imports.findall(path.read_text()):
                self.assertTrue(specifier.startswith('.'), (name, specifier))
                dependency = (path.parent / specifier).resolve()
                self.assertTrue(dependency.is_relative_to(directory.resolve()))
                relative = dependency.relative_to(directory.resolve()).as_posix()
                self.assertIn(relative, source['files'])
                pending.append(relative)
        self.assertEqual(visited, {name for name in source['files'] if name.endswith('.js')})

    def test_published_third_party_explains_the_vendored_dependency_boundary(self):
        for platform in ('linux', 'windows', 'darwin'):
            with self.subTest(platform=platform), tempfile.TemporaryDirectory() as directory:
                root = Path(directory)
                publish(root, platform)
                text = (root / 'THIRD_PARTY.md').read_text()
                for detail in ('noVNC 1.7.0', 'MPL-2.0', 'vendor/novnc/source.json', 'Gorilla WebSocket',
                               'xterm-go', 'third-party/mcp-gateway/inventory.json'):
                    self.assertIn(detail, text)

    def test_windows_channel_guide_uses_the_previous_installer_path(self):
        for platform in ('windows', 'linux', 'darwin'):
            with self.subTest(platform=platform), tempfile.TemporaryDirectory() as tmp:
                root = Path(tmp)
                publish(root, platform)
                docs = root if platform == 'linux' else root / 'docs'
                guide = docs / 'development/channel-drivers.md'
                links = (docs / 'development/board-links.md').read_text(encoding='utf-8')
                index = (docs / 'index.md').read_text(encoding='utf-8')
                if platform == 'windows':
                    self.assertFalse(guide.exists())
                    self.assertIn('(development/board-links.md#channel-drivers)', index)
                    self.assertIn('(board-links.md#channel-drivers)', links)
                    self.assertIn('<a id="channel-drivers"></a>', links)
                    self.assertIn('## 驱动协议 v1', links)
                else:
                    self.assertTrue(guide.is_file())
                    self.assertIn('(development/channel-drivers.md)', index)
                    self.assertNotIn('## 驱动协议 v1', links)

    def test_windows_diagrams_preserve_previous_installer_paths(self):
        assets = Path(__file__).resolve().parents[1] / 'docs/assets'
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            publish(root, 'windows')
            self.assertEqual({p.name for p in (root / 'docs/assets').iterdir()},
                             {'board-uart.png', 'com260-j14.png', 'esp32-control-cable.png',
                              'muse-pi-pro-buttons.png', 'pico-buttons.png'})
            self.assertEqual((root / 'docs/assets/board-uart.png').read_bytes(),
                             (assets / 'uart-sockets.png').read_bytes())
            for doc, names in [('README-project.md', ['decklab-system-en']),
                               ('README.zh-CN.md', ['decklab-system']),
                               ('docs/modules/hardware-control.md', ['esp32-connections', 'usb-ports'])]:
                text = (root / doc).read_text(encoding='utf-8')
                for name in names:
                    label = f'[decklab-image-{name}]'
                    self.assertIn(']' + label, text)
                    encoded = text.split(f'\n{label}: data:image/png;base64,', 1)[1].splitlines()[0]
                    self.assertEqual(base64.b64decode(encoded, validate=True), (assets / (name + '.png')).read_bytes())

    def test_all_published_relative_links_and_images_resolve_on_every_platform(self):
        for platform in ('linux', 'windows', 'darwin'):
            with self.subTest(platform=platform), tempfile.TemporaryDirectory() as directory:
                root = Path(directory) / 'bundle'
                outputs = publish(root, platform)
                self.assertFalse(any(root.rglob('*.py')))
                self.assertFalse((root / 'examples/decklabctl.py.md').exists())
                source = Path(__file__).resolve().parents[1] / '.claude/skills/decklab-flash/SKILL.md'
                self.assertEqual((root / 'examples/decklab-flash.md').read_bytes(), source.read_bytes())
                for name in ('reader.go', 'ext.go', 'fat.go', 'boot_volume.go'):
                    shared = Path(__file__).resolve().parents[1] / 'native/mcp-gateway/internal/stationimage' / name
                    self.assertEqual((root / 'examples/removable-media/stationimage' / name).read_bytes(), shared.read_bytes())
                for name in ('integration.patch', 'k3_physical_nor.go', 'k3_physical_nor_test.go'):
                    source = Path(__file__).resolve().parents[1] / 'packaging/flash-components/k3-nor' / name
                    if platform == 'windows':
                        self.assertFalse((root / 'examples/k3-nor').exists())
                        guide = (root / 'docs/development/complete-build.md').read_text(encoding='utf-8')
                        self.assertIn('](#k3-nor)', guide)
                        self.assertIn('## K3 NOR\n', guide)
                        example = guide.split(f'### `{name}`\n\n~~~~', 1)[1].split('\n', 1)[1].split('~~~~\n', 1)[0]
                        self.assertEqual(example, source.read_text(encoding='utf-8'))
                    else:
                        self.assertEqual((root / 'examples/k3-nor' / name).read_bytes(), source.read_bytes())
                self.assertFalse(any(root.rglob('SKILL*.md')))
                for example in root.glob('examples/*.py.md'):
                    src = example.read_text(encoding='utf-8').split('~~~~python\n', 1)[1].removesuffix('~~~~\n')
                    original = Path(__file__).resolve().parents[1]
                    name = example.stem
                    path = next(p / name for p in [original, original / 'tools', original / 'examples']
                                if (p / name).is_file())
                    self.assertEqual(src, path.read_text(encoding='utf-8').rstrip('\n') + '\n')
                    (root.parent / name).write_text(src, encoding='utf-8')
                route_tool = root.parent / 'render_station_ingress.py'
                help_text = subprocess.check_output([sys.executable, str(route_tool), '--help'], text=True)
                self.assertIn('--gateway-pod', help_text)
                self.assertIn('`reset <slot>`', (root / 'examples/esphome-board-driver.md').read_text(encoding='utf-8'))
                example = Path('examples/release-selftest.json')
                self.assertEqual((root / example).read_bytes(),
                                 (Path(__file__).resolve().parents[1] / example).read_bytes())
                docs = root if platform == 'linux' else root / 'docs'
                guide = docs / 'operations/serial-drivers.md'
                links = {(guide.parent / unquote(urlsplit(m[2]).path)).resolve()
                         for m in LINK.finditer(guide.read_text(encoding='utf-8'))}
                for name in ('board.json', 'relay.json', 'meter.json'):
                    example = Path('examples/serial-drivers') / name
                    target = root / example
                    self.assertIn(target.resolve(), links)
                    self.assertEqual(target.read_bytes(), (Path(__file__).resolve().parents[1] / example).read_bytes())
                    self.assertEqual(json.loads(target.read_bytes())['schema'], 1)
                count = 0
                for path in outputs:
                    if path.suffix != '.md':
                        continue
                    for match in LINK.finditer(path.read_text(encoding='utf-8')):
                        link = urlsplit(match[2])
                        if link.scheme or link.netloc or not link.path or link.path.startswith('/'):
                            continue
                        target = (path.parent / unquote(link.path)).resolve()
                        self.assertTrue(target.is_relative_to(root.resolve()), (path, link.path))
                        self.assertTrue(target.is_file(), (path, link.path))
                        count += 1
                self.assertGreater(count, 25)
                if platform == 'linux':
                    self.assertTrue((root / 'reference/http-api.md').is_file())
                    self.assertIn('(operations/install-linux.md)', (root / 'README.md').read_text(encoding='utf-8'))
                    self.assertIn('(../examples/hardware.json)', (root / 'modules/hardware-control.md').read_text(encoding='utf-8'))
                else:
                    self.assertTrue((root / 'docs/reference/http-api.md').is_file())
                    self.assertIn('(docs/index.md)', (root / 'README-project.md').read_text(encoding='utf-8'))
                    self.assertIn('(README-project.md)', (root / 'README.zh-CN.md').read_text(encoding='utf-8'))
                if platform == 'darwin':
                    guide = (root / 'README.md').read_text(encoding='utf-8')
                    self.assertNotIn('-macos-arm64-complete.', guide)
                    for token in ('-macos-arm64.dmg', 'Contents/Resources/DeckLab.zip',
                                  '手动升级一次', '继续卸载', 'package.dmg',
                                  'Install DeckLab.app', 'Install-DeckLab.command'):
                        self.assertIn(token, guide)
                    for token in ('release-edition.txt', 'community', 'internal'):
                        self.assertIn(token, guide.split('Install-DeckLab.command', 1)[0])
                    self.assertIn('(docs/operations/station-https.md)', guide)
                    self.assertIn('(docs/index.md)', guide)

    def test_link_render_preserves_fragments_queries_and_external_links(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            source = root / 'src/a.md'
            source.parent.mkdir()
            source.write_text('[local](b.md?q=1#section) [web](https://example.invalid/a) [anchor](#here)')
            target = root / 'bundle/a.md'
            other = root / 'bundle/docs/中文 guide.md'
            result = render(source, target, {(source.parent / 'b.md').resolve(): other})
            self.assertIn('(docs/%E4%B8%AD%E6%96%87%20guide.md?q=1#section)', result)
            self.assertIn('(https://example.invalid/a)', result)
            self.assertIn('(#here)', result)

    def test_unshipped_link_fails_and_runtime_directory_is_not_modified(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            source = root / 'source.md'
            source.write_text('[missing](missing.md)')
            with self.assertRaisesRegex(ValueError, 'unpackaged'):
                render(source, root / 'out.md', {})
            (root / 'bundle/data').mkdir(parents=True)
            sentinel = root / 'bundle/data/keep'
            sentinel.write_text('keep')
            with self.assertRaisesRegex(ValueError, 'runtime'):
                publish(root / 'bundle', 'windows')
            self.assertEqual(sentinel.read_text(encoding='utf-8'), 'keep')
            self.assertFalse((root / 'bundle/README.md').exists())
