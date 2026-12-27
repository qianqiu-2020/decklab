"""Verify the optional external Hermes image and derive its immutable input tag."""
from dataclasses import dataclass
import hashlib
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
import tarfile

MAX_ARCHIVE = 8 * 1024 ** 3
SMALL_MEMBER = 1024 * 1024
CONFIG_FILE = re.compile(r'(?:blobs/sha256/[0-9a-f]{64}|[0-9a-f]{64}\.json)')


@dataclass(frozen=True)
class ArchiveImage:
    config_digest: str
    architecture: str
    manifest_digest: str | None

    def matches(self, observed):
        # Classic Docker reports the config digest. The containerd image store
        # reports the OCI descriptor digest bound to that same configuration.
        return observed is not None and observed in (self.config_digest, self.manifest_digest)


def image_inputs(root=None):
    """Select the packaged worker for new runs. Started runs already pin an image tag."""
    files = {'Dockerfile': 'packaging/device-agent.Dockerfile',
             'tools/device_agent_worker.py': 'tools/device_agent_worker.py'}
    root = Path(__file__).resolve().parents[2] if root is None else Path(root)
    data = {name: (root / source).read_bytes() for name, source in files.items()}
    tag = hashlib.sha256(b'\0'.join(data.values())).hexdigest()[:12]
    return 'decklab/hermes-agent:' + tag, data


def docker_command():
    docker = shutil.which('docker')
    if not docker and sys.platform == 'darwin':
        for root in (Path(os.environ.get('HOME', '')), Path('/')):
            candidate = root / 'Applications/Docker.app/Contents/Resources/bin/docker'
            if root.is_absolute() and candidate.is_file() and os.access(candidate, os.X_OK):
                return str(candidate)
    if not docker and sys.platform == 'win32':
        # An already running DeckLab host retains its original PATH.
        for variable, relative in (
            ('ProgramFiles', 'Rancher Desktop/resources/resources/win32/bin/docker.exe'),
            ('LOCALAPPDATA', 'Programs/Rancher Desktop/resources/resources/win32/bin/docker.exe'),
            ('ProgramFiles', 'Docker/Docker/resources/bin/docker.exe'),
            ('LOCALAPPDATA', 'Programs/DockerDesktop/resources/bin/docker.exe'),
        ):
            root = Path(os.environ.get(variable, ''))
            candidate = root / relative
            if root.is_absolute() and candidate.is_file():
                return str(candidate)
    return docker


def image_archive_identity(source, name):
    """Bind an Engine save stream to one tagged Linux image and its verified digests."""
    members = {}
    total = cached = 0
    with tarfile.open(fileobj=source, mode='r|*') as archive:
        for count, item in enumerate(archive, 1):
            total += item.size
            if count > 4096 or total > MAX_ARCHIVE:
                raise ValueError('Hermes 离线镜像超过大小限制')
            manifest = item.name in ('manifest.json', 'repositories', 'index.json')
            if not manifest and (not CONFIG_FILE.fullmatch(item.name) or item.size > SMALL_MEMBER):
                continue
            cached += item.size
            if not item.isfile() or item.name in members or item.size > SMALL_MEMBER or cached > 16 * SMALL_MEMBER:
                raise ValueError('Hermes 离线镜像清单无效或超过大小限制')
            with archive.extractfile(item) as member:
                members[item.name] = member.read()

    def read(name):
        if name not in members:
            raise ValueError('Hermes 离线镜像清单缺失或无效')
        return json.loads(members[name])

    manifest = read('manifest.json')
    if (not isinstance(manifest, list) or len(manifest) != 1 or not isinstance(manifest[0], dict)
            or manifest[0].get('RepoTags') != [name]):
        raise ValueError('Hermes 离线镜像必须只包含当前安装的镜像标签')
    config = manifest[0].get('Config')
    if not isinstance(config, str) or not CONFIG_FILE.fullmatch(config) or config not in members:
        raise ValueError('Hermes 离线镜像的配置编号无效')
    image_id = hashlib.sha256(members[config]).hexdigest()
    if image_id != Path(config).stem:
        raise ValueError('Hermes 离线镜像配置摘要不符')
    metadata = read(config)
    if not isinstance(metadata, dict) or metadata.get('os') != 'linux':
        raise ValueError('Hermes 需要 Linux 镜像')
    architecture = metadata.get('architecture')
    if architecture not in ('amd64', 'arm64'):
        raise ValueError('Hermes 离线镜像的处理器架构不受支持')

    # Engine versions that use the containerd image store can consume the OCI
    # index instead of the Docker manifest. Both layouts must name this image.
    repository, tag = name.rsplit(':', 1)
    if 'repositories' in members:
        repositories = read('repositories')
        if (not isinstance(repositories, dict) or set(repositories) != {repository}
                or not isinstance(repositories[repository], dict) or set(repositories[repository]) != {tag}):
            raise ValueError('Hermes 离线镜像包含其他标签')
    manifest_digest = None
    if 'index.json' in members:
        index = read('index.json')
        entries = index.get('manifests') if isinstance(index, dict) else None
        if not isinstance(entries, list) or len(entries) != 1 or not isinstance(entries[0], dict):
            raise ValueError('Hermes 离线镜像只允许包含一个 OCI 镜像')
        descriptor = entries[0]
        annotations = descriptor.get('annotations')
        names = (name, 'docker.io/' + name)
        if (not isinstance(annotations, dict)
                or annotations.get('io.containerd.image.name') not in names
                or annotations.get('org.opencontainers.image.ref.name') not in (tag, *names)):
            raise ValueError('Hermes 离线镜像的 OCI 标签不符')
        digest = descriptor.get('digest')
        if not isinstance(digest, str) or not re.fullmatch(r'sha256:[0-9a-f]{64}', digest):
            raise ValueError('Hermes 离线镜像的 OCI 摘要无效')
        blob = 'blobs/sha256/' + digest[7:]
        oci = read(blob)
        oci_config = oci.get('config') if isinstance(oci, dict) else None
        if (hashlib.sha256(members[blob]).hexdigest() != digest[7:] or not isinstance(oci_config, dict)
                or oci_config.get('digest') != 'sha256:' + image_id):
            raise ValueError('Hermes 离线镜像的 OCI 配置与 Docker 镜像不符')
        manifest_digest = digest
    source.seek(0)
    return ArchiveImage('sha256:' + image_id, architecture, manifest_digest)


def image_archive_id(source, name):
    """Return the configuration ID used in release records."""
    identity = image_archive_identity(source, name)
    return identity.config_digest, identity.architecture


def engine_image_id(docker, image):
    result = subprocess.run([docker, 'image', 'inspect', '--format', '{{.Id}}', image],
                            capture_output=True, check=False, timeout=15)
    if result.returncode == 0:
        observed = result.stdout.decode('ascii').strip()
        if re.fullmatch(r'sha256:[0-9a-f]{64}', observed):
            return observed
        raise ValueError('Docker 返回了无法识别的 Hermes 镜像编号')
    message = result.stderr.lower()
    if b'no such image' in message or b'no such object' in message:
        return None
    raise ValueError('无法核对 Docker 引擎中的 Hermes 镜像')
