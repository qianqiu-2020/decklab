/* Workspace controls keep the live xterm, history sidebar and archive preview mounted. */
(function (browser: Window) {
  'use strict';

  const {h, Fragment, render} = browser.preact;
  const $ = browser.DeckLabUI.byId;
  type Direction = 1 | -1;
  interface Options {
    selected(): boolean;
    searchPreview(query: string, direction: Direction): boolean | null;
    searchTerminal(direction: Direction): boolean;
    searchAll(query: string): void;
    searchBoots(): void;
    resetMatch(): void;
    clearSearch(focus: boolean): void;
    resize(): void;
    syncSerialSize(): void;
    refreshPreview(): boolean;
    redraw(): void;
  }

  interface SearchActions {
    search(direction: Direction, includeArchiveOnMiss?: boolean): void;
    searchBoots(): void;
    resetMatch(): void;
    clearSearch(focus: boolean): void;
  }
  function icon(name: string) {
    return h('svg', {class:'icon', 'aria-hidden':'true'}, h('use', {href:'/static/icons.svg#i-' + name}));
  }
  function SearchControls({search, searchBoots, resetMatch, clearSearch}: SearchActions) {
    function handleKey(event: KeyboardEvent) {
      if (event.key === 'Enter') {
        event.preventDefault();
        if (event.ctrlKey || event.metaKey) searchBoots();
        else search(event.shiftKey ? -1 : 1, true);
      } else if (event.key === 'Escape') {
        event.preventDefault();
        clearSearch(true);
      }
    }
    return h(Fragment, null,
      h('input', {id:'terminal-search', type:'text', placeholder:'搜索关键词 · Ctrl+F', 'aria-label':'搜索关键词',
        autoComplete:'off', spellcheck:false, onInput:resetMatch, onKeyDown:handleKey}),
      h('div', {class:'terminal-search-actions'},
        h('button', {id:'terminal-search-current', class:'terminal-search-scope-button', type:'button',
          title:'搜索当前终端（Enter）', 'aria-label':'搜索当前终端', onClick:() => search(1, true)}, icon('search-terminal')),
        h('button', {id:'terminal-search-boots', class:'terminal-search-scope-button', type:'button',
          title:'搜索全部启动日志（Ctrl+Enter）', 'aria-label':'搜索全部启动日志', onClick:searchBoots}, icon('search-archive')),
        h('button', {id:'terminal-search-prev', type:'button', title:'上一个匹配（Shift+Enter）',
          'aria-label':'上一个匹配', onClick:() => search(-1)}, '↑'),
        h('button', {id:'terminal-search-next', type:'button', title:'下一个匹配（Enter）',
          'aria-label':'下一个匹配', onClick:() => search(1)}, '↓')));
  }

  function create(options: Options) {
    const workspace = $('workspace'), detail = $('detail'), paneToggle = $('b-device-pane');
    const expand = $('b-expand'), info = $('b-info');
    const field = () => $('terminal-search') as HTMLInputElement;
    const storageKey = 'decklab-pane-collapsed';

    function search(direction: Direction, includeArchiveOnMiss = false) {
      const query = field().value.trim();
      const found = options.searchPreview(query, direction) ?? options.searchTerminal(direction);
      if (includeArchiveOnMiss && query && !found) {
        $('terminal-search-status').textContent = '当前未匹配，正在搜索全部启动日志…';
        options.searchAll(query);
      }
    }
    // The old station HTML provides this search landmark and its native input.
    render(h(SearchControls, {search, searchBoots:options.searchBoots, resetMatch:options.resetMatch,
      clearSearch:options.clearSearch}), field().parentElement!);
    document.addEventListener('keydown', event => {
      if (!options.selected() || !(event.ctrlKey || event.metaKey) || event.key?.toLowerCase() !== 'f') return;
      event.preventDefault();
      field().focus();
      field().select();
    });

    function collapsePane(collapsed: boolean) {
      workspace.classList.toggle('pane-collapsed', collapsed);
      paneToggle.setAttribute('aria-expanded', String(!collapsed));
      paneToggle.title = collapsed ? '展开设备列表' : '收起设备列表';
      paneToggle.setAttribute('aria-label', paneToggle.title);
      $('device-pane-icon').setAttribute('href', '/static/icons.svg#i-layout-sidebar-left-' + (collapsed ? 'expand' : 'collapse'));
    }
    try { collapsePane(localStorage.getItem(storageKey) === '1'); } catch (_) { /* Page controls still work. */ }
    paneToggle.addEventListener('click', () => {
      const collapsed = !workspace.classList.contains('pane-collapsed');
      collapsePane(collapsed);
      try { localStorage.setItem(storageKey, collapsed ? '1' : '0'); } catch (_) { /* Keep this page's setting. */ }
      options.resize();
    });

    function showInfo(open: boolean) {
      detail.classList.toggle('info-open', open);
      info.setAttribute('aria-expanded', String(open));
    }
    info.addEventListener('click', () => {
      showInfo(!detail.classList.contains('info-open'));
      setTimeout(options.resize, 0);
    });
    function setExpanded(expanded: boolean) {
      document.body.classList.toggle('terminal-max', expanded);
      $('b-expand-label').textContent = expanded ? '还原' : '放大';
      expand.title = expanded ? '还原工作台' : '放大终端';
      expand.setAttribute('aria-pressed', String(expanded));
      $('terminal-expand-icon').setAttribute('href', '/static/icons.svg#i-' + (expanded ? 'arrows-minimize' : 'expand'));
    }
    expand.addEventListener('click', () => {
      setExpanded(!document.body.classList.contains('terminal-max'));
      setTimeout(options.resize, 0);
    });
    $('b-serial-size').addEventListener('click', options.syncSerialSize);
    $('b-redraw').addEventListener('click', () => { if (!options.refreshPreview()) options.redraw(); });

    function showDetail(open: boolean) {
      detail.hidden = !open;
      workspace.classList.toggle('selected', open);
      document.body.classList.toggle('detail-open', open);
      if (open) showInfo(false);
      else setExpanded(false);
    }
    return {search, showDetail};
  }

  Object.assign(browser, {DeckLabTerminalWorkspace:{create}});
})(window);
