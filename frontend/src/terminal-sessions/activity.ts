const deckLabTerminalActivity = (function (browser: Window) {
  'use strict';

  type ActivityKind = 'ssh' | 'adb';
  interface SessionActivity {
    sid: string;
    actor?: string;
    ip?: string;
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

  interface View {gen: number; key: string; serial?: string; connectionId?: string}
  const global = browser as Window & {DeckLabTerminalSessions: object};
  const {h, render, Fragment} = global.preact;
  const {byId: $, fetch, showTerminalStatus} = global.DeckLabUI;
  function errorMessage(error: unknown) { return error instanceof Error ? error.message : String(error); }

  const activityStates = new Map([['active','已连接'], ['closed','已关闭'], ['completed','已完成'],
    ['interrupted','已中断'], ['unknown','结果未知']]);
  const actionNames = new Map([
    ['desktop-adb','远程桌面 · ADB'], ['desktop-connection','远程桌面 · 连接决策'],
    ['desktop-clipboard-read','远程桌面 · 读取剪贴板'],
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
    private mounted = true;
    componentWillUnmount() { this.mounted = false; }

    componentDidUpdate(_previous: ActivityProps, previous: ActivityState) {
      if (this.state.days !== previous.days) this.firstDay.current?.focus();
    }

    private async open(kind: ActivityKind, prefix: string, label: string) {
      const {entry, actions} = this.props;
      if (!this.mounted || !actions.isCurrent() || this.opening) return;
      if (entry.status === 'active') { actions.openLive(entry, kind); return; }
      this.opening = true;
      this.setState({pending:true});
      try {
        const files = await actions.loadFiles();
        if (!this.mounted || !actions.isCurrent()) return;
        const days = files.filter(file => file.startsWith(prefix) && /^\d{8}\.log$/.test(file.slice(prefix.length)))
          .sort().reverse();
        if (days.length === 1) actions.openArchive(days[0], label);
        else this.setState({days});
      } catch (error) {
        if (!this.mounted || !actions.isCurrent()) return;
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
                onClick:() => { if (this.mounted && actions.isCurrent()) actions.openArchive(file, label + ' · ' + date); }}, date);
            }) : '该会话没有可用日志' : null) : null),
        h('button', {type:'button', disabled:pending, hidden:!!days?.length, onClick:() => this.open(kind, prefix, label)},
          entry.status === 'active' ? '实时查看' : '查看记录'));
    }
  }

  type Panel = 'sessions' | 'events';
  type ActivityFilter = '' | ActivityKind;
  interface ActivityPage {sessions: SessionActivity[]; events: DeviceEvent[]; revision: string; actions: ActivityActions}
  type ActivityContent = ActivityPage | string | undefined;
  interface HistoryOptions {
    current(): View | null;
    isCurrent(view: View): boolean;
    connection(view: View): string | undefined;
    openLive(entry: SessionActivity, kind: ActivityKind): void;
    openArchive(view: View, file: string, label: string): void;
  }
  const activityPageSize = 10;

  function activityRows(panel: Panel, page: ActivityContent) {
    if (!page || typeof page === 'string') return page || null;
    if (panel === 'sessions') return page.sessions.length ? page.sessions.map(entry =>
      h(ActivityRow, {key:page.revision + ':' + entry.status + ':' + entry.sid, entry, actions:page.actions})) : '尚无终端会话记录';
    return page.events.length ? page.events.map((entry, index) => h('div', {className:'activity-row', key:index},
      h('div', {className:'activity-main'}, h('strong', null, actionNames.get(entry.action) || entry.action),
        h(ActivityMeta, {timestamp:entry.ts, actor:entry.actor}),
        entry.detail ? h('code', null, entry.detail) : null))) : '尚无关键操作记录';
  }

  // Older app.js calls this entry point with its own paging controls.
  function renderActivity(page?: ActivityContent) {
    render(activityRows('sessions', page), $('d-activity'));
    render(activityRows('events', page), $('d-events'));
  }

  interface HistoryPanelProps {
    panel: Panel; content: ActivityContent; filter: ActivityFilter; page: number; total: number; pending: boolean;
    setFilter(filter: ActivityFilter): void; move(panel: Panel, delta: number): void;
  }
  function HistoryPanel({panel, content, filter, page, total, pending, setFilter, move}: HistoryPanelProps) {
    const sessions = panel === 'sessions';
    const prefix = sessions ? 'activity' : 'event';
    const count = content && typeof content !== 'string' ? content[panel].length : 0;
    const pages = Math.max(1, Math.ceil(total / activityPageSize));
    return h(Fragment, null,
      sessions ? h('label', null, '连接方式 ', h('select', {id:'activity-kind', value:filter,
        onChange:(e: Event) => {
          const kind = (e.currentTarget as HTMLSelectElement).value;
          if (kind === '' || kind === 'adb' || kind === 'ssh') setFilter(kind);
        }}, h('option', {value:''}, '全部'), h('option', {value:'adb'}, 'USB ADB'), h('option', {value:'ssh'}, 'SSH'))) : null,
      h('div', {id:sessions ? 'd-activity' : 'd-events', className:'activity'}, activityRows(panel, content)),
      h('div', {className:'pager', id:prefix + '-pager', hidden: !content || typeof content === 'string' || (pages === 1 && page === 0)},
        h('button', {type:'button', id:prefix + '-prev', disabled:pending || page === 0, onClick:() => move(panel, -1)}, '较新'),
        h('span', {id:prefix + '-page'}, '第 ' + (page + 1) + ' / ' + pages + ' 页 · ' + total + ' 条'),
        h('button', {type:'button', id:prefix + '-next', disabled:pending || page * activityPageSize + count >= total,
          onClick:() => move(panel, 1)}, '更早')));
  }

  function createActivity(options: HistoryOptions) {
    const panels = {sessions:$('record-panel-sessions'), events:$('record-panel-events')};
    const names = ['sessions', 'events'] as const;
    const page = {sessions:0, events:0};
    let shown = {...page};
    let total = {sessions:0, events:0};
    let content: ActivityContent;
    let filter: ActivityFilter = '';
    let selection = 0, pending = false;
    let reading: AbortController | undefined;
    function draw() {
      for (const panel of names) render(h(HistoryPanel, {panel, content, filter, page:shown[panel],
        total:total[panel], pending, setFilter, move}), panels[panel]);
    }
    function reset() {
      selection++;
      reading?.abort();
      reading = undefined;
      pending = false;
      page.sessions = page.events = 0;
      shown = {...page};
      total = {sessions:0, events:0};
      content = undefined;
      draw();
    }
    function setFilter(kind: ActivityFilter) {
      selection++;
      filter = kind;
      page.sessions = 0;
      void load();
    }
    function move(panel: Panel, delta: number) {
      selection++;
      page[panel] += delta;
      void load();
    }
    async function load() {
      const view = options.current();
      if (!view || !options.isCurrent(view)) return;
      reading?.abort();
      const request = reading = new AbortController();
      const {key, serial, connectionId} = view;
      const attachment = options.connection(view), selected = selection;
      const current = () => selected === selection && options.isCurrent(view) && view.key === key
        && view.serial === serial && view.connectionId === connectionId && options.connection(view) === attachment;
      const query = new URLSearchParams({key, serial:serial || ''});
      const expected = attachment || connectionId;
      if (expected) query.set('connection_id', expected);
      const scope = '?' + query;
      pending = true;
      draw();
      try {
        const response = await fetch('/api/activity' + scope + (filter ? '&session_kind=' + filter : '')
          + '&session_offset=' + page.sessions * activityPageSize + '&event_offset=' + page.events * activityPageSize
          + '&limit=' + activityPageSize, {signal:request.signal});
        const data: {sessions?: SessionActivity[]; events?: DeviceEvent[]; session_total?: number;
          event_total?: number; error?: string} = await response.json();
        if (reading !== request || !current()) return;
        if (!Array.isArray(data.sessions) || (data.events != null && !Array.isArray(data.events))) {
          throw new Error(data.error || '返回数据不完整');
        }
        const events = data.events || [];
        shown = {...page};
        total = {sessions:data.session_total ?? data.sessions.length, events:data.event_total ?? events.length};
        content = {sessions:data.sessions, events, revision:JSON.stringify([view.gen, attachment, selection]), actions:{
          isCurrent:current, openLive:options.openLive,
          async loadFiles() {
            const response = await fetch('/api/logs' + scope);
            const logs: {files?: {name: string}[]; error?: string} = await response.json();
            if (!Array.isArray(logs.files)) throw new Error(logs.error || '返回数据不完整');
            return logs.files.map(file => file.name);
          },
          openArchive:(file, label) => options.openArchive(view, file, label),
          fail:error => { showTerminalStatus('读取归档失败：' + errorMessage(error)); }
        }};
      } catch (error) {
        if (reading !== request || !current()) return;
        content = '读取记录失败：' + errorMessage(error);
      } finally {
        if (reading === request) {
          reading = undefined;
          pending = false;
          if (current()) draw();
        }
      }
    }
    // Keep the server-rendered panel elements, their tab roles and IDs on older HTML.
    for (const panel of names) panels[panel].textContent = '';
    draw();
    return {load, reset};
  }

  Object.assign(global.DeckLabTerminalSessions, {createActivity, renderActivity});
  return {createActivity, renderActivity};
})(window);
