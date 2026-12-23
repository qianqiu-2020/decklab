import type {Attempt, Confirmation} from '../tasks/recovery';

export interface Round {
  batchCode?:string;
  task_case_id?:number;
  job_id?:string;
  round: number;
  status: string;
  status_source?: string;
  reason?: string;
  serial_artifact_id?: string;
  serial_artifact_error?: string;
  serial_offset?: number;
  serial_size?: number;
  serial_lines?: number;
  serial_incomplete?: boolean;
  failed_expected?: string;
  command_results?: {index: number; status: string; expected_matched?: boolean}[];
}
export interface BoardResult {
  cases?:{target?:string;case_id:number;case_code:string;state?:string;task_case_id?:number;job_id?:string;
    total_rounds:number;completed_rounds?:number;recent_rounds?:Round[]}[];
  case_plan?:import('./case-plan-model').Plan;
  expanded_steps?:import('./case-plan-model').Step[];
  report?:import('./case-plan-model').Report[];
  serial_receipt?:import('../tasks/model').CommandReceipt;
  case?: string;
  case_name?: string;
  case_code?: string;
  target?: string;
  execution_mode?: string;
  case_revision?: number;
  source?: string;
  personal?: boolean;
  platform_device?: string;
  platform_task_id?: number;
  platform_plan?: string;
  retry_of?: {plan_id: string; job_id: string; record_id: string; round: number};
  completed_rounds?: number;
  total_rounds?: number;
  in_flight?: number;
  current_command?: number;
  total_commands?: number;
  service?: string;
  first_issue?: Round;
  recent_rounds?: Round[];
  report_artifact_id?: string;
  report_artifact_error?: string;
  serial_artifact_id?: string;
  serial_artifact_error?: string;
}
export function batchName(result?:BoardResult) {
  return result?.source==='titanx' && result.cases?.length ? 'TitanX 合批 · '+result.cases.length+' 项' : '';
}
export interface BoardTask extends Attempt {
  id: string;
  request_id?: string;
  plan_url?: string;
  targets?: {serial?:string; connection_id?:string}[];
  board_targets?: string[];
  outcome?: string;
  kind: string;
  state: string;
  cancel_requested?: boolean;
  error?: string;
  created?: number;
  progress?: {total?: number; phase?: string; done?:number; degraded?:boolean; name?:string; step?:number};
  result?: BoardResult & {recovery_confirmation?: Confirmation};
}

export const roundStates: Record<string, string> = {passed:'通过',failed:'失败',uncertain:'无结果',cancelled:'已停止'};
