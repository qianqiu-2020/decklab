import type {Template} from './team-case-template';

export interface Options {
  levels: string[]; domains: string[]; modules: Record<string, string[]>;
  case_types: string[]; priorities: string[]; projects: {code:string; name:string}[];
  library_url: string; verification_url: string;
}
type Target = 'board' | 'pc';
export interface Step {command:string; expected:string}
interface Fields {
  name:string; level:string; domain:string; module:string; submodule:string; case_type:string;
  priority:string; prerequisite:string; steps:Step[]; projects:string[];
}
export interface Draft extends Fields {code_prefix:string; mode:Target | 'ai_visual'}
export interface Definition extends Fields {
  case_id:number | string; case_code:string; execution_mode:string; owner:string;
  review_status:number; review_comment:string; is_automated:boolean; automation_completed:boolean;
}
export interface Snapshot {case:Definition; draft?:Definition; revision:string}
export interface Reviewer {username:string; email:string}
export interface Guide {guide:string; commit:string}
export interface Script {
  found:boolean; case_code:string; content?:string; engine?:string; commit?:string;
  target?:Target | 'unverified'; message?:string;
}
export interface Room {
  page:number; page_size:number; total:number;
  devices:{code:string; name:string; chip:string; board_model:string; available:boolean; state:string}[];
}
export interface Verification {
  case_code:string; verify_id?:string; status:string; stage?:string; terminal?:boolean;
  device_id?:string; runner?:string; verification_error?:string; output?:string;
  merge_status?:string; merge_commit?:string; merge_error?:string;
}
export interface Submission {
  request_id:string; action:'create' | 'submit_review' | 'submit_script';
  case_code?:string; state:'accepted'|'rejected'|'pending'|'unknown'; message?:string;
  review_id?:string; review_url?:string; verify_id?:string; status?:string; receipt_warning?:string;
}
export interface Author {
  tab:'new' | 'lookup' | 'review' | 'script';
  busy:string; notice:string; warning:string; dirty:boolean; scriptDirty:boolean;
  options?:Options; draft:Draft; code:string; snapshot?:Snapshot;
  reviewers?:Reviewer[]; chosen:string[]; reviewName:string; remark:string;
  submission?:Submission; lookup:string; submittedReview?:Submission;
  guide?:Guide; current?:Script; target:Target; script:string;
  device:string; query:string; room?:Room;
  verification?:Verification; verifyID:string; copiedPrompt?:string; fromLatest?:boolean;
  templates?:Template[]; imported?:boolean;
}
export interface AuthorControls {
  paint():void;
  close():void;
  copy():void;
  local():void;
  reuse(index:number):void;
  find():void;
  reload():void;
  tab(name:'review'|'script'):void;
  reviewers():void;
  loadScript():void;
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
    lookup:'', chosen:[],reviewName:'', remark:'', target:'board', script:'', device:'', query:'', verifyID:'',
  };
}

export function caseInput(draft:Draft) {
  const {mode,projects,...fields} = draft;
  return {...fields, execution_mode:mode === 'ai_visual' ? mode : 'script',
    ...(projects.length && {projects}), name:draft.name.trim(), prerequisite:draft.prerequisite.trim(),
    code_prefix:draft.code_prefix.trim().toUpperCase()};
}

export function aiRequest(state:Author) {
  if (state.code) {
    const where = state.target === 'pc' ? '上位机（# @case.target pc）' : '板端';
    return '请为已有用例 ' + state.code + ' 生成' + where + ' Shell 脚本。读取当前用例和脚本规范，按步骤检查预期结果，输出完整脚本供我审核。请勿创建用例、提交验证或发布。';
  }
  const d = state.draft;
  const kind = d.mode === 'ai_visual' ? '图形 AI' : d.mode === 'pc' ? '上位机 Shell' : '板端 Shell';
  return ['请根据以下需求设计一条 TitanX ' + kind + ' 用例。补全可执行步骤和每步可检查的预期结果，先给出草稿，未经确认请勿创建或送审。',
    '用例名称 ' + d.name, d.prerequisite && '前置条件 ' + d.prerequisite,
    [d.code_prefix,d.level,d.domain,d.module,d.submodule,d.case_type,d.priority,...d.projects].filter(Boolean).join(' / '),
    ...d.steps.map((step,i) => step.command || step.expected ? (i+1) + '. ' + step.command + '\n预期结果 ' + step.expected : ''),
  ].filter(Boolean).join('\n');
}

export function unresolved(state:Author) {
  return state.submission?.state === 'pending' || state.submission?.state === 'unknown';
}
export function verifying(state:Author) {
  const v = state.verification;
  return v?.verify_id && (!v.terminal || v.status === 'passed' && (!v.merge_status || ['merging','pending'].includes(v.merge_status)));
}
export function merged(state:Author) {
  return state.verification?.merge_status === 'merged' && !state.scriptDirty;
}
export function canReview(state:Author) {
  const snapshot = state.snapshot;
  return snapshot && !state.submittedReview && snapshot.case.review_status !== 1 &&
    (snapshot.case.review_status !== 2 || !!snapshot.draft);
}
