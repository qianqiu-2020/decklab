"""Reclaim inactive image workspaces under the Go registry's ownership fence."""
import json
import os
from pathlib import Path
import re
import shutil
import stat
import time

from .image_workspaces import origin_path
from .tasks import RegistryUnavailable, TASK_ID, TaskError


_IMAGE = re.compile(r'[0-9a-f]{64}')
_PLAN = re.compile(r'plan-[A-Za-z0-9_-]{8}')


def _snapshot(owner, sha='', consume=None, *, workspace=None):
    def validate(reply):
        result = reply.get('image_prepare')
        cache = result.get('cache') if isinstance(result, dict) else None
        if not isinstance(cache, dict) or any(type(cache.get(field)) is not bool
                                              for field in ('blocked', 'referenced')):
            raise RegistryUnavailable()
        if workspace is not None and type(cache.get('plan_expired')) is not bool:
            raise RegistryUnavailable()
        for field, rule in (('digests', _IMAGE.fullmatch), ('directories', TASK_ID.fullmatch),
                            ('workspaces', bool)):
            values = cache.get(field)
            if not isinstance(values, list) or any(not isinstance(value, str) or not rule(value) for value in values):
                raise RegistryUnavailable()
        return cache if consume is None else consume(cache)

    fields = {'action': 'cache', 'actor': 'system', 'cache_digest': sha}
    if workspace is not None:
        fields['workspace'] = str(workspace)
    return owner._call('image-prepare', fields, consume=validate)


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
    info = path.lstat()
    if (not stat.S_ISDIR(info.st_mode) or getattr(info, 'st_file_attributes', 0)
            & stat.FILE_ATTRIBUTE_REPARSE_POINT or path.resolve() != path):
        raise TaskError('flash cache directory changed', 503)


def purge_detached_cache(executor, reclaim_bytes):
    """Finish reclaimed work from either the Go or legacy Python collector."""
    removed = reclaimed = 0
    for name, pattern in (('cache', _PLAN), ('images', _IMAGE)):
        retired = executor.root / name / '.evicted'
        if not os.path.lexists(retired):
            continue
        _managed_cache_directory(retired)
        for leftover in retired.iterdir():
            if not pattern.fullmatch(leftover.name):
                raise TaskError('unexpected entry in detached flash cache', 503)
            _managed_cache_directory(leftover)
            size = executor._cache_size(leftover) if reclaim_bytes else 0
            shutil.rmtree(leftover)
            removed += 1
            reclaimed += size
    return removed, reclaimed


def _cache_candidates(directory, pattern, requested, reclaim_bytes, cutoff):
    candidates = []
    for entry in directory.iterdir():
        if not pattern.fullmatch(entry.name):
            continue
        try:
            modified = entry.lstat().st_mtime
        except FileNotFoundError:
            continue
        if cutoff is None or reclaim_bytes or entry.name == requested or modified < cutoff:
            candidates.append((modified, entry))
    return sorted(candidates)


def _used_as_source(target, snapshot, origins):
    for artifact_id in snapshot['directories']:
        origin = origins.get(artifact_id)
        if origin is None or (origin is not False and
                (origin.is_relative_to(target) or target.is_relative_to(origin))):
            return True
    return any(workspace.is_relative_to(target) or target.is_relative_to(workspace)
               for workspace in map(Path, snapshot['workspaces']))


def expire_images(manager, owner, image_sha256, reclaim_bytes):
    executor = manager.flash_executor
    caches = [root for root in (executor.root / 'cache', executor.root / 'images') if os.path.lexists(root)]
    if not caches:
        return 0
    with manager._flash_plans_lock:
        for root in caches:
            _managed_cache_directory(root)
        removed, reclaimed = purge_detached_cache(executor, reclaim_bytes)
        if reclaim_bytes and reclaimed >= reclaim_bytes:
            return reclaimed
        initial = _snapshot(owner, image_sha256 or '')
        if initial['blocked']:
            return reclaimed if reclaim_bytes else removed
        origins = {key: _directory_source(manager.artifacts, key) for key in initial['directories']}
        image_cutoff = time.time() - manager.artifacts.policy.ready_seconds
        for root in caches:
            plan_cache = root.name == 'cache'
            retired = root / '.evicted'
            cleanup = executor.cleanup_plan if plan_cache else executor.cleanup_image
            cutoff = None if plan_cache else image_cutoff
            pattern = _PLAN if plan_cache else _IMAGE

            def detach(target):
                def if_unreferenced(current):
                    if current['blocked'] or _used_as_source(target, current, origins):
                        return False
                    if plan_cache:
                        if not current['plan_expired']:
                            return False
                    elif target.name in current['digests']:
                        return False
                    elif not reclaim_bytes:
                        if target.name == image_sha256:
                            if current['referenced']:
                                return False
                        elif target.lstat().st_mtime >= image_cutoff:
                            return False
                    retired.mkdir(mode=0o700, exist_ok=True)
                    _managed_cache_directory(retired)
                    _managed_cache_directory(target)
                    target.rename(retired / target.name)
                    return True

                return _snapshot(owner, image_sha256 or '', if_unreferenced,
                                 workspace=target if plan_cache else None)

            for _, candidate in _cache_candidates(root, pattern, image_sha256, reclaim_bytes, cutoff):
                if candidate.name == image_sha256 and initial['referenced'] and not reclaim_bytes:
                    continue
                if not cleanup(candidate, detach=detach):
                    continue
                detached = retired / candidate.name
                size = executor._cache_size(detached) if reclaim_bytes else 0
                shutil.rmtree(detached)
                removed += 1
                reclaimed += size
                if reclaim_bytes and reclaimed >= reclaim_bytes:
                    return reclaimed
        return reclaimed if reclaim_bytes else removed
