/* Display-independent report data and formatting shared by the diagnostics. */
export const translate = (value: string) => window.DeckLabI18n?.translate(value) ?? value;

type Value = string | number | boolean | null | undefined;
export type Field = readonly [label: string | undefined, value: Value, tone?: 'warning' | 'error'];
export type Section = {title: string; fields: Field[]};
export interface WindowLog {from?: number; to?: number; data?: string; limited?: boolean}
export interface TaskStep {label: string; at?: number; transport?: string; endpoint?: string}
export interface TaskReport {
  id: string;
  running: boolean;
  summary: string;
  title: string;
  literalTitle?: boolean;
  state: string;
  tone: 'active' | 'success' | 'warning' | 'error' | 'neutral';
  facts: Field[];
  phase?: string;
  error?: string;
  progress?: {done: number; total: number};
  steps: TaskStep[];
  serialUrl?: string;
  linkedImage?: string;
  originalImage?: boolean;
  recovery?: import('../tasks/recovery').Snapshot & {submitted?: boolean; driverHold?: boolean; flash?: {attempt_id?: string}};
  termination?: {id: string; updated?: number; submitted?: boolean};
}
export interface Report {
  sections: Section[];
  task?: TaskReport;
  readingWindow?: boolean;
  windowLog?: WindowLog;
}
export interface SupportState {
  available: boolean;
  id?: string;
  expires?: number;
  logs?: import('./support-logs').SupportLogs;
}
export interface View {
  support?: SupportState;
  supportBusy?: boolean;
  picker?: import('./support-logs').SupportPicker;
  manualCopy?: string;
  label: string;
  status: string;
  busy: boolean;
  report: Report | null;
}

export function time(value?: number): string {
  return value != null && value > 0 ? new Date(value * 1000).toLocaleString() : '';
}

export function known(labels: Record<string, string>, value?: string): string | undefined {
  return value !== undefined && Object.prototype.hasOwnProperty.call(labels, value) ? translate(labels[value]) : value;
}

export function errorText(error: unknown): string {
  return error instanceof Error ? error.message : String(error);
}

export function sideError(result: PromiseSettledResult<unknown>): string {
  return result.status === 'rejected' ? errorText(result.reason) : '';
}

export function addTo(sections: Section[]) {
  return (title: string, rows: Field[]) => {
    const fields = rows.filter(([, value]) => value !== '' && value != null);
    if (fields.length) sections.push({title, fields});
  };
}
