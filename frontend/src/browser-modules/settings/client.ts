import type {Configuration, JSONObject} from './transfer';

export type NodeTarget = 'web' | 'backend';
export interface Field {name: string; secret?: boolean; choices?: string[]}
export interface SettingsSnapshot {
  configuration: Configuration;
  fields: Field[];
  revision: string;
  active_revision: string;
  activation?: {state?: string; error?: string};
  restart_available?: boolean;
  document_names?: string[];
  remote_backend?: boolean;
  k3_usb_speed_supported?: boolean;
  local_password_copy_available?: boolean;
}
export interface PreferencesSnapshot {revision: string; configuration: JSONObject; connections?: Record<string, {serial: string}>}
export interface BoardPlugin {id: string; label: string; state: string; manifest: string; error: string; phase?: string; built_in?: boolean}
interface BoardPluginsSnapshot {available: boolean; plugins: BoardPlugin[]; unavailable_reason?: string}
interface Changes {changes: string[]}
interface SavedRevision {revision: string}

export class SettingsRequestError extends Error {
  constructor(message: string, readonly code?: string) { super(message); }
}

export function createSettingsClient(fetcher: typeof fetch, stationFetch: typeof fetch) {
  async function request<T>(path: string, fallback: string, payload?: object, onNotFound?: T,
                            send = fetcher): Promise<T> {
    const response = await send(path, payload ? {method:'POST',
      headers:{'Content-Type':'application/json'}, body:JSON.stringify(payload)} : undefined);
    if (response.status === 404 && onNotFound !== undefined) return onNotFound;
    const result: T & {error?: string; code?: string} = await response.json();
    if (!response.ok) throw new SettingsRequestError(result.error || fallback, result.code);
    return result;
  }

  const settings = <T>(target: NodeTarget, payload?: object) =>
    request<T>(target === 'backend' ? '/api/settings?target=backend' : '/api/settings', '配置请求失败', payload);
  const preferences = <T>(payload?: object) =>
    request<T>('/api/device-preferences', '设备偏好请求失败', payload);

  return {
    read: (target: NodeTarget) => settings<SettingsSnapshot>(target),
    // These station-wide requests have a strict schema and do not carry a terminal client ID.
    accessPassword: () => request<{password: string}>('/api/access-password', '无法复制访问密码', {}, undefined, stationFetch),
    boardPlugins: () => request<BoardPluginsSnapshot>('/api/plugins/board-control', '无法读取插件目录', undefined,
      {available:false, plugins:[], unavailable_reason:'当前工位版本尚未提供板控插件在线安装，请升级工位安装包。'}, stationFetch),
    installBoardPlugin: (id: string) => request<BoardPlugin>('/api/plugins/board-control', '无法安装插件', {id}, undefined, stationFetch),
    preview: (target: NodeTarget, revision: string, configuration: Configuration) =>
      settings<Changes>(target, {action:'preview', revision, configuration}),
    save: (target: NodeTarget, revision: string, configuration: Configuration) =>
      settings<SavedRevision>(target, {action:'save', revision, configuration}),
    activate: (target: NodeTarget, revision: string) =>
      settings<unknown>(target, {action:'activate', revision}),
    exportConfiguration: (target: NodeTarget, includeSecrets: boolean) =>
      settings<{configuration: Configuration}>(target, {action:'export', include_secrets:includeSecrets}),
    devicePreferences: () => preferences<PreferencesSnapshot>(),
    previewDevicePreferences: (revision: string, configuration: JSONObject) =>
      preferences<Changes>({action:'preview', revision, configuration}),
    saveDevicePreferences: (revision: string, configuration: JSONObject) =>
      preferences<SavedRevision>({action:'save', revision, configuration}),
  };
}
