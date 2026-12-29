"""Fast-forward the optional release mirror from a verified publication receipt."""
import argparse
from concurrent.futures import ThreadPoolExecutor
import json
from pathlib import Path
import re
import subprocess
import sys

ROOT = Path(__file__).resolve().parents[1]
MAIN = 'refs/heads/main'


def git(*args, missing_ok=False):
    # Keep connection details out of the public receipt and exception text.
    result = subprocess.run(['git', *args], cwd=ROOT, capture_output=True, text=True)
    if result.returncode and not (missing_ok and result.returncode == 1):
        raise ValueError(f'Failed to check release mirror ({args[0]})')
    return result.stdout.strip()


def configured_remote():
    remote = git('config', '--local', '--get-all', 'decklab.releaseMirror', missing_ok=True)
    if not remote:
        return None
    if (remote == 'github' or not re.fullmatch(r'[A-Za-z0-9][A-Za-z0-9._-]*', remote)
            or remote not in git('remote').splitlines()):
        raise ValueError('Set decklab.releaseMirror to a configured secondary remote')
    urls = git('remote', 'get-url', '--all', remote).splitlines()
    if len(urls) != 1 or urls != git('remote', 'get-url', '--push', '--all', remote).splitlines():
        raise ValueError('The release mirror needs a single matching fetch and push URL')
    if git('config', '--bool', '--get', f'remote.{remote}.mirror', missing_ok=True) == 'true':
        raise ValueError('Cannot use a remote configured to mirror all refs')
    return remote


def refs(remote, tag):
    rows = git('ls-remote', remote, MAIN, tag, tag + '^{}')
    return {name: sha for sha, name in (row.split('\t') for row in rows.splitlines())}


def sync_release(receipt, *, required=False):
    remote = configured_remote()
    if not remote:
        if required:
            raise ValueError('Configure decklab.releaseMirror in this checkout first')
        return None
    audit = receipt.get('readback', receipt)
    version = audit.get('version', '')
    commit = audit.get('paired_candidate', {}).get('public_commit', '')
    proof = audit.get('channels', {}).get('community', {}).get('public_tag', {})
    annotation = proof.get('tag_object', '')
    if (audit.get('result') != 'both_current' or receipt.get('result') != 'both_current'
            or ('readback' in receipt and (receipt.get('version') != version or receipt.get('commit') != commit))
            or proof.get('status') != 'verified'
            or not re.fullmatch(r'[0-9]+\.[0-9]+\.[0-9]+', version) or proof.get('tag') != 'v' + version
            or not re.fullmatch('[a-f0-9]{40}', commit) or not re.fullmatch('[a-f0-9]{40}', annotation)
            or proof.get('commit') != commit or proof.get('expected_commit') != commit):
        raise ValueError('Expected a verified publication receipt and annotated tag')
    tag = 'refs/tags/v' + version
    expected = {MAIN: commit, tag: annotation, tag + '^{}': commit}
    if (git('rev-parse', tag) != annotation or git('cat-file', '-t', tag) != 'tag'
            or git('rev-parse', tag + '^{}') != commit):
        raise ValueError('Fetch the matching annotated release tag before syncing')
    with ThreadPoolExecutor(max_workers=1) as pool:
        upstream = pool.submit(refs, 'github', tag)
        current = refs(remote, tag)
        public = upstream.result()
    if public.get(tag) != annotation or public.get(tag + '^{}') != commit or MAIN not in public:
        raise ValueError('Published tag differs from the verified release')
    git('merge-base', '--is-ancestor', commit, public[MAIN])
    if current == expected:
        return {'status': 'current', 'commit': commit, 'tag_object': annotation}
    if tag in current and current[tag] != annotation:
        raise ValueError('The mirror already has a different tag. No refs were changed.')
    if MAIN in current:
        git('merge-base', '--is-ancestor', current[MAIN], commit)
    # Pin both objects. Do not copy later commits, other tags or any configured push refspecs.
    push = subprocess.run(['git', '-c', 'push.followTags=false', 'push', '--atomic', remote,
                           f'{commit}:{MAIN}', f'{annotation}:{tag}'], cwd=ROOT, capture_output=True)
    # Even a failed transport can leave a completed transaction on the server.
    if refs(remote, tag) != expected:
        raise ValueError(f'Release mirror readback did not match (push status {push.returncode})')
    return {'status': 'updated' if not push.returncode else 'confirmed_after_error',
            'commit': commit, 'tag_object': annotation}


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('receipt', type=Path, help='publish_release.py or check_published_editions.py JSON receipt')
    args = parser.parse_args()
    try:
        report = json.loads(args.receipt.read_bytes())
        print(json.dumps(sync_release(report, required=True)))
    except (AttributeError, OSError, TypeError, ValueError) as exc:
        sys.exit(str(exc))
