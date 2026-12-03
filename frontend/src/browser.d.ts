interface Window {
  preact: typeof import('preact');
  DeckLabUI: {byId: (id: string) => HTMLElement; fetch: typeof fetch; formatBytes: (bytes: number) => string};
  DeckLabI18n: {translate: (value: string) => string};
  DeckLabPageShareOrigin?: () => string;
  DeckLabShellHighlight: {
    render(node: HTMLElement, text: string, query?: string): void;
    terminalRanges(line: TerminalTextLine, columns: number): TerminalColorRange[];
  };
}

interface TerminalTextCell {
  getWidth(): number;
  getChars(): string;
  isFgDefault(): boolean;
  isBgDefault(): boolean;
}

interface TerminalTextLine {
  translateToString(trimRight: boolean): string;
  getCell(column: number): TerminalTextCell | undefined;
}

interface TerminalColorRange {
  x: number;
  width: number;
  color: string;
}
