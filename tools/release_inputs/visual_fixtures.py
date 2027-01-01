"""Package bounded media samples used by graphical checks."""
from pathlib import Path
import re

NAMES = frozenset(('release-image.png', 'release-document.pdf', 'release-video.mp4', 'release-tone.ogg'))
AV = 'release-av.mp4'
LIMIT = 1024 * 1024
ACCOUNT = re.compile(r'[a-z_][a-z0-9_-]{0,31}')


def read_samples(root, names):
    samples, size = {}, 0
    for name in sorted(names):
        if name not in NAMES and name != AV:
            raise ValueError('invalid fixture name')
        path = root / name
        if path.is_symlink() or path.exists() and not path.is_file():
            raise ValueError('invalid fixture file')
        try:
            with path.open('rb') as stream:
                payload = stream.read(LIMIT + 1)
        except FileNotFoundError:
            continue
        size += len(payload)
        if not payload or size > LIMIT:
            raise ValueError('工位媒体样例大小无效')
        samples[name] = payload
    return samples


def stage_samples(source, destination, *, windows=False):
    samples = read_samples(Path(source), NAMES)
    if samples.keys() != NAMES:
        raise ValueError('visual fixtures must contain all four release samples')
    # The optional A/V probe runs in its own single-case request. Keep
    # the existing aggregate limit for ordinary desktop runs.
    samples.update(read_samples(Path(source), (AV,)))
    destination = Path(destination)
    for name, data in samples.items():
        # Previous Windows installers retire manifest-owned desktop resources
        # on downgrade. Keep all four legacy samples at their original paths.
        folder = destination
        if windows and name == AV:
            folder = destination.parent / 'desktop-runtime' / 'visual-fixtures'
        folder.mkdir(parents=True, exist_ok=True)
        (folder / name).write_bytes(data)
    return samples.keys()
