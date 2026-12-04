// Keep line composition and raw shortcut buttons on the established terminal input path.
(function (browser: Window) {
  'use strict';

  const {h, render, Fragment} = browser.preact;
  type InputKey = import('preact').TargetedKeyboardEvent<HTMLInputElement>;
  type InputEdit = import('preact').TargetedEvent<HTMLInputElement>;

  function mountComposer(host: HTMLElement, send: (text: string) => void) {
    let input: HTMLInputElement | null = null;
    let draft = '', disabled = true, composing = false;

    function attach(element: HTMLInputElement | null) { input = element; }
    function clear() {
      draft = '';
      composing = false;
      paint();
    }
    function stage(command: string, replace = false) {
      if (!input || disabled || composing) return 'readonly';
      // Match a native single-line input when restoring a stored command.
      const line = command.replace(/[\r\n]/g, '');
      if (!replace && draft && draft !== line) return 'occupied';
      draft = line;
      paint();
      input?.focus();
      return 'staged';
    }
    function submit() {
      if (!input || disabled || composing) return;
      // The displayed value must match the editable draft before a send.
      if (input.value !== draft) { paint(); return; }
      if (!draft) return;
      const text = draft;
      clear();
      send(text + '\r');
    }
    function keydown(event: InputKey) {
      if (event.key !== 'Enter' || composing || event.isComposing || event.keyCode === 229) return;
      event.preventDefault();
      submit();
    }
    function setReadonly(next: boolean) {
      if (next === disabled) return;
      disabled = next;
      if (next) composing = false;
      paint();
    }
    function paint() {
      render(h(Fragment, null,
        h('input', {id:'d-in', ref:attach, type:'text', value:draft, 'aria-label':'终端整行输入',
          placeholder:'或在此整行输入后回车', autoComplete:'off', spellcheck:false, disabled,
          onInput:(event: InputEdit) => { if (!disabled) draft = event.currentTarget.value; },
          oncompositionstart:() => { composing = true; }, oncompositionend:() => { composing = false; },
          onKeyDown:keydown}),
        h('button', {id:'b-send', class:'pri', type:'button', disabled, onClick:submit}, '发送'),
        h('button', {id:'b-cr', type:'button', disabled, title:'只发一个回车（唤醒板子 / 看是否还活着）',
          onClick:() => send('\r')}, '↵'),
        h('button', {id:'b-ctrlc', type:'button', disabled, title:'发送 Ctrl-C',
          onClick:() => send('\x03')}, 'Ctrl-C')), host);
    }
    paint();
    return {setReadonly, clear, stage};
  }
  Object.assign(browser, {DeckLabTerminalComposer:{mount:mountComposer}});
})(window);
