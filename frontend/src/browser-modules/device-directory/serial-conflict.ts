import type {Translate} from './model';

export interface SerialConflict {
  kind: 'reader' | 'lock' | 'busy' | 'access_denied';
  process?: string;
  pid?: number;
}

export function serialWarning(board: {serial_conflict?: SerialConflict; alive?: boolean}, translate: Translate) {
  const warning = board.serial_conflict;
  if (!warning) return;
  const holder = warning.pid ? [warning.process, 'PID ' + warning.pid].filter(Boolean).join(' · ') : '';
  let label: string, message: string;
  switch (warning.kind) {
    case 'access_denied':
      label = '串口访问被拒绝';
      message = '端口可能被占用，也可能缺少权限。请检查串口程序和访问权限，工位会自动重试。';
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
