/* Controls attached to a single terminal connection's task status. */
const deckLabTerminalTaskStatus = (function (global: Window) {
  'use strict';

  function mount(host: HTMLElement) {
    const {h, Fragment, render} = global.preact;
    const container = (host.ownerDocument || global.document).createElement('span');
    return (message: string, details?: () => void, recover?: () => void) => {
      if (!details && !recover) {
        render(null, container);
        host.textContent = message;
        return;
      }
      // Plain connection, archive and clipboard notices can still replace the whole status.
      if (container.parentNode !== host) {
        host.textContent = '';
        host.appendChild(container);
      }
      function action(key: string, label: string, callback: () => void) {
        return h('button', {key, type:'button', onClick:(event: MouseEvent) => {
          if (container.parentNode === host && (event.currentTarget as HTMLElement)?.parentNode === container) callback();
        }}, label);
      }
      render(h(Fragment, null, message,
        details ? action('details', '任务详情', details) : null,
        recover ? action('recover', '重启 ADB 服务并重连', recover) : null,
      ), container);
    };
  }

  const registered = {mount};
  Object.assign(global, {DeckLabTerminalTaskStatus:registered});
  return registered;
})(window);
