import board from '../../../../examples/serial-drivers/board.json';
import relay from '../../../../examples/serial-drivers/relay.json';
import meter from '../../../../examples/serial-drivers/meter.json';
import type {JSONObject} from './transfer';

export type DriverAction = {
  id: string; label: string; format: 'text' | 'hex'; send: string; expect: string; unit?: string;
};
export type Profile = {
  schema: 1; id: string; name: string; version: string;
  baud: number; timeout_ms: number; actions: DriverAction[];
};
export type Binding = {
  serial: string; port: string; enabled: boolean; allow_agent: boolean; slot: number; unit: number; profile: Profile;
};
export type Preview = {
  profile: Profile;
  frames: {id: string; send_hex: string; example_hex: string}[];
  matched?: boolean;
  reading?: {value: string; unit: string};
};
export const examples: {sample: Profile; label: string; detail: string}[] = [
  {sample:board, label:'自制板控', detail:'文本指令 · 复位与供电'},
  {sample:relay, label:'继电器', detail:'Modbus RTU · 线圈开关'},
  {sample:meter, label:'测量仪器', detail:'SCPI · 读取直流电压'},
];

export function newBinding(profile: Profile): Binding {
  return {profile, serial:'', port:'', slot:0, unit:1, enabled:false, allow_agent:false};
}

export function addressFields(profile: Profile) {
  const uses = (token: string) => profile.actions.some(a => a.send.includes(token) || a.expect.includes(token));
  const modbus = profile.actions.some(a => a.format === 'hex' && a.send.trim().startsWith('{unit}') && a.send.trim().endsWith('{crc16}'));
  return {slot:uses('{slot}'), unit:uses('{unit}'), modbus};
}

export function driverDocument(raw: string) {
  // Preserve all unrelated fields, including the redacted references returned
  // by the server. A broken advanced JSON draft must never become {}.
  const doc: JSONObject = raw.trim() ? JSON.parse(raw) : {};
  if (!doc || typeof doc !== 'object' || Array.isArray(doc)) throw new Error('hardware');
  const rows = doc.serial_drivers === undefined ? [] : doc.serial_drivers;
  if (!Array.isArray(rows) || !rows.every(row => {
    const binding = row as Binding;
    return binding?.profile && typeof binding.profile.name === 'string' &&
      typeof binding.serial === 'string' && typeof binding.port === 'string' &&
      typeof binding.enabled === 'boolean' && typeof binding.allow_agent === 'boolean' &&
      Number.isInteger(binding.slot) && Number.isInteger(binding.unit) &&
      Array.isArray(binding.profile.actions) && binding.profile.actions.length &&
      binding.profile.actions.every(a => typeof a?.id === 'string' && typeof a.label === 'string' && typeof a.send === 'string' && typeof a.expect === 'string');
  })) throw new Error('serial_drivers');
  return {doc, rows:rows as Binding[]};
}

export function displayText(data: string) {
  return data.replace(/\\/g, '\\\\').replace(/\r/g, '\\r').replace(/\n/g, '\\n').replace(/\t/g, '\\t');
}

function parseText(value: string) {
  if (/\\(?![rnt\\])/.test(value.replace(/\\\\/g, ''))) throw new Error('支持的转义符有 \\r、\\n、\\t 和 \\\\。');
  return value.replace(/\\([\\rnt])/g, (_, key: string) => key === 'r' ? '\r' : key === 'n' ? '\n' : key === 't' ? '\t' : '\\');
}

// Keep incomplete escapes in the editable copy. Never trim meaningful
// whitespace from a frame or put a binding into an exported profile.
export function convertProfile(profile: Profile, direction: 'display' | 'wire') {
  const convert = direction === 'display' ? displayText : parseText;
  return {...profile, actions:profile.actions.map(action => action.format === 'text' ?
    {...action, send:convert(action.send), expect:convert(action.expect)} : action)};
}

export function bytes(hex: string) { return hex.match(/../g)?.join(' ').toUpperCase() || ''; }

export function simulatedReply(hex: string, format: DriverAction['format']) {
  return format === 'hex' ? bytes(hex) : displayText(hex.replace(/../g, pair => String.fromCharCode(parseInt(pair, 16))));
}

export function replyHex(value: string, format: DriverAction['format']) {
  if (format === 'hex') return value.replace(/\s+/g, '');
  return Array.from(new TextEncoder().encode(parseText(value)), n => n.toString(16).padStart(2, '0')).join('');
}

export const maxDriverBytes = 64 * 1024;

export function exportDriver(profile: Profile) {
  const json = {type:'application/json'};
  const formatted = new Blob([JSON.stringify(profile, null, 2) + '\n'], json);
  // The validated compact profile always fits. Indentation can cross the
  // import limit for drivers with many long HEX frames.
  const url = URL.createObjectURL(formatted.size <= maxDriverBytes ? formatted : new Blob([JSON.stringify(profile)], json));
  const anchor = document.createElement('a');
  anchor.href = url;
  anchor.download = profile.id + '.json';
  anchor.click();
  window.setTimeout(() => URL.revokeObjectURL(url), 1000);
}
