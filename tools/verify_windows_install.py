"""Verify files extracted by the real Windows installer and record their checksums."""
import argparse
import hashlib
import json
import os
from pathlib import Path
import shutil
import subprocess
import sys


sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
from tools.bundle_manifest import NAME, verify
from tools.check_native_install import inventory
from tools.windows_app_sources import INSTALLED_SOURCE_ROWS_SCHEMA, check_archive
from tools.windows_crypto_sources import package as check_crypto_sources
from tools.build_third_party_notices import verify_installed_markdown
from tools.collect_windows_notices import verify as verify_notices
from tools.verify_release import inspect_complete_install, DESKTOP_RUNTIME, inspect_desktop_runtime, inspect_edition, verify_frontend_components
from tools.verify_release import browser_source_files, source_digest
from tools.build_native_gateway import PACKAGE_STATION_REGISTRY, verify_gateway
from tools.build_visual_runner import binary_name as visual_runner_binary, verify as verify_visual_runner
from tools.installed_desktop_check import check_pixel_executable
from tools.install_components import verify_internal_flash_executor
from tools.package_desktop_runtime import MANIFEST as DESKTOP_MANIFEST
from tools.windows_desktop_component import verify as verify_desktop_component
from decklab_core.titanx_component import DIRECTORY as TITANX_ADDON, installed as installed_titanx
from decklab_core.version import __version__


def inspect(installation, installer, staging, station_desktop=None, station_titanx=None):
    manifest = verify(installation, installed=True)
    if (installation / NAME).read_bytes() != (staging / NAME).read_bytes():
        raise ValueError('Installed file inventory differs from the package build')
    if (installation / 'package-version.txt').read_text(encoding='ascii').strip() != __version__:
        raise ValueError('Installed application version differs from the checked-out version')
    profile = 'station' if station_desktop is not None else 'complete'
    edition = inspect_edition(installation / '_internal')
    markdown = verify_installed_markdown(installation / '_internal')
    source_root = Path(__file__).resolve().parents[1]
    frozen = check_archive(source_root, installation / 'decklab.exe', installation / '_internal')
    verify_frontend_components(installation / '_internal')
    for relative in ('decklab_core/ramboot-root.sh', 'decklab_core/ramboot-buildroot-init.sh'):
        source = source_root / relative
        if source.read_bytes() != (installation / '_internal' / relative).read_bytes():
            raise ValueError('Installed source differs from release checkout: ' + relative)
    layout = inspect_complete_install(installation, 'windows-amd64', profile)
    if layout.get('process_model') != 'split':
        raise ValueError('Fresh Windows installations must start the split station by default')
    flash_executor = None
    if edition == 'internal':
        flash_executor = verify_internal_flash_executor(
            installation / '_internal/decklab-flash.exe', 'windows-amd64', installation / '_internal')
    bundled_titanx = layout.get('titanx_worker') is True
    if (bundled_titanx != (installation / 'titanx/edge.exe').is_file()
            or profile == 'station' and (installation / 'titanx').exists()
            or (installation / TITANX_ADDON).exists()):
        raise ValueError('Windows TitanX files do not match the fresh installation profile')
    separate_titanx = layout.get('titanx_component') is True
    if (separate_titanx != (station_titanx is not None)
            or separate_titanx and (profile, edition) != ('station', 'internal')):
        raise ValueError('Expected the TitanX archive declared by the internal station installer')
    gateway = verify_gateway(installation / 'decklab-mcp-gateway.exe', 'windows-amd64',
                             installation / 'third-party/mcp-gateway', require_current_source=True,
                             station_registry=PACKAGE_STATION_REGISTRY)
    component = installation / 'desktop-component'
    notices = verify_notices(installation / 'third-party')
    terminal_worker = notices.get('terminal_worker')
    terminal_engine = 'go' if terminal_worker is not None else 'node'
    if layout.get('terminal_engine', 'node') != terminal_engine:
        raise ValueError('Windows terminal engine differs from the installed worker layout')
    if 'terminal_engine' in layout and terminal_engine == 'node' and not (installation / '_internal/runtime/node.exe').is_file():
        raise ValueError('Expected the packaged Node terminal runtime')
    if (len(notices.get('native_crypto_providers', [])) != 2
            or len(notices.get('runtime_source_notices', [])) != 3
            or not notices.get('native_source_notices')
            or not notices.get('native_source_archive')
            or len(notices.get('corresponding_sources', [])) != 1):
        raise ValueError('Windows third-party source and notice inventory is incomplete')
    browser = browser_source_files({path.removeprefix('_internal/'): item['sha256']
                                    for path, item in manifest['files'].items() if path.startswith('_internal/')})
    report = {'schema': 1, 'profile': profile, 'platform': 'windows-amd64',
              'installed_source_rows_schema': INSTALLED_SOURCE_ROWS_SCHEMA,
              'native_gateway_sources_sha256': gateway['source']['sha256'],
              'native_gateway_station_registry': gateway.get('station_registry', False),
              'browser_sources_sha256': source_digest(browser), 'browser_source_files': browser,
              **markdown, **frozen, 'native_source_archive': notices['native_source_archive'],
              'process_model': layout['process_model'],
              'version': __version__, 'edition': edition,
              'titanx_worker': bundled_titanx, 'titanx_component': separate_titanx,
              'sha256': hashlib.sha256(installer.read_bytes()).hexdigest(),
              'installer_bytes': installer.stat().st_size,
              'web_host_sha256': manifest['files']['decklab.exe']['sha256'],
              'manifest_file_bytes': sum(item['size'] for item in manifest['files'].values()),
              'bundle_files': len(manifest['files']), 'distribution_notice_sets': len(notices['distributions'])}
    report['terminal_engine'] = terminal_engine
    runner = verify_visual_runner(installation, 'windows-amd64')
    visual_tests = dict(os.environ, PYTHONPATH=str(source_root / 'tests'),
                        DECKLAB_TEST_VISUAL_RUNNER=str(installation.resolve() / visual_runner_binary('windows-amd64')))
    subprocess.run([sys.executable, '-B', '-m', 'unittest', 'test_device_agent.LightweightAgentTests'],
                   cwd=source_root, env=visual_tests, check=True, timeout=120)
    report['visual_runner'] = {**runner, 'simulated_case_passed': True}
    if flash_executor is not None:
        report['flash_executor'] = flash_executor
    if terminal_worker is not None:
        raw = (installation / '_internal/terminal-worker/source.json').read_bytes()
        if hashlib.sha256(raw).hexdigest() != terminal_worker['manifest_sha256']:
            raise ValueError('Installed terminal worker manifest changed during verification')
        report['terminal_worker'] = {**terminal_worker, 'manifest_json': raw.decode('utf-8')}

    report.update(check_crypto_sources(installation))
    report['native_visual_checks'] = check_pixel_executable(installation / 'decklab-mcp-gateway.exe')

    if station_desktop is not None:
        if component.exists():
            raise ValueError('station-only installer unexpectedly contains the desktop component')
        digest = hashlib.sha256(station_desktop.read_bytes()).hexdigest()
        subprocess.run([str(installation / 'decklab.exe'), 'update', '--desktop-archive',
                        str(station_desktop.resolve()), '--sha256', digest], check=True, timeout=120)
        report['desktop_sha256'] = digest
    try:
        verify_desktop_component(component, edition)
        runtime = component / DESKTOP_RUNTIME
        inspect_desktop_runtime(runtime, 'windows-amd64')
        report['desktop_runtime_manifest_sha256'] = hashlib.sha256((runtime / DESKTOP_MANIFEST).read_bytes()).hexdigest()
        for test in ('test_windows_mcp.py', 'test_desktop_security.py'):
            subprocess.run([sys.executable, str(Path(__file__).with_name(test)),
                            '--executable', str(installation / 'decklab.exe')], check=True, timeout=120)
    finally:
        if station_desktop is not None:
            shutil.rmtree(component)
    if station_titanx is not None:
        digest = hashlib.sha256(station_titanx.read_bytes()).hexdigest()
        subprocess.run([str(installation / 'decklab.exe'), 'update', '--titanx-archive',
                        str(station_titanx.resolve()), '--sha256', digest], check=True, timeout=120)
        if not installed_titanx(installation, __version__):
            raise ValueError('The verified TitanX archive was not installed on the matching station')
        report['titanx_sha256'] = digest
    report['python_inventory'] = inventory(installation)
    return report


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('installation', type=Path)
    parser.add_argument('installer', type=Path)
    parser.add_argument('staging', type=Path)
    parser.add_argument('result', type=Path)
    parser.add_argument('--station-desktop', type=Path, help='Validate an installed station with the exact desktop ZIP')
    parser.add_argument('--station-titanx', type=Path, help='Validate an internal station with the exact TitanX ZIP')
    args = parser.parse_args()
    result = inspect(args.installation, args.installer, args.staging, args.station_desktop, args.station_titanx)
    args.result.write_text(json.dumps(result, indent=2) + '\n', encoding='utf-8')
