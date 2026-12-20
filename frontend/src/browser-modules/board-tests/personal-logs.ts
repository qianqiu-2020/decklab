import {PlanDetails, ReceiptList, type Receipt, type ReceiptKind} from './team-catalogue';
import {Route, executionSite} from './execution-route';

const {h, render} = window.preact;
interface History {
  configured?: true;
  job_id: string;
  plan_id: string;
  plan_url?: string;
  state: string;
  running: boolean;
  target?:string;
  round_log?:{start:string; end:string; result:string};
  cases: {id: string; name: string; code: string; times: number; state: string}[];
  logs: string[];
  cursor?: string;
  adb_receipts?: Receipt[];
  serial_receipts?: Receipt[];
  ssh_receipts?: Receipt[];
}

interface Options {
  read(params: Record<string,string>, signal: AbortSignal): Promise<History | {configured:false}>;
  visible(): boolean;
  states: Record<string,string>;
  openReceipt?(id: string, kind: ReceiptKind, button: HTMLButtonElement): void;
}

export function personalLogs(host: HTMLElement, options: Options) {
  let controller: AbortController | undefined, timer: number | undefined;
  let plan = '', job = '', localTask = '', selected = '', round = '1', status = '';
  let data: History | undefined, loaded = false, resume = false, paused = false;

  function stop() {
    controller?.abort();
    controller = undefined;
    window.clearTimeout(timer);
    timer = undefined;
    resume = false;
  }

  function reset() {
    stop();
    loaded = false;
    paused = false;
    plan = job = localTask = selected = status = '';
    round = '1';
    data = undefined;
    render(null, host);
  }

  async function read(cursor?: string, automatic = false) {
    if (!options.visible() || !/^[1-9][0-9]{0,17}$/.test(plan)) return;
    stop();
    const request = controller = new AbortController();
    const paging = !!cursor && loaded;
    if (!automatic) { loaded = false; status = '正在读取日志…'; paint(); }
    try {
      const result = await options.read({plan_id:plan, ...(job && {job_id:job}), ...(localTask && {task_id:localTask}), ...(selected && {task_case_id:selected, round}),
        ...(cursor && {cursor})}, request.signal);
      if (!options.visible() || controller !== request) return;
      if (result.configured === false) {
        data = undefined;
        selected = '';
        round = '1';
        throw new Error('查看本次日志需要原 TitanX 个人接入。');
      }
      if (result.plan_id !== plan || job && result.job_id !== job || selected && !result.cases.some(c => c.id === selected)) throw new Error('返回的日志与所选计划不符，请重新查询。');
      loaded = true;
      data = result;
      if (cursor) paused = true;
      status = result.running ? paused ? '已暂停刷新' : '执行中，每 5 秒刷新' : '';
      if (result.running && !paused) timer = window.setTimeout(() => read(undefined, true), 5000);
    } catch (error) {
      if (request !== controller || !options.visible()) return;
      status = error instanceof Error ? error.message : String(error);
      // Keep the selector usable. Only an earlier-page request can safely
      // retain the preceding page and its cursor under the same scope.
      loaded = paging && !!data;
    } finally {
      if (controller === request) controller = undefined;
    }
    paint();
  }

  function paint() {
    const item = data?.cases.find(row => row.id === selected);
    const channels = data && [[data.adb_receipts,'ADB'],[data.ssh_receipts,'SSH'],[data.serial_receipts,'串口']] as const;
    const actual = channels?.filter(([rows]) => rows?.some(row => row.round === Number(round))).map(([,name]) => name);
    const scoped = (rows?:Receipt[]) => rows?.filter(r => r.round == null || r.round === Number(round));
    const receipts = {taskStates:options.states, openReceipt:options.openReceipt};
    render(h('details', {class:'tx-section tx-personal-logs', onToggle:(event: Event) => {
      if (!(event.currentTarget as HTMLDetailsElement).open) {
        if (!controller && timer === undefined) return;
        stop();
        resume = !!data?.running && loaded && !paused;
        status = '已暂停刷新';
        paint();
      } else if (resume) void read();
    }},
    h('summary', null, job ? '计划 #' + plan + ' · 作业 ' + job + ' · 执行日志' : '按 TitanX 计划号查看本板日志'),
    h('form', {class:'board-tests-actions', onSubmit:(event: Event) => {
      event.preventDefault();
      void read();
    }},
    !job && h('label', {class:'ft-field'}, '计划编号', h('input', {name:'plan', required:true, inputMode:'numeric',
      pattern:'[1-9][0-9]{0,17}', value:plan, onInput:event => {
        stop();
        plan = event.currentTarget.value;
        job = localTask = selected = status = '';
        round = '1';
        loaded = false;
        data = undefined;
        paint();
      }})),
    data && h('label', {class:'ft-field'}, '日志范围', h('select', {name:'task_case_id', value:selected,
      onChange:(event: import('preact').TargetedEvent<HTMLSelectElement>) => {
        selected = event.currentTarget.value;
        round = '1';
        void read();
      }}, h('option', {value:''}, '作业准备和结束'),
    data.cases.map(row => h('option', {value:row.id, key:row.id}, row.code + ' · ' + row.name + ' · ' + row.state)))),
    item && h('label', {class:'ft-field'}, '轮次', h('input', {type:'number', required:true, min:1, max:item.times,
      name:'round', value:round, onInput:event => {
        stop();
        round = event.currentTarget.value;
        loaded = false;
        status = '请刷新所选轮次';
        paint();
      }})),
    h('button', {type:'submit'}, data ? '刷新最新日志' : '查询'),
    data?.running && loaded && h('button',{type:'button',onClick:()=>{
      paused = !paused;
      if (!paused) { void read(); return; }
      stop();
      status = '已暂停刷新';
      paint();
    }},paused ? '继续刷新' : '暂停刷新')),
    h('p', {role:'status'}, status),
    data && loaded && h('section', null,
      h('div',{class:'case-meta'},
        h('span',null,(job ? '' : '作业 ' + data.job_id + ' · ') + data.state + ' · 最新在前'),
        h(PlanDetails, {url:data.plan_url, plan, taskCase:item?.id || (data.cases.length === 1 ? data.cases[0].id : undefined)})),
      item && h(Route,{where:executionSite(data.target),
        via:actual?.length ? '本轮命令通路 · ' + actual.join('、') : data.target==='desktop' ? '远程桌面操作板卡' : '本轮暂无命令回执'}),
      item && data.round_log && h('div',{class:'case-meta'},
        h('strong',{'data-state':data.round_log.result==='PASS'?'completed':data.round_log.result==='FAIL'?'failed':''},
          '第 ',round,' 轮 · ',data.round_log.result),
        h('span',null,'TitanX 轮次日志'),h('span',null,data.round_log.start,' → ',data.round_log.end)),
      h(ReceiptList, {...receipts, kind:'adb-command', rows:scoped(data.adb_receipts)}),
      h(ReceiptList, {...receipts, kind:'ssh-command', rows:scoped(data.ssh_receipts)}),
      h(ReceiptList, {...receipts, kind:'serial-command', rows:scoped(data.serial_receipts)}),
      data.logs.length ? h('pre', {'data-i18n-ignore':''}, data.logs.join('\n')) : h('p', null, '此范围暂无日志'),
      data.cursor && h('button', {type:'button', onClick:() => read(data?.cursor)}, '更早的日志'))), host);
  }

  function show(planId: number | string, taskId = '', jobId = '', caseId = '', iteration = 1) {
    if (!options.visible() || !/^[1-9][0-9]{0,17}$/.test(String(planId)) ||
        typeof planId === 'number' && !Number.isSafeInteger(planId)) return;
    stop();
    plan = String(planId);
    localTask = taskId;
    job = jobId;
    selected = caseId;
    paused = false;
    round = String(iteration);
    data = undefined;
    void read();
    const details = host.querySelector('details');
    if (details) {
      details.open = true;
      details.scrollIntoView({block:job ? 'start' : 'nearest'});
    }
  }

  function collapse() {
    const details = host.querySelector('details');
    if (details) details.open = false;
  }

  return {reset, paint, show, collapse};
}
