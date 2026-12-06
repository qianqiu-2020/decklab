interface Window {
  preact: typeof import('preact');
  DeckLabBootCompare?: ReturnType<typeof import('./browser-modules/boot-compare/controller').createBootComparison>;
  DeckLabFlashEvidence: typeof import('./browser-modules/flashing/evidence').flashEvidence;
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
  };
  DeckLabI18n: {
    readonly locale: DeckLabLocale;
    translate(value: string): string;
    setLocale(locale: string): void;
    setDefaultLocale(locale?: string): void;
  };
  DeckLabPageShareOrigin?: () => string;
  DeckLabDeviceOverview: import('./browser-modules/device-directory/overview').DeviceOverviewView;
  DeckLabDeviceCard: import('./browser-modules/device-directory/card').DeviceCardView;
  DeckLabTaskRecovery: typeof import('./browser-modules/tasks/recovery');
  DeckLabShellHighlight: {
    render(node: HTMLElement, text: string, query?: string): void;
    terminalRanges(line: TerminalTextLine, columns: number): TerminalColorRange[];
  };
}

type DeckLabLocale = 'zh-CN' | 'en';
type DeviceUsageKey = 1 | 2 | 3 | string;
type DeviceUsageNumber = number | null | undefined;
type DeviceUsagePoint = [time: number, cpu?: DeviceUsageNumber, memory?: DeviceUsageNumber,
  disk?: DeviceUsageNumber, cores?: Record<string, DeviceUsageNumber> | null];
type DeviceUsageMetric = [label: string, capacity: string, key: DeviceUsageKey,
  percent?: DeviceUsageNumber, separatePercent?: boolean];
interface DeviceUsageResource {used_kib?: number; total_kib?: number; percent?: DeviceUsageNumber}
interface DeviceUsage {
  sampled_at?: number;
  source?: string;
  cpu?: DeviceUsageNumber;
  cpu_cores?: {used?: DeviceUsageNumber; total: number; models?: {
    name: string; count: number; used?: DeviceUsageNumber; percent?: DeviceUsageNumber;
  }[]};
  memory?: DeviceUsageResource;
  disk?: DeviceUsageResource;
  trend?: DeviceUsagePoint[];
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

interface TerminalInputLease {
  id?: string;
  actor?: string;
  client_id?: string;
  scope?: string;
  serial?: string;
  generation?: number;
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
