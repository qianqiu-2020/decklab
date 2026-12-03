(function (global) {
  'use strict';
  // Per-page identity: duplicated tabs and separate browsers must not share an input reservation.
  var clientId;
  if (global.crypto && global.crypto.getRandomValues) {
    var random = new Uint8Array(16);
    global.crypto.getRandomValues(random);
    clientId = Array.from(random, function (value) { return value.toString(16).padStart(2, '0'); }).join('');
  } else clientId = Date.now().toString(36) + '-' + Math.random().toString(36).slice(2);
  function clientFetch(url, options) {
    if (options && options.method === 'POST' && typeof options.body === 'string') {
      try {
        var payload = JSON.parse(options.body);
        if (payload && typeof payload === 'object' && !Array.isArray(payload)) {
          payload.client_id = clientId;
          options = Object.assign({}, options, { body: JSON.stringify(payload) });
        }
      } catch (_) { /* Preserve the original request if it is not JSON. */ }
    }
    return global.fetch(url, options);
  }
  var markdownRequest;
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
  function byId(id) { return document.getElementById(id); }
  function formatBytes(n) {
    if (n == null) return '—';
    var units = ['B', 'KB', 'MB', 'GB'], index = 0;
    while (n >= 1024 && index < units.length - 1) { n /= 1024; index++; }
    return (index === 0 ? n : n.toFixed(1)) + ' ' + units[index];
  }
  function age(ts) {
    if (!ts) return '从未';
    var seconds = Math.max(0, Date.now() / 1000 - ts);
    if (seconds < 60) return Math.floor(seconds) + ' 秒前';
    if (seconds < 3600) return Math.floor(seconds / 60) + ' 分钟前';
    return Math.floor(seconds / 3600) + ' 小时前';
  }
  function copyText(text, silent, container) {
    if (container) {
      // Copy the supplied text without moving focus off the remote canvas.
      var handled = false;
      function copy(event) {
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
      byId('d-status').textContent = ok ? (' 已复制 ' + text.length + ' 字符') : ' 复制失败（浏览器限制）';
    }
    return ok;
  }
  // Native popovers own Escape, focus and outside-click dismissal; top-layer
  // menus stay usable inside the scrolling header and terminal toolbars.
  var menuDocument = global.document;
  if (menuDocument && menuDocument.querySelectorAll) {
    menuDocument.querySelectorAll('.action-menu[popover]').forEach(function (menu) {
      var trigger = menuDocument.querySelector('[popovertarget="' + menu.id + '"]');
      function position() {
        var open = menu.matches(':popover-open');
        trigger.setAttribute('aria-expanded', String(open));
        if (!open) return;
        var rect = trigger.getBoundingClientRect();
        var width = menu.offsetWidth, height = menu.offsetHeight;
        menu.style.left = Math.max(8, Math.min(rect.right - width, global.innerWidth - width - 8)) + 'px';
        menu.style.top = (rect.bottom + height + 8 <= global.innerHeight ? rect.bottom + 4
          : Math.max(8, rect.top - height - 4)) + 'px';
      }
      menu.addEventListener('toggle', position);
      global.addEventListener('resize', position);
      menu.addEventListener('click', function (event) {
        if (event.target.closest('button') && menu.matches(':popover-open')) menu.hidePopover();
      });
    });
  }
  global.DeckLabUI = { byId: byId, formatBytes: formatBytes, age: age, copyText: copyText,
                      fetch: clientFetch, clientId: clientId, loadMarkdown: loadMarkdown };
})(window);
