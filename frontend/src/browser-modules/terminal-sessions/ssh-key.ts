import type {SshEnableReceipt, SshKeyRequest, SshKeyRestore} from '../tasks/model';
import {sshRestoreText} from '../tasks/ssh-restore';

const {h} = window.preact;

export interface SshSettings {
  saved?: boolean;
  user?: string;
  needs_credentials?: boolean;
  os_family?: string;
  key_management?: boolean;
  key_status?: 'ready' | 'pending' | 'error';
  key_user?: string;
  key_fingerprint?: string;
  key_auto_restore?: boolean;
  key_restore?: SshKeyRestore;
}

export interface KeyPrompt {
  user: string;
  fingerprint: string;
  status: SshSettings['key_status'];
  autoRestore: boolean;
  requestedRestore?: boolean;
  preferenceNotice?: string;
  restore?: SshKeyRestore;
  confirm?: boolean;
  busy?: SshKeyRequest['ssh_key_action'];
  notice?: string;
  error?: string;
  loginError?: string;
  unknown?: boolean;
  taskId?: string;
}

const fingerprintPattern = /^SHA256:[A-Za-z0-9+/]{43}$/;
export const validKeyUser = (value: string) => /^[a-zA-Z_][a-zA-Z0-9_.-]{0,63}$/.test(value);

export function keyPrompt(config: SshSettings): KeyPrompt {
  const fingerprint = config.key_fingerprint || '';
  const user = config.key_user || config.user || 'root';
  const recorded = config.key_status === 'ready' || config.key_status === 'pending';
  const invalid = recorded ? !fingerprintPattern.test(fingerprint) || !config.key_user || !validKeyUser(user)
      || config.key_status === 'ready' && (!config.saved || config.user !== user || config.needs_credentials)
    : !!(fingerprint || config.key_user || config.key_status);
  return {user, fingerprint, status:invalid ? 'error' : config.key_status,
    autoRestore:config.key_auto_restore !== false, restore:config.key_restore};
}

export function keyConfirmed(request: SshKeyRequest, result?: {ok?: boolean; ssh_enable_receipt?: SshEnableReceipt} | null) {
  const receipt = result?.ssh_enable_receipt;
  if (result?.ok !== true || receipt?.state !== 'exited' || receipt.key_action !== request.ssh_key_action
      || receipt.key_user !== request.ssh_user || !fingerprintPattern.test(receipt.key_fingerprint || '')
      || request.ssh_key_fingerprint && receipt.key_fingerprint !== request.ssh_key_fingerprint) return false;
  if (request.ssh_key_action === 'preference')
    return receipt.channel === 'station' && receipt.key_status === 'saved'
      && typeof receipt.key_auto_restore === 'boolean' && receipt.key_auto_restore === request.ssh_key_auto_restore;
  if (receipt.channel !== 'adb' && receipt.channel !== 'uart') return false;
  if (request.ssh_key_action === 'remove') return receipt.key_status === 'removed';
  return receipt.key_status === 'verified'
    && (receipt.key_auto_restore === undefined || receipt.key_auto_restore === request.ssh_key_auto_restore);
}

export function KeyPanel({model, connect, configure, toggleRestore, confirm, tasks}: {
  model: KeyPrompt;
  connect(): void;
  configure(action: SshKeyRequest['ssh_key_action']): void;
  toggleRestore(enabled: boolean): void;
  confirm(remove: boolean): void;
  tasks(id?: string): void;
}) {
  const {status, busy, unknown, restore} = model;
  const error = model.error || model.loginError;
  const ready = status === 'ready', saved = ready || status === 'pending';
  const blocked = !!(busy || unknown);
  const pending = restore?.status === 'waiting' || restore?.status === 'restoring' ? ''
    : restore?.status === 'unconfirmed' ? '请先核对刷机任务和板上公钥，再继续操作。'
    : restore ? '请核对新系统的账号和 SSH 服务，再点「重新配置并验证」。'
    : '公钥尚未验证。请核对 SSH 服务和账号权限，再重新配置或移除。';
  const state = busy ? '处理中' : unknown ? '结果待核对' : status === 'error' ? '配置异常' : ready && error ? '需要检查'
    : ready ? '已验证' : status === 'pending' ? '待验证' : '未配置';
  return h('section', {id:'ssh-key-setup', 'aria-labelledby':'ssh-key-title'},
    h('div', {className:'ssh-key-head'},
      h('strong', {id:'ssh-key-title'}, 'SSH 免密登录'),
      h('span', {id:'ssh-key-state', 'data-verified':ready && !blocked && !error}, state)),
    status === 'error' ? h('p', {role:'alert'}, '无法读取工位密钥。请检查工位存储权限，再打开 SSH 设置。') :
    h('div', null,
      h('p', null, '工位将公钥写入板上账号，私钥只保存在本工位。验证通过后，终端和已授权任务优先用密钥登录。'),
      h('p', null, '工位先通过已授权的 USB ADB 读取当前 IP，ADB 不可用时尝试串口。写入公钥需要目标账号、root 或免密 sudo 权限。原密码和 SSH 服务配置保持不变。'),
      h('div', {className:'ssh-key-row'},
        h('label', {htmlFor:'ssh-key-user'}, '板上账号'),
        h('input', {id:'ssh-key-user', type:'text', spellcheck:false, autoComplete:'off', autoCapitalize:'none', maxLength:64,
          value:model.user, readOnly:saved || blocked, 'data-i18n-ignore':'',
          onInput:(event: import('preact').TargetedEvent<HTMLInputElement>) => {
            if (!saved && !blocked) model.user = event.currentTarget.value;
          }}),
        ready && !model.confirm && h('button', {type:'button', id:'ssh-key-connect', className:'pri', disabled:blocked,
          onClick:connect}, '免密连接'),
        !ready && !model.confirm && h('button', {type:'button', id:'ssh-key-install', className:'pri', disabled:blocked,
          onClick:() => configure('install')}, saved ? '重新配置并验证' : '配置并验证')),
      saved && h('div', {className:'ssh-key-fingerprint'}, h('span', null, '公钥指纹'),
        h('code', {'data-i18n-ignore':''}, model.fingerprint)),
      h('div', {className:'ssh-key-restore-option'},
        h('label', null,
          h('input', {id:'ssh-key-auto-restore', type:'checkbox', disabled:blocked || !!model.confirm,
            checked:model.requestedRestore ?? model.autoRestore, 'aria-describedby':'ssh-key-restore-help',
            onChange:(event: import('preact').TargetedEvent<HTMLInputElement>) => toggleRestore(event.currentTarget.checked)}),
          '刷机后自动恢复免密登录'),
        h('p', {id:'ssh-key-restore-help'}, '本板刷写系统后，工位会把已验证的公钥写回原账号，并验证登录。',
          saved ? '切换开关只更新工位设置。' : '随本次配置保存。'),
        model.preferenceNotice && h('p', {id:'ssh-key-preference-notice', role:'status'}, model.preferenceNotice)),
      restore && h('div', {id:'ssh-key-restore', role:'status', 'data-status':restore.status},
        h('strong', null, '刷机后免密登录'),
        restore.task_id && h('button', {type:'button', id:'ssh-key-restore-task',
          disabled:!!busy, onClick:() => tasks(restore.task_id)}, '查看刷机任务'),
        h('span', null, sshRestoreText(restore))),
      model.confirm && h('p', {role:'alert'}, '只移除此工位在该账号下的公钥。已建立的会话保持连接，后续连接恢复使用原有登录设置。'),
      h('p', {id:'ssh-key-status', role:'status', className:error || unknown ? 'ssh-key-warning' : model.notice ? 'ssh-key-notice' : ''},
        busy === 'install' ? '正在核对当前 IP、配置公钥并验证 SSH 登录…' : busy === 'remove' ? '正在移除本工位的公钥…'
          : busy === 'preference' ? '正在保存自动恢复设置…' : error || model.notice
          || (status === 'pending' && !unknown ? pending : '')),
      unknown && h('p', null, '请先查看原任务并确认板端操作已停止，避免重复提交。'),
      h('div', {className:'ssh-key-actions'},
        (model.taskId || unknown) && h('button', {type:'button', id:'ssh-key-tasks', onClick:() => tasks(model.taskId)}, model.taskId ? '任务详情' : '查看任务记录'),
        ready && !model.confirm && h('button', {type:'button', id:'ssh-key-install', disabled:blocked,
          onClick:() => configure('install')}, '重新配置并验证'),
        saved && !model.confirm && h('button', {type:'button', id:'ssh-key-remove', disabled:blocked,
          onClick:() => confirm(true)}, '移除公钥'),
        model.confirm && h('button', {type:'button', id:'ssh-key-cancel', onClick:() => confirm(false)}, '取消'),
        model.confirm && h('button', {type:'button', id:'ssh-key-confirm', disabled:blocked,
          onClick:() => configure('remove')}, '确认移除公钥'))));
}
