const deckLabSshConnection = (function (browser: Window) {
  'use strict';
  const {h, render, Fragment, createRef} = browser.preact;
  const {byId: $, fetch, showTerminalStatus} = browser.DeckLabUI;

  interface SessionTarget {
    key: string;
    serial?: string;
    connectionId?: string;
    connecting?: boolean;
    sshUserHint?: string;
  }
  interface SshBoard {
    label?: string; dev?: string; serial?: string;
    ssh_settings?: {saved?: boolean; user?: string; needs_credentials?: boolean; os_family?: string};
  }
  interface SshCredentials {ssh_user: string; ssh_password: string}
  interface SshResult {
    ok?: boolean; error?: string; code?: string; ssh_user?: string; sid?: string; ip?: string;
    ssh_credentials_saved?: boolean; ssh_credentials_note?: string; device_key?: string; serial?: string;
  }
  interface SshOptions<View extends SessionTarget> {
    board(key: string): SshBoard | undefined;
    currentView(): View | null;
    currentConnection(view: View, connectionId: View['connectionId']): boolean;
    selectTerminalSerial(): View | null;
    stageSerialCommand(command: string): string;
    copyText(text: string, silent: boolean): boolean;
    run(view: View, credentials?: SshCredentials): Promise<SshResult | null>;
    refreshTabs(): void;
    showFailure(view: View, text: string, taskId?: string): void;
    adopt(view: View, key: string, serial?: string): void;
    sessions(): {sid: string; kind: string; ip?: string}[];
    open(sid: string): void;
    poll(): void;
  }

  function errorMessage(error: unknown) {
    return error instanceof Error ? error.message : String(error);
  }

  function CredentialFields({message, user, password, cancel}: {
    message: string; user: import('preact').Ref<HTMLInputElement>; password: import('preact').Ref<HTMLInputElement>;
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
        h('button', {id:'ssh-credentials-connect', className:'pri', type:'submit'}, '使用此账号连接')));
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
      message: string; guideOpen: boolean; script?: string; preview?: AbortController; guideNotice: string;
    };
    let prompt: Prompt | null = null;

    function paintPrompt() {
      const state = prompt;
      render(h(Fragment, null,
        h('div', {className:'agent-share-head'}, h('strong', {id:'ssh-credentials-title'}, 'SSH 连接设置'),
          h('button', {id:'ssh-credentials-close', type:'button', 'aria-label':'关闭', onClick:close}, '关闭')),
        h('p', {id:'ssh-credentials-target', className:'ssh-credentials-target', 'data-i18n-ignore':''}, state?.title || ''),
        h('p', {id:'ssh-credentials-intro'}, '连接成功后，服务端按已识别设备保存账号和密码，后续连接自动使用；不修改板端账号。'),
        h('p', {id:'ssh-credentials-saved-status'}, state?.savedStatus || ''),
        h('form', {id:'ssh-credentials-form', onSubmit:submit},
          h(CredentialFields, {message:state?.message || '', user, password, cancel:close})),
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
      return {saved:!!board?.serial && config?.saved === true, manual, family:config?.os_family,
        user:manual ? '' : (typeof config?.user === 'string' && config.user) || view.sshUserHint || 'root'};
    }
    function isOpen(state: Prompt | null): state is Prompt {
      return !!state && state === prompt && options.currentConnection(state.view, state.connectionId);
    }
    function close() {
      prompt?.preview?.abort();
      prompt = null;
      if (password.current) password.current.value = '';
      if (user.current) user.current.value = '';
      paintPrompt();
      if (dialog.open) dialog.close();
    }
    function open(previous: View | null, username?: string, message = '') {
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
      prompt = {view, connectionId:view.connectionId, title:board.label || board.dev || view.key,
        savedStatus, message, guideOpen:false, guideNotice:''};
      paintPrompt();
      dialog.open = true;
      if (user.current) {
        user.current.value = username || config.user;
        user.current.focus();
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
          if (board?.serial) board.ssh_settings = {saved:true, user:username};
          view.sshUserHint = username;
        }
        if (result.device_key) options.adopt(view, result.device_key, result.serial);
        const sessions = options.sessions();
        if (!sessions.some(session => session.sid === result.sid)) sessions.push({sid:result.sid, kind:'ssh', ip:result.ip});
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
        if (!error.submissionUnknown && (result?.code === 'ssh-authentication-failed' || result?.code === 'ssh-credentials-required')) {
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
      if (!isOpen(state) || state.view.connecting) { close(); return; }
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
    return {settings, open, close, connect, followArchive, check() { if (prompt && !isOpen(prompt)) close(); }};
  }

  return {create};
})(window);
