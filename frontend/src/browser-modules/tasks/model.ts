import type {Confirmation} from './recovery';

export interface TaskContext {key: string; serial?: string; connectionId?: string; targetId?: string}
export interface BoardContext extends TaskContext {serial: string}
export interface TransferRoute {channel?: string; source_channel?: string; destination_channel?: string}
export interface TransferRates {effective_kib_s?: number; source_kib_s?: number; destination_kib_s?: number; total_s?: number}
interface TransferLeg {channel?: string; started_at?: number}
interface TransferProgress extends TransferRoute {transfer?: {source?: TransferLeg; destination?: TransferLeg}}
export interface ControlRoute {
  provider?: string;
  transport?: string;
  acknowledged?: boolean;
  serial_written?: boolean;
  observation?: string;
  controller?: string;
  slot?: number;
  unit?: number;
  driver?: string;
  driver_action?: string;
  driver_action_label?: string;
  driver_receipt_id?: string;
}
export interface ControlResult {
  action?: string;
  ok?: boolean;
  provider?: string;
  control?: ControlRoute;
  control_result?: string;
  reading?: {value: string; unit: string};
}
export interface SshKeyRequest {
  ssh_key_action: 'install' | 'remove' | 'preference';
  ssh_user: string;
  ssh_key_fingerprint: string;
  ssh_key_auto_restore?: boolean;
}
export interface SshEnableReceipt {
  state?: string;
  channel?: 'adb' | 'uart' | 'station';
  key_action?: SshKeyRequest['ssh_key_action'];
  key_user?: string;
  key_fingerprint?: string;
  key_status?: string;
  key_auto_restore?: boolean;
}
export interface SshKeyRestore {
  status: 'waiting' | 'restoring' | 'verified' | 'failed' | 'unconfirmed' | 'skipped';
  message?: string;
  channel?: 'adb' | 'uart';
  task_id?: string;
}
interface TransportStage {phase: string; endpoint?: string}
export interface TransportTask {
  kind: string;
  outcome?: string;
  progress?: TransferProgress & {stages?: TransportStage[]};
  flash_targets?: unknown[];
  result?: TransferRoute & {
    control?: ControlRoute;
    control_result?: string;
    provider?: string;
    serial_receipt?: {state?: string};
    adb_receipt?: {state?: string};
    ssh_receipt?: {state?: string};
    ssh_enable_receipt?: SshEnableReceipt;
    sid?: string;
    desktop_route?: string;
  };
}
export interface SerialWindow {connection_id: string; start_off: number}
export interface SerialStep {
  command:string; expected?:string; started_at?:number; finished_at?:number;
  exit_code?:number; expected_matched?:boolean; stdout?:string; stdout_truncated_bytes?:number;
}
export interface CommandReceipt {
  identity_channel?: 'adb' | 'uart';
  transport_reused?: boolean;
  wait_rx_bytes?: number;
  command_redacted?: boolean;
  output_redacted?: boolean;
  login_source?: 'key' | 'saved' | 'profile' | 'job';
  local_case?:{id:string; revision:number; name:string; steps:SerialStep[]};
  command?: string;
  stdout?: string;
  stderr?: string;
  stdout_truncated_bytes?: number;
  stderr_truncated_bytes?: number;
  stdout_artifact_id?: string;
  stderr_artifact_id?: string;
  stdout_incomplete?: boolean;
  stderr_incomplete?: boolean;
  state?: string;
  started_at?: number;
  round?: number;
  exit_code?: number;
  ssh_exit_code?: number;
  adb_exit_code?: number;
  serial_window?: SerialWindow;
}
export interface TaskResult extends TransferRoute, ControlResult {
  command_count?: number;
  successful_commands?: number;
  failed_commands?: number;
  cancelled_commands?: number;
  unknown_commands?: number;
  active_command_id?: string;
  active_cancel_requested?: boolean;
  lease_state?: string;
  personal?: boolean;
  platform_task_id?: number;
  collaborator?: {id: string; name: string};
  artifact?: {name: string; size: number};
  artifact_id?: string;
  sha256?: string;
  rate_diagnostics?: TransferRates;
  name?: string;
  sid?: string;
  serial?: string;
  ip?: string;
  ssh_user?: string;
  ssh_credentials_saved?: boolean;
  ssh_credentials_note?: string;
  device_key?: string;
  ips?: string[];
  identified?: boolean;
  sshd?: string;
  path?: string;
  size?: number;
  written_bytes?: number;
  payload_bytes?: number;
  code?: string;
  adb_receipt?: CommandReceipt;
  ssh_receipt?: CommandReceipt;
  serial_receipt?: CommandReceipt;
  ssh_enable_receipt?: SshEnableReceipt;
  flash_target?: {target_id?: string; target_generation?: string; serial?: string};
  desktop_route?: string;
  serial_artifact_id?: string;
  cleanup_confirmed?: boolean;
  recovery_confirmation?: Confirmation;
}
interface TaskProgress extends TransferProgress {
  phase?: string;
  total?: number;
  done?: number;
  stages?: TransportStage[];
}
export interface Task {
  id: string;
  command_session_id?: string;
  lease_channel?: CommandChannel;
  lease_generation?: number;
  session_name?: string;
  command_index?: number;
  kind: string;
  state: string;
  outcome?: string;
  actor?: string;
  request_id?: string;
  created?: number;
  updated?: number;
  error?: string;
  cancel_requested?: boolean;
  progress?: TaskProgress;
  result?: TaskResult;
  targets?: {serial?: string; resolved_serial?: string; connection_id?: string}[];
  flash_targets?: {target_id: string; generation?: string; target_generation?: string}[];
}
export interface TaskFailure extends Error {
  status?: number;
  result?: object;
  taskId?: string;
  task?: WatchedTask;
  permanent?: boolean;
  submissionUnknown?: boolean;
}
export interface ConnectionOptions extends Partial<SshKeyRequest> {association?: object; login_os?: string; recover_from?: string; ssh_password?: string}
export interface TaskStart extends ConnectionOptions {
  key?: string;
  kind: string;
  actor: string;
  serial?: string;
  connection_id?: string;
  request_id?: string;
  wiring_revision?: string;
  driver_action?: string;
  resolve_flash_target?: boolean;
}
export interface RequestResponse {error?: string; ok?: boolean}
export interface WatchedTask {image_recovery_pending?: boolean; id?: string; state?: string; error?: string; kind?: string; request_id?: string}
