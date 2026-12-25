export interface ArchiveContext {
  key: string;
  serial?: string;
  sid: string;
  connectionId?: string;
  logsSeq: number;
  archiveConnection?: string;
}

export interface LogAnchor {file: string; off: number}

export interface BootLog {
  id: string;
  number: number;
  started?: string;
  dates?: string[];
  date?: string;
  marker?: string;
  alias?: string;
  file?: string;
  file_off?: number;
}

export interface PreviewOptions {
  byId(id: 'archive-position-seek' | 'archive-copy-fallback'): HTMLInputElement;
  byId(id: string): HTMLElement;
  formatBytes(bytes: number): string;
  fetch: typeof fetch;
  shareOrigin(): string;
  isCurrent(ctx: ArchiveContext | null): ctx is ArchiveContext;
}

interface LinkedArchive {name: string; label: string; url: string; anchor: LogAnchor}

export function errorMessage(error: unknown) {
  return error instanceof Error ? error.message : String(error);
}

export function revealRow(element: Element, block: ScrollLogicalPosition) {
  const alignment: ScrollIntoViewOptions & {container: 'nearest'} = {block, inline: 'nearest', container: 'nearest'};
  element.scrollIntoView(alignment);
}

export function connectionQuery(ctx: ArchiveContext) {
  // The default API path reads the current attachment and also works for
  // a link scoped to that connection. Only an older capture needs its ID.
  return !ctx.serial && ctx.archiveConnection && ctx.archiveConnection !== ctx.connectionId
    ? '&archive_connection=' + encodeURIComponent(ctx.archiveConnection) : '';
}

export function archiveName(ctx: ArchiveContext, name: string) {
  return !ctx.serial && ctx.archiveConnection ? ctx.archiveConnection + ':' + name : name;
}

export function linkedArchive(board: {key: string; serial?: string; archive_keys?: string[]}): LinkedArchive | undefined {
  var params = new URLSearchParams((window.location?.hash || '').slice(1));
  var target = params.get('device'), file = params.get('log'), offset = params.get('at');
  if (!target || !file ||
      !/^\d+$/.test(offset || '') || !Number.isSafeInteger(Number(offset))) return;
  const connection = params.get('connection') || '', boot = params.get('boot');
  const viaPort = ![board.serial, board.key].includes(target) || (!!board.serial && !!connection);
  const query = new URLSearchParams({key:board.key, serial:viaPort ? '' : board.serial || ''});
  if (viaPort) {
    if (!board.archive_keys?.includes(target) || !/^[0-9a-f]{24}$/.test(connection)) return;
    query.set('archive_key', target);
  }
  if (boot) query.set('id', boot); else query.set('file', file);
  if (connection) query.set('archive_connection', connection);
  return {
    name: (connection ? connection + ':' : '') + (boot || file),
    label: viaPort ? '接口历史日志 · ' + file : boot ? '启动日志 · ' + file : '串口日志 · ' + file,
    url: '/api/' + (boot ? 'boot-log?' : 'log?') + query,
    anchor: {file:file, off:Number(offset)}
  };
}
