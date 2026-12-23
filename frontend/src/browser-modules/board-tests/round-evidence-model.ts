import type {Round} from './run-model';
import type {Receipt, ReceiptKind} from './team-catalogue';

export interface LocalRoundEvidence {
  task_id: string;
  serial: string;
  round: Round;
  serial_artifact: {artifact_id: string; offset: number; size: number} | null;
  serial_error?: string;
}

export interface TeamCommand extends Receipt {
  wait_rx_bytes?: number;
  scope?: string;
  phase?: string;
  kind: ReceiptKind;
  identity_channel?: string;
  login_source?: 'key' | 'saved' | 'profile' | 'job';
  command: string;
  command_redacted?: boolean;
  output_redacted?: boolean;
  stdout?: string;
  stderr?: string;
  stdout_truncated_bytes?: number;
  stderr_truncated_bytes?: number;
  error?: string;
}
export interface TeamRound {
  case_code?:string;
  error?: string;
  execution_mode?: string;
  target?: 'pc' | 'board';
  script_sha256?: string;
  plan_url?: string;
  visual_sha256?: string;
  round: {round?: number; job_id?:string; task_case_id?: number | string; started_at?: string; ended_at?: string};
  commands?: TeamCommand[];
  logs?: string[];
  next_log_cursor?: string;
  script?: {stdin_size?: number; script_preview?: string; matched_digest?: boolean; stdin_sha256?: string};
  script_url?: string;
  serial?: {data?: string; limited?: boolean};
  warnings?: string[];
}
export interface RoundInspection {
  signature?: string;
  row?: Round;
  team?: boolean;
  platformTaskId?: number;
  note: string;
  commands?: string[];
  evidence?: TeamRound;
  logPages?: string[];
  loadingLogs?: boolean;
  logError?: string;
  download?: {url: string; label: string};
  serial?: {raw: string; preview: string};
  retry?: boolean;
}
