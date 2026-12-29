import type {Template} from './team-case-template';

export interface Options {
  single_project?: boolean;
  levels: string[]; domains: string[]; modules: Record<string, string[]>;
  case_types: string[]; priorities: string[]; projects: {code:string; name:string}[];
  library_url: string; verification_url: string;
}
type Target = 'board' | 'pc';
type Source = 'personal' | 'room';
export function hostWarning(en:boolean) {
  return en ? 'The script runs directly on this DeckLab host once per board per round, outside a sandbox. Only run scripts you trust.'
    : '上位机脚本会直接在当前 DeckLab 工位执行，每块板每轮各执行一次，不在沙箱内。请仅运行可信脚本。';
}

export async function readScriptFile(file:File) {
  if (!file.size || file.size > 60 * 1024) throw new Error('请选择不超过 60 KiB 的非空 Shell 脚本。');
  let script:string;
  try {
    script = new TextDecoder('utf-8',{fatal:true}).decode(await file.arrayBuffer()).replace(/\r\n/g,'\n');
  } catch (_) { throw new Error('请使用 UTF-8 编码的脚本文件。'); }
  if (/[\r\0]/.test(script) || !script.trim()) throw new Error('请使用 UTF-8 编码的脚本文件。');
  return {script,target:scriptTarget(script)};
}
export function scriptTarget(script:string):Target {
  // Match the platform's first target marker, including ASCII whitespace.
  const marker = script.split('\n',20).map(line =>
    /^[ \t\v\f]*#[ \t\v\f]*@case\.target[ \t\v\f]+([^ \t\v\f]+)[ \t\v\f]*$/.exec(line)).find(Boolean);
  return marker?.[1].toLowerCase() === 'pc' ? 'pc' : 'board';
}
export async function readTeamScript(file:File) {
  const item=await readScriptFile(file);
  if (!item.script.startsWith('#!/bin/sh\n') || !item.script.includes('##CASE_RESULT##'))
    throw new Error('首行须为 #!/bin/sh，脚本须输出 ##CASE_RESULT##。');
  return item;
}
export function personalCode(value?:string) {
  return !!value && /^pc-[^:\s]+:[1-9]\d{0,4}$/.test(value) && Number(value.split(':')[1]) <= 65535;
}
export interface Step {command:string; expected:string}
interface Fields {
  name:string; level:string; domain:string; module:string; submodule:string; case_type:string;
  priority:string; prerequisite:string; steps:Step[]; projects:string[];
}
export interface Draft extends Fields {code_prefix:string; mode:Target | 'ai_visual'}
export interface Definition extends Fields {
  case_id:number | string; case_code:string; execution_mode:string; owner:string;
  test_environment?:string; remark?:string; special_firmware?:boolean; device_labels?:string[];
  review_status:number; review_comment:string; is_automated:boolean; automation_completed:boolean;
}
export interface Snapshot {
  case:Definition; draft?:Definition; revision:string;
  self_review?:{available:boolean; reason?:string};
}
type Decision = 'pass' | 'reject';
export interface Reviewer {username:string; email:string}
export interface Guide {guide:string; commit:string}
export interface Script {
  found:boolean; case_code:string; content?:string; engine?:string; commit?:string;
  target?:Target | 'unverified'; message?:string; content_sha?:string;
}
export interface VerificationDevice {
  code:string; name:string; chip:string; board_model:string; available:boolean; state:string;
  board_sn?:string; pc_shell?:boolean; reason?:string;
}
export interface DevicePage {
  source?:Source; page:number; page_size:number; total:number;
  devices:VerificationDevice[];
}
export interface Verification {
  case_code:string; verify_id?:string; status:string; stage?:string; terminal?:boolean;
  device_id?:string; runner?:string; verification_error?:string; output?:string;
  merge_status?:string; merge_commit?:string; merge_error?:string;
  script_sync?:'ready'|'missing'|'different'|'unknown'; submitted_sha256?:string; published_sha256?:string;
}
export interface Submission {
  request_id:string; action:'create' | 'update' | 'submit_review' | 'self_review' | 'submit_script';
  case_code?:string; state:'accepted'|'rejected'|'pending'|'unknown'; message?:string;
  case_id?:number|string; effective?:boolean; revision?:string; decision?:Decision; review_status?:number; reviewed_draft?:boolean;
  review_id?:string; review_url?:string; verify_id?:string; status?:string; receipt_warning?:string;
}
export interface Author {
  tab:'new' | 'edit' | 'lookup' | 'review' | 'script';
  busy:string; notice:string; warning:string; dirty:boolean; scriptDirty:boolean; loginRequired?:boolean;
  options?:Options; draft:Draft; code:string; snapshot?:Snapshot;
  reviewers?:Reviewer[]; chosen:string[]; reviewName:string; remark:string;
  reviewMode:'self'|'request'; decision?:Decision; reviewComment:string;
  submission?:Submission; lookup:string; submittedReview?:Submission;
  guide?:Guide; current?:Script; target:Target; script:string;
  boardScope?:string; source:Source; device:string; query:string; devices?:DevicePage; deviceError?:string; loadingDevices?:boolean;
  verification?:Verification; verifyID:string; copiedPrompt?:string; fromLatest?:boolean;
  templates?:Template[]; imported?:boolean;
}
export interface AuthorControls {
  paint():void;
  close():void;
  copy():void;
  local():void;
  reuse(index:number):void;
  edit():void;
  find():void;
  reload():void;
  tab(name:'review'|'script'):void;
  reviewers():void;
  loadScript():void;
  importScript(file:File):void;
  target(value:Target):void;
  source(value:Source):void;
  search(value:string):void;
  devices(page:number):void;
  check():void;
  receipt():void;
  submit():void;
}

export function freshAuthor(code:string): Author {
  return {
    tab:code ? 'review' : 'new', busy:'', notice:'', warning:'', dirty:false, scriptDirty:false, code,
    draft:{name:'',code_prefix:'',mode:'board',level:'',domain:'',module:'',submodule:'',
      case_type:'',priority:'',prerequisite:'',steps:[{command:'',expected:''}],projects:[]},
    lookup:'', chosen:[],reviewName:'', remark:'', reviewMode:'request', reviewComment:'',
    target:'board', script:'', source:'personal', device:'', query:'', verifyID:'',
  };
}

export function caseInput(draft:Draft) {
  const {mode,projects,...fields} = draft;
  return {...fields, execution_mode:mode === 'ai_visual' ? mode : 'script',
    ...(projects.length && {projects}), name:draft.name.trim(), prerequisite:draft.prerequisite.trim(),
    code_prefix:draft.code_prefix.trim().toUpperCase()};
}

export function editable(a:Author) {
  return !!a.snapshot && !a.snapshot.draft && a.snapshot.case.review_status !== 1 &&
    !a.submittedReview && !verifying(a) && !a.scriptDirty;
}

// Keep the reviewed version and labels intact. Only submit fields the editor changed.
export function definitionChanges({case:item,revision}:Snapshot, draft:Draft) {
  const name = draft.name.trim(), prerequisite = draft.prerequisite.trim();
  const steps = draft.steps.map(({command,expected}) => ({command:command.trim(),expected:expected.trim()}));
  const changed = steps.length !== item.steps.length || steps.some(({command,expected},i) =>
    command !== item.steps[i].command || expected !== item.steps[i].expected);
  return {case_code:item.case_code,revision,...(name !== item.name && {name}),
    ...(prerequisite !== (item.prerequisite || '') && {prerequisite}),...(changed && {steps})};
}

export function aiRequest(state:Author) {
  if (state.code) {
    const where = state.target === 'pc' ? '上位机（# @case.target pc）' : '板端';
    return '请为已有用例 ' + state.code + ' 生成' + where + ' Shell 脚本。读取当前用例和脚本规范，按步骤检查预期结果，输出完整脚本供我审核。请勿创建、评审、提交验证或发布。';
  }
  const d = state.draft;
  const kind = d.mode === 'ai_visual' ? '图形 AI' : d.mode === 'pc' ? '上位机 Shell' : '板端 Shell';
  return ['请根据以下需求设计一条 TitanX ' + kind + ' 用例。补全可执行步骤和每步可检查的预期结果，先给出草稿，未经确认请勿创建、自评或送审。',
    '用例名称 ' + d.name, d.prerequisite && '前置条件 ' + d.prerequisite,
    [d.code_prefix,d.level,d.domain,d.module,d.submodule,d.case_type,d.priority,...d.projects].filter(Boolean).join(' / '),
    ...d.steps.map((step,i) => step.command || step.expected ? (i+1) + '. ' + step.command + '\n预期结果 ' + step.expected : ''),
  ].filter(Boolean).join('\n');
}

export function unresolved(state:Author) {
  return state.submission?.state === 'pending' || state.submission?.state === 'unknown';
}
export function waitingForScript(state:Author) {
  const v = state.verification;
  return !!v?.verify_id && v.merge_status === 'merged' && !!v.script_sync && v.script_sync !== 'ready' && !state.scriptDirty;
}
export function verifying(state:Author) {
  if (waitingForScript(state)) return true;
  const v = state.verification;
  return v?.verify_id && (!v.terminal || v.status === 'passed' && (!v.merge_status || ['merging','pending'].includes(v.merge_status)));
}
export function merged(state:Author) {
  return state.verification?.merge_status === 'merged' && !state.scriptDirty;
}
export function personalIssue(device:VerificationDevice, target:Target) {
  if (!personalCode(device.code) || !device.board_sn?.trim()) return '未识别板号，请检查工位接入。';
  if (device.available !== true || device.state !== 'idle') return device.reason || '板卡未空闲或未连接。';
  if (target === 'pc' && device.pc_shell !== true) return device.reason || '本机 Edge 暂不支持个人上位机脚本，请升级工位或选择机房设备';
  return '';
}
export function canVerify(a:Author) {
  if (!a.guide || !a.device || a.current?.engine === 'titan' || verifying(a) || merged(a)) return false;
  if (a.boardScope && (a.source !== 'personal' || a.devices?.devices.find(d => d.code === a.device)?.board_sn !== a.boardScope)) return false;
  if (a.device === 'auto') return a.source === 'room';
  const selected = a.devices?.devices.find(d => d.code === a.device);
  if (!selected) return false;
  return a.source === 'personal' ? a.devices?.source === 'personal' && !personalIssue(selected,a.target)
    : a.devices?.source !== 'personal' && selected.available === true;
}
export function canReview(state:Author) {
  const snapshot = state.snapshot;
  return snapshot && !state.submittedReview && snapshot.case.review_status !== 1 &&
    (snapshot.case.review_status !== 2 || !!snapshot.draft);
}
export function canSelfReview(a:Author) {
  return canReview(a) && a.snapshot?.self_review?.available === true;
}
export function selfReviewReady(a:Author) {
  return canSelfReview(a) && a.reviewMode === 'self' && a.reviewComment.length <= 256 &&
    (a.decision === 'pass' || a.decision === 'reject' && !!a.reviewComment.trim());
}
