// Map apt's reserved bottom row to the viewer, without changing captured bytes
// or rewriting ordinary firmware/shell cursor movements. State belongs to a view.
(function (browser: Window) {
  'use strict';
  interface DecoderOptions {
    rows(): number;
    sourceRows?(): number;
    canonical?: boolean;
    onStart?(): void;
  }
  interface DecoderState {
    pending: string;
    candidate: string[];
    sourceRows: number;
    knownRows: number;
    targetRows: number;
    opaque: boolean;
    opaqueEscape: boolean;
  }
  function create(options: DecoderOptions) {
    let pending = '';
    let candidate: string[] = [];
    let sourceRows = 0, knownRows = 0, targetRows = 0;
    let opaque = false, opaqueEscape = false;
    function rewrite(raw: string) {
      pending += raw;
      if (!sourceRows && !knownRows && options.sourceRows) knownRows = options.sourceRows() || 0;
      var output = '';
      if (!options.canonical && sourceRows && !opaque && targetRows !== options.rows()) {
        targetRows = options.rows();
        output += '\x1b7\x1b[0;' + (targetRows - 1) + 'r\x1b8';
      }
      function flush() { output += candidate.join(''); candidate = []; }
      function control(token: string) {
        if (token === '\x1b7') { flush(); candidate = [token]; return; }
        if (candidate.length === 1 && /^\x1b\[0;[0-9]{1,3}r$/.test(token)) {
          candidate.push(token); return;
        }
        if (candidate.length === 2 && token === '\x1b8') { candidate.push(token); return; }
        if (candidate.length === 3 && token === '\x1b[1A') {
          var bottom = Number(candidate[1].slice(4, -1));
          if (bottom >= 2 && bottom <= 199) {
            var ending = sourceRows ? bottom === sourceRows : options.canonical && knownRows && bottom === knownRows;
            if (!ending) {
              sourceRows = bottom + 1; knownRows = sourceRows;
              if (!options.canonical && options.onStart) options.onStart();
            }
            if (options.canonical) {
              output += (ending ? '' : '\x1b[>' + sourceRows + 'z') + candidate.join('') + token;
              if (ending) sourceRows = 0;
              candidate = []; return;
            }
            targetRows = options.rows();
            output += '\x1b7\x1b[0;' + (options.rows() - (ending ? 0 : 1)) + 'r\x1b8\x1b[1A';
            if (ending) sourceRows = 0;
            candidate = []; return;
          }
        }
        flush();
        var geometry = /^\x1b\[8;([0-9]{1,3});[0-9]{1,3}t$/.exec(token);
        if (geometry) knownRows = Number(geometry[1]);
        var position = /^\x1b\[([0-9]{1,3});0f$/.exec(token);
        if (!options.canonical && sourceRows && position && Number(position[1]) === sourceRows) {
          output += '\x1b[' + options.rows() + ';0f';
        } else {
          output += token;
          if (token === '\x1b[r' || token === '\x1bc') { sourceRows = 0; if (token === '\x1bc') knownRows = 0; }
        }
      }
      while (pending) {
        // Never interpret cursor-looking text inside OSC/DCS control strings.
        if (opaque) {
          var ch = pending[0]; pending = pending.slice(1); output += ch;
          if (ch === '\x07' || (opaqueEscape && ch === '\\')) opaque = false;
          opaqueEscape = ch === '\x1b';
          continue;
        }
        var escape = pending.indexOf('\x1b');
        if (escape !== 0) {
          flush();
          var end = escape < 0 ? pending.length : escape;
          output += pending.slice(0, end); pending = pending.slice(end);
          continue;
        }
        if (pending.length === 1) break;
        if (']P^_X'.indexOf(pending[1]) >= 0) {
          flush(); output += pending.slice(0, 2); pending = pending.slice(2);
          opaque = true; opaqueEscape = false; continue;
        }
        var match = /^\x1b\[[0-?]*[ -/]*[@-~]/.exec(pending);
        if (pending[1] === '[' && !match) {
          if (/^\x1b\[[0-?]*[ -/]*$/.test(pending) && pending.length < 128) break;
          flush(); output += pending[0]; pending = pending.slice(1); continue;
        }
        var token = match ? match[0] : pending.slice(0, 2);
        pending = pending.slice(token.length); control(token);
      }
      return output;
    }
    return { rewrite: rewrite, active: function () { return !!sourceRows; },
      snapshot: function (): DecoderState { return {pending: pending, candidate: candidate.slice(), sourceRows: sourceRows,
        knownRows: knownRows, targetRows: targetRows, opaque: opaque, opaqueEscape: opaqueEscape}; },
      restore: function (state: DecoderState) {
        pending = state.pending; candidate = state.candidate.slice(); sourceRows = state.sourceRows;
        knownRows = state.knownRows; targetRows = state.targetRows;
        opaque = state.opaque; opaqueEscape = state.opaqueEscape;
      }
    };
  }
  const global = browser as Window & {DeckLabSerialProgress: {create: typeof create}};
  global.DeckLabSerialProgress = {create};
})(window);
