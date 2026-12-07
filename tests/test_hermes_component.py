import gzip
import hashlib
import io
import json
from pathlib import Path
import subprocess
import tarfile
from tempfile import TemporaryDirectory
import unittest
from unittest.mock import patch

from decklab_core import __version__, hermes_component, updates
from tools import build_hermes_component
from tools.verify_release import inspect_hermes_archive


class HermesComponentTests(unittest.TestCase):
    image = 'decklab/hermes-agent:0123456789ab'

    def archive(self, tags=None, **extra):
        raw = json.dumps({'os': 'linux', 'architecture': 'amd64'}).encode()
        config = hashlib.sha256(raw).hexdigest()
        name = 'blobs/sha256/' + config
        manifest = [{'Config': name, 'RepoTags': tags if tags is not None else [self.image], 'Layers': []}]
        source = io.BytesIO()
        with tarfile.open(fileobj=source, mode='w:gz') as archive:
            for path, content in (('manifest.json', json.dumps(manifest).encode()), (name, raw), *extra.items()):
                item = tarfile.TarInfo(path)
                item.size = len(content)
                archive.addfile(item, io.BytesIO(content))
        return source.getvalue(), 'sha256:' + config

    def oci_archive(self, config_override=None):
        _, config = self.archive()
        manifest = json.dumps({'schemaVersion': 2, 'config': {'digest': config_override or config}, 'layers': []}).encode()
        digest = hashlib.sha256(manifest).hexdigest()
        index = {'schemaVersion': 2, 'manifests': [{
            'digest': 'sha256:' + digest, 'size': len(manifest),
            'annotations': {'io.containerd.image.name': 'docker.io/' + self.image,
                            'org.opencontainers.image.ref.name': self.image.split(':', 1)[1]},
        }]}
        archive, _ = self.archive(**{'index.json': json.dumps(index).encode(), 'blobs/sha256/' + digest: manifest})
        return archive, config, 'sha256:' + digest

    def test_load_checks_exact_archive_and_streams_verified_bytes_even_if_source_changes(self):
        archive, expected = self.archive()
        digest = hashlib.sha256(archive).hexdigest()
        with TemporaryDirectory() as directory:
            path = Path(directory) / 'worker.tar.gz'
            path.write_bytes(archive)
            def engine(args, **params):
                if args[1:3] == ['image', 'load']:
                    self.assertEqual(params['stdin'].read(), archive)
                else:
                    self.assertEqual(args, ['docker', 'info', '--format', '{{.Architecture}}'])
                    path.write_bytes(b'unrelated bytes written after the digest check')
                return subprocess.CompletedProcess(args, 0, b'x86_64\n', b'')
            with patch.object(hermes_component, 'docker_runtime_state', return_value='docker-ready'), \
                 patch.object(hermes_component, 'engine_image_id', side_effect=[None, expected]), \
                 patch.object(hermes_component.subprocess, 'run', side_effect=engine) as docker:
                self.assertEqual(hermes_component.load(path, digest, docker='docker', image=self.image), expected)
                self.assertEqual(docker.call_count, 2)

    def test_rejects_wrong_digest_other_tags_and_incompatible_docker_architecture(self):
        archive, _ = self.archive()
        other_tags, _ = self.archive([self.image, 'unrelated/image:tag'])
        with TemporaryDirectory() as directory:
            path = Path(directory) / 'worker.tar.gz'
            path.write_bytes(archive)
            with patch.object(hermes_component, 'docker_runtime_state', return_value='docker-ready'), \
                 patch.object(hermes_component.subprocess, 'run') as docker:
                with self.assertRaisesRegex(ValueError, 'SHA-256'):
                    hermes_component.load(path, '0' * 64, docker='docker', image=self.image)
                path.write_bytes(other_tags)
                with self.assertRaisesRegex(ValueError, '镜像标签'):
                    hermes_component.load(path, hashlib.sha256(other_tags).hexdigest(), docker='docker', image=self.image)
                docker.assert_not_called()
                path.write_bytes(archive)
                docker.return_value = subprocess.CompletedProcess([], 0, b'aarch64\n', b'')
                with self.assertRaisesRegex(ValueError, '架构'):
                    hermes_component.load(path, hashlib.sha256(archive).hexdigest(), docker='docker', image=self.image)
                docker.assert_called_once_with(['docker', 'info', '--format', '{{.Architecture}}'],
                                               check=True, capture_output=True, timeout=15)

    def test_reuses_matching_image_and_preserves_conflicting_local_tag(self):
        archive, expected = self.archive()
        digest = hashlib.sha256(archive).hexdigest()
        with TemporaryDirectory() as directory:
            path = Path(directory) / 'worker.tar.gz'
            path.write_bytes(archive)
            with patch.object(hermes_component, 'docker_runtime_state', return_value='docker-ready'), \
                 patch.object(hermes_component.subprocess, 'run',
                              return_value=subprocess.CompletedProcess([], 0, b'amd64', b'')) as docker, \
                 patch.object(hermes_component, 'engine_image_id', side_effect=[expected, 'sha256:' + 'b' * 64]):
                self.assertEqual(hermes_component.load(path, digest, docker='docker', image=self.image), expected)
                with self.assertRaisesRegex(ValueError, '不同内容'):
                    hermes_component.load(path, digest, docker='docker', image=self.image)
                self.assertEqual([call.args[0][1] for call in docker.call_args_list], ['info', 'info'])

    def test_containerd_load_and_reuse_accept_the_verified_manifest_id(self):
        archive, config, manifest = self.oci_archive()
        digest = hashlib.sha256(archive).hexdigest()
        with TemporaryDirectory() as directory:
            path = Path(directory) / 'worker.tar.gz'
            path.write_bytes(archive)
            with patch.object(hermes_component, 'docker_runtime_state', return_value='docker-ready'), \
                 patch.object(hermes_component, 'engine_image_id', side_effect=[None, manifest, manifest, 'sha256:' + 'a' * 64]), \
                 patch.object(hermes_component.subprocess, 'run',
                              return_value=subprocess.CompletedProcess([], 0, b'x86_64', b'')) as docker:
                self.assertEqual(hermes_component.load(path, digest, docker='docker', image=self.image), config)
                self.assertEqual(hermes_component.load(path, digest, docker='docker', image=self.image), config)
                with self.assertRaisesRegex(ValueError, '不同内容'):
                    hermes_component.load(path, digest, docker='docker', image=self.image)
                self.assertEqual([call.args[0][1:3] for call in docker.call_args_list].count(['image', 'load']), 1)

    def test_containerd_manifest_must_reference_the_verified_configuration(self):
        archive, _, _ = self.oci_archive('sha256:' + 'a' * 64)
        with self.assertRaisesRegex(ValueError, 'OCI 配置'):
            hermes_component.image_archive_id(io.BytesIO(archive), self.image)

    def test_export_from_containerd_preserves_the_public_configuration_id(self):
        archive, config, manifest = self.oci_archive()
        with TemporaryDirectory() as directory, \
             patch.object(build_hermes_component, 'docker_command', return_value='docker'), \
             patch.object(build_hermes_component, 'image_inputs', return_value=(self.image, {})), \
             patch.object(build_hermes_component, 'engine_image_id', return_value=manifest), \
             patch.object(build_hermes_component.subprocess, 'Popen') as popen:
            process = popen.return_value.__enter__.return_value
            process.stdout = io.BytesIO(gzip.decompress(archive))
            process.wait.return_value = 0
            path = Path(directory) / 'worker.tar.gz'
            result = build_hermes_component.build(path)
            self.assertEqual(result['image_id'], config)
            self.assertEqual(result['sha256'], hashlib.sha256(path.read_bytes()).hexdigest())

    def test_rejects_additional_tags_in_legacy_and_oci_archive_indexes(self):
        variants = {
            'repositories': {'decklab/hermes-agent': {'0123456789ab': 'fixture', 'another-tag': 'fixture'}},
            'index.json': {'manifests': [{'annotations': {
                'io.containerd.image.name': 'docker.io/unrelated/image:tag',
                'org.opencontainers.image.ref.name': '0123456789ab',
            }}]},
        }
        for filename, content in variants.items():
            with self.subTest(filename=filename):
                archive, _ = self.archive(**{filename: json.dumps(content).encode()})
                with self.assertRaisesRegex(ValueError, '标签'):
                    hermes_component.image_archive_id(io.BytesIO(archive), self.image)

    def test_release_readback_binds_filename_digest_and_current_worker_tag(self):
        archive, expected = self.archive()
        digest = hashlib.sha256(archive).hexdigest()
        with TemporaryDirectory() as directory:
            path = Path(directory) / f'decklab-{__version__}-hermes-linux-amd64.tar.gz'
            path.write_bytes(archive)
            with patch('tools.verify_release.image_inputs', return_value=(self.image, {})):
                report = inspect_hermes_archive(path, __version__, digest)
                self.assertEqual((report['image_id'], report['platform']), (expected, 'linux/amd64'))
                with self.assertRaisesRegex(ValueError, 'release version'):
                    inspect_hermes_archive(path, '1.0.0', digest)
                with self.assertRaisesRegex(ValueError, 'published SHA-256'):
                    inspect_hermes_archive(path, __version__, '0' * 64)
            with self.assertRaisesRegex(ValueError, '镜像标签'):
                inspect_hermes_archive(path, __version__, digest)

    def test_offline_cli_loads_local_asset_without_fetching_update(self):
        arguments = ['--hermes-image', 'fixture.tar.gz', '--sha256', 'B' * 64]
        with patch.object(hermes_component, 'load', return_value='fixture-id') as load, \
             patch.object(updates, 'check_update') as check_update, patch('builtins.print'):
            self.assertEqual(updates.main(arguments), 0)
            load.assert_called_once_with(Path('fixture.tar.gz'), 'b' * 64)
            check_update.assert_not_called()

    def test_engine_inspect_error_is_not_treated_as_absent_image(self):
        with patch.object(hermes_component.subprocess, 'run',
                          return_value=subprocess.CompletedProcess([], 1, b'', b'permission denied')):
            with self.assertRaisesRegex(ValueError, '无法核对'):
                hermes_component.engine_image_id('docker', self.image)
        with patch.object(hermes_component.subprocess, 'run',
                          return_value=subprocess.CompletedProcess([], 1, b'', b'Error: No such image: fixture')):
            self.assertIsNone(hermes_component.engine_image_id('docker', self.image))

    def test_probe_distinguishes_no_engine_permissions_and_windows_container_mode(self):
        for code, out, err, state in (
            (1, b'', b'dial unix: permission denied', 'docker-permission-denied'),
            (1, b'', b'Cannot connect to the Docker daemon', 'docker-unavailable'),
            (0, b'windows\r\n', b'', 'docker-linux-required'),
            (0, b'linux\r\n', b'', 'docker-ready'),
        ):
            with self.subTest(state=state), patch.object(hermes_component.subprocess, 'run',
                        return_value=subprocess.CompletedProcess([], code, out, err)):
                self.assertEqual(hermes_component.docker_runtime_state('docker'), state)

    def test_windows_docker_cli_can_be_discovered_without_a_process_path_refresh(self):
        for variable, relative in (
            ('ProgramFiles', 'Rancher Desktop/resources/resources/win32/bin/docker.exe'),
            ('LOCALAPPDATA', 'Programs/Rancher Desktop/resources/resources/win32/bin/docker.exe'),
            ('ProgramFiles', 'Docker/Docker/resources/bin/docker.exe'),
            ('LOCALAPPDATA', 'Programs/DockerDesktop/resources/bin/docker.exe'),
        ):
            with self.subTest(variable=variable, relative=relative), TemporaryDirectory() as directory, \
                    patch.object(hermes_component.sys, 'platform', 'win32'), \
                    patch.object(hermes_component.shutil, 'which', return_value=None) as which, \
                    patch.dict(hermes_component.os.environ, {variable: directory}, clear=True):
                path = Path(directory) / relative
                self.assertIsNone(hermes_component.docker_command())
                path.parent.mkdir(parents=True)
                path.touch()
                self.assertEqual(hermes_component.docker_command(), str(path))
                with patch.object(hermes_component.sys, 'platform', 'linux'):
                    self.assertIsNone(hermes_component.docker_command())
                which.return_value = str(Path(directory) / 'from-path/docker.exe')
                self.assertEqual(hermes_component.docker_command(), which.return_value)

    def test_docker_desktop_does_not_consult_relative_fallback_directories(self):
        with patch.object(hermes_component.sys, 'platform', 'win32'), \
                patch.object(hermes_component.shutil, 'which', return_value=None), \
                patch.dict(hermes_component.os.environ, {'LOCALAPPDATA': 'relative'}, clear=True), \
                patch.object(Path, 'is_file') as is_file:
            self.assertIsNone(hermes_component.docker_command())
            is_file.assert_not_called()
