"""Local Redfish ComputerSystem discovery and power control for named rack assets."""
import base64
from dataclasses import dataclass
import hashlib
import json
import os
import re
import ssl
import time
from urllib.parse import urlsplit
from urllib.request import build_opener, HTTPSHandler, ProxyHandler, Request
from uuid import UUID

from .profiles import _unique_object
from .redfish_native import redfish_session
from .tasks import TaskCancelled, TaskError
from .transactions import TransactionError


RESET_TYPES = {'power-on': 'On', 'power-off': 'ForceOff', 'reset': 'ForceRestart'}
POWER_STATES = ('On', 'Off', 'PoweringOn', 'PoweringOff', 'Paused')


def _uuid(value):
    try:
        parsed = UUID(str(value))
    except ValueError:
        return ''
    return str(parsed) if parsed.int not in (0, (1 << 128) - 1) else ''


@dataclass(frozen=True)
class RedfishTarget:
    origin: str
    system_id: str
    system_uuid: str
    credentials_file: str
    actions: tuple
    timeout: int
    ca_file: str
    chassis_id: str
    chassis_uuid: str
    serial_number: str

    @property
    def resource_id(self):
        if self.system_uuid:
            return 'redfish:' + self.system_uuid
        identity = [self.chassis_uuid, self.system_id, self.serial_number]
        return 'redfish-slot:' + hashlib.sha256(json.dumps(identity, separators=(',', ':')).encode()).hexdigest()

    @property
    def path(self):
        return '/redfish/v1/Systems/' + self.system_id

    def _system_path(self, url):
        # Action and ActionInfo links are supplied by the device. Credentials
        # may only follow links into this exact system on the configured BMC.
        if isinstance(url, str) and url.startswith(self.origin + '/'):
            url = url[len(self.origin):]
        if not isinstance(url, str) or len(url) > 2048 or not url.startswith(self.path + '/'):
            return None
        parts = url[len(self.path) + 1:].split('/')
        if not all(re.fullmatch(r'[A-Za-z0-9_.~-]+', part) and part not in ('.', '..') for part in parts):
            return None
        return url

    def _requester(self, check):
        from .board_control import _credentials, _NoRedirect, MAX_RESPONSE
        credentials = _credentials(self.credentials_file)
        user = credentials['username']
        if ':' in user:
            raise ValueError('invalid Redfish username')
        auth = base64.b64encode((user + ':' + credentials['password']).encode()).decode('ascii')
        opener = build_opener(ProxyHandler({}), _NoRedirect(),
                              HTTPSHandler(context=ssl.create_default_context(cafile=self.ca_file or None)))
        deadline = time.monotonic() + self.timeout
        def request(path, body=None, before_send=None):
            check()
            remaining = deadline - time.monotonic()
            if remaining <= 0:
                raise TimeoutError()
            headers = {'Accept': 'application/json', 'Authorization': 'Basic ' + auth}
            data = None
            if body is not None:
                headers['Content-Type'] = 'application/json'
                data = json.dumps(body).encode()
            req = Request(self.origin + path, data=data, headers=headers)
            if before_send is not None:
                before_send()
            with opener.open(req, timeout=min(5, remaining)) as response:
                if body is not None:
                    if response.status not in (200, 202, 204):
                        raise ValueError('invalid Redfish action receipt')
                    return response.status
                if response.status != 200:
                    raise ValueError('invalid Redfish response')
                raw = bytearray()
                while len(raw) <= MAX_RESPONSE:
                    check()
                    if time.monotonic() >= deadline:
                        raise TimeoutError()
                    chunk = response.read1(min(65536, MAX_RESPONSE + 1 - len(raw)))
                    if not chunk:
                        break
                    raw.extend(chunk)
            if len(raw) > MAX_RESPONSE:
                raise ValueError('Redfish response too large')
            result = json.loads(raw, object_pairs_hook=_unique_object)
            if not isinstance(result, dict):
                raise ValueError('invalid Redfish object')
            return result
        return request

    def _read(self, request):
        system = request(self.path)
        if (system.get('@odata.id') not in (self.path, self.origin + self.path)
                or system.get('Id') != self.system_id):
            raise TaskError('Redfish system identity changed', 409)
        system_uuid = _uuid(system.get('UUID'))
        if self.system_uuid:
            if system_uuid != self.system_uuid:
                raise TaskError('Redfish system identity changed', 409)
        else:
            chassis_path = '/redfish/v1/Chassis/' + self.chassis_id
            chassis_links = (system.get('Links') or {}).get('Chassis') or []
            if (system.get('SerialNumber') != self.serial_number or not any(
                    isinstance(link, dict) and link.get('@odata.id') in (chassis_path, self.origin + chassis_path)
                    for link in chassis_links)):
                raise TaskError('Redfish system or chassis mapping changed', 409)
            chassis = request(chassis_path)
            if (chassis.get('@odata.id') not in (chassis_path, self.origin + chassis_path)
                    or chassis.get('Id') != self.chassis_id or _uuid(chassis.get('UUID')) != self.chassis_uuid):
                raise TaskError('Redfish chassis identity changed', 409)
        action = (system.get('Actions') or {}).get('#ComputerSystem.Reset', {})
        path = self._system_path(action.get('target'))
        values = action.get('ResetType@Redfish.AllowableValues')
        if path and values is None:
            info = self._system_path(action.get('@Redfish.ActionInfo'))
            if info:
                parameters = request(info).get('Parameters', [])
                values = next((p.get('AllowableValues') for p in parameters
                               if isinstance(p, dict) and p.get('Name') == 'ResetType'), None)
        actions = [name for name in self.actions if path and isinstance(values, list) and RESET_TYPES[name] in values]
        state = system.get('PowerState')
        return {'provider': 'redfish', 'reachable': True, 'system_uuid': system_uuid,
                'resource_id': 'redfish:' + system_uuid if system_uuid else self.resource_id,
                'power_state': state if state in POWER_STATES else 'Unknown',
                'actions': actions, 'checked_at': time.time()}, path

    def inspect(self, check):
        try:
            with redfish_session(self, check) as native:
                if native is not None:
                    return native.inspect(self)
                return self._read(self._requester(check))[0]
        except (TaskCancelled, TransactionError, TaskError):
            raise
        except Exception:
            raise TaskError('Redfish discovery failed', 502) from None


@dataclass(frozen=True)
class RedfishAction:
    target: RedfishTarget
    action: str
    allow_agent: bool
    provider = 'redfish'
    exclusive_serial = False

    @property
    def timeout(self):
        return self.target.timeout

    def bind(self, device):
        identity = (device.record or {}).get('info', {})
        if identity.get('serial_source') == 'redfish' and identity.get('management_id') != self.target.resource_id:
            raise TaskError('configured Redfish system no longer matches the registered board', 409)
        return self

    def run(self, check, cleanup_failed=None, outcome=None):
        started = time.monotonic()
        sent = False
        def issued():
            nonlocal sent
            if outcome is not None:
                outcome('issued')
            sent = True
        try:
            with redfish_session(self.target, check, self.action) as native:
                if native is not None:
                    native.inspect(self.target)
                    issued()
                    status = native.power()
                else:
                    request = self.target._requester(check)
                    info, path = self.target._read(request)
                    if self.action not in info['actions']:
                        raise TaskError('Redfish system does not advertise the requested reset type', 409)
                    status = request(path, {'ResetType': RESET_TYPES[self.action]}, issued)
            check()
            if outcome is not None:
                outcome('acknowledged')
            return {'provider': self.provider, 'control_result': 'acknowledged',
                    'http_status': status, 'duration_ms': round((time.monotonic() - started) * 1000)}
        except Exception as error:
            if sent:
                if outcome is not None:
                    outcome('unknown')
                message = 'Redfish control outcome unknown; inspect the original task and system'
                if isinstance(error, TaskCancelled) or isinstance(error, TransactionError) and error.code == 'cancelled':
                    raise TaskCancelled(message) from None
                raise TaskError(message, 502) from None
            if isinstance(error, (TaskCancelled, TaskError, TransactionError)):
                raise
            raise TaskError('Redfish control preflight failed; no control request sent', 502) from None


def redfish_actions(value):
    allowed = {'provider', 'url', 'system_id', 'system_uuid', 'chassis_id', 'chassis_uuid', 'serial_number', 'credentials_file',
               'ca_file', 'actions', 'timeout', 'allow_agent'}
    if set(value) - allowed:
        raise ValueError('invalid Redfish configuration')
    origin = value.get('url', '')
    system = value.get('system_id')
    credentials, ca = value.get('credentials_file'), value.get('ca_file', '')
    actions = value.get('actions')
    timeout, agent = value.get('timeout', 15), value.get('allow_agent', False)
    system_uuid = value.get('system_uuid', '')
    chassis_id, serial_number = value.get('chassis_id', ''), value.get('serial_number', '')
    valid_id = re.compile(r'[A-Za-z0-9_~-][A-Za-z0-9_.~-]{0,127}').fullmatch
    try:
        host = urlsplit(origin)
        identifier = _uuid(system_uuid or value.get('chassis_uuid'))
        valid = (host.scheme == 'https' and host.hostname and host.port != 0 and host.username is None
                 and host.password is None and host.path in ('', '/') and not host.query and not host.fragment
                 and isinstance(origin, str) and len(origin) <= 2048
                 and not any(c.isspace() or ord(c) < 32 or c == '\\' for c in origin))
    except (TypeError, ValueError, KeyError):
        valid = False
    if (not valid or not identifier or not isinstance(system, str)
            or not valid_id(system)
            or (system_uuid and any(k in value for k in ('chassis_id', 'chassis_uuid', 'serial_number')))
            or (not system_uuid and (not isinstance(chassis_id, str) or not valid_id(chassis_id)
                or not isinstance(serial_number, str) or not serial_number.strip() or
                len(serial_number.encode()) > 128 or not serial_number.isprintable()))
            or not isinstance(credentials, str) or not os.path.isabs(credentials) or '\x00' in credentials
            or not isinstance(ca, str) or ca and (not os.path.isabs(ca) or '\x00' in ca)
            or not isinstance(actions, list) or not actions
            or any(not isinstance(name, str) or name not in RESET_TYPES for name in actions)
            or len(set(actions)) != len(actions) or type(timeout) is not int or not 1 <= timeout <= 60
            or type(agent) is not bool):
        raise ValueError('Redfish requires a fixed HTTPS system, verified identity, private credential file and power actions')
    target = RedfishTarget(origin.rstrip('/'), system, identifier if system_uuid else '', credentials, tuple(actions),
                           timeout, ca, chassis_id, '' if system_uuid else identifier, serial_number)
    return {name: RedfishAction(target, name, agent) for name in actions}
