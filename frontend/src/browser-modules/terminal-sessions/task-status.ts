function mount(host: HTMLElement) {
  const {h} = window.preact;
  const show = window.DeckLabUI.showTerminalStatus;
  return (message: string, details?: () => void, recover?: () => void) => {
    if (!details && !recover) {
      show(message, host);
      return;
    }
    function action(key: string, label: string, callback: () => void) {
      return h('button', {key, type:'button', onClick:() => {
        if (current()) callback();
      }}, label);
    }
    const current = show(h('span', null, message,
      details ? action('details', '任务详情', details) : null,
      recover ? action('recover', '重启 ADB 服务并重连', recover) : null,
    ), host);
  };
}

export {mount};
