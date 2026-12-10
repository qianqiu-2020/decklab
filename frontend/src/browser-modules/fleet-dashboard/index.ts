import {errorText, FleetHttpError, ProjectCredentialError, randomId, request, selectionPath, type ProjectCredential} from './client';
import {allows, assignedResource, leaseMaintenanceAvailable, leaseOpen, operationArgs, operationDraft, receiptFollow,
  type Allocation, type Command, type DraftField, type NodeSummary,
  type Operation, type Resource} from './model';
import {createTerminalWatch, outputBytes} from './terminal-watch';
import {mountStations} from './stations';
import {FleetDashboard} from './view';

interface Pending {signature: string; id: string}
type Action = 'request' | 'lease' | 'release' | 'operation' | 'follow';
interface Project {
  credential: ProjectCredential; busy: Action | null; request: Pending | null; operation: Pending | null;
  cursor: string; eventRetryDelay: number;
}

function mount(root: HTMLElement) {
  const {h, render, createRef} = window.preact;
  const watchOutput = createRef<HTMLPreElement>();
  let project: Project | null = null, loginAttempt = 0, authenticating = false, dashboardKey = 0;
  let status = {text: '', error: false}, revision = 0, pollId = 0, poll: AbortController | null = null;
  let eventRetry = 0, subscription: AbortController | null = null;
  let latestRefresh: Promise<boolean> | null = null;
  let resources: Resource[] = [], nodes: NodeSummary[] = [], allocations: Allocation[] = [], commands: Command[] = [];
  let allocationId = '', commandId = '', allocation: Allocation | undefined, currentCommand: Command | undefined;
  let operation: Operation = 'task-start', draft = operationDraft();
  let receiptText = '';

  const watch = createTerminalWatch({canWatch, output:() => watchOutput.current, changed:paint, message});
  const actions = {
    submitLogin, submitRequest, submitLease, submitOperation, selectAllocation, selectCommand, release, followReceipt, toggleWatching, openMaintenance,
    logout,
    refresh:() => { void refresh(); },
    selectOperation(kind: Operation) { operation = kind; paint(); },
    editDraft(name: DraftField, value: string) { draft[name] = value; },
  };

  function canWatch(id: string) {
    return Boolean(allocation?.id === id && allocationId === id && allocation.state === 'active' && leaseOpen(allocation)
      && !leaseMaintenanceAvailable(assignedResource(resources, allocation)));
  }

  function toggleWatching() {
    const receipt = currentCommand?.result;
    if (project && receipt) watch.toggle(project.credential, allocationId, receipt);
  }

  function paint() {
    render(h(FleetDashboard, {
      authenticated:!!project, authenticating, dashboardKey, status, busy:project?.busy ?? null,
      resources, nodes, allocations, commands, allocation, allocationId, commandId, currentCommand,
      operation, draft, receiptText, canWatch:canWatch(allocationId), watch:watch.view(), watchOutput, actions,
    }), root);
  }

  function message(text: string, error = false) {
    status = {text, error};
    paint();
  }

  function showCommand(id: string) {
    if (commandId === id) return;
    watch.stop(true);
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
    watch.stop(true);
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

  function stopPolling() {
    window.clearTimeout(pollId);
    poll?.abort();
    poll = null;
  }

  function refresh() {
    latestRefresh = readOverview();
    return latestRefresh;
  }

  async function readOverview() {
    stopPolling();
    const owner = project;
    if (!owner) return false;
    const round = ++revision;
    const load = new AbortController();
    poll = load;
    const {signal} = load;
    const current = () => owner === project && revision === round && !signal.aborted;
    let overview = true;
    try {
      const [inventory, requests, registered] = await Promise.all([
        request<{resources: Resource[]}>(owner.credential, '/resources', undefined, signal),
        request<{allocations: Allocation[]}>(owner.credential, '/allocations', undefined, signal),
        request<{nodes: NodeSummary[]}>(owner.credential, '/nodes', undefined, signal),
      ]);
      if (!current()) return false;
      overview = false;
      resources = inventory.resources;
      allocations = requests.allocations;
      nodes = registered.nodes;
      if (!allocationId && allocations.length) chooseAllocation(allocations[0].id);
      const a = allocations.find(item => item.id === allocationId);
      allocation = a;
      if (!canWatch(allocationId)) watch.stop(true);
      if (a?.state === 'recovery' && !allows(a, operation)) operation = 'task-get';
      if (!a) {
        showCommand('');
        commands = [];
      }
      paint();
      if (!a) return true;
      const path = selectionPath(a.id) + '/commands';
      const history = await request<{commands: Command[]}>(owner.credential, path, undefined, signal);
      if (!current()) return false;
      commands = history.commands.filter(item => item.allocation_id === a.id);
      paint();
      const selected = commandId;
      if (!selected) return true;
      const result = await request<{command: Command}>(owner.credential, path + '/' + encodeURIComponent(selected), undefined, signal);
      if (!current() || commandId !== selected) return false;
      const entry = result.command;
      if (entry?.id !== selected || entry?.allocation_id !== a.id) {
        watch.stop(true);
        currentCommand = undefined;
        receiptText = '';
        throw new Error('操作回执与当前申请或操作不符');
      }
      const receipt = entry.result;
      receiptText = typeof receipt?.data_b64 === 'string'
        ? (receipt.gap ? '部分早期输出已归档。\n' : '') + new TextDecoder().decode(outputBytes(receipt.data_b64))
          || '当前偏移暂无新输出。'
        : JSON.stringify(entry, null, 2);
      if (entry.kind === 'task-serial-log' && typeof receipt?.data === 'string') {
        receiptText = (receipt.limited ? '工位仅保留了此任务时段的部分输出。\n' : '') + (receipt.data || '该时段暂无串口归档。');
      }
      currentCommand = entry;
      paint();
      return true;
    } catch (error) {
      if (current()) {
        if (overview && error instanceof ProjectCredentialError) reset('项目会话已失效，请重新连接。');
        else message('读取项目状态失败 · ' + errorText(error), true);
      }
      return false;
    } finally {
      if (current()) {
        poll = null;
        if (!document.hidden && !subscription) pollId = window.setTimeout(() => { void refresh(); }, 4000);
      }
    }
  }

  function stopEvents() {
    window.clearTimeout(eventRetry);
    subscription?.abort();
    subscription = null;
  }

  async function subscribe() {
    const owner = project;
    if (!owner || subscription || document.hidden) return;
    window.clearTimeout(pollId);
    const stream = new AbortController();
    subscription = stream;
    const {signal} = stream;
    try {
      while (owner === project && !signal.aborted) {
        const after = owner.cursor;
        const event = await request<{revision: string}>(owner.credential, '/events' + (after ? '?after=' + after : ''),
          undefined, signal);
        if (signal.aborted || project !== owner) return;
        if (!/^\d+$/.test(event.revision)) throw new Error('中心返回了无效的更新位置');
        if (after !== event.revision) watch.receiptChanged();
        let load = refresh();
        while (!await load) {
          if (signal.aborted || project !== owner) return;
          if (!latestRefresh || latestRefresh === load) throw new Error('未能读取中心更新');
          // A newer snapshot superseded this one. It starts after the event and
          // can satisfy it, too.
          load = latestRefresh;
        }
        owner.cursor = event.revision;
        owner.eventRetryDelay = 750;
      }
    } catch (error) {
      if (signal.aborted || owner !== project) return;
      if (error instanceof ProjectCredentialError) {
        reset('项目会话已失效，请重新连接。');
      } else {
        subscription = null;
        void refresh();
        const oldCenter = error instanceof FleetHttpError && error.status === 404;
        eventRetry = window.setTimeout(() => { void subscribe(); }, oldCenter ? 20000 : owner.eventRetryDelay);
        owner.eventRetryDelay = Math.min(owner.eventRetryDelay * 2, 15000);
      }
    } finally {
      if (subscription === stream) subscription = null;
    }
  }

  function reset(reason = '') {
    stopEvents();
    stopPolling();
    loginAttempt++;
    authenticating = false;
    watch.stop(true);
    project = null;
    chooseAllocation('');
    resources = [];
    allocations = [];
    nodes = [];
    dashboardKey++;
    message(reason, Boolean(reason));
  }

  function activate(credential: ProjectCredential) {
    project = {credential, busy: null, request: null, operation: null, cursor: '', eventRetryDelay: 750};
    message('');
    void subscribe();
  }

  function browserCredential(result: {session: string}): ProjectCredential {
    if (!/^[a-f0-9]{32}$/.test(result.session)) throw new Error('中心返回的网页登录状态无效');
    return {session: result.session};
  }

  async function restoreBrowserSession() {
    authenticating = true;
    paint();
    try {
      activate(browserCredential(await request<{session: string}>(null, '/browser-session')));
    } catch (error) {
      if (!(error instanceof ProjectCredentialError || error instanceof FleetHttpError && error.status === 404)) {
        message('无法恢复项目会话 · ' + errorText(error), true);
      }
    } finally {
      authenticating = false;
      paint();
    }
  }

  async function logout() {
    const owner = project;
    if (!owner || authenticating) return;
    if ('session' in owner.credential) {
      authenticating = true;
      paint();
      try {
        await request(owner.credential, '/browser-session/logout', {});
      } catch (error) {
        if (!(error instanceof ProjectCredentialError)) {
          if (project === owner) message('退出项目失败 · ' + errorText(error), true);
          return;
        }
      } finally {
        authenticating = false;
        paint();
      }
    }
    if (project === owner) reset();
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
      let credential: ProjectCredential = {bearer: token};
      if (location.protocol === 'https:') {
        try {
          credential = browserCredential(await request<{session: string}>(credential, '/browser-session', {}));
        } catch (error) {
          if (!(error instanceof FleetHttpError && error.status === 404)) throw error;
        }
      }
      if ('bearer' in credential) await request(credential, '/resources');
      if (attempt !== loginAttempt) return;
      form.reset();
      activate(credential);
    } catch (error) {
      if (attempt === loginAttempt) message('无法连接项目 · ' + errorText(error), true);
    } finally {
      if (attempt === loginAttempt) {
        authenticating = false;
        paint();
      }
    }
  }

  async function openMaintenance(resource: Resource, purpose: 'web' | 'mcp', assignedId: string) {
    const owner = project;
    if (!owner) return;
    // Reserve the tab synchronously so the browser allows the click to open it.
    const tab = window.open('about:blank', '_blank');
    if (!tab) { message('浏览器拦截了维护窗口，请允许弹窗后重试。', true); return; }
    tab.opener = null;
    try {
      const data = await request<{station_origin: string; ticket: string}>(owner.credential, '/maintenance-tickets',
        {node_id:resource.node_id, resource_id:resource.id, purpose, allocation_id:assignedId});
      if (owner !== project) { tab.close(); return; }
      const station = new URL(data.station_origin);
      if (station.protocol !== 'https:' || station.username || station.password || station.pathname !== '/'
          || station.search || station.hash) throw new Error('中心返回的工位 HTTPS 地址无效');
      const page = new URL('/fleet-maintenance', station);
      page.hash = new URLSearchParams({ticket:data.ticket, purpose}).toString();
      tab.location.replace(page.href);
    } catch (error) {
      tab.close();
      const messages: Record<string, string> = {
        'maintenance-station-offline': '工位离线或已暂停共享',
        'station-maintenance-not-enabled': '工位未开放此板卡的维护权限',
        'maintenance-address-unavailable': '工位未登记与证书匹配的 HTTPS 地址',
        'maintenance-board-moved': '板卡已转到其他工位，请刷新资源列表',
        'maintenance-board-possibly-duplicate': '疑似板号重复，请在工位核对实板序列号',
        'maintenance-target-unavailable': '请在工位核对板卡接线和身份',
        'maintenance-lease-inactive': '中心租约已结束或需要核实',
        'station-lease-maintenance-unsupported': '请升级工位后再使用当前租约直连',
      };
      const reason = errorText(error);
      if (owner === project) message('无法打开工位维护入口 · ' + (messages[reason] || reason), true);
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
    const data = await request<{command: Command}>(owner.credential, selectionPath(id) + '/commands',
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
      const result = await request<{allocation: Allocation}>(owner.credential, '/allocations',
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

  function followReceipt() {
    const a = allocation;
    const next = receiptFollow(currentCommand);
    if (!a || !next || !allows(a, next.kind)) return;
    if (next.kind === 'terminal-read') {
      draft.sessionId = next.args.session_id;
      draft.offset = String(next.args.offset);
    } else draft.taskId = next.args.task_id;
    operation = next.kind;
    void mutate('follow', owner => command(owner, a.id, next.kind, next.args));
  }

  document.addEventListener('visibilitychange', () => {
    if (document.hidden) {
      stopEvents();
      stopPolling();
      watch.stop();
      paint();
    } else void subscribe();
  });
  if (location.protocol === 'https:') void restoreBrowserSession();
  else paint();
}

const root = document.getElementById('fleet-app');
if (root) mount(root);
const stationDirectory = document.getElementById('station-directory');
if (stationDirectory) mountStations(stationDirectory);
document.querySelectorAll<HTMLElement>('[data-center-path]').forEach(address => {
  address.textContent = location.origin + address.dataset.centerPath;
});
