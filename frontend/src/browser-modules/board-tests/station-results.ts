import {active,stateLabel,type createClient} from '../tasks/client';
import {phaseLabel} from '../tasks/presentation';
import {roundStates} from './run-model';
import {PlanDetails} from './team-catalogue';
import {ReceiptRoute} from './execution-route';
import {personalLogs} from './personal-logs';
import type {Batch,BoardRun} from './station-runs';
import {SerialSteps} from '../tasks/serial-steps';
import {createRoundInspector} from './round-inspector';

const {h,Fragment,render} = window.preact;
function status(row:BoardRun) {
  if (row.sending) return '正在提交…';
  if (row.rejected) return '未下发';
  if (!row.task || row.task.flash?.recovery_required) return '待核实';
  return stateLabel(row.task.state);
}

function BoardResult({row,batch,refresh,logs}:{
  row:BoardRun; batch:Batch; refresh():void; logs():void;
}) {
  const {task,board} = row;
  const result = task?.result;
  const receipt = result?.serial_receipt;
  const steps = receipt?.local_case?.steps;
  const failed = result?.first_issue;
  return h(Fragment,null,
    h('div',{class:'case-title'},
      h('h3',{'data-i18n-ignore':''},board.label || board.key),
      h('strong',{'data-state':row.rejected ? 'failed' : task?.state},status(row))),
    h('div',{class:'case-meta','data-i18n-ignore':''},batch.serialCase ?
      [board.by_path,board.connection_id,'v' + batch.serialCase.revision].join(' · ') :
      ['SN ' + board.serial,result?.platform_device].filter(Boolean).join(' · ')),
    task && h(ReceiptRoute,{task}),
    h('div',{class:'team-batch-info'},
      task && !batch.serialCase && h('strong',null,'通过轮数 ',(result?.completed_rounds ?? 0) + ' / ' + batch.rounds),
      result?.in_flight && h('p',null,'正在执行第 ' + result.in_flight + ' 轮'),
      task?.progress?.phase && active(task) && h('p',null,phaseLabel(task.progress.phase)),
      task?.flash?.recovery_required && h('p',{role:'alert'},batch.serialCase ?
        '请先从原串口确认执行是否结束，再处理任务恢复。' : batch.boardCase ?
        '请从单板用例库核实原任务是否结束，再释放板卡。' : '先在 TitanX 核对原计划及板端操作是否结束，再解除复测限制。'),
      row.message && h('p',{role:'alert'},row.message),
      task?.error && h('p',{role:'alert'},task.error),
      failed && h('p',{role:'alert'},'第 ' + failed.round + ' 轮 · ' + (failed.reason || roundStates[failed.status] || failed.status)),
      !row.sending && !task && !row.rejected && h('p',null,'原提交结果待核对，请勿重复下发。'),
      h('p',null,'请求编号 ',h('code',{'data-i18n-ignore':''},row.requestID)),
      task && h('p',null,'任务编号 ',h('code',{'data-i18n-ignore':''},task.id)),
      result?.platform_task_id && h('p',null,'TitanX 计划 ',h('code',{'data-i18n-ignore':''},String(result.platform_task_id))),
      task?.plan_url && h(PlanDetails,{url:task.plan_url,plan:result?.platform_task_id}),
      h('div',{class:'ta-row'},
        !row.sending && !row.rejected && h('button',{type:'button',onClick:refresh,disabled:row.checking},
          task ? '刷新状态' : '查询原回执'),
        result?.personal && result.platform_task_id && h('button',{type:'button',onClick:logs},'查看本次计划日志')),
      steps && h(SerialSteps,{steps,unconfirmed:receipt?.state === 'unconfirmed' || !task || !active(task)})));
}

export function createStationResults(byId:(id:string)=>HTMLElement, request:ReturnType<typeof createClient>['request'],
    visible:()=>boolean, states:Record<string,string>, refresh:(row:BoardRun)=>void, fetch:typeof window.fetch,
    copyText?: (text:string,silent:boolean)=>unknown) {
  const rowsHost = byId('team-batch-boards'), resultHost = byId('team-batch-result');
  const detail = byId('batch-tests-local'), jump = byId('batch-tests-jump');
  let selected:BoardRun | undefined;
  const scope = () => {
    const {key,serial,connection_id} = selected!.board;
    return {key,serial,connection_id};
  };
  const inspector = createRoundInspector({prefix:'batch-tests-',byId,fetch,scope,states,
    visible:() => !!selected && visible() && !detail.hidden,
    artifactURL:id => '/api/artifact-download?' + new URLSearchParams({id,key:scope().key,serial:scope().serial}),
    copyText,copied:()=>{ byId('batch-tests-log-note').textContent = '已复制串口日志'; }});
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
    inspector.clear();
    detail.hidden = true;
    render(null,jump);
    render(null,rowsHost);
    render(null,resultHost);
  }
  function draw(batch?:Batch, focus?:number) {
    if (!batch || !visible()) return;
    const {rows,current} = batch;
    if (selected !== current) {
      logs.reset();
      inspector.clear();
    }
    selected = current;
    const result = current.task?.result;
    const team = batch.code && result?.source === 'titanx' && (result.first_issue || result.recent_rounds?.length || result.cases?.length);
    detail.hidden = !current.task || !(batch.boardCase || team);
    if (current.task && !detail.hidden) {
      inspector.render(current.task,focus);
      render(batch.boardCase && result?.report_artifact_id && (result.completed_rounds || 0) > 20 ?
        h('form',{key:current.task.id,onSubmit:(e:import('preact').TargetedSubmitEvent<HTMLFormElement>)=>{
          e.preventDefault();
          if (selected === current) void inspector.jump(Number(new FormData(e.currentTarget).get('round')));
        }},h('label',{class:'ft-field'},'轮次',h('input',{name:'round',type:'number',min:1,required:true})),
        h('button',{type:'submit'},'查看')) : null,jump);
    }
    render(h(Fragment,null,
      h('h3',{'data-i18n-ignore':''},batch.name),
      h('p',{class:'case-meta'},h('code',{'data-i18n-ignore':''},batch.code),batch.serialCase ? '按接口查看进度与结果' : '按板查看进度与结果'),
      h('ul',{class:'case-list'},rows.map(row => h('li',{key:row.board.connection_id},
        h('button',{type:'button','aria-current':current === row ? 'true' : undefined,onClick:()=>{
          batch.current = row;
          draw(batch);
          resultHost.parentElement?.scrollTo({top:0});
          if (window.matchMedia('(max-width: 800px)').matches) resultHost.scrollIntoView({block:'nearest'});
        }},
          h('span',{class:'ta-state'},
            h('strong',{'data-i18n-ignore':''},row.board.label || row.board.key),
            h('span',{'data-state':row.rejected ? 'failed' : row.task?.state},status(row))),
          h('small',null,h('code',{'data-i18n-ignore':''},row.board.serial || row.board.by_path),
            row.task && !batch.serialCase && (row.task.result?.completed_rounds ?? 0) + ' / ' + batch.rounds)))))),
      rowsHost);
    render(h(BoardResult,{row:current,batch,refresh:()=>refresh(current),logs:()=>{
      const plan = current.task?.result?.platform_task_id;
      if (plan && current.task && selected === current) logs.show(plan,current.task.id);
    }}),resultHost);
  }
  return {clear,draw};
}
