// Board archive selection and boot search. Terminal tabs remain owned by app.
import {mountBootSearch} from './boot-search';
import {archiveName, connectionQuery, errorMessage, linkedArchive, revealRow,
  type ArchiveContext, type BootLog, type LogAnchor, type PreviewOptions} from './model';
import {mountPreview} from './preview';

interface ArchiveFile {name: string; size: number; date?: string; alias?: string; kind?: string}
interface ArchiveConnection {id: string; started?: string; current?: boolean; last_seen: number; size: number}
interface ArchiveCatalog {
  key?: string;
  error?: string;
  files?: ArchiveFile[];
  boots?: BootLog[];
  connections?: ArchiveConnection[];
  archive?: string;
  archive_connection?: string;
  current_boot?: string;
  current_serial_log?: string;
}
interface ArchiveState {
  key: string;
  serial: string;
  connection: string;
  liveConnection?: string;
  filter: string;
  captures: ArchiveConnection[];
  snapshot?: CatalogSnapshot;
  selectedBoot?: {id: string; date: string; reveal: boolean};
}
interface ArchiveDay {files: ArchiveFile[]; boots: BootLog[]}
interface CatalogSnapshot extends ArchiveDay {
  location: string;
  currentBoot?: string;
  currentSerialLog?: string;
}
interface CatalogDay extends ArchiveDay {date: string; open: boolean; populated: boolean}
interface CatalogView {
  ctx: ArchiveContext;
  scope: ArchiveState;
  snapshot: CatalogSnapshot;
  days: CatalogDay[];
  selected?: ArchiveState['selectedBoot'];
  filtering: boolean;
  allowAliases: boolean;
}
type AliasKind = 'boot' | 'file';
interface AliasEdit {
  ctx: ArchiveContext;
  serial: string;
  kind: AliasKind;
  name: string;
  value: string;
  error: string;
}
interface AliasEditorProps {
  edit: AliasEdit;
  pending: boolean;
  change(value: string): void;
  save(): void;
  close(): void;
}
type InputId = 'archive-position-seek' | 'archive-copy-fallback' | 'archive-filter';
interface Options extends PreviewOptions {
  byId(id: InputId): HTMLInputElement;
  byId(id: 'archive-alias-dialog'): HTMLDialogElement;
  byId(id: string): HTMLElement;
  getView(): ArchiveContext | null;
  logsVisible(): boolean;
  openLogs(): void;
  setSearchDraft(query: string): void;
  canEdit(): boolean;
  openArchive(ctx: ArchiveContext, name: string, label: string, url: string, anchor?: LogAnchor | null, query?: string): void;
}

const {h, render, Fragment} = window.preact;
function ArchiveAliasEditor({edit, pending, change, save, close}: AliasEditorProps) {
  return h(Fragment, null,
    h('header', {class:'agent-share-head'}, h('strong', {id:'archive-alias-title'}, '日志别名'),
      h('button', {type:'button', onClick:close}, '关闭')),
    h('form', {id:'archive-alias-form', 'aria-busy':pending, onSubmit:(event: Event) => {
      event.preventDefault();
      save();
    }},
    h('label', {class:'ft-field'}, '别名', h('input', {
      id:'archive-alias-name', maxLength:80, autoComplete:'off', autoFocus:true,
      placeholder:'例如 RC3 第 11 次唤醒', value:edit.value, readOnly:pending,
      onInput:event => change(event.currentTarget.value),
    })),
    h('div', {class:'ft-actions'}, h('button', {id:'archive-alias-save', type:'submit', class:'pri',
      disabled:pending}, '保存')),
    h('p', {id:'archive-alias-status', class:'log-note', role:'status'}, edit.error ||
      (pending ? '正在保存日志别名…' : ''))));
}

function freshArchiveState(ctx?: ArchiveContext): ArchiveState {
  return {key:ctx?.key || '', serial:ctx?.serial || '', liveConnection:ctx?.connectionId,
    connection:'', filter:'', captures:[]};
}

function matchesArchiveScope(state: ArchiveState, ctx: ArchiveContext) {
  return state.key === ctx.key && state.serial === (ctx.serial || '') && state.liveConnection === ctx.connectionId;
}

function create(options: Options) {
  var $ = options.byId, fmt = options.formatBytes;
  var fetch = options.fetch, isCurrent = options.isCurrent;
  let archiveState = freshArchiveState();
  const preview = mountPreview(options);
  const aliasDialog = $('archive-alias-dialog');
  // Installed pages can still have the inline editor.
  aliasDialog.textContent = '';
  let aliasEdit: AliasEdit | null = null;
  const pendingAliases = new Set<string>();
  const bootSearch = mountBootSearch($('boot-search-results'), {
    fetch, isCurrent, getView:options.getView, connectionQuery,
    logsVisible:options.logsVisible, openLogs:options.openLogs, setSearchDraft:options.setSearchDraft,
    openMatch:openBootLog,
  });
  const catalogBox = $('d-logs'), captureBox = $('archive-connections');
  const filterBox = $('archive-filter-control');
  const locationBox = $('log-location');
  let catalogView: CatalogView | null = null;
  function openCommand(ctx: ArchiveContext, entry: LogAnchor & {kind: 'serial' | 'ssh' | 'adb'; at?: string}) {
    if (!isCurrent(ctx) || !entry.file || !Number.isSafeInteger(entry.off)) return;
    var params = new URLSearchParams({key:ctx.key, serial:ctx.serial || '', file:entry.file});
    var kind = {serial:'串口日志', ssh:'SSH 记录', adb:'ADB 记录'}[entry.kind];
    options.openArchive(ctx, archiveName(ctx, entry.file), kind + ' · ' + (entry.at || entry.file),
      '/api/log?' + params + connectionQuery(ctx), {file:entry.file, off:entry.off});
  }
  function aliasKey({serial, kind, name}: AliasEdit) {
    return JSON.stringify([serial, kind, name]);
  }

  function paintAlias() {
    const edit = aliasEdit;
    render(edit ? h(ArchiveAliasEditor, {edit, pending:pendingAliases.has(aliasKey(edit)),
      change:value => { edit.value = value; }, save:() => { void saveAlias(edit); }, close:closeAlias}) : null, aliasDialog);
  }

  function closeAlias() {
    if (aliasDialog.open) aliasDialog.close();
    if (!aliasEdit) return;
    aliasEdit = null;
    paintAlias();
  }

  function editAlias(ctx: ArchiveContext, kind: AliasKind, name: string, alias?: string) {
    if (!isCurrent(ctx) || !ctx.serial || !options.canEdit()) return;
    aliasEdit = {ctx, serial:ctx.serial, kind, name, value:alias || '', error:''};
    paintAlias();
    if (!aliasDialog.open) aliasDialog.showModal();
  }

  async function saveAlias(edit: AliasEdit) {
    const current = () => aliasEdit === edit && aliasDialog.open && isCurrent(edit.ctx) && options.canEdit();
    const key = aliasKey(edit);
    if (!current() || pendingAliases.has(key)) return;
    pendingAliases.add(key);
    edit.error = '';
    paintAlias();
    let saved: string | undefined;
    try {
      const response = await fetch('/api/log-alias', {method:'POST', headers:{'Content-Type':'application/json'},
        body:JSON.stringify({key:edit.ctx.key, serial:edit.serial, kind:edit.kind, name:edit.name, alias:edit.value})});
      const data: {alias?: string; error?: string} = await response.json();
      if (!response.ok || data.error || typeof data.alias !== 'string') {
        throw new Error(data.error || '保存日志别名失败');
      }
      saved = data.alias;
      if (current()) closeAlias();
      if (options.getView()?.serial === edit.serial) loadLogs();
    } catch (error) {
      if (current()) edit.error = errorMessage(error);
    } finally {
      pendingAliases.delete(key);
      const reopened = aliasEdit;
      if (reopened && aliasKey(reopened) === key && isCurrent(reopened.ctx)) {
        if (reopened !== edit && saved !== undefined) reopened.value = saved;
        paintAlias();
      }
    }
  }
  function archiveDate(file: ArchiveFile) {
    if (file.date) return file.date;
    var match = /(\d{4})(\d\d)(\d\d)\.log$/.exec(file.name);
    return match ? match[1] + '-' + match[2] + '-' + match[3] : '日期未知';
  }

  function bootStartDate(boot: BootLog) {
    return (boot.started || '').slice(0, 10) || (boot.dates || [])[0] || '';
  }

  function openBootLog(ctx: ArchiveContext | null, boot: BootLog, query = '') {
    if (!isCurrent(ctx)) return;
    archiveState.selectedBoot = {id:boot.id, date:boot.date || bootStartDate(boot), reveal:!!boot.file};
    var url = '/api/boot-log?key=' + encodeURIComponent(ctx.key)
      + '&serial=' + encodeURIComponent(ctx.serial || '') + '&id=' + encodeURIComponent(boot.id) + connectionQuery(ctx);
    if (matchesArchiveScope(archiveState, ctx) && boot.id === archiveState.snapshot?.currentBoot) url += '&tail=1';
    options.openArchive(ctx, archiveName(ctx, boot.id), boot.alias || '启动 #' + boot.number + ' · ' + (boot.started || ''), url,
      boot.file && typeof boot.file_off === 'number' && Number.isSafeInteger(boot.file_off)
        ? {file:boot.file, off:boot.file_off} : null, query);
    renderArchive(options.getView());
  }

  function canUseCatalog(view: CatalogView) {
    return catalogView === view && isCurrent(view.ctx) && archiveState === view.scope
      && archiveState.snapshot === view.snapshot;
  }

  function CatalogFile({view, file, single}: {view: CatalogView; file: ArchiveFile; single: boolean}) {
    const ctx = view.ctx;
    const url = '/api/log?key=' + encodeURIComponent(ctx.key) + '&serial=' + encodeURIComponent(ctx.serial || '')
      + '&file=' + encodeURIComponent(file.name) + connectionQuery(ctx);
    const name = archiveName(ctx, file.name);
    return h('div', {className:'log-row'},
      h('button', {type:'button', title:file.name, 'data-entry':'file:' + file.name,
        'data-i18n-ignore':file.alias || !single ? '' : undefined,
        'aria-current':ctx.sid === 'log:' + name ? 'true' : undefined,
        onClick:() => {
          if (canUseCatalog(view)) options.openArchive(ctx, name, file.alias || '串口日志 · ' + archiveDate(file),
            file.name === view.snapshot.currentSerialLog ? url + '&tail=1' : url);
        }}, file.alias || (single ? '查看全天日志' : file.name)),
      h('span', {className:'log-size'}, fmt(file.size)),
      h('a', {className:'log-download', 'data-entry':'download:' + file.name, href:url + '&download=1', download:file.name,
        onClick:(event: MouseEvent) => { if (!canUseCatalog(view)) event.preventDefault(); }}, '下载'),
      view.allowAliases && h('button', {type:'button', 'data-entry':'alias:file:' + file.name, onClick:() => {
        if (canUseCatalog(view)) editAlias(ctx, 'file', file.name, file.alias);
      }}, '别名'));
  }

  function CatalogBoot({view, date, boot}: {view: CatalogView; date: string; boot: BootLog}) {
    const ctx = view.ctx, selected = view.selected;
    const current = ctx.sid === 'log:' + archiveName(ctx, boot.id)
      && (selected?.id !== boot.id || selected.date === date);
    return h('div', {className:'boot-entry'},
      h('button', {type:'button', className:'boot-row', 'data-entry':'boot:' + boot.id,
        'aria-current':current ? 'true' : undefined, onClick:() => {
          if (canUseCatalog(view)) openBootLog(ctx, {...boot, date});
        }},
      h('strong', {'data-i18n-ignore':boot.alias ? '' : undefined},
        '启动 #' + boot.number + (boot.alias ? ' · ' + boot.alias : '')),
      h('span', null, bootStartDate(boot) === date ? (boot.started || '').slice(11)
        : '跨日延续 · 起于 ' + (boot.started || '时间未知')),
      h('small', {'data-i18n-ignore':''}, boot.marker || '')),
      view.allowAliases && h('button', {type:'button', 'data-entry':'alias:boot:' + boot.id, onClick:() => {
        if (canUseCatalog(view)) editAlias(ctx, 'boot', boot.id, boot.alias);
      }}, '别名'));
  }

  function CatalogDate({view, day}: {view: CatalogView; day: CatalogDay}) {
    return h('details', {className:'archive-day', 'data-date':day.date,
      // Native keyboard/pointer changes open before its queued toggle event.
      // Read the property again when committing a refresh or revealing a match.
      ref:(node: HTMLDetailsElement | null) => { if (node && node.open !== day.open) node.open = day.open; },
      onToggle:(event: Event) => {
        if (catalogView !== view) return;
        const open = (event.currentTarget as HTMLDetailsElement).open;
        if (day.open === open) return;
        day.open = open;
        day.populated ||= open;
        paintCatalog(view);
      }},
    h('summary', {'aria-current':view.selected?.date === day.date ? 'true' : undefined}, day.date),
    day.populated && day.files.map(file => h(CatalogFile, {key:file.name, view, file, single:day.files.length === 1})),
    day.populated && day.boots.map(boot => h(CatalogBoot, {key:boot.id, view, date:day.date, boot})));
  }

  function paintCatalog(view: CatalogView) {
    render(view.days.length ? h(Fragment, null, view.days.map(day => h(CatalogDate, {key:day.date, view, day})))
      : view.filtering ? '没有匹配的归档日志' : '还没有串口日志文件', catalogBox);
  }

  function showCatalogMessage(message: string | null = null) {
    catalogView = null;
    render(message, catalogBox);
  }

  function paintCatalogControls(ctx: ArchiveContext | null) {
    const scope = archiveState;
    const active = isCurrent(ctx) && matchesArchiveScope(scope, ctx);
    captureBox.hidden = !active || !scope.captures.length;
    render(captureBox.hidden ? null : h('select', {'aria-label':'选择串口连接', value:scope.connection,
      onChange:(event: import('preact').TargetedEvent<HTMLSelectElement>) =>
        chooseCapture(ctx, scope, event.currentTarget.value)},
    scope.captures.map(capture => h('option', {key:capture.id, value:capture.id},
      (capture.current ? '当前连接' : '历史连接') + ' · '
        + (capture.started || new Date(capture.last_seen * 1000).toLocaleString()) + ' · ' + fmt(capture.size)))), captureBox);
    render(h('input', {id:'archive-filter', type:'search', placeholder:'搜索别名、日期或文件名',
      'aria-label':'筛选归档日志', value:scope.filter, onInput:event => {
        if (archiveState !== scope) return;
        scope.filter = event.currentTarget.value;
        renderArchive(options.getView());
      }}), filterBox);
    render(active ? scope.snapshot?.location || '' : '', locationBox);
  }

  function chooseCapture(ctx: ArchiveContext | null, scope: ArchiveState, connection: string) {
    if (!isCurrent(ctx) || scope !== archiveState || !matchesArchiveScope(scope, ctx)
        || scope.connection === connection || !scope.captures.some(capture => capture.id === connection)) return;
    scope.connection = connection;
    // While loading, neither filtering nor a late refresh may rebuild the old capture's rows under the new URL.
    scope.snapshot = undefined;
    bootSearch.clear();
    showCatalogMessage('正在读取日志…');
    paintCatalogControls(ctx);
    loadLogs();
  }

  function renderArchive(ctx: ArchiveContext | null) {
    const scope = archiveState, snapshot = scope.snapshot;
    if (!isCurrent(ctx) || !matchesArchiveScope(scope, ctx) || !snapshot) return;
    let selected = scope.selectedBoot;
    if (selected && ctx.sid !== 'log:' + archiveName(ctx, selected.id)) selected = undefined;
    const filter = scope.filter.trim().toLowerCase();
    function matches(fields: (string | undefined)[]) { return !filter || fields.join(' ').toLowerCase().includes(filter); }
    const focused = document.activeElement as HTMLElement | null;
    const focusedDate = focused?.closest?.<HTMLDetailsElement>('#d-logs .archive-day')?.dataset.date;
    const expandedDates = new Map(Array.from(catalogBox.children as HTMLCollectionOf<HTMLDetailsElement>,
      day => [day.dataset?.date, day.open]));

    const entries = new Map<string, ArchiveDay>();
    function archiveDay(date: string) {
      let day = entries.get(date);
      if (!day) {
        day = {files: [], boots: []};
        entries.set(date, day);
      }
      return day;
    }
    snapshot.files.forEach(file => {
      const date = archiveDate(file);
      if (matches([file.alias, file.name, date])) archiveDay(date).files.push(file);
    });
    snapshot.boots.forEach(boot => {
      const dates = boot.dates?.length ? boot.dates : [bootStartDate(boot) || '日期未知'];
      new Set(dates).forEach(date => {
        if ((selected?.id === boot.id && selected.date === date)
            || matches([boot.alias, boot.started, boot.marker, date])) archiveDay(date).boots.push(boot);
      });
    });
    const days = Array.from(entries.keys()).sort().reverse().map((date, index): CatalogDay => {
      const open = !!(selected?.reveal && selected.date === date) || !!filter || (expandedDates.get(date) ?? index === 0);
      return {date, open, populated:open, ...archiveDay(date)};
    });
    const view: CatalogView = {ctx, scope, snapshot, days, selected,
      filtering:!!filter, allowAliases:!!ctx.serial && options.canEdit()};
    catalogView = view;
    paintCatalog(view);
    function findDay(date: string) {
      return Array.from(catalogBox.children as HTMLCollectionOf<HTMLDetailsElement>).find(day => day.dataset?.date === date);
    }
    if (selected?.reveal) {
      const day = findDay(selected.date);
      if (day) {
        selected.reveal = false;
        const target = day.querySelector('.boot-row[aria-current="true"]') || day.querySelector('summary');
        if (target) revealRow(target, 'nearest');
      }
    }
    if (focused && focusedDate && document.activeElement !== focused) {
      const day = findDay(focusedDate);
      const entry = focused.dataset.entry && day && Array.from(day.querySelectorAll<HTMLElement>('[data-entry]'))
        .find(node => node.dataset.entry === focused.dataset.entry);
      (entry || day?.querySelector('summary'))?.focus({preventScroll:true});
    }
  }

  function loadLogs() {
    if (aliasEdit && !isCurrent(aliasEdit.ctx)) closeAlias();
    const ctx = options.getView();
    if (!isCurrent(ctx)) return;
    // Older asset shells clear the catalog themselves when selecting a board.
    if (!catalogBox.firstChild) showCatalogMessage();
    if (!matchesArchiveScope(archiveState, ctx)) {
      archiveState = freshArchiveState(ctx);
      showCatalogMessage();
    }
    const scope = archiveState;
    const seq = ++ctx.logsSeq, requestedConnection = scope.connection;
    // Command history and log links share the selection even while the
    // catalog for this capture is being fetched, including after tab changes.
    ctx.archiveConnection = requestedConnection;
    paintCatalogControls(ctx);
    const currentRequest = () => isCurrent(ctx) && seq === ctx.logsSeq && archiveState === scope
      && scope.connection === requestedConnection;
    fetch('/api/logs?key=' + encodeURIComponent(ctx.key) + '&serial=' + encodeURIComponent(ctx.serial || '')
      + connectionQuery(ctx), { cache: 'no-store' })
      .then(function (r) { return r.json(); })
      .then(function (d: ArchiveCatalog) {
        if (!currentRequest() || (d.key && d.key !== ctx.key)) return;
        if (d.error) throw new Error(d.error);
        ctx.archiveConnection = d.archive_connection || '';
        scope.connection = ctx.archiveConnection;
        scope.captures = d.connections || [];
        scope.snapshot = {
          files:(d.files || []).filter(file => file.kind ? file.kind === 'serial' : !/^(ssh|adb)-/.test(file.name)),
          boots:d.boots || [],
          currentSerialLog:d.current_serial_log,
          currentBoot:d.current_boot,
          location:d.archive ? 'logs/' + d.archive + '/' : '待识别连接的临时日志',
        };
        paintCatalogControls(ctx);
        renderArchive(ctx);
      }).catch(function (e) {
        if (currentRequest()) showCatalogMessage('读取日志列表失败：' + errorMessage(e));
      });
  }

  paintCatalogControls(null);
  aliasDialog.addEventListener('close', function () { if (!aliasDialog.open) closeAlias(); });

  return {
    load: loadLogs, clearCatalog: showCatalogMessage, closeAlias: closeAlias,
    search: bootSearch.search, searchAll: bootSearch.searchAll, clearSearch: bootSearch.clear,
    linkedArchive: linkedArchive, openCommand: openCommand,
    ...preview,
    startRefresh: function () {
      return setInterval(function () {
        if (options.getView() && options.logsVisible()
            && document.visibilityState !== 'hidden') loadLogs();
      }, 15000);
    }
  };
}

export const archives = {create};
Object.assign(window, {DeckLabArchives: archives});
