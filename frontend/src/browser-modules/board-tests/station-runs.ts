import {active, stateLabel, taskError, type createClient} from '../tasks/client';
import {hostWarning} from './team-author-model';
import {hostIssue, teamRoundLimit, type Details, type RetryReference} from './team-catalogue';
import type {BoardTask} from './run-model';
import type {Case} from './local-definition';

export interface StationDevice {
  key:string; serial?:string; label?:string; connection_id?:string; alive?:boolean;
  registry_degraded?:boolean; management_mode?:string; needs_provisioning?:boolean;
  by_path?:string; port_alias?:string; busy?:boolean;
}
export interface Target {key:string; serial:string; connection_id:string; label?:string; by_path?:string}
export interface BoardChoices {
  type:RunSpec['type'];
  ports:boolean;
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
  serialCase?:{id:string; revision:number};
  boardCase?:{id:string; revision?:number};
}
type RunSpec = {type:'team'; item:Item; project?:string} | {type:'board'|'port'; item:Case};
interface LocalHardware {
  test_cases?:string[]; test_cases_reason?:string;
  test_case_connection?:{usb_port:string; uart:string};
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

export function targets(devices:readonly StationDevice[], ports = false):Target[] {
  // A port alias describes an attachment, not a stable board identity.
  const seen = devices.filter(b => b.alive && !b.registry_degraded && !b.needs_provisioning &&
    b.key?.trim() && b.connection_id?.trim() && (ports ?
      b.management_mode === 'port' && b.serial === '' && b.by_path?.trim() :
      b.management_mode !== 'port' && b.serial?.trim()));
  return seen.filter(b => !seen.some(d => d !== b &&
    (d.key === b.key || d.connection_id === b.connection_id || (ports ? d.by_path === b.by_path : d.serial === b.serial))))
    .map(({key,serial,connection_id,label,port_alias,by_path}) => ({key,serial:serial!,connection_id:connection_id!,
      label:ports ? port_alias || label || by_path : label,by_path:ports ? by_path : undefined}));
}

function scope({key,serial,connection_id}:Target) { return {key,serial,connection_id}; }
export function requestID() {
  return window.crypto.randomUUID?.() || Array.from(window.crypto.getRandomValues(new Uint8Array(16)),
    n => n.toString(16).padStart(2,'0')).join('');
}
export function teamRunPayload(item:Item, rounds:number, request_id:string, project?:string, retry?:RetryReference) {
  return {kind:'board-test',source:'titanx',case:item.id,rounds,request_id,
    ...(project && {project}),...(retry && {retry}),...(!retry && item.code && {case_code:item.code}),
    ...(item.personal && item.target === 'pc' && {script_sha256:item.script_sha256}),
    ...(item.personal && item.execution_mode === 'ai_visual' && {visual_sha256:item.visual_sha256})};
}
export function localRunPayload(item:Case, amount:number, minutes = false) {
  return {kind:'board-test',case:item.id,...(item.kind === 'shell' ? {case_revision:item.revision} : {}),
    ...(minutes ? {seconds:amount*60} : {rounds:amount})};
}

function confirmLocal(item:Case, selected:Target[], ports:boolean, rounds:number) {
  const en = window.DeckLabI18n?.locale === 'en';
  if (ports) return [
    en ? 'Run once on each console as the current user?' : '在以下接口的当前 Shell 中各运行一次？',
    item.name + ' · v' + item.revision,
    ...selected.map(p => (p.label || p.key) + ' · ' + p.by_path),
    en ? 'No board check or automatic login. Verify the wiring and console users.' : '不核对板号，不自动登录。请确认接线和终端用户。',
  ].join('\n');
  const action = item.kind === 'shell' ? (en ? 'Run the Shell commands as root over ADB.' : '通过 ADB 以 root 依次执行 Shell 命令。') :
    item.id === 'rtc-wake' ? (en ? 'Suspend each board and wake it by RTC.' : '挂起每块板并由 RTC 唤醒。') :
      (en ? 'Restart each board.' : '每轮重启每块板。');
  return [en ? 'Start a local test on these boards?' : '在以下板卡运行本地用例？',
    item.name + (item.revision ? ' · v' + item.revision : ''),action,
    selected.length + (en ? ' boards × ' : ' 块板卡 × ') + rounds + (en ? ' rounds' : ' 轮'),
    ...selected.map(b => (b.label || b.key) + ' · ' + b.serial)].join('\n');
}
export function same(board:Target, list:Target[]) {
  return list.some(b => b.key === board.key && b.serial === board.serial && b.connection_id === board.connection_id &&
    b.by_path === board.by_path);
}
function stored(key:string) {
  try { return sessionStorage.getItem(key); } catch { return null; }
}
function unresolved(serial:string) {
  return stored('decklab-board-test:' + serial);
}
function remember(row:BoardRun, pending:boolean) {
  const key = row.board.serial ? 'decklab-board-test:' + row.board.serial : 'decklab-serial-case:' + row.board.connection_id;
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

  function select(type:RunSpec['type'] = 'team') {
    clearSelection();
    const ports = type === 'port';
    const view:BoardChoices = {
      type, ports, boards:targets(getBoards() || [],ports), selected:new Set(), errors:new Map(), checking:false, warning:'',
      choose(id,value) {
        if (choices !== view || view.checking) return;
        for (const board of view.boards) {
          const key = board.serial || board.connection_id;
          if (id && key !== id) continue;
          if (value) view.selected.add(key);
          else view.selected.delete(key);
        }
        view.errors.clear();
        view.warning = '';
        change();
      },
      refresh() {
        if (choices !== view || view.checking) return;
        view.boards = targets(getBoards() || [],ports);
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

  function matches(row:BoardRun, task:Task) {
    const board = row.board;
    return !!task?.id && !!stateLabel(task.state) && (!row.task || task.id === row.task.id) &&
      task.request_id === row.requestID && task.targets?.length === 1 && task.targets[0].serial === board.serial &&
      task.targets[0].connection_id === board.connection_id;
  }
  function accept(batch:Batch, row:BoardRun, task:Task) {
    // Delegated TitanX plans use team-plan. Lab plans that also reserve
    // the whole board use board-test with the same one-target receipt.
    const local = task?.result?.serial_receipt?.local_case;
    if (!matches(row,task) || !(batch.serialCase ? task.kind === 'serial-command' : ['team-plan','board-test'].includes(task.kind)) ||
        batch.serialCase && (local ? local.id !== batch.serialCase.id || local.revision !== batch.serialCase.revision : task.state === 'completed') ||
        batch.boardCase && (task.kind !== 'board-test' || task.result?.source === 'titanx' ||
          task.result?.case && task.result.case !== batch.boardCase.id ||
          task.result?.case_revision !== undefined && task.result.case_revision !== batch.boardCase.revision) ||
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
      const {task,plan_url} = await request<{task:Task; plan_url?:string}>('/api/task?' + query,undefined,{signal});
      if (signal.aborted || !isCurrent(batch)) return;
      accept(batch,row,task);
      if (plan_url) task.plan_url = plan_url;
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

  async function dispatch(batch:Batch, row:BoardRun, payload:Record<string,unknown>) {
    remember(row,true);
    try {
      const body = {...scope(row.board),...payload,request_id:row.requestID};
      const {task} = await request<{task:Task}>('/api/task-start',body);
      if (isCurrent(batch)) accept(batch,row,task);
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

  function busy() {
    return current?.rows.some(row => row.sending || !row.rejected && (!row.task || active(row.task)));
  }
  async function submit(spec:RunSpec, rounds:number) {
    const view = choices;
    if (!view || view.type !== spec.type || view.checking || !visible() || !view.selected.size || !getBoards()) return;
    const limit = spec.type === 'team' ? teamRoundLimit(spec.item) : view.ports ? 1 : 10000;
    if (!Number.isInteger(rounds) || rounds < 1 || rounds > limit) {
      view.warning = '请填写 1 到 ' + limit + ' 之间的轮数。';
      change();
      return;
    }
    if (spec.type === 'team' ? !Number.isSafeInteger(spec.item.id) || spec.item.id <= 0 :
        spec.item.kind === 'shell' ? !Number.isSafeInteger(spec.item.revision) || !spec.item.revision :
          view.ports || !['rtc-wake','reboot-aging'].includes(spec.item.id)) {
      view.warning = '用例编号不匹配，请重新查询。';
      change();
      return;
    }
    if (busy()) {
      view.warning = '仍有任务待核对，请在执行记录中查看最近下发。';
      change();
      return;
    }
    const controller = checking = new AbortController();
    const valid = () => choices === view && !controller.signal.aborted && visible() && !!getBoards();
    const readOnly = <T>(url:string) => request<T>(url,undefined,{signal:controller.signal});
    const boards = view.boards.filter(b => view.selected.has(b.serial || b.connection_id));
    if (!boards.length) return;
    const codes = new Map<string,string>();
    const changed = view.ports ? '接口连接已变化，请刷新接口后重新选择。' : '板卡连接已变化，请刷新板卡后重新选择。';
    view.warning = '';
    view.errors.clear();
    view.checking = true;
    change();
    try {
      const [access,inventory,library] = await Promise.all([
        readOnly<{case_library_admin?:boolean;board_recovery_authorized?:boolean;maintenance_browser_session?:boolean;grant_actor?:string}>('/api/access'),
        readOnly<{devices:StationDevice[];registry_degraded?:boolean}>('/api/devices'),
        spec.type !== 'team' ? readOnly<{cases:Case[]}>('/api/board-test-cases') : undefined,
      ]);
      if (!valid()) return;
      if (!(access.case_library_admin ?? access.board_recovery_authorized) || access.maintenance_browser_session || access.grant_actor)
        throw new Error('请使用工位主用户或工位维护者访问多板用例库。');
      if (spec.type !== 'team' && !library?.cases.some(c => c.id === spec.item.id && c.kind === spec.item.kind &&
          c.revision === spec.item.revision)) throw new Error('用例版本已变化，请重新打开用例。');
      const live = inventory.registry_degraded ? [] : targets(inventory.devices,view.ports);
      await Promise.all(boards.map(async b => {
        try {
          if (!same(b,live)) throw new Error(changed);
          if (spec.type === 'port') {
            if (inventory.devices.some(d => d.connection_id === b.connection_id && d.busy)) throw new Error('接口正被占用。');
            const pending = stored('decklab-serial-case:' + b.connection_id);
            // A reload can discard the result panel before the POST returns.
            // Look up the original receipt and never submit in the same click.
            if (pending) {
              const query = new URLSearchParams({...scope(b),request_id:pending});
              const {task} = await readOnly<{task:Task}>('/api/task?' + query);
              const previous = {board:b,requestID:pending};
              if (!valid()) return;
              if (!matches(previous,task) || task.kind !== 'serial-command' ||
                  task.state === 'completed' && !task.result?.serial_receipt?.local_case)
                throw new Error('任务响应与请求不匹配');
              if (!active(task)) remember(previous,false);
              throw new Error('已查到原请求，请先查看该接口的任务记录。');
            }
            return;
          }
          if (unresolved(b.serial)) throw new Error('此板有未确认的提交，请在单板用例库查询原请求。');
          const preflight = async () => {
            if (spec.type === 'team') {
              const query = {...scope(b),view:'detail',id:String(spec.item.id),...(spec.item.code && {case_code:spec.item.code})};
              const data = await readOnly<Details>('/api/team-test-cases?' + new URLSearchParams(query));
              const reason = issue(spec.item,data,spec.project);
              if (reason) throw new Error(reason);
              if (data.case.device_code) codes.set(b.serial,data.case.device_code);
              return;
            }
            const query = {...scope(b),test_cases:'1'};
            const hw = await readOnly<LocalHardware>('/api/hardware?' + new URLSearchParams(query));
            const allowed = spec.item.kind === 'shell' ? hw.test_cases?.length : hw.test_cases?.includes(spec.item.id);
            if (!allowed || !hw.test_case_connection?.uart || !hw.test_case_connection.usb_port)
              throw new Error(hw.test_cases_reason || '当前板卡尚未配置此用例。');
          };
          // The visual panel keeps its last run ID even after completion.
          const [,history,visual] = await Promise.all([
            preflight(),
            readOnly<{tasks:Task[]}>('/api/tasks?limit=100&target_serial=' + encodeURIComponent(b.serial)),
            stored('decklab-visual-run:' + b.serial)
              ? readOnly<{runs:{state:string}[]}>('/api/visual-case-run?serial=' + encodeURIComponent(b.serial)) : undefined,
          ]);
          if (history.tasks.some(t => active(t) || t.flash?.recovery_required) || visual?.runs.some(active))
            throw new Error('板卡有任务正在执行或等待恢复。');
        } catch (error) { view.errors.set(b.serial || b.connection_id,taskError(error).message); }
      }));
      if (!valid()) return;
      if (view.errors.size) {
        view.warning = view.ports ? '未下发任何任务。请处理提示或取消勾选相关接口。' : '未下发任何任务。请处理提示或取消勾选相关板卡。';
        return;
      }
      if (new Set(codes.values()).size !== codes.size) throw new Error('板卡映射重复，请检查工位接入。');
      const prompt = spec.type === 'team' ? confirmation(spec.item,boards,codes,rounds,spec.project) :
        confirmLocal(spec.item,boards,view.ports,rounds);
      if (!window.confirm(prompt) || !valid()) return;
      const latest = targets(getBoards() || [],view.ports);
      if (boards.some(b => !same(b,latest) ||
          (view.ports ? stored('decklab-serial-case:' + b.connection_id) : unresolved(b.serial)))) throw new Error(changed);
      const rows = boards.map(board => ({board,deviceCode:codes.get(board.serial),requestID:requestID(),sending:true}));
      const batch:Batch = current = {name:spec.item.name,rounds,rows,current:rows[0]};
      if (spec.type === 'team') batch.code = spec.item.code;
      else if (spec.type === 'board') batch.boardCase = {id:spec.item.id,revision:spec.item.revision};
      else batch.serialCase = {id:spec.item.id,revision:spec.item.revision!};
      show();
      for (const row of rows) {
        const payload = spec.type === 'team' ? teamRunPayload(spec.item,rounds,row.requestID,spec.project) :
          spec.type === 'board' ? localRunPayload(spec.item,rounds) :
            {kind:'serial-command',serial_case:spec.item.id,revision:spec.item.revision};
        void dispatch(batch,row,payload);
      }
    } catch (error) {
      if (valid()) view.warning = taskError(error).message;
    } finally {
      if (valid()) { view.checking = false; change(); }
    }
  }

  return {select,clearSelection,watch,pause,reset,refresh,
    run:(item:Item,rounds:number,project?:string) => submit({type:'team',item,project},rounds),
    runLocal:(item:Case,rounds:number,ports:boolean) => submit({type:ports ? 'port' : 'board',item},rounds),
    get choices() { return choices; }, get current() { return current; }};
}
