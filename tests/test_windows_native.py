"""Exercise native Windows packaging on synthetic trees. Never execute an input binary."""
import json
from pathlib import Path
import re
import struct
import tempfile
from types import SimpleNamespace
import unittest
from unittest.mock import patch
from zipfile import ZipFile

from tools import bundle_manifest, stage_windows_native as native, windows_desktop_component as desktop
from tools import test_desktop_security
from tools.check_native_install import inventory


class WindowsInstallerDefaults(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        source = (native.ROOT / 'packaging/decklab-windows.iss').read_text(encoding='utf-8-sig').casefold()
        cls.sections = dict(re.findall(r'(?ms)^\s*\[(\w+)\](.*?)(?=^\s*\[|\Z)', source))

    def test_release_compression_is_independent_of_local_preview(self):
        options = self.sections['setup'].split('#ifdef localfast', 1)[1].split('#endif', 1)[0]
        preview, release = options.split('#else')
        self.assertIn('compression=zip/1', preview)
        self.assertNotIn('lzma', preview)
        self.assertIn('compression=lzma2/ultra\n', release)
        self.assertIn('lzmanumblockthreads=2', release)
        self.assertIn('lzmablocksize=65536', release)
        self.assertIn('solidcompression=yes', release)

    def test_first_install_guidance_follows_the_installer_language(self):
        messages = dict(re.findall(r'(?m)^([a-z]+\.\w+)=(.+)$', self.sections['custommessages']))
        for field in ('createshortcut', 'startonsignin', 'flashdrivertask', 'launchprotectedlan'):
            section = 'run' if field == 'launchprotectedlan' else 'tasks'
            self.assertIn('{cm:' + field + '}', self.sections[section])
            for lang in ('english', 'chinesesimplified'):
                self.assertTrue(messages[lang + '.' + field])
        self.assertIn('serial logs', messages['english.flashdrivertask'])
        self.assertIn('串口日志', messages['chinesesimplified.flashdrivertask'])
        self.assertIn('browser', messages['english.launchprotectedlan'])
        self.assertIn('浏览器', messages['chinesesimplified.launchprotectedlan'])

    def test_finished_page_explains_windows_firewall_with_or_without_shortcuts(self):
        labels = dict(re.findall(r'(?m)^([a-z]+\.\w+)=(.+)$', self.sections['messages']))
        for field in ('finishedlabel', 'finishedlabelnoicons'):
            for lang, terms in (
                ('english', ('windows firewall', 'private', 'domain', 'local use')),
                ('chinesesimplified', ('windows 防火墙', '专用', '域网络', '本机使用无需放行')),
            ):
                text = labels[lang + '.' + field]
                for keyword in ('decklab.exe', *terms):
                    self.assertIn(keyword, text)
        self.assertNotIn('支持局域网访问', self.sections['custommessages'])

    def test_shortcuts_and_install_finish_use_tray_with_opt_in_user_startup(self):
        icons = self.sections['icons']
        target = r'filename: "{app}\decklab-tray.exe"'
        shortcuts = [line for line in icons.splitlines() if target in line]
        self.assertEqual(len(shortcuts), 3)
        for folder in ('group', 'userdesktop', 'userstartup'):
            line, = [item for item in shortcuts if '{' + folder + '}' in item]
            self.assertIn('workingdir: "{app}"', line)
            self.assertEqual('--no-browser' in line, folder == 'userstartup')
            self.assertEqual('tasks: autostart' in line, folder == 'userstartup')
        self.assertNotIn('start-decklab-lan.cmd', icons)
        self.assertIn('useprevioustasks=yes', self.sections['setup'])
        self.assertRegex(self.sections['tasks'], r'name: "autostart"; .*flags: unchecked')
        self.assertIn(r'name: "{userstartup}\decklab tray.lnk"; tasks: not autostart; check: installedstartuplink',
                      self.sections['installdelete'])
        postinstall, = [line for line in self.sections['run'].splitlines() if 'offerdefaultstart' in line]
        self.assertIn(target, postinstall)
        self.assertIn('skipifsilent runasoriginaluser', postinstall)

    def test_upgrading_resumes_quietly_and_does_not_start_a_stopped_station(self):
        code = self.sections['code']
        offer = code.split('function offerdefaultstart', 1)[1].split('end;', 1)[0]
        self.assertIn('not existinginstall and (previousmode = 0) and (retirementexitcode = 0)', offer)
        manual, = [line for line in self.sections['run'].splitlines() if 'offermanualstart' in line]
        self.assertIn('unchecked', manual)
        self.assertIn('skipifsilent', manual)
        resume = code.split('function hostarguments', 1)[1].split('end\n  else if', 1)[0]
        self.assertIn("inttostr(previousport) + ' --no-browser'", resume)
        self.assertIn('resumehost(true)', code)

    def test_per_user_install_and_existing_directories(self):
        setup = dict(re.findall(r'(?m)^\s*(\w+)\s*=\s*(.*?)\s*$', self.sections['setup']))
        self.assertEqual(setup['privilegesrequired'], 'lowest')
        self.assertEqual(setup['usepreviousappdir'], 'yes')
        callback = re.fullmatch(r'\{code:(\w+)\}', setup['defaultdirname'])
        self.assertIsNotNone(callback)
        routines = re.split(r'(?m)^\s*(?:function|procedure)\s+', self.sections['code'])
        directory = next(body for body in routines if re.match(callback[1] + r'\b', body))
        self.assertIn(r'{localappdata}\programs\decklab', directory)
        self.assertIn('{src}', directory)
        for name in ('decklab', 'seriald'):
            self.assertIn(name + '-installed', directory)
            self.assertIn(name + '.exe', directory)

    def test_default_drive_is_a_writable_non_c_fixed_disk(self):
        code = self.sections['code']
        self.assertRegex(code, r"if\s+letter\s*=\s*ord\('c'\)\s+then\s+continue")
        self.assertRegex(code, r"getdrivetype\(drive\)\s*<>\s*3\s+then\s+continue")
        self.assertRegex(code, r"getspaceondisk64\(drive,\s*free,\s*total\).*free\s*<=\s*bestfree")
        self.assertLess(code.index('if not supportsupgrade(drive)'), code.index("if caninstallin(drive +"))
        self.assertIn(r"if copy(buffer, 1, 4) = '\??\' then exit", code)
        self.assertIn('getvolumenameforvolumemountpointw@', code)
        self.assertIn('getvolumeinformationw@', code)
        self.assertIn("'ntfs' + #0", code)
        self.assertRegex(code, r"(?s)if not createprivatedirectory\(dir\) then exit;.*?createprobefile\([^;]*?, 1, \$04000100, 0\);"
                               r".*?closeprobe\(probe\).*?finally\s+if not removedir\(dir\)")

    def test_automatic_directory_is_private_at_creation(self):
        code = self.sections['code']
        self.assertIn('createdirectoryw@kernel32.dll', code)
        self.assertIn("'d:p(a;oici;fa;;;ow)(a;oici;fa;;;sy)(a;oici;fa;;;ba)'", code)
        self.assertIn('createinstalldirectory(dir, security)', code)
        prepare = code.split('function preparetoinstall(', 1)[1].split('procedure curpagechanged(', 1)[0]
        self.assertRegex(prepare, r'(?s)comparetext\(dir, suggestedfreshdir\) = 0.*?'
                                  r'if not createprivatedirectory\(dir\) then.*?\bexit;.*?'
                                  r'createdfreshdir := dir;.*?prepareexistinginstall\(')
        self.assertIn('removedir(createdfreshdir)', code)
        self.assertNotIn('deltree(createdfreshdir', code)

    def test_optional_driver_and_container_actions(self):
        def flags(section, pattern):
            for line in self.sections[section].splitlines():
                if re.search(pattern, line):
                    match = re.search(r'\bflags\s*:\s*([^;]+)', line)
                    self.assertIsNotNone(match, line)
                    yield set(match[1].split())

        driver, = flags('tasks', r'\bname\s*:\s*"?usbdriver\b')
        self.assertTrue({'unchecked', 'checkedonce'} <= driver)
        self.assertRegex(self.sections['code'], r"(?s)wizardistaskselected\s*\(\s*'usbdriver'\s*\)"
                         r"[^;]*\bthen\b.*?\{app\}\\install-decklab-usb-driver\.ps1")
        containers = list(flags('run', r'\{cm:installcontainerruntime\}'))
        self.assertEqual(len(containers), 2)
        for action in containers:
            self.assertTrue({'postinstall', 'unchecked', 'skipifsilent', 'runasoriginaluser'} <= action)
        helper = (native.ROOT / 'tools/windows-launchers/Install-decklab-USB-Driver.ps1').read_text(encoding='utf-8-sig')
        self.assertLess(helper.index('if ($DetectOnly)'), helper.index(".Verb = 'runas'"))
        self.assertIn('exit 1223', helper)
        self.assertIn('driverresult <> 1223', self.sections['code'])

    def test_upgrade_rechecks_target_and_keeps_stopped_station_launch_directory(self):
        code = self.sections['code']
        prepare = code.split('function preparetoinstall(', 1)[1].split('procedure curpagechanged(', 1)[0]
        # Back from Preparing may change {app}. Reject that change before touching a new directory.
        self.assertRegex(prepare, r"(?s)dir := removebackslashunlessroot\(expandconstant\('\{app\}'\)\);.*?"
                                  r"if previoussplit and \(dir <> previousdir\) then\s+begin[^;]*stoppedstationdirectory"
                                  r".*?\bexit;.*?createprivatedirectory\(dir\).*?prepareexistinginstall\(dir\)")
        inspect = code.split('function prepareexistinginstall(', 1)[1].split('function retirementrequired(', 1)[0]
        self.assertNotRegex(inspect, r"if\s+previousmode\s*<>\s*0\s+then\s+exit")
        self.assertRegex(inspect, r"(?s)inspectstation\(dir, ' -stopsplitstation', code\).*?"
                                  r"previousdir := dir;.*?previousmode := code div 65536")
        # Cancelling after editing the directory never runs an executable or script from the new target.
        launch = code.split('function hostprogram(', 1)[1].split('procedure deinitializesetup', 1)[0]
        self.assertNotIn('{app}', launch)
        self.assertIn("addbackslash(previousdir) + 'decklab.exe'", launch)
        self.assertIn("addbackslash(previousdir) + 'decklab-tray.exe'", launch)
        self.assertEqual(launch.count('if usetray then'), 2)
        self.assertRegex(launch, r'(?s)-file ".*?addbackslash\(previousdir\)\s*\+\s*launcher')
        self.assertIn("execasoriginaluser(hostprogram(usetray), hostarguments(usetray), previousdir,", code)

    def test_upgrade_resumes_tray_after_file_acceptance_and_cancel_keeps_previous_mode(self):
        # Inno runs ordinary [Run] entries before ssPostInstall. A pre-tray
        # installation would still select the console launcher at that point.
        self.assertNotRegex(self.sections['run'], r'hostprogram|hostarguments|resumehost')
        code = self.sections['code']
        steps = code.split('procedure curstepchanged(', 1)[1]
        self.assertRegex(steps, r'(?s)if curstep = ssinstall then nativeinstallstarted := true;.*?'
                                r'if curstep = sspostinstall then\s+begin\s+nativeinstalldone := true;\s+'
                                r'finishretirement;.*?if \(previousmode <> 0\) and \(retirementexitcode = 0\) '
                                r'then resumehost\(true\);\s+end;')
        self.assertIn('result := existinginstall and (previousmode = 0) and (retirementexitcode = 0);', code)
        cancel = code.split('procedure deinitializesetup;', 1)[1].split('\nend;', 1)[0]
        self.assertRegex(cancel, r"(?s)if nativeinstalldone then exit;.*?error := undoretirement;\s+"
                                 r"if error <> '' then log\(error\).*?else if previoussplit and "
                                 r"not nativeinstallstarted then resumehost\(previoustray\);")
        self.assertEqual(code.count('resumehost('), 3)  # Declaration, cancellation and success.

    def test_automatic_upgrade_deselects_usb_driver(self):
        for path in ('native/mcp-gateway/internal/stationupdate/platform_windows.go',
                     'tools/test_windows_installer.ps1'):
            with self.subTest(path=path):
                source = (native.ROOT / path).read_text(encoding='utf-8-sig').casefold()
                # Only check switches passed together. The separate baseline install also skips the driver.
                groups = re.findall(r'''(?:["']/[^"']+["']\s*,?\s*)+''', source)
                upgrades = [args for args in groups if '/decklabupdate=1' in args]
                self.assertTrue(upgrades)
                for args in upgrades:
                    self.assertIn('/mergetasks=!usbdriver', args)
                    self.assertNotIn('usbdriver', args.replace('!usbdriver', ''))


class WindowsNativeTest(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.root = Path(temp.name)
        self.bundle = self.root / 'stage'
        self.internal = self.bundle / '_internal'

    def put(self, relative, data=b'placeholder'):
        path = self.bundle / relative
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_bytes(data)
        return path

    def test_tray_launcher_checks_gui_subsystem_digest_and_shared_notices(self):
        gateway = native.build_native_gateway
        path = self.bundle / gateway.WINDOWS_TRAY
        pe = bytearray(256)
        pe[:2] = b'MZ'
        struct.pack_into('<I', pe, 60, 64)
        struct.pack_into('<4sH', pe, 64, b'PE\0\0', 0x8664)
        manifest = {'modules': {'golang.org/x/sys': 'v1.2.3'}, 'go_version': 'go1.26.12'}
        with self.assertRaisesRegex(ValueError, 'missing'):
            gateway.verify_windows_tray(path, manifest)
        build = {'Path': 'decklab/mcp-gateway/cmd/decklab-tray', 'GoVersion': manifest['go_version'],
                 'Settings': [{'Key': key, 'Value': value} for key, value in
                              {'-tags': gateway.REGISTRY_TAG, 'GOOS': 'windows', 'GOARCH': 'amd64',
                               'CGO_ENABLED': '0'}.items()],
                 'Deps': [{'Path': 'golang.org/x/sys', 'Version': 'v1.2.3'}]}
        with patch.object(gateway.shutil, 'which', return_value='go'), \
                patch.object(gateway.subprocess, 'check_output', side_effect=lambda *a, **kw: json.dumps(build)):
            pe[64 + 24 + 68] = 2
            self.put(path.name, pe)
            manifest['tray_sha256'] = gateway.sha256(path)
            gateway.verify_windows_tray(path, manifest)
            build['Deps'][0]['Version'] = 'v1.2.4'
            with self.assertRaisesRegex(ValueError, 'dependencies'):
                gateway.verify_windows_tray(path, manifest)
            pe[64 + 24 + 68] = 3
            path.write_bytes(pe)
            with self.assertRaisesRegex(ValueError, 'inventory'):
                gateway.verify_windows_tray(path, manifest)
            manifest['tray_sha256'] = gateway.sha256(path)
            with self.assertRaisesRegex(ValueError, 'GUI subsystem'):
                gateway.verify_windows_tray(path, manifest)

    def test_only_browser_assets_and_boot_scripts(self):
        for name in native.BROWSER + native.SCRIPTS:
            self.put(name if Path(name).suffix else name + '/asset.js')
        self.put('vendor/python/package.whl')
        self.put('decklab_core/server.py')
        self.put('tools/device_agent_worker.py')
        self.put('decklabctl.py', b'#!/usr/bin/env python3\nprint("client")\n')
        target = self.root / 'resources'
        native.copy_assets(self.bundle, target)
        self.assertEqual(inventory(target)['findings'], {})
        self.assertFalse((target / 'vendor/python').exists())
        for name in ('client-downloads.json', 'decklabctl.py', 'serialctl.py'):
            self.assertFalse((target / name).exists())
        for name in native.BROWSER + native.SCRIPTS:
            self.assertTrue((target / name).exists())

    def test_desktop_zip_preserves_dependencies_and_rejects_other_content(self):
        self.put('decklab.exe')
        for name in ('decklab-mcp-worker.exe', 'runtime-manifest.json', 'third-party/Go-LICENSE',
                     '_internal/desktop-runtime/freerdp/decklab-freerdp.dll'):
            self.put(native.WORKER + '/' + name)
        with patch.object(native.build_desktop_worker, 'verify') as check:
            archive = self.root / 'component.zip'
            manifest = desktop.split(self.bundle, archive, 'community')
            check.assert_called_once_with(self.bundle / native.WORKER, native.PLATFORM)
            with ZipFile(archive) as reader:
                self.assertEqual(set(reader.namelist()), {desktop.MANIFEST, *manifest['files']})
                self.assertNotIn('decklab.exe', reader.namelist())
                reader.extractall(self.root / 'installed')
            self.assertEqual(desktop.verify(self.root / 'installed', 'community'), manifest)
            with self.assertRaises(ValueError):
                desktop.verify(self.root / 'installed', 'internal')
            original = archive.read_bytes()
            desktop.split(self.bundle, archive, 'community')
            self.assertEqual(archive.read_bytes(), original)
            self.put(native.WORKER + '/bad.py')
            with self.assertRaises(ValueError):
                desktop.split(self.bundle, archive, 'community')
            self.assertEqual(archive.read_bytes(), original)

    def test_profile_assembly_keeps_one_host_and_the_correct_desktop_layout(self):
        exe = self.put('input/decklab.exe')
        tray = self.put('input/decklab-tray.exe', b'gui launcher fixture')
        self.put('input/third-party/mcp-gateway/inventory.json')
        worker = self.put('component/decklab-mcp-worker.exe').parent
        self.put('component/_internal/desktop-runtime/freerdp/sdk.dll')
        with (patch.object(native, 'prepare_frontend'), patch.object(native, 'copy_assets'),
              patch.object(native.native_catalog, 'stage'), patch.object(native, 'gateway') as gateway,
              patch.object(native.build_terminal_worker, 'stage_worker') as terminal,
              patch.object(native.build_visual_runner, 'stage') as visual,
              patch.object(native.build_desktop_worker, 'verify')):
            for edition in ('community', 'internal'):
                for profile in ('complete', 'station', 'core'):
                    with self.subTest(edition=edition, profile=profile):
                        base = self.root / edition / profile
                        archive = base / 'desktop.zip'
                        target = base / 'decklab'
                        args = SimpleNamespace(bundle=target, profile=profile, edition=edition,
                                               desktop_worker=None if profile == 'core' else worker,
                                               desktop_runtime=None, desktop_archive=archive, gateway=exe,
                                               terminal_worker=self.root / 'term',
                                               visual_runner=None if profile == 'core' else self.root / 'visual')
                        native.stage(args)
                        gateway.assert_called_with(target / native.HOST, target / native.NOTICES)
                        terminal.assert_called_with(args.terminal_worker, target / '_internal/terminal-worker',
                                                    native.PLATFORM)
                        self.assertEqual((target / native.HOST).read_bytes(), exe.read_bytes())
                        self.assertEqual((target / tray.name).read_bytes(), tray.read_bytes())
                        self.assertFalse((target / 'decklab-mcp-gateway.exe').exists())
                        self.assertEqual((target / native.WORKER).exists(), profile == 'complete')
                        self.assertEqual(archive.exists(), profile != 'core')
                        self.assertEqual(visual.called, profile != 'core')
                        visual.reset_mock()
                        if archive.exists():
                            with ZipFile(archive) as payload:
                                self.assertEqual(json.loads(payload.read(desktop.MANIFEST))['edition'], edition)

    def test_station_worker_activation_and_previous_host(self):
        host = self.put('decklab.exe')
        with patch.object(test_desktop_security.sys, 'platform', 'win32'):
            self.assertEqual(test_desktop_security.worker_command(host), [str(host), 'desktop-worker'])
            self.put('installation.json', b'{"web_runtime":"go-v1"}')
            with self.assertRaises(ValueError):
                test_desktop_security.worker_command(host)
            worker = self.put('desktop-component/' + native.WORKER + '/decklab-mcp-worker.exe')
            self.assertEqual(test_desktop_security.worker_command(host), [str(worker), '--desktop-worker'])
            bundled = self.put(native.WORKER + '/decklab-mcp-worker.exe')
            self.assertEqual(test_desktop_security.worker_command(host), [str(bundled), '--desktop-worker'])

    def test_worker_paths_are_retired_by_the_previous_installer(self):
        # The released 1.19.185 [InstallDelete] already removes both roots.
        # An unlisted sibling left after downgrade blocks the next thin Setup.
        self.assertEqual(native.WORKER, '_internal/desktop-runtime/worker')
        self.assertEqual(desktop.NAME, 'desktop-component')
        for prefix in ('', desktop.NAME + '/'):
            with self.subTest(prefix=prefix):
                host = self.put('decklab.exe')
                self.put('installation.json', b'{"web_runtime":"go-v1"}')
                worker = self.put(prefix + desktop.WORKER + '/decklab-mcp-worker.exe')
                sdk = self.put(prefix + desktop.WORKER + '/_internal/desktop-runtime/freerdp/sdk.dll')
                settings = self.put('data/web-settings.json', b'{}')
                log = self.put('data/logs/previous.log', b'keep')
                retired = self.bundle / (desktop.NAME if prefix else '_internal/desktop-runtime')
                self.assertTrue(worker.is_relative_to(retired) and sdk.is_relative_to(retired))
                retired.rename(self.root / ('retired-addon' if prefix else 'retired-bundled'))
                self.assertEqual(settings.read_bytes(), b'{}')
                self.assertEqual(log.read_bytes(), b'keep')
                with patch.object(test_desktop_security.sys, 'platform', 'win32'):
                    with self.assertRaises(ValueError):
                        test_desktop_security.worker_command(host)

    @patch.object(native, 'verify')
    def test_publish_only_replaces_verified_previous_tree(self, verify):
        destination = self.root / 'decklab'
        self.put('decklab.exe')
        bundle_manifest.create(self.bundle)
        native.publish(self.bundle, destination)
        verify.assert_called_once_with(self.bundle)
        self.put('decklab.exe', b'replacement')
        bundle_manifest.create(self.bundle)
        verify.side_effect = ValueError('dependency')
        with self.assertRaisesRegex(ValueError, 'dependency'):
            native.publish(self.bundle, destination)
        bundle_manifest.verify(destination)
        verify.side_effect = None
        (destination / 'user.keep').write_bytes(b'keep')
        with self.assertRaises(ValueError):
            native.publish(self.bundle, destination)
        self.assertEqual((destination / 'user.keep').read_bytes(), b'keep')
        (destination / 'user.keep').unlink()
        (destination / 'data').mkdir()
        with self.assertRaises(ValueError):
            native.publish(self.bundle, destination)
        (destination / 'data').rmdir()
        native.publish(self.bundle, destination)
        self.assertEqual((destination / 'decklab.exe').read_bytes(), b'replacement')
        bundle_manifest.verify(destination)

    @patch.object(native, 'verify')
    def test_both_installer_entry_points_check_unchanged_inputs_before_native_checks(self, verify):
        self.put('decklab.exe')
        bundle_manifest.create(self.bundle)
        self.assertIs(native.verify_staging(self.bundle), verify.return_value)
        verify.assert_called_once_with(self.bundle)
        self.put('decklab.exe', b'changed')
        for operation in (native.verify_staging, lambda b: native.publish(b, self.root / 'decklab')):
            with self.assertRaisesRegex(ValueError, 'bundle file content changed'):
                operation(self.bundle)
        verify.assert_called_once_with(self.bundle)
        self.assertFalse((self.root / 'decklab').exists())

    def test_receipt_excludes_python_and_binds_notices(self):
        self.put('installation.json', b'{"profile":"station","titanx_component":true}')
        self.put('_internal/mcp-catalog.json', b'catalog')
        notice = self.put('third-party/mcp-gateway/Go/LICENSE')
        native.finalize(self.bundle)
        metadata = json.loads((self.bundle / 'installation.json').read_bytes())
        self.assertTrue(metadata['titanx_component'])
        self.assertEqual(metadata['web_runtime'], 'go-v1')
        self.assertEqual(metadata['terminal_engine'], 'go')
        self.assertEqual(metadata['process_model'], 'split')
        with (patch.object(native.native_catalog, 'content', return_value=b'catalog'),
              patch.object(native, 'verify_installed_markdown'), patch.object(native, 'gateway'),
              patch.object(native, 'terminal_receipt'), patch.object(native.build_visual_runner, 'verify')):
            self.assertEqual(native.verify(self.bundle)['python_inventory']['findings'], {})
            for name in ('_internal/client-downloads.json', '_internal/decklabctl.py', 'serialctl.py'):
                retired = self.put(name)
                with self.subTest(name=name), self.assertRaisesRegex(ValueError, 'Retired Python client'):
                    native.verify(self.bundle)
                retired.unlink()
            notice.write_bytes(b'changed')
            with self.assertRaisesRegex(ValueError, 'notices'):
                native.verify(self.bundle)
            notice.write_bytes(b'placeholder')
            with ZipFile(self.bundle / 'legacy.zip', 'w') as archive:
                archive.writestr('legacy.pyc', b'old source')
            with self.assertRaisesRegex(ValueError, 'Python dependencies'):
                native.verify(self.bundle)
            self.put('decklab-mcp-gateway.exe')
            with self.assertRaisesRegex(ValueError, 'Unexpected Windows'):
                native.verify(self.bundle)


if __name__ == '__main__':
    unittest.main()
