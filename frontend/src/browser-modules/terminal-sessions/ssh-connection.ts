const {h, render, Fragment, createRef} = window.preact;
import type {Session} from './model';
import type {SshKeyRequest, Task, TaskFailure, TaskResult} from '../tasks/model';
import {KeyPanel, keyConfirmed, keyPrompt, validKeyUser, type KeyPrompt, type SshSettings} from './ssh-key';
const {byId: $, fetch, showTerminalStatus} = window.DeckLabUI;

interface SessionTarget {
  key: string;
  serial?: string;
  connectionId?: string;
  connecting?: boolean;
  sshUserHint?: string;
}
interface SshBoard {
  label?: string; dev?: string; serial?: string;
  management_mode?: string; connection_id?: string;
  ssh_settings?: SshSettings;
}
interface SshCredentials {ssh_user: string; ssh_password: string}
interface SshResult {
  ok?: boolean; error?: string; code?: string; ssh_user?: string; sid?: string; ip?: string;
  ssh_credentials_saved?: boolean; ssh_credentials_note?: string; device_key?: string; serial?: string;
  collaborator?: Session['collaborator'];
}
interface SshOptions<View extends SessionTarget> {
  board(key: string): SshBoard | undefined;
  currentView(): View | null;
  currentConnection(view: View, connectionId: View['connectionId']): boolean;
  selectTerminalSerial(): View | null;
  stageSerialCommand(command: string): string;
  copyText(text: string, silent: boolean): boolean;
  run(view: View, credentials?: SshCredentials): Promise<SshResult | null>;
  manageKey(view: View, request: SshKeyRequest): Promise<TaskResult | null>;
  showTasks(view: View, id?: string): void;
  refreshTabs(): void;
  showFailure(view: View, text: string, taskId?: string): void;
  adopt(view: View, key: string, serial?: string): void;
  sessions(): Session[];
  open(sid: string): void;
  poll(): Promise<void> | void;
}

function errorMessage(error: unknown) {
  return error instanceof Error ? error.message : String(error);
}

function CredentialFields({message, user, password, cancel, keyMode, busy}: {
  message: string; user: import('preact').Ref<HTMLInputElement>; password: import('preact').Ref<HTMLInputElement>;
  keyMode: boolean; busy: boolean;
  cancel(): void;
}) {
  return h(Fragment, null,
    h('div', {className:'ssh-credentials-fields'},
      h('label', null, 'SSH 用户', h('input', {id:'ssh-credentials-user', type:'text', autoComplete:'username', ref:user,
        maxLength:128, required:true, spellcheck:false, 'data-i18n-ignore':''})),
      h('label', null, 'SSH 密码', h('input', {id:'ssh-credentials-password', type:'password', autoComplete:'off', ref:password,
        maxLength:4096, 'data-i18n-ignore':''}))),
    h('p', {id:'ssh-credentials-status', role:'status'}, message),
    h('div', {className:'ft-actions'},
      h('button', {id:'ssh-credentials-cancel', type:'button', onClick:cancel}, '取消'),
      h('button', {id:'ssh-credentials-connect', className:keyMode ? '' : 'pri', disabled:busy, type:'submit'},
        keyMode ? '使用密码连接' : '使用此账号连接')));
}

const rootGuideSteps = [
  {id:'passwd', title:'1. 设置 root 密码', copy:'复制改密命令', command:'sudo passwd root',
    note:'sudo 提示时输入当前普通用户密码；随后按提示输入两次你选择的 root 新密码。'},
  {id:'edit', title:'2. 编辑 SSH 服务配置', copy:'复制编辑命令', command:'sudoedit /etc/ssh/sshd_config'},
  {id:'config', title:'配置片段', copy:'复制配置片段', command:'PermitRootLogin yes\nPasswordAuthentication yes'},
  {id:'restart', title:'3. 检查并重启 SSH', copy:'复制检查和重启命令', command:'sudo /usr/sbin/sshd -t && sudo systemctl restart ssh'},
  {id:'check', title:'4. 确认生效配置', copy:'复制验证命令',
    command:"sudo /usr/sbin/sshd -T | grep -E '^(permitrootlogin|passwordauthentication) '"},
] as const;

function SshRootGuide({open, loading, script, notice, toggle, preview, copyPreview, stage, copy}: {
  open: boolean; loading: boolean; script: string; notice: string;
  toggle(value: boolean): void; preview(): void; copyPreview(): void; stage(command: string): void; copy(command: string): void;
}) {
  return h('details', {id:'ssh-root-guide', className:'ssh-root-guide', open,
    onToggle:(event: import('preact').TargetedEvent<HTMLDetailsElement>) => toggle(event.currentTarget.open)},
    h('summary', null, '需要 root 密码登录？'),
    h('p', null, '普通 SSH 用户可直接连接。需要 root 密码登录时，先在板上启用对应策略，再到上方验证并保存账号。'),
    h('p', null, 'Debian / Ubuntu 已运行 OpenSSH 时，优先使用本板已授权的 USB ADB。ADB 无需输入板端账号密码，配置命令需要 root 或免密 sudo。点击后可预览命令，执行时会检查配置并重新加载 SSH 服务，沿用已有 root 密码。'),
    h('button', {id:'ssh-root-adb', type:'button', disabled:loading, onClick:preview}, '预览 ADB 配置命令'),
    h('div', {id:'ssh-root-adb-preview', hidden:!script},
      h('pre', {id:'ssh-root-adb-script', 'data-i18n-ignore':''}, script),
      h('button', {id:'ssh-root-adb-copy', type:'button', onClick:copyPreview}, '复制到剪贴板')),
    h('p', null, '没有可用的 ADB 时，在串口用该镜像提供的 root 账号密码或有 sudo 权限的账号登录。已是 root 时省略 sudo，编辑器可用 vi。仅在需要设置新密码时执行第一步。'),
    h('p', null, '请分步执行，完成当前命令的密码输入并返回 shell 后，再执行下一步。不要将整份指引一次性粘贴到串口。'),
    rootGuideSteps.map(step => h(Fragment, {key:step.id},
      step.id === 'config' && h('p', null, '将以下两项放在配置文件开头、Include 之前，然后保存退出。'),
      h('div', {className:'ssh-root-step'},
        h(step.id === 'config' ? 'span' : 'strong', null, step.title),
        step.id !== 'config' && h('button', {id:'ssh-root-stage-' + step.id, type:'button',
          onClick:() => stage(step.command)}, '填入串口'),
        h('button', {id:'ssh-root-copy-' + step.id, type:'button', onClick:() => copy(step.command)}, step.copy)),
      step.id === 'passwd' && h('p', null, step.note),
      h('pre', null, h('code', {id:'ssh-root-command-' + step.id}, step.command)))),
    h('p', null, '确认两项均为 yes 后，在上方填写 root 和刚设置的密码重试。'),
    h('p', {id:'ssh-root-copy-status', role:'status'}, notice));
}

function create<View extends SessionTarget>(options: SshOptions<View>) {
  const dialog = $('ssh-credentials-dialog') as HTMLDialogElement;
  const user = createRef<HTMLInputElement>(), password = createRef<HTMLInputElement>();
  const connecting = new Map<View['connectionId'], {view: View}>();
  type Prompt = {
    view: View; connectionId: View['connectionId']; title: string; savedStatus: string;
    key?: KeyPrompt; serial?: string;
    message: string; guideOpen: boolean; script?: string; preview?: AbortController; guideNotice: string;
  };
  let prompt: Prompt | null = null;

  function paintPrompt() {
    const state = prompt;
    const key = state?.key;
    render(h(Fragment, null,
      h('div', {className:'agent-share-head'}, h('strong', {id:'ssh-credentials-title'}, 'SSH 连接设置'),
        h('button', {id:'ssh-credentials-close', type:'button', 'aria-label':'关闭', onClick:close}, '关闭')),
      h('p', {key:state?.connectionId, id:'ssh-credentials-target', className:'ssh-credentials-target',
        'data-i18n-ignore':''}, state?.title || ''),
      state && key && h(KeyPanel, {
        model:key,
        connect:() => {
          if (!currentKey(state, key) || key.status !== 'ready') return;
          close();
          void connect(state.view);
        },
        configure:action => { void manageKey(state, key, action); },
        toggleRestore:enabled => {
          if (!currentKey(state, key) || key.confirm) return;
          key.requestedRestore = enabled;
          if (key.fingerprint) void manageKey(state, key, 'preference');
          else paintPrompt();
        },
        confirm:remove => {
          if (!currentKey(state, key)) return;
          key.confirm = remove;
          paintPrompt();
        },
        tasks:id => {
          if (!isOpen(state) || key !== state.key) return;
          close();
          options.showTasks(state.view, id);
        },
      }),
      key && h('strong', {className:'ssh-password-title'}, '密码登录'),
      h('p', {id:'ssh-credentials-intro'}, key
        ? '密码连接成功后，服务端会保存此账号和密码。已启用的密钥仍优先使用。'
        : '连接成功后，服务端按已识别设备保存账号和密码，后续连接自动使用；不修改板端账号。'),
      h('p', {id:'ssh-credentials-saved-status'}, !key && state?.savedStatus || ''),
      h('form', {id:'ssh-credentials-form', onSubmit:submit},
        h(CredentialFields, {message:state?.message || '', user, password, cancel:close, keyMode:!!key, busy:!!key?.busy})),
      h(SshRootGuide, {
        open:!!state?.guideOpen, loading:!!state?.preview, script:state?.script || '', notice:state?.guideNotice || '',
        toggle:open => {
          if (!isOpen(state) || state.guideOpen === open) return;
          state.guideOpen = open;
          paintPrompt();
        },
        preview:() => { if (isOpen(state)) void loadPreview(state); },
        copyPreview:() => { if (isOpen(state)) copyPreview(state); },
        copy:command => {
          if (!isOpen(state)) return;
          state.guideNotice = options.copyText(command, true) ? '已复制，请在串口中分步执行' : '复制失败，请手动选择命令';
          paintPrompt();
        },
        stage:command => {
          if (!isOpen(state)) return;
          state.guideNotice = options.stageSerialCommand(command);
          paintPrompt();
        },
      })), dialog);
  }

  function settings(view: View) {
    const board = options.board(view.key);
    const config = board?.ssh_settings;
    const manual = config?.needs_credentials === true;
    return {saved:!!board?.serial && config?.saved === true, key:readKey(view)?.status, manual, family:config?.os_family,
      user:manual ? '' : (typeof config?.user === 'string' && config.user) || view.sshUserHint || 'root'};
  }
  function isOpen(state: Prompt | null): state is Prompt {
    return !!state && state === prompt && (!state.key || state.serial === state.view.serial)
      && options.currentConnection(state.view, state.connectionId);
  }
  function close() {
    prompt?.preview?.abort();
    prompt = null;
    if (password.current) password.current.value = '';
    if (user.current) user.current.value = '';
    paintPrompt();
    if (dialog.open) dialog.close();
  }
  function open(previous: View | null, username?: string, message = '', keyError = false) {
    if (!previous || previous.connecting || !options.currentConnection(previous, previous.connectionId)) return;
    const view = options.selectTerminalSerial();
    if (!view || view.key !== previous.key || !options.currentConnection(view, previous.connectionId)) return;
    const board = options.board(view.key);
    if (!board) return;
    const config = settings(view);
    close();
    const savedStatus = !board.serial ? '连接时先核实设备身份，确认后按板号保存账号。'
      : config.saved ? '服务端已保存此设备的 SSH 账号；如需更改，请重新填写账号和密码。密码不会回传到页面。'
        : '此设备尚未保存 SSH 账号；首次连接成功后自动保存。';
    const key = readKey(view);
    if (key && keyError) { key.loginError = message; message = ''; }
    const title = (board.label || board.dev || view.key) + (key ? ' · SN ' + view.serial : '');
    prompt = {view, connectionId:view.connectionId, serial:view.serial, title, savedStatus, key, message, guideOpen:false, guideNotice:''};
    paintPrompt();
    dialog.open = true;
    dialog.scrollTop = 0;
    if (user.current) {
      user.current.value = username || config.user;
      if (!key || message || key.status === 'error') user.current.focus();
      else $(key.status === 'ready' ? 'ssh-key-connect' : 'ssh-key-user').focus();
    }
  }

  function readKey(view: View) {
    const board = options.board(view.key);
    if (!view.serial || !view.connectionId || board?.serial !== view.serial || board.connection_id !== view.connectionId
        || board.management_mode === 'port' || board.ssh_settings?.key_management !== true) return;
    return keyPrompt(board.ssh_settings);
  }

  function settingsChanged(key: KeyPrompt, live: KeyPrompt) {
    return key.status !== live.status || key.fingerprint !== live.fingerprint
      || key.autoRestore !== live.autoRestore || !!key.status && key.user !== live.user;
  }

  function currentKey(state: Prompt, key: KeyPrompt) {
    if (!isOpen(state) || key !== state.key || key.busy || key.unknown || state.view.connecting
        || connecting.has(state.connectionId)) return false;
    const live = readKey(state.view);
    if (!live || settingsChanged(key, live)) {
      check();
      return false;
    }
    return key.status !== 'error';
  }

  async function manageKey(state: Prompt, key: KeyPrompt, action: SshKeyRequest['ssh_key_action']) {
    if (!currentKey(state, key) || action === 'remove' && (!key.confirm || !key.fingerprint)) return;
    if (action === 'preference' && (!key.fingerprint || key.requestedRestore === undefined)) return;
    if (!validKeyUser(key.user)) {
      key.error = '请输入有效的 Linux 用户名，最多 64 个字符，不能包含空格。';
      paintPrompt();
      $('ssh-key-user').focus();
      return;
    }
    const request: SshKeyRequest = {ssh_key_action:action, ssh_user:key.user, ssh_key_fingerprint:key.fingerprint};
    if (action !== 'remove') request.ssh_key_auto_restore = key.requestedRestore ?? key.autoRestore;
    key.confirm = false;
    key.busy = action;
    key.error = key.notice = key.taskId = key.preferenceNotice = undefined;
    if (password.current && action !== 'preference') password.current.value = '';
    connecting.set(state.connectionId, {view:state.view});
    state.view.connecting = true;
    options.refreshTabs();
    paintPrompt();
    let receipt: TaskResult['ssh_enable_receipt'];
    try {
      const result = await options.manageKey(state.view, request);
      if (keyConfirmed(request, result)) receipt = result?.ssh_enable_receipt;
      else key.unknown = true;
    } catch (cause) {
      const failure = cause as TaskFailure;
      key.error = errorMessage(cause);
      key.taskId = failure.taskId;
      const task = failure.task as Task | undefined;
      key.unknown = failure.submissionUnknown || task?.outcome === 'unknown'
        || task?.result?.ssh_enable_receipt?.state === 'unconfirmed';
    } finally {
      await options.poll();
      connecting.delete(state.connectionId);
      state.view.connecting = false;
      if (options.currentConnection(state.view, state.connectionId)) options.refreshTabs();
      if (isOpen(state) && state.key === key) {
        const live = readKey(state.view);
        if (!live) { close(); return; }
        if (!live.status) live.user = key.user;
        // A station preference update never tests the SSH login.
        if (action === 'preference' && key.fingerprint === live.fingerprint && key.user === live.user)
          live.loginError = key.loginError;
        if (receipt) {
          const matches = live.fingerprint === receipt.key_fingerprint && live.user === key.user
            && live.autoRestore === request.ssh_key_auto_restore;
          if (action === 'install' && live.status === 'ready' && matches)
            live.notice = 'SSH 登录验证通过，后续连接将优先使用密钥。';
          else if (action === 'preference' && matches && (live.status === 'ready' || live.status === 'pending'))
            live.preferenceNotice = live.autoRestore ? '已开启刷机后自动恢复。' : '已关闭自动恢复。下次刷写系统后，请重新配置并验证。';
          else if (action === 'remove' && !live.status)
            live.notice = '已移除此工位的公钥。';
          else {
            live.unknown = true;
            live.error = '任务已完成，当前设置与回执不一致，请刷新核对。';
          }
        } else {
          if (!live.status && action === 'install') live.requestedRestore = key.requestedRestore;
          live.error = key.error;
          live.taskId = key.taskId;
          live.unknown = key.unknown;
        }
        state.key = live;
        paintPrompt();
      }
    }
  }

  function check() {
    const state = prompt;
    if (!state) return;
    if (!isOpen(state)) { close(); return; }
    if (!state.key || state.key.busy) return;
    const live = readKey(state.view);
    if (!live) { close(); return; }
    if (settingsChanged(state.key, live)) {
      live.unknown = state.key.unknown;
      live.taskId = state.key.taskId;
      live.error = state.key.error;
      if (state.key.fingerprint === live.fingerprint && state.key.user === live.user)
        live.loginError = state.key.loginError;
      live.notice = '工位的 SSH 配置已更新，请核对当前账号和指纹。';
      state.key = live;
      paintPrompt();
    } else {
      const old = state.key.restore, next = live.restore;
      if (old?.task_id === next?.task_id && old?.status === next?.status
          && old?.channel === next?.channel && old?.message === next?.message) return;
      state.key.restore = next;
      paintPrompt();
    }
  }

  async function connect(view: View | null, credentials?: SshCredentials) {
    if (!view || connecting.has(view.connectionId) || !options.currentConnection(view, view.connectionId)) return;
    const config = settings(view);
    if (!credentials && config.manual) {
      open(view, '', config.family === 'buildroot'
        ? '尚未确认这块 Buildroot 板已启动 SSH。可先识别设备，或填写已配置的 SSH 账号。'
        : '请填写已在 Debian 上创建并允许 SSH 登录的用户。');
      return;
    }
    const connectionId = view.connectionId;
    const submittedUser = credentials?.ssh_user;
    const attempt = {view};
    connecting.set(connectionId, attempt);
    view.connecting = true;
    options.refreshTabs();
    showTerminalStatus(' 正在建立 SSH 会话…');
    try {
      const request = options.run(view, credentials);
      credentials = undefined;
      const result = await request;
      view = attempt.view;
      if (!options.currentConnection(view, connectionId)) return;
      if (!result?.ok || !result.sid) throw Object.assign(new Error(result?.error || '建立 SSH 会话失败'), {result});
      if (result.ssh_credentials_saved) {
        const board = options.board(view.key);
        const username = submittedUser || settings(view).user;
        if (board?.serial && board.ssh_settings?.key_status !== 'ready')
          board.ssh_settings = {...board.ssh_settings, saved:true, user:username, needs_credentials:false};
        view.sshUserHint = username;
      }
      if (result.device_key) options.adopt(view, result.device_key, result.serial);
      const sessions = options.sessions();
      if (!sessions.some(session => session.sid === result.sid))
        sessions.push({sid:result.sid, kind:'ssh', ip:result.ip, collaborator:result.collaborator});
      options.open(result.sid);
      showTerminalStatus(' 已连接 ' + (result.ip || '') + (result.ssh_credentials_saved
        ? ' · SSH 账号已保存' : result.ssh_credentials_note ? ' · ' + result.ssh_credentials_note : ''));
      options.poll();
    } catch (cause) {
      view = attempt.view;
      if (!options.currentConnection(view, connectionId)) return;
      const error = cause as Error & {result?: SshResult; submissionUnknown?: boolean; taskId?: string};
      const result = error.result;
      if (!view.serial && result?.serial && result?.device_key) {
        options.adopt(view, result.device_key, result.serial);
        const current = options.currentView();
        if (!current || !options.currentConnection(current, connectionId) || current.serial !== result.serial) return;
        view.connecting = false;
        view = attempt.view = current;
      }
      options.showFailure(view, error.submissionUnknown ? ' 连接可能仍在后台执行，请先查看任务记录'
        : ' 失败：' + errorMessage(cause), error.taskId);
      if (!error.submissionUnknown && result?.code === 'ssh-key-failed') {
        view.connecting = false;
        open(view, result.ssh_user, errorMessage(cause), true);
      } else if (!error.submissionUnknown && (result?.code === 'ssh-authentication-failed' || result?.code === 'ssh-credentials-required')) {
        view.connecting = false;
        view.sshUserHint = result.ssh_user || view.sshUserHint;
        const required = result.code === 'ssh-credentials-required';
        open(view, required ? '' : view.sshUserHint, required ? '请填写该系统的 SSH 用户和密码' : 'SSH 认证失败，请填写账号和密码后重试');
      }
    } finally {
      connecting.delete(connectionId);
      attempt.view.connecting = false;
      if (options.currentConnection(attempt.view, connectionId)) options.refreshTabs();
    }
  }

  function followArchive(previous: View | null, board: SshBoard & {key: string; connection_id?: string; alive?: boolean},
                         selected: View | null) {
    const attempt = connecting.get(board.connection_id);
    if (attempt && previous === attempt.view && !previous.serial && board.alive && board.serial &&
        selected?.key === board.key && options.currentConnection(selected, board.connection_id)) {
      previous.connecting = false;
      attempt.view = selected;
      selected.connecting = true;
      options.refreshTabs();
    }
  }

  function submit(event: SubmitEvent) {
    event.preventDefault();
    const state = prompt;
    if (!isOpen(state)) { close(); return; }
    if (state.view.connecting) return;
    const username = user.current?.value.trim();
    if (!username) {
      state.message = '请填写 SSH 用户名';
      paintPrompt();
      user.current?.focus();
      return;
    }
    const credentials = {ssh_user:username, ssh_password:password.current?.value || ''};
    close();
    void connect(state.view, credentials);
  }

  async function loadPreview(state: Prompt) {
    if (state.preview) return;
    const controller = new AbortController();
    state.preview = controller;
    state.guideNotice = '正在读取配置…';
    paintPrompt();
    try {
      const response = await fetch('/static/root-ssh-policy.sh', {cache:'no-store', signal:controller.signal});
      if (!response.ok) throw new Error();
      const command = await response.text();
      if (!isOpen(state)) return;
      state.script = command;
      state.guideNotice = '';
    } catch {
      if (isOpen(state)) state.guideNotice = '无法读取配置命令，请重试。';
    } finally {
      if (isOpen(state)) {
        state.preview = undefined;
        paintPrompt();
      }
    }
  }
  function copyPreview(state: Prompt) {
    if (!state.script) return;
    const bytes = new TextEncoder().encode(state.script);
    const command = "printf %s '" + btoa(String.fromCharCode(...bytes)) + "' | base64 -d | sh";
    state.guideNotice = options.copyText(command, true) ? '已复制，请在本板 ADB 会话中核对后执行' : '复制失败，请手动选择命令';
    paintPrompt();
  }
  dialog.addEventListener('cancel', close);
  dialog.addEventListener('close', () => { if (!dialog.open) close(); });
  paintPrompt();
  return {settings, open, close, connect, followArchive, check};
}

export {create};
