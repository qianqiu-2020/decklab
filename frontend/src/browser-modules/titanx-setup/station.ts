export type DesktopAccess = 'allowed' | 'disabled' | 'unconfigured';
export interface Candidate {
  serial: string;
  label: string;
  online: boolean;
  busy?: boolean;
  project?: string;
  desktop_access?: DesktopAccess;
  management_mode?: string;
  identity_status?: string;
}
export interface Lab {id: number; name: string}
export interface InitializeStatus {
  configured: false;
  personal_supported?: boolean;
  personal_node_id?: string;
  replace_revision?: string;
  api_url?: string;
  broker?: string;
  node_id: string;
  boards: Candidate[];
}
export interface ComponentStatus {state?: string; version: string; local_install: boolean; error?: string}
export interface Connection {
  mode?: 'personal'; allow_plain_mqtt?: boolean;
  broker?: string | null; api_url?: string | null; lab_id?: number | null;
  username?: string | null; project?: string | null; accept_dispatch?: boolean | null;
}
export interface StationStatus {
  configured: true;
  personal?: boolean;
  personal_supported?: boolean;
  has_lab?: boolean;
  personal_setup?: InitializeStatus;
  node_id?: string | null;
  lab_id?: number | null;
  lab_name?: string;
  revision?: string;
  worker_state?: string;
  platform_state?: string | null;
  platform_error?: string;
  first_com: number;
  slots: Record<string, string>;
  registered?: string[];
  reported_slots?: string[];
  paused_slots?: string[];
  applied_slots?: Record<string, string>;
  board_states?: Record<string, string | null>;
  local_board_states?: Record<string, 'adb_verified' | 'adb_unverified' | 'disconnected' | 'serial_connected' | 'serial_adb'>;
  reported_channels?: Record<string, ('uart' | 'adb' | 'ssh')[]>;
  desktop_access?: Record<string, DesktopAccess>;
  enrollment?: {state: string; slot?: string} | null;
  connection?: Connection;
  boards?: Candidate[];
  available_boards?: Candidate[];
  default_project?: string;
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
} | {
  slots: Record<number, string>;
  projects: Record<number, string>;
  first_com: number;
  lab_id: number;
  accept_dispatch: boolean;
} & Partial<Record<'api_url' | 'api_token' | 'node_id' | 'broker' | 'username' | 'password' | 'project', string>>;

export type StationChange =
  | {action: 'add-board'; node_id?: string | null; lab_id?: number | null;
    serial: string; project: string; slot: number; com: number}
  | {action: 'maintain'; operation: 'pause' | 'resume'; slot: string; serial: string}
  | {action: 'maintain'; operation: 'retry' | 'disconnect'}
  | {action: 'maintain'; operation: 'connection'; connection: Record<string, string | number | boolean>};

async function post<T>(fetcher: typeof fetch, path: string, values: object, signal?: AbortSignal) {
  const response = await fetcher(path, {method:'POST', headers:{'Content-Type':'application/json'},
    body:JSON.stringify(values), signal});
  const data = await response.json() as T & {error?: string};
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
    if (result.personal_setup) result.personal_setup.boards = confirmed(result.personal_setup.boards);
    if (result.available_boards) {
      const allocated = new Set(Object.values(result.slots));
      result.available_boards = confirmed(result.available_boards).filter(row =>
        !allocated.has(row.serial) && (!result.boards || result.boards.some(board => board.serial === row.serial)));
    }
  }
  return result;
}

export function labs(fetcher: typeof fetch, api_url: string, api_token: string, signal: AbortSignal) {
  return post<{labs: Lab[]}>(fetcher, '/api/settings', {action:'titanx-labs', api_url, api_token}, signal);
}

export function initialize(fetcher: typeof fetch, configuration: InitialConfiguration, revision?: string) {
  return post<StationStatus>(fetcher, '/api/settings', {action:'titanx-initialize', configuration, revision});
}

export function update(fetcher: typeof fetch, revision: string | undefined, change: StationChange) {
  const {action, ...fields} = change;
  return post<Status>(fetcher, '/api/settings', {...fields, revision, action:'titanx-' + action});
}

export function install(fetcher: typeof fetch, version: string) {
  return post<unknown>(fetcher, '/api/components/titanx/install', {version});
}
