"""Controller-side image inputs and editable copies."""
from contextlib import nullcontext
import hashlib
import json
import os
from pathlib import Path
import re
import secrets
import shutil
import stat
import tempfile
import time

from .request_client import request_client_id
from .archive_io import open_archive
from .collaboration import BOARD_IMAGE_WORKSPACE_ACTIONS
from .flash_runner import _json
from .results import response
from .tasks import RegistryUnavailable, TaskError

MAX_MEMBERS = 32768
IMAGE_ARCHIVES = ('.tar.gz', '.tgz', '.tar', '.zip')


def origin_path(artifact_path):
    return Path(artifact_path).with_suffix('.directory.json')


def public_directory_info(artifact_path):
    sidecar = origin_path(artifact_path)
    try:
        if not sidecar.exists():
            return {}
        if sidecar.is_symlink() or sidecar.stat().st_size > 8 * 1024 ** 2:
            return {'directory':True}
        document = _json(sidecar.read_bytes())
        sizes = [item['size'] for item in document['files']]
        if any(type(value) is not int or value < 0 for value in sizes):
            return {'directory':True}
        return {'directory':True, 'directory_bytes':sum(sizes)}
    except (OSError, ValueError, KeyError, TypeError):
        return {'directory':True}


def members(root, check=None):
    if not isinstance(root, (str, Path)) or not str(root).strip() or not Path(root).is_absolute():
        raise TaskError('请选择控制机上的绝对目录', 400)
    root = Path(root).absolute()
    if root.resolve(strict=True) != root or not root.is_dir():
        raise TaskError('目录不存在或包含符号链接', 409)
    root = root.resolve(strict=True)
    result = []
    for parent, directories, files in os.walk(root, followlinks=False):
        if check:
            check()
        for name in directories + files:
            path = Path(parent) / name
            info = path.lstat()
            if not (stat.S_ISREG(info.st_mode) or stat.S_ISDIR(info.st_mode)):
                raise TaskError('镜像目录只能包含普通文件和目录', 409)
            if stat.S_ISREG(info.st_mode):
                result.append({'name': path.relative_to(root).as_posix(), 'size': info.st_size,
                               'modified_ns': info.st_mtime_ns})
                if len(result) > MAX_MEMBERS:
                    raise TaskError('镜像目录文件过多', 413)
    return root, sorted(result, key=lambda item: item['name'])


def sparse_copy(source, target, check=lambda: None, on_progress=None):
    target.parent.mkdir(parents=True, exist_ok=True)
    with open_archive(source) as incoming, target.open('xb') as outgoing:
        # CoW keeps reviewed cache bytes separate from editable files. Fall back
        # to sparse copying on Windows and filesystems without clone support.
        if os.name == 'posix':
            try:
                import fcntl
                fcntl.ioctl(outgoing.fileno(), 0x40049409, incoming.fileno())
                if on_progress: on_progress(os.fstat(incoming.fileno()).st_size)
                return
            except OSError:
                outgoing.seek(0)
                outgoing.truncate()
        before = os.fstat(incoming.fileno())
        count = 0
        while True:
            check()
            data = incoming.read(1024 * 1024)
            if not data:
                break
            count += len(data)
            if on_progress: on_progress(count)
            if data.count(0) == len(data):
                outgoing.seek(len(data), 1)
            else:
                outgoing.write(data)
        outgoing.truncate(count)
        after = os.fstat(incoming.fileno())
        if before.st_size != count or before.st_size != after.st_size or before.st_mtime_ns != after.st_mtime_ns:
            raise TaskError('源文件在建立工作副本时已变化', 409)


class ImageWorkspaces:
    def __init__(self, manager):
        self.manager = manager

    def register(self, directory, name=None, table_choice=None, *, context=None, importing=False,
                 actor='web', serial=''):
        from .flash_tasks import _services
        from .image_preparation import for_manager
        _services(self.manager)
        with self.manager._flash_plans_lock:
            artifact = self._seal_directory(directory, name, table_choice, context, importing, actor, serial)
        try:
            task = for_manager(self.manager).after_upload(artifact, actor)
            return {'artifact': artifact, 'preparation_task': task}
        except RegistryUnavailable:
            raise
        except BaseException:
            # Keep any started job's source; otherwise remove incomplete input.
            if context is None and self.manager.artifacts.get(artifact['id'])['state'] != 'claimed':
                self.manager.artifacts.remove(artifact['id'])
            raise

    def _seal_directory(self, directory, name, table_choice, context, importing, actor='web', serial=''):
        check = context.check if context else None
        if check:
            check()
        root, files = members(directory, check)
        if not any(Path(item['name']).name == 'fastboot.yaml' for item in files):
            raise TaskError('镜像目录缺少 fastboot.yaml', 409)
        if sum(item['size'] for item in files) > 32 * 1024 ** 3:
            raise TaskError('镜像目录超过展开容量限制', 413)
        # This small sealed descriptor identifies a directory revision. Only its
        # server-created sidecar enables prepare-directory; uploaded JSON cannot.
        document = {'version': 1, 'directory': str(root), 'files': files}
        if table_choice:
            document['table_choice'] = table_choice
        data = json.dumps(document, sort_keys=True, separators=(',', ':')).encode()
        if len(data) > 8 * 1024 ** 2:
            raise TaskError('目录清单过大', 413)
        artifacts = self.manager.artifacts
        task_id = context.id if context else None
        artifact = artifacts.create('upload', (name or root.name)[:220] + '.directory', len(data), actor, serial, task_id)
        artifact_id = artifact['id']
        try:
            if importing:
                if self.manager.tasks.registry_owner is not None:
                    context.store.bind_import_output(task_id, artifact_id)
                artifacts._update(artifact_id, state='writing')
            elif context is not None:
                context.store.bind_workspace_output(task_id, artifact_id)
            for offset in range(0, len(data), 1024 ** 2):
                if check:
                    check()
                artifacts.append(artifact_id, offset, data[offset:offset + 1024 ** 2], actor, serial, task_id)
            sidecar = origin_path(artifacts._path(artifact_id, '.bin'))
            fd = os.open(sidecar, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
            with os.fdopen(fd, 'w') as stream:
                json.dump(document, stream)
                stream.flush()
                os.fsync(stream.fileno())
            if importing:
                artifact = artifacts.finish_import(artifact_id, task_id, check=check)
            else:
                artifact = artifacts.seal(artifact_id, actor, serial, task_id=task_id, check=check)
        except RegistryUnavailable:
            raise
        except BaseException:
            if importing:
                artifacts.fail(artifact_id, task_id)
            elif context is None:
                artifacts.remove(artifact_id)
            else:
                context.store.discard_workspace_output(task_id, artifact_id)
                artifacts._unlink(artifact_id)
            raise
        artifact['directory'] = True
        artifact['directory_bytes'] = sum(item['size'] for item in files)
        return artifact

    def import_digest(self, path, name=None, *, archive_only=False):
        data = {'operation': 'controller-image-import', 'path': str(path)}
        if name:
            data['name'] = name
        if archive_only:
            data['archive_only'] = True
        return self.manager.tasks.store.request_digest(data)

    def find_import(self, request_id, digest):
        from .native_image_preparation import image_preparation
        runtime = self.manager.tasks
        owner = runtime.registry_owner
        if owner is not None:
            return image_preparation(owner, 'match-import', 'web', request_id=request_id,
                                     input_digest=digest).get('task_id')
        return runtime.store.find_request('web', request_id, digest)

    def import_image(self, path, payload, digest):
        runtime = self.manager.tasks
        owner = runtime.registry_owner
        request_id = payload.get('request_id')
        if request_id is None and owner is not None:
            request_id = 'image-import-' + secrets.token_hex(12)
        client_id = request_client_id(payload)
        if payload.get('action') == 'import' and path.is_dir():
            def run(context):
                context.progress(0, 0, 'importing-image')
                return self.register(str(path), payload.get('name'), context=context, importing=True)
        else:
            run = self._archive_import(path, owner, client_id)
        return runtime.start('image-prepare', 'web', client_id,
            [{'serial':'', 'connection_id':'image-import'}], run,
            request_id=request_id, input_digest=digest, tracks_outcome=owner is not None)

    def _archive_import(self, path, owner, client_id):
        from .image_preparation import for_manager
        if not path.name.lower().endswith(IMAGE_ARCHIVES) or path.resolve(strict=True) != path:
            raise TaskError('请选择控制机上的普通镜像包（tar.gz、tgz、tar 或 zip）', 400)
        initial = path.lstat()
        if not stat.S_ISREG(initial.st_mode) or not initial.st_size:
            raise TaskError('镜像包为空或不是普通文件', 400)
        artifacts = self.manager.artifacts

        def identity(info):
            return info.st_dev, info.st_ino, info.st_size, info.st_mtime_ns, info.st_ctime_ns

        def run(context):
            artifact_id = None
            try:
                context.check()
                if path.resolve(strict=True) != path:
                    raise TaskError('控制机镜像包已变化', 409)
                with open_archive(path) as source:
                    if identity(os.fstat(source.fileno())) != identity(initial):
                        raise TaskError('控制机镜像包已变化', 409)
                    total = initial.st_size
                    artifact = artifacts.create('upload', path.name, total, 'web', '', context.id)
                    artifact_id = artifact['id']
                    if owner is not None:
                        context.store.bind_import_output(context.id, artifact_id)
                    artifacts._update(artifact_id, state='writing')
                    offset = 0
                    context.progress(0, total, 'importing-image')
                    while offset < total:
                        context.check()
                        chunk = source.read(min(1024 ** 2, total - offset))
                        if not chunk:
                            raise TaskError('控制机镜像包已变化', 409)
                        artifacts.append(artifact_id, offset, chunk, task_id=context.id)
                        offset += len(chunk)
                        context.progress(offset, total, 'importing-image')
                    if identity(os.fstat(source.fileno())) != identity(initial):
                        raise TaskError('控制机镜像包已变化', 409)
                artifact = artifacts.finish_import(artifact_id, context.id, check=context.check)
            except RegistryUnavailable:
                raise
            except BaseException:
                if artifact_id is not None:
                    artifacts.fail(artifact_id, context.id)
                raise
            prepared = for_manager(self.manager).after_upload(artifact, 'web', client_id)
            return {'artifact': artifact, 'preparation_task': prepared}

        return run

    def locate(self, artifact_id, actor='web', serial=None):
        from .flash_tasks import _services
        row = self.manager.artifacts.get(artifact_id, actor, serial)
        if actor != 'web' and (row['direction'] != 'upload' or row['state'] not in ('ready', 'claimed')):
            raise TaskError('请先上传并准备镜像', 409)
        _, executor = _services(self.manager)
        sidecar = origin_path(self.manager.artifacts._path(artifact_id, '.bin'))
        if sidecar.exists():
            if sidecar.is_symlink() or sidecar.stat().st_size > 8 * 1024 ** 2:
                raise TaskError('镜像目录来源记录无效', 409)
            document = _json(sidecar.read_bytes())
            root, files = members(document['directory'])
            return row, executor, root, files, True
        workspace = executor.image_workspace(row)
        receipt = workspace / ('prepared-' + row['sha256'] + '.json')
        if receipt.is_symlink() or receipt.stat().st_size > 16 * 1024 ** 2:
            raise TaskError('镜像尚未准备或准备记录已变化', 409)
        document = _json(receipt.read_bytes())
        root = Path(document['root_path'])
        if not root.is_relative_to(workspace) or root.resolve(strict=True) != root:
            raise TaskError('镜像工作目录已变化', 409)
        root, files = members(root)
        return row, executor, root, files, False

    @staticmethod
    def selected(root, relative):
        if not isinstance(relative, str) or not relative or '\\' in relative:
            raise TaskError('invalid image member')
        part = Path(relative)
        if part.is_absolute() or any(value in ('.', '..') for value in part.parts):
            raise TaskError('invalid image member')
        path = root / part
        if path.resolve(strict=True) != path or not path.is_file():
            raise TaskError('镜像文件不存在或已变化', 409)
        return path

    def request(self, payload, actor='web'):
        try:
            if not isinstance(payload, dict) or set(payload) - {
                    'action', 'id', 'directory', 'name', 'size', 'path', 'text', 'replacement_id',
                    'table_id', 'table', 'revision', 'actor', 'client_id', 'request_id', 'lookup_only',
                    'archive_only', 'serial'}:
                raise TaskError('invalid image workspace request')
            action = payload.get('action', 'list')
            if not isinstance(action, str):
                raise TaskError('invalid image workspace action')
            scoped = actor != 'web'
            serial = payload.get('serial') if scoped else None
            if scoped and (not isinstance(serial, str) or not serial or action not in BOARD_IMAGE_WORKSPACE_ACTIONS):
                raise TaskError('单板维护者只能访问自己为授权板卡准备的镜像', 403)
            if 'archive_only' in payload and action != 'import-status':
                raise TaskError('archive_only applies to import-status')
            if not isinstance(payload.get('text', ''), str):
                raise TaskError('无效的文本文件内容', 400)
            runtime = self.manager.tasks
            owner = runtime.registry_owner
            request_id = payload.get('request_id')
            lookup_only = payload.get('lookup_only', False)
            edits = ('save', 'replace', 'fork', 'select-table')
            if scoped and action in ('read', 'save', 'replace', 'fork') and not payload.get('revision'):
                raise TaskError('请先刷新镜像工作目录，取得当前版本', 409)
            if type(lookup_only) is not bool or lookup_only and (not request_id or action not in edits):
                raise TaskError('invalid image workspace lookup')
            digest = None
            if action in edits:
                if owner is not None or request_id:
                    digest = runtime.store.request_digest({**{key: value for key, value in payload.items() if key not in ('text', 'lookup_only')},
                        'text_sha256': hashlib.sha256(payload.get('text', '').encode()).hexdigest()})
                if request_id:
                    if owner is None:
                        previous = runtime.store.find_request(actor, request_id, digest)
                    else:
                        from .native_image_preparation import image_preparation
                        previous = image_preparation(owner, 'match-workspace', actor, artifact_id=payload.get('id'), serial=serial or '',
                                                     request_id=request_id, input_digest=digest).get('task_id')
                    if previous:
                        return response(200 if lookup_only else 202, {'ok': True, 'task': runtime.store.get(previous)})
                elif owner is not None:
                    request_id = 'image-workspace-' + secrets.token_hex(12)
            if lookup_only:
                raise TaskError('找不到与镜像编辑参数和请求编号匹配的任务', 404)
            if action == 'directories':
                value = payload.get('directory') or str(Path(self.manager.artifacts.root).parent)
                root = Path(value)
                if not root.is_absolute() or root.resolve(strict=True) != root or not root.is_dir():
                    raise TaskError('请选择可访问的控制机绝对目录', 400)
                directories = []
                archives = []
                files = []
                for child in sorted(root.iterdir(), key=lambda item:item.name.casefold()):
                    if child.is_symlink():
                        continue
                    if child.is_dir():
                        directories.append({'name':child.name, 'path':str(child)})
                    elif child.is_file():
                        try:
                            entry = {'name':child.name, 'size':child.stat().st_size}
                        except FileNotFoundError:
                            continue
                        if child.name.lower().endswith(IMAGE_ARCHIVES):
                            archives.append(dict(entry, path=str(child)))
                        else:
                            files.append(entry)
                    if len(directories) + len(archives) + len(files) >= 1000:
                        break
                return response(200, {'ok':True,'directory':str(root),'parent':str(root.parent),
                                      'directories':directories,'archives':archives,'files':files})
            if action == 'stage':
                artifact = self.manager.artifacts.create('upload', payload.get('name'), payload.get('size'), actor, serial or '')
                return response(200, {'ok': True, 'artifact': artifact})
            if action in ('import', 'import-archive', 'import-status'):
                path = Path(payload.get('path') or payload.get('directory') or '')
                if not path.is_absolute():
                    raise TaskError('请输入控制机上的绝对路径', 400)
                archive_only = action == 'import-archive'
                if action == 'import-status':
                    archive_only = payload.get('archive_only', False)
                    if type(archive_only) is not bool:
                        raise TaskError('无效的镜像导入方式', 400)
                digest = self.import_digest(path, payload.get('name'), archive_only=archive_only)
                if request_id is not None:
                    previous = self.find_import(request_id, digest)
                    if previous:
                        return response(200 if action == 'import-status' else 202,
                                        {'ok':True, 'task':runtime.store.get(previous)})
                if action == 'import-status':
                    raise TaskError('找不到与路径和请求编号匹配的镜像导入', 404)
                if request_id is None and action == 'import' and path.is_dir():
                    return response(202, dict(ok=True, **self.register(str(path), payload.get('name'))))
                return response(202, {'ok':True, 'task':self.import_image(path, payload, digest)})
            row, executor, root, files, editable = self.locate(payload.get('id'), actor, serial)
            revision = hashlib.sha256(json.dumps(files, sort_keys=True).encode()).hexdigest()
            if action == 'list':
                return response(200, {'ok':True, 'directory':'' if scoped else str(root), 'editable':editable and not scoped,
                                      'revision':revision, 'files':files})
            if payload.get('revision') and payload['revision'] != revision:
                raise TaskError('目录已变化，请刷新文件列表后重试', 409)
            path = self.selected(root, payload.get('path')) if action != 'fork' else None
            if action == 'read':
                if path.stat().st_size > 1024 ** 2:
                    raise TaskError('文件过大，请下载或通过控制机检查', 413)
                with open_archive(path) as source:
                    content = source.read(1024 ** 2 + 1).decode('utf-8')
                return response(200, {'ok':True, 'text':content})
            if action not in edits:
                raise TaskError('invalid image workspace action')
            table_choice = None
            if action == 'select-table':
                from .image_preparation import for_manager
                from .image_tables import table_bytes
                source_id = payload.get('table_id')
                candidate = payload.get('table')
                if not isinstance(candidate, str) or not re.fullmatch(r'partition_[a-zA-Z0-9_-]+\.json', candidate) or candidate.lower() == 'partition_flash.json':
                    raise TaskError('请选择 NOR 或系统盘的分区表', 400)
                medium = {'partition_nor.json':'mtd', 'partition_universal.json':'gpt'}.get(payload.get('path'))
                def prepared(artifact_id):
                    job = for_manager(self.manager).latest(artifact_id, actor)
                    if not job or job['state'] != 'completed':
                        raise TaskError('请先完成镜像准备', 409)
                    return job['result']['preparation']
                _, _, source_root, _, _ = self.locate(source_id, actor, serial)
                source_info, target_info = prepared(source_id), prepared(row['id'])
                families = set(source_info.get('chip_families', []))
                if families and target_info.get('chip_families') and not families.intersection(target_info['chip_families']):
                    raise TaskError('分区表与目标镜像芯片不匹配', 409)
                def table(info, name):
                    return next((t for t in info.get('catalogue', []) if t['name'] == name and t['format'] == medium), {})
                source_table = table(source_info, candidate)
                default = table(target_info, path.name)
                if not source_table.get('sha256') or not default.get('selected'):
                    raise TaskError('所选分区表不适用于此刷机配置', 409)
                source_path = self.selected(source_root, candidate)
                raw = table_bytes(source_root, dict(name=candidate, size=source_path.stat().st_size, sha256=source_table['sha256']))
                content = raw.decode('utf-8')
                table_choice = {'name':candidate, 'destination':path.name,
                                'original_id':target_info.get('table_choice', {}).get('original_id', row['id'])}
                # Check the target copy, whose payloads will actually be flashed.
                for part in source_table['partitions']:
                    if part.get('payload'):
                        self.selected(root, part['payload'])
            elif action == 'save':
                content = payload.get('text')
                if not isinstance(content, str) or len(content.encode()) > 1024 ** 2:
                    raise TaskError('无效的文本文件内容', 413)
                if path.suffix == '.json':
                    json.loads(content)
            elif action == 'replace':
                replacement = self.manager.artifacts.get(payload.get('replacement_id'), actor, serial)
                if replacement['state'] != 'ready' or replacement['direction'] != 'upload':
                    raise TaskError('替换文件尚未上传完成', 409)
            from .image_preparation import for_manager
            latest = for_manager(self.manager).latest(row['id'], actor)
            if latest and (latest['state'] in ('queued','running') or latest.get('flash', {}).get('recovery_required')):
                raise TaskError('镜像正在准备或等待恢复，请先完成原任务', 423)
            from .board_maintenance import maintenance_for
            maintenance = maintenance_for(self.manager)
            if maintenance:
                maintenance.check_preparation()
            def modify(context):
                # Even prepared cache files are never edited in place. A new
                # directory revision becomes a new sealed input and preview.
                target = root
                created = False
                try:
                    # An imported directory may have several sealed revisions.
                    # Serialize editing that path as well as working on a sealed digest.
                    directory_guard = (executor.image_guard({'sha256': hashlib.sha256(
                        os.fsencode(os.path.normcase(str(root)))).hexdigest()}, context.check)
                        if owner is not None and editable else nullcontext())
                    with directory_guard, executor.image_guard(row, context.check):
                        if owner is not None:
                            context.store.begin_image(context.id, str(executor.image_workspace(row)))
                        if members(root)[1] != files:
                            raise TaskError('目录已变化，请刷新后重试', 409)
                        if scoped or not editable or action in ('fork', 'select-table'):
                            base = executor._directory(executor.root / 'workdirs')
                            budget = executor._cache_size(root)
                            if (shutil.disk_usage(base).free < budget + 256 * 1024 ** 2
                                    or executor._cache_size(executor.root) + budget > 64 * 1024 ** 3):
                                raise TaskError('控制机空间不足，无法建立镜像工作副本', 503)
                            if owner is None:
                                target = Path(tempfile.mkdtemp(prefix='image-', dir=base))
                            else:
                                target = base / ('image-' + context.id)
                                target.mkdir(mode=0o770)
                            created = True
                            if os.name == 'posix': os.chmod(target, 0o770)
                            copied, last = 0, [0.0]
                            for item in files:
                                context.check()
                                def progress(done):
                                    now = time.monotonic()
                                    if now - last[0] >= .2 or done == item['size']:
                                        context.progress(copied + done, budget, 'copying-image-directory')
                                        last[0] = now
                                sparse_copy(root / item['name'], target / item['name'], context.check, progress)
                                copied += item['size']
                                if os.name == 'posix':
                                    member = target / item['name']
                                    os.chmod(member, 0o660)
                                    for parent in member.parents:
                                        if parent == target: break
                                        os.chmod(parent, 0o770)
                        context.check()
                        native_context = context if owner is not None else None
                        if action == 'fork':
                            result = self.register(str(target), root.name + '-work', context=native_context,
                                                   actor=actor, serial=serial or '')
                            created = False
                            return result
                        destination = target / path.relative_to(root)
                        fd, temporary = tempfile.mkstemp(prefix='.replacing-', dir=destination.parent)
                        os.close(fd)
                        temporary = Path(temporary)
                        try:
                            if action in ('save', 'select-table'):
                                temporary.write_bytes(content.encode('utf-8'))
                                checksum = hashlib.sha256(content.encode()).hexdigest()
                            else:
                                with self.manager.artifacts.open(replacement['id'], actor, serial) as incoming, temporary.open('wb') as outgoing:
                                    checksum = hashlib.sha256()
                                    while True:
                                        context.check()
                                        data = incoming.read(1024 ** 2)
                                        if not data:
                                            break
                                        outgoing.write(data)
                                        checksum.update(data)
                                    checksum = checksum.hexdigest()
                                if checksum != replacement['sha256']:
                                    raise TaskError('替换文件 SHA-256 已变化', 409)
                            context.check()
                            os.replace(temporary, destination)
                            if os.name == 'posix' and target.is_relative_to(executor.root / 'workdirs'): os.chmod(destination, 0o660)
                        finally:
                            temporary.unlink(missing_ok=True)
                        sums = next((parent / 'SHA256SUMS' for parent in [destination.parent, *destination.parents] if parent.is_relative_to(target) and (parent / 'SHA256SUMS').is_file()), target / 'SHA256SUMS')
                        if sums.is_file():
                            relative = destination.relative_to(sums.parent).as_posix()
                            lines = sums.read_text().splitlines()
                            lines = [checksum + line[64:] if len(line) >= 66 and line[64:].strip().lstrip('*').removeprefix('./') == relative else line for line in lines]
                            sums.write_text('\n'.join(lines) + '\n')
                        name = row['name'].removesuffix('.directory')[:155] + ' [' + candidate + ']' if action == 'select-table' else root.name + '-edited'
                        result = self.register(str(target), name, table_choice, context=native_context,
                                               actor=actor, serial=serial or '')
                        created = False
                        return result
                except RegistryUnavailable:
                    raise
                except BaseException:
                    if created:
                        shutil.rmtree(target, ignore_errors=True)
                    raise
            task = runtime.start('image-prepare', actor, request_client_id(payload),
                [{'serial':serial or '','connection_id':'image-workspace:'+row['id']}], modify,
                request_id=request_id, input_digest=digest, tracks_outcome=owner is not None)
            return response(202, {'ok':True,'task':task})
        except (TaskError, ValueError, OSError, TypeError) as error:
            return response(getattr(error,'status',400), {'ok':False,'error':str(error)})
