import type {Board, Translate} from './model';

export interface ReconnectedPort {
  port_candidate?: {reconnected?: boolean};
  state?: string; serial?: string; alive?: boolean; bytes?: number;
  registry_degraded?: boolean; controller?: unknown; management_mode?: string;
  serial_conflict?: SerialConflict; serial_health?: {no_rx_since?: number};
  probe_mode?: string; capture_paused?: boolean; busy?: boolean;
  identity_error?: string; input_owner?: unknown;
}

// Only the collector can distinguish a replacement from a cold start or an idle line.
export function reconnection(board: ReconnectedPort | null | undefined) {
  if (board?.port_candidate?.reconnected !== true || board.state !== 'pending' || board.serial || !board.alive
      || board.controller || board.management_mode === 'port' || board.registry_degraded || board.capture_paused
      || board.serial_conflict || board.serial_health?.no_rx_since || board.identity_error
      || board.busy || board.input_owner || board.probe_mode !== 'linux') return;
  if (board.bytes === 0) return '串口已重新接入，尚未收到数据';
  if (board.bytes && board.bytes > 0) return '串口已重新接入，已收到数据';
}

export function shortGap(ms?: number): ms is number {
  return typeof ms === 'number' && Number.isInteger(ms) && ms > 0 && ms <= 2000;
}

// A collector-supplied name for display only. Never promote the board or
// derive the previous occupant from the current port name or browser clock.
export function previousBoard(board: Board) {
  const hint = board.port_candidate;
  if (board.connection_id && hint?.serial && hint.label && shortGap(hint.reconnect_ms)
      && board.serial_health?.status !== 'error' && reconnection(board)) return hint;
}

export interface SerialConflict {
  kind: 'reader' | 'lock' | 'busy' | 'access_denied';
  process?: string;
  pid?: number;
}

export function serialWarning(board: Pick<Board, 'serial_conflict' | 'alive' | 'dev'>, translate: Translate) {
  const warning = board.serial_conflict;
  if (!warning) return;
  const holder = warning.pid ? [warning.process, 'PID ' + warning.pid].filter(Boolean).join(' · ') : '';
  let label: string, message: string;
  switch (warning.kind) {
    case 'access_denied':
      label = '串口访问被拒绝';
      message = board.dev?.startsWith('/dev/cu.')
        ? '请在 Mac 上关闭其他串口程序，检查当前账号对该串口的访问权限。工位会自动重试。'
        : '端口可能被占用，也可能缺少权限。请检查串口程序和访问权限，工位会自动重试。';
      break;
    case 'lock':
      label = '串口可能被占用';
      message = '检测到其他程序的串口锁。请检查是否有程序同时读取，避免丢失输出。';
      break;
    case 'reader':
    case 'busy':
      label = '串口占用冲突';
      message = board.alive
        ? '其他程序也在读取串口，可能丢失输出。请关闭其他串口程序，工位会自动复查。'
        : '串口已被占用，采集尚未开始。请关闭其他串口程序，工位会自动重试。';
      break;
    default: return;
  }
  const description = translate(message);
  return {label:translate(label), holder, description, detail:[holder, description].filter(Boolean).join(' · ')};
}

export function captureWarning(board: Board, translate: Translate) {
  const conflict = serialWarning(board, translate);
  if (conflict) return conflict;
  // An archive only has last_dev. Do not flag its old failures.
  if (!board.alive && board.dev && (board.fail_count ?? 0) > 0) {
    const description = translate('请在工位电脑上检查转接器驱动和串口设置。工位会自动重试。');
    return {label:translate('串口打开失败'), holder:'', description, detail:description};
  }
}
