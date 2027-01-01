"""Check release media selection and size limits without a desktop or board."""
from pathlib import Path
import tempfile
import unittest

from tools.release_inputs.visual_fixtures import read_samples, stage_samples


class VisualFixtureTests(unittest.TestCase):
    def setUp(self):
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        self.source = Path(directory.name) / 'input'
        self.source.mkdir()
        self.target = self.source.parent / 'staged' / 'visual-fixtures'
        self.samples = {name: name.encode() for name in
                        ('release-image.png', 'release-document.pdf', 'release-video.mp4', 'release-tone.ogg')}
        for name, data in self.samples.items():
            (self.source / name).write_bytes(data)

    def test_only_named_samples_are_staged_byte_for_byte(self):
        (self.source / 'unrelated.txt').write_bytes(b'not a sample')
        stage_samples(self.source, self.target)
        self.assertEqual({p.name: p.read_bytes() for p in self.target.iterdir()}, self.samples)
        with self.assertRaises(ValueError):
            read_samples(self.source, ['../release-image.png'])

    def test_single_case_video_has_its_own_limit(self):
        video = self.source / 'release-av.mp4'
        video.write_bytes(b'x' * (1024 * 1024))
        self.assertEqual(set(stage_samples(self.source, self.target)), set(self.samples) | {video.name})
        self.assertEqual(video.read_bytes(), (self.target / video.name).read_bytes())
        for data in (b'', b'x' * (1024 * 1024 + 1)):
            video.write_bytes(data)
            with self.assertRaises(ValueError):
                stage_samples(self.source, self.target)
        video.unlink()
        video.symlink_to(self.source / 'release-video.mp4')
        with self.assertRaises(ValueError):
            stage_samples(self.source, self.target)

    def test_windows_stages_only_new_media_in_rollback_managed_directory(self):
        extra = self.target.parent / 'desktop-runtime' / 'visual-fixtures'
        stage_samples(self.source, self.target, windows=True)
        self.assertFalse(extra.exists())
        video = self.source / 'release-av.mp4'
        video.write_bytes(b'video and audio')
        stage_samples(self.source, self.target, windows=True)
        self.assertEqual({p.name: p.read_bytes() for p in self.target.iterdir()}, self.samples)
        self.assertEqual({p.name: p.read_bytes() for p in extra.iterdir()}, {video.name: video.read_bytes()})

    def test_missing_and_empty_samples_are_rejected_before_staging(self):
        image = self.source / 'release-image.png'
        image.unlink()
        with self.assertRaisesRegex(ValueError, 'all four'):
            stage_samples(self.source, self.target)
        self.assertFalse(self.target.exists())
        image.touch()
        with self.assertRaises(ValueError):
            stage_samples(self.source, self.target)
        self.assertFalse(self.target.exists())

    def test_size_limit_applies_to_the_sum_of_all_samples(self):
        for name in self.samples:
            (self.source / name).write_bytes(b'x' * (256 * 1024))
        self.assertEqual(sum(map(len, read_samples(self.source, self.samples).values())), 1024 * 1024)
        with (self.source / 'release-video.mp4').open('ab') as stream:
            stream.write(b'x')
        with self.assertRaises(ValueError):
            stage_samples(self.source, self.target)
        self.assertFalse(self.target.exists())
