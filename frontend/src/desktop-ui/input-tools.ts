/* Input controls for the live desktop. The transport still orders inputs against observed frames. */
const deckLabDesktopInput = (function (browser: Window) {
  'use strict';
  const {h, Fragment, render} = browser.preact;
  const translate = (text: string) => browser.DeckLabI18n?.translate(text) ?? text;
  const keys = [['ControlLeft AltLeft Delete', 'Ctrl+Alt+Del'], ['AltLeft Tab', 'Alt+Tab'],
    ['ControlLeft Escape', 'Ctrl+Esc'], ['Escape', 'Esc']] as const;
  interface State {
    viewOnly: boolean; status: string; hint: string; open: boolean; canRead: boolean; canPaste: boolean;
    remote: string; draft: string; dragCopy: boolean; useF8: boolean; chord: string;
  }
  interface Transport {
    guard(): (() => boolean) | null;
    release(): void;
    combination(codes: string[]): void;
    readRemote(generation: number): void;
    paste(text: string): void;
    focus(): void;
    resize(): void;
    copyText(text: string): boolean;
  }
  interface Commands {
    toggle(): void;
    copy(): void;
    paste(): void;
    edit(text: string): void;
  }
  function Toolbar({state, tools, commands}: {state: State; tools: Transport; commands: Commands}) {
    const status = h('span', {id:'desktop-status', role:'status', 'aria-live':'polite'}, translate(state.status));
    if (state.viewOnly) return status;
    return h(Fragment, null, status,
      h('span', {id:'desktop-system-key-hint', hidden:!state.hint}, translate(state.hint)),
      h('button', {id:'desktop-super', type:'button', title:translate('向远端发送 Windows 或 Super 键'),
        onClick:() => tools.combination(['MetaLeft'])}, 'Win / Super'),
      h('details', {class:'desktop-key-tools'}, h('summary', null, translate('键盘操作')), h('div', null,
        h('label', null, h('input', {id:'desktop-f8-super', type:'checkbox', checked:state.useF8,
          onChange:(event: import('preact').TargetedEvent<HTMLInputElement>) => { state.useF8 = event.currentTarget.checked; }}),
        ' ' + translate('用 F8 发送 Win 键')),
        h('button', {id:'desktop-release', type:'button', onClick:tools.release}, translate('释放按键')),
        h('select', {id:'desktop-keys', 'aria-label':translate('远程组合键'), value:state.chord,
          onChange:(event: import('preact').TargetedEvent<HTMLSelectElement>) => { state.chord = event.currentTarget.value; }},
        keys.map(([value,label]) => h('option', {key:value,value}, label))),
        h('button', {id:'desktop-key', type:'button', onClick:() => tools.combination(state.chord.split(' '))}, translate('发送组合键')))),
      h('button', {id:'desktop-clipboard-toggle', type:'button', 'aria-expanded':String(state.open),
        'aria-controls':'desktop-clipboard', onClick:commands.toggle}, translate('剪贴板')));
  }
  function Clipboard({state, commands}: {state: State; commands: Commands}) {
    return h(Fragment, null,
      h('label', null, h('input', {id:'desktop-drag-copy', type:'checkbox', checked:state.dragCopy,
        onChange:(event: import('preact').TargetedEvent<HTMLInputElement>) => { state.dragCopy = event.currentTarget.checked; }}),
      ' ' + translate('GNOME 终端拖选后复制（Ctrl+Shift+C）')),
      h('label', {for:'desktop-text'}, translate('远端剪贴板')),
      h('textarea', {id:'desktop-text', rows:2, readOnly:true, spellcheck:false, value:state.remote, 'data-i18n-ignore':''}),
      h('button', {id:'desktop-copy-local', type:'button', disabled:!state.remote, onClick:commands.copy}, translate('复制到本机')),
      h('label', {for:'desktop-paste-text'}, translate('本机文本')),
      h('textarea', {id:'desktop-paste-text', rows:2, spellcheck:false, value:state.draft, 'data-i18n-ignore':'',
        onInput:(event: import('preact').TargetedEvent<HTMLTextAreaElement>) => commands.edit(event.currentTarget.value)}),
      h('button', {id:'desktop-paste-submit', type:'button', disabled:!state.canPaste, onClick:commands.paste}, translate('粘贴到远端')));
  }

  function mount(byId: (id: string) => HTMLElement, tools: Transport) {
    const toolbar = byId('desktop-input-tools'), panel = byId('desktop-clipboard');
    const state: State = {viewOnly:true, status:'点击画面后控制桌面', hint:'', open:false, canRead:false, canPaste:false,
      remote:'', draft:'', dragCopy:false, useF8:false, chord:keys[0][0]};
    let generation = 0, reading: object | null = null;
    function drawToolbar() { render(h(Toolbar, {state, tools, commands}), toolbar); }
    function drawClipboard() {
      panel.hidden = !state.open;
      render(h(Clipboard, {state, commands}), panel);
    }
    function draw() { drawToolbar(); drawClipboard(); }
    function status(text: string) {
      if (state.status !== text) { state.status = text; drawToolbar(); }
    }
    function close(detaching = false) {
      generation++;
      reading = null;
      state.open = false; state.remote = ''; state.draft = '';
      if (detaching) { state.viewOnly = true; state.dragCopy = false; state.hint = ''; state.canRead = false; state.canPaste = false; }
      draw();
    }
    function reveal(select: boolean) {
      state.open = true;
      draw();
      tools.resize();
      if (select) {
        const field = byId('desktop-text') as HTMLTextAreaElement;
        field.focus(); field.select();
      }
    }
    async function copy(text: string) {
      const current = tools.guard(), original = generation;
      if (!text || !current?.()) return;
      try {
        if (browser.navigator.clipboard?.writeText) {
          await browser.navigator.clipboard.writeText(text);
          if (current() && original === generation) status('文本已复制到本机剪贴板');
          return;
        }
      } catch (_) { /* Some HTTP and embedded views only support manual copying. */ }
      if (!current() || original !== generation) return;
      if (tools.copyText(text)) { tools.focus(); status('文本已复制到本机剪贴板'); }
      else { reveal(true); status('请按 Ctrl+C 复制远端文本'); }
    }
    async function paste() {
      const current = tools.guard();
      if (!state.open || !state.canPaste || !current?.()) return;
      let text = state.draft;
      if (!text) {
        if (reading) return;
        const request = reading = {};
        try { text = await browser.navigator.clipboard?.readText() || ''; } catch (_) { /* Use the text field on HTTP. */ }
        if (reading !== request) return;
        reading = null;
        if (!current() || !state.open || !state.canPaste) return;
        if (!text) { byId('desktop-paste-text').focus(); status('请在文本框粘贴，再点「粘贴到远端」'); return; }
      }
      tools.paste(text);
    }
    const commands: Commands = {
      toggle() {
        if (state.viewOnly) return;
        if (state.open) { close(); tools.resize(); tools.focus(); }
        else { reveal(false); if (state.canRead) tools.readRemote(generation); }
      },
      copy:() => { void copy(state.remote); }, paste,
      edit(text) { state.draft = text; reading = null; },
    };
    draw();
    return {draw, close, status, canCopyDrag:() => state.dragCopy && state.canRead, useF8:() => state.useF8,
      hint(show: boolean, insecure: boolean) {
        const hint = !show ? '' : insecure ? 'HTTP 无法锁定实体 Win 键，可点 Win / Super。' : '当前无法独占 Win 键。可点 Win / Super 发送到远端。';
        if (state.hint !== hint) { state.hint = hint; drawToolbar(); }
      },
      capabilities(value: {text?: boolean; clipboard?: {read?: boolean; write?: boolean}}, viewOnly: boolean) {
        state.viewOnly = viewOnly;
        state.canRead = !viewOnly && !!value.clipboard?.read;
        state.canPaste = !viewOnly && !!(value.clipboard?.write || value.text);
        draw();
      },
      remote(text: string, copyLocal: boolean, requested?: number) {
        if (!copyLocal && (requested !== generation || !state.open)) return false;
        state.remote = text; drawClipboard();
        if (copyLocal && text) void copy(text);
        return true;
      },
    };
  }
  const desktopInput = {mount};
  Object.assign(browser, {DeckLabDesktopInput:desktopInput});
  return desktopInput;
})(window);
