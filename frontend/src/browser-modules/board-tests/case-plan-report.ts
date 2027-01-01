import {imageReceipt} from './case-components';
import {createInitialUser} from './initial-user';
import {active,stateLabel,taskError,type createClient} from '../tasks/client';
import {channelName,isPlanImage,pendingSteps,cleanupText,checkedTask,conditionText,temporaryLabel,desktopEvidence,routeText,stepName,type Dispatch,type Plan,type Report,type Run} from './case-plan-model';
import {matchesPinyin,pinyinLabel,pinyinStep} from './pinyin';
import type {Task} from '../tasks/model';
import type {BoardTask} from './run-model';
import type {ReplayAgent} from './visual-panel';

const {h,render,Fragment} = window.preact;
interface Options {
  host:HTMLElement;
  visible():boolean;
  request:ReturnType<typeof createClient>['request'];
  use(plan:Plan):void;
  receipt(task:BoardTask, focus?:number):void;
  command?(task:BoardTask):void;
  flash?(task:Task):void;
  replay?:ReplayAgent;
}
function clock(t:number) { return new Date(t).toLocaleTimeString([], {hour12:false}); }
function flashResult(value?:string) {
  const states:Record<string,string>={completed:'完成',verified:'已通过',unknown:'待核实',partial:'部分写入',
    skipped:'已跳过','not-requested':'未请求','not-started':'未开始','not-completed':'未完成','not-applicable':'不适用',
    'unknown-or-partial':'可能部分写入','reset-command-acknowledged':'已收到复位应答',observed:'已确认启动'};
  return value ? (states[value]||value) : '待核实';
}
function status(row:Run) {
  const task=row.summary || row.task;
  if (row.rejected) return '未受理';
  if (!task) return row.error ? '待核实' : row.task_id ? '已受理' : '提交中';
  return active(task) && task.cancel_requested ? '正在停止' : stateLabel(task.state);
}
function stepCount(task?:BoardTask) {
  const p=task?.progress;
  return p?.total ? ' '+(p.done ?? 0)+' / '+p.total : '';
}
function evidence(a:Dispatch) {
  if (a.reason==='transport-unavailable') return '通路不可用 · 命令未下发';
  if (a.status==='unknown') return '结果未确认';
  if (a.status==='not-issued') return '未下发' + (a.http_status ? ' · HTTP '+a.http_status : '');
  if (a.status==='submitting') return '正在提交';
  return [stateLabel(a.status),a.exit_code!=null && '退出码 '+a.exit_code,a.matched!=null &&
    (a.matched ? '已匹配预期' : '与预期不符')].filter(Boolean).join(' · ');
}

// Load a full receipt only for the selected board. One small history page
// covers the other boards without polling every task separately.
export function createPlanReport({host,visible,request,use,receipt,command,flash,replay}:Options) {
  let rows:Run[]=[];
  let selected:Run;
  let generation=0, timer=0, overviewTimer=0;
  let reading:AbortController | undefined, overview:AbortController | undefined;
  const firstUser=createInitialUser(request,paint,visible);
  let note='';
  const valid=(gen:number)=>gen===generation && visible();

  function stop() {
    firstUser.stop();
    generation++;
    window.clearTimeout(timer);
    window.clearTimeout(overviewTimer);
    overview?.abort();
    overview=undefined;
    reading?.abort();
    reading=undefined;
    note='';
  }
  function show(group:Run[],row=group[0]) {
    stop();
    rows=group;
    selected=row;
    selected.summary=undefined;
    paint();
    void refresh();
    void summaries();
  }
  async function summaries() {
    if (overview || !visible()) return;
    window.clearTimeout(overviewTimer);
    const others=rows.filter(r=>r!==selected && !r.rejected && (!(r.summary||r.task) || active((r.summary||r.task)!)));
    if (!others.length) return;
    const gen=generation;
    const controller=overview=new AbortController();
    try {
      const {tasks}=await request<{tasks:BoardTask[]}>('/api/tasks?history=cases&summary=1&limit=50',undefined,{signal:controller.signal});
      if (!valid(gen)) return;
      for (const row of others) {
        const match=tasks.find(t=>checkedTask(row,t));
        if (match) {
          row.summary=match;
          row.task_id=match.id;
        }
      }
      paint();
    } catch { /* Each board can still be opened by the original request. */ }
    finally {
      if (valid(gen)) {
        overview=undefined;
        overviewTimer=window.setTimeout(summaries,document.hidden ? 30000 : 10000);
      }
    }
  }
  async function refresh() {
    const gen=generation, row=selected;
    if (!valid(gen)||reading||row.rejected) return;
    window.clearTimeout(timer);
    const controller=new AbortController();
    reading=controller;
    try {
      const {task}=await request<{task:BoardTask}>('/api/task?'+new URLSearchParams(
        row.task_id ? {id:row.task_id} : {request_id:row.request_id}),undefined,{signal:controller.signal});
      if (!valid(gen)) return;
      if (!checkedTask(row,task)) throw new Error('任务回执与原板卡、连接或请求不符。');
      row.task=task;
      row.task_id=task.id;
      row.error='';
      void firstUser.load(row);
    } catch (e) {
      if (valid(gen)) row.error='暂未确认结果，请按原请求查询。'+taskError(e).message;
    } finally {
      if (valid(gen)) {
        reading=undefined;
        paint();
        if (!row.error && row.task && active(row.task)) timer=window.setTimeout(refresh,document.hidden ? 15000 : 2500);
      }
    }
  }
  async function cancel(row:Run) {
    if (row.cancelling || !row.task || !active(row.task) || row.task.cancel_requested ||
        !window.confirm('停止此板后续步骤？当前已受理的操作将等到结束，不回滚已发生的写入。'+
          (row.task.result?.case_plan?.steps.some(s=>s.temporary_upload)?'如已准备临时文件，确认测试停止后仍会尝试一次清理。':''))) return;
    const gen=generation;
    row.cancelling=true;
    paint();
    try { await request('/api/task-cancel',{id:row.task.id}); }
    catch(e) { if (valid(gen)) note='停止请求未确认，请查看原任务。'+taskError(e).message; }
    finally {
      row.cancelling=false;
      if (valid(gen)) {paint();void refresh();}
    }
  }
  async function child(a:Dispatch,info:Report) {
    const gen=generation;
    if (!a.task_id) return;
    try {
      const result=await request<{task:BoardTask & Task & {flash?:{request_serial?:string}};plan_url?:string}>('/api/task?'+new URLSearchParams({id:a.task_id}));
      if (!valid(gen)) return;
      const t=result.task;
      const serial=selected.board.serial;
      if (t?.id!==a.task_id || !a.request_id || t.request_id!==a.request_id)
        throw new Error('无法确认子任务的原请求。');
      if (a.channel==='flash' || a.channel==='flash-preview') {
        const ref=t.flash_targets?.[0],generation=a.channel==='flash' ? info.target_generation : info.original_generation;
        if (t.kind!==a.channel || t.flash?.request_serial!==serial || !ref || t.flash_targets?.length!==1 ||
            ref.target_id!==info.target_id || !generation || (ref.generation||ref.target_generation)!==generation)
          throw new Error('无法确认刷机记录的板号、USB 目标或代次。');
        if (flash) {flash(t);return;}
      } else if (t.board_targets?.length!==1 || t.board_targets[0]!==serial || t.targets?.length!==1 ||
          t.targets[0].connection_id!==selected.board.connection_id) throw new Error('无法确认子任务的原板卡和连接。');
      if (info.team_batch && info.task_case_id) {
        const matches=t.result?.cases?.filter(m=>m.task_case_id===info.task_case_id);
        if (t.kind!=='team-plan' || a.task_case_id!==info.task_case_id || matches?.length!==1 ||
            matches[0].case_code!==info.case_code || String(matches[0].case_id)!==info.case_id ||
            t.result?.platform_task_id!==a.platform_task_id) throw new Error('批次回执与原用例不匹配。');
      }
      if (['board-test','team-plan'].includes(t.kind)) receipt({...t,plan_url:result.plan_url || t.plan_url},info.task_case_id);
      else if (t.kind.endsWith('-command') && command) command(t);
      else {
        const data=t.result as Record<string,unknown>|undefined;
        const plan=data?.plan as {writes?:unknown[]}|undefined;
        note=[channelName(a.channel),stateLabel(t.state),t.error,plan?.writes && '写入范围 '+plan.writes.length+' 项',
          data?.write_result && '写入 '+data.write_result,data?.verify_result && '校验 '+data.verify_result,
          '原任务 '+t.id].filter(Boolean).join(' · ');
        paint();
      }
    } catch(e) { if (valid(gen)) {note=taskError(e).message;paint();} }
  }
  function attempt(a:Dispatch,info:Report) {
    return h('li',{key:a.request_id || a.run_id},
      h('time',null,clock(a.started)),
      h('div',null,
        h('strong',null,a.purpose==='os' ? '系统检查 · ' : a.command_index ? '命令 '+a.command_index+' · ' : '',
          a.switched_from && channelName(a.switched_from)+' → ',channelName(a.channel),a.retry && ' · 重试'),
        h('span',{class:a.reason || a.switched_from ? 'plan-warn' : ''},'　',evidence(a)),
        h('small',null,a.finished && ((a.finished-a.started)/1000).toFixed(1)+' 秒 · ',
          a.platform_task_id && 'TitanX #'+a.platform_task_id+' · ',a.task_case_id && '用例记录 #'+a.task_case_id+' · ',a.task_id || a.run_id || a.request_id),
        a.reservation_id && h('small',null,'预约 ',a.reservation_id,' · 第 ',a.lease_generation,' 代 · 启动 ',a.boot_id)),
      a.task_id && h('button',{type:'button',onClick:()=>child(a,info)},'原回执'),
      a.run_id && replay && h('button',{type:'button',onClick:()=>replay.openArchive(a.run_id!)},'AI 回放'));
  }
  function paint(){
    if (!visible()) return;
    const row=selected, task=row.task, plan=task?.result?.case_plan, report=task?.result?.report||[], p=task?.progress;
    const expanded=task?.result?.expanded_steps;
    const initial=report.some(item=>item.initial_user_run_id || item.stage==='team-setup');
    const reference=h('p',{class:'log-note'},'原请求 ',h('code',null,row.request_id),'　',row.task_id && '任务 '+row.task_id);
    const bound=plan?.steps.some(s=>s.temporary_upload || s.initial_user_run_id);
    const remaining=!bound && !plan?.team_batches && !expanded && task?.state==='cancelled' && !active(task) && task.outcome==='observed' && !!plan &&
      !!p?.done && p.done<plan.steps.length && !plan.steps.slice(0,p.done+1).some(s=>s.after_flash) && report.slice(0,p.done).length===p.done &&
      report.slice(0,p.done).every(item=>item.state==='completed') && report.slice(p.done).every(item=>!item.attempts?.length);
    render(h(Fragment,null,
      h('aside',{class:'case-side'},
        h('div',{class:'case-title'},h('strong',null,'执行板卡 · '+rows.length),
          h('button',{type:'button',onClick:()=>{void refresh();void summaries();},disabled:!!reading || row.rejected},'刷新')),
        rows.map(r=>h('button',{key:r.request_id,type:'button',class:'plan-item','aria-pressed':r===row,
          onClick:()=>show(rows,r)},h('strong',null,r.board.label || r.board.key),
          h('small',null,status(r),stepCount(r.summary || r.task),' · ',r.board.serial)))),
      h('section',{class:'case-work'},
        h('div',{class:'case-title'},h('h3',{'data-i18n-ignore':''},plan?.name || '测试计划'),
          remaining && plan && h('button',{type:'button',onClick:()=>use({...plan,steps:pendingSteps(plan.steps,p.done!)})},
            plan.steps[0]?.image_task_id ? '保留镜像核对，复制未执行步骤' : '只复制未执行步骤'),
          !bound && plan && h('button',{type:'button',onClick:()=>use(plan)},'复制为新计划')),
        h('div',{class:'case-meta'},status(row),task?.state==='completed'?' · ':' · 已完成 ',String(p?.done ?? 0),' / ',String(p?.total ?? plan?.steps.length ?? '—'),
          p?.degraded && h('strong',{class:'plan-warn'},'发生重试或换路'),
          task && active(task) && h('button',{type:'button',disabled:row.cancelling||task.cancel_requested,onClick:()=>cancel(row)},'停止后续步骤')),
        initial ? h('details',{class:'log-note'},h('summary',null,'查看计划编号'),reference) : reference,
        (row.error || task?.error) && h('p',{role:'alert'},row.error || task?.error),
        task?.state==='cancelled' && plan?.steps.some(s=>s.after_flash) && h('p',{class:'plan-warn'},
          '复制整份计划会保留刷机步骤。请先核对原任务和启动盘，已刷好可选“当前系统”重新选测。'),
        task?.outcome==='unknown' && h('p',{class:'plan-warn'},'操作结果尚未确认。请核对下方原回执，避免重复执行。'),
        note && h('p',{role:'status'},note),
        firstUser.card(row),
        report.some(item=>item.initial_user_run_id) && h('p',{class:'log-note'},'沿用本板首用户。请在本组最后一个图形步骤的原运行中核对退出结果。'),
        (expanded || plan?.steps)?.map((s,i)=>{
          const info=report[i];
          const write=s.after_flash ? report[i-1] : undefined;
          const last=write?.attempts?.[write.attempts.length-1];
          const linked=s.after_flash ? info?.kind==='check' && info.step===i+1 && write?.kind==='flash' && write.step===i &&
            write.state==='completed' && write.write_result==='completed' && last?.channel==='flash' && last.status==='completed' &&
            last.task_id : s.image_task_id;
          const interrupted=info?.state==='running' && task && !active(task);
          return h('details',{key:row.request_id+i,class:'plan-evidence',open:!!info && (info.state!=='completed' ||
            info.dispatch_check || info.attempts?.some(a=>a.retry || a.switched_from) || report.length===1)},
            h('summary',null,h('strong',null,i+1,'. ',info?.name || stepName(s)),
              h('span',{'data-state':interrupted ? 'interrupted' : info?.state},interrupted ? '中断，待核实' :
                info ? stateLabel(info.state) : task && active(task) ? '待执行' : '未执行')),
            info?.platform_created===false && h('p',{class:'plan-warn'},'未创建 TitanX 计划，用例未下发。'),
            info?.temporary_role && h('p',null,temporaryLabel(info.temporary_role),' · ',
              info.temporary_role==='test' ? (info.temporary_stopped?'已确认测试停止':'尚未确认测试停止') :
                info.lease_released?'本步骤预约已归还':'尚未确认本步骤归还'),
            info?.upload_task_id && h('small',null,'原上传任务 ',info.upload_task_id,' · 第 ',info.upload_lease_generation,' 代 · 原请求 ',info.temporary_upload?.request_id),
            info?.mixed_name && h('small',null,info.mixed_name,' · 版本 ',info.mixed_revision,' · 混合用例第 ',info.mixed_step,' 步'),
            h('p',null,routeText(s,info),' · ',conditionText(s,info),info?.os_id && ' · 实测 '+info.os_id),
            info && s.kind==='visual' && (info.desktop_transport || info.desktop_connection?.transport) &&
              h('p',null,desktopEvidence(info.desktop_transport,info.desktop_connection)),
            s.kind==='pc' && info?.exit_code!=null && h('p',null,'上位机退出码 ',info.exit_code),
            s.kind==='visual' && info?.chip && h('p',null,[info.chip,info.device_code,info.release_check].filter(Boolean).join(' · ')),
            pinyinStep(s) && info?.pinyin_input_confirmed!==undefined &&
              h('p',null,pinyinLabel(info.pinyin_input_confirmed===true && info.step===i+1 && info.state==='completed' &&
                matchesPinyin(s,info,info.case_code))),
            info?.login_session && h('p',null,'专用会话 ',info.login_session),
            info && s.kind==='visual' && cleanupText(info) && h('p',null,cleanupText(info)),
            (s.case_id || info?.project) && h('p',null,[s.case_id,info?.case_code || s.case_code,s.case_revision && '版本 '+s.case_revision,
              info?.project && '项目 '+info.project].filter(Boolean).join(' · ')),
            (info?.script_sha256 || s.visual_sha256 || s.catalogue_revision) &&
              h('small',null,'SHA-256 ',info?.script_sha256 || s.visual_sha256 || s.catalogue_revision),
            s.kind==='check' && (s.image_task_id || s.after_flash) ? isPlanImage(info?.image) && info.image.task_id===linked &&
              (!s.after_flash || info.after_flash===true && write?.image?.sha256===info.image.sha256 &&
                write.firmware?.sha256===info.image.firmware_sha256 && write.target_storage===info.image.system_disk) ?
              h('div',{class:'plan-image'},
                h('strong',{'data-i18n-ignore':''},'关联镜像 · ',info.image.name),
                info.image_version_matched===true && h('small',null,'版本核对通过'),
                info.image_disk_matched===true && h('small',null,'启动盘类型一致'),
                imageReceipt(info.image)) :
              info && h('p',{class:'plan-warn'},'未能确认原步骤关联的镜像记录') :
              [info?.image,info?.firmware].map((file,k)=>file &&
                h('p',{key:k},k?'固件 ':'系统 ',file.name,' · SHA-256 ',file.sha256)),
            info?.dispatch_check==='directory-retrying' && !interrupted &&
              h('p',{class:'plan-warn'},'设备目录暂不可读，正在重新核对'),
            info?.dispatch_check==='directory-recovered' &&
              h('p',null,'设备目录已恢复，板卡和授权核对通过'),
            !!info?.directory_retries && h('small',null,'目录复查 ',info.directory_retries,' 次'),
            info?.message && h('p',null,info.message),
            (info?.ec_state || info?.ec_result) && h('p',null,'EC 回执 · ',flashResult(info.ec_result)),
            info?.release_pending && h('p',{class:'plan-warn'},'板卡归还未确认'),
            info?.target_generation && h('p',null,'USB 代次 ',info.original_generation!==info.target_generation && info.original_generation && info.original_generation+' → ',info.target_generation,' · 写入 ',flashResult(info.write_result),' · 校验 ',flashResult(info.verify_result),
              info.boot_result && ' · '+flashResult(info.boot_result)),
            [info?.component_results?.nor,info?.component_results?.system].map((item,index)=>item &&
              h('p',{key:index},index?'系统盘':'NOR 固件',' · 写入 ',flashResult(item.write_result),
                item.verify_result && ' · 校验 '+flashResult(item.verify_result))),
            info?.team_batch && h('p',null,'第 '+info.team_batch+' 批 · 第 '+info.batch_index+' 项 · ',info.device_code,
              info.job_id && ' · 作业 '+info.job_id),
            info?.total_rounds && h('p',null,'通过 ',info.completed_rounds ?? '待确认',' / ',info.total_rounds,' 轮'),
            h('ol',{class:'plan-attempts'},info?.attempts?.map(a=>attempt(a,info))));
        }))),host);
  }
  return {show,stop};
}
