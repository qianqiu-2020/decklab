"""Offline notice collection uses synthetic installed distributions."""
import hashlib
import importlib.util
import json
from pathlib import Path
import tempfile
import subprocess
import unittest
from types import SimpleNamespace
from unittest.mock import patch

from tools import package_desktop_runtime as desktop_runtime
import test_desktop_runtime_package as desktop_fixture

SCRIPT = Path(__file__).resolve().parent.parent / 'tools/collect_windows_notices.py'
spec = importlib.util.spec_from_file_location('windows_notices', SCRIPT)
notices = importlib.util.module_from_spec(spec)
spec.loader.exec_module(notices)


class NoticeTests(unittest.TestCase):
    def setUp(self):
        source_notices = patch.object(notices, 'native_source_notices', return_value=[])
        source_notices.start()
        self.addCleanup(source_notices.stop)
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        self.root = Path(directory.name)
        self.python = self.root / 'Python.txt'
        self.python.write_text('Python attribution fixture')
        self.destination = self.root / 'bundle' / 'third-party'

    def distribution(self, name, files, version='1.0'):
        return SimpleNamespace(metadata={'Name': name, 'License-Expression': 'MIT'}, version=version,
                               files=files, requires=['dependency>=1; platform_system == "Windows"'],
                               locate_file=lambda file: self.root / file)

    def write(self, name, data):
        path = self.root / name
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(data, encoding='utf-8')
        return name

    def test_versions_nested_notices_hashes_and_utf8_are_collected(self):
        files = [self.write('one.dist-info/licenses/LICENSE', '许可 fixture'),
                 self.write('one.dist-info/licenses/vendor/MIT.txt', 'vendor notice'),
                 self.write('one/code.py', 'do not copy code')]
        result = notices.inventory([self.distribution('One_Package', files)], self.destination, self.python)
        self.assertEqual(result['scope'], 'installed-build-environment-superset')
        row = result['distributions'][0]
        self.assertEqual((row['name'], row['version']), ('One_Package', '1.0'))
        self.assertEqual(len(row['licenses']), 2)
        self.assertEqual(row['requires_dist'], ['dependency>=1; platform_system == "Windows"'])
        for entry in row['licenses']:
            data = (self.destination / entry['file']).read_bytes()
            self.assertEqual(hashlib.sha256(data).hexdigest(), entry['sha256'])
        self.assertEqual(json.loads((self.destination / 'inventory.json').read_text(encoding='utf-8')), result)
        self.assertEqual((self.destination / 'Python-LICENSE.txt').read_bytes(), self.python.read_bytes())

    def test_exact_version_fallback_and_unknown_version_rejection(self):
        license_path = self.root / self.write('fallback/LICENSE.txt', 'upstream notice')
        fallback = {('serial', '1.0'): (license_path, 'https://example.invalid/v1.0/LICENSE')}
        result = notices.inventory([self.distribution('Serial', None)], self.destination, self.python, fallback)
        self.assertEqual(result['distributions'][0]['licenses'][0]['source'], fallback['serial', '1.0'][1])
        with self.assertRaisesRegex(ValueError, 'license files missing'):
            notices.inventory([self.distribution('Serial', None, '2.0')], self.root / 'other', self.python, fallback)
        self.assertFalse((self.root / 'other').exists())

    def test_missing_empty_or_unreadable_notice_fails_without_partial_publication(self):
        empty = self.write('empty/LICENSE', '')
        for files in ([], [empty], ['missing/LICENSE']):
            with self.subTest(files=files), self.assertRaises((ValueError, OSError)):
                notices.inventory([self.distribution('bad', files)], self.destination, self.python, {})
            self.assertFalse(self.destination.exists())
            self.assertEqual(list(self.destination.parent.glob('.notices-*')), [])

    def test_existing_destination_is_never_overwritten(self):
        self.destination.mkdir(parents=True)
        marker = self.destination / 'keep'
        marker.write_text('keep')
        with self.assertRaisesRegex(ValueError, 'already exists'):
            notices.inventory([], self.destination, self.python)
        self.assertEqual(marker.read_text(), 'keep')

    def test_duplicate_and_path_like_names_rejected(self):
        file = self.write('valid/LICENSE', 'notice')
        for distributions in ([self.distribution('../escape', [file])],
                              [self.distribution('a_b', [file]), self.distribution('a-b', [file])]):
            with self.assertRaises(ValueError):
                notices.inventory(distributions, self.destination, self.python)
            self.assertFalse(self.destination.exists())

    def test_license_recognition(self):
        for file in ('LICENSE.txt', 'COPYING', 'NOTICE', 'd.dist-info/licenses/MIT.txt', 'LICENSE.APACHE'):
            self.assertTrue(notices.license_file(file))
        for file in ('code.py', 'license_handler.py', 'licensed.py'):
            self.assertFalse(notices.license_file(file))

    def test_verifier_detects_missing_tampered_and_escaping_files(self):
        file = self.write('valid/LICENSE', 'notice')
        result = notices.inventory([self.distribution('Valid', [file])], self.destination, self.python)
        self.assertEqual(notices.verify(self.destination), result)
        target = self.destination / result['distributions'][0]['licenses'][0]['file']
        target.write_text('changed')
        with self.assertRaisesRegex(ValueError, 'checksum'):
            notices.verify(self.destination)
        target.unlink()
        with self.assertRaises(OSError):
            notices.verify(self.destination)
        entry = result['distributions'][0]['licenses'][0]
        for path in ('../outside', '/absolute', 'C:/outside', 'folder\\outside'):
            entry['file'] = path
            (self.destination / 'inventory.json').write_text(json.dumps(result))
            with self.subTest(path=path), self.assertRaises(ValueError):
                notices.verify(self.destination)

    def test_repository_fallback_is_pinned_to_actual_pyserial_version(self):
        path, source = notices.FALLBACKS['pyserial', '3.5']
        data = path.read_text()
        self.assertIn('Chris Liechti', data)
        self.assertIn('/v3.5/', source)

    def native_bundle(self, versions=('3.0.16', '4.0.3')):
        bundle = self.destination.parent
        for relative, version in zip(notices.OPENSSL_PROVIDERS, versions):
            path = bundle / relative
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_bytes(b'fixture\0OpenSSL ' + version.encode() + b' 11 Feb 2025\0')
        return bundle

    def desktop_sdk(self, bundle):
        repository, sdk, manifest = desktop_fixture.DesktopRuntimePackageTests().fixture(self.root, 'windows-amd64')
        target = bundle / notices.DESKTOP_RUNTIME
        target.parent.mkdir(parents=True, exist_ok=True)
        sdk.rename(target)
        return repository, target, manifest

    def test_desktop_sdk_sources_notices_and_provider_hashes_are_attributed(self):
        bundle = self.native_bundle()
        repository, sdk, sdk_manifest = self.desktop_sdk(bundle)
        extra = sdk / 'third-party' / 'toolchain' / 'COPYING.txt'
        extra.parent.mkdir()
        extra.write_text('extra closure attribution fixture')
        sdk_manifest['files'] = desktop_runtime.tree_inventory(sdk)
        sdk_manifest['files'].pop(desktop_runtime.MANIFEST)
        (sdk / desktop_runtime.MANIFEST).write_text(json.dumps(sdk_manifest))
        with patch.object(desktop_runtime, 'ROOT', repository):
            result = notices.inventory([], self.destination, self.python, native_bundle=bundle)
            self.assertEqual(notices.verify(self.destination), result)
        row = result['desktop_runtime']
        self.assertEqual(row['path'], notices.DESKTOP_RUNTIME)
        self.assertEqual(row['sources'], sdk_manifest['sources'])
        self.assertEqual(set(row['notices']), {'freerdp', 'openssl', 'openh264'})
        self.assertEqual(set(row['providers']), {
            notices.DESKTOP_RUNTIME + '/decklab-freerdp.dll',
            notices.DESKTOP_RUNTIME + '/freerdp3.dll'})
        self.assertIn('desktop-sdk/third-party/toolchain/COPYING.txt',
                      {entry['file'] for entry in row['notice_files']})
        for component, files in row['notices'].items():
            self.assertEqual(files, ['desktop-sdk/' + name for name in sdk_manifest['notices'][component]])
        for entry in row['notice_files']:
            self.assertEqual(hashlib.sha256((self.destination / entry['file']).read_bytes()).hexdigest(),
                             entry['sha256'])

    def test_desktop_sdk_tampering_and_added_sdk_without_inventory_are_rejected(self):
        bundle = self.native_bundle()
        result = notices.inventory([], self.destination, self.python, native_bundle=bundle)
        self.assertNotIn('desktop_runtime', result)
        repository, sdk, _ = self.desktop_sdk(bundle)
        with patch.object(desktop_runtime, 'ROOT', repository):
            with self.assertRaisesRegex(ValueError, 'notice association'):
                notices.verify(self.destination)
        self.destination.rename(self.root / 'old-notices')
        with patch.object(desktop_runtime, 'ROOT', repository):
            result = notices.inventory([], self.destination, self.python, native_bundle=bundle)
            for relative in ('decklab-freerdp.dll', 'third-party/openssl/LICENSE.txt'):
                path = sdk / relative
                original = path.read_bytes()
                path.write_bytes(original + b'tampered')
                with self.subTest(relative=relative), self.assertRaisesRegex(ValueError, 'changed checksums'):
                    notices.verify(self.destination)
                path.write_bytes(original)
            self.assertEqual(notices.verify(self.destination), result)

    def test_desktop_sdk_source_association_and_copied_notices_cannot_be_changed(self):
        bundle = self.native_bundle()
        repository, sdk, _ = self.desktop_sdk(bundle)
        with patch.object(desktop_runtime, 'ROOT', repository):
            result = notices.inventory([], self.destination, self.python, native_bundle=bundle)
            result['desktop_runtime']['sources']['freerdp']['version'] = 'unreviewed'
            (self.destination / 'inventory.json').write_text(json.dumps(result))
            with self.assertRaisesRegex(ValueError, 'notice association'):
                notices.verify(self.destination)
            result['desktop_runtime'] = notices.desktop_runtime_notices(bundle)
            (self.destination / 'inventory.json').write_text(json.dumps(result))
            (self.destination / result['desktop_runtime']['notice_files'][0]['file']).write_bytes(b'tampered')
            with self.assertRaisesRegex(ValueError, 'notice checksum'):
                notices.verify(self.destination)

    def test_invalid_desktop_sdk_fails_atomically_before_notice_publication(self):
        bundle = self.native_bundle()
        repository, sdk, _ = self.desktop_sdk(bundle)
        (sdk / 'unreviewed.dll').write_bytes(b'unreviewed')
        with patch.object(desktop_runtime, 'ROOT', repository), \
                self.assertRaisesRegex(ValueError, 'changed checksums'):
            notices.inventory([], self.destination, self.python, native_bundle=bundle)
        self.assertFalse(self.destination.exists())
        self.assertEqual(list(self.destination.parent.glob('.notices-*')), [])

    def test_desktop_sdk_cannot_escape_through_a_parent_symlink(self):
        bundle = self.native_bundle()
        _, sdk, _ = self.desktop_sdk(bundle)
        outside = self.root / 'outside-desktop-runtime'
        outside.mkdir()
        sdk.rename(outside / sdk.name)
        sdk.parent.rmdir()
        try:
            sdk.parent.symlink_to(outside, target_is_directory=True)
        except OSError:
            self.skipTest('directory symlinks require privileges on this host')
        with self.assertRaisesRegex(ValueError, 'escapes bundle'):
            notices.desktop_runtime_notices(bundle)

    def test_native_providers_copy_exact_licenses_and_verify_binary_hashes(self):
        bundle = self.native_bundle()
        result = notices.inventory([], self.destination, self.python, native_bundle=bundle)
        self.assertEqual([row['version'] for row in result['native_crypto_providers']], ['3.0.16', '4.0.3'])
        self.assertEqual(len(result['runtime_source_notices']), 3)
        self.assertTrue(all(row['scope'].endswith('not-binary-identification')
                            for row in result['runtime_source_notices']))
        self.assertEqual(notices.verify(self.destination), result)
        row = result['native_crypto_providers'][0]
        (bundle / row['binary']).write_bytes(b'changed provider')
        with self.assertRaisesRegex(ValueError, 'native provider checksum'):
            notices.verify(self.destination)

    def test_native_unknown_missing_and_ambiguous_versions_fail_atomically(self):
        bundle = self.native_bundle()
        binary = bundle / notices.OPENSSL_PROVIDERS[0]
        for data in (b'OpenSSL 9.0.0 future', b'no version',
                     b'OpenSSL 3.0.16 old\0OpenSSL 4.0.3 new'):
            binary.write_bytes(data)
            with self.subTest(data=data), self.assertRaises(ValueError):
                notices.inventory([], self.destination, self.python, native_bundle=bundle)
            self.assertFalse(self.destination.exists())
        binary.unlink()
        with self.assertRaises(OSError):
            notices.inventory([], self.destination, self.python, native_bundle=bundle)
        self.assertFalse(self.destination.exists())

    def test_native_shared_version_uses_one_license_and_two_provider_records(self):
        bundle = self.native_bundle(('3.0.16', '3.0.16'))
        result = notices.inventory([], self.destination, self.python, native_bundle=bundle)
        self.assertEqual(len(result['native_crypto_providers']), 2)
        self.assertEqual(len(list((self.destination / 'native').rglob('LICENSE.txt'))), 1)
        self.assertEqual(notices.verify(self.destination), result)

    def test_native_pinned_license_tampering_fails_before_publication(self):
        bundle = self.native_bundle()
        with patch.object(notices, 'OPENSSL_LICENSE_HASH', '0' * 64):
            with self.assertRaisesRegex(ValueError, 'pinned OpenSSL license checksum'):
                notices.inventory([], self.destination, self.python, native_bundle=bundle)
        self.assertFalse(self.destination.exists())

    def test_native_license_tampering_fails_verification(self):
        bundle = self.native_bundle()
        result = notices.inventory([], self.destination, self.python, native_bundle=bundle)
        (self.destination / result['native_crypto_providers'][0]['file']).write_bytes(b'changed')
        with self.assertRaisesRegex(ValueError, 'notice checksum'):
            notices.verify(self.destination)

    def test_runtime_source_notice_tampering_is_detected(self):
        bundle = self.native_bundle()
        result = notices.inventory([], self.destination, self.python, native_bundle=bundle)
        (self.destination / result['runtime_source_notices'][0]['file']).write_bytes(b'changed')
        with self.assertRaisesRegex(ValueError, 'notice checksum'):
            notices.verify(self.destination)

    def test_runtime_source_catalog_tampering_fails_atomically(self):
        bundle = self.native_bundle()
        name, checksum, url = notices.RUNTIME_SOURCE_NOTICES[0]
        with patch.object(notices, 'RUNTIME_SOURCE_NOTICES', [(name, '0' * 64, url)]):
            with self.assertRaisesRegex(ValueError, 'pinned runtime source notice checksum'):
                notices.inventory([], self.destination, self.python, native_bundle=bundle)
        self.assertFalse(self.destination.exists())

    def test_windows_autocrlf_checkout_preserves_pinned_upstream_bytes(self):
        repository = self.root / 'checkout-fixture'
        repository.mkdir()
        (repository / '.gitattributes').write_bytes((notices.ROOT / '.gitattributes').read_bytes())
        relative = 'packaging/third-party/openssl-3.0.16/LICENSE.txt'
        original = (notices.ROOT / relative).read_bytes()
        target = repository / relative
        target.parent.mkdir(parents=True)
        target.write_bytes(original)
        native_sources = {name: (desktop_runtime.ROOT / name).read_bytes()
                          for name in desktop_runtime.SOURCES}
        for name, data in native_sources.items():
            path = repository / name
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_bytes(data)
        def git(*args):
            subprocess.run(['git', '-c', 'core.autocrlf=true', *args], cwd=repository,
                           check=True, stdout=subprocess.PIPE, stderr=subprocess.PIPE)
        git('init', '--quiet')
        git('add', '.gitattributes', relative, *native_sources)
        target.unlink()
        for name in native_sources:
            (repository / name).unlink()
        git('checkout-index', '--all')
        self.assertEqual(target.read_bytes(), original)
        self.assertEqual(hashlib.sha256(target.read_bytes()).hexdigest(), notices.OPENSSL_LICENSE_HASH)
        for name, data in native_sources.items():
            self.assertEqual((repository / name).read_bytes(), data, name)

    def test_paramiko_corresponding_source_is_version_specific_and_hash_pinned(self):
        rows = notices.paramiko_source_notices([{'name': 'paramiko', 'version': '4.0.0'}], self.destination)
        self.assertEqual(rows[0]['scope'], 'unmodified-upstream-source-distribution')
        self.assertEqual(hashlib.sha256((self.destination / rows[0]['file']).read_bytes()).hexdigest(),
                         notices.PARAMIKO_SOURCE_HASH)
        with self.assertRaisesRegex(ValueError, 'unreviewed Paramiko'):
            notices.paramiko_source_notices([{'name': 'paramiko', 'version': '4.1.0'}], self.destination)
        with patch.object(notices, 'PARAMIKO_SOURCE_HASH', '0' * 64):
            with self.assertRaisesRegex(ValueError, 'source archive checksum'):
                notices.paramiko_source_notices([{'name': 'paramiko', 'version': '4.0.0'}], self.destination)

    def test_local_replacement_source_is_copied_and_labeled_without_upstream_claim(self):
        archive = self.root / 'modified-source.tar.gz'
        archive.write_bytes(b'local source archive fixture')
        rows = notices.paramiko_source_notices([{'name': 'Paramiko', 'version': '4.0.0+modified'}],
                                              self.destination, archive)
        self.assertEqual(rows[0]['scope'], 'user-supplied-source-installed-by-builder')
        self.assertEqual(rows[0]['installed_version'], '4.0.0+modified')
        self.assertEqual((self.destination / rows[0]['file']).read_bytes(), archive.read_bytes())
        with self.assertRaisesRegex(ValueError, 'without installed Paramiko'):
            notices.paramiko_source_notices([], self.destination, archive)

    def test_paramiko_source_is_verified_with_other_bundle_notices(self):
        bundle = self.native_bundle()
        file = self.write('paramiko/LICENSE', 'fixture license')
        result = notices.inventory([self.distribution('Paramiko', [file], '4.0.0')],
                                   self.destination, self.python, native_bundle=bundle)
        self.assertEqual(notices.verify(self.destination), result)
        (self.destination / result['corresponding_sources'][0]['file']).write_bytes(b'changed')
        with self.assertRaisesRegex(ValueError, 'notice checksum'):
            notices.verify(self.destination)


class NativeSourceNoticeTests(unittest.TestCase):
    def test_mcp_source_catalog_guards_both_new_rust_providers_and_all_lock_notices(self):
        source = notices.ROOT / 'packaging/third-party/native-source-notices'
        raw = (source / 'inventory.json').read_bytes()
        self.assertEqual(hashlib.sha256(raw).hexdigest(), notices.NATIVE_SOURCE_CATALOG_HASH)
        catalog = json.loads(raw)
        expected = {'_internal/pydantic_core/_pydantic_core.cp312-win_amd64.pyd',
                    '_internal/rpds/rpds.cp312-win_amd64.pyd'}
        self.assertTrue(expected.issubset(catalog['providers']))
        graphs = catalog['supplemental_source_locks']
        self.assertEqual({row['name'] for row in graphs}, {'pydantic_core', 'rpds-py'})
        crates = {(row['name'], row['version']): row for row in catalog['crates']}
        for graph in graphs:
            self.assertIn('superset', graph['graph_scope'])
            self.assertGreater(len(graph['packages']), 0)
            for package in graph['packages']:
                row = crates[package['name'], package['version']]
                self.assertEqual(row['checksum'], package['checksum'])
                self.assertTrue(row['notice_files'])
        for relative, checksum in catalog['files'].items():
            self.assertEqual(hashlib.sha256((source / relative).read_bytes()).hexdigest(), checksum,
                             relative)

    def setUp(self):
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        self.root = Path(directory.name)
        self.source = self.root / 'packaging/third-party/native-source-notices'
        self.source.mkdir(parents=True)
        self.bundle = self.root / 'bundle'
        self.bundle.mkdir()
        self.binary = self.bundle / 'provider.pyd'
        self.binary.write_bytes(b'fixture binary')
        self.license = self.source / 'LICENSE.txt'
        self.license.write_bytes(b'fixture license')
        self.destination = self.bundle / 'third-party'
        desktop = self.root / 'packaging/third-party/linux-mcp-native-notices'
        desktop.mkdir(parents=True)
        (desktop / 'LICENSE.txt').write_bytes(b'fixture desktop license')
        raw = json.dumps({'providers': {}, 'files': {'LICENSE.txt': hashlib.sha256(b'fixture desktop license').hexdigest()}}).encode()
        (desktop / 'inventory.json').write_bytes(raw)
        patched = patch.object(notices, 'DESKTOP_SOURCE_CATALOG_HASH', hashlib.sha256(raw).hexdigest())
        patched.start()
        self.addCleanup(patched.stop)

    def catalog(self, file='LICENSE.txt'):
        data = json.dumps({'providers': {'provider.pyd': hashlib.sha256(self.binary.read_bytes()).hexdigest()},
                           'files': {file: hashlib.sha256(self.license.read_bytes()).hexdigest()}}).encode()
        (self.source / 'inventory.json').write_bytes(data)
        return patch.object(notices, 'NATIVE_SOURCE_CATALOG_HASH', hashlib.sha256(data).hexdigest())

    def test_provider_catalog_and_notice_bytes_are_verified_and_copied(self):
        (self.bundle / 'desktop-component/_internal/aardwolf').mkdir(parents=True)
        with patch.object(notices, 'ROOT', self.root), self.catalog():
            rows = notices.native_source_notices(self.bundle, self.destination)
        self.assertEqual(len(rows), 4)
        for row in rows:
            self.assertEqual(hashlib.sha256((self.destination / row['file']).read_bytes()).hexdigest(), row['sha256'])

    def test_changed_provider_and_notice_fail_instead_of_using_stale_catalog(self):
        with patch.object(notices, 'ROOT', self.root), self.catalog():
            self.binary.write_bytes(b'changed binary')
            with self.assertRaisesRegex(ValueError, 'unreviewed native source provider'):
                notices.native_source_notices(self.bundle, self.destination)
            self.binary.write_bytes(b'fixture binary')
            self.license.write_bytes(b'changed notice')
            with self.assertRaisesRegex(ValueError, 'notice checksum'):
                notices.native_source_notices(self.bundle, self.destination)

    def test_catalog_tampering_and_escaping_notice_fail(self):
        with patch.object(notices, 'ROOT', self.root), self.catalog():
            (self.source / 'inventory.json').write_bytes(b'changed')
            with self.assertRaisesRegex(ValueError, 'catalog checksum'):
                notices.native_source_notices(self.bundle, self.destination)
        with patch.object(notices, 'ROOT', self.root), self.catalog('../LICENSE.txt'):
            with self.assertRaisesRegex(ValueError, 'invalid native source notice path'):
                notices.native_source_notices(self.bundle, self.destination)

    def test_repository_catalog_and_every_notice_match_pinned_hashes(self):
        source = notices.ROOT / 'packaging/third-party/native-source-notices'
        data = (source / 'inventory.json').read_bytes()
        self.assertEqual(hashlib.sha256(data).hexdigest(), notices.NATIVE_SOURCE_CATALOG_HASH)
        catalog = json.loads(data)
        self.assertEqual(len(catalog['crates']), 183)
        self.assertEqual(len(catalog['embedded_cffi_source_headers']['headers']), 8)
        self.assertEqual([row['version'] for row in catalog['rust_toolchains']],
                         ['1.90.0', '1.98.1', '1.99.1', '1.91.0'])
        for relative, checksum in catalog['files'].items():
            self.assertEqual(hashlib.sha256((source / relative).read_bytes()).hexdigest(), checksum)

    def test_installed_notice_verifier_rechecks_source_catalog_provider_binding(self):
        with patch.object(notices, 'ROOT', self.root), self.catalog():
            rows = notices.native_source_notices(self.bundle, self.destination)
        (self.destination / 'Python-LICENSE.txt').write_bytes(b'fixture Python notice')
        manifest = {'schema': 1, 'scope': 'installed-build-environment-superset',
                    'python': {'license': 'Python-LICENSE.txt',
                               'sha256': hashlib.sha256(b'fixture Python notice').hexdigest()},
                    'distributions': [], 'native_source_notices': rows}
        (self.destination / 'inventory.json').write_text(json.dumps(manifest))
        self.assertEqual(notices.verify(self.destination), manifest)
        self.binary.write_bytes(b'changed after notice publication')
        with self.assertRaisesRegex(ValueError, 'unreviewed native source provider'):
            notices.verify(self.destination)
