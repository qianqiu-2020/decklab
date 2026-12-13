#!/usr/bin/env python3
"""Check installed loader materials with the offline native image-plan fixture."""
import argparse
import json
import os
from pathlib import Path
import subprocess
import sys

ROOT = Path(__file__).resolve().parents[1]
if __package__ is None:
    sys.path.insert(0, str(ROOT))
from tools.build_native_gateway import REGISTRY_MODULE_FILES, REGISTRY_TAG, SOURCE


def check(executor, manifest, package=None, running=False):
    if running and not package:
        raise ValueError('--running requires --nor-package')
    env = dict(os.environ, GOWORK='off',
               DECKLAB_TEST_FLASH_EXECUTOR=str(executor.resolve(strict=True)),
               DECKLAB_TEST_RAM_MANIFEST=str(manifest.resolve(strict=True)),
               DECKLAB_TEST_NOR_PACKAGE=str(package.resolve(strict=True)) if package else '',
               DECKLAB_TEST_LOADER_RUNNING='1' if running else '0')
    result = subprocess.run(['go', 'test', '-mod=readonly', '-modfile=' + REGISTRY_MODULE_FILES[0],
                             '-tags=' + REGISTRY_TAG, '-count=1', '-v', '-run=^TestOfflinePreparedLoaders$',
                             './internal/stationcore'], cwd=SOURCE, env=env, stdin=subprocess.DEVNULL,
                            stdout=subprocess.PIPE, text=True)
    reports = [json.loads(line.partition('offline-loader-report ')[2])
               for line in result.stdout.splitlines() if 'offline-loader-report ' in line]
    if result.returncode or len(reports) != 1 or reports[0].get('ok') is not True:
        raise ValueError('native loader fixture failed or was skipped')
    return reports[0]


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--executor', type=Path, required=True)
    parser.add_argument('--manifest', type=Path, required=True)
    parser.add_argument('--nor-package', type=Path)
    parser.add_argument('--running', action='store_true')
    args = parser.parse_args()
    if not sys.platform.startswith('linux'):
        parser.error('the offline fixture requires Linux')
    try:
        print(json.dumps(check(args.executor, args.manifest, args.nor_package, args.running), indent=2))
    except (OSError, ValueError) as error:
        parser.exit(1, f'Offline validation failed: {error}\n')


if __name__ == '__main__':
    main()
