import {active, stateLabel, taskError, type createClient} from '../tasks/client';
import {hostWarning} from './team-author-model';
import {hostIssue, type Details, type RetryReference} from './team-catalogue';
import type {BoardTask} from './run-model';

export interface StationDevice {
  key:string; serial?:string; label?:string; connection_id?:string; alive?:boolean;
  registry_degraded?:boolean; management_mode?:string; needs_provisioning?:boolean;
}
export interface Target {key:string; serial:string; connection_id:string; label?:string}
export interface BoardChoices {
  boards:Target[]; selected:Set<string>; errors:Map<string,string>; checking:boolean; warning:string;
  choose(serial:string, checked:boolean):void;
  refresh():void;
}
type Task = BoardTask & {targets?:{serial?:string; connection_id?:string}[]};
export interface BoardRun {
  board:Target; deviceCode?:string; requestID:string; task?:Task; message?:string; rejected?:boolean; sending?:boolean; checking?:boolean;
}
export interface Batch {
  name:string; code?:string; rounds:number; rows:BoardRun[]; current:BoardRun;
}
interface Options {
  getBoards():readonly StationDevice[] | undefined;
  request:ReturnType<typeof createClient>['request'];
  visible():boolean;
  change():void;
  show():void;
  update():void;
}
type Item = Details['case'];

function targets(devices:readonly StationDevice[]):Target[] {
  // A port alias describes an attachment, not a stable board identity.
  const seen = devices.filter(b => b.alive && !b.registry_degraded && !b.needs_provisioning &&
    b.management_mode !== 'port' && b.key?.trim() && b.serial?.trim() && b.connection_id?.trim());
  return seen.filter(b => !seen.some(d => d !== b &&
    (d.serial === b.serial || d.key === b.key || d.connection_id === b.connection_id)))
    .map(({key,serial,connection_id,label}) => ({key,serial:serial!,connection_id:connection_id!,label}));
}

function scope({key,serial,connection_id}:Target) { return {key,serial,connection_id}; }
export function requestID() {
  return window.crypto.randomUUID?.() || Array.from(window.crypto.getRandomValues(new Uint8Array(16)),
    n => n.toString(16).padStart(2,'0')).join('');
}
export function teamRunPayload(item:Item, rounds:number, request_id:string, project?:string, retry?:RetryReference) {
  return {kind:'board-test',source:'titanx',case:item.id,rounds,request_id,
    ...(project && {project}),...(retry && {retry}),
    ...(item.personal && item.target === 'pc' && {script_sha256:item.script_sha256}),
    ...(item.personal && item.execution_mode === 'ai_visual' && {visual_sha256:item.visual_sha256})};
}
function same(board:Target, list:Target[]) {
  return list.some(b => b.key === board.key && b.serial === board.serial && b.connection_id === board.connection_id);
}
function stored(key:string) {
  try { return sessionStorage.getItem(key); } catch { return null; }
}
function unresolved(serial:string) {
  return stored('decklab-board-test:' + serial);
}
function remember(row:BoardRun, pending:boolean) {
  const key = 'decklab-board-test:' + row.board.serial;
  try {
    if (pending) sessionStorage.setItem(key,row.requestID);
    else if (sessionStorage.getItem(key) === row.requestID) sessionStorage.removeItem(key);
  } catch { /* Workstation receipts remain available in task history. */ }
}

function issue(expected:Item, data:Details, project?:string) {
  const item = data.case;
  if (!data.mapped) return '尚未接入 TitanX，请先配置工位接入。';
  if (!item || item.id !== expected.id || item.code !== expected.code || !!item.personal !== !!expected.personal ||
      item.execution_mode !== expected.execution_mode || item.target !== expected.target ||
      item.script_sha256 !== expected.script_sha256 || item.visual_sha256 !== expected.visual_sha256 ||
      item.review_status !== expected.review_status) return '用例版本已变化，请重新打开用例。';
  if (item.personal) {
    if (item.device_state !== undefined && item.device_state !== 'idle') return 'TitanX 板卡离线、未就绪或正被占用。';
    const visual = item.execution_mode === 'ai_visual';
    if (!/^[a-f0-9]{64}$/.test((visual ? item.visual_sha256 : item.script_sha256) || '')) return '无法核对用例版本。';
    if (visual && (item.target !== 'desktop' || item.desktop_access !== 'allowed'))
      return '请在本板的远程桌面设置中开启「允许 Agent 使用桌面」。';
    if (!visual && item.target !== 'pc' && item.target !== 'board') return '个人工位无法识别此用例的执行方式。';
    if (item.target === 'pc') {
      const reason = hostIssue(item,true);
      if (reason) return reason;
    }
  }
  if (!item.runnable) return '此板当前无法运行此用例。';
  if (project ? !item.projects?.some(p => p.code === project) : item.projects !== undefined)
    return '适用项目已变化，请重新打开用例。';
  return '';
}

function confirmation(item:Item, boards:Target[], codes:Map<string,string>, rounds:number, project?:string) {
  const en = window.DeckLabI18n?.locale === 'en';
  return [
    en ? 'Run this TitanX case on each selected board?' : '在以下板卡分别启动 TitanX 用例？',
    [item.code,item.name,item.projects?.find(p => p.code === project)?.name || project].filter(Boolean).join(' · '),
    boards.length + (en ? ' boards × ' : ' 块板卡 × ') + rounds + (en ? ' rounds' : ' 轮'),
    ...boards.map(b => [b.label || b.key,b.serial,codes.get(b.serial)].filter(Boolean).join(' · ')),
    item.personal && item.target === 'pc' && hostWarning(en),
    item.personal && item.execution_mode === 'ai_visual' && (en
      ? 'TitanX may set up desktops and create test accounts. Close desktop sessions first.'
      : 'TitanX 会操作所选板卡的桌面，可能创建测试账户或修改设置。请先关闭桌面会话。'),
    (item.script_sha256 || item.visual_sha256) && 'SHA-256 ' + (item.script_sha256 || item.visual_sha256),
  ].filter(Boolean).join('\n');
}

export function createStationRuns({request,getBoards,visible,change,show,update}:Options) {
  let choices:BoardChoices | undefined;
  let current:Batch | undefined;
  let timer:number | undefined;
  let checking:AbortController | undefined;
  let observing:AbortController | undefined;
  const isCurrent = (batch:Batch) => current === batch && !!getBoards();

  function select() {
    clearSelection();
    const view:BoardChoices = {
      boards:targets(getBoards() || []), selected:new Set(), errors:new Map(), checking:false, warning:'',
      choose(serial,value) {
        if (choices !== view || view.checking) return;
        for (const board of view.boards) if (!serial || board.serial === serial) {
          if (value) view.selected.add(board.serial);
          else view.selected.delete(board.serial);
        }
        view.errors.clear();
        view.warning = '';
        change();
      },
      refresh() {
        if (choices !== view || view.checking) return;
        view.boards = targets(getBoards() || []);
        view.choose('',false);
      },
    };
    choices = view;
  }
  function clearSelection() {
    checking?.abort();
    checking = undefined;
    choices = undefined;
  }
  function pause() {
    clearSelection();
    window.clearTimeout(timer);
    observing?.abort();
    observing = undefined;
  }
  function reset() { pause(); current = undefined; }

  function accept(row:BoardRun, task:Task) {
    const board = row.board;
    // Delegated TitanX plans use team-plan. Lab plans that also reserve
    // the whole board use board-test with the same one-target receipt.
    if (!task?.id || !['team-plan','board-test'].includes(task.kind) || !stateLabel(task.state) ||
        (row.task && task.id !== row.task.id) || task.request_id !== row.requestID ||
        task.targets?.length !== 1 || task.targets[0].serial !== board.serial ||
        task.targets[0].connection_id !== board.connection_id ||
        row.deviceCode && task.result?.platform_device && task.result.platform_device !== row.deviceCode) {
      throw new Error('任务响应与请求不匹配');
    }
    row.task = task;
    row.message = '';
    remember(row,false);
  }
  async function read(batch:Batch, row:BoardRun, signal:AbortSignal) {
    if (row.checking || row.sending || row.rejected || !isCurrent(batch)) return;
    row.checking = true;
    try {
      const id = row.task?.id;
      const query = new URLSearchParams({...scope(row.board),...(id ? {id} : {request_id:row.requestID})});
      const {task} = await request<{task:Task}>('/api/task?' + query,undefined,{signal});
      if (signal.aborted || !isCurrent(batch)) return;
      accept(row,task);
    } catch (error) {
      if (!signal.aborted) row.message = taskError(error).message;
    } finally {
      row.checking = false;
      if (!signal.aborted && isCurrent(batch) && visible()) update();
    }
  }
  function watch() {
    window.clearTimeout(timer);
    const batch = current;
    if (!batch || !visible() || !isCurrent(batch)) return;
    const controller = observing ??= new AbortController();
    const poll = async () => {
      if (controller.signal.aborted || !visible() || !isCurrent(batch)) return;
      const rows = batch.rows.filter(r => r.task && active(r.task));
      await Promise.all(rows.map(r => read(batch,r,controller.signal)));
      if (!controller.signal.aborted && isCurrent(batch) && rows.some(r => r.task && active(r.task))) {
        window.clearTimeout(timer);
        timer = window.setTimeout(poll,1500);
      }
    };
    timer = window.setTimeout(poll,1000);
  }
  async function refresh(row:BoardRun) {
    const batch = current;
    if (!batch?.rows.includes(row) || !visible()) return;
    const controller = observing ??= new AbortController();
    await read(batch,row,controller.signal);
    if (!controller.signal.aborted && isCurrent(batch)) watch();
  }

  async function dispatch(batch:Batch, row:BoardRun, item:Item, project?:string) {
    remember(row,true);
    try {
      const body = {...scope(row.board),...teamRunPayload(item,batch.rounds,row.requestID,project)};
      const {task} = await request<{task:Task}>('/api/task-start',body);
      if (isCurrent(batch)) accept(row,task);
    } catch (error) {
      if (!isCurrent(batch)) return;
      const failure = taskError(error);
      row.message = failure.message;
      row.rejected = !!failure.result && !!failure.status && failure.status >= 400 && failure.status < 500 &&
        failure.status !== 408;
      if (row.rejected) remember(row,false);
    } finally {
      row.sending = false;
      if (isCurrent(batch) && visible()) {
        update();
        if (!row.task && !row.rejected) void refresh(row);
        else watch();
      }
    }
  }

  async function run(item:Item, rounds:number, project?:string) {
    const view = choices;
    if (!view || view.checking || !visible() || !view.selected.size || !getBoards() ||
        !Number.isInteger(rounds) || rounds < 1 || rounds > 100) return;
    if (!Number.isSafeInteger(item.id) || item.id <= 0) {
      view.warning = '用例编号不匹配，请重新查询。';
      change();
      return;
    }
    if (current?.rows.some(row => row.sending || !row.rejected && (!row.task || active(row.task)))) {
      view.warning = '本次运行仍有任务待核对，请先查看运行结果。';
      change();
      return;
    }
    const controller = checking = new AbortController();
    const valid = () => choices === view && !controller.signal.aborted && visible() && !!getBoards();
    const readOnly = <T>(url:string) => request<T>(url,undefined,{signal:controller.signal});
    const boards = view.boards.filter(b => view.selected.has(b.serial));
    const codes = new Map<string,string>();
    view.warning = '';
    view.errors.clear();
    view.checking = true;
    change();
    try {
      const [access,inventory] = await Promise.all([
        readOnly<{board_recovery_authorized?:boolean;maintenance_browser_session?:boolean;grant_actor?:string}>('/api/access'),
        readOnly<{devices:StationDevice[];registry_degraded?:boolean}>('/api/devices'),
      ]);
      if (!valid()) return;
      if (access.board_recovery_authorized !== true || access.maintenance_browser_session || access.grant_actor)
        throw new Error('请使用工位主用户访问用例库。');
      const live = inventory.registry_degraded ? [] : targets(inventory.devices);
      await Promise.all(boards.map(async b => {
        try {
          if (!same(b,live)) throw new Error('板卡连接已变化，请刷新板卡后重新选择。');
          if (unresolved(b.serial)) throw new Error('此板有未确认的提交，请在单板用例库查询原请求。');
          // The visual panel keeps its last run ID even after completion.
          const [data,history,visual] = await Promise.all([
            readOnly<Details>('/api/team-test-cases?' + new URLSearchParams({...scope(b),view:'detail',id:String(item.id)})),
            readOnly<{tasks:Task[]}>('/api/tasks?limit=100&target_serial=' + encodeURIComponent(b.serial)),
            stored('decklab-visual-run:' + b.serial)
              ? readOnly<{runs:{state:string}[]}>('/api/visual-case-run?serial=' + encodeURIComponent(b.serial)) : undefined,
          ]);
          const reason = issue(item,data,project);
          if (reason) throw new Error(reason);
          if (history.tasks.some(t => active(t) || t.flash?.recovery_required) || visual?.runs.some(active))
            throw new Error('板卡有任务正在执行或等待恢复。');
          if (data.case.device_code) codes.set(b.serial,data.case.device_code);
        } catch (error) { view.errors.set(b.serial,taskError(error).message); }
      }));
      if (!valid()) return;
      if (view.errors.size) { view.warning = '未下发任何任务。请处理提示或取消勾选相关板卡。'; return; }
      if (new Set(codes.values()).size !== codes.size) throw new Error('板卡映射重复，请检查工位接入。');
      if (!window.confirm(confirmation(item,boards,codes,rounds,project)) || !valid()) return;
      const latest = targets(getBoards() || []);
      if (boards.some(b => !same(b,latest) || unresolved(b.serial))) throw new Error('板卡连接已变化，请刷新板卡后重新选择。');
      const rows = boards.map(board => ({board,deviceCode:codes.get(board.serial),requestID:requestID(),sending:true}));
      const batch:Batch = current = {name:item.name,code:item.code,rounds,rows,current:rows[0]};
      show();
      for (const row of rows) void dispatch(batch,row,item,project);
    } catch (error) {
      if (valid()) view.warning = taskError(error).message;
    } finally {
      if (valid()) { view.checking = false; change(); }
    }
  }

  return {select,clearSelection,run,watch,pause,reset,refresh,
    get choices() { return choices; }, get current() { return current; }};
}
