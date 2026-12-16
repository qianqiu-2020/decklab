import type {SshKeyRestore} from './model';

export const sshRestorePhases = {
  'waiting-ssh-restore':'等待新系统启动后恢复 SSH 免密登录',
  'restoring-ssh-key':'正在恢复 SSH 免密登录',
};

export function sshRestoreText(restore: SshKeyRestore) {
  const labels = {waiting:'等待新系统启动', restoring:'正在恢复', verified:'已恢复并验证',
    failed:'恢复失败', unconfirmed:'恢复结果待核对', skipped:'已跳过'};
  const label = Object.prototype.hasOwnProperty.call(labels, restore.status) ? labels[restore.status] : '状态未知';
  const channel = restore.channel === 'adb' ? 'USB ADB' : restore.channel === 'uart' ? '串口' : '';
  const translate = (s: string) => window.DeckLabI18n?.translate(s) || s;
  return [label, channel, restore.message || ''].filter(Boolean).map(translate).join(' · ');
}
