import {icon} from './case-components';
import {ReceiptRoute} from './execution-route';
import {personalLogs} from './personal-logs';
import {PlanDetails, type ReceiptKind} from './team-catalogue';
import {batchName,type BoardTask} from './run-model';
import type {Batch, Target} from './station-runs';
import {active, taskError, type createClient} from '../tasks/client';

const {h, Fragment, render} = window.preact;
const pageSize = 12;
interface PlanCase {
  id:string; code:string; name:string; state:string; times?:number; started?:number; failed?:number[];
}
interface Job {serial:string; job_id?:string; state?:string; cases:PlanCase[]}
interface Plan {
  plan_id:string; plan_url:string; name:string; project?:string; state:string;
  created?:string; started?:string; ended?:string; running?:boolean; passed?:boolean; jobs:Job[];
}
interface PlanPage {
  configured:boolean; personal?:boolean; mapped?:boolean; partial?:boolean;
  has_more?:boolean; plans?:Plan[];
}
interface Options {
  byId(id:string):HTMLElement;
  request:ReturnType<typeof createClient>['request'];
  visible():boolean;
  manager():boolean;
  personal():boolean;
  scope():Target | undefined;
  boards():Target[];
  label(serial:string):string;
  states:Record<string,string>;
  latest():Batch | undefined;
  batch():void;
  receipt(task:BoardTask):void;
  visual(board:Target):void;
  openReceipt?(id:string,kind:ReceiptKind,button:HTMLButtonElement,board:Target):void;
}
type Filter = 'all'|'running'|'plans'|'tasks';
type Row = {id:string; time:number; running:boolean; title:string; note:string; state:string; plan?:Plan; task?:BoardTask};

function serialOf(task:BoardTask) {
  return task.board_targets?.[0] || task.targets?.[0]?.serial || '';
}
function when(timestamp?:number) {
  return timestamp ? new Date(timestamp*1000).toLocaleString(document.documentElement.lang || undefined,
    {month:'short',day:'numeric',hour:'2-digit',minute:'2-digit'}) : '';
}
function caseName(task:BoardTask) {
  const result = task.result;
  return batchName(result) || result?.case_name || result?.serial_receipt?.local_case?.name ||
    (result?.case === 'rtc-wake' ? '深度挂起与 RTC 唤醒' : result?.case === 'reboot-aging' ? '软件重启老化' : result?.case_code || '板卡用例');
}
function planTitle(plan:Plan) {
  const cases = plan.jobs.find(job => job.cases.length)?.cases;
  if (cases && cases.length>1 && /^DeckLab-[a-f0-9]{24}$/.test(plan.name)) return 'TitanX 合批 · '+cases.length+' 项';
  const first = cases?.[0];
  return /^DeckLab-[a-f0-9]{24}$/.test(plan.name) && first?.name ? first.name : plan.name || first?.name || 'TitanX 计划';
}
function planState(plan:Plan) {
  return plan.passed === true ? '通过' : plan.passed === false ? '未通过' : plan.state || '状态未知';
}

export function createRecords(options:Options) {
  const {byId,request,visible,states,label} = options;
  const list = byId('case-record-list'), detail = byId('case-record-detail'), work = byId('case-record-work');
  let plans:Plan[] = [], tasks:BoardTask[] = [];
  let filter:Filter = 'all', query = '', draft = '', selected = '', visualBoard = '';
  let page = 0, offset = 0, morePlans = false, moreTasks = false, personal = false;
  let platformNote = '', taskNote = '', logBoard:Target | undefined;
  let loading:AbortController | undefined, updating:AbortController | undefined, timer:number | undefined;
  let liveNote = '', updated = 0;
  let paused = false;
  const logs = personalLogs(byId('case-record-logs'),{
    states, visible:() => visible() && !!logBoard && options.boards().some(b =>
      b.serial===logBoard?.serial && b.connection_id===logBoard?.connection_id && b.key===logBoard?.key),
    openReceipt:options.openReceipt && ((id,kind,button) => {
      if (logBoard && visible()) options.openReceipt?.(id,kind,button,logBoard);
    }),
    read:(fields,signal) => {
      const {key,serial,connection_id} = logBoard!;
      return request('/api/team-test-cases?' + new URLSearchParams({key,serial,connection_id,view:'personal-logs',...fields}),undefined,{signal});
    },
  });
  function stopSelected() {
    window.clearTimeout(timer);
    updating?.abort();
    updating = undefined;
    logBoard = undefined;
    liveNote = '';
    paused = false;
    logs.reset();
  }
  function hide() {
    stopSelected();
    loading?.abort();
    loading = undefined;
  }
  function reset() {
    hide();
    selected = draft = query = visualBoard = '';
    filter = 'all';
    tasks = [];
    plans = [];
    render(null,list);
    render(null,detail);
  }
  function planPath(fields:Record<string,string>) {
    const board = options.scope();
    const scope:Record<string,string> = board ? {key:board.key,serial:board.serial,connection_id:board.connection_id} : {};
    return '/api/team-test-cases?' + new URLSearchParams({view:'plans',...scope,...fields});
  }
  function matchesScope(plan:Plan) {
    const scope = options.scope();
    return plan.jobs?.length && (!query || plan.plan_id===query) && (!scope || plan.jobs.every(job => job.serial === scope.serial));
  }
  function matchingTask(plan:Plan, job:Job) {
    if (!plan.plan_url || plan.jobs.filter(other=>other.serial===job.serial).length!==1) return;
    return tasks.find(t => t.plan_url===plan.plan_url && t.kind==='team-plan' && serialOf(t)===job.serial &&
      (!t.result?.case_code || job.cases.length===0 || job.cases.some(item=>item.code===t.result?.case_code)));
  }
  function rows():Row[] {
    const found:Row[] = [];
    for (const plan of plans) {
      const date = plan.started || plan.created;
      const time = date ? Date.parse(date.replace(' ','T')) / 1000 : 0;
      const board = plan.jobs.length > 1 ? plan.jobs.length + ' 个作业' : label(plan.jobs[0].serial);
      found.push({id:'plan-'+plan.plan_id,time:Number.isFinite(time) ? time : 0,running:!!plan.running,
        title:planTitle(plan),note:'TitanX #' + plan.plan_id + ' · ' + board,state:planState(plan),plan});
    }
    for (const task of tasks) {
      // A local receipt and its platform assignment are two views of one
      // operation. Join only with an origin-checked URL and the same board.
      const serial = serialOf(task);
      if (task.plan_url && plans.some(plan => plan.plan_url===task.plan_url && plan.jobs.some(job=>matchingTask(plan,job)===task))) continue;
      if (filter === 'running' && !active(task)) continue;
      const id = task.result?.platform_task_id;
      const origin = id ? 'TitanX #' + id : task.kind === 'serial-command' ? '串口' : task.kind==='case-plan' ? '测试计划' : 'DeckLab';
      found.push({id:'task-'+task.id,time:task.created || 0,running:active(task),title:caseName(task),state:task.flash?.recovery_required ?
        '待核实' : states[task.state] || task.state,note:origin + (serial ? ' · ' + label(serial) : ''),task});
    }
    return found.sort((a,b) => Number(b.running)-Number(a.running) || b.time-a.time);
  }
  function personalPage(data:PlanPage) {
    if (data.configured && data.personal) return true;
    stopSelected();
    plans = [];
    morePlans = personal = false;
    platformNote = data.configured ? '请更新工位服务并重新读取个人接入状态。' : '未接入 TitanX，仍可查看本机记录。';
    return false;
  }
  async function readPlans(signal:AbortSignal) {
    const next = page+1;
    try {
      const data = await request<PlanPage>(planPath(query ? {plan_id:query} :
        {page:String(next),...(filter==='running' && {status:'running'})}),undefined,{signal});
      if (signal.aborted || !visible() || !personalPage(data)) return;
      if (!Array.isArray(data.plans) || !data.plans.every(matchesScope)) throw new Error('返回的计划与当前范围不符。');
      personal = true;
      const merged = new Map(plans.map(plan => [plan.plan_id,plan]));
      for (const plan of data.plans) merged.set(plan.plan_id,plan);
      plans = [...merged.values()];
      updated = Date.now();
      page = next;
      morePlans = !!data.has_more;
      platformNote = data.partial ? '部分设备或计划未能核对，请刷新重试。' :
        !data.mapped ? '当前范围没有匹配的 TitanX 设备。' :
        !data.plans.length && morePlans ? '这页没有匹配的计划，可继续加载。' : '';
    } catch (error) {
      if (!signal.aborted) platformNote = 'TitanX · ' + taskError(error).message;
    }
  }
  async function readTasks(signal:AbortSignal) {
    const board = options.scope();
    try {
      const params = new URLSearchParams({history:'cases',summary:'1',limit:String(pageSize),offset:String(offset),
        ...(filter==='running' && {status:'running'}),
        ...(board && {target_serial:board.serial})});
      const data = await request<{tasks:BoardTask[]}>('/api/tasks?' + params,undefined,{signal});
      if (signal.aborted || !visible()) return;
      const merged = new Map(tasks.map(task => [task.id, task]));
      for (const task of data.tasks) {
        if (board && serialOf(task)!==board.serial) continue;
        if (['board-test','team-plan','case-plan'].includes(task.kind) || !board && task.result?.serial_receipt?.local_case) merged.set(task.id,task);
      }
      tasks = [...merged.values()];
      offset += data.tasks.length;
      moreTasks = data.tasks.length === pageSize;
      taskNote = '';
    } catch (error) {
      if (!signal.aborted) taskNote = 'DeckLab · ' + taskError(error).message;
    }
  }
  async function load(more?:'plans'|'tasks') {
    if (!visible()) return;
    if (!more) {
      hide();
      page = offset = 0;
      tasks = [];
      plans = [];
      morePlans = moreTasks = personal = false;
      platformNote = taskNote = '';
    }
    if (loading) return;
    const controller = loading = new AbortController();
    const valid = () => visible() && loading === controller;
    paint();
    const done = () => { if (valid()) paint(); };
    await Promise.all([
      more!=='tasks' && filter!=='tasks' && options.manager() && readPlans(controller.signal).then(done),
      more!=='plans' && filter!=='plans' && !query && readTasks(controller.signal).then(done),
    ]);
    if (valid()) {
      loading = undefined;
      paint();
      watchSelected();
    }
  }
  // Poll the open plan only. An index refresh would repeat every platform
  // lookup and discard the user's selected round and log cursor.
  function watchSelected() {
    window.clearTimeout(timer);
    const plan = rows().find(row => row.id===selected)?.plan;
    if (!visible() || !plan?.running || updating || paused) return;
    timer = window.setTimeout(async () => {
      if (!visible()) return;
      if (document.hidden) { watchSelected(); return; }
      const controller = updating = new AbortController();
      try {
        const reply = await request<PlanPage>(planPath({plan_id:plan.plan_id}),undefined,{signal:controller.signal});
        if (updating!==controller || !visible()) return;
        if (!personalPage(reply)) { paint(); return; }
        const next = reply.plans?.find(p => p.plan_id===plan.plan_id && matchesScope(p));
        if (!next) {
          stopSelected();
          plans = plans.filter(p=>p!==plan);
          platformNote = '计划分配已变化，请刷新记录。';
          paint();
          watchSelected();
          return;
        }
        plans = plans.map(p => p.plan_id===plan.plan_id ? next : p);
        updated = Date.now();
        liveNote = '';
      } catch (error) {
        if (updating===controller) liveNote = taskError(error).message;
      } finally {
        if (updating===controller && visible()) {
          updating = undefined;
          paint();
          if (!liveNote) watchSelected();
        }
      }
    },15000);
  }
  function select(row:Row) {
    stopSelected();
    selected = row.id;
    paint();
    watchSelected();
    work.scrollTo({top:0});
    if (window.matchMedia('(max-width:800px)').matches) work.scrollIntoView({block:'start'});
  }
  function openLogs(plan:Plan, job:Job, item?:PlanCase, round = 1) {
    if (!visible() || !job.job_id || selected!=='plan-'+plan.plan_id) return;
    const board = options.boards().find(b => b.serial===job.serial);
    if (!board) { liveNote = '板卡连接已变化，请刷新记录。';paint();return; }
    logBoard = board;
    logs.show(plan.plan_id,'',job.job_id,item?.id,round);
  }
  function assignment(plan:Plan,job:Job) {
    const local = matchingTask(plan,job);
    const online = personal && !!job.job_id && options.boards().some(b => b.serial===job.serial);
    return h('section',{key:job.job_id || job.serial,class:'case-job'},
      h('div',{class:'case-title'},
        h('strong',{'data-i18n-ignore':''},label(job.serial)),
        h('span',null,job.job_id ? job.state : '已指定板卡，暂无作业')),
      h('div',{class:'case-meta'},h('code',{'data-i18n-ignore':''},'SN ' + job.serial),
        job.job_id && h('code',null,'作业 ',job.job_id)),
      local && h(ReceiptRoute,{task:local}),
      local?.result?.completed_rounds !== undefined && h('div',{class:'case-meta'},
        h('strong',null,'工位已核实通过 ',String(local.result.completed_rounds),' 轮'),
        h('span',null,states[local.state] || local.state)),
      job.cases.map(item => h('div',{class:'case-assignment',key:item.id},
        h('div',null,h('strong',{'data-i18n-ignore':''},item.name || item.code),
          h('small',null,h('code',{'data-i18n-ignore':''},item.code),item.state),
          item.times && h('small',null,item.started === undefined ? '计划 ' + item.times + ' 轮' : '已开始 ' + item.started + ' / ' + item.times + ' 轮',
            !!item.failed?.length && h('span',{'data-state':'failed'},'失败 ' + item.failed.length + ' 轮')),
          !!item.times && item.started!==undefined && h('progress',{max:item.times,value:item.started,'aria-label':'已开始轮数'}),
          !!item.failed?.length && h('details',{class:'case-failed-rounds'},
            h('summary',null,'失败轮次'),h('div',null,item.failed.map(n=>online ?
              h('button',{type:'button',key:n,onClick:()=>openLogs(plan,job,item,n)},'第 ',String(n),' 轮') :
              h('span',{key:n},'第 ',String(n),' 轮'))))),
        h('div',{class:'case-assignment-actions'},
          online && h('button',{type:'button',onClick:()=>openLogs(plan,job,item,item.started || 1)},'查看轮次日志'),
          online && !!item.failed?.length && h('button',{type:'button',onClick:()=>openLogs(plan,job,item,item.failed![0])},'首个失败轮次'),
          job.cases.length>1 && h(PlanDetails,{plan:plan.plan_id,taskCase:item.id,url:plan.plan_url,caption:'在计划中定位'})))),
      h('div',{class:'case-record-actions'},
        online && h('button',{type:'button',onClick:()=>openLogs(plan,job)},'作业日志'),
        !online && !!job.job_id && h('span',null,personal ? '板卡离线，可在 TitanX 查看计划日志。' : '在 TitanX 查看计划日志。'),
        local && h('button',{type:'button',onClick:()=>options.receipt(local)},'查看工位回执')));
  }
  function preview(row:Row) {
    const {task,plan} = row;
    const link = plan?.plan_id || task?.result?.platform_task_id;
    return h(Fragment,null,
      h('div',{class:'case-title'},h('h3',{'data-i18n-ignore':''},row.title),
        h('strong',{'data-state':row.running ? 'running' : plan ? plan.passed===true ? 'completed' : plan.passed===false ? 'failed' : '' : task?.state},row.state)),
      h('div',{class:'case-meta'},link && h('strong',null,'TitanX 计划 #',String(link)),plan?.project && h('span',{'data-i18n-ignore':''},plan.project),
        h(PlanDetails,{url:plan?.plan_url || task?.plan_url,plan:link,
          taskCase:plan?.jobs.length===1 && plan.jobs[0].cases.length===1 ? plan.jobs[0].cases[0].id : undefined})),
      row.time>0 && h('p',{class:'case-record-time'},plan?.started ? '开始时间 ' : '提交时间 ',new Date(row.time*1000).toLocaleString(document.documentElement.lang || undefined,{hour12:false}),
        plan?.ended && h('span',null,'结束时间 ',plan.ended)),
      plan?.running && h('div',{class:'case-record-actions'},
        h('span',null,'更新于 ',new Date(updated).toLocaleTimeString(document.documentElement.lang || undefined,{hour12:false})),
        h('span',null,liveNote ? '刷新失败' : paused ? '已暂停刷新' : '每 15 秒刷新当前计划'),
        !liveNote && h('button',{type:'button',onClick:()=>{
          paused = !paused;
          if (paused) { updating?.abort(); updating = undefined; }
          paint();
          watchSelected();
        }},paused ? '继续刷新' : '暂停刷新')),
      liveNote && h('p',{role:'alert'},liveNote),
      plan?.jobs.map(job=>assignment(plan,job)),
      task && h('section',{class:'case-job'},
        h('strong',{'data-i18n-ignore':''},label(serialOf(task)) || task.targets?.[0]?.connection_id),
        task.kind==='case-plan' ? h('div',{class:'case-meta'},'已完成 ',String(task.progress?.done ?? 0),' / ',String(task.progress?.total ?? '—'),' 步',
          task.progress?.degraded && h('strong',{class:'plan-warn'},'发生重试或换路')) : h(ReceiptRoute,{task}),
        (task.result?.case_revision || task.result?.serial_receipt?.local_case?.revision) &&
          h('div',{class:'case-meta'},'版本 ',String(task.result?.case_revision || task.result?.serial_receipt?.local_case?.revision)),
        task.result?.total_rounds && h('p',null,'通过轮数 ',(task.result.completed_rounds ?? 0) + ' / ' + task.result.total_rounds),
        h('p',{class:'case-meta'},'任务编号 ',h('code',null,task.id)),
        task.error && h('p',{role:'alert'},task.error),
        h('button',{type:'button',class:'pri',onClick:()=>options.receipt(task)},'查看执行详情')));
  }
  function paint() {
    if (!visible()) return;
    const items = rows(), batch = options.latest();
    let row = items.find(r => r.id===selected);
    if (!row && (!loading || !selected && items[0]?.plan)) {
      row = items[0];
      selected = row?.id || '';
    }
    const single = options.scope(), boards = options.boards();
    // Let a board maintainer inspect a known plan even when the platform
    // index is unavailable. A station lookup always needs a specific job.
    if (single && !logBoard && !loading && !row?.plan && options.manager() && (personal || options.personal())) {
      logBoard = single;
      logs.paint();
    }
    render(h(Fragment,null,
      h('div',{class:'case-title'},h('strong',null,single ? '当前板卡' : '整个工位'),
        h('button',{id:'case-record-refresh',type:'button',disabled:!!loading,onClick:()=>load()},icon('refresh'),'刷新')),
      h('select',{'aria-label':'记录范围',value:filter,onChange:(e:import('preact').TargetedEvent<HTMLSelectElement>)=>{
        filter=e.currentTarget.value as Filter;
        draft = selected = query = '';
        void load();
      }},
        h('option',{value:'all'},'全部记录'),h('option',{value:'running'},'进行中'),
        options.manager() && h('option',{value:'plans'},'TitanX 计划'),
        h('option',{value:'tasks'},'DeckLab 任务')),
      options.manager() && h('form',{class:'case-record-search',onSubmit:(event:import('preact').TargetedSubmitEvent<HTMLFormElement>)=>{
        event.preventDefault();
        query=draft.trim();
        filter=query ? 'plans' : 'all';
        selected='';
        void load();
      }},
        h('input',{type:'search',inputMode:'numeric',pattern:'[1-9][0-9]{0,17}',placeholder:'按计划编号查找','aria-label':'计划编号',value:draft,
          onInput:event=>{draft=event.currentTarget.value;}}),
        h('button',{type:'submit'},'查找')),
      batch && h('button',{type:'button',class:'case-recent',onClick:options.batch},'最近下发 · ',h('strong',{'data-i18n-ignore':''},batch.name)),
      h('div',{class:'case-visual-archive'},
        !single && h('select',{'aria-label':'回放板卡',value:visualBoard,onChange:(event:import('preact').TargetedEvent<HTMLSelectElement>)=>{
          visualBoard = event.currentTarget.value;paint();
        }},h('option',{value:''},'选择板卡'),boards.map(b=>h('option',{key:b.serial,value:b.serial},label(b.serial)))),
        h('button',{type:'button',disabled:!single && !boards.some(b=>b.serial===visualBoard),onClick:()=>{
          const board = single || options.boards().find(b=>b.serial===visualBoard);
          if (board) options.visual(board);
        }},'图形执行记录')),
      (platformNote || taskNote) && h('small',{role:'status'},[platformNote,taskNote].filter(Boolean).join(' ')),
      h('ul',{class:'case-list','aria-busy':!!loading},items.map(item=>h('li',{key:item.id},
        h('button',{type:'button','aria-current':item.id===selected?'true':undefined,onClick:()=>select(item)},
          h('strong',{'data-i18n-ignore':''},item.title),
          h('small',null,item.note),
          h('small',null,h('span',{'data-state':item.running?'running':''},item.state),when(item.time)))))),
      h('div',{class:'case-record-actions'},
        loading && h('span',{role:'status'},'正在读取记录…'),
        morePlans && h('button',{type:'button',disabled:!!loading,onClick:()=>load('plans')},'更多计划'),
        moreTasks && h('button',{type:'button',disabled:!!loading,onClick:()=>load('tasks')},'更多任务'))),list);
    render(row ? preview(row) : h('div',{class:'case-empty'},icon('log'),
      h('strong',null,loading ? '正在读取记录…' : morePlans || moreTasks ? '本页没有匹配的记录' :
        platformNote || taskNote ? '暂无可显示的记录' : '没有匹配的执行记录'),
      h('p',null,query ? 'TitanX #' + query : single ? '只显示分配给当前板卡的用例。' : '显示分配到本工位的计划和本机任务。')),detail);
  }
  return {show:()=>load(),hide,reset,error:(message:string)=>{liveNote=message;paint();}};
}
