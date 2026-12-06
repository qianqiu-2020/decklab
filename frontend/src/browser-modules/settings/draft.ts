import {docs, labels, logins, type SettingGroup} from './catalog';
import type {Field, SettingsSnapshot} from './client';
import type {Configuration, JSONObject, Redacted, SettingValue} from './transfer';

interface ProfileDefaults { [os: string]: Partial<Record<LoginField, SettingValue>> }
type LoginField = 'console_user' | 'console_password' | 'ssh_user' | 'ssh_password';
interface DraftField {
  value: string;
  masked: boolean;
  clear?: boolean;
  originalBytes?: string;
  formattedBytes?: string;
}
export interface LoginRow {
  id: number;
  os: string;
  fixed: boolean;
  values: Record<LoginField, string>;
  masked: Partial<Record<LoginField, boolean>>;
}
interface Draft {
  fields: Map<string, DraftField>;
  documents: Record<string, string>;
  login: LoginRow[] | null;
  sshWhenProbeEnabled?: string;
}

export interface DraftState {
  snapshot: SettingsSnapshot;
  fields: Map<string, Field>;
  groups: SettingGroup[];
  nextLoginId: number;
  draft: Draft;
}

export const sizeFields: ReadonlySet<string> = new Set([
  'SCROLLBACK', 'TRANSFER_MAX_FILE_BYTES', 'TRANSFER_MAX_TOTAL_BYTES', 'TRANSFER_MIN_FREE_BYTES'
]);
const sizeUnits: Record<string, bigint> = {B: 1n, KiB: 1024n, MiB: 1024n ** 2n, GiB: 1024n ** 3n, TiB: 1024n ** 4n,
  KB: 1000n, MB: 1000n ** 2n, GB: 1000n ** 3n, TB: 1000n ** 4n};
function displaySize(raw: string) {
  if (!/^\d+$/.test(raw)) return raw;
  const bytes = BigInt(raw);
  for (const unit of ['TiB', 'TB', 'GiB', 'GB', 'MiB', 'MB', 'KiB', 'KB']) {
    const factor = sizeUnits[unit];
    if (bytes < factor || bytes * 100n % factor !== 0n) continue;
    const fraction = String(bytes % factor * 100n / factor).padStart(2, '0').replace(/0+$/, '');
    return String(bytes / factor) + (fraction ? '.' + fraction : '') + ' ' + unit;
  }
  return String(bytes) + ' B';
}
function parseSize(text: string) {
  const match = /^(\d+)(?:\.(\d+))?\s*([a-z]+)?$/i.exec(text.trim());
  if (!match || text.length > 100) return null;
  const suffix = (match[3] || 'B').toLowerCase();
  const unit = Object.keys(sizeUnits).find(function (name) { return name.toLowerCase() === suffix; });
  if (!unit) return null;
  const fraction = match[2] || '', scale = 10n ** BigInt(fraction.length);
  const scaled = BigInt(match[1] + fraction) * sizeUnits[unit];
  return scaled % scale === 0n ? String(scaled / scale) : null;
}
export const maskedValue: Redacted = {$redacted:true};
function redacted(value: SettingValue | undefined): value is Redacted {
  return !!value && typeof value === 'object' && value.$redacted === true;
}

export function settingChoice(name: string, value: string) {
  if (name === 'AUTO_CONFIGURE_SSH') return value === 'true' ? '1' : value === 'false' ? '0' : value;
  return value;
}

function fieldValue(field: Field, input: DraftField, saved?: SettingValue): SettingValue | null | undefined {
  if (sizeFields.has(field.name)) {
    return input.value === input.formattedBytes ? input.originalBytes : parseSize(input.value);
  }
  return field.secret && !input.value && !input.clear && (input.masked || redacted(saved)) ? maskedValue : input.value;
}

export function documentText(value: JSONObject | undefined) { return value ? JSON.stringify(value, null, 2) : ''; }

function loginDefaults(documents: Configuration['documents']): ProfileDefaults {
  return (documents.profiles?.login_defaults || {}) as ProfileDefaults;
}

export function loginRow(id: number, os: string, entry: ProfileDefaults[string]): LoginRow {
  const values: LoginRow['values'] = {console_user:'', console_password:'', ssh_user:'', ssh_password:''};
  const masked: LoginRow['masked'] = {};
  for (const key of Object.keys(values) as LoginField[]) {
    const value = entry[key];
    if (redacted(value)) masked[key] = true;
    else values[key] = value || '';
  }
  return {id, os, values, masked, fixed:!!os};
}

function loginValues(rows: LoginRow[]): [string, ProfileDefaults[string]][] {
  return rows.map(row => {
    const entry: ProfileDefaults[string] = {};
    for (const [username, password] of logins) {
      const user = row.values[username].trim(), secret = row.values[password];
      if (user || secret) {
        entry[username] = user;
        entry[password] = secret || (row.masked[password] ? maskedValue : '');
      }
    }
    return [row.os.trim(), entry];
  });
}

function equalLoginDefaults(left?: ProfileDefaults, right?: ProfileDefaults) {
  function ordered(defaults: ProfileDefaults) {
    return Object.keys(defaults).sort().map(os => [os,
      Object.entries(defaults[os]).sort(([a], [b]) => a.localeCompare(b))]);
  }
  return JSON.stringify(ordered(left || {})) === JSON.stringify(ordered(right || {}));
}

export function loginChanged(view: DraftState) {
  if (!view.draft.login) return false;
  const saved = Object.entries(loginDefaults(view.snapshot.configuration.documents));
  const proposed = loginValues(view.draft.login);
  return proposed.length !== saved.length || proposed.some(([os, entry], index) => os !== saved[index][0]
    || !equalLoginDefaults({[os]:entry}, {[os]:saved[index][1]}));
}

export function fieldChanges(view: DraftState) {
  const saved = view.snapshot.configuration.environment;
  return [...view.fields].filter(([name, field]) => {
    const original = saved[name];
    return JSON.stringify(fieldValue(field, view.draft.fields.get(name)!, original))
      !== JSON.stringify(typeof original === 'string' ? settingChoice(name, original) : original);
  });
}

export function documentChanges(view: DraftState) {
  return Object.keys(view.draft.documents).filter(key =>
    view.draft.documents[key].trim() !== documentText(view.snapshot.configuration.documents[key]));
}

export function relation(view: DraftState) {
  const draft = view.draft;
  const mode = draft.fields.get('PROBE'), ssh = draft.fields.get('AUTO_CONFIGURE_SSH');
  if (!mode || !ssh) return;
  if (mode.value !== 'linux') {
    if (draft.sshWhenProbeEnabled === undefined) draft.sshWhenProbeEnabled = ssh.value;
    ssh.value = '0';
  } else if (draft.sshWhenProbeEnabled !== undefined) {
    ssh.value = draft.sshWhenProbeEnabled;
    delete draft.sshWhenProbeEnabled;
  }
}

export function documentAvailable(snapshot: SettingsSnapshot, name: string) {
  return !snapshot.document_names || snapshot.document_names.includes(name);
}

export function groupParts(group: SettingGroup, fields: Map<string, Field>, snapshot: SettingsSnapshot) {
  return group[2].filter(([, names, , documents]) => names.some(name => fields.has(name))
    || documents?.some(name => documentAvailable(snapshot, name)));
}

export function fill(view: DraftState, config: Configuration) {
  const fields = new Map<string, DraftField>();
  for (const [name] of view.fields) {
    const value = config.environment[name];
    const originalBytes = sizeFields.has(name) && typeof value === 'string' ? value : undefined;
    const formattedBytes = originalBytes === undefined ? undefined : displaySize(originalBytes);
    fields.set(name, {value:formattedBytes ?? (typeof value === 'string' ? settingChoice(name, value) : ''),
      masked:redacted(value), originalBytes, formattedBytes});
  }
  const documents: Draft['documents'] = {};
  for (const group of view.groups) {
    for (const [, , , names] of groupParts(group, view.fields, view.snapshot)) {
      for (const name of names || []) {
        if (documentAvailable(view.snapshot, name)) documents[name] = documentText(config.documents[name]);
      }
    }
  }
  const login = view.groups.some(group => groupParts(group, view.fields, view.snapshot)
    .some(([name]) => name === '登录默认值')) && documentAvailable(view.snapshot, 'profiles')
    ? Object.entries(loginDefaults(config.documents)).map(([os, entry]) => loginRow(++view.nextLoginId, os, entry)) : null;
  view.draft = {fields, documents, login};
  relation(view);
}

export function configuration(view: DraftState): Configuration {
  const saved = view.snapshot.configuration;
  const result: Configuration = {version:1, environment:{}, documents:{}};
  for (const [name, field] of fieldChanges(view)) {
    const value = fieldValue(field, view.draft.fields.get(name)!, saved.environment[name]);
    if (value === null)
      throw new Error(labels[name] + ' · 请输入可换算为整数字节的容量，例如 1.5 GiB。');
    if (value !== undefined) result.environment[name] = value;
  }
  for (const key of documentChanges(view)) {
    const value = view.draft.documents[key];
    try { result.documents[key] = value.trim() ? JSON.parse(value) : {}; }
    catch (_) { throw new Error('JSON 格式错误：' + docs[key]); }
  }
  if (view.draft.login && loginChanged(view)) {
    const defaults: ProfileDefaults = Object.create(null);
    for (const [os, entry] of loginValues(view.draft.login)) {
      const values = Object.entries(entry);
      if (!/^[a-z0-9][a-z0-9_-]{0,47}$/.test(os) || Object.prototype.hasOwnProperty.call(defaults, os)
        || !values.length || values.some(([key, value]) => key.endsWith('_user') && !value)) {
        throw new Error('请填写唯一的系统 ID，并至少填写一个登录账号。');
      }
      defaults[os] = entry;
    }
    const original = saved.documents.profiles || {};
    const profiles = result.documents.profiles || {...original};
    if (!equalLoginDefaults(profiles.login_defaults as ProfileDefaults, original.login_defaults as ProfileDefaults)
        && !equalLoginDefaults(profiles.login_defaults as ProfileDefaults, defaults)) {
      throw new Error('按系统的登录配置与高级 JSON 同时修改了同一项，请只保留一处改动。');
    }
    profiles.login_defaults = defaults as JSONObject;
    result.documents.profiles = profiles;
  }
  return result;
}
