// Color the displayed shell text without modifying the stream or what copying returns.
(function (global: Window) {
  'use strict';

  var colors = {time:'#9AAFC7', prompt:'#8ACCF8', command:'#7BE0C3', flag:'#A9C9FF',
    string:'#FFD293', variable:'#D7B3FF', operator:'#F3ABDC', comment:'#A0B49F',
    error:'#FFAAA6', warning:'#FFD082', info:'#ACDDF2'};

  var timePrefix = /^(?:\d{4}-\d\d-\d\d[ T]\d\d:\d\d:\d\d(?:[.,]\d+)?(?=\s)|\[\s*\d+\.\d+\]|\d\d-\d\d\s+\d\d:\d\d:\d\d\.\d+(?=\s))/;
  var promptPrefix = /^(?:[\w.-]+@[^\s]+[#$%]|[\w.-]+:[^\s]*[ \t]?[#$]|[~/.][\w./~-]*[ \t]?[#$]|\$|#|=>)(?=[ \t]|$)/;
  var levelPrefix = /^(?:[\w.-]+(?:\[\d+\])?:\s+)?(\[?(?:EMERGENCY|CRITICAL|FATAL|ERROR|ERR|WARN(?:ING)?|NOTICE|INFO|DEBUG|TRACE)\]?)(?=[:\s]|$)/i;
  var faultPrefix = /^(?:kernel panic|segmentation fault|unable to handle kernel paging request|permission denied|command not found)\b/i;
  var shellWords = /'(?:[^']*)(?:'|$)|"(?:\\.|[^"\\])*(?:"|$)|\x60(?:\\.|[^\x60\\])*(?:\x60|$)|#[^\r\n]*|&&|\|\||[|;&<>]|(?:\\.|[^\s"'\x60|;&<>])+/g;

  type Color = keyof typeof colors;
  interface Token {
    start: number;
    end: number;
    kind: Color;
  }

  function tokenize(text: string) {
    var source = text.slice(0, 8192), tokens: Token[] = [], offset = 0, match;
    function add(start: number, length: number, kind: Color) {
      tokens.push({start:start, end:start + length, kind:kind});
    }
    while ((match = timePrefix.exec(source.slice(offset)))) {
      add(offset, match[0].length, 'time');
      offset += match[0].length;
      while (source[offset] === ' ' || source[offset] === '\t') offset++;
    }
    var content = source.slice(offset);
    var prompt = promptPrefix.exec(content);
    if (prompt) {
      add(offset, prompt[0].length, 'prompt');
      offset += prompt[0].length;
      var command = true;
      for (var word of source.slice(offset).matchAll(shellWords)) {
        var value = word[0], at = offset + word.index, kind: Color | '' = '';
        if (/^[|;&<>]/.test(value)) {
          kind = 'operator';
          if (/^[|;&]/.test(value)) command = true;
        } else if (value.startsWith('#')) {
          kind = 'comment';
        } else if (/^['"\x60]/.test(value)) {
          kind = 'string';
        } else if (/^\$|^[A-Za-z_]\w*=/.test(value)) {
          kind = 'variable';
        } else if (/^--?[\w?]/.test(value)) {
          kind = 'flag';
        } else if (command) {
          kind = 'command';
          command = ['sudo', 'env', 'command', 'exec'].includes(value);
        }
        if (kind) add(at, value.length, kind);
      }
      return tokens;
    }
    var android = /^\d+\s+\d+\s+([VDIWEFA])\s+[^:]+:/.exec(content);
    if (android) {
      var priority: Color = /[EFA]/.test(android[1]) ? 'error' : android[1] === 'W' ? 'warning' : 'info';
      add(offset + android[0].indexOf(android[1]), 1, priority);
    } else if ((match = levelPrefix.exec(content))) {
      var level = match[1].replace(/[\[\]]/g, '').toUpperCase();
      add(offset + match[0].lastIndexOf(match[1]), match[1].length,
        /^(?:EMERGENCY|CRITICAL|FATAL|ERR)/.test(level) ? 'error' : /^WARN/.test(level) ? 'warning' : 'info');
    } else if ((match = faultPrefix.exec(content))) {
      add(offset, match[0].length, 'error');
    }
    return tokens;
  }

  function render(node: HTMLElement, text: string, query = '') {
    var tokens = tokenize(text);
    var hits = query ? Array.from(text.matchAll(new RegExp(query.replace(/[.*+?^\${}()|[\]\\]/g, '\\$&'), 'giu'))) : [];
    if (!tokens.length && !hits.length) {
      node.textContent = text;
      return;
    }
    var cursor = 0, hitIndex = 0;
    function append(start: number, end: number, kind?: Color) {
      while (start < end) {
        while (hits[hitIndex] && hits[hitIndex].index + hits[hitIndex][0].length <= start) hitIndex++;
        var hit = hits[hitIndex];
        var selected = hit && hit.index <= start;
        var next = hit ? Math.min(end, selected ? hit.index + hit[0].length : hit.index) : end;
        var value = text.slice(start, next);
        if (selected || kind) {
          var span = document.createElement(selected ? 'mark' : 'span');
          span.className = selected ? 'shell-search-hit' : 'shell-token shell-token-' + kind;
          span.textContent = value;
          node.appendChild(span);
        } else node.appendChild(document.createTextNode(value));
        start = next;
      }
    }
    tokens.forEach(function (token) {
      append(cursor, token.start);
      append(token.start, token.end, token.kind);
      cursor = token.end;
    });
    append(cursor, text.length);
  }

  function terminalRanges(line: TerminalTextLine, cols: number) {
    var tokens = tokenize(line.translateToString(true));
    var ranges: TerminalColorRange[] = [], tokenIndex = 0, offset = 0;
    for (var column = 0; column < cols && tokenIndex < tokens.length; column++) {
      var cell = line.getCell(column);
      if (!cell) break;
      var width = cell.getWidth();
      if (!width) continue;
      var size = cell.getChars().length || 1;
      while (tokenIndex < tokens.length && tokens[tokenIndex].end <= offset) tokenIndex++;
      var token = tokens[tokenIndex];
      if (token && token.start <= offset && cell.isFgDefault() && cell.isBgDefault()) {
        var last = ranges[ranges.length - 1];
        if (last && last.color === colors[token.kind] && last.x + last.width === column) last.width += width;
        else ranges.push({x:column, width:width, color:colors[token.kind]});
      }
      offset += size;
    }
    return ranges;
  }

  global.DeckLabShellHighlight = {render:render, terminalRanges:terminalRanges};
})(window);
