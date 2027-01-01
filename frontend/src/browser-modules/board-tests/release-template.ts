import {selection,layerChoices,validSelection,fullGroups,fullSuite,type ReleaseGroup,type StationSelection} from './release-layers';
import {readPlan,sameBoard,sameStep,validHandoff,isPlanImage,type PlanImage,type Plan,type Preview} from './case-plan-model';
import {isPinyin,matchesPinyin,pinyin,pinyinStep} from './pinyin';
import {reviewedVisual,type Details} from './team-catalogue';
import type {Target} from './station-runs';

export const suites=[
  ['release','冒烟与老化'],['check','系统与版本核对'],['smoke','基础冒烟'],['aging','重启与挂起老化'],
  ['reboot','软件重启'],['suspend','挂起与唤醒'],['setup','首次设置'],['login','专用账号登录'],
  ['desktop','登录后桌面'],['local-desktop','本机桌面补充检查'],
];
const desktopSuites=[
  ['desktop-basics','桌面基础'],['applications','桌面应用'],['appearance','桌面外观'],
  ['sound','声音与本地播放'],['video-site','网页视频'],['upgrade-desktop','升级后桌面复查'],
];
export const desktopSuite=(suite:string)=>desktopSuites.some(([key])=>key===suite);
export function releaseSuites(cat?:ReleaseCatalogue) {
  if (!cat?.desktop_checks_supported) return suites;
  return [...suites.filter(([id])=>id!=='local-desktop'),
    ...desktopSuites.filter(([id])=>cat.desktop_workflows?.[id]?.length)];
}
export const aging=(suite:string)=>['release','aging','reboot','suspend'].includes(suite);
export const graphical=(suite:string)=>['setup','login','desktop','local-desktop'].includes(suite) || desktopSuite(suite);

export const exclusions:Record<string,string>={
  other_phases:'其他可选检查',release_client:'发版客户端另行检查',manual_sampling:'现场抽测',
  requires_fixture:'需要实物或测试卡',requires_environment:'需要外设或配套环境',
  partial_automation:'尚缺完整自动化步骤',requires_previous_release:'需要上版镜像和保留数据',
};

export interface ReleaseCheck {id:string;title:string;mode:string}
export interface ReleaseCatalogue {
  revision:string;
  debian_release_template?:boolean;
  debian_release_image?:boolean;
  debian_release_after_flash?:boolean;
  desktop_usb_supported?:boolean;
  desktop_checks_supported?:boolean;
  desktop_workflows?:Record<string,string[]>;
  video_site_available?:boolean;
  desktop_available?:boolean;
  session_handoff_supported?:boolean;
  debian_release_k1_setup?:boolean;
  debian_release_k1_login?:boolean;
  debian_release_k1_desktop?:boolean;
  debian_release_k1_pinyin?:boolean;
  pinyin_input_supported?:boolean;
  initial_user_supported?:boolean;
  test_user?:string;
  release_checks?:ReleaseCheck[];
  debian_release_layers?:boolean;
  debian_release_full?:boolean;
  release_selection?:StationSelection;
}
export interface TemplateForm {matchPrevious?:boolean;phase?:'daily'|'release';layer?:string;chip:string;suite:string;rounds:number;check:string;usb:boolean}
export interface TemplateResponse extends Target {
  template_id:string;chip:string;suite:string;plan:Plan;
  coverage:{image?:PlanImage|null;groups?:ReleaseGroup[];layer?:string;group_id?:number;catalogue_count:number;verify_case:boolean;excluded:Record<string,string[]>;
    selected:{id:string;title:string;step:number;project?:string;requires?:string;required_desktop?:string;desktop_probe?:string}[]};
}
export interface TemplateDraft extends TemplateResponse {pinyinDevice?:string;prefix?:number}

// Compose only after validating the original, unmodified template. Batch
// positions and coverage use the same one-based coordinates as the editor.
export function attachRelease(draft:TemplateDraft,prefix:Plan,cat:ReleaseCatalogue):TemplateDraft {
  const offset=prefix.steps.length;
  if (!offset) return draft;
  if (prefix.steps.some(s=>s.image_task_id || s.temporary_upload || s.initial_user_run_id || s.kind==='mixed') ||
      draft.coverage.image!==undefined || draft.plan.steps.some(s=>s.initial_user_run_id || s.image_task_id))
    throw new Error('请将已绑定的检查、临时上传或混合用例单独运行。');
  const after=prefix.steps[offset-1].kind==='flash';
  if (after && cat.debian_release_after_flash!==true)
    throw new Error('当前工位不支持核对本次刷机结果，请升级工位后再添加。');
  const steps=draft.plan.steps.slice();
  if (after) steps[0]={...steps[0],after_flash:true};
  const groups=[...(prefix.team_batches || []),...(draft.plan.team_batches || []).map(g=>g.map(n=>n+offset))];
  const plan=readPlan({name:prefix.name,steps:[...prefix.steps,...steps],...(groups.length && {team_batches:groups})});
  return {...draft,plan,prefix:offset,coverage:{...draft.coverage,
    selected:draft.coverage.selected.map(row=>({...row,step:row.step+offset}))}};
}

// Only explicit, ordered selections may cross projects. The server checks
// these against the installed catalogue and the current team definitions.
const setupGroup=['GUI-01','GUI-02','GUI-03','GUI-17'];
const loginGroup=['GUI-27','GUI-25','GUI-26','GUI-28'];
const desktopGroup=['GUI-05','GUI-06','GUI-08','GUI-09','GUI-10','GUI-11','GUI-16',
  'GUI-13','GUI-15','GUI-18','GUI-19','GUI-20','GUI-21','GUI-12'];
const loginReady=(cat?:ReleaseCatalogue)=>cat?.desktop_usb_supported===true && cat.session_handoff_supported===true;
export function k1Group(f:Pick<TemplateForm,'chip'|'suite'|'usb'>,cat?:ReleaseCatalogue) {
  if (f.chip!=='K1' || !f.usb) return;
  if (f.suite==='setup' && cat?.debian_release_k1_setup===true) return setupGroup;
  if (!loginReady(cat)) return;
  if (f.suite==='login' && cat?.debian_release_k1_login===true) return loginGroup;
  if (f.suite==='desktop' && cat?.debian_release_k1_desktop===true) return desktopGroup;
}

// Pinyin has no GUI alias in release_checks. Keep the check template and
// its coverage intact. Only append this separately selected team case.
export const hasPinyin=(f:Pick<TemplateForm,'chip'|'suite'>,cat?:ReleaseCatalogue)=>
  f.suite==='check' && cat?.pinyin_input_supported===true && loginReady(cat) &&
  (f.chip==='K3' || f.chip==='K1' && cat.debian_release_k1_pinyin===true);

export function withPinyin(plan:Plan,revision:string,data:Details) {
  const c=data.case;
  if (data.configured!==true || data.mapped!==true || c?.personal!==true || c.reviewed!==true ||
      c.runnable!==true || !Array.isArray(c.steps) || !reviewedVisual(c) ||
      'TX-'+c.id!==pinyin.id || !isPinyin('TX-'+c.id,c.code,c.visual_sha256) || c.steps.length!==10 ||
      c.projects_explicit!==true || !Array.isArray(c.projects) || c.projects.length!==1 || c.projects[0]?.code!==c.project ||
      c.project!==pinyin.project ||
      c.device_state!=='idle' || !c.device_code?.trim() || c.desktop_usb_available!==true ||
      c.required_system!=='debian' || c.required_desktop!=='gnome' || !/^[a-f0-9]{64}$/.test(revision))
    throw new Error('请核对拼音专项的原用例、所属项目、个人设备和 USB 桌面授权。');
  const steps=[...plan.steps];
  steps.push({kind:'visual',stage:'team-login-desktop',case_id:pinyin.id,case_code:c.code,
    visual_sha256:c.visual_sha256,catalogue_revision:revision,desktop_transport:'usb'});
  if (plan.steps[1]) steps.push({...plan.steps[1]});
  return {plan:readPlan({name:plan.name+' · 拼音专项',steps}),pinyinDevice:c.device_code};
}

export function releaseRequest(f:TemplateForm,cat?:ReleaseCatalogue) {
  const group=k1Group(f,cat),invalid=new Error('请重新选择检查范围。');
  if (f.matchPrevious && cat?.debian_release_image!==true) throw invalid;
  const view=selection(cat);
  const layer=view?.layers.find(l=>l.key===f.layer);
  if (fullSuite(f.suite)) {
    if (!fullGroups(cat,f.suite,f.chip) || f.layer!=='all' || f.check ||
        f.phase!==(f.suite==='daily'?'daily':'release')) throw invalid;
    if (f.suite==='version' && (!loginReady(cat) || !cat?.test_user || !cat.pinyin_input_supported ||
        !cat.desktop_checks_supported || cat.desktop_available===false))
      throw new Error('完整发版需要专用账号、USB 桌面和桌面专项支持。');
  } else if (f.phase || f.layer || ['daily-batch','system','board'].includes(f.suite)) {
    if (!view || !layer || !['daily','release'].includes(f.phase||'') ||
        !layerChoices(view,f,releaseSuites(cat)).some(([key])=>key===f.suite) ||
        f.suite==='board' && f.check && !layer.checks?.includes(f.check) ||
        ['daily-batch','system'].includes(f.suite) && f.check ||
        f.suite==='check' && (f.layer==='desktop' ? f.check!==pinyin.id : !!f.check)) throw invalid;
  }
  const desktop=desktopSuite(f.suite);
  const workflow=cat?.desktop_workflows?.[f.suite];
  if (desktop && (cat?.desktop_checks_supported!==true || !cat.test_user || !loginReady(cat) ||
      !workflow?.length || f.check && (!workflow.includes(f.check) || f.suite==='upgrade-desktop'))) throw invalid;
  if (f.suite==='video-site' && cat?.video_site_available!==true) throw new Error('请先由工位维护者配置测试视频地址。');
  let checks:string[]|undefined;
  if (f.check===pinyin.id) {
    if (!hasPinyin(f,cat)) throw invalid;
  } else if (f.check.endsWith('-all')) {
    if (!group || f.check!==f.suite+'-all') throw invalid;
    checks=[...group];
  } else if (f.check) checks=[f.check];
  else if (group) {
    if (f.suite!=='setup') throw invalid;
    checks=[group[0]];
  }
  return {
    id:'debian-release',chip:f.chip,suite:f.suite,
    ...(f.suite==='board' && {layer:f.layer}),
    ...(aging(f.suite) && {rounds:f.rounds}),
    ...(checks && {checks}),
    ...(graphical(f.suite) && (desktop || f.usb || f.suite==='local-desktop') && {desktop_transport:'usb'}),
    ...(f.matchPrevious && {auto_image:true}),
  };
}

// The template produces a draft only. Verify its identity and distinguish
// an excluded check from a tested one. Admission still needs fresh review.
export function checkedTemplate(result:TemplateResponse,board:Target,request:ReturnType<typeof releaseRequest>,checks:ReleaseCheck[],cat?:ReleaseCatalogue) {
  const invalid=new Error('发版清单、板卡或生成的步骤与所选条件不一致，请重新读取。');
  if (!result || !sameBoard(result,board) || result.template_id!==request.id || result.chip!==request.chip ||
      result.suite!==request.suite || !result.coverage) throw invalid;
  const image=result.coverage.image;
  if (!!request.auto_image!==(image!==undefined) || image!==undefined && image!==null && !isPlanImage(image) ||
      result.coverage.verify_case!==!!image?.case_id) throw invalid;
  const binding=image ? {image_task_id:image.task_id} : {};
  let plan:Plan;
  try {plan=readPlan(result.plan);} catch {throw invalid;}
  if (plan.steps.some(step=>step.temporary_upload)) throw invalid;
  const all=new Map(checks.map(c=>[c.id,c.title]));
  const {selected,excluded,catalogue_count}=result.coverage;
  const full=fullSuite(request.suite);
  if (request.suite==='version') all.set(pinyin.id,'拼音输入');
  if (!Array.isArray(selected) || !excluded || !all.size || all.size!==catalogue_count ||
      selected.length!==plan.steps.filter(s=>s.kind==='visual'||s.kind==='titanx').length ||
      request.checks && (selected.length!==request.checks.length || selected.some((r,i)=>r.id!==request.checks![i]))) throw invalid;
  if (!validSelection(plan,result,request,cat)) throw invalid;
  const desktop=desktopSuite(request.suite);
  if (desktop) {
    const ids=request.checks || cat?.desktop_workflows?.[request.suite];
    if (!ids?.length || ids.length!==selected.length || selected.some((r,i)=>r.id!==ids[i] || r.project!=='Debian')) throw invalid;
  }
  const group=k1Group({...request,usb:request.desktop_transport==='usb'},cat);
  const shared=group && request.checks && (request.suite==='setup' && selected.length===1 || selected.length===group.length) &&
    selected.every((r,i)=>r.id===group[i] && r.project==='K3');
  if (!sameStep(plan.steps[0],{kind:'check',systems:['debian'],channels:['adb'],retries:3,wait_seconds:180,...binding}) ||
      (request.suite==='check')!==(selected.length===0)) throw invalid;
  const pinned=image?.case_id && {case_id:image.case_id,case_revision:image.case_revision,...binding};
  let next=1;
  function verify() {
    if (!pinned || plan.steps[next-1]?.kind==='shell') return;
    if (!sameStep(plan.steps[next++],{kind:'shell',...pinned,channels:['adb']})) throw invalid;
  }
  verify();
  for (const r of selected) {
    const s=plan.steps[r.step-1];
    if (all.get(r.id)!==r.title || !s || !s.case_id) throw invalid;
    // Only the suspend host script can borrow the K3 project on a K1.
    const sharedScript=request.chip==='K1' && r.project==='K3' && s.kind==='titanx' &&
      !!s.script_sha256 && r.id==='PWR-02';
    if (full && s.kind==='visual') {
      if (!s.case_code || !s.case_id.startsWith('TX-') ||
          r.id===pinyin.id && !isPinyin(s.case_id,s.case_code,s.visual_sha256)) throw invalid;
    } else if (graphical(request.suite)) {
      const local=request.suite==='local-desktop';
      const stage=local ? 'login-desktop' : desktop || request.suite==='desktop' ? 'team-login-desktop' : 'team-'+request.suite;
      if (s.kind!=='visual' || s.stage!==stage || !s.catalogue_revision || s.desktop_transport!==request.desktop_transport ||
          (shared || desktop) && (s.catalogue_revision!==cat?.revision || !/^[a-f0-9]{64}$/.test(s.visual_sha256 || '')) ||
          (local ? s.case_id!==r.id || !!r.project : !r.project || !s.case_code || !s.visual_sha256 || !s.case_id.startsWith('TX-'))) throw invalid;
    } else {
      if (s.kind!=='titanx' || !s.project || s.project!==r.project || !s.case_code) throw invalid;
      if (s.script_sha256) {
        if (!full && (s.board_script_sha256 || (request.suite==='system' ? s.rounds!==1 :
            !aging(request.suite) || s.rounds!==request.rounds))) throw invalid;
        verify();
      } else if (!s.board_script_sha256 || s.rounds!==1 || s.project!=='Debian' ||
                 !full && !['board','daily-batch','system'].includes(request.suite) && !['SYS-08','SYS-09','SYS-11'].includes(r.id)) throw invalid;
    }
    if (!shared && !sharedScript && r.project && ![request.chip,'Debian','Debian-'+request.chip].includes(r.project) ||
        r.step!==++next || r.id==='SYS-09' && r.requires!=='memtester') throw invalid;
    if (s.script_sha256) verify();
    all.delete(r.id);
  }
  verify();
  for (const ids of Object.values(excluded)) {
    if (!Array.isArray(ids) || ids.some(id=>!all.delete(id))) throw invalid;
  }
  if (all.size || next!==plan.steps.length) throw invalid;
  return plan;
}

// A generated draft has no editable visual project field. Match the
// signed preview to the original selection. Recheck the sequence even
// after a saved draft is reopened without the template response.
export function confirmedVisual(template:TemplateDraft|undefined,plan:Plan,preview:Preview,cat?:ReleaseCatalogue) {
  const all=(preview.expanded_steps||plan.steps).flatMap((step,i)=>step.kind==='visual' ? [{step,info:preview.steps[i],i}] : []);
  const rows=all.filter(row=>row.i>=(template?.prefix||0));
  if (template && graphical(template.suite) && template.suite!=='local-desktop') {
    if (!sameBoard(template,preview) || rows.length!==template.coverage.selected.length ||
        rows.some(({step,info},i)=>info?.project!==template.coverage.selected[i].project ||
          !info || template.coverage.selected[i].desktop_probe!==info.desktop_probe ||
          desktopSuite(template.suite) && (cat?.desktop_workflows?.[template.suite]?.includes(template.coverage.selected[i].id)!==true ||
            !['GUI-06','GUI-15'].includes(template.coverage.selected[i].id) && info.desktop_profile!==template.coverage.selected[i].id) ||
          info?.case_id!==step.case_id || info?.code!==step.case_code || info?.visual_sha256!==step.visual_sha256)) return false;
  }
  // Debian owns cases for both chips. The station returns the physical
  // chip and personal slot even when no legacy cross-project check runs.
  let chip=template?.chip,deviceCode=template?.pinyinDevice;
  for (const {step,info} of all) {
    if (info?.desktop_profile && (cat?.desktop_checks_supported!==true || step.catalogue_revision!==cat.revision ||
        step.stage!=='team-login-desktop' || step.desktop_transport!=='usb' || info.project!=='Debian' ||
        info.execution_mode!=='ai_visual' || info.target!=='desktop' || info.desktop_transport!=='usb' ||
        info.stage!==step.stage || info.case_id!==step.case_id || info.visual_sha256!==step.visual_sha256)) return false;
    if (info?.project==='Debian') {
      if ((info.chip!=='K1' && info.chip!=='K3') || (chip && info.chip!==chip) ||
          typeof info.device_code!=='string' || !info.device_code.trim() || (deviceCode && info.device_code!==deviceCode) ||
          info.personal!==true || info.release_check!==undefined) return false;
      chip=info.chip;
      deviceCode=info.device_code;
    }
    if (!pinyinStep(step)) continue;
    if (!matchesPinyin(step,info,info?.code) || cat?.pinyin_input_supported!==true || cat.revision!==step.catalogue_revision ||
        step.case_id===pinyin.id && (info?.project!==pinyin.project || !validHandoff(step,plan.steps[plan.steps.indexOf(step)+1],info.session_handoff)) ||
        info?.chip==='K1' && cat.debian_release_k1_pinyin!==true) return false;
  }
  if (template?.pinyinDevice) {
    if (rows.length!==1 || !sameBoard(template,preview) || !hasPinyin(template,cat)) return false;
    const {step,info}=rows[0];
    if (step.case_id!==pinyin.id || !isPinyin(step.case_id,step.case_code,step.visual_sha256) || step.stage!=='team-login-desktop' ||
        step.desktop_transport!=='usb' || info?.project!==pinyin.project || info.kind!=='visual' || info.stage!==step.stage ||
        info.desktop_transport!=='usb' || info.target!=='desktop' || info.execution_mode!=='ai_visual' || info.personal!==true ||
        !isPinyin(info.case_id,info.code,info.visual_sha256) || info.session_handoff!==undefined ||
        info.required_system!=='debian' || info.required_desktop!=='gnome') return false;
    return true;
  }
  const expected=template?.chip==='K1' && template.coverage.selected.some(r=>r.project==='K3' && plan.steps[r.step-1]?.kind==='visual');
  if (!rows.length || !expected && !rows.some(({info})=>info?.chip==='K1' && info.project==='K3')) return true;
  if (template && (!expected || !sameBoard(template,preview))) return false;
  const {step:first,info}=rows[0],device=info?.device_code;
  const group=first.stage==='team-setup' ? setupGroup : first.stage==='team-login' ? loginGroup :
    pinyinStep(first) ? [first.case_id] : desktopGroup;
  if (!device?.trim() ||
      rows.length!==group.length && !(group===setupGroup && rows.length===1)) return false;
  return rows.every(({step,info},i)=>{
    const handoff=i===rows.length-1 || group===setupGroup ? undefined :
      group===loginGroup ? (i===0?'verify-empty':'logout') : 'lock';
    return info?.kind==='visual' && info.case_id===step.case_id && info.code===step.case_code &&
      info.chip==='K1' && info.project==='K3' && info.release_check===group[i] && info.device_code===device && info.personal===true &&
      info.stage===first.stage && info.stage===step.stage && info.target==='desktop' && info.desktop_transport==='usb' &&
      info.execution_mode==='ai_visual' && info.session_handoff===handoff && info.visual_sha256===step.visual_sha256 &&
      info.required_system==='debian' && info.required_desktop==='gnome';
  });
}
