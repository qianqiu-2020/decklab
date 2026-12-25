import type {View, Xterm} from './model';

// Only used on raw UART fallback. Managed terminals already receive the
// retained frame in their shared worker snapshot.
function style(cell: TerminalTextCell) {
  const codes = [0];
  if (cell.isBold()) codes.push(1);
  if (cell.isInverse()) codes.push(7);
  function color(code: number, value: number, rgb: boolean) {
    if (rgb) codes.push(code, 2, value >> 16 & 255, value >> 8 & 255, value & 255);
    else codes.push(code, 5, value);
  }
  if (!cell.isFgDefault()) color(38, cell.getFgColor(), cell.isFgRGB());
  if (!cell.isBgDefault()) color(48, cell.getBgColor(), cell.isBgRGB());
  return '\x1b[' + codes.join(';') + 'm';
}

export function hasGrubTitle(term: Xterm) {
  const buffer = term.buffer.active;
  for (let row = 0; row < Math.min(4, term.rows); row++) {
    const line = buffer.getLine(buffer.baseY + row)?.translateToString(true);
    if (line && /^\s*GNU GRUB(?:\s|$)/.test(line)) return true;
  }
  return false;
}

// Read the final cells, never the escape sequences used to draw the menu.
// Editors and prompts with the same title have no selected boot entry.
export function grubFrame(term: Xterm, prefix = ''): string {
  if (!hasGrubTitle(term)) return '';
  const buffer = term.buffer.active;
  let selected = false, lastRow = -1;
  for (let row = 0; row < term.rows; row++) {
    const line = buffer.getLine(buffer.baseY + row)?.translateToString(true) || '';
    if (row === buffer.cursorY && prefix && line.startsWith(prefix)) break;
    if (/^\s*[|│┃]?\s*\*\s*[^\s*]/.test(line)) selected = true;
    if (line.trim()) lastRow = row;
  }
  if (!selected) return '';
  let frame = '';
  for (let row = 0; row <= lastRow; row++) {
    const line = buffer.getLine(buffer.baseY + row);
    if (!line) return '';
    // Keep the colored blanks around the title and instructions too.
    let end = term.cols, last = '';
    while (end > 0) {
      const cell = line.getCell(end - 1);
      if (cell && (cell.getChars() || !cell.isBgDefault())) break;
      end--;
    }
    for (let col = 0; col < end; col++) {
      const cell = line.getCell(col);
      if (!cell || !cell.getWidth()) continue;
      const chars = cell.getChars() || ' ';
      if (/[\x00-\x1f\x7f-\x9f]/.test(chars)) return '';
      const current = style(cell);
      if (current !== last) frame += current;
      last = current;
      frame += cell.isInvisible() ? ' ' : chars;
    }
    frame += '\x1b[0m\r\n';
    if (frame.length > 65536) return '';
  }
  return frame;
}

export function grubHistory(ctx: View, prefix: string): string {
  const visible = grubFrame(ctx.term, prefix);
  if (visible || !ctx.bootScan.grubMenu) return visible;
  let history = ctx.bootScan.grubMenu;
  const buffer = ctx.term.buffer.active;
  for (let row = 0; row <= buffer.cursorY; row++) {
    const line = buffer.getLine(buffer.baseY + row)?.translateToString(true);
    if (line && /^\s*(Booting|Loading) /.test(line) && !/[\x00-\x1f\x7f-\x9f]/.test(line)) history += line + '\r\n';
  }
  return history;
}
