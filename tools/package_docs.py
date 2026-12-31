"""Publish selected release documentation with links matching installed layout."""
import argparse
import base64
import os
from pathlib import Path
import re
import shutil
from urllib.parse import quote, unquote, urlsplit

ROOT = Path(__file__).resolve().parent.parent
LINK = re.compile(r'(!?\[[^\]\n]*\]\()([^\s)]+)(\))')
NOR = ROOT / 'packaging/flash-components/k3-nor'
# The previous Windows installer can only retire paths it knows. Use its
# existing UART asset path and embed the new diagrams in the offline manual.
WINDOWS_EMBEDDED = {ROOT / 'docs/assets' / name for name in (
    'decklab-system.png', 'decklab-system-en.png', 'esp32-connections.png', 'usb-ports.png')}
# On rollback older installers also leave newly introduced Markdown files behind.
CHANNEL_GUIDE = ROOT / 'docs/development/channel-drivers.md'
BOARD_LINKS = ROOT / 'docs/development/board-links.md'


def nor_sources():
    return [NOR / 'integration.patch', *sorted(NOR.glob('*.go'))]


def document_map(platform):
    if platform not in ('linux', 'windows', 'darwin'):
        raise ValueError('unsupported documentation layout')
    pairs = {'README.md': 'README.md', 'README.zh-CN.md': 'README.zh-CN.md',
             'LICENSE': 'copyright' if platform == 'linux' else 'LICENSE',
             'NOTICE': 'NOTICE', 'THIRD_PARTY.md': 'THIRD_PARTY.md',
             'CONTRIBUTING.md': 'CONTRIBUTING.md', 'SECURITY.md': 'SECURITY.md',
             'CHANGELOG.md': 'CHANGELOG.md'}
    prefix = '' if platform == 'linux' else 'docs/'
    # Ship a client example in the offline manual, outside the station runtime.
    pairs['.claude/skills/decklab-flash/SKILL.md'] = 'examples/decklab-flash.md'
    for source in sorted((ROOT / 'docs').rglob('*')):
        if source.is_file() and source.suffix in ('.md', '.json', '.svg', '.png', '.dot'):
            if platform == 'windows' and (source in WINDOWS_EMBEDDED or source == CHANNEL_GUIDE):
                continue
            pairs[source.relative_to(ROOT).as_posix()] = prefix + source.relative_to(ROOT / 'docs').as_posix()
    if platform == 'windows':
        pairs['docs/assets/uart-sockets.png'] = 'docs/assets/board-uart.png'
    for path in ('examples/profiles.json', 'examples/hardware.json', 'examples/hardware-bmc.json', 'examples/hardware-redfish.json',
                 'examples/hardware-serial-relay.json', 'examples/home_assistant_control.py', 'examples/flash.json',
                 'examples/serial-drivers/board.json', 'examples/serial-drivers/relay.json', 'examples/serial-drivers/meter.json',
                 'examples/modbus_control_driver.py',
                 'examples/platform-device.json', 'examples/edge_task_lookup.go',
                 'examples/titanx-gnome-calculator.sh', 'examples/release-selftest.json'):
        pairs[path] = path
    pairs['packaging/nginx/station-https.conf.example'] = 'examples/station-https.conf.example'
    pairs['packaging/kubernetes/station-https/ingress-nginx.yaml.example'] = (
        'examples/station-https-ingress-nginx.yaml.example')
    pairs['packaging/station-relay/README.md'] = 'examples/station-relay.md'
    pairs['packaging/esphome-board-driver/README.md'] = 'examples/esphome-board-driver.md'
    pairs['packaging/flash-components/fastboot-sequence.patch'] = 'examples/fastboot-sequence.patch'
    pairs['packaging/flash-components/k3-usb-speed.patch'] = 'examples/k3-usb-speed.patch'
    pairs['packaging/flash-components/k1-disk-inventory.patch'] = 'examples/k1-disk-inventory.patch'
    media = ROOT / 'packaging/flash-components/removable-media'
    for source in sorted([media / 'integration.patch', *media.glob('common/*.go'), *media.glob('public/*.go')]):
        pairs[source.relative_to(ROOT).as_posix()] = 'examples/removable-media/' + source.relative_to(media).as_posix()
    if platform != 'windows':
        for source in nor_sources():
            pairs[source.relative_to(ROOT).as_posix()] = 'examples/k3-nor/' + source.name
    pairs['tools/rapidgzip/README.md'] = prefix + 'development/rapidgzip-replay.md'
    pairs['tools/rapidgzip/importer/README.md'] = prefix + 'development/rapidgzip-importer.md'
    for shared in ('reader.go', 'ext.go', 'fat.go', 'boot_volume.go'):
        pairs['native/mcp-gateway/internal/stationimage/' + shared] = 'examples/removable-media/stationimage/' + shared
    pairs['tools/check_station_https.py'] = 'examples/check_station_https.py'
    pairs['tools/render_station_ingress.py'] = 'examples/render_station_ingress.py'
    pairs['tools/ingress_controller_probe.py'] = 'examples/ingress_controller_probe.py'
    if platform != 'linux':
        pairs['README.md'] = 'README-project.md'
    # Examples run on a separate client or integrator's development host.
    # Keep the complete source and its relative links as documentation.
    return {source: (target + '.md' if source.endswith('.py') else target)
            for source, target in pairs.items()}


def render(source, target, mapping, *, inline_nor=False, embedded=()):
    text = source.read_text(encoding='utf-8')
    references = {}

    def replace(match):
        url = urlsplit(match[2])
        if url.scheme or url.netloc or not url.path or url.path.startswith('/'):
            return match[0]
        original = (source.parent / unquote(url.path)).resolve()
        if original in embedded:
            label = 'decklab-image-' + original.stem
            references[label] = original
            return match[1][:-1] + '[' + label + ']'
        if inline_nor and original == NOR / 'integration.patch':
            return match[1] + '#k3-nor' + match[3]
        if original == CHANNEL_GUIDE and original not in mapping and BOARD_LINKS in mapping:
            original = BOARD_LINKS
            if not url.fragment:
                url = url._replace(fragment='channel-drivers')
        destination = mapping.get(original)
        if destination is None:
            raise ValueError('unpackaged document link in %s: %s' % (source.name, match[2]))
        relative = quote(Path(os.path.relpath(destination, target.parent)).as_posix(), safe='/._-')
        if url.query:
            relative += '?' + url.query
        if url.fragment:
            relative += '#' + url.fragment
        return match[1] + relative + match[3]
    result = LINK.sub(replace, text)
    # The previous Windows installer cannot retire new example files on
    # rollback. Keep the complete offline sources inside an existing file.
    if inline_nor:
        result += '\n## K3 NOR\n\n将下面三个文件按文件名保存到同一目录。\n'
        for path in nor_sources():
            language = 'go' if path.suffix == '.go' else 'diff'
            result += f'\n### `{path.name}`\n\n~~~~{language}\n' + path.read_text(encoding='utf-8') + '~~~~\n'
    # Keep the source text readable in a plain text editor, with the encoded
    # image definitions at the end of the document.
    for label, path in references.items():
        data = base64.b64encode(path.read_bytes()).decode('ascii')
        result += f'\n[{label}]: data:image/png;base64,{data}\n'
    return result


def source_example(path):
    return (f'# {path.name}\n\nSave this example as `{path.name}` on your development computer. '
            'It requires Python 3 there. DeckLab runs independently on the station.\n\n'
            '~~~~python\n' + path.read_text(encoding='utf-8').rstrip('\n') + '\n~~~~\n')


def publish(destination, platform):
    destination = Path(destination)
    if (destination / 'data').exists():
        raise ValueError('refusing to publish documentation into a runtime installation')
    pairs = document_map(platform)
    mapping = {(ROOT / source).resolve(): destination / target for source, target in pairs.items()}
    outputs = [(ROOT / source, destination / target) for source, target in pairs.items()]
    if platform != 'linux':
        system = 'macos' if platform == 'darwin' else 'windows'
        outputs.append((ROOT / f'docs/operations/install-{system}.md', destination / 'README.md'))
    if any(not source.is_file() for source, _ in outputs):
        raise ValueError('release documentation source is missing')
    # Validate all links before changing any documentation files.
    prepared = []
    for source, target in outputs:
        text = None
        if source.suffix == '.md':
            inline_nor = platform == 'windows' and source == ROOT / 'docs/development/complete-build.md'
            text = render(source, target, mapping, inline_nor=inline_nor,
                          embedded=WINDOWS_EMBEDDED if platform == 'windows' else ())
            if platform == 'windows' and source == BOARD_LINKS:
                text += '\n<a id="channel-drivers"></a>\n\n'
                text += render(CHANNEL_GUIDE, target, mapping, embedded=WINDOWS_EMBEDDED)
        elif source.suffix == '.py':
            text = source_example(source)
        prepared.append((source, target, text))
    for source, target, text in prepared:
        target.parent.mkdir(parents=True, exist_ok=True)
        # The standalone client skill must match its source byte for byte on Windows too.
        if text is None or source.name == 'SKILL.md':
            shutil.copyfile(source, target)
        else:
            target.write_text(text, encoding='utf-8')
        target.chmod(0o644)
    return [target for _, target in outputs]


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('destination', type=Path)
    parser.add_argument('--platform', required=True, choices=('linux', 'windows', 'darwin'))
    args = parser.parse_args()
    publish(args.destination, args.platform)
