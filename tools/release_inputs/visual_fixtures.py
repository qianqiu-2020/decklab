"""Package the four bounded media samples used by graphical checks."""
from pathlib import Path, PurePosixPath
import re

NAMES = frozenset(('release-image.png', 'release-document.pdf', 'release-video.mp4', 'release-tone.ogg'))
LIMIT = 1024 * 1024
ACCOUNT = re.compile(r'[a-z_][a-z0-9_-]{0,31}')


def read_samples(root, names):
    samples, size = {}, 0
    for name in sorted(names):
        if name not in NAMES:
            raise ValueError('invalid fixture name')
        try:
            with (root / name).open('rb') as stream:
                payload = stream.read(LIMIT + 1)
        except FileNotFoundError:
            continue
        size += len(payload)
        if not payload or size > LIMIT:
            raise ValueError('工位媒体样例大小无效')
        samples[name] = payload
    return samples


def stage_samples(source, destination):
    samples = read_samples(Path(source), NAMES)
    if samples.keys() != NAMES:
        raise ValueError('visual fixtures must contain all four release samples')
    destination = Path(destination)
    destination.mkdir(parents=True, exist_ok=True)
    for name, data in samples.items():
        (destination / name).write_bytes(data)
