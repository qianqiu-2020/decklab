"""Freeze application code in the host while keeping optional desktop libraries separable."""
from PyInstaller.utils.hooks import collect_submodules

hiddenimports = collect_submodules('decklab_core') + ['decklab_demo', 'decklab_mcp', 'decklabctl']

module_collection_mode = {
    'decklab_windows': 'pyz',
    'decklab_demo': 'pyz',
    'decklab_core': 'pyz',
    'decklab_mcp': 'pyz',
    'decklabctl': 'pyz',
    # The optional desktop worker imports these from its separately packaged directory.
    'aardwolf': 'py',
    'vncdotool': 'py',
    'twisted': 'py',
    'asysocks': 'py',
    'asyauth': 'py',
    'minikerberos': 'py',
    'unicrypto': 'py',
}
