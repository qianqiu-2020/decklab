// Board archive selection and boot search. Terminal tabs remain owned by app.
(function (global: Window) {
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
    connectionId: string;
    logsSeq: number;
    archiveConnection?: string;
    archiveConnections?: ArchiveConnection[];
    archiveFiles?: ArchiveFile[];
    archiveBoots?: BootLog[];
    currentBoot?: string;
    currentSerialLog?: string;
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
  interface ArchiveRow extends LogAnchor {row: HTMLElement}
  interface ArchiveLine extends ArchiveRow {archiveOff: number}
  interface ArchiveBlock {
    element: HTMLElement;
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
    selected: ArchiveRow | null;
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
    selectedBoot?: {id: string; date: string; reveal: boolean};
  }
  interface ArchiveDay {files: ArchiveFile[]; boots: BootLog[]}
  interface CatalogDay extends ArchiveDay {date: string; open: boolean; populated: boolean}
  interface CatalogView {
    ctx: ArchiveContext;
    connection?: string;
    days: CatalogDay[];
    selected?: ArchiveState['selectedBoot'];
    filtering: boolean;
    allowAliases: boolean;
  }
  type AliasKind = 'boot' | 'file';
  interface AliasTarget {ctx: ArchiveContext; kind: AliasKind; name: string}
  type InputId = 'archive-position-seek' | 'archive-copy-fallback' | 'archive-alias-name' | 'archive-filter'
    | 'terminal-search' | 'boot-search-since' | 'boot-search-until' | 'boot-search-page';
  type ButtonId = 'archive-copy-line' | 'archive-alias-save';
  interface Options {
    byId(id: InputId): HTMLInputElement;
    byId(id: ButtonId): HTMLButtonElement;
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

  const {h, render, Fragment} = global.preact;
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

  function create(options: Options) {
    var $ = options.byId, fmt = options.formatBytes;
    var fetch = options.fetch, isCurrent = options.isCurrent;
    var bootPageSize = 20;
    var bootSearch: BootSearchState | null = null;
    var archiveState: ArchiveState = {key: '', serial: '', connection: ''};
    var preview = $('d-archive'), pages = $('archive-pages'), lineView: PreviewState | null = null;
    var position = $('archive-position-seek'), positionValue = $('archive-position-value');
    var followButton = $('archive-live-follow');
    var positionSteps = Number(position.max) || 10000;
    var aliasDialog = $('archive-alias-dialog'), aliasTarget: AliasTarget | null = null;
    const bootPanel = $('boot-search-results');
    // Installed pages may still contain the old inline form and pager.
    bootPanel.textContent = '';
    const bootDraft = {since:'', until:'', page:'1'};
    const catalogBox = $('d-logs'), captureBox = $('archive-connections');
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
    function chooseLine(view: PreviewState, file: string, off: number, row: HTMLElement) {
      if (view.following) followArchive(view, false);
      view.selected?.row.removeAttribute('aria-current');
      view.selected = {file:file, off:off, row:row};
      row.setAttribute('aria-current', 'true');
      $('archive-copy-line').disabled = false;
      $('archive-copy-fallback').hidden = true;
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
      pages.textContent = '';
      preview.hidden = $('archive-copy-line').hidden = $('archive-copy-fallback').hidden = true;
      $('archive-content').hidden = $('archive-position').hidden = true;
      followButton.hidden = true;
      $('d-term').hidden = false;
    }
    function openPreview(ctx: ArchiveContext, url: string, anchor: LogAnchor | null | undefined,
        fallback: PreviewState['fallback'], searchQuery = '') {
      closePreview();
      var target = new URL(url, global.location?.origin || 'http://localhost');
      target.searchParams.delete('full');
      var follow = target.searchParams.get('tail') === '1' && !anchor;
      target.searchParams.delete('tail');
      lineView = {ctx:ctx, url:target, anchor:anchor, searchQuery:searchQuery, blocks:[], selected:null, loading:false, size:0, fallback:fallback,
                  canFollow:follow, following:false};
      $('d-term').hidden = true;
      preview.hidden = $('archive-copy-line').hidden = false;
      $('archive-content').hidden = false;
      $('archive-copy-line').disabled = true;
      $('archive-earlier').hidden = $('archive-later').hidden = true;
      preview.scrollTop = 0;
      followButton.hidden = !follow;
      if (follow) followArchive(lineView, true);
      else readPage('initial');
    }
    function followArchive(view: PreviewState, follow: boolean) {
      if (follow === view.following) return;
      view.following = follow;
      followButton.textContent = follow ? '暂停跟随' : '继续跟随';
      clearTimeout(view.timer);
      if (follow) readPage('tail');
      else if (view.loading) {
        view.controller?.abort();
        view.controller = null;
        view.loading = false;
      }
    }
    function describePosition(view: PreviewState, step: number) {
      var percent = (step / positionSteps * 100).toLocaleString(undefined, {maximumFractionDigits: 1}) + '%';
      positionValue.textContent = percent;
      position.setAttribute('aria-valuetext', percent + ' · ' + fmt(Math.round(step / positionSteps * view.size))
        + ' / ' + fmt(view.size));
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
        var page = view.blocks.find(function (block) { return block.element.getBoundingClientRect().bottom > top; });
        if (page?.range && page.lines.length) {
          var low = 0, high = page.lines.length - 1;
          while (low < high) {
            var mid = Math.floor((low + high) / 2);
            if (page.lines[mid].row.getBoundingClientRect().bottom <= top) low = mid + 1;
            else high = mid;
          }
          offset = page.lines[low].archiveOff;
        }
      }
      var step = Math.round(positionSteps * Math.min(offset, view.size) / view.size);
      position.value = String(step);
      describePosition(view, step);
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
      else if (lines[low]) revealRow(lines[low].row, 'start');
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
      if (!appending) $('d-status').textContent = '正在读取日志…';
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
          followButton.hidden = true;
        }
        if (appending && !data.lines.length) {
          if (!view.followError && data.current !== false) return;
          view.followError = false;
          $('d-status').textContent = view.following ? '正在跟随最新日志 · 点击日志行可复制定位链接'
            : '只读归档 · 点击日志行可复制定位链接';
          return;
        }
        view.followError = false;
        var block = document.createElement('div');
        var firstOff = data.lines[0]?.off || 0;
        var rendered = data.lines.map(function (item) {
          var row = document.createElement('div');
          const file = item.file || data.file;
          if (!file) throw new Error('日志行缺少源文件');
          row.className = 'archive-line';
          global.DeckLabShellHighlight.render(row, item.text || ' ', view.searchQuery);
          row.dataset.i18nIgnore = '';
          row.addEventListener('click', function () {
            var selection = global.getSelection?.();
            if (lineView !== view || (selection && !selection.isCollapsed && preview.contains(selection.anchorNode))) return;
            chooseLine(view, file, item.off, row);
            copyLine();
          });
          block.appendChild(row);
          return {row:row, file:file, off:item.off,
                  archiveOff:item.archive_off ?? (data.range?.start || 0) + item.off - firstOff};
        });
        var page: ArchiveBlock = {element:block, lines:rendered,
                    previous:data.previous, next:data.next, range:data.range};
        if (appending && view.complete && last && !data.next && data.range && data.range.size <= 512 * 1024
            && last.lines.length + rendered.length <= 4096) {
          rendered.forEach(function (line) { last.element.appendChild(line.row); });
          last.lines.push.apply(last.lines, rendered);
          last.range = {start:0, end:data.range.end, size:data.range.size};
        } else if (openingTail || seeking) {
          view.complete = data.complete === true;
          pages.textContent = '';
          pages.appendChild(block);
          view.blocks = [page];
          view.selected = null;
          $('archive-copy-line').disabled = true;
          $('archive-copy-fallback').hidden = true;
          view.atEnd = openingTail || step === positionSteps;
          preview.scrollTop = view.atEnd ? preview.scrollHeight : 0;
        } else if (direction === 'earlier') {
          var addedBefore = pages.scrollHeight;
          pages.prepend(block); view.blocks.unshift(page);
          preview.scrollTop += pages.scrollHeight - addedBefore;
        } else {
          view.complete = data.complete === true;
          pages.appendChild(block); view.blocks.push(page);
        }
        if (appending) {
          view.atEnd = true;
          preview.scrollTop = preview.scrollHeight;
        }
        if (view.blocks.length > 5) {
          var discarded = direction === 'earlier' ? view.blocks.pop() : view.blocks.shift();
          if (discarded) {
            var height = discarded.element.offsetHeight;
            discarded.element.remove();
            if (direction !== 'earlier') preview.scrollTop -= height;
          }
        }
        $('archive-earlier').hidden = !view.blocks[0].previous;
        $('archive-later').hidden = !view.blocks[view.blocks.length - 1].next;
        if (data.range && Number.isSafeInteger(data.range.size) && data.range.size > 0) {
          view.size = data.range.size;
          $('archive-position').hidden = false;
        }
        const anchor = view.anchor;
        var focused = direction === 'initial' && anchor && rendered.find(function (item) {
          return item.off === anchor.off && item.file === anchor.file;
        });
        if (focused) {
          chooseLine(view, focused.file, focused.off, focused.row);
          revealRow(focused.row, 'center');
        }
        $('d-status').textContent = view.following ? '正在跟随最新日志 · 点击日志行可复制定位链接'
          : data.lines.length ? '只读归档 · 点击日志行可复制定位链接' : '此文件暂无日志行';
        succeeded = true;
      } catch (error) {
        if (lineView === view && view.controller === controller && isCurrent(view.ctx)) {
          view.followError = appending;
          $('d-status').textContent = '读取日志失败：' + errorMessage(error);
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
      var selected = view.selected;
      var origin = typeof global.DeckLabPageShareOrigin === 'function' ? global.DeckLabPageShareOrigin() : '';
      if (!origin) { $('d-status').textContent = '未发现局域网地址，无法生成同事可访问的链接'; return; }
      var url = new URL('/', origin), params = new URLSearchParams({log:selected.file, at:String(selected.off)});
      var connection = view.url.searchParams.get('archive_connection'), boot = view.url.searchParams.get('id');
      if (connection) params.set('connection', connection);
      if (boot) params.set('boot', boot);
      url.hash = 'device=' + encodeURIComponent(view.ctx.serial || view.ctx.key) + '&' + params;
      var field = $('archive-copy-fallback');
      field.value = url.href; field.hidden = false;
      const showResult = (copied: boolean) => {
        if (lineView === view && view.selected === selected) {
          $('d-status').textContent = copied ? '已复制此行链接' : '链接已选中，请按 Ctrl+C 或长按复制。';
        }
      };
      if (global.isSecureContext && global.navigator?.clipboard?.writeText) {
        try { await global.navigator.clipboard.writeText(url.href); showResult(true); return; }
        catch (_) { /* The visible link provides a fallback when clipboard permission is denied. */ }
      }
      if (lineView !== view || view.selected !== selected) return;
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
      if (!query) return true;
      var matches = view.blocks.flatMap(function (block) { return block.lines; }).filter(function (line) {
        return (line.row.textContent || '').toLowerCase().includes(query);
      });
      if (matches.length) {
        var current = matches.findIndex(function (item) { return item.row === view.selected?.row; });
        var index = current < 0 ? (direction < 0 ? matches.length - 1 : 0) : (current + direction + matches.length) % matches.length;
        var match = matches[index];
        chooseLine(view, match.file, match.off, match.row);
        match.row.scrollIntoView({block:'center'});
      }
      $('terminal-search-status').textContent = '已加载日志 · ' + matches.length + ' 个匹配';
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
      var row = view.selected;
      openPreview(view.ctx, view.url.href, row ? {file:row.file, off:row.off} : view.anchor, view.fallback, view.searchQuery);
      return true;
    }
    function editAlias(ctx: ArchiveContext, kind: AliasKind, name: string, alias?: string) {
      if (!isCurrent(ctx)) return;
      aliasTarget = {ctx:ctx, kind:kind, name:name};
      $('archive-alias-name').value = alias || '';
      $('archive-alias-status').textContent = '';
      $('archive-alias-save').disabled = false;
      aliasDialog.showModal();
    }
    async function saveAlias(event: Event) {
      event.preventDefault();
      var target = aliasTarget;
      if (!target || !isCurrent(target.ctx)) return;
      $('archive-alias-save').disabled = true;
      try {
        var response = await fetch('/api/log-alias', {method:'POST', headers:{'Content-Type':'application/json'},
          body:JSON.stringify({key:target.ctx.key, serial:target.ctx.serial, kind:target.kind,
            name:target.name, alias:$('archive-alias-name').value})});
        var data = await response.json();
        if (data.error) throw new Error(data.error);
        if (aliasTarget === target && aliasDialog.open) aliasDialog.close();
        if (isCurrent(target.ctx)) loadLogs();
      } catch (error) {
        if (aliasTarget === target && aliasDialog.open) {
          $('archive-alias-status').textContent = errorMessage(error);
          $('archive-alias-save').disabled = false;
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
      if (boot.id === ctx.currentBoot) url += '&tail=1';
      options.openArchive(ctx, archiveName(ctx, boot.id), boot.alias || '启动 #' + boot.number + ' · ' + (boot.started || ''), url,
        boot.file && typeof boot.file_off === 'number' && Number.isSafeInteger(boot.file_off)
          ? {file:boot.file, off:boot.file_off} : null, query);
      var current = options.getView();
      if (current?.archiveBoots) renderArchive(current);
    }

    function canUseCatalog(view: CatalogView) {
      return catalogView === view && isCurrent(view.ctx) && archiveState.connection === view.connection;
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
              file.name === ctx.currentSerialLog ? url + '&tail=1' : url);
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

    function CapturePicker({ctx}: {ctx: ArchiveContext}) {
      return h('select', {'aria-label':'选择串口连接', value:ctx.archiveConnection || '',
        onChange:(event: Event) => {
          if (!isCurrent(ctx)) return;
          archiveState.connection = (event.currentTarget as HTMLSelectElement).value;
          clearBootSearch();
          showCatalogMessage('正在读取日志…');
          loadLogs();
        }}, ctx.archiveConnections?.map(capture => h('option', {key:capture.id, value:capture.id},
        (capture.current ? '当前连接' : '历史连接') + ' · '
          + (capture.started || new Date(capture.last_seen * 1000).toLocaleString()) + ' · ' + fmt(capture.size))));
    }

    function renderArchive(ctx: ArchiveContext) {
      if (!isCurrent(ctx)) return;
      let selected = archiveState.selectedBoot;
      if (selected && ctx.sid !== 'log:' + archiveName(ctx, selected.id)) selected = undefined;
      const filter = $('archive-filter').value.trim().toLowerCase();
      function matches(fields: (string | undefined)[]) { return !filter || fields.join(' ').toLowerCase().includes(filter); }
      const focused = document.activeElement as HTMLElement | null;
      const focusedDate = focused?.closest?.<HTMLDetailsElement>('#d-logs .archive-day')?.dataset.date;
      const expandedDates = new Map(Array.from(catalogBox.children as HTMLCollectionOf<HTMLDetailsElement>,
        day => [day.dataset?.date, day.open]));
      captureBox.hidden = !ctx.archiveConnections?.length;
      render(captureBox.hidden ? null : h(CapturePicker, {ctx}), captureBox);

      const entries = new Map<string, ArchiveDay>();
      function archiveDay(date: string) {
        let day = entries.get(date);
        if (!day) {
          day = {files: [], boots: []};
          entries.set(date, day);
        }
        return day;
      }
      ctx.archiveFiles?.forEach(file => {
        const date = archiveDate(file);
        if (matches([file.alias, file.name, date])) archiveDay(date).files.push(file);
      });
      ctx.archiveBoots?.forEach(boot => {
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
      const view: CatalogView = {ctx, connection:ctx.archiveConnection, days, selected,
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
      var ctx = options.getView();
      if (!isCurrent(ctx)) return;
      // Older asset shells clear the catalog themselves when selecting a board.
      if (!catalogBox.firstChild) showCatalogMessage();
      if (archiveState.key !== ctx.key || archiveState.serial !== (ctx.serial || '')
          || archiveState.liveConnection !== ctx.connectionId) {
        archiveState = { key: ctx.key, serial: ctx.serial || '', connection: '',
          liveConnection: ctx.connectionId };
        captureBox.hidden = true;
        render(null, captureBox);
        $('archive-filter').value = '';
        showCatalogMessage();
        $('log-location').textContent = '';
      }
      var seq = ++ctx.logsSeq;
      var requestedConnection = archiveState.connection;
      // Command history and log links share the selection even while the
      // catalog for this capture is being fetched, including after tab changes.
      ctx.archiveConnection = requestedConnection;
      fetch('/api/logs?key=' + encodeURIComponent(ctx.key) + '&serial=' + encodeURIComponent(ctx.serial || '')
        + connectionQuery(ctx), { cache: 'no-store' })
        .then(function (r) { return r.json(); })
        .then(function (d: ArchiveCatalog) {
          if (!isCurrent(ctx) || seq !== ctx.logsSeq || (d.key && d.key !== ctx.key)
              || archiveState.connection !== requestedConnection) return;
          if (d.error) throw new Error(d.error);
          ctx.archiveConnection = d.archive_connection || '';
          ctx.archiveConnections = d.connections || [];
          archiveState.connection = ctx.archiveConnection;
          ctx.archiveFiles = (d.files || []).filter(function (file) {
            return file.kind ? file.kind === 'serial' : !/^(ssh|adb)-/.test(file.name);
          });
          ctx.archiveBoots = d.boots || [];
          ctx.currentSerialLog = d.current_serial_log || '';
          ctx.currentBoot = d.current_boot || '';
          $('log-location').textContent = d.archive
            ? 'logs/' + d.archive + '/' : '待识别连接的临时日志';
          renderArchive(ctx);
        }).catch(function (e) {
          if (isCurrent(ctx) && seq === ctx.logsSeq) showCatalogMessage('读取日志列表失败：' + errorMessage(e));
        });
    }

    paintBootSearch();
    $('archive-filter').addEventListener('input', function () {
      var ctx = options.getView();
      if (isCurrent(ctx) && ctx.archiveFiles) renderArchive(ctx);
    });
    $('archive-earlier').addEventListener('click', function () { readPage('earlier'); });
    $('archive-later').addEventListener('click', function () { readPage('later'); });
    $('archive-copy-line').addEventListener('click', copyLine);
    followButton.addEventListener('click', function () {
      if (lineView?.canFollow) followArchive(lineView, !lineView.following);
    });
    position.addEventListener('input', function () {
      if (!lineView?.size) return;
      if (lineView.following) followArchive(lineView, false);
      lineView.seekStep = Number(position.value);
      lineView.seekFinished = false;
      describePosition(lineView, lineView.seekStep);
      if (lineView.complete) seekLoaded(lineView, lineView.seekStep);
      else queueArchiveSeek(lineView);
    });
    position.addEventListener('change', function () {
      if (!lineView?.size) return;
      var step = Number(position.value);
      if (lineView.complete) {
        seekLoaded(lineView, step);
        lineView.seekStep = null;
        updatePosition(lineView);
      } else {
        lineView.seekStep = step;
        lineView.seekFinished = true;
        queueArchiveSeek(lineView, true);
      }
    });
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
    $('archive-alias-form').addEventListener('submit', saveAlias);
    aliasDialog.addEventListener('close', function () { if (!aliasDialog.open) aliasTarget = null; });

    return {
      load: loadLogs, clearCatalog: showCatalogMessage,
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
  Object.assign(global, {DeckLabArchives: {create}});
})(window);
