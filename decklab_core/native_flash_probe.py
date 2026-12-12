"""Run a selected Fastboot capability probe under the native registry owner."""
import json
import logging
import secrets

from .board_maintenance import check_local_attachment
from .board_ownership import ownership_for
from .flash_discovery import _diagnostic, _link_speed, _profile, _selector, _strong_serial
from .models import Board
from .storage import IdentityError
from .tasks import RegistryOutcomeUnknown, RegistryUnavailable, TaskCancelled, TaskError

# The Go registry refuses a longer list; more consoles for one serial is already a conflict.
MAX_LIVE_CONSOLES = 16
CONSOLE_CHANGED = '串口连接已变化，请重新检测 USB 设备'


def _unverified(message):
    """The selected enumeration vanished, changed or gave no board identity.

    Nothing it returned contradicts the expected board, so controlled download
    may release it and wait for a newer enumeration instead of failing.
    """
    error = TaskError(message, 409)
    error.unverified_attachment = True
    return error


def _evidence(discovery, row, selected, check, *, controlled_serial=None, console_connection=None, unbound=False,
              descriptor_serial=None):
    """Probe one attachment and prove which board it is.

    descriptor_serial is the USB iSerialNumber the host read for this
    attachment; when it names the expected board, a probe that answers no
    serial still identifies it.
    """
    links = discovery.manager.console_links
    token = links.start()
    try:
        result = discovery.executor.discover(discovery.argv, probe=True, device=selected, check=check,
                                             link_token=token)
        check()
        devices = result.get('devices')
        if isinstance(devices, list) and not devices:
            raise _unverified('selected USB flash target is missing or ambiguous')
        if not isinstance(devices, list) or len(devices) != 1:
            raise TaskError('selected USB flash target is missing or ambiguous', 409)
        candidate = devices[0]
        if not isinstance(candidate, dict) or not isinstance(candidate.get('identity', {}), dict):
            raise TaskError('flashing discovery returned invalid identity metadata', 502)
        if _selector(candidate.get('device')) != selected:
            raise _unverified('USB connection changed during capability detection')
        serial = _strong_serial(candidate)
        identity = dict(candidate.get('identity') or {})
        bootrom = (candidate.get('mode') == 'bootrom' and
                   (candidate.get('preparable') is True or candidate.get('can_prepare_from_image') is True))
        expected = serial if unbound else controlled_serial or row['serial']
        # Board control can verify a particular BootROM attachment even when
        # ROM cannot return a serial. A subsequent probe of that exact
        # attachment still checks the selector above. A new enumeration has no
        # bound serial and cannot inherit this proof from its port hint.
        proof = row['document'].get('serial_evidence') or {}
        verified_bootrom = bool(expected and row['serial'] == expected and row['document'].get('mode') == 'bootrom'
                                and isinstance(proof, dict) and not proof.get('previous_source'))
        eeprom_serial = identity.get('eeprom-serial')
        if bootrom and isinstance(eeprom_serial, str) and eeprom_serial.strip().lower() in ('unknown', 'unknow'):
            del identity['eeprom-serial']
            eeprom_serial = None
        if (serial != expected and not (not serial and bootrom and (controlled_serial or verified_bootrom))
                or expected and eeprom_serial not in (None, '', expected)
                or controlled_serial and not bootrom and eeprom_serial != expected):
            # A strong serial or EEPROM serial of another board is a mismatch;
            # an answer without either only failed to prove this board.
            if serial and serial != expected or eeprom_serial not in (None, '', expected):
                raise TaskError('USB probe did not verify the selected board serial', 409)
            # Hosts report the descriptor serial in either case.
            descriptor = bool(descriptor_serial and expected and descriptor_serial.casefold() == expected.casefold())
            if not descriptor:
                raise _unverified('USB probe did not verify the selected board serial')
        profile = _profile(candidate['profile']) if candidate.get('profile') is not None else None
        echoed = links.finish(token) if candidate.get('link_sent') is True else []
        link, _ = discovery._link_document(echoed, expected)
        if link and (link['state'] in ('ambiguous', 'mismatch') or not unbound and link['state'] == 'pending-bind'):
            raise TaskError('USB probe could not confirm the selected board console link', 409)
        if console_connection is not None and not link:
            raise _unverified('下载设备没有在原板当前串口连接上返回唯一匹配的识别回显')
        if console_connection is not None and (link['state'] != 'linked' or link['serial'] != expected
                                               or link['connection_id'] != console_connection):
            raise TaskError('下载设备没有在原板当前串口连接上返回唯一匹配的识别回显', 409)
        document = dict(row['document'], identity=identity, mode=candidate.get('mode', 'unknown'),
                        usb_link_speed=_link_speed(candidate), chip=candidate.get('chip', ''), profile=profile,
                        inspection=candidate.get('inspection'), modes=candidate.get('modes') or [],
                        supported=candidate.get('supported') is True and profile is not None,
                        reason=str(candidate.get('reason') or '')[:512], diagnostic=_diagnostic(candidate.get('diagnostic')),
                        preparable=bool(candidate.get('preparable') or candidate.get('can_prepare_from_image')))
        document.pop('scan_mode', None)
        board = discovery.manager.board_registry.get(expected) if expected else None
        board = board or {}
        document['label'] = board.get('label') or (
            str(document['identity'].get('product') or document['chip'] or 'USB') + ' · ' + document['endpoint'])
        if link:
            document['uart_link'] = link
        if 'usb_address' not in selected:
            document.update(supported=False, reason='USB connection generation is unavailable; reconnect and detect again')
        if controlled_serial:
            return document, serial == expected
        if unbound:
            return document, serial
        return document
    finally:
        links.cancel(token)


def run_probe(discovery, target_id, generation, serial, actor, client_id):
    manager, owner = discovery.manager, discovery.registry_owner
    if not isinstance(generation, str) or not generation:
        raise TaskError('USB target generation is required')
    row = discovery.get(target_id, generation)
    bound_serial = row['serial'] or ''
    if serial is not None and serial != bound_serial:
        raise TaskError('USB flash target board identity changed', 409)
    if not bound_serial and actor != 'web':
        raise TaskError('unidentified USB targets require the web owner', 403)
    if not discovery.argv:
        raise TaskError('bundled flashing executor is unavailable', 503)
    task_id = secrets.token_hex(12)
    proof = ownership_for(manager).proof()
    request = dict(task_id=task_id, actor=actor, client_id=client_id, target_id=target_id,
                   generation=generation, serial=bound_serial)
    echo = {}  # the console the registry bound during this probe, if any

    def accept(capacity):
        if bound_serial:
            with manager.lock:
                if bound_serial not in manager.boards:
                    record = manager.board_registry.get(bound_serial)
                    if record:
                        manager.boards[bound_serial] = Board(record)
            check_local_attachment(manager, bound_serial, actor, client_id)
        owner.flash_probe('accept', worker_capacity=capacity, **request, proof=proof)

    def run(context):
        def check():
            context.check()
            owner.flash_probe_checkpoint()

        verified = ''
        try:
            check()
            owner.flash_probe('issue', **request, proof=proof)
            if bound_serial:
                document = _evidence(discovery, row, row['document']['device'], check)
            else:
                document, verified = _evidence(discovery, row, row['document']['device'], check, unbound=True)
            if len(json.dumps(document, ensure_ascii=False, allow_nan=False).encode()) > 768 << 10:
                raise TaskError('USB capability record is too large', 502)
        except RegistryUnavailable:
            raise
        except BaseException as error:
            cleanup = getattr(error, 'cleanup_confirmed', True) is True
            detail = _diagnostic(str(error)) or 'USB capability inspection failed'
            cancelled = isinstance(error, TaskCancelled) or detail == 'task cancelled'
            owner.flash_probe('finish', **request, error=detail, cleanup=cleanup, cancelled=cancelled)
            if not cleanup:
                error.recovery_task_id = task_id
            if cancelled:
                raise TaskError('USB capability inspection cancelled', 409) from None
            raise
        link = document.get('uart_link') if verified else None
        if not (_binds_probe_echo(owner) and isinstance(link, dict) and link.get('state') == 'pending-bind'
                and link.get('serial') == verified):
            owner.flash_probe('finish', **request, document=document, cleanup=True, verified_serial=verified)
            return
        _finish_with_echo(manager, owner, request, document, verified, link, echo)

    def worker_not_started():
        owner.flash_probe('finish', **request, error='USB capability probe worker could not start', cleanup=True)

    try:
        manager.tasks.run_native_flash_probe(task_id, actor, accept, run, worker_not_started)
        task = owner.query(task_id=task_id, actor=actor)['task']
    except RegistryUnavailable as error:
        _attach_after_unknown_finish(manager, discovery, target_id, generation, echo)
        raise RegistryOutcomeUnknown(task_id, 'flash-probe') from error
    if task['state'] != 'completed':
        raise TaskError(task['error'] or 'USB capability inspection did not complete', 409)
    resolved = discovery.get(target_id, generation)
    if not bound_serial and resolved['serial']:
        with manager.lock:
            if resolved['serial'] not in manager.boards:
                record = manager.board_registry.get(resolved['serial'])
                if record:
                    manager.boards[resolved['serial']] = Board(record)
    _attach_bound_echo(manager, resolved, echo)
    manager.refresh_flash_presence()
    return discovery.public(resolved)


def _binds_probe_echo(owner):
    """Whether the registry owner binds a USB echo in the probe finish.

    An older Go owner decodes the finish strictly and refuses the console
    facts, so it receives the original finish and leaves the echo unbound.
    """
    ready = getattr(owner, 'ready', None)
    return isinstance(ready, dict) and ready.get('probe_link_binding') is True


def _finish_with_echo(manager, owner, request, document, verified, link, echo):
    """Finish an unbound probe whose unique console echo still needs a board.

    The Go registry binds the console in the finish transaction. Only the
    collector knows which consoles are live, so it reports them, and it holds
    its device lock until the registry answers. No console can attach or
    reconnect between that report and the binding.

    echo is filled before the finish is sent, so a finish whose answer is lost
    can still attach the console once the stored target shows the binding.
    """
    from .devices import port_history_alias
    alias = port_history_alias(link.get('by_path') or '')
    with manager.lock:
        facts = manager.usb_link_facts(verified, link.get('connection_id'))
        if facts is None:
            # Same refusal as Manager.bind_linked_console for a console that
            # disconnected, reconnected or was identified after it echoed.
            document['uart_link'] = dict(link, state='bind-failed', reason=CONSOLE_CHANGED)
            owner.flash_probe('finish', **request, document=document, cleanup=True, verified_serial=verified)
            return
        device, live = facts
        extra = {'port_alias': alias}
        if len(live) <= MAX_LIVE_CONSOLES:
            # A longer list stays unknown, and the registry then refuses to bind.
            extra['live_console_ids'] = live
        echo.update(device=device, serial=verified, connection_id=link['connection_id'])
        owner.flash_probe('finish', **request, document=document, cleanup=True, verified_serial=verified, **extra)


def _attach_bound_echo(manager, resolved, echo):
    """Attach the live console that the registry bound during the probe.

    The registry already holds the binding, the identification event and the
    port interval. A failure here leaves the console listed as unidentified
    until it is identified again; the completed probe stands.
    """
    if not echo:
        return
    link = resolved['document'].get('uart_link') or {}
    if (resolved['serial'] != echo['serial'] or link.get('state') != 'linked'
            or link.get('connection_id') != echo['connection_id']):
        return
    try:
        manager.bind_linked_console(echo['device'], echo['serial'], echo['connection_id'], registry_bound=True)
    except (IdentityError, OSError, TaskError) as error:
        logging.getLogger(__name__).warning('USB link bound %s in the registry but the live console was not attached: %s',
                                            echo['serial'], error)


def _attach_after_unknown_finish(manager, discovery, target_id, generation, echo):
    """Attach the echoing console when the binding finish lost its answer.

    The registry may have committed the binding before the answer was lost.
    When the owner still answers, the stored target decides, exactly as for a
    completed probe. Otherwise nothing is attached and the console stays
    unidentified until it is identified again.
    """
    if not echo:
        return
    try:
        resolved = discovery.get(target_id, generation)
    except (TaskError, ValueError, OSError):  # RegistryUnavailable is a TaskError
        return
    _attach_bound_echo(manager, resolved, echo)


def inspection_capabilities(discovery, target_id, generation, serial, actor='web', *, maintainer=False, sequence_owner=''):
    """Read the persisted inspection and its lease without opening hardware."""
    row = discovery.get(target_id, generation)
    if serial is not None and (row['serial'] or '') != serial:
        raise TaskError('USB flash target board identity changed', 403)
    data = row['document']
    profile = data.get('profile') or {}
    from .flash_tasks import _flash_features
    features = _flash_features(discovery.executor, discovery.argv)
    eeprom = ((actor == 'web' or maintainer and row['serial']) and data['device'].get('vendor_id') == 0x361c
              and 'usb_address' in data['device']
              and features['eeprom_identity_supported'])
    inventory = (data.get('supported') is True and bool(row.get('serial')) and bool(discovery.argv)
                 and profile.get('id') == 'auto-spacemit-gpt-v1' and profile.get('chip_family') == 'k3'
                 and getattr(discovery.executor, 'supports_storage_metadata', False)
                 and getattr(discovery.executor, 'supports_nor_snapshot', False))
    result = dict(discovery.public(row), board_serial=row['serial'] or '', binding_revision=1,
                profile=profile.get('id', ''),
                control={'provider': 'manual', 'node': 'local'}, console={'provider': 'none'},
                executor={'provider': 'goflash', 'node': 'local', 'endpoint': 'auto-' + target_id},
                storages=(data.get('inspection') or {}).get('storages', []),
                maintenance=discovery.registry_owner.flash_probe('holds', target_id=target_id),
                modes=[], verification=[], artifacts=[], can_upload=False, reset_required=False,
                supported=False, reason=('board-identity-read-required' if not row['serial'] and eeprom and data.get('supported') is True
                                         else data.get('reason') or '当前 USB 设备没有可用的刷机配置。'),
                readback_supported=False, reset_after_supported=False, preparable=False,
                can_prepare_from_image=False, nor_workspace_supported=False, stream_flash_supported=False,
                storage_inventory_supported=inventory, storage_inventory_only=inventory, ram_boot_supported=False,
                eeprom_identity_supported=bool(eeprom), eeprom_identity_write_supported=bool(actor == 'web' and eeprom),
                custom_fastboot_sequence=bool(sequence_owner is not None and (not sequence_owner or row['serial'])
                    and (actor == 'web' or sequence_owner) and features.get('custom_fastboot_sequence') and
                    all(data['device'].get(key) for key in ('vendor_id', 'product_id', 'usb_address'))))
    if (row['serial'] and data.get('supported') is True and profile.get('chip_family') in ('k1', 'k3')
            and (profile.get('ram_loader_protocol') == 'spacemit-ram-v1' or data.get('mode') == 'bootrom')
            and not discovery.manager.board_registry.has_conflict(row['serial'])):
        from .native_ram_boot import ram_boot_reason
        reason = ram_boot_reason(discovery.binding(target_id, generation), data, actor)
        result['ram_boot_supported'] = reason == ''
        if reason:
            result['ram_boot_reason'] = reason
    if ((actor == 'web' or maintainer) and bool(row['serial']) and data.get('supported') is True and profile
            and not discovery.manager.board_registry.has_conflict(row['serial'])):
        from .image_workspaces import public_directory_info
        from .native_flash_preview import bootrom_preview_supported, ready_loader
        from .native_flash_stream import bootrom_stream_supported
        binding = discovery.binding(target_id, generation)
        artifacts = discovery.manager.artifacts
        bootrom = bootrom_preview_supported(binding, data)
        ready = ready_loader(binding) and data.get('mode') == 'loader'
        stream_prepare = bootrom_stream_supported(binding, data, discovery.executor)
        from .native_flash_calibration import supported as calibration_supported
        if actor == 'web' and calibration_supported(binding, data, discovery.executor):
            result['calibrate_supported'] = True
            try:
                result['flash_configuration'] = discovery.executor.tuning(binding)
            except (OSError, ValueError, KeyError):
                result['flash_configuration'] = None
        if (ready or bootrom) and artifacts is not None:
            from .native_flash_workspace import workspace_supported
            if workspace_supported(binding, discovery.executor):
                result.update(nor_workspace_supported=True, storage_inventory_only=False,
                              storage_inventory_preferred=bool(inventory))
        if ((ready or stream_prepare) and profile.get('id') == 'auto-spacemit-gpt-v1' and profile.get('chip_family') in ('k1', 'k3')
                and getattr(discovery.executor, 'supports_stream_flash', False)):
            result.update(stream_flash_supported=True, stream_prepare_only=stream_prepare,
                          stream_flash_extended=features['stream_flash_extended'])
            if ready and profile['chip_family'] == 'k3' and result['usb_link_speed'] == 3:
                from .flash_loaders import installed_for, prefer_k3_usb3
                result['stream_prefer_usb3'] = (installed_for('k3') and prefer_k3_usb3(binding)
                    and binding.serial == (data.get('identity') or {}).get('eeprom-serial'))
        if artifacts is not None and (bootrom or ready_loader(binding) and data.get('mode') != 'bootrom'):
            rows = discovery.registry_owner.transfer_artifact('scan', scan='flash-ready', after='')['rows']
            for value in rows:
                source = value['artifact']
                if actor != 'web' and (source.get('actor') != actor or source.get('serial') != row['serial']):
                    continue
                item = {key: source[key] for key in ('id', 'name', 'size', 'sha256')}
                item.update(public_directory_info(artifacts._path(source['id'], '.bin')))
                result['artifacts'].append(item)
            readback = bool(result['storages']) and all(
                storage.get('verify') is True for storage in result['storages'])
            result.update(supported=True, reason='', modes=data.get('modes') or ['full'], can_upload=True,
                          readback_supported=readback, verification={'required': readback},
                          reset_after_supported=bool(getattr(discovery.executor, 'supports_reset_after', False)),
                          skip_verification_supported=bool(getattr(discovery.executor, 'supports_skip_verification', False)),
                          image_preparation_supported=bool(getattr(discovery.executor, 'supports_image_preparation', False)))
            if bootrom:
                from .flash_loaders import installed_for
                result.update(bootrom_preview_supported=True, preparable=True, can_prepare_from_image=True,
                              loader_sources=(['builtin'] if installed_for(profile.get('chip_family')) else []) + ['image'])
                if result['nor_workspace_supported'] and 'partitions' not in result['modes']:
                    result['modes'] = [*result['modes'], 'partitions']
    return result
