// Board archive selection and boot search. Terminal tabs remain owned by app.
const deckLabArchives = (function (global: Window) {
  'use strict';

  interface ArchiveFile {name: string; size: number; date?: string; alias?: string; kind?: string}
  interface BootLog {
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
  interface BootMatch extends BootLog {excerpt?: string; at?: string}
  interface ArchiveConnection {id: string; started?: string; current?: boolean; last_seen: number; size: number}
  interface ArchiveContext {
    key: string;
    serial?: string;
    sid: string;
    connectionId?: string;
    logsSeq: number;
    archiveConnection?: string;
  }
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
  interface LogAnchor {file: string; off: number}
  interface LinkedArchive {name: string; label: string; url: string; anchor: LogAnchor}
  interface ArchiveCursor {file?: string; off?: number; before?: number; after?: number; seek?: number; tail?: number}
  interface ArchiveRange {start: number; end: number; size: number}
  interface ArchiveLine extends LogAnchor {archiveOff: number; text: string; element?: HTMLDivElement | null}
  interface ArchiveBlock {
    id: number;
    element?: HTMLDivElement | null;
    lines: ArchiveLine[];
    previous?: ArchiveCursor;
    next?: ArchiveCursor;
    range?: ArchiveRange;
  }
  interface PreviewReply {
    error?: string;
    file?: string;
    lines?: {file?: string; off: number; text?: string; archive_off?: number}[];
    previous?: ArchiveCursor;
    next?: ArchiveCursor;
    range?: ArchiveRange;
    current?: boolean;
    complete?: boolean;
    // Older backends may send the original terminal payload instead of preview rows.
    data?: string;
    data_b64?: string;
    start_off?: number;
    off?: number;
    size?: number;
    more?: boolean;
  }
  type PreviewDirection = 'initial' | 'tail' | 'follow' | 'earlier' | 'later' | 'seek';
  interface PreviewState {
    ctx: ArchiveContext;
    url: URL;
    anchor?: LogAnchor | null;
    searchQuery: string;
    blocks: ArchiveBlock[];
    selected: {line: ArchiveLine} | null;
    shareUrl: string;
    position: number;
    fallback: (reply: PreviewReply) => void;
    canFollow: boolean;
    following: boolean;
    loading: boolean;
    controller?: AbortController | null;
    size: number;
    timer?: number;
    seekTimer?: number;
    seekFinished?: boolean;
    seekStep?: number | null;
    seekInFlight?: number | null;
    renderedSeek?: number | null;
    followError?: boolean;
    atEnd?: boolean;
    complete?: boolean;
  }
  interface BootSearchState {
    ctx: ArchiveContext;
    query: string;
    since: string;
    until: string;
    recent: boolean;
    controller: AbortController;
    offset: number;
    pageSeq: number;
    page?: {results: BootMatch[]; more: boolean} | null;
    countState: '' | 'pending' | 'failed' | 'done';
    total: number | null;
    anchor?: {file: string; file_off: number};
    error?: string;
  }
  interface BootSearchReply {
    error?: string;
    results?: BootMatch[];
    bounds?: {since: string; until: string};
    total?: number;
    more?: boolean;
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
  type InputId = 'archive-position-seek' | 'archive-copy-fallback' | 'archive-filter'
    | 'terminal-search' | 'boot-search-since' | 'boot-search-until' | 'boot-search-page';
  interface Options {
    byId(id: InputId): HTMLInputElement;
    byId(id: 'archive-alias-dialog'): HTMLDialogElement;
    byId(id: string): HTMLElement;
    formatBytes(bytes: number): string;
    fetch: typeof fetch;
    isCurrent(ctx: ArchiveContext | null): ctx is ArchiveContext;
    getView(): ArchiveContext | null;
    logsVisible(): boolean;
    openLogs(): void;
    canEdit(): boolean;
    openArchive(ctx: ArchiveContext, name: string, label: string, url: string, anchor?: LogAnchor | null, query?: string): void;
  }

  const {h, render, Fragment, Component} = global.preact;
  function errorMessage(error: unknown) {
    return error instanceof Error ? error.message : String(error);
  }

  function revealRow(element: Element, block: ScrollLogicalPosition) {
    const alignment: ScrollIntoViewOptions & {container: 'nearest'} = {block, inline: 'nearest', container: 'nearest'};
    element.scrollIntoView(alignment);
  }

  function BootMatches({matches, query, open}: {matches: BootMatch[]; query: string; open: (match: BootMatch) => void}) {
    return h(Fragment, null, matches.map(function (match, index) {
      var text = match.excerpt || '';
      if (match.at && text.startsWith(match.at + '  ')) {
        var body = text.slice(match.at.length + 2);
        if (body.toLowerCase().includes(query.toLowerCase())) text = body;
      }
      return h('button', {key: index, type: 'button', className: 'boot-search-match', onClick: () => open(match)},
        h('span', {ref: (excerpt: HTMLSpanElement | null) => {
          if (excerpt) {
            excerpt.textContent = '';
            global.DeckLabShellHighlight.render(excerpt, text, query);
          }
        }}));
    }));
  }

  interface ArchiveLineProps {
    line: ArchiveLine;
    query: string;
    selected: boolean;
    choose: (line: ArchiveLine) => void;
  }

  class ArchiveLineView extends Component<ArchiveLineProps> {
    private attach = (element: HTMLDivElement | null) => {
      this.props.line.element = element;
      if (element) this.paintText(element);
    };

    private paintText(element: HTMLDivElement) {
      element.textContent = '';
      global.DeckLabShellHighlight.render(element, this.props.line.text, this.props.query);
    }

    shouldComponentUpdate(next: ArchiveLineProps) {
      return next.selected !== this.props.selected || next.query !== this.props.query;
    }

    componentDidUpdate(previous: ArchiveLineProps) {
      const {line, query} = this.props;
      if (line.element && previous.query !== query) this.paintText(line.element);
    }

    render({selected}: ArchiveLineProps) {
      return h('div', {className:'archive-line', 'data-i18n-ignore':'',
        'aria-current':selected ? 'true' : undefined, ref:this.attach, onClick:() => this.props.choose(this.props.line)});
    }
  }

  interface ArchivePageProps {
    block: ArchiveBlock;
    lines: ArchiveLine[];
    query: string;
    selected?: ArchiveLine;
    choose: ArchiveLineProps['choose'];
  }

  class ArchivePageView extends Component<ArchivePageProps> {
    private attach = (element: HTMLDivElement | null) => { this.props.block.element = element; };

    shouldComponentUpdate(next: ArchivePageProps) {
      return next.lines !== this.props.lines || next.selected !== this.props.selected || next.query !== this.props.query;
    }

    render({lines, query, selected, choose}: ArchivePageProps) {
      return h('div', {ref:this.attach}, lines.map((line, index) =>
        h(ArchiveLineView, {key:index, line, query, selected:line === selected, choose})));
    }
  }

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
    const {showTerminalStatus} = global.DeckLabUI;
    var bootPageSize = 20;
    var bootSearch: BootSearchState | null = null;
    let archiveState = freshArchiveState();
    const preview = $('d-archive'), previewContent = $('archive-content'), positionHost = $('archive-position');
    // Keep the viewport node used by the terminal font and scroll adapters.
    preview.textContent = positionHost.textContent = '';
    const previewToolbar = previewSlot('archive-preview-tools', 'archive-live-follow', 'archive-copy-line');
    const previewLink = previewSlot('archive-preview-link', 'archive-copy-fallback');
    const positionSteps = 10000;
    let lineView: PreviewState | null = null, pageId = 0;
    const aliasDialog = $('archive-alias-dialog');
    // Installed pages can still have the inline editor.
    aliasDialog.textContent = '';
    let aliasEdit: AliasEdit | null = null;
    const pendingAliases = new Set<string>();
    const bootPanel = $('boot-search-results');
    // Installed pages may still contain the old inline form and pager.
    bootPanel.textContent = '';
    const bootDraft = {since:'', until:'', page:'1'};
    const catalogBox = $('d-logs'), captureBox = $('archive-connections');
    const filterBox = previewSlot('archive-filter-control', 'archive-filter');
    const locationBox = $('log-location');
    let catalogView: CatalogView | null = null;
    function connectionQuery(ctx: ArchiveContext) {
      // The default API path reads the current attachment and also works for
      // a link scoped to that connection. Only an older capture needs its ID.
      return !ctx.serial && ctx.archiveConnection && ctx.archiveConnection !== ctx.connectionId
        ? '&archive_connection=' + encodeURIComponent(ctx.archiveConnection) : '';
    }
    function archiveName(ctx: ArchiveContext, name: string) {
      return !ctx.serial && ctx.archiveConnection ? ctx.archiveConnection + ':' + name : name;
    }
    function linkedArchive(board: Pick<ArchiveContext, 'key' | 'serial'>): LinkedArchive | undefined {
      var params = new URLSearchParams((global.location?.hash || '').slice(1));
      var target = params.get('device'), file = params.get('log'), offset = params.get('at');
      if (!target || ![board.serial, board.key].includes(target) || !file ||
          !/^\d+$/.test(offset || '') || !Number.isSafeInteger(Number(offset))) return;
      var connection = board.serial ? '' : params.get('connection') || '', boot = params.get('boot');
      var query = new URLSearchParams({key:board.key, serial:board.serial || ''});
      if (boot) query.set('id', boot); else query.set('file', file);
      if (connection) query.set('archive_connection', connection);
      return {
        name: (connection ? connection + ':' : '') + (boot || file),
        label: boot ? '启动日志 · ' + file : '串口日志 · ' + file,
        url: '/api/' + (boot ? 'boot-log?' : 'log?') + query,
        anchor: {file:file, off:Number(offset)}
      };
    }
    function previewSlot(id: string, ...legacyIds: string[]) {
      const existing = $(id);
      if (existing) return existing;
      const legacy = legacyIds.map($);
      const host = document.createElement('span');
      host.id = id;
      host.style.display = 'contents';
      legacy[0].before(host);
      legacy.forEach(control => control.remove());
      return host;
    }

    function paintPreviewTools() {
      const view = lineView;
      render(h(Fragment, null,
        h('button', {id:'archive-live-follow', type:'button', hidden:!view?.canFollow,
          onClick:() => { if (view?.canFollow) followArchive(view, !view.following); }},
        view?.canFollow && !view.following ? '继续跟随' : '暂停跟随'),
        h('button', {id:'archive-copy-line', type:'button', hidden:!view, disabled:!view?.selected,
          title:'收件人通过已有的 DeckLab 网页权限访问', onClick:copyLine}, '复制此行链接')),
      previewToolbar);
      render(h('input', {id:'archive-copy-fallback', readOnly:true, hidden:!view?.shareUrl,
        'aria-label':'日志定位链接', 'data-i18n-ignore':'', value:view?.shareUrl || ''}), previewLink);
    }

    function paintPreviewPosition() {
      const view = lineView;
      const step = view?.seekStep ?? view?.position ?? 0, size = view?.size || 0;
      const ratio = step / positionSteps;
      const percent = (ratio * 100).toLocaleString(undefined, {maximumFractionDigits:1}) + '%';
      positionHost.hidden = !size;
      render(h(Fragment, null,
        h('input', {id:'archive-position-seek', type:'range', min:0, max:positionSteps, step:1, value:String(step),
          'aria-label':'整份日志位置', 'aria-orientation':'vertical', 'aria-controls':'d-archive',
          'aria-valuetext':percent + ' · ' + fmt(Math.round(ratio * size)) + ' / ' + fmt(size),
          title:'拖动跳转到整份日志中的任意位置',
          onInput:event => previewSeek(Number(event.currentTarget.value), false),
          onChange:event => previewSeek(Number(event.currentTarget.value), true)}),
        h('output', {id:'archive-position-value', for:'archive-position-seek'}, percent)), positionHost);
    }

    function paintPreviewPages() {
      const view = lineView;
      const blocks = view?.blocks || [], current = view?.selected?.line;
      const choose = (line: ArchiveLine) => {
        const selection = global.getSelection?.();
        if (!view || view !== lineView || (selection && !selection.isCollapsed && preview.contains(selection.anchorNode))) return;
        chooseLine(view, line);
        void copyLine();
      };
      previewContent.hidden = preview.hidden = !view;
      render(h(Fragment, null,
        h('button', {id:'archive-earlier', type:'button', hidden:!blocks[0]?.previous,
          onClick:() => readPage('earlier')}, '更早日志'),
        h('div', {id:'archive-pages'}, blocks.map(block =>
          h(ArchivePageView, {key:block.id, block, lines:block.lines, query:view?.searchQuery || '', choose,
            selected:current && block.lines.includes(current) ? current : undefined}))),
        h('button', {id:'archive-later', type:'button', hidden:!blocks[blocks.length - 1]?.next,
          onClick:() => readPage('later')}, '后续日志')), preview);
    }

    function chooseLine(view: PreviewState, line: ArchiveLine) {
      view.selected = {line};
      view.shareUrl = '';
      if (view.following) followArchive(view, false);
      else paintPreviewTools();
      paintPreviewPages();
    }

    function openCommand(ctx: ArchiveContext, entry: LogAnchor & {kind: 'serial' | 'ssh' | 'adb'; at?: string}) {
      if (!isCurrent(ctx) || !entry.file || !Number.isSafeInteger(entry.off)) return;
      var params = new URLSearchParams({key:ctx.key, serial:ctx.serial || '', file:entry.file});
      var kind = {serial:'串口日志', ssh:'SSH 记录', adb:'ADB 记录'}[entry.kind];
      options.openArchive(ctx, archiveName(ctx, entry.file), kind + ' · ' + (entry.at || entry.file),
        '/api/log?' + params + connectionQuery(ctx), {file:entry.file, off:entry.off});
    }
    function closePreview() {
      if (lineView) {
        lineView.controller?.abort();
        clearTimeout(lineView.timer);
        clearTimeout(lineView.seekTimer);
      }
      lineView = null;
      paintPreviewPages();
      paintPreviewTools();
      paintPreviewPosition();
      $('d-term').hidden = false;
    }
    function openPreview(ctx: ArchiveContext, url: string, anchor: LogAnchor | null | undefined,
        fallback: PreviewState['fallback'], searchQuery = '') {
      closePreview();
      var target = new URL(url, global.location?.origin || 'http://localhost');
      target.searchParams.delete('full');
      var follow = target.searchParams.get('tail') === '1' && !anchor;
      target.searchParams.delete('tail');
      lineView = {ctx, url:target, anchor, searchQuery, blocks:[], selected:null, shareUrl:'', position:0, loading:false,
        size:0, fallback, canFollow:follow, following:false};
      $('d-term').hidden = true;
      paintPreviewPages();
      paintPreviewTools();
      preview.scrollTop = 0;
      if (follow) followArchive(lineView, true);
      else readPage('initial');
    }
    function followArchive(view: PreviewState, follow: boolean) {
      if (follow === view.following) return;
      view.following = follow;
      paintPreviewTools();
      clearTimeout(view.timer);
      if (follow) readPage('tail');
      else if (view.loading) {
        view.controller?.abort();
        view.controller = null;
        view.loading = false;
      }
    }
    function updatePosition(view: PreviewState) {
      if (!view.size || view.seekStep != null || !view.blocks.length) return;
      var first = view.blocks[0], last = view.blocks[view.blocks.length - 1];
      var offset = first.range?.start || 0;
      if (!last.next && (view.atEnd || preview.scrollTop > 0)
          && preview.scrollHeight - preview.clientHeight - preview.scrollTop <= 2) {
        offset = view.size;
      } else if (preview.getBoundingClientRect) {
        var top = preview.getBoundingClientRect().top;
        var page = view.blocks.find(function (block) { return (block.element?.getBoundingClientRect().bottom ?? -Infinity) > top; });
        if (page?.range && page.lines.length) {
          var low = 0, high = page.lines.length - 1;
          while (low < high) {
            var mid = Math.floor((low + high) / 2);
            if ((page.lines[mid].element?.getBoundingClientRect().bottom ?? -Infinity) <= top) low = mid + 1;
            else high = mid;
          }
          offset = page.lines[low].archiveOff;
        }
      }
      view.position = Math.round(positionSteps * Math.min(offset, view.size) / view.size);
      paintPreviewPosition();
    }
    function seekLoaded(view: PreviewState, step: number) {
      var lines = view.blocks[0].lines;
      var target = Math.round(step / positionSteps * view.size);
      var low = 0, high = lines.length - 1;
      while (low < high) {
        var mid = Math.ceil((low + high) / 2);
        if (lines[mid].archiveOff <= target) low = mid;
        else high = mid - 1;
      }
      view.atEnd = step === positionSteps;
      if (view.atEnd || step === 0) preview.scrollTop = view.atEnd ? preview.scrollHeight : 0;
      else if (lines[low]?.element) revealRow(lines[low].element!, 'start');
    }
    function queueArchiveSeek(view: PreviewState, finish = false) {
      if (lineView !== view || view.seekStep == null) return;
      if (view.seekInFlight != null && (!finish || view.seekStep === view.seekInFlight)) return;
      if (view.seekInFlight == null && view.renderedSeek === view.seekStep) {
        if (finish) { view.seekStep = null; updatePosition(view); }
        return;
      }
      function request() {
        view.seekTimer = undefined;
        if (lineView !== view || view.seekStep == null) return;
        view.seekInFlight = view.seekStep;
        readPage('seek', view.seekInFlight);
      }
      if (finish) {
        clearTimeout(view.seekTimer);
        request();
      } else if (view.seekTimer == null) view.seekTimer = setTimeout(request, 70);
    }
    async function readPage(direction: PreviewDirection, step?: number) {
      const view = lineView;
      var seeking = direction === 'seek';
      var openingTail = direction === 'tail', appending = direction === 'follow';
      if (!view || (!seeking && !openingTail && view.loading) || !isCurrent(view.ctx)) return;
      var last = view.blocks[view.blocks.length - 1];
      var cursor: ArchiveCursor | null | undefined = seeking && step != null ? {seek:Math.round(step / positionSteps * view.size)}
        : openingTail ? {tail:1}
        : appending ? last?.range && {after:last.range.end}
        : direction === 'initial' ? view.anchor
        : direction === 'earlier' ? view.blocks[0]?.previous : direction === 'later' ? last?.next : undefined;
      if (!cursor && direction !== 'initial') return;
      var url = new URL(view.url.href);
      url.searchParams.set('view', 'preview');
      if (direction === 'initial' || openingTail) url.searchParams.set('complete', 'auto');
      if (seeking) {
        if (view.url.pathname !== '/api/log') url.searchParams.delete('file');
        url.searchParams.delete('off');
        url.searchParams.delete('before');
      }
      if (seeking || openingTail) view.controller?.abort();
      Object.entries(cursor || {}).forEach(function ([key, value]) { url.searchParams.set(key, String(value)); });
      var controller = new AbortController();
      view.controller = controller; view.loading = true;
      var succeeded = false;
      if (!appending) showTerminalStatus('正在读取日志…');
      try {
        var response = await fetch(url.pathname + url.search, {cache:'no-store', signal:controller.signal});
        var data: PreviewReply = await response.json();
        if (lineView !== view || view.controller !== controller || !isCurrent(view.ctx)) return;
        if (data.error) throw new Error(data.error);
        if (!Array.isArray(data.lines)) {
          closePreview();
          view.fallback(data);
          return;
        }
        if (data.current === false) {
          view.canFollow = view.following = false;
          paintPreviewTools();
        }
        if (appending && !data.lines.length) {
          if (!view.followError && data.current !== false) return;
          view.followError = false;
          showTerminalStatus(view.following ? '正在跟随最新日志 · 点击日志行可复制定位链接'
            : '只读归档 · 点击日志行可复制定位链接');
          return;
        }
        view.followError = false;
        const firstOff = data.lines[0]?.off || 0;
        const rendered: ArchiveLine[] = data.lines.map(item => {
          const file = item.file || data.file;
          if (!file) throw new Error('日志行缺少源文件');
          return {file, off:item.off, text:item.text || ' ',
            archiveOff:item.archive_off ?? (data.range?.start || 0) + item.off - firstOff};
        });
        const page: ArchiveBlock = {id:++pageId, lines:rendered, previous:data.previous, next:data.next, range:data.range};
        const pages = $('archive-pages'), priorHeight = pages.scrollHeight;
        if (appending && view.complete && last && !data.next && data.range && data.range.size <= 512 * 1024
            && last.lines.length + rendered.length <= 4096) {
          last.lines = [...last.lines, ...rendered];
          last.range = {start:0, end:data.range.end, size:data.range.size};
        } else if (openingTail || seeking) {
          view.complete = data.complete === true;
          view.blocks = [page];
          view.selected = null;
          view.shareUrl = '';
          view.atEnd = openingTail || step === positionSteps;
          paintPreviewTools();
        } else if (direction === 'earlier') {
          view.blocks.unshift(page);
        } else {
          view.complete = data.complete === true;
          view.blocks.push(page);
        }
        const discarded = view.blocks.length > 5
          ? (direction === 'earlier' ? view.blocks.pop() : view.blocks.shift()) : undefined;
        const discardedHeight = discarded?.element?.offsetHeight || 0;
        const anchor = view.anchor;
        const focused = direction === 'initial' && anchor
          ? rendered.find(item => item.off === anchor.off && item.file === anchor.file) : undefined;
        if (focused) chooseLine(view, focused);
        else paintPreviewPages();
        if (openingTail || seeking || appending) {
          if (appending) view.atEnd = true;
          preview.scrollTop = view.atEnd ? preview.scrollHeight : 0;
        } else if (direction === 'earlier') {
          preview.scrollTop += pages.scrollHeight - priorHeight + discardedHeight;
        } else if (discardedHeight) {
          preview.scrollTop -= discardedHeight;
        }
        if (data.range && Number.isSafeInteger(data.range.size) && data.range.size > 0) {
          view.size = data.range.size;
          paintPreviewPosition();
        }
        if (focused?.element) revealRow(focused.element, 'center');
        showTerminalStatus(view.following ? '正在跟随最新日志 · 点击日志行可复制定位链接'
          : data.lines.length ? '只读归档 · 点击日志行可复制定位链接' : '此文件暂无日志行');
        succeeded = true;
      } catch (error) {
        if (lineView === view && view.controller === controller && isCurrent(view.ctx)) {
          view.followError = appending;
          showTerminalStatus('读取日志失败：' + errorMessage(error));
        }
      } finally {
        if (lineView === view && view.controller === controller) {
          view.loading = false;
          if (seeking) {
            view.seekInFlight = null;
            view.renderedSeek = succeeded ? step : null;
            if (!succeeded && view.seekStep === step) view.seekStep = null;
            queueArchiveSeek(view, view.seekFinished);
          } else view.renderedSeek = null;
          updatePosition(view);
          if (view.following) view.timer = setTimeout(function () {
            if (lineView === view && view.following) readPage(view.blocks.length ? 'follow' : 'tail');
          }, 1000);
        }
      }
    }
    async function copyLine() {
      const view = lineView;
      if (!view || !view.selected || !isCurrent(view.ctx)) return;
      const selection = view.selected, selected = selection.line;
      var origin = typeof global.DeckLabPageShareOrigin === 'function' ? global.DeckLabPageShareOrigin() : '';
      if (!origin) { showTerminalStatus('未发现局域网地址，无法生成同事可访问的链接'); return; }
      var url = new URL('/', origin), params = new URLSearchParams({log:selected.file, at:String(selected.off)});
      var connection = view.url.searchParams.get('archive_connection'), boot = view.url.searchParams.get('id');
      if (connection) params.set('connection', connection);
      if (boot) params.set('boot', boot);
      url.hash = 'device=' + encodeURIComponent(view.ctx.serial || view.ctx.key) + '&' + params;
      view.shareUrl = url.href;
      paintPreviewTools();
      const field = $('archive-copy-fallback');
      const showResult = (copied: boolean) => {
        if (lineView === view && view.selected === selection) {
          showTerminalStatus(copied ? '已复制此行链接' : '链接已选中，请按 Ctrl+C 或长按复制。');
        }
      };
      if (global.isSecureContext && global.navigator?.clipboard?.writeText) {
        try { await global.navigator.clipboard.writeText(url.href); showResult(true); return; }
        catch (_) { /* The visible link provides a fallback when clipboard permission is denied. */ }
      }
      if (lineView !== view || view.selected !== selection) return;
      field.focus({preventScroll:true});
      field.select();
      var copied = false;
      try { copied = document.execCommand('copy'); } catch (_) { /* Keep the selected link available. */ }
      showResult(copied);
    }
    function searchPreview(query: string, direction: number) {
      const view = lineView;
      if (!view || !isCurrent(view.ctx)) return null;
      query = query.trim().toLowerCase();
      const queryChanged = query !== view.searchQuery;
      view.searchQuery = query;
      const status = $('terminal-search-status');
      if (!query) {
        if (queryChanged) paintPreviewPages();
        status.textContent = '';
        return true;
      }
      const matches = view.blocks.flatMap(block => block.lines).filter(line => line.text.toLowerCase().includes(query));
      if (matches.length) {
        var current = matches.findIndex(function (item) { return item === view.selected?.line; });
        var index = current < 0 ? (direction < 0 ? matches.length - 1 : 0) : (current + direction + matches.length) % matches.length;
        var match = matches[index];
        chooseLine(view, match);
        match.element?.scrollIntoView({block:'center'});
      } else if (queryChanged) paintPreviewPages();
      status.textContent = '已加载日志 · ' + matches.length + ' 个匹配';
      return matches.length > 0;
    }
    function refreshPreview() {
      var view = lineView;
      if (!view || !isCurrent(view.ctx)) return false;
      if (view.following) {
        clearTimeout(view.timer);
        readPage('tail');
        return true;
      }
      const row = view.selected?.line;
      openPreview(view.ctx, view.url.href, row ? {file:row.file, off:row.off} : view.anchor, view.fallback, view.searchQuery);
      return true;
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
    function clearBootSearch() {
      bootSearch?.controller.abort();
      bootSearch = null;
      Object.assign(bootDraft, {since:'', until:'', page:'1'});
      paintBootSearch();
    }

    function timeInput(date: Date) {
      return new Date(date.getTime() - date.getTimezoneOffset() * 60000).toISOString().slice(0, 19);
    }

    function searchBootLogs() {
      const useDefault = !bootSearch || (bootSearch.recent && bootSearch.since === bootDraft.since
        && bootSearch.until === bootDraft.until);
      submitBootSearch($('terminal-search').value.trim(), useDefault);
    }

    function searchAllBootLogs(query: string) {
      if (bootSearch?.query === query && !bootSearch.since && !bootSearch.until
          && !bootSearch.error && activeBootSearch(bootSearch)) {
        if (!options.logsVisible()) options.openLogs();
        return;
      }
      bootDraft.since = bootDraft.until = '';
      submitBootSearch(query);
    }

    function submitBootSearch(query: string, recent = false) {
      var ctx = options.getView();
      if (!isCurrent(ctx)) return;
      if (recent) {
        const now = new Date();
        bootDraft.since = timeInput(new Date(now.getTime() - 86400000));
        bootDraft.until = timeInput(now);
      }
      bootDraft.page = '1';
      bootSearch?.controller.abort();
      bootSearch = {ctx, query, since:bootDraft.since, until:bootDraft.until, recent,
        pageSeq:0, offset:0, total:null, countState:'', controller:new AbortController()};
      options.openLogs();
      if (query) loadBootSearchPage(0);
      else paintBootSearch();
    }

    function activeBootSearch(search: BootSearchState) {
      var view = options.getView(), ctx = search.ctx;
      return search === bootSearch && view && view.key === ctx.key && (view.serial || '') === (ctx.serial || '')
        && connectionQuery(view) === connectionQuery(ctx);
    }

    async function requestBootSearch(search: BootSearchState, offset: number, limit: number, count = false) {
      var ctx = search.ctx;
      var params = new URLSearchParams({key:ctx.key, serial:ctx.serial || '', q:search.query, offset:String(offset), limit:String(limit)});
      if (search.recent) params.set('recent', '1');
      else {
        if (search.since) params.set('since', search.since);
        if (search.until) params.set('until', search.until);
      }
      if (search.anchor) {
        params.set('anchor_file', search.anchor.file);
        params.set('anchor_off', String(search.anchor.file_off));
      }
      if (count) params.set('count', '1');
      var response = await fetch('/api/boot-search?' + params + connectionQuery(ctx),
        {cache:'no-store', signal:search.controller.signal});
      var data: BootSearchReply = await response.json();
      if (data.error) throw new Error(data.error);
      return data;
    }

    function bootSearchSummary(search: BootSearchState | null) {
      if (!search?.query) return '输入关键词搜索启动日志';
      if (search.error) return '搜索失败：' + search.error;
      if (!search.page) return '正在搜索当前设备的全部启动日志…';
      const {offset, total, countState} = search;
      const count = search.page.results.length, page = offset / bootPageSize + 1;
      const lastPage = total === null ? null : Math.ceil(total / bootPageSize);
      const detail = lastPage !== null ? ' / ' + total
        : countState === 'failed' ? ' · 总页数暂不可用' : ' · 正在统计总页数…';
      if (!count) {
        if (!offset && !total) return '无匹配 · 共 0 页';
        return '本页无匹配' + (lastPage === null ? detail : ' · 共 ' + lastPage + ' 页');
      }
      return '页码 ' + page + (lastPage !== null ? ' / ' + lastPage : '')
        + ' · 结果 ' + (offset + 1) + '–' + (offset + count) + detail;
    }

    function paintBootSearch() {
      const search = bootSearch;
      const offset = search?.offset || 0, page = search?.page;
      const loading = !!search?.query && !page && !search?.error;
      const lastPage = search?.total == null ? undefined : Math.max(1, Math.ceil(search.total / bootPageSize));
      const currentPage = search?.pageSeq;
      const query = () => search?.query || $('terminal-search').value.trim();
      bootPanel.hidden = !search;
      render(h(Fragment, null,
        h('div', {className:'boot-search-heading'},
          h('strong', null, '搜索结果'), h('button', {id:'boot-search-close', type:'button', onClick:clearBootSearch}, '关闭搜索')),
        h('form', {id:'boot-search-filter', className:'boot-search-filter', 'aria-label':'按采集时间筛选',
          onSubmit:(event: SubmitEvent) => {
            event.preventDefault();
            bootDraft.since = $('boot-search-since').value;
            bootDraft.until = $('boot-search-until').value;
            submitBootSearch(query());
          }},
          h('div', {className:'boot-search-times'},
            h('label', null, '开始时间', h('input', {id:'boot-search-since', type:'datetime-local', step:1, value:bootDraft.since,
              onInput:event => { bootDraft.since = event.currentTarget.value; }})),
            h('label', null, '结束时间', h('input', {id:'boot-search-until', type:'datetime-local', step:1, value:bootDraft.until,
              onInput:event => { bootDraft.until = event.currentTarget.value; }}))),
          h('div', {className:'boot-search-actions'},
            h('small', null, '采集器本地时间'), h('button', {type:'submit'}, '应用时间'),
            h('button', {id:'boot-search-reset-time', type:'button', onClick:() => {
              bootDraft.since = bootDraft.until = '';
              submitBootSearch(query());
            }}, '不限时间'))),
        h('div', {id:'boot-search-summary', role:'status'}, bootSearchSummary(search)),
        h('form', {id:'boot-search-pager', className:'boot-search-actions boot-search-pager',
          'aria-label':'启动日志搜索分页', hidden:!offset && !page?.more, onSubmit:(event: SubmitEvent) => {
            event.preventDefault();
            const page = Number($('boot-search-page').value), target = (page - 1) * bootPageSize;
            if (search?.query && Number.isSafeInteger(page) && Number.isSafeInteger(target) && target >= 0) {
              loadBootSearchPage(target);
            }
          }},
          h('button', {id:'boot-search-prev', type:'button', disabled:loading || !offset,
            onClick:() => loadBootSearchPage(Math.max(0, offset - bootPageSize))}, '上一页'),
          h('button', {id:'boot-search-next', type:'button', disabled:loading || !page?.more,
            onClick:() => loadBootSearchPage(offset + bootPageSize)}, '下一页'),
          h('label', null, '页码 ', h('input', {id:'boot-search-page', type:'number', min:1, max:lastPage, step:1,
            required:true, value:bootDraft.page, onInput:event => { bootDraft.page = event.currentTarget.value; }})),
          h('button', {type:'submit'}, '跳转')),
        h('div', {id:'boot-search-matches', 'aria-busy':loading},
          search && page && h(BootMatches, {matches:page.results, query:search.query, open:match => {
            if (!activeBootSearch(search) || search.pageSeq !== currentPage) return;
            openBootLog(options.getView(), match, search.query);
            $('terminal-search').value = search.query;
          }}))), bootPanel);
    }

    function redirectToLastBootPage(search: BootSearchState, matches: BootMatch[]) {
      const {offset,total} = search;
      if (!matches.length && offset && total !== null && offset >= total) {
        void loadBootSearchPage(Math.max(0, Math.ceil(total / bootPageSize) - 1) * bootPageSize);
        return true;
      }
      return false;
    }

    async function countBootSearch(search: BootSearchState) {
      search.countState = 'pending';
      try {
        var data = await requestBootSearch(search, 0, 1, true);
        if (!activeBootSearch(search) || search.total !== null) return;
        if (typeof data.total !== 'number' || !Number.isSafeInteger(data.total)) throw new Error('missing archive match count');
        search.total = data.total;
        search.countState = 'done';
      } catch (_) {
        if (!activeBootSearch(search)) return;
        search.countState = 'failed';
      }
      if (search.page && redirectToLastBootPage(search, search.page.results)) return;
      paintBootSearch();
    }

    async function loadBootSearchPage(offset: number) {
      const search = bootSearch;
      if (!search || !activeBootSearch(search)) return;
      var seq = ++search.pageSeq;
      search.offset = offset;
      search.page = null;
      search.error = '';
      bootDraft.page = String(offset / bootPageSize + 1);
      paintBootSearch();
      var isCurrentPage = () => activeBootSearch(search) && search.pageSeq === seq;
      try {
        var data = await requestBootSearch(search, offset, bootPageSize);
        if (!isCurrentPage()) return;
        if (data.bounds && search.recent) {
          if (bootDraft.since === search.since) bootDraft.since = data.bounds.since;
          if (bootDraft.until === search.until) bootDraft.until = data.bounds.until;
          search.since = data.bounds.since;
          search.until = data.bounds.until;
          search.recent = false;
        }
        var matches = data.results || [];
        var newest = matches[0];
        if (!offset && !search.anchor && newest?.file && typeof newest.file_off === 'number' && Number.isSafeInteger(newest.file_off)) {
          search.anchor = {file: newest.file, file_off: newest.file_off};
        }
        if (typeof data.total === 'number' && Number.isSafeInteger(data.total)) search.total = data.total;
        if (redirectToLastBootPage(search, matches)) return;
        search.page = {results:matches, more:!!data.more};
        paintBootSearch();
        if (data.more && search.total === null && !search.countState) countBootSearch(search);
      } catch (error) {
        if (!isCurrentPage()) return;
        search.error = errorMessage(error);
        paintBootSearch();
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
      clearBootSearch();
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

    paintBootSearch();
    paintCatalogControls(null);
    function previewSeek(step: number, finished: boolean) {
      const view = lineView;
      if (!view?.size) return;
      if (!finished && view.following) followArchive(view, false);
      view.seekStep = step;
      view.seekFinished = finished;
      if (view.complete) {
        seekLoaded(view, step);
        if (finished) {
          view.seekStep = null;
          updatePosition(view);
          return;
        }
      } else queueArchiveSeek(view, finished);
      paintPreviewPosition();
    }
    paintPreviewPages();
    paintPreviewTools();
    paintPreviewPosition();
    preview.addEventListener('scroll', function () {
      if (!lineView) return;
      updatePosition(lineView);
      if (lineView.following) {
        if (preview.scrollHeight - preview.clientHeight - preview.scrollTop <= 48) return;
        followArchive(lineView, false);
      }
      if (lineView.seekStep != null) return;
      if (preview.scrollTop < 140 && lineView?.blocks[0]?.previous) readPage('earlier');
      else if (preview.scrollHeight - preview.scrollTop - preview.clientHeight < 160) readPage('later');
    });
    aliasDialog.addEventListener('close', function () { if (!aliasDialog.open) closeAlias(); });

    return {
      load: loadLogs, clearCatalog: showCatalogMessage, closeAlias: closeAlias,
      search: searchBootLogs, searchAll: searchAllBootLogs, clearSearch: clearBootSearch,
      linkedArchive: linkedArchive, openCommand: openCommand,
      openPreview: openPreview, closePreview: closePreview, searchPreview: searchPreview, refreshPreview: refreshPreview,
      startRefresh: function () {
        return setInterval(function () {
          if (options.getView() && options.logsVisible()
              && document.visibilityState !== 'hidden') loadLogs();
        }, 15000);
      }
    };
  }
  const api = {create};
  Object.assign(global, {DeckLabArchives:api});
  return api;
})(window);
