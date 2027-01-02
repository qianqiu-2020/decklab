import {diskMedia} from '../flashing/evidence/storage-inventory';
import type {Case} from './local-definition';
import type {Details} from './team-catalogue';
import type {Target} from './station-runs';
import type {BoardTask} from './run-model';

export type Channel = 'serial'|'ssh'|'adb';
export const routes:Channel[] = ['adb','ssh','serial'];
interface TemporaryUpload {request_id:string; sha256:string; boot_id:string; size:number}
export interface PlanImage {
  task_id:string; name:string; sha256:string; firmware_sha256?:string;
  system_disk?:string; kernel?:string; version_id?:string; build_id?:string; image_version?:string;
  case_id?:string; case_revision?:number;
}
export interface Step {
  after_flash?:true;
  image_task_id?:string;
  temporary_upload?:TemporaryUpload;
  kind:'mixed'|'local'|'shell'|'pc'|'titanx'|'visual'|'check'|'flash';
  case_id?:string; case_code?:string; case_revision?:number; rounds?:number;
  project?:string; script_sha256?:string; board_script_sha256?:string; visual_sha256?:string;
  stage?:string; initial_user_run_id?:string; catalogue_revision?:string; desktop_transport?:'usb';
  systems?:string[]; channels?:Channel[]; retries?:number; wait_seconds?:number;
  artifact_id?:string; firmware_artifact_id?:string; verify?:string; target_storage?:string; skip_ec?:boolean;
}
export interface Plan {name:string; steps:Step[]; team_batches?:number[][]}
export interface Preview extends Target {team_batches?:number[][]; review:string; steps:Summary[]; expanded_steps?:Step[]; writes_disk:boolean}
export type SessionHandoff = 'verify-empty'|'lock'|'logout';
export interface Environment { required_system?:string; required_desktop?:string }
export function environmentText(info?:Environment) {
  if (info?.required_system!=='debian') return '';
  return info.required_desktop==='gnome' ? '仅限 Debian GNOME' : '仅限 Debian';
}
export interface Summary extends Environment {
  after_flash?:true;
  stage?:string; setup_profile?:string; desktop_profile?:string; desktop_probe?:string; initial_user_run_id?:string; chip?:string; release_check?:string; visual_sha256?:string;
  team_batch?:number; batch_index?:number; device_code?:string; personal?:boolean; effective?:boolean; total_rounds?:number;
  temporary_role?:'prepare'|'test'|'cleanup'; temporary_upload?:TemporaryUpload; temporary_command_sha256?:string;
  case_id?:string;
  mixed_name?:string; mixed_id?:string; mixed_revision?:number; mixed_step?:number;
  desktop_transport?:'usb';
  session_handoff?:SessionHandoff;
  fixture?:string;
  code?:string; skip_ec?:boolean; target_storage?:string; verify?:string;
  kind:Step['kind']; name?:string; title?:string; revision?:number; target?:string;
  execution_mode?:string; script_channels?:string[]; project?:string; script_sha256?:string; image?:Image|PlanImage; firmware?:Image; wiring_revision?:string;
}
export interface Image {id:string; name:string; sha256:string; state?:string; preparation_task?:Pick<import('../image-store/model').ImageTask,'state'|'flash'>}
export interface Dispatch {
  boot_id?:string; lease_generation?:number; reservation_id?:string;
  channel:string; command_index?:number; retry?:boolean; switched_from?:string; reason?:string;
  status:string; outcome?:string; request_id?:string; task_id?:string; run_id?:string; platform_task_id?:number; task_case_id?:number;
  started:number; finished?:number; http_status?:number; exit_code?:number; purpose?:string; matched?:boolean;
}
export interface Report extends Summary {
  pinyin_input_confirmed?:boolean;
  platform_created?:boolean; task_case_id?:number; job_id?:string;
  temporary_stopped?:boolean; upload_task_id?:string; upload_lease_generation?:number; upload_reservation_id?:string;
  exit_code?:number;
  dispatch_check?:'directory-retrying'|'directory-recovered'|'directory-unavailable'|'identity-changed'|'authorization-changed'|'cancelled';
  directory_retries?:number;
  session_handoff_confirmed?:boolean; desktop_cleanup_confirmed?:boolean; lease_released?:boolean;
  login_boot_id?:string; login_session?:string;
  desktop_connection?:DesktopConnection;
  case_code?:string; ec_state?:string; ec_result?:string;
  step:number; state:string; started:number; finished?:number; attempts?:Dispatch[];
  os_id?:string; image_version_matched?:boolean; image_disk_matched?:boolean; root_disk_bus?:string;
  message?:string; release_pending?:boolean; completed_rounds?:number; total_rounds?:number;
  plan_id?:string; original_generation?:string; target_generation?:string; target_id?:string; write_result?:string; verify_result?:string; boot_result?:string;
  component_results?:{nor?:FlashComponentReceipt;system?:FlashComponentReceipt};
}
export interface Run {
  board:Target; request_id:string; task_id?:string; task?:BoardTask; summary?:BoardTask; rejected?:boolean;
  error?:string; checking?:boolean; cancelling?:boolean;
}

export function localStep(item:Case):Step {
  if (item.kind==='mixed') return {kind:'mixed',case_id:item.id,case_revision:item.revision};
  return item.kind === 'shell' ? {kind:item.target==='pc'?'pc':'shell',case_id:item.id,case_revision:item.revision} :
    {kind:'local',case_id:item.id,rounds:1};
}
export function teamStep(item:Details['case'], rounds:number, project?:string):Step {
  return {kind:'titanx',case_id:String(item.id),...(item.code && {case_code:item.code}),rounds,...(project && {project}),
    ...(item.target==='pc' && {script_sha256:item.script_sha256}),
    ...(item.target==='board' && {board_script_sha256:item.script_sha256}),
    ...(item.execution_mode==='ai_visual' && {visual_sha256:item.visual_sha256})};
}

const names:Record<string,string> = {
  adb:'ADB',ssh:'SSH',serial:'串口',desktop:'远程桌面',titanx:'TitanX',
  'hardware-enter-download':'进入刷机模式','flash-preview':'预览写入范围',flash:'写入与校验',
};
export function channelName(code:string) {return names[code] || code;}
export interface DesktopConnection {provider:string; transport?:string; boot_id?:string}
export function usbDesktopStage(stage?:string) {
  return stage==='login-desktop' || stage==='team-setup' || stage==='team-login' || stage==='team-login-desktop';
}
export function desktopEvidence(request?:string, connection?:DesktopConnection, showBoot=true) {
  const via = connection?.transport;
  if (!request && !via) return '';
  const actual = via==='usb' ? 'USB' : via==='network' ? '网络' : via;
  return [request==='usb' && '指定 USB',actual ? '实际连接 '+actual : '未确认桌面连接',
    actual && connection?.provider?.toUpperCase(),
    showBoot && connection?.boot_id && '启动编号 '+connection.boot_id].filter(Boolean).join(' · ');
}
export function validHandoff(step:Step,next:Step|undefined,action?:SessionHandoff) {
  const login=(s?:Step)=>s?.kind==='visual' && (s.stage==='team-login'||s.stage==='team-login-desktop'||s.stage==='login-desktop');
  if (!login(step) || !login(next)) return action===undefined;
  return action===(next?.stage==='team-login' ? 'logout' : 'lock') ||
    step.stage==='team-login' && action==='verify-empty';
}
export function handoffText(action:SessionHandoff) {
  switch (action) {
    case 'verify-empty':return '确认没有图形用户会话';
    case 'lock':return '锁定本计划的专用会话，下一步恢复同一桌面';
    case 'logout':return '注销本计划的专用会话，下一步重新登录';
  }
}
export function cleanupText(info:Pick<Report,'session_handoff'|'session_handoff_confirmed'|'desktop_cleanup_confirmed'|'lease_released'>) {
  const status=(v?:boolean)=>v===true?'已确认':'待核实';
  return [info.session_handoff && handoffText(info.session_handoff)+'（'+status(info.session_handoff_confirmed)+'）',
    info.desktop_cleanup_confirmed!=null && '关闭远程桌面'+status(info.desktop_cleanup_confirmed),
    info.lease_released!=null && '归还板卡'+status(info.lease_released)].filter(Boolean).join(' · ');
}
export function stageName(stage?:string) {
  switch (stage?.replace(/^team-/,'')) {
    case 'setup': return '首次设置';
    case 'login': return '登录页';
    case 'login-desktop': return '先登录，再进桌面';
    default: return '已登录桌面';
  }
}
export function isPlanImage(image?:Image|PlanImage|null):image is PlanImage {
  if (!image || typeof image!=='object' || !('task_id' in image)) return false;
  const digest=(s:unknown)=>typeof s==='string' && /^[0-9a-f]{64}$/.test(s);
  return typeof image.task_id==='string' && /^[a-f0-9]{24}$/.test(image.task_id) &&
    typeof image.name==='string' && !!image.name.trim() && image.name.length<=512 && !/[\\/?#\x00-\x1f\x7f]/.test(image.name) &&
    (image.system_disk===undefined || typeof image.system_disk==='string' && /^(mmc|scsi|nvme|usb):[0-3]$/.test(image.system_disk)) &&
    digest(image.sha256) && (image.firmware_sha256===undefined || digest(image.firmware_sha256)) &&
    [image.kernel,image.version_id,image.build_id,image.image_version].every(s=>s===undefined ||
      typeof s==='string' && /^[a-zA-Z0-9][a-zA-Z0-9._:+~-]{0,100}$/.test(s)) &&
    (image.case_id===undefined && image.case_revision===undefined || !!image.firmware_sha256 &&
      typeof image.case_id==='string' && /^shell-[0-9a-f]{24}$/.test(image.case_id) &&
      Number.isSafeInteger(image.case_revision) && image.case_revision!>0);
}
export function imageChecks(image:PlanImage) {
  const labels=[image.version_id ? 'Debian '+image.version_id : 'Debian 系统标识',
    image.build_id && '构建号 '+image.build_id,image.image_version && '镜像版本 '+image.image_version,
    image.kernel && '内核 '+image.kernel].filter(Boolean);
  if (image.system_disk) labels.push('启动盘类型 '+diskMedia[image.system_disk.split(':')[0]]);
  if (image.case_id) labels.push('启动项、软件包和固件');
  return labels.length===1 && !image.version_id ? '本次仅核对 Debian 系统标识' : '核对 '+labels.join(' · ');
}
// Copy only unfinished work, but always recheck the original image first.
// A verifier immediately before the next item serves as the opening verifier.
export function pendingSteps(steps:Step[],done:number) {
  const pending=steps.slice(done);
  if (steps.slice(0,done+1).some(s=>s.after_flash)) throw new Error('刷机已完成，请先核对原任务的启动盘和刷机记录。');
  const [gate,verify]=steps;
  if (!gate?.image_task_id || !done || !pending.length) return pending;
  if (verify?.image_task_id && !pending[0].image_task_id) pending.unshift(verify);
  return [gate,...pending];
}
export function stepName(s:Step) {
  if (s.after_flash) return '核对刚刷入的 Debian 系统';
  if (s.image_task_id) return s.kind==='check' ? '核对 Debian 系统' : '核对启动介质、内核、软件包和固件';
  if (s.kind==='flash') return '刷写系统镜像';
  if (s.kind==='check') return '核对操作系统';
  if (s.case_id==='reboot-aging') return '软件重启老化';
  if (s.case_id==='rtc-wake') return '深度挂起与 RTC 唤醒';
  return (s.kind==='titanx' ? 'TitanX #' : '') + (s.case_id || '选择用例') + (s.case_code ? ' · '+s.case_code : '');
}
export function stepChannels(step:Step) {return step.channels?.length ? step.channels : routes;}
export function routeText(step:Step, meta?:Summary) {
  switch (step.kind) {
    case 'mixed':return '脚本与 AI · 各步骤独立选路';
    case 'check':
    case 'shell':return '板端 · ' + stepChannels(step).map(channelName).join(' → ');
    case 'pc':return '上位机 · 本机调试 · ' + (meta?.script_channels?.map(channelName).join('、') || '脚本选路');
    case 'local':return '板端 · ADB 下发，串口回收';
    case 'visual':return '上位机 · DeckLab AI → 远程桌面' + (step.desktop_transport==='usb' ? '（仅 USB）' : '');
    case 'titanx':
      if (step.visual_sha256) return '上位机 · TitanX AI → 远程桌面';
      if (step.script_sha256 || meta?.target==='pc') {
        return '上位机 · ' + (meta?.script_channels?.map(channelName).join('、') || '脚本选路');
      }
      return step.board_script_sha256 || meta?.target==='board' ? '板端 · TitanX 选路' : 'TitanX 调度';
    case 'flash':return '上位机 · USB → ' + (step.target_storage || '待选盘');
  }
}
export function conditionText(step:Step, info?:Environment) {
  if (step.after_flash) return '本次刷机回执、启动盘类型和可读版本一致';
  if (step.kind==='mixed') return '按保存的版本逐步通过';
  const os=step.systems?.join(' / ');
  const verify = step.verify==='required' ? '写入并回读校验' : step.verify==='if-supported' ? '支持时回读' : '不回读';
  const parts = step.kind==='check' ? [os || '填写系统 ID'] :
    [os,step.kind==='flash' ? (step.firmware_artifact_id?'固件与系统 · ':'')+verify+
        (step.skip_ec?' · 保留 EC':' · 按镜像和板型判断是否更新 EC')+' · 复位' :
      step.kind==='visual' ? stageName(step.stage) + ' · 断言通过' :
        step.kind==='pc' ? '上位机断言及板端命令通过' : step.kind==='shell' ? '退出码为 0，匹配预期' : (step.rounds || 1)+' 轮通过'];
  if (step.systems?.length && step.kind!=='check' && step.kind!=='shell') parts.push('系统检查走 '+stepChannels(step).map(channelName).join(' → '));
  const required=environmentText(info);
  if (required) parts.unshift(required);
  return parts.filter(Boolean).join(' · ');
}

// Plans travel unchanged between the UI, HTTP and MCP. Do not import arbitrary
// properties or preserve an exported board selector, access grant or review.
const strings = ['case_id','script_sha256','board_script_sha256','visual_sha256','project','stage','catalogue_revision',
  'artifact_id','firmware_artifact_id','verify','target_storage'];
const numbers = ['case_revision','rounds','retries','wait_seconds'];
function uploadKey(value?:TemporaryUpload) {
  if (!value || Object.keys(value).length!==4 || typeof value.request_id!=='string' ||
      typeof value.sha256!=='string' || typeof value.boot_id!=='string' ||
      !/^[0-9a-f]{32}$/.test(value.request_id) || !/^[0-9a-f]{64}$/.test(value.sha256) ||
      !/^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$/.test(value.boot_id) ||
      !Number.isSafeInteger(value.size) || value.size<1 || value.size>1073741824) return '';
  return [value.request_id,value.sha256,value.boot_id,value.size].join('/');
}
export function temporaryLabel(role:NonNullable<Summary['temporary_role']>) {
  return {prepare:'准备临时文件',test:'使用临时文件',cleanup:'清理临时文件'}[role];
}
export function matchesUpload(steps:Step[],i:number,info:Summary) {
  const test=[i+1,i,i-1].find(j=>steps[j]?.temporary_upload);
  if (test===undefined) return info.temporary_role===undefined && info.temporary_upload===undefined && info.temporary_command_sha256===undefined;
  const key=uploadKey(steps[test].temporary_upload),step=steps[i];
  if (!key || key!==uploadKey(info.temporary_upload) || info.kind!==step.kind || step.case_id!==info.case_id ||
      info.temporary_role!==['prepare','test','cleanup'][i-test+1]) return false;
  if (i===test) return info.target==='board' && info.execution_mode==='script' && info.project===step.project &&
    info.script_sha256===step.board_script_sha256 && info.temporary_command_sha256===undefined;
  return step.kind==='shell' && step.case_revision===info.revision && /^[a-f0-9]{64}$/.test(info.temporary_command_sha256 || '');
}
export const maxPlanSteps=96;
export function readPlan(input:unknown):Plan {
  const invalid = new Error('请使用计划 JSON。仅支持用例和镜像引用，不能包含授权、命令或登录信息。');
  const p = input as Plan;
  if (!p || typeof p.name!=='string' || !p.name.trim() || Array.from(p.name).length>80 || !Array.isArray(p.steps) ||
      p.steps.length>maxPlanSteps || p.steps.length>32 && p.steps.some(s=>s?.kind==='mixed') || Object.keys(p).some(k=>k!=='name' && k!=='steps' && k!=='team_batches')) throw invalid;
  const image=p.steps[0]?.image_task_id;
  for (const [i,step] of p.steps.entries()) {
    if (!step || !['mixed','check','local','shell','pc','titanx','visual','flash'].includes(step.kind)) throw invalid;
    if (image && (step.kind==='flash' || step.kind==='mixed')) throw invalid;
    if (step.kind==='mixed' && (!/^mixed-[0-9a-f]{24}$/.test(step.case_id || '') ||
        !step.case_revision || step.case_revision<1 || Object.keys(step).length!==3)) throw invalid;
    for (const [k,v] of Object.entries(step)) {
      if (k==='after_flash' && v===true && step.kind==='check' && !step.image_task_id &&
          p.steps[i-1]?.kind==='flash' && step.systems?.length===1 && step.systems[0]==='debian' &&
          step.channels?.length===1 && step.channels[0]==='adb') continue;
      if (k==='image_task_id' && typeof v==='string' && /^[a-f0-9]{24}$/.test(v) && v===image &&
          step.channels?.length===1 && step.channels[0]==='adb' && (i===0 ? step.kind==='check' &&
          step.systems?.length===1 && step.systems[0]==='debian' : step.kind==='shell' &&
          !step.systems?.length && !step.retries && !step.wait_seconds)) continue;
      if (k==='temporary_upload'  && step.kind==='titanx' && uploadKey(step.temporary_upload)) continue;
      if (k==='initial_user_run_id' && step.kind==='visual' && step.desktop_transport==='usb' &&
          (step.stage==='team-login' || step.stage==='team-login-desktop') && typeof v==='string' && /^[a-f0-9]{32}$/.test(v)) continue;
      if (k==='desktop_transport' && step.kind==='visual' && usbDesktopStage(step.stage) && v==='usb') continue;
      if (k==='skip_ec' && step.kind==='flash' && typeof v==='boolean') continue;
      if (k==='case_code' && (step.kind==='titanx' || step.kind==='visual' && typeof step.stage==='string' && step.stage.startsWith('team-')) &&
          typeof v==='string' && v.length>0 && v.length<=100 && v.trim()===v && !/[\x00-\x1f\x7f-\x9f]/.test(v)) continue;
      if (k==='kind' || strings.includes(k) && typeof v==='string' && /^[a-zA-Z0-9_.:-]{0,128}$/.test(v) ||
          numbers.includes(k) && Number.isSafeInteger(v) || k==='channels' && Array.isArray(v) && v.length<=3 && new Set(v).size===v.length && v.every(x=>routes.includes(x)) ||
          k==='systems' && Array.isArray(v) && v.length<=12 && v.every(x=>typeof x==='string' && /^[a-z0-9][a-z0-9_.-]{0,63}$/.test(x))) continue;
      throw invalid;
    }
  }
  const initial=p.steps.find(step=>step.initial_user_run_id)?.initial_user_run_id;
  if (initial) {
    let started=false,ended=false;
    for (const step of p.steps) {
      if (step.kind==='visual') {
        if (ended || step.initial_user_run_id!==initial) throw new Error('同组图形步骤须连续使用同一次建号结果。');
        started=true;
      } else {
        if (step.kind==='flash'||step.kind==='mixed') throw new Error('建号后请在同一次启动中单独运行登录或桌面组。');
        ended=started;
      }
    }
  }
  if (!validGroups(p)) throw new Error('请检查合批步骤的顺序、项目、原码、脚本摘要与轮数。');
  return p;
}

// The user explicitly chooses each group. Do not combine imports or defaults.
function validGroups(p:Plan) {
  if (p.team_batches===undefined) return true;
  if (!Array.isArray(p.team_batches) || !p.team_batches.length || p.steps.some(s=>s.kind==='mixed')) return false;
  let last=0;
  return p.team_batches.every(group=>{
    if (!Array.isArray(group) || group.length<2 || group.length>16) return false;
    const ids=new Set<string>(),codes=new Set<string>();
    let total=0;
    return group.every((n,i)=>{
      if (!Number.isSafeInteger(n) || n<=last || n!==group[0]+i) return false;
      last=n;
      const s=p.steps[n-1];
      if (s?.kind!=='titanx' || !s.project || s.project!==p.steps[group[0]-1].project ||
          !/^[A-Za-z0-9][A-Za-z0-9_-]{0,31}$/.test(s.project) || !s.case_id || !/^[1-9][0-9]{0,14}$/.test(s.case_id) ||
          !s.case_code || !/^[A-Za-z0-9._:-]{1,100}$/.test(s.case_code) || !/^[a-f0-9]{64}$/.test(s.board_script_sha256||'') ||
          s.script_sha256 || s.visual_sha256 || s.systems?.length || s.temporary_upload || !s.rounds ||
          !Number.isSafeInteger(s.rounds) || s.rounds<1 || ids.has(s.case_id) || codes.has(s.case_code.toLowerCase())) return false;
      ids.add(s.case_id);
      codes.add(s.case_code.toLowerCase());
      total+=s.rounds;
      return total<=100;
    });
  });
}

// Add the current step to its immediate predecessor. All positions are
// one-based and refer to the original plan, never the visible subset.
export function joinPrevious(p:Plan,n:number) {
  if (n<2 || p.team_batches?.some(g=>g.includes(n))) return;
  const groups=(p.team_batches||[]).map(g=>[...g]);
  const previous=groups.find(g=>g.includes(n-1));
  if (previous) previous.push(n);
  else groups.push([n-1,n]);
  groups.sort((a,b)=>a[0]-b[0]);
  if (validGroups({...p,team_batches:groups})) return groups;
}

export function confirmedGroups(plan:Plan,preview:Preview) {
  if (JSON.stringify(plan.team_batches)!==JSON.stringify(preview.team_batches)) return false;
  let device='';
  return preview.steps.every((info,i)=>{
    const b=plan.team_batches?.findIndex(g=>g.includes(i+1)) ?? -1;
    if (b<0) return info.team_batch===undefined && info.batch_index===undefined;
    const s=plan.steps[i];
    if (!info.device_code || device && device!==info.device_code) return false;
    device=info.device_code;
    return info.team_batch===b+1 && info.batch_index===plan.team_batches![b].indexOf(i+1)+1 &&
      info.total_rounds===s.rounds && info.personal===true && info.kind==='titanx' && info.target==='board' &&
      info.execution_mode==='script' && info.case_id===s.case_id && info.code===s.case_code &&
      info.project===s.project && info.script_sha256===s.board_script_sha256;
  });
}
// Go omits zero-valued optional fields when it stores an approved step.
export function sameStep(a:Step,b:Step) {
  const comparable=(v:unknown)=>v===0 || v===false || v==='' || Array.isArray(v) && !v.length ? undefined : JSON.stringify(v);
  return !!a && !!b && Object.keys({...a,...b}).every(k=>
    k==='temporary_upload' ? uploadKey(a.temporary_upload)===uploadKey(b.temporary_upload) : comparable(a[k as keyof Step])===comparable(b[k as keyof Step]));
}
export function sameBoard(board:Target, other:Target) {
  return board.serial===other.serial && board.key===other.key && board.connection_id===other.connection_id;
}
export function checkedTask(row:Run, task:BoardTask) {
  return !!task && task.kind==='case-plan' && (!row.task_id || row.task_id===task.id) &&
    row.request_id===task.request_id && task.board_targets?.length===1 && task.board_targets[0]===row.board.serial &&
    task.targets?.length===1 && task.targets[0]?.serial===row.board.serial && task.targets[0]?.connection_id===row.board.connection_id;
}
