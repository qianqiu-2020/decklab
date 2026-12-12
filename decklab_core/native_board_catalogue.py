"""Board identity and archive metadata on the station's existing registry owner."""

from .native_registry_owner import PORT_HISTORY_UPDATE_FAILED
from .storage import IdentityError, validate_label
from .tasks import RegistryOutcomeUnknown, RegistryUnavailable, TaskError


_BOARD_FIELDS = {'serial', 'label', 'info', 'first_seen', 'last_seen', 'last_path', 'last_dev'}


def _board(record):
    if not (isinstance(record, dict) and set(record) == _BOARD_FIELDS
            and all(isinstance(record[name], str) for name in ('serial', 'label', 'last_path', 'last_dev'))
            and record['serial'] and isinstance(record['info'], dict)
            and all(type(record[name]) in (int, float) for name in ('first_seen', 'last_seen'))):
        raise RegistryUnavailable()
    return record


class NativeBoardCatalogue:
    def __init__(self, owner):
        self.owner = owner

    def snapshot(self):
        result = self.owner.board_directory('snapshot').get('snapshot')
        if not (isinstance(result, dict) and isinstance(result.get('boards'), list)
                and isinstance(result.get('adb_usb_paths'), dict)):
            raise RegistryUnavailable()
        boards = [_board(record) for record in result['boards']]
        paths = result['adb_usb_paths']
        if (not paths.keys() <= {board['serial'] for board in boards}
                or not all(isinstance(path, str) and path for path in paths.values())):
            raise RegistryUnavailable()
        return boards, paths

    def _lookup(self, serial):
        result = self.owner.board_directory('lookup', serial=serial).get('record')
        if not isinstance(result, dict) or set(result) != {'board', 'detected_at'}:
            raise RegistryUnavailable()
        return result

    def get(self, serial):
        if not serial:
            return None
        record = self._lookup(serial)['board']
        if record is None:
            return None
        if _board(record)['serial'] != serial:
            raise RegistryUnavailable()
        return record

    def latest_flash_os(self, serial):
        if not serial:
            return '', 0
        result = self.owner.board_directory('latest-flash-os', serial=serial).get('flash_os')
        if not (isinstance(result, dict) and set(result) == {'family', 'updated'}
                and isinstance(result['family'], str) and type(result['updated']) in (int, float)):
            raise RegistryUnavailable()
        return result['family'], result['updated']

    def conflict_detected(self, serial):
        if not serial:
            return None
        detected = self._lookup(serial)['detected_at']
        if detected is not None and type(detected) not in (int, float):
            raise RegistryUnavailable()
        return detected

    def has_conflict(self, serial):
        return self.conflict_detected(serial) is not None

    def attachment_label(self, port):
        label = self.owner.board_directory('attachment', port=port).get('label')
        if not isinstance(label, str):
            raise RegistryUnavailable()
        return label

    def attach_connection(self, serial, connection_id, *, before_dispatch=None):
        self._record('attach-connection', serial=serial, connection_id=connection_id,
                     before_dispatch=before_dispatch)

    def switch_pending(self, port):
        when = self.owner.board_directory('switch-pending', port=port).get('switch_pending')
        if when is not None and type(when) not in (float, int):
            raise RegistryUnavailable()
        return when

    def get_probe_settings(self, port):
        if not port:
            return None
        result = self.owner.board_directory('probe-settings', port=port)
        settings = result.get('probe')
        if settings is not None and not isinstance(settings, dict):
            raise RegistryUnavailable()
        return settings

    def rename(self, serial, label, connection_id=None, *, actor='web'):
        label = validate_label(label)
        audit = {'actor': actor} if actor != 'web' else {}
        reply = self._write('rename', serial=serial, label=label, connection_id=connection_id, **audit)
        try:
            record = _board(reply.get('board'))
        except RegistryUnavailable:
            raise RegistryOutcomeUnknown(None, 'rename') from None
        if record['serial'] != serial or record['label'] != label:
            raise RegistryOutcomeUnknown(None, 'rename')
        return record

    def rename_attachment(self, port, label, connection_id):
        label = validate_label(label)
        reply = self._write('rename-attachment', serial='', label=label, path=port, connection_id=connection_id)
        if reply.get('label') != label:
            raise RegistryOutcomeUnknown(None, 'rename-attachment')
        return label

    def log_aliases(self, serial):
        rows = self.owner.board_directory('archive-aliases', serial=serial).get('aliases')
        if not isinstance(rows, list):
            raise RegistryUnavailable()
        result = {}
        for row in rows:
            if (not isinstance(row, dict) or set(row) != {'kind', 'name', 'alias'}
                    or not all(isinstance(value, str) for value in row.values())):
                raise RegistryUnavailable()
            result[row['kind'], row['name']] = row['alias']
        return result

    def record_board_usage(self, serial, sample):
        self.owner.board_usage('record', serial=serial, sample=sample)

    def board_usage_samples(self, serial, start, end, limit):
        return self.owner.board_usage('list', serial=serial, start=start, end=end, limit=limit)

    def prune_board_usage(self, cutoff):
        self.owner.board_usage('prune', cutoff=cutoff)

    def set_log_alias(self, serial, kind, name, alias, *, actor='web'):
        audit = {'actor': actor} if actor != 'web' else {}
        reply = self.owner.board_identity('set-log-alias', serial=serial,
                                          archive_alias=dict(kind=kind, name=name, alias=alias), **audit)
        if reply.get('changed') is not True:
            raise RegistryOutcomeUnknown(None, 'set-log-alias')

    def _write(self, action, **fields):
        try:
            return self.owner.board_identity(action, **fields)
        except TaskError as error:
            # A failed port-history update rolled the bind back; report it as
            # a failed identification instead of an unavailable registry.
            if error.status in (400, 404, 409) or (error.status, str(error)) == (500, PORT_HISTORY_UPDATE_FAILED):
                raise IdentityError(str(error)) from error
            raise

    def _bind(self, action, info, path, dev, *, port_alias='', **fields):
        return self._bind_with_reply(action, info, path, dev, port_alias=port_alias, **fields)[0]

    def _bind_with_reply(self, action, info, path, dev, *, port_alias='', **fields):
        serial = info['serial']
        reply = self._write(action, serial=serial, info=info, path=path, device=dev,
                            port_alias=port_alias, **fields)
        try:
            record = _board(reply.get('board'))
        except RegistryUnavailable:
            raise RegistryOutcomeUnknown(None, 'board-identity') from None
        if record['serial'] != serial:
            raise RegistryOutcomeUnknown(None, 'board-identity')
        pairing = reply.get('pairing')
        return record, pairing if isinstance(pairing, dict) else None

    def bind(self, info, path, dev, label=None, connection_id=None, conflict_resolution=None, *, port_alias=''):
        return self._bind('bind', info, path, dev, label=label, connection_id=connection_id,
                          conflict_resolution=conflict_resolution, port_alias=port_alias)

    def register_observed_bmc(self, info):
        return self._bind('register-observed-bmc', info, '', '')

    def bind_slot_control(self, info, path, dev, connection_id, task_id, *, port_alias=''):
        return self._bind('bind-slot-control', info, path, dev, connection_id=connection_id, slot_task_id=task_id,
                          port_alias=port_alias)

    def pair_slot_control(self, pair, *, path, dev, connection_id, task_id):
        """Record one pair-only slot identification; no board identity exists.

        The Go owner validates the slot task, the new USB target and the
        echoing UART, then completes the task. ``changed`` is the whole reply
        this action returns.
        """
        reply = self.owner.board_identity('pair-slot-control', slot_task_id=task_id, path=path, device=dev,
                                          connection_id=connection_id, pair=pair)
        if not isinstance(reply, dict) or reply.get('changed') is not True:
            raise RegistryOutcomeUnknown(None, 'board-identity')
        return reply

    def bind_uart_identify(self, info, path, dev, connection_id, task_id, *, conflict_resolution=None, port_alias=''):
        resolution = {'conflict_resolution': conflict_resolution} if conflict_resolution is not None else {}
        return self._bind_with_reply('bind-uart-identify', info, path, dev, connection_id=connection_id,
                                     identify_task_id=task_id, port_alias=port_alias, **resolution)

    def promote_eeprom_identity(self, old_serial, info, path, dev, connection_id=None, *, port_alias=''):
        return self._bind('promote', info, path, dev, old_serial=old_serial, connection_id=connection_id,
                          port_alias=port_alias)

    def touch(self, serial):
        last_seen = self._write('touch', serial=serial).get('last_seen')
        if type(last_seen) not in (int, float):
            raise RegistryOutcomeUnknown(None, 'board-identity')
        return last_seen

    def mark_conflict(self, serial):
        detected = self._write('mark-conflict', serial=serial).get('detected_at')
        if type(detected) not in (int, float):
            raise RegistryOutcomeUnknown(None, 'board-identity')

    def record_identification(self, serial, action, path):
        self._record('record-identification', serial=serial, source_event=action, path=path)

    def record_slot_verified(self, serial, path, task_id, connection_id=None):
        """Complete a slot verification with its slot-verified event.

        The Go owner checks the verification task's USB and UART proof and
        ends the task in the same transaction; no identity changes.
        """
        link = {'connection_id': connection_id} if connection_id else {}
        self._record('record-identification', serial=serial, source_event='slot-verified', path=path,
                     slot_task_id=task_id, **link)

    def record_adb_path(self, serial, path):
        self._record('record-adb-path', serial=serial, path=path)

    def _record(self, action, **fields):
        if self._write(action, **fields).get('changed') is not True:
            raise RegistryOutcomeUnknown(None, 'board-identity')
