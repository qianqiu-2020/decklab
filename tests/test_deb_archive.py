"""Build and extract a small real package without installing on the host."""
import io
import os
from pathlib import Path
import shutil
import stat
import subprocess
import tarfile
import tempfile
import unittest
from unittest import mock

from tools.build_deb import build_archive, install_members, installed_kib


@unittest.skipUnless(all(shutil.which(tool) for tool in ('dpkg-deb', 'ar', 'zstd')),
                     'requires dpkg-deb, GNU ar and zstd')
class DebArchiveTests(unittest.TestCase):
    def setUp(self):
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        self.root = Path(directory.name)
        self.stage = self.root / 'stage'
        control = self.stage / 'DEBIAN'
        control.mkdir(parents=True)
        (control / 'control').write_text(
            'Package: archive-test\nVersion: 1\nArchitecture: all\n'
            'Maintainer: Tester <tester@example.test>\nDescription: archive fixture\n')
        (control / 'conffiles').write_text('/etc/sample\n')
        (control / 'postinst').write_text('#!/bin/sh\nexit 0\n')
        (control / 'postinst').chmod(0o755)
        etc = self.stage / 'etc'
        etc.mkdir()
        (etc / 'sample').write_bytes(b'same data\n')
        os.link(etc / 'sample', etc / 'sample.hard')
        (etc / 'sample.link').symlink_to('sample')
        self.output = self.root / 'fixture.deb'

    def test_installed_size_counts_payload_and_deduplicates_hard_links(self):
        large = self.stage / 'etc' / 'second'
        large.write_bytes(b'x' * 1025)
        os.link(large, large.with_name('also-second'))
        (self.stage / 'DEBIAN' / 'ignored').write_bytes(b'x' * 10000)
        # Root and etc, two unique data files (1 + 2 KiB), one short symlink.
        self.assertEqual(installed_kib(self.stage), 6)

    def test_build_omits_group_write_without_following_links(self):
        def modes(flag):
            data = subprocess.check_output(['dpkg-deb', flag, self.output])
            with tarfile.open(fileobj=io.BytesIO(data)) as archive:
                return {m.name: m.mode for m in archive}

        external = self.root / 'outside'
        external.write_text('external fixture')
        external.chmod(0o664)
        (self.stage / 'etc/outside.link').symlink_to('../../outside')
        protected = self.stage / 'etc/protected'
        protected.touch(mode=0o600)
        private = self.stage / 'private'
        private.mkdir(mode=0o700)
        for fast in (False, True):
            with self.subTest(fast=fast):
                self.stage.chmod(0o775)
                (self.stage / 'etc').chmod(0o775)
                (self.stage / 'etc/sample').chmod(0o664)
                (self.stage / 'DEBIAN').chmod(0o700)
                (self.stage / 'DEBIAN/postinst').chmod(0o775)
                build_archive(self.stage, self.output, fast)
                payload = modes('--fsys-tarfile')
                self.assertEqual((payload['.'], payload['./etc']), (0o755, 0o755))
                self.assertEqual((payload['./etc/sample'], payload['./etc/sample.hard']), (0o644, 0o644))
                self.assertEqual(payload['./etc/protected'], 0o600)
                self.assertEqual(payload['./private'], 0o700)
                control = modes('--ctrl-tarfile')
                self.assertEqual((control['.'], control['./postinst']), (0o755, 0o755))
                self.assertEqual(stat.S_IMODE(external.stat().st_mode), 0o664)

    def test_control_directory_cannot_redirect_to_another_tree(self):
        control = self.stage / 'DEBIAN'
        outside = self.root / 'elsewhere'
        control.rename(outside)
        outside.chmod(0o700)
        control.symlink_to(outside)
        with self.assertRaisesRegex(ValueError, 'control directory'):
            build_archive(self.stage, self.output, True)
        self.assertEqual(stat.S_IMODE(outside.stat().st_mode), 0o700)

    def test_declared_install_permissions_do_not_follow_links(self):
        private = self.root / 'outside'
        private.mkdir(mode=0o700)
        source = private / 'sample'
        source.touch(mode=0o600)
        (self.stage / 'redirect').symlink_to(private)
        (self.stage / 'linked').symlink_to(source)
        os.link(source, self.stage / 'alias')
        for relative in ('redirect/sample', 'linked', 'alias', '../outside/sample'):
            with self.subTest(relative=relative), self.assertRaises(ValueError):
                install_members(self.stage, [self.stage / relative])
        self.assertEqual(stat.S_IMODE(private.stat().st_mode), 0o700)
        self.assertEqual(stat.S_IMODE(source.stat().st_mode), 0o600)

    def test_reproducible_release_and_local_archives(self):
        for fast in (False, True):
            for epoch in (None, '1700000000'):
                with self.subTest(fast=fast, epoch=epoch), mock.patch.dict(os.environ):
                    if epoch is None:
                        os.environ.pop('SOURCE_DATE_EPOCH', None)
                    else:
                        os.environ['SOURCE_DATE_EPOCH'] = epoch
                    for path in (self.stage, *self.stage.rglob('*')):
                        os.utime(path, (1750000000, 1750000000), follow_symlinks=False)
                    build_archive(self.stage, self.output, fast)
                    first = self.output.read_bytes()
                    for path in (self.stage, *self.stage.rglob('*')):
                        os.utime(path, (1800000000, 1800000000), follow_symlinks=False)
                    build_archive(self.stage, self.output, fast)
                    self.assertEqual(first, self.output.read_bytes())
                    payload = subprocess.check_output(['dpkg-deb', '--fsys-tarfile', self.output])
                    with tarfile.open(fileobj=io.BytesIO(payload)) as archive:
                        entry = archive.getmember('./etc/sample')
                        self.assertEqual((entry.uid, entry.gid, entry.mtime), (0, 0, int(epoch or 0)))
                    if not fast:
                        with self.output.open('rb') as package:
                            self.assertEqual(package.read(8), b'!<arch>\n')
                            while header := package.read(60):
                                self.assertEqual(int(header[16:28]), 0)
                                size = int(header[48:58])
                                package.seek(size + size % 2, os.SEEK_CUR)

    def test_release_reads_dpkg_control_members_and_preserves_payload(self):
        run = subprocess.run

        def gzip_control(args, **kwargs):
            # Exercise dpkg's actual legacy control encoding as a build input.
            return run(['--no-uniform-compression' if arg == '--uniform-compression' else arg
                        for arg in args], **kwargs)

        for use_gzip in (False, True):
            with self.subTest(gzip=use_gzip), mock.patch(
                    'tools.build_deb.subprocess.run', side_effect=gzip_control if use_gzip else run):
                build_archive(self.stage, self.output, False)
            members = subprocess.check_output(['ar', 't', self.output], text=True).splitlines()
            self.assertEqual(members, ['debian-binary', 'control.tar.gz' if use_gzip else 'control.tar',
                                       'data.tar.zst'])
            self.assertEqual(subprocess.check_output(
                ['dpkg-deb', '-f', self.output, 'Package'], text=True).strip(), 'archive-test')
            dest = self.root / str(use_gzip)
            subprocess.run(['dpkg-deb', '-R', self.output, dest], check=True)
            self.assertEqual((dest / 'DEBIAN/conffiles').read_text(), '/etc/sample\n')
            self.assertEqual(stat.S_IMODE((dest / 'DEBIAN/postinst').stat().st_mode), 0o755)
            self.assertEqual((dest / 'etc/sample').read_bytes(), b'same data\n')
            self.assertTrue((dest / 'etc/sample.hard').samefile(dest / 'etc/sample'))
            self.assertEqual((dest / 'etc/sample.link').readlink(), Path('sample'))

    def test_failed_build_preserves_existing_package_and_cleans_temporary_files(self):
        build_archive(self.stage, self.output, False)
        existing = self.output.read_bytes()
        run = subprocess.run
        for fast in (False, True):
            def fail_partial(args, **kwargs):
                if args[0] == ('dpkg-deb' if fast else 'zstd'):
                    partial = Path(args[-1]) if fast else Path(kwargs['cwd']) / 'data.tar.zst'
                    partial.write_bytes(b'partial')
                    raise subprocess.CalledProcessError(1, args)
                return run(args, **kwargs)

            with self.subTest(fast=fast), mock.patch('tools.build_deb.subprocess.run', side_effect=fail_partial):
                with self.assertRaises(subprocess.CalledProcessError):
                    build_archive(self.stage, self.output, fast)
                self.assertEqual(self.output.read_bytes(), existing)
                self.assertEqual(set(self.root.iterdir()), {self.stage, self.output})
