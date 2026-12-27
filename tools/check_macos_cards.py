"""Exercise the installed USB-only path with a memory disk and a synthetic image."""
import base64
import io
import json
import struct
import tarfile
from urllib.error import HTTPError


def _boot_volume():
    """FAT12 with one short file, no production installer marker."""
    b = bytearray(4096)
    b[:11] = b'\xeb\x3c\x90MSDOS5.0'
    struct.pack_into('<HBHBHHBH', b, 11, 512, 1, 1, 1, 16, 8, 0xf8, 1)
    b[54:62] = b'FAT12   '
    b[510:518] = b'\x55\xaa\xf8\xff\xff\xff\xff\xff'
    struct.pack_into('<11sB14xHI', b, 1024, b'ENV_K3  TXT', 32, 2, 3)
    b[1536:1539] = b'env'
    return bytes(b)


def _archive(chip, system):
    # Reuse the ordinary image's boot recipe, as with the executor's shared card fixtures.
    files = {}
    with tarfile.open(fileobj=io.BytesIO(system)) as image:
        for name in ('fastboot.yaml', 'factory/FSBL.bin', 'u-boot.itb', 'rootfs.ext4'):
            files[name] = image.extractfile('bundle/' + name).read()
    files['bootfs.img'] = _boot_volume()
    k1 = chip == 'k1'
    info = bytearray(80)
    info[:12] = b'\xf0\x14\x07\xb0\x01\x00\x01\x00' + (b'SDC\x00' if k1 else b'BLCK')
    struct.pack_into('<I12xI', info, 16, 512, (128 if k1 else 1536) << 10)
    path = 'factory/bootinfo_sd.bin' if k1 else 'factory/bootinfo_block.bin'
    files[path] = bytes(info)
    files['fsbl.bin'] = b'\xe0\xd1\xde\x06fixture'
    parts = [dict(name='bootinfo', offset='0K' if k1 else '1M',
                  size='512' if k1 else '128K', image=path, hidden=True),
             dict(name='fsbl', offset='128K' if k1 else '1536K',
                  size='256K' if k1 else '512K', image='fsbl.bin')]
    if not k1:
        parts.append(dict(name='esos', offset='2M', size='1M', image='esos.bin', hidden=True))
        files['esos.bin'] = b'fixture'
    for i, name in enumerate(('opensbi', 'uboot', 'env')):
        parts.append(dict(name=name, offset=f'{i + 3}M', size='1M', image=name + '.bin'))
        files[name + '.bin'] = name.encode()
    boot = [*parts, dict(name='bootfs', offset='7M', size='1M', image='bootfs.img'),
            dict(name='rootfs', offset='8M', size='-', image='rootfs.ext4')]
    manifest = ['/partition_.+.json$/', *(part['image'] for part in boot)]
    factory = [*parts, dict(name='bootfs', offset='7M', size='-', image=manifest, type='FAT32')]
    for role, rows in [('universal', boot), ('flash', factory)]:
        files[f'partition_{role}.json'] = json.dumps(dict(version='1.0', format='gpt', partitions=rows)).encode()
    content = io.BytesIO()
    with tarfile.open(fileobj=content, mode='w:gz') as archive:
        for name, data in files.items():
            item = tarfile.TarInfo('bundle/' + name)
            item.size = len(data)
            archive.addfile(item, io.BytesIO(data))
    return content.getvalue()


def check_card(api, directory, binding, content, finish, *, chip, slot, mode, readback, corrupt, direct=False):
    disk = dict(binding, kind='nor-backup', request_id='407662c3b25ceb506714e3be', inventory_only=True,
                read_system=True, removable=True)
    started = api('/api/task-start', disk)['task']
    result = finish(started)
    original = api('/api/task?request_id=' + disk['request_id'] + '&serial=' + binding['serial'])['task']
    if original['id'] != started['id'] or original['result'] != result:
        raise RuntimeError('Removable inventory did not survive lookup by the original request')
    inventory = result['storage_inventory']
    generation = result['target_generation']
    changed = generation != binding['target_generation']
    if (not generation or changed != direct
            or inventory['target_generation'] != generation or inventory['board_serial'] != binding['serial']
            or result['write_result'] != 'not-started'):
        raise RuntimeError('Unexpected board or generation after removable inventory')
    if direct:
        current = dict(target_id=binding['target_id'], target_generation=generation)
        live = api('/api/flash-target', current)['target']
        if (not live['supported'] or live['generation'] != generation or live['chip'] != chip
                or live['serial'] != binding['serial'] or live['mode'] != 'loader'
                or live['usb']['usb_serial'] != binding['serial'].lower()
                or live['usb']['port_path'] != ([256, 4] if chip == 'k1' else [10, 2, 3])):
            raise RuntimeError('Card inventory failed to follow the original board into its loader')
        binding = dict(binding, target_generation=generation)
    choices = {d['id']: d for d in inventory['media']}
    expected = {'mmc:0'} if chip == 'k1' else {'mmc:0', 'usb:2'}
    if (not inventory['read_only'] or not inventory['removable'] or set(choices) != expected
            or len(choices) != len(inventory['media']) or not choices[slot]['capacity_verified']
            or choices[slot]['size'] != 128 << 20):
        raise RuntimeError('Removable inventory does not match the memory devices')
    media_id = choices[slot]['media_id']
    data = _archive(chip, content)
    meta = api('/api/artifact-create', dict(binding, name='card.tar.gz', size=len(data)))['artifact']
    body = dict(id=meta['id'], serial=binding['serial'])
    api('/api/artifact-append', dict(body, offset=0, data_b64=base64.b64encode(data).decode()))
    api('/api/artifact-seal', body)
    preview = dict(binding, request_id='ae3dcacf2fd314691fa5d16e', mode=mode,
                   target_storage=slot, media_id=media_id, artifact_id=meta['id'])
    if readback:
        preview['verify'] = 'required'
    try:
        api('/api/flash-plan', dict(preview, request_id='bcb3b487c8e84bd262a99d25', media_id='e' * 64))
    except HTTPError as error:
        with error:
            if error.code != 409:
                raise
    else:
        raise RuntimeError('Accepted a stale card identity')
    plan = finish(api('/api/flash-plan', preview)['task'])['plan']
    log = directory / 'fixture-journal'
    if (not plan['ready'] or plan['physical_storage'] != slot or plan['media']['media_id'] != media_id
            or plan['board_serial'] != binding['serial'] or plan['target_generation'] != binding['target_generation']
            or plan['mode'] != mode or plan['verify'] != ('required' if readback else 'none')
            or 'deckmedia write' in log.read_text()):
        raise RuntimeError('Unexpected card preview or premature write')
    submit = dict(binding, kind='flash', plan_id=plan['plan_id'], request_id='a73731de43ef50902c7a8395')
    job = api('/api/task-start', submit)['task']
    receipt = finish(job, 'failed' if corrupt else 'completed')
    if (receipt['plan_digest'] != plan['digest'] or receipt['plan_id'] != plan['plan_id']
            or receipt['written_bytes'] != plan['total_bytes']
            or api('/api/task-start', submit)['task']['id'] != job['id']):
        raise RuntimeError('Card receipt missing or replayed request issued a second write')
    if not corrupt:
        card = receipt['media_result']
        if (card['media']['media_id'] != media_id or card['mode'] != mode
                or receipt['write_result'] != 'completed' or receipt['boot_result'] != 'not-requested'
                or receipt['verify_result'] != ('verified' if readback else 'not-requested')):
            raise RuntimeError('Card completion, verification policy or medium does not match')
    lines = log.read_text().splitlines()
    key = 'sd' if slot == 'mmc:0' else 'usb2'
    writes = [line for line in lines if line.startswith('UCmd:deckmedia write ')]
    checks = [line for line in lines if 'deckmedia hash ' in line]
    if (not writes or len(writes) != len(set(writes)) or bool(checks) != readback
            or len(checks) != len(set(checks)) or (corrupt and len(checks) != 1)
            or any(f' {key} {media_id} ' not in line for line in writes + checks)
            or sum(int(line.split()[-1], 16) for line in writes) * 512 != plan['total_bytes']
            or any(line.startswith(('UCmd:gpt write ', 'UCmd:mmc write ', 'UCmd:scsi write ', 'flash:'))
                   for line in lines)):
        raise RuntimeError('Unexpected scope, duplicate card write or readback policy')
    origin = 'BootROM' if direct else 'loader'
    print(f'OK: {chip} {mode} {slot} from {origin}, {len(writes)} writes, {len(checks)} readback requests,',
          'corruption rejected' if corrupt else 'receipt confirmed')
