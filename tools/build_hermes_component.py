"""Export the installed build's prepared Hermes image and publish its digest separately."""
import argparse
import gzip
import json
from pathlib import Path
import shutil
import subprocess
import sys
from tempfile import TemporaryDirectory

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
from decklab_core.device_agent import docker_command, image_inputs
from decklab_core.hermes_component import engine_image_id, image_archive_id
from tools.install_components import digest


def build(output):
    docker = docker_command()
    image, _ = image_inputs()
    known = engine_image_id(docker, image) if docker else None
    if known is None:
        raise ValueError('Prepare this build’s Hermes image in the selected Docker engine before exporting it')
    output = Path(output)
    output.parent.mkdir(parents=True, exist_ok=True)
    with TemporaryDirectory(prefix='decklab-hermes-export-', dir=output.parent) as temporary:
        candidate = Path(temporary) / output.name
        with candidate.open('wb') as raw, gzip.GzipFile(filename='', fileobj=raw, mode='wb', mtime=0,
                                                      compresslevel=3) as archive:
            with subprocess.Popen([docker, 'image', 'save', image], stdout=subprocess.PIPE) as process:
                shutil.copyfileobj(process.stdout, archive, 2 * 1024 * 1024)
                if process.wait():
                    raise ValueError('Docker refused to save this build’s Hermes image')
        with candidate.open('rb') as source:
            observed, architecture = image_archive_id(source, image)
        if known != observed:
            raise ValueError('Saved Hermes image differs from the selected Docker image')
        result = {'name': output.name, 'size': candidate.stat().st_size, 'sha256': digest(candidate),
                  'image': image, 'image_id': observed, 'platform': 'linux/' + architecture}
        candidate.replace(output)
    return result


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('output', type=Path, help='offline Docker archive, preferably named *.tar.gz')
    args = parser.parse_args()
    print(json.dumps(build(args.output), indent=2))
