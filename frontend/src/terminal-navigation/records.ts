/* Terminal sidebar navigation. Its child panels and the running xterm keep their mounts. */
const deckLabTerminalRecords = (function (browser: Window) {
  'use strict';

  const {h, Fragment, render} = browser.preact;
  const $ = browser.DeckLabUI.byId;
  const historyTabs = ['logs', 'sessions', 'events'] as const;
  type HistoryTab = typeof historyTabs[number];
  const titles = {logs:'串口日志', sessions:'终端会话', events:'操作记录',
    inputs:'输入导航', commands:'常用命令', tasks:'后台任务', usage:'性能历史'};
  type Panel = keyof typeof titles;
  const triggers = {logs:'b-records', inputs:'b-command-nav', commands:'b-commands', tasks:'b-tasks', usage:'b-usage'} as const;
  type Shortcut = keyof typeof triggers;
  const panels: readonly Panel[] = [...historyTabs, 'inputs', 'commands', 'tasks', 'usage'];

  function isHistory(panel: Panel): panel is HistoryTab {
    return (historyTabs as readonly Panel[]).includes(panel);
  }
  function shortcut(panel: Panel): Shortcut {
    return isHistory(panel) ? 'logs' : panel;
  }
  interface HeaderProps {
    selected: Panel;
    open(tab: HistoryTab): void;
    close(): void;
  }
  function icon(name: string) {
    return h('svg', {class:'icon', 'aria-hidden':'true'}, h('use', {href:'/static/icons.svg#i-' + name}));
  }

  function Navigation({selected, visible, toggle, compare}: {
    selected: Panel; visible: boolean; toggle(tab: Shortcut): void; compare(): void;
  }) {
    function button(tab: 'logs' | 'tasks', label: string, glyph: string, title: string) {
      const expanded = String(visible && shortcut(selected) === tab);
      return h('button', {id:triggers[tab], type:'button', title, 'aria-controls':'d-records',
        'aria-expanded':expanded, 'aria-pressed':expanded, onClick:() => toggle(tab)}, icon(glyph), label);
    }
    return h(Fragment, null,
      button('logs', '历史日志', 'log', '查看串口日志、终端会话和操作记录'),
      h('button', {id:'b-boot-compare', type:'button', title:'比较同一块或不同开发板的两次启动日志',
        onClick:compare}, icon('file-diff'), '启动对比'),
      button('tasks', '任务', 'list-check', '查看后台任务进度与结果'));
  }

  function Header({selected, open, close}: HeaderProps) {
    const history = isHistory(selected);
    function handleKey(tab: HistoryTab, event: KeyboardEvent) {
      const index = historyTabs.indexOf(tab);
      let next: HistoryTab;
      switch (event.key) {
        case 'Home': next = historyTabs[0]; break;
        case 'End': next = historyTabs[historyTabs.length - 1]; break;
        case 'ArrowLeft': next = historyTabs[(index + historyTabs.length - 1) % historyTabs.length]; break;
        case 'ArrowRight': next = historyTabs[(index + 1) % historyTabs.length]; break;
        default: return;
      }
      event.preventDefault();
      open(next);
      $('record-tab-' + next).focus();
    }
    return h(Fragment, null,
      h('div', {class:'records-tabs', id:'history-tabs', role:'tablist', 'aria-label':'历史日志', hidden:!history},
        historyTabs.map(tab => h('button', {key:tab, id:'record-tab-' + tab, type:'button', role:'tab',
          'aria-controls':'record-panel-' + tab, 'aria-selected':String(tab === selected),
          tabIndex:tab === selected ? 0 : -1, class:tab === selected ? 'on' : undefined,
          onClick:() => open(tab), onKeyDown:(event: KeyboardEvent) => handleKey(tab, event)}, titles[tab]))),
      h('strong', {id:'records-heading', hidden:history}, history ? '' : titles[selected]),
      h('button', {id:'task-refresh', type:'button', hidden:selected !== 'tasks'}, '刷新'),
      h('button', {id:'b-records-close', class:'icon-button', type:'button', title:'关闭侧栏', 'aria-label':'关闭侧栏',
        onClick:close}, icon('close')));
  }

  function RecordPanel({name, children}: {name: Panel; children?: import('preact').ComponentChildren}) {
    const history = isHistory(name);
    return h('div', {id:'record-panel-' + name, class:'records-panel', hidden:name !== 'logs',
      role:history ? 'tabpanel' : 'region', 'aria-labelledby':history ? 'record-tab-' + name : 'records-heading'}, children);
  }

  function Contents() {
    return h(Fragment, null,
      h('div', {id:'records-title', class:'records-title'}),
      h(RecordPanel, {name:'logs'},
        h('div', {class:'archive-navigator'},
          h('div', {id:'archive-connections', class:'archive-picker', hidden:true}),
          h('span', {id:'archive-filter-control', style:{display:'contents'}}),
          h('div', {id:'d-logs', class:'logs'}),
          h('div', {id:'log-location', class:'archive-location'})),
        h('section', {id:'boot-search-results', class:'boot-search-results', hidden:true, 'aria-label':'全部启动日志搜索结果'})),
      h(RecordPanel, {name:'inputs'},
        h('div', {id:'command-buffer-panel', style:{display:'contents'}}),
        h('section', {id:'command-history', class:'command-history', 'aria-labelledby':'command-history-heading'})),
      h(RecordPanel, {name:'sessions'}),
      h(RecordPanel, {name:'events'}),
      h(RecordPanel, {name:'tasks'}),
      h(RecordPanel, {name:'commands'},
        h('p', {class:'log-note'}, '点击命令填入输入框，按回车发送。'),
        h('div', {id:'d-commands', class:'commands'})),
      h(RecordPanel, {name:'usage'}, h('div', {id:'d-usage-history', class:'usage-history'})));
  }

  function resizeControl(layout: HTMLElement, panel: HTMLElement) {
    const separator = $('records-resize'), storageKey = 'decklab-records-width';
    let drag: {id: number; x: number; width: number; appliedWidth?: number} | null = null;
    const min = 300;
    const max = () => Math.max(min, Math.floor(layout.clientWidth - 260));
    function describe(width: number) {
      separator.setAttribute('aria-valuemin', String(min));
      separator.setAttribute('aria-valuemax', String(max()));
      separator.setAttribute('aria-valuenow', String(width));
    }
    function apply(width: number) {
      const bounded = Math.round(Math.max(min, Math.min(max(), width)));
      layout.style.setProperty('--records-width', bounded + 'px');
      describe(bounded);
      return bounded;
    }
    function store(width: number) {
      try { localStorage.setItem(storageKey, String(width)); } catch (_) { /* Only this page keeps the width. */ }
    }
    try {
      const saved = Number(localStorage.getItem(storageKey));
      if (Number.isFinite(saved) && saved >= min) layout.style.setProperty('--records-width', saved + 'px');
    } catch (_) { /* Storage may be unavailable on this origin. */ }
    separator.addEventListener('focus', () => describe(panel.offsetWidth));
    function move(event: PointerEvent) {
      if (drag && drag.id === event.pointerId) drag.appliedWidth = apply(drag.width + drag.x - event.clientX);
    }
    function cancelDrag() {
      if (!drag) return;
      drag = null;
      separator.classList.toggle('dragging', false);
      document.removeEventListener('pointermove', move, true);
      document.removeEventListener('pointerup', end, true);
      document.removeEventListener('pointercancel', end, true);
    }
    function end(event: PointerEvent) {
      if (!drag || drag.id !== event.pointerId) return;
      if (event.type === 'pointerup' && drag.appliedWidth !== undefined) store(drag.appliedWidth);
      cancelDrag();
    }
    separator.addEventListener('pointerdown', event => {
      if (event.button !== 0 || drag) return;
      drag = {id:event.pointerId, x:event.clientX, width:panel.offsetWidth};
      // Chromium can deliver moves to xterm after leaving the narrow separator.
      // Observe this pointer across the document until release or cancellation.
      document.addEventListener('pointermove', move, true);
      document.addEventListener('pointerup', end, true);
      document.addEventListener('pointercancel', end, true);
      separator.setPointerCapture(event.pointerId);
      separator.classList.toggle('dragging', true);
      event.preventDefault();
    });
    separator.addEventListener('lostpointercapture', end);
    separator.addEventListener('keydown', event => {
      let width = panel.offsetWidth;
      switch (event.key) {
        case 'ArrowLeft': width += 32; break;
        case 'ArrowRight': width -= 32; break;
        case 'Home': width = min; break;
        case 'End': width = max(); break;
        default: return;
      }
      event.preventDefault();
      store(apply(width));
    });
    return cancelDrag;
  }

  function create(load: Record<Panel, () => void>, {compare, paintTools}: {compare(): void; paintTools(): void}) {
    const panel = $('d-records'), layout = $('console-layout');
    // Mount once so switching panels keeps the nested views, filter inputs and their listeners.
    render(h(Contents, null), panel);
    const header = $('records-title'), navigation = $('terminal-primary-tools');
    let selected: Panel = 'logs';
    const cancelDrag = resizeControl(layout, panel);

    function paint() {
      render(h(Header, {selected, open, close:closeAndFocus}), header);
      for (const tab of panels) $('record-panel-' + tab).hidden = tab !== selected;
      render(h(Navigation, {selected, visible:!panel.hidden, toggle, compare}), navigation);
      paintTools();
    }
    function open(tab: Panel) {
      if (panel.hidden) document.dispatchEvent(new Event('decklab:before-sidebar-open'));
      selected = tab;
      panel.hidden = false;
      layout.classList.toggle('records-open', true);
      paint();
      panel.scrollTop = 0;
      load[tab]();
    }
    function close() {
      cancelDrag();
      panel.hidden = true;
      layout.classList.toggle('records-open', false);
      paint();
    }
    function closeAndFocus() {
      const group = shortcut(selected);
      close();
      const menu = group === 'inputs' || group === 'commands' || group === 'usage';
      $(menu ? 'terminal-tools-trigger' : triggers[group]).focus();
    }
    function toggle(tab: Shortcut) {
      if (!panel.hidden && tab === shortcut(selected)) close();
      else open(tab);
    }
    paint();
    return {open, toggle, visible:(tab: Panel) => !panel.hidden && selected === tab};
  }

  const registered = {create};
  Object.assign(browser, {DeckLabTerminalRecords:registered});
  return registered;
})(window);
