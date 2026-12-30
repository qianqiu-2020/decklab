"""Extract the deb and run it against an empty fake serial directory, never install it."""
from contextlib import closing
import hashlib
import json
import os
from pathlib import Path
import shutil
import sqlite3
import struct
import subprocess
import sys
import tempfile
import unittest
from unittest import mock

from station_ca_fixture import station_root
from tools.release_inputs import __version__
from tools.build_deb import ROOT, agent_build_id, build, collector_build_id, flash_executor_metadata, flash_notice_files
from tools import build_deb, build_desktop_worker as worker, build_terminal_worker as terminal
from tools import package_desktop_runtime as desktop_sdk
from tools.check_native_install import inventory
from tools.contract_snapshot import tool_catalog
from tools.build_deb import TITANX_UNITS, stage_desktop_runtime, stage_launchers
from tools.build_native_gateway import build as build_native_gateway
from tools.build_native_gateway import verify_gateway
from tools.native_station_assets import copy_assets
from tools.verify_release import verify_frontend_components, verify_linux_browser_access
from test_native_desktop_worker import prepare_native_worker_fixture
from test_native_gateway import package_gateway_fixture


def gateway_inventory(extracted):
    return json.loads((extracted / 'usr/share/doc/decklab/mcp-gateway/inventory.json').read_text())


class ProfileBuildTests(unittest.TestCase):
    def test_both_profiles_share_only_fresh_build_inputs(self):
        with (tempfile.TemporaryDirectory() as directory,
              mock.patch.object(build_deb, 'prepare_frontend') as frontend,
              mock.patch.object(build_deb, 'build_gateway') as compile_gateway,
              mock.patch.object(build_deb.build_visual_runner, 'build') as visual,
              mock.patch.object(build_deb, 'build') as package):
            root = Path(directory)
            (root / 'runtime-manifest.json').write_text('{"architecture":"amd64"}')

            def compile_once(target, binary, notices, **flags):
                self.assertEqual(target, 'linux-amd64')
                self.assertTrue(flags['ubuntu'])
                self.assertEqual(flags['station_registry'], build_deb.PACKAGE_STATION_REGISTRY)
                binary.write_bytes(b'compiled')

            def stage(output, version, *, _shared, separate_desktop, **flags):
                self.assertEqual((_shared / 'decklab-mcp-gateway').read_bytes(), b'compiled')
                self.assertEqual(flags['visual_runner'], _shared / 'visual')
                return separate_desktop

            compile_gateway.side_effect = compile_once
            package.side_effect = stage
            options = dict(runtime=root, complete=True, separate_desktop=False, compile_visual_runner=True)
            self.assertEqual(build_deb.build_both(root, '1.2.3', **options), (False, True))
            self.assertEqual(package.call_count, 2)
            frontend.assert_called_once_with(ROOT)
            compile_gateway.assert_called_once()
            visual.assert_called_once()
            self.assertFalse(compile_gateway.call_args.args[1].parent.exists())
            package.reset_mock()
            compile_gateway.side_effect = ValueError('compiler error')
            with self.assertRaisesRegex(ValueError, 'compiler error'):
                build_deb.build_both(root, '1.2.3', **options, visual_runner=root)
            visual.assert_called_once()
            package.assert_not_called()
            self.assertFalse(compile_gateway.call_args.args[1].parent.exists())

    def test_reject_conflicting_profiles_before_build(self):
        for options in (dict(complete=False), dict(complete=True, separate_desktop=True)):
            with self.assertRaisesRegex(ValueError, 'Both profiles'):
                build_deb.build_both(Path('dist'), '1.2.3', **options)


@unittest.skipUnless(Path('/bin/sh').is_file(), 'requires a POSIX shell')
class LauncherTests(unittest.TestCase):
    def test_first_desktop_install(self):
        script = (ROOT / 'packaging/postinst').read_text()
        setup = script[script.index('    setup_user='):script.index('    DECKLAB_SETUP_DESKTOP_USER=')]
        # Test only desktop selection. Never call an installer, systemd or a browser.
        setup = setup.replace('[ -d /run/systemd/system ]', '[ "$manager" = yes ]')
        setup = setup.replace('[ -t 0 ]', '[ "$interactive" = yes ]')
        setup = setup.replace('[ -t 1 ]', '[ "$console" = yes ]')
        setup += '\nprintf %s "$setup_user"'
        for expected, previous, options in [
            ('operator', '', {}), ('operator', '', {'DISPLAY': '', 'WAYLAND_DISPLAY': 'wayland-0'}),
            ('', '1.2.3', {}), ('', '', {'manager': 'no'}), ('', '', {'console': 'no'}), ('', '', {'interactive': 'no'}),
            ('', '', {'SUDO_USER': ''}), ('', '', {'DISPLAY': ''}), ('', '', {'SSH_CLIENT': 'fixture'}),
            ('', '', {'SSH_TTY': '/dev/pts/1'}), ('', '', {'SSH_CONNECTION': 'fixture'}),
            ('', '', {'DEBIAN_FRONTEND': 'noninteractive'}), ('', '', {'SUDO_COMMAND': 'apt -y install test.deb'}),
            ('', '', {'SUDO_COMMAND': 'apt --assume-yes install test.deb'}), ('', '', {'SUDO_COMMAND': 'apt-get -qqy install test.deb'}),
        ]:
            with self.subTest(previous=previous, options=options):
                env = dict(SUDO_USER='operator', DISPLAY=':0', manager='yes', console='yes', interactive='yes')
                result = subprocess.check_output(['/bin/sh', '-ec', setup, 'postinst', 'configure', previous],
                                                 env={**env, **options}, text=True)
                self.assertEqual(result, expected)

    def test_titanx_retire_only_old_helpers(self):
        old_path = 'decklab-titanx.path'
        old_enroll = 'decklab-titanx-enroll.service'
        self.assertEqual(set(TITANX_UNITS), {'decklab-titanx.service', 'decklab-titanx-prepare.service',
                                            'decklab-titanx-boards.service', 'decklab-titanx-boards.path'})
        profile = '/var/lib/decklab-workbench/titanx-personal.json'
        for name in TITANX_UNITS:
            unit = (ROOT / 'packaging' / name).read_text()
            self.assertNotIn(old_enroll, unit)
            self.assertNotIn('titanx.json', unit)
            self.assertNotIn('titanx-boards.json', unit)
            if name.endswith('.path'):
                self.assertEqual([line for line in unit.splitlines() if line.startswith('Path')], ['PathChanged=' + profile])
                # The watcher is ordered before paths.target and basic.target.
                # Waiting for a regular service here drops jobs during cold boot.
                self.assertNotRegex(unit, r'(?m)^After=.*\bdecklab\.service\b')
                self.assertIn('WantedBy=decklab.service', unit)
            elif name == 'decklab-titanx-boards.service':
                self.assertIn('After=decklab.service', unit)
            elif name == 'decklab-titanx.service':
                self.assertIn('ConditionPathExists=' + profile, unit)
                self.assertIn('Requires=decklab-titanx-prepare.service', unit)
                self.assertIn('After=decklab-titanx-prepare.service', unit)
                self.assertIn('ConditionFileNotEmpty=/run/decklab-titanx-config/edge.yaml', unit)
            elif name == 'decklab-titanx-prepare.service':
                self.assertNotIn('ConditionPathExists=', unit)
                self.assertNotIn('ExecCondition=', unit)
                self.assertIn('station-titanx prepare', unit)
        with tempfile.TemporaryDirectory() as folder:
            root = Path(folder)
            script = (ROOT / 'packaging/retire-titanx.sh').read_text().replace('/run/systemd/system', './manager')
            mocks = {'systemctl': 'case "$4" in *.path) echo "$path_state" ;; *) echo "$enroll_state" ;; esac',
                     'deb-systemd-invoke': 'echo "invoke $*" >> calls',
                     'deb-systemd-helper': 'echo "helper $*" >> calls'}
            for name, command in mocks.items():
                (root / name).write_text('#!/bin/sh\n' + command + '\n')
                (root / name).chmod(0o755)

            def run(path_state, enroll_state):
                (root / 'calls').unlink(missing_ok=True)
                subprocess.run(['/bin/sh', '-ec', script], cwd=root, check=True, timeout=5,
                               env={'PATH': folder, 'path_state': path_state, 'enroll_state': enroll_state})
                return (root / 'calls').read_text().splitlines()

            purge = 'helper purge ' + old_path
            self.assertEqual(run('active', 'activating'), [purge])
            (root / 'manager').mkdir()
            self.assertEqual(run('inactive', 'failed'), [purge])
            self.assertEqual(run('active', 'activating'), ['invoke stop ' + old_path, 'invoke stop ' + old_enroll, purge])

    def test_running_titanx_update_waits_outside_dpkg(self):
        worker = 'decklab-titanx.service'
        apply = 'decklab-titanx-boards.service'
        queue = f'--no-block --job-mode=fail start {apply}'
        with tempfile.TemporaryDirectory() as folder:
            root = Path(folder)
            live = root / 'proc/42/exe'
            live.parent.mkdir(parents=True)
            edge = root / 'edge'
            edge.write_text('new')
            profile = root / 'titanx-personal.json'
            profile.write_text('{}')
            config = root / 'proc/42/root/run/credentials' / worker / 'edge.yaml'
            config.parent.mkdir(parents=True)
            config.write_text('backend: decklab-personal\n')
            script = (ROOT / 'packaging/refresh-titanx.sh').read_text()
            script = (script.replace('/usr/libexec/decklab/titanx/edge', '$PWD/edge')
                      .replace('/var/lib/decklab-titanx-runtime/edge', '$PWD/retained')
                      .replace('/var/lib/decklab-workbench/titanx-personal.json', '$PWD/titanx-personal.json')
                      .replace('/usr/sbin/policy-rc.d', './policy')
                      .replace('/proc/', './proc/'))
            policy = root / 'policy'
            policy.write_text('#!/bin/sh\necho "$*" >> policy.log\n'
                              'if [ "$1" = "$deny" ]; then exit 101; fi\nexit "$allowed"\n')
            policy.chmod(0o755)
            # Never invoke a real service manager, even for the read-only checks.
            systemctl = """
systemctl() {
  echo "$*" >> calls
  case "$*" in
    "is-active --quiet decklab-titanx.service") return "$inactive" ;;
    "show --property=MainPID --value decklab-titanx.service")
      if [ -e inspected ]; then echo "$next_pid"; else touch inspected; echo "$pid_value"; fi ;;
    "--no-block --job-mode=fail start decklab-titanx-boards.service") return "$queue_error" ;;
    *) echo unexpected >&2; return 97 ;;
  esac
}
"""

            def run(*, target='edge (deleted)', content='old', queued=False, **overrides):
                for name in ['calls', 'inspected', 'policy.log', 'proc/42/exe']:
                    (root / name).unlink(missing_ok=True)
                image = root / target
                if content is not None:
                    image.write_text(content)
                else:
                    image.unlink(missing_ok=True)
                live.symlink_to(image)
                env = dict(os.environ, inactive='0', pid_value='42', next_pid='42', queue_error='0',
                           allowed='0', deny='')
                env.update(overrides)
                result = subprocess.run(['sh', '-ec', systemctl + script], cwd=root, env=env,
                                        capture_output=True, text=True, timeout=5)
                self.assertEqual(result.returncode, int(env['queue_error'] != '0'), result.stderr)
                self.assertNotIn('unexpected', result.stderr)
                actions = [line for line in (root / 'calls').read_text().splitlines()
                           if not line.startswith(('show ', 'is-active '))]
                self.assertEqual(actions, [queue] if queued else [])
                self.assertEqual('queued ' in result.stdout, queued and not result.returncode)
                return result.stdout + result.stderr

            self.assertIn('unchanged', run(content='new'))
            self.assertIn('when idle', run(queued=True))
            self.assertEqual((root / 'policy.log').read_text().splitlines(), [f'{apply} start', f'{worker} restart'])
            run(target='retained', allowed='104', queued=True)
            run(inactive='3')
            for pid in ['', '0', '1', 'invalid']:
                self.assertIn('cannot identify', run(pid_value=pid))
            self.assertIn('unrecognized', run(target='unrelated'))
            self.assertIn('cannot compare', run(content=None))
            self.assertIn('changed during upgrade', run(next_pid='43'))
            for unit in [worker, apply]:
                self.assertIn('deferred', run(deny=unit))
            self.assertIn('deferred', run(allowed='102'))
            self.assertIn('could not queue', run(queued=True, queue_error='1'))
            # A retained personal worker stays up. An obsolete worker, even
            # running the very same binary, must go through the idle check.
            edge.rename(root / 'retained')
            self.assertIn('unchanged', run(content='new'))
            config.write_text('backend: decklab\n')
            self.assertIn('when idle', run(content='new', queued=True))
            self.assertIn('deferred', run(content='new', deny=worker))
            config.write_text('backend: decklab-personal\n')
            profile.unlink()
            self.assertIn('when idle', run(content='new', queued=True))
            self.assertIn('changed during upgrade', run(content='new', next_pid='43'))

        unit = (ROOT / 'packaging' / apply).read_text()
        self.assertLess(unit.index('station-titanx wait-idle'), unit.index('systemctl restart ' + worker))
        self.assertIn('TimeoutStartSec=infinity', unit)

    def test_flash_executor_arguments(self):
        default = '/usr/libexec/decklab/decklab-flash'
        legacy = '/opt/old executor'
        current = '/opt/new executor'
        cases = [
            ({}, default),
            ({'SERIALD_FLASH_EXECUTOR': ''}, default),
            ({'DECKLAB_FLASH_EXECUTOR': ''}, default),
            ({'DECKLAB_FLASH_EXECUTOR': '', 'SERIALD_FLASH_EXECUTOR': legacy}, default),
            ({'SERIALD_FLASH_EXECUTOR': legacy}, legacy),
            ({'DECKLAB_FLASH_EXECUTOR': current, 'SERIALD_FLASH_EXECUTOR': legacy}, current),
            ({'DECKLAB_FLASH_EXECUTOR': 'invalid *', 'SERIALD_FLASH_EXECUTOR': legacy}, 'invalid *'),
            ({'SERIALD_FLASH_EXECUTOR': 'invalid *'}, 'invalid *'),
        ]
        for complete, flash in ((False, False), (True, True), (False, True)):
            scripts = {}
            stage_launchers(lambda path, body, mode: scripts.update({path: body}), __version__, complete, flash)
            self.assertIn('exec /usr/lib/decklab/decklab-mcp-gateway station-open "$@"', scripts['usr/bin/decklab-open'])
            self.assertNotIn('usr/bin/decklab-backend', scripts)
            self.assertNotIn('usr/bin/decklab-web-update', scripts)
            command = 'decklab-collector'
            script = scripts['usr/bin/' + command]
            # Capture the shell-expanded argv without starting a collector or executing the supplied path.
            gateway = 'exec /usr/lib/decklab/decklab-mcp-gateway '
            self.assertEqual(script.count(gateway), 1)
            probe = script.replace(gateway, r"""printf '%s\000' "$DECKLAB_FLASH_EXECUTOR" """)
            for env, executor in cases:
                with self.subTest(command=command, complete=complete, flash=flash, env=env):
                    result = subprocess.check_output(['/bin/sh', '-c', probe, command, 'extra argument'], env=env)
                    override = env.get('DECKLAB_FLASH_EXECUTOR', '')
                    if flash:
                        override = '' if executor == default else executor
                    expected = [override, 'station-collector', '--terminal-worker',
                                '/usr/lib/decklab/terminal-worker/decklab-terminal-worker',
                                '--version', __version__]
                    if complete:
                        expected.append('--per-board-audit')
                    if flash:
                        expected.extend(['--bundled-flash-executor', default])
                    self.assertEqual(result.decode().split('\0'), expected + ['extra argument', ''])


@unittest.skipUnless(shutil.which('dpkg-deb'), 'requires dpkg-deb')
class PackageTests(unittest.TestCase):
    def setUp(self):
        builder = mock.patch('tools.build_deb.build_gateway', side_effect=package_gateway_fixture)
        builder.start()
        self.addCleanup(builder.stop)

    def assert_member_modes(self, root, members):
        # Extraction runs as the owner, unlike the installed Web and collector.
        for relative, mode in members.items():
            with self.subTest(member=relative):
                self.assertEqual((root / relative).lstat().st_mode & 0o777, mode, relative)
                for parent in Path(relative).parents:
                    if parent.parts:
                        self.assertEqual((root / parent).lstat().st_mode & 0o777, 0o755, parent)

    def test_legacy_preinstall_uses_dpkg_inventory_even_when_channel_file_was_lost(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            db = root / 'var/lib/dpkg'
            (db / 'info').mkdir(parents=True)
            (db / 'status').write_text('Package: decklab\nStatus: install ok installed\nArchitecture: all\n'
                                       'Version: 1.0.0\nMaintainer: Test <test@example.test>\nDescription: fixture\n')
            env = dict(os.environ, DPKG_ADMINDIR=str(db), DPKG_ROOT=str(root),
                       DECKLAB_RESTART_MARKER=str(root / 'restart'), DECKLAB_AGENT_RESTART_MARKER=str(root / 'agent'))
            previous_files = db / 'info/decklab.list'
            for previous in ('community', 'internal'):
                paths = ['/usr/lib/decklab/decklabctl.py']
                if previous == 'internal':
                    paths.append('/usr/lib/decklab/update-channel.json')
                previous_files.write_text('\n'.join(paths) + '\n')
                for incoming in ('community', 'internal'):
                    script = root / 'preinst'
                    script.write_text((ROOT / 'packaging/preinst').read_text().replace('@RELEASE_EDITION@', incoming))
                    result = subprocess.run(['sh', script, 'upgrade', '1.0.0'], env=env, capture_output=True)
                    with self.subTest(previous=previous, incoming=incoming):
                        self.assertEqual(result.returncode == 0, previous == incoming, result.stderr)

    def prepare_runtime_fixture(self, root, desktop=True):
        runtime = root / 'runtime'
        info, descriptor = prepare_native_worker_fixture(self, runtime)
        if not desktop:
            shutil.rmtree(runtime / desktop_sdk.RESOURCE_PATH)
        descriptor['files'] = worker.tree_inventory(runtime)
        (runtime / worker.MANIFEST).write_text(json.dumps(descriptor))
        patcher = mock.patch.object(worker, 'go', return_value=json.dumps(info))
        patcher.start()
        self.addCleanup(patcher.stop)

        self.terminal = root / 'terminal-worker'
        self.terminal.mkdir()
        name = terminal.worker_name('linux-amd64')
        shutil.copy2(runtime / worker.EXECUTABLE, self.terminal / name)
        for notice in terminal.NOTICES:
            (self.terminal / notice).write_text(notice)
        manifest = {'worker': name, 'platform': 'linux-amd64', 'go_version': info['GoVersion'],
                    'xterm_go_revision': terminal.XTERM_GO_REVISION,
                    'sha256': {p.name: hashlib.sha256(p.read_bytes()).hexdigest() for p in self.terminal.iterdir()},
                    'source': terminal.terminal_source_digests()}
        (self.terminal / 'source.json').write_text(json.dumps(manifest))
        return runtime

    def test_internal_station_separates_titanx_payload_and_preserves_an_existing_install(self):
        from test_flash_loaders import FlashLoaderTests
        from tools.verify_release import inspect_linux_titanx

        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary)
            runtime = self.prepare_runtime_fixture(root)
            elf = b'\x7fELF\x02\x01' + bytes(12) + struct.pack('<H', 62)
            executor = root / 'decklab-flash'
            executor.write_bytes(elf)
            notices = root / 'notices'
            notices.mkdir()
            (notices / 'LICENSE').write_text('flash component fixture')
            loaders = FlashLoaderTests().bundle(root / 'loaders').parent
            workers = root / 'workers'
            workers.mkdir()
            (workers / 'edge').write_bytes(elf + b'decklab-bundled-case-cli '
                                        b'developer-edge/internal/decklab.(*Binder).startDiscoveryScan')
            (workers / 'case-cli').write_bytes(elf + b'CASE_CLI_BOARD_ENDPOINT')
            manifest = {name: hashlib.sha256((workers / name).read_bytes()).hexdigest()
                        for name in ('edge', 'case-cli')}
            (workers / 'manifest.json').write_text(json.dumps(manifest))
            version = '1.90.1'
            options = {'complete': True, 'runtime': runtime, 'terminal_worker': self.terminal, 'flash_executor': executor,
                       'flash_notices': notices, 'flash_loaders': loaders, 'titanx_tools': workers,
                       'station_root_ca': station_root(root),
                       'nexus_update_base': 'https://updates.example.test/repository/software/decklab'}
            # These fixtures exercise the installed files and upgrade paths.
            # test_deb_archive covers both compression modes.
            complete = build(root / 'dist', version, local_fast=True, **options)
            station = build(root / 'dist', version, local_fast=True, separate_desktop=True, **options)
            retention = build(root / 'upgrade', version, local_fast=True, **{**options, 'titanx_tools': None})

            addon = station.with_name(f'decklab-titanx_{version}_amd64.deb')
            for package, manages_edge in [(complete, True), (addon, True), (station, False), (retention, True)]:
                with self.subTest(package=package):
                    postinst = subprocess.check_output(['dpkg-deb', '-I', package, 'postinst'], text=True)
                    subprocess.run(['sh', '-n'], input=postinst, text=True, check=True)
                    self.assertNotIn('@STATION_ROOT_CA@', postinst)
                    self.assertEqual('install_station_ca()' in postinst, package != addon)
                    if package != addon:
                        self.assertIn('ca-certificates', subprocess.check_output(
                            ['dpkg-deb', '-f', package, 'Depends'], text=True))
                    self.assertNotIn('@TITANX_REFRESH@', postinst)
                    self.assertNotIn('@TITANX_RETIRE@', postinst)
                    self.assertEqual('cmp -s "$edge" "$running"' in postinst, manages_edge)
                    self.assertEqual('purge decklab-titanx.path' in postinst, manages_edge)
                    self.assertNotIn('restart decklab-titanx.service', postinst)
                    if manages_edge:
                        self.assertLess(postinst.index('purge decklab-titanx.path'), postinst.index('systemctl daemon-reload'))
                        files = subprocess.check_output(['dpkg-deb', '-c', package], text=True)
                        self.assertNotIn('decklab-titanx.path', files)
                        self.assertNotIn('decklab-titanx-enroll.service', files)
                        # Boot must start an already configured worker even
                        # without a fresh change to the personal profile.
                        self.assertIn('lib/systemd/system/decklab.service.wants/decklab-titanx.service '
                                      '-> ../decklab-titanx.service', files)
                        for unit in TITANX_UNITS:
                            self.assertIn('lib/systemd/system/' + unit, files)
                        self.assertLess(postinst.index('decklab-titanx-boards.path'), postinst.index('cmp -s "$edge" "$running"'))
                        if package == complete:
                            self.assertLess(postinst.index('if $deferred; then exit 0; fi'), postinst.index('cmp -s "$edge" "$running"'))
                        prerm = subprocess.check_output(['dpkg-deb', '-I', package, 'prerm'], text=True)
                        self.assertIn('decklab-titanx-boards.service decklab-titanx.service', prerm)
            for package, mode, embedded in ((complete, 'embedded', True), (station, 'separate', False)):
                extracted = root / mode
                subprocess.run(['dpkg-deb', '-x', package, extracted], check=True)
                self.assert_member_modes(extracted, {'usr/lib/decklab/update-channel.json': 0o644,
                                                     'usr/lib/decklab/flash-loaders/manifest.json': 0o644})
                code = extracted / 'usr/lib/decklab'
                digest = hashlib.sha256((code / 'station-root-ca.cer').read_bytes()).hexdigest()
                self.assertIn(f"pin='{digest}'", subprocess.check_output(['dpkg-deb', '-I', package, 'postinst'], text=True))
                info = json.loads((code / 'installation.json').read_text())
                self.assertEqual((info['titanx_delivery'], info['titanx_worker']), (mode, embedded))
                self.assertEqual(info['terminal_audit_default'], 'per-board-fresh')
                self.assertEqual(info['registry_owner_default'], 'go')
                self.assertEqual((code / '.collector-build-id').read_text().strip(),
                                 collector_build_id(fresh_board_audit=True, gateway_inventory=gateway_inventory(extracted),
                                                    terminal_worker_manifest=code / 'terminal-worker/source.json'))
                self.assertEqual((extracted / 'usr/libexec/decklab/titanx/edge').is_file(), embedded)
                self.assertEqual((extracted / 'lib/systemd/system/decklab-titanx.service').is_file(), embedded)
                dependencies = subprocess.check_output(['dpkg-deb', '-f', package, 'Depends'], text=True)
                self.assertEqual('adb' in {item.strip() for item in dependencies.split(',')}, embedded)
            inspect_linux_titanx(addon, version, 'internal')
            subprocess.run(['dpkg-deb', '-x', addon, root / 'titanx-only'], check=True)
            self.assert_member_modes(root / 'titanx-only', {'usr/libexec/decklab/titanx/edge': 0o755,
                                                           'lib/systemd/system/decklab-titanx.service': 0o644})
            with self.assertRaisesRegex(ValueError, 'requires an internal station'):
                inspect_linux_titanx(addon, version, 'community')
            dependencies = subprocess.check_output(['dpkg-deb', '-f', addon, 'Depends'], text=True)
            self.assertIn(f'decklab-station-internal (= {version})', dependencies)
            self.assertIn('adb', {item.strip() for item in dependencies.split(',')})

            installed = root / 'embedded'
            config = installed / 'var/lib/decklab-workbench/fixture.json'
            config.parent.mkdir(parents=True)
            config.write_bytes(b'{"test": "retained"}\n')
            admin = root / 'dpkg-admin'
            admin.mkdir()
            status = admin / 'status'
            current = ('Package: decklab-station\nStatus: install ok installed\nArchitecture: amd64\n'
                       'Version: 1.90.0\nDeckLab-Edition: internal\nDescription: fixture\n\n')
            status.write_text(current)
            control = root / 'station-control'
            subprocess.run(['dpkg-deb', '-e', station, control], check=True)
            env = dict(os.environ, DPKG_ADMINDIR=str(admin), DPKG_ROOT=str(installed),
                       DPKG_MAINTSCRIPT_PACKAGE='decklab-station',
                       DECKLAB_RESTART_MARKER=str(root / 'restart'), DECKLAB_AGENT_RESTART_MARKER=str(root / 'agent'))
            command = ['sh', control / 'preinst', 'upgrade', '1.90.0']
            blocked = subprocess.run(command, env=env, capture_output=True, text=True)
            self.assertEqual(blocked.returncode, 1)
            self.assertIn('matching decklab-titanx component', blocked.stderr)
            status.write_text(current + 'Package: decklab-titanx\nStatus: install ok unpacked\nArchitecture: amd64\n'
                              f'Version: {version}\nDeckLab-Edition: internal\nDescription: fixture\n')
            subprocess.run(command, env=env, check=True)
            self.assertEqual(config.read_bytes(), b'{"test": "retained"}\n')

            # The previous main package owned both executables. Preinst must
            # verify them before dpkg drops its old file list.
            info_dir = admin / 'info'
            info_dir.mkdir()
            (info_dir / 'decklab.list').write_text('/usr/libexec/decklab/titanx/edge\n'
                                                  '/usr/libexec/decklab/titanx/case-cli\n')
            status.write_text(current.replace('decklab-station', 'decklab'))
            retained_control = root / 'retained-control'
            subprocess.run(['dpkg-deb', '-e', retention, retained_control], check=True)
            command[1] = retained_control / 'preinst'
            env['DPKG_MAINTSCRIPT_PACKAGE'] = 'decklab'
            retained = installed / 'var/lib/decklab-titanx-runtime'
            packaged = installed / 'usr/libexec/decklab/titanx'
            original = (packaged / 'edge').read_bytes()
            (packaged / 'edge').write_bytes(b'tampered')
            result = subprocess.run(command, env=env, capture_output=True, text=True)
            self.assertNotEqual(result.returncode, 0, result.stderr)
            self.assertIn('differs from its package manifest', result.stderr)
            self.assertFalse(retained.exists())
            (packaged / 'edge').write_bytes(original)
            subprocess.run(command, env=env, check=True)
            subprocess.run(command, env=env, check=True)
            for name in manifest:
                self.assertEqual(hashlib.sha256((retained / name).read_bytes()).hexdigest(), manifest[name])
            self.assertEqual(config.read_bytes(), b'{"test": "retained"}\n')

    def test_desktop_package_hardlinks_only_matching_library_bytes_and_modes(self):
        with tempfile.TemporaryDirectory() as temporary:
            source = Path(temporary) / 'source'
            destination = Path(temporary) / 'stage'
            for folder, content, mode in [('a', b'same', 0o755), ('b', b'same', 0o755),
                                          ('c', b'other', 0o755), ('d', b'same', 0o644)]:
                directory = source / '_internal' / folder
                directory.mkdir(parents=True)
                library = directory / 'example.so.1'
                library.write_bytes(content)
                library.chmod(mode)
                (directory / 'config.json').write_text('{}')
            inventory = worker.tree_inventory(source)
            stage_desktop_runtime(source, destination, inventory)
            self.assertEqual(worker.tree_inventory(destination), inventory)
            installed = destination / '_internal'
            lib = installed / 'a/example.so.1'
            self.assertTrue(lib.samefile(installed / 'b/example.so.1'))
            self.assertFalse(lib.samefile(installed / 'c/example.so.1'))
            self.assertFalse(lib.samefile(installed / 'd/example.so.1'))
            self.assertFalse((installed / 'a/config.json').samefile(installed / 'b/config.json'))

    def test_complete_x64_package_rejects_missing_desktop_sdk(self):
        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary)
            runtime = self.prepare_runtime_fixture(root, desktop=False)
            with self.assertRaisesRegex(ValueError, 'desktop runtime must be a regular directory'):
                build(root / 'dist', __version__, runtime=runtime, terminal_worker=self.terminal, complete=True)

    def test_complete_package_preserves_the_validated_desktop_sdk(self):
        from test_flash_loaders import FlashLoaderTests
        from tools.package_desktop_runtime import validate
        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary)
            runtime = self.prepare_runtime_fixture(root)
            executor = root / 'decklab-flash'
            executor.write_bytes(b'\x7fELF\x02\x01' + bytes(12) + struct.pack('<H', 62))
            notices = root / 'notices'
            notices.mkdir()
            (notices / 'LICENSE').write_text('private flash component fixture')
            loaders = FlashLoaderTests().bundle(root / 'loaders').parent
            # Both compression paths are covered by test_deb_archive. These
            # checks compare the extracted payloads and dependency metadata.
            package = build(root / 'dist', __version__, runtime=runtime, terminal_worker=self.terminal, complete=True,
                local_fast=True,
                flash_executor=executor, flash_notices=notices, flash_loaders=loaders)
            self.assertIn('pigz', subprocess.check_output(
                ['dpkg-deb', '-f', package, 'Recommends'], text=True).strip().split(', '))
            self.assertNotIn('pigz', subprocess.check_output(['dpkg-deb', '-f', package, 'Depends'], text=True))
            extracted = root / 'extracted'
            subprocess.run(['dpkg-deb', '--extract', str(package), str(extracted)], check=True,
                           stdout=subprocess.DEVNULL)
            installed = extracted / 'usr/lib/decklab'
            self.assertEqual(json.loads((installed / 'installation.json').read_text())['profile'], 'complete')
            self.assertIs(gateway_inventory(extracted)['station_registry'], True)
            self.assertEqual(validate(installed / 'desktop-worker' / desktop_sdk.RESOURCE_PATH, 'linux-amd64'),
                validate(runtime / desktop_sdk.RESOURCE_PATH, 'linux-amd64'))
            self.assertEqual(worker.verify(installed / 'desktop-worker', 'linux-amd64'),
                             worker.verify(runtime, 'linux-amd64'))

            station = build(root / 'dist', __version__, runtime=runtime, terminal_worker=self.terminal, complete=True,
                flash_executor=executor, flash_notices=notices, flash_loaders=loaders,
                local_fast=True, separate_desktop=True)
            base = root / 'station-root'
            subprocess.run(['dpkg-deb', '-x', station, base], check=True)
            code = base / 'usr/lib/decklab'
            self.assertFalse((code / 'desktop-worker').exists())
            self.assertTrue((code / 'decklab-mcp-gateway').is_file())
            self.assertIs(gateway_inventory(base)['station_registry'], True)
            self.assertTrue((base / 'usr/libexec/decklab/decklab-flash').is_file())
            self.assertTrue((code / 'flash-loaders/manifest.json').is_file())
            self.assertEqual(subprocess.check_output(['dpkg-deb', '-f', station, 'Package'], text=True).strip(),
                             'decklab-station')
            addon = station.with_name(f'decklab-desktop_{__version__}_amd64.deb')
            dependencies = subprocess.check_output(['dpkg-deb', '-f', addon, 'Depends'], text=True)
            self.assertIn(f'decklab-station-community (= {__version__})', dependencies)
            subprocess.run(['dpkg-deb', '-x', addon, base], check=True)
            self.assert_member_modes(base, {'usr/lib/decklab/desktop-worker/' + worker.EXECUTABLE: 0o755,
                                            'usr/lib/decklab/desktop-worker/' + desktop_sdk.RESOURCE_PATH +
                                            '/runtime-manifest.json': 0o644})
            self.assertEqual(worker.verify(code / 'desktop-worker', 'linux-amd64'),
                             worker.verify(runtime, 'linux-amd64'))

    def test_packaging_requires_prepared_runtime(self):
        with tempfile.TemporaryDirectory() as temporary:
            with self.assertRaisesRegex(ValueError, 'prepared Go desktop worker is required'):
                build(Path(temporary) / 'dist', __version__, runtime=Path(temporary) / 'missing')

            runtime = self.prepare_runtime_fixture(Path(temporary))
            with self.assertRaisesRegex(ValueError, 'native terminal worker is required'):
                build(Path(temporary) / 'dist', __version__, runtime=runtime)

    def test_web_assets_are_readable_by_the_service_after_a_private_build(self):
        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary)
            runtime = self.prepare_runtime_fixture(root)
            self.terminal.chmod(0o700)
            (self.terminal / 'source.json').chmod(0o600)

            def private_assets(source, target):
                copy_assets(source, target)
                stage = target.parents[2]
                for name in ('usr/bin', 'usr/share/applications', 'usr/share/icons/hicolor/scalable/apps',
                             'lib/systemd/system', 'etc/decklab'):
                    (stage / name).mkdir(parents=True, exist_ok=True)
                    (stage / name).chmod(0o700)
                (target / 'private').mkdir(mode=0o700)
                (target / 'private/fixture').touch(mode=0o600)
                for name in ('index.html', 'static/app.css', 'static/app.js', 'static/board-tests.js', 'vendor/xterm.js'):
                    (target / name).chmod(0o600)
                for directory in (target, target / 'static', target / 'vendor/ace'):
                    directory.chmod(0o700)

            with mock.patch('tools.build_deb.copy_assets', side_effect=private_assets):
                package = build(root / 'dist', __version__, runtime=runtime,
                                terminal_worker=self.terminal, local_fast=True)
            extracted = root / 'extract'
            subprocess.run(['dpkg-deb', '--extract', package, extracted], check=True)
            code = extracted / 'usr/lib/decklab'
            verify_linux_browser_access(extracted)
            self.assert_member_modes(extracted, {
                'usr/bin/decklab-open': 0o755, 'usr/bin/decklab-web': 0o755, 'usr/bin/decklab-collector': 0o755,
                'usr/bin/decklab-tray': 0o755, 'etc/xdg/autostart/decklab-tray.desktop': 0o644,
                'usr/share/applications/decklab.desktop': 0o644, 'usr/share/icons/hicolor/scalable/apps/decklab.svg': 0o644,
                'lib/systemd/system/decklab.service': 0o644, 'usr/lib/decklab/decklab-mcp-gateway': 0o755,
                'usr/lib/decklab/mcp-catalog.json': 0o644, 'usr/lib/decklab/release-edition.txt': 0o644,
                'usr/lib/decklab/ramboot/ramboot-root.sh': 0o644, 'usr/lib/decklab/terminal-worker/source.json': 0o644,
                'usr/lib/decklab/terminal-worker/decklab-terminal-worker': 0o755,
                'usr/share/doc/decklab/operations/install-linux.md': 0o644,
                'etc/decklab/decklab.env': 0o640, 'etc/sudoers.d/decklab-rescue': 0o440,
            })
            self.assertEqual((code / 'private').stat().st_mode & 0o777, 0o700)
            self.assertEqual((code / 'private/fixture').stat().st_mode & 0o777, 0o600)
            self.assertEqual((self.terminal / 'source.json').stat().st_mode & 0o777, 0o600)
            for name, mode in (('static/app.css', 0o644), ('static/app.js', 0o644), ('static/board-tests.js', 0o644),
                               ('static', 0o755), ('vendor/ace', 0o755)):
                with self.subTest(name=name):
                    path = code / name
                    self.assertEqual(path.stat().st_mode & 0o777, mode)
                    path.chmod(mode & 0o700)
                    with self.assertRaisesRegex(ValueError, 'Web service cannot read .*' + name):
                        verify_linux_browser_access(extracted)
                    path.chmod(mode)
            self.assertEqual((extracted / 'etc/decklab/decklab.env').stat().st_mode & 0o007, 0)

    def test_desktop_vendor_tree_is_packaged_unchanged_without_python(self):
        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary)
            runtime = self.prepare_runtime_fixture(root)
            package = build(root / 'dist', __version__, runtime=runtime, terminal_worker=self.terminal, local_fast=True)
            extracted = root / 'extract'
            subprocess.run(['dpkg-deb', '--extract', str(package), str(extracted)], check=True,
                           stdout=subprocess.DEVNULL)
            code = extracted / 'usr/lib/decklab'
            verify_frontend_components(code)
            self.assertNotIn('pigz', subprocess.check_output(['dpkg-deb', '-f', package, 'Recommends'], text=True))
            for tree in ('novnc', 'preact', 'markdown-it', 'ace', 'terminal'):
                original = ROOT / 'vendor' / tree
                installed = code / 'vendor' / tree
                expected = {path.relative_to(original) for path in original.rglob('*') if path.is_file()}
                self.assertEqual(expected, {path.relative_to(installed) for path in installed.rglob('*') if path.is_file()})
                for name in expected:
                    self.assertEqual((installed / name).read_bytes(), (original / name).read_bytes(), str(name))
            self.assertFalse((code / 'vendor/python').exists())
            for name in ('decklabctl.py', 'serialctl.py', 'client-downloads.json'):
                self.assertFalse(os.path.lexists(code / name), name)
            self.assertEqual(inventory(extracted)['findings'], {})

    def test_optional_flash_executor_is_packaged_with_dependency_digest_and_inert_example(self):
        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary)
            runtime = self.prepare_runtime_fixture(root)
            executor = root / 'decklab-flash'
            executor.write_bytes(b'\x7fELF\x02\x01' + bytes(12) + struct.pack('<H', 62) + b'not-executed-fixture')
            notices = root / 'notices'
            notices.mkdir()
            (notices / 'LICENSE').write_text('fixture upstream notice')
            package = build(root / 'dist', '1.7.5~local1', runtime=runtime, terminal_worker=self.terminal,
                            flash_executor=executor, flash_notices=notices, local_fast=True)
            extracted, control = root / 'extract', root / 'control'
            subprocess.run(['dpkg-deb', '--extract', str(package), str(extracted)], check=True)
            subprocess.run(['dpkg-deb', '--control', str(package), str(control)], check=True)
            binary = extracted / 'usr/libexec/decklab/decklab-flash'
            self.assertEqual(binary.read_bytes(), executor.read_bytes())
            self.assertEqual(binary.stat().st_mode & 0o777, 0o755)
            dependencies = (control / 'control').read_text()
            for name in ('libusb-1.0-0', 'udev', 'libstdc++6', 'libgcc-s1', 'e2fsprogs',
                         'device-tree-compiler', 'initramfs-tools-core', 'lz4', 'zstd'):
                self.assertIn(', ' + name, dependencies)
            rule = (extracted / 'lib/udev/rules.d/70-decklab-fastboot.rules').read_text()
            self.assertIn('ATTR{idVendor}=="361c"', rule)
            self.assertIn('ENV{ID_USB_INTERFACES}=="*:ff4203:*"', rule)
            self.assertIn('GROUP="dialout", MODE="0660"', rule)
            self.assertNotIn('0666', rule)
            metadata = json.loads((extracted / 'usr/share/doc/decklab/flash-executor.json').read_text())
            self.assertEqual(metadata['sha256'], hashlib.sha256(executor.read_bytes()).hexdigest())
            self.assertEqual(metadata['size'], executor.stat().st_size)
            self.assertEqual(metadata['architecture'], 'amd64')
            self.assertNotIn(str(root), json.dumps(metadata))
            self.assertEqual((extracted / 'usr/share/doc/decklab/flash-third-party/LICENSE').read_text(),
                             'fixture upstream notice')
            self.assertEqual(metadata['notices'], flash_notice_files(notices))
            example = json.loads((extracted / 'usr/share/doc/decklab/examples/flash.json').read_text())
            self.assertEqual(list(example['boards']), ['YOUR-REGISTERED-BOARD-SERIAL'])
            self.assertEqual(example['boards']['YOUR-REGISTERED-BOARD-SERIAL']['flash']['argv'],
                             ['/usr/libexec/decklab/decklab-flash'])
            environment = (extracted / 'etc/decklab/decklab.env').read_text()
            self.assertFalse(any(line.startswith('DECKLAB_FLASH=') for line in environment.splitlines()))

    def test_optional_flash_executor_rejects_wrong_architecture_links_and_non_elf(self):
        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary)
            executor = root / 'wrong-machine'
            executor.write_bytes(b'\x7fELF\x02\x01' + bytes(12) + struct.pack('<H', 183))
            with self.assertRaisesRegex(ValueError, 'architecture differs'):
                flash_executor_metadata(executor, 'amd64')
            alias = root / 'alias'
            alias.symlink_to(executor)
            with self.assertRaisesRegex(ValueError, 'non-symlink'):
                flash_executor_metadata(alias, 'arm64')
            executor.write_bytes(b'#!/bin/sh\necho unsafe\n')
            with self.assertRaisesRegex(ValueError, 'architecture differs'):
                flash_executor_metadata(executor, 'amd64')

    def test_flash_notices_reject_links(self):
        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary)
            (root / 'LICENSE').write_text('notice')
            (root / 'alias').symlink_to(root / 'LICENSE')
            with self.assertRaisesRegex(ValueError, 'links or special'):
                flash_notice_files(root)

    def test_package_upgrade_repairs_only_legacy_helper_directory(self):
        script = (ROOT / 'packaging/postinst').read_text()
        repair = script[script.index('    repair_helper_directory()'):script.index('    # Retire bytecode')]
        # Exercise the configure fragment without touching the host package
        # database or needing root. All paths are relative to this fixture.
        repair = (repair.replace('in / /usr /usr/libexec;', 'in . ./usr ./usr/libexec;')
                  .replace('helpers=/usr/', 'helpers=./usr/')
                  .replace('-uid 0', f'-uid {os.getuid()}').replace('-gid 0', f'-gid {os.getgid()}'))
        self.assertIn('helpers=./usr/libexec/decklab', repair)
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            helpers = root / 'usr/libexec/decklab'
            helpers.mkdir(parents=True)
            for parent in (root / 'usr', helpers.parent):
                parent.chmod(0o755)
            override = root / 'dpkg-statoverride'
            override.write_text('#!/bin/sh\n[ "$*" = "--list ./usr/libexec/decklab" ] || exit 2\nexit "$REPLY"\n')
            override.chmod(0o755)

            def configure(reply=1):
                env = dict(os.environ, PATH=str(root) + os.pathsep + os.environ['PATH'], REPLY=str(reply))
                return subprocess.run(['sh', '-ec', repair], cwd=root, env=env, capture_output=True).returncode

            sentinel = helpers / 'other'
            sentinel.touch()
            sentinel.chmod(0o660)
            for before, reply, after in [(0o775, 0, 0o775), (0o775, 2, 0o775), (0o775, 1, 0o755),
                                         (0o755, 1, 0o755), (0o750, 1, 0o750), (0o777, 1, 0o777)]:
                with self.subTest(before=before, reply=reply):
                    helpers.chmod(before)
                    self.assertEqual(configure(reply), 1 if reply == 2 else 0)
                    self.assertEqual(helpers.stat().st_mode & 0o777, after)
                    self.assertEqual(sentinel.stat().st_mode & 0o777, 0o660)
            helpers.chmod(0o775)
            helpers.parent.chmod(0o775)
            self.assertEqual(configure(), 0)
            self.assertEqual(helpers.stat().st_mode & 0o777, 0o775)
            self.assertEqual(helpers.parent.stat().st_mode & 0o777, 0o775)
            helpers.parent.chmod(0o755)
            helpers.rename(root / 'elsewhere')
            helpers.symlink_to(root / 'elsewhere')
            self.assertEqual(configure(), 0)
            self.assertEqual(helpers.stat().st_mode & 0o777, 0o775)

    def test_package_preserves_private_terminal_audits_and_repairs_reinstall(self):
        script = (ROOT / 'packaging/postinst').read_text()
        start = script.index('    install -d -o decklab -g decklab -m 2770')
        end = script.index('    # Tighten old registries', start)
        # Run the real data migration on an unprivileged scratch tree.
        uid, gid = os.getuid(), os.getgid()
        setup = (script[start:end].replace('/data/decklab-data', './data')
                 .replace('-o decklab -g decklab', f'-o {uid} -g {gid}')
                 .replace('decklab:decklab', f'{uid}:{gid}')
                 .replace('-user decklab -group decklab', f'-uid {uid} -gid {gid}')
                 .replace('/usr/sbin/runuser -u decklab -- ', ''))
        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary)

            def configure(*previous):
                subprocess.run(['sh', '-ec', setup, 'postinst', 'configure', *previous], cwd=root, check=True)

            audits = root / 'data/terminal-input-audits'
            configure()
            self.assertFalse(audits.exists())
            audits.mkdir(mode=0o700)
            shard = audits / ('a' * 32 + '.sqlite3')
            shard.write_bytes(b'retained')
            shard.chmod(0o600)
            retained = audits / 'retained'
            retained.write_bytes(b'unchanged')
            retained.chmod(0o640)
            sibling = root / 'data/logs'
            sibling.mkdir(mode=0o700)
            for previous in [(), ('1.2.0',), ('1.19.225',)]:
                with self.subTest(previous=previous):
                    # A new install after purge retains the private audit folder.
                    audits.chmod(0o700)
                    configure(*previous)
                    self.assertEqual(audits.stat().st_mode & 0o7777, 0o700)
                    self.assertEqual(sibling.stat().st_mode & 0o7777, 0o2770)
                    # An earlier postinst may already have widened this directory.
                    audits.chmod(0o2770)
                    configure(*previous)
                    self.assertEqual(audits.stat().st_mode & 0o7777, 0o2700)
                    self.assertEqual(shard.stat().st_mode & 0o777, 0o600)
                    self.assertEqual(shard.read_bytes(), b'retained')
                    self.assertEqual(retained.stat().st_mode & 0o777, 0o640)
            for custom in (0o750, 0o770):
                audits.chmod(custom)
                configure()
                self.assertEqual(audits.stat().st_mode & 0o7777, custom)
            target = root / 'outside'
            audits.rename(target)
            target.chmod(0o2770)
            audits.symlink_to(target)
            configure()
            self.assertEqual(target.stat().st_mode & 0o7777, 0o2770)

    def test_package_upgrade_removes_only_legacy_bytecode(self):
        script = (ROOT / 'packaging/postinst').read_text()
        start = script.index('    retire_bytecode()')
        end = script.index('    /usr/lib/decklab/decklab-mcp-gateway station-migrate', start)
        cleanup = script[start:end]
        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary) / 'station'
            outsider = Path(temporary) / 'other'
            paths = [root, root / 'tools', root / 'decklab_core', root / 'decklab_core/mcp_tools']
            for path in [*paths, outsider]:
                (path / '__pycache__').mkdir(parents=True)
                (path / '__pycache__/code.pyc').write_bytes(b'bytecode')
            note = root / 'tools/__pycache__/keep.txt'
            note.write_text('keep')
            for _ in range(2):
                subprocess.run(['sh', '-ec', cleanup.replace('/usr/lib/decklab', '"$1"'), 'test', str(root)], check=True)
                self.assertTrue(note.is_file())
                self.assertFalse(any(root.rglob('*.pyc')))
                self.assertFalse(paths[-1].exists() and not paths[-1].is_symlink())
                if not paths[-1].exists():
                    paths[-1].symlink_to(outsider, target_is_directory=True)
            self.assertTrue((outsider / '__pycache__/code.pyc').is_file())

    def test_native_terminal_package_omits_node_scripts_and_dependency(self):
        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary)
            runtime = self.prepare_runtime_fixture(root)
            (self.terminal / terminal.worker_name('linux-amd64')).chmod(0o775)
            package = build(root / 'dist', '1.7.5~local1', runtime=runtime, terminal_worker=self.terminal, local_fast=True)
            extracted = root / 'extract'
            subprocess.run(['dpkg-deb', '--extract', str(package), str(extracted)], check=True)
            dependencies = subprocess.check_output(['dpkg-deb', '--field', str(package), 'Depends'], text=True)
            code = extracted / 'usr/lib/decklab'
            self.assertNotIn('nodejs', dependencies)
            metadata = json.loads((code / 'installation.json').read_text())
            self.assertNotIn('terminal_audit_default', metadata)
            self.assertNotIn('registry_owner_default', metadata)
            self.assertFalse((code / 'decklab_core/terminal_worker.js').exists())
            self.assertFalse((code / 'decklab_core/terminal_snapshot.js').exists())
            self.assertTrue((code / 'terminal-worker/source.json').is_file())
            self.assertEqual((code / 'terminal-worker/decklab-terminal-worker').stat().st_mode & 0o777, 0o755)
            self.assertEqual((self.terminal / terminal.worker_name('linux-amd64')).stat().st_mode & 0o777, 0o775)
            self.assertTrue((code / 'vendor/xterm.js').is_file())
            self.assertNotIn('python', dependencies)
            self.assertEqual(metadata['terminal_engine'], 'go')
            self.assertEqual(terminal.verify_worker(code / 'terminal-worker', 'linux-amd64'),
                             terminal.verify_worker(self.terminal, 'linux-amd64'))
            (self.terminal / terminal.worker_name('linux-amd64')).write_bytes(b'changed')
            with self.assertRaisesRegex(ValueError, 'files differ from their inventory'):
                build(root / 'changed', __version__, runtime=runtime, terminal_worker=self.terminal)

    def test_native_service_fingerprints_track_only_relevant_changes(self):
        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary)
            gateway = root / 'native/mcp-gateway'
            collector = [root / 'packaging/decklab-collector.service', root / 'static/root-ssh-policy.sh',
                         root / 'ramboot/ramboot-root.sh', gateway / 'collector_station_linux.go',
                         gateway / 'collector_station_unix.go', gateway / 'collector_config.go', gateway / 'go.sum',
                         gateway / 'internal/stationcore/ssh_key_edit.sh', gateway / 'internal/stationflash/import.sha256']
            for package in ('stationentry', 'stationowner', 'stationdriver', 'stationflash', 'stationadb',
                            'stationcore', 'stationpath', 'stationtask', 'stationterm', 'redfish', 'spacemitbmc',
                            'modbusrtu', 'stationexec'):
                collector.append(gateway / 'internal' / package / 'worker.go')
            agent = [root / 'packaging/decklab-agent-runner.service', gateway / 'agent_station.go',
                     gateway / 'internal/stationagent/worker.go', gateway / 'internal/stationweb/router.go']
            shared = [gateway / 'main.go', gateway / 'registry-slice.mod', gateway / 'registry-slice.sum',
                      gateway / 'internal/strictjson/parser.go', gateway / 'internal/stationcases/mcp.go',
                      gateway / 'internal/teamrounds/rounds.go', gateway / 'internal/serialdriver/profile.go']
            ignored = [root / 'decklab_core/terminal_worker.js', root / 'decklab_core/collector_server.py',
                       root / 'vendor/python/protocol.whl', root / 'static/app.js', gateway / 'web_station.go',
                       gateway / 'internal/stationcore/worker_test.go']
            for path in collector + agent + shared + ignored:
                path.parent.mkdir(parents=True, exist_ok=True)
                path.write_text('original')
            baseline = collector_build_id(root), agent_build_id(root)
            for path in collector + agent + shared + ignored:
                with self.subTest(source=path.relative_to(root)):
                    path.write_text('revised')
                    self.assertEqual(collector_build_id(root) != baseline[0], path in collector + shared)
                    self.assertEqual(agent_build_id(root) != baseline[1], path in agent + shared)
                    path.write_text('original')
            manifest = root / 'terminal-worker.json'
            manifest.write_text('first worker')
            first = collector_build_id(root, terminal_worker_manifest=manifest)
            self.assertNotEqual(first, baseline[0])
            self.assertNotEqual(first, collector_build_id(root, terminal_worker_manifest=manifest,
                                                          fresh_board_audit=True))
            manifest.write_text('second worker')
            self.assertNotEqual(first, collector_build_id(root, terminal_worker_manifest=manifest))
            self.assertNotEqual(agent_build_id(root, visual_runner={'sha256': 'ab' * 32}), baseline[1])

    def test_packaged_collector_build_id_tracks_only_its_compiled_gateway_inputs(self):
        inventory = {'sha256': 'whole Web and station gateway', 'modules': {'example.test/web': 'v1.0.0'},
                     'collector': {'environment': {'GOVERSION': 'go1.26.0', 'GOARCH': 'amd64'},
                                   'arguments': ['-mod=readonly'], 'modules': {}, 'checksums': {}}}
        original = collector_build_id(gateway_inventory=inventory)
        inventory.update(sha256='changed Web gateway', modules={'example.test/web': 'v2.0.0'})
        self.assertEqual(collector_build_id(gateway_inventory=inventory), original)
        collector = inventory['collector']
        collector['arguments'] += ['-tags', 'decklab_registry_slice', '-modfile=registry-slice.mod']
        tagged = collector_build_id(gateway_inventory=inventory)
        self.assertNotEqual(tagged, original)
        collector['modules']['modernc.org/sqlite'] = 'v1.40.1'
        collector['checksums']['modernc.org/sqlite v1.40.1'] = 'h1:fixture-checksum'
        self.assertNotEqual(collector_build_id(gateway_inventory=inventory), tagged)
        with self.assertRaisesRegex(ValueError, 'missing collector build inputs'):
            collector_build_id(gateway_inventory={'sha256': 'no collector provenance'})

    def test_agent_upgrade_checks_idle_again_after_stopping_web(self):
        postinst = (ROOT / 'packaging/postinst').read_text()
        refresh = postinst[postinst.index('      refresh_agent() {'):postinst.index('      # Start local services')]
        script = '''
set -e
agent_marker=$1
web_stopped=$2
before=$3
after=$4
deferred=false
run_agent() {
    [ "$*" = "station-agent idle /run/decklab-agent-runner/control.sock 123" ] || exit 2
    if [ -e "$web_stopped" ]; then [ "$after" = 1 ]; else [ "$before" = 1 ]; fi
}
systemctl() {
    if [ "$1" = show ]; then
        if [ "$2" = --property=MainPID ]; then echo 123; else echo inactive; fi
    fi
}
service_action() {
    echo "$*"
    if [ "$1" = stop ]; then : > "$web_stopped"; fi
}
''' + refresh.replace('/usr/lib/decklab/decklab-mcp-gateway', 'run_agent') + '\nrefresh_agent decklab.service\n'
        for before, after in [(1, 1), (1, 2), (2, 2)]:
            with self.subTest(before=before, after=after), tempfile.TemporaryDirectory() as temporary:
                marker = Path(temporary) / 'agent-restart-required'
                marker.touch()
                output = subprocess.check_output(['sh', '-c', script, 'test', str(marker),
                    str(marker.with_name('web-stopped')), str(before), str(after)], text=True)
                self.assertEqual('stop decklab.service' in output, before == 1)
                self.assertEqual('restart decklab-agent-runner.service' in output, after == 1)
                self.assertEqual(marker.exists(), after != 1)

    @unittest.skipUnless(shutil.which('dpkg'), 'requires Debian version comparisons')
    def test_installer_checks_native_runner_pid_and_background_work(self):
        postinst = (ROOT / 'packaging/postinst').read_text()
        refresh = postinst[postinst.index('      refresh_agent() {'):postinst.index('      # Start local services')]
        prerm = ((ROOT / 'packaging/prerm').read_text().replace('[ -d /run/systemd/system ]', 'true')
                 .replace('/run/decklab-downgrade-', './downgrade-'))
        gateway = '/usr/lib/decklab/decklab-mcp-gateway'
        # Simulate a multi-threaded runner and an activity change while Web
        # stops. No service or active socket on this host may be contacted.
        helpers = r"""
set -e
agent_marker=marker
deferred=false
DPKG_MAINTSCRIPT_PACKAGE=decklab
systemctl() {
    case "$1" in
      show)
        if [ "$2" = --property=ActiveState ]; then
            if [ -e "$4" ]; then echo inactive; else echo active; fi
        elif [ -e decklab.service ] && [ "$AFTER" = replaced ]; then echo 844; else echo 843; fi;;
      is-active) [ ! -e "$3" ];;
      *) exit 2;;
    esac
}
run_agent() {
    [ "$*" = "station-agent idle /run/decklab-agent-runner/control.sock 843" ] || exit 2
    if [ -e decklab.service ]; then [ "$AFTER" = idle ]; else [ "$BEFORE" = idle ]; fi
}
service_action() {
    echo "$*"
    case "$1" in
      stop) : > "$2";;
      start|restart) rm -f "$2";;
      *) exit 2;;
    esac
}
test_deb_systemd_invoke() { service_action "$@"; }
"""
        for before, after in [('idle', 'idle'), ('busy', 'busy'), ('idle', 'busy'), ('idle', 'replaced')]:
            for downgrade in (False, True):
                with self.subTest(before=before, after=after, downgrade=downgrade), tempfile.TemporaryDirectory() as tmp:
                    marker = Path(tmp) / 'marker'
                    marker.touch()
                    body = prerm if downgrade else refresh + '\nrefresh_agent decklab.service\n'
                    proc = subprocess.run(['sh', '-c', helpers + body.replace(gateway, 'run_agent').replace('deb-systemd-invoke', 'test_deb_systemd_invoke'),
                                           'fixture', 'upgrade', '1.19.185'],
                                          cwd=tmp, env=dict(os.environ, BEFORE=before, AFTER=after),
                                          text=True, capture_output=True)
                    self.assertEqual(proc.returncode, 1 if downgrade and after != 'idle' else 0, proc.stderr)
                    self.assertEqual('stop decklab.service' in proc.stdout, before == 'idle')
                    action = 'stop' if downgrade else 'restart'
                    self.assertEqual(f'{action} decklab-agent-runner.service' in proc.stdout, after == 'idle')
                    if downgrade and after != 'idle':
                        self.assertFalse((Path(tmp) / 'decklab.service').exists())
                    if not downgrade:
                        self.assertEqual(marker.exists(), after != 'idle')

    @unittest.skipUnless(sys.platform.startswith('linux') and shutil.which('dpkg'), 'requires a Debian host')
    def test_rejected_downgrade_restores_only_services_stopped_by_this_transaction(self):
        helpers = r"""
systemctl() {
    case "$1" in
      show)
        if [ "$2" = --property=MainPID ]; then echo 843
        elif [ -e "$4" ]; then echo active; else echo inactive; fi;;
      start) echo "$*"; : > "$2";;
      is-active) [ -e "$3" ];;
      *) exit 2;;
    esac
}
run_agent() { [ "$*" = "station-agent idle /run/decklab-agent-runner/control.sock 843" ]; }
invoke() {
    echo "$*"
    case "$1" in
      stop) rm -f "$2";;
      # A static or disabled unit is skipped without reporting an error.
      start) :;;
      *) exit 2;;
    esac
}
"""
        def script(name):
            return helpers + ((ROOT / 'packaging' / name).read_text()
                              .replace('[ -d /run/systemd/system ]', 'true')
                              .replace('/run/decklab-downgrade-', './downgrade-')
                              .replace('/usr/lib/decklab/decklab-mcp-gateway', 'run_agent')
                              .replace('deb-systemd-invoke', 'invoke')
                              .replace('/usr/sbin/policy-rc.d', './policy-rc.d')
                              .replace('0:600:1', f'{os.getuid()}:600:1'))

        for web, code in (('decklab.service', 104), ('decklab.service', 0), (None, 0)):
            with self.subTest(web=web, code=code), tempfile.TemporaryDirectory() as tmp:
                started = ['decklab-agent-runner.service'] + ([web] if web else [])
                for unit in started:
                    (Path(tmp) / unit).touch()

                def run(name, action, version='1.19.185'):
                    return subprocess.check_output(
                        ['sh', '-c', script(name), name, action, version], text=True, cwd=tmp,
                        env=dict(os.environ, DPKG_MAINTSCRIPT_PACKAGE='decklab-station')).splitlines()

                self.assertEqual(run('prerm', 'upgrade'), ['stop ' + u for u in reversed(started)])
                receipt = Path(tmp) / 'downgrade-decklab-station'
                self.assertEqual(receipt.stat().st_mode & 0o777, 0o600)
                original = receipt.read_text()
                self.assertEqual(run('postinst', 'abort-upgrade', '1.19.184'), [])
                receipt.chmod(0o644)
                self.assertEqual(run('postinst', 'abort-upgrade'), [])
                receipt.chmod(0o600)
                for index, value in [(0, '0'), (1, '0'), (3, 'decklab-collector.service')]:
                    fields = original.split()
                    fields[index] = value
                    receipt.write_text(' '.join(fields) + '\n')
                    self.assertEqual(run('postinst', 'abort-upgrade'), [])
                receipt.write_text(original)
                if web is not None:
                    policy = Path(tmp) / 'policy-rc.d'
                    policy.write_text('#!/bin/sh\nexit 101\n')
                    policy.chmod(0o755)
                    with self.assertRaises(subprocess.CalledProcessError):
                        run('postinst', 'abort-upgrade')
                    self.assertEqual(receipt.read_text(), original)
                    self.assertTrue(all(not (Path(tmp) / unit).exists() for unit in started))
                    policy.write_text('#!/bin/sh\n[ "$2" = start ] || exit 101\nexit %d\n' % code)
                self.assertEqual(run('postinst', 'abort-upgrade'), ['start ' + u for u in started])
                self.assertTrue(all((Path(tmp) / unit).exists() for unit in started))
                self.assertFalse(receipt.exists())
                self.assertEqual(run('postinst', 'abort-upgrade'), [])

    @unittest.skipUnless(shutil.which('go'), 'requires Go to read the station dependency graph')
    def test_collector_modules_do_not_depend_on_web_agent_modules(self):
        from tools.build_deb import NATIVE_COLLECTOR_PACKAGES
        modules = subprocess.check_output(
            ['go', 'list', '-deps', '-p=1', '-mod=readonly', '-tags=decklab_registry_slice',
             '-modfile=registry-slice.mod', './internal/stationentry', './internal/stationcore'], cwd=ROOT / 'native/mcp-gateway',
            env=dict(os.environ, GOPROXY='off'), text=True)
        prefix = 'decklab/mcp-gateway/internal/'
        packages = {name.removeprefix(prefix).split('/')[0] for name in modules.splitlines() if name.startswith(prefix)}
        self.assertIn('stationcore', packages)
        self.assertFalse(packages & {'stationagent', 'stationweb'})
        self.assertEqual(packages - set(NATIVE_COLLECTOR_PACKAGES), set(),
                         'A collector dependency changed without updating the service restart fingerprint')

    def test_installed_layout_and_restart_markers(self):
        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary)
            package_version = '1.90.1'
            runtime = self.prepare_runtime_fixture(root)
            catalogue = root / 'visual-cases.json'
            catalogue.write_text(json.dumps({'gui_checks': [dict(id='SCREEN', title='Read the screen',
                session='desktop', desktop='observe', steps='Capture', assertion='The screen is visible')]}))
            for option in ('visual_cases', 'visual_fixtures'):
                with self.subTest(option=option), self.assertRaisesRegex(ValueError, 'internal release channel'):
                    build(root / 'dist', __version__, runtime=runtime, terminal_worker=self.terminal, **{option: catalogue})
            package = build(root / 'dist', package_version, runtime=runtime, terminal_worker=self.terminal,
                            visual_cases=catalogue, local_fast=True,
                            station_root_ca=station_root(root),
                            nexus_update_base='https://packages.example.test/repository/example/releases')
            self.assertEqual(package.name, 'decklab_%s_amd64.deb' % package_version)
            extracted = root / 'extract'
            subprocess.run(['dpkg-deb', '--extract', str(package), str(extracted)], check=True,
                           stdout=subprocess.DEVNULL)
            installed = extracted / 'usr/lib/decklab'
            self.assertEqual(json.loads((installed / 'installation.json').read_text())['web_runtime'], 'go-v1')
            subprocess.run(['dpkg-deb', '--control', str(package), str(root / 'control')], check=True)
            catalogue_path = 'etc/decklab/visual-cases.json'
            self.assertIn('/' + catalogue_path, (root / 'control/conffiles').read_text().splitlines())
            self.assertEqual((extracted / catalogue_path).read_bytes(), catalogue.read_bytes())
            self.assertIn('Architecture: amd64\n', (root / 'control/control').read_text())
            self.assertIn('DeckLab-Edition: internal\n', (root / 'control/control').read_text())
            self.assertEqual((extracted / 'usr/lib/decklab/release-edition.txt').read_text(), 'internal\n')
            self.assertIn('libstdc++6, libgcc-s1', (root / 'control/control').read_text())
            packaged_runtime = installed / 'desktop-worker'
            self.assertFalse((installed / 'mcp-runtime').exists())
            self.assertEqual((packaged_runtime / 'runtime-manifest.json').read_bytes(),
                             (runtime / 'runtime-manifest.json').read_bytes())
            binary = packaged_runtime / worker.EXECUTABLE
            self.assertEqual(binary.read_bytes(), (runtime / worker.EXECUTABLE).read_bytes())
            self.assertEqual(binary.stat().st_mode & 0o777, 0o755)
            self.assertFalse((extracted / 'usr/libexec/decklab/decklab-flash').exists())
            self.assertFalse((extracted / 'lib/udev/rules.d/70-decklab-fastboot.rules').exists())
            self.assertNotIn('libusb-1.0-0', (root / 'control/control').read_text())
            for script in ('preinst', 'postinst', 'prerm', 'postrm'):
                subprocess.run(['sh', '-n', str(root / 'control' / script)], check=True)
            preinst = (root / 'control/preinst').read_text()
            postinst = (root / 'control/postinst').read_text()
            self.assertIn('dpkg --compare-versions "$2" lt 1.3.2', postinst)
            self.assertIn('chmod 0660', postinst)
            self.assertIn('[ -e "$restart_marker" ]', postinst)
            self.assertIn('restart decklab-collector.service', postinst)
            self.assertIn('collector restarted (collector code changed)', postinst)
            self.assertIn('collector kept running (collector code unchanged)', postinst)
            self.assertIn('collector started (was not running)', postinst)
            self.assertNotIn('service_action restart decklab-titanx.service', postinst)
            self.assertIn('/usr/lib/decklab/decklab-mcp-gateway station-welcome', postinst)
            self.assertEqual(inventory(extracted, control=root / 'control')['findings'], {})
            installed_build_id = (extracted / 'usr/lib/decklab/.collector-build-id').read_text().strip()
            installed_agent_id = (extracted / 'usr/lib/decklab/.agent-build-id').read_text().strip()
            self.assertEqual(installed_build_id, collector_build_id(
                gateway_inventory=gateway_inventory(extracted), terminal_worker_manifest=installed / 'terminal-worker/source.json'))
            self.assertEqual(installed_agent_id, agent_build_id())
            self.assertIn(installed_build_id, preinst)
            self.assertIn(installed_agent_id, preinst)
            old_id, marker = root / 'old-build-id', root / 'restart-required'
            old_agent_id, agent_marker = root / 'old-agent-id', root / 'agent-restart-required'
            old_id.write_text(installed_build_id + '\n')
            old_agent_id.write_text(installed_agent_id + '\n')
            admindir = root / 'dpkg'
            admindir.mkdir()
            (admindir / 'status').write_text('Status: install ok installed\n' + (root / 'control/control').read_text())
            preinst_env = dict(os.environ, DPKG_ROOT=str(extracted), DPKG_ADMINDIR=str(admindir),
                               DECKLAB_INSTALLED_BUILD_ID_FILE=str(old_id),
                               DECKLAB_RESTART_MARKER=str(marker),
                               DECKLAB_INSTALLED_AGENT_BUILD_ID_FILE=str(old_agent_id),
                               DECKLAB_AGENT_RESTART_MARKER=str(agent_marker))
            subprocess.run(['sh', str(root / 'control/preinst'), 'upgrade', '1.3.6'],
                           check=True, env=preinst_env)
            self.assertFalse(marker.exists(), 'unchanged collector must keep running')
            self.assertFalse(agent_marker.exists(), 'unchanged Agent must keep running')
            old_id.write_text('different-build\n')
            old_agent_id.unlink()
            subprocess.run(['sh', str(root / 'control/preinst'), 'upgrade', '1.3.6'],
                           check=True, env=preinst_env)
            self.assertTrue(marker.exists(), 'changed collector must restart')
            self.assertTrue(agent_marker.exists(), 'a legacy Agent without a fingerprint must reload')
            code = extracted / 'usr/lib/decklab'
            from tools.package_docs import LINK
            from urllib.parse import urlsplit, unquote
            doc_root = extracted / 'usr/share/doc/decklab'
            for guide in ('index.md', 'modules/device-identity.md', 'modules/file-transfer.md',
                          'modules/hardware-control.md', 'operations/demo.md',
                          'reference/environment.md', 'reference/http-api.md'):
                self.assertTrue((doc_root / guide).is_file(), guide)
            links_checked = 0
            for guide in doc_root.rglob('*.md'):
                for match in LINK.finditer(guide.read_text(encoding='utf-8')):
                    link = urlsplit(match[2])
                    if link.scheme or link.netloc or not link.path or link.path.startswith('/'):
                        continue
                    self.assertTrue((guide.parent / unquote(link.path)).is_file(), (guide, link.path))
                    links_checked += 1
            self.assertGreater(links_checked, 25)
            self.assertTrue((extracted / 'usr/share/doc/decklab/examples/hardware.json').is_file())
            self.assertEqual(json.loads((code / 'mcp-catalog.json').read_text()), tool_catalog())
            for script in ('check_station_https', 'render_station_ingress', 'ingress_controller_probe'):
                example = doc_root / 'examples' / (script + '.py.md')
                self.assertIn((ROOT / 'tools' / (script + '.py')).read_text().rstrip(), example.read_text())
            self.assertTrue((code / 'vendor/terminal/headless-LICENSE').is_file())
            self.assertTrue((extracted / 'usr/share/doc/decklab/examples/profiles.json').is_file())
            desktop = extracted / 'usr/share/applications/decklab.desktop'
            self.assertIn('Exec=/usr/bin/decklab-open', desktop.read_text().splitlines())
            self.assertIn('Icon=decklab', desktop.read_text().splitlines())
            autostart = extracted / 'etc/xdg/autostart/decklab-tray.desktop'
            self.assertIn('TryExec=/usr/bin/decklab-tray', autostart.read_text().splitlines())
            self.assertIn('/etc/xdg/autostart/decklab-tray.desktop', (root / 'control/conffiles').read_text().splitlines())
            for entry in (desktop, autostart):
                self.assertIn('Exec=/usr/bin/decklab-tray', entry.read_text().splitlines())
                if shutil.which('desktop-file-validate'):
                    subprocess.run(['desktop-file-validate', entry], check=True)
            tray = extracted / 'usr/bin/decklab-tray'
            self.assertTrue(os.access(tray, os.X_OK))
            self.assertEqual(tray.read_bytes(), (ROOT / 'packaging/decklab-tray').read_bytes())
            for line in (root / 'control/control').read_text().splitlines():
                if line.startswith(('Depends:', 'Recommends:')):
                    self.assertNotRegex(line, r'gjs|gir1.2-|gnome-shell')
            self.assertEqual((extracted / 'usr/share/icons/hicolor/scalable/apps/decklab.svg').read_bytes(),
                             (ROOT / 'static/decklab.svg').read_bytes())
            for command, subcommand in {'decklab-demo': 'demo', 'decklabctl': 'station-cli',
                                        'decklab-admin': 'station-admin', 'decklab-collector': 'station-collector',
                                        'decklab-web': 'station-web', 'decklab-open': 'station-open',
                                        'decklab-control': 'station-agent', 'decklab-access': 'station-access',
                                        'decklab-update': 'update'}.items():
                launcher = extracted / 'usr/bin' / command
                self.assertTrue(os.access(launcher, os.X_OK), command)
                self.assertIn('exec /usr/lib/decklab/decklab-mcp-gateway ' + subcommand + ' ', launcher.read_text())
            self.assertFalse(any(extracted.rglob('SKILL*.md')))
            package_env = (extracted / 'etc/decklab/decklab.env').read_text()
            self.assertIn('DECKLAB_BASE=/data/decklab-data', package_env)
            self.assertIn('DECKLAB_BIND=0.0.0.0', package_env)
            collector_unit = (extracted / 'lib/systemd/system/decklab-collector.service').read_text()
            for name in ('decklab-web.service', 'decklab-backend.service'):
                self.assertFalse((extracted / 'lib/systemd/system' / name).exists())
            self.assertNotIn('DECKLAB_BACKEND_', package_env)
            control_unit = (extracted / 'lib/systemd/system/decklab.service').read_text()
            agent_unit = (extracted / 'lib/systemd/system/decklab-agent-runner.service').read_text()
            self.assertIn('RuntimeDirectory=decklab', collector_unit)
            self.assertIn('RuntimeDirectoryPreserve=restart', collector_unit.splitlines())
            self.assertIn('KillMode=mixed', collector_unit)
            self.assertIn('TimeoutStopSec=20', collector_unit)
            self.assertNotIn('RuntimeDirectory=decklab', control_unit.splitlines())
            self.assertIn('RuntimeDirectory=decklab-web', control_unit.splitlines())
            self.assertIn('RuntimeDirectoryMode=0755', control_unit.splitlines())
            self.assertIn('UMask=0007', collector_unit)
            self.assertIn('UMask=0007', control_unit)
            self.assertIn('Wants=decklab-agent-runner.service', control_unit)
            self.assertIn('ExecStart=/usr/bin/decklab-web ', control_unit)
            self.assertIn('Requires=decklab-collector.service', control_unit)
            self.assertIn('ExecStart=/usr/bin/decklab-control ', agent_unit)
            self.assertIn('--agent-socket /run/decklab-agent-runner/control.sock', control_unit)
            self.assertIn('--serve-agent /run/decklab-agent-runner/control.sock', agent_unit)
            self.assertIn('RuntimeDirectoryMode=0700', agent_unit)
            self.assertNotIn('PartOf=decklab.service', agent_unit)

    def isolated_station(self):
        """Never expose host serial devices, USB sysfs, services or network to the collector."""
        import sysconfig

        binary = shutil.which('bwrap')
        runtime = Path('/lib/x86_64-linux-gnu')
        loader = Path('/lib64/ld-linux-x86-64.so.2')
        if not binary or not runtime.is_dir() or not loader.exists():
            self.skipTest('extracted station requires Linux amd64 with bubblewrap')
        version = f'python{sys.version_info.major}.{sys.version_info.minor}'
        isolation = [binary, '--unshare-user', '--unshare-net', '--unshare-pid', '--unshare-ipc',
                     '--unshare-uts', '--die-with-parent', '--new-session', '--uid', '0', '--gid', '0',
                     '--clearenv', '--setenv', 'PATH', '/usr/bin:/bin', '--hostname', 'localhost',
                     '--dev', '/dev', '--proc', '/proc', '--tmpfs', '/tmp', '--dir', '/sys',
                     '--dir', '/run', '--dir', '/empty-ports', '--dir', '/usr/bin',
                     '--ro-bind', runtime, runtime, '--ro-bind', loader, loader,
                     '--ro-bind', '/bin/dash', '/bin/sh', '--ro-bind', sys.executable, '/tester/python',
                     '--ro-bind', sysconfig.get_path('stdlib'), '/usr/lib/' + version,
                     '--file', '0', '/tester/isolated']
        tester = ['/tester/python', '-B', '-I', '-S']
        probe = subprocess.run(isolation + tester + ['-c', 'import socket, ssl, unittest, zipfile'],
                               input=b'', capture_output=True, timeout=10)
        if probe.returncode:
            self.skipTest('isolated Linux namespaces unavailable: ' + probe.stderr.decode(errors='replace'))
        return isolation, tester

    @unittest.skipUnless(shutil.which('go'), 'requires a real native station gateway')
    def test_extracted_package_runs_and_preserves_offline_registry(self):
        isolation, tester = self.isolated_station()
        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary)
            runtime = self.prepare_runtime_fixture(root)
            catalogue = root / 'visual-cases.json'
            catalogue.write_text(json.dumps({'gui_checks': [dict(id='SCREEN', title='Read the screen',
                session='desktop', desktop='observe', steps='Capture', assertion='The screen is visible')]}))
            # Exercise the normal registry-enabled build without release-host library pinning.
            with mock.patch('tools.build_deb.build_gateway',
                            side_effect=lambda platform, output, licenses, station_registry, **_: build_native_gateway(
                                platform, output, licenses, station_registry=station_registry)):
                package = build(root / 'dist', '1.90.1', runtime=runtime, terminal_worker=self.terminal,
                                local_fast=True, visual_cases=catalogue,
                                station_root_ca=station_root(root),
                                nexus_update_base='https://packages.example.test/repository/example/releases')
            extracted = root / 'extract'
            subprocess.run(['dpkg-deb', '-x', package, extracted], check=True)
            code = extracted / 'usr/lib/decklab'
            self.assertIs(verify_gateway(code / 'decklab-mcp-gateway', 'linux-amd64',
                                         extracted / 'usr/share/doc/decklab/mcp-gateway',
                                         require_current_source=True, station_registry=True)['station_registry'], True)
            self.assertEqual(inventory(extracted)['findings'], {})
            state = root / 'state'
            state.mkdir()
            # Seed the original unversioned registry and let the installed collector migrate it.
            database = state / 'registry.sqlite3'
            with closing(sqlite3.connect(database)) as db, db:
                db.execute('CREATE TABLE boards (serial TEXT PRIMARY KEY, label TEXT NOT NULL UNIQUE, '
                           'info TEXT NOT NULL, first_seen REAL NOT NULL, last_seen REAL NOT NULL, '
                           'last_path TEXT NOT NULL, last_dev TEXT NOT NULL)')
                info = json.dumps({'serial': 'TEST-SERIAL', 'hostname': 'test-board', 'ips': []})
                db.execute('INSERT INTO boards VALUES (?, ?, ?, 1, 1, ?, ?)',
                           ('TEST-SERIAL', 'test-board', info, 'usb-old', '/dev/old'))
            database.chmod(0o600)
            (state / 'visual-cases.json').write_bytes(catalogue.read_bytes())
            assets = root / 'assets'
            assets.mkdir(mode=0o755)
            script = Path(__file__).with_name('package_station_fixture.py')
            mounts = ['--ro-bind', code, '/usr/lib/decklab', '--ro-bind', extracted / 'usr/bin', '/usr/bin',
                      '--bind', extracted / 'etc/decklab', '/etc/decklab', '--bind', state, '/state',
                      '--bind', assets, '/var/lib/decklab-web-assets', '--ro-bind', script, '/tester/run.py']
            result = subprocess.run(isolation + mounts + tester + ['/tester/run.py'], input=b'',
                                    capture_output=True, timeout=70)
            self.assertEqual(result.returncode, 0, (result.stderr + result.stdout).decode(errors='replace'))
            with closing(sqlite3.connect(database.as_uri() + '?mode=ro', uri=True)) as db:
                self.assertEqual(db.execute('SELECT label FROM boards WHERE serial=?', ('TEST-SERIAL',)).fetchone(),
                                 ('test-board',))
                self.assertGreater(db.execute('PRAGMA user_version').fetchone()[0], 0)
