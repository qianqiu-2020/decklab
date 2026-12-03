"""Start the Linux Web process with the selected, compatible Web component."""
from pathlib import Path
import sys

from .config import STATIC
from .web_assets import ROOT, WebAssets


def main(*, assets_root=ROOT, owner=0):
    import decklab_core

    installation = Path(__file__).resolve().parents[1]
    supported = Path(STATIC) == installation and (installation / 'installation.json').is_file()
    assets = None
    if supported:
        try:
            assets = WebAssets(installation, root=assets_root, owner=owner).selected(None)
        except (OSError, ValueError) as error:
            print(f'DeckLab Web component unavailable: {error}', file=sys.stderr, flush=True)
    if assets and assets.runtime_sha256:
        # The launcher runs only in the Web service. Agent and collector still
        # load their modules from the installed station package.
        sys.dont_write_bytecode = True
        decklab_core.__path__.insert(0, str(assets.root / 'decklab_core'))
    from .control_server import main as serve

    return serve(boot_assets=assets, web_runtime_supported=supported)


if __name__ == '__main__':
    main()
