(function (browser: Window) {
  'use strict';

  type AgentSource = 'web' | 'diagnostics' | 'visual';
  interface AgentBoard {key: string; serial?: string; connection_id?: string; label?: string; hostname?: string}
  interface AgentChat {
    id: string; board: string; title: string; target?: string; source: AgentSource; state: string; updated?: number;
  }
  interface ReplayInput {x?: number; y?: number; end_x?: number; end_y?: number; steps?: number}
  interface ReplayFrame {id: string; width: number; height: number; image_digest?: string}
  interface ReplayStep {
    step?: string | number;
    tool: string;
    phase: string;
    ok?: boolean;
    outcome?: string;
    at?: number;
    replay_frame?: string;
    frame_id?: string;
    frame?: ReplayFrame;
    input?: ReplayInput;
    input_limits?: Record<string, number>;
    duration_ms?: number;
    shortcut?: string[];
    id?: string;
    request_id?: string;
    run_id?: string;
    channel?: string;
    attempts?: {channel: string}[];
    exit_code?: number;
    sid?: string;
    terminal_access?: string;
    controller?: {actor: string; client?: string};
    error?: string;
    decision?: string;
  }
  interface ReplayTurn {state: string; id?: string}
  interface ChatTurn extends ReplayTurn {
    id: string;
    message: string;
    answer?: string;
    started?: number;
    completed?: number;
    events?: ReplayStep[];
    recorded_frames?: Record<string, ReplayFrame>;
    verdict?: 'PASS' | 'FAIL' | 'INCONCLUSIVE';
    desktop_cleanup_confirmed?: boolean;
  }
  interface ChatHistory {chat: AgentChat; turns: ChatTurn[]; previous: string; visual_run_state?: string}
  interface ChatList {chats: AgentChat[]; next: string}
  interface ChatNotice {text: string; warning: boolean}
  interface VisualRunScope {serial: string; target: string}
  type DesktopPermission = 'none' | 'observe' | 'interact';
  interface TurnPermissions {
    serial: boolean; commands: boolean; desktop: DesktopPermission; cases: boolean;
  }
  interface ComposerAccess {
    version: number; target: string | null; desktop: boolean; commands: boolean;
  }
  interface ComposerProps {
    access: ComposerAccess; unavailable: boolean; disabled: boolean; note: string;
  }
  interface ComposerState {text: string; access: ComposerAccess; permissions: TurnPermissions}
  interface TurnRequest {
    chat_id: string; request_id: string; message: string; key: string; connection_id: string;
    share_serial: boolean; desktop: DesktopPermission; allow_visual_cases: boolean;
    allow_board_commands: boolean; share_terminal: boolean; stream_answer: boolean;
  }
  interface RuntimeSettings {
    available?: boolean; configured?: boolean; board_commands?: boolean; terminal_observe?: boolean;
    url?: string; runtime?: string;
  }
  interface CaseRun {run_id: string; case_id: string}
  interface CaseReplay {run_state: string; steps: ReplayStep[]; frames: Record<string, ReplayFrame>}
  interface FrameGroup {id: string; at?: number; events: ReplayStep[]}
  interface CachedFrame {controller: AbortController; ready: Promise<HTMLImageElement | null>}
  interface Playback {
    chat: string;
    turn: ReplayTurn;
    groups: FrameGroup[];
    frames: Map<string, ReplayFrame>;
    index: number;
    selectedEvent: ReplayStep | null;
    caseRun: CaseRun | null;
    timer?: number;
    playing: boolean;
    images: Map<string, CachedFrame>;
    revision: number;
    displayed?: {group: FrameGroup; index: number; event: ReplayStep};
    picture?: {width: number; height: number; label: string};
    placeholder: string;
    eventsOpen: boolean;
  }
  interface MarkdownToken {content: string; attrSet(name: string, value: string): void}
  interface MarkdownRenderer {
    rules: Record<string, (tokens: MarkdownToken[], index: number, options: object, env: unknown,
      renderer: MarkdownRenderer) => string>;
    renderToken(tokens: MarkdownToken[], index: number, options: object): string;
  }
  interface Markdown {
    validateLink(url: string): boolean;
    utils: {escapeHtml(value: string): string};
    renderer: MarkdownRenderer;
    render(text: string): string;
  }
  interface AgentGlobals {
    DeckLabShareSelection?: () => AgentBoard | null;
    markdownit?: (options: {html: boolean; linkify: boolean; breaks: boolean}) => Markdown;
  }
  type PanelAccess = 'checking' | 'allowed' | 'restricted';
  type PanelMode = 'directory' | 'conversation';
  type InputId = 'device-agent-url' | 'device-agent-key';
  interface AgentElement {
    (id: InputId): HTMLInputElement;
    (id: 'device-agent-config'): HTMLDetailsElement;
    (id: 'device-agent-form' | 'device-agent-config-form'): HTMLFormElement;
    (id: 'device-agent-replay'): HTMLDialogElement;
    (id: string): HTMLElement;
  }

  const global = browser as Window & AgentGlobals;
  const {fetch} = global.DeckLabUI;
  const $ = global.DeckLabUI.byId as AgentElement;
  const {h, render, Fragment, Component, createRef} = global.preact;
  const pane = $('device-agent'), entry = agentEntry();
  let form: HTMLFormElement, settings: HTMLDetailsElement, history: HTMLElement, log: HTMLElement;
  const composer = createRef<Composer>();
  const replay = $('device-agent-replay'), replayCanvas = createRef<HTMLCanvasElement>();
  const selected = () => global.DeckLabShareSelection ? global.DeckLabShareSelection() : null;
  const labels: Record<string, string> = {call_model: '请求模型', list_devices: '读取设备列表', get_device_status: '读取设备状态',
    read_serial: '读取串口片段', capture_desktop: '桌面截图', click_desktop: '桌面点击',
    visual_input_limits: '图形输入限制',
    gnome_login: '本地登录检查', login_secret: '输入专用账号口令',
    press_desktop_key: '桌面按键', drag_desktop: '桌面拖动', scroll_desktop: '桌面滚动',
    type_desktop_text: '桌面文字输入', list_visual_cases: '读取图形用例目录',
    start_visual_case_run: '提交图形用例', get_visual_case_run: '查询图形运行',
    run_board_command: '执行板端命令', read_shared_terminal: '旁观共享终端', manage_terminal_input: '交接终端输入权'};
  const states: Record<string, string> = {running: '运行中', failed: '失败', interrupted: '结果待核对'};
  const sources = {web: '设备助手对话', diagnostics: '外部诊断', visual: '图形用例执行'};
  const executors = {web: '设备助手', diagnostics: '外部诊断', visual: '图形用例执行器'};
  const storageKey = 'decklab-device-agent-chat';
  let markdown = makeMarkdown(), markdownLoading = false;

  function makeMarkdown() {
    const markdown = global.markdownit?.({html:false, linkify:false, breaks:true});
    if (!markdown) return;
    markdown.validateLink = value => /^https?:\/\//i.test(value);
    // A reply can show an image description, but cannot silently fetch a URL.
    markdown.renderer.rules.image = (tokens, index) => markdown.utils.escapeHtml(tokens[index].content);
    markdown.renderer.rules.link_open = (tokens, index, options, env, renderer) => {
      tokens[index].attrSet('target', '_blank');
      tokens[index].attrSet('rel', 'noopener noreferrer');
      return renderer.renderToken(tokens, index, options);
    };
    return markdown;
  }

  function loadMarkdown() {
    if (markdown || markdownLoading) return;
    const request = global.DeckLabUI.loadMarkdown?.();
    if (!request) return;
    markdownLoading = true;
    void request.then(ready => {
      markdownLoading = false;
      if (ready) markdown = makeMarkdown();
      if (!markdown || !chatVisible() || chatNotice) return;
      const stick = log.scrollHeight - log.scrollTop - log.clientHeight < 64;
      paintTimeline(chatTurns());
      if (stick) log.scrollTop = log.scrollHeight;
    });
  }
  const pending = new Map<string, ChatTurn>(), expanded = new Map<string, boolean>();
  let available = false, configured = false, settingsRead: object | null = null, preparing: number | undefined;
  type ModelAction = 'config' | 'check' | 'runtime';
  let modelAction: ModelAction | null = null, runtimeState = '', modelStatus = '';
  let modelGeneration = 0;
  let boardCommandSupport = false;
  let terminalObserveSupport = false;
  let active = '', conversation: ChatHistory | null = null, olderTurns: ChatTurn[] = [], previous = '', lastDisplay = '';
  let chatNotice: ChatNotice | null = null, chatWarnings: string[] = [];
  let composerVersion = 0;
  let pollTimer: number | undefined;
  let playback: Playback | null = null;
  let panelOpen = false, panelMode: PanelMode = 'directory', panelAccess: PanelAccess = 'checking';
  let accessNotice = '', pendingArchive: {id: string; live?: VisualRunScope} | null = null;
  let liveVisual: (VisualRunScope & {waiting: boolean}) | null = null;
  let chatEpoch = 0, chatRead: AbortController | null = null, earlierRead: AbortController | null = null;
  let earlierError = '';

  function agentEntry() {
    const host = $('device-agent-entry');
    if (host) return host;
    const button = $('b-device-agent');
    const slot = document.createElement('span');
    slot.id = 'device-agent-entry';
    slot.style.display = 'contents';
    button.before(slot);
    button.remove();
    return slot;
  }

  function chatVisible() {
    return panelOpen && panelAccess === 'allowed' && panelMode === 'conversation';
  }

  function cancelChatReads() {
    ++chatEpoch;
    chatRead?.abort();
    earlierRead?.abort();
    chatRead = earlierRead = null;
    earlierError = '';
  }

  // Installed Web shells may still contain the original controls in these roots.
  pane.textContent = replay.textContent = '';

  function identity() {
    return Array.from(global.crypto.getRandomValues(new Uint8Array(16)), byte => byte.toString(16).padStart(2, '0')).join('');
  }

  function remembered() {
    try { return global.localStorage.getItem(storageKey) || ''; } catch (_) { return ''; }
  }

  function remember(chat: string) {
    try {
      if (chat) global.localStorage.setItem(storageKey, chat);
      else global.localStorage.removeItem(storageKey);
    } catch (_) { /* The current view still works without browser storage. */ }
  }

  class AgentRequestError extends Error {
    constructor(message: string, readonly status: number) { super(message); }
  }

  function errorMessage(error: unknown) { return error instanceof Error ? error.message : String(error); }

  async function api<T>(path: string, data?: object, signal?: AbortSignal): Promise<T> {
    const options = data === undefined ? {signal} : {
      method: 'POST', headers: {'Content-Type': 'application/json'}, body: JSON.stringify(data)
    };
    const response = await fetch(path, options);
    const body: T & {error?: string} = await response.json();
    if (!response.ok) {
      throw new AgentRequestError(body.error || '设备助手暂不可用', response.status);
    }
    return body;
  }

  function timestamp(value?: number) {
    return value ? new Date(value).toLocaleString(document.documentElement.lang || undefined,
      {month: 'numeric', day: 'numeric', hour: '2-digit', minute: '2-digit'}) : '';
  }

  function binding(board: AgentBoard | null) {
    return board ? (board.serial || board.key + '@' + (board.connection_id || '')) : '';
  }

  function approval(board: AgentBoard | null) {
    return board && board.connection_id ? JSON.stringify([board.key, board.connection_id, board.serial || '']) : null;
  }

  function running() {
    if (pending.has(active) || liveVisual?.waiting) return true;
    const state = conversation?.visual_run_state;
    if (state) return state === 'queued' || state === 'running';
    return Boolean(conversation?.turns.some(turn => turn.state === 'running'));
  }

  function composerContext() {
    const board = selected(), chat = conversation && conversation.chat;
    const readonly = Boolean(liveVisual || chat && chat.source !== 'web');
    const wrongBoard = Boolean(chat && !readonly && chat.board !== binding(board));
    const hidden = panelAccess !== 'allowed' || panelMode === 'directory' || readonly;
    const loading = Boolean(active && !conversation && !pending.has(active));
    const working = running();
    const target = available ? approval(board) : null;
    const desktop = Boolean(target && board?.serial);
    return {
      board, chat, readonly, hidden,
      access:{version:composerVersion, target, desktop, commands:desktop && boardCommandSupport},
      disabled:readonly || wrongBoard, unavailable:hidden || loading || working || !available || wrongBoard,
      note:wrongBoard ? '切到原设备继续，或新建会话' : working ? '设备助手正在处理' : '',
    };
  }

  function AgentShell({heading, target, readOnly}: {heading: string; target: string; readOnly: boolean}) {
    const allowed = panelAccess === 'allowed', directory = panelMode === 'directory';
    return h(Fragment, null,
      h('header', null,
        h('div', null, h('h2', {id:'device-agent-title'}, heading),
          h('p', {id:'device-agent-target', className:'log-note', hidden:!allowed}, target)),
        h('nav', {'aria-label':'设备助手会话'},
          h('button', {id:'device-agent-history-toggle', type:'button', hidden:!allowed,
            'aria-controls':'device-agent-history', 'aria-expanded':allowed && directory,
            onClick:() => showHistory(!directory)}, '会话'),
          h('button', {id:'device-agent-new', type:'button', hidden:!allowed, onClick:() => selectChat('')}, '新建'),
          h('button', {id:'device-agent-close', className:'icon-button', type:'button', 'aria-label':'关闭设备助手',
            onClick:() => open(false)}, h('svg', {className:'icon', 'aria-hidden':'true'},
            h('use', {href:'/static/icons.svg#i-close'}))))),
      h('details', {id:'device-agent-config', className:'device-agent-config', hidden:!allowed}),
      h('section', {id:'device-agent-restricted', className:'device-agent-history',
        'aria-label':'设备助手访问权限', hidden:allowed},
        h('p', {id:'device-agent-access-message', className:'device-agent-empty', role:'status'}, accessNotice),
        h('button', {id:'device-agent-retry', type:'button', hidden:panelAccess === 'checking',
          onClick:() => loadSettings(true)}, '重新检查')),
      h('section', {id:'device-agent-history', className:'device-agent-history', 'aria-label':'所有会话',
        hidden:!allowed || !directory}),
      h('section', {id:'device-agent-log', className:'device-agent-log', 'aria-label':'聊天记录', hidden:!allowed || directory}),
      h('form', {id:'device-agent-form', hidden:!allowed || directory || readOnly,
        onSubmit:(event: Event) => {
          event.preventDefault();
          composer.current?.submit();
        }}));
  }

  function paintShell() {
    const {board, chat, readonly} = composerContext();
    const name = chat?.target || liveVisual?.target || (board && (board.label || board.hostname || board.key)) || '设备概览';
    const heading = panelAccess !== 'allowed' ? executors.web
      : panelMode === 'directory' ? '会话' : executors[chat?.source || (liveVisual ? 'visual' : 'web')] || executors.web;
    render(h(AgentShell, {heading, target:readonly ? name + ' · 只读' : name, readOnly:readonly}), pane);
    render(h('button', {id:'b-device-agent', type:'button', hidden:panelAccess === 'checking',
      'aria-controls':'device-agent', 'aria-expanded':panelOpen, onClick:() => open(!panelOpen)},
      h('svg', {className:'icon', 'aria-hidden':'true'}, h('use', {href:'/static/icons.svg#i-robot'})), '设备助手'), entry);
  }

  function refreshComposer() {
    const {access, unavailable, disabled, note} = composerContext();
    paintShell();
    render(panelAccess === 'allowed' ? h(Composer, {ref:composer, access, unavailable, disabled, note}) : null, form);
  }

  function defaultPermissions({target, desktop, commands}: ComposerAccess): TurnPermissions {
    return {serial:Boolean(target), commands, desktop:desktop ? 'interact' : 'none', cases:commands};
  }

  class Composer extends Component<ComposerProps & import('preact').ClassAttributes<Composer>, ComposerState> {
    state: ComposerState = {
      text:'', access:this.props.access, permissions:defaultPermissions(this.props.access),
    };
    private field = createRef<HTMLTextAreaElement>();
    private details = createRef<HTMLDetailsElement>();

    static getDerivedStateFromProps({access}: ComposerProps, state: ComposerState) {
      const previous = state.access;
      return access.version !== previous.version || access.target !== previous.target ||
        access.desktop !== previous.desktop || access.commands !== previous.commands
        ? {access, permissions:defaultPermissions(access)} : null;
    }

    clear() { this.setState({text:''}); }
    focus() { if (!this.props.disabled) this.field.current?.focus(); }

    submit() {
      const message = this.state.text.trim();
      if (!message || this.props.unavailable || !submitTurn(message, this.state.access, this.state.permissions)) return;
      this.clear();
      if (this.details.current) this.details.current.open = false;
    }

    private setPermission(change: Partial<TurnPermissions>) {
      this.setState(({permissions}) => ({permissions:{...permissions, ...change}}));
    }

    render({access, unavailable, disabled, note}: ComposerProps, {text, permissions}: ComposerState) {
      const cannotSend = unavailable || !text.trim();
      return h(Fragment, null,
        h('label', {className:'sr-only', htmlFor:'device-agent-message'}, '给设备助手发消息'),
        h('textarea', {id:'device-agent-message', maxLength:2000, rows:2, required:true, ref:this.field,
          placeholder:'询问设备状态或描述要排查的问题', value:text, disabled,
          onInput:(event: import('preact').TargetedEvent<HTMLTextAreaElement>) =>
            this.setState({text:event.currentTarget.value}),
          onKeyDown:(event: import('preact').TargetedKeyboardEvent<HTMLTextAreaElement>) => {
            if (event.key === 'Enter' && !event.shiftKey && !event.isComposing && event.keyCode !== 229 && !cannotSend) {
              event.preventDefault();
              form.requestSubmit();
            }
          }}),
        h('details', {id:'device-agent-permissions', className:'device-agent-permissions', ref:this.details},
          h('summary', null, '本轮权限'),
          h('label', {className:'device-agent-share', title:'命令输出会发送给模型'},
            h('input', {id:'device-agent-commands', type:'checkbox', checked:permissions.commands, disabled:!access.commands,
              onChange:(event) => this.setPermission({commands:event.currentTarget.checked})}), '允许本轮在当前板卡运行命令'),
          h('p', {id:'device-agent-command-upgrade', className:'log-note', hidden:!access.desktop || access.commands},
            '执行服务升级后可用板端命令'),
          h('label', {className:'device-agent-share'},
            h('input', {id:'device-agent-serial', type:'checkbox', checked:permissions.serial, disabled:!access.target,
              onChange:(event) => this.setPermission({serial:event.currentTarget.checked})}), '允许本轮将所选设备的串口片段发给模型'),
          h('label', {className:'device-agent-desktop', htmlFor:'device-agent-desktop'}, '图形操作',
            h('select', {id:'device-agent-desktop', value:permissions.desktop, disabled:!access.desktop,
              onChange:(event: import('preact').TargetedEvent<HTMLSelectElement>) => {
                this.setPermission({desktop:event.currentTarget.value as DesktopPermission});
              }},
              h('option', {value:'none'}, '不使用桌面'), h('option', {value:'observe'}, '允许向模型共享截图'),
              h('option', {value:'interact'}, '允许截图、点击和按键'))),
          h('label', {className:'device-agent-share'},
            h('input', {id:'device-agent-cases', type:'checkbox', checked:permissions.cases, disabled:!access.desktop,
              onChange:(event) => this.setPermission({cases:event.currentTarget.checked})}), '允许启动用例库中的图形用例')),
        h('div', {className:'device-agent-controls'}, h('span', {id:'device-agent-status', role:'status'}, note),
          h('button', {id:'device-agent-send', className:'pri', type:'submit', disabled:cannotSend}, '发送')));
    }
  }

  function stepOutcome(event: ReplayStep, turn: ReplayTurn) {
    if (event.phase === 'tool-start') return turn.state === 'running' ? '正在执行' : '结果待核对';
    if (event.ok) return '完成';
    if (event.outcome === 'not-issued') return '未执行';
    return event.outcome === 'unknown' ? '回执待核对' : '未完成';
  }

  function pixel(value: unknown): value is number {
    return typeof value === 'number' && Number.isInteger(value);
  }

  function stepFacts(event: ReplayStep) {
    const facts = [], input = event.input;
    if (event.input_limits) {
      for (const [tool, count] of Object.entries(event.input_limits)) facts.push((labels[tool] || tool) + ' × ' + count);
    }
    if (event.duration_ms !== undefined) facts.push(event.duration_ms < 1000 ?
      event.duration_ms + ' ms' : (event.duration_ms / 1000).toFixed(1) + ' 秒');
    if (event.frame) facts.push(event.frame.width + ' × ' + event.frame.height);
    if (input && pixel(input.x) && pixel(input.y)) {
      let coordinates = '(' + input.x + ', ' + input.y + ')';
      if (pixel(input.end_x) && pixel(input.end_y)) coordinates += ' → (' + input.end_x + ', ' + input.end_y + ')';
      facts.push(coordinates);
      if (input.steps) facts.push((input.steps > 0 ? '向下滚动' : '向上滚动') + ' ' + Math.abs(input.steps));
    }
    if (event.shortcut?.length) facts.push(event.shortcut.join(' + '));
    if (event.run_id) facts.push('图形运行 ' + event.run_id);
    const channels: Record<string, string> = {ssh: 'SSH', adb: 'ADB', serial: '串口'};
    const channel = (name: string) => channels[name];
    if (event.attempts && event.attempts.length > 1) facts.push(event.attempts.map(attempt => channel(attempt.channel)).join(' → '));
    else if (event.channel) facts.push(channel(event.channel));
    if (Number.isInteger(event.exit_code)) facts.push('退出码 ' + event.exit_code);
    if (event.sid) facts.push('终端会话 ' + event.sid);
    if (event.terminal_access === 'observe') facts.push('旁观终端');
    if (event.terminal_access === 'write') facts.push('可在原会话输入');
    if (event.controller?.actor) {
      const owner = event.controller.actor;
      facts.push(owner === 'web' ? '网页客户端' + (event.controller.client ? ' · ' + event.controller.client : '')
        : owner.startsWith('device-agent/') ? '设备助手 · ' + owner.slice(-6) : owner);
    }
    if (event.id || event.request_id) facts.push('回执 ' + (event.id || event.request_id));
    if (event.error) facts.push(event.error);
    return facts.join(' · ');
  }

  function stepFrame(event: ReplayStep) { return event.replay_frame || event.frame?.id || event.frame_id || ''; }

  interface TraceAction {label: string; description?: string; open: () => void}

  function TraceRows({steps, turn, action}: {
    steps: ReplayStep[]; turn: ReplayTurn; action: (step: ReplayStep) => TraceAction | undefined;
  }) {
    return h(Fragment, null, steps.map((event, index) => {
      const facts = stepFacts(event);
      const button = action(event);
      return h('li', {key: index},
        h('strong', null, labels[event.tool] || event.tool), h('span', {className:'log-note'}, stepOutcome(event, turn)),
        event.decision && h('p', {'data-i18n-ignore':''}, event.decision),
        facts && h('small', {'data-i18n-ignore':'', className:event.error ? 'device-agent-warning' : ''}, facts),
        button && h('button', {type:'button', className:'device-agent-replay-link',
          'aria-label':button.description, onClick:button.open}, button.label));
    }));
  }

  function TurnTrace({turn}: {turn: ChatTurn}) {
    const steps = new Map<string | number | undefined, ReplayStep>();
    for (const event of turn.events || []) steps.set(event.step, event);
    if (!steps.size) return null;
    const frames = new Map(Object.entries(turn.recorded_frames || {}));
    for (const event of steps.values()) if (event.replay_frame && event.frame) frames.set(event.replay_frame, event.frame);
    const events = [...steps.values()];
    return h('details', {className:'device-agent-trace', open:expanded.get(turn.id) ?? turn.state === 'running',
      onToggle: event => expanded.set(turn.id, (event.currentTarget as HTMLDetailsElement).open)},
    h('summary', null, steps.size + ' 个执行步骤'),
    h('div', {className:'device-agent-trace-block'},
      events.some(event => frames.has(stepFrame(event))) && h('button', {type:'button', className:'device-agent-replay-link',
        onClick:() => openReplay(turn, steps, frames)}, '查看回放'),
      h('ol', null, h(TraceRows, {steps:events, turn, action: event => frames.has(stepFrame(event)) ? {
        label:'看此步画面', description:'看此步画面 · ' + (labels[event.tool] || event.tool),
        open:() => openReplay(turn, steps, frames, event),
      } : undefined}))));
  }

  function openReplay(turn: ReplayTurn, steps: Map<string | number | undefined, ReplayStep>,
      frames: Map<string, ReplayFrame>, selectedEvent: ReplayStep | null = null, caseRun: CaseRun | null = null) {
    releaseReplay();
    const timeline = [...steps.values()];
    const firstCapture = timeline.find(event => frames.has(stepFrame(event)));
    if (!firstCapture) return false;
    const firstFrame = stepFrame(firstCapture);
    const frameKey = (id: string) => frames.get(id)?.image_digest || id;
    const groups: FrameGroup[] = [{id: firstFrame, at: firstCapture.at, events: []}];
    for (const event of timeline) {
      const id = stepFrame(event);
      if (frames.has(id) && frameKey(id) !== frameKey(groups[groups.length - 1].id)) {
        groups.push({id, at: event.at, events: []});
      }
      groups[groups.length - 1].events.push(event);
    }
    const index = selectedEvent ? Math.max(0, groups.findIndex(group => group.events.includes(selectedEvent))) : 0;
    playback = {chat:active, turn, groups, frames, index, selectedEvent, caseRun, playing:false,
      images:new Map(), revision:0, placeholder:'正在读取截图…', eventsOpen:false};
    paintReplay();
    if (!replay.open) replay.showModal();
    void showReplayStep();
    return true;
  }

  function eventForFrame(state: Playback, group: FrameGroup) {
    return state.selectedEvent || group.events.find(step => framesAvailableForMarker(step, state.frames))
      || group.events.find(step => step.input) || group.events.find(step => step.replay_frame || step.frame)
      || group.events[0];
  }

  function paintReplay() {
    const state = playback, picture = state?.picture, displayed = state?.displayed;
    const count = state?.groups.length || 0, index = state?.index || 0;
    const requested = state && eventForFrame(state, state.groups[index]);
    const title = requested && (labels[requested.tool] || requested.tool);
    const event = displayed?.event;
    const position = (frame: number) => (frame + 1) + ' / ' + count;
    render(h(Fragment, null,
      h('div', {className:'agent-share-head'}, h('strong', {id:'device-agent-replay-title'}, '图形执行回放'),
        h('form', {method:'dialog'}, h('button', {type:'submit'}, '关闭'))),
      h('div', {className:'device-agent-replay-screen'},
        h('canvas', {id:'device-agent-replay-image', role:'img', hidden:!picture, ref:replayCanvas,
          width:picture?.width || 0, height:picture?.height || 0, 'aria-label':picture?.label}),
        h('span', {id:'device-agent-replay-placeholder', className:'log-note', role:'status',
          hidden:!state?.placeholder}, state?.placeholder || '')),
      h('div', {className:'device-agent-replay-controls'},
        h('button', {id:'device-agent-replay-previous', type:'button', disabled:index === 0,
          onClick:() => scrubReplay(index - 1)}, '上一帧'),
        h('button', {id:'device-agent-replay-play', type:'button', className:'pri', disabled:count < 2,
          onClick:togglePlayback}, state?.playing ? '暂停' : '播放'),
        h('button', {id:'device-agent-replay-next', type:'button', disabled:index >= count - 1,
          onClick:() => scrubReplay(index + 1)}, '下一帧'),
        h('input', {id:'device-agent-replay-seek', type:'range', min:0, max:Math.max(0,count - 1),
          value:String(index), disabled:count < 2, 'aria-label':'回放画面',
          'aria-valuetext':title && position(index) + ' · ' + title,
          onInput:input => scrubReplay(Number(input.currentTarget.value))}),
        h('span', {id:'device-agent-replay-position', 'data-i18n-ignore':''}, displayed ? position(displayed.index) : '')),
      h('section', {className:'device-agent-replay-caption', 'aria-live':'polite'},
        h('strong', {id:'device-agent-replay-step'}, state && event
          ? (labels[event.tool] || event.tool) + ' · ' + stepOutcome(event, state.turn) : ''),
        h('p', {id:'device-agent-replay-decision', 'data-i18n-ignore':''}, event?.decision || ''),
        h('p', {id:'device-agent-replay-facts', className:'log-note', 'data-i18n-ignore':''}, event ? stepFacts(event) : '')),
      h('details', {id:'device-agent-replay-events', className:'device-agent-trace device-agent-replay-events',
        open:!!state?.eventsOpen, onToggle:(change: import('preact').TargetedEvent<HTMLDetailsElement>) => {
          const open = change.currentTarget.open;
          if (state && playback === state && state.eventsOpen !== open) {
            state.eventsOpen = open;
            paintReplay();
          }
        }},
        h('summary', {id:'device-agent-replay-event-count'}, displayed ? '此帧 ' + displayed.group.events.length + ' 个步骤' : ''),
        h('ol', {id:'device-agent-replay-event-list'},
          state && displayed && h(TraceRows, {steps:displayed.group.events, turn:state.turn,
            action:step => framesAvailableForMarker(step, state.frames) ? {
              label:'标记位置', open:() => {
                if (playback !== state || state.groups[state.index] !== displayed.group) return;
                state.playing = false;
                state.selectedEvent = step;
                void showReplayStep();
              },
            } : undefined})))), replay);
  }

  function drawReplay(image: HTMLImageElement, input: ReplayInput | null | undefined, outcome?: string) {
    const ctx = replayCanvas.current?.getContext('2d');
    if (!ctx) return;
    ctx.clearRect(0, 0, image.naturalWidth, image.naturalHeight);
    ctx.drawImage(image, 0, 0);
    ctx.setLineDash([]);
    if (!input || !pixel(input.x) || !pixel(input.y)) return;
    const radius = Math.max(5, Math.round(Math.min(image.naturalWidth, image.naturalHeight) * .019));
    const {x, y, end_x, end_y} = input;
    if (x < 0 || y < 0 || x >= image.naturalWidth || y >= image.naturalHeight) return;
    ctx.beginPath();
    ctx.arc(x, y, radius, 0, 2 * Math.PI);
    if (pixel(end_x) && pixel(end_y)) {
      ctx.moveTo(x, y); ctx.lineTo(end_x, end_y);
      ctx.moveTo(end_x + radius, end_y); ctx.arc(end_x, end_y, radius, 0, 2 * Math.PI);
    }
    ctx.strokeStyle = '#17212b'; ctx.lineWidth = radius * .43; ctx.stroke();
    ctx.strokeStyle = outcome === 'acknowledged' ? '#ffb000' : '#fff';
    if (outcome !== 'acknowledged') ctx.setLineDash([radius * .45, radius * .3]);
    ctx.lineWidth = radius * .23; ctx.stroke();
    ctx.fillStyle = ctx.strokeStyle;
    ctx.fillRect(x - 1, y - 1, 3, 3);
  }

  function loadReplayImage(state: Playback, frameId: string) {
    const cached = state.images.get(frameId);
    if (cached) return cached.ready;
    const controller = new AbortController();
    const ready = (async () => {
      let url: string | undefined;
      try {
        const query = new URLSearchParams(state.caseRun
          ? {...state.caseRun, frame_id: frameId, format: 'png'}
          : {chat_id: state.chat, turn_id: state.turn.id || '', frame_id: frameId});
        const route = state.caseRun ? '/api/visual-case-replay?' : '/api/device-agent/frame?';
        const response = await fetch(route + query, {signal: controller.signal});
        if (!response.ok) return null;
        url = URL.createObjectURL(await response.blob());
        const image = new Image();
        image.src = url;
        await image.decode();
        const frame = state.frames.get(frameId);
        return frame && image.naturalWidth === frame.width && image.naturalHeight === frame.height ? image : null;
      } catch (_) {
        return null;
      } finally {
        if (url) URL.revokeObjectURL(url);
      }
    })();
    state.images.set(frameId, {controller, ready});
    return ready;
  }

  async function showReplayStep() {
    const state = playback;
    if (!state) return;
    const {groups, index} = state, group = groups[index];
    const event = eventForFrame(state, group);
    clearTimeout(state.timer);
    const revision = ++state.revision;
    const current = () => replay.open && playback === state && state.revision === revision;
    const frameId = group.id;
    const firstCachedIndex = Math.max(0, index - 1);
    const wanted = new Set(groups.slice(firstCachedIndex, firstCachedIndex + 4).map(({id}) => id));
    for (const [id, entry] of state.images) {
      if (wanted.has(id)) continue;
      entry.controller.abort();
      state.images.delete(id);
    }
    const pendingImage = loadReplayImage(state, frameId);
    for (const id of wanted) loadReplayImage(state, id);
    if (state.displayed?.group !== group) {
      state.placeholder = state.picture ? '正在读取下一帧…' : '正在读取截图…';
    }
    paintReplay();
    const image = await pendingImage;
    if (!current()) return;
    if (state.displayed?.group !== group) state.eventsOpen = false;
    state.displayed = {group, index, event};
    if (image) {
      state.picture = {width:image.naturalWidth, height:image.naturalHeight,
        label:(labels[event.tool] || event.tool) + ' · 原始截图 · ' + stepFacts(event)};
      state.placeholder = '';
    } else {
      state.images.delete(frameId);
      state.placeholder = state.picture ? '无法读取此帧截图 · 显示上一帧' : '无法读取此帧截图';
    }
    if (state.playing && index === groups.length - 1) state.playing = false;
    paintReplay();
    if (image) drawReplay(image, framesAvailableForMarker(event, state.frames) ? event.input : null, event.outcome);
    if (state.playing) {
      const elapsed = (groups[index + 1].at || 0) - (group.at || 0);
      state.timer = setTimeout(() => {
        if (current()) {
          state.index++;
          state.selectedEvent = null;
          void showReplayStep();
        }
      }, Math.max(800, Math.min(elapsed, 2400)));
    }
  }

  function framesAvailableForMarker(event: ReplayStep, frames: Map<string, ReplayFrame>) {
    return pixel(event.input?.x) && pixel(event.input?.y) && frames.has(stepFrame(event));
  }

  function scrubReplay(index: number) {
    if (!playback || !Number.isSafeInteger(index) || index < 0 || index >= playback.groups.length) return;
    playback.playing = false;
    playback.index = index;
    playback.selectedEvent = null;
    void showReplayStep();
  }

  function togglePlayback() {
    if (!playback) return;
    playback.playing = !playback.playing;
    if (playback.playing && playback.index === playback.groups.length - 1) {
      playback.index = 0;
      playback.selectedEvent = null;
    }
    void showReplayStep();
  }

  function releaseReplay() {
    clearTimeout(playback?.timer);
    for (const entry of playback?.images.values() || []) entry.controller.abort();
    playback = null;
    paintReplay();
  }
  replay.addEventListener('close', () => {
    if (!replay.open) releaseReplay();
  });
  paintReplay();

  function TurnAnswer({text}: {text: string}) {
    const attrs = {className:'device-agent-markdown', 'data-i18n-ignore':''};
    return markdown ? h('div', {...attrs, dangerouslySetInnerHTML:{__html:markdown.render(text)}})
      : h('div', attrs, text);
  }

  function TurnCard({turn, source}: {turn: ChatTurn; source: AgentSource}) {
    const executor = turn.events?.some(event => event.tool === 'gnome_login') ? 'DeckLab 登录检查' :
      executors[source] || executors.web;
    return h('div', {className:'device-agent-turn'},
      h('article', {className:'device-agent-user'}, h('p', {'data-i18n-ignore':''}, turn.message)),
      h('article', {className:'device-agent-answer'},
        h('header', null, h('strong', null, executor), h('time', null, timestamp(turn.completed || turn.started))),
        h(TurnTrace, {turn}),
        turn.answer ? h(TurnAnswer, {text:turn.answer}) : null,
        turn.state === 'running' ? h('p', {className:'log-note'}, turn.answer ? '正在生成…' : '正在处理…') :
          states[turn.state] && !turn.answer && h('p', {className:'device-agent-warning'}, states[turn.state]),
        turn.verdict && h('p', null, ({PASS:'用例通过', FAIL:'用例失败', INCONCLUSIVE:'结果未确认'})[turn.verdict]),
        turn.desktop_cleanup_confirmed === false && h('p', {className:'device-agent-warning'}, '请在设备页核对桌面会话是否已关闭。')));
  }

  function chatTurns() {
    const outgoing = pending.get(active);
    const turns = [...new Map([...olderTurns, ...(conversation ? conversation.turns : [])]
      .map(turn => [turn.id, turn])).values()];
    if (outgoing && !turns.some(turn => turn.id === outgoing.id)) turns.push(outgoing);
    // The suite reports a stopped runner before an unfinished chat turn expires.
    if (conversation?.visual_run_state === 'interrupted') {
      return turns.map(turn => turn.state === 'running' ? {...turn, state:'interrupted'} : turn);
    }
    return turns;
  }

  function ChatTimeline({turns, source, cursor, notice, warnings}: {
    turns: ChatTurn[]; source: AgentSource; cursor: string; notice: ChatNotice | null; warnings: string[];
  }) {
    return h(Fragment, null, notice ? h('p', {className:notice.warning ? 'device-agent-warning' : 'device-agent-empty'}, notice.text) : [
      cursor ? h('button', {key:'before:' + cursor, type:'button', className:'device-agent-earlier',
        disabled:!!earlierRead, onClick:loadEarlier}, earlierError || '更早的消息') : null,
      turns.length === 0 && h('p', {className:'device-agent-empty'}, '开始一段新会话，或从「会话」继续。'),
      ...turns.map(turn => h(TurnCard, {key:turn.id, turn, source})),
    ], warnings.map((warning, index) => h('p', {key:index, className:'device-agent-warning'}, warning)));
  }

  function paintTimeline(turns: ChatTurn[]) {
    render(h(ChatTimeline, {key:active, turns, source:conversation?.chat.source || 'web', cursor:previous,
      notice:chatNotice, warnings:chatWarnings}), log);
  }

  function showChatNotice(text: string, warning = false) {
    lastDisplay = '';
    chatNotice = {text, warning}; chatWarnings = [];
    paintTimeline([]);
  }

  function appendChatWarning(text: string) {
    chatWarnings.push(text);
    paintTimeline(chatTurns());
  }

  function renderChat(force = false) {
    refreshComposer();
    const turns = chatTurns();
    const signature = JSON.stringify([active, previous, conversation?.chat.source, turns]);
    if (!force && signature === lastDisplay) return;
    lastDisplay = signature;
    const stick = force || log.scrollHeight - log.scrollTop - log.clientHeight < 64;
    chatNotice = null; chatWarnings = [];
    paintTimeline(turns);
    if (stick) log.scrollTop = log.scrollHeight;
  }

  function refreshLater() {
    clearTimeout(pollTimer);
    if (chatVisible() && active && running()) pollTimer = setTimeout(() => loadChat(active), pending.has(active) ? 450 : 850);
  }

  async function loadChat(id: string, force = false) {
    if (!id || !chatVisible()) return;
    chatRead?.abort();
    const request = chatRead = new AbortController();
    const current = () => chatVisible() && active === id && chatRead === request && !request.signal.aborted;
    try {
      const data = await api<ChatHistory>('/api/device-agent/chats?chat_id=' + encodeURIComponent(id), undefined, request.signal);
      if (!current()) return;
      if (liveVisual) {
        if (data.chat.id !== id || data.chat.source !== 'visual' || typeof data.chat.board !== 'string'
            || !data.chat.board.startsWith(liveVisual.serial + ':')) throw new Error('会话与图形运行不匹配');
        liveVisual.waiting = false;
      }
      if (!conversation && data.chat.source !== 'web') settings.open = false;
      conversation = data;
      if (!olderTurns.length) previous = data.previous;
      renderChat(force);
    } catch (error) {
      if (!current()) return;
      let problem = error;
      const visual = liveVisual;
      if (visual?.waiting && error instanceof AgentRequestError && error.status === 404) {
        // The runner creates the group chat with its first case, after board and media preparation.
        try {
          const status = await api<{run_id: string; board?: {serial: string}; state: string}>(
            '/api/visual-case-run?' + new URLSearchParams({run_id:id}), undefined, request.signal);
          if (!current()) return;
          if (status.run_id !== id || status.board?.serial !== visual.serial) {
            throw new Error('执行记录与图形运行不匹配');
          }
          if (status.state === 'running' || status.state === 'queued') {
            showChatNotice('正在等待本次运行的第一条执行步骤…');
          } else {
            visual.waiting = false;
            showChatNotice('本次运行已结束，尚无执行步骤。');
          }
          return;
        } catch (statusError) {
          if (!current()) return;
          problem = statusError;
        }
      }
      if (problem instanceof AgentRequestError && (problem.status === 401 || problem.status === 403)) {
        showRestricted();
        return;
      }
      if (visual && (!(problem instanceof AgentRequestError) || problem.status < 500)) visual.waiting = false;
      if (!pending.has(id)) {
        showChatNotice(errorMessage(problem), true);
        if (problem instanceof AgentRequestError && problem.status === 404) remember('');
      }
    } finally {
      if (current()) {
        chatRead = null;
        refreshLater();
      }
    }
  }

  async function loadEarlier() {
    const id = active, cursor = previous;
    if (!chatVisible() || !cursor || earlierRead) return;
    const request = earlierRead = new AbortController();
    const current = () => chatVisible() && active === id && earlierRead === request && !request.signal.aborted;
    earlierError = '';
    paintTimeline(chatTurns());
    let scrollAnchor: {height: number; scroll: number} | null = null;
    try {
      const data = await api<ChatHistory>('/api/device-agent/chats?' + new URLSearchParams({chat_id: id, before: cursor}),
        undefined, request.signal);
      if (!current() || previous !== cursor) return;
      scrollAnchor = {height:log.scrollHeight, scroll:log.scrollTop};
      olderTurns = [...data.turns, ...olderTurns];
      previous = data.previous;
    } catch (error) {
      if (!current()) return;
      if (error instanceof AgentRequestError && (error.status === 401 || error.status === 403)) showRestricted();
      else earlierError = errorMessage(error);
    } finally {
      if (current()) {
        earlierRead = null;
        paintTimeline(chatTurns());
        if (scrollAnchor) log.scrollTop = scrollAnchor.scroll + log.scrollHeight - scrollAnchor.height;
      }
    }
  }

  interface DirectoryProps {visible: boolean; selected: string; onSelect(id: string): void}
  interface DirectoryState {
    search: string; source: AgentSource | ''; chats: AgentChat[]; next: string; error: string; loading: boolean;
  }

  class ChatDirectory extends Component<DirectoryProps, DirectoryState> {
    state: DirectoryState = {search:'', source:'', chats:[], next:'', error:'', loading:false};
    private searchInput = createRef<HTMLInputElement>();
    private timer?: number;
    private request: AbortController | null = null;

    componentDidMount() { if (this.props.visible) this.reopen(); }

    componentDidUpdate(previous: DirectoryProps, state: DirectoryState) {
      if (!this.props.visible) {
        if (previous.visible) this.cancel();
        return;
      }
      if (!previous.visible) this.reopen();
      else if (state.source !== this.state.source) this.readPage();
      else if (state.search.trim() !== this.state.search.trim()) this.readPage('', true);
    }

    componentWillUnmount() { this.cancel(); }

    private reopen() {
      this.readPage();
      this.searchInput.current?.focus();
    }

    private cancel() {
      clearTimeout(this.timer);
      this.request?.abort();
      this.request = null;
    }

    private readPage(cursor = '', debounce = false) {
      this.cancel();
      const request = this.request = new AbortController();
      const query = {before:cursor, q:this.state.search.trim(), source:this.state.source};
      this.setState({loading:true, error:'', ...(cursor ? {} : {chats:[], next:''})});
      const read = async () => {
        try {
          const result = await api<ChatList>('/api/device-agent/chats?' + new URLSearchParams(query), undefined, request.signal);
          if (request.signal.aborted) return;
          this.setState(({chats}) => ({
            chats:[...new Map([...chats, ...result.chats].map(chat => [chat.id, chat])).values()],
            next:result.next,
          }));
        } catch (error) {
          if (request.signal.aborted) return;
          if (error instanceof AgentRequestError && (error.status === 401 || error.status === 403)) showRestricted();
          else this.setState({error:errorMessage(error)});
        } finally {
          if (!request.signal.aborted) {
            this.request = null;
            this.setState({loading:false});
          }
        }
      };
      if (debounce) this.timer = setTimeout(read, 180);
      else void read();
    }

    render({selected, onSelect}: DirectoryProps, {search, source, chats, next, loading, error}: DirectoryState) {
      const status = loading ? '正在读取会话…' : chats.length ? '' :
        search.trim() || source ? '没有匹配的会话' : '还没有会话';
      return h(Fragment, null,
        h('label', {className:'sr-only', htmlFor:'device-agent-search'}, '搜索会话'),
        h('input', {id:'device-agent-search', type:'search', placeholder:'搜索会话或设备', maxLength:100,
          ref:this.searchInput, value:search, onInput:(event) => this.setState({search:event.currentTarget.value})}),
        h('label', {className:'sr-only', htmlFor:'device-agent-source'}, '会话类型'),
        h('select', {id:'device-agent-source', value:source, onChange:(event: import('preact').TargetedEvent<HTMLSelectElement>) =>
          this.setState({source:event.currentTarget.value as AgentSource | ''})},
        h('option', {value:''}, '全部会话'), h('option', {value:'web'}, sources.web),
        h('option', {value:'visual'}, sources.visual), h('option', {value:'diagnostics'}, sources.diagnostics)),
        h('div', {id:'device-agent-chat-list', 'aria-busy':loading}, chats.map(chat =>
          h('button', {key:chat.id, className:'device-agent-chat', type:'button', 'aria-current':String(chat.id === selected),
            onClick:() => onSelect(chat.id)},
          h('strong', {'data-i18n-ignore':''}, chat.title), h('time', null, timestamp(chat.updated)),
          h('small', null, sources[chat.source], ' · ',
            chat.target ? h('span', {'data-i18n-ignore':''}, chat.target) : '设备概览',
            states[chat.state] ? ' · ' + states[chat.state] : '')))),
        h('p', {id:'device-agent-list-status', className:'log-note', role:'status'},
          error ? h('span', {'data-i18n-ignore':''}, error) : status),
        h('button', {id:'device-agent-more-chats', type:'button', hidden:!next, disabled:loading, onClick:() => {
          if (!this.request && next) this.readPage(next);
        }}, '更多会话'));
    }
  }

  function paintDirectory(visible: boolean) {
    render(h(ChatDirectory, {visible, selected:active, onSelect:selectChat}), history);
  }

  function showHistory(show: boolean, refresh = true) {
    if (panelAccess !== 'allowed') return;
    const next = show ? 'directory' : 'conversation';
    if (next !== panelMode) cancelChatReads();
    panelMode = next;
    refreshComposer();
    paintDirectory(panelOpen && show);
    if (!show) {
      composer.current?.focus();
      if (refresh && active) {
        if (conversation) paintTimeline(chatTurns());
        void loadChat(active);
        return;
      }
    }
    refreshLater();
  }

  function selectChat(id: string, live?: VisualRunScope) {
    if (panelAccess !== 'allowed') return;
    cancelChatReads();
    active = id; conversation = null; olderTurns = []; previous = ''; composer.current?.clear();
    liveVisual = live ? {...live, waiting:true} : null;
    if (liveVisual) settings.open = false;
    lastDisplay = ''; remember(id); ++composerVersion; showHistory(false, false);
    if (id) {
      showChatNotice('正在读取聊天记录…');
      void loadChat(id, true);
    } else renderChat(true);
  }

  function open(show: boolean) {
    if (show && !panelOpen) document.dispatchEvent(new Event('decklab:before-sidebar-open'));
    panelOpen = show;
    pane.hidden = !panelOpen;
    $('workspace').classList.toggle('agent-open', panelOpen);
    paintShell();
    if (!show) {
      pendingArchive = null;
      clearTimeout(pollTimer);
      cancelChatReads();
      if (panelAccess === 'allowed') paintDirectory(false);
      $('b-device-agent').focus();
      return;
    }
    if (panelAccess !== 'allowed') {
      $('device-agent-close').focus();
      return;
    }
    loadMarkdown();
    settings.open = !available && (!conversation || conversation.chat.source === 'web');
    if (pendingArchive) {
      const {id, live} = pendingArchive;
      pendingArchive = null;
      selectChat(id, live);
    } else if (!active && remembered()) selectChat(remembered());
    else if (!active || panelMode === 'directory') showHistory(true);
    else {
      refreshComposer();
      if (conversation) paintTimeline(chatTurns());
      void loadChat(active);
    }
    if (!available && !configured) $('device-agent-url').focus();
    if (available && !boardCommandSupport) void loadSettings(false);
  }

  Object.assign(global, {DeckLabDeviceAgent: {
    selectionChanged: refreshComposer,
    openArchive(id: string, live?: VisualRunScope) {
      if (panelAccess !== 'restricted') pendingArchive = {id, live};
      open(true);
    },
    async openCaseReplay(run_id: string, case_id: string, current: () => boolean, signal?: AbortSignal) {
      const query = {run_id, case_id};
      const data = await api<CaseReplay>('/api/visual-case-replay?' + new URLSearchParams(query), undefined, signal);
      if (signal?.aborted || !current()) return;
      const steps = new Map(data.steps.map((event, index) => [index, event]));
      const frames = new Map(Object.entries(data.frames));
      const used = new Set(data.steps.map(stepFrame));
      for (const [id, frame] of frames) {
        if (!used.has(id)) steps.set(steps.size, {tool:'capture_desktop', phase:'tool-end', ok:true, frame});
      }
      if (!openReplay({state: data.run_state}, steps, frames, null, query)) throw new Error('这项用例尚无可回放画面');
    }
  }});
  pane.addEventListener('keydown', event => {
    if (event.key === 'Escape' && !event.defaultPrevented) {
      if (panelAccess === 'allowed' && panelMode === 'directory') showHistory(false);
      else open(false);
    }
  });

  function submitTurn(text: string, access: ComposerAccess, permissions: TurnPermissions) {
    const {board, unavailable, access: current} = composerContext();
    if (!chatVisible() || unavailable) return false;
    const granted = Boolean(current.target) && current.target === access.target && current.version === access.version;
    const allowCases = granted && current.desktop && permissions.cases;
    const mode = granted && current.desktop ? permissions.desktop : 'none';
    const id = active || identity(), request = identity();
    active = id; remember(id); ++composerVersion;
    pending.set(id, {id: request, message: text, state: 'running', started: Date.now(), events: []});
    renderChat(true); refreshLater();
    void sendTurn({chat_id:id, request_id:request, message:text, key:board?.key || '',
      connection_id:board?.connection_id || '', share_serial:granted && permissions.serial,
      desktop:allowCases && !boardCommandSupport ? 'none' : mode, allow_visual_cases:allowCases,
      allow_board_commands:granted && current.commands && permissions.commands,
      share_terminal:terminalObserveSupport && granted && current.desktop, stream_answer:true});
    return true;
  }

  async function sendTurn(payload: TurnRequest) {
    const id = payload.chat_id, epoch = chatEpoch;
    const viewing = () => chatVisible() && id === active;
    const current = () => viewing() && epoch === chatEpoch;
    try {
      const data = await api<{history_error?: string}>('/api/device-agent', payload);
      pending.delete(id);
      if (viewing()) {
        await loadChat(id);
        if (current() && data.history_error) appendChatWarning(data.history_error);
      }
    } catch (error) {
      pending.delete(id);
      if (viewing()) {
        await loadChat(id);
        if (!current()) return;
        appendChatWarning(errorMessage(error));
        if (!conversation) { active = ''; remember(''); }
      }
    } finally {
      refreshComposer(); refreshLater();
    }
  }

  function ModelSettings() {
    const busy = modelAction !== null;
    return h(Fragment, null,
      h('summary', null, '模型设置'),
      h('form', {id:'device-agent-config-form', onSubmit:(event: import('preact').TargetedEvent<HTMLFormElement>) => {
        event.preventDefault();
        void updateModel('config', {url:$('device-agent-url').value.trim(), key:$('device-agent-key').value.trim()});
      }},
      h('label', {htmlFor:'device-agent-url'}, 'DeepSeek API 地址'),
      h('input', {id:'device-agent-url', type:'url', placeholder:'https://api.deepseek.com', autoComplete:'off',
        required:true, disabled:modelAction === 'config'}),
      h('label', {htmlFor:'device-agent-key'}, 'API Key'),
      h('input', {id:'device-agent-key', type:'password', autoComplete:'new-password', maxLength:4096, required:!configured,
        disabled:modelAction === 'config', placeholder:configured ? '已保存，留空沿用' : ''}),
      h('p', {id:'device-agent-runtime', className:'log-note', role:'status'}, modelStatus),
      h('div', {className:'device-agent-controls'},
        h('button', {id:'device-agent-runtime-retry', type:'button', disabled:busy,
          hidden:!configured || available || runtimeState === 'preparing', onClick:() => updateModel('runtime')}, '重新准备环境'),
        h('button', {id:'device-agent-check', type:'button', disabled:busy || !available, onClick:() => updateModel('check')}, '检查图形模型'),
        h('button', {id:'device-agent-save', type:'submit', className:'pri', disabled:busy}, '保存'))));
  }

  function paintModelSettings() { render(h(ModelSettings, null), settings); }

  function showRuntime(data: RuntimeSettings, fill: boolean) {
    const firstAllowed = panelAccess !== 'allowed';
    panelAccess = 'allowed';
    accessNotice = '';
    clearTimeout(preparing);
    available = data.available === true; configured = data.configured === true;
    boardCommandSupport = data.board_commands === true;
    terminalObserveSupport = data.terminal_observe === true;
    const runtimeLabels: Record<string, string> = {ready: 'Hermes 容器已就绪', unconfigured: '填写模型地址和 API Key 后即可启用',
      'docker-missing': '请在控制机安装 Docker，再重新准备环境。',
      'docker-unavailable': '无法连接控制机的 Docker 引擎，启动后重新准备环境。',
      'docker-permission-denied': '设备助手没有访问 Docker 引擎的权限，请联系控制机管理员。',
      'docker-linux-required': '请将 Docker 切换到 Linux 容器模式，再重新准备环境。',
      'image-unavailable': 'Hermes 镜像准备失败。请核对镜像来源，或导入同版离线镜像后重新准备环境。',
      preparing: '正在准备 Hermes 容器，首次启用需要下载镜像…'};
    runtimeState = data.runtime || '';
    modelStatus = runtimeLabels[runtimeState] || '';
    paintModelSettings();
    if (fill) $('device-agent-url').value = data.url || '';
    if (data.runtime === 'preparing') preparing = setTimeout(() => loadSettings(false), 1500);
    refreshComposer();
    if (firstAllowed && panelOpen) open(true);
  }

  function showRestricted(reason?: string) {
    clearTimeout(preparing);
    clearTimeout(pollTimer);
    available = configured = boardCommandSupport = terminalObserveSupport = false;
    settingsRead = null;
    ++modelGeneration;
    modelAction = null;
    active = ''; conversation = null; olderTurns = []; previous = ''; lastDisplay = '';
    pending.clear();
    runtimeState = modelStatus = '';
    render(null, settings);
    cancelChatReads();
    pendingArchive = liveVisual = null;
    panelAccess = 'restricted';
    panelMode = 'directory';
    accessNotice = reason ||
      '设备助手需要主访问权限。请在控制机使用本机地址访问，或为远程访问配置主访问凭证。';
    chatNotice = null; chatWarnings = [];
    render(null, history); render(null, log); render(null, form);
    paintShell();
    if (panelOpen) $('device-agent-close').focus();
  }

  async function loadSettings(fill: boolean) {
    if (modelAction) return;
    const request = {};
    settingsRead = request;
    try {
      const data = await api<RuntimeSettings>('/api/device-agent');
      if (settingsRead === request) showRuntime(data, fill);
    } catch (error) {
      if (settingsRead !== request) return;
      if (error instanceof AgentRequestError && (error.status === 401 || error.status === 403)) showRestricted();
      else showRestricted(error instanceof AgentRequestError && error.status === 503 ? error.message : '暂时无法读取设备助手状态，请重新检查。');
    }
  }

  async function updateModel(action: ModelAction, payload: object = {}) {
    if (modelAction || panelAccess !== 'allowed' || action === 'check' && !available ||
        action === 'runtime' && (!configured || available || runtimeState === 'preparing')) return;
    modelAction = action;
    const generation = ++modelGeneration;
    settingsRead = null;
    clearTimeout(preparing);
    if (action === 'check') modelStatus = '正在用样图检查已保存的模型…';
    paintModelSettings();
    try {
      if (action === 'check') {
        const result = await api<{answer: string}>('/api/device-agent/check', payload);
        if (generation === modelGeneration) modelStatus = result.answer;
      } else {
        const data = await api<RuntimeSettings>('/api/device-agent/' + action, payload);
        if (generation !== modelGeneration) return;
        showRuntime(data, action === 'config');
        if (action === 'config' && data.available) settings.open = false;
      }
    } catch (error) {
      if (generation !== modelGeneration) return;
      if (error instanceof AgentRequestError && (error.status === 401 || error.status === 403)) showRestricted();
      else modelStatus = errorMessage(error);
    } finally {
      if (generation === modelGeneration) {
        modelAction = null;
        if (action === 'config') $('device-agent-key').value = '';
        paintModelSettings();
      }
    }
  }

  paintShell();
  form = $('device-agent-form');
  settings = $('device-agent-config');
  history = $('device-agent-history');
  log = $('device-agent-log');
  void loadSettings(true);
})(window);
