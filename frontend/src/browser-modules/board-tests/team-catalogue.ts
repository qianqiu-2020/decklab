import {icon, Steps} from './case-components';

const {h, Fragment} = window.preact;

export function PlanDetails({url, plan, taskCase}: {url?: string; plan?: string | number; taskCase?: string | number}) {
  const match = url && /^https:\/\/[^@/?#\\\s]+\/task\/taskdetail\?id=([1-9]\d*)$/.exec(url);
  if (!match || plan !== undefined && match[1] !== String(plan)) return null;
  // The platform uses a JavaScript number to select the row. For larger
  // identifiers open the plan itself to avoid focusing a different case.
  const focused = /^[1-9]\d*$/.test(String(taskCase)) && Number.isSafeInteger(Number(taskCase));
  const href = focused ? url + '&taskCaseId=' + taskCase : url;
  return h('a', {href, target:'_blank', rel:'noopener noreferrer'}, '打开 TitanX 计划详情');
}

export interface Entry {
  id: number;
  name: string;
  code?: string;
  automated?: boolean;
  execution_mode?: string;
  visual_sha256?: string;
  reviewed?: boolean;
  desktop_access?: 'allowed' | 'disabled' | 'unconfigured';
  personal?: boolean;
  target?: string;
  script_engine?: string;
  review_status?: number | null;
  projects?: {code:string; name:string}[];
  project?: string;
  order?: number;
  times?: number;
}

export interface RetryReference {plan_id: string; job_id: string; record_id: string}
export type ReceiptKind = 'serial-command' | 'ssh-command' | 'adb-command';
export interface Receipt {id: string; round?: number; exit_code?: number; state: string; command_id?: string}
export interface Details {
  case: Entry & {runnable?: boolean; prerequisite?: string; steps: {command?: string; expected?: string}[]};
  mapped?: boolean;
  retry_of?: RetryReference & {round: number};
  adb_receipts?: Receipt[];
  ssh_receipts?: Receipt[];
  serial_receipts?: Receipt[];
}

export interface VisualDefinition {
  id: number;
  code?: string;
  name: string;
  prerequisite: string;
  steps: {command: string; expected: string}[];
  visual_sha256: string;
}

function reviewedVisual(item: Details['case']): item is Details['case'] & VisualDefinition {
  return !!item.personal && item.execution_mode === 'ai_visual' && item.review_status === 2 &&
    !!item.reviewed && item.target === 'desktop' && !!item.runnable && item.desktop_access === 'allowed' &&
    Number.isSafeInteger(item.id) && item.id > 0 &&
    /^[a-f0-9]{64}$/.test(item.visual_sha256 || '') && !!item.prerequisite?.trim() &&
    !!item.steps.length && item.steps.every(step => step.command?.trim() && step.expected?.trim());
}

export function Version({item}: {item: Entry | VisualDefinition}) {
  return item.visual_sha256 ? h('small', {'data-i18n-ignore':'', title:item.visual_sha256},
    'TitanX #' + item.id + ' · SHA-256 ' + item.visual_sha256.slice(0, 12)) : null;
}

export function Definition({item}: {item: Details['case'] | VisualDefinition}) {
  return h(Fragment, null,
    item.prerequisite && h('div', {class:'case-prerequisite'}, h('strong', null, '执行条件'),
      h('p', {'data-i18n-ignore':''}, item.prerequisite)),
    h(Steps, {items:item.steps}));
}

const reviewStates = ['待评审', '评审中', '已评审', '评审未通过'];

interface SearchProps {
  group: string;
  groups?: Entry[];
  draft: string;
  changeGroup(group: string): void;
  changeDraft(query: string): void;
  search(query: string): void;
}

export function Search({group, groups, draft, changeGroup, changeDraft, search}: SearchProps) {
  return h('form', {id:'board-tests-team-search', class:'team-search',
    onSubmit:(event: import('preact').TargetedSubmitEvent<HTMLFormElement>) => {
      event.preventDefault();
      search(String(new FormData(event.currentTarget).get('name') || ''));
    }},
  groups && h('label', {class:'ft-field'}, '用例组', h('select', {id:'board-tests-team-group', value:group,
    onChange:(event: import('preact').TargetedEvent<HTMLSelectElement>) => changeGroup(event.currentTarget.value)},
    h('option', {value:''}, '全部用例'),
    groups.map(entry => h('option', {key:entry.id, value:String(entry.id)}, entry.name)))),
  h('label', {class:'case-filter'}, icon('search'),
    h('input', {id:'board-tests-team-name', name:'name', type:'search', value:draft, maxLength:200,
      'aria-label':'搜索团队用例名称', placeholder:'输入用例名称', onInput:event => changeDraft(event.currentTarget.value)})),
  h('button', {type:'submit'}, '搜索'));
}

interface ResultsProps {
  group: string;
  page: number;
  pages: number;
  items: Entry[];
  picked: number | null;
  busy: boolean;
  status: string;
  select(id: number): void;
  loadPage(page: number): void;
}

export function Results({group, page, pages, items, picked, busy, status, select, loadPage}: ResultsProps) {
  return h(Fragment, null,
    h('p', {id:'board-tests-team-status', role:'status'}, status),
    h('ul', {id:'board-tests-team-list', class:'case-list', 'aria-busy':busy}, items.map(item => {
      const subtitle = group ? '顺序 ' + item.order + ' · ' + item.times + ' 次'
        : item.execution_mode === 'ai_visual' ? '图形用例' : item.automated ? '已自动化' : '待自动化';
      const review = !group && reviewStates[item.review_status ?? -1];
      return h('li', {key:item.id}, h('button', {type:'button',
        'aria-current':picked === item.id ? 'true' : undefined, onClick:() => select(item.id)},
        h('strong', {'data-i18n-ignore':''}, item.name),
        h('small', null, h('span', {class:'case-kind'}, subtitle),
          review && h('span', {'data-review':item.review_status}, review)),
        item.code && h('code', {'data-i18n-ignore':''}, item.code)));
    })),
    h('div', {class:'team-pagination'},
      h('button', {id:'board-tests-team-prev', type:'button', disabled:busy || page <= 1 || !pages,
        onClick:() => loadPage(page - 1)}, '上一页'),
      h('button', {id:'board-tests-team-next', type:'button', disabled:busy || page >= pages,
        onClick:() => loadPage(page + 1)}, '下一页')));
}

interface DetailProps {
  open: boolean;
  data?: Details;
  status?: string;
  target: string;
  retry: boolean;
  blocked: boolean;
  taskStates: Record<string, string>;
  bind?(): void;
  run(rounds: number, project?: string): void;
  publish?(code: string): void;
  showLocalRun?(): void;
  prepareLocal?(item: VisualDefinition): void;
  openReceipt?(id: string, kind: ReceiptKind, button: HTMLButtonElement): void;
}

function Execution({data, retry, blocked, bind, run, prepareLocal}:
  Pick<DetailProps, 'retry' | 'blocked' | 'bind' | 'run' | 'prepareLocal'> & {data: Details}) {
  if (!data.mapped) {
    return h(Fragment, null, h('p', null, '此板尚未关联 TitanX 工位，可查看用例。'),
      bind && h('button', {type:'button', onClick:bind}, '接入当前板卡'));
  }
  const visual = data.case.personal && data.case.execution_mode === 'ai_visual';
  if (visual) {
    if (data.case.review_status !== 2) return h('p', null, '此图形用例尚未通过评审。');
    if (!data.case.visual_sha256) return h('p', null, '请在 TitanX 补齐图形用例的执行条件、操作步骤和每步预期结果。');
    if (data.case.desktop_access !== 'allowed') {
      return h('p', null, data.case.desktop_access === 'unconfigured'
        ? '请先在本板的「远程桌面」中配置连接，并按需开启「允许 Agent 使用桌面」。'
        : '本板未向 Agent 开放桌面。可在本板的「远程桌面」中开启「允许 Agent 使用桌面」后重新查看用例。');
    }
  } else if (data.case.personal && data.case.execution_mode !== 'script') {
    return h('p', null, '个人工位无法识别此用例的执行方式。');
  }
  if (data.case.personal && data.case.target === 'pc') {
    return h('p', null, '上位机脚本请在 TitanX 选择机房设备运行。个人工位可运行板端脚本和图形用例。');
  }
  if (data.case.personal && data.case.script_engine === 'titan') {
    return h('p', null, '这是 Titan 引擎用例，请在 TitanX 平台维护和运行。');
  }
  if (data.case.personal && data.case.target === 'unverified') {
    return h('p', null, '无法核对板端 Shell 脚本，请在 TitanX 检查脚本和权限。');
  }
  if (!data.case.runnable) {
    return h('p', null, !data.case.automated ? '此用例尚未自动化。'
      : data.case.review_status === 3 ? '此用例评审未通过。' : '无法确认用例的评审状态。');
  }
  const local = prepareLocal && reviewedVisual(data.case) ? data.case : undefined;
  const {project, projects} = data.case;
  if (projects && !projects.length) return h('p', null, '没有可用的适用项目，请在 TitanX 核对项目设置。');
  return h('form', {class:'team-run-actions',
    onSubmit:(event: import('preact').TargetedSubmitEvent<HTMLFormElement>) => {
      event.preventDefault();
      if (blocked) return;
      const count = event.currentTarget.elements.namedItem('rounds') as HTMLInputElement;
      const choice = event.currentTarget.elements.namedItem('project') as HTMLSelectElement | null;
      if (event.currentTarget.reportValidity() && Number.isInteger(count.valueAsNumber)) run(count.valueAsNumber, choice?.value);
    }},
    data.case.personal && h('p', {class:'log-note'}, visual
      ? 'TitanX 将操作本板桌面，可能完成首次启动、创建测试账户或修改桌面设置。请关闭现有桌面会话。可在 TitanX 取消计划并查看步骤回放。'
      : '板端 Shell 脚本。启动后请在 TitanX 上取消计划。'),
    projects && h('label', {class:'ft-field team-project'}, '项目',
      h('select', {name:'project', required:true},
        h('option', {value:''}, '选择项目'),
        projects.map(p => h('option', {key:p.code, value:p.code, selected:p.code === project,
          'data-i18n-ignore':''}, p.name || p.code)))),
    h('label', {class:'ft-field'}, '轮数',
      h('input', {name:'rounds', type:'number', defaultValue:'1', min:'1', max:'100'})),
    h('button', {class:'pri', type:'submit', disabled:blocked}, retry ? '在 TitanX 复测' : '在 TitanX 运行'),
    local && h('details', {class:'team-debug'},h('summary',null,'本地调试'),
      h('p',null,'用同一份图形步骤排查问题。调试记录仅保存在本机。'),
      h('button', {id:'board-tests-team-local-visual', type:'button', disabled:blocked,
        onClick:() => prepareLocal?.(local)}, '配置 DeckLab 本地运行')));
}

export function ReceiptList({rows, kind, taskStates, openReceipt}: {
  rows?: Receipt[]; kind: ReceiptKind; taskStates: DetailProps['taskStates']; openReceipt: DetailProps['openReceipt'];
}) {
  if (!openReceipt || !Array.isArray(rows) || !rows.length) return null;
  const channel = {'serial-command':'串口','ssh-command':' SSH ','adb-command':' ADB '}[kind];
  return h('details', null, h('summary', null, '原作业的' + channel + '命令回执'),
    h('ul', null, rows.map(entry => {
      const title = entry.round ? '第 ' + entry.round + ' 轮' : '作业共用步骤';
      const status = Number.isInteger(entry.exit_code) ? '退出码 ' + entry.exit_code
        : taskStates[entry.state] || entry.state;
      return h('li', {key:entry.id}, h('button', {type:'button',
        onClick:(event: import('preact').TargetedMouseEvent<HTMLButtonElement>) =>
          openReceipt(entry.id, kind, event.currentTarget)}, title + ' · ' + status + ' · ' + entry.command_id));
    })));
}

export function Detail(props: DetailProps) {
  const {open, data, status, target, taskStates, openReceipt, retry, blocked, bind, run} = props;
  const item = data?.case;
  return h(Fragment, null,
    h('div', {id:'team-detail-prompt', class:'case-empty', hidden:open}, icon('list-check'),
      h('strong', null, '选择一条团队用例'), h('p', null, '查看执行条件、每步操作和预期结果。')),
    h('section', {id:'board-tests-team-detail', hidden:!open, 'aria-busy':open && !data && !status},
      data && item ? h(Fragment, null,
        h('div', {class:'case-title'}, h('h3', {'data-i18n-ignore':''}, item.name),
          h('span', {'data-review':item.review_status}, reviewStates[item.review_status ?? -1] || '评审状态未知')),
        h('div', {class:'case-meta'}, item.code && h('code', {'data-i18n-ignore':''}, item.code),
          h('span', null, item.steps.length + ' 步'), item.visual_sha256 && h(Version, {item}),
          props.publish && item.code && h('button', {type:'button', id:'board-tests-team-publish',
            onClick:() => props.publish?.(item.code!)}, item.execution_mode === 'ai_visual' ? '评审与发布' : '评审、脚本与发布')),
        data.retry_of && h('p', null, '原 TitanX 计划 ' + data.retry_of.plan_id + ' · 第 ' + data.retry_of.round + ' 轮失败'),
        h('div', {class:'team-execution', 'aria-label':'执行板卡 ' + target},
          props.showLocalRun ? h(Fragment, null, h('p', null, '本板的本地图形任务尚未确认结束。'),
            h('button', {type:'button', onClick:props.showLocalRun}, '查看本地运行'))
            : h(Execution, {data, retry, blocked, bind, run, prepareLocal:props.prepareLocal})),
        h(Definition, {item}),
        h(ReceiptList, {rows:data.adb_receipts, kind:'adb-command', taskStates, openReceipt}),
        h(ReceiptList, {rows:data.ssh_receipts, kind:'ssh-command', taskStates, openReceipt}),
        h(ReceiptList, {rows:data.serial_receipts, kind:'serial-command', taskStates, openReceipt}))
      : open && h('p', {role:'status'}, status || '正在读取用例…')));
}
