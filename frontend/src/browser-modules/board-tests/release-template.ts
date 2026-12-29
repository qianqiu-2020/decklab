import {readPlan,sameBoard,sameStep,type Plan,type Preview} from './case-plan-model';
import {isPinyin,matchesPinyin,pinyin,pinyinStep} from './pinyin';
import type {Case} from './local-definition';
import {reviewedVisual,type Details} from './team-catalogue';
import type {Target} from './station-runs';

export const suites=[
  ['release','冒烟与老化'],['check','系统与版本核对'],['smoke','基础冒烟'],['aging','重启与挂起老化'],
  ['reboot','软件重启'],['suspend','挂起与唤醒'],['setup','首次设置'],['login','专用账号登录'],
  ['desktop','登录后桌面'],['local-desktop','本机桌面补充检查'],
];
export const aging=(suite:string)=>['release','aging','reboot','suspend'].includes(suite);
export const graphical=(suite:string)=>['setup','login','desktop','local-desktop'].includes(suite);

export const exclusions:Record<string,string>={
  other_phases:'其他可选检查',release_client:'发版客户端另行检查',manual_sampling:'现场抽测',
  requires_fixture:'需要实物或测试卡',requires_environment:'需要外设或配套环境',
  partial_automation:'尚缺完整自动化步骤',requires_previous_release:'需要上版镜像和保留数据',
};

export interface ReleaseCheck {id:string;title:string;mode:string}
export interface ReleaseCatalogue {
  revision:string;
  debian_release_template?:boolean;
  desktop_usb_supported?:boolean;
  session_handoff_supported?:boolean;
  debian_release_k1_setup?:boolean;
  debian_release_k1_login?:boolean;
  debian_release_k1_desktop?:boolean;
  debian_release_k1_pinyin?:boolean;
  pinyin_input_supported?:boolean;
  initial_user_supported?:boolean;
  test_user?:string;
  release_checks?:ReleaseCheck[];
}
export interface TemplateForm {chip:string;suite:string;rounds:number;verify:string;check:string;usb:boolean}
export interface TemplateResponse extends Target {
  template_id:string;chip:string;suite:string;plan:Plan;
  coverage:{catalogue_count:number;verify_case:boolean;excluded:Record<string,string[]>;
    selected:{id:string;title:string;step:number;project?:string;requires?:string}[]};
}
export interface TemplateDraft extends TemplateResponse {pinyinDevice?:string;pinyinProject?:string}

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
      c.project!=='K3' && c.project!=='Debian' ||
      c.device_state!=='idle' || !c.device_code?.trim() || c.desktop_usb_available!==true ||
      c.required_system!=='debian' || c.required_desktop!=='gnome' || !/^[a-f0-9]{64}$/.test(revision))
    throw new Error('请核对拼音专项的原用例、所属项目、个人设备和 USB 桌面授权。');
  const steps=[...plan.steps];
  steps.push({kind:'visual',stage:'team-login-desktop',case_id:pinyin.id,case_code:c.code,
    visual_sha256:c.visual_sha256,catalogue_revision:revision,desktop_transport:'usb'});
  if (plan.steps[1]) steps.push({...plan.steps[1]});
  return {plan:readPlan({name:plan.name+' · 拼音专项',steps}),pinyinDevice:c.device_code,pinyinProject:c.project};
}

export function releaseRequest(f:TemplateForm,cases:Case[],cat?:ReleaseCatalogue) {
  const verify=cases.find(c=>c.id===f.verify && c.kind==='shell' && c.target!=='pc' && c.revision);
  if (f.verify && !verify) throw new Error('核版脚本已变化，请重新选择。');
  const group=k1Group(f,cat),invalid=new Error('请重新选择检查范围。');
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
    ...(aging(f.suite) && {rounds:f.rounds}),
    ...(checks && {checks}),
    ...(graphical(f.suite) && (f.usb || f.suite==='local-desktop') && {desktop_transport:'usb'}),
    ...(verify && {verify_case:{case_id:verify.id,case_revision:verify.revision}}),
  };
}

// The template produces a draft only. Verify its identity and distinguish
// an excluded check from a tested one. Admission still needs fresh review.
export function checkedTemplate(result:TemplateResponse,board:Target,request:ReturnType<typeof releaseRequest>,checks:ReleaseCheck[],cat?:ReleaseCatalogue) {
  const invalid=new Error('发版清单、板卡或生成的步骤与所选条件不一致，请重新读取。');
  if (!result || !sameBoard(result,board) || result.template_id!==request.id || result.chip!==request.chip ||
      result.suite!==request.suite || result.coverage?.verify_case!==!!request.verify_case) throw invalid;
  const plan=readPlan(result.plan);
  if (plan.steps.some(step=>step.temporary_upload)) throw invalid;
  const all=new Map(checks.map(c=>[c.id,c.title]));
  const {selected,excluded,catalogue_count}=result.coverage;
  if (!Array.isArray(selected) || !excluded || !all.size || all.size!==catalogue_count ||
      selected.length!==plan.steps.filter(s=>s.kind==='visual'||s.kind==='titanx').length ||
      request.checks && (selected.length!==request.checks.length || selected.some((r,i)=>r.id!==request.checks![i]))) throw invalid;
  const group=k1Group({...request,usb:request.desktop_transport==='usb'},cat);
  const shared=group && request.checks && (request.suite==='setup' && selected.length===1 || selected.length===group.length) &&
    selected.every((r,i)=>r.id===group[i] && r.project==='K3');
  if (!sameStep(plan.steps[0],{kind:'check',systems:['debian'],channels:['adb'],retries:3,wait_seconds:180}) ||
      (request.suite==='check')!==(selected.length===0)) throw invalid;
  const pinned = request.verify_case;
  let next=1;
  function verify() {
    if (!pinned || plan.steps[next-1]?.kind==='shell') return;
    if (!sameStep(plan.steps[next++],{kind:'shell',...pinned,channels:['adb']})) throw invalid;
  }
  verify();
  for (const r of selected) {
    const s=plan.steps[r.step-1];
    if (all.get(r.id)!==r.title || !s || !s.case_id) throw invalid;
    // The shared smoke and RTC definitions stay with K3. Reboot always
    // uses the selected chip's own eMMC or UFS definition.
    const sharedScript=request.chip==='K1' && r.project==='K3' && s.kind==='titanx' &&
      (s.script_sha256 ? r.id==='PWR-02' : ['SYS-08','SYS-09','SYS-11'].includes(r.id));
    if (graphical(request.suite)) {
      const local=request.suite==='local-desktop';
      const stage=local ? 'login-desktop' : request.suite==='desktop' ? 'team-login-desktop' : 'team-'+request.suite;
      if (s.kind!=='visual' || s.stage!==stage || !s.catalogue_revision || s.desktop_transport!==request.desktop_transport ||
          shared && (s.catalogue_revision!==cat?.revision || !/^[a-f0-9]{64}$/.test(s.visual_sha256 || '')) ||
          (local ? s.case_id!==r.id || !!r.project : !r.project || !s.case_code || !s.visual_sha256 || !s.case_id.startsWith('TX-'))) throw invalid;
    } else {
      if (s.kind!=='titanx' || !s.project || s.project!==r.project || !s.case_code) throw invalid;
      if (s.script_sha256) {
        if (!aging(request.suite) || s.rounds!==request.rounds || s.board_script_sha256) throw invalid;
        verify();
      } else if (!s.board_script_sha256 || s.rounds!==1 || s.project!==request.chip && !sharedScript) throw invalid;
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
  const rows=(preview.expanded_steps||plan.steps).flatMap((step,i)=>step.kind==='visual' ? [{step,info:preview.steps[i]}] : []);
  if (template && graphical(template.suite) && template.suite!=='local-desktop') {
    if (!sameBoard(template,preview) || rows.length!==template.coverage.selected.length ||
        rows.some(({step,info},i)=>info?.project!==template.coverage.selected[i].project ||
          info?.case_id!==step.case_id || info?.code!==step.case_code || info?.visual_sha256!==step.visual_sha256)) return false;
  }
  // Debian owns cases for both chips. The station returns the physical
  // chip and personal slot even when no legacy cross-project check runs.
  let chip=template?.chip,deviceCode=template?.pinyinDevice;
  for (const {step,info} of rows) {
    if (info?.project==='Debian') {
      if ((info.chip!=='K1' && info.chip!=='K3') || (chip && info.chip!==chip) ||
          typeof info.device_code!=='string' || !info.device_code.trim() || (deviceCode && info.device_code!==deviceCode) ||
          info.personal!==true || info.release_check!==undefined) return false;
      chip=info.chip;
      deviceCode=info.device_code;
    }
    if (!pinyinStep(step)) continue;
    if (!matchesPinyin(step,info,info?.code) || cat?.pinyin_input_supported!==true || cat.revision!==step.catalogue_revision ||
        info?.chip==='K1' && info.project==='K3' && cat.debian_release_k1_pinyin!==true) return false;
  }
  if (template?.pinyinDevice) {
    if (rows.length!==1 || !sameBoard(template,preview) || !hasPinyin(template,cat)) return false;
    const {step,info}=rows[0];
    if (!isPinyin(step.case_id,step.case_code,step.visual_sha256) || step.stage!=='team-login-desktop' ||
        step.desktop_transport!=='usb' || (info?.project!==template.pinyinProject || !['Debian','K3'].includes(info?.project || '')) || info.kind!=='visual' || info.stage!==step.stage ||
        info.desktop_transport!=='usb' || info.target!=='desktop' || info.execution_mode!=='ai_visual' || info.personal!==true ||
        !isPinyin(info.case_id,info.code,info.visual_sha256) || info.session_handoff!==undefined ||
        info.required_system!=='debian' || info.required_desktop!=='gnome') return false;
    if (template.pinyinProject==='Debian') return true;
    if (template.chip==='K3') return info.chip===undefined && info.release_check===undefined && info.device_code===undefined;
  }
  const expected=template?.chip==='K1' && (!!template.pinyinDevice || template.coverage.selected.some(r=>r.project==='K3'));
  if (!rows.length || !expected && !rows.some(({info})=>info?.chip==='K1' && info.project==='K3')) return true;
  if (template && (!expected || !sameBoard(template,preview))) return false;
  const {step:first,info}=rows[0],device=info?.device_code;
  const group=first.stage==='team-setup' ? setupGroup : first.stage==='team-login' ? loginGroup :
    first.case_id===pinyin.id ? [pinyin.id] : desktopGroup;
  if (!device?.trim() || template?.pinyinDevice && template.pinyinDevice!==device ||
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
