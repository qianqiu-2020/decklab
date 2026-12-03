"""Reclaim inactive image workspaces under the Go registry's ownership fence."""
import json
from pathlib import Path
import re
import shutil
import time

from .image_workspaces import origin_path
from .tasks import RegistryUnavailable, TASK_ID, TaskError


_IMAGE = re.compile(r'[0-9a-f]{64}')


def _snapshot(owner, sha='', consume=None):
    def validate(reply):
        result = reply.get('image_prepare')
        cache = result.get('cache') if isinstance(result, dict) else None
        if not isinstance(cache, dict) or any(type(cache.get(field)) is not bool
                                              for field in ('blocked', 'referenced')):
            raise RegistryUnavailable()
        for field, rule in (('digests', _IMAGE.fullmatch), ('directories', TASK_ID.fullmatch),
                            ('workspaces', bool)):
            values = cache.get(field)
            if not isinstance(values, list) or any(not isinstance(value, str) or not rule(value) for value in values):
                raise RegistryUnavailable()
        return cache if consume is None else consume(cache)

    return owner._call('image-prepare', {'action': 'cache', 'actor': 'system', 'cache_digest': sha}, consume=validate)


def _directory_source(artifacts, artifact_id):
    sidecar = origin_path(artifacts._path(artifact_id, '.bin'))
    try:
        if sidecar.is_symlink():
            raise ValueError
        try:
            size = sidecar.stat().st_size
        except FileNotFoundError:
            return False  # The upload name alone does not identify a directory source.
        if size > 8 * 1024 ** 2:
            raise ValueError
        source = Path(json.loads(sidecar.read_bytes())['directory'])
        if not source.is_absolute():
            raise ValueError
        return source.resolve()
    except (OSError, KeyError, ValueError, TypeError, RuntimeError):
        # An unverified origin may still refer to this cache.
        return None


def _managed_cache_directory(path):
    if path.resolve() != path or path.is_symlink() or not path.is_dir():
        raise TaskError('flash image cache directory changed', 503)


def purge_detached_images(executor, reclaim_bytes):
    retired = executor.root / 'images' / '.evicted'
    # Preserve bounded quota accounting after a collector restart or rollback.
    if not retired.exists() and not retired.is_symlink():
        return 0, 0
    _managed_cache_directory(retired)
    removed = reclaimed = 0
    for leftover in retired.iterdir():
        if not _IMAGE.fullmatch(leftover.name):
            raise TaskError('unexpected entry in detached flash image cache', 503)
        _managed_cache_directory(leftover)
        size = executor._cache_size(leftover) if reclaim_bytes else 0
        shutil.rmtree(leftover)
        removed += 1
        reclaimed += size
    return removed, reclaimed


def expire_images(manager, owner, image_sha256, reclaim_bytes):
    executor = manager.flash_executor
    images = executor.root / 'images'
    if not images.exists() and not images.is_symlink():
        return 0
    with manager._flash_plans_lock:
        _managed_cache_directory(images)
        retired = images / '.evicted'
        removed, reclaimed = purge_detached_images(executor, reclaim_bytes)
        if reclaim_bytes and reclaimed >= reclaim_bytes:
            return reclaimed
        initial = _snapshot(owner, image_sha256 or '')
        if initial['blocked']:
            return reclaimed if reclaim_bytes else removed
        origins = {key: _directory_source(manager.artifacts, key) for key in initial['directories']}
        cutoff = time.time() - manager.artifacts.policy.ready_seconds
        candidates = []
        for image in images.iterdir():
            if not _IMAGE.fullmatch(image.name):
                continue
            try:
                modified = image.lstat().st_mtime
            except FileNotFoundError:
                continue
            requested = image.name == image_sha256
            if requested and initial['referenced'] and not reclaim_bytes:
                continue
            if reclaim_bytes or requested or modified < cutoff:
                candidates.append((modified, image))
        for _, image in sorted(candidates):
            def detach(target):
                def if_unreferenced(current):
                    if current['blocked'] or target.name in current['digests']:
                        return False
                    if not reclaim_bytes:
                        if target.name == image_sha256:
                            if current['referenced']:
                                return False
                        elif target.lstat().st_mtime >= cutoff:
                            return False
                    for artifact_id in current['directories']:
                        origin = origins.get(artifact_id)
                        if origin is None or (origin is not False and
                                (origin.is_relative_to(target) or target.is_relative_to(origin))):
                            return False
                    if any(Path(path).is_relative_to(target) for path in current['workspaces']):
                        return False
                    retired.mkdir(mode=0o700, exist_ok=True)
                    _managed_cache_directory(retired)
                    _managed_cache_directory(target)
                    target.rename(retired / target.name)
                    return True

                return _snapshot(owner, image_sha256 or '', if_unreferenced)

            if not executor.cleanup_image(image, detach=detach):
                continue
            detached = retired / image.name
            size = executor._cache_size(detached) if reclaim_bytes else 0
            shutil.rmtree(detached)
            removed += 1
            reclaimed += size
            if reclaim_bytes and reclaimed >= reclaim_bytes:
                break
        return reclaimed if reclaim_bytes else removed
