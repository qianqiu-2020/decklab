"""Check build-time macOS desktop safeguards with inert inputs."""
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch

from tools import build_macos_desktop as build


class AppleDesktopBuildTests(unittest.TestCase):
    def test_pinned_sources_before_extraction(self):
        with tempfile.TemporaryDirectory() as temp:
            root = Path(temp)
            inputs = {name: root / (name + '.tar.gz') for name in build.NOTICES}
            for name, file in inputs.items():
                file.write_bytes(name.encode())
            sources = {name: {'sha256': build.sdk.digest(file)} for name, file in inputs.items()}
            with patch.object(build.sdk, 'reviewed_sources', return_value=sources):
                self.assertEqual(build.inputs(root), {k: v.resolve() for k, v in inputs.items()})
                inputs['openssl'].write_bytes(b'changed')
                with self.assertRaisesRegex(ValueError, 'checksum for openssl'):
                    build.inputs(root)

    def test_require_native_apple_host(self):
        with patch.object(build.platform, 'system', return_value='Darwin'), \
                patch.object(build.platform, 'machine', return_value='x86_64'):
            with self.assertRaisesRegex(ValueError, 'Apple silicon'):
                build.build(Path('archives'), Path('output'))

    def test_sdk_dependency_location_and_deployment_target(self):
        install_name = '@loader_path/' + build.WRAPPER
        system = '/System/Library/Frameworks/Security.framework/Versions/A/Security'
        options = f'\tminos {build.MINIMUM}\n'
        target = Path(build.WRAPPER)

        def check(name=install_name, dependency=system, commands=options):
            libs = (f'{name}:\n\t{name} (compatibility version 1.0.0)\n'
                    f'\t{dependency} (compatibility version 1.0.0)\n')
            with patch.object(build.subprocess, 'check_output', side_effect=[libs, commands]), \
                    patch.object(build.subprocess, 'run') as run:
                build.check_linkage(target, library=True)
                run.assert_called_once_with(['codesign', '--verify', '--strict', target], check=True)

        check()
        with self.assertRaisesRegex(ValueError, 'install name'):
            check(name='@rpath/' + build.WRAPPER)
        for dependency in ('@rpath/private.dylib', '/usr/local/lib/helper.dylib'):
            with self.assertRaisesRegex(ValueError, 'external'):
                check(dependency=dependency)
        for command in ('', '\tminos 99.0\n', options + options):
            with self.assertRaisesRegex(ValueError, 'minimum macOS'):
                check(commands=command)
