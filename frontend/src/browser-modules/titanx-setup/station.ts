export type DesktopAccess = 'allowed' | 'disabled' | 'unconfigured';
export interface Candidate {
  serial: string;
  label: string;
  online: boolean;
  busy?: boolean;
  desktop_access?: DesktopAccess;
  management_mode?: string;
  identity_status?: string;
}
interface WorkerStatus {
  personal_supported?: boolean;
  worker_warning?: string;
}
export interface InitializeStatus extends WorkerStatus {
  configured: false;
  personal_node_id?: string;
  api_url?: string;
  broker?: string;
  boards: Candidate[];
}
export interface ComponentStatus {state?: string; version: string; local_install: boolean; error?: string}
export interface Connection {
  mode?: 'personal'; allow_plain_mqtt?: boolean;
  broker?: string | null; api_url?: string | null;
  username?: string | null;
}
export interface StationStatus extends WorkerStatus {
  configured: true;
  personal: true;
  // An older server can reactivate a different profile on disconnect.
  has_lab?: boolean;
  node_id: string;
  revision?: string;
  worker_state?: string;
  platform_state?: string | null;
  platform_error?: string;
  slots: Record<string, string>;
  registered?: string[];
  reported_slots?: string[];
  paused_slots?: string[];
  applied_slots?: Record<string, string>;
  board_states?: Record<string, string | null>;
  local_board_states?: Record<string, 'adb_verified' | 'adb_unverified' | 'disconnected' | 'serial_connected' | 'serial_adb'>;
  reported_channels?: Record<string, ('uart' | 'adb' | 'ssh')[]>;
  desktop_access?: Record<string, DesktopAccess>;
  connection?: Connection;
  boards?: Candidate[];
  available_boards?: Candidate[];
  next_slot?: number | null;
}
export type Status = InitializeStatus | StationStatus | {component: ComponentStatus};
export type InitialConfiguration = {
  mode: 'personal';
  api_url: string;
  broker: string;
  mcp_token: string;
  agent_key: string;
  allow_plain_mqtt: boolean;
  username?: string;
  password?: string;
  slots: Record<number, string>;
};

export type StationChange =
  | {action: 'add-board'; node_id: string; serial: string; slot: number}
  | {action: 'maintain'; operation: 'pause' | 'resume'; slot: string; serial: string}
  | {action: 'maintain'; operation: 'disconnect'}
  | {action: 'maintain'; operation: 'connection'; connection: Record<string, string | boolean>};

export class InvalidForm extends Error {}

async function post<T>(fetcher: typeof fetch, path: string, values: object, signal?: AbortSignal) {
  const response = await fetcher(path, {method:'POST', headers:{'Content-Type':'application/json'},
    body:JSON.stringify(values), signal});
  const data = await response.json() as T & {error?: string};
  if (response.status === 400) throw new InvalidForm(data.error || '工位请求失败');
  if (!response.ok || data.error) throw new Error(data.error || '工位请求失败');
  return data;
}

// The settings API returns confirmed hardware identities. Never treat a
// port alias, a provisional row or a duplicate serial as a board selection.
function confirmed(boards: Candidate[]) {
  const seen = new Set<string>(), duplicate = new Set<string>();
  for (const {serial} of boards) {
    if (seen.has(serial)) duplicate.add(serial);
    seen.add(serial);
  }
  return boards.filter(({serial, management_mode, identity_status}) =>
    !!serial?.trim() && !serial.startsWith('port:') && !duplicate.has(serial)
    && management_mode !== 'port' && (!identity_status || identity_status === 'confirmed'));
}

export async function status(fetcher: typeof fetch, signal: AbortSignal) {
  const result = await post<Status>(fetcher, '/api/settings', {action:'titanx-status'}, signal);
  if ('component' in result) return result;
  if (result.boards) result.boards = confirmed(result.boards);
  if (result.configured) {
    if (!result.personal) throw new Error('请更新工位服务并重新读取个人接入状态。');
    if (result.available_boards) {
      const allocated = new Set(Object.values(result.slots));
      result.available_boards = confirmed(result.available_boards).filter(row =>
        !allocated.has(row.serial) && (!result.boards || result.boards.some(board => board.serial === row.serial)));
    }
  }
  return result;
}

export async function initialize(fetcher: typeof fetch, configuration: InitialConfiguration) {
  const result = await post<StationStatus>(fetcher, '/api/settings', {action:'titanx-initialize', configuration});
  if (!result.configured || !result.personal) throw new Error('请更新工位服务并重新读取个人接入状态。');
  return result;
}

export function update(fetcher: typeof fetch, revision: string | undefined, change: StationChange) {
  const {action, ...fields} = change;
  return post<Status>(fetcher, '/api/settings', {...fields, revision, action:'titanx-' + action});
}

export function install(fetcher: typeof fetch, version: string) {
  return post<unknown>(fetcher, '/api/components/titanx/install', {version});
}
