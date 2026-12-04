// Browser clipboard gestures feed the same terminal paste and ordered input paths as the keyboard.
const deckLabTerminalClipboard = (function (browser: Window) {
  'use strict';
  interface View {
    key: string; sid: string; readonly: boolean; kind: string; connectionId?: string;
    term: {getSelection(): string; clearSelection(): void; focus(): void};
    paste?(text: string): void;
  }
  interface Options {
    byId(id: string): HTMLElement;
    current(): View | null;
    connection(key: string): string | undefined;
    copyText(text: string, silent: boolean): void;
    send(text: string, ctx: View, slow: boolean, paste: boolean): void;
  }
  type ContextMouse = MouseEvent & {pointerType?: string; sourceCapabilities?: {firesTouchEvents: boolean}};
  function mountClipboard(options: Options) {
    const $ = options.byId, doc = document;
    const terminal = $('d-term'), status = $('d-clipboard-status');
    const rightPaste = $('d-right-paste') as HTMLInputElement, slowPaste = $('d-slow-paste') as HTMLInputElement;
    const {h, render, Fragment} = browser.preact;
    let pending = 0, timer: number | undefined, editor: HTMLElement | undefined;
    function notice(message: string) {
      clearTimeout(timer);
      render(message ? h(Fragment, null, message) : null, status);
      if (message) timer = window.setTimeout(() => render(null, status), 2600);
    }
    function dismiss() {
      if (!editor) return;
      const host = editor;
      editor = undefined;
      render(null, host);
      host.remove();
    }
    function reset() { pending++; dismiss(); notice(''); }
    function available(ctx: View) {
      return options.current() === ctx && (ctx.connectionId || '') === (options.connection(ctx.key) || '')
        && !$('detail').classList.contains('desktop-active') && !doc.querySelector?.('dialog:modal')
        && !doc.activeElement?.closest?.('dialog[open]');
    }
    function editing() {
      const active = doc.activeElement as HTMLElement | null;
      return !!active && (active.isContentEditable || /^(INPUT|TEXTAREA|SELECT)$/i.test(active.tagName))
        && !active.classList.contains('xterm-helper-textarea');
    }
    function copySelection(ctx: View) {
      if (options.current() !== ctx) return;
      const selected = ctx.term.getSelection();
      if (!selected) { browser.DeckLabUI.showTerminalStatus(' 没有选中内容（鼠标拖选后重试）'); return; }
      options.copyText(selected, false);
      ctx.term.clearSelection();
    }
    function paste(ctx: View, text: string) {
      if (!available(ctx)) return;
      if (ctx.readonly) { notice(ctx.kind === 'log' ? '当前是只读归档日志' : '当前会话只读'); return; }
      if (!text) { notice('剪贴板里没有文本'); return; }
      if (ctx.sid === 'serial' && slowPaste.checked) {
        const chars = Array.from(text);
        for (const char of chars) options.send(char, ctx, true, true);
        notice('正在逐字符粘贴 ' + chars.length + ' 字符');
      } else {
        ctx.paste?.(text);
        notice('已粘贴 ' + text.length + ' 字符');
      }
    }
    function fallback(ctx: View, request: number) {
      const host = doc.createElement('div');
      editor = host;
      doc.body.appendChild(host);
      const hint = '在这里按 Ctrl+V 或 ⌘V，将文本粘贴到终端';
      function finish() {
        if (editor !== host) return false;
        dismiss();
        return request === pending && available(ctx);
      }
      render(h('textarea', {className:'terminal-paste-field', placeholder:hint, 'aria-label':hint,
        ref:(field: HTMLTextAreaElement | null) => field?.focus(),
        onPaste:(event: ClipboardEvent) => {
          event.preventDefault();
          if (!finish()) return;
          paste(ctx, event.clipboardData?.getData('text') || '');
          ctx.term.focus();
        }, onKeyDown:(event: KeyboardEvent) => {
          if (event.key !== 'Escape') return;
          event.preventDefault(); event.stopPropagation();
          if (finish()) ctx.term.focus();
        }, onBlur:() => { if (editor === host) dismiss(); }
      }), host);
    }
    async function requestPaste() {
      const ctx = options.current();
      if (!ctx || !available(ctx)) return;
      dismiss();
      const request = ++pending;
      if (ctx.readonly) { paste(ctx, ''); return; }
      try {
        const clipboard = browser.navigator?.clipboard;
        if (clipboard?.readText) {
          const text = await clipboard.readText();
          if (request === pending && !editing()) paste(ctx, text);
          return;
        }
      } catch (_) { /* Permission may be denied even in a secure context. */ }
      if (request === pending && available(ctx) && !ctx.readonly && !editing()) fallback(ctx, request);
    }
    doc.addEventListener('paste', event => {
      const ctx = options.current();
      if (!ctx || !available(ctx) || editing() || doc.activeElement?.closest?.('#desktop-connection,#ssh-credentials-dialog')) return;
      const transfer = event.clipboardData || (browser as Window & {clipboardData?: DataTransfer}).clipboardData;
      event.preventDefault(); event.stopPropagation();
      pending++;
      paste(ctx, transfer?.getData('text') || '');
    }, true);
    $('b-paste').addEventListener('click', requestPaste);
    rightPaste.checked = true;
    try { rightPaste.checked = localStorage.getItem('decklab-terminal-right-paste') !== '0'; } catch (_) {}
    rightPaste.addEventListener('change', () => {
      try { localStorage.setItem('decklab-terminal-right-paste', rightPaste.checked ? '1' : '0'); } catch (_) {}
    });
    function captures(event: ContextMouse) {
      const ctx = options.current();
      return rightPaste.checked && !!ctx && available(ctx) && !ctx.readonly && event.button === 2 && !event.shiftKey
        && event.pointerType !== 'touch' && !event.sourceCapabilities?.firesTouchEvents;
    }
    // Firefox processes the xterm context action on mousedown, before contextmenu fires.
    terminal.addEventListener('mousedown', event => {
      if (captures(event)) { event.preventDefault(); event.stopImmediatePropagation(); }
    }, true);
    terminal.addEventListener('contextmenu', event => {
      if (!captures(event)) return;
      event.preventDefault(); event.stopImmediatePropagation(); requestPaste();
    }, true);
    return {copySelection, reset};
  }
  Object.assign((browser as Window & {DeckLabTerminalView: object}).DeckLabTerminalView, {mountClipboard});
  return {mountClipboard};
})(window);
