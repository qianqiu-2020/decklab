import {icon} from './case-components';
import {requestID,type Target} from './station-runs';
import {taskError,type createClient} from '../tasks/client';
import {channelName,conditionText,handoffText,validHandoff,localStep,readPlan,routeText,routes,sameBoard,stageName,stepChannels,stepName,usbDesktopStage,
  type Channel,type Image,type Plan,type Preview,type Run,type Step,type Summary} from './case-plan-model';
import type {Case} from './local-definition';
import type {BoardTask} from './run-model';
import {createPlanReport} from './case-plan-report';
import type {ReplayAgent} from './visual-panel';

const {h,Fragment,render}=window.preact;
type Request=ReturnType<typeof createClient>['request'];
interface Options {
  byId(id:string):HTMLElement;
  request:Request;
  boards():Target[];
  scope():string;
  visible(page:'plan'|'report'):boolean;
  page(name:'plan'|'report'|'cases'|'records'):void;
  receipt(task:BoardTask):void;
  command?(task:BoardTask):void;
  flash?(task:import('../tasks/model').Task):void;
  replay?:ReplayAgent;
}
interface Check {board:Target; preview?:Preview; error?:string}
type Panel='add'|'json'|'review'|'policy'|'';
interface Graphical {id:string; title:string; session:string; camera_test_card?:boolean}
interface Catalog {cases:Graphical[]; revision:string}

function identity({key,serial,connection_id}:Target) {return {key,serial,connection_id};}
function blank():Plan {return {name:'新建测试计划',steps:[]};}
function routeChoices() {
  const pairs=routes.flatMap(first=>routes.filter(x=>x!==first).map(second=>[first,second]));
  const ordered=pairs.map(pair=>pair.concat(routes.filter(x=>!pair.includes(x))));
  return [...ordered,...pairs,...routes.map(channel=>[channel])];
}
function editable(s:Step) { return s.kind==='shell' || s.kind==='check' || !!s.systems?.length; }
function label(s:Step) { return [s.case_id,s.case_code,s.case_revision && 'v'+s.case_revision,s.project,s.stage && stageName(s.stage),
  s.artifact_id && s.artifact_id.slice(0,10),s.firmware_artifact_id && '含配套固件'].filter(Boolean).join(' · '); }

export function createPlans(o:Options) {
  const request=o.request;
  const host=o.byId('case-plan-editor');
  const report=createPlanReport({...o,host:o.byId('case-plan-report'),visible:()=>o.visible('report'),use:load});
  let plan=blank(), saved:Plan[]=[], scope='', selected:Target[]=[];
  let reviews:Check[]=[], latest:Run[]=[];
  let editing=-1, panel:Panel='', message='', json='', pending=false, confirmed=false, dirty=false;
  let generation=0, editorKey=0;
  let cases:Case[]=[], visual:Catalog|undefined, images:Image[]=[];
  const titles=new Map<string,string>();
  const title=(s:Step)=>titles.get(s.case_id || s.artifact_id || '') || stepName(s);
  function storeKey() {return 'decklab.case-plans.v1.'+scope;}
  function init() {
    const next=o.scope();
    if (scope===next) return;
    scope=next;
    plan=blank();dirty=false;latest=[];reviews=[];saved=[];selected=[];titles.clear();editorKey++;
    cases=[];visual=undefined;images=[];message='';panel='';editing=-1;
    try {
      const entries:unknown[]=JSON.parse(localStorage.getItem(storeKey()) || '[]');
      saved=entries.map(readPlan);
      if (saved.length) plan=structuredClone(saved[0]);
      // Only board, request and task identifiers survive a tab refresh.
      const rows:Run[]=JSON.parse(sessionStorage.getItem(storeKey()+'.requests') || '[]');
      latest=rows.filter(row=>row.request_id && row.board?.serial && (scope==='*'||row.board.serial===scope));
    } catch {message='浏览器无法读取草稿，可从执行记录复制计划。';}
    if (scope!=='*') selected=o.boards();
  }
  function persistRuns() {
    try {
      sessionStorage.setItem(storeKey()+'.requests',JSON.stringify(latest.filter(r=>!r.rejected)
        .map(({board,request_id,task_id})=>({board:identity(board),request_id,task_id}))));
    } catch { /* The original tasks remain in execution history. */ }
  }
  function invalidate() { reviews=[]; confirmed=false; message=''; }
  function change() { invalidate();dirty=true; }
  function show() {
    init();
    o.page('plan');
    if (!o.visible('plan')) return;
    selected=selected.filter(board=>o.boards().some(candidate=>sameBoard(board,candidate)));
    if (scope!=='*') selected=o.boards();
    paint();
  }
  function load(p:Plan) {
    init();
    if (pending || dirty && !window.confirm('替换当前未保存的计划？')) return;
    try {
      plan=structuredClone(readPlan(p));
      editorKey++;editing=-1;panel='';dirty=false;invalidate();show();
    } catch(e) {message=taskError(e).message;paint();}
  }
  function save() {
    try {
      const next=readPlan(JSON.parse(JSON.stringify(plan)));
      if (!next.steps.length) throw new Error('请先添加步骤。');
      const list=[next,...saved.filter(p=>p.name!==next.name)];
      localStorage.setItem(storeKey(),JSON.stringify(list));
      saved=list;dirty=false;message='草稿已保存在当前浏览器，同名草稿将更新。';
    } catch(e) {message=taskError(e).message;}
    paint();
  }
  function removeDraft() {
    if (pending || !saved.some(p=>p.name===plan.name) ||
        !window.confirm('删除当前浏览器中的「'+plan.name+'」草稿？编辑区内容和以往执行记录会保留。')) return;
    try {
      const next=saved.filter(p=>p.name!==plan.name);
      localStorage.setItem(storeKey(),JSON.stringify(next));
      saved=next; dirty=true; message='草稿已删除，当前内容仍可编辑。';
    } catch(e) {message=taskError(e).message;}
    paint();
  }
  // Preview just the requested case. Never append it to an existing plan
  // (which may include writes) or start without a separate confirmation.
  function debug(step:Step,name:string,boards:Target[]) {
    init();
    if (pending || dirty && !window.confirm('替换当前未保存的计划？')) return;
    const next=readPlan({name:Array.from(name).slice(0,80).join(''),steps:[{...step}]});
    selected=boards;
    titles.set(step.case_id || '',name);
    plan=next;
    editorKey++;editing=-1;panel='';dirty=false;invalidate();show();
    if (selected.length && o.visible('plan')) void review();
  }
  function add(step:Step,name?:string) {
    init();
    if (pending) return;
    if (plan.steps.length>=32) {message='一个计划最多 32 步。';show();return;}
    if (name) titles.set(step.case_id || step.artifact_id || '',name);
    plan.steps.push({...step});editing=plan.steps.length-1;panel='';change();show();
    host.querySelector('.plan-step-config')?.scrollIntoView?.({block:'nearest'});
  }
  function move(index:number,by:number) {
    const [step]=plan.steps.splice(index,1);
    if (by) plan.steps.splice(index+by,0,step);
    editing=-1;panel='';change();paint();
  }
  function latestRuns() { if (latest.length){o.page('report');report.show(latest);} }
  function inspect(task:BoardTask) {
    const serial=task.board_targets?.[0] || '', link=task.targets?.[0]?.connection_id || '';
    const board=o.boards().find(b=>b.serial===serial) || {key:serial,serial,connection_id:link};
    if (!serial || !task.request_id || !link || o.scope()!=='*' && o.scope()!==serial) return;
    o.page('report');
    report.show([{board:{...board,connection_id:link},request_id:task.request_id,task_id:task.id}]);
  }
  function hide() {
    report.stop();
    generation++;
    pending=false;
    if (panel==='review'){panel='';invalidate();}
  }
  function togglePanel(value:Panel) {
    editing=-1;panel=panel===value ? '' : value;invalidate();
    if (panel==='json') json=JSON.stringify(plan,null,2);
    if (panel==='add') void catalogue();
    paint();
  }
  async function catalogue() {
    const gen=generation;
    const valid=()=>gen===generation && o.visible('plan') && panel==='add';
    const board=selected[0] || o.boards()[0];
    cases=[];images=[];visual=undefined;message='正在读取工位用例与已准备的镜像…';
    const [local,desktop,files]=await Promise.allSettled([
      request<{cases:Case[]}>('/api/board-test-cases'),
      request<Catalog>('/api/visual-case-catalog'),
      request<{artifacts:Image[]}>('/api/image-library'+(board ? '?serial='+encodeURIComponent(board.serial) : '')),
    ]);
    if (!valid()) return;
    if (local.status==='fulfilled') cases=local.value.cases || [];
    if (desktop.status==='fulfilled') visual=desktop.value;
    if (files.status==='fulfilled') images=(files.value.artifacts || []).filter(f=>f.state==='ready'&&f.preparation_task?.state==='completed');
    message=[local,desktop,files].map((r,i)=>r.status==='rejected' ? ['本地调试','AI 用例','镜像库'][i]+' · '+taskError(r.reason).message : '').filter(Boolean).join('　');
    paint();
  }
  async function review() {
    if (!selected.length || !plan.steps.length || pending) return;
    const unknown=latest.find(row=>!row.rejected && !row.task_id && selected.some(b=>b.serial===row.board.serial));
    if (unknown && !window.confirm('上次提交尚未核实，请先按原请求 '+unknown.request_id+' 查询。已确认旧请求没有未完成的操作，需要提交新计划吗？')) {
      latestRuns();return;
    }
    const gen=++generation;
    invalidate();panel='review';editing=-1;pending=true;
    const batch=selected.map((board):Check=>({board}));
    reviews=batch;
    paint();
    await Promise.all(batch.map(async row=>{
      try {
        const data=await request<Preview>('/api/case-plans',{...identity(row.board),action:'preview',plan});
        if (!sameBoard(data,row.board) || !data.review || data.steps?.length!==plan.steps.length ||
            data.writes_disk!==plan.steps.some(s=>s.kind==='flash')) throw new Error('缺少当前板卡的完整预检结果。');
        plan.steps.forEach((step,i)=>{
          const info=data.steps[i];
          if (step.kind==='pc' && (info.target!=='pc' || info.revision!==step.case_revision || !/^[a-f0-9]{64}$/.test(info.script_sha256 || '')))
            throw new Error('请重新核对预检中的上位机脚本和版本。');
          if (!validHandoff(step,plan.steps[i+1],info.session_handoff)) throw new Error('第 '+(i+1)+' 步的桌面交接与计划不一致，请核对工位版本。');
          if (step.desktop_transport!==info.desktop_transport) throw new Error('第 '+(i+1)+' 步的桌面通路与计划不一致，请重新预检。');
          if (step.case_code && info.code!==step.case_code || step.kind==='flash' && (
              info.skip_ec!==!!step.skip_ec || info.target_storage!==step.target_storage || info.verify!==step.verify ||
              info.image?.id!==step.artifact_id || (info.firmware?.id || '')!==(step.firmware_artifact_id || ''))) {
            throw new Error('第 '+(i+1)+' 步的用例或写入范围与计划不一致，请重新核对。');
          }
        });
        row.preview=data;
      } catch(e){row.error=taskError(e).message;}
    }));
    if (gen!==generation||!o.visible('plan')) return;
    for (const info of batch.find(r=>r.preview)?.preview?.steps.entries() || []) {
      const [i,item]=info;
      const key=plan.steps[i].case_id || plan.steps[i].artifact_id;
      if (key && (item.title || item.name)) titles.set(key,item.title || item.name!);
    }
    pending=false;paint();
  }
  async function start() {
    if (pending || !reviews.length || !confirmed || reviews.some(r=>!r.preview)) return;
    if (reviews.some(r=>!o.boards().some(b=>sameBoard(b,r.board)))) {
      panel='';invalidate();message='板卡或连接已变化，请重新选择和预检。';paint();return;
    }
    const gen=++generation;
    const rows:Run[]=reviews.map(r=>({board:r.board,request_id:requestID()}));
    latest=rows;pending=true;persistRuns();paint();
    await Promise.all(rows.map(async (row,i)=>{
      const p=reviews[i].preview!;
      try {
        const ack=await request<Target & {request_id:string; task_id:string}>('/api/case-plans',{
          ...identity(row.board),plan,action:'start',review:p.review,request_id:row.request_id,...(p.writes_disk && {confirm_flash:true}),
        });
        if (!sameBoard(ack,row.board)||ack.request_id!==row.request_id||!ack.task_id) throw new Error('响应与原请求不符');
        row.task_id=ack.task_id;
      } catch(e){
        const error=taskError(e);
        row.rejected=!!error.status && error.status>=400 && error.status<500 && error.status!==408;
        row.error=row.rejected ? error.message : '提交回执未确认，将查询原请求。';
      }
    }));
    if (gen!==generation || !o.visible('plan')) return;
    pending=false;persistRuns();invalidate();panel='';latestRuns();
  }
  function entry(button:string,callback:()=>void,disabled=false,style=''){
    return h('button',{type:'button',class:style,disabled:disabled || pending,onClick:callback},button);
  }
  function field(text:string,control:import('preact').ComponentChildren) {
    return h('label',{class:'ft-field'},text,control);
  }
  function chooser(text:string,items:string[][],value:string,choose:(v:string)=>void,empty='选择…'){
    return field(text,h('select',{value,disabled:pending || !items.length,
      onChange:(e:import('preact').TargetedEvent<HTMLSelectElement>)=>{choose(e.currentTarget.value);paint();}},
      empty && h('option',{value:''},empty),items.map(([k,v])=>h('option',{key:k,value:k},v))));
  }
  function adder(){
    return h('div',{class:'plan-step-config'},
      h('div',{class:'case-title'},h('strong',null,'添加步骤'),entry('关闭',()=>togglePanel('add'))),
      h('div',{class:'case-meta'},entry('从用例库选择',()=>o.page('cases')),entry('核对操作系统',()=>add({kind:'check',systems:[],retries:3,wait_seconds:90}))),
      h('div',{class:'plan-fields'},
        chooser('工位脚本与内置用例',cases.map(c=>[c.id,c.name]),'',id=>{
          const item=cases.find(c=>c.id===id);if (item) add(localStep(item),item.name);
        },cases.length ? '选择已保存的用例' : '暂无用例'),
        chooser('DeckLab AI · 远程桌面',(visual?.cases||[]).filter(c=>!c.camera_test_card).map(c=>[c.id,stageName(c.session)+' · '+c.title]),'',id=>{
          const item=visual?.cases.find(c=>c.id===id);
          if (visual && item) add({kind:'visual',case_id:id,stage:item.session,catalogue_revision:visual.revision},item.title);
        },visual?.cases?.length ? '选择定义和桌面阶段' : '暂无定义'),
        chooser('USB 刷写 · 已准备的镜像',images.map(f=>[f.id,f.name]),'',id=>{
          if (id) add({kind:'flash',artifact_id:id,verify:'required'},images.find(f=>f.id===id)?.name);
        },images.length ? '选择系统包' : '请先在镜像库准备镜像')),
      h('small',null,'OTA、初始化和版本检查可以直接引用已有用例。按执行顺序添加命令与 AI 步骤。'));
  }

  function count(text:string,value:number|undefined,max:number,choose:(n:number)=>void,min=0){
    return field(text,h('input',{type:'number',min,max,value:value ?? '',placeholder:'各步不同',disabled:pending,
      onChange:(e:import('preact').TargetedEvent<HTMLInputElement>)=>{
        const n=Math.min(max,Math.max(min,Math.floor(e.currentTarget.valueAsNumber || min)));
        e.currentTarget.value=String(n);choose(n);change();paint();
      }}));
  }
  function policy(steps:Step[],all=false) {
    if (!steps.length) return h('p',{class:'log-note'},'添加可选通路的脚本或系统检查后即可设置。TitanX 脚本、桌面和 USB 刷写保留各自的通路。');
    const common=<T,>(get:(s:Step)=>T)=>{
      const value=get(steps[0]);
      return steps.every(s=>get(s)===value) ? value : undefined;
    };
    const lanes=common(s=>stepChannels(s).join());
    const update=(fields:(s:Step)=>Partial<Step>)=>{steps.forEach(s=>Object.assign(s,fields(s)));change();};
    return h(Fragment,null,
      all && h('p',{class:'log-note'},'在这里调整一项，会同步修改 ',steps.length,' 步的该项设置。也可在各步单独配置。'),
      h('div',{class:'plan-fields'},
        chooser('通路顺序',routeChoices().map((list,i)=>[list.join(),(i===0 ? '自动 · ' : list.length===1 ? '固定 · ' : '')+list.map(channelName).join(' → ')]),
          lanes ?? '',v=>v && update(()=>({channels:v.split(',') as Channel[]})),lanes ? '' : '各步不同'),
        count('全部不可用后重试次数',common(s=>s.retries || (s.wait_seconds ? 1 : 0)),3,
          n=>update(()=>({retries:n,...(!n && {wait_seconds:0})}))),
        count('额外等待总时长（秒）',common(s=>s.wait_seconds || 0),600,
          n=>update(s=>({wait_seconds:n,...(n && !s.retries ? {retries:1} : {})})))),
      h('small',null,'仅在确认命令未发出时重试或换路。命令失败、预期不符或回执不明都会停止此板后续步骤。'));
  }
  function config(i:number,s:Step){
    const shell=(s.kind==='shell'||s.kind==='local') && !!s.case_revision;
    const discs=['mmc','nvme','scsi','usb'].flatMap(t=>[0,1,2,3].map(n=>[t+':'+n,t+':'+n]));
    const fw=images.filter(f=>f.id!==s.artifact_id).map(f=>[f.id,f.name]);
    if (s.firmware_artifact_id && !fw.some(([key])=>key===s.firmware_artifact_id)) fw.push([s.firmware_artifact_id,s.firmware_artifact_id]);
    return h('section',{class:'plan-step-config',key:editorKey+'-'+i},
      h('div',{class:'case-title'},h('strong',null,'第 ',i+1,' 步 · ',title(s)),
        h('div',{class:'case-meta'},entry('复制步骤',()=>{
          plan.steps.splice(i+1,0,structuredClone(s));editing=i+1;change();paint();
        },plan.steps.length>=32),entry('移除',()=>move(i,0)),entry('完成',()=>{editing=-1;paint();}))),
      h('div',{class:'plan-fields'},
        shell && chooser('执行方式',[['shell','按命令选路'],['local','板卡任务 · 支持多轮']],s.kind,v=>{
          s.kind=v as Step['kind'];s.rounds=1;
          if (!s.systems?.length){delete s.channels;delete s.retries;delete s.wait_seconds;}change();
        },''),
        s.kind==='flash' ? h(Fragment,null,
          chooser('目标物理盘',discs,s.target_storage||'',v=>{s.target_storage=v;change();},'请核对磁盘列表后选择'),
          chooser('配套固件',fw,s.firmware_artifact_id || '',v=>{s.firmware_artifact_id=v;change();},'仅使用系统包'),
          chooser('嵌入式控制器（EC）',[['auto','按镜像和板型判断是否更新'],['skip','保留 EC，跳过更新']],
            s.skip_ec?'skip':'auto',v=>{s.skip_ec=v==='skip';change();},''),
          chooser('回读校验',[['required','必须通过'],['if-supported','支持时校验'],['none','关闭']],s.verify||'required',v=>{s.verify=v;change();},'')) :
        field(s.kind==='check' ? '允许的系统 ID（必填）' : '执行前检查系统 ID（可选）',h('input',{
          placeholder:'多个 ID 用空格分隔',value:s.systems?.join(' ')||'',disabled:pending,
          onChange:(e:import('preact').TargetedEvent<HTMLInputElement>)=>{
            s.systems=e.currentTarget.value.toLowerCase().split(/[\s,，]+/).filter(Boolean);
            if (!editable(s)){delete s.channels;delete s.retries;delete s.wait_seconds;}
            change();paint();
          }})),
        s.kind==='titanx' && field('TitanX 项目',h('input',{value:s.project || '',maxLength:80,disabled:pending,placeholder:'沿用平台默认项目',
          onChange:(e:import('preact').TargetedEvent<HTMLInputElement>)=>{s.project=e.currentTarget.value.trim();change();paint();}})),
        (s.kind==='titanx'||s.kind==='local') && count('执行轮数',s.rounds || 1,s.visual_sha256 ? 100 : 1000,n=>s.rounds=n,1),
        s.kind==='visual' && s.stage?.endsWith('desktop') && chooser('桌面阶段',[['desktop','已登录桌面'],['login-desktop','先登录，再进入桌面']],
          s.stage.replace(/^team-/,''),v=>{
            s.stage=(s.stage?.startsWith('team-') ? 'team-' : '')+v;
            if (!usbDesktopStage(s.stage)) delete s.desktop_transport;
            change();
          },''),
        s.kind==='visual' && usbDesktopStage(s.stage) && chooser('桌面通路',[['usb','仅使用已核实的 USB']],s.desktop_transport||'',v=>{
          if (v==='usb') s.desktop_transport=v;
          else delete s.desktop_transport;
          change();
        },'沿用板卡桌面设置')),
      s.kind==='flash' && h('small',{class:'plan-warn'},'整包写入会覆盖目标磁盘。执行时按原接线进入刷机模式，校对 USB、物理盘与写入范围，完成后复位。'),
      s.kind==='shell' && h('small',null,'每条命令独立执行，请把依赖同一 Shell 环境的操作写在同一条命令里。'),
      s.kind==='visual' && h('small',null,'由 DeckLab AI 在板卡远程桌面执行，阶段为',stageName(s.stage),'。',
        s.desktop_transport==='usb' && '仅此步骤通过 USB 连接，无法核实时停止，不改保存的设置。'),
      s.kind==='titanx' && h('small',null,'平台保留原调度、通路与结果回传。项目决定计划归属，板卡由左侧选择。'),
      editable(s) && s.kind!=='check' && s.kind!=='shell' && h('strong',null,'以下设置仅用于操作系统检查'),
      editable(s) && policy([s]));
  }
  function action(s:Step,i:number){
    const order=(label:string,by:number,disabled:boolean)=>h('button',{type:'button',title:label,'aria-label':label+'第 '+(i+1)+' 步',
      disabled:disabled || pending,onClick:()=>move(i,by)},by<0 ? '↑' : '↓');
    return h(Fragment,{key:i},
      h('div',{class:'plan-row'+(editing===i?' selected':'')},
        h('span',{class:'plan-num','data-write':s.kind==='flash'},i+1),
        h('div',null,h('strong',{'data-i18n-ignore':''},title(s)),h('small',null,label(s))),
        h('div',null,routeText(s),editable(s) && h('small',null,s.channels?.length===1 ? '固定通路' : '自动选路',
          !!s.retries && ' · 重试 '+s.retries+' 次', !!s.wait_seconds && ' · 等待 '+s.wait_seconds+' 秒')),
        h('div',null,conditionText(s)),
        h('div',{class:'plan-actions'},order('上移',-1,i===0),order('下移',1,i===plan.steps.length-1),
          entry(editing===i?'收起':'配置',()=>{editing=editing===i?-1:i;panel='';invalidate();paint();}))),
      editing===i && config(i,s));
  }
  function jsonPanel(){
    return h('div',{class:'plan-step-config'},h('strong',null,'与 MCP 共用计划定义'),
      h('small',null,'只复制 plan 内容。板卡、连接和本次执行确认不随计划保存。'),
      h('textarea',{'aria-label':'计划 JSON',value:json,rows:10,spellcheck:false,
        onInput:(e:import('preact').TargetedEvent<HTMLTextAreaElement>)=>json=e.currentTarget.value}),
      h('div',{class:'case-meta'}, entry('全选',()=>host.querySelector('textarea')?.select()),
        entry('导入为草稿',()=>{
          try {load(readPlan(JSON.parse(json)));}catch(e){message=taskError(e).message;paint();}
        }),entry('关闭',()=>togglePanel('json'))));
  }
  function reviewPanel(){
    return h('div',{class:'plan-review'},
      h('h3',null,'核对计划'),h('p',{class:'log-note'},'已保存的用例、镜像和接线在这里核对。板端环境、登录状态和实际通路将在每一步执行时检查。'),
      reviews.map(({board,preview,error})=>h('article',{key:board.serial},
        h('div',{class:'case-title'},h('strong',null,board.label || board.key,' · ',board.serial),
          h('span',{'data-state':preview?'completed':error?'failed':'running'},preview?'可提交':error?'预检失败':'预检中')),
        h('small',null,'连接 ',board.connection_id),
        error && h('p',{role:'alert'},error),
        preview?.steps.map((info,i)=>{
          const s=plan.steps[i];
          return h('div',{class:'plan-reviewed',key:i},
            h('strong',null,i+1,'. ',info.name || info.title || title(s)),
            h('span',null,routeText(s,info),' · ',conditionText(s)),
            info.fixture && h('small',null,'媒体样例 ',info.fixture),
            info.session_handoff && h('small',{class:'plan-warn'},'通过后 · ',handoffText(info.session_handoff)),
            info.session_handoff && !preview.steps[i-1]?.session_handoff && h('small',null,'连续登录开始前须退出已有图形用户会话。'),
            info.code && h('small',null,'用例编号 ',info.code),
            info.project && h('small',null,'所属项目 ',info.project),
            s.kind==='titanx' && s.script_sha256 && h('small',{class:'plan-warn'},'脚本将在上位机运行，可以访问执行器账号的文件。'),
            (s.script_sha256||info.script_sha256||s.visual_sha256||s.catalogue_revision) && h('small',null,'SHA-256 ',s.script_sha256 || info.script_sha256 || s.visual_sha256 || s.catalogue_revision),
            [info.image,info.firmware].map((file,k)=>file && h('small',{key:k},k?'固件 ':'系统 ',file.name,' · SHA-256 ',file.sha256)),
            info.wiring_revision && h('small',null,'接线 ',info.wiring_revision));
        }))));
  }


  function paint() {
    if (!o.visible('plan')) return;
    const boards=o.boards(),writes=plan.steps.filter(s=>s.kind==='flash').length;
    const reviewMode=panel==='review',ready=reviews.length>0 && reviews.every(row=>row.preview);
    const steps=plan.steps.filter(editable);
    render(h(Fragment,null,
      h('aside',{class:'case-side'},
        h('div',{class:'case-title'},h('strong',null,'计划草稿 · ',saved.length),entry('＋ 新建计划',()=>load(blank()))),
        saved.map(p=>h('button',{type:'button',key:p.name,class:'plan-item',disabled:pending,'aria-pressed':p.name===plan.name,onClick:()=>load(p)},
          h('strong',{'data-i18n-ignore':''},p.name),h('small',null,p.steps.length,' 步 · 当前浏览器'))),
        !!saved.length && entry('删除当前草稿',removeDraft,!saved.some(p=>p.name===plan.name)),
        !!latest.length && entry('查看上次提交 · '+latest.length+' 块板',latestRuns),
        h('div',{class:'case-title'},h('strong',null,'执行板卡 · ',selected.length,' / ',boards.length)),
        !boards.length && h('p',{class:'log-note'},'暂无可用的已识别板卡。'),
        boards.map(board=>{
          const checked=selected.some(b=>sameBoard(board,b));
          return h('label',{key:board.connection_id,class:'plan-board'},
            h('input',{type:'checkbox',checked,disabled:pending || scope!=='*',onChange:()=>{
              selected=checked ? selected.filter(b=>!sameBoard(board,b)) : [...selected,board];
              invalidate();if (reviewMode) panel='';paint();
            }}),
            h('div',null,h('strong',{'data-i18n-ignore':''},board.label || board.key),h('small',null,board.serial)));
        }),
        h('small',null,'同一板卡依次执行，多块板卡并行，各自保留结果。')),
      h('section',{class:'case-work'},
        h('div',{class:'plan-scroller'},
          !reviewMode && h(Fragment,null,
            h('div',{class:'case-title'},
              h('input',{'aria-label':'计划名称',class:'plan-name',key:editorKey,value:plan.name,maxLength:80,placeholder:'计划名称',
                onInput:(e:import('preact').TargetedEvent<HTMLInputElement>)=>{plan.name=e.currentTarget.value;change();}}),
              h('div',{class:'case-meta'},entry('通路策略',()=>togglePanel('policy')),entry('＋ 添加步骤',()=>togglePanel('add'),plan.steps.length>=32,'pri'))),
            h('div',{class:'plan-policy'},icon('terminal'),h('div',null,
              h('strong',null,'通路按步骤选择'),
              h('small',null,'独立命令默认 ADB → SSH → 串口。可固定通路，也可在确认未下发时自动换路。'))),
            panel==='add' && adder(),
            panel==='policy' && h('div',{class:'plan-step-config'},h('div',{class:'case-title'},h('strong',null,'统一调整通路'),entry('完成',()=>togglePanel('policy'))),policy(steps,true)),
            panel==='json' && jsonPanel(),
            h('div',{class:'case-title'},h('strong',null,'执行顺序 · ',plan.steps.length,' 步'),
              h('small',null,'用箭头调整顺序')),
            !plan.steps.length ? h('div',{class:'case-empty'},'添加已保存的用例、系统检查或镜像。也可在用例详情中选择「加入计划」。') :
            h('div',{class:'plan-list'},
              h('div',{class:'plan-row plan-head'},h('span',null),h('span',null,'步骤与参数'),h('span',null,'执行通路'),h('span',null,'完成条件'),h('span',null,'顺序与配置')),
              plan.steps.map(action))),
          reviewMode && reviewPanel()),
        h('div',{class:'plan-footer'},
          message && h('div',{role:'status'},message),
          h('div',{class:'case-meta'},h('strong',null,'已选 ',selected.length,' 块板'),
            !!writes && h('strong',{class:'plan-warn'},'每板刷写 ',writes,' 次，将覆盖所选磁盘'),
            reviewMode && ready && h('label',null,h('input',{type:'checkbox',checked:confirmed,disabled:pending,
              onChange:()=>{confirmed=!confirmed;paint();}}),writes?'已核对板卡、物理盘、镜像和覆盖范围，同意写盘':'已核对执行范围和步骤')),
          h('div',{class:'case-meta'},reviewMode ? h(Fragment,null,
            entry('返回编辑',()=>togglePanel('review')),
            entry(pending ? ready?'提交中…':'预检中…' : '开始执行',()=>void start(),!ready || !confirmed,'pri')) :
          h(Fragment,null,entry('计划 JSON',()=>togglePanel('json')),entry('保存草稿',save,!plan.steps.length),
            entry('核对计划',()=>void review(),!plan.steps.length || !selected.length,'pri')))))),host);
  }
  return {show,add,debug,inspect,hide};
}
