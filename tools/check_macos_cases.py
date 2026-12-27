"""Check graphical cases inside check_macos's fresh loopback workstation."""
import json
from pathlib import Path
import secrets
import stat
from urllib.error import HTTPError

from tools.release_inputs import station_defaults as presets


def _expect_error(api, status, *args):
    try:
        api(*args)
    except HTTPError as error:
        with error:
            if error.code == status:
                return
            raise
    raise RuntimeError(f'Expected HTTP {status} from {args[0]}')


def _check_addresses(api, root, personal):
    path = root / presets.FILENAME
    presets.check_packaged_defaults(root)
    if not path.exists():
        return None
    if personal is None:
        raise RuntimeError('Only internal stations may have packaged addresses')
    addresses = json.loads(path.read_bytes())
    if presets.IMAGE_BROWSE in addresses:
        access = api('/api/access')
        if access.get('internal_image_catalog') is not True or access.get('prefer_internal_images') is not True:
            raise RuntimeError('Packaged image repository not available as the initial source')
    if (presets.TITANX_URL in addresses and
            personal.get('api_url') != addresses[presets.TITANX_URL].rstrip('/')):
        raise RuntimeError('TitanX site not prefilled')
    if presets.TITANX_BROKER in addresses and personal.get('broker') != addresses[presets.TITANX_BROKER]:
        raise RuntimeError('TitanX broker not prefilled')
    if presets.MODEL_URL in addresses:
        return presets.model_url(addresses[presets.MODEL_URL])


def _check_model(api, base, revision, initial_url):
    status = api('/api/device-agent')
    if not status.get('case_tools') or not status.get('model_url_guard'):
        raise RuntimeError('Missing device assistant configuration or case tools')
    if status.get('desktop_available') is not True or status.get('visual_cases') is not True:
        raise RuntimeError('Complete Mac assistant did not detect the desktop and graphical runner')
    # No model request, inference, board operation or network registration.
    endpoint = 'https://127.0.0.1:1/chat/completions'
    path = base / 'device-agent.json'
    if revision is None:
        if status.get('configured') is not False or path.exists() or path.is_symlink():
            raise RuntimeError('Device assistant already configured')
        if initial_url and status.get('url') != initial_url:
            raise RuntimeError('Device assistant URL not prefilled')
        previous = status['config_revision']
        revision = secrets.token_hex(16)
        request = dict(url=endpoint, expected_revision=previous, request_id=revision, key=secrets.token_hex(24))
        saved = api('/api/device-agent/config', request)
        if saved.get('config_revision') != revision or request['key'] in json.dumps(saved):
            raise RuntimeError('Device assistant did not save a private model revision')
        # The original answer could have been lost. A stale tab must not
        # replace the accepted configuration after the original is read back.
        status = api('/api/device-agent')
        _expect_error(api, 409, '/api/device-agent/config',
                      dict(request, request_id=secrets.token_hex(16), key=secrets.token_hex(24)))
        if status != api('/api/device-agent') or request['key'] in json.dumps(status):
            raise RuntimeError('A stale model request changed the saved revision')
    mode = path.lstat().st_mode
    if (not stat.S_ISREG(mode) or mode & 0o077 or status.get('config_revision') != revision or
            status.get('configured') is not True or status.get('available') is not True or
            status.get('url') != endpoint or status.get('runtime') != 'ready'):
        raise RuntimeError('Saved device assistant configuration was lost')
    return revision


def _check_mcp(api, catalog):
    # Use the station's own temporary test grant, without real client settings.
    grant = api('/api/agent-share', {'scope': 'all', 'role': 'maintainer'})
    packet = dict(jsonrpc='2.0', id=1, method='tools/call', params={'name': 'list_visual_cases', 'arguments': {}})
    try:
        status = api('/api/device-agent', None, grant['token'])
        if (status.get('can_configure') is not False or status.get('case_tools') is not False or
                status.get('visual_cases') is not False or status.get('desktop_available') is not True or
                status.get('board_commands') is not True or status.get('terminal_observe') is not True):
            raise RuntimeError('Incorrect assistant tools for a maintainer')
        output = api('/mcp', packet, grant['token'])['result']
        result = output.get('structuredContent', {})
        if (output.get('isError') or result.get('cases') != catalog['cases'] or
                result.get('revision') != catalog['revision'] or result.get('desktop_available') is not True or
                result.get('desktop_usb_supported') is not True):
            raise RuntimeError('MCP and Web graphical case catalogues differ')
    finally:
        api('/api/agent-revoke', {'id': grant['grant']['id']})
    _expect_error(api, 401, '/mcp', packet, grant['token'])


def check_cases(api, root, base, *, revision=None):
    """Check a fresh PTY fixture, then pass its revision back after restart."""
    root, base = Path(root), Path(base)
    metadata = json.loads((root / 'installation.json').read_bytes())
    if metadata.get('profile') != 'macos-complete':
        return None
    ports = base.parent / 'ports'
    if (metadata.get('platform') != 'darwin-arm64' or base.name != 'Station Data' or base.is_symlink() or
            not (base / 'agent.sock').is_socket() or not ports.is_dir() or ports.is_symlink() or
            (base / 'titanx/titanx-personal.json').exists()):
        raise RuntimeError('Expected the disposable macOS test workstation')
    snapshot = api('/api/devices')
    if (snapshot['by_path'] != str(ports) or
            any(d.get('alive') and d.get('by_path') != 'fixture' for d in snapshot['devices'])):
        raise RuntimeError('The case checks require an isolated PTY directory')

    catalog = api('/api/visual-case-catalog')
    team = metadata['titanx_worker']
    capabilities = ('desktop_available', 'initial_user_supported', 'local_login_sequence_supported',
                    'pinyin_input_supported', 'desktop_usb_supported', 'session_handoff_supported')
    if (not isinstance(team, bool) or any(catalog.get(k) is not True for k in capabilities) or
            not isinstance(catalog.get('revision'), str) or (team and not catalog['revision']) or
            len(catalog['cases']) != metadata['visual_cases'] or bool(catalog['cases']) != team or
            catalog.get('debian_release_template') is not team):
        raise RuntimeError('Installed case catalogue or feature flags do not match the package')
    status = None
    if team:
        status = api('/api/settings', {'action': 'titanx-status'})
        if status.get('configured') is not False or status.get('personal_supported') is not True:
            raise RuntimeError('Missing or preconfigured TitanX personal worker')
    initial_url = _check_addresses(api, root, status)
    if revision is None:
        _check_mcp(api, catalog)
    saved = _check_model(api, base, revision, initial_url)
    state = 'reopened' if revision else 'saved'
    print(f"OK: device assistant {state}, graphical cases {len(catalog['cases'])}, personal worker {team}")
    return saved
