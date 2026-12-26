#!/usr/bin/env python3
"""Build a private K3 RAM-only download environment, without accessing a board.

The supplied U-Boot commit owns the volatile download profile. The pinned
FSBL loads U-Boot directly from the vendor USB FIT, without a resident SBI.
"""
import argparse
import hashlib
import json
import os
import re
from pathlib import Path
import shutil
import subprocess
import tarfile
import tempfile


def digest(path):
    return hashlib.sha256(Path(path).read_bytes()).hexdigest()


def check_download_fit(path):
    """SPL prefers firmware over loadables. Check the actual boot target on every board."""
    def read(*args):
        return subprocess.check_output(['fdtget', *args], text=True).split()

    images = set(read('-l', path, '/images'))
    configs = read('-l', path, '/configurations')
    if ('opensbi' in images or 'uboot' not in images or not configs
            or read(path, '/images/uboot', 'os') != ['u-boot']):
        raise ValueError('expected a direct K3 USB U-Boot FIT')
    for name in configs:
        node = '/configurations/' + name
        dtb = read('-d', '', path, node, 'fdt')
        if ('firmware' in read('-p', path, node)
                or read('-d', '', path, node, 'loadables') != ['uboot']
                or len(dtb) != 1 or dtb[0] not in images
                or read(path, '/images/' + dtb[0], 'type') != ['flat_dt']):
            raise ValueError('unexpected K3 USB boot target in ' + name)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--source', type=Path, required=True)
    parser.add_argument('--commit', required=True, help='U-Boot revision containing the DeckLab download profile')
    parser.add_argument('--cross-compile', required=True)
    parser.add_argument('--fsbl', type=Path, required=True)
    parser.add_argument('--fsbl-sha256', required=True)
    parser.add_argument('--output', type=Path, required=True)
    parser.add_argument('--jobs', type=int, default=8)
    parser.add_argument('--log-max-level', type=int, choices=range(10),
                        help='compile main U-Boot logs up to this level for a diagnostic build')
    parser.add_argument('--log-default-level', type=int, choices=range(10),
                        help='override the main U-Boot console threshold for a diagnostic build')
    args = parser.parse_args()
    if digest(args.fsbl) != args.fsbl_sha256 or not 0 < args.fsbl.stat().st_size <= 475136:
        parser.error('FSBL checksum or BootROM size limit mismatch')
    if args.output.exists():
        parser.error('output directory already exists; use a new versioned build directory')
    commit = subprocess.check_output(['git', '-C', str(args.source), 'rev-parse', args.commit], text=True).strip()
    args.output.mkdir(parents=True)
    try:
        with tempfile.TemporaryDirectory(prefix='decklab-k3-ram-') as directory:
            work = Path(directory)
            source, build, fit = work / 'source', work / 'build', work / 'fit'
            source.mkdir()
            with (work / 'source.tar').open('wb') as output:
                subprocess.run(['git', '-C', str(args.source), 'archive', commit], stdout=output, check=True)
            with tarfile.open(work / 'source.tar') as archive:
                archive.extractall(source)
            kit = Path(__file__).resolve().parents[1] / 'packaging/flash-components/common/flash-loaders'
            speed_patch = kit / 'patches/0002-k3-ram-fastboot-speed-follows-oem-speed.patch'
            usb3_patch = kit / 'patches/0003-k3-ram-usb3-fixes.patch'
            gpt_patch = kit / 'patches/0004-fastboot-limit-gpt-probe.patch'
            logging_profile = kit / 'LOGGING.config'
            if args.log_max_level is not None or args.log_default_level is not None:
                logging = logging_profile.read_text()
                for name, level in (('LOG_MAX_LEVEL', args.log_max_level),
                                    ('LOG_DEFAULT_LEVEL', args.log_default_level)):
                    if level is None:
                        continue
                    logging, count = re.subn(
                        rf'^CONFIG_{name}=\d+$', f'CONFIG_{name}={level}', logging, flags=re.MULTILINE)
                    if count != 1:
                        raise RuntimeError(f'expected exactly one CONFIG_{name} in the logging profile')
                logging_profile = work / logging_profile.name
                logging_profile.write_text(logging)
            for patch in (speed_patch, usb3_patch, gpt_patch):
                subprocess.run(['patch', '--batch', '--forward', '--fuzz=0', '-p1', '-i', str(patch)],
                               cwd=source, check=True)
            media = kit / 'patches/deckmedia.c'
            (source / 'cmd/deckmedia.c').write_bytes(media.read_bytes())
            with (source / 'cmd/Makefile').open('a') as makefile:
                makefile.write('\nobj-y += deckmedia.o\n')
            profile = source / 'configs/decklab-k3-download.config'
            environment = source / 'board/spacemit/k3/decklab-download.env'
            template = source / 'board/spacemit/k3/configs/uboot_fdt.its'
            (args.output / 'BUILD-INPUT.json').write_text(json.dumps({
                'uboot_commit': commit, 'profile': profile.name, 'profile_sha256': digest(profile),
                'default_env_sha256': digest(environment), 'fsbl_sha256': args.fsbl_sha256,
                'cross_compile': args.cross_compile, 'configuration': 'k3_defconfig', 'ram_only': True,
                'ddr_training_persistence': False, 'target': 'u-boot.bin', 'jobs': args.jobs,
                'fit_template_sha256': digest(template),
                'logging_profile_sha256': digest(logging_profile),
                'usb_speed_patch_sha256': digest(speed_patch),
                'usb3_patch_sha256': digest(usb3_patch),
                'gpt_probe_patch_sha256': digest(gpt_patch),
                'removable_media_sha256': digest(media),
                'source_date_epoch': os.environ.get('SOURCE_DATE_EPOCH'),
            }, indent=2) + '\n')
            with (args.output / 'build.log.txt').open('w') as log:
                command = ['make', 'O=' + str(build), 'CROSS_COMPILE=' + args.cross_compile]
                subprocess.run(command + ['k3_defconfig'], cwd=source, check=True, stdout=log, stderr=subprocess.STDOUT)
                subprocess.run([str(source / 'scripts/kconfig/merge_config.sh'), '-m', '-O',
                                str(build), str(build / '.config'), str(profile), str(logging_profile)],
                               cwd=source, check=True, stdout=log, stderr=subprocess.STDOUT)
                # SPL calls the image in M-mode. Use the SoC watchdog for reset.
                subprocess.run([str(source / 'scripts/config'), '--file', str(build / '.config'),
                                '--set-str', 'DEFAULT_ENV_FILE', str(environment),
                                '-d', 'RISCV_SMODE', '-e', 'RISCV_MMODE', '-d', 'SMP'], check=True)
                ec_config = [str(source / 'scripts/config'), '--file', str(build / '.config')]
                for symbol in ('ESPI', 'DM_ESPI', 'ESPI_SPACEMIT_K3', 'CROS_EC', 'CROS_EC_ESPI', 'CMD_CROS_EC'):
                    ec_config.extend(['-e', symbol])
                subprocess.run(ec_config, check=True)
                subprocess.run(command + ['olddefconfig'], cwd=source, check=True, stdout=log, stderr=subprocess.STDOUT)
                configuration = (build / '.config').read_text()
                configured_symbols = set(configuration.splitlines())
                (args.output / 'CONFIGURATION.txt').write_text(
                    configuration.replace(str(environment), str(environment.relative_to(source))))
                required_logging = logging_profile.read_text().splitlines()
                for expected in (*required_logging,
                                 '# CONFIG_BOARD_LATE_INIT is not set',
                                 '# CONFIG_ENV_IS_IN_MMC is not set',
                                 '# CONFIG_ENV_IS_IN_UFS is not set',
                                 '# CONFIG_ENV_IS_IN_MTD is not set',
                                 'CONFIG_ENV_IS_NOWHERE=y', 'CONFIG_USE_DEFAULT_ENV_FILE=y',
                                 'CONFIG_RISCV_MMODE=y', 'CONFIG_SYSRESET_WATCHDOG=y',
                                 'CONFIG_SYSRESET_WATCHDOG_AUTO=y', 'CONFIG_WDT_SPACEMIT=y',
                                 'CONFIG_FASTBOOT_UUU_SUPPORT=y', 'CONFIG_FASTBOOT_CMD_OEM_SPEED=y',
                                 'CONFIG_BOOTDELAY=-2', 'CONFIG_PCI_INIT_R=y',
                                 'CONFIG_CMD_UNZIP=y', 'CONFIG_GZIP=y', 'CONFIG_CMD_BOOTI=y'):
                    if expected not in configured_symbols:
                        raise RuntimeError('required stock RAM configuration missing: ' + expected)
                for forbidden in ('CONFIG_SBI=y', 'CONFIG_SYSRESET_SBI=y', 'CONFIG_SMP=y',
                                  'CONFIG_CMD_UNZSTD=y', 'CONFIG_CMD_BGBLK=y',
                                  'CONFIG_FASTBOOT_FOLLOW_SPL_USB_SPEED=y'):
                    if forbidden in configured_symbols:
                        raise RuntimeError('unexpected download configuration: ' + forbidden)
                subprocess.run(command + ['-j%d' % args.jobs, 'u-boot.bin'], cwd=source, check=True, stdout=log, stderr=subprocess.STDOUT)
                elf = (build / 'u-boot').read_bytes()
                if b'bootcmd=while true; do fastboot 0; done\x00' not in elf or b'bootcmd=run autoboot' in elf:
                    raise RuntimeError('compiled default environment is not Fastboot-only')
                shutil.copyfile(build / 'u-boot', args.output / 'u-boot.elf')
                symbols = subprocess.check_output([args.cross_compile + 'nm', '--defined-only',
                    str(build / 'u-boot')], text=True)
                if any(name in symbols for name in ('board_late_init', 'save_ddr_training_info',
                        'set_dev_serial_no', 'fastboot_decklab_', '__u_boot_list_2_cmd_2_unzstd',
                        '__u_boot_list_2_cmd_2_bgblk')):
                    raise RuntimeError('unexpected provisioning/custom loader symbol in stock RAM build')
                (args.output / 'SAFETY-CHECK.txt').write_text(
                    'U-Boot source archive includes the pinned download profile.\n'
                    'Native Kconfig disables board late-init and persistent env.\n'
                    'Compiled symbols exclude board late-init, DDR persistence and serial provisioning.\n')

                (fit / 'configs').mkdir(parents=True)
                (fit / 'dtb').mkdir()
                description = fit / 'configs/uboot_fdt.its'
                shutil.copyfile(template, description)
                its = description.read_text()
                def lzo(incoming, outgoing):
                    # lzop records the file mode and mtime in its header.
                    if 'SOURCE_DATE_EPOCH' in os.environ:
                        incoming.chmod(0o644)
                        os.utime(incoming, (int(os.environ['SOURCE_DATE_EPOCH']),) * 2)
                    with outgoing.open('wb') as output:
                        subprocess.run(['lzop', '-9', '-c', str(incoming)], stdout=output, stderr=log, check=True)
                lzo(build / 'u-boot-nodtb.bin', fit / 'u-boot-nodtb.bin.lzo')
                dtbs = build / 'arch/riscv/dts'
                for member in set(re.findall(r'/incbin/\(\"\.\./dtb/([A-Za-z0-9_.-]+\.dtb(?:\.lzo)?)\"\)', its)):
                    destination = fit / 'dtb' / member
                    if member.endswith('.lzo'):
                        lzo(dtbs / member.removesuffix('.lzo'), destination)
                    else:
                        shutil.copyfile(dtbs / member, destination)
                (args.output / 'k3').mkdir()
                subprocess.run([str(build / 'tools/mkimage'), '-f', str(fit / 'configs/uboot_fdt.its'),
                    str(args.output / 'k3/u-boot.itb')], check=True, stdout=log, stderr=subprocess.STDOUT)
                check_download_fit(args.output / 'k3/u-boot.itb')
            shutil.copyfile(args.fsbl, args.output / 'k3/FSBL.bin')
            shutil.copyfile(environment, args.output / 'RAM-ENV.txt')
            shutil.copyfile(logging_profile, args.output / logging_profile.name)
            shutil.copyfile(source / 'Licenses/gpl-2.0.txt', args.output / 'COPYING.txt')
            materials = {'protocol': 'spacemit-ram-v1'}
            for kind, name in (('fsbl', 'k3/FSBL.bin'), ('uboot', 'k3/u-boot.itb')):
                materials[kind] = {'file': name, 'sha256': digest(args.output / name)}
            # Existing stations select this key for identity reads and forced USB 2.0.
            materials['usb2_uboot'] = materials['uboot']
            (args.output / 'manifest.json').write_text(json.dumps({'version': 1, 'families': {'k3': materials}}, indent=2) + '\n')
            (args.output / 'BUILD-INFO.txt').write_text('DeckLab K3 RAM-only download environment\n' +
                'U-Boot source commit: ' + commit + '\nProfile: ' + profile.name + '\n' +
                'FSBL SHA-256: ' + args.fsbl_sha256 + '\nToolchain prefix: ' + Path(args.cross_compile).name + '\n' +
                'Build: k3_defconfig + native RAM configuration, u-boot.bin, compressed multi-DTB FIT\n' +
                'SPL starts the single-hart M-mode U-Boot directly. Reset uses the SoC watchdog.\n' +
                'One loader follows the SPL speed request for both USB 2.0 and USB 3.0.\n' +
                'Raw GPT probe patch: ' + gpt_patch.name + ' SHA-256 ' + digest(gpt_patch) + '\n' +
                'U-Boot logging uses LOGGING.config. The incoming FSBL keeps its own SPL configuration.\n' +
                'DDR training policy: decided by the staged FSBL; board_late_init disabled, so nothing is saved.\n' +
                'Loaders are RAM-only, never partition payloads. NOR map selection does not save env or write storage.\n' +
                'EEPROM: native commands; host restricts TLV 0x83 and verifies physical readback.\n' +
                'Compiled/offline checked; no physical-board acceptance implied.\n')
        print(args.output)
    except BaseException:
        print('Build log and input fingerprints retained in: ' + str(args.output))
        raise


if __name__ == '__main__':
    main()
