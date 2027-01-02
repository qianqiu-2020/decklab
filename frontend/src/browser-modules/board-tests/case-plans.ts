import {selection,layerChoices,layerHint,confirmedSelection,fullGroups,fullSuite} from './release-layers';
import {recentUser,confirmedOrigin} from './initial-user';
import {testUserNotice} from './visual-login';
import {icon,imageReceipt} from './case-components';
import {requestID,type Target} from './station-runs';
import {taskError,type createClient} from '../tasks/client';
import {confirmedGroups,isPlanImage,imageChecks,joinPrevious,channelName,conditionText,handoffText,matchesUpload,temporaryLabel,validHandoff,localStep,readPlan,maxPlanSteps,routeText,routes,sameBoard,sameStep,stageName,stepChannels,stepName,usbDesktopStage,
  type Channel,type Image,type Plan,type Preview,type Run,type Step,type Summary} from './case-plan-model';
import {checkedDownloads,compatibleImage,diskChoices,flashDefaults,needsFlash,preparedImages,verifiedFlash,type SystemSource,type ImagePicker} from './release-image';
import {attachRelease,aging,graphical,desktopSuite,releaseSuites,exclusions,k1Group,hasPinyin,withPinyin,releaseRequest,checkedTemplate,confirmedVisual,
  type ReleaseCatalogue,type ReleaseCheck,type TemplateDraft,type TemplateForm,type TemplateResponse} from './release-template';
import {pinyin,pinyinStep,pinyinUnavailable} from './pinyin';
import type {Details} from './team-catalogue';
import type {Case} from './local-definition';
import type {BoardTask} from './run-model';
import {createPlanReport} from './case-plan-report';
import type {ReplayAgent} from './visual-panel';

const {h,Fragment,render}=window.preact;
type Request=ReturnType<typeof createClient>['request'];
interface Options {
  byId(id:string):HTMLElement;
  openImageStore?:ImagePicker;
  request:Request;
  catalog:Request;
  savedMixed(item:Case):void;
  boards():Target[];
  scope():string;
  visible(page:'plan'|'report'):boolean;
  page(name:'plan'|'report'|'cases'|'records'|'mixed'):void;
  receipt(task:BoardTask, focus?:number):void;
  command?(task:BoardTask):void;
  flash?(task:import('../tasks/model').Task):void;
  replay?:ReplayAgent;
}
interface Check {board:Target; preview?:Preview; error?:string}
type Panel='template'|'add'|'json'|'review'|'policy'|'';
interface Graphical {id:string; title:string; session:string; login_action?:string; camera_test_card?:boolean; team_only?:boolean}
interface Catalog extends ReleaseCatalogue {cases:Graphical[]}

function identity({key,serial,connection_id}:Target) {return {key,serial,connection_id};}
function blank():Plan {return {name:'新建测试计划',steps:[]};}
function routeChoices() {
  const pairs=routes.flatMap(first=>routes.filter(x=>x!==first).map(second=>[first,second]));
  const ordered=pairs.map(pair=>pair.concat(routes.filter(x=>!pair.includes(x))));
  return [...ordered,...pairs,...routes.map(channel=>[channel])];
}
function editable(s:Step) { return !s.image_task_id && !s.after_flash && (s.kind==='shell' || s.kind==='check' || !!s.systems?.length); }
function label(s:Step) { return s.after_flash ? '仅核对上一步刷机结果' : s.image_task_id ? '关联本板刷机记录' : [s.case_id,s.case_code,s.case_revision && 'v'+s.case_revision,s.project,s.stage && stageName(s.stage),
  s.artifact_id && s.artifact_id.slice(0,10),s.firmware_artifact_id && '含配套固件'].filter(Boolean).join(' · '); }

function verifiedExpansion(plan:Plan,data:Preview,library:Case[]) {
  const hasMixed=plan.steps.some(s=>s.kind==='mixed');
  if (!hasMixed && !data.expanded_steps) return plan.steps;
  const invalid=new Error('混合用例预检与保存的版本或顺序不符。');
  if (!hasMixed || !data.expanded_steps) throw invalid;
  const flat=readPlan({name:plan.name,steps:data.expanded_steps}).steps;
  let i=0;
  for (const step of plan.steps) {
    if (step.kind!=='mixed') {
      const actual=flat[i];
      if (data.steps[i]?.mixed_id || !sameStep(step,actual)) throw invalid;
      i++;continue;
    }
    const saved=library.find(c=>c.kind==='mixed' && c.id===step.case_id && c.revision===step.case_revision);
    if (!saved?.steps) throw invalid;
    const version=readPlan({name:saved.name,steps:saved.steps}).steps;
    let n=0,script=false,ai=false;
    while (data.steps[i]?.mixed_id===step.case_id && data.steps[i]?.mixed_step===n+1) {
      const item=flat[i];
      if (!item || !sameStep(item,version[n]) || data.steps[i].mixed_revision!==step.case_revision || item.kind!==data.steps[i].kind) throw invalid;
      if (item.kind==='visual' && !item.stage?.startsWith('team-')) ai=true;
      else if (['shell','pc','local'].includes(item.kind) && item.case_revision) script=true;
      else throw invalid;
      n++;i++;
    }
    if (!ai || !script || n!==version.length) throw invalid;
  }
  if (i!==flat.length) throw invalid;
  return flat;
}

export function createPlans(o:Options) {
  const request=o.request;
  const host=o.byId('case-plan-editor');
  const report=createPlanReport({...o,host:o.byId('case-plan-report'),visible:()=>o.visible('report'),use:load});
  let plan=blank(), saved:Plan[]=[], scope='', selected:Target[]=[];
  let composition:(Pick<Case,'id'|'revision'> & {draft:Plan;dirty:boolean;template?:TemplateDraft})|undefined;
  let reviews:Check[]=[], latest:Run[]=[];
  let editing=-1, panel:Panel='', message='', json='', pending=false, confirmed=false, dirty=false;
  let generation=0, editorKey=0;
  const form:TemplateForm={chip:'',suite:'release',rounds:500,check:'',usb:true};
  let template:TemplateDraft|undefined,checks:ReleaseCheck[]=[];
  let cases:Case[]=[], visual:Catalog|undefined, images:Image[]=[];
  let system:SystemSource='current', writing=flashDefaults(), loadingImages=false;
  let imageHold=false;
  const knownImages=new Map<string,Image>();
  let origin:{board:Target;id?:string;use:boolean}|undefined;
  const testSuite=()=>!!visual?.test_user && (['login','desktop','local-desktop'].includes(form.suite) || desktopSuite(form.suite));
  const templateForm=()=>testSuite() ? {...form,usb:true} : form;
  function eligibleOrigin() {
    return !needsFlash(system) && origin && selected.length===1 && sameBoard(origin.board,selected[0]) &&
      (form.check===pinyin.id || templateForm().usb && (form.suite==='login'||form.suite==='desktop'||desktopSuite(form.suite))) ? origin : undefined;
  }
  const titles=new Map<string,string>();
  const title=(s:Step)=>s.image_task_id ? stepName(s) : titles.get(s.case_id || s.artifact_id || '') || stepName(s);
  function storeKey() {return 'decklab.case-plans.v1.'+scope;}
  function init() {
    const next=o.scope();
    if (scope===next) return;
    scope=next;composition=undefined;checks=[];form.check=form.chip='';template=undefined;
    plan=blank();dirty=false;latest=[];reviews=[];saved=[];selected=[];titles.clear();editorKey++;
    knownImages.clear();cases=[];visual=undefined;images=[];message='';panel='';editing=-1;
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
  function change() { template=undefined;invalidate();dirty=true; }
  function show() {
    init();
    o.page(composition?'mixed':'plan');
    if (!o.visible('plan')) return;
    selected=selected.filter(board=>o.boards().some(candidate=>sameBoard(board,candidate)));
    if (scope!=='*') selected=o.boards();
    paint();
  }
  function load(p:Plan) {
    init();
    if (pending || dirty && !window.confirm('替换当前未保存的计划？')) return;
    try {
      plan=structuredClone(readPlan(p));composition=undefined;template=undefined;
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
    composition=undefined;template=undefined;selected=boards;
    titles.set(step.case_id || '',name);
    plan=next;
    editorKey++;editing=-1;panel='';dirty=false;invalidate();show();
    if (selected.length && o.visible('plan')) void review();
  }
  function compose(item?:Case) {
    init();
    if (pending || composition) return;
    const draft=plan;
    try {
      plan=item ? structuredClone(readPlan({name:item.name,steps:item.steps})) : {name:'新建混合用例',steps:[]};
    } catch(e) {message=taskError(e).message;show();return;}
    composition={id:item?.id||'',revision:item?.revision,draft,dirty,template};
    template=undefined;
    editorKey++;editing=-1;panel='add';dirty=false;invalidate();show();
    void catalogue();
  }
  function restoreDraft() {
    if (!composition) return;
    plan=composition.draft;
    dirty=composition.dirty;
    template=composition.template;
    composition=undefined;
    panel='';editing=-1;editorKey++;invalidate();
  }
  function leaveComposition() {
    if (composition && (pending || dirty && !window.confirm('放弃未保存的混合用例？'))) return false;
    restoreDraft();
    return true;
  }
  async function saveComposition() {
    if (!composition || pending || !o.visible('plan')) return;
    const gen=++generation;
    const {id,revision}=composition;
    const name=plan.name.trim(),steps=structuredClone(plan.steps);
    const valid=()=>gen===generation && o.visible('plan');
    const matches=(item:Case)=>item?.kind==='mixed' && /^mixed-[0-9a-f]{24}$/.test(item.id) &&
      (!id || item.id===id) && item.name===name && item.revision===(revision||0)+1 &&
      item.steps?.length===steps.length && item.steps.every((s,i)=>typeof s!=='string' && sameStep(steps[i],s));
    pending=true;message='保存中…';paint();
    try {
      const path='/api/board-test-cases';
      let item:Case;
      // A new case has a server-generated ID. On a lost response only
      // accept one exact new library entry. Never issue a second write.
      const known=new Set(id ? [] : (await o.catalog<{cases:Case[]}>(path)).cases.map(c=>c.id));
      if (!valid()) return;
      try {
        item=(await o.catalog<{case:Case}>(path,{
          name,target:'mixed',steps,...(id ? {id,revision} : {}),
        })).case;
        if (!matches(item) || known.has(item.id)) throw new Error('保存回执与提交内容不符。');
      } catch(error) {
        const status=taskError(error).status;
        if (!valid() || status && status<500) throw error;
        const found=(await o.catalog<{cases:Case[]}>(path)).cases.filter(c=>!known.has(c.id) && matches(c));
        if (found.length!==1) throw new Error('保存结果尚未确认，未重复提交。');
        item=found[0];
      }
      if (!valid()) return;
      pending=false;restoreDraft();
      titles.set(item.id,item.name);
      o.savedMixed(item);
    } catch(e) {
      if (gen!==generation || !o.visible('plan')) return;
      pending=false;message=taskError(e).message+' 请刷新用例库核对原版本。';paint();
    }
  }
  const limit=()=>composition || plan.steps.some(s=>s.kind==='mixed') ? 32 : maxPlanSteps;
  function add(step:Step,name?:string) {
    init();
    if (pending) return;
    if (composition && !['shell','pc','local','visual'].includes(step.kind) ||
        composition && (step.stage?.startsWith('team-') || step.kind==='local' && !step.case_revision)) {
      message='混合用例仅可选择本机脚本和 AI 步骤。其他操作请加入测试计划。';show();return;
    }
    if (plan.steps[0]?.image_task_id && (step.kind==='flash' || step.kind==='mixed')) {
      message='这份计划已关联刷机记录，请另建计划添加刷写或混合用例。';show();return;
    }
    if (plan.team_batches && step.kind==='mixed') {message='请先拆分批次，再添加混合用例。';show();return;}
    if (plan.steps.length>=(step.kind==='mixed'?32:limit())) {message='最多添加 '+(step.kind==='mixed'?32:limit())+' 步。';show();return;}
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
    restoreDraft();
    report.stop();
    generation++;
    pending=false;
    if (panel==='template') {panel='';resetSource();}
    if (panel==='review'){panel='';invalidate();}
  }
  function togglePanel(value:Panel) {
    editing=-1;panel=panel===value ? '' : value;invalidate();
    if (panel==='json') json=JSON.stringify(plan,null,2);
    if (panel==='add' || panel==='template') void catalogue();
    paint();
  }
  async function catalogue() {
    const gen=++generation, target=panel, release=target==='template';
    const valid=()=>gen===generation && o.visible('plan') && panel===target;
    const board=selected[0] || o.boards()[0];
    if (release) resetSource();
    origin=undefined;cases=[];images=[];visual=undefined;message=release?'正在读取发版清单…':'正在读取工位用例与已准备的镜像…';
    const [local,desktop,files]=await Promise.allSettled([
      release ? Promise.resolve({cases:[] as Case[]}) : request<{cases:Case[]}>('/api/board-test-cases'),
      request<Catalog>('/api/visual-case-catalog'+(release?'?template=debian-release':'')),
      composition || release || plan.steps[0]?.image_task_id ? Promise.resolve({artifacts:[] as Image[]}) : request<{artifacts:Image[]}>('/api/image-library'+(board ? '?serial='+encodeURIComponent(board.serial) : '')),
    ]);
    if (!valid()) return;
    if (local.status==='fulfilled') cases=local.value.cases || [];
    if (desktop.status==='fulfilled') visual=desktop.value;
    if (release) {
      if (board && selected.length===1 && visual?.initial_user_supported===true) {
        const id=await recentUser(request,board).catch(()=>null);
        if (!valid()) return;
        if (id!==undefined) origin={board,id:id||undefined,use:true};
      }
      checks=visual?.release_checks || [];
      const view=selection(visual);
      if (view) {
        const full=fullGroups(visual,'daily',form.chip);
        form.layer=full?'all':'kernel';form.phase='daily';form.suite=full?'daily':'board';
      } else {
        form.layer=undefined;form.phase=undefined;
        if (!releaseSuites(visual).some(([key])=>key===form.suite)) form.suite='check';
      }
      form.check='';
    }
    for (const c of cases) titles.set(c.id,c.name);
    for (const c of visual?.cases||[]) titles.set(c.id,c.title);
    if (files.status==='fulfilled') images=preparedImages(files.value.artifacts || []);
    message=[local,desktop,files].map((r,i)=>r.status==='rejected' ? ['本地调试','AI 用例','镜像库'][i]+' · '+taskError(r.reason).message : '').filter(Boolean).join('　');
    paint();
  }
  async function review() {
    if (!selected.length || !plan.steps.length || pending) return;
    if (template && plan.steps.some(s=>s.after_flash) && (selected.length!==1 || !sameBoard(template,selected[0]))) {
      message='选测板卡或连接已变化，请为当前板卡重新核对镜像和目标盘。';paint();return;
    }
    if (plan.steps[0]?.image_task_id && (selected.length!==1 || template && !sameBoard(template,selected[0]))) {
      message='镜像记录仅适用于原板，请为当前板卡重新生成计划。';paint();return;
    }
    const bound=plan.steps.some(step=>step.initial_user_run_id);
    if (bound && selected.length!==1) {message='首用户仅可在建号的原板上复用。';paint();return;}
    if (selected.length!==1 && plan.steps.some(step=>step.temporary_upload)) {
      message='临时上传与单板、连接和本次启动绑定，请仅选择上传的板卡。';paint();return;
    }
    try {readPlan(plan);} catch(e){message=taskError(e).message;paint();return;}
    const unknown=latest.find(row=>!row.rejected && !row.task_id && selected.some(b=>b.serial===row.board.serial));
    if (unknown && !window.confirm('上次提交尚未核实，请先按原请求 '+unknown.request_id+' 查询。已确认旧请求没有未完成的操作，需要提交新计划吗？')) {
      latestRuns();return;
    }
    const gen=++generation;
    invalidate();panel='review';editing=-1;pending=true;
    const batch=selected.map((board):Check=>({board}));
    reviews=batch;
    paint();
    const pinyinPlan=plan.steps.some(pinyinStep);
    const fresh=bound || pinyinPlan || plan.steps.some(s=>s.stage==='team-login-desktop')
      ? request<Catalog>('/api/visual-case-catalog') : undefined;
    await Promise.all(batch.map(async row=>{
      try {
        const cat=fresh && await fresh;
        if (gen!==generation || !o.visible('plan')) return;
        if (bound && !cat?.initial_user_supported) throw new Error('工位不支持核对首用户，请升级工位后重新预检。');
        if (pinyinPlan && (cat?.pinyin_input_supported!==true || template?.pinyinDevice && !hasPinyin(template,cat)))
          throw new Error(pinyinUnavailable);
        const data=await request<Preview>('/api/case-plans',{...identity(row.board),action:'preview',plan});
        const library=plan.steps.some(step=>step.kind==='mixed') ?
          (await o.catalog<{cases:Case[]}>('/api/board-test-cases')).cases : [];
        const flat=verifiedExpansion(plan,data,library);
        if (!sameBoard(data,row.board) || !data.review || data.steps?.length!==flat.length ||
            data.writes_disk!==plan.steps.some(s=>s.kind==='flash')) throw new Error('缺少当前板卡的完整预检结果。');
        if (!confirmedOrigin(plan,data,cat?.initial_user_supported)) throw new Error('预检没有完整确认本次首用户，请核对原运行。');
        if (!confirmedGroups(plan,data)) throw new Error('预检中的合批步骤、设备或项目不匹配。请核对工位版本和计划。');
        if (!confirmedSelection(template,plan,data)) throw new Error('分层检查的个人设备、运行环境或脚本与草稿不一致，请重新生成。');
        if (!confirmedVisual(template,plan,data,cat)) throw new Error('图形检查的板卡、项目、步骤或会话交接与草稿不一致，请重新生成。');
        flat.forEach((step,i)=>{
          const info=data.steps[i];
          if (info.after_flash!==step.after_flash || step.after_flash && (info.kind!=='check' ||
              !['K1','K3'].includes(info.chip || '') || template && info.chip!==template.chip))
            throw new Error('预检未确认本次刷机后的 Debian 核对步骤，请核对板型和工位版本。');
          if (step.kind==='check' && (step.image_task_id || info.image)) {
            const image=info.image, expected=template?.coverage.image;
            if (i!==0 || !isPlanImage(image) || image.task_id!==step.image_task_id ||
                expected && Object.keys({...image,...expected}).some(k=>image[k as keyof typeof image]!==expected[k as keyof typeof expected]) ||
                flat.some(s=>s.kind==='shell' && s.image_task_id && (s.case_id!==image.case_id || s.case_revision!==image.case_revision)))
              throw new Error('关联镜像或检查内容已变化，请重新生成计划。');
          }
          if (!matchesUpload(flat,i,info)) throw new Error('第 '+(i+1)+' 步的临时文件、脚本或清理范围与计划不一致。');
          if (step.kind==='pc' && (info.target!=='pc' || info.revision!==step.case_revision || !/^[a-f0-9]{64}$/.test(info.script_sha256 || '')))
            throw new Error('请重新核对预检中的上位机脚本和版本。');
          if (step.kind==='titanx' && (step.script_sha256 || info.target==='pc') && (
              info.kind!=='titanx' || info.target!=='pc' || info.execution_mode!=='script' || info.case_id!==step.case_id ||
              step.project && info.project!==step.project || info.effective!==undefined && info.effective!==true ||
              !/^[a-f0-9]{64}$/.test(step.script_sha256 || '') || info.script_sha256!==step.script_sha256))
            throw new Error('预检中的 TitanX 上位机脚本或生效状态与计划不一致，请重新核对用例。');
          if (!validHandoff(step,flat[i+1],info.session_handoff)) throw new Error('第 '+(i+1)+' 步的桌面交接与计划不一致，请核对工位版本。');
          if (step.desktop_transport!==info.desktop_transport) throw new Error('第 '+(i+1)+' 步的桌面通路与计划不一致，请重新预检。');
          if (step.case_code && info.code!==step.case_code || step.kind==='flash' && (
              info.kind!=='flash' || [info.image,info.firmware].some(file=>file && 'id' in file &&
                knownImages.has(file.id) && knownImages.get(file.id)?.sha256!==file.sha256) ||
              info.skip_ec!==!!step.skip_ec || info.target_storage!==step.target_storage || info.verify!==step.verify ||
              (!info.image || !('id' in info.image) || info.image.id!==step.artifact_id) || (info.firmware?.id || '')!==(step.firmware_artifact_id || ''))) {
            throw new Error('第 '+(i+1)+' 步的用例或写入范围与计划不一致，请重新核对。');
          }
        });
        row.preview=data;
      } catch(e){row.error=taskError(e).message;}
    }));
    if (gen!==generation||!o.visible('plan')) return;
    const preview=batch.find(r=>r.preview)?.preview;
    for (const [i,item] of preview?.steps.entries() || []) {
      const step=(preview?.expanded_steps || plan.steps)[i];
      const key=step.case_id || step.artifact_id;
      if (key && (item.title || item.name)) titles.set(key,item.image?.name || item.title || item.name!);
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
  function resetSource(next:SystemSource='current') {
    system=next;writing=flashDefaults();images=[];imageHold=false;loadingImages=false;message='';
  }
  function pickSystem(source:SystemSource) {
    const board=selected[0],chip=form.chip,gen=++generation;
    if (system!==source) resetSource(source);
    else {message='';loadingImages=false;}
    if (!board || !needsFlash(source)) return;
    const valid=()=>gen===generation && panel==='template' && o.visible('plan') && !pending && !composition &&
      source===system && chip===form.chip && selected.length===1 && sameBoard(board,selected[0]);
    async function loadImages(item?:import('../image-store/model').StoreImage) {
      if (!valid()) return;
      loadingImages=true;paint();
      try {
        const data=await request<{artifacts:Image[]}>('/api/image-library?serial='+encodeURIComponent(board.serial));
        if (!valid()) return;
        if (!o.boards().some(b=>sameBoard(b,board))) throw new Error('板卡连接已变化，请重新选择。');
        imageHold=data.artifacts.some(f=>f.preparation_task?.flash?.recovery_required);
        const ready=preparedImages(data.artifacts);
        if (item) {
          const {os,fw}=checkedDownloads(item,ready);
          writing={...flashDefaults(),artifact_id:os.id};
          if (fw) writing.firmware_artifact_id=fw.id;
        } else if (writing.artifact_id) {
          const same=(id:string)=>ready.some(f=>f.id===id && f.sha256===images.find(i=>i.id===id)?.sha256);
          if (!same(writing.artifact_id) || writing.firmware_artifact_id && !same(writing.firmware_artifact_id)) {
            writing=flashDefaults();
            message='已准备的系统或固件有变，请重新选择。';
          }
        }
        images=ready;
      } catch (e) {
        if (valid()) message=taskError(e).message;
      } finally {
        if (valid()) {loadingImages=false;paint();}
      }
    }
    if (source==='prepared') void loadImages();
    else if (source==='daily' || source==='version') o.openImageStore?.(item=>void loadImages(item),{
      chip:chip==='K1'?'k1':'k3',debianChannel:source,serial:board.serial});
  }
  function flashFields(s:Step,changed:()=>void,chip?:string) {
    const fw=images.filter(f=>f.id!==s.artifact_id && (!chip || compatibleImage(f,chip,true))).map(f=>[f.id,f.name]);
    if (s.firmware_artifact_id && !fw.some(([key])=>key===s.firmware_artifact_id)) fw.push([s.firmware_artifact_id,titles.get(s.firmware_artifact_id)||s.firmware_artifact_id]);
    return h(Fragment,null,
      chooser('目标物理盘',diskChoices(chip),s.target_storage||'',v=>{s.target_storage=v;changed();},'请核对磁盘列表后选择'),
      chooser('配套固件',fw,s.firmware_artifact_id || '',v=>{
        if (v) s.firmware_artifact_id=v;else delete s.firmware_artifact_id;
        changed();
      },'仅使用系统包'),
      chooser('嵌入式控制器（EC）',[['auto','按镜像和板型判断是否更新'],['skip','保留 EC，跳过更新']],
        s.skip_ec?'skip':'auto',v=>{s.skip_ec=v==='skip';changed();},''),
      chooser('回读校验',[['required','必须通过'],['if-supported','支持时校验'],['none','关闭']],s.verify||'required',v=>{s.verify=v;changed();},''));
  }
  function systemPanel() {
    const enabled=!!form.chip && selected.length===1;
    const options=[['current','当前系统 · 不刷机']];
    if (enabled && visual?.debian_release_after_flash===true) {
      if (o.openImageStore) options.push(['daily','先刷 Daily 镜像'],['version','先刷 Version 镜像']);
      options.push(['prepared','先刷已准备的镜像']);
    }
    if (visual?.debian_release_image===true) options.push(['previous','当前系统 · 核对上次刷机记录']);
    const systems=images.filter(f=>compatibleImage(f,form.chip));
    const os=systems.find(f=>f.id===writing.artifact_id);
    function openDownloads() {
      const gen=generation;
      o.openImageStore?.(null,{source:'local',onClose:()=>{
        if (gen===generation && panel==='template' && system==='prepared' && o.visible('plan')) pickSystem('prepared');
      }});
    }
    return h('div',{class:'plan-source'},
      h('div',{class:'plan-source-line'},
        chooser('系统来源',options,system,v=>pickSystem(v as SystemSource),''),
        system==='prepared' ? chooser('系统镜像',systems.map(f=>[f.id,f.name]),writing.artifact_id||'',v=>{
          writing={...flashDefaults(),artifact_id:v};
        },loadingImages?'正在读取镜像…':systems.length?'选择系统包':'暂无匹配的已准备镜像') :
        needsFlash(system) ? entry(loadingImages?'正在核对镜像…':os?'更换镜像':'选择镜像 · 默认最新',()=>pickSystem(system),loadingImages) :
        h('small',null,system==='previous'?'按本板最近一次刷写记录核对启动盘和可读版本。':'只检查当前运行的 Debian。切换测试范围不会刷机。')),
      system==='current' && plan.steps.some(s=>s.kind==='flash') && h('p',{class:'plan-warn'},'追加时会保留计划中已有的刷机步骤，本次选测不再刷机。'),
      needsFlash(system) && h(Fragment,null,
        system==='prepared' && !loadingImages && !systems.length && h('div',{class:'plan-image'},
          h('small',null,'这里只列出工位已解包并校验的系统镜像，单独的固件不在此列。'),
          imageHold ? h('p',{class:'plan-warn'},'镜像准备中断。请在「已下载」查看恢复进度。若仍待恢复，请核对原任务后释放占用。') :
            o.openImageStore && h('small',null,'已有原包可在「已下载」准备。需要新镜像可直接将系统来源改为 Daily 或 Version。')),
        system==='prepared' && h('div',{class:'case-meta'},
          !loadingImages && !systems.length && o.openImageStore && entry('打开已下载',openDownloads,false,'pri'),
          entry('刷新镜像列表',()=>pickSystem(system),loadingImages)),
        os && h('div',{class:'plan-image'},h('strong',{'data-i18n-ignore':''},os.name),
          h('details',{class:'plan-image-receipt'},h('summary',null,'查看镜像摘要'),h('small',null,'SHA-256 ',os.sha256))),
        os && h('div',{class:'plan-fields'},flashFields(writing,invalidate,form.chip)),
        os && h('p',{class:'plan-warn'},'计划将先覆盖所选磁盘，再复位并核对启动结果。',writing.firmware_artifact_id && '同时写入 NOR 固件。')));
  }
  async function generateTemplate(append=false) {
    if (pending || composition || selected.length!==1 || !form.chip || panel!=='template' || !visual) return;
    if (loadingImages || append && (system!=='current' || !plan.steps.length)) return;
    if (!append && dirty && !window.confirm('用生成的选测步骤替换当前未保存的计划？')) return;
    const gen=++generation,board=selected[0];
    pending=true;message='正在逐项核对编号、项目和内容版本…';paint();
    try {
      const cat=visual,options=releaseRequest({...templateForm(),matchPrevious:system==='previous'},cat),extra=form.check===pinyin.id;
      const flash=needsFlash(system) ? verifiedFlash(writing,images,form.chip) : undefined;
      const result=await request<TemplateResponse>('/api/case-plans',{...identity(board),action:'template',template:options});
      if (gen!==generation || !o.visible('plan')) return;
      const current=()=>selected.length===1 && sameBoard(selected[0],board) && o.boards().some(b=>sameBoard(b,board));
      if (!current()) throw new Error('板卡连接已变化，请重新选择。');
      const draft=checkedTemplate(result,board,options,checks,cat);
      let chosen:TemplateDraft={...result,prefix:0};
      if (extra) {
        const query=new URLSearchParams({...identity(board),view:'detail',id:pinyin.id.slice(3),case_code:pinyin.code});
        const data=await request<Details>('/api/team-test-cases?'+query);
        if (gen!==generation || !o.visible('plan')) return;
        if (!current()) throw new Error('板卡连接已变化，请重新选择。');
        chosen={...chosen,...withPinyin(draft,cat.revision,data)};
        titles.set(pinyin.id,data.case.name);
      }
      const binding=eligibleOrigin();
      if (binding?.use) {
        if (!binding.id || await recentUser(request,board)!==binding.id || !current()) throw new Error('本板首用户或连接有变，请重新核对。');
        if (gen!==generation || !o.visible('plan')) return;
        const steps=chosen.plan.steps.map(s=>s.kind==='visual' ? {...s,initial_user_run_id:binding.id} : s);
        chosen={...chosen,plan:readPlan({...chosen.plan,steps})};
      }
      if (flash || append) {
        chosen=attachRelease(chosen,flash ? {name:chosen.plan.name,steps:[flash]} : plan,cat);
        if (flash) for (const file of images) {
          if (file.id===flash.artifact_id || file.id===flash.firmware_artifact_id) {
            titles.set(file.id,file.name); knownImages.set(file.id,file);
          }
        }
      }
      plan=chosen.plan;
      change();editorKey++;editing=-1;panel='';template=chosen;
      for (const item of chosen.coverage.selected) titles.set(plan.steps[item.step-1].case_id!,item.title);
    } catch(e) {
      if (gen!==generation || !o.visible('plan')) return;
      message=taskError(e).message;
    }
    pending=false;paint();
  }
  function templatePanel() {
    const ready=visual?.debian_release_template===true && checks.length;
    const view=selection(visual),layer=view?.layers.find(l=>l.key===form.layer);
    const complete=!!fullGroups(visual,'daily',form.chip);
    const groups=fullGroups(visual,form.suite,form.chip);
    const available=()=>view ? layerChoices(view,form,releaseSuites(visual)) : releaseSuites(visual);
    const selectSuite=(suite:string)=>{
      form.suite=suite;
      form.check=suite==='check' && form.layer==='desktop' ? pinyin.id : '';
    };
    const resetSuite=()=>selectSuite(available()[0]?.[0] || '');
    const choices=form.suite==='board' ? (layer?.checks||[]).flatMap(id=>checks.filter(c=>c.id===id)) :
      checks.filter(c=>c.mode===(form.suite==='smoke'?'titanx':form.suite) &&
        (graphical(form.suite)||form.suite==='smoke'));
    const group=k1Group(templateForm(),visual),setup=group && form.suite==='setup',interactive=group && !setup;
    const extra=hasPinyin(form,visual), binding=eligibleOrigin();
    const options=choices.filter(c=>!setup || c.id!=='GUI-01').map(c=>[c.id,(form.suite==='board'?c.id+' · ':'')+c.title+(group?' · 仅限本板项目':'')]);
    if (setup) options.unshift(['setup-all','完整首次设置检查 · 4 项，含交互']);
    if (interactive) options.unshift([form.suite+'-all',form.suite==='login'?'完整登录检查 · 4 项':'完整桌面检查 · 14 项']);
    if (extra && !view) options.push([pinyin.id,'拼音输入 · 仅 USB']);
    const unavailable=selected.length!==1 || !form.chip || fullSuite(form.suite) && !groups || !!view && form.check===pinyin.id && !extra ||
      form.suite==='video-site' && !visual?.video_site_available || !!interactive && !form.check || !!binding?.use && !binding.id;
    return h('div',{class:'plan-step-config'},
      h('div',{class:'case-title'},h('strong',null,complete?'Debian 完整测试与分层选测':view?'Debian 分层选测':'Debian 发版自测'),entry('关闭',()=>togglePanel('template'))),
      !ready ? h('p',{class:'log-note'},visual ? '当前工位未提供有效的 Debian 发版清单，请核对安装版本。' : '需要读取工位的发版清单。') :
      h(Fragment,null,
        h('p',{class:'log-note'},'先生成草稿，预检并确认后才会执行。'),
        h('div',{class:'plan-fields plan-template-fields'},
          chooser('芯片与板载存储',[['K1','K1 · eMMC'],['K3','K3 · UFS']],form.chip,v=>{form.chip=v;generation++;resetSource();if (view) resetSuite();else form.check='';}),
          view && chooser('测试范围',complete ? [['daily','daily · 每日测试'],['version','version · 发版验收（含每日）']] :
            [['daily','每日功能与短测'],['release','发版验收（含每日）']],complete && form.phase==='release'?'version':form.phase||'daily',v=>{
            form.phase=v==='daily'?'daily':'release';if (complete) form.layer='all';resetSuite();
          },''),
          view && chooser('系统层级',[...(complete?[['all','完整测试']]:[]),...view.layers.map(l=>[l.key,l.title])],form.layer||'',v=>{form.layer=v;resetSuite();},''),
          form.layer!=='all' && !!available().length && chooser(view?'用例组':'测试阶段',available(),form.suite,selectSuite,''),
          !!options.length && chooser('检查范围',options,form.check,v=>form.check=v,
            setup?'只观察首屏':interactive?'请选择检查范围':extra?'仅系统与版本核对':'本阶段全部可用项'),
          aging(form.suite) && field('每项老化轮数',h('input',{type:'number',min:1,max:500,value:form.rounds,disabled:pending,
            onChange:(e:import('preact').TargetedEvent<HTMLInputElement>)=>{
              form.rounds=Math.min(500,Math.max(1,Math.floor(e.currentTarget.valueAsNumber || 1)));
              e.currentTarget.value=String(form.rounds);
            }})),
          graphical(form.suite) && !testSuite() && form.suite!=='local-desktop' && chooser('桌面通路',[['usb','仅 USB'],['default','沿用桌面设置']],form.usb?'usb':'default',v=>{form.usb=v==='usb';form.check='';},'')),
        systemPanel(),
        groups && h('p',{class:'log-note'},'一份计划 · ',form.chip && groups.reduce((n,g)=>n+g.checks.length,0),form.chip && ' 项 · ',
          '冒烟和五组板端用例各运行一次。需 ADB、memtester 和 GNOME。机房短测由每日作业执行。'),
        form.suite==='version' && (groups ? h(Fragment,null,
          h('p',{class:'plan-warn'},'含软件重启、深度挂起唤醒各 500 轮。',form.chip==='K3' && '含 K3 系统专项。'),
          h('p',{class:'log-note'},'图形用例走 USB 桌面。请先退出图形会话，保持声音输出可用。',
            visual?.video_site_available?'含网页视频。':'未配置测试视频地址，网页视频另测。','首次建号、升级复查和现场相机另测。')) :
          h('p',{class:'plan-warn'},'工位缺少完整发版清单，请按层选测。')),
        view && layerHint(form,view) && h('p',{class:'log-note'},layerHint(form,view)),
        binding && h('label',{class:'plan-board'},h('input',{type:'checkbox',checked:binding.use,disabled:pending,
          onChange:()=>{binding.use=!binding.use;paint();}}),
          h('div',null,h('strong',null,'沿用本板刚创建的首用户'),h('small',null,binding.id ?
            '核对同一启动和专用账号，组末正常注销并确认退出。' :
            '上次选择的用户暂时无法核实。请从图形执行记录重新选择，或取消勾选后按普通流程执行。'))),
        !binding?.use && visual?.test_user && (testSuite() || form.check===pinyin.id) && h('p',{class:'log-note'},testUserNotice(visual.test_user)),
        !needsFlash(system) && !binding && !visual?.test_user && selected.length===1 && visual?.initial_user_supported && (form.check===pinyin.id ||
          form.usb && ['login','desktop'].includes(form.suite)) && h('p',{class:'log-note'},
          '要沿用首用户，请在本板的图形执行记录中打开建号记录，选择“沿用此用户”。'),
        desktopSuite(form.suite) && h('p',{class:'log-note'},'仅 USB 桌面 · 使用专用测试用户。',
          form.suite==='upgrade-desktop' ? '按原顺序复查四项，系统升级与包版本另行核对。' :
          form.suite==='video-site' && !visual?.video_site_available ? '请先由工位维护者配置测试视频地址。' :
          form.suite==='sound' ? '测试输出须空闲、未静音，支持左右声道。' : ''),
        form.suite==='local-desktop' && h('p',null,'本机补充检查仅使用 USB 桌面。'),
        setup && h('p',null,'K1 通过 USB 可只观察首屏，也可检查完整四项。完整检查会操作辅助功能菜单和语言搜索框。'),
        interactive && h('p',null,'选择完整检查前，请连接 USB 并退出已有图形会话。'),
        extra && form.check===pinyin.id && h('p',null,'系统检查后用专用账号登录，再按原顺序执行 10 步拼音检查。'),
        selected.length!==1 && h('small',null,'请先选择一块已识别板卡。'),
        !!form.suite && h('div',{class:'case-meta'},
          entry('生成计划草稿',()=>void generateTemplate(),unavailable || needsFlash(system) &&
            (loadingImages || !writing.artifact_id || !writing.target_storage),'pri'),
          !!plan.steps.length && system==='current' && entry('追加到当前计划',()=>void generateTemplate(true),unavailable)),
        !!plan.steps.length && system==='current' && h('small',null,'追加会保留已有步骤',plan.steps.some(s=>s.kind==='flash')?'（含已有刷写）':'','，可用于 OTA 升级后复查。')));
  }
  function coveragePanel({coverage:c,pinyinDevice,chip,suite,prefix=0}:TemplateDraft) {
    const names=new Map(checks.map(x=>[x.id,x.title]));
    return h(Fragment,null,
      h('div',{class:'plan-image'},c.image ? [
        h('strong',{'data-i18n-ignore':''},'关联镜像 · ',c.image.name),
        h('small',null,imageChecks(c.image)),
      ] : c.image===null ? '没有可关联的刷机记录，本次仅核对 Debian 系统标识。' :
        plan.steps[prefix]?.after_flash ? '先刷指定镜像，再核对刷机回执、启动盘类型和可读版本。' :
        prefix ? '保留前 '+prefix+' 步，再检查当时运行的 Debian 系统。' : '当前系统 · 不刷机，核对 Debian 系统标识。'),
      h('details',{class:'plan-step-config'},
      h('summary',null,c.groups ? suite+' · '+c.selected.length+' 项'+(suite==='version'?' · 两项老化各 500 轮':'') :
        pinyinDevice?'系统检查和清单外拼音专项':['发版清单 · 已选 ',c.selected.length,' 项 / ',c.catalogue_count,' 项'],
        c.group_id && ' · 组 '+c.group_id),
      pinyinDevice && h('div',null,chip,' · ',pinyinDevice,' · ',pinyin.project,' · ',pinyin.id),
      h('p',null,'以下为生成时的选项，执行结果以任务回执为准。'),
      c.groups && h('p',null,c.groups.map(g=>(g.group_id?'组 '+g.group_id:'网页视频')+'（'+g.checks.length+' 项）').join(' → ')),
      c.selected.map(row=>h('div',{key:row.id},'第 ',row.step,' 步 · ',(c.group_id || c.groups) && row.id+' · ',row.title,row.project && ' · '+row.project,
        row.required_desktop==='gnome' && ' · GNOME',
        row.requires && h('span',{class:'plan-warn'},' · 需提前准备 ',row.requires))),
      Object.entries(c.excluded).map(([key,ids])=>h('details',{key},
        h('summary',null,exclusions[key] || key,' · ',ids.length,' 项'),
        h('ul',null,ids.map(id=>h('li',{key:id},names.get(id),' · ',id)))))));
  }

  function adder(){
    const linked=!!plan.steps[0]?.image_task_id;
    const available=cases.filter(c=>(!composition || c.kind==='shell') && (!linked || c.kind!=='mixed'));
    return h('div',{class:'plan-step-config'},
      h('div',{class:'case-title'},h('strong',null,'添加步骤'),entry('关闭',()=>togglePanel('add'))),
      !composition && h('div',{class:'case-meta'},entry('从用例库选择',()=>o.page('cases')),entry('核对操作系统',()=>add({kind:'check',systems:[],retries:3,wait_seconds:90}))),
      h('div',{class:'plan-fields'},
        chooser(composition?'上位机或板端脚本':'工位脚本与内置用例',available.map(c=>[c.id,c.name+' · '+(c.kind==='mixed'?'混合':c.target==='pc'?'上位机':'板端')]),'',id=>{
          const item=cases.find(c=>c.id===id);if (item) add(localStep(item),item.name);
        },available.length ? '选择已保存的用例' : '暂无用例'),
        chooser('DeckLab AI · 远程桌面',(visual?.cases||[]).filter(c=>!c.camera_test_card && !c.team_only).map(c=>[c.id,stageName(c.session)+' · '+c.title]),'',id=>{
          const item=visual?.cases.find(c=>c.id===id);
          if (!visual || !item) return;
          const prepare=item.session==='desktop' && visual.test_user && visual.desktop_usb_supported &&
            visual.cases.filter(c=>c.session==='login' && c.login_action==='sign-in').length===1;
          add({kind:'visual',case_id:id,catalogue_revision:visual.revision,stage:prepare?'login-desktop':item.session,
            ...(prepare && {desktop_transport:'usb' as const})},item.title);
        },visual?.cases?.length ? '选择定义和桌面阶段' : '暂无定义'),
        !composition && !linked && chooser('USB 刷写 · 已准备的镜像',images.map(f=>[f.id,f.name]),'',id=>{
          if (id) add({kind:'flash',artifact_id:id,verify:'required'},images.find(f=>f.id===id)?.name);
        },images.length ? '选择系统包' : '请先在镜像库准备镜像')),
      h('small',null,composition ? '可先用脚本准备环境，再由 AI 观察桌面，最后用脚本核对结果。各步骤按版本引用。' : 'OTA、初始化和版本检查可以直接引用已有用例。按执行顺序添加命令与 AI 步骤。'));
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
    const testLogin=!s.initial_user_run_id && (s.stage==='team-login' || s.stage?.endsWith('login-desktop')) && visual?.test_user;
    const group=plan.team_batches?.find(g=>g.includes(i+1));
    const joined=joinPrevious(plan,i+1);
    if (s.after_flash) return h('section',{class:'plan-step-config'},
      h('p',null,'通过 ADB 核对上一步的刷机回执、启动盘类型及镜像中可读的版本。结果不符时停止。'),
      entry('完成',()=>{editing=-1;paint();}));
    if (s.image_task_id) return h('section',{class:'plan-step-config'},
      h('p',null,'此步骤使用本板刷机记录，通过 ADB 核对。换板或重新刷写后，请重新生成计划。'),
      h('small',null,'刷机任务 ',s.image_task_id),entry('完成',()=>{editing=-1;paint();}));
    if (group) return h('section',{class:'plan-step-config'},
      h('div',{class:'case-title'},h('strong',null,'第 '+group[0]+'–'+group[group.length-1]+' 步共用一个 TitanX 计划'),
        entry('拆分批次',()=>{
          plan.team_batches=plan.team_batches?.filter(g=>g!==group);
          if (!plan.team_batches?.length) delete plan.team_batches;
          change();paint();
        })),h('small',null,'先拆分再调整成员或顺序。拆分后会按步骤分别提交。'));
    const shell=(s.kind==='shell'||s.kind==='local') && !!s.case_revision;
    const paired=plan.steps[i+1]?.after_flash===true;
    return h('section',{class:'plan-step-config',key:editorKey+'-'+i},
      h('div',{class:'case-title'},h('strong',null,'第 ',i+1,' 步 · ',title(s)),
        h('div',{class:'case-meta'},entry('复制步骤',()=>{
          plan.steps.splice(i+1,0,structuredClone(s));editing=i+1;change();paint();
        },plan.steps.length>=limit() || !!plan.team_batches || paired),entry(paired?'改用当前系统':'移除',()=>{
          if (paired) {
            delete plan.steps[i+1].after_flash;
            plan.team_batches=plan.team_batches?.map(group=>group.map(n=>n>i+1?n-1:n));
            if (!plan.team_batches) delete plan.team_batches;
          }
          move(i,0);
        },!!plan.team_batches && !paired),
        joined && entry('与上一步合批',()=>{plan.team_batches=joined;change();paint();}),entry('完成',()=>{editing=-1;paint();}))),
      h('div',{class:'plan-fields'},
        shell && chooser('执行方式',[['shell','按命令选路'],['local','板卡任务 · 支持多轮']],s.kind,v=>{
          s.kind=v as Step['kind'];s.rounds=1;
          if (!s.systems?.length){delete s.channels;delete s.retries;delete s.wait_seconds;}change();
        },''),
        s.kind==='flash' ? flashFields(s,change) :
        s.kind!=='mixed' && field(s.kind==='check' ? '允许的系统 ID（必填）' : '执行前检查系统 ID（可选）',h('input',{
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
            else if (visual?.test_user) s.desktop_transport='usb';
            change();
          },''),
        s.kind==='visual' && !testLogin && usbDesktopStage(s.stage) && chooser('桌面通路',[['usb','仅使用已核实的 USB']],s.desktop_transport||'',v=>{
          if (v==='usb') s.desktop_transport=v;
          else delete s.desktop_transport;
          change();
        },'沿用板卡桌面设置')),
      s.kind==='flash' && h('small',{class:'plan-warn'},'整包写入会覆盖目标磁盘。执行时按原接线进入刷机模式，校对 USB、物理盘与写入范围，完成后复位。'),
      s.kind==='shell' && h('small',null,'每条命令独立执行，请把依赖同一 Shell 环境的操作写在同一条命令里。'),
      s.kind==='visual' && h('small',null,'由 DeckLab AI 在板卡远程桌面执行，阶段为',stageName(s.stage),'。',
        testLogin ? testUserNotice(testLogin) :
        s.desktop_transport==='usb' && '仅此步骤通过 USB 连接，无法核实时停止，不改保存的设置。'),
      s.kind==='titanx' && h('small',null,'平台保留原调度、通路与结果回传。项目决定计划归属，板卡由左侧选择。'),
      editable(s) && s.kind!=='check' && s.kind!=='shell' && h('strong',null,'以下设置仅用于操作系统检查'),
      editable(s) && policy([s]));
  }
  function action(s:Step,i:number){
    const group=plan.team_batches?.findIndex(g=>g.includes(i+1)) ?? -1;
    const order=(label:string,by:number,disabled:boolean)=>h('button',{type:'button',title:label,'aria-label':label+'第 '+(i+1)+' 步',
      disabled:disabled || pending || !!plan.team_batches || !!s.image_task_id || !!plan.steps[i+by]?.image_task_id ||
        !!s.after_flash || !!plan.steps[i+1]?.after_flash || !!plan.steps[i+by]?.after_flash || !!plan.steps[i+by+1]?.after_flash,onClick:()=>move(i,by)},by<0 ? '↑' : '↓');
    return h(Fragment,{key:i},
      h('div',{class:'plan-row'+(editing===i?' selected':'')},
        h('span',{class:'plan-num','data-write':s.kind==='flash'},i+1),
        h('div',null,h('strong',{'data-i18n-ignore':''},title(s)),h('small',null,label(s)),group>=0 && h('small',null,'TitanX 第 '+(group+1)+' 批')),
        h('div',null,routeText(s),editable(s) && h('small',null,s.channels?.length===1 ? '固定通路' : '自动选路',
          !!s.retries && ' · 重试 '+s.retries+' 次', !!s.wait_seconds && ' · 等待 '+s.wait_seconds+' 秒')),
        h('div',null,conditionText(s)),
        h('div',{class:'plan-actions'},order('上移',-1,i===0),order('下移',1,i===plan.steps.length-1),
          entry(editing===i?'收起':s.image_task_id||s.after_flash?'详情':'配置',()=>{editing=editing===i?-1:i;panel='';invalidate();paint();}))),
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
      plan.team_batches && h('p',{class:'plan-warn'},'每批只提交一个 TitanX 计划。同批中一项失败，平台仍可能继续执行其他项。'),
      reviews.map(({board,preview,error})=>h('article',{key:board.serial},
        h('div',{class:'case-title'},h('strong',null,board.label || board.key,' · ',board.serial),
          h('span',{'data-state':preview?'completed':error?'failed':'running'},preview?'可提交':error?'预检失败':'预检中')),
        h('small',null,'连接 ',board.connection_id),
        error && h('p',{role:'alert'},error),
        preview?.steps.map((info,i)=>{
          const s=(preview.expanded_steps||plan.steps)[i];
          return h('div',{class:'plan-reviewed',key:i},
            info.team_batch && h('small',null,'TitanX 第 '+info.team_batch+' 批 · 第 '+info.batch_index+' 项 · ',info.device_code),
            info.mixed_name && h('small',null,info.mixed_name,' · 版本 ',info.mixed_revision,' · 第 ',info.mixed_step,' 步'),
            h('strong',null,i+1,'. ',info.name || info.title || title(s)),
            h('span',null,routeText(s,info),' · ',conditionText(s,info)),
            info.temporary_role && h('small',null,temporaryLabel(info.temporary_role),' · 上传请求 ',info.temporary_upload?.request_id),
            info.temporary_role==='prepare' && h('small',null,'本次启动 ',info.temporary_upload?.boot_id,' · ',info.temporary_upload?.size,' 字节 · SHA-256 ',info.temporary_upload?.sha256),
            info.temporary_command_sha256 && h('small',null,'脚本命令 SHA-256 ',info.temporary_command_sha256),
            info.temporary_role==='cleanup' && h('small',{class:'plan-warn'},'准备成功后，测试失败或取消也会在确认已停止后尝试清理一次。结果不明时停止。'),
            info.fixture && h('small',null,'媒体样例 ',info.fixture),
            info.desktop_probe && h('small',null,'同时核对系统读回和清理回执'),
            info.session_handoff && h('small',{class:'plan-warn'},'通过后 · ',handoffText(info.session_handoff)),
            info.session_handoff && !preview.steps[i-1]?.session_handoff && h('small',null,'连续登录开始前须退出已有图形用户会话。'),
            info.code && h('small',null,'用例编号 ',info.code),
            info.project && h('small',null,'所属项目 ',info.project),
            s.kind==='visual' && info.chip && h('small',null,[info.chip,info.device_code,info.release_check].filter(Boolean).join(' · ')),
            s.kind==='titanx' && s.script_sha256 && h('small',{class:'plan-warn'},'脚本将在上位机运行，可以访问执行器账号的文件。'),
            (s.script_sha256||info.script_sha256||s.visual_sha256||s.catalogue_revision) && h('small',null,'SHA-256 ',s.script_sha256 || info.script_sha256 || s.visual_sha256 || s.catalogue_revision),
            isPlanImage(info.image) ? h(Fragment,null,
              h('small',{'data-i18n-ignore':''},'关联镜像 · ',info.image.name),
              h('small',null,imageChecks(info.image)),
              imageReceipt(info.image)) :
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
        composition && h('div',{class:'case-title'},h('strong',null,'脚本与 AI 混合用例')),
        composition && h('p',{class:'log-note'},'保存到工位用例库后，可单独调试或加入计划。各步骤可以分别发布到 TitanX。'),
        !composition && h('div',{class:'case-title'},h('strong',null,'计划草稿 · ',saved.length),entry('＋ 新建计划',()=>load(blank()))),
        !composition && entry('Debian 选测',()=>togglePanel('template'),false,'plan-template'),
        !composition && saved.map(p=>h('button',{type:'button',key:p.name,class:'plan-item',disabled:pending,'aria-pressed':p.name===plan.name,onClick:()=>load(p)},
          h('strong',{'data-i18n-ignore':''},p.name),h('small',null,p.steps.length,' 步 · 当前浏览器'))),
        !composition && !!saved.length && entry('删除当前草稿',removeDraft,!saved.some(p=>p.name===plan.name)),
        !composition && !!latest.length && entry('查看上次提交 · '+latest.length+' 块板',latestRuns),
        !composition && h(Fragment,null,h('div',{class:'case-title'},h('strong',null,'执行板卡 · ',selected.length,' / ',boards.length)),
        !boards.length && h('p',{class:'log-note'},'暂无可用的已识别板卡。'),
        boards.map(board=>{
          const checked=selected.some(b=>sameBoard(board,b));
          return h('label',{key:board.connection_id,class:'plan-board'},
            h('input',{type:'checkbox',checked,disabled:pending || scope!=='*',onChange:()=>{
              selected=checked ? selected.filter(b=>!sameBoard(board,b)) : [...selected,board];
              invalidate();if (reviewMode) panel='';paint();
              if (panel==='template') void catalogue();
            }}),
            h('div',null,h('strong',{'data-i18n-ignore':''},board.label || board.key),h('small',null,board.serial)));
        }),
        h('small',null,'同一板卡依次执行，多块板卡并行，各自保留结果。'))),
      h('section',{class:'case-work'},
        h('div',{class:'plan-scroller'},
          !reviewMode && h(Fragment,null,
            h('div',{class:'case-title'},
              h('input',{'aria-label':composition?'混合用例名称':'计划名称',class:'plan-name',key:editorKey,disabled:pending,value:plan.name,maxLength:80,placeholder:'计划名称',
                onInput:(e:import('preact').TargetedEvent<HTMLInputElement>)=>{plan.name=e.currentTarget.value;change();}}),
              h('div',{class:'case-meta'},(!plan.steps[0]?.image_task_id || !!steps.length) && entry('通路策略',()=>togglePanel('policy')),entry('＋ 添加步骤',()=>togglePanel('add'),plan.steps.length>=limit(),'pri'))),
            !template && panel!=='template' && !plan.steps[0]?.image_task_id && h('div',{class:'plan-policy'},icon('terminal'),h('div',null,
              h('strong',null,'通路按步骤选择'),
              h('small',null,'独立命令默认 ADB → SSH → 串口。可固定通路，也可在确认未下发时自动换路。'))),
            panel==='template' && templatePanel(),
            template && panel!=='template' && coveragePanel(template),
            panel==='add' && adder(),
            panel==='policy' && h('div',{class:'plan-step-config'},h('div',{class:'case-title'},h('strong',null,'统一调整通路'),entry('完成',()=>togglePanel('policy'))),policy(steps,true)),
            panel==='json' && jsonPanel(),
            h('div',{class:'case-title'},h('strong',null,'执行顺序 · ',plan.steps.length,' 步'),
              h('small',null,plan.team_batches ? '拆分批次后可调整顺序' : '用箭头调整顺序')),
            plan.team_batches && h('p',{class:'plan-warn'},'同一批共用一个 TitanX 计划。单项失败后，平台仍可能执行同批后续项。'),
            !plan.steps.length ? h('div',{class:'case-empty'},composition?'至少添加一项脚本和一项 AI 桌面检查。':'添加已保存的用例、系统检查或镜像。也可在用例详情中选择「加入计划」。') :
            h('div',{class:'plan-list'},
              h('div',{class:'plan-row plan-head'},h('span',null),h('span',null,'步骤与参数'),h('span',null,'执行通路'),h('span',null,'完成条件'),h('span',null,'顺序与配置')),
              plan.steps.map(action))),
          reviewMode && reviewPanel()),
        h('div',{class:'plan-footer'},
          message && h('div',{role:'status'},message),
          !composition && h('div',{class:'case-meta'},h('strong',null,'已选 ',selected.length,' 块板'),
            !!writes && h('strong',{class:'plan-warn'},'每板刷写 ',writes,' 次，将覆盖所选磁盘'),
            reviewMode && ready && h('label',null,h('input',{type:'checkbox',checked:confirmed,disabled:pending,
              onChange:()=>{confirmed=!confirmed;paint();}}),writes?'已核对板卡、物理盘、镜像和覆盖范围，同意写盘':
              plan.steps.some(s=>s.temporary_upload)?'已核对临时文件和步骤，同意失败或取消后的清理':'已核对执行范围和步骤')),
          h('div',{class:'case-meta'},composition ? h(Fragment,null,
            entry('取消编辑',()=>{if (leaveComposition()) o.page('cases');}),
            entry('保存混合用例',()=>void saveComposition(),!plan.steps.some(s=>s.kind==='visual') || !plan.steps.some(s=>['pc','local','shell'].includes(s.kind)),'pri')) :
          reviewMode ? h(Fragment,null,
            entry('返回编辑',()=>togglePanel('review')),
            entry(pending ? ready?'提交中…':'预检中…' : '开始执行',()=>void start(),!ready || !confirmed,'pri')) :
          h(Fragment,null,entry('计划 JSON',()=>togglePanel('json')),entry('保存草稿',save,!plan.steps.length),
            entry('核对计划',()=>void review(),!plan.steps.length || !selected.length,'pri')))))),host);
  }
  return {show,add,debug,inspect,hide,compose,leaveComposition};
}
