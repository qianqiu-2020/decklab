#!/usr/bin/env python3
"""Prepare a RAM boot directory using the Linux or Apple silicon DeckLab gateway."""
import argparse
import json
from pathlib import Path
import platform
import subprocess
import sys
import tempfile


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('image', type=Path)
    parser.add_argument('--board-model', required=True)
    parser.add_argument('--ram-bytes', type=int, required=True)
    parser.add_argument('--output', type=Path, required=True)
    parser.add_argument('--gateway', type=Path, help='use a packaged gateway and its adjacent RAM boot assets')
    parser.add_argument('--expected-sha256', help=argparse.SUPPRESS)
    parser.add_argument('--task-result', action='store_true', help=argparse.SUPPRESS)
    args = parser.parse_args()
    if not (sys.platform.startswith('linux') or (sys.platform == 'darwin' and platform.machine() == 'arm64')):
        parser.error('RAM payload preparation requires Linux or an Apple silicon Mac')
    root = Path(__file__).resolve().parents[1]
    try:
        with tempfile.TemporaryDirectory(prefix='ramboot-cli-') as stage:
            if args.gateway:
                gateway = args.gateway.resolve(strict=True)
                assets = gateway.parent
            else:
                sys.path.insert(0, str(root))
                from tools.dev_go import build_gateway
                gateway = build_gateway(stage)
                assets = root
            command = [gateway, 'prepare-ramboot', '--board-model', args.board_model, '--ram-bytes',
                       str(args.ram_bytes), '--output', args.output, '--assets', assets]
            if args.expected_sha256 is not None:
                command.extend(['--expected-sha256', args.expected_sha256])
            result = subprocess.run([*command, '--', args.image], stdin=subprocess.DEVNULL,
                                    stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True)
            if result.returncode:
                raise ValueError(result.stderr.strip() or 'native builder failed')
            receipt = json.loads(result.stdout)
            if not isinstance(receipt, dict) or not receipt.get('files'):
                raise ValueError('missing native RAM payload receipt')
    except (ValueError, OSError, subprocess.CalledProcessError) as error:
        if args.task_result:
            print(json.dumps({'error': str(error)[:2000]}))
        else:
            print(f'RAM boot preparation failed: {error}', file=sys.stderr)
        return 1
    print(json.dumps(receipt, indent=2))
    return 0


if __name__ == '__main__':
    sys.exit(main())
