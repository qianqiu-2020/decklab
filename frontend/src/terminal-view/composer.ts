// Keep line composition and raw shortcut buttons on the established terminal input path.
(function (browser: Window) {
  'use strict';

  const {h, render, Fragment} = browser.preact;
  type InputKey = import('preact').TargetedKeyboardEvent<HTMLInputElement>;

  function mountComposer(host: HTMLElement, send: (text: string) => void) {
    let input: HTMLInputElement | null = null;
    let disabled: boolean | undefined, composing = false;

    function attach(element: HTMLInputElement | null) { input = element; }
    function clear() {
      if (input) input.value = '';
      composing = false;
    }
    function submit() {
      if (!input?.value || input.disabled) return;
      send(input.value + '\r');
      clear();
    }
    function keydown(event: InputKey) {
      if (event.key !== 'Enter' || composing || event.isComposing || event.keyCode === 229) return;
      event.preventDefault();
      submit();
    }
    function setReadonly(next: boolean) {
      if (next === disabled) return;
      disabled = next;
      render(h(Fragment, null,
        h('input', {id:'d-in', ref:attach, type:'text', 'aria-label':'终端整行输入',
          placeholder:'或在此整行输入后回车', autoComplete:'off', spellcheck:false, disabled,
          oncompositionstart:() => { composing = true; }, oncompositionend:() => { composing = false; },
          onKeyDown:keydown}),
        h('button', {id:'b-send', class:'pri', type:'button', disabled, onClick:submit}, '发送'),
        h('button', {id:'b-cr', type:'button', disabled, title:'只发一个回车（唤醒板子 / 看是否还活着）',
          onClick:() => send('\r')}, '↵'),
        h('button', {id:'b-ctrlc', type:'button', disabled, title:'发送 Ctrl-C',
          onClick:() => send('\x03')}, 'Ctrl-C')), host);
    }
    setReadonly(false);
    return {setReadonly, clear};
  }
  Object.assign(browser, {DeckLabTerminalComposer:{mount:mountComposer}});
})(window);
