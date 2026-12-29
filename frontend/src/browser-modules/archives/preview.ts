import {ArchivePageView, type ArchiveBlock, type ArchiveCursor, type ArchiveLine, type ArchiveRange} from './preview-view';
import {grubPreview} from './grub';
import {errorMessage, revealRow, type ArchiveContext, type LogAnchor, type PreviewOptions} from './model';
import {inviteLogReader, type LogRole} from '../sharing/collaboration';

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
  hasGrub?: boolean;
  rawGrub?: boolean;
  shareUrl: string;
  invite?: Promise<string>;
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

export function mountPreview(options: PreviewOptions) {
  const {byId: $, formatBytes: fmt, fetch, isCurrent} = options;
  const {h, render, Fragment} = window.preact;
  const {showTerminalStatus} = window.DeckLabUI;
  const preview = $('d-archive'), previewContent = $('archive-content'), positionHost = $('archive-position');
  // Keep the viewport node used by the terminal font and scroll adapters.
  preview.textContent = positionHost.textContent = '';
  const previewToolbar = $('archive-preview-tools'), previewLink = $('archive-preview-link');
  const positionSteps = 10000;
  let lineView: PreviewState | null = null, pageId = 0;
  let defaultRole: LogRole | undefined, shareRole: LogRole | undefined;
  let firewallPort: number | undefined;

  function selectRole(role?: LogRole) {
    shareRole = role;
    if (!lineView) return;
    lineView.invite = undefined;
    lineView.shareUrl = '';
    if (lineView.selected) lineView.selected = {line:lineView.selected.line};
    paintPreviewTools();
    showTerminalStatus(copyHint(lineView));
  }

  function copyHint(view: PreviewState) {
    if (shareRole === 'operator') return '点击日志行复制链接，持链接者可操作整个工位 7 天。';
    if (shareRole === 'observer') return '点击日志行复制链接，持链接者可旁观整个工位 7 天。';
    return view.following ? '正在跟随最新日志 · 点击日志行可复制定位链接' : '只读归档 · 点击日志行可复制定位链接';
  }

  function setLogShareRole(value?: LogRole, port?: number) {
    firewallPort = port;
    const role = value === 'operator' || value === 'observer' ? value : undefined;
    if (role === defaultRole) return;
    defaultRole = role;
    selectRole(role);
  }

  function paintPreviewTools() {
    const view = lineView;
    render(h(Fragment, null,
      h('button', {id:'archive-live-follow', type:'button', hidden:!view?.canFollow,
        onClick:() => { if (view?.canFollow) followArchive(view, !view.following); }},
      view?.canFollow && !view.following ? '继续跟随' : '暂停跟随'),
      view?.hasGrub && h('button', {id:'archive-grub-source', type:'button', onClick:() => {
        if (view !== lineView) return;
        const anchor = view.following ? null : firstVisibleLine(view)?.element;
        const top = anchor?.getBoundingClientRect().top;
        view.rawGrub = !view.rawGrub;
        paintPreviewPages();
        paintPreviewTools();
        if (view.following) preview.scrollTop = preview.scrollHeight;
        else if (anchor && top !== undefined) preview.scrollTop += anchor.getBoundingClientRect().top - top;
      }}, view.rawGrub ? '整理 GRUB' : 'GRUB 原文'),
      view && defaultRole && h('select', {id:'archive-share-role', 'aria-label':'日志链接的工位权限',
        value:shareRole || '', title:'持链接者获得所选工位权限，可在「协作与授权」中撤销。',
        onChange:(event: import('preact').TargetedEvent<HTMLSelectElement>) => {
          const value = event.currentTarget.value;
          selectRole(value === 'observer' || value === 'operator' ? value : undefined);
        }},
        h('option', {value:'observer'}, '工位旁观者 · 7 天'),
        h('option', {value:'operator'}, '工位操作者 · 7 天'),
        h('option', {value:''}, '仅复制位置')),
      h('button', {id:'archive-copy-line', type:'button', hidden:!view, disabled:!view?.selected || !!view.invite,
        title:shareRole ? '持链接者获得所选工位权限，可在「协作与授权」中撤销。'
          : '收件人通过已有的 DeckLab 网页权限访问', onClick:copyLine}, '复制此行链接')),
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
      const selection = window.getSelection?.();
      if (!view || view !== lineView || (selection && !selection.isCollapsed && preview.contains(selection.anchorNode))) return;
      chooseLine(view, line);
      void copyLine();
    };
    previewContent.hidden = preview.hidden = !view;
    render(h(Fragment, null,
      h('button', {id:'archive-earlier', type:'button', hidden:!blocks[0]?.previous,
        onClick:() => readPage('earlier')}, '更早日志'),
      h('div', {id:'archive-pages'}, blocks.map(block =>
        h(ArchivePageView, {key:block.id, block, lines:block.lines, query:view?.searchQuery || '', rawGrub:view?.rawGrub, choose,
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
    var target = new URL(url, window.location?.origin || 'http://localhost');
    // Pin the preview before the sidebar can switch captures. Connection-scoped
    // readers may guard the live attachment, but cannot request archive_connection.
    const capture = target.searchParams.get('archive_connection');
    if (!ctx.serial && ctx.connectionId && !target.searchParams.has('archive_key') && (!capture || capture === ctx.connectionId)) {
      target.searchParams.delete('archive_connection');
      target.searchParams.set('connection_id', ctx.connectionId);
    }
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
  function firstVisibleLine(view: PreviewState) {
    if (!preview.getBoundingClientRect) return;
    const top = preview.getBoundingClientRect().top;
    const page = view.blocks.find(block => (block.element?.getBoundingClientRect().bottom ?? -Infinity) > top);
    if (!page?.range || !page.lines.length) return;
    let low = 0, high = page.lines.length - 1;
    while (low < high) {
      const mid = Math.floor((low + high) / 2);
      if ((page.lines[mid].element?.getBoundingClientRect().bottom ?? -Infinity) <= top) low = mid + 1;
      else high = mid;
    }
    return page.lines[low];
  }
  function updatePosition(view: PreviewState) {
    if (!view.size || view.seekStep != null || !view.blocks.length) return;
    var first = view.blocks[0], last = view.blocks[view.blocks.length - 1];
    var offset = first.range?.start || 0;
    if (!last.next && (view.atEnd || preview.scrollTop > 0)
        && preview.scrollHeight - preview.clientHeight - preview.scrollTop <= 2) {
      offset = view.size;
    } else {
      offset = firstVisibleLine(view)?.archiveOff ?? offset;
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
        showTerminalStatus(copyHint(view));
        return;
      }
      view.followError = false;
      const firstOff = data.lines[0]?.off || 0;
      const rendered: ArchiveLine[] = data.lines.map(item => {
        const file = item.file || data.file;
        if (!file) throw new Error('日志行缺少源文件');
        const text = item.text || ' ';
        return {file, off:item.off, text, grub:grubPreview(file, text),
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
      const hasGrub = view.blocks.some(block => block.lines.some(line => !!line.grub));
      if (hasGrub !== !!view.hasGrub) {
        view.hasGrub = hasGrub;
        paintPreviewTools();
      }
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
      showTerminalStatus(view.following || data.lines.length ? copyHint(view) : '此文件暂无日志行');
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
    const origin = options.shareOrigin();
    if (!origin) { showTerminalStatus('未发现局域网地址，无法生成同事可访问的链接'); return; }
    const device = view.url.searchParams.get('archive_key') || view.ctx.serial || view.ctx.key;
    const role = shareRole;
    const current = () => lineView === view && isCurrent(view.ctx) && view.selected === selection
      && shareRole === role && options.shareOrigin() === origin;
    let path = '/';
    if (role) {
      const invite = view.invite ??= inviteLogReader(role, device, selected.off);
      view.shareUrl = '';
      paintPreviewTools();
      showTerminalStatus('正在创建分享链接…');
      try {
        path = await invite;
      } catch (_) {
        if (current()) showTerminalStatus('未能创建日志邀请，请检查协作权限或选择「仅复制位置」。');
        return;
      } finally {
        if (view.invite === invite) {
          view.invite = undefined;
          if (lineView === view) paintPreviewTools();
        }
      }
      if (!current()) return;
    }
    const url = new URL(path, origin), params = new URLSearchParams({log:selected.file, at:String(selected.off)});
    const source = view.url.searchParams;
    const connection = source.get('archive_connection') || source.get('connection_id');
    const boot = source.get('id');
    if (connection) params.set('connection', connection);
    if (boot) params.set('boot', boot);
    url.hash = 'device=' + encodeURIComponent(device) + '&' + params;
    const showResult = (copied: boolean) => {
      if (!current()) return;
      if (copied && role) {
        view.shareUrl = '';
        paintPreviewTools();
      }
      const message = role === 'operator' ? '已复制此行链接，持链接者可操作整个工位 7 天。'
        : role === 'observer' ? '已复制此行链接，持链接者可旁观整个工位 7 天。' : '已复制此行链接';
      const feedback = copied ? message : '链接已选中，请按 Ctrl+C 或长按复制。';
      showTerminalStatus(role && firewallPort ? h(Fragment, null, h('span', null, feedback),
        h('div', null, '分享前请在「协作与授权」检查 Windows 防火墙。')) : feedback);
    };
    if (window.isSecureContext && window.navigator?.clipboard?.writeText) {
      try { await window.navigator.clipboard.writeText(url.href); showResult(true); return; }
      catch (_) { /* The visible link provides a fallback when clipboard permission is denied. */ }
    }
    if (!current()) return;
    view.shareUrl = url.href;
    paintPreviewTools();
    const field = $('archive-copy-fallback');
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
    if (!query) {
      if (queryChanged) paintPreviewPages();
      return {found:false, status:''};
    }
    const matches = view.blocks.flatMap(block => block.lines).filter(line => line.text.toLowerCase().includes(query));
    if (matches.length) {
      var current = matches.findIndex(function (item) { return item === view.selected?.line; });
      var index = current < 0 ? (direction < 0 ? matches.length - 1 : 0) : (current + direction + matches.length) % matches.length;
      var match = matches[index];
      chooseLine(view, match);
      match.element?.scrollIntoView({block:'center'});
    } else if (queryChanged) paintPreviewPages();
    return {found:matches.length > 0, status:'已加载日志 · ' + matches.length + ' 个匹配'};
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
  return {openPreview, closePreview, searchPreview, refreshPreview, setLogShareRole};
}
