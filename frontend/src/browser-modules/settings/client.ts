import type {Preview} from './serial-profile';
import type {Configuration, JSONObject} from './transfer';

export interface Field {name: string; secret?: boolean; choices?: string[]; read_only?: boolean; max_bytes?: number; hidden?: boolean}
export interface SettingsSnapshot {
  configuration: Configuration;
  fields: Field[];
  revision: string;
  active_revision: string;
  activation?: {state?: string; error?: string};
  restart_available?: boolean;
  hardware_external?: boolean;
  k3_usb_speed_supported?: boolean;
  image_rapidgzip_supported?: boolean;
  image_import_pipeline_supported?: boolean;
  local_password_copy_available?: boolean;
}
export interface PreferencesSnapshot {revision: string; configuration: JSONObject; connections?: Record<string, {serial: string}>}
export type DriverDevice = {serial?: string; label?: string; dev?: string; alive?: boolean; controller?: unknown};
export interface BoardPlugin {id: string; label: string; state: string; manifest: string; error: string; phase?: string; built_in?: boolean}
interface BoardPluginsSnapshot {available: boolean; plugins: BoardPlugin[]; unavailable_reason?: string}
interface Changes {changes: string[]}
interface SavedRevision {revision: string}

export class SettingsRequestError extends Error {
  constructor(message: string, readonly code?: string) { super(message); }
}

export function createSettingsClient(fetcher: typeof fetch, stationFetch: typeof fetch) {
  async function request<T>(path: string, fallback: string, payload?: object, send = fetcher): Promise<T> {
    const response = await send(path, payload ? {method:'POST',
      headers:{'Content-Type':'application/json'}, body:JSON.stringify(payload)} : undefined);
    const result: T & {error?: string; code?: string} = await response.json()
      .catch(() => { throw new SettingsRequestError(fallback); });
    if (!response.ok) throw new SettingsRequestError(result.error || fallback, result.code);
    return result;
  }

  const settings = <T>(payload?: object) =>
    request<T>('/api/settings', '配置请求失败', payload);
  const preferences = <T>(payload?: object) =>
    request<T>('/api/device-preferences', '设备偏好请求失败', payload);

  return {
    read: () => settings<SettingsSnapshot>(),
    // These station-wide requests have a strict schema and do not carry a terminal client ID.
    accessPassword: () => request<{password: string}>('/api/access-password', '无法复制访问密码', {}, stationFetch),
    driverDevices: () => request<{devices: DriverDevice[]}>('/api/devices', '无法读取设备列表', undefined, stationFetch),
    importDriver: (profile_json: string) =>
      request<Pick<Preview, 'profile'>>('/api/plugins/serial-preview', '无法读取驱动', {profile_json}, stationFetch),
    previewDriver: (profile_json: string, slot: number, unit: number, trial?: {action_id: string; reply_hex: string}) =>
      request<Preview>('/api/plugins/serial-preview', '无法预览驱动，请检查工位是否支持自制串口驱动。',
        {profile_json, slot, unit, ...trial}, stationFetch),
    boardPlugins: () => request<BoardPluginsSnapshot>('/api/plugins/board-control', '无法读取插件目录', undefined, stationFetch),
    installBoardPlugin: (id: string) => request<BoardPlugin>('/api/plugins/board-control', '无法安装插件', {id}, stationFetch),
    preview: (revision: string, configuration: Configuration) =>
      settings<Changes>({action:'preview', revision, configuration}),
    save: (revision: string, configuration: Configuration) =>
      settings<SavedRevision>({action:'save', revision, configuration}),
    activate: (revision: string) =>
      settings<unknown>({action:'activate', revision}),
    exportConfiguration: (includeSecrets: boolean) =>
      settings<{configuration: Configuration}>({action:'export', include_secrets:includeSecrets}),
    devicePreferences: () => preferences<PreferencesSnapshot>(),
    previewDevicePreferences: (revision: string, configuration: JSONObject) =>
      preferences<Changes>({action:'preview', revision, configuration}),
    saveDevicePreferences: (revision: string, configuration: JSONObject) =>
      preferences<SavedRevision>({action:'save', revision, configuration}),
  };
}
