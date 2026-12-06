#!/usr/bin/env python3
"""Run a saved one-round board case from a CI runner through Fleet Center."""

import argparse
import base64
import hashlib
from http.client import HTTPException
import json
import os
from pathlib import Path
import re
import ssl
import time
from urllib.error import HTTPError, URLError
from urllib.parse import urlsplit
from urllib.request import HTTPSHandler, HTTPRedirectHandler, ProxyHandler, Request, build_opener


CAPABILITIES = ['board-test', 'serial', 'task-serial-log']
PROTOCOL = '2025-11-25'
TRANSPORT_RETRY_DELAYS = (0, 0.25, 0.5, 1, 2, 4, 4)
OBSERVATION_RETRY_DELAYS = (0, 0.25, 0.5, 1, 2)
READ_TOOLS = {'list_nodes', 'list_resources', 'get_allocation', 'get_operation'}
KEYED_TOOLS = {'request_allocation', 'open_terminal', 'start_task', 'get_task',
               'read_terminal', 'read_task_serial_log', 'close_terminal', 'release_allocation'}


class CheckError(RuntimeError):
    pass


class CenterUnavailable(CheckError):
    pass


class RejectedOperation(CheckError):
    def __init__(self, tool, status, code=None):
        self.status, self.code = status, code
        super().__init__(f'{tool} ended with status {status}')


class NoRedirect(HTTPRedirectHandler):
    def redirect_request(self, *args):
        return None


class Client:
    def __init__(self, origin, token, ca=None, *, allow_loopback=False):
        parsed = urlsplit(origin)
        local = allow_loopback and parsed.scheme == 'http' and parsed.hostname == '127.0.0.1'
        if ((parsed.scheme != 'https' and not local) or not parsed.hostname or parsed.username is not None
                or parsed.path not in ('', '/') or parsed.query or parsed.fragment):
            raise CheckError('Use a trusted center HTTPS origin')
        if not re.fullmatch(r'[!-~]{32,512}', token):
            raise CheckError('Invalid center project credential')
        self.url = origin.rstrip('/') + '/mcp'
        self.token = token
        self.opener = build_opener(ProxyHandler({}), NoRedirect(),
                                   HTTPSHandler(context=ssl.create_default_context(cafile=ca)))
        self.counter = 0
        self.transport_retries = 0

    def rpc(self, method, params, *, retry=False):
        self.counter += 1
        identifier = self.counter
        body = json.dumps({'jsonrpc': '2.0', 'id': identifier, 'method': method, 'params': params}).encode()
        headers = {'Authorization': 'Bearer ' + self.token, 'Content-Type': 'application/json',
                   'Accept': 'application/json, text/event-stream', 'MCP-Protocol-Version': PROTOCOL}
        delays = TRANSPORT_RETRY_DELAYS if retry or method == 'initialize' else (0,)
        # Repeat the same center request. The center returns the original
        # allocation or command when the first response was lost after commit.
        for attempt, delay in enumerate(delays, start=1):
            if delay:
                time.sleep(delay)
                self.transport_retries += 1
            try:
                return self._exchange(method, identifier, Request(self.url, body, headers))
            except CenterUnavailable:
                if attempt == len(delays):
                    raise

    def _exchange(self, method, identifier, request):
        try:
            with self.opener.open(request, timeout=4) as response:
                raw = response.read(2 * 1024 * 1024 + 1)
        except HTTPError as error:
            error.close()
            if error.code in (408, 429, 500, 502, 503, 504):
                raise CenterUnavailable(f'{method} returned HTTP {error.code}') from None
            raise CheckError(f'{method} returned HTTP {error.code}') from None
        except URLError as error:
            if isinstance(error.reason, ssl.SSLCertVerificationError):
                raise CheckError('Center TLS certificate verification failed') from None
            raise CenterUnavailable(f'{method} did not receive the center response') from None
        except (OSError, HTTPException):
            raise CenterUnavailable(f'{method} did not receive the center response') from None
        if len(raw) > 2 * 1024 * 1024:
            raise CheckError('Center reply exceeded 2 MiB')
        try:
            reply = json.loads(raw)
        except ValueError:
            raise CheckError(f'{method} did not return a valid center reply') from None
        if (not isinstance(reply, dict) or reply.get('id') != identifier or reply.get('jsonrpc') != '2.0'
                or not isinstance(reply.get('result'), dict)):
            raise CheckError(f'{method} did not return a successful matching MCP reply')
        return reply['result']

    def tool(self, name, **parameters):
        retry = name in READ_TOOLS or (name in KEYED_TOOLS and bool(parameters.get('request_id')))
        reply = self.rpc('tools/call', {'name': name, 'arguments': parameters}, retry=retry)
        if reply.get('isError') or not isinstance(reply.get('structuredContent'), dict):
            raise CheckError(f'Center rejected {name}')
        return reply['structuredContent']


def require(condition, message):
    if not condition:
        raise CheckError(message)


def until(read, ready, description, timeout, interval):
    end = time.monotonic() + timeout
    while time.monotonic() < end:
        result = read()
        if ready(result):
            return result
        time.sleep(interval)
    raise CheckError('Timed out waiting for ' + description)


class Pipeline:
    def __init__(self, client, options, report, checkpoint, *, interval=0.75):
        self.client = client
        self.options = options
        self.report = report
        self.checkpoint = checkpoint
        self.interval = interval
        self.allocation_id = None
        self.session_id = None
        self.task_settled = True
        self.serial_offset = 0
        self.serial_tail = b''
        self.serial_digest = hashlib.sha256()
        self.live_serial_bytes = 0
        self.serial_marker = False
        self.observation_retries = 0

    def record(self, **values):
        self.report.update(transport_retries=self.client.transport_retries,
                           observation_retries=self.observation_retries, **values)
        self.checkpoint(self.report)

    def preflight(self):
        opt = self.options
        server = self.client.rpc('initialize', {'protocolVersion': PROTOCOL, 'capabilities': {},
            'clientInfo': {'name': 'decklab-fleet-ci-acceptance', 'version': '1'}})
        require(server.get('protocolVersion') == PROTOCOL, 'Center MCP version negotiation failed')
        tools = self.client.rpc('tools/list', {}, retry=True).get('tools', [])
        require(any(tool.get('name') == 'read_task_serial_log' for tool in tools),
                'Center MCP does not offer the task serial archive')
        nodes = {row['id']: row for row in self.client.tool('list_nodes')['nodes'] if row.get('online')}
        require(opt.node != opt.peer and {opt.node, opt.peer} <= nodes.keys(),
                'Configured board station and distinct peer must be enrolled and online')
        available = self.client.tool('list_resources')['resources']
        matches = [row for row in available if row['model'].casefold() == opt.model.casefold()
                   and set(CAPABILITIES) <= set(row['capabilities'])]
        require(len(matches) == 1, 'The isolated CI project must expose exactly one matching board')
        target = matches[0]
        require(target['available'] and target['node_id'] == opt.node and target['serial'] == opt.serial
                and target['connection_id'] == opt.connection,
                'The selected board is not available on the reviewed station, serial and connection')
        self.record(center_version=(server.get('serverInfo') or {}).get('version'), node=opt.node,
                    peer=opt.peer, serial=opt.serial, connection=opt.connection, resource=target['id'],
                    case_id=opt.case, case_revision=opt.revision, preflight='passed')
        return target['id']

    def allocation(self):
        return self.client.tool('get_allocation', allocation_id=self.allocation_id)['allocation']

    def operation(self, name, key, *, timeout=30, **parameters):
        request_id = self.options.run_id + '-' + key
        self.record(latest_request=request_id, latest_operation=None)
        options = {'allocation_id': self.allocation_id, 'request_id': request_id}
        command_id = self.client.tool(name, **options, **parameters)['command']['id']
        self.record(latest_operation=command_id)
        command = until(lambda: self.client.tool('get_operation', allocation_id=self.allocation_id,
                                                 command_id=command_id)['command'],
                        lambda row: row['status'] not in ('queued', 'sent'), name, timeout, self.interval)
        require(command['id'] == command_id, 'Center returned a mismatched operation receipt')
        if command['status'] != 'ok':
            raise RejectedOperation(name, command['status'], (command.get('result') or {}).get('code'))
        return command['result']

    def observe(self, name, key, **parameters):
        end = time.monotonic() + 30
        for attempt, delay in enumerate(OBSERVATION_RETRY_DELAYS):
            if delay:
                time.sleep(delay)
                self.observation_retries += 1
            try:
                # A failed mailbox entry is immutable. Use another read key
                # while keeping the original task, session and cursor.
                return self.operation(name, f'{key}-retry-{attempt}' if attempt else key,
                                      timeout=end - time.monotonic(), **parameters)
            except RejectedOperation as error:
                if (attempt + 1 == len(OBSERVATION_RETRY_DELAYS)
                        or time.monotonic() + OBSERVATION_RETRY_DELAYS[attempt + 1] >= end
                        or error.status != 'failed' or error.code != 'collector-read-unavailable'):
                    raise

    def read_serial(self, key, marker, *, running=False):
        result = self.observe('read_terminal', key, session_id=self.session_id, offset=self.serial_offset)
        data = base64.b64decode(result['data_b64'], validate=True)
        require(result['session_id'] == self.session_id and not result.get('gap')
                and result['off'] == self.serial_offset + len(data), 'Serial cursor skipped output or changed session')
        self.serial_offset = result['off']
        self.serial_digest.update(data)
        self.serial_marker = self.serial_marker or bool(marker.search(self.serial_tail + data))
        self.serial_tail = (self.serial_tail + data)[-128:]
        if data and running:
            self.live_serial_bytes += len(data)
            self.record(live_serial_bytes=self.live_serial_bytes)
        return bool(data)

    def read_serial_archive(self, task_id, marker):
        cursor = None
        offset = 0
        digest = hashlib.sha256()
        tail = b''
        found = False
        for index in range(64):
            scope = {'task_id': task_id, **({'cursor': cursor} if cursor else {})}
            page = self.observe('read_task_serial_log', f'serial-archive-{index}', **scope)
            require(page['task_id'] == task_id and page['offset'] == offset,
                    'Center returned a mismatched task serial archive')
            data = page['data'].encode('utf-8')
            offset += len(data)
            digest.update(data)
            found = found or bool(marker.search(tail + data))
            tail = (tail + data)[-128:]
            following = page['next']
            if following is None:
                require(offset == page['total_bytes'] and found,
                        'Task serial archive is incomplete or missing the saved case receipt')
                self.record(archive_bytes=offset, archive_sha256=digest.hexdigest(),
                            archive_pages=index + 1, archive_limited=page['limited'], archive_marker='matched')
                return
            require(bool(data) and following['offset'] == offset
                    and (cursor is None or following['revision'] == cursor['revision']),
                    'Task serial archive cursor skipped output or its revision changed')
            cursor = following
        raise CheckError('Task serial archive exceeded 64 pages')

    def run(self):
        resource = self.preflight()
        opt = self.options
        try:
            self.record(allocation_request=opt.run_id)
            try:
                allocation = self.client.tool('request_allocation', request_id=opt.run_id, model=opt.model,
                                              capabilities=CAPABILITIES, ttl=opt.timeout + 180)['allocation']
            except CenterUnavailable:
                self.record(recovery_required=True)
                raise
            self.allocation_id = allocation['id']
            self.record(allocation_id=self.allocation_id)
            allocation = until(self.allocation, lambda row: row['state'] not in ('queued', 'claiming'),
                               'active allocation', 45, self.interval)
            require(allocation['state'] == 'active' and allocation['resource_id'] == resource
                    and allocation['node_id'] == opt.node and allocation['serial'] == opt.serial,
                    'Center allocated a different board or did not issue a usable lease')
            # The center persists node and serial in the allocation. Check the
            # reported connection once more before creating any execution task.
            current = self.client.tool('list_resources')['resources']
            require(any(row['id'] == resource and row['node_id'] == opt.node and row['serial'] == opt.serial
                        and row['connection_id'] == opt.connection and not row.get('conflict') for row in current),
                    'The allocation no longer matches the reviewed physical connection')
            self.session_id = self.operation('open_terminal', 'observe', channel='serial')['session_id']
            self.record(session_id=self.session_id)
            self.task_settled = False
            try:
                started = self.operation('start_task', 'case', kind='board-test', params={
                    'case': opt.case, 'case_revision': opt.revision, 'rounds': 1})
            except RejectedOperation as error:
                self.task_settled = error.status in ('failed', 'busy')
                raise
            task_id = started['task_id']
            require(re.fullmatch(r'[a-f0-9]{24}', task_id), 'Collector returned an invalid task ID')
            self.record(task_id=task_id, task_request=started['request_id'])
            marker = re.compile(rb'DECKLAB-CASE ' + task_id.encode('ascii') + rb' 1(?: STEP [1-9][0-9]*)? RESULT ')
            polls = iter(range(1200))

            def observe_task():
                attempt = next(polls)
                task = self.observe('get_task', f'case-status-{attempt}', task_id=task_id)
                if task['state'] == 'running':
                    self.read_serial(f'serial-live-{attempt}', marker, running=True)
                return task

            task = until(observe_task, lambda row: row['state'] not in ('queued', 'running'),
                         'saved case', opt.timeout, self.interval)
            require(task['task_id'] == task_id and task.get('request_id') == started['request_id'],
                    'Collector returned a mismatched task receipt')
            self.task_settled = (task['state'] in ('completed', 'failed', 'cancelled')
                                 and task.get('outcome') in ('observed', 'verified', 'not-issued'))
            self.record(task_state=task['state'], task_outcome=task.get('outcome'))
            result = task.get('result') or {}
            require(self.task_settled and task['state'] == 'completed' and task.get('outcome') == 'observed'
                    and result.get('case') == opt.case and result.get('completed_rounds') == 1,
                    'The saved case did not return one observed passing round')
            self.record(report_artifact_id=result.get('report_artifact_id'),
                        serial_artifact_id=result.get('serial_artifact_id'))
            for attempt in range(32):
                if self.serial_marker or not self.read_serial(f'serial-final-{attempt}', marker):
                    break
            require(self.live_serial_bytes > 0, 'No shared serial bytes were observed while the task was running')
            require(self.serial_marker, 'Shared serial output does not contain the saved case receipt')
            self.record(serial_bytes=self.serial_offset, serial_sha256=self.serial_digest.hexdigest(),
                        serial_marker='matched')
            self.read_serial_archive(task_id, marker)
        finally:
            if self.allocation_id and self.task_settled:
                try:
                    if self.session_id:
                        self.operation('close_terminal', 'close-observer', session_id=self.session_id)
                    self.operation('release_allocation', 'release')
                    require(self.allocation()['state'] == 'released', 'Center did not confirm release')
                    self.record(released=True)
                except CheckError:
                    self.record(recovery_required=True)
                    raise
            elif self.allocation_id:
                self.record(recovery_required=True)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    for name in ('origin', 'node', 'peer', 'serial', 'connection', 'model', 'case', 'run-id'):
        parser.add_argument('--' + name, required=True)
    parser.add_argument('--revision', required=True, type=int)
    parser.add_argument('--timeout', type=int, default=90, help='Maximum seconds to observe the saved case')
    parser.add_argument('--token-file', type=Path, required=True, help='CI secret file holding the project token')
    parser.add_argument('--ca', help='Optional trusted CA bundle for the center')
    parser.add_argument('--report', type=Path, required=True)
    parser.add_argument('--run', action='store_true', help='Allocate and execute after read-only preflight')
    opt = parser.parse_args()
    if (not re.fullmatch(r'[A-Za-z0-9_-]{8,65}', opt.run_id) or not re.fullmatch(r'shell-[a-f0-9]{24}', opt.case)
            or opt.revision < 1 or not 1 <= opt.timeout <= 600):
        parser.error('Use a stable CI run ID, a saved shell case with its revision, and a timeout of 1–600 seconds')

    def write(report):
        next_report = opt.report.with_name(opt.report.name + '.next')
        next_report.write_text(json.dumps(report, ensure_ascii=False, indent=2) + '\n', encoding='utf-8')
        os.replace(next_report, opt.report)

    report = {'run_id': opt.run_id, 'mode': 'execute' if opt.run else 'preflight', 'success': False}
    try:
        client = Client(opt.origin, opt.token_file.read_text(encoding='ascii').strip(), opt.ca)
        pipeline = Pipeline(client, opt, report, write)
        pipeline.run() if opt.run else pipeline.preflight()
        report['success'] = True
    except (CheckError, KeyError, OSError, ValueError) as error:
        report['error'] = str(error) if isinstance(error, CheckError) else type(error).__name__
    write(report)
    return 0 if report['success'] else 1


if __name__ == '__main__':
    raise SystemExit(main())
