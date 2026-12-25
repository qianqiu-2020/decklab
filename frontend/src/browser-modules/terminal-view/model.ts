import type {BootScan} from './serial-boot';
import type {createSerialProgress} from '../terminal-text/serial-progress';

type Kind = 'serial' | 'log' | 'ssh' | 'adb';
export type Mode = 'text' | 'shell' | 'firmware';
export interface Geometry {cols: number; rows: number}
interface Cell {width: number; height: number}
type Owner = TerminalInputLease;
interface Gap {from: number; to: number}
interface Board {
  registry_degraded?: boolean;
  serial?: string;
  connection_id?: string;
  by_path?: string;
  last_path?: string;
  input_owner?: Owner | null;
  channel_owners?: ChannelOwners;
}
interface Session {
  kind?: Kind;
  actor?: string;
  status?: string;
  payload?: Payload;
  terminal_state?: TerminalState;
}
interface TerminalState {
  managed?: boolean;
  internal_output?: boolean;
  revision?: number;
  phase?: Mode | 'application';
  geometry?: Geometry | null;
  needs_boot_viewport?: boolean;
  serial_configured?: boolean;
  serial_ready?: boolean;
  control_revision?: number;
  controller?: Owner | null;
  return_controller?: Owner | null;
  release_supported?: boolean;
  error?: string;
}
export interface Payload {
  registry_degraded?: boolean;
  key?: string;
  sid?: string;
  off?: number;
  dev?: string;
  ip?: string;
  alive?: boolean;
  input_owner?: Owner | null;
  terminal_state?: TerminalState;
  terminal_writable?: boolean;
  terminal_gap?: Gap;
  terminal_snapshot?: {data?: string; pending?: string; geometry?: Geometry};
  terminal_initial_geometry?: Geometry | null;
  terminal_geometry?: Geometry | null;
  data?: string;
  data_b64?: string;
  error?: string;
}
export interface ResizeReceipt {
  geometry?: Geometry;
  ok?: boolean;
  skipped?: boolean;
  pending?: boolean;
  code?: string;
  error?: string;
}
export interface SendReceipt {
  ok?: boolean;
  written?: number;
  commands_changed?: boolean;
  outcome?: string;
  blocking_task_id?: string;
  code?: string;
  error?: string;
  terminal_state?: TerminalState;
}
interface TerminalBuffer {
  length: number;
  type: 'normal' | 'alternate';
  baseY: number;
  cursorY: number;
  cursorX: number;
  viewportY: number;
  getLine(row: number): TerminalTextLine | undefined;
}
export interface TerminalOptions {
  convertEol: boolean;
  allowProposedApi: boolean;
  cursorBlink: boolean;
  fontFamily: string;
  fontSize: number;
  scrollback: number;
  letterSpacing?: number;
  lineHeight?: number;
  windowOptions: {setWinSizeChars: boolean};
  theme: {background: string; foreground: string; cursor: string; selectionBackground: string; selectionForeground: string};
}
// The bundled xterm/FitAddon stay the imperative byte, keyboard and canvas adapters.
export interface EscapeIdentifier {prefix?: string; intermediates?: string; final: string}
export interface Xterm {
  cols: number;
  rows: number;
  options: TerminalOptions;
  element?: HTMLElement;
  buffer: {active: TerminalBuffer};
  modes: {mouseTrackingMode: string};
  parser: {
    registerCsiHandler(id: EscapeIdentifier, handler: (params: (number | number[])[]) => boolean): unknown;
    registerOscHandler(id: number, handler: (data: string) => boolean): unknown;
    registerDcsHandler(id: EscapeIdentifier, handler: () => boolean): unknown;
  };
  _core?: {_renderService?: {dimensions: {css?: {cell?: Cell}}}; _charSizeService?: Cell};
  open(host: HTMLElement): void;
  loadAddon(fit: Fit): void;
  onScroll?(handle: () => void): unknown;
  onResize?(handle: () => void): unknown;
  onData(handler: (data: string) => void): unknown;
  onSelectionChange(handler: () => void): unknown;
  attachCustomKeyEventHandler(handler: (event: KeyboardEvent) => boolean): void;
  paste(text: string): void;
  dispose(): void;
  clear(): void;
  focus(): void;
  getSelection(): string;
  select(column: number, row: number, length: number): void;
  clearSelection(): void;
  reset(): void;
  refresh(first: number, last: number): void;
  resize(cols: number, rows: number): void;
  scrollLines(lines: number): void;
  scrollToLine(row: number): void;
  registerMarker?(offset: number): TerminalMarker | undefined;
  registerDecoration?(options: TerminalDecorationOptions): TerminalDecoration | undefined;
  write(data: string | Uint8Array, done?: () => void): void;
}
export interface Fit {fit(): void; proposeDimensions(): Geometry | undefined}
export interface SizeRequest extends Geometry {off: number; completed?: boolean}
interface Input {data: string; slow: boolean}
export interface View {
  key: string;
  sid: string;
  serial?: string;
  connectionId?: string;
  byPath?: string;
  kind: Kind;
  registryDegraded?: boolean;
  serialReplaced?: boolean;
  readonly: boolean;
  inputOwner: Owner | null;
  channelOwners?: ChannelOwners;
  inputOwnerRevision?: number;
  canTakeover: boolean;
  sessionController?: Owner | null;
  returnController?: Owner | null;
  controllerRevision: number;
  releaseSupported: boolean;
  term: Xterm;
  fit: Fit;
  paste?: (text: string) => void;
  progress?: ReturnType<typeof createSerialProgress>;
  gen: number;
  off: number;
  sessionsSeq: number;
  activitySeq: number;
  logsSeq: number;
  inputQueue: Input[];
  inputSending: boolean;
  inputTimer: number;
  selTimer?: number;
  lastSel: string;
  searchQuery: string;
  searchMatch: number;
  archiveSearchQuery?: string;
  navEntries: TerminalCommandEntry[];
  navSelected: number;
  navTimer: number;
  navRendered: boolean;
  commandDecorations: TerminalDecoration[];
  commandColorSignature: string;
  renderQueue: Payload[];
  renderEpoch: number;
  renderBusy: boolean;
  initialRendered?: boolean;
  lastRenderedOff?: number | null;
  lastCaptureGap?: Gap & {at: number};
  geometryGen: number;
  terminalRevision?: number;
  screenGeometry?: Geometry;
  screenManaged?: boolean;
  screenPhase?: TerminalState['phase'];
  needsBootViewport?: boolean;
  internalOutput?: boolean;
  serialCols?: number | null;
  serialRows: number;
  serialMode: Mode;
  serialConfigured?: boolean;
  serialReady?: boolean;
  serialViewport?: string;
  serialViewportChanged?: boolean;
  serialStartupPending?: boolean;
  serialSizePending?: boolean;
  serialSizeNotice?: ChildNode | null;
  serialSizeRequest?: SizeRequest | null;
  serialSizeTimer?: number;
  autoSizeAttempt?: string;
  lastSizeRequest?: string | null;
  preferredGrid?: Geometry;
  preferredGridKey?: string;
  presentationAttempt?: string;
  fixedFitSignature?: string;
  bootScan: BootScan;
  linuxConsole: boolean;
  sizeTimer?: number;
  refreshFrame?: number;
  removeScrolling?: () => void;
}
export interface Options {
  byId(id: string): HTMLElement;
  fetch: typeof fetch;
  onSelect(key: string, sid: string): void;
  board(key: string): Board | null | undefined;
  session(sid: string): Session | null | undefined;
  takenOver(sid: string): boolean;
  ownsInput(owner: Owner | null | undefined): boolean;
  keyboardEnabled(): boolean;
  setInputMode(ctx: View): void;
  onControlChange?(ctx: View): void;
  updatePortLabel(ctx: View, label: string): void;
  displayControls?: boolean;
  clearCommandDecorations(ctx: View): void;
  clearCommandNav?(): void;
  scheduleCommandNav(ctx: View): void;
  renderCommandNav(ctx: View): void;
  clearTerminalSearch(focus: boolean): void;
  findArchiveMatch(query: string): void;
  loadCommands(): void;
  showTaskStatus?(ctx: View, message: string, taskId: string): void;
  copyText(text: string, silent?: boolean): unknown;
  copySel(ctx: View): unknown;
  updateInputOwner?(ctx: View, owner?: Owner | null): void;
}
