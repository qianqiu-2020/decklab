import {conditionText, handoffText, routeText, stepName, type Plan, type Step, type Summary} from '../board-tests/case-plan-model';
import {toolLabel} from './turn-trace';

interface Definition {
  name?: string; title?: string; step?: number; id?: string; revision?: number; timeout?: number;
  script?: string; prerequisite?: string; steps?: string; assertion?: string; desktop?: string;
  step_pairs?: {command:string; expected:string}[];
}
interface Proposal extends Omit<Definition, 'steps'> {
  case_id?: string; case_code?: string; code_prefix?: string; version?: number;
  target?: string; execution_mode?: string; projects?: string[]; device_code?: string;
  review_name?: string; reviewers?: string[]; remark?: string; script_sha256?: string;
  plan?: Plan; expanded_steps?: Step[]; definitions?: Definition[];
  steps?: string | Step[] | Summary[] | Definition['step_pairs'];
}
export interface CaseApproval {
  approval_id: string; tool: string; arguments: Proposal;
  key: string; serial: string; connection_id: string; request_id?: string;
}

const choices: Record<string, [string, string]> = {
  save_local_test_case: ['保存到本机用例库。编辑已有用例会生成新版本。', '确认保存'],
  save_visual_case: ['保存 AI 执行步骤和断言，暂不操作桌面。', '确认保存'],
  run_test_plan: ['按下列顺序在当前板卡执行。停止本轮不会取消先前已受理的任务。', '开始试跑'],
  create_team_test_case: ['将定义和适用项目写入 TitanX 共享用例库。脚本验证和评审需另行确认。', '创建定义'],
  submit_team_test_case_script: ['提交脚本并在当前板卡验证，设备可能重启。验证成功后 TitanX 可自动合入脚本，供团队使用。', '提交并验证'],
  submit_team_test_case_review: ['向所列评审人提交本版用例。评审结果以 TitanX 回执为准。', '提交评审'],
};

function reviewContent(action: CaseApproval) {
  const {h} = window.preact;
  const a = action.arguments;
  const row = (label:string, value?:string) => value && h('div', {className:'case-review-row'},
    h('span', null, label), h('div', null, value));
  const content = (d:Definition) => [
    row('适用条件',d.prerequisite),
    row('桌面权限',d.desktop === 'observe' ? '仅观察' : d.desktop === 'interact' ? '允许交互' : undefined),
    row('操作步骤',d.steps), row('预期结果',d.assertion),
    d.step_pairs?.map((pair,i) => h('div', {key:i},row('步骤 '+(i+1),pair.command),row('预期结果',pair.expected))),
    d.timeout && row('超时',d.timeout+' 秒'),
    d.script && h('pre', {translate:'no'}, d.script),
  ];
  const start = action.tool === 'run_test_plan';
  const steps = start ? a.expanded_steps || a.plan?.steps : a.target==='mixed' ? a.steps as Step[] : undefined;
  const title = a.plan?.name || a.title || a.name || a.review_name;
  const mode = a.execution_mode === 'ai_visual' ? 'AI 按步骤执行' : a.execution_mode === 'script' ? '脚本执行' :
    a.target === 'board' ? '板端脚本' : a.target === 'pc' ? '上位机脚本' : a.target === 'mixed' ? '脚本与 AI' : '';
  return [
    title && h('h3', null, title),
    row('执行方式',mode), row('适用项目',a.projects?.join('、')),
    row(a.case_code ? '用例编码' : '编码前缀',a.case_code || a.code_prefix), row('本机编号',a.case_id),
    row('原版本',String(a.revision || a.version || '')), row('验证设备',a.device_code),
    row('评审人',a.reviewers?.join('、')), row('备注',a.remark),
    content({...a, steps:typeof a.steps === 'string' ? a.steps : undefined,
      step_pairs:action.tool === 'create_team_test_case' ? a.steps as Definition['step_pairs'] : a.step_pairs}),
    row('脚本摘要',a.script_sha256),
    steps?.map((s,i) => {
      const meta = start ? (a.steps as Summary[])[i] : undefined;
      const d = a.definitions?.find(item => item.step === i+1);
      return h('article', {key:i},
        h('strong', null, (i+1)+'. ', d?.name || d?.title || meta?.name || meta?.title || stepName(s)),
        h('p', null, routeText(s,meta)), h('p', null, conditionText(s,meta)),
        meta?.session_handoff && row('会话交接',handoffText(meta.session_handoff)),
        d && content(d));
    }),
  ];
}

export function confirmCaseAction(action: CaseApproval): Promise<boolean> {
  const choice = Object.prototype.hasOwnProperty.call(choices, action.tool) && choices[action.tool];
  if (!choice || !action.approval_id || !action.arguments) return Promise.resolve(false);
  const {h, render} = window.preact;
  const dialog = document.createElement('dialog');
  dialog.className = 'device-agent-case-approval';
  dialog.setAttribute('aria-label', toolLabel(action.tool));
  return new Promise(resolve => {
    dialog.addEventListener('close', () => {
      render(null, dialog);
      dialog.remove();
      resolve(dialog.returnValue === 'confirm');
    }, {once:true});
    render(h('form', {method:'dialog'},
      h('header', null, h('h2', null, action.tool === 'run_test_plan' ? '试跑测试计划' : toolLabel(action.tool)),
        h('p', null, choice[0])),
      h('section', null,
        h('strong', null, '当前板卡 · ' + action.serial),
        reviewContent(action),
        h('details', null, h('summary', null, '核对连接、请求和完整参数'),
          h('p', null, '连接 ' + action.connection_id, action.request_id && ' · 请求 ' + action.request_id),
          h('pre', {translate:'no'}, JSON.stringify(action.arguments, null, 2)))),
      h('footer', null,
        h('button', {value:'stop', autoFocus:true}, '停止本轮'),
        h('button', {value:'confirm', className:'pri'}, choice[1]))), dialog);
    document.body.append(dialog);
    dialog.showModal();
  });
}
