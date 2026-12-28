// Shared by the nonce-protected setup/sign-in forms and the bundled workbench.
// Only the desktop launcher opts into closing its *own* fresh tab.
export function desktopOpen(page, start) {
  const marked = window.location?.hash === '#decklab-open';
  if (marked) {
    try {
      history.replaceState(history.state, '', location.pathname + location.search);
    } catch {
      return start();
    }
  }
  if (window.top !== window || !window.BroadcastChannel) return start();

  const name = 'decklab:open:' + page;
  let channel, timer, ready, dismissNotice;
  let hiddenAt = document.hidden ? 0 : Infinity;
  let previousTitle;
  const id = Date.now() + '-' + Math.random();
  function join() {
    try {
      channel = new BroadcastChannel(name);
      channel.onmessage = event => receive(event.data);
      return true;
    } catch {
      return false;
    }
  }
  function begin() {
    clearTimeout(timer);
    timer = undefined;
    if (!ready) ready = start();
  }
  function receive(message) {
    if (typeof message?.open === 'string') {
      // Concurrent launches may miss the earlier broadcast. The later
      // contender asks again so that just one of the two can win.
      if (timer && id > message.open) {
        if (!message.recheck) channel.postMessage({open:id, recheck:true});
        return;
      }
      if (timer ? id === message.open : !ready?.()) return;
      try { window.focus(); } catch { /* The browser controls tab focus. */ }
      const background = !timer && Date.now() - hiddenAt > 1200;
      if (background && !previousTitle) {
        previousTitle = document.title;
        document.title = '● ' + previousTitle;
      }
      channel.postMessage({present:message.open, background});
      return;
    }
    if (!timer || message?.present !== id) return;
    clearTimeout(timer);
    timer = undefined;
    if (history.length !== 1 || navigator.userActivation?.hasBeenActive) return begin();
    dismissNotice = alreadyOpen(message.background, begin);
  }
  if (!join()) return start();
  document.addEventListener('visibilitychange', () => {
    hiddenAt = document.hidden ? Date.now() : Infinity;
    if (!document.hidden && previousTitle) {
      if (document.title === '● ' + previousTitle) document.title = previousTitle;
      previousTitle = undefined;
    }
  });
  window.addEventListener('pagehide', () => {
    clearTimeout(timer);
    timer = undefined;
    dismissNotice?.();
    channel.close();
  });
  window.addEventListener('pageshow', event => {
    if (event.persisted) {
      join();
      begin();
    }
  });
  if (marked && history.length === 1 && !window.opener &&
      performance.getEntriesByType('navigation')[0]?.type === 'navigate') {
    timer = setTimeout(begin, 250);
    channel.postMessage({open:id});
  } else {
    begin();
  }
}

// Closing a new tab usually reveals the last active one. When it was another
// site, briefly point out DeckLab. If closing is blocked, leave a usable choice
// instead of starting another workbench and opening a second terminal stream.
function alreadyOpen(background, begin) {
  function closeFresh() {
    if (history.length === 1 && !navigator.userActivation?.hasBeenActive) {
      try { window.close(); } catch { /* The notice stays available. */ }
    }
  }
  if (!background) {
    closeFresh();
    if (window.closed) return;
  }
  const dialog = document.createElement('dialog');
  if (!dialog.showModal) return begin();
  const en = document.documentElement.lang.startsWith('en');
  const title = document.createElement('strong');
  title.textContent = en ? 'DeckLab is already open' : 'DeckLab 已在另一个标签页打开';
  dialog.className = 'desktop-open-notice';
  dialog.ariaLabel = title.textContent;
  const text = document.createElement('p');
  text.textContent = background
    ? (en ? 'Switch to the tab marked ● DeckLab.' : '请切换到标有「● DeckLab」的标签页。')
    : (en ? 'Switch to your DeckLab tab to continue.' : '请切回原来的 DeckLab 标签页继续使用。');
  const button = document.createElement('button');
  button.textContent = en ? 'Open here too' : '仍在此页打开';
  dialog.style.cssText = 'padding:24px;border:1px solid var(--border,var(--line));border-radius:12px;background:var(--surface);color:var(--ink);max-width:min(90vw,400px)';
  dialog.append(title, text, button);
  document.body.append(dialog);
  dialog.showModal();
  const timer = background ? setTimeout(closeFresh, 2600) : undefined;
  function dismiss() {
    clearTimeout(timer);
    dialog.remove();
  }
  dialog.oncancel = event => event.preventDefault();
  button.onclick = () => { dismiss(); begin(); };
  return dismiss;
}
