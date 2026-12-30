import {confirmCaseAction, type CaseApproval} from './case-approval';
import {Composer, type ComposerAccess, type DesktopPermission, type TurnPermissions} from './composer';
import {stepFrame, type ReplayFrame, type ReplayStep} from './turn-trace';
import {ChatTimeline, executors, states, timestamp, type AgentSource, type ChatNotice, type ChatTurn} from './timeline';
import {createReplay} from './replay';
import {createDeviceAgentModelSettings} from './model-settings';

export interface AgentBoard {key: string; management_mode?: string; alive?: boolean; serial?: string; connection_id?: string; label?: string; hostname?: string}

export function mountDeviceAgent(browser: Window, selected: () => AgentBoard | null,
    reviewTerminal?: (sid: string, connectionId: string) => void) {
  interface AgentChat {
    id: string; board: string; title: string; target?: string; source: AgentSource; state: string;
    updated?: number; started?: number; principal?: string;
  }
  interface ChatHistory {chat: AgentChat; turns: ChatTurn[]; previous: string; visual_run_state?: string}
  interface ChatList {chats: AgentChat[]; next: string}
  interface VisualRunScope {serial: string; target: string}
  interface TurnRequest {
    chat_id: string; request_id: string; message: string; key: string; connection_id: string;
    allow_case_tools?: boolean; resume_only?: boolean; share_serial: boolean; desktop: DesktopPermission; allow_visual_cases: boolean;
    allow_board_commands: boolean; share_terminal: boolean; stream_answer: boolean;
  }
  interface CaseReplay {run_state: string; steps: ReplayStep[]; frames: Record<string, ReplayFrame>}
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
    markdownit?: (options: {html: boolean; linkify: boolean; breaks: boolean}) => Markdown;
  }
  type PanelAccess = 'checking' | 'allowed' | 'restricted';
  type PanelMode = 'directory' | 'conversation';
  interface AgentElement {
    (id: 'device-agent-url'): HTMLInputElement;
    (id: 'device-agent-config'): HTMLDetailsElement;
    (id: 'device-agent-form'): HTMLFormElement;
    (id: 'device-agent-replay'): HTMLDialogElement;
    (id: string): HTMLElement;
  }

  const global = browser as Window & AgentGlobals;
  const {fetch} = global.DeckLabUI;
  const $ = global.DeckLabUI.byId as AgentElement;
  const {h, render, Fragment, Component, createRef} = global.preact;
  const pane = $('device-agent'), entry = $('device-agent-entry');
  let form: HTMLFormElement, settings: HTMLDetailsElement, history: HTMLElement, log: HTMLElement;
  const composer = createRef<Composer>();
  const replay = $('device-agent-replay');
  const sources = {web: '设备助手对话', diagnostics: '外部诊断', visual: '图形用例执行'};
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
  // The directory stores the last turn, while a detail read can confirm its runner stopped.
  const interrupted = new Map<string, {updated: number; principal: string; target: string}>();
  let active = '', conversation: ChatHistory | null = null, olderTurns: ChatTurn[] = [], previous = '', lastDisplay = '';
  let chatNotice: ChatNotice | null = null, chatWarnings: string[] = [];
  let composerVersion = 0;
  let pollTimer: number | undefined;
  let panelOpen = false, panelMode: PanelMode = 'directory', panelAccess: PanelAccess = 'checking';
  let accessNotice = '', pendingArchive: {id: string; live?: VisualRunScope} | null = null;
  let liveVisual: (VisualRunScope & {waiting: boolean}) | null = null;
  let chatEpoch = 0, chatRead: AbortController | null = null, earlierRead: AbortController | null = null;
  let earlierError = '';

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

  const openReplay = createReplay(replay, fetch, global.preact);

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
    const {available, board_commands, terminal_observe} = model.runtime;
    const target = available ? approval(board) : null;
    const needsBoard = Boolean(available && model.runtime.can_configure === false && !target);
    const port = Boolean(target && board?.management_mode === 'port' && board.alive && !board.serial);
    const identified = Boolean(target && board?.serial && board.management_mode !== 'port');
    const desktop = identified && model.runtime.desktop_available !== false;
    // Older workers distinguish maintainers by hiding model configuration.
    const cases = desktop && model.runtime.can_configure !== false && model.runtime.visual_cases !== false;
    return {
      board, chat, readonly, hidden,
      access:{version:composerVersion, target, identified, desktop, cases, port, terminal:identified && terminal_observe === true,
        commands:port ? model.runtime.port_commands === true : identified && board_commands === true,
        caseTools:identified && model.runtime.case_tools === true},
      disabled:readonly || wrongBoard, unavailable:hidden || loading || working || !available || wrongBoard || needsBoard,
      note:wrongBoard ? '切到原设备继续，或新建会话' : working ? '设备助手正在处理' : needsBoard ? '请先选择可维护的在线设备' : '',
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
          onClick:() => model.load(true)}, '重新检查')),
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
    render(panelAccess === 'allowed' ? h(Composer, {ref:composer, access, unavailable, disabled, note,
      send:submitTurn, submitForm:() => form.requestSubmit()}) : null, form);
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

  function paintTimeline(turns: ChatTurn[]) {
    const chat = active, renderer = markdown;
    render(h(ChatTimeline, {
      key:chat, turns, source:conversation?.chat.source || 'web', cursor:previous, notice:chatNotice,
      warnings:chatWarnings, earlierPending:!!earlierRead, earlierError, loadEarlier,
      expanded, setExpanded:(id, open) => { expanded.set(id, open); },
      renderMarkdown:renderer && (text => renderer.render(text)),
      resumeCase:!pending.has(chat) && model.runtime.case_tools && conversation?.chat.source==='web' ?
        turn=>resumeCase(chat,turn) : undefined,
      currentConnection:selected()?.connection_id,
      reviewTerminal:reviewTerminal && ((sid, connectionId) => {
        if (active === chat && connectionId === selected()?.connection_id) reviewTerminal(sid, connectionId);
      }),
      openReplay:(turn, steps, frames, event) => {
        if (active === chat) openReplay(chat, turn, steps, frames, event);
      },
    }), log);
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
    const signature = JSON.stringify([active, previous, conversation?.chat.source, selected()?.connection_id, pending.has(active), model.runtime.case_tools, turns]);
    if (!force && signature === lastDisplay) return;
    lastDisplay = signature;
    const stick = force || log.scrollHeight - log.scrollTop - log.clientHeight < 64;
    chatNotice = null; chatWarnings = [];
    paintTimeline(turns);
    if (stick) log.scrollTop = log.scrollHeight;
  }

  function refreshLater() {
    clearTimeout(pollTimer);
    // A failed live read is not evidence the suite is still running.
    // Reopening the conversation checks the same run again.
    if (chatNotice?.warning && (liveVisual || conversation?.chat.source === 'visual')) return;
    if (chatVisible() && active && running()) {
      pollTimer = setTimeout(() => loadChat(active, 'watch'), pending.has(active) ? 450 : 850);
    }
  }

  async function loadChat(id: string, mode: 'refresh' | 'open' | 'watch' = 'refresh') {
    if (!id || !chatVisible()) return;
    clearTimeout(pollTimer);
    chatRead?.abort();
    const request = chatRead = new AbortController();
    const current = () => chatVisible() && active === id && chatRead === request && !request.signal.aborted;
    try {
      const snapshot = conversation;
      if (mode === 'watch' && snapshot?.chat.id === id && snapshot.chat.source === 'web') {
        const turn = snapshot.turns[snapshot.turns.length - 1];
        if (turn?.state === 'running') {
          const query = new URLSearchParams({chat_id:id, turn_id:turn.id});
          try {
            const update = await api<{chat_id: string; turn: ChatTurn}>('/api/device-agent/chats?' + query,
              undefined, request.signal);
            if (!current()) return;
            if (update.chat_id === id && update.turn?.id === turn.id && update.turn.state === 'running') {
              conversation = {...snapshot, turns:[...snapshot.turns.slice(0, -1), update.turn]};
              renderChat();
              return;
            }
          } catch (error) {
            if (!current()) return;
            if (error instanceof AgentRequestError && [401, 403].includes(error.status)) throw error;
          }
        }
      }
      // Reload the conversation after a turn completes, or when a visual suite
      // may have started a new case that has not appeared in the timeline yet.
      const data = await api<ChatHistory>('/api/device-agent/chats?chat_id=' + encodeURIComponent(id), undefined, request.signal);
      if (!current()) return;
      if (liveVisual) {
        if (data.chat.id !== id || data.chat.source !== 'visual' || typeof data.chat.board !== 'string'
            || !data.chat.board.startsWith(liveVisual.serial + ':')) throw new Error('会话与图形运行不匹配');
        liveVisual.waiting = false;
      }
      if (!conversation && data.chat.source !== 'web') settings.open = false;
      const {updated, principal, target} = data.chat;
      if (data.chat.id === id && data.chat.source === 'visual' && data.visual_run_state === 'interrupted' &&
          typeof principal === 'string' && typeof target === 'string' && typeof updated === 'number' &&
          updated === data.turns[data.turns.length - 1]?.started) {
        interrupted.set(id, {updated, principal, target});
      } else interrupted.delete(id);
      conversation = data;
      if (!olderTurns.length) previous = data.previous;
      renderChat(mode === 'open');
    } catch (error) {
      if (!current()) return;
      let problem = error;
      const visual = liveVisual;
      if (visual?.waiting && error instanceof AgentRequestError && error.status === 404) {
        // The runner creates the group chat with its first case, after board and media preparation.
        try {
          const status = await api<{run_id: string; board?: {serial: string}; state: string; error?: string}>(
            '/api/visual-case-run?' + new URLSearchParams({run_id:id}), undefined, request.signal);
          if (!current()) return;
          if (status.run_id !== id || status.board?.serial !== visual.serial) {
            throw new Error('执行记录与图形运行不匹配');
          }
          if (status.state === 'running' || status.state === 'queued') {
            showChatNotice('正在等待本次运行的第一条执行步骤…');
          } else {
            visual.waiting = false;
            showChatNotice(status.error || '本次运行已结束，尚无执行步骤。', !!status.error);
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
          for (const chat of result.chats) {
            const seen = interrupted.get(chat.id);
            if (!seen) continue;
            if (chat.source === 'visual' && chat.state === 'running' && chat.principal === seen.principal &&
                chat.target === seen.target && chat.updated === seen.updated && chat.started === seen.updated) {
              chat.state = 'interrupted';
            } else interrupted.delete(chat.id);
          }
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
      void loadChat(id, 'open');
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
    const {available, configured, board_commands} = model.runtime;
    // Only the owner configures the model; maintainers see readiness instead.
    const configurable = model.runtime.can_configure !== false;
    settings.hidden = !configurable;
    settings.open = configurable && !available && (!conversation || conversation.chat.source === 'web');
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
    if (configurable && !available && !configured) $('device-agent-url').focus();
    if (available && !board_commands) void model.load(false);
  }

  const deviceAgent = {
    selectionChanged() {
      if (chatVisible() && (conversation || pending.has(active))) renderChat();
      else refreshComposer();
    },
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
      if (!openReplay(active, {state: data.run_state}, steps, frames, null, query)) throw new Error('这项用例尚无可回放画面');
    }
  };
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
    if (permissions.caseTools && !(granted && current.caseTools)) return false;
    const direct = granted && !permissions.caseTools;
    const allowCases = direct && current.cases && permissions.cases;
    const mode = direct && current.desktop ? permissions.desktop : 'none';
    const id = active || identity(), request = identity();
    active = id; remember(id); ++composerVersion;
    pending.set(id, {id: request, message: text, state: 'running', started: Date.now(), events: []});
    renderChat(true); refreshLater();
    void sendTurn({chat_id:id, request_id:request, message:text, key:board?.key || '',
      connection_id:board?.connection_id || '', share_serial:direct && permissions.serial,
      ...(permissions.caseTools ? {allow_case_tools:true} : {}),
      desktop:allowCases && !model.runtime.board_commands ? 'none' : mode, allow_visual_cases:allowCases,
      allow_board_commands:direct && current.commands && permissions.commands,
      share_terminal:direct && current.terminal && permissions.terminal, stream_answer:true});
    return true;
  }

  function resumeCase(chat:string,turn:ChatTurn) {
    const {board,access,disabled}=composerContext();
    if (!chatVisible() || active!==chat || pending.has(chat) || turn.state!=='running' || !turn.allow_case_tools) return;
    if (disabled || !access.caseTools || !board?.connection_id) {
      appendChatWarning('请先切换到发起请求时的板卡和连接。');
      return;
    }
    pending.set(chat,turn);renderChat(true);refreshLater();
    void sendTurn({chat_id:chat,request_id:turn.id,message:turn.message,key:board.key,connection_id:board.connection_id,
      desktop:'none',share_serial:false,allow_visual_cases:false,allow_case_tools:true,resume_only:true,
      allow_board_commands:false,share_terminal:false,stream_answer:true});
  }

  async function sendTurn(payload: TurnRequest) {
    const id = payload.chat_id, epoch = chatEpoch;
    const viewing = () => chatVisible() && id === active;
    const current = () => viewing() && epoch === chatEpoch;
    try {
      type TurnProgress = {browser_step?: number; browser_method?: 'model' | 'tools/call';
        browser_token?: string; history_error?: string; allow_case_tools?: boolean; case_approval?: CaseApproval};
      async function advance(path: string, body: object) {
        try {
          return await api<TurnProgress>(path, body);
        } catch (error) {
          if (error instanceof AgentRequestError) throw error;
          // The server returns the same receipt for a repeated step number.
          return api<TurnProgress>(path, body);
        }
      }
      let data = await advance('/api/device-agent', {...payload, browser_execution:true});
      while (typeof data.browser_step === 'number' && data.browser_method && data.browser_token) {
        if (Boolean(data.allow_case_tools) !== Boolean(payload.allow_case_tools) ||
            (data.case_approval && !payload.allow_case_tools)) {
          throw new Error('用例助手授权与本轮不一致，请查看原会话。');
        }
        const action = data.case_approval;
        const extra: {allow_case_tools?: boolean; case_approval_id?: string; decline_case?: boolean} = {};
        if (payload.allow_case_tools) extra.allow_case_tools = true;
        if (action) {
          const matches = () => current() && payload.key === action.key && payload.connection_id === action.connection_id
            && approval(selected()) === approval(action);
          const accepted = matches() && await confirmCaseAction(action) && matches();
          extra.case_approval_id = action.approval_id;
          if (!accepted) extra.decline_case = true;
        }
        data = await advance('/api/device-agent/step', {request_id:payload.request_id, ...extra,
          step:data.browser_step, method:data.browser_method, token:data.browser_token});
      }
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
        const message = errorMessage(error);
        const archived = conversation?.turns.find(turn => turn.id === payload.request_id);
        if (archived?.state !== 'failed' || archived.answer !== message) appendChatWarning(message);
        if (!conversation) { active = ''; remember(''); }
      }
    } finally {
      refreshComposer(); refreshLater();
    }
  }

  function showRestricted(reason?: string) {
    clearTimeout(pollTimer);
    model.clear();
    active = ''; conversation = null; olderTurns = []; previous = ''; lastDisplay = '';
    pending.clear();
    interrupted.clear();
    cancelChatReads();
    pendingArchive = liveVisual = null;
    panelAccess = 'restricted';
    panelMode = 'directory';
    accessNotice = reason ||
      '设备助手需要主访问权限，或维护者角色对授权板卡的权限。请在控制机使用本机地址访问，或为远程访问配置主访问凭证。';
    chatNotice = null; chatWarnings = [];
    render(null, history); render(null, log); render(null, form);
    paintShell();
    if (panelOpen) $('device-agent-close').focus();
  }

  const model = createDeviceAgentModelSettings({
    host:() => settings, api, requestId:identity, isAllowed:() => panelAccess === 'allowed',
    onRuntime() {
      const firstAllowed = panelAccess !== 'allowed';
      panelAccess = 'allowed';
      accessNotice = '';
      refreshComposer();
      if (firstAllowed && panelOpen) open(true);
    },
    onRestricted:showRestricted,
    statusOf:error => error instanceof AgentRequestError ? error.status : undefined,
  });

  paintShell();
  form = $('device-agent-form');
  settings = $('device-agent-config');
  history = $('device-agent-history');
  log = $('device-agent-log');
  void model.load(true);
  return deviceAgent;
}
