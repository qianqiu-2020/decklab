#!/usr/bin/env python3
"""Check a release tag and its changelog before starting a package build."""
import argparse
from pathlib import Path
import re
import sys

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
from tools.release_inputs.updates import PROJECT
from tools.release_inputs.version import __version__
from tools.release_notes import RELEASE_HEADING, ROOT, extract


def validate_notes(text, version):
    extract(text, version)
    headings = re.findall(r'^## (.+)$', text, re.MULTILINE)
    release = RELEASE_HEADING.fullmatch(headings[1]) if len(headings) > 1 else None
    if not release or headings[0] != '[Unreleased]' or release[1] != version:
        raise ValueError(f'expected [{version}] immediately after [Unreleased]')
    previous = RELEASE_HEADING.fullmatch(headings[2]) if len(headings) > 2 else None
    if not previous:
        raise ValueError('missing preceding release for comparison')
    for label, comparison in (('Unreleased', f'v{version}...HEAD'),
                              (version, f'v{previous[1]}...v{version}')):
        expected = f'{PROJECT}/compare/{comparison}'
        links = re.findall(rf'^\[{re.escape(label)}\]:[ \t]*(.*)$', text, re.MULTILINE)
        if [link.strip() for link in links] != [expected]:
            raise ValueError(f'expected one changelog link [{label}]: {expected}')


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('tag')
    args = parser.parse_args()
    expected = 'v' + __version__
    if args.tag != expected:
        parser.error('tag must match package version: ' + expected)
    try:
        validate_notes((ROOT / 'CHANGELOG.md').read_text(encoding='utf-8'), __version__)
    except (OSError, ValueError) as error:
        parser.error(str(error))
    print('Validated release ' + args.tag)


if __name__ == '__main__':
    main()
