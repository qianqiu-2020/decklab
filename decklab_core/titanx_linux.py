"""Locate the Linux worker and preserve a package-owned worker during upgrade."""

import hashlib
import json
import os
from pathlib import Path
import re
import shutil
import stat
import subprocess
import sys
from tempfile import TemporaryDirectory


PACKAGED = Path('/usr/libexec/decklab/titanx')
RETAINED = Path('/var/lib/decklab-titanx-runtime')
MANIFEST = Path('/usr/share/doc/decklab/titanx-components.json')
FILES = ('edge', 'case-cli')


def worker_path():
    for directory in (PACKAGED, RETAINED):
        edge = directory / 'edge'
        if edge.is_file() and os.access(edge, os.X_OK):
            return edge
    return None


def check_owned(path, kind):
    details = path.lstat()
    writable_by_others = details.st_mode & 0o002 or (details.st_mode & 0o020 and details.st_gid != os.getegid())
    if not kind(details.st_mode) or details.st_uid != os.geteuid() or writable_by_others:
        raise ValueError(f'Untrusted TitanX runtime path: {path}')


def digest(path, algorithm='sha256'):
    checksum = hashlib.new(algorithm, usedforsecurity=algorithm != 'md5')
    with path.open('rb') as content:
        for block in iter(lambda: content.read(1024 * 1024), b''):
            checksum.update(block)
    return checksum.hexdigest()


def package_checksums(inventory, package):
    if os.path.lexists(inventory):
        check_owned(inventory.parent, stat.S_ISDIR)
        check_owned(inventory, stat.S_ISREG)
        files = json.loads(inventory.read_text(encoding='utf-8'))
        algorithm, width = 'sha256', 64
    else:
        # Some images exclude /usr/share/doc when installing Debian packages.
        records = subprocess.check_output(['dpkg-query', '--control-show', package, 'md5sums'], text=True)
        checksums = {name: value for value, name in (row.split(maxsplit=1) for row in records.splitlines())}
        files = {name: checksums.get(str(PACKAGED / name).lstrip('/')) for name in FILES}
        algorithm, width = 'md5', 32
    if not isinstance(files, dict) or set(files) != set(FILES) or any(
            not isinstance(value, str) or len(value) != width or not re.fullmatch('[0-9a-f]+', value)
            for value in files.values()):
        raise ValueError('Invalid previous TitanX package manifest')
    return algorithm, files


def retain(root, package):
    source = root / PACKAGED.relative_to('/')
    destination = root / RETAINED.relative_to('/')
    inventory = root / MANIFEST.relative_to('/')
    for directory in (source, source.parent, destination.parent):
        check_owned(directory, stat.S_ISDIR)
    algorithm, files = package_checksums(inventory, package)

    verified = {}
    for name, expected in files.items():
        check_owned(source / name, stat.S_ISREG)
        if digest(source / name, algorithm) != expected:
            raise ValueError(f'Installed TitanX file differs from its package manifest: {name}')
        verified[name] = digest(source / name) if algorithm != 'sha256' else expected

    if os.path.lexists(destination):
        check_owned(destination, stat.S_ISDIR)
        for name, expected in verified.items():
            check_owned(destination / name, stat.S_ISREG)
            if digest(destination / name) != expected:
                raise ValueError(f'Retained TitanX file differs from its package manifest: {name}')
        return

    with TemporaryDirectory(prefix='.decklab-titanx-', dir=destination.parent) as temporary:
        stage = Path(temporary) / 'runtime'
        stage.mkdir(mode=0o755)
        for name, expected in verified.items():
            target = stage / name
            shutil.copyfile(source / name, target)
            if digest(target) != expected:
                raise ValueError(f'TitanX file changed during upgrade: {name}')
            target.chmod(0o755)
        stage.rename(destination)


if __name__ == '__main__':
    if sys.argv[1] == '--retain':
        try:
            retain(Path(sys.argv[2]), sys.argv[3])
        except (OSError, ValueError, subprocess.CalledProcessError) as error:
            raise SystemExit(f'DeckLab cannot preserve the installed TitanX worker: {error}') from error
    else:
        worker = worker_path()
        if worker is None:
            raise SystemExit('TitanX worker is missing')
        os.execv(worker, [str(worker), sys.argv[1]])
