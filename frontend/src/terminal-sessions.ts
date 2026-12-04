const deckLabTerminalSessions = (function (browser: Window) {
  'use strict';

  type Controller = TerminalInputLease;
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
    archive?: ArchiveSource;
  }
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
    currentView(): View | null;
    currentConnection(view: View, connectionId: View['connectionId']): boolean;
    selectTerminalSerial(): View | null;
    stageSerialCommand(command: string): string;
    copyText(text: string, silent: boolean): boolean;
    run(view: View, credentials?: SshCredentials): Promise<SshResult | null>;
    refreshTabs(): void;
    showFailure(view: View, text: string, taskId?: string): void;
    adopt(view: View, key: string, serial?: string): void;
    sessions(): Session[];
    open(sid: string): void;
    poll(): void;
  }

  type AdbTask = NonNullable<Parameters<typeof deckLabTasks.adbRecoverable>[0]>;
  interface AdbFailure extends Error {taskId?: string; task?: AdbTask}
  interface AdbResult {ok?: boolean; sid?: string; ip?: string; error?: string}
  interface AdbOptions {
    current(): View | null;
    currentConnection(view: View, connectionId: string): boolean;
    canRecover(): boolean;
    recoverable(task: AdbTask, view: View): boolean;
    run(view: View, recovery?: {recover_from: string}): Promise<AdbResult | null>;
    sessions(): Session[];
    open(sid: string): void;
    refreshTabs(): void;
    showStatus(view: View, message: string, taskId?: string, retry?: () => void): void;
  }
  interface SessionListOptions {
    current(): View | null;
    isCurrent(view: View | null): view is View;
    selected(): string | null;
    connection(key: string): string | undefined;
    createView(key: string, sid: string): View;
    renderTabs(): void;
    resize(): void;
    refreshRecords(): void;
    startArchive(view: View, session: Session): void;
    startLive(view: View): void;
  }
  interface SessionListReply {key?: string; sessions?: Session[]}
  interface ArchiveAnchor {file: string; off: number}
  interface ArchivePayload {data?: string; data_b64?: string}
  interface ArchiveReply extends ArchivePayload {error?: string; start_off?: number; off?: number; size?: number; more?: boolean}
  interface ArchiveSnapshot {target: string; payload: ArchivePayload; status: string}
  interface ArchiveSource {
    name: string;
    url: string;
    anchor?: ArchiveAnchor | null;
    query: string;
    snapshot?: ArchiveSnapshot;
  }
  interface ArchiveView extends View {archiveSearchQuery?: string}
  interface ArchiveTabOptions {
    isCurrent(view: ArchiveView): boolean;
    find(sid: string): Session | undefined;
    sessions(): Session[];
    open(sid: string, reopen?: boolean): void;
    preview(view: ArchiveView, url: string, anchor: ArchiveSource['anchor'], fallback: (reply: ArchiveReply) => void, query: string): void;
    write(view: ArchiveView, payload: ArchivePayload): void;
  }

  interface ControlReceipt {
    ok?: boolean;
    error?: string;
    sid?: string;
    terminal_state?: TerminalState;
    terminal_writable?: boolean;
  }
  interface ControlButtons {
    mayTakeOver: boolean;
    mayRelease: boolean;
    busy: boolean;
    owner?: {label: string; name: string};
    returnTo?: Controller | null;
  }
  interface Options {
    current(): View | null;
    isCurrent(view: View | null): view is View;
    sessions(): Session[];
    setSessions(list: Session[]): void;
    open(sid: string): void;
    connectAdb(view: View): void;
    canConnectAdb?(view: View): boolean;
    connectSsh(view: View): void;
    sshSaved(view: View): boolean;
    openSshSettings(view: View): void;
    setInputMode(view: View): void;
    updateState(view: View, receipt: ControlReceipt): void;
    loadSessions(): void;
    resize(): void;
  }

  const global = browser as Window & {
    DeckLabTerminalSessions: {
      create: typeof create;
      createSsh: typeof createSsh;
      createAdbConnection: typeof createAdbConnection;
      createSessionList: typeof createSessionList;
      createArchiveTabs: typeof createArchiveTabs;
    };
    DeckLabUI: {clientId: string};
  };
  const {h, render, Fragment, createRef} = global.preact;
  const {byId: $, fetch} = global.DeckLabUI;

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

  function createAdbConnection(options: AdbOptions) {
    const pending = new Set<string>();
    function canConnect(view: View) {
      const connection = view.connectionId;
      return !!(view.serial && connection && options.currentConnection(view, connection) && !pending.has(connection));
    }
    function mayRecover(view: View, task: AdbTask) {
      return options.canRecover() && options.recoverable(task, view);
    }
    function recover(view: View | null, task: AdbTask) {
      if (view && mayRecover(view, task)) void connect(view, task.id);
    }
    async function connect(view: View, recoverFrom?: string) {
      const connection = view.connectionId;
      if (!connection || !canConnect(view)) return;
      pending.add(connection);
      options.refreshTabs();
      options.showStatus(view, recoverFrom ? '正在恢复 USB ADB…' : '正在连接 USB ADB…');
      try {
        const result = await options.run(view, recoverFrom ? {recover_from: recoverFrom} : undefined);
        if (!options.currentConnection(view, connection)) return;
        if (!result?.ok || !result.sid) throw new Error(result?.error || 'ADB 连接失败');
        const sid = result.sid;
        const sessions = options.sessions();
        if (!sessions.some(session => session.sid === sid)) {
          sessions.push({sid, kind:'adb', actor:'web', ip:result.ip});
        }
        options.open(sid);
      } catch (error) {
        if (!options.currentConnection(view, connection)) return;
        const failure = error instanceof Error ? error as AdbFailure : undefined;
        const task = failure?.task;
        const retry = !recoverFrom && task && mayRecover(view, task)
          ? () => recover(view, task) : undefined;
        options.showStatus(view, errorMessage(error), failure?.taskId, retry);
      } finally {
        pending.delete(connection);
        if (options.current()?.connectionId === connection) options.refreshTabs();
      }
    }
    return {canConnect, connect: (view: View) => { void connect(view); }, recover};
  }
  function controllerOn(view: View, session: Session) {
    return view.sid === session.sid && view.sessionController !== undefined
      ? view.sessionController : session.terminal_state?.controller;
  }

  function SessionControls({state, takeOver, release}: {
    state: ControlButtons; takeOver(): void; release(): void;
  }) {
    const {mayTakeOver, mayRelease, busy, owner, returnTo} = state;
    const icon = (name: string, id?: string) =>
      h('svg', {className:'icon', 'aria-hidden':'true'}, h('use', {id, href:'/static/icons.svg#i-' + name}));
    return h(Fragment, null,
      h('button', {id:'b-takeover', type:'button', hidden:!mayTakeOver, disabled:busy,
        title:'获得此共享终端会话的输入与尺寸控制权，并记录介入事件', onClick:takeOver},
      icon('lock'), '介入此会话'),
      h('button', {id:'b-release-session', type:'button', hidden:!mayRelease, disabled:busy, onClick:release,
        title:returnTo ? '将此会话的输入控制权交回原操作者' : '释放此会话的输入控制权，保留会话和输出'},
      icon(returnTo ? 'switch' : 'lock-open', 'release-session-icon'),
      h('span', {id:'release-session-label'}, returnTo ? returnTo.actor === 'web' ? '交还原操作者' : '交还 Agent' : '释放终端控制权')),
      h('span', {id:'terminal-control-owner', className:'log-note', role:'status', hidden:!owner},
        h('span', {id:'terminal-control-label'}, owner?.label || '控制者'), ' ',
        h('strong', {id:'terminal-controller'}, owner?.name || '')));
  }

  function sessionControlsHost() {
    const existing = $('terminal-session-controls');
    if (existing) return existing;
    const host = document.createElement('span');
    host.id = 'terminal-session-controls';
    host.style.display = 'contents';
    const first = $('b-takeover');
    first.parentNode?.insertBefore(host, first);
    for (const id of ['b-takeover', 'b-release-session', 'terminal-control-owner']) $(id)?.remove();
    return host;
  }

  function sessionIdentity(view: View) {
    return JSON.stringify([view.key, view.serial, view.connectionId, view.sid]);
  }

  function createSessionList(options: SessionListOptions) {
    let sessions: Session[] = [];
    function reset() { sessions = [{sid:'serial', kind:'serial'}]; }
    reset();

    function find(sid: string) { return sessions.find(session => session.sid === sid); }
    function focus() { $('d-term').scrollIntoView?.({behavior:'smooth', block:'start'}); }

    function open(sid: string, reopen = false) {
      const key = options.selected();
      if (!key) return;
      if (!reopen && sid === options.current()?.sid) { focus(); return; }
      const session = find(sid);
      const view = options.createView(key, sid);
      $('d-status').textContent = '';
      options.resize();
      options.renderTabs();
      void refresh();
      options.refreshRecords();
      if (session?.kind === 'log') options.startArchive(view, session);
      else options.startLive(view);
      focus();
    }

    async function refresh() {
      const view = options.current();
      if (!options.isCurrent(view)) return;
      const key = view.key, connection = options.connection(key), identity = sessionIdentity(view);
      // A live connection can be replaced without creating a new terminal view.
      if (connection && connection !== view.connectionId) return;
      const sequence = ++view.sessionsSeq;
      const query = '/api/sessions?key=' + encodeURIComponent(key) + '&serial=' + encodeURIComponent(view.serial || '')
        + (connection ? '&connection_id=' + encodeURIComponent(connection) : '');
      try {
        const response = await fetch(query, {cache:'no-store'});
        if (!response.ok) return;
        const data: SessionListReply = await response.json();
        if (!options.isCurrent(view) || sequence !== view.sessionsSeq || identity !== sessionIdentity(view)
          || connection !== options.connection(key) || !Array.isArray(data.sessions) || (data.key && data.key !== key)) return;
        const archives = sessions.filter(session => session.kind === 'log');
        sessions = data.sessions.concat(archives);
        if (!find(view.sid)) open('serial');
        else options.renderTabs();
      } catch {
        // Keep the current terminal and its tabs during a transient read failure.
      }
    }

    return {reset, find, open, refresh, sessions: () => sessions, setSessions: (list: Session[]) => { sessions = list; }};
  }

  function createArchiveTabs(options: ArchiveTabOptions) {
    const renderedLegacy = new WeakMap<ArchiveView, ArchiveSnapshot>();

    function sourceURL(view: ArchiveView, source: ArchiveSource) {
      return source.url || ('/api/log?key=' + encodeURIComponent(view.key)
        + '&serial=' + encodeURIComponent(view.serial || '') + '&file=' + encodeURIComponent(source.name));
    }

    function target(view: ArchiveView, source: ArchiveSource) {
      return JSON.stringify([sourceURL(view, source), source.anchor?.file, source.anchor?.off, source.query]);
    }

    function make(name: string, label?: string, url?: string, anchor?: ArchiveAnchor | null, query = '') {
      const sid = 'log:' + name;
      const existing = options.find(sid);
      if (existing?.archive) {
        if (url !== undefined) existing.archive.url = url;
        existing.archive.anchor = anchor;
        existing.archive.query = query;
        return existing;
      }
      const session: Session = {sid, kind:'log', label:label || name, archive:{name,url:url || '',anchor,query}};
      options.sessions().push(session);
      return session;
    }

    function showLegacy(view: ArchiveView, snapshot: ArchiveSnapshot, query: string) {
      if (renderedLegacy.get(view) === snapshot) return;
      renderedLegacy.set(view, snapshot);
      view.archiveSearchQuery = query;
      options.write(view, snapshot.payload);
      $('d-status').textContent = snapshot.status;
    }

    function read(view: ArchiveView, session: Session) {
      const source = session.archive;
      if (!source || !options.isCurrent(view) || view.sid !== session.sid) return;
      const selectedTarget = target(view, source), query = source.query;
      if (source.snapshot?.target === selectedTarget) {
        showLegacy(view, source.snapshot, query);
        return;
      }
      options.preview(view, sourceURL(view, source), source.anchor, reply => {
        if (!options.isCurrent(view) || view.sid !== session.sid || target(view, source) !== selectedTarget) return;
        if (reply.error) throw new Error(reply.error);
        // The preview owns paged rows. Only older raw responses need a local terminal snapshot.
        source.snapshot = {
          target:selectedTarget, payload:{data_b64:reply.data_b64, data:reply.data},
          status:' 只读归档 · 字节 ' + reply.start_off + '–' + reply.off + ' / ' + reply.size
            + (reply.more ? '（内容未读完）' : '（完整文件）'),
        };
        showLegacy(view, source.snapshot, query);
      }, query);
    }

    function open(view: ArchiveView, name: string, label?: string, url?: string, anchor?: ArchiveAnchor | null, query = '') {
      if (!options.isCurrent(view)) return;
      const previous = options.find('log:' + name)?.archive;
      const previousTarget = previous && target(view, previous);
      const session = make(name, label, url, anchor, query);
      const changed = previousTarget !== target(view, session.archive!);
      if (view.sid !== session.sid) options.open(session.sid);
      // Replacing legacy text needs a fresh xterm so two archive slices never append to one another.
      else if (changed && renderedLegacy.has(view)) options.open(session.sid, true);
      else if (anchor || query || changed) read(view, session);
      else options.open(session.sid);
    }

    return {make, read, open};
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

  function createSsh(options: SshOptions) {
    const dialog = $('ssh-credentials-dialog') as HTMLDialogElement;
    const user = createRef<HTMLInputElement>(), password = createRef<HTMLInputElement>();
    // Older Web installations supply all of the former inline controls.
    dialog.textContent = '';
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
      $('d-status').textContent = ' 正在建立 SSH 会话…';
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
        $('d-status').textContent = ' 已连接 ' + (result.ip || '') + (result.ssh_credentials_saved
          ? ' · SSH 账号已保存' : result.ssh_credentials_note ? ' · ' + result.ssh_credentials_note : '');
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

  function create(options: Options) {
    const takenOver = new Set<string>();
    const pendingControl = new Set<string>();
    const takeoverNotices = new WeakMap<View, string>();
    const controls = sessionControlsHost();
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
      const canConnectAdb = options.canConnectAdb?.(view) ?? (adbEnabled && !view.adbConnecting);
      return h(Fragment, null,
        sessions.map(session => h(SessionTab, {key:session.sid, view, session})),
        h('button', {type:'button', disabled:!canConnectAdb,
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
      const notice = takeoverNotices.get(view);
      if (view.readonly && notice) {
        const status = $('d-status');
        if (status.textContent === notice || status.textContent === global.DeckLabI18n?.translate(notice)) {
          status.textContent = '';
        }
        takeoverNotices.delete(view);
      }
      const serial = view.sid === 'serial' && view.inputOwner?.scope !== 'board' ? view.inputOwner : null;
      const hasOwner = shared(view.kind) && view.sessionController !== undefined || serial;
      const owner = hasOwner ? {label:serial ? '串口控制者' : view.kind.toUpperCase() + ' 控制者',
        name:controllerName(serial || view.sessionController)} : undefined;
      const origin = options.sessions().find(session => session.sid === view.sid)?.actor;
      const returnTo = view.returnController || (view.returnController === undefined && origin && origin !== 'web' ? {actor:origin} : null);
      render(h(SessionControls, {
        state:{mayTakeOver:!!view.canTakeover, mayRelease:shared(view.kind) && !!view.releaseSupported && owns(view.sessionController),
          busy:pendingControl.has(sessionIdentity(view)), owner, returnTo},
        takeOver:() => { void takeOverSession(view); }, release:() => { void releaseSession(view); },
      }), controls);
    }

    function beginControl(view: View) {
      const identity = sessionIdentity(view);
      if (!options.isCurrent(view) || pendingControl.has(identity)) return;
      pendingControl.add(identity);
      renderControls(view);
      return identity;
    }

    function controlCurrent(view: View, identity: string) {
      return options.isCurrent(view) && sessionIdentity(view) === identity;
    }

    function finishControl(view: View, identity: string) {
      pendingControl.delete(identity);
      const current = options.current();
      if (!options.isCurrent(current) || sessionIdentity(current) !== identity) return;
      renderControls(current);
      if (current !== view) options.loadSessions();
    }

    async function takeOverSession(view: View) {
      if (!view.canTakeover) return;
      const identity = beginControl(view);
      if (!identity) return;
      try {
        const {receipt} = await post('/api/session-takeover', {key:view.key, serial:view.serial, sid:view.sid, actor:'web'});
        if (!controlCurrent(view, identity)) return;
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
        if (controlCurrent(view, identity)) $('d-status').textContent = ' 介入失败：' + errorMessage(error);
      } finally {
        finishControl(view, identity);
      }
    }

    async function releaseSession(view: View) {
      if (!shared(view.kind) || !view.releaseSupported || !owns(view.sessionController)) return;
      const identity = beginControl(view);
      if (!identity) return;
      view.inputQueue = [];
      try {
        const {receipt} = await post('/api/session-release', {key:view.key, serial:view.serial,
          connection_id:view.connectionId, sid:view.sid, control_revision:view.controllerRevision});
        if (!controlCurrent(view, identity)) return;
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
        if (controlCurrent(view, identity)) $('d-status').textContent = errorMessage(error);
      } finally {
        finishControl(view, identity);
      }
    }

    return {renderTabs, renderControls, controllerName, takenOver: (sid: string) => takenOver.has(sid)};
  }

  const registered = {create, createSsh, createAdbConnection, createSessionList, createArchiveTabs};
  Object.assign(global, {DeckLabTerminalSessions:registered});
  return registered;
})(window);
