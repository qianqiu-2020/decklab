(function (browser: Window) {
  'use strict';
  const global = browser as Window & {markdownit?: unknown};
  // Per-page identity: duplicated tabs and separate browsers must not share an input reservation.
  let clientId: string;
  if (global.crypto && global.crypto.getRandomValues) {
    var random = new Uint8Array(16);
    global.crypto.getRandomValues(random);
    clientId = Array.from(random, function (value) { return value.toString(16).padStart(2, '0'); }).join('');
  } else clientId = Date.now().toString(36) + '-' + Math.random().toString(36).slice(2);
  function clientFetch(url: RequestInfo | URL, options?: RequestInit) {
    if (options && options.method === 'POST' && typeof options.body === 'string') {
      const target = new URL(typeof url === 'object' && 'url' in url ? url.url : url, global.location.origin);
      if (target.origin === global.location.origin) {
        const headers = new Headers(options.headers);
        headers.set('X-DeckLab-Client-Id', clientId);
        options = {...options, headers};
      }
    }
    return global.fetch(url, options);
  }
  let markdownRequest: Promise<boolean> | null;
  function loadMarkdown() {
    if (typeof global.markdownit === 'function') return Promise.resolve(true);
    if (markdownRequest) return markdownRequest;
    markdownRequest = new Promise(function (resolve) {
      var script = document.createElement('script');
      script.src = '/vendor/markdown-it/markdown-it.min.js';
      function finish() {
        var ready = typeof global.markdownit === 'function';
        if (!ready) { markdownRequest = null; script.remove(); }
        resolve(ready);
      }
      script.onload = script.onerror = finish;
      document.head.appendChild(script);
    });
    return markdownRequest;
  }
  function byId(id: string) { return document.getElementById(id)!; }
  const terminalNotices = new WeakMap<HTMLElement, object>();
  function showTerminalStatus(content: string | import('preact').VNode, host = byId('d-status')) {
    // A later notice can reuse the same text node and show the same message.
    const notice = {};
    terminalNotices.set(host, notice);
    global.preact.render(content || null, host);
    const child = host.firstChild;
    return () => terminalNotices.get(host) === notice && host.firstChild === child;
  }
  function formatBytes(n: number | null | undefined) {
    if (n == null) return '—';
    var units = ['B', 'KB', 'MB', 'GB'], index = 0;
    while (n >= 1024 && index < units.length - 1) { n /= 1024; index++; }
    return (index === 0 ? n : n.toFixed(1)) + ' ' + units[index];
  }
  function age(ts?: number | null) {
    if (!ts) return '从未';
    var seconds = Math.max(0, Date.now() / 1000 - ts);
    if (seconds < 60) return Math.floor(seconds) + ' 秒前';
    if (seconds < 3600) return Math.floor(seconds / 60) + ' 分钟前';
    return Math.floor(seconds / 3600) + ' 小时前';
  }
  function copyText(text: string, silent?: boolean, container?: HTMLElement | null) {
    if (container) {
      // Copy the supplied text without moving focus off the remote canvas.
      var handled = false;
      function copy(event: ClipboardEvent) {
        if (!event.clipboardData) return;
        event.clipboardData.setData('text/plain', text);
        event.preventDefault(); handled = true;
      }
      document.addEventListener('copy', copy, true);
      try { if (document.execCommand('copy') && handled) return true; }
      catch (_) { /* Try a selectable field inside the fullscreen element. */ }
      finally { document.removeEventListener('copy', copy, true); }
    }
    var area = document.createElement('textarea');
    area.value = text;
    area.style.position = 'fixed'; area.style.opacity = '0';
    (container || document.body).appendChild(area);
    area.select();
    var ok = false;
    try { ok = document.execCommand('copy'); } catch (error) { ok = false; }
    area.remove();
    if (!silent) {
      showTerminalStatus(ok ? ' 已复制 ' + text.length + ' 字符' : ' 复制失败（浏览器限制）');
    }
    return ok;
  }
  const menuDocument = global.document;
  const actionMenu = '.action-menu[popover]';
  const nativeMenus = typeof HTMLElement !== 'undefined' && typeof HTMLElement.prototype.showPopover === 'function';
  const open = nativeMenus ? ':popover-open' : '[data-menu-open]';
  const menuTrigger = (menu: HTMLElement) => menuDocument.querySelector?.<HTMLElement>('[popovertarget="' + menu.id + '"]');
  function hideActionMenu(menu: HTMLElement | null) {
    if (!menu || menu.isConnected === false) return;
    if (typeof menu.hidePopover === 'function') menu.hidePopover();
    else if (menu.matches?.(open)) {
      menu.removeAttribute('data-menu-open');
      menuTrigger(menu)?.setAttribute('aria-expanded', 'false');
    }
  }
  function positionActionMenu(menu: HTMLElement) {
    const trigger = menuTrigger(menu);
    if (!trigger) return;
    const visible = menu.matches(open);
    trigger.setAttribute('aria-expanded', String(visible));
    if (!visible) return;

    const margin = 8, gap = 4;
    const viewport = global.visualViewport;
    const left = (viewport?.offsetLeft || 0) + margin, top = (viewport?.offsetTop || 0) + margin;
    const right = left + (viewport?.width ?? global.innerWidth) - 2 * margin;
    const bottom = top + (viewport?.height ?? global.innerHeight) - 2 * margin;
    const rect = trigger.getBoundingClientRect();
    menu.style.setProperty('--action-menu-width', Math.max(0, right - left) + 'px');
    const below = Math.max(top, rect.bottom + gap);
    const above = Math.min(bottom, rect.top - gap);
    const contentHeight = menu.scrollHeight + menu.offsetHeight - menu.clientHeight;
    const placeBelow = bottom - below >= contentHeight || bottom - below >= above - top;
    menu.style.maxHeight = Math.max(0, placeBelow ? bottom - below : above - top) + 'px';
    const width = menu.offsetWidth;
    menu.style.left = Math.max(left, Math.min(rect.right - width, right - width)) + 'px';
    menu.style.top = (placeBelow ? below : above - menu.offsetHeight) + 'px';
  }
  if (menuDocument && menuDocument.querySelectorAll) {
    // Workspaces can mount or replace the trigger and menu after this script.
    if (nativeMenus) {
      menuDocument.addEventListener('toggle', event => {
        const menu = event.target as HTMLElement | null;
        if (menu?.matches?.(actionMenu)) positionActionMenu(menu);
      }, true);
    } else {
      // A selector containing an unsupported :popover-open throws, even during startup.
      const current = () => menuDocument.querySelector?.<HTMLElement>(actionMenu + open);
      menuDocument.addEventListener('click', event => {
        const target = event.target as Element | null;
        const shown = current();
        if (shown?.contains(target)) return;
        if (shown) hideActionMenu(shown);
        const id = target?.closest?.('button[popovertarget]')?.getAttribute('popovertarget');
        const menu = id && menuDocument.getElementById(id);
        if (!menu || menu === shown || !menu.matches(actionMenu)) return;
        menu.setAttribute('data-menu-open', '');
        positionActionMenu(menu);
      }, true);
      menuDocument.addEventListener('keydown', event => {
        if (event.key !== 'Escape' || event.defaultPrevented) return;
        const shown = current();
        if (!shown) return;
        event.preventDefault();
        event.stopImmediatePropagation();
        hideActionMenu(shown);
        menuTrigger(shown)?.focus();
      }, true);
    }
    const positionOpenMenus = () => {
      menuDocument.querySelectorAll<HTMLElement>(actionMenu + open).forEach(positionActionMenu);
    };
    global.addEventListener('resize', positionOpenMenus);
    global.addEventListener('scroll', positionOpenMenus, {capture:true, passive:true});
    global.visualViewport?.addEventListener('resize', positionOpenMenus);
    global.visualViewport?.addEventListener('scroll', positionOpenMenus);
    menuDocument.querySelectorAll<HTMLElement>(actionMenu).forEach(menu => {
      menu.addEventListener('click', function (event) {
        if ((event.target as Element | null)?.closest?.('button')) hideActionMenu(menu);
      });
    });
  }
  global.DeckLabUI = { byId: byId, formatBytes: formatBytes, age: age, copyText: copyText, showTerminalStatus,
                      fetch: clientFetch, clientId: clientId, loadMarkdown: loadMarkdown, positionActionMenu, hideActionMenu };
})(window);
