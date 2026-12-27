"""Add the per-user installer to a complete Apple Silicon workstation."""
from pathlib import Path
import shutil

ROOT = Path(__file__).resolve().parents[1]
LAUNCHERS = ('Install-DeckLab.command', 'Stop-DeckLab.command',
             'Rollback-DeckLab.command', 'Uninstall-DeckLab.command')


def stage(root):
    root = Path(root)
    for name in LAUNCHERS:
        target = root / name
        shutil.copyfile(ROOT / 'packaging/macos' / name, target)
        target.chmod(0o755)
    shutil.copyfile(ROOT / 'CHANGELOG.md', root / 'CHANGELOG.md')


def executables(inventory):
    """The two portable previews do not include the installer."""
    if not set(LAUNCHERS).intersection(inventory):
        return ()
    if not {*LAUNCHERS, 'CHANGELOG.md'} <= inventory.keys():
        raise ValueError('Incomplete macOS installer')
    return LAUNCHERS
