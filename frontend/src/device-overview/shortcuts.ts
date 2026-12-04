/* Browser-local keyboard shortcuts for moving between workbench devices. */
(function (global: Window) {
  'use strict';
  const {h, Fragment, render} = global.preact;
  const storageKey = 'decklab.device-shortcuts.v1';
  const movements = ['prev', 'next'] as const;
  const modifiers = ['Ctrl', 'Alt', 'Shift', 'Meta'] as const;
  const numbers = [['Alt+Shift', 'Alt + Shift + 1–9'], ['Alt', 'Alt + 1–9'], ['Ctrl+Alt', 'Ctrl + Alt + 1–9'],
    ['Ctrl+Shift', 'Ctrl + Shift + 1–9'], ['', '关闭']] as const;
  const keyPattern = /^(?:[A-Z0-9]|Arrow(?:Left|Right|Up|Down)|PageUp|PageDown|Home|End|F(?:[1-9]|1[0-2]))$/;
  const reserved = ['Ctrl+F', 'Meta+F', 'Alt+ArrowUp', 'Alt+ArrowDown'];
  type Movement = typeof movements[number];
  type Bindings = Record<Movement, string> & {number: string};
  type Jump = (direction: -1 | 0 | 1, position: number | null) => void;
  const defaults: Bindings = {prev:'Alt+Shift+ArrowLeft', next:'Alt+Shift+ArrowRight', number:'Alt+Shift'};
  const translate = (text: string) => global.DeckLabI18n?.translate(text) ?? text;

  function numberMatches(combo: string, prefix: string) {
    return !!prefix && /^[1-9]$/.test(combo.slice(-1)) && combo.slice(0, -1) === prefix + '+';
  }
  function conflicts({prev, next, number}: Bindings) {
    return !!prev && prev === next || numberMatches(prev, number) || numberMatches(next, number);
  }
  function validShortcut(value: unknown): value is string {
    if (value === '') return true;
    if (typeof value !== 'string') return false;
    const parts = value.split('+'), key = parts.pop() || '';
    return parts.length > 0 && keyPattern.test(key)
      && parts.join('+') === modifiers.filter(mod => parts.includes(mod)).join('+');
  }
  function load(): Bindings {
    try {
      const raw = global.localStorage.getItem(storageKey);
      const value: Partial<Record<keyof Bindings, unknown>> | null = raw && JSON.parse(raw);
      if (value && validShortcut(value.prev) && validShortcut(value.next) && typeof value.number === 'string'
        && numbers.some(([prefix]) => prefix === value.number)) {
        const parsed = {prev:value.prev, next:value.next, number:value.number};
        if (!conflicts(parsed)) return parsed;
      }
    } catch (_) { /* Missing, invalid or inaccessible browser storage uses the defaults. */ }
    return {...defaults};
  }
  function label(binding: string) {
    return binding.replace(/\+/g, ' + ').replace('ArrowLeft','←').replace('ArrowRight','→')
      .replace('ArrowUp','↑').replace('ArrowDown','↓') || translate('未设置');
  }

  interface DialogProps {
    bindings: Bindings; recording: Movement | null; notice: string;
    record(name: Movement): void; blur(name: Movement): void;
    number(prefix: string): void; restore(): void; close(): void;
  }
  function ShortcutDialog(props: DialogProps) {
    return h(Fragment, null,
      h('div', {class:'agent-share-head'}, h('strong', {id:'shortcuts-title'}, translate('设备快捷键')),
        h('button', {id:'shortcuts-close', type:'button', onClick:props.close}, translate('关闭'))),
      h('p', null, translate('按当前设备列表的顺序切换。点击组合键可重新录入，Delete 清除，Esc 取消。设置保存在当前浏览器。')),
      h('div', {class:'shortcut-fields'}, movements.map(name => {
        const id = 'shortcut-' + name, pressed = props.recording === name;
        return h(Fragment, {key:name}, h('label', {for:id}, translate(name === 'prev' ? '上一台设备' : '下一台设备')),
          h('button', {id, type:'button', 'aria-pressed':String(pressed),
            onClick:() => props.record(name), onBlur:() => props.blur(name)},
          pressed ? translate('请按组合键') : label(props.bindings[name])));
      }),
      h('label', {for:'shortcut-number'}, translate('直达第 1–9 台设备')),
      h('select', {id:'shortcut-number', value:props.bindings.number,
        onChange:(event: import('preact').TargetedEvent<HTMLSelectElement>) => props.number(event.currentTarget.value)},
      numbers.map(([prefix,caption]) => h('option', {key:prefix, value:prefix}, translate(caption))))),
      h('div', {class:'ft-actions'}, h('span', {id:'shortcuts-status', role:'status'}, translate(props.notice)),
        h('button', {id:'shortcuts-reset', type:'button', onClick:props.restore}, translate('恢复默认快捷键'))));
  }

  function bind(byId: (id: string) => HTMLElement, jump: Jump) {
    const dialog = byId('device-shortcuts') as HTMLDialogElement;
    let bindings = load(), recording: Movement | null = null, notice = '';
    const actions = {
      record(name: Movement) { recording = name; notice = ''; draw(); },
      blur(name: Movement) { if (recording === name) { recording = null; draw(); } },
      number(prefix: string) { save({...bindings, number:prefix}); },
      restore() { save({...defaults}); },
      close() { dialog.close(); },
    };
    function draw() { render(h(ShortcutDialog, {...actions, bindings, recording, notice}), dialog); }
    function save(next: Bindings) {
      if (conflicts(next)) { notice = '组合键已用于其他切换操作'; draw(); return; }
      try { global.localStorage.setItem(storageKey, JSON.stringify(next)); }
      catch (_) { notice = '浏览器未能保存快捷键'; draw(); return; }
      bindings = next; recording = null; notice = '快捷键已保存'; draw();
    }
    function open() {
      bindings = load(); recording = null; notice = ''; draw(); dialog.showModal();
    }
    byId('b-shortcuts')?.addEventListener('click', open);
    global.addEventListener?.('storage', event => {
      if (event.key !== storageKey && event.key !== null) return;
      bindings = load(); recording = null;
      if (dialog.open) draw();
    });
    global.addEventListener?.('decklab-language-change', () => { if (dialog.open) draw(); });
    document.addEventListener('keydown', event => {
      if (event.isComposing || event.keyCode === 229 || event.getModifierState?.('AltGraph')) return;
      const flags = [event.ctrlKey, event.altKey, event.shiftKey, event.metaKey];
      const mods = modifiers.filter((_, index) => flags[index]).join('+');
      const physical = /^(?:Key([A-Z])|Digit([0-9]))$/.exec(event.code);
      const key = physical ? physical[1] || physical[2] : event.key || '';
      const combo = mods + '+' + key;
      function consume() { event.preventDefault(); event.stopImmediatePropagation(); }
      if (dialog.open && recording) {
        if (event.key === 'Tab') return;
        consume();
        if (event.repeat || ['Control','Alt','Shift','Meta'].includes(key)) return;
        if (key === 'Escape') { recording = null; notice = ''; draw(); return; }
        if (key === 'Delete' && !mods) save({...bindings, [recording]:''});
        else if (!mods || mods === 'Shift' || !keyPattern.test(key) || reserved.includes(combo)) {
          notice = '请换一个含 Ctrl、Alt 或 Meta 的组合键'; draw();
        } else save({...bindings, [recording]:combo});
        return;
      }
      const direction = combo === bindings.next ? 1 : combo === bindings.prev ? -1 : 0;
      const position = numberMatches(combo, bindings.number) ? Number(key) - 1 : null;
      if (!direction && position === null) return;
      const target = event.target as HTMLElement | null;
      if (document.querySelector('dialog[open], :popover-open') || target?.closest && !target.closest('#d-term')
        && (target.isContentEditable || target.closest('input, textarea, select, #desktop-panel'))) return;
      consume();
      if (!event.repeat) jump(direction, position);
    }, true);
    return open;
  }
  Object.assign(global, {DeckLabDeviceShortcuts:{bind}});
})(window);
