"""Stage the reviewed Apple silicon graphical runner and optional team tools."""
from pathlib import Path
import shutil

from tools import build_visual_runner as visual
from tools.build_native_gateway import sha256, verify_binary
from tools.release_inputs import legacy_components, selftest, visual_fixtures, visual_suites
from tools.release_inputs.request_json import load_object


PLATFORM = 'darwin-arm64'
RUNNER = visual.binary_name(PLATFORM)
NOTICES = visual.NOTICES
PUBLIC = {RUNNER, f'{NOTICES}/source.json', f'{NOTICES}/{visual.LICENSE_ARCHIVE}'}
TEAM = {'visual-cases.json', selftest.BATCH_FILE, legacy_components.FILENAME,
        *(f'visual-fixtures/{name}' for name in visual_fixtures.NAMES)}
OPTIONAL_MEDIA = {'visual-fixtures/' + visual_fixtures.AV}
PROGRAMS = ('titanx/edge', 'titanx/case-cli')
WORKER = {*PROGRAMS, 'titanx/manifest.json'}


def executables(inventory):
    """Reject partial archives, but keep serial and USB previews usable."""
    files = {name for name in inventory if name in PUBLIC | TEAM | WORKER or
             name.startswith(('titanx/', 'visual-fixtures/', NOTICES + '/'))}
    if not files:
        return ()
    if files == PUBLIC:
        return (RUNNER,)
    if files - OPTIONAL_MEDIA == PUBLIC | TEAM | WORKER:
        return (RUNNER, *PROGRAMS)
    raise ValueError('Incomplete or unrecognized macOS case components')


def check_source(source, internal):
    allowed = PUBLIC | TEAM | WORKER if internal else PUBLIC
    directories = {str(parent) for item in allowed for parent in Path(item).parents}
    if source.is_symlink() or not source.is_dir():
        raise ValueError('Expected a directory of reviewed macOS case components')
    names = set()
    for path in source.rglob('*'):
        name = path.relative_to(source).as_posix()
        if path.is_symlink() or not (path.is_file() or path.is_dir() and name in directories):
            raise ValueError('Unrecognized macOS case input or link')
        if path.is_file():
            names.add(name)
    if names != allowed and not (internal and names == allowed | OPTIONAL_MEDIA):
        raise ValueError('Expected only the reviewed runner and, for --internal, all team components')


def verify_worker(root):
    manifest = load_object((root / 'titanx/manifest.json').read_bytes())
    files = {}
    for path, marker in zip(PROGRAMS, (b'decklab-personal', b'managed_board')):
        program = root / path
        verify_binary(program, PLATFORM)
        if not program.stat().st_mode & 0o111 or marker not in program.read_bytes():
            raise ValueError('Expected an executable TitanX personal component')
        files[program.name] = sha256(program)
    expected = {'component': 'titanx', 'edition': 'internal', 'platform': PLATFORM, 'schema': 1, 'files': files}
    if type(manifest.get('schema')) is not int or manifest != expected:
        raise ValueError('TitanX executables differ from the reviewed macOS inputs')
    return files


def stage(source, root, *, internal=False):
    """Copy only known package files. Local task and station data never belong here."""
    source, root = Path(source), Path(root)
    check_source(source, internal)
    metadata = load_object((source / NOTICES / 'source.json').read_bytes())
    if set(metadata) != {'schema', 'engine', 'rust', 'target', 'platform', 'binary_sha256', 'licenses_sha256',
                         'sources', 'dependencies'} or type(metadata['schema']) is not int:
        raise ValueError('Unexpected graphical runner metadata')
    root.mkdir(parents=True, exist_ok=True)
    if executables(p.relative_to(root).as_posix() for p in root.rglob('*') if not p.is_dir()):
        raise ValueError('Case components already installed in staging directory')
    if internal:
        verify_worker(source)
        for path in TEAM | WORKER:
            if path.endswith('.json'):
                load_object((source / path).read_bytes())
        legacy_components.stage_legacy_components(root, 'internal', source / legacy_components.FILENAME)
        visual_fixtures.stage_samples(source / 'visual-fixtures', root / 'visual-fixtures')
        for path in ('visual-cases.json', selftest.BATCH_FILE):
            shutil.copy2(source / path, root / path)
        catalogue = visual_suites.load_catalogue(root / 'visual-cases.json', component_root=root)
        selftest.check_packaged_batch(root)
        (root / 'titanx').mkdir()
        for path in WORKER:
            shutil.copy2(source / path, root / path)
    receipt = {'visual_runner': visual.stage(source, root, PLATFORM), 'titanx_worker': internal,
               'visual_cases': len(catalogue['cases']) if internal else 0}
    if internal:
        receipt['titanx_files'] = verify_worker(root)
    return receipt
