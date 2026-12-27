"""Stage the reviewed pgzip reader in a disposable component build tree. Never edit the Go module cache."""
import hashlib
import json
from pathlib import Path
import shutil
import subprocess


MODULE = 'github.com/klauspost/pgzip'
WRITER_SHA256 = 'add2c93879e00bc7cccbddc18ad721a60b18ca80f65f0ac42691734903657afb'
READER_SHA256 = '10a40ab380a09edbba4b720f08959eaf7574d44ff86843ff47ddcf3e3e993cf0'
TRAILER = 'if _, err := io.ReadFull(z.r, z.buf[0:8]); err != nil {'


def strict_reader(data):
    if hashlib.sha256(data).hexdigest() != READER_SHA256:
        raise ValueError('Expected the reviewed pgzip v1.2.6 reader')
    source = data.decode('utf-8')
    # Read and WriteTo both need the complete CRC32 and ISIZE. Normal EOF
    # while looking for a subsequent member header must remain unchanged.
    for indent in ('\t', '\t\t'):
        target = '\n' + indent + TRAILER + '\n'
        if source.count(target) != 1:
            raise ValueError('Unexpected pgzip trailer handling')
        source = source.replace(target, target + indent + '\tif err == io.EOF {\n' +
                                indent + '\t\terr = io.ErrUnexpectedEOF\n' + indent + '\t}\n')
    return source


def prepare():
    module = json.loads(subprocess.check_output(['go', 'list', '-mod=readonly', '-m', '-json', MODULE]))
    if 'Replace' in module or module['Version'] != 'v1.2.6' or module['Path'] != MODULE:
        raise ValueError('Unexpected pgzip module')
    root = Path(module['Dir'])
    reader = strict_reader((root / 'gunzip.go').read_bytes())
    writer = (root / 'gzip.go').read_bytes()
    if hashlib.sha256(writer).hexdigest() != WRITER_SHA256:
        raise ValueError('Expected the reviewed pgzip v1.2.6 writer')

    # Only the alternate module file points at the patched reader. Keep the
    # relative path fixed so neither the cache path nor the build host leaks.
    build = Path('.decklab-gzip')
    build.mkdir()
    dep = build / 'pgzip'
    dep.mkdir()
    (dep / 'go.mod').write_bytes(f'module {MODULE}\n'.encode())
    (dep / 'gunzip.go').write_bytes(reader.encode())
    (dep / 'gzip.go').write_bytes(writer)
    for notice in ('LICENSE', 'GO_LICENSE'):
        shutil.copyfile(root / notice, dep / notice)
    modfile = build / 'build.mod'
    shutil.copyfile('go.mod', modfile)
    shutil.copyfile('go.sum', modfile.with_suffix('.sum'))
    subprocess.run(['go', 'mod', 'edit', '-modfile=' + str(modfile),
                    '-replace=' + MODULE + '=./' + dep.as_posix()], check=True)
    return modfile


if __name__ == '__main__':
    print(prepare())
