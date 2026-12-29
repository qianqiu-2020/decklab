import {environmentText, type Environment} from './case-plan-model';
import {TeamRoute} from './execution-route';
import {icon, Steps} from './case-components';
import {personalCode} from './team-author-model';
import type {BoardChoices} from './station-runs';

const {h, Fragment} = window.preact;

export function PlanDetails({url, plan, taskCase, caption}: {caption?:string; url?: string; plan?: string | number; taskCase?: string | number}) {
  const match = url && /^https:\/\/[^@/?#\\\s]+\/task\/taskdetail\?id=([1-9]\d*)$/.exec(url);
  if (!match || plan !== undefined && match[1] !== String(plan)) return null;
  // The platform uses a JavaScript number to select the row. For larger
  // identifiers open the plan itself to avoid focusing a different case.
  const focused = /^[1-9]\d*$/.test(String(taskCase)) && Number.isSafeInteger(Number(taskCase));
  const href = focused ? url + '&taskCaseId=' + taskCase : url;
  return h('a', {href, target:'_blank', rel:'noopener noreferrer'}, focused && caption || '打开 TitanX 计划详情');
}

export interface Entry extends Environment {
  id: number;
  name: string;
  code?: string;
  automated?: boolean;
  execution_mode?: string;
  visual_sha256?: string;
  reviewed?: boolean;
  effective?: boolean;
  desktop_usb_available?: boolean;
  desktop_available?: boolean;
  desktop_access?: 'allowed' | 'disabled' | 'unconfigured';
  personal?: boolean;
  target?: string;
  script_engine?: string;
  script_channels?: string[];
  script_sha256?: string;
  device_code?: string;
  device_state?: string;
  pc_shell_access?: 'allowed' | 'owner_required' | 'unavailable';
  review_status?: number | null;
  projects?: {code:string; name:string}[];
  projects_explicit?: boolean;
  project_error?: string;
  project?: string;
}

export function teamRoundLimit(item: Entry) {
  return item.personal && item.execution_mode === 'script' ? 1000 : 100;
}

export type ReceiptKind = 'serial-command' | 'ssh-command' | 'adb-command';
export interface Receipt {id: string; round?: number; exit_code?: number; state: string; command_id?: string}
export interface Details {
  configured?: boolean;
  case: Entry & {runnable?: boolean; prerequisite?: string; steps: {command?: string; expected?: string}[]};
  mapped?: boolean;
}

export interface VisualDefinition extends Environment {
  id: number;
  code?: string;
  name: string;
  prerequisite: string;
  steps: {command: string; expected: string}[];
  visual_sha256: string;
}

export function reviewedVisual(item: Details['case'], station = false): item is Details['case'] & VisualDefinition {
  return !!item.personal && item.execution_mode === 'ai_visual' && item.review_status === 2 &&
    !!item.reviewed && item.target === 'desktop' && !!item.runnable && (station || item.desktop_access === 'allowed') &&
    Number.isSafeInteger(item.id) && item.id > 0 &&
    /^[a-f0-9]{64}$/.test(item.visual_sha256 || '') && !!item.prerequisite?.trim() &&
    !!item.steps.length && item.steps.every(step => step.command?.trim() && step.expected?.trim());
}

export function Version({item}: {item: Entry | VisualDefinition}) {
  const digest = item.visual_sha256 || ('script_sha256' in item && item.script_sha256);
  return digest ? h('details',{class:'case-version'},
    h('summary',{'data-i18n-ignore':'',title:digest},'TitanX #' + item.id + ' · SHA-256 ' + digest.slice(0,12)),
    h('code',{'data-i18n-ignore':''},digest)) : null;
}

export function Definition({item}: {item: Details['case'] | VisualDefinition}) {
  return h(Fragment, null,
    (item.prerequisite || environmentText(item)) && h('div', {class:'case-prerequisite'}, h('strong', null, '执行条件'),
      h('div', null,
        environmentText(item) && h('p', null, environmentText(item),' · 执行前核对板上系统'),
        item.prerequisite && h('p', {'data-i18n-ignore':''}, item.prerequisite))),
    h(Steps, {items:item.steps}));
}

const reviewStates = ['待评审', '评审中', '已评审', '评审未通过'];

function reviewBadge(item: Entry, detail = false) {
  // List rows have no target. The detail independently verifies the active
  // host version, which can remain available while a draft is under review.
  if (item.effective !== undefined && (!detail || item.target === 'pc')) {
    return h('span', null, item.effective === true ? '已生效' : item.effective === false ? '未生效' : '生效状态未知');
  }
  const review = reviewStates[item.review_status ?? -1];
  return review || detail ? h('span', {'data-review':item.review_status}, review || '评审状态未知') : null;
}

// This filter belongs to the list only. A plan's project must still come
// from the individual case detail and the operator's choice there.
export interface ProjectFilter {
  projects: {code:string; name:string}[];
  project: string;
}

export function checkedFilter({projects, project}: Partial<ProjectFilter>, requested?:string): ProjectFilter | undefined {
  // Old platforms expose a single unfiltered list. An explicit project
  // always needs a matching acknowledgement, even after a downgrade.
  if (!requested && project === undefined && projects === undefined) return;
  if (!project || requested && requested !== project || !Array.isArray(projects) ||
      projects.some(p => typeof p?.code !== 'string' || !/^[A-Za-z0-9][A-Za-z0-9_-]{0,31}$/.test(p.code) ||
        typeof p.name !== 'string' || !p.name.trim()) ||
      !projects.some(p => p.code === project) || new Set(projects.map(p => p.code)).size !== projects.length) {
    throw new Error('用例列表与所选项目不符，请重新读取项目。');
  }
  return {project, projects};
}

// The editor returns project names. Only switch the list when an active
// project is identified unambiguously. Unrestricted cases need no switch.
export function editedFilter(filter:ProjectFilter | undefined, names:string[] = []) {
  if (!filter || !names.length) return filter;
  const matches = filter.projects.filter(p => names.includes(p.name));
  if (matches.some(p => p.code === filter.project)) return filter;
  const choice = matches.find(p => !matches.some(other => other !== p && other.name === p.name));
  return choice ? {...filter, project:choice.code} : filter;
}

interface SearchProps {
  draft: string;
  filter?: ProjectFilter;
  changeDraft(query: string): void;
  changeProject(code: string): void;
  search(query: string): void;
}

export function Search({draft, filter, changeDraft, changeProject, search}: SearchProps) {
  return h('form', {id:'board-tests-team-search', class:'team-search',
    onSubmit:(event: import('preact').TargetedSubmitEvent<HTMLFormElement>) => {
      event.preventDefault();
      search(String(new FormData(event.currentTarget).get('name') || ''));
    }},
  filter && h('label', {class:'ft-field team-catalogue-project', key:'project'}, '筛选项目',
    h('select', {id:'board-tests-team-project-filter', value:filter.project,
      onChange:(event:import('preact').TargetedEvent<HTMLSelectElement>) => changeProject(event.currentTarget.value)},
      filter.projects.map(({code,name}) => h('option', {key:code, value:code, 'data-i18n-ignore':''},
        name === code ? name : code + ' · ' + name)))),
  h('label', {class:'case-filter'}, icon('search'),
    h('input', {id:'board-tests-team-name', name:'name', type:'search', value:draft, maxLength:200,
      'aria-label':'搜索团队用例名称', placeholder:'输入用例名称', onInput:event => changeDraft(event.currentTarget.value)})),
  h('button', {type:'submit'}, '搜索'));
}

interface ResultsProps {
  page: number;
  pages: number;
  items: Entry[];
  picked: number | null;
  busy: boolean;
  status: string;
  hint?: string;
  retry?: boolean;
  filter?: ProjectFilter;
  resetFilter(): void;
  select(id: number): void;
  loadPage(page: number): void;
}

export function Results({page, pages, items, picked, busy, status, hint, retry, filter, resetFilter, select, loadPage}: ResultsProps) {
  return h(Fragment, null,
    h('p', {id:'board-tests-team-status', role:'status'}, status),
    hint && h('p', {class:'log-note'}, hint),
    retry && h('button', {id:'board-tests-team-retry', type:'button', onClick:resetFilter},
      filter ? '重置项目并重试' : '重试'),
    h('ul', {id:'board-tests-team-list', class:'case-list', 'aria-busy':busy}, items.map(item => {
      const subtitle = item.execution_mode === 'ai_visual' ? '图形用例' : item.automated ? '已自动化' : '待自动化';
      return h('li', {key:item.id}, h('button', {type:'button',
        'aria-current':picked === item.id ? 'true' : undefined, onClick:() => select(item.id)},
        h('strong', {'data-i18n-ignore':''}, item.name),
        h('small', null, h('span', {class:'case-kind'}, subtitle), reviewBadge(item)),
        item.code && h('code', {'data-i18n-ignore':''}, item.code)));
    })),
    h('div', {class:'team-pagination', hidden:!pages},
      h('button', {id:'board-tests-team-prev', type:'button', disabled:busy || page <= 1 || !pages,
        onClick:() => loadPage(page - 1)}, '上一页'),
      h('button', {id:'board-tests-team-next', type:'button', disabled:busy || page >= pages,
        onClick:() => loadPage(page + 1)}, '下一页')));
}

export type HostPreview = {pending:true} | {error:string} | {content:string; digest:string};

export function hostIssue(item:Details['case'], manager:boolean, station = false) {
  if (!manager || item.pc_shell_access === 'owner_required') return '上位机脚本需要工位主用户或板卡维护权限。';
  if (item.effective === false) return '此用例尚未生效，无法运行上位机脚本或加入计划。';
  if (item.effective === undefined ? item.review_status !== 2 : item.effective !== true)
    return '无法确认此用例已生效，请重新读取用例或在 TitanX 核对评审状态。';
  if (!station && item.pc_shell_access !== 'allowed') return '暂时无法确认上位机脚本支持。请检查本机 Edge 和板卡是否在线、空闲，等工位上报后再刷新。';
  if (!item.personal || item.execution_mode !== 'script' || item.target !== 'pc' || !item.code || item.runnable !== true ||
      item.script_engine === 'titan' || !station && !personalCode(item.device_code) ||
      !/^[a-f0-9]{64}$/.test(item.script_sha256 || '')) return '无法核对工位或脚本版本，请重新打开用例。';
  return '';
}

interface DetailProps {
  open: boolean;
  back(): void;
  data?: Details;
  status?: string;
  target: string;
  blocked: boolean;
  bind?(): void;
  hostPreview?: HostPreview;
  loadHostScript?(): void;
  refreshScript?(): void;
  choices?: BoardChoices;
  run(rounds: number, project?: string): void;
  add?(rounds: number, project?: string): void;
  publish?(code: string): void;
  showLocalRun?(): void;
  prepareLocal?(item: VisualDefinition): void;
}

function PublishedScript({item, target, hostPreview:preview, loadHostScript}:
  Pick<DetailProps, 'target' | 'hostPreview' | 'loadHostScript'> & {item:Details['case']}) {
  const host = item.target==='pc';
  return h('div',{class:'team-host-script'},
    host && h('strong',null,'上位机 Shell · 当前 DeckLab 工位'),
    host && item.device_code && h('p',{'data-i18n-ignore':''},target + ' · ' + item.device_code),
    host && h('p',null,'脚本将在本机直接执行，不在沙箱内。请先核对脚本来源和内容。'),
    preview && 'content' in preview ? h(Fragment,null,
      h('pre',{'data-i18n-ignore':'',tabIndex:0},preview.content),
      h('code',{'data-i18n-ignore':''},'SHA-256 ' + preview.digest)) :
      h(Fragment,null,
        preview && 'error' in preview && h('p',{role:'alert'},preview.error),
        h('button',{id:host ? 'team-view-host-script' : 'team-view-board-script',type:'button',disabled:!!preview && 'pending' in preview,
          onClick:loadHostScript},preview && 'pending' in preview ? '正在读取主分支脚本…' : '查看主分支脚本')));
}

export function Targets({choices:c}:{choices:BoardChoices}) {
  return h('fieldset',{class:'team-targets',disabled:c.checking},
    h('div',{class:'ta-state'},h('strong',null,c.ports ? '串口接口' : '执行板卡'),
      h('button',{type:'button',onClick:c.refresh},icon('refresh'),c.ports ? '刷新接口' : '刷新板卡')),
    c.boards.length ? h(Fragment,null,
      h('div',{class:'team-target-list'},c.boards.map(b => {
        const id = b.serial || b.connection_id;
        return h('label',{key:id,'data-selected':c.selected.has(id)},
          h('input',{type:'checkbox',name:c.ports ? 'target_connection' : 'target_serial',value:id,checked:c.selected.has(id),
            onChange:e=>c.choose(id,e.currentTarget.checked)}),
          h('span',null,h('strong',{'data-i18n-ignore':''},b.label || b.key),
            h('code',{'data-i18n-ignore':''},c.ports ? b.by_path : 'SN ' + b.serial),
            c.errors.has(id) && h('small',{role:'alert'},c.errors.get(id))));
      })),
      h('div',{class:'ta-state'},h('span',null,'已选 ',c.selected.size,' / ',c.boards.length),
        h('button',{type:'button',onClick:()=>c.choose('',c.selected.size !== c.boards.length)},
          c.selected.size === c.boards.length ? '取消全选' : c.ports ? '全选在线接口' : '全选在线板卡'))) :
      h('p',null,c.ports ? '暂无在线接口。请在设备列表切换到接口模式，并在终端登录 Shell。' : '当前没有在线且已登记的板卡。仍可浏览或创建用例。'),
    c.checking ? h('p',{role:'status'},c.ports ? '正在核对接口连接和用例版本…' : '正在逐板核对连接、用例版本和任务状态…') :
      c.warning && h('p',{role:'alert'},c.warning));
}

function Execution({data, blocked, bind, run, add, prepareLocal, target, hostPreview, loadHostScript, refreshScript, choices}:
  DetailProps & {data: Details}) {
  if (!choices && !data.mapped) {
    return h(Fragment, null, h('p', null, '此板尚未关联 TitanX 工位，可查看用例。'),
      bind && h('button', {type:'button', onClick:bind}, '接入当前板卡'));
  }
  if (data.case.project_error) return h('p',{role:'alert'},data.case.project_error);
  const inherited = data.case.projects_explicit === false;
  if (inherited && data.case.required_system === 'debian') {
    return h('p', {role:'alert'}, '此用例尚未指定适用项目。请先在 TitanX 将它归入对应的 Debian 项目并完成评审。');
  }
  const visual = data.case.execution_mode === 'ai_visual';
  if (visual) {
    if (data.case.review_status !== 2) return h('p', null, '此图形用例尚未通过评审。');
    if (!data.case.visual_sha256) return h('p', null, '请在 TitanX 补齐图形用例的执行条件、操作步骤和每步预期结果。');
    if (data.case.desktop_available === false) return h('p', {role:'status'}, '此工位尚未安装桌面组件');
    if (!choices && data.case.desktop_access !== 'allowed') {
      return h('p', null, data.case.desktop_access === 'unconfigured'
        ? '请先在本板的「远程桌面」中配置连接，并按需开启「允许 Agent 使用桌面」。'
        : '本板未向 Agent 开放桌面。可在本板的「远程桌面」中开启「允许 Agent 使用桌面」后重新查看用例。');
    }
  } else if (data.case.execution_mode !== 'script') {
    return h('p', null, '个人工位无法识别此用例的执行方式。');
  }
  const host = data.case.target === 'pc';
  if (host) {
    const issue = hostIssue(data.case, !!loadHostScript, !!choices);
    if (issue) return h('p', null, issue);
    blocked ||= !hostPreview || !('content' in hostPreview) || hostPreview.digest !== data.case.script_sha256;
  }
  if (data.case.script_engine === 'titan') {
    return h('p', null, '这是 Titan 引擎用例，请在 TitanX 平台维护和运行。');
  }
  if (data.case.target === 'unverified') {
    return h(Fragment, null,
      h('p', {role:'status'}, '暂时无法核对主分支脚本。刚合入的脚本可能还在同步，请稍后刷新。若仍不可用，请在 TitanX 检查脚本和权限。'),
      refreshScript && h('button', {type:'button', id:'team-refresh-script', disabled:blocked || choices?.checking,
        onClick:refreshScript}, icon('refresh'), '刷新脚本状态'));
  }
  if (!choices && data.case.device_state !== undefined && data.case.device_state !== 'idle')
    return h('p',null,'TitanX 板卡离线、未就绪或正被占用。');
  if (!data.case.runnable) {
    return h('p', null, !data.case.automated ? '此用例尚未自动化。'
      : data.case.review_status === 3 ? '此用例评审未通过。' : '无法确认用例的评审状态。');
  }
  const local = prepareLocal && reviewedVisual(data.case, !!choices) ? data.case : undefined;
  if (hostPreview && !('content' in hostPreview)) blocked = true;
  if (choices) blocked ||= choices.checking || !choices.selected.size;
  const {project} = data.case;
  const projects = data.case.projects?.filter(p => !inherited || !['Debian','Debian-K1','Debian-K3'].includes(p.code));
  if (projects && !projects.length) return h('p', null, '没有可用的适用项目，请在 TitanX 核对项目设置。');
  return h('form', {class:'team-run-actions',
    onSubmit:(event: import('preact').TargetedSubmitEvent<HTMLFormElement>) => {
      event.preventDefault();
      if (blocked) return;
      const count = event.currentTarget.elements.namedItem('rounds') as HTMLInputElement;
      const choice = event.currentTarget.elements.namedItem('project') as HTMLSelectElement | null;
      if (event.currentTarget.reportValidity() && Number.isInteger(count.valueAsNumber)) run(count.valueAsNumber, choice?.value);
    }},
    choices && h(Targets,{choices}),
    host ? h(PublishedScript,{item:data.case,target,hostPreview,loadHostScript}) :
    h('p', {class:'log-note'}, visual
      ? 'TitanX 将操作本板桌面，可能完成首次启动、创建测试账户或修改桌面设置。请关闭现有桌面会话。可在 TitanX 取消计划并查看步骤回放。'
      : '板端 Shell 脚本。启动后请在 TitanX 上取消计划。'),
    projects && h('label', {class:'ft-field team-project',title:'选择计划归属的 TitanX 项目，执行板卡单独选择'}, inherited ? '计划项目（用例未指定）' : '所属项目',
      h('select', {name:'project', required:true,disabled:choices?.checking},
        h('option', {value:''}, '选择项目'),
        projects.map(p => h('option', {key:p.code, value:p.code, selected:p.code === project,
          'data-i18n-ignore':''}, p.name || p.code)))),
    h('label', {class:'ft-field'}, '轮数',
      h('input', {name:'rounds', type:'number', defaultValue:'1', min:'1', max:teamRoundLimit(data.case),disabled:choices?.checking})),
    h('div', {class:'team-run-buttons'},
      h('button', {class:'pri', type:'submit', disabled:blocked}, choices && !local ? '核对并运行' : host ? '在本工位运行' : '在 TitanX 运行'),
      add && h('button',{id:'case-team-add-step',type:'button',disabled:choices?.checking || !!hostPreview && !('content' in hostPreview),
        onClick:(event:import('preact').TargetedMouseEvent<HTMLButtonElement>)=>{
          const form=event.currentTarget.form;
          if (!form?.reportValidity()) return;
          const count=form.elements.namedItem('rounds') as HTMLInputElement;
          const project=form.elements.namedItem('project') as HTMLSelectElement|null;
          if (Number.isInteger(count.valueAsNumber)) add(count.valueAsNumber,project?.value);
        }},'加入计划'),
      local && h('button', {id:'board-tests-team-local-visual', type:'button',
        disabled:blocked || !!choices && choices.selected.size !== 1,
        onClick:() => prepareLocal?.(local)}, '用 DeckLab 运行')),
    local && h('p',{class:'log-note'},'同一份图形步骤。TitanX 按所选轮数执行并回传平台，DeckLab 在一块板上运行一轮，记录保存在本机。'));
}

export function ReceiptList({rows, kind, taskStates, openReceipt}: {
  rows?: Receipt[]; kind: ReceiptKind; taskStates: Record<string, string>;
  openReceipt?(id: string, kind: ReceiptKind, button: HTMLButtonElement): void;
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
          openReceipt(entry.id, kind, event.currentTarget)}, title + ' · ' + status + ' · ' + (entry.command_id || entry.id)));
    })));
}

export function Detail(props: DetailProps) {
  const {open, data, status, target} = props;
  const item = data?.case;
  return h(Fragment, null,
    h('div', {id:'team-detail-prompt', class:'case-empty', hidden:open}, icon('list-check'),
      h('strong', null, '选择用例查看执行方式'), h('p', null, '可从 TitanX 选择已有用例，也可先在本地调试。')),
    h('section', {id:'board-tests-team-detail', hidden:!open, 'aria-busy':open && !data && !status},
      h('div',{class:'team-list-return'},
        h('button',{id:'board-tests-team-back', type:'button', 'aria-controls':'board-tests-team-list',
          disabled:props.choices?.checking, onClick:props.back},'← 返回用例列表')),
      data && item ? h(Fragment, null,
        h('div', {class:'case-title'}, h('h3', {'data-i18n-ignore':''}, item.name), reviewBadge(item, true)),
        item.target === 'pc' && item.effective === true && item.review_status !== 2 &&
          h('p', {class:'log-note'}, '将使用 TitanX 当前生效的用例版本，草稿不参与执行。'),
        h('div', {class:'case-meta'}, item.code && h('code', {'data-i18n-ignore':''}, item.code),
          h('span', null, item.steps.length + ' 步'), h(Version, {item}),
          props.publish && item.code && h('button', {type:'button', id:'board-tests-team-publish',
            onClick:() => props.publish?.(item.code!)}, item.execution_mode === 'ai_visual' ? '评审与发布' : '评审、脚本与发布')),
        h(TeamRoute,{item}),
        item.personal && item.target==='board' && item.script_sha256 && item.code && props.loadHostScript &&
          h('details',{key:item.script_sha256,class:'case-published-script'},
            h('summary',null,'已发布的板端脚本'),
            h(PublishedScript,{item,hostPreview:props.hostPreview,loadHostScript:props.loadHostScript,target})),
        h('div', {class:'team-execution', 'aria-label':'执行板卡 ' + target},
          props.showLocalRun ? h(Fragment, null, h('p', null, '本板的本地图形任务尚未确认结束。'),
            h('button', {type:'button', onClick:props.showLocalRun}, '查看本地运行'))
            : h(Execution, {...props, data})),
        h(Definition, {item}))
      : open && h('p', {role:'status'}, status || '正在读取用例…')));
}
