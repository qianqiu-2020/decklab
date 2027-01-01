import {sameBoard,validHandoff,type Plan,type Preview} from './case-plan-model';
import type {ReleaseCatalogue, TemplateForm, TemplateResponse, TemplateDraft} from './release-template';

export interface ReleaseLayer {
  key:string; title:string; group_id?:number; checks?:string[]; station?:string[]; daily?:string[];
}
export interface ReleaseGroup {suite:string;layer:string;group_id?:number;checks:string[]}
export interface StationSelection {
  full?:ReleaseGroup[];
  rounds:{'RBT-01':number;'PWR-02':number;aging:number};
  groups:Record<string,number>; layers:ReleaseLayer[]; batch:string[]; system:string[];
}

export function selection(cat?:ReleaseCatalogue) {
  const view=cat?.release_selection,rounds=view?.rounds;
  const short=(n:number)=>Number.isInteger(n) && n>0 && n<500;
  return cat?.debian_release_layers===true && view?.layers?.length===7 && view.batch?.length===8 &&
    rounds?.aging===500 && short(rounds['RBT-01']) && short(rounds['PWR-02']) &&
    view.system?.length===2 && view.groups?.smoke ? view : undefined;
}

export const fullSuite=(suite:string)=>suite==='daily'||suite==='version';
export function fullGroups(cat:ReleaseCatalogue|undefined,suite:string,chip:string) {
  const view=selection(cat),inventory=view?.full;
  if (!view || cat?.debian_release_full!==true || !inventory || !fullSuite(suite)) return;
  const same=(a:string[],b?:string[])=>a.length===b?.length && a.every((id,i)=>id===b[i]);
  const smoke=inventory[0];
  if (smoke?.suite!=='daily-batch' || smoke.group_id!==view.groups.smoke || !same(view.batch,smoke.checks)) return;
  for (const [i,count] of [7,8,10,4,9].entries()) {
    const layer=view.layers[i+1],g=inventory[i+1];
    if (layer?.checks?.length!==count || g?.suite!=='board' || g.layer!==layer.key ||
        !g.group_id || g.group_id!==layer.group_id || !same(layer.checks,g.checks)) return;
  }
  if (suite==='daily') return inventory.slice(0,6);
  if (inventory.length!==16 || inventory[6]?.suite!=='system' || !same(view.system,inventory[6].checks) ||
      inventory[15]?.suite!=='aging' || !same(['RBT-01','PWR-02'],inventory[15].checks) ||
      inventory.slice(6).some(g=>!g.checks?.length || g.group_id!==view.groups[g.suite] ||
        g.suite!=='video-site' && !g.group_id)) return;
  return inventory.filter(g=>(g.suite!=='system'||chip==='K3') && (g.suite!=='video-site'||cat.video_site_available===true));
}

// The stage controls which existing suites are offered. A request never
// expands a layer into lab work or changes a short test to an aging test.
export function layerChoices(view:StationSelection,form:TemplateForm,suites:string[][]) {
  if (form.layer==='all' && view.full?.length) return [[form.phase==='daily'?'daily':'version','完整测试']];
  const layer=view.layers.find(l=>l.key===form.layer);
  if (!layer) return [];
  const options:string[][]=[];
  const add=(key:string,label?:string)=>{
    const title=label || suites.find(([id])=>key===id)?.[1];
    if (title) options.push([key,title]);
  };
  if (layer.checks?.length) add('board','组 '+layer.group_id+' · 板端 '+layer.checks.length+' 项');
  if (layer.daily?.length) add('daily-batch','组 '+view.groups.smoke+' · 完整八项');
  if (layer.key==='kernel') add('smoke','基础三项');
  if (layer.key==='delivery') add('check');
  if (form.phase==='release') {
    for (const suite of layer.station||[]) {
      if (suite==='system') {
        if (form.chip==='K3') add('system','组 '+view.groups.system+' · 系统专项');
      } else if (suite==='pinyin') add('check','拼音输入');
      else if (suite!=='camera') add(suite);
    }
    if (layer.key==='power') for (const k of ['reboot','suspend','release']) add(k);
    if (layer.key==='desktop') add('upgrade-desktop');
  }
  return options;
}

export function layerHint(f:TemplateForm,view:StationSelection) {
  if (f.layer==='power') {
    const r=view.rounds;
    return f.phase==='release' ?
      '工位软件重启、深度挂起唤醒默认各 '+r.aging+' 轮。机房另行执行硬复位、内核直接挂起各 1 次。' :
      '机房每日对每块板执行软件重启 '+r['RBT-01']+' 次，连续完成 '+r['PWR-02']+' 次系统深度挂起和定时唤醒。工位不重复下发。';
  }
  if (f.layer==='delivery') return '工位通过 ADB 核对 Debian。升级后可追加此检查，目标版本和保留数据需另加断言。';
  if (f.suite==='daily-batch') return '组 '+view.groups.smoke+' 跨固件与多媒体两层，八项合批各跑一次。须预装 memtester。';
  if (f.layer==='desktop') return f.phase==='daily' ? '该组需要 Debian GNOME，按组序各跑一次。' :
    '需要 Debian GNOME。相机检查需在现场准备测试卡，从图形用例单独进入。';
  if (f.suite==='system') return '仅限 K3 已安装系统，先运行板端检查，再由上位机核对。';
  if (f.layer==='system' && f.phase==='release' && f.chip!=='K3') return '板端检查不要求 GNOME。发版系统专项仅在 K3 提供。';
  if (f.suite==='board') return '每项执行一次，无需 GNOME。请核对实板型号、个人设备和各项前提。';
  return '';
}

// Reconstruct the exact groups from the separate catalogue response. Never
// silently narrow a full selection or add a host action to the daily plan.
function validFull(plan:Plan,result:TemplateResponse,cat?:ReleaseCatalogue) {
  const groups=fullGroups(cat,result.suite,result.chip);
  const {selected,groups:actual}=result.coverage;
  if (!groups || !Array.isArray(actual) || groups.length!==actual.length) return false;
  let pos=0,batch=0;
  for (const [i,g] of groups.entries()) {
    const got=actual[i],batched=g.suite==='daily-batch' || g.suite==='board';
    if (got?.group_id!==g.group_id || got.suite!==g.suite || got.layer!==g.layer ||
        JSON.stringify(got.checks)!==JSON.stringify(g.checks)) return false;
    if (batched && plan.team_batches?.[batch]?.length!==g.checks.length) return false;
    for (const [j,id] of g.checks.entries()) {
      const r=selected[pos++],s=plan.steps[r?.step-1];
      const host=g.suite==='aging' || g.suite==='system' && j===1;
      if (!s || r.id!==id || r.project!==(id==='PWR-02'?'K3':'Debian') ||
          r.required_desktop!==(batched && g.layer==='desktop'?'gnome':undefined)) return false;
      if (batched && plan.team_batches?.[batch][j]!==r.step) return false;
      if (g.layer==='desktop' && !batched) {
        if (s.kind!=='visual' || s.stage!==(g.suite==='login'?'team-login':'team-login-desktop') ||
            s.desktop_transport!=='usb' || s.catalogue_revision!==cat?.revision || !/^[a-f0-9]{64}$/.test(s.visual_sha256||'') ||
            g.suite==='pinyin' && s.case_id!==id) return false;
      } else if (s.kind!=='titanx' || s.rounds!==(g.suite==='aging'?500:1) ||
                 !/^[a-f0-9]{64}$/.test((host?s.script_sha256:s.board_script_sha256)||'') ||
                 !!(host?s.board_script_sha256:s.script_sha256) || id.startsWith('TX-') && id!=='TX-'+s.case_id) return false;
    }
    if (batched) batch++;
  }
  return batch===plan.team_batches?.length && pos===selected.length;
}

export function validSelection(plan:Plan,result:TemplateResponse,request:{suite:string;layer?:string;checks?:string[]},cat?:ReleaseCatalogue) {
  const {suite}=request;
  if (fullSuite(suite)) return validFull(plan,result,cat);
  if (!['daily-batch','board','system'].includes(suite)) return !plan.team_batches;
  const view=selection(cat);
  if (!view) return false;
  const layer=view.layers.find(l=>l.key===request.layer),daily=suite==='daily-batch';
  const ids=daily ? view.batch : suite==='system' ? view.system : request.checks || layer?.checks;
  const group=daily ? view.groups.smoke : suite==='system' ? view.groups.system : layer?.group_id;
  const {selected}=result.coverage;
  if (!group || group!==result.coverage.group_id || !ids?.length || ids.length!==selected.length ||
      suite==='board' && (!layer?.checks || result.coverage.layer!==layer.key ||
        layer.checks.filter(id=>ids.includes(id)).join(',')!==ids.join(',')) ||
      suite==='system' && result.chip!=='K3' ||
      selected.some((r,i)=>{
        const s=plan.steps[r.step-1];
        const host=suite==='system' && i===1;
        return r.id!==ids[i] || r.project!=='Debian' || s?.kind!=='titanx' || s.rounds!==1 ||
          s.project!=='Debian' || !s.case_code || !/^[a-f0-9]{64}$/.test((host?s.script_sha256:s.board_script_sha256)||'') ||
          !!(host?s.board_script_sha256:s.script_sha256) || r.id.startsWith('TX-') && r.id!=='TX-'+s.case_id ||
          r.required_desktop!==(layer?.key==='desktop' ? 'gnome' : undefined);
      })) return false;
  if (!daily) return !plan.team_batches;
  return plan.team_batches?.length===1 && plan.team_batches[0].length===ids.length &&
    plan.team_batches[0].every((step,i)=>step===selected[i].step);
}

export function confirmedSelection(template:TemplateDraft|undefined,plan:Plan,preview:Preview) {
  if (!template || !fullSuite(template.suite) && !['daily-batch','board','system'].includes(template.suite)) return true;
  if (!sameBoard(template,preview) || preview.steps.length!==plan.steps.length ||
      preview.steps.slice(template.prefix||0).filter(s=>s.kind==='titanx'||s.kind==='visual').length!==template.coverage.selected.length) return false;
  let device='';
  return template.coverage.selected.every(row=>{
    const s=plan.steps[row.step-1],info=preview.steps[row.step-1];
    if (!info?.device_code?.trim() || device && device!==info.device_code) return false;
    device=info.device_code;
    if (info.personal!==true || info.chip!==template.chip || info.case_id!==s.case_id || info.code!==s.case_code ||
        info.project!==row.project || info.required_system!=='debian') return false;
    if (s.kind==='visual') return template.suite==='version' && info.kind==='visual' && info.execution_mode==='ai_visual' &&
      info.target==='desktop' && info.stage===s.stage && info.desktop_transport==='usb' && info.visual_sha256===s.visual_sha256 &&
      info.required_desktop==='gnome' && info.desktop_probe===row.desktop_probe && validHandoff(s,plan.steps[row.step],info.session_handoff);
    return info.kind==='titanx' && info.execution_mode==='script' && info.release_check===row.id &&
      info.required_desktop===row.required_desktop && info.script_sha256===(s.script_sha256||s.board_script_sha256) &&
      (s.script_sha256 ? info.target==='pc' && info.effective===true : info.target==='board');
  });
}
