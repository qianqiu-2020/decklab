(function (browser: Window) {
  'use strict';

  interface Controller {actor?: string; client_id?: string; scope?: string}
  interface TerminalState {controller?: Controller | null; control_revision?: number; release_supported?: boolean}
  interface Session {
    sid: string;
    kind: 'serial' | 'log' | 'ssh' | 'adb';
    actor?: string;
    ip?: string;
    label?: string;
    log_error?: string;
    persistent?: boolean;
    terminal_state?: TerminalState;
  }
  type ActivityKind = 'ssh' | 'adb';
  interface SessionActivity extends Omit<Session, 'kind'> {
    title?: string;
    status?: string;
    started: number;
    exit_code?: number | null;
  }
  interface DeviceEvent {action: string; detail?: string; ts: number; actor?: string}
  interface ActivityActions {
    isCurrent(): boolean;
    openLive(entry: SessionActivity, kind: ActivityKind): void;
    loadFiles(): Promise<string[]>;
    openArchive(file: string, label: string): void;
    fail(error: unknown): void;
  }
  interface ActivityProps {entry: SessionActivity; actions: ActivityActions}
  interface ActivityState {pending: boolean; days?: string[]}
  interface View {
    key: string;
    serial?: string;
    connectionId?: string;
    sid: string;
    kind: Session['kind'];
    readonly?: boolean;
    canTakeover?: boolean;
    sessionController?: Controller | null;
    returnController?: Controller | null;
    inputOwner?: Controller | null;
    controllerRevision?: number;
    sessionsSeq: number;
    inputQueue: unknown[];
    controlPending?: boolean;
    releaseSupported?: boolean;
    adbConnecting?: boolean;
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
  interface SshOptions {
    board(key: string): SshBoard | undefined;
    currentConnection(view: View, connectionId: View['connectionId']): boolean;
    selectTerminalSerial(): View | null;
    stageSerialCommand(command: string): string;
    copyText(text: string, silent: boolean): boolean;
    run(view: View, credentials?: SshCredentials): Promise<SshResult>;
    refreshTabs(): void;
    showFailure(view: View, text: string, taskId?: string): void;
    adopt(view: View, key: string, serial?: string): void;
    sessions(): Session[];
    open(sid: string): void;
    poll(): void;
  }

  interface ControlReceipt {
    ok?: boolean;
    error?: string;
    sid?: string;
    terminal_state?: TerminalState;
    terminal_writable?: boolean;
  }
  interface Options {
    current(): View | null;
    isCurrent(view: View | null): view is View;
    sessions(): Session[];
    setSessions(list: Session[]): void;
    open(sid: string): void;
    connectAdb(view: View): void;
    connectSsh(view: View): void;
    sshSaved(view: View): boolean;
    openSshSettings(view: View): void;
    setInputMode(view: View): void;
    updateState(view: View, receipt: ControlReceipt): void;
    loadSessions(): void;
    resize(): void;
  }

  const global = browser as Window & {
    DeckLabTerminalSessions: {create: typeof create; createSsh: typeof createSsh; renderActivity: typeof renderActivity};
    DeckLabUI: {clientId: string};
  };
  const {h, render, Fragment} = global.preact;
  const {byId: $, fetch} = global.DeckLabUI;

  const activityStates = new Map([['active','已连接'], ['closed','已关闭'], ['completed','已完成'],
    ['interrupted','已中断'], ['unknown','结果未知']]);
  const actionNames = new Map([
    ['desktop-adb','远程桌面 · ADB'], ['desktop-connection','远程桌面 · 连接决策'],
    ['identified','识别完成'], ['identify','识别请求'], ['identity-promoted','身份升级'],
    ['identity-corrected','身份更正'], ['identity-confirmed','身份确认'], ['identity-conflict-resolved','解除身份冲突'],
    ['boot-marker-initialized','初始化 /boot 标记'], ['rescue','串口自愈'], ['ssh-enable','启用 SSH'],
    ['session-takeover','人工介入终端'], ['ssh-auto-config','自动配置 SSH'], ['switch-armed','准备更换设备'],
    ['session-release','释放终端控制权'],
  ]);

  function ActivityMeta({timestamp, actor, result}: {timestamp: number; actor?: string; result?: string}) {
    return h('div', {className:'activity-meta'},
      h('span', {className:'actor'}, actor?.startsWith('device-agent/') ? '设备助手' : actor || 'service'),
      h('span', null, ' · ' + new Date(timestamp * 1000).toLocaleString(document.documentElement.lang || undefined)
        + (result ? ' · ' + result : '')));
  }

  class ActivityRow extends global.preact.Component<ActivityProps, ActivityState> {
    state: ActivityState = {pending:false};
    private firstDay = global.preact.createRef<HTMLButtonElement>();
    private opening = false;

    componentDidUpdate(_previous: ActivityProps, previous: ActivityState) {
      if (this.state.days !== previous.days) this.firstDay.current?.focus();
    }

    private async open(kind: ActivityKind, prefix: string, label: string) {
      const {entry, actions} = this.props;
      if (entry.status === 'active') { actions.openLive(entry, kind); return; }
      if (!actions.isCurrent() || this.opening) return;
      this.opening = true;
      this.setState({pending:true});
      try {
        const files = await actions.loadFiles();
        if (!actions.isCurrent()) return;
        const days = files.filter(file => file.startsWith(prefix) && /^\d{8}\.log$/.test(file.slice(prefix.length)))
          .sort().reverse();
        if (days.length === 1) actions.openArchive(days[0], label);
        else this.setState({days});
      } catch (error) {
        if (!actions.isCurrent()) return;
        this.opening = false;
        this.setState({pending:false});
        actions.fail(error);
      }
    }

    render({entry, actions}: ActivityProps, {pending, days}: ActivityState) {
      const kind = entry.sid.startsWith('adb') ? 'adb' : 'ssh';
      const prefix = kind + '-' + entry.sid + '-';
      const label = kind.toUpperCase() + ' 记录 · ' + (entry.actor || entry.sid);
      const target = entry.title === 'USB ADB' ? entry.ip || entry.sid : entry.title || entry.ip || entry.sid;
      const status = activityStates.get(entry.status || '') || entry.status || '';
      const result = status + (Number.isInteger(entry.exit_code) ? ' · 退出码 ' + entry.exit_code : '');
      return h('div', {className:'activity-row'},
        h('div', {className:'activity-main'}, h('code', null, kind.toUpperCase() + ' · ' + target),
          h(ActivityMeta, {timestamp:entry.started, actor:entry.actor, result}),
          pending ? h('div', {className:'activity-files', role:'status'}, days
            ? days.length ? days.map((file, index) => {
              const date = file.slice(prefix.length, -4).replace(/^(\d{4})(\d{2})(\d{2})$/, '$1-$2-$3');
              return h('button', {type:'button', key:file, ref:index === 0 ? this.firstDay : undefined,
                onClick:() => { if (actions.isCurrent()) actions.openArchive(file, label + ' · ' + date); }}, date);
            }) : '该会话没有可用日志' : null) : null),
        h('button', {type:'button', disabled:pending, hidden:!!days?.length, onClick:() => this.open(kind, prefix, label)},
          entry.status === 'active' ? '实时查看' : '查看记录'));
    }
  }

  function renderActivity(page?: {sessions: SessionActivity[]; events: DeviceEvent[]; revision: string; actions: ActivityActions} | string) {
    if (!page || typeof page === 'string') {
      const message = page || null;
      render(message, $('d-activity'));
      render(message, $('d-events'));
      return;
    }
    render(page.sessions.length ? page.sessions.map(entry =>
      h(ActivityRow, {key:page.revision + ':' + entry.sid, entry, actions:page.actions})) : '尚无终端会话记录', $('d-activity'));
    render(page.events.length ? page.events.map((entry, index) => h('div', {className:'activity-row', key:index},
      h('div', {className:'activity-main'}, h('strong', null, actionNames.get(entry.action) || entry.action),
        h(ActivityMeta, {timestamp:entry.ts, actor:entry.actor}),
        entry.detail ? h('code', null, entry.detail) : null))) : '尚无关键操作记录', $('d-events'));
  }
  const button = (id: string) => $(id) as HTMLButtonElement;

  function shared(kind: Session['kind']) { return kind === 'adb' || kind === 'ssh'; }
  function errorMessage(error: unknown) { return error instanceof Error ? error.message : String(error); }
  function owns(controller: Controller | null | undefined) {
    return controller?.actor === 'web' && controller.client_id === global.DeckLabUI.clientId;
  }
  function controllerName(controller: Controller | null | undefined) {
    const translate = global.DeckLabI18n?.translate || ((value: string) => value);
    if (!controller) return translate('空闲');
    const actor = controller.actor || '';
    if (actor === 'web') return translate(owns(controller) ? '当前页面' : '网页客户端')
      + (controller.client_id ? ' · ' + controller.client_id.slice(-6) : '');
    if (actor.startsWith('device-agent/')) return translate('设备助手') + ' · ' + actor.slice(-6);
    return actor;
  }
  function actionError(result: ControlReceipt) {
    const detail = result.error || '终端操作失败';
    const controller = result.terminal_state?.controller;
    return controller ? detail + ' · ' + controllerName(controller) : detail;
  }
  function controllerOn(view: View, session: Session) {
    return view.sid === session.sid && view.sessionController !== undefined
      ? view.sessionController : session.terminal_state?.controller;
  }

  function CredentialFields({message, cancel}: {message: string; cancel(): void}) {
    return h(Fragment, null,
      h('div', {className:'ssh-credentials-fields'},
        h('label', null, 'SSH 用户', h('input', {id:'ssh-credentials-user', type:'text', autoComplete:'username',
          maxLength:128, required:true, spellcheck:false, 'data-i18n-ignore':''})),
        h('label', null, 'SSH 密码', h('input', {id:'ssh-credentials-password', type:'password', autoComplete:'off',
          maxLength:4096, 'data-i18n-ignore':''}))),
      h('p', {id:'ssh-credentials-status', role:'status'}, message),
      h('div', {className:'ft-actions'},
        h('button', {id:'ssh-credentials-cancel', type:'button', onClick:cancel}, '取消'),
        h('button', {id:'ssh-credentials-connect', className:'pri', type:'submit'}, '使用此账号连接')));
  }

  function createSsh(options: SshOptions) {
    const form = $('ssh-credentials-form') as HTMLFormElement;
    const dialog = $('ssh-credentials-dialog') as HTMLDialogElement;
    const guide = $('ssh-root-guide') as HTMLDetailsElement;
    // Older Web installations have the fields in the HTML. Keep the form and guide in place.
    form.textContent = '';
    function renderFields(message: string) {
      render(h(CredentialFields, {message, cancel:close}), form);
    }
    renderFields('');
    const user = $('ssh-credentials-user') as HTMLInputElement;
    const password = $('ssh-credentials-password') as HTMLInputElement;
    const savedStatus = $('ssh-credentials-saved-status');
    const copyStatus = $('ssh-root-copy-status');
    const script = $('ssh-root-adb-script');
    const preview = $('ssh-root-adb-preview');
    type Prompt = {view: View; connectionId: View['connectionId']};
    let prompt: Prompt | null = null;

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
      prompt = null;
      preview.hidden = true;
      script.textContent = '';
      password.value = '';
      user.value = '';
      savedStatus.textContent = '';
      renderFields('');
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
      prompt = {view, connectionId:view.connectionId};
      $('ssh-credentials-target').textContent = board.label || board.dev || view.key;
      user.value = username || config.user;
      savedStatus.textContent = !board.serial ? '设备尚未识别，SSH 凭据仅用于本次连接'
        : config.saved ? '服务端已保存此设备的 SSH 账号；如需更改，请重新填写账号和密码。密码不会回传到页面。'
          : '此设备尚未保存 SSH 账号；首次连接成功后自动保存。';
      renderFields(message);
      copyStatus.textContent = '';
      guide.open = false;
      dialog.open = true;
      user.focus();
    }

    async function connect(view: View | null, credentials?: SshCredentials) {
      if (!view || view.connecting || !options.currentConnection(view, view.connectionId)) return;
      const config = settings(view);
      if (!credentials && config.manual) {
        open(view, '', config.family === 'buildroot'
          ? '尚未确认这块 Buildroot 板已启动 SSH。可先识别设备，或填写已配置的 SSH 账号。'
          : '请填写已在 Debian 上创建并允许 SSH 登录的用户。');
        return;
      }
      const connectionId = view.connectionId;
      const submittedUser = credentials?.ssh_user;
      view.connecting = true;
      options.refreshTabs();
      $('d-status').textContent = ' 正在建立 SSH 会话…';
      try {
        const request = options.run(view, credentials);
        credentials = undefined;
        const result = await request;
        if (!options.currentConnection(view, connectionId)) return;
        if (!result.ok || !result.sid) throw Object.assign(new Error(result.error || '建立 SSH 会话失败'), {result});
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
        $('d-status').textContent = ' 已连接 ' + (result.ip || '') + (result.ssh_credentials_saved
          ? ' · SSH 账号已保存' : result.ssh_credentials_note ? ' · ' + result.ssh_credentials_note : '');
        options.poll();
      } catch (cause) {
        if (!options.currentConnection(view, connectionId)) return;
        const error = cause as Error & {result?: SshResult; submissionUnknown?: boolean; taskId?: string};
        options.showFailure(view, error.submissionUnknown ? ' 连接可能仍在后台执行，请先查看任务记录'
          : ' 失败：' + errorMessage(cause), error.taskId);
        const result = error.result;
        if (!error.submissionUnknown && (result?.code === 'ssh-authentication-failed' || result?.code === 'ssh-credentials-required')) {
          view.connecting = false;
          view.sshUserHint = result.ssh_user || view.sshUserHint;
          const required = result.code === 'ssh-credentials-required';
          open(view, required ? '' : view.sshUserHint, required ? '请填写该系统的 SSH 用户和密码' : 'SSH 认证失败，请填写账号和密码后重试');
        }
      } finally {
        view.connecting = false;
        if (options.currentConnection(view, connectionId)) options.refreshTabs();
      }
    }

    $('ssh-credentials-close').addEventListener('click', close);
    dialog.addEventListener('cancel', close);
    dialog.addEventListener('close', () => { if (!dialog.open) close(); });
    form.addEventListener('submit', event => {
      event.preventDefault();
      const state = prompt;
      if (!isOpen(state) || state.view.connecting) { close(); return; }
      const username = user.value.trim();
      if (!username) { renderFields('请填写 SSH 用户名'); user.focus(); return; }
      const credentials = {ssh_user:username, ssh_password:password.value};
      close();
      void connect(state.view, credentials);
    });
    $('ssh-root-adb').addEventListener('click', async () => {
      const state = prompt;
      if (!isOpen(state)) return;
      try {
        const response = await fetch('/static/root-ssh-policy.sh', {cache:'no-store'});
        if (!response.ok) throw new Error();
        const command = await response.text();
        if (!isOpen(state)) return;
        script.textContent = command;
        preview.hidden = false;
      } catch {
        if (isOpen(state)) copyStatus.textContent = '无法读取配置命令，请重试。';
      }
    });
    $('ssh-root-adb-copy').addEventListener('click', () => {
      if (!isOpen(prompt) || !script.textContent) return;
      const bytes = new TextEncoder().encode(script.textContent);
      const command = "printf %s '" + btoa(String.fromCharCode(...bytes)) + "' | base64 -d | sh";
      copyStatus.textContent = options.copyText(command, true) ? '已复制，请在本板 ADB 会话中核对后执行' : '复制失败，请手动选择命令';
    });
    for (const name of ['passwd', 'edit', 'config', 'restart', 'check']) {
      const command = $('ssh-root-command-' + name);
      if (name !== 'config') $('ssh-root-stage-' + name).addEventListener('click', () => {
        if (isOpen(prompt)) copyStatus.textContent = options.stageSerialCommand(command.textContent || '');
      });
      $('ssh-root-copy-' + name).addEventListener('click', () => {
        if (!isOpen(prompt)) { close(); return; }
        copyStatus.textContent = options.copyText(command.textContent || '', true) ? '已复制，请在串口中分步执行' : '复制失败，请手动选择命令';
      });
    }
    return {settings, open, close, connect, check() { if (prompt && !isOpen(prompt)) close(); }};
  }

  function create(options: Options) {
    const takenOver = new Set<string>();
    const takeoverNotices = new WeakMap<View, string>();
    let closing = false;

    function canClose(view: View, session: Session) {
      if (session.kind === 'log') return true;
      if (!shared(session.kind)) return false;
      const controller = controllerOn(view, session);
      if (controller !== undefined) return owns(controller);
      return !session.actor || session.actor === 'web' || takenOver.has(session.sid);
    }

    async function post(route: string, payload: object) {
      const response = await fetch(route, {method:'POST', headers:{'Content-Type':'application/json'}, body:JSON.stringify(payload)});
      const receipt: ControlReceipt = await response.json();
      return {receipt, status: response.status};
    }

    async function close(view: View, targets: Session[]) {
      if (closing || !options.isCurrent(view) || !targets.length) return;
      closing = true;
      view.sessionsSeq++;
      renderTabs();
      const closed = new Set<string>();
      const failures: string[] = [];
      // Close by the original attachment. Responses may arrive after switching tabs or devices.
      await Promise.all(targets.map(async session => {
        if (session.kind === 'log') { closed.add(session.sid); return; }
        try {
          const {receipt, status} = await post('/api/session-close',
            {key:view.key, serial:view.serial, connection_id:view.connectionId, sid:session.sid});
          if (!receipt.ok && status !== 404) throw new Error(actionError(receipt));
          closed.add(session.sid);
        } catch (error) { failures.push(errorMessage(error)); }
      }));
      closing = false;
      const current = options.current();
      if (!options.isCurrent(current)) return;
      if (view.key !== current.key || view.serial !== current.serial || view.connectionId !== current.connectionId) {
        renderTabs(); return;
      }
      current.sessionsSeq++;
      options.setSessions(options.sessions().filter(session => !closed.has(session.sid)));
      if (closed.has(current.sid)) options.open('serial'); else renderTabs();
      if (failures.length) $('d-status').textContent = '未能关闭 ' + failures.length + ' 个会话 · ' + failures[0];
    }

    function SessionTab({view, session}: {view: View; session: Session}) {
      const active = session.sid === view.sid;
      const readonly = session.kind === 'log' || (active && view.readonly)
        || (!active && session.actor && session.actor !== 'web' && !takenOver.has(session.sid));
      let label = session.kind === 'adb'
        ? 'ADB · ' + (session.actor?.startsWith('device-agent/') ? '设备助手 · ' : '') + session.sid.slice(-6)
        : session.kind === 'serial' ? '串口'
        : session.kind === 'log' ? session.label || ''
        : 'SSH ' + (session.actor ? session.actor + ' · ' : '') + (session.ip || session.sid);
      if (readonly) label += ' · 只读';
      if (session.log_error) label += ' · 日志写入失败';
      const hint = session.kind === 'adb' ? 'USB ADB · ' + (session.ip || '')
        : session.kind === 'serial' ? '板子控制台（实时输出）'
        : session.kind === 'log' ? '归档日志快照，只读显示在终端中'
        : session.persistent ? 'agent 持久 SSH 会话；同一 agent 后续命令复用此标签，直到手动关闭'
        : 'SSH 会话，独立记录到 ssh-*.log';
      const controller = controllerOn(view, session);
      const closeHint = session.kind === 'adb' ? '关闭 ADB 会话' : session.kind === 'log' ? '关闭这个归档标签'
        : session.persistent ? '关闭这个 agent 持久 SSH 会话' : '关闭这条 SSH 会话';
      return h(Fragment, null,
        h('button', {type:'button', className:active ? 'on' : '', 'data-kind':session.kind,
          title:hint + (controller ? ' · ' + controllerName(controller) : ''),
          onClick:() => { if (options.isCurrent(view)) options.open(session.sid); }}, label),
        (canClose(view, session) || shared(session.kind) && session.persistent) &&
        h('button', {type:'button', className:'x', title:closeHint, disabled:closing,
          onClick:(event: MouseEvent) => { event.stopPropagation(); void close(view, [session]); }}, '×'));
    }

    function SessionTabs({view}: {view: View}) {
      const sessions = options.sessions();
      const closable = sessions.filter(session => canClose(view, session));
      const saved = options.sshSaved(view);
      const adbEnabled = !!(view.serial && view.connectionId);
      return h(Fragment, null,
        sessions.map(session => h(SessionTab, {key:session.sid, view, session})),
        h('button', {type:'button', disabled:!adbEnabled || !!view.adbConnecting,
          title:adbEnabled || view.adbConnecting ? '打开独立的 USB ADB 终端' : '请先连接并识别板卡',
          onClick:() => options.connectAdb(view)}, sessions.some(session => session.kind === 'adb') ? '+ ADB 会话' : 'ADB'),
        h('span', {className:'sp'}, closable.length > 1 &&
          h('button', {type:'button', className:'session-close-all', disabled:closing,
            title:'关闭当前板卡的可操作终端和归档标签，保留串口和日志',
            onClick:() => { void close(view, closable); }}, '关闭全部会话'),
          h('button', {type:'button', disabled:!!view.connecting, onClick:() => options.connectSsh(view),
            title:'创建独立 SSH 会话；认证失败后可填写账号和密码'}, '+ SSH 会话'),
          h('button', {type:'button', disabled:!!view.connecting, onClick:() => options.openSshSettings(view),
            title:saved ? '修改服务端已保存的 SSH 账号和密码' : '填写 SSH 用户和密码'}, saved ? 'SSH 设置 · 已保存' : 'SSH 设置')));
    }

    function renderTabs() {
      const view = options.current();
      if (options.isCurrent(view)) render(h(SessionTabs, {view}), $('d-tabs'));
    }

    function renderControls(view: View) {
      const takeover = button('b-takeover');
      takeover.hidden = !view.canTakeover;
      takeover.disabled = !!view.controlPending;
      const notice = takeoverNotices.get(view);
      if (view.readonly && notice) {
        const status = $('d-status');
        if (status.textContent === notice || status.textContent === global.DeckLabI18n?.translate(notice)) {
          status.textContent = '';
        }
        takeoverNotices.delete(view);
      }
      const serial = view.sid === 'serial' && view.inputOwner?.scope !== 'board' ? view.inputOwner : null;
      const owner = $('terminal-control-owner');
      owner.hidden = !(shared(view.kind) && view.sessionController !== undefined || serial);
      if (!owner.hidden) {
        const label = $('terminal-control-label');
        const title = serial ? '串口控制者' : view.kind.toUpperCase() + ' 控制者';
        if (label.textContent !== title) label.textContent = title;
        const controller = $('terminal-controller');
        const name = controllerName(serial || view.sessionController);
        if (controller.textContent !== name) controller.textContent = name;
      }
      const release = button('b-release-session');
      release.hidden = !shared(view.kind) || !view.releaseSupported || !owns(view.sessionController);
      release.disabled = !!view.controlPending;
      const origin = options.sessions().find(session => session.sid === view.sid)?.actor;
      const handBack = view.returnController || (view.returnController === undefined && origin && origin !== 'web' ? {actor:origin} : null);
      $('release-session-label').textContent = handBack ? (handBack.actor === 'web' ? '交还原操作者' : '交还 Agent') : '释放终端控制权';
      $('release-session-icon').setAttribute('href', '/static/icons.svg#i-' + (handBack ? 'switch' : 'lock-open'));
      release.title = handBack ? '将此会话的输入控制权交回原操作者' : '释放此会话的输入控制权，保留会话和输出';
    }

    button('b-takeover').addEventListener('click', async () => {
      const view = options.current();
      if (!options.isCurrent(view) || !view.canTakeover || view.controlPending) return;
      try {
        const {receipt} = await post('/api/session-takeover', {key:view.key, serial:view.serial, sid:view.sid, actor:'web'});
        if (!options.isCurrent(view)) return;
        if (!receipt.ok) throw new Error(actionError(receipt));
        options.updateState(view, receipt);
        if (typeof receipt.terminal_writable !== 'boolean') {
          view.readonly = false; view.canTakeover = false;
        }
        if (view.readonly) takenOver.delete(view.sid); else takenOver.add(view.sid);
        options.setInputMode(view);
        renderTabs();
        options.resize();
        if (!view.readonly) {
          const notice = (view.kind === 'adb' ? '已接管 ADB 输入' : '已接管 SSH 输入') + '，输入和输出继续记录';
          $('d-status').textContent = notice;
          takeoverNotices.set(view, notice);
        }
      } catch (error) {
        if (options.isCurrent(view)) $('d-status').textContent = ' 介入失败：' + errorMessage(error);
      }
    });

    button('b-release-session').addEventListener('click', async () => {
      const view = options.current();
      if (!options.isCurrent(view) || view.controlPending || !view.releaseSupported || !owns(view.sessionController)) return;
      view.controlPending = true;
      view.inputQueue = [];
      options.setInputMode(view);
      try {
        const {receipt} = await post('/api/session-release', {key:view.key, serial:view.serial,
          connection_id:view.connectionId, sid:view.sid, control_revision:view.controllerRevision});
        if (!options.isCurrent(view)) return;
        if (!receipt.ok) {
          options.loadSessions();
          throw new Error(actionError(receipt));
        }
        takenOver.delete(view.sid);
        options.updateState(view, receipt);
        renderTabs();
        const controller = receipt.terminal_state?.controller;
        $('d-status').textContent = controller ? '已交还输入控制权 · ' + controllerName(controller) : '已释放终端控制权';
      } catch (error) {
        if (options.isCurrent(view)) $('d-status').textContent = errorMessage(error);
      } finally {
        view.controlPending = false;
        if (options.isCurrent(view)) options.setInputMode(view);
      }
    });

    return {renderTabs, renderControls, controllerName, takenOver: (sid: string) => takenOver.has(sid)};
  }

  global.DeckLabTerminalSessions = {create, createSsh, renderActivity};
})(window);
