import {active,stateLabel,type createClient} from '../tasks/client';
import {phaseLabel} from '../tasks/presentation';
import {personalLogs} from './personal-logs';
import type {Batch,BoardRun} from './station-runs';

const {h,Fragment,render} = window.preact;
function status(row:BoardRun) {
  if (row.sending) return '正在提交…';
  if (row.rejected) return '未下发';
  if (!row.task || row.task.flash?.recovery_required) return '待核实';
  return stateLabel(row.task.state);
}

function BoardResult({row,rounds,refresh,logs}:{
  row:BoardRun; rounds:number; refresh():void; logs():void;
}) {
  const {task,board} = row;
  const result = task?.result;
  const failed = result?.first_issue;
  return h(Fragment,null,
    h('div',{class:'case-title'},
      h('h3',{'data-i18n-ignore':''},board.label || board.key),
      h('strong',{'data-state':row.rejected ? 'failed' : task?.state},status(row))),
    h('div',{class:'case-meta','data-i18n-ignore':''},['SN ' + board.serial,result?.platform_device].filter(Boolean).join(' · ')),
    h('div',{class:'team-batch-info'},
      task && h('strong',null,'通过轮数 ',(result?.completed_rounds ?? 0) + ' / ' + rounds),
      result?.in_flight && h('p',null,'正在执行第 ' + result.in_flight + ' 轮'),
      task?.progress?.phase && active(task) && h('p',null,phaseLabel(task.progress.phase)),
      task?.flash?.recovery_required && h('p',{role:'alert'},'先在 TitanX 核对原计划及板端操作是否结束，再解除复测限制。'),
      row.message && h('p',{role:'alert'},row.message),
      task?.error && h('p',{role:'alert'},task.error),
      failed?.reason && h('p',{role:'alert'},'第 ' + failed.round + ' 轮 · ' + failed.reason),
      !row.sending && !task && !row.rejected && h('p',null,'原提交结果待核对，请勿重复下发。'),
      h('p',null,'请求编号 ',h('code',{'data-i18n-ignore':''},row.requestID)),
      task && h('p',null,'任务编号 ',h('code',{'data-i18n-ignore':''},task.id)),
      result?.platform_task_id && h('p',null,'TitanX 计划 ',h('code',{'data-i18n-ignore':''},String(result.platform_task_id))),
      h('div',{class:'ta-row'},
        !row.sending && !row.rejected && h('button',{type:'button',onClick:refresh,disabled:row.checking},
          task ? '刷新状态' : '查询原回执'),
        result?.personal && result.platform_task_id && h('button',{type:'button',onClick:logs},'查看本次计划日志'))));
}

export function createStationResults(byId:(id:string)=>HTMLElement, request:ReturnType<typeof createClient>['request'],
    visible:()=>boolean, states:Record<string,string>, refresh:(row:BoardRun)=>void) {
  const rowsHost = byId('team-batch-boards'), resultHost = byId('team-batch-result');
  let selected:BoardRun | undefined;
  const logs = personalLogs(byId('team-batch-logs'),{
    visible:() => !!selected && visible(), states,
    read:(fields,signal) => {
      const {key,serial,connection_id} = selected!.board;
      return request('/api/team-test-cases?' + new URLSearchParams({key,serial,connection_id,view:'personal-logs',...fields}),
        undefined,{signal});
    },
  });
  function clear() {
    selected = undefined;
    logs.reset();
    render(null,rowsHost);
    render(null,resultHost);
  }
  function draw(batch?:Batch) {
    if (!batch || !visible()) return;
    const {rows,current} = batch;
    if (selected !== current) logs.reset();
    selected = current;
    render(h(Fragment,null,
      h('h3',{'data-i18n-ignore':''},batch.name),
      h('p',{class:'case-meta'},h('code',{'data-i18n-ignore':''},batch.code), '按板查看进度与结果'),
      h('ul',{class:'case-list'},rows.map(row => h('li',{key:row.board.serial},
        h('button',{type:'button','aria-current':current === row ? 'true' : undefined,onClick:()=>{
          batch.current = row;
          draw(batch);
          resultHost.parentElement?.scrollTo({top:0});
          if (window.matchMedia('(max-width: 800px)').matches) resultHost.scrollIntoView({block:'nearest'});
        }},
          h('span',{class:'ta-state'},
            h('strong',{'data-i18n-ignore':''},row.board.label || row.board.key),
            h('span',{'data-state':row.rejected ? 'failed' : row.task?.state},status(row))),
          h('small',null,h('code',{'data-i18n-ignore':''},row.board.serial),
            row.task && (row.task.result?.completed_rounds ?? 0) + ' / ' + batch.rounds)))))),
      rowsHost);
    render(h(BoardResult,{row:current,rounds:batch.rounds,refresh:()=>refresh(current),logs:()=>{
      const plan = current.task?.result?.platform_task_id;
      if (plan && current.task && selected === current) logs.show(plan,current.task.id);
    }}),resultHost);
  }
  return {clear,draw};
}
