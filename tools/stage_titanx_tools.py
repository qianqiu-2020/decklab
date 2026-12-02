"""Stage the reviewed Windows Edge and optional PC Shell runtime."""
import hashlib
import json
from pathlib import Path, PurePosixPath
import re
import shutil
import sys
import tarfile


def verify(path, expected):
    if not isinstance(expected, str) or not re.fullmatch(r'[0-9a-fA-F]{64}', expected):
        raise ValueError(f'Missing reviewed digest for {path.name}')
    digest = hashlib.sha256()
    with path.open('rb') as source:
        for block in iter(lambda: source.read(1024 * 1024), b''):
            digest.update(block)
    if digest.hexdigest() != expected.lower():
        raise ValueError(f'{path.name} does not match the reviewed bundle digest')


def stage_shell(archive, root):
    prefixes = ('usr/bin/', 'etc/', 'usr/share/licenses/')
    with tarfile.open(archive, 'r:bz2') as package:
        for member in package:
            name = member.name.removeprefix('./')
            if not name.startswith(prefixes) or not member.isfile():
                continue
            path = PurePosixPath(name)
            if path.is_absolute() or '..' in path.parts or '\\' in name or ':' in name:
                raise ValueError(f'Invalid PC Shell archive member: {name}')
            output = root.joinpath(*path.parts)
            output.parent.mkdir(parents=True, exist_ok=True)
            with package.extractfile(member) as source, output.open('xb') as destination:
                shutil.copyfileobj(source, destination)
    for name in ('sh.exe', 'msys-2.0.dll', 'ln.exe', 'tar.exe', 'gzip.exe', 'mktemp.exe', 'base64.exe'):
        if not (root / 'usr' / 'bin' / name).is_file():
            raise ValueError(f'PC Shell archive lacks usr/bin/{name}')


def stage(source, bundle):
    manifest = json.loads((source / 'manifest.json').read_text(encoding='utf-8-sig'))
    edge = source / 'edge.exe'
    archive = source / 'shell.tar.bz2'
    cli = source / 'case-cli.exe'
    with_shell = archive.name in manifest or cli.name in manifest
    for path in (edge, archive, cli) if with_shell else (edge,):
        verify(path, manifest.get(path.name))

    target = bundle / 'titanx'
    target.mkdir(parents=True, exist_ok=True)
    shutil.copyfile(edge, target / edge.name)
    verify(target / edge.name, manifest[edge.name])
    if with_shell:
        shell = target / 'shell'
        stage_shell(archive, shell)
        # TitanX's bundled CLI contract uses this POSIX location. The shell
        # stages it at the job's native case-cli.exe path before dispatch.
        bundled_cli = shell / 'usr' / 'libexec' / 'decklab' / 'titanx' / 'case-cli'
        bundled_cli.parent.mkdir(parents=True, exist_ok=True)
        shutil.copyfile(cli, bundled_cli)
        verify(bundled_cli, manifest[cli.name])


if __name__ == '__main__':
    stage(Path(sys.argv[1]), Path(sys.argv[2]))
