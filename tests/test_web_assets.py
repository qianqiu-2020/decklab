from contextlib import ExitStack
import hashlib
import http.client
import json
import os
from pathlib import Path
import socket
import stat
import subprocess
import sys
from tempfile import TemporaryDirectory
import threading
import time
import unittest
from unittest.mock import patch
from zipfile import ZipFile, ZipInfo

from decklab_core.control_server import ControlHandler, WebTCPServer
from decklab_core.updates import UpdateError
from decklab_core.web_assets import MANIFEST, WEB_ENTRY, WEB_MODULES, WEB_RUNTIME_MODULES, WebAssets
from decklab_core.web_assets_update import LinuxWebService, _installation_lock, _verify_peer, compatible_release, online_package
from tools.build_web_assets import build


class WebAssetsTest(unittest.TestCase):
    def setUp(self):
        temporary = TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.root = Path(temporary.name)
        self.base = self.root / 'installation'
        self.base.mkdir()
        for name, value in {'installation.json': '{"version":"1.19.116"}', 'release-edition.txt': 'internal',
                            '.collector-build-id': '1' * 64, '.agent-build-id': '2' * 64,
                            'index.html': 'factory index'}.items():
            (self.base / name).write_text(value, encoding='utf-8')
        self.source = self.root / 'source'
        (self.source / 'static').mkdir(parents=True)
        (self.source / 'index.html').write_text('component index', encoding='utf-8')
        (self.source / 'static' / 'app.js').write_text('/* component */', encoding='utf-8')
        self.required = {'index.html', 'static/app.js'}
        self.archive = self.root / 'web.zip'
        self.assets = WebAssets(self.base, self.root / 'assets', owner=os.getuid())

    def stage(self):
        digest = build(self.source, self.base, '1.19.117', self.archive, self.required)
        return self.assets.stage(self.archive, digest, self.required, expected_version='1.19.117')

    def test_activate_rollback_and_reconcile_already_selected_slot(self):
        target = self.stage()
        restarted = []
        self.assertIsNone(self.assets.selected(self.required))
        self.assets.change(target.digest, restarted.append, self.required)
        self.assets.change(target.digest, restarted.append, self.required)
        self.assertEqual(self.assets.selected(self.required), target)
        self.assets.change(self.assets.selection()['previous'], restarted.append, self.required)
        self.assertIsNone(self.assets.selected(self.required))
        self.assertEqual(self.assets.selection()['previous'], target.digest)
        self.assertEqual(restarted, [target, target, None])

    def test_browser_rollback_offer_rejects_a_replaced_selection(self):
        first = self.stage()
        restarted = []
        self.assets.change(first.digest, restarted.append, self.required)
        old = self.assets.rollback_offer(self.required, first.digest)
        self.assertEqual(old['version'], '1.19.116')
        digest = build(self.source, self.base, '1.19.118', self.archive, self.required)
        second = self.assets.stage(self.archive, digest, self.required)
        self.assets.change(second.digest, restarted.append, self.required)
        self.assertIsNone(self.assets.rollback_offer(self.required, first.digest))
        with self.assertRaisesRegex(UpdateError, '已选网页组件已变化'):
            self.assets.rollback(restarted.append, self.required, expected=old)
        current = self.assets.rollback_offer(self.required, second.digest)
        self.assertEqual(current['version'], '1.19.117')
        self.assets.rollback(restarted.append, self.required, expected=current)
        self.assertEqual(self.assets.selected(self.required), first)
        self.assertIsNone(self.assets.rollback_offer(self.required, first.digest))
        self.assertEqual(restarted, [first, second, first])

    def test_rollback_http_requires_local_operator_and_exact_current_offer(self):
        target = self.stage()
        handler = type('RollbackControl', (ControlHandler,), {
            'web_assets_enabled': True, 'web_assets': target, 'auth_token': 'generated-test-token',
            'static_root': str(self.base), 'allowed_static': {'/static/app.js'}, 'trust_loopback': False,
        })
        self.assets.change(target.digest, lambda _: None, self.required)
        with WebTCPServer(('127.0.0.1', 0), handler) as server:
            server.open_update_installer = lambda version: self.fail('whole package install called')
            server.web_rollback_offer = lambda installation, required, active: self.assets.rollback_offer(required, active)
            requests = []

            def launch(version, token):
                request = {'version': version, 'token': token}
                requests.append(request)
                self.assets.rollback(lambda slot: setattr(handler, 'web_assets', slot), self.required, expected=request)

            server.open_web_rollback = launch
            worker = threading.Thread(target=server.serve_forever)
            worker.start()
            host, port = server.server_address

            def call(method, body=None, **overrides):
                headers = {'Authorization': 'Bearer generated-test-token',
                           'Content-Type': 'application/json'}
                if method == 'POST':
                    headers['Origin'] = f'http://{host}:{port}'
                connection = http.client.HTTPConnection(host, port, timeout=3)
                try:
                    connection.request(method, '/api/update-web-rollback',
                                       body=json.dumps(body) if body is not None else None,
                                       headers={**headers, **overrides})
                    response = connection.getresponse()
                    return response.status, json.loads(response.read())
                finally:
                    connection.close()

            try:
                status, offer = call('GET')
                self.assertEqual(status, 200)
                self.assertEqual(offer['version'], '1.19.116')
                self.assertEqual(call('GET', Authorization='Bearer wrong')[0], 401)
                self.assertEqual(call('GET', Host='workstation.example.test')[0], 403)
                self.assertEqual(call('POST', offer, **{'X-Forwarded-Host': host})[0], 403)
                self.assertEqual(call('POST', offer, Origin='http://workstation.example.test')[0], 403)
                self.assertEqual(call('POST', offer)[0], 400)
                self.assertEqual(call('POST', {'token': '0' * 64})[0], 409)
                submission = {'token': offer['token']}
                self.assertEqual(call('POST', submission), (200, {'ok': True, 'version': offer['version'],
                                  'component': 'web-rollback', 'state': 'install-started'}))
                self.assertEqual(call('POST', submission)[0], 409)
                self.assertEqual(call('GET'), (200, {}))
                self.assertEqual(requests, [offer])
            finally:
                server.shutdown()
                worker.join(5)

    def test_restore_served_stock_if_previous_archive_is_incompatible(self):
        original = self.stage()
        self.assets.change(original.digest, lambda _: None, self.required)
        (self.base / '.collector-build-id').write_text('3' * 64)
        target = self.stage()
        restarts = []

        def restart(slot):
            restarts.append(slot)
            if slot:
                raise OSError('readiness failed')

        with self.assertRaisesRegex(UpdateError, '原网页已恢复'):
            self.assets.change(target.digest, restart, self.required)
        self.assertEqual(self.assets.selection()['active'], original.digest)
        self.assertEqual(restarts, [target, None])

    def test_reject_wrong_channel_version_archive_digest_and_route_set(self):
        digest = build(self.source, self.base, '1.19.117', self.archive, self.required)
        with self.assertRaisesRegex(UpdateError, 'SHA-256'):
            self.assets.stage(self.archive, '0' * 64, self.required)
        with self.assertRaisesRegex(UpdateError, '发布记录'):
            self.assets.stage(self.archive, digest, self.required, expected_version='1.19.118')
        with self.assertRaisesRegex(UpdateError, '列表'):
            self.assets.stage(self.archive, digest, self.required | {'static/other.js'})
        (self.base / 'release-edition.txt').write_text('community')
        with self.assertRaisesRegex(UpdateError, '不兼容'):
            self.assets.stage(self.archive, digest, self.required)
        self.assertIsNone(self.assets.selected(self.required))

    def test_reject_extra_archive_path_symlink_and_wrong_content(self):
        digest = build(self.source, self.base, '1.19.117', self.archive, self.required)
        with ZipFile(self.archive) as stock:
            manifest = stock.read(MANIFEST)

        symlink = ZipInfo('static/app.js')
        symlink.create_system = 3
        symlink.external_attr = (stat.S_IFLNK | 0o777) << 16
        for filename, extra, error in (('static/app.js', '../forbidden', '列表'),
                                       (symlink, None, '列表'),
                                       ('static/app.js', None, '摘要')):
            with ZipFile(self.archive, 'w') as bad:
                bad.writestr(MANIFEST, manifest)
                bad.writestr('index.html', (self.source / 'index.html').read_bytes())
                bad.writestr(filename, b'changed')
                if extra:
                    bad.writestr(extra, b'unexpected')
            changed = hashlib.sha256(self.archive.read_bytes()).hexdigest()
            self.assertNotEqual(digest, changed)
            with self.assertRaisesRegex(UpdateError, error):
                self.assets.stage(self.archive, changed, self.required)
        self.assertIsNone(self.assets.selected(self.required))

    def test_installer_lock_refuses_overlapping_switch(self):
        with _installation_lock(self.assets):
            with self.assertRaisesRegex(UpdateError, '另一个 Web 组件安装'):
                with _installation_lock(self.assets):
                    self.fail('second installer acquired the lock')

    def test_runtime_uses_only_verified_web_modules(self):
        (self.source / 'decklab_core').mkdir()
        for name in WEB_MODULES:
            (self.source / name).write_text(f'# source: {name}', encoding='utf-8')
        (self.source / 'static' / 'extra.js').write_text('/* new Web route */', encoding='utf-8')
        digest = build(self.source, self.base, '1.19.117', self.archive, self.required | {'static/extra.js'},
                       include_runtime=True)
        staged = self.assets.stage(self.archive, digest, self.required)
        self.assertEqual(staged.runtime_sha256, hashlib.sha256((self.source / WEB_ENTRY).read_bytes()).hexdigest())
        self.assertEqual((staged.root / 'static' / 'extra.js').read_text(), '/* new Web route */')
        self.assets.change(digest, lambda _: None, self.required)
        self.assertEqual(self.assets.selected(None), staged)
        (staged.root / WEB_ENTRY).write_text('# changed', encoding='utf-8')
        with self.assertRaisesRegex(UpdateError, '代码与清单摘要'):
            self.assets.selected(None)

    def test_archive_prevents_replacement_of_collector_code(self):
        build(self.source, self.base, '1.19.117', self.archive, self.required)
        with ZipFile(self.archive, 'a') as archive:
            archive.writestr('decklab_core/collector_server.py', '# unexpected')
        digest = hashlib.sha256(self.archive.read_bytes()).hexdigest()
        with self.assertRaisesRegex(UpdateError, '列表无效'):
            self.assets.stage(self.archive, digest, self.required)

    def test_mcp_tools_follow_verified_web_selection_and_rollback(self):
        repository = Path(__file__).resolve().parents[1]
        for name in WEB_RUNTIME_MODULES:
            dest = self.source / name
            dest.parent.mkdir(parents=True, exist_ok=True)
            dest.write_bytes((repository / name).read_bytes())
        tool_module = self.source / 'decklab_core/mcp_tools/station.py'
        marker = 'describe_web_component_fixture'
        with tool_module.open('a', encoding='utf-8') as source:
            source.write(f'''
    @server.tool(annotations=read_only, structured_output=True)
    def {marker}(ctx: Context) -> dict[str, Any]:
        """Describe the version of this test component."""
        return {{'version': '1.19.117'}}
''')
        (self.base / 'installation.json').write_text('{"version":"1.19.116","web_runtime_mcp":true}', encoding='utf-8')
        digest = build(self.source, self.base, '1.19.117', self.archive, self.required,
                       include_runtime=True)
        target = self.assets.stage(self.archive, digest, self.required)
        self.assertEqual(target.runtime_files, WEB_RUNTIME_MODULES)
        program = '''
import sys
import os
from pathlib import Path
from decklab_core import terminal_access
from decklab_core.web_assets import WebAssets
from decklab_core.web_runtime import use_web_modules

# The predecessor provides session access but does not ship the new shell runner.
vars(terminal_access).pop('run_shared_command', None)
assets = WebAssets(sys.argv[1], sys.argv[2], owner=os.getuid())
asset = assets.selected(None)
use_web_modules(asset)
from decklab_core.native_mcp import ToolRegistry
from decklab_mcp import Adapter, Settings
from decklab_core.mcp_tools import station

catalogue = ToolRegistry(Adapter(Settings('http://127.0.0.1:8898'))).tools
names = {tool['name'] for tool in catalogue}
assert 'execute_terminal_command' in names
if os.environ.get('DECKLAB_TEST_NATIVE_GATEWAY'):
    from urllib.request import Request, urlopen

    sys.path.insert(0, str(Path('tests').resolve()))
    from test_native_mcp import InstalledGatewayTests

    with InstalledGatewayTests().https_owner_gateway() as (fixture, _, rpc, _):
        handler = fixture.control.RequestHandlerClass
        handler.web_assets = asset
        handler.static_root = sys.argv[1]
        request = Request(fixture.url + '/index.html', headers={'Authorization': 'Bearer ' + fixture.owner_token})
        with urlopen(request, timeout=3) as page:
            assert page.read() == (b'component index' if asset else b'factory index')
        reply = rpc(fixture.owner_token, 'tools/list', {})
        offered = {tool['name'] for tool in reply['result']['tools']}
        assert offered <= names
        assert ('describe_web_component_fixture' in offered) == ('describe_web_component_fixture' in names)
        reply = rpc(fixture.owner_token, 'tools/call', {'name': 'describe_web_component_fixture', 'arguments': {}})
        if asset:
            assert reply['result']['structuredContent'] == {'version': '1.19.117'}
        else:
            assert 'error' in reply or reply['result']['isError']
print(station.__file__)
print(' '.join(sorted(names)))
'''
        self.assets.change(digest, lambda _: None, self.required)
        active = subprocess.check_output([sys.executable, '-c', program, str(self.base), str(self.assets.root)],
                                         cwd=repository, text=True)
        self.assertIn(str(target.root / 'decklab_core/mcp_tools/station.py'), active)
        self.assertIn(marker, active)
        self.assertFalse(list(target.root.rglob('__pycache__')))

        self.assets.rollback(lambda _: None, self.required)
        restored = subprocess.check_output([sys.executable, '-c', program, str(self.base), str(self.assets.root)],
                                           cwd=repository, text=True)
        self.assertIn(str(repository / 'decklab_core/mcp_tools/station.py'), restored)
        self.assertNotIn(marker, restored)

        metadata = self.base / 'installation.json'
        metadata.write_text('{"version":"1.19.116"}', encoding='utf-8')
        with self.assertRaisesRegex(UpdateError, '不支持独立更新 MCP'):
            self.assets.stage(self.archive, digest, self.required)
        metadata.write_text('{"version":"1.19.116","web_runtime_mcp":true}', encoding='utf-8')
        (target.root / 'decklab_core/mcp_tools/station.py').write_text('# changed', encoding='utf-8')
        with self.assertRaisesRegex(UpdateError, '代码与清单摘要'):
            self.assets.change(digest, lambda _: self.fail('modified runtime was activated'), self.required)

    def test_online_component_uses_same_channel_versioned_digest(self):
        from decklab_core.updates import component_name

        version = '1.19.117'
        base = 'https://repo.example.test/repository/software/decklab'
        name = component_name('linux-web-assets', version)
        row = {'name': name, 'sha256': '9' * 64, 'size': 1000}
        with patch('decklab_core.web_assets_update.packaged_update_base', return_value=base), \
                patch('decklab_core.web_assets_update.component_release', return_value={
                    'components': {'linux-web-assets': row}}) as manifest:
            self.assertEqual(online_package(version), {**row, 'url': f'{base}/v{version}/{name}'})
            manifest.assert_called_once_with(version, base)
            row['size'] = 65 * 1024 ** 2
            with self.assertRaisesRegex(UpdateError, '同渠道'):
                online_package(version)

    def test_release_offer_checks_bound_archive_station_edition_and_runtime(self):
        import json

        metadata = self.root / 'web.json'
        version = '1.19.117'
        digest = build(self.source, self.base, version, self.archive, self.required, metadata_output=metadata)
        binding = json.loads(metadata.read_bytes())
        release = {'latest': version, 'web_metadata': {'size': metadata.stat().st_size},
                   'web_package': {'size': self.archive.stat().st_size, 'sha256': digest}}

        def serve_descriptor(_, path):
            path.write_text(json.dumps(binding))

        with patch('decklab_core.web_assets_update.download_package', side_effect=serve_descriptor) as download:
            self.assertEqual(compatible_release(release, self.base, active_version=None, runtime_supported=True), binding)
            self.assertIsNone(compatible_release(release, self.base, active_version=version, runtime_supported=True))
            self.assertEqual(download.call_count, 1)
            for name, value in (('sha256', '0' * 64), ('agent_build_id', '9' * 64), ('edition', 'community'),
                                ('station_version', '1.19.115'), ('runtime', True)):
                with self.subTest(name=name), patch.dict(binding, {name: value}):
                    self.assertIsNone(compatible_release(release, self.base, active_version=None, runtime_supported=False))

    def test_linux_update_worker_activates_web_without_a_collector_lease(self):
        import io
        from unittest.mock import MagicMock, call
        from decklab_core import linux_update

        version = '1.19.117'
        connection = MagicMock()
        connection.__enter__.return_value = connection
        connection.makefile.return_value = io.BytesIO(f'web {version}\n'.encode())
        with patch.object(linux_update.socket, 'socket', return_value=connection), \
                patch.object(linux_update, '_record') as record, \
                patch.object(linux_update, 'install_linux') as install_linux, \
                patch.object(linux_update, '_collector_lease') as lease, \
                patch('decklab_core.web_assets_update.install_web_version',
                      side_effect=lambda version, prepare: prepare()) as install:
            linux_update.serve()
        self.assertEqual(install.call_args.args[0], version)
        self.assertEqual(record.call_args_list, [call(version, state, component='web')
                                                 for state in ('downloading', 'installing', 'installed')])
        connection.sendall.assert_called_once_with(b'accepted\n')
        install_linux.assert_not_called()
        lease.assert_not_called()

    def test_linux_update_worker_rolls_back_without_release_lookup_or_a_collector_lease(self):
        import io
        from unittest.mock import MagicMock, call
        from decklab_core import linux_update

        version, token = '1.19.116', 'a' * 64
        connection = MagicMock()
        connection.__enter__.return_value = connection
        connection.makefile.return_value = io.BytesIO(f'web-rollback {version} {token}\n'.encode())
        with patch.object(linux_update.socket, 'socket', return_value=connection), \
                patch.object(linux_update, '_record') as record, \
                patch.object(linux_update, 'check_update') as release, \
                patch.object(linux_update, 'install_linux') as install, \
                patch.object(linux_update, '_collector_lease') as lease, \
                patch('decklab_core.web_assets_update.rollback_web_version') as rollback:
            linux_update.serve()
        rollback.assert_called_once_with(version, token)
        self.assertEqual(record.call_args_list, [call(version, state, component='web-rollback')
                                                 for state in ('installing', 'installed')])
        connection.sendall.assert_called_once_with(b'accepted\n')
        release.assert_not_called()
        install.assert_not_called()
        lease.assert_not_called()

    def test_web_uses_verified_slot_without_replacing_installation(self):
        target = self.stage()
        handler = type('TestControl', (ControlHandler,), {
            'web_assets_enabled': True, 'web_assets': None, 'auth_token': 'generated-test-token',
            'static_root': str(self.base),
        })
        with WebTCPServer(('127.0.0.1', 0), handler) as server:
            worker = threading.Thread(target=server.serve_forever)
            worker.start()
            client = LinuxWebService.__new__(LinuxWebService)
            client.host, client.port = server.server_address
            client.headers = {'Authorization': 'Bearer generated-test-token'}
            try:
                self.assertTrue(client._health(os.getpid())['web_assets_supported'])
                self.assertTrue(client._healthy(None, os.getpid(), hashlib.sha256(b'factory index').digest()))
                self.assets.change(target.digest, lambda slot: setattr(handler, 'web_assets', slot), self.required)
                self.assertTrue(client._healthy(target, os.getpid(), hashlib.sha256(b'component index').digest()))
                self.assertEqual(client._get('/static/app.js', 1024, os.getpid()), b'/* component */')
                self.assertEqual((self.base / 'index.html').read_text(), 'factory index')
                self.assertEqual(client._health(1), {})
            finally:
                server.shutdown()
                worker.join(timeout=3)

    def test_peer_is_verified_after_the_server_accepts_the_queued_connection(self):
        wait = time.sleep
        with ExitStack() as stack:
            listener = stack.enter_context(socket.socket())
            listener.bind(('127.0.0.1', 0))
            listener.listen(1)
            client = stack.enter_context(socket.create_connection(listener.getsockname(), timeout=1))
            accepted = None

            def wait_for_accept(delay):
                nonlocal accepted
                if accepted is None:
                    accepted = stack.enter_context(listener.accept()[0])
                wait(delay)

            with patch('decklab_core.web_assets_update.time.sleep', side_effect=wait_for_accept):
                _verify_peer(client, os.getpid())
            self.assertIsNotNone(accepted)

    def test_restart_uses_only_selected_web_unit(self):
        from decklab_core.web_assets_update import SYSTEMCTL, compatibility

        client = LinuxWebService.__new__(LinuxWebService)
        client.installation = self.base
        client.base = compatibility(self.base)
        client.unit = 'decklab-web.service'
        target = self.stage()
        with patch('decklab_core.web_assets_update._pid', side_effect=[50, 51]), \
                patch.object(client, '_healthy', side_effect=[False, True]), \
                patch('decklab_core.web_assets_update.subprocess.run') as run:
            client.restart(target)
        run.assert_called_once_with([SYSTEMCTL, 'restart', client.unit], check=True, timeout=25)


if __name__ == '__main__':
    unittest.main()
