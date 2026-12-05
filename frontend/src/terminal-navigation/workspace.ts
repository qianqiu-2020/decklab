/* Workspace controls keep the live xterm, history sidebar and archive preview mounted. */
const deckLabTerminalWorkspace = (function (browser: Window) {
  'use strict';

  const {h, Fragment, render} = browser.preact;
  const $ = browser.DeckLabUI.byId;
  type Direction = 1 | -1;
  type ToolRecord = 'inputs' | 'usage' | 'commands';
  type FlashFlow = 'normal' | 'fast' | 'ram';
  interface DisplayState {serial: boolean; readonly: boolean}
  interface LayoutState {
    detailOpen: boolean;
    paneCollapsed: boolean;
    infoOpen: boolean;
    expanded: boolean;
  }
  const recordTools = [
    {panel:'inputs', id:'b-command-nav', label:'输入导航', icon:'command',
      title:'跳转到当前终端或归档中的 shell 命令'},
    {panel:'usage', id:'b-usage', label:'性能历史', icon:'cpu-2'},
    {panel:'commands', id:'b-commands', label:'常用命令', icon:'bookmark'},
  ] as const;
  const flashTools = [
    {flow:'normal', home:'b-flash-discover', board:'b-flash', label:'普通刷机', homeLabel:'刷机工作区', icon:'database-import'},
    {flow:'fast', home:'b-fast-flash', board:'b-device-fast-flash', label:'URL 极速刷机', icon:'bolt'},
    {flow:'ram', home:'b-ram-boot', board:'b-device-ram-boot', label:'内存启动', icon:'cpu-2'},
  ] as const;
  interface TerminalSearchMatch {found: boolean; status: string}
  interface SearchOptions {
    selected(): boolean;
    searchPreview(query: string, direction: Direction): TerminalSearchMatch | null;
    searchTerminal(query: string, direction: Direction): TerminalSearchMatch | null;
    searchAll(query: string): void;
    searchBoots(query: string): void;
    resetMatch(): void;
    focusTerminal(): void;
  }
  interface Options {
    resize(): void;
    onInfoExpanded(expanded: boolean): void;
    syncSerialSize(): void;
    refreshPreview(): boolean;
    redraw(): void;
    fontSize(): 'auto' | number;
    fontSizes: readonly number[];
    setFontSize(value: string): void;
    recordVisible(panel: ToolRecord): boolean;
    toggleRecord(panel: ToolRecord): void;
    openTransfer(): void;
    openFlash(flow: FlashFlow, discover: boolean): void;
  }

  interface SearchActions {
    draft: string;
    status: string;
    search(direction: Direction, includeArchiveOnMiss?: boolean): void;
    searchBoots(): void;
    setDraft(value: string): void;
    clearSearch(focus: boolean): void;
  }
  interface BoardScope {key: string; serial?: string}
  interface LinkedArchive {name: string; label: string; url: string; anchor: {file: string; off: number}}
  interface WorkspaceLifecycle<Board extends BoardScope, View extends {term: {focus(): void}}, Archive extends {sid: string}> {
    directory: {
      readonly selected: string | null;
      find(key: string): Board | undefined;
      selectionChanged(key: string | null): void;
      rememberInfo(board?: Board): void;
      markSelected(): void;
      poll(): void;
    };
    terminal: {readonly current: View | null; create(key: string, sid: string): View; dispose(): void; resize(): void; start(view: View): void};
    workspace: {
      showDetail(open: boolean): void;
      detailVisible(): boolean;
      bindDirectoryNavigation(returnToDirectory: () => void): void;
    };
    sessions: {reset(): void; refresh(): void};
    archives: {
      linkedArchive(board: BoardScope): LinkedArchive | undefined;
      closePreview(): void;
      closeAlias?(): void;
      clearCatalog?(): void;
      clearSearch(): void;
    };
    boardHeading: {show(view: View, board?: Board): void; clear(): void};
    closeDiagnostics(): void;
    closeBoardControls(): void;
    closeDialogs(): void;
    clearTerminalSearch(focus: boolean): void;
    resetInputTools(): void;
    resetSlowPaste(): void;
    makeArchive(name: string, label: string, url: string, anchor: LinkedArchive['anchor']): Archive;
    readArchive(view: View, archive: Archive): void;
    refreshRecords(): void;
    renderInfo(board?: Board): void;
    renderTabs(): void;
    updateUsage(board?: Board): void;
    notifyShare(): void;
    notifyAgent(): void;
  }
  function icon(name: string) {
    return h('svg', {class:'icon', 'aria-hidden':'true'}, h('use', {href:'/static/icons.svg#i-' + name}));
  }

  function FlashLaunchers({discover, open}: {discover: boolean; open(flow: FlashFlow, discover: boolean): void}) {
    const menuId = discover ? 'home-flash-menu' : 'flash-menu';
    return h(Fragment, null,
      h('button', {id:discover ? 'b-home-flash-menu' : 'b-device-flash-menu', type:'button', class:'menu-trigger',
        popovertarget:menuId, 'aria-controls':menuId, 'aria-expanded':'false'}, icon('tools'), '刷机与启动'),
      h('div', {id:menuId, class:'action-menu', popover:'auto', 'aria-label':'刷机与启动',
        onClick:(event: import('preact').TargetedMouseEvent<HTMLDivElement>) => {
          const menu = event.currentTarget;
          if ((event.target as Element | null)?.closest?.('button') && menu.matches(':popover-open')) menu.hidePopover();
        }}, flashTools.map(tool =>
        h('button', {key:tool.flow, id:discover ? tool.home : tool.board, type:'button',
          onClick:() => open(tool.flow, discover)}, icon(tool.icon),
          discover && 'homeLabel' in tool ? tool.homeLabel : tool.label))));
  }

  function flashLaunchHost(discover: boolean) {
    const id = discover ? 'directory-flash-actions' : 'board-flash-actions';
    const existing = $(id);
    if (existing) return existing;
    const menuId = discover ? 'home-flash-menu' : 'flash-menu';
    $(menuId).parentElement?.querySelector('[popovertarget="' + menuId + '"]')?.remove();
    return controlHost(id, menuId);
  }

  function DevicePaneButton({collapsed, toggle}: {collapsed: boolean; toggle(): void}) {
    const label = collapsed ? '展开设备列表' : '收起设备列表';
    return h('button', {id:'b-device-pane', class:'icon-button', type:'button', 'aria-controls':'device-pane',
      'aria-expanded':String(!collapsed), 'aria-label':label, title:label, onClick:toggle},
      h('svg', {class:'icon', 'aria-hidden':'true'}, h('use', {id:'device-pane-icon',
        href:'/static/icons.svg#i-layout-sidebar-left-' + (collapsed ? 'expand' : 'collapse')})));
  }

  function ReturnToDirectory({brand, activate}: {brand: boolean; activate(): void}) {
    const label = brand ? '返回设备工作台' : '返回设备列表';
    return h('button', {id:brand ? 'b-home' : 'b-close', class:brand ? 'brand-home' : 'icon-button',
      type:'button', 'aria-label':label, title:label, onClick:activate},
      brand ? h(Fragment, null, h('img', {class:'brand-logo', src:'/static/decklab.svg', width:32, height:32, alt:''}),
        'DeckLab') : icon('close'));
  }

  function controlHost(id: string, legacyId: string) {
    const host = $(id);
    if (host) return host;
    // Adopt the existing control when updating only the Web assets of a station.
    const legacy = $(legacyId);
    const slot = document.createElement('span');
    slot.id = id;
    slot.style.display = 'contents';
    legacy.parentNode?.insertBefore(slot, legacy);
    legacy.remove();
    return slot;
  }

  function SearchControls({draft, status, search, searchBoots, setDraft, clearSearch}: SearchActions) {
    function handleKey(event: KeyboardEvent) {
      if (event.isComposing || event.keyCode === 229) return;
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
      h('div', {class:'terminal-search-tools', role:'search', 'aria-label':'终端内容搜索'},
        h('input', {id:'terminal-search', type:'text', placeholder:'搜索关键词 · Ctrl+F', 'aria-label':'搜索关键词',
          autoComplete:'off', spellcheck:false, value:draft,
          onInput:event => setDraft(event.currentTarget.value), onKeyDown:handleKey}),
        h('div', {class:'terminal-search-actions'},
          h('button', {id:'terminal-search-current', class:'terminal-search-scope-button', type:'button',
            title:'搜索当前终端（Enter）', 'aria-label':'搜索当前终端', onClick:() => search(1, true)}, icon('search-terminal')),
          h('button', {id:'terminal-search-boots', class:'terminal-search-scope-button', type:'button',
            title:'搜索全部启动日志（Ctrl+Enter）', 'aria-label':'搜索全部启动日志', onClick:searchBoots}, icon('search-archive')),
          h('button', {id:'terminal-search-prev', type:'button', title:'上一个匹配（Shift+Enter）',
            'aria-label':'上一个匹配', onClick:() => search(-1)}, '↑'),
          h('button', {id:'terminal-search-next', type:'button', title:'下一个匹配（Enter）',
            'aria-label':'下一个匹配', onClick:() => search(1)}, '↓'))),
      h('span', {id:'terminal-search-status', role:'status'}, status));
  }

  function mountSearch(options: SearchOptions) {
    const field = () => $('terminal-search') as HTMLInputElement;
    const host = $('terminal-search-area');
    let draft = '', status = '';
    const query = () => draft.trim();

    function paint() {
      render(h(SearchControls, {draft, status, search, searchBoots:() => options.searchBoots(query()),
        setDraft, clearSearch:clear}), host);
    }

    function setDraft(value: string) {
      if (value === draft) return;
      draft = value;
      options.resetMatch();
      status = '';
      paint();
    }

    function search(direction: Direction, includeArchiveOnMiss = false) {
      const phrase = query();
      const result = options.searchPreview(phrase, direction) ?? options.searchTerminal(draft, direction);
      if (includeArchiveOnMiss && phrase && !result?.found) {
        status = '当前未匹配，正在搜索全部启动日志…';
        paint();
        options.searchAll(phrase);
      } else if (result) {
        status = result.status;
        paint();
      }
    }

    function clear(focus: boolean) {
      draft = '';
      options.resetMatch();
      status = '';
      paint();
      if (focus) options.focusTerminal();
    }

    paint();
    document.addEventListener('keydown', event => {
      if (!options.selected() || event.isComposing || event.keyCode === 229
        || !(event.ctrlKey || event.metaKey) || event.key?.toLowerCase() !== 'f') return;
      event.preventDefault();
      field().focus();
      field().select();
    });
    return {search, setDraft, clear};
  }

  function TerminalTools({options, display, expanded, toggle, setFont}: {
    options: Options; display: DisplayState; expanded: boolean; toggle(): void; setFont(value: string): void;
  }) {
    return h(Fragment, null,
      h('button', {id:'terminal-tools-trigger', class:'menu-trigger', type:'button', popovertarget:'terminal-view-menu',
        'aria-controls':'terminal-view-menu'}, icon('adjustments-horizontal'), '终端工具'),
      h('div', {id:'terminal-view-menu', class:'action-menu', popover:'auto', 'aria-label':'终端工具'},
        recordTools.map(tool => {
          const shown = String(options.recordVisible(tool.panel));
          return h('button', {key:tool.panel, id:tool.id, type:'button', 'aria-controls':'d-records',
            'aria-expanded':shown, 'aria-pressed':shown, title:'title' in tool ? tool.title : undefined,
            onClick:() => options.toggleRecord(tool.panel)}, icon(tool.icon), tool.label);
        }),
        h('hr', null),
        h('label', {class:'terminal-font-option', htmlFor:'terminal-font-size'}, '终端字号',
          h('select', {id:'terminal-font-size', 'aria-label':'终端字号', value:String(options.fontSize()),
            onChange:(event: import('preact').TargetedEvent<HTMLSelectElement>) => setFont(event.currentTarget.value)},
            h('option', {value:'auto'}, '自动适应窗口'),
            options.fontSizes.map(size => h('option', {key:size, value:String(size)}, size + ' px')))),
        h('button', {id:'b-serial-size', type:'button', hidden:!display.serial, disabled:display.readonly,
          title:'在空闲 Linux shell 同步板端尺寸，启用宽屏串口',
          onClick:() => { if (display.serial && !display.readonly) options.syncSerialSize(); }},
        icon('arrow-autofit-width'), '同步尺寸'),
        h('button', {id:'b-redraw', type:'button', title:'从采集缓冲重绘全屏终端',
          onClick:() => { if (!options.refreshPreview()) options.redraw(); }}, icon('refresh'), '重绘')),
      h('button', {id:'b-expand', type:'button', 'aria-pressed':String(expanded),
        title:expanded ? '还原工作台' : '放大终端', onClick:toggle},
        h('svg', {class:'icon', 'aria-hidden':'true'}, h('use', {id:'terminal-expand-icon',
          href:'/static/icons.svg#i-' + (expanded ? 'arrows-minimize' : 'expand')})),
        h('span', {id:'b-expand-label'}, expanded ? '还原' : '放大')));
  }

  function displayHost() {
    const host = $('terminal-view-tools');
    if (host) return host;
    const legacy = $('terminal-tools-trigger');
    const slot = document.createElement('span');
    slot.id = 'terminal-view-tools';
    slot.style.display = 'contents';
    legacy.parentNode?.insertBefore(slot, legacy);
    legacy.remove();
    $('terminal-view-menu').remove();
    $('b-expand').remove();
    return slot;
  }

  function create(options: Options) {
    const workspace = $('workspace'), detail = $('detail'), tools = displayHost();
    const paneHost = controlHost('device-pane-toggle', 'b-device-pane');
    for (const discover of [true, false]) {
      render(h(FlashLaunchers, {discover, open:options.openFlash}), flashLaunchHost(discover));
    }
    render(h('button', {id:'b-file-transfer', type:'button', title:'上传、下载或在开发板之间复制文件',
      onClick:options.openTransfer}, icon('transfer'), '文件传输'), controlHost('terminal-transfer-action', 'b-file-transfer'));
    const storageKey = 'decklab-pane-collapsed';
    const layout: LayoutState = {detailOpen:!detail.hidden, paneCollapsed:workspace.classList.contains('pane-collapsed'),
      infoOpen:detail.classList.contains('info-open'), expanded:false};
    try { layout.paneCollapsed = localStorage.getItem(storageKey) === '1'; } catch (_) { /* Page controls still work. */ }
    let display: DisplayState = {serial:false, readonly:true};
    function paintTools() {
      render(h(TerminalTools, {options, display, expanded:layout.expanded, toggle:() => {
        layout.expanded = !layout.expanded;
        paintLayout();
        setTimeout(options.resize, 0);
      }, setFont:value => {
        options.setFontSize(value);
        paintTools();
      }}), tools);
      // Moving the toolbar inside the workspace does not resize the browser.
      const menu = $('terminal-view-menu');
      if (menu.matches?.(':popover-open')) browser.DeckLabUI.positionActionMenu?.(menu);
    }

    function togglePane() {
      layout.paneCollapsed = !layout.paneCollapsed;
      try { localStorage.setItem(storageKey, layout.paneCollapsed ? '1' : '0'); } catch (_) { /* Keep this page's setting. */ }
      paintLayout();
      options.resize();
    }

    function paintLayout() {
      detail.hidden = !layout.detailOpen;
      workspace.classList.toggle('selected', layout.detailOpen);
      workspace.classList.toggle('pane-collapsed', layout.paneCollapsed);
      detail.classList.toggle('info-open', layout.infoOpen);
      document.body.classList.toggle('detail-open', layout.detailOpen);
      document.body.classList.toggle('terminal-max', layout.expanded);
      options.onInfoExpanded(layout.infoOpen);
      render(h(DevicePaneButton, {collapsed:layout.paneCollapsed, toggle:togglePane}), paneHost);
      paintTools();
    }

    function toggleInfo() {
      layout.infoOpen = !layout.infoOpen;
      paintLayout();
      setTimeout(options.resize, 0);
    }
    function setDisplayContext(ctx: {sid: string; readonly: boolean}) {
      const serial = ctx.sid === 'serial';
      if (display.serial === serial && display.readonly === ctx.readonly) return;
      display = {serial, readonly:ctx.readonly};
      paintTools();
    }
    paintLayout();

    function showDetail(open: boolean) {
      layout.detailOpen = open;
      if (open) layout.infoOpen = false;
      else layout.expanded = false;
      paintLayout();
    }

    function bindDirectoryNavigation(returnToDirectory: () => void) {
      render(h(ReturnToDirectory, {brand:true, activate:returnToDirectory}),
        controlHost('device-directory-home', 'b-home'));
      render(h(ReturnToDirectory, {brand:false, activate:returnToDirectory}),
        controlHost('device-directory-close', 'b-close'));
    }

    return {showDetail, detailVisible:() => layout.detailOpen, bindDirectoryNavigation, toggleInfo,
      setDisplayContext, updateTools:paintTools};
  }

  function createLifecycle<Board extends BoardScope, View extends {term: {focus(): void}}, Archive extends {sid: string}>(
    options: WorkspaceLifecycle<Board, View, Archive>,
  ) {
    const {directory, terminal, archives, workspace, sessions, boardHeading} = options;
    const focusTerminal = () => terminal.current?.term.focus();
    $('d-term').addEventListener('click', focusTerminal);

    function clearViewTools() {
      options.resetInputTools();
      archives.closePreview();
      archives.closeAlias?.();
    }

    function createView(key: string, sid: string) {
      clearViewTools();
      return terminal.create(key, sid);
    }

    function viewSelected(key: string) {
      options.closeDiagnostics();
      options.closeDialogs();
      directory.selectionChanged(key);
      options.notifyShare();
      options.notifyAgent();
    }

    function open(key: string, followLink = false) {
      if (key !== directory.selected) {
        // Slow paste belongs to a firmware/input path on the previous board.
        options.resetSlowPaste();
        archives.clearSearch();
      }
      sessions.reset();
      const board = directory.find(key);
      const link = followLink ? archives.linkedArchive(board || {key}) : undefined;
      const archive = link ? options.makeArchive(link.name, link.label, link.url, link.anchor) : undefined;
      const view = createView(key, archive?.sid || 'serial');
      workspace.showDetail(true);
      options.clearTerminalSearch(false);
      boardHeading.show(view, board);
      browser.DeckLabUI.showTerminalStatus('');
      $('d-hint').hidden = true;
      if (archives.clearCatalog) archives.clearCatalog();
      else $('d-logs').textContent = '';
      // The shared target can render before the auxiliary record panels finish loading.
      if (archive) options.readArchive(view, archive);
      options.refreshRecords();
      directory.rememberInfo(board);
      terminal.resize();
      options.renderInfo(board);
      directory.markSelected();
      options.renderTabs();
      sessions.refresh();
      if (!archive) terminal.start(view);
      options.updateUsage(board);
    }

    function showDirectory() {
      if (workspace.detailVisible()) {
        options.closeDiagnostics();
        options.closeBoardControls();
        options.closeDialogs();
        clearViewTools();
        terminal.dispose();
        sessions.reset();
        boardHeading.clear();
        directory.selectionChanged(null);
        options.notifyShare();
        workspace.showDetail(false);
        options.notifyAgent();
        directory.markSelected();
        directory.poll();
      }
      $('device-search').focus();
    }

    workspace.bindDirectoryNavigation(showDirectory);
    return {open, createView, viewSelected, focusTerminal};
  }

  const registered = {create, createLifecycle, mountSearch};
  Object.assign(browser, {DeckLabTerminalWorkspace:registered});
  return registered;
})(window);
