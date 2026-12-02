#!/usr/bin/env python3
"""Create an executor's built-in layout catalog from a verified local archive."""
import argparse
import base64
import gzip
import hashlib
import json
from pathlib import Path, PurePosixPath
import re
import tarfile


CHUNK_SIZE = 4 << 20
LAYOUT_NAME = 'partition_universal.json'
NOR_LAYOUT = re.compile(r'partition_(?:nor|[0-9]+[km])\.json', re.IGNORECASE)


def tar_members(decoded):
    layout = None
    files = {}
    nor_layouts = {}
    with tarfile.open(fileobj=decoded, mode='r|', bufsize=1 << 20) as bundle:
        for member in bundle:
            if not member.isfile():
                continue
            key = PurePosixPath(member.name).as_posix()
            if key in files:
                raise ValueError(f'duplicate archive member {key}')
            files[key] = member.size
            if key == LAYOUT_NAME:
                if not 0 < member.size <= 64 << 10:
                    raise ValueError('invalid partition table size')
                with bundle.extractfile(member) as entry:
                    layout = entry.read()
            elif NOR_LAYOUT.fullmatch(PurePosixPath(key).name) and 0 < member.size <= 64 << 10:
                with bundle.extractfile(member) as entry:
                    raw = entry.read()
                if json.loads(raw).get('format') == 'mtd':
                    nor_layouts[key] = raw
    return layout, nor_layouts, files


def layout_images(layout, files):
    if not layout:
        raise ValueError(f'archive has no {LAYOUT_NAME}')
    descriptor = json.loads(layout)
    if descriptor.get('format') != 'gpt':
        raise ValueError('expected a system GPT partition table')
    images = [part['image'] for part in descriptor['partitions'] if part.get('image') and not part.get('hidden')]
    if not images or len(set(images)) != len(images) or any(files.get(image, 0) <= 0 for image in images):
        raise ValueError('partition table requires unique, present system payloads')
    return images


def build_profile(archive, expected_sha256, name, family):
    if not re.fullmatch(r'[a-zA-Z0-9_.+-]+\.(?:tar\.gz|tgz|tar)', name):
        raise ValueError('expected an archive filename')
    if not re.fullmatch('[0-9a-f]{64}', expected_sha256):
        raise ValueError('expected a known lowercase SHA-256')
    with archive.open('rb') as source:
        archive_hash = hashlib.sha256()
        chunks = []
        while chunk := source.read(CHUNK_SIZE):
            archive_hash.update(chunk)
            chunks.append(hashlib.sha256(chunk).hexdigest())
        size = source.tell()
        if archive_hash.hexdigest() != expected_sha256:
            raise ValueError('archive digest differs from the approved SHA-256')
        source.seek(0)
        if name.endswith('.tar'):
            layout, nor_layouts, files = tar_members(source)
        else:
            with gzip.GzipFile(fileobj=source) as decoded:
                layout, nor_layouts, files = tar_members(decoded)
    images = set(layout_images(layout, files))
    for path, raw in nor_layouts.items():
        parent = PurePosixPath(path).parent
        payloads = {str(parent / part['image']) for part in json.loads(raw)['partitions'] if part.get('image')}
        if not payloads or any(files.get(member, 0) <= 0 for member in payloads):
            raise ValueError(f'NOR partition table references a missing payload: {path}')
        images.update(payloads)
    return {'name': name, 'family': family, 'archive_sha256': expected_sha256, 'archive_size': size,
            'chunk_sha256': chunks, 'layout': base64.b64encode(layout).decode('ascii'),
            'nor_layouts': {path: base64.b64encode(raw).decode('ascii') for path, raw in nor_layouts.items()},
            'payload_sizes': {image: files[image] for image in sorted(images)}}


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('archive', type=Path)
    parser.add_argument('--sha256', required=True, help='SHA-256 from the approved release record')
    parser.add_argument('--family', choices=('debian', 'bianbu', 'buildroot'), required=True)
    parser.add_argument('--name', help='Published archive filename if the local copy was renamed')
    parser.add_argument('--output', type=Path, required=True)
    args = parser.parse_args()
    try:
        profile = build_profile(args.archive, args.sha256, args.name or args.archive.name, args.family)
        args.output.write_text(json.dumps([profile], ensure_ascii=True, indent=2) + '\n', encoding='utf-8')
    except (OSError, ValueError, KeyError, tarfile.TarError) as error:
        parser.exit(1, f'{error}\n')


if __name__ == '__main__':
    main()
