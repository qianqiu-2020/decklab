import type {SshEnableReceipt, SshKeyRequest} from '../tasks/model';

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
}

export interface KeyPrompt {
  user: string;
  fingerprint: string;
  status: SshSettings['key_status'];
  confirm?: boolean;
  busy?: SshKeyRequest['ssh_key_action'];
  notice?: string;
  error?: string;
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
  return {user, fingerprint, status:invalid ? 'error' : config.key_status};
}

export function keyConfirmed(request: SshKeyRequest, result?: {ok?: boolean; ssh_enable_receipt?: SshEnableReceipt} | null) {
  const receipt = result?.ssh_enable_receipt;
  return result?.ok === true && receipt?.state === 'exited' && (receipt.channel === 'adb' || receipt.channel === 'uart')
    && receipt.key_action === request.ssh_key_action && receipt.key_user === request.ssh_user
    && receipt.key_status === (request.ssh_key_action === 'install' ? 'verified' : 'removed')
    && fingerprintPattern.test(receipt.key_fingerprint || '')
    && (!request.ssh_key_fingerprint || receipt.key_fingerprint === request.ssh_key_fingerprint);
}

export function KeyPanel({model, connect, configure, confirm, tasks}: {
  model: KeyPrompt;
  connect(): void;
  configure(action: SshKeyRequest['ssh_key_action']): void;
  confirm(remove: boolean): void;
  tasks(): void;
}) {
  const {status, busy, unknown, error} = model;
  const ready = status === 'ready', saved = ready || status === 'pending';
  const blocked = !!(busy || unknown);
  const state = busy ? '处理中' : unknown ? '结果待核对' : status === 'error' ? '配置异常' : ready && error ? '需要检查'
    : ready ? '已验证' : status === 'pending' ? '待验证' : '未配置';
  return h('section', {id:'ssh-key-setup', 'aria-labelledby':'ssh-key-title'},
    h('div', {className:'ssh-key-head'},
      h('strong', {id:'ssh-key-title'}, 'SSH 免密登录'),
      h('span', {id:'ssh-key-state', 'data-verified':ready && !blocked && !error}, state)),
    status === 'error' ? h('p', {role:'alert'}, '无法读取工位密钥。请检查工位存储权限，再打开 SSH 设置。') :
    h('div', null,
      h('p', null, '工位将公钥写入板上账号，私钥只保存在本工位。验证通过后，终端和已授权任务优先用密钥登录。'),
      h('p', null, '优先使用已授权的 USB ADB，不可用时尝试串口。需要目标账号、root 或免密 sudo 权限。保留已有密码和 SSH 服务配置。'),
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
      model.confirm && h('p', {role:'alert'}, '只移除此工位在该账号下的公钥。已建立的会话保持连接，后续连接恢复使用原有登录设置。'),
      h('p', {id:'ssh-key-status', role:'status', className:error || unknown ? 'ssh-key-warning' : model.notice ? 'ssh-key-notice' : ''},
        busy === 'install' ? '正在配置公钥并验证 SSH 登录…' : busy === 'remove' ? '正在移除本工位的公钥…'
          : error || model.notice || (status === 'pending' ? '公钥尚未验证。请核对 SSH 服务和账号权限，再重新配置或移除。' : '')),
      unknown && h('p', null, '请先查看原任务并确认板端操作已停止，避免重复提交。'),
      h('div', {className:'ssh-key-actions'},
        (model.taskId || unknown) && h('button', {type:'button', id:'ssh-key-tasks', onClick:tasks}, model.taskId ? '任务详情' : '查看任务记录'),
        ready && !model.confirm && h('button', {type:'button', id:'ssh-key-install', disabled:blocked,
          onClick:() => configure('install')}, '重新配置并验证'),
        saved && !model.confirm && h('button', {type:'button', id:'ssh-key-remove', disabled:blocked,
          onClick:() => confirm(true)}, '移除公钥'),
        model.confirm && h('button', {type:'button', id:'ssh-key-cancel', onClick:() => confirm(false)}, '取消'),
        model.confirm && h('button', {type:'button', id:'ssh-key-confirm', disabled:blocked,
          onClick:() => configure('remove')}, '确认移除公钥'))));
}
