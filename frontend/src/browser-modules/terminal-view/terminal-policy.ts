import type {EscapeIdentifier, View} from './model';

interface PolicyOptions {
  isCurrent(ctx: View): boolean;
  keyboardEnabled(): boolean;
  send(data: string, ctx: View, slow: boolean, paste: boolean): void;
  copyText(text: string, silent: boolean): unknown;
  copySelection(ctx: View): unknown;
}

export function install(ctx: View, options: PolicyOptions) {
  var pasting = false;
  function suppressReply() {
    // The collector owns protocol replies for every shared live session.
    // Browsers retain keyboard/mouse input, never answer historical queries.
    return true;
  }
  function guardCsi(id: EscapeIdentifier, queries?: number[]) {
    ctx.term.parser.registerCsiHandler(id, function (params) {
      return suppressReply() && (!queries || typeof params[0] === 'number' && queries.indexOf(params[0]) !== -1);
    });
  }
  guardCsi({ final: 'n' }, [5, 6]);
  guardCsi({ prefix: '?', final: 'n' }, [6]);
  ['H', 'f'].forEach(function (final) {
    ctx.term.parser.registerCsiHandler({final: final}, function (params) {
      // systemd probes size by jumping to INT16_MAX-1 before requesting CPR.
      // With replies suppressed it cannot restore the original cursor, so
      // suppress that probe move too. Ordinary menu/application CUP remains.
      return !ctx.screenManaged && suppressReply() && params.length === 2
        && params[0] === 32766 && params[1] === 32766;
    });
  });
  ['', '>', '='].forEach(function (prefix) { guardCsi({ prefix: prefix, final: 'c' }); });
  ['', '?'].forEach(function (prefix) {
    guardCsi({prefix: prefix, intermediates: '$', final: 'p'});
  });
  guardCsi({ final: 't' }, [14, 16, 18, 20, 21]);
  [4, 10, 11, 12].forEach(function (id) {
    ctx.term.parser.registerOscHandler(id, function (data) {
      return suppressReply() && data.indexOf('?') !== -1;
    });
  });
  ['$', '+'].forEach(function (intermediates) {
    ctx.term.parser.registerDcsHandler({ intermediates: intermediates, final: 'q' }, suppressReply);
  });
  ctx.term.onData(function (data) {
    if (!options.isCurrent(ctx) || (!pasting && !options.keyboardEnabled())) return;
    options.send(data, ctx, false, pasting);
  });
  // Search highlights also emit selection changes. Only copy a selection
  // made in the terminal while the user still has that terminal focused.
  const terminalFocused = () => document.hasFocus() && document.activeElement?.closest('#d-term');
  ctx.term.onSelectionChange(function () {
    if (!options.isCurrent(ctx)) return;
    clearTimeout(ctx.selTimer);
    var selection = ctx.term.getSelection();
    if (!selection) { ctx.lastSel = ''; return; }
    if (selection === ctx.lastSel || !terminalFocused()) return;
    ctx.selTimer = setTimeout(function () {
      if (!options.isCurrent(ctx) || !terminalFocused()) return;
      ctx.lastSel = selection;
      options.copyText(selection, true);
      // Removing the temporary copy field can leave focus on the body.
      if (document.activeElement === document.body && document.hasFocus()) ctx.term.focus();
    }, 200);
  });
  ctx.term.attachCustomKeyEventHandler(function (event) {
    // Some IMEs confirm with Enter (13), not Process (229). Let the browser
    // finish the composition before xterm sends the committed text.
    if (!options.isCurrent(ctx) || event.isComposing) return false;
    if (event.type !== 'keydown') return true;
    if (event.ctrlKey && event.code === 'KeyV') return false;
    if (event.ctrlKey && event.shiftKey && event.code === 'KeyC') {
      options.copySelection(ctx);
      return false;
    }
    return true;
  });
  return function paste(text: string) {
    // xterm normalizes line endings and honors the remote application's
    // bracketed paste mode. Its onData callback is synchronous for paste.
    pasting = true;
    try { ctx.term.paste(text); }
    finally { pasting = false; }
  };
}
