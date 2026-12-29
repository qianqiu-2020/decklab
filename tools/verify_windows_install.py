"""Verify files extracted by the real Windows installer and record their checksums."""
import argparse
from concurrent.futures import ThreadPoolExecutor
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
from tools.native_station_assets import SCRIPTS, resource_digests
from tools import build_desktop_worker, stage_windows_native
from tools.verify_release import inspect_complete_install, inspect_edition, verify_frontend_components
from tools.verify_release import browser_source_files, measure_titanx, source_digest
from tools.build_visual_runner import binary_name as visual_runner_binary
from tools.installed_desktop_check import check_pixel_executable
from tools.install_components import verify_internal_flash_executor
from tools.package_desktop_runtime import MANIFEST as DESKTOP_MANIFEST, RESOURCE_PATH
from tools.windows_desktop_component import verify as verify_desktop_component
from tools.release_inputs.titanx_component import DIRECTORY as TITANX_ADDON, installed as installed_titanx
from tools.release_inputs.version import __version__


def inspect(installation, installer, staging, station_desktop=None, station_titanx=None):
    manifest = verify(installation, installed=True)
    if (installation / NAME).read_bytes() != (staging / NAME).read_bytes():
        raise ValueError('Installed file inventory differs from the package build')
    if (installation / 'package-version.txt').read_text(encoding='ascii').strip() != __version__:
        raise ValueError('Installed application version differs from the checked-out version')
    profile = 'station' if station_desktop is not None else 'complete'
    edition = inspect_edition(installation / '_internal')
    source_root = Path(__file__).resolve().parents[1]
    receipts = stage_windows_native.verify(installation)
    verify_frontend_components(installation / '_internal')
    for relative in SCRIPTS:
        source = source_root / relative
        if source.read_bytes().replace(b'\r\n', b'\n') != (installation / '_internal' / relative).read_bytes():
            raise ValueError('Installed source differs from release checkout: ' + relative)
    layout = inspect_complete_install(installation, 'windows-amd64', profile)
    if layout.get('process_model') != 'split':
        raise ValueError('Fresh Windows installations must start the local station by default')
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
    gateway = receipts['gateway']
    browser = browser_source_files({path.removeprefix('_internal/'): item['sha256']
                                    for path, item in manifest['files'].items() if path.startswith('_internal/')})
    report = {'schema': 1, 'profile': profile, 'platform': 'windows-amd64',
              'web_runtime': layout['web_runtime'], 'hermes_image': layout['hermes_image'],
              'native_gateway_sources_sha256': gateway['source']['sha256'],
              'native_gateway_station_registry': gateway.get('station_registry', False),
              'browser_sources_sha256': source_digest(browser), 'browser_source_files': browser,
              'station_resources': resource_digests(installation / '_internal'),
              **receipts['markdown'], 'terminal_engine': layout['terminal_engine'],
              'terminal_worker': receipts['terminal_worker'],
              'process_model': layout['process_model'],
              'version': __version__, 'edition': edition,
              'titanx_worker': bundled_titanx, 'titanx_component': separate_titanx,
              'sha256': hashlib.sha256(installer.read_bytes()).hexdigest(),
              'installer_bytes': installer.stat().st_size,
              'web_host_sha256': manifest['files']['decklab.exe']['sha256'],
              'tray_launcher_sha256': manifest['files']['decklab-tray.exe']['sha256'],
              'manifest_file_bytes': sum(item['size'] for item in manifest['files'].values()),
              'bundle_files': len(manifest['files'])}
    if bundled_titanx:
        from tools.release_inputs.titanx_component import EDGE, validate_files
        files = {name.removeprefix('titanx/') for name in manifest['files'] if name.startswith('titanx/')}
        if files != {EDGE}:
            validate_files(files)
    if flash_executor is not None:
        report['flash_executor'] = flash_executor
    # The embedded runtime is immutable. Its compression estimate can run
    # alongside the probes, which never update an embedded TitanX directory.
    with ThreadPoolExecutor(max_workers=1) as pool:
        if bundled_titanx:
            estimate = pool.submit(measure_titanx, installation / 'titanx', files)
        inspect_runtime(installation, receipts, report, station_desktop, station_titanx)
        if bundled_titanx:
            report['embedded_titanx'] = estimate.result()
    return report


def inspect_runtime(installation, receipts, report, station_desktop, station_titanx):
    source_root = Path(__file__).resolve().parents[1]
    component = installation / 'desktop-component'
    runner = receipts['visual_runner']
    visual_tests = dict(os.environ, PYTHONPATH=str(source_root / 'tests'),
                        DECKLAB_TEST_VISUAL_RUNNER=str(installation.resolve() / visual_runner_binary('windows-amd64')))
    subprocess.run([sys.executable, '-B', '-m', 'unittest', 'test_device_agent.LightweightAgentTests'],
                   cwd=source_root, env=visual_tests, check=True, timeout=120)
    report['visual_runner'] = {**runner, 'simulated_case_passed': True}
    report['native_visual_checks'] = check_pixel_executable(installation / 'decklab.exe')

    if station_desktop is not None:
        if component.exists():
            raise ValueError('station-only installer unexpectedly contains the desktop component')
        digest = hashlib.sha256(station_desktop.read_bytes()).hexdigest()
        subprocess.run([str(installation / 'decklab.exe'), 'update', '--desktop-archive',
                        str(station_desktop.resolve()), '--sha256', digest], check=True, timeout=120)
        report['desktop_sha256'] = digest
    try:
        if station_desktop is not None:
            verify_desktop_component(component, report['edition'])
        worker = (component if station_desktop is not None else installation) / stage_windows_native.WORKER
        report['desktop_worker'] = receipts.get('desktop_worker') or build_desktop_worker.verify(worker, 'windows-amd64')
        runtime = worker / RESOURCE_PATH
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
    if report['python_inventory']['findings']:
        raise ValueError('Python dependencies found following Windows component installation')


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
