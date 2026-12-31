interface Window {
  preact: typeof import('preact');
  DeckLabUI: {
    byId(id: string): HTMLElement;
    fetch: typeof fetch;
    formatBytes(bytes: number | null | undefined): string;
    age(timestamp?: number | null): string;
    copyText(text: string, silent?: boolean, container?: HTMLElement | null): boolean;
    showTerminalStatus(content: string | import('preact').VNode, host?: HTMLElement): () => boolean;
    clientId: string;
    loadMarkdown?: () => Promise<boolean>;
    positionActionMenu?(menu: HTMLElement): void;
    hideActionMenu?(menu: HTMLElement | null): void;
  };
  DeckLabI18n: {
    readonly locale: DeckLabLocale;
    translate(value: string): string;
    setLocale(locale: string): void;
    setDefaultLocale(locale?: string): void;
  };
}

type DeckLabLocale = 'zh-CN' | 'en';

interface TerminalTextCell {
  getWidth(): number;
  getChars(): string;
  isFgDefault(): boolean;
  isBgDefault(): boolean;
  isBold(): number;
  isInverse(): number;
  isInvisible(): number;
  isFgRGB(): boolean;
  isBgRGB(): boolean;
  getFgColor(): number;
  getBgColor(): number;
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

type CommandChannel = 'serial' | 'adb' | 'ssh';
type ChannelOwners = Partial<Record<CommandChannel, TerminalInputLease[]>>;
interface TerminalInputLease {
  id?: string;
  actor?: string;
  client_id?: string;
  scope?: string;
  channel?: CommandChannel;
  session_name?: string;
  connection_id?: string;
  serial?: string;
  generation?: number;
  expires?: number;
  state?: string;
  return_controller?: TerminalInputLease;
}

interface TerminalCommandEntry {row: number; column: number; prompt: string; command: string}
interface TerminalDecoration {isDisposed: boolean; dispose(): void; line?: number; highlightRow?: number}
interface TerminalMarker extends TerminalDecoration {line: number}
interface TerminalDecorationOptions {marker: TerminalMarker; x: number; width: number; foregroundColor: string}

interface FlashStageProgress {
  active?: boolean; updated: number; state?: string; sample_count?: number;
  stages?: {phase: string; state: string; elapsed_seconds?: number; estimated_seconds?: number}[];
}

interface FlashWorkspaceTask {
  id: string;
  state: string;
  kind?: string;
  progress?: {phase?: string; total?: number};
  flash?: {operation?: string; written_bytes?: number};
  result?: {written_bytes?: number; payload_bytes?: number};
}
interface FlashWorkspaceProgress {
  stage: 'setup' | 'review' | 'run';
  flow: 'normal' | 'fast' | 'ram';
  task: FlashWorkspaceTask | null;
  preview: FlashWorkspaceTask | null;
  active: boolean;
  selecting: boolean;
  reading: boolean;
  readEnded: boolean;
  preparingReview: boolean;
  previewVisible: boolean;
  reviewVisible: boolean;
  builtinLayout: boolean;
}
