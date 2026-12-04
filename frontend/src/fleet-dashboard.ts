(function (global: Window) {
  'use strict';

  interface Resource {
    id: string; node_id: string; serial: string; model: string; node_name: string;
    capabilities: string[]; online: boolean; conflict: boolean; paused: boolean; available: boolean;
  }
  interface NodeSummary {id: string; name: string; pool: string; online: boolean; paused: boolean; revoked: boolean}
  interface Allocation {
    id: string; state: string; model: string; serial: string | null; capabilities: string[]; expires: number | null;
  }
  interface Receipt {data_b64?: string; gap?: boolean; off?: number; alive?: boolean; session_id?: string; task_id?: string; error?: string}
  interface Command {id: string; allocation_id: string; kind: string; status: string; result?: Receipt}
  interface Pending {signature: string; id: string}
  type Action = 'request' | 'lease' | 'release' | 'operation' | 'follow';
  interface Project {token: string; busy: Action | null; request: Pending | null; operation: Pending | null}
  class ProjectCredentialError extends Error {}
  interface Watch {
    allocationId: string; sid: string; off: number; commandId: string; requestId: string; decoder: TextDecoder;
    controller: AbortController | null; timer: number; text: string;
  }

  const operationOptions = [
    ['task-start', '执行任务'], ['flash-capabilities', '读取刷机能力'],
    ['flash-preview-selection', '预览待确认的刷机分区'], ['flash-confirm-selection', '确认分区并继续刷写'],
    ['task-get', '查询任务'], ['terminal-open', '打开终端'], ['terminal-read', '读取终端'],
    ['terminal-write', '发送终端输入'], ['terminal-close', '关闭终端'],
  ] as const;
  type Operation = typeof operationOptions[number][0];
  const operationNames: Record<string, string> = {
    ...Object.fromEntries(operationOptions), claim: '工位占用', renew: '续租', release: '释放', 'flash-selection': '刷机分区选择',
  };
  const states: Record<string, string> = {
    queued: '排队中', claiming: '等待工位确认', active: '已分配', releasing: '正在释放',
    released: '已释放', recovery: '待核实', ok: '已确认', sent: '等待回执', failed: '失败', busy: '占用中', unknown: '结果待核实',
  };
  function operationDraft() {
    return {taskKind: '', params: '{}', taskId: '', layoutDigest: '', selections: '[]', planId: '',
      channel: 'serial', sessionId: '', offset: '0', text: ''};
  }
  type DraftField = keyof ReturnType<typeof operationDraft>;

  const element = document.getElementById('fleet-app');
  if (!element) return;
  const root = element;
  const {h, render, Fragment, createRef} = global.preact;
  const watchOutput = createRef<HTMLPreElement>();
  const api = '/api/fleet';
  let project: Project | null = null, loginAttempt = 0, authenticating = false, dashboardKey = 0;
  let status = {text: '', error: false}, revision = 0, pollId = 0, poll: AbortController | null = null;
  let resources: Resource[] = [], nodes: NodeSummary[] = [], allocations: Allocation[] = [], commands: Command[] = [];
  let allocationId = '', commandId = '', allocation: Allocation | undefined, currentCommand: Command | undefined;
  let operation: Operation = 'task-start', draft = operationDraft(), watch: Watch | null = null;

  function message(text: string, error = false) {
    status = {text, error};
    paint();
  }

  function errorText(error: unknown) {
    return error instanceof Error ? error.message : String(error);
  }

  async function request<T>(token: string, path: string, body?: object, signal?: AbortSignal): Promise<T> {
    const headers = new Headers({Authorization: 'Bearer ' + token});
    if (body) headers.set('Content-Type', 'application/json');
    const response = await global.fetch(api + path, {method: body ? 'POST' : 'GET', headers, signal,
      body: body ? JSON.stringify(body) : undefined, cache: 'no-store', credentials: 'omit',
      referrerPolicy: 'no-referrer', redirect: 'error'});
    const data = await response.json() as T & {error?: string; code?: string};
    if (!response.ok) {
      const reason = data.error || data.code || String(response.status);
      if (response.status === 401) throw new ProjectCredentialError(reason);
      throw new Error(reason);
    }
    return data;
  }

  function randomId() {
    return Array.from(crypto.getRandomValues(new Uint8Array(16)), byte => byte.toString(16).padStart(2, '0')).join('');
  }

  function SelectableList<Item extends {id: string}>({items, selected, title, choose}: {
    items: Item[]; selected: string; title: (item: Item) => string; choose: (id: string) => void;
  }) {
    if (!items.length) return h('li', null, '暂无记录');
    return items.map(item => h('li', {key: item.id},
      h('button', {type: 'button', 'aria-current': item.id === selected ? 'true' : undefined,
        onClick: () => choose(item.id)}, title(item))));
  }

  function ResourceRows({items}: {items: Resource[]}) {
    if (!items.length) return h('tr', null, h('td', {colSpan: 4}, '当前项目没有已共享的资源。'));
    return items.map(resource => {
      const state = !resource.online ? '节点离线' : resource.conflict ? '身份冲突' : resource.paused ? '暂停接单'
        : resource.available ? '可申请' : '不可分配';
      return h('tr', {key: resource.node_id + '/' + resource.id},
        h('td', null, resource.model || resource.id, h('small', null, resource.serial || resource.id)),
        h('td', null, resource.node_name), h('td', null, resource.capabilities.join(' · ')), h('td', null, state));
    });
  }

  function NodeList({items}: {items: NodeSummary[]}) {
    if (!items.length) return h('li', null, '尚无已注册的节点。');
    return items.map(node => {
      const state = node.revoked ? '已撤销' : !node.online ? '离线' : node.paused ? '暂停接单' : '在线';
      return h('li', {key: node.id}, [node.name, node.pool === 'rack' ? '机房' : '个人工位', state].join(' · '));
    });
  }

  function allocationTitle(item: Allocation) {
    return [states[item.state] || item.state, item.model || item.serial || '任意板型', item.id.slice(0, 8)].join(' · ');
  }

  function commandTitle(item: Command) {
    return [operationNames[item.kind] || item.kind, states[item.status] || item.status, item.id.slice(0, 8)].join(' · ');
  }

  function leaseOpen(item: Allocation) {
    return (item.expires ?? 0) * 1000 > Date.now();
  }

  function allows(item: Allocation | undefined, kind: Operation) {
    return item?.state === 'active' || item?.state === 'recovery'
      && (kind === 'task-get' || kind === 'terminal-close' || kind === 'terminal-read' && leaseOpen(item));
  }

  function OperationField({label, name, kinds, required = false, placeholder, type = 'text'}: {
    label: string; name: DraftField; kinds: readonly Operation[]; required?: boolean; placeholder?: string;
    type?: 'text' | 'number' | 'textarea' | 'channel';
  }) {
    const disabled = !kinds.includes(operation);
    const field = {name, value: draft[name], disabled, required, placeholder,
      onInput: (event: Event) => {
        const control = event.currentTarget as HTMLInputElement | HTMLSelectElement | HTMLTextAreaElement;
        draft[name] = control.value;
      }};
    return h('label', {'data-for': kinds.join(' '), hidden: disabled}, label,
      type === 'textarea' ? h('textarea', {...field, rows: 3})
        : type === 'channel' ? h('select', field, h('option', {value: 'serial'}, '串口'),
          h('option', {value: 'ssh'}, 'ssh'), h('option', {value: 'adb'}, 'adb'))
          : h('input', {...field, type, min: type === 'number' ? 0 : undefined, step: type === 'number' ? 1 : undefined}));
  }

  function OperationForm() {
    return h('form', {id: 'operation-form', method: 'post', hidden: !allocation || !['active', 'recovery'].includes(allocation.state),
      onSubmit: submitOperation},
    h('h3', null, '设备操作'),
    h('label', null, '操作', h('select', {name: 'operation', value: operation, onChange: (event: Event) => {
      const value = (event.currentTarget as HTMLSelectElement).value;
      const option = operationOptions.find(([kind]) => kind === value);
      if (option && allows(allocation, option[0])) {
        operation = option[0];
        paint();
      }
    }}, operationOptions.map(([kind, label]) => h('option', {key: kind, value: kind,
      disabled: allocation?.state === 'recovery' && !allows(allocation, kind)}, label)))),
    h(OperationField, {label: '任务类型', name: 'taskKind', kinds: ['task-start'], required: true, placeholder: '例如 board-test'}),
    h(OperationField, {label: '任务参数（JSON）', name: 'params', kinds: ['task-start'], type: 'textarea'}),
    h(OperationField, {label: '任务 ID', name: 'taskId', kinds: ['task-get', 'flash-preview-selection', 'flash-confirm-selection'], required: true}),
    h(OperationField, {label: '任务返回的布局摘要', name: 'layoutDigest', kinds: ['flash-preview-selection', 'flash-confirm-selection'], required: true}),
    h(OperationField, {label: '分区选择（JSON 数组）', name: 'selections', kinds: ['flash-preview-selection'], type: 'textarea'}),
    h(OperationField, {label: '已核对写入范围的计划 ID', name: 'planId', kinds: ['flash-confirm-selection'], required: true}),
    h(OperationField, {label: '终端通道', name: 'channel', kinds: ['terminal-open'], type: 'channel'}),
    h(OperationField, {label: '会话 ID', name: 'sessionId', kinds: ['terminal-read', 'terminal-write', 'terminal-close']}),
    h(OperationField, {label: '输出偏移', name: 'offset', kinds: ['terminal-read'], type: 'number'}),
    h(OperationField, {label: '输入内容（原样发送）', name: 'text', kinds: ['terminal-write'], type: 'textarea'}),
    h('button', {type: 'submit', disabled: project?.busy === 'operation'}, '提交操作'));
  }

  function durationField() {
    return h('input', {name: 'minutes', type: 'number', defaultValue: '45', step: 1, min: 1, max: 60, required: true});
  }

  function AllocationDetail() {
    const a = allocation;
    const receipt = currentCommand?.result;
    const terminal = typeof receipt?.data_b64 === 'string';
    const following = receipt?.session_id ? 'terminal-read' : 'task-get';
    const follow = Boolean((receipt?.session_id || receipt?.task_id) && allows(a, following));
    const watchable = Boolean(canWatch() && currentCommand?.status === 'ok' && receipt?.session_id
      && ['terminal-open', 'terminal-read'].includes(currentCommand.kind));
    const expires = a?.expires ?? 0;
    const summary = a ? [states[a.state] || a.state, a.serial || a.model || '任意板型', a.capabilities.join(' · '),
      expires ? '到期 ' + new Date(expires * 1000).toLocaleTimeString() : '', 'ID ' + a.id].filter(Boolean).join('　') : '请选择一条申请。';
    const pressed = Boolean(watch?.controller);
    return h('section', {className: 'panel', 'aria-labelledby': 'detail-title'},
      h('h2', {id: 'detail-title'}, '申请详情'),
      h('p', {id: 'summary'}, summary),
      h('div', {id: 'allocation-actions', hidden: !a || !['active', 'claiming', 'queued', 'recovery'].includes(a.state)},
        h('form', {method: 'post', id: 'lease-form', hidden: a?.state !== 'active', onSubmit: submitLease},
          h('label', null, '续租时长（分钟）', durationField()),
          h('button', {type: 'submit', disabled: project?.busy === 'lease'}, '续租')),
        h('button', {id: 'release', type: 'button', disabled: Boolean(project?.busy), onClick: release},
          a?.state === 'queued' ? '取消申请' : '释放资源')),
      h(OperationForm, {key: allocationId}),
      h('section', {id: 'history', hidden: !a}, h('h3', null, '操作记录'),
        h('ul', {id: 'commands'}, h(SelectableList<Command>, {items: commands, selected: commandId, title: commandTitle, choose: selectCommand}))),
      h('pre', {id: 'receipt', hidden: !currentCommand, 'aria-label': '操作回执'}, receiptText),
      h('button', {id: 'follow', type: 'button', hidden: !follow, disabled: project?.busy === 'follow', onClick: followReceipt},
        receipt?.session_id ? terminal ? '读取下一段输出' : '读取会话输出' : '查询任务状态'),
      h('button', {id: 'watch-terminal', type: 'button', 'aria-pressed': pressed ? 'true' : 'false',
        'aria-controls': 'watch-output', hidden: !watchable, onClick: toggleWatching}, pressed ? '停止旁观' : '持续旁观'),
      h('pre', {id: 'watch-output', 'aria-label': '持续旁观的终端输出', ref: watchOutput, hidden: !watch}, watch?.text ?? ''));
  }

  function Dashboard() {
    const models = new Set(resources.map(item => item.model).filter(Boolean));
    return h('div', {id: 'dashboard', hidden: !project},
      h('div', {className: 'section-title'}, h('h1', null, '共享资源'),
        h('button', {id: 'refresh', type: 'button', onClick: () => { void refresh(); }}, '刷新')),
      h('section', {className: 'panel table-wrap', 'aria-label': '共享资源'},
        h('table', null, h('thead', null, h('tr', null, ['设备', '所属节点', '能力', '状态'].map(label => h('th', {key: label}, label)))),
          h('tbody', {id: 'resources'}, h(ResourceRows, {items: resources})))),
      h('details', {className: 'panel', id: 'node-panel'}, h('summary', null, '项目节点'),
        h('ul', {id: 'nodes'}, h(NodeList, {items: nodes}))),
      h('section', {className: 'panel', 'aria-labelledby': 'request-title'},
        h('h2', {id: 'request-title'}, '申请资源'),
        h('form', {method: 'post', id: 'request-form', onSubmit: submitRequest},
          h('label', null, '板型', h('input', {name: 'model', list: 'models', placeholder: '不限'})),
          h('datalist', {id: 'models'}, Array.from(models, model => h('option', {key: model, value: model}))),
          h('label', null, '所需能力', h('input', {name: 'caps', placeholder: '例如 adb, serial'})),
          h('label', null, '使用时长（分钟）', durationField()),
          h('button', {type: 'submit', disabled: project?.busy === 'request'}, '提交申请'))),
      h('div', {className: 'section-title'}, h('h2', null, '项目申请')),
      h('div', {className: 'split'},
        h('section', {className: 'panel', 'aria-label': '选择申请'},
          h('ul', {id: 'requests'}, h(SelectableList<Allocation>, {
            items: allocations, selected: allocationId, title: allocationTitle, choose: selectAllocation,
          }))),
        h(AllocationDetail, null)),
      h('footer', null, 'MCP 接入地址 ', h('code', {id: 'mcp'}, location.origin + '/mcp')));
  }

  function App() {
    return h(Fragment, null,
      h('header', {className: 'top'}, h('span', {className: 'wordmark'}, 'DeckLab'), h('span', null, '资源调度'),
        h('button', {id: 'logout', type: 'button', hidden: !project, onClick: () => reset()}, '退出项目')),
      h('main', null,
        h('section', {id: 'login', 'aria-labelledby': 'login-title', hidden: Boolean(project)},
          h('h1', {id: 'login-title'}, '连接项目'),
          h('form', {method: 'post', id: 'auth-form', onSubmit: submitLogin},
            h('label', null, '项目令牌', h('input', {type: 'password', name: 'token', autocomplete: 'off', required: true})),
            h('button', {type: 'submit', disabled: authenticating}, '连接'))),
        h('p', {id: 'status', role: 'status', 'aria-live': 'polite', className: status.error ? 'error' : undefined}, status.text),
        h(Dashboard, {key: dashboardKey})));
  }

  function paint() { render(h(App, null), root); }

  let receiptText = '';

  function showCommand(id: string) {
    if (commandId === id) return;
    stopWatching(true);
    currentCommand = undefined;
    receiptText = '';
    commandId = id;
  }

  function selectCommand(id: string) {
    showCommand(id);
    paint();
    void refresh();
  }

  function chooseAllocation(id: string) {
    if (allocationId === id) return;
    stopWatching(true);
    showCommand('');
    commands = [];
    allocation = undefined;
    allocationId = id;
    operation = 'task-start';
    draft = operationDraft();
  }

  function selectAllocation(id: string) {
    chooseAllocation(id);
    paint();
    void refresh();
  }

  function selectionPath(id: string) { return '/allocations/' + encodeURIComponent(id); }

  function stopPolling() {
    global.clearTimeout(pollId);
    poll?.abort();
    poll = null;
  }

  async function refresh() {
    stopPolling();
    const owner = project;
    if (!owner) return;
    const round = ++revision;
    const load = new AbortController();
    poll = load;
    const {signal} = load;
    const current = () => owner === project && revision === round && !signal.aborted;
    let overview = true;
    try {
      const [inventory, requests, registered] = await Promise.all([
        request<{resources: Resource[]}>(owner.token, '/resources', undefined, signal),
        request<{allocations: Allocation[]}>(owner.token, '/allocations', undefined, signal),
        request<{nodes: NodeSummary[]}>(owner.token, '/nodes', undefined, signal),
      ]);
      if (!current()) return;
      overview = false;
      resources = inventory.resources;
      allocations = requests.allocations;
      nodes = registered.nodes;
      if (!allocationId && allocations.length) chooseAllocation(allocations[0].id);
      const a = allocations.find(item => item.id === allocationId);
      allocation = a;
      if (!canWatch()) stopWatching(true);
      if (a?.state === 'recovery' && !allows(a, operation)) operation = 'task-get';
      if (!a) {
        showCommand('');
        commands = [];
      }
      paint();
      if (!a) return;
      const path = selectionPath(a.id) + '/commands';
      const history = await request<{commands: Command[]}>(owner.token, path, undefined, signal);
      if (!current()) return;
      commands = history.commands.filter(item => item.allocation_id === a.id);
      paint();
      const selected = commandId;
      if (!selected) return;
      const result = await request<{command: Command}>(owner.token, path + '/' + encodeURIComponent(selected), undefined, signal);
      if (!current() || commandId !== selected) return;
      const entry = result.command;
      if (entry?.id !== selected || entry?.allocation_id !== a.id) {
        stopWatching(true);
        currentCommand = undefined;
        receiptText = '';
        throw new Error('操作回执与当前申请或操作不符');
      }
      const receipt = entry.result;
      receiptText = typeof receipt?.data_b64 === 'string'
        ? (receipt.gap ? '部分早期输出已归档。\n' : '') + new TextDecoder().decode(outputBytes(receipt.data_b64))
          || '当前偏移暂无新输出。'
        : JSON.stringify(entry, null, 2);
      currentCommand = entry;
      paint();
    } catch (error) {
      if (current()) {
        if (overview && error instanceof ProjectCredentialError) reset('项目令牌已失效，请重新连接。');
        else message('读取项目状态失败 · ' + errorText(error), true);
      }
    } finally {
      if (current()) {
        poll = null;
        if (!document.hidden) pollId = global.setTimeout(() => { void refresh(); }, 4000);
      }
    }
  }

  function reset(reason = '') {
    stopPolling();
    loginAttempt++;
    authenticating = false;
    stopWatching(true);
    project = null;
    chooseAllocation('');
    resources = [];
    allocations = [];
    nodes = [];
    dashboardKey++;
    message(reason, Boolean(reason));
  }

  async function submitLogin(event: SubmitEvent & {currentTarget: HTMLFormElement}) {
    event.preventDefault();
    if (authenticating || project) return;
    const form = event.currentTarget;
    const token = String(new FormData(form).get('token') ?? '').trim();
    const attempt = ++loginAttempt;
    authenticating = true;
    paint();
    try {
      await request<{resources: Resource[]}>(token, '/resources');
      if (attempt !== loginAttempt) return;
      form.reset();
      project = {token, busy: null, request: null, operation: null};
      message('');
      await refresh();
    } catch (error) {
      if (attempt === loginAttempt) message('无法连接项目 · ' + errorText(error), true);
    } finally {
      if (attempt === loginAttempt) {
        authenticating = false;
        paint();
      }
    }
  }

  async function mutate(action: Action, callback: (owner: Project) => Promise<void>) {
    const owner = project;
    if (!owner || owner.busy) return;
    owner.busy = action;
    paint();
    try {
      await callback(owner);
    } catch (error) {
      if (owner === project) message('操作未确认，请刷新并核对原申请或操作记录。' + errorText(error), true);
    } finally {
      owner.busy = null;
      if (owner === project) {
        paint();
        void refresh();
      }
    }
  }

  async function command(owner: Project, id: string, kind: string, args: object) {
    const signature = JSON.stringify([id, kind, args]);
    if (owner.operation?.signature !== signature) owner.operation = {signature, id: randomId()};
    const data = await request<{command: Command}>(owner.token, selectionPath(id) + '/commands',
      {request_id: owner.operation.id, kind, args});
    const entry = data.command;
    if (entry?.allocation_id !== id || entry?.kind !== kind || !/^[0-9a-f]{32}$/.test(entry?.id)) {
      throw new Error('操作请求的回执与当前申请不符');
    }
    owner.operation = null;
    if (owner !== project || id !== allocationId) return;
    showCommand(entry.id);
    message('已提交，可在操作记录查看回执。');
  }

  function submitRequest(event: SubmitEvent & {currentTarget: HTMLFormElement}) {
    event.preventDefault();
    const fields = new FormData(event.currentTarget);
    const model = String(fields.get('model') ?? '').trim();
    const capabilities = String(fields.get('caps') ?? '').split(/[,，\s]+/).filter(Boolean);
    const ttl = Number(fields.get('minutes')) * 60;
    const spec = {capabilities, ttl, ...(model ? {model} : {})};
    void mutate('request', async owner => {
      // A lost response must be looked up using the original request key.
      const signature = JSON.stringify(spec);
      if (owner.request?.signature !== signature) owner.request = {signature, id: randomId()};
      const result = await request<{allocation: Allocation}>(owner.token, '/allocations',
        {...spec, request_id: owner.request.id});
      owner.request = null;
      if (owner !== project) return;
      chooseAllocation(result.allocation.id);
      message('申请已提交。');
    });
  }

  function submitLease(event: SubmitEvent & {currentTarget: HTMLFormElement}) {
    event.preventDefault();
    if (allocation?.state !== 'active') return;
    const id = allocation.id;
    const ttl = Number(new FormData(event.currentTarget).get('minutes')) * 60;
    void mutate('lease', owner => command(owner, id, 'renew', {ttl}));
  }

  function release() {
    if (!allocation || !['active', 'claiming', 'queued', 'recovery'].includes(allocation.state)) return;
    const id = allocation.id;
    void mutate('release', owner => command(owner, id, 'release', {}));
  }

  function operationArgs(kind: Operation, f: FormData): [string, object] {
    const value = (name: DraftField) => String(f.get(name) ?? '');
    switch (kind) {
      case 'flash-capabilities': return [kind, {}];
      case 'flash-preview-selection':
        return ['flash-selection', {task_id: value('taskId').trim(), layout_digest: value('layoutDigest').trim(),
          preview: true, selections: JSON.parse(value('selections') || '[]')}];
      case 'flash-confirm-selection':
        return ['flash-selection', {task_id: value('taskId').trim(), layout_digest: value('layoutDigest').trim(),
          preview: false, plan_id: value('planId').trim()}];
      case 'task-start':
        return [kind, {kind: value('taskKind').trim(), params: JSON.parse(value('params') || '{}')}];
      case 'task-get': return [kind, {task_id: value('taskId').trim()}];
      case 'terminal-open': return [kind, {channel: value('channel')}];
      case 'terminal-read': return [kind, {session_id: value('sessionId').trim(), offset: Number(value('offset'))}];
      case 'terminal-write': return [kind, {session_id: value('sessionId').trim(), text: value('text')}];
      case 'terminal-close': return [kind, {session_id: value('sessionId').trim()}];
    }
  }

  function submitOperation(event: SubmitEvent & {currentTarget: HTMLFormElement}) {
    event.preventDefault();
    if (!allocation || !allows(allocation, operation)) return;
    const id = allocation.id;
    const fields = new FormData(event.currentTarget);
    const kind = operation;
    void mutate('operation', owner => {
      const [name, args] = operationArgs(kind, fields);
      return command(owner, id, name, args);
    });
  }

  function outputBytes(encoded: string) {
    return Uint8Array.from(atob(encoded), char => char.charCodeAt(0));
  }

  function canWatch() {
    return Boolean(allocation && allocation.id === allocationId && allocation.state === 'active' && leaseOpen(allocation));
  }

  function stopWatching(clear = false) {
    if (watch) {
      global.clearTimeout(watch.timer);
      watch.controller?.abort();
      watch.controller = null;
    }
    if (clear) watch = null;
  }

  function nextRead(owner: Project, current: Watch, signal: AbortSignal, delay = 0) {
    current.timer = global.setTimeout(async () => {
      if (signal.aborted || watch !== current || owner !== project) return;
      if (document.hidden || !canWatch()) {
        stopWatching(!canWatch());
        paint();
        return;
      }
      try {
        // Keep the original read key until its result is known, including across a pause.
        const path = selectionPath(current.allocationId) + '/commands';
        const result = current.commandId
          ? await request<{command: Command}>(owner.token, path + '/' + current.commandId, undefined, signal)
          : await request<{command: Command}>(owner.token, path,
            {request_id: current.requestId, kind: 'terminal-read', args: {session_id: current.sid, offset: current.off}}, signal);
        if (signal.aborted || watch !== current || owner !== project) return;
        if (!canWatch()) {
          stopWatching(true);
          paint();
          return;
        }
        const entry = result.command;
        if (entry?.allocation_id !== current.allocationId || entry.kind !== 'terminal-read' || !/^[0-9a-f]{32}$/.test(entry.id)
            || current.commandId && entry.id !== current.commandId) throw new Error('读取回执与当前请求不符');
        current.commandId = entry.id;
        if (entry.status === 'queued' || entry.status === 'sent') {
          nextRead(owner, current, signal, 900);
          return;
        }
        const receipt = entry.result;
        if (entry.status !== 'ok' || receipt?.session_id !== current.sid || typeof receipt.data_b64 !== 'string') {
          throw new Error(receipt?.error || '工位未确认此次读取');
        }
        const bytes = outputBytes(receipt.data_b64);
        const off = receipt.off;
        if (typeof off !== 'number' || !Number.isSafeInteger(off) || off - bytes.length < current.off
            || (off - bytes.length > current.off) !== receipt.gap) throw new Error('终端输出偏移与回执不符');
        const end = receipt.alive === false && bytes.length < 16384;
        let text = receipt.gap ? current.decoder.decode() + '\n[部分输出已超出会话缓冲区]\n' : '';
        text += current.decoder.decode(bytes, {stream: !end});
        if (text) {
          const pre = watchOutput.current;
          const atEnd = pre && pre.scrollHeight - pre.clientHeight - pre.scrollTop < 12;
          current.text = (current.text + text).slice(-65536);
          paint();
          if (pre && atEnd) pre.scrollTop = pre.scrollHeight;
        }
        current.off = off;
        current.commandId = '';
        current.requestId = randomId();
        if (end) {
          stopWatching();
          message('终端会话已结束。');
          return;
        }
        nextRead(owner, current, signal, bytes.length ? 200 : 2000);
      } catch (error) {
        if (!signal.aborted && watch === current && owner === project) {
          stopWatching();
          message('持续旁观已暂停 · ' + errorText(error), true);
        }
      }
    }, delay);
  }

  function toggleWatching() {
    if (watch?.controller) {
      stopWatching();
      paint();
      return;
    }
    const owner = project;
    const receipt = currentCommand?.result;
    if (!owner || !receipt?.session_id || !canWatch() || document.hidden) return;
    if (!watch) {
      watch = {allocationId, sid: receipt.session_id, off: receipt.off || 0, commandId: '', requestId: randomId(),
        decoder: new TextDecoder(), controller: null, timer: 0, text: ''};
      if (typeof receipt.data_b64 === 'string') {
        watch.text = watch.decoder.decode(outputBytes(receipt.data_b64), {stream: true});
      }
    }
    watch.controller = new AbortController();
    paint();
    nextRead(owner, watch, watch.controller.signal);
  }

  function followReceipt() {
    const a = allocation;
    const receipt = currentCommand?.result;
    if (!a || !receipt) return;
    const kind = receipt.session_id ? 'terminal-read' : 'task-get';
    if (!allows(a, kind)) return;
    if (receipt.session_id) {
      draft.sessionId = receipt.session_id;
      draft.offset = String(receipt.off || 0);
    } else if (receipt.task_id) {
      draft.taskId = receipt.task_id;
    } else return;
    operation = kind;
    void mutate('follow', owner => command(owner, a.id, kind, receipt.session_id
      ? {session_id: receipt.session_id, offset: receipt.off || 0} : {task_id: receipt.task_id}));
  }

  document.addEventListener('visibilitychange', () => {
    if (document.hidden) {
      stopPolling();
      stopWatching();
      paint();
    } else void refresh();
  });
  paint();
})(window);
