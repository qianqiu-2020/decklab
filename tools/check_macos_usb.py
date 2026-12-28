#!/usr/bin/env python3
"""Run the macOS USB checks in a disposable bundle with a memory-only libusb fixture."""
import argparse
import base64
import gzip
import hashlib
import io
import json
import os
from pathlib import Path
import shutil
import socket
import struct
import subprocess
import sys
import tarfile
import tempfile
import time
import zlib
from urllib.error import HTTPError

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT))
from tools import check_macos, macos_flash, package_flash_loaders

K1_EEPROM_QUERY = 'getvar:decklab-eeprom-serial'


def check_targets(api, directory, token, *, internal=False):
    def scan():
        result = api('/api/flash-discover')
        items = [t for t in result['targets'] if t['present']]
        if not result['available'] or len(items) != 2:
            raise RuntimeError('Expected only the two fixture boards')
        return {t['usb']['usb_serial']: t for t in items}

    before = scan()
    for chip, path, speed in [('k1', [256, 4], 3), ('k3', [1, 2, 3], 4)]:
        serial = 'test-' + chip + '-001'
        item = before[serial]
        if item['usb']['port_path'] != path or item['usb_link_speed'] != speed or item['serial']:
            raise RuntimeError('Unexpected port, speed or premature board binding')
        reply = api('/api/flash-target', {'target_id': item['id'], 'target_generation': item['generation']})
        target, caps = reply['target'], reply['capabilities']
        if (target['mode'] != 'bootrom' or target['chip'] != chip or target['serial'] != serial
                or not target['supported'] or not caps['bootrom_preview_supported']
                or caps['eeprom_identity_write_supported'] is not internal or not caps['eeprom_identity_supported']):
            raise RuntimeError('Unexpected selected board or write capabilities')

    packet = api('/mcp', dict(jsonrpc='2.0', id=2, method='tools/call',
                              params={'name': 'list_flash_targets', 'arguments': {}}), token)
    visible = packet['result']['structuredContent']['targets']
    if {(t['serial'], t['id'], t['generation']) for t in visible if t['present']} != {
            (serial, item['id'], item['generation']) for serial, item in before.items()}:
        raise RuntimeError('MCP USB targets differ from the Web API')
    (directory / 'fixture-replug').touch()
    after = scan()
    old, new = before['test-k3-001'], after['test-k3-001']
    if (old['usb']['usb_address'] != new['usb']['usb_address'] or old['generation'] == new['generation']
            or new['serial'] or after['test-k1-001']['generation'] != before['test-k1-001']['generation']):
        raise RuntimeError('USB address reuse retained a stale identity or changed the other board')
    try:
        api('/api/flash-target', {'target_id': old['id'], 'target_generation': old['generation']})
    except HTTPError as error:
        with error:
            if error.code not in (404, 409):
                raise
    else:
        raise RuntimeError('Stale USB target accepted after reconnect')
    print('OK: Web and MCP agree on K1/K3 identity, ports and speed. Reused address rejected.')
    return after


def fixture_gpt(last_lba):
    # 8 MiB, 512-byte sectors. Only the 1 MiB prefix crosses the USB link.
    prefix = bytearray(1 << 20)
    prefix[510:512] = b'\x55\xaa'
    struct.pack_into('<B3xII', prefix, 450, 0xee, 1, 16383)
    entries = bytearray(128 * 128)
    struct.pack_into('<16s16sQQQ72s', entries, 0, b'x' * 16, b'y' * 16, 2048, last_lba, 0, 'rootfs'.encode('utf-16le'))
    prefix[1024:1024 + len(entries)] = entries
    struct.pack_into('<8sIIIIQQQQ16sQIII', prefix, 512, b'EFI PART', 65536, 92, 0, 0, 1, 16383,
                     34, 16350, b'd' * 16, 2, 128, 128, zlib.crc32(entries))
    struct.pack_into('<I', prefix, 528, zlib.crc32(prefix[512:604]))
    return prefix


def check_stream_limits(api, binding, caps):
    # Check effective station capabilities, including support inferred for old
    # executors. A preparation request cannot download an image, and a live
    # loader cannot start a second preparation even if the feature gate fails.
    if not caps['stream_flash_supported'] or caps['stream_prepare_only']:
        raise RuntimeError('Expected URL system support on the live loader')
    if caps['stream_nor_supported']:
        if not caps['stream_flash_extended']:
            raise RuntimeError('URL NOR advertised without extended streaming')
        return
    for index, media in enumerate((['nor'], ['system', 'nor'])):
        preview = dict(binding, request_id=f'{index + 1:024x}', media=media,
                       prepare_only=True, url='https://images.example.test/board.tar.gz')
        try:
            api('/api/flash-stream', preview)
        except HTTPError as error:
            with error:
                if error.code != 409 or '普通刷机' not in json.load(error).get('error', ''):
                    raise
        else:
            raise RuntimeError('Unsupported URL NOR operation admitted')
    print('OK: URL NOR and combined requests rejected before writing, ordinary mode suggested')


def check_builtin_preview(api, preview, task_id, plan, before, mismatch):
    # Like the Web client, recover the original preview and verify the new USB
    # generation before submitting the plan. Never submit on a failed handoff.
    serial, target = preview['serial'], preview['target_id']
    original = api('/api/task?request_id=' + preview['request_id'] + '&serial=' + serial)['task']
    flash = original['flash']
    if (original['id'] != task_id or original['request_id'] != preview['request_id']
            or not flash['bootrom_preview'] or flash['request_serial'] != serial
            or ((original.get('result') or {}).get('plan') or {}) != plan
            or flash['target_id'] != target or flash['target_generation'] != preview['target_generation']
            or before.count('continue') != 2 or 'claim-k3' in before or K1_EEPROM_QUERY not in before):
        raise RuntimeError('Missing K1 BootROM preview or board check')
    if mismatch:
        if (original['state'] != 'failed' or plan.get('ready') or before.count(K1_EEPROM_QUERY) != 1
                or '目标设备或存储布局已变化' not in original['error']):
            raise RuntimeError('Expected K1 EEPROM mismatch before writing')
        print('OK: K1 built-in loader rejected a different EEPROM on the same USB device')
        return None
    generation = flash['prepared_target_generation']
    if (original['state'] != 'completed' or plan['binding_revision'] != preview['binding_revision']
            or not flash['prepared_loader_observed'] or not generation or generation == preview['target_generation']):
        raise RuntimeError('Missing original K1 loader handoff')
    caps = api(f'/api/flash-capabilities?target_id={target}&target_generation={generation}&serial={serial}')
    if (not caps['present'] or not caps['supported'] or caps['mode'] != 'loader' or caps['board_serial'] != serial
            or caps['target_generation'] != generation or caps['target_id'] != target
            or caps['binding_revision'] != preview['binding_revision']):
        raise RuntimeError('K1 firmware loader does not match the original preview')
    return generation


def station_flash(api, directory, targets, content, *, chip, readback, corrupt=False, card=None, package='system',
                  reset_ack=None, builtin_board=None, direct_card=False):
    """None skips reboot. True and False request it with and without acknowledgement, respectively.
    Set direct_card to start inventory in BootROM, before a separate EEPROM read.
    Set builtin_board to 'same' or 'other' for a direct K1 BootROM firmware preview.
    """
    def finish(task, state='completed'):
        done = check_macos.retry(lambda: api('/api/task?id=' + task['id'])['task'],
                                 lambda t: t['state'] in ('completed', 'failed', 'cancelled'),
                                 'USB task did not finish')
        if done['state'] != state:
            raise RuntimeError(f"Unexpected USB task state {done['state']}: {done.get('error', '')}")
        return done['result'] if state == 'completed' else done.get('result') or {}

    serial = 'test-' + chip + '-001'
    target = targets[serial]
    k1 = chip == 'k1'
    if direct_card and not k1:
        # USB descriptors are normalized, while both BootROM and EEPROM
        # retain the original board serial across the USB 3 bus change.
        serial = serial.upper()
    system = package != 'nor'
    firmware = package != 'system'
    reset = reset_ack is not None
    disk_id = 'mmc:2' if k1 else 'scsi:0'
    expected_path = [256, 4] if k1 else [10, 2, 3]
    expected_instance = 'fedcba9876543212' if k1 else '000000000000000d'
    loader_identity(directory, serial)
    # The executor changes only the first byte from BootROM (0) to the second loader (2).
    # Only an explicit fifth byte 'r' acknowledges reboot. Older fixtures reject it.
    stage = '0' + chip[-1] + ('!' if corrupt else '-') + ('n' if firmware else '')
    if reset_ack:
        stage = stage.ljust(4, '-') + 'r'
    if direct_card and not k1:
        stage = stage.ljust(5, '-') + 'u'
    if builtin_board is not None:
        # A firmware-only preview goes directly from BootROM to the flash loader.
        # Byte six selects the original or a different physical EEPROM.
        if not k1 or package != 'nor' or card or readback or corrupt:
            raise ValueError('Expected a K1 firmware-only fixture')
        stage = stage.ljust(5, '-') + {'same': 'b', 'other': 'x'}[builtin_board]
    (directory / 'fixture-stage').write_text(stage)
    current = dict(target_id=target['id'], target_generation=target['generation'])
    reply = api('/api/flash-target', current)
    binding = current.copy()
    if builtin_board is None:
        (directory / 'table.raw').write_bytes(fixture_gpt(8191))
        (directory / 'fresh.raw').write_bytes(fixture_gpt(16350))
    if builtin_board is None and not direct_card:
        identity = dict(current, action='eeprom-read', request_id='560526a0adc844c88fb69681')
        job = api('/api/flash-target', identity)['task']
        read = finish(job)
        if (not read['cleanup_confirmed'] or read['write_result'] != 'not-started' or read['serial'] != serial
                or (not k1 and read.get('previous_target_generation') != target['generation'])
                or read['target_generation'] == target['generation'] or read['usb']['port_path'] != expected_path
                or read['usb']['usb_instance'] != expected_instance
                or api('/api/flash-target', identity)['task']['id'] != job['id']):
            raise RuntimeError('Unexpected board, stale connection or duplicated RAM handoff')
        binding = dict(target_id=read['target_id'], target_generation=read['target_generation'])
        reply = api('/api/flash-target', binding)
    live = reply['target']
    mode = 'bootrom' if builtin_board is not None or direct_card else 'loader'
    if live['serial'] != serial or not live['supported'] or live['mode'] != mode:
        raise RuntimeError('Unexpected verified board or USB mode')
    binding.update(serial=serial, binding_revision=1)
    if card:
        from tools.check_macos_cards import check_card
        return check_card(api, directory, binding, content, finish, chip=chip, slot=card[0], mode=card[1],
                          readback=readback, corrupt=corrupt, direct=direct_card)
    if not firmware:
        if not readback and not reset:
            check_stream_limits(api, binding, reply['capabilities'])
        disk = dict(binding, kind='nor-backup', request_id='127967cb0d492198be351848', inventory_only=True, read_system=True)
        inventory = finish(api('/api/task-start', disk)['task'])['storage_inventory']
        storage, = inventory['storages']
        if (not inventory['read_only'] or inventory['default_storage'] != ('' if k1 else disk_id)
                or storage['id'] != disk_id
                or not storage['capacity_verified'] or storage['size'] != 8 << 20
                or storage['partitions'] != [dict(name='rootfs', offset=1 << 20, size=3 << 20)]):
            raise RuntimeError('Unexpected disk inventory')

    def upload(name, data):
        meta = api('/api/artifact-create', dict(binding, name=name, size=len(data)))['artifact']
        body = dict(id=meta['id'], serial=serial)
        api('/api/artifact-append', dict(body, offset=0, data_b64=base64.b64encode(data).decode()))
        api('/api/artifact-seal', body)
        return meta['id']

    preview = dict(binding, mode='full', request_id='b8261d7cf3debc080bf56c78')
    if builtin_board is not None:
        preview['loader_source'] = 'builtin'
    if system:
        preview['target_storage'] = disk_id
    if package == 'both':
        preview['firmware_table'] = 'partition_4M.json' if k1 else 'partition_8M.json'
        content = fixture_image(chip, firmware=preview['firmware_table'])
    if package in ('nor', 'separate'):
        archive = fixture_image(chip, system=False, firmware='partition_nor.json')
        if system:
            preview['firmware_artifact_id'] = upload('firmware.tar.gz', archive)
        else:
            content = archive
    preview['artifact_id'] = upload('board.tar.gz', content)
    if readback:
        preview['verify'] = 'required'
    if reset:
        if not reply['capabilities']['reset_after_supported']:
            raise RuntimeError('Missing loader reset support')
        preview['reset_after'] = True
    log = directory / 'fixture-journal'
    writes = ('UCmd:gpt write ', 'UCmd:scsi write ', 'UCmd:mmc write ', 'flash:', 'UCmd:mtd erase ', 'UCmd:mtd write ')
    blocked = k1 and firmware and readback  # The fixture needs a new MTD mapping.
    job = api('/api/flash-plan', preview)['task']
    mismatch = builtin_board == 'other'
    plan = finish(job, 'failed' if blocked or mismatch else 'completed').get('plan') or {}
    before = log.read_text().splitlines()
    if any(line.startswith(writes) or line == 'reboot' for line in before):
        raise RuntimeError('Preview wrote storage or requested a reboot')
    if builtin_board is not None:
        generation = check_builtin_preview(api, preview, job['id'], plan, before, mismatch)
        if mismatch:
            return
        binding['target_generation'] = generation
    if blocked:
        failed = api('/api/task?request_id=' + preview['request_id'] + '&serial=' + serial)['task']
        if (failed['id'] != job['id'] or failed['state'] != 'failed' or plan.get('ready')
                or '回读' not in failed['error']):
            raise RuntimeError('Expected K1 layout verification rejection')
        print(f'OK: K1 {package} with mandatory readback stopped before writing')
        return

    parts = []
    if firmware:
        parts = ['mtd', 'bootinfo', 'fsbl', 'env'] if k1 else ['bootinfo', 'fsbl', 'env', 'esos']
        parts += ['opensbi', 'uboot']
    if (not plan['ready'] or plan.get('physical_storage', '') != (disk_id if system else '')
            or plan['board_serial'] != serial or plan['verify'] != ('required' if readback else 'none')
            or plan['reset_after'] is not reset or plan['target_id'] != binding['target_id']
            or plan['target_generation'] != binding['target_generation']
            or [w['target'] for w in plan['writes']] != parts + (['gpt', 'rootfs'] if system else [])):
        raise RuntimeError('Unexpected preview, board, disk or firmware layout')
    submit = dict(binding, kind='flash', plan_id=plan['plan_id'], request_id='60005473fe8030a06aface82')
    job = api('/api/task-start', submit)['task']
    state = 'failed' if corrupt or reset_ack is False else 'completed'
    receipt = finish(job, state)
    original = api('/api/task?request_id=' + submit['request_id'] + '&serial=' + serial)['task']
    flash = original['flash']
    if (original['id'] != job['id'] or original['request_id'] != submit['request_id'] or original['state'] != state
            or original['result'] != receipt or not flash['cleanup_confirmed']
            or flash['request_serial'] != serial or flash['target_id'] != binding['target_id']
            or flash['target_generation'] != binding['target_generation'] or flash['binding_revision'] != 1
            or receipt['plan_digest'] != plan['digest'] or receipt['plan_id'] != plan['plan_id']
            or receipt['written_bytes'] != sum(w['size'] if w['target'] in parts else w['write_size']
                                               for w in plan['writes'])):
        raise RuntimeError('Unmatched write receipt')
    if not reset and not corrupt and api('/api/task-start', submit)['task']['id'] != job['id']:
        raise RuntimeError('Repeated submission created another task')
    if corrupt and system:
        after = 0
        while True:
            page = api(f"/api/flash-events?id={job['id']}&after={after}")
            if any(e.get('code') == 'verify-failed' for e in page['events']):
                break
            if not page['has_more'] or page['next_after'] <= after:
                raise RuntimeError('Missing readback failure in station flash events')
            after = page['next_after']
    lines = log.read_text().splitlines()
    other = 'claim-k3' if k1 else 'claim-k1'
    slot = disk_id.replace(':', ' ')
    address = '8000000' if k1 else '140100000'
    write = 'UCmd:mmc write 8000000 800 aa0' if k1 else 'UCmd:scsi write 140000000 800 aa0'
    commands = ['flash:' + name if k1 else
                f"UCmd:mtd erase {name} 0 1000 && mtd write {name} 140000000 0 {row['write_size']:x}"
                for name, row in zip(parts, plan['writes'])]
    if system:
        commands.extend([f"UCmd:gpt write {slot} 'name=rootfs,start=1048576,size=7323136;'", write])
    if reset:
        commands.append('reboot')
    actual = [line for line in lines if line.startswith(writes) or line == 'reboot']
    if (other in lines or lines.count('continue') != 2 or lines.count('oem speed:super-speed') != int(not k1)
            or actual != commands or lines.count(f'oem read:mem 0x{address} 0x54000') != int(system and readback)):
        raise RuntimeError('Unexpected USB target, write or reboot order, or readback count')
    if builtin_board is not None:
        # An unsupported raw-GPT capability probe returns no disk data.
        disk_commands = ('UCmd:', 'oem read:mem ', 'oem read:__decklab_raw_disk_partition_table_probe__ ')
        if (any(line.startswith(disk_commands) for line in lines)
                or K1_EEPROM_QUERY not in lines[len(before):lines.index('flash:mtd')]):
            raise RuntimeError('K1 firmware write accessed a disk or skipped the live EEPROM check')
    if reset:
        boot = 'reset-command-acknowledged' if reset_ack else 'unknown'
        if (receipt['boot_result'] != boot or flash['boot_result'] != boot
                or flash['write_result'] != receipt['write_result'] or flash['verify_result'] != receipt['verify_result']):
            raise RuntimeError('Unexpected post-write reset receipt')
    # K3 can read the original NOR before erasing it. Only the read after
    # the last NOR write is a verification of the new image.
    if firmware:
        after_nor = lines[lines.index(commands[len(parts) - 1]) + 1:]
        nor_reads = sum(line.startswith(('oem read:mtd ', 'UCmd:mtd read ')) for line in after_nor)
        if nor_reads != int(readback):
            raise RuntimeError('Unexpected NOR verification count')
    # Identity and layout checks still read before writing. After the rootfs
    # write, the default path must not request either readback chunk.
    if system and not readback and any('mmc read ' in line or 'scsi read ' in line or line.startswith('oem read:mem ')
                                       for line in lines[lines.index(write) + 1:]):
        raise RuntimeError('Default write triggered a system readback')
    expected = ('completed', 'verified' if readback else 'not-requested')
    if corrupt:
        expected = ('completed', 'failed') if firmware else ('unknown', 'unavailable')
    components = receipt.get('component_results', {})
    if system and firmware and set(components) != {'system', 'nor'}:
        raise RuntimeError('Missing per-medium receipts')
    for result in [receipt, *components.values()]:
        if (result['write_result'], result['verify_result']) != expected:
            raise RuntimeError('Unexpected write or verification outcome')
    summary = ('corruption rejected without retry' if corrupt else
               'readback verified' if readback else 'readback off by default')
    if reset:
        summary += ', reboot ' + receipt['boot_result']
    source = 'BootROM and built-in loader' if builtin_board is not None else 'station EEPROM'
    print(f'OK: {chip.upper()} {source}, preview and {package}, {summary}')


def check_archive_integrity(call, directory, sample):
    # Exercise both the original member and the drain after tar end markers.
    # The preview reader mistook an eight-byte missing trailer for clean EOF.
    original = sample.read_bytes()
    extra = gzip.compress(b'', mtime=0)
    wrong_crc = bytearray(original)
    wrong_crc[-8] ^= 1
    for name, content, valid in [
        ('valid-chain', original + extra, True),
        ('cut', original[:-8], False),
        ('cut-chain', (original + extra)[:-8], False),
        ('wrong-crc', bytes(wrong_crc), False),
    ]:
        source = directory / (name + '.tar.gz')
        source.write_bytes(content)
        workspace = directory / name
        digest = hashlib.sha256(content).hexdigest()
        artifact = dict(path=str(source), name=source.name, size=len(content), sha256=digest)
        request = dict(workspace=str(workspace), artifact=artifact,
                       max_expanded_bytes=32 << 20, max_cache_bytes=64 << 20)
        events, _ = call('prepare-image', failure=not valid, **request)
        receipt = workspace / ('prepared-' + digest + '.json')
        if receipt.exists() != valid:
            raise RuntimeError('Unexpected preparation receipt for ' + name)
        if not valid:
            continue
        if events[-1]['result']['artifact_sha256'] != digest:
            raise RuntimeError('Unexpected prepared image')
        # Revalidate a marker made by the earlier reader exactly once.
        record = json.loads(receipt.read_bytes())
        del record['checked_gzip']
        receipt.write_text(json.dumps(record), encoding='utf-8')
        for index in range(2):
            rows, _ = call('prepare-image', **request)
            if (not rows[-1]['result']['reused'] or not json.loads(receipt.read_bytes()).get('checked_gzip')
                    or (index == 1 and len(rows) != 1)):
                raise RuntimeError('Unexpected cache handling for ' + name)
    print('OK: gzip member chain, cut trailers, CRC, and previous preparation cache')


def fixture_image(chip, *, system=True, firmware=None):
    family = 'k1x' if chip == 'k1' else chip
    recipe = b"""version: 1.0
support: [CHIP]
actions:
  - stage: {file: factory/FSBL.bin}
  - continue: {timeout: {seconds: 1}}
  - stage: {file: u-boot.itb}
  - continue: {timeout: {seconds: 1}}
  - multi_flash:
      timeout: {minutes: 10}
      relate_partition: ['partition_universal.json']
""".replace(b'CHIP', family.encode())
    files = {'fastboot.yaml': recipe, 'factory/FSBL.bin': b'stage one', 'u-boot.itb': b'stage two'}
    if system:
        table = dict(version='1.0', format='gpt', partitions=[
            dict(name='rootfs', offset='1M', size='-', image='rootfs.ext4')])
        files['partition_universal.json'] = json.dumps(table).encode()
        files['rootfs.ext4'] = b'fixture ' * 174080
    if firmware:
        if not system:
            recipe = recipe.replace(b'partition_universal.json', firmware.encode())
            files['fastboot.yaml'] = recipe.replace(b'  - multi_flash:',
                                                   b'  - getvar: {args: mtd-size}\n  - multi_flash:')
        k1 = chip == 'k1'
        layout = [('bootinfo', 'factory/bootinfo_spinor.bin', 128),
                  ('fsbl', 'factory/FSBL.bin', 256 if k1 else 512), ('env', 'env.bin', 64)]
        if not k1:
            layout.append(('esos', 'esos.itb', 1024))
        layout += [('opensbi', 'fw_dynamic.itb', 192 if k1 else 384), ('uboot', 'edk2.itb', 3456 if k1 else 4096)]
        partitions = []
        offset = 0
        for name, image, kib in layout:
            files.setdefault(image, (name.encode() + b'\n') * 64)
            size = f'{kib // 1024}M' if kib % 1024 == 0 else f'{kib}K'
            partitions.append(dict(name=name, image=image, size=size, offset=f'{offset}K' if offset else '0'))
            offset += kib
        files[firmware] = json.dumps(dict(format='mtd', partitions=partitions)).encode()
    buffer = io.BytesIO()
    with tarfile.open(fileobj=buffer, mode='w:gz') as tar:
        for name, data in files.items():
            desc = tarfile.TarInfo('bundle/' + name)
            desc.size = len(data)
            tar.addfile(desc, io.BytesIO(data))
    return buffer.getvalue()


def standard_flash(call, directory, device, chip):
    directory.mkdir()
    source = directory / 'board image.tar.gz'
    source.write_bytes(fixture_image(chip))
    family = 'k1x' if chip == 'k1' else chip
    storage = dict(id='mmc0', sector_size=512, size_getvar='blk-size', layout_target='gpt',
                   package_tables=['partition_universal.json'], sparse=True,
                   partitions=[dict(name='rootfs', offset=1 << 20, size=3 << 20, size_getvar='partition-size:rootfs')])
    profile = dict(id='fixture-profile', package_support=family, identity={'product': 'fixture'}, storages=[storage])
    artifact = dict(path=str(source), name=source.name, size=source.stat().st_size,
                    sha256=hashlib.sha256(source.read_bytes()).hexdigest())
    req = dict(device=device, endpoint='fixture-port', board_serial=device['usb_serial'], profile=profile,
               verify='if-supported', mode='full', workspace=str(directory / 'cache'), artifact=artifact,
               max_expanded_bytes=32 << 20, max_cache_bytes=64 << 20)
    events, _ = call('prepare-image', **req)
    if events[-1]['result']['artifact_sha256'] != artifact['sha256']:
        raise RuntimeError('Wrong prepared image digest')
    events, _ = call('image-plan', **req)
    image = events[-1]['result']
    req.update(plan=image['plan'], payload_candidates=image['payload_candidates'])
    if image.get('execution_profile'):
        req['profile'] = image['execution_profile']
    events, lines = call('check-plan', **req)
    plan = events[-1]['result']['plan']
    if (not plan['ready'] or [w['target'] for w in plan['writes']] != ['gpt', 'rootfs']
            or any(line.startswith(('flash:', 'download:')) for line in lines)):
        raise RuntimeError('Unexpected write or target in read-only preview')
    req.update(plan=plan, task_id='fixture', attempt_id='first')
    payload = Path(plan['writes'][1]['path']).resolve()
    payload.relative_to(directory / 'cache')
    original = payload.read_bytes()
    replug = 'replug-k1' if chip == 'k1' else 'replug'
    for case in ('resize', replug, 'tamper'):
        if case == 'tamper':
            payload.write_bytes(b'!' + original[1:])
        _, lines = call('execute', case, failure=True, **req)
        if (any(line.startswith(('flash:', 'download:')) for line in lines)
                or case == replug and 'claim-' + chip in lines):
            raise RuntimeError('Unexpected write after image, target or layout changed')
    payload.write_bytes(original)
    events, lines = call('execute', **req)
    result = events[-1]['result']
    if (result['write_result'] != 'completed' or result['plan_digest'] != plan['digest']
            or result['confirmed_bytes'] != sum(w['size'] for w in plan['writes'])
            or [line for line in lines if line.startswith('flash:')] != ['flash:gpt', 'flash:rootfs']
            or lines.count('payload') != 3):
        raise RuntimeError('Missing or unexpected write in simulated full image execution')
    print(f'OK: {chip} image import, read-only preview, GPT and rootfs. Changed image, layout and attachment rejected.')


def loader_identity(directory, serial, *, ram_model=None):
    # Minimal big-endian flattened device tree for a synthetic EEPROM.
    names = b'i2c1\0compatible\0reg\0'

    def word(*numbers):
        return struct.pack('>' + 'I' * len(numbers), *numbers)

    def padded(data):
        return data + bytes(-len(data) % 4)

    def node(name, body):
        return word(1) + padded(name.encode() + b'\0') + body + word(2)

    def prop(name, value):
        return word(3, len(value), names.index(name + b'\0')) + padded(value)

    alias = node('aliases', prop(b'i2c1', b'/i2c\0'))
    eeprom = node('eeprom@50', prop(b'compatible', b'atmel,24c02\0') + prop(b'reg', word(0x50)))
    if ram_model:
        names += b'model\0'
        compatible = b'spacemit,k1-x' if 'k1-x' in ram_model else b'spacemit,k3-pico-itx'
        alias = prop(b'model', ram_model.encode() + b'\0') + prop(b'compatible', compatible + b'\0') + alias
    tree = node('', alias + node('i2c', eeprom)) + word(9)
    start = 56 + len(tree)
    header = word(0xd00dfeed, start + len(names), 56, start, 40, 17, 16, 0, len(names), len(tree))
    (directory / 'board.dtb').write_bytes(header + bytes(16) + tree + names)
    for name, value in [('board', serial), ('other', 'other-test-002')]:
        tlv = b'TlvInfo\0\1' + struct.pack('>HBB', len(value) + 8, 0x23, len(value)) + value.encode() + b'\xfe\x04'
        (directory / (name + '.tlv')).write_bytes((tlv + word(zlib.crc32(tlv))).ljust(256, b'\0'))


def loader_profile(chip):
    k1 = chip == 'k1'
    storage = dict(id='active', layout_source='spacemit-gpt', size_getvar='__decklab_gpt_capacity', sector_size=512)
    return dict(id='auto-spacemit-gpt-v1', chip_family=chip, storages=[storage],
                ram_loader_protocol='spacemit-k1-ramboot-v1' if k1 else 'spacemit-ram-v1')


def check_loader(call, directory, device):
    loader_identity(directory, device['usb_serial'])
    steps = []
    for name in ('factory/FSBL.bin', 'u-boot.itb'):
        file = directory / name
        file.parent.mkdir(exist_ok=True)
        data = ('memory-only ' + name).encode()
        file.write_bytes(data)
        steps.append(dict(kind='stage', path=str(file), sha256=hashlib.sha256(data).hexdigest()))
        steps.append(dict(kind='continue'))
    profile = dict(loader_profile('k3'), prepare=steps,
                   bootrom_identity={'version-IC': 'SPA3609', 'version-brom': '1.0'})
    req = dict(device=device, endpoint='fixture-port', board_serial=device['usb_serial'], profile=profile,
               identity_only=True)
    for case in ('relocate', 'usb2', 'speed-reject', 'speed-lost', 'other-eeprom'):
        events, lines = call('prepare', case, skip_usb3=case == 'usb2',
                             failure=case in ('speed-lost', 'other-eeprom'), **req)
        speed = 'oem speed:super-speed'
        if (lines.count(speed) != int(case != 'usb2') or any(line.startswith('flash:') for line in lines)
                or speed in lines and lines.index(speed) < lines.index('continue')):
            raise RuntimeError('Unexpected command in RAM preparation')
        if case == 'speed-lost':
            if lines.count('payload') != 1 or lines.count('continue') != 1:
                raise RuntimeError('Retried after an unconfirmed speed request')
            continue
        if lines.count('payload') != 2 or lines.count('continue') != 2:
            raise RuntimeError('Unexpected number of RAM loader transfers')
        if case == 'other-eeprom':
            if 'other-test-002' not in events[-1]['message']:
                raise RuntimeError('Missing evidence for the mismatched board')
            continue
        result = events[-1]['result']
        final = result['final_device']
        moved = case == 'relocate'
        if (not result['final_checked'] or result['write_result'] != 'not-started'
                or result['final_identity']['eeprom-serial'] != device['usb_serial']
                or final['usb_instance'] != '000000000000000c' or final['usb_address'] != device['usb_address']
                or final['port_path'] != [10 if moved else 1, 2, 3]
                or [e['usb_link_speed'] for e in events if e['event'] == 'usb-link'] != [4 if moved else 3]):
            raise RuntimeError('Unverified board identity or link on loader handoff')
    print('OK: K3 RAM preparation, SuperSpeed relocation, USB 2 fallback, lost reply and mismatched EEPROM')


def check_ram_boot(call, directory, chip, loaders):
    """Exercise the shipped transfer command against a loaded board, without a disk image."""
    k1 = chip == 'k1'
    serial = f'test-{chip}-001'
    model = 'spacemit k1-x MUSE-Pi-Pro board' if k1 else 'SpacemiT K3 Pico-ITX'
    loader_identity(directory, serial, ram_model=model)
    # Start with the final loader, not BootROM. Byte six opts in to memory-only transfers.
    stage = directory / 'fixture-stage'
    stage.write_text('2' + chip[-1] + '---m')
    try:
        events, _ = call('discover', probe=False)
        device, = (r['device'] for r in events[-1]['result']['devices'] if r['device']['usb_serial'] == serial)
        if device['usb_instance'] != ('fedcba9876543212' if k1 else '000000000000000c'):
            raise RuntimeError('Expected the final RAM loader instance')
        profile = loader_profile(chip)
        if k1:
            # K1 retains the BootROM profile and pins the two installed RAM
            # loader digests. K3 uses its live profile after re-enumeration.
            kit = json.loads((loaders / 'manifest.json').read_bytes())['families']['k1']['ram_boot']
            steps = []
            for key in ('fsbl', 'uboot'):
                file = loaders / kit[key]['file']
                steps.extend([dict(kind='stage', path=str(file), sha256=kit[key]['sha256']), dict(kind='continue')])
            profile.update(prepare=steps, bootrom_identity={'version-IC': 'SPA3607', 'version-brom': '1.0'})
        boot = dict(serial=serial)
        req = dict(device=device, endpoint='fixture-port', board_serial=serial, profile=profile, ram_boot=boot)
        events, lines = call('ram-boot', 'ram-identify', **req)
        board = events[-1]['result']
        if (board['serial'] != serial or board['model'] != model or board['ram_bytes'] != (16653082624 if k1 else 8 << 30)
                or any(s.startswith(('download:', 'ACmd:', 'flash:')) for s in lines)):
            raise RuntimeError('Unexpected RAM identification or early transfer')

        output = directory / ('payload-' + chip)
        output.mkdir()
        req['workspace'] = str(output)
        if k1:
            boot['image_sha256'] = hashlib.sha256(b'fixture').hexdigest()
        boot['files'] = {}
        parts = {'Image': bytes(48) + b'RISCV\0\0\0RSC\x05' + bytes(36),
                 'board.dtb': (directory / 'board.dtb').read_bytes(),
                 'initrd.img': gzip.compress(b'fixture ramdisk', mtime=0)}
        for name, data in parts.items():
            file = output / name
            file.write_bytes(data)
            boot['files'][name] = dict(path=str(file), sha256=hashlib.sha256(data).hexdigest(), size=len(data))
        for case in ('ram-crc', 'ram-noack', 'ram-ok'):
            events, lines = call('ram-boot', case, failure=case != 'ram-ok', **req)
            check_ram_transfer(k1, parts, case, events, lines)
            if k1 and case == 'ram-ok' and any(events[-1]['result'].get(key) != board[key]
                                               for key in ('model', 'serial', 'ram_bytes')):
                raise RuntimeError('The K1 RAM handoff does not match the identified board')
    finally:
        stage.unlink()
    print(f'OK: {chip} simulated RAM identity, payloads, CRC stop and single boot command with and without acknowledgement')


def check_ram_transfer(k1, parts, case, events, lines):
    src, crc = ('8000000', 'a000000') if k1 else ('140000000', '17f000000')
    kernel, dtb, initrd = ('4000000', '7000000', '40000000') if k1 else ('102000000', '128000000', '180000000')
    expected = []
    for dest, data in ((kernel, parts['Image']), (dtb, parts['board.dtb']), (initrd, parts['initrd.img'])):
        size = f'{len(data):x}'
        check = int.from_bytes(struct.pack('>I', zlib.crc32(data)), 'little')
        expected += [f'download:{len(data):08x}', 'payload:' + data.hex(), f'UCmd:cp.b {src} {dest} {size}',
                     f'UCmd:crc32 {dest} {size} {crc}', f'UCmd:itest.l *{crc} == {check:x}']
        if case == 'ram-crc':
            break
    wire = [s for s in lines if s.startswith(('download:', 'payload', 'UCmd:', 'ACmd:', 'flash:', 'erase:', 'reboot', 'continue'))
            and not s.startswith('UCmd:echo SERIALD_BEGIN && ')]
    if case == 'ram-crc':
        # The two supported executors either stop on first failure or verify
        # exactly three identical copies of the first block. Neither may boot.
        code = events[-1].get('code')
        if code == 'checksum-mismatch':
            expected *= 3
        elif code != 'protocol-failed':
            raise RuntimeError(f'Unexpected RAM checksum failure: {code}')
    else:
        if len(wire) != len(expected) + 4:
            raise RuntimeError(f'Incomplete or repeated RAM transfer in {case}')
        env = bytes.fromhex(wire[len(expected) + 1].removeprefix('payload:'))
        command = f"ramboot_cmd=booti {kernel} {initrd}:{len(parts['initrd.img']):x} {dtb}"
        commands = [line for line in env.splitlines() if line.startswith(b'ramboot_cmd=')]
        if commands != [command.encode()] or b'boot=ramroot' not in env.split():
            raise RuntimeError('Wrong RAM boot environment')
        expected += [f'download:{len(env):08x}', 'payload:' + env.hex(),
                     f'UCmd:env import -t {src} {len(env):x} initrd_high fdt_high bootargs ramboot_cmd', 'ACmd:run ramboot_cmd']
    if (wire != expected or sum(e.get('phase') == 'ramboot-handoff' for e in events) != int(case != 'ram-crc')
            or (events[-1].get('result', {}).get('handoff') == 'acknowledged') != (case == 'ram-ok')):
        raise RuntimeError(f'Unexpected RAM transfer, retry or handoff in {case}')


def check_transfer_counts(call, device):
    # Same one-second topology measurement as the collector. Check the
    # fixture command independently against the versioned binary reports.
    meter, child = socket.socketpair(socket.AF_UNIX, socket.SOCK_DGRAM)
    with meter, child:
        window = time.time_ns() + 5_000_000_000
        meter.send(struct.pack('<Q', window))
        command = 'getvar:version-IC'
        call('fastboot-sequence', device=device, steps=[{'command': command}], meter_fd=child.fileno())
        meter.setblocking(False)
        bus, *ports = device['port_path']
        path = bytes([bus - 1, *ports]).ljust(8, b'\0')
        for index, count in enumerate((len(command), 65)):
            actual = struct.unpack('<QQ8sHHBBII', meter.recv(256))
            expected = (window, int(device['usb_instance'], 16), path, device['vendor_id'],
                        device['product_id'], device['usb_address'], index, count, index + 1)
            if actual != expected:
                raise RuntimeError('Flash counters do not match the claimed USB attachment and bulk transfers')
        try:
            meter.recv(256)
        except BlockingIOError:
            return
        raise RuntimeError('Unexpected duplicate USB counters')


def check_executor(flash, directory, *, probe_only, flags):
    request = directory / 'request.json'
    trace = directory / 'usb.log'

    def call(operation, case='', *, failure=False, meter_fd=None, **body):
        request.write_text(json.dumps({'version': 1, **body}), encoding='utf-8')
        trace.write_bytes(b'')
        env = dict(os.environ, MACUSB_FIXTURE_CASE=case, MACUSB_FIXTURE_LOG=str(trace), TMPDIR=str(directory))
        env.pop('DECKLAB_USB_METER_V1_FD', None)
        if meter_fd is not None:
            env['DECKLAB_USB_METER_V1_FD'] = str(meter_fd)
        proc = subprocess.run([flash, operation, '--request', request], timeout=10, capture_output=True,
                              env=env, pass_fds=() if meter_fd is None else (meter_fd,))
        events = [json.loads(line) for line in proc.stdout.splitlines()]
        lines = trace.read_text(encoding='utf-8').splitlines()
        offline = operation in ('prepare-image', 'image-plan')
        target = body.get('device', {}).get('usb_serial')
        other = 'claim-k3' if target == 'test-k1-001' else 'claim-k1'
        valid_trace = not lines if offline else 'fixture-init' in lines
        if (not valid_trace
                or lines.count('fixture-init') != lines.count('fixture-exit') or other in lines
                or lines.count('claim-k3') + lines.count('claim-k1') != lines.count('release')
                or proc.returncode < 0 or (proc.returncode != 0) != failure or not events
                or events[-1]['event'] != ('error' if failure else 'result')):
            raise RuntimeError(f'Unexpected executor status, fixture or resource leak in {operation} {case}')
        return events, lines

    events, _ = call('discover', probe=False)
    rows = events[-1]['result']['devices']
    if {r['device']['usb_serial'] for r in rows} != {'test-k1-001', 'test-k3-001'}:
        raise RuntimeError('Fixture did not supply both expected boards')
    events, trace_lines = call('discover', case='rom-ok', probe=False)
    rom = [r['device'] for r in events[-1]['result']['devices'] if r['device']['product_id'] == 0x1001]
    if (len(rom) != 1 or rom[0].get('usb_serial') or rom[0]['port_path'] != [1, 2, 3]
            or rom[0]['usb_instance'] != '000000000000000a' or 'rom-descriptor' not in trace_lines
            or 'open-rom' in trace_lines or 'claim-k3' in trace_lines):
        raise RuntimeError('An unconfigured ROM must be discoverable without opening or claiming it')
    if probe_only:
        return
    # This path is reached only in a disposable copy with the test library
    # and after its distinctive init/exit trace and device IDs were observed.
    device = next(row['device'] for row in rows if row['device']['usb_serial'] == 'test-k3-001')
    for chip in ('k1', 'k3'):
        selected = next(r['device'] for r in rows if r['device']['usb_serial'] == f'test-{chip}-001')
        check_transfer_counts(call, selected)
        standard_flash(call, directory / chip, selected, chip)
    print('OK: K1 and K3 USB attachment, command and reply byte counts')
    check_archive_integrity(call, directory, directory / 'k3' / 'board image.tar.gz')
    check_loader(call, directory, device)
    for chip, feature in (('k1', 'ram_boot_k1'), ('k3', 'ram_boot')):
        if flags.get(feature):
            check_ram_boot(call, directory, chip, flash.parent.parent / macos_flash.LOADERS)
    data = bytes(1024 * 1024 + 257)
    file = directory / 'fixture.bin'
    file.write_bytes(data)
    artifact = dict(path=str(file), name=file.name, size=len(data), sha256=hashlib.sha256(data).hexdigest())
    steps = [{'command': 'getvar:version-IC'}, {'download': artifact}, {'command': 'flash:fixture'},
             {'command': 'continue'}, {'wait_usb': {'product_id': 4099, 'version_ic': 'SPA3609', 'seconds': 2}}]
    events, lines = call('fastboot-sequence', device=device, steps=steps)
    result = events[-1]['result']
    if (result.get('steps_completed') != len(steps) or result['final_device']['usb_instance'] != '000000000000000b'
            or lines.count('payload') != 2 or lines.count('flash:fixture') != 1 or 'claim-k1' in lines):
        raise RuntimeError('Wrong simulated write scope or RAM handoff')
    for case in ('short-data', 'short-write', 'unplug', 'replug', 'busy', 'drain-error'):
        events, lines = call('fastboot-sequence', case, failure=True, device=device, steps=steps)
        if ('flash:fixture' in lines or 'continue' in lines or 'claim-k1' in lines or lines.count('payload') > 1
                or lines.count('getvar:version-IC') > 1 or case == 'replug' and 'claim-k3' in lines):
            raise RuntimeError('Unconfirmed transfer retried or wrong board selected')
        if case == 'short-data' and (lines.count('payload') != 1 or events[-1]['result'].get('step') != 2):
            raise RuntimeError('Missing failed transfer receipt')
    print('OK: simulated multi-block Fastboot download, write, RAM handoff and failure receipts')


def check(bundle, probe_only):
    check_macos.check_bundle(bundle)
    module = ROOT / 'native/macusb'
    with tempfile.TemporaryDirectory(prefix='dl-usb-', dir='/tmp') as temp:
        directory = Path(temp).resolve()
        app = directory / 'Test Station'
        # Exclude the real library and executor entirely. Build a fresh
        # memory-only endpoint, and never change the installation being tested.
        shutil.copytree(bundle, app, ignore=shutil.ignore_patterns('flash', 'flash-loaders', 'flash-third-party'))
        # Never start the user's adb server or let the disposable collector
        # enumerate attached Android devices. In this test only the availability
        # of the packaged entry points matters, not the real transports.
        for program in ('adb', 'fastboot'):
            tool = app / 'platform-tools' / program
            if tool.is_file():
                tool.unlink()
                tool.write_text('#!/bin/sh\nexit 1\n')
                tool.chmod(0o755)
        flash = app / macos_flash.PROGRAM
        flash.parent.mkdir()
        if probe_only:
            subprocess.run(['go', 'build', '-mod=readonly', '-trimpath', '-buildvcs=false', '-o', flash,
                            './testdata/probe'], cwd=module, env=dict(os.environ, CGO_ENABLED='0', GOWORK='off'),
                           check=True)
        else:
            shutil.copyfile(bundle / macos_flash.PROGRAM, flash)
            flash.chmod(0o755)
            importer = bundle / macos_flash.IMPORTER
            if importer.is_file():
                shutil.copyfile(importer, app / macos_flash.IMPORTER)
                (app / macos_flash.IMPORTER).chmod(0o755)
        package_flash_loaders.publish(macos_flash.COMPONENTS / 'common/flash-loaders', app / 'flash-loaders')
        flag = '-dynamiclib' if sys.platform == 'darwin' else '-shared'
        subprocess.run(['cc', flag, '-std=c11', '-fPIC', '-Wall', '-Wextra', '-Werror',
                        module / 'testdata/libusb.c', '-o', app / macos_flash.LIBRARY], check=True)
        internal = False
        flags = {}
        if not probe_only:
            internal = json.loads((bundle / 'installation.json').read_bytes()).get('titanx_worker') is True
            flags = json.loads(subprocess.check_output([flash, '--capabilities'], timeout=10))
            if internal:
                from tools.install_components import INTERNAL_FLASH_CAPABILITIES
                if not all(flags.get(name) is True for name in INTERNAL_FLASH_CAPABILITIES):
                    raise RuntimeError('Missing internal flashing capability')
                print(f'OK: {len(INTERNAL_FLASH_CAPABILITIES)} internal executor features')
        check_macos.check_clients(app, directory)
        check_executor(flash, directory, probe_only=probe_only, flags=flags)
        if probe_only:
            check_macos.check(app, directory, usb_fixture=check_targets)
            return

        for chip in ('k1', 'k3'):
            content = (directory / chip / 'board image.tar.gz').read_bytes()
            scenarios = [dict(package=kind, readback=verify)
                         for kind in ('system', 'nor', 'both', 'separate') for verify in (False, True)]
            scenarios.extend(dict(readback=False, reset_ack=ack) for ack in (True, False))
            scenarios.append(dict(readback=True, corrupt=True))
            if chip == 'k3':
                scenarios.append(dict(package='nor', readback=True, corrupt=True))
            else:
                scenarios.extend(dict(package='nor', readback=False, builtin_board=board)
                                 for board in ('same', 'other'))
            if sys.platform == 'darwin' and flags.get('removable_media'):
                scenarios.extend([dict(card=('mmc:0', 'boot-card'), readback=False),
                                  dict(card=('mmc:0', 'production-card'), readback=True),
                                  dict(card=('mmc:0', 'production-card'), readback=True, direct_card=True)])
                if chip == 'k3':
                    scenarios.extend([dict(card=('usb:2', 'boot-card'), readback=True),
                                      dict(card=('usb:2', 'production-card'), readback=False),
                                      dict(card=('usb:2', 'production-card'), readback=True, corrupt=True)])
            for index, options in enumerate(scenarios):
                def exercise(api, work, token, chip=chip, content=content, options=options):
                    targets = check_targets(api, work, token, internal=internal)
                    station_flash(api, work, targets, content, chip=chip, **options)

                with tempfile.TemporaryDirectory(prefix='dl-web-', dir='/tmp') as work:
                    check_macos.check(app, Path(work).resolve(), usb_fixture=exercise,
                                      check_plugins=chip == 'k1' and index == 0)


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('bundle', type=Path, help='unpacked DeckLab directory')
    parser.add_argument('--probe-only', action='store_true', help='use the public discovery fixture without an executor')
    args = parser.parse_args()
    check(args.bundle.resolve(), args.probe_only)
