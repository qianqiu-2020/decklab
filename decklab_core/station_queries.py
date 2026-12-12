"""Read-only station queries and device-directory filtering for Web and MCP."""
import http.client
import json
import ssl
from contextlib import closing

from .results import ActionResult, response


STATION_QUERY_ROUTES = frozenset(('/api/devices', '/api/capabilities'))
DEVICE_MAINTAINER_HEADER = 'X-DeckLab-Device-Maintainer'


def device_maintainer(grant):
    return bool(grant and grant['scope'] == 'device' and grant.get('role') == 'maintainer')


def collector_grant_headers(grant):
    if grant is None:
        return {}
    headers = {'X-DeckLab-Grant-Generation': str(grant['revocation_generation'])}
    if grant['scope'] == 'connection':
        headers['X-DeckLab-Connection'] = grant['connection_id']
    elif grant.get('role') == 'maintainer':
        headers['X-DeckLab-Flash-Maintainer'] = '1'
        if device_maintainer(grant):
            headers[DEVICE_MAINTAINER_HEADER] = '1'
    return headers


def scoped_device_directory(upstream, grant):
    limit = 4 * 1024 * 1024
    data = upstream.read(limit + 1)
    if len(data) > limit:
        return response(413, {'error': 'device list too large'})
    try:
        payload = json.loads(data)
        rows = payload.get('devices', [])
        if not isinstance(rows, list) or any(not isinstance(item, dict) for item in rows):
            raise ValueError()
    except (ValueError, AttributeError):
        return response(502, {'error': 'collector returned invalid device list'})
    if grant['scope'] == 'device':
        payload.pop('usb_serial_warnings', None)
        payload['devices'] = [item for item in rows if item.get('serial') == grant['serial']]
        return response(200, payload)

    connection_id = grant['connection_id']
    devices = [item for item in rows if item.get('connection_id') == connection_id and item.get('alive') is True]
    for item in devices:
        if 'capture_events' in item:
            item['capture_events'] = [event for event in item['capture_events']
                                      if event.get('connection_id') == connection_id]
    directory = {'devices': devices, 'server_time': payload.get('server_time')}
    if isinstance(payload.get('registry_degraded'), bool):
        directory['registry_degraded'] = payload['registry_degraded']
    return response(200, directory)


def read_station_query(connect, route, grant, *, remote=False):
    if route not in STATION_QUERY_ROUTES:
        raise ValueError('unsupported station query')
    headers = collector_grant_headers(grant)
    if grant:
        headers['X-DeckLab-Actor'] = grant['actor']
    elif route == '/api/devices':
        # mcp_station_query verified the owner before passing a grantless request.
        headers.update({'X-DeckLab-Owner': '1', 'X-DeckLab-Actor': 'web'})
    try:
        with closing(connect(30)) as connection:
            connection.request('GET', route, headers=headers)
            upstream = connection.getresponse()
            if remote and upstream.status == 401:
                return response(503, {'error': '后端节点认证失败，请检查节点间访问密钥', 'code': 'backend-unavailable'})
            if route == '/api/devices' and grant and grant['scope'] != 'all' and upstream.status == 200:
                return scoped_device_directory(upstream, grant)
            data = json.load(upstream)
            if not isinstance(data, dict):
                raise ValueError()
            return ActionResult(upstream.status, data)
    except ssl.SSLCertVerificationError:
        return response(503, {'error': 'collector unavailable', 'code': 'backend-unavailable',
                              'detail': 'backend TLS certificate verification failed'})
    except (OSError, http.client.HTTPException):
        return response(503, {'error': 'collector unavailable', 'code': 'backend-unavailable'})
    except ValueError:
        return response(502, {'error': 'collector returned invalid JSON'})
