#!/usr/bin/env python3
"""Identify the preceding formal community installer for this checkout."""
import re
from pathlib import Path
import sys

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT))
from tools.check_published_editions import read_metadata
from tools.release_inputs import __version__, updates
from tools.release_notes import RELEASE_HEADING


def previous_installer(changelog, version, opener):
    # The checked-out version may already be published on reruns. Never use a
    # rolling latest URL, a draft, or an installer of the same version.
    versions = [match[1] for heading in re.findall(r'^## (.+)$', changelog, re.MULTILINE)
                if (match := RELEASE_HEADING.fullmatch(heading))]
    if (len(versions) < 2 or versions[0] != version
            or updates.version_key(versions[1]) >= updates.version_key(version)):
        raise ValueError('Expected the current and preceding release headings')
    previous = versions[1]
    endpoint = updates.LATEST.rsplit('/', 1)[0] + '/tags/v' + previous
    release = read_metadata(endpoint, opener)
    if (not isinstance(release, dict) or release.get('draft') is not False
            or release.get('prerelease') is not False or release.get('tag_name') != 'v' + previous):
        raise ValueError(f'Cannot confirm the v{previous} community upgrade baseline')
    installer = updates.release_package(release, previous, None, 'windows')
    if not installer:
        raise ValueError(f'Cannot confirm the v{previous} Windows installer')
    return previous, installer['sha256']


if __name__ == '__main__':
    version, digest = previous_installer((ROOT / 'CHANGELOG.md').read_text(encoding='utf-8'),
                                         __version__, updates.open_github)
    print(f'version={version}')
    print(f'sha256={digest}')
