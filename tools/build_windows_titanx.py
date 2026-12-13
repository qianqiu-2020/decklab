"""Package reviewed Windows TitanX tools as an independently installable archive."""
import argparse
import json
from pathlib import Path
import shutil
import sys
from tempfile import TemporaryDirectory
from zipfile import ZIP_DEFLATED, ZipFile, ZipInfo

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
from tools.release_inputs.titanx_component import MANIFEST, archive_name, inspect_archive, package_header, validate_files
from tools.install_components import digest
from tools.stage_titanx_tools import stage


def build(source, output, version):
    artifact = Path(output) / archive_name(version)
    artifact.parent.mkdir(parents=True, exist_ok=True)
    with TemporaryDirectory(prefix='decklab-titanx-build-', dir=artifact.parent) as temporary:
        root = Path(temporary)
        stage(Path(source), root)
        payload = root / 'titanx'
        files = {file.relative_to(payload).as_posix(): file for file in sorted(payload.rglob('*')) if file.is_file()}
        validate_files(files)
        manifest = package_header(version)
        manifest['files'] = {name: digest(file) for name, file in files.items()}
        (payload / MANIFEST).write_text(json.dumps(manifest, sort_keys=True), encoding='utf-8')
        candidate = root / artifact.name
        with ZipFile(candidate, 'w', ZIP_DEFLATED, compresslevel=6) as bundle:
            for name in (MANIFEST, *files):
                member = ZipInfo(name)
                member.compress_type = ZIP_DEFLATED
                with (payload / name).open('rb') as source_file, bundle.open(member, 'w') as sink:
                    shutil.copyfileobj(source_file, sink)
        inspect_archive(candidate, version)
        candidate.replace(artifact)
    return artifact


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('source', type=Path)
    parser.add_argument('output', type=Path)
    parser.add_argument('--version', required=True)
    args = parser.parse_args()
    print(build(args.source, args.output, args.version))
