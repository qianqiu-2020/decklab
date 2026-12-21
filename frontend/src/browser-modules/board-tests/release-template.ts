import {readPlan,sameBoard,sameStep,type Plan} from './case-plan-model';
import type {Case} from './local-definition';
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
export interface TemplateForm {chip:string;suite:string;rounds:number;verify:string;check:string;usb:boolean}
export interface TemplateResponse extends Target {
  template_id:string;chip:string;suite:string;plan:Plan;
  coverage:{catalogue_count:number;verify_case:boolean;excluded:Record<string,string[]>;
    selected:{id:string;title:string;step:number;project?:string;requires?:string}[]};
}
export function releaseRequest(f:TemplateForm,cases:Case[]) {
  const verify=cases.find(c=>c.id===f.verify && c.kind==='shell' && c.target!=='pc' && c.revision);
  if (f.verify && !verify) throw new Error('核版脚本已变化，请重新选择。');
  return {
    id:'debian-release',chip:f.chip,suite:f.suite,
    ...(aging(f.suite) && {rounds:f.rounds}),
    ...(f.check && {checks:[f.check]}),
    ...(graphical(f.suite) && (f.usb || f.suite==='local-desktop') && {desktop_transport:'usb'}),
    ...(verify && {verify_case:{case_id:verify.id,case_revision:verify.revision}}),
  };
}

// The template produces a draft only. Verify its identity and distinguish
// an excluded check from a tested one. Admission still needs fresh review.
export function checkedTemplate(result:TemplateResponse,board:Target,request:ReturnType<typeof releaseRequest>,checks:ReleaseCheck[]) {
  const invalid=new Error('发版清单、板卡或生成的步骤与所选条件不一致，请重新读取。');
  if (!result || !sameBoard(result,board) || result.template_id!==request.id || result.chip!==request.chip ||
      result.suite!==request.suite || result.coverage?.verify_case!==!!request.verify_case) throw invalid;
  const plan=readPlan(result.plan);
  if (plan.steps.some(step=>step.temporary_upload)) throw invalid;
  const all=new Map(checks.map(c=>[c.id,c.title]));
  const {selected,excluded,catalogue_count}=result.coverage;
  if (!Array.isArray(selected) || !excluded || !all.size || all.size!==catalogue_count ||
      selected.length!==plan.steps.filter(s=>s.kind==='visual'||s.kind==='titanx').length ||
      request.checks && (selected.length!==1 || selected[0].id!==request.checks[0])) throw invalid;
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
    if (graphical(request.suite)) {
      const local=request.suite==='local-desktop';
      const stage=local ? 'login-desktop' : request.suite==='desktop' ? 'team-login-desktop' : 'team-'+request.suite;
      if (s.kind!=='visual' || s.stage!==stage || !s.catalogue_revision || s.desktop_transport!==request.desktop_transport ||
          (local ? s.case_id!==r.id || !!r.project : !s.case_code || !s.visual_sha256 || !s.case_id.startsWith('TX-'))) throw invalid;
    } else {
      if (s.kind!=='titanx' || !s.project || s.project!==r.project || !s.case_code) throw invalid;
      if (s.script_sha256) {
        if (!aging(request.suite) || s.rounds!==request.rounds || s.board_script_sha256) throw invalid;
        verify();
      } else if (!s.board_script_sha256 || s.rounds!==1 || s.project!==request.chip) throw invalid;
    }
    if (r.project && ![request.chip,'Debian-'+request.chip].includes(r.project) ||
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
