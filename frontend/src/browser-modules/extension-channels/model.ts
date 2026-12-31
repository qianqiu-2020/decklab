import type {Board} from '../device-directory/model';

export interface ChannelSession {
  actor: string;
  state: 'active' | 'recovery';
  expires: number;
  session_id?: string;
  own?: boolean;
}

// /api/devices supplies a passive snapshot. A session can only start
// from the revision and observed generation returned by an explicit list.
export interface ChannelSummary {
  id: string;
  label: string;
  type: string;
  protocol: string;
  mode: 'exclusive' | 'shared';
  board_policy: 'respect' | 'independent';
  conflicts?: string[];
  binding: 'manual' | 'auto' | 'standalone';
  serial?: string;
  management_mode?: 'board' | 'port';
  device?: string;
  usb_path?: string;
  connection_id?: string;
  display: 'device' | 'station';
  state: 'configured' | 'available' | 'busy' | 'offline' | 'unbound' | 'changed' | 'recovery';
  sessions?: ChannelSession[];
}

export interface Operation {
  id: string;
  label: string;
  params?: Record<string, {type:'integer' | 'boolean' | 'string'; required?:boolean; min?:number; max?:number; enum?:string[]}>;
}

export interface Channel extends ChannelSummary {
  revision: string;
  generation?: string;
  actions?: Operation[];
  allow_agent?: boolean;
}

export interface Inventory {
  channels: Channel[];
  can_manage: boolean;
  warning?: string;
}

export function matchesDevice(c: ChannelSummary, board: Board) {
  if (board.management_mode === 'port') {
    return c.management_mode === 'port' && c.device === board.key && !!board.connection_id &&
      c.connection_id === board.connection_id && !c.serial;
  }
  return c.management_mode !== 'port' && !!board.serial && c.serial === board.serial && (!c.device || c.device === board.key) &&
    (!c.connection_id || c.connection_id === board.connection_id);
}

export function deviceChannels(board?: Board | null) {
  return board?.extension_channels?.filter(c => c.display === 'device' && matchesDevice(c, board)) ?? [];
}

export function channelState(channel: ChannelSummary) {
  const {state, mode, sessions} = channel;
  if (state === 'recovery') return {label:'待恢复', tone:'warn'};
  if (state === 'changed') return {label:'连接变化', tone:'warn'};
  if (state === 'unbound') return {label:'未绑定', tone:'unknown'};
  if (state === 'offline') return {label:'离线', tone:'unknown'};
  if (state === 'busy' || (mode === 'exclusive' && sessions?.length)) return {label:'已占用', tone:'used'};
  if (sessions?.length) return {label:state === 'available' ? '可并行' : '共享中', tone:'used'};
  return state === 'available' ? {label:'可用', tone:'idle'} : {label:'待检测', tone:'unknown'};
}

// As in stationtask.LinkLease.Blocks, honoring a board reservation also
// excludes reset and flash. Independent probes use their explicit conflicts.
export function channelConflicts(channel: ChannelSummary) {
  const names = new Set(channel.conflicts);
  if (channel.board_policy === 'respect' && channel.binding !== 'standalone') {
    names.add('flash');
    names.add('control');
  }
  return [...names];
}

const conflictNames = new Map([['serial', '串口'], ['adb', 'ADB'], ['ssh', 'SSH'], ['desktop', '远程桌面'],
  ['flash', '刷机'], ['control', '板控']]);

export function channelRules(channel: ChannelSummary, t: (text: string) => string) {
  const rules = [t(channel.mode === 'exclusive' ? '独占' : '可共享')];
  if (channel.binding !== 'standalone') {
    rules.push(t(channel.board_policy === 'respect' ? '遵循整板预约' : '独立于整板预约'));
  }
  const conflicts = channelConflicts(channel);
  if (conflicts.length) {
    rules.push(t('互斥') + ' ' + conflicts.map(id => t(conflictNames.get(id) ?? id)).join(' / '));
  }
  return rules.join(' · ');
}
