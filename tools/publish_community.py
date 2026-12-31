"""Promote the draft from this running tag job after verifying the uploaded files."""
from datetime import datetime, timezone
from io import BytesIO
import json
import os
from pathlib import Path
import subprocess

from tools import publish_release as release
from tools.release_inputs import __version__


def public_tag(url):
    # read_public_tag supplies only the two repository Git API paths.
    return BytesIO(json.dumps(release.github_metadata('api', url)).encode())


def promote(env, version, directory, notes):
    tag = 'v' + version
    commit = env['GITHUB_SHA']
    run_id = env['GITHUB_RUN_ID']
    if (env['GITHUB_REPOSITORY'] != release.REPO or env['GITHUB_REF'] != 'refs/tags/' + tag
            or env['GITHUB_EVENT_NAME'] != 'push' or not run_id.isdecimal()
            or commit != release.git('rev-parse', 'HEAD')):
        raise ValueError('Only the checked-out release tag can be published')
    base = 'repos/' + release.REPO
    run = release.github_metadata('api', base + '/actions/runs/' + run_id)
    if (run['path'] != '.github/workflows/release.yml' or str(run['id']) != run_id
            or run['head_sha'] != commit or run['head_branch'] != tag
            or run['event'] != 'push' or run['status'] != 'in_progress'):
        raise ValueError('Unexpected publication workflow')
    annotation = release.read_public_tag(version, commit, public_tag)
    draft = release.release_info(tag)
    if not draft or not draft['draft']:
        raise ValueError('Expected the draft created by this tag job')
    # The in-progress run's updated_at can predate its uploads.
    run['updated_at'] = datetime.now(timezone.utc).strftime('%Y-%m-%dT%H:%M:%SZ')
    assets, proof = release.verify_workflow_release(version, commit, notes, run, draft, annotation)
    expected = {row['name']: row for row in assets.values()}
    expected[release.CHECKSUM_MANIFEST] = release.release_file(directory / release.CHECKSUM_MANIFEST)
    release.checked_assets(directory, assets)
    release.verify_github_assets(draft, expected, proof)
    release.check_latest_version(version)
    # Address the original release by ID, including when the response is lost.
    subprocess.run(['gh', 'api', '--method', 'PATCH', base + '/releases/' + str(draft['id']),
                    '-F', 'draft=false', '-f', 'make_latest=true', '--silent'], check=False)
    formal = release.release_info(tag, draft['id'])
    if not formal or formal['draft']:
        raise ValueError('The original GitHub release is still unpublished')
    release.verify_github_assets(formal, expected, proof)
    print(formal['html_url'])


if __name__ == '__main__':
    promote(os.environ, __version__, Path('publish'),
            Path('release-notes.md').read_text(encoding='utf-8'))
