"""Incrementally build the local Go gateway for the simulated DeckLab station."""

import argparse
import os
from pathlib import Path
import subprocess
import sys
import tempfile

ROOT = Path(__file__).resolve().parents[1]
if __package__ is None:
    sys.path.insert(0, str(ROOT))
from tools.build_native_gateway import REGISTRY_MODULE_FILES, REGISTRY_TAG, SOURCE, gateway_embedded_input


def gateway_sources():
    """Return the gateway's source inputs for a development file watcher."""
    return tuple(sorted(
        path for path in SOURCE.rglob('*')
        if (path.suffix in ('.go', '.mod', '.sum') or gateway_embedded_input(SOURCE, path))
        and not path.name.endswith('_test.go')
        and path.relative_to(SOURCE).parts[0] != 'cmd'
    ))


def build_gateway(output_directory):
    """Replace the development gateway only after a successful build."""
    output_directory = Path(output_directory).resolve()
    output_directory.mkdir(parents=True, exist_ok=True)
    environment = {**os.environ, 'GOWORK': 'off', 'GOFLAGS': '', 'CGO_ENABLED': '0'}
    goos, goarch = subprocess.check_output(
        ['go', 'env', 'GOHOSTOS', 'GOHOSTARCH'], env=environment, cwd=SOURCE, text=True
    ).splitlines()
    environment.update(GOOS=goos, GOARCH=goarch)
    output = output_directory / ('decklab-mcp-gateway.exe' if goos == 'windows' else 'decklab-mcp-gateway')
    with tempfile.TemporaryDirectory(prefix='.gateway-', dir=output_directory) as staging:
        binary = Path(staging) / output.name
        subprocess.run(['go', 'build', '-trimpath', '-buildvcs=false', '-mod=readonly',
                        '-modfile=' + REGISTRY_MODULE_FILES[0], '-tags=' + REGISTRY_TAG,
                        '-o', str(binary), '.'],
                       env=environment, cwd=SOURCE, check=True)
        binary.replace(output)
    return output


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--output', type=Path, default=ROOT / 'build' / 'dev' / 'native', metavar='DIRECTORY')
    try:
        print(build_gateway(parser.parse_args().output))
    except subprocess.CalledProcessError as error:
        return error.returncode
    except OSError as error:
        parser.exit(1, f'{error}\n')
    return 0


if __name__ == '__main__':
    raise SystemExit(main())
