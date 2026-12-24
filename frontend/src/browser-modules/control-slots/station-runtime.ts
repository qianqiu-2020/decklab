// Only live, attachment-scoped observations can describe a running board.
// A saved IP, a UART handle, controller pulses and usage history survive silence.
import type {Board, EthernetLink} from '../device-directory/model';
import type {Reading} from './station-status';

export type NicChoices = ReadonlyMap<string,string>;
export type EthernetReading = Reading & {
  ports?: EthernetLink[];
  connection?: string;
  picked?: string;
};
export type BoardSignals = {activity:Reading; lan:EthernetReading; download?:boolean};
const quiet = (): BoardSignals => ({
  activity:{tone:'idle',label:'待确认'}, lan:{tone:'idle',label:'未核实'},
});
const sampleTime = (at:number) => new Date(at*1000).toTimeString().slice(0,8);
const sourceName = {adb:'ADB',ssh:'SSH',serial:'UART'};

export function ethernetSpeed(link:EthernetLink) {
  const mbps = link.speed_mbps;
  if (!mbps || !Number.isInteger(mbps) || mbps < 1 || mbps > 1000000) return '';
  return mbps >= 1000 ? (mbps/1000)+' Gbps' : mbps+' Mbps';
}

function ethernet(ports:EthernetLink[]|undefined, connection:string, at:number, choices?:NicChoices):EthernetReading {
  if (!Array.isArray(ports) || !ports.length || ports.length > 8 ||
      ports.some(p => !p || typeof p.name !== 'string' || !/^(eth|en|lan)[a-zA-Z0-9_-]+$/.test(p.name) || p.name.length > 15) ||
      new Set(ports.map(p => p.name)).size !== ports.length) return quiet().lan;
  // Only the current sample can suggest a live interface. Unknown peers
  // prevent that inference, and the result never becomes a jack binding.
  const picked = choices?.get(connection);
  const candidates = ports.filter(p => p.state !== 'down' && p.state !== 'disabled');
  const port = picked ? ports.find(p => p.name === picked) : ports.length === 1 ? ports[0] :
    candidates.length === 1 && candidates[0].state === 'up' ? candidates[0] : undefined;
  const attributes = {connection, ports, picked:port?.name};
  if (!port) return {...attributes,tone:'idle',label:picked ? '网口已变化' : '选择网口'};
  const detail = port.name+' · '+sampleTime(at);
  switch (port.state) {
    case 'up': return {...attributes,tone:'good',label:ethernetSpeed(port) || '链路接通',detail};
    case 'down': return {...attributes,tone:'bad',label:'链路断开',detail};
    case 'disabled': return {...attributes,tone:'warn',label:'网口未启用',detail};
    default: return {...attributes,tone:'idle',label:'未核实',detail};
  }
}

export function boardSignals(board?:Board, now = 0, choices?:NicChoices):BoardSignals {
  const signals = quiet();
  if (!board || board.registry_degraded || board.identity_error) return signals;
  const managed = board.management_mode === 'port';
  const flash = board.usb_wiring?.flash;
  if (!managed && flash?.current && flash.state === 'verified' && flash.path) {
    const mode = flash.mode || board.flash_mode_current;
    const known = mode && mode !== 'unknown';
    return {...signals,download:true,
      activity:{tone:'bound',label:known ? '下载模式' : '刷机口在线',detail:known ? mode : flash.path}};
  }
  if (!board.alive || !board.connection_id) return signals;
  const fresh = (at?:number, seconds = 90): at is number =>
    typeof at === 'number' && at > 0 && at >= (board.capture_started || 0) &&
    at > (board.flash_last_seen || 0) && at <= now && now-at <= seconds;
  const sample = board.runtime_observation;
  const health = board.serial_health;
  const receiving = !board.serial_conflict && !board.capture_paused && !health?.no_rx_since;
  // The hourly UART check may still show a past failure after a more recent
  // private resource sample has successfully read the board over that port.
  const serial = receiving && (health?.status !== 'error' ||
    !!health.last_attempt && !!sample && health.last_attempt < sample.sampled_at);
  if (!managed && sample && fresh(sample.sampled_at) &&
      (sample.source === 'adb' || sample.source === 'ssh' || sample.source === 'serial' && serial)) {
    signals.activity = {tone:'good',label:'运行中',detail:sourceName[sample.source]+' · '+sampleTime(sample.sampled_at)};
    signals.lan = ethernet(sample.ethernet,board.connection_id,sample.sampled_at,choices);
  } else if (!managed && board.links?.ssh?.state === 'connected') {
    signals.activity = {tone:'good',label:'SSH 在线'};
  } else if (!managed && board.usb_wiring?.adb?.current && board.usb_wiring.adb.state === 'verified' &&
      board.usb_wiring.adb.path) {
    signals.activity = {tone:'good',label:'ADB 在线',detail:board.usb_wiring.adb.path};
  } else if (!managed && board.links?.adb?.state === 'connected') {
    signals.activity = {tone:'good',label:'ADB 在线'};
  } else if (!managed && receiving && health?.status === 'ok' && fresh(health.last_success)) {
    signals.activity = {tone:'good',label:'运行中',detail:'UART · '+sampleTime(health.last_success)};
  } else if (receiving && board.recent_output?.some(line => !line.archived && fresh(line.at,15))) {
    signals.activity = {tone:'bound',label:'串口有输出'};
  }
  return signals;
}
