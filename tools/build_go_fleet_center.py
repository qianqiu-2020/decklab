"""Build the standalone Linux resource center and its browser assets."""
import argparse
import gzip
import io
import os
from pathlib import Path
import subprocess
import sys
import tarfile
import tempfile

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT))
from tools.release_inputs.version import __version__
from tools.frontend_assets import prepare_frontend

SOURCE = ROOT / 'native/fleet-center'
GO_TOOLCHAIN = 'go1.26.12'
EXECUTABLE = 'decklab-center'
ASSETS = {
    **{'ui/' + name: 'native/fleet-center/ui/' + name for name in ('index.html', 'resources.html', 'connect.html', 'style.css', 'app.js')},
    'ui/preact.umd.js': 'vendor/preact/preact.umd.js',
    'ui/preact-license.txt': 'vendor/preact/LICENSE',
    'licenses/preact-source.json': 'vendor/preact/source.json',
    'decklab-center.service': 'packaging/decklab-center-go.service',
    'LICENSE': 'LICENSE',
    'NOTICE': 'NOTICE',
}


def archive_name(version):
    return f'decklab-center-{version}-linux-amd64.tar.gz'


def build(output):
    prepare_frontend(ROOT)
    output = Path(output).resolve()
    output.parent.mkdir(parents=True, exist_ok=True)
    env = dict(os.environ, GOENV='off', GOFLAGS='', GOWORK='off', GOTOOLCHAIN=GO_TOOLCHAIN,
               GOOS='linux', GOARCH='amd64', GOAMD64='v1', CGO_ENABLED='0', GOEXPERIMENT='')

    def go(*args, capture=False):
        return subprocess.run(['go', *args], cwd=SOURCE, env=env, stdout=subprocess.PIPE if capture else sys.stderr,
                              check=True, text=True).stdout

    with tempfile.TemporaryDirectory(prefix='.decklab-center-', dir=output.parent) as temporary:
        binary = Path(temporary) / EXECUTABLE
        go('build', '-mod=readonly', '-trimpath', '-buildvcs=false', '-ldflags=-s -w -X main.version=' + __version__,
           '-o', str(binary), './cmd/decklab-center')
        files = {name: (ROOT / path).read_bytes() for name, path in ASSETS.items()}
        files[EXECUTABLE] = binary.read_bytes()
        go_root = Path(go('env', 'GOROOT', capture=True).strip())
        files['licenses/Go-LICENSE'] = (go_root / 'LICENSE').read_bytes()
        modules = go('list', '-mod=readonly', '-deps', '-f', '{{with .Module}}{{if not .Main}}{{.Path}}{{"\t"}}{{.Dir}}{{end}}{{end}}',
                     './cmd/decklab-center', capture=True)
        for row in sorted(set(modules.splitlines()) - {''}):
            name, directory = row.split('\t', 1)
            licenses = [path for path in Path(directory).iterdir() if path.is_file()
                        and path.name.startswith(('LICENSE', 'COPYING', 'NOTICE'))]
            if not licenses:
                raise ValueError('Missing license for center dependency ' + name)
            for path in licenses:
                files[f'licenses/{name}/{path.name}'] = path.read_bytes()

        archive = binary.with_name('package.tar.gz')
        with archive.open('wb') as raw, gzip.GzipFile(filename='', mode='wb', fileobj=raw, mtime=0) as zipped, \
                tarfile.open(fileobj=zipped, mode='w', format=tarfile.USTAR_FORMAT) as bundle:
            for name, data in sorted(files.items()):
                member = tarfile.TarInfo(name)
                member.mode = 0o755 if name == EXECUTABLE else 0o644
                member.size = len(data)
                bundle.addfile(member, io.BytesIO(data))
        archive.replace(output)


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('output', type=Path)
    build(parser.parse_args().output)
