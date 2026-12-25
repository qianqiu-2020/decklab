// The legacy UART stream has no timestamps or server-side boot IDs. Track only
// forward transitions in this view. A repeated or earlier loader starts over.
type Stage = 'rom' | 'spl' | 'uboot' | 'linux';
export interface BootScan {
  stage?: Stage;
  prefix: string | null;
  grubMenu?: string;
}
export interface BootPart {
  raw: string;
  start?: 'reset' | 'advance';
  kernel: boolean;
  shown: string;
}

function marker(line: string): Stage | undefined {
  if (/^sys:[ \t]*0x[0-9a-f]/i.test(line)) return 'rom';
  if (/^U-Boot SPL \d{4}\.\d{2}/i.test(line)) return 'spl';
  if (/^U-Boot \d{4}\.\d{2}/i.test(line)) return 'uboot';
  if (/^(?:<\d+>)?(?:\[[ \t]*\d+(?:\.\d+)?\][ \t]*)?Linux version \d/.test(line)) return 'linux';
  if (/^(?:<\d+>)?\[[ \t]*\d+\.\d{6}\] /.test(line)) return 'linux';
}

// A possible banner is still visible UART output. Keep only a bounded copy
// of its line start for recognition. Null skips the rest of a known line.
export function splitBoot(scan: BootScan, raw: string, linuxConsole: boolean): BootPart[] {
  if (!raw) return [];
  const prefix = scan.prefix || '';
  const skip = scan.prefix === null;
  raw = prefix + raw;
  scan.prefix = '';
  const parts: BootPart[] = [];
  let from = prefix.length, shown = '', start: BootPart['start'];
  function emit(end: number) {
    if (end > from) parts.push({raw: raw.slice(from, end), start, shown, kernel: linuxConsole});
  }
  for (const match of raw.matchAll(/[^\r\n\x00]+/g)) {
    const index = match.index!;
    const line = match[0];
    const next = index || !skip ? marker(line) : undefined;
    if (index + line.length === raw.length) {
      scan.prefix = !next && (index || !skip) && line.length <= 96 && /^[sSuUL<\[]/.test(line) ? line : null;
    }
    if (!next) continue;
    const previous = scan.stage;
    const kernel = next === 'linux';
    scan.stage = next;
    if (kernel && linuxConsole) continue;
    const advance = kernel || previous === 'rom' && next !== 'rom'
      || previous === 'spl' && next === 'uboot';
    if (advance) emit(index);
    else parts.length = 0;
    shown = index ? '' : prefix;
    from = index + shown.length;
    start = advance ? 'advance' : 'reset';
    linuxConsole = kernel;
  }
  emit(raw.length);
  return parts;
}
