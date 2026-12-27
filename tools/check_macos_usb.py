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
import struct
import subprocess
import sys
import tarfile
import tempfile
import zlib
from urllib.error import HTTPError

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT))
from tools import check_macos, macos_flash, package_flash_loaders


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


def station_flash(api, directory, targets, content, *, chip, readback, corrupt=False, card=None, package='system'):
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
    system = package != 'nor'
    firmware = package != 'system'
    disk_id = 'mmc:2' if k1 else 'scsi:0'
    expected_path = [256, 4] if k1 else [10, 2, 3]
    expected_instance = 'fedcba9876543212' if k1 else '000000000000000d'
    loader_identity(directory, serial)
    (directory / 'table.raw').write_bytes(fixture_gpt(8191))
    (directory / 'fresh.raw').write_bytes(fixture_gpt(16350))
    # The executor changes byte zero from BootROM (0) to the second loader (2).
    stage = '0' + chip[-1] + ('!' if corrupt else '-')
    (directory / 'fixture-stage').write_text(stage + ('n' if firmware else ''))
    current = dict(target_id=target['id'], target_generation=target['generation'])
    api('/api/flash-target', current)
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
    if live['serial'] != serial or not live['supported'] or live['mode'] != 'loader':
        raise RuntimeError('RAM loader did not retain the verified board')
    binding.update(serial=serial, binding_revision=1)
    if card:
        from tools.check_macos_cards import check_card
        return check_card(api, directory, binding, content, finish, chip=chip, slot=card[0], mode=card[1],
                          readback=readback, corrupt=corrupt)
    if not firmware:
        if not readback:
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
    log = directory / 'fixture-journal'
    writes = ('UCmd:gpt write ', 'UCmd:scsi write ', 'UCmd:mmc write ', 'flash:', 'UCmd:mtd erase ', 'UCmd:mtd write ')
    blocked = k1 and firmware and readback  # The fixture needs a new MTD mapping.
    job = api('/api/flash-plan', preview)['task']
    plan = finish(job, 'failed' if blocked else 'completed').get('plan') or {}
    if any(line.startswith(writes) for line in log.read_text().splitlines()):
        raise RuntimeError('Preview wrote storage')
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
            or plan['target_generation'] != binding['target_generation']
            or [w['target'] for w in plan['writes']] != parts + (['gpt', 'rootfs'] if system else [])):
        raise RuntimeError('Unexpected preview, board, disk or firmware layout')
    submit = dict(binding, kind='flash', plan_id=plan['plan_id'], request_id='60005473fe8030a06aface82')
    job = api('/api/task-start', submit)['task']
    receipt = finish(job, 'failed' if corrupt else 'completed')
    original = api('/api/task?request_id=' + submit['request_id'] + '&serial=' + serial)['task']
    flash = original['flash']
    if (original['id'] != job['id'] or original['result'] != receipt or not flash['cleanup_confirmed']
            or flash['request_serial'] != serial or flash['target_id'] != binding['target_id']
            or flash['target_generation'] != binding['target_generation'] or flash['binding_revision'] != 1
            or receipt['plan_digest'] != plan['digest'] or receipt['plan_id'] != plan['plan_id']
            or receipt['written_bytes'] != sum(w['size'] if w['target'] in parts else w['write_size']
                                               for w in plan['writes'])):
        raise RuntimeError('Unmatched write receipt')
    if not corrupt and api('/api/task-start', submit)['task']['id'] != job['id']:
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
    actual = [line for line in lines if line.startswith(writes)]
    if (other in lines or lines.count('continue') != 2 or lines.count('oem speed:super-speed') != int(not k1)
            or actual != commands or lines.count(f'oem read:mem 0x{address} 0x54000') != int(system and readback)):
        raise RuntimeError('Unexpected USB target, duplicate write or incomplete readback')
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
    print(f'OK: {chip.upper()} station EEPROM, preview and {package},',
          'corruption rejected without retry' if corrupt else
          'readback verified' if readback else 'readback off by default')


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


def loader_identity(directory, serial):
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
    tree = node('', alias + node('i2c', eeprom)) + word(9)
    start = 56 + len(tree)
    header = word(0xd00dfeed, start + len(names), 56, start, 40, 17, 16, 0, len(names), len(tree))
    (directory / 'board.dtb').write_bytes(header + bytes(16) + tree + names)
    for name, value in [('board', serial), ('other', 'other-test-002')]:
        tlv = b'TlvInfo\0\1' + struct.pack('>HBB', len(value) + 8, 0x23, len(value)) + value.encode() + b'\xfe\x04'
        (directory / (name + '.tlv')).write_bytes((tlv + word(zlib.crc32(tlv))).ljust(256, b'\0'))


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
    storage = dict(id='active', layout_source='spacemit-gpt', size_getvar='__decklab_gpt_capacity', sector_size=512)
    profile = dict(id='auto-spacemit-gpt-v1', chip_family='k3', ram_loader_protocol='spacemit-ram-v1',
                   prepare=steps, bootrom_identity={'version-IC': 'SPA3609', 'version-brom': '1.0'}, storages=[storage])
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


def check_executor(flash, directory, *, probe_only):
    request = directory / 'request.json'
    trace = directory / 'usb.log'

    def call(operation, case='', *, failure=False, **body):
        request.write_text(json.dumps({'version': 1, **body}), encoding='utf-8')
        trace.write_bytes(b'')
        proc = subprocess.run([flash, operation, '--request', request], timeout=10, capture_output=True,
                              env=dict(os.environ, MACUSB_FIXTURE_CASE=case, MACUSB_FIXTURE_LOG=str(trace),
                                       TMPDIR=str(directory)))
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
    if probe_only:
        return
    # This path is reached only in a disposable copy with the test library
    # and after its distinctive init/exit trace and device IDs were observed.
    device = next(row['device'] for row in rows if row['device']['usb_serial'] == 'test-k3-001')
    for chip in ('k1', 'k3'):
        selected = next(r['device'] for r in rows if r['device']['usb_serial'] == f'test-{chip}-001')
        standard_flash(call, directory / chip, selected, chip)
    check_archive_integrity(call, directory, directory / 'k3' / 'board image.tar.gz')
    check_loader(call, directory, device)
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
        check_executor(flash, directory, probe_only=probe_only)
        if probe_only:
            check_macos.check(app, directory, usb_fixture=check_targets)
            return

        for chip in ('k1', 'k3'):
            content = (directory / chip / 'board image.tar.gz').read_bytes()
            scenarios = [dict(package=kind, readback=verify)
                         for kind in ('system', 'nor', 'both', 'separate') for verify in (False, True)]
            scenarios.append(dict(readback=True, corrupt=True))
            if chip == 'k3':
                scenarios.append(dict(package='nor', readback=True, corrupt=True))
            if sys.platform == 'darwin' and flags.get('removable_media'):
                scenarios.extend([dict(card=('mmc:0', 'boot-card'), readback=False),
                                  dict(card=('mmc:0', 'production-card'), readback=True)])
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
