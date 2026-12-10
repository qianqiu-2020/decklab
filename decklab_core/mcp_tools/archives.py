"""Log tools for authorized callers of the station archive API."""
import base64
import re
from typing import Any, Literal
from urllib.parse import quote, urlencode

from decklabctl import ClientError

from . import bounded


def _log_pattern(value):
    """Case-insensitive substrings separated by |.

    Caller-supplied regular expressions could backtrack for a long time on
    console lines, so only literal alternatives are matched.
    """
    if not isinstance(value, str) or len(value) > 200:
        raise ClientError('grep must be a string of at most 200 characters')
    words = [word for word in value.split('|') if word]
    if not words:
        raise ClientError('grep needs at least one non-empty substring')
    return re.compile('|'.join(map(re.escape, words)), re.I)


class ArchiveAccess:
    def __init__(self, client):
        self.client = client

    def logs(self, device, token=None, *, archive_connection=''):
        scope = {'archive_connection': archive_connection} if archive_connection else {}
        return self.client(token, device).get('/api/logs', **scope)

    def boot(self, device, boot_id, offset=0, limit=32768, token=None, *, archive_connection=''):
        bounded(offset, 0, 2 ** 63 - 1, 'offset')
        bounded(limit, 1, 65536, 'limit')
        scope = {'archive_connection': archive_connection} if archive_connection else {}
        result = self.client(token, device).get('/api/boot-log', id=boot_id, **scope)
        raw = base64.b64decode(result.pop('data_b64'), validate=True)
        chunk = raw[offset:offset + limit]
        result.update(data=chunk.decode('utf-8', 'replace'), start_off=offset,
                      off=offset + len(chunk), size=len(raw), more=offset + len(chunk) < len(raw))
        return result

    def search_boots(self, device, query, offset=0, limit=20, token=None, *, since='', until='', count=False,
                     recent=False, anchor_file='', anchor_off=None, archive_connection=''):
        bounded(offset, 0, 2 ** 31 - 1, 'offset')
        bounded(limit, 1, 50, 'limit')
        parameters = {'q': query, 'offset': offset, 'limit': limit}
        parameters.update({k: v for k, v in (('since', since), ('until', until),
                                             ('archive_connection', archive_connection)) if v})
        if bool(anchor_file) != (anchor_off is not None):
            raise ClientError('Supply anchor_file and anchor_off together from the first page')
        if anchor_off is not None:
            bounded(anchor_off, 0, 2 ** 53 - 1, 'anchor_off')
            parameters.update(anchor_file=anchor_file, anchor_off=anchor_off)
        if recent:
            parameters['recent'] = '1'
        if count:
            parameters['count'] = '1'
        return self.client(token, device).get('/api/boot-search', **parameters)

    def compare_boots(self, baseline_device, baseline_boot, target_device, target_boot, token=None):
        baseline = self.client(token, baseline_device)
        target = baseline if baseline_device == target_device else self.client(token, target_device)
        if not baseline.serial or not target.serial:
            raise ClientError('Boot comparison requires identified boards')
        return baseline.request('/api/boot-compare', query={
            'left_key': baseline.key, 'left_serial': baseline.serial, 'left_id': baseline_boot,
            'right_key': target.key, 'right_serial': target.serial, 'right_id': target_boot,
        })

    def read_archive_log(self, device, file, offset=0, token=None, *, archive_connection=''):
        bounded(offset, 0, 2 ** 63 - 1, 'offset')
        scope = {'archive_connection': archive_connection} if archive_connection else {}
        return self.client(token, device).get('/api/log', file=file, view='lines', off=offset, **scope)

    def read_log_preview(self, device, file='', boot_id='', cursor=None, token=None, *,
                         archive_connection='', complete_small=False):
        if bool(file) == bool(boot_id):
            raise ClientError('Choose one archive file or boot ID from list_logs')
        parameters = {'view': 'preview'}
        if boot_id:
            route = '/api/boot-log'
            parameters['id'] = boot_id
        else:
            route = '/api/log'
            parameters['file'] = file
        if cursor is None:
            cursor = {}
        if not isinstance(cursor, dict):
            raise ClientError('Use the archive cursor object from the previous response')
        fields = set(cursor)
        if fields in ({'seek'}, {'after'}):
            name, = fields
            bounded(cursor[name], 0, 2 ** 53 - 1, name)
            parameters[name] = cursor[name]
        elif fields == {'tail'} and type(cursor['tail']) in (int, str) and cursor['tail'] in (1, '1'):
            parameters['tail'] = '1'
        elif fields in ({'file', 'off'}, {'file', 'off', 'before'}):
            name = cursor['file']
            if not isinstance(name, str) or not name or (file and file != name):
                raise ClientError('The cursor must refer to a file in this archive')
            bounded(cursor['off'], 0, 2 ** 53 - 1, 'off')
            parameters.update(file=name, off=cursor['off'])
            if 'before' in fields:
                if type(cursor['before']) not in (int, str) or cursor['before'] not in (1, '1'):
                    raise ClientError('Use before=1 from the previous cursor')
                parameters['before'] = '1'
        elif fields:
            raise ClientError('Use a previous/next cursor, one seek or after byte position, or tail=1')
        if complete_small:
            parameters['complete'] = 'auto'
        if archive_connection:
            parameters['archive_connection'] = archive_connection
        return self.client(token, device).get(route, **parameters)

    def task_serial_log(self, device, task_id, token=None):
        if not task_id:
            raise ClientError('Use the original task ID from get_task or list_tasks')
        return self.client(token, device).get('/api/logs', task_window=task_id)

    def live_log_preview(self, device, token=None, *, tail_lines=0, grep=''):
        bounded(tail_lines, 0, 2000, 'tail_lines')
        pattern = _log_pattern(grep) if grep else None
        result = self.client(token, device).get('/api/log', view='live')
        lines = result.get('lines')
        if not isinstance(lines, list):
            return result
        if pattern is not None:
            lines = [row for row in lines
                     if isinstance(row, dict) and pattern.search(str(row.get('text', '')))]
        if tail_lines:
            lines = lines[-tail_lines:]
        result = dict(result, lines=lines)
        if tail_lines or grep:
            result['filtered'] = {'tail_lines': tail_lines, 'grep': grep, 'returned': len(lines)}
        return result

    def log_download(self, device, file, token=None, *, archive_connection=''):
        client = self.client(token, device)
        scope = {'archive_connection': archive_connection} if archive_connection else {}
        catalogue = client.get('/api/logs', **scope)
        entry = next((row for row in catalogue['files'] if row['name'] == file), None)
        if entry is None:
            raise ClientError('Log file is unavailable in this capture', status=404)
        query = {'key': client.key, 'file': file, 'download': '1', **scope}
        if client.serial:
            query['serial'] = client.serial
        if client.connection_id:
            query['connection_id'] = client.connection_id
        return {'file': file, 'size': entry['size'], 'download_path': '/api/log?' + urlencode(query)}

    def archive_line_link(self, device, file, offset, boot_id='', archive_connection='', token=None):
        bounded(offset, 0, 2 ** 53 - 1, 'offset')
        client = self.client(token, device)
        read = {'file': file, 'off': offset}
        location = {'log': file, 'at': offset}
        if archive_connection:
            read['archive_connection'] = archive_connection
        if archive_connection or (not client.serial and client.connection_id):
            location['connection'] = archive_connection or client.connection_id
        page = client.get('/api/log', view='lines', **read)
        if page.get('focus') != offset:
            raise ClientError('Log position must be the start of an existing line')
        if boot_id:
            boot = client.get('/api/boot-log', id=boot_id, view='preview', **read)
            if not any(line.get('file', boot.get('file')) == file and line.get('off') == offset
                       for line in boot.get('lines', [])):
                raise ClientError('Log position is outside the requested boot')
            location['boot'] = boot_id
        target = quote(client.serial or client.key, safe='')
        return {'path': '/#device=' + target + '&' + urlencode(location)}

    def archived_commands(self, device, view='history', offset=0, limit=20, token=None, *, archive_connection=''):
        bounded(offset, 0, 2 ** 31 - 1, 'offset')
        bounded(limit, 1, 50, 'limit')
        scope = {'archive_connection': archive_connection} if archive_connection else {}
        return self.client(token, device).get('/api/commands', view=view, offset=offset, limit=limit, **scope)

    def recorded_commands(self, device, token=None):
        return self.client(token, device).get('/api/commands')

    def set_log_alias(self, device, kind, name, alias, token=None):
        client = self.client(token, device)
        if not client.serial:
            raise ClientError('Log aliases require an identified board')
        return client.post('/api/log-alias', serial=client.serial, kind=kind, name=name, alias=alias)


def register_archive_tools(server, access, Context, read_only, write, call):
    """Register the HTTP archive operations with the selected MCP transport."""
    @server.tool(annotations=read_only, structured_output=True)
    def list_logs(device: str, ctx: Context, archive_connection: str = '') -> dict[str, Any]:
        """List archived files and boot IDs. For an unidentified UART, the owner can choose an earlier capture by passing its ID from connections."""
        return call(ctx, access.logs, device=device, archive_connection=archive_connection)

    @server.tool(annotations=read_only, structured_output=True)
    def read_boot(device: str, boot_id: str, ctx: Context, offset: int = 0, limit: int = 32768,
                  archive_connection: str = '') -> dict[str, Any]:
        """Read one archived boot in bounded byte pages, pinned to its boot ID. Continue with off while more is true."""
        return call(ctx, access.boot, device=device, boot_id=boot_id, offset=offset, limit=limit,
                    archive_connection=archive_connection)

    @server.tool(annotations=read_only, structured_output=True)
    def search_boots(device: str, query: str, ctx: Context, offset: int = 0, limit: int = 20,
                     since: str = '', until: str = '', count: bool = False, recent: bool = False,
                     anchor_file: str = '', anchor_off: int | None = None, archive_connection: str = '') -> dict[str, Any]:
        """Search boot archives newest first. Blank bounds search all retained time, or use recent=true for the last 24 hours. Continue with next_offset, the same query and capture, the first page's anchor (file as anchor_file, file_off as anchor_off), and any since/until returned in bounds. Bounds are inclusive collector-local times (YYYY-MM-DDTHH:MM[:SS]). Use the same anchor with count=true for an exact total. Results include file and file_off for read_archive_log."""
        return call(ctx, access.search_boots, device=device, query=query, offset=offset, limit=limit,
                    since=since, until=until, count=count, recent=recent, anchor_file=anchor_file,
                    anchor_off=anchor_off, archive_connection=archive_connection)

    @server.tool(annotations=read_only, structured_output=True)
    def compare_boots(baseline_device: str, baseline_boot: str, target_device: str, target_boot: str,
                      ctx: Context) -> dict[str, Any]:
        """Compare two archived boots using the same clues and changed lines as the Web workbench. Use boot IDs from list_logs. Both boards must be within the caller's grant."""
        return call(ctx, access.compare_boots, baseline_device=baseline_device, baseline_boot=baseline_boot,
                    target_device=target_device, target_boot=target_boot)

    @server.tool(annotations=read_only, structured_output=True)
    def read_archive_log(device: str, file: str, ctx: Context, offset: int = 0,
                         archive_connection: str = '') -> dict[str, Any]:
        """Read original serial, SSH or ADB lines around a file byte offset. Use the filename and any selected archive_connection from the original search or listing."""
        return call(ctx, access.read_archive_log, device=device, file=file, offset=offset,
                    archive_connection=archive_connection)

    @server.tool(annotations=read_only, structured_output=True)
    def read_log_preview(device: str, ctx: Context, file: str = '', boot_id: str = '',
                         cursor: dict[str, Any] | None = None, archive_connection: str = '',
                         complete_small: bool = False) -> dict[str, Any]:
        """Read the same paged archive preview as Web. Choose one file or boot_id from list_logs and keep the original archive_connection. Pass previous or next back unchanged as cursor. Use cursor {file, off} for an exact search hit, {seek} for a byte position in the whole preview, {tail: 1} for the latest page, or {after: range.end} to follow its appended output. Lines include original file offsets for share links. complete_small allows the Web's bounded complete view for small logs."""
        return call(ctx, access.read_log_preview, device=device, file=file, boot_id=boot_id, cursor=cursor,
                    archive_connection=archive_connection, complete_small=complete_small)

    @server.tool(annotations=read_only, structured_output=True)
    def read_live_log_preview(device: str, ctx: Context, tail_lines: int = 0,
                              grep: str = '') -> dict[str, Any]:
        """Read the latest shareable serial log lines for an identified board. Each line's off is its original byte offset in file. Pass both to create_log_line_link to keep the location after the line leaves this window. Optional tail_lines (1-2000) returns only the newest lines. Optional grep (at most 200 characters) keeps lines containing a case-insensitive substring; separate alternatives with |, for example "ROM:|U-Boot SPL". Regular expressions are not interpreted. tail_lines applies after grep. The default returns the full live window. Requires board-level log access."""
        return call(ctx, access.live_log_preview, device=device, tail_lines=tail_lines, grep=grep)

    @server.tool(annotations=read_only, structured_output=True)
    def read_task_serial_log(device: str, task_id: str, ctx: Context) -> dict[str, Any]:
        """Read the same archived serial excerpt as Web Task Details, using its original task ID and an identified board involved in that task. Returns collector timestamps, text and whether the window was limited. This is the board's serial log during the task, separate from command stdout. Agent grants can read only their own tasks."""
        return call(ctx, access.task_serial_log, device=device, task_id=task_id)

    @server.tool(annotations=read_only, structured_output=True)
    def get_log_download(device: str, file: str, ctx: Context, archive_connection: str = '') -> dict[str, Any]:
        """Get the authenticated HTTP download path for a complete log file, as in Web archive downloads. Use a filename and capture from list_logs. Fetch the path from the same origin as /mcp using the same Bearer credential."""
        return call(ctx, access.log_download, device=device, file=file, archive_connection=archive_connection)

    @server.tool(annotations=read_only, structured_output=True)
    def create_log_line_link(device: str, file: str, offset: int, ctx: Context, boot_id: str = '',
                             archive_connection: str = '') -> dict[str, Any]:
        """Validate a log line and return its path relative to the Web station origin. The recipient needs existing Web access. Use its file byte offset from read_live_log_preview, read_log_preview, read_archive_log, or search_boots."""
        return call(ctx, access.archive_line_link, device=device, file=file, offset=offset, boot_id=boot_id,
                    archive_connection=archive_connection)

    @server.tool(annotations=read_only, structured_output=True)
    def list_archived_commands(device: str, ctx: Context, view: Literal['history', 'frequent'] = 'history',
                               offset: int = 0, limit: int = 20, archive_connection: str = '') -> dict[str, Any]:
        """List recognized shell echoes from serial, SSH and ADB archives. History is newest first and provides offset pagination, total, and original file and byte off. Frequent returns the top commands with use counts."""
        return call(ctx, access.archived_commands, device=device, view=view, offset=offset, limit=limit,
                    archive_connection=archive_connection)

    @server.tool(annotations=read_only, structured_output=True)
    def list_recorded_commands(device: str, ctx: Context) -> dict[str, Any]:
        """Read the common commands shown by the Web terminal's quick suggestions. Uses recorded terminal input. Use list_archived_commands to include recognized command echoes from past serial, SSH and ADB logs."""
        return call(ctx, access.recorded_commands, device=device)

    @server.tool(annotations=write, structured_output=True)
    def set_log_alias(device: str, kind: Literal['file', 'boot'], name: str, alias: str,
                      ctx: Context) -> dict[str, Any]:
        """Set or clear an archive filename or boot ID alias on the authorized board. An alias can protect a log from retention cleanup; an empty alias clears it."""
        return call(ctx, access.set_log_alias, device=device, kind=kind, name=name, alias=alias)
