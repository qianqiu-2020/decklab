import {PlanDetails, ReceiptList, type Receipt, type ReceiptKind} from './team-catalogue';

const {h, render} = window.preact;
interface History {
  configured?: true;
  job_id: string;
  plan_id: string;
  plan_url?: string;
  state: string;
  running: boolean;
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
  let plan = '', localTask = '', selected = '', round = '1', status = '';
  let data: History | undefined, loaded = false, resume = false;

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
    plan = localTask = selected = status = '';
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
      const result = await options.read({plan_id:plan, ...(localTask && {task_id:localTask}), ...(selected && {task_case_id:selected, round}),
        ...(cursor && {cursor})}, request.signal);
      if (!options.visible() || controller !== request) return;
      if (result.configured === false) {
        data = undefined;
        selected = '';
        round = '1';
        throw new Error('查看本次日志需要原 TitanX 个人接入。');
      }
      if (result.plan_id !== plan) throw new Error('返回的日志与所选计划不符，请重新查询。');
      loaded = true;
      data = result;
      status = result.running && !cursor ? '执行中，每 5 秒刷新' : '';
      if (result.running && !cursor) timer = window.setTimeout(() => read(undefined, true), 5000);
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
    const receipts = {taskStates:options.states, openReceipt:options.openReceipt};
    render(h('details', {class:'tx-section tx-personal-logs', onToggle:(event: Event) => {
      if (!(event.currentTarget as HTMLDetailsElement).open) {
        if (!controller && timer === undefined) return;
        stop();
        resume = !!data?.running && loaded;
        status = '已暂停刷新';
        paint();
      } else if (resume) void read();
    }},
    h('summary', null, '按 TitanX 计划号查看本板日志'),
    h('form', {class:'board-tests-actions', onSubmit:(event: Event) => {
      event.preventDefault();
      void read();
    }},
    h('label', {class:'ft-field'}, '计划编号', h('input', {name:'plan', required:true, inputMode:'numeric',
      pattern:'[1-9][0-9]{0,17}', value:plan, onInput:event => {
        stop();
        plan = event.currentTarget.value;
        localTask = selected = status = '';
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
    h('button', {type:'submit'}, data ? '刷新最新日志' : '查询')),
    h('p', {role:'status'}, status),
    data && loaded && h('section', null,
      h('p', null, '作业 ' + data.job_id + ' · ' + data.state + ' · 最新在前'),
      h(PlanDetails, {url:data.plan_url, plan, taskCase:item?.id || (data.cases.length === 1 ? data.cases[0].id : undefined)}),
      h(ReceiptList, {...receipts, kind:'adb-command', rows:data.adb_receipts}),
      h(ReceiptList, {...receipts, kind:'ssh-command', rows:data.ssh_receipts}),
      h(ReceiptList, {...receipts, kind:'serial-command', rows:data.serial_receipts}),
      data.logs.length ? h('pre', {'data-i18n-ignore':''}, data.logs.join('\n')) : h('p', null, '此范围暂无日志'),
      data.cursor && h('button', {type:'button', onClick:() => read(data?.cursor)}, '更早的日志'))), host);
  }

  function show(planId: number, taskId: string) {
    if (!options.visible() || !Number.isSafeInteger(planId) || planId < 1) return;
    stop();
    plan = String(planId);
    localTask = taskId;
    selected = '';
    round = '1';
    data = undefined;
    void read();
    const details = host.querySelector('details');
    if (details) {
      details.open = true;
      details.scrollIntoView({block:'nearest'});
    }
  }

  function collapse() {
    const details = host.querySelector('details');
    if (details) details.open = false;
  }

  return {reset, paint, show, collapse};
}
