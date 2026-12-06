import {CaseLibrary, type BoardCaption, type LibrarySource} from './library-view';
import * as localDefinition from './local-definition';
import * as teamCatalogue from './team-catalogue';
import {createVisualPanel} from './visual-panel';
import {createClient} from '../tasks/client';
import type {Attempt, Confirmation} from '../tasks/recovery';

// Board test controls observe durable collector-side tasks.
export const boardTestsUI = (function (browser: Window) {
  'use strict';

  interface BoardSelection extends BoardCaption {connectionId?: string}
  interface UIOptions {
    byId(id: string): HTMLElement;
    fetch: typeof fetch;
    getView(): BoardSelection | null;
    copyText?(value: string, silent?: boolean, parent?: HTMLElement): unknown;
    openCommandReceipt?(task: BoardTask): void;
  }
  type CaseCommand = localDefinition.Command;
  type LocalCase = localDefinition.Case;
  interface Round {
    round: number;
    status: string;
    reason?: string;
    serial_artifact_id?: string;
    serial_artifact_error?: string;
    serial_offset?: number;
    serial_size?: number;
    serial_lines?: number;
    serial_incomplete?: boolean;
    failed_expected?: string;
    command_results?: {index: number; status: string; expected_matched?: boolean}[];
  }
  type RetryTarget = teamCatalogue.RetryReference;
  interface BoardResult {
    case?: string;
    case_name?: string;
    source?: string;
    platform_device?: string;
    platform_task_id?: number;
    platform_plan?: string;
    retry_of?: RetryTarget & {round: number};
    completed_rounds?: number;
    in_flight?: number;
    current_command?: number;
    total_commands?: number;
    service?: string;
    first_issue?: Round;
    recent_rounds?: Round[];
    report_artifact_id?: string;
    report_artifact_error?: string;
    serial_artifact_id?: string;
    serial_artifact_error?: string;
  }
  interface BoardTask extends Attempt {
    id: string;
    kind: string;
    state: string;
    cancel_requested?: boolean;
    error?: string;
    created?: number;
    progress?: {total?: number};
    result?: BoardResult & {recovery_confirmation?: Confirmation};
  }
  interface TaskReply {task: BoardTask}
  interface HardwareReply {
    test_cases?: string[];
    test_cases_reason?: string;
    test_case_connection?: {usb_port: string; uart: string};
  }
  type ReceiptKind = teamCatalogue.ReceiptKind;
  type TeamEntry = teamCatalogue.Entry;
  type TeamDetails = teamCatalogue.Details;
  interface TeamCases {configured?: boolean; page: number; total: number; page_size: number; cases: TeamEntry[]; members?: TeamEntry[]}
  interface TeamBrowserView {
    group: string; groups: TeamEntry[] | null; draft: string; query: string;
    page: number; pages: number; items: TeamEntry[]; picked: number | null; busy: boolean; status: string;
  }
  interface TeamCaseView {
    request: number; generation: number; retry?: RetryTarget; data?: TeamDetails; status: string;
  }
  interface TeamCommand extends teamCatalogue.Receipt {
    scope?: string;
    phase?: string;
    kind: ReceiptKind;
    identity_channel?: string;
    command: string;
    stdout?: string;
    stderr?: string;
    stdout_truncated_bytes?: number;
    stderr_truncated_bytes?: number;
    error?: string;
  }
  interface TeamRound {
    error?: string;
    round: {started_at?: string; ended_at?: string};
    commands?: TeamCommand[];
    logs?: string[];
    script?: {stdin_size?: number; script_preview?: string; matched_digest?: boolean; stdin_sha256?: string};
    script_url?: string;
    serial?: {data?: string; limited?: boolean};
    warnings?: string[];
  }
  interface RoundInspection {
    signature?: string;
    row?: Round;
    team?: boolean;
    platformTaskId?: number;
    note: string;
    commands?: string[];
    evidence?: TeamRound;
    download?: {url: string; label: string};
    serial?: {raw: string; preview: string};
    retry?: boolean;
  }
  type ButtonClick = import('preact').TargetedMouseEvent<HTMLButtonElement>;
  type ControlEvent<T extends HTMLElement> = import('preact').TargetedEvent<T>;
  type FormSubmit = import('preact').TargetedSubmitEvent<HTMLFormElement>;
  const global = browser as Window & {
    DeckLabBoardTests: {create: typeof create};
    DeckLabTitanX: {openBoard(board: BoardSelection): void};
  };
  const {h, render: mount, Fragment} = global.preact;
  const names: Record<string, string> = {'reboot-aging':'软件重启老化（NOR → UFS → Debian）','rtc-wake':'深度挂起与 RTC 唤醒'};
  const states: Record<string, string> = {queued:'排队',running:'运行中',completed:'已完成',failed:'失败',cancelled:'已取消',interrupted:'已中断'};
  const roundStates: Record<string, string> = {passed:'通过',failed:'失败',uncertain:'无结果',cancelled:'已停止'};

  function failure(cause: unknown) {
    if (!(cause instanceof Error)) return {message: String(cause), status: 0, result: false};
    const status = 'status' in cause && typeof cause.status === 'number' ? cause.status : 0;
    return {message: cause.message, status, result: 'result' in cause && Boolean(cause.result)};
  }
  interface Elements {
    (id: 'b-board-tests'): HTMLButtonElement;
    (id: 'board-tests-dialog'): HTMLDialogElement;
    (id: string): HTMLElement;
  }
  function create({byId,fetch,getView,copyText,openCommandReceipt}: UIOptions) {
    const $ = byId as Elements;
    const client = createClient(fetch);
    // Catalogue writes don't carry a terminal client ID.
    const catalog = createClient((url, options) => browser.fetch(url, options));
    const dialog = $('board-tests-dialog');
    // Selection is set before a dialog starts requests or accepts action events.
    let selected: BoardSelection;
    let source: LibrarySource = 'local';
    const teamView = () => source === 'team';

    function renderLibrary() {
      mount(h(CaseLibrary, {source, board:selected, select:selectSource,
        openTitanX:() => { if (dialog.open && teamView()) global.DeckLabTitanX.openBoard(selected); },
        close:() => dialog.close()}), dialog);
    }
    renderLibrary();
    let task: BoardTask | null = null;
    let timer: number | undefined;
    let sequence = 0, followSequence = 0, pending = false;
    let requestId: string | null = null, runningId: string | null | undefined;
    let round: Round | null | undefined;
    let inspection: RoundInspection | null = null;
    let logRequest: AbortController | null = null;
    let cases: LocalCase[] = [], allowedBuiltins: string[] = [];
    let localCaseId = '', runAmount = '1', runUnit = 'rounds', selectedRun = '', localStatus = '';
    let lookingUp = false;
    let canCreate = false;
    function editorBoardCurrent() {
      const view = getView();
      return dialog.open && view?.serial === selected.serial && view.key === selected.key
        && (view.connectionId || '') === (selected.connectionId || '');
    }
    const definition = localDefinition.create($('board-tests-definition'), {
      editScope: () => canCreate && editorBoardCurrent() ? sequence : null,
      save: async payload => (await catalog.request<{case: LocalCase}>('/api/board-test-cases', payload)).case,
      saved: (item, previousRevision, select) => {
        const known = cases.find(row => row.id === item.id);
        if (!known || known.revision === previousRevision) {
          cases = cases.filter(row => row.id !== item.id).concat(item);
          populateCases(select ? item.id : localCaseId);
        }
      },
      changed: render,
    });
    const active = () => !!task && ['queued','running'].includes(task.state);
    let teamRequest = 0, detailRequest = 0;
    const team: TeamBrowserView = {
      group:'', groups:null, draft:'', query:'', page:1, pages:0, items:[], picked:null, busy:false, status:'',
    };
    let teamCase: TeamCaseView | null = null;
    function linkedRetry(serial: string): RetryTarget | null {
      const params = new URLSearchParams((global.location?.hash || '').slice(1));
      const plan = params.get('plan'), job = params.get('job'), record = params.get('record');
      if (params.get('device') !== serial || !/^[1-9][0-9]{0,17}$/.test(plan || '')
          || !/^[A-Za-z0-9_-]{1,100}$/.test(job || '') || !/^[1-9][0-9]{0,17}$/.test(record || '')) return null;
      return plan && job && record ? {plan_id:plan, job_id:job, record_id:record} : null;
    }
    async function openOriginalReceipt(id: string, kind: ReceiptKind, button: HTMLButtonElement,
        gen: number, request: number) {
      if (!openCommandReceipt) return;
      button.disabled = true;
      try {
        const result = await client.request<TaskReply>('/api/task?id=' + encodeURIComponent(id) + query());
        if (!current(gen) || request !== detailRequest) return;
        if (result.task?.id !== id || result.task?.kind !== kind) {
          throw new Error('回执与选择的任务不符');
        }
        dialog.close();
        openCommandReceipt(result.task);
      } catch (error) {
        if (current(gen) && request === detailRequest) message(failure(error).message);
      } finally {
        button.disabled = false;
      }
    }
    async function startTeamCase(item: TeamDetails['case'], rounds: number, gen: number, retry?: RetryTarget) {
      if (!current(gen) || taskSubmissionBlocked()) return;
      const action = retry ? '复测' : '执行';
      if (!global.confirm('在 ' + selected.key + ' 上' + action + ' ' + item.name + '，共 ' + rounds + ' 轮？')) return;
      const rid = global.crypto.randomUUID?.() || Array.from(global.crypto.getRandomValues(new Uint8Array(16)),
        n => n.toString(16).padStart(2,'0')).join('');
      pending = true;
      trackRequest(rid);
      selectSource('local');
      render();
      try {
        const receipt = await client.request<TaskReply>('/api/task-start',
          {...scope(), kind:'board-test', source:'titanx', case:item.id, rounds, request_id:rid, ...(retry && {retry})});
        if (current(gen)) await acknowledgeRun(receipt.task);
      } catch (cause) {
        if (!current(gen)) return;
        const error = failure(cause);
        if (error.result && error.status < 500) trackRequest(null);
        message(requestId ? '未收到提交回执，请查询原任务。' : error.message);
      } finally {
        if (current(gen)) { pending = false; render(); }
      }
    }
    function renderTeamCase() {
      const view = teamCase;
      mount(h(teamCatalogue.Detail, {
        open:!!view, data:view?.data, status:view?.status, target:selected?.label || selected?.key || selected?.serial || '',
        retry:!!view?.retry, blocked:taskSubmissionBlocked(), taskStates:states,
        bind:() => global.DeckLabTitanX.openBoard(selected),
        run(rounds) {
          if (view?.data && teamCase === view) startTeamCase(view.data.case, rounds, view.generation, view.retry);
        },
        openReceipt: openCommandReceipt && view ? (id, kind, button) =>
          openOriginalReceipt(id, kind, button, view.generation, view.request) : undefined,
      }), teamCaseHost);
    }

    async function showTeamCase(id: number | null, retry?: RetryTarget) {
      const view: TeamCaseView = {generation:sequence, request:++detailRequest, retry, status:''};
      teamCase = view;
      renderTeamCase();
      try {
        const query = retry ? {...scope(), view:'retry', ...retry} : {...scope(), view:'detail', id:id === null ? '' : String(id)};
        const data = await client.request<TeamDetails>('/api/team-test-cases?' + new URLSearchParams(query));
        if (!current(view.generation) || view !== teamCase) return;
        view.data = data;
      } catch (error) {
        if (current(view.generation) && view === teamCase) view.status = failure(error).message;
      }
      if (current(view.generation) && view === teamCase) renderTeamCase();
    }
    const teamControlsHost = $('board-tests-team-controls');
    const teamResultsHost = $('board-tests-team-results');
    const teamCaseHost = $('board-tests-team-case');
    const localRuns = $('board-tests-runs');
    const localControlsHost = $('board-tests-local-controls');
    const localHistoryHost = $('board-tests-local-history');
    const localJumpHost = $('board-tests-local-jump');
    const inspectorHost = $('board-tests-inspector');
    const visual = createVisualPanel({byId:$, dialog, getView, copyText, requestJSON:client.request, states});

    function selectSource(next: LibrarySource) {
      source = next;
      if (next !== 'visual') visual.hide();
      renderLibrary();
      detailRequest++;
      teamCase = null;
      if (teamView()) loadTeam(team.page);
      else teamRequest++;
      if (next === 'visual') visual.show();
    }

    function renderTeamBrowser() {
      mount(h(teamCatalogue.Search, {
        group:team.group, groups:team.groups || [], draft:team.draft,
        changeGroup(group) { team.group = group; loadTeam(1); },
        changeDraft(draft) { team.draft = draft; },
        search(draft) { team.draft = draft; team.query = draft.trim(); loadTeam(1); },
      }), teamControlsHost);
      mount(h(teamCatalogue.Results, {...team, loadPage:loadTeam, select(id) {
        team.picked = id;
        renderTeamBrowser();
        showTeamCase(id);
        if (global.matchMedia('(max-width: 700px)').matches)
          teamCaseHost.querySelector('#board-tests-team-detail')?.scrollIntoView({block:'nearest'});
      }}), teamResultsHost);
    }

    async function loadTeam(page: number) {
      const gen = sequence, request = ++teamRequest, query = team.query;
      const actual = () => current(gen) && teamView() && request === teamRequest;
      detailRequest++;
      teamCase = null;
      team.picked = null;
      team.items = [];
      team.pages = 0;
      team.busy = true;
      team.status = '正在读取团队用例…';
      renderTeamBrowser();
      renderTeamCase();
      try {
        if (team.groups === null) {
          const groups = await client.request<{groups?: TeamEntry[]}>('/api/team-test-cases?view=groups');
          if (!actual()) return;
          team.groups = groups.groups || [];
          if (team.group && !team.groups.some(group => String(group.id) === team.group)) team.group = '';
        }
        const group = team.group;
        const params: Record<string, string> = group ? {view:'members', id:group} : {page:String(page), name:query};
        const data = await client.request<TeamCases>('/api/team-test-cases?' + new URLSearchParams(params));
        if (!actual()) return;
        if (!data.configured) {
          team.status = '请在系统设置中配置团队用例平台地址和令牌。';
          return;
        }
        const members = group && (data.members || []).filter(item => item.name.toLowerCase().includes(query.toLowerCase()));
        const total = members ? members.length : data.total;
        team.page = members ? page : data.page;
        team.pages = Math.ceil(total / (members ? 20 : data.page_size));
        team.items = members ? members.slice((page - 1) * 20, page * 20) : data.cases;
        team.status = total ? '第 ' + team.page + ' / ' + team.pages + ' 页 · ' + total + ' 项用例' : '没有匹配的团队用例';
      } catch (error) {
        if (actual()) team.status = failure(error).message;
      } finally {
        if (actual()) { team.busy = false; renderTeamBrowser(); }
      }
    }
    function scope() {
      return {key:selected.key,serial:selected.serial,connection_id:selected.connectionId || ''};
    }
    function query() {
      return '&key='+encodeURIComponent(selected.key)+'&serial='+encodeURIComponent(selected.serial);
    }
    function current(gen: number) { return dialog.open && gen === sequence; }
    function message(value: string) {
      localStatus = value;
      renderLocalControls();
    }
    function chosen() { return cases.find(item => item.id === localCaseId); }
    function usable(item?: LocalCase) { return item && (item.kind === 'shell' ? allowedBuiltins.length : allowedBuiltins.includes(item.id)); }
    function populateCases(selectedId?: string) {
      localCaseId = cases.find(item => item.id === selectedId)?.id || cases.find(usable)?.id || cases[0]?.id || '';
      render();
    }
    function taskSubmissionBlocked() {
      return !selected || pending || active() || !!requestId || !!runningId || !!task?.flash?.recovery_required;
    }
    function blocked() {
      return taskSubmissionBlocked() || !usable(chosen()) || definition.editing;
    }
    function changeLocalCase(event: ControlEvent<HTMLSelectElement>) {
      localCaseId = event.currentTarget.value;
      if (definition.viewing) definition.show(chosen());
      else render();
    }
    function changeRun(event: ControlEvent<HTMLSelectElement>) {
      selectedRun = event.currentTarget.value;
      if (selectedRun !== task?.id) {
        round = null;
        mount(null, $('board-tests-rounds'));
        resetInspector({note:'正在读取选中的运行记录…'});
      }
      void follow(selectedRun);
    }
    function renderLocalControls() {
      const item = chosen();
      const description = item ? (item.description || '在当前板卡运行 Shell 脚本，按退出码判定。')
        + (usable(item) ? '' : ' 当前板卡尚未配置此用例。') : '';
      mount(h(Fragment, null,
        h('section', {class:'board-tests-form', 'aria-label':'运行用例'},
          h('label', {class:'ft-field'}, '用例', h('select', {id:'board-tests-case', value:localCaseId, onChange:changeLocalCase},
            cases.map(row => h('option', {key:row.id, value:row.id}, row.name)))),
          h('label', {class:'ft-field'}, '测试量', h('input', {id:'board-tests-count', type:'number', min:1, max:10000, value:runAmount,
            onInput:event => { runAmount = event.currentTarget.value; }})),
          h('label', {class:'ft-field'}, '单位', h('select', {id:'board-tests-unit', value:runUnit,
            onChange:(event: ControlEvent<HTMLSelectElement>) => { runUnit = event.currentTarget.value; }},
            h('option', {value:'rounds'}, '轮'), h('option', {value:'minutes'}, '分钟'))),
          h('button', {id:'board-tests-run', class:'pri', type:'button', disabled:blocked(), onClick:launchLocal}, '开始用例'),
          h('p', {id:'board-tests-description'}, description)),
        h('div', {class:'board-tests-actions'},
          h('button', {id:'board-tests-view-case', type:'button', disabled:!item, onClick:() => definition.show(item)}, '查看用例'),
          h('button', {id:'board-tests-new-case', type:'button', disabled:!canCreate, onClick:() => definition.edit()}, '新建 Shell 用例'),
          h('button', {id:'board-tests-retry-connection', type:'button', hidden:!canCreate || !!allowedBuiltins.length,
            onClick:() => open()}, '重新检测测试连接'),
          h('button', {id:'board-tests-cancel', type:'button', hidden:!active(), disabled:pending || !!task?.cancel_requested,
            onClick:cancelLocal}, '停止用例'),
          h('button', {id:'board-tests-lookup', type:'button', hidden:!requestId, disabled:pending || lookingUp,
            onClick:lookupLocal}, '查询原任务'),
          h('button', {id:'board-tests-release', type:'button', hidden:!task?.flash?.recovery_required, disabled:pending,
            onClick:releaseLocal}, '确认结束并释放板卡'),
          h('p', {id:'board-tests-status', role:'status'}, localStatus))), localControlsHost);
      localRuns.hidden = !runHistory.size;
      mount(h('label', {class:'ft-field'}, '运行记录', h('select', {id:'board-tests-history', value:selectedRun, onChange:changeRun},
        [...runHistory].map(([id, title]) => h('option', {key:id, value:id}, title)))), localHistoryHost);
      mount(h('form', {id:'board-tests-jump', hidden:!task?.result?.report_artifact_id || (task.result.completed_rounds || 0) <= 20,
        onSubmit:jumpToRound}, h('label', {class:'ft-field'}, '轮次',
        h('input', {id:'board-tests-round-number', name:'round', type:'number', min:1, required:true})),
        h('button', {type:'submit'}, '查看')), localJumpHost);
    }
    function trackRequest(id: string | null) {
      requestId=id;
      try {
        const key='decklab-board-test:'+selected.serial;
        if (id) global.sessionStorage.setItem(key,id);
        else global.sessionStorage.removeItem(key);
      } catch (_) { /* The task remains in controller history. */ }
    }
    function artifactURL(id: string) {
      return '/api/artifact-download?id=' + encodeURIComponent(id) + query();
    }
    const runHistory = new Map<string, string>();
    function rememberRun(run: BoardTask) {
      const time = run.created ? new Date(run.created * 1000).toLocaleString(document.documentElement.lang || undefined) + ' · ' : '';
      runHistory.set(run.id, time + (run.result?.case_name || names[run.result?.case || ''] || '板卡用例') + ' · ' + states[run.state]);
    }
    function paintInspector() {
      const view = inspection, row = view?.row;
      const title = row ? '第 ' + row.round + ' 轮' + (view.team ? '执行详情' : '串口日志') : '本轮串口日志';
      mount(h(Fragment, null,
        h('div', {class:'board-tests-log-head'},
          h('strong', {id:'board-tests-log-title'}, title),
          h('div', {class:'board-tests-log-actions'},
            h('button', {id:'board-tests-copy', type:'button', hidden:!view?.serial || !copyText,
              onClick:() => {
                if (view === inspection && view?.serial && copyText?.(view.serial.raw, true)) message('已复制串口日志');
              }}, '复制日志'),
            h('a', {id:'board-tests-log-download', class:'log-download', hidden:!view?.download,
              href:view?.download?.url}, view?.download?.label || '下载串口'))),
        h('p', {id:'board-tests-log-note', role:'status'}, view?.note || ''),
        h('div', {id:'board-tests-command-results', class:'log-note', 'data-i18n-ignore':''},
          view?.evidence ? h(TeamEvidence, {data:view.evidence}) : view?.retry
            ? h('button', {type:'button', onClick:() => { if (view === inspection) inspectRound(row, true); }}, '重新读取本轮')
            : view?.commands?.join(' · ')),
        h('pre', {id:'board-tests-log', 'aria-label':'本轮原始串口日志', tabIndex:0,
          'data-i18n-ignore':'', hidden:!view?.serial, key:view?.signature}, view?.serial?.preview || '')), inspectorHost);
    }

    function resetInspector(next: RoundInspection | null = null) {
      logRequest?.abort();
      logRequest = null;
      inspection = next;
      paintInspector();
    }

    function recentRounds(result: BoardResult) {
      const rows = [...(result.recent_rounds || [])].reverse();
      const issue = result.first_issue;
      return issue ? [issue, ...rows.filter(row => row.round !== issue.round)] : rows;
    }

    function paintRounds(taskId: string, rows: Round[]) {
      mount(h(Fragment, null, rows.map(row => h('li', {key:taskId + '/' + row.round},
        h('button', {type:'button', 'data-round':String(row.round), title:row.reason || '',
          'aria-pressed':String(row.round === round?.round), onClick:() => inspectRound(row)},
        h('span', {class:'board-tests-round-label'}, '第 ' + row.round + ' 轮'),
        h('span', {'data-state':row.status}, roundStates[row.status] || row.status))))), $('board-tests-rounds'));
    }

    function TeamEvidence({data}: {data: TeamRound}) {
      const commands = data.commands || [];
      const logSection = (key: string, label: string, content: string, expanded = false, source?: string) =>
        h('details', {key, ...(expanded ? {open:true} : {})},
          h('summary', null, label), h('pre', null, content),
          source && h('a', {href:source, target:'_blank', rel:'noopener noreferrer'}, '打开用例库中的脚本来源'));
      const phases: Record<string, string> = {network:'网络准备与检查', probe:'探测执行通道', prepare:'创建目录', upload:'上传并校验脚本', syntax:'检查脚本语法',
        execute:'执行脚本', cleanup:'清理脚本', command:'板端命令'};
      const channelNames: Record<ReceiptKind, string> = {'serial-command':'UART 串口','ssh-command':'SSH','adb-command':'ADB'};
      const identityChannels: Record<string, string> = {uart:'UART 串口',adb:'ADB'};
      const label = (step: TeamCommand) => (step.scope === 'reservation' ? '同次占用 · ' : step.round ? '' : '作业共用 · ') +
        (phases[step.phase || ''] || '板端命令') + ' · ' + (channelNames[step.kind] || '通道未知') + ' · ' +
        (Number.isInteger(step.exit_code) ? '退出码 ' + step.exit_code : states[step.state] || step.state);
      const script = data.script || {};
      let source: string | undefined;
      if (data.script_url) {
        try {
          const url = new URL(data.script_url);
          if (['https:', 'http:'].includes(url.protocol) && !url.username && !url.password) source = url.href;
        } catch (_) { /* An invalid script source does not affect the archived transcript. */ }
      }
      return h(Fragment, null,
        commands.length ? logSection('process', '本轮执行过程', commands.map(label).join('\n') +
          (commands.some(step => step.phase === 'upload') ? '' : '\n上传脚本 · 无匹配回执'), true) : null,
        ...commands.map(step => logSection(step.id, label(step), [
          step.identity_channel && '板号核对通道 · ' + (identityChannels[step.identity_channel] || step.identity_channel),
          '命令\n' + step.command,
          (step.kind === 'serial-command' ? '串口合并输出' : '标准输出') + '\n' + (step.stdout || '（空）'),
          step.kind !== 'serial-command' && '标准错误\n' + (step.stderr || '（空）'),
          step.stdout_truncated_bytes && '输出省略 ' + step.stdout_truncated_bytes + ' 字节',
          step.stderr_truncated_bytes && '标准错误省略 ' + step.stderr_truncated_bytes + ' 字节',
          step.error, 'DeckLab 任务 ' + step.id].filter(Boolean).join('\n\n'))),
        data.logs?.length ? logSection('platform', '用例执行输出（' + data.logs.length + ' 条平台日志）', data.logs.join('\n')) : null,
        logSection('script', '用例脚本' + (script.stdin_size ? '（' + script.stdin_size + ' 字节）' : ''),
          [script.script_preview || '此执行记录未保存脚本正文。', (script.stdin_size || 0) > 65536 && '仅显示前 64 KiB。',
            script.matched_digest && '正文来自本板另一份上传回执，已核对本轮上传的 SHA-256。',
            script.stdin_sha256 && '上传时的 SHA-256 · ' + script.stdin_sha256].filter(Boolean).join('\n'), false, source),
        logSection('serial', '同期板卡串口日志', data.serial?.data || '该时段未找到串口归档行。'),
        data.serial?.limited && h('p', null, '串口归档预览已截断。'),
        ...(data.warnings || []).map((warning, index) => h('p', {key:index}, warning)));
    }

    function currentInspection(view: RoundInspection, request: AbortController, gen: number) {
      return current(gen) && inspection === view && request === logRequest && !request.signal.aborted;
    }

    async function inspectTeamRound(view: RoundInspection, row: Round, taskId: string, summary: string) {
      const request = logRequest = new AbortController(), gen = sequence;
      const params = new URLSearchParams({...scope(), view:'round', task_id:taskId, round:String(row.round)});
      try {
        const response = await fetch('/api/team-test-cases?' + params, {signal:request.signal});
        const data: TeamRound = await response.json();
        if (!currentInspection(view, request, gen)) return;
        if (!response.ok) throw new Error(data.error || '读取本轮回执失败');
        const channels = [...new Set((data.commands || []).filter(step => step.round === row.round)
          .map(step => ({'serial-command':'UART 串口','ssh-command':'SSH','adb-command':'ADB'}[step.kind])))];
        view.note = [summary, '计划 ' + view.platformTaskId,
          channels.length ? '本轮命令通道 · ' + channels.join('、') : '没有匹配的本轮命令回执',
          data.round.started_at, data.round.ended_at].filter(Boolean).join(' · ');
        view.evidence = data;
        paintInspector();
      } catch (error) {
        if (!currentInspection(view, request, gen)) return;
        view.note = failure(error).message;
        view.retry = true;
        paintInspector();
      }
    }

    async function inspectRound(row?: Round | null, retry = false) {
      round = row;
      const result = task?.result || {};
      const archive = result.serial_artifact_id;
      const id = row?.serial_artifact_id || (row?.serial_size ? archive : '');
      const signature = [task?.id, row?.round, id, active()].join('/');
      if (!retry && inspection?.signature === signature) return;
      const view: RoundInspection = {row:row || undefined, signature, note:''};
      if (task) paintRounds(task.id, recentRounds(result));
      if (!row || !task) {
        view.note = active() ? '等待首轮结果' : '暂无可查看的轮次';
        resetInspector(view);
        return;
      }
      const taskId = task.id;
      const summary = [roundStates[row.status], row.reason].filter(Boolean).join(' · ');
      view.commands = (row.command_results || []).map(step =>
        '命令 ' + step.index + ' ' + (roundStates[step.status] || '未执行')
        + (step.expected_matched === true ? '（匹配串口）' : ''));
      if (row.failed_expected) view.commands.push('预期串口输出 · ' + row.failed_expected);
      if (result.source === 'titanx') {
        view.team = true;
        view.platformTaskId = result.platform_task_id;
        view.note = '正在读取本轮回执…';
        resetInspector(view);
        return inspectTeamRound(view, row, taskId, summary);
      }
      if (!id) {
        const missing = row.serial_artifact_error || result.serial_artifact_error
          || (active() && row.serial_size ? '本次任务结束后可查看串口归档。' : '这轮没有保存串口日志。');
        view.note = [summary, missing].filter(Boolean).join(' · ');
        resetInspector(view);
        return;
      }
      view.download = {url:artifactURL(id), label:row.serial_artifact_id ? '下载本轮串口' : '下载本次串口'};
      view.note = '正在读取本轮串口…';
      resetInspector(view);
      const request = logRequest = new AbortController(), gen = sequence;
      const options: RequestInit = {signal:request.signal};
      if (!row.serial_artifact_id) {
        const offset = row.serial_offset ?? 0;
        options.headers = {Range:'bytes=' + offset + '-' + (offset + (row.serial_size ?? 0) - 1)};
      }
      try {
        const response = await fetch(view.download.url, options);
        if (!response.ok || options.headers && response.status !== 206) throw new Error('串口日志暂不可用或已过期。');
        const raw = await response.text();
        if (!currentInspection(view, request, gen)) return;
        const prefix = 'DECKLAB-CASE ' + taskId + ' ' + row.round + ' ';
        const preview = raw.replace(/\r\n/g,'\n').replace(/\x1b\[[0-?]*[ -/]*[@-~]/g,'')
          .split('\n').map(line => line.startsWith(prefix) ? line.slice(prefix.length) : line).join('\n').trimStart();
        view.serial = {raw, preview};
        view.note = [summary, row.serial_lines ? row.serial_lines + ' 行' : '',
          row.serial_incomplete ? '串口记录有缺口' : ''].filter(Boolean).join(' · ');
        paintInspector();
      } catch (error) {
        if (!currentInspection(view, request, gen)) return;
        view.note = failure(error).message;
        paintInspector();
      }
    }
    async function findRound(number: number, signal: AbortSignal) {
      const id = task?.result?.report_artifact_id;
      if (!id) return null;
      const response = await fetch(artifactURL(id), {signal});
      if (!response.ok || !response.body) throw new Error('轮次记录暂不可用或已过期。');
      const reader = response.body.getReader();
      const decoder = new TextDecoder();
      let tail = '';
      try {
        while (true) {
          const {value, done} = await reader.read();
          const lines = (tail + decoder.decode(value,{stream:!done})).split('\n');
          tail = done ? '' : (lines.pop() || '');
          for (const line of lines) {
            if (!line.trim()) continue;
            const row: Round = JSON.parse(line);
            if (row.round === number) return row;
            if (row.round > number) return null;
          }
          if (done) return null;
        }
      } finally { await reader.cancel().catch(()=>{}); }
    }
    function render() {
      renderLocalControls();
      if (teamView() && teamCase) renderTeamCase();
      const box = $('board-tests-result');
      if (!task) { mount(null, box); return; }
      const result = task.result || {};
      const total = task.progress?.total;
      const issue = result.first_issue;
      mount(h(Fragment, null,
        h('div', {class:'board-tests-summary'},
          h('strong', null, result.case_name || names[result.case || ''] || '板卡用例'),
          h('span', {'data-state':task.state}, states[task.state] || task.state)),
        result.source === 'titanx' && h('p', null, 'TitanX · ' + result.platform_device + ' · ' +
          (result.platform_task_id ? '任务 ' + result.platform_task_id : result.platform_plan)),
        result.retry_of && h('p', null, '复测 TitanX 原计划 ' + result.retry_of.plan_id +
          ' · 第 ' + result.retry_of.round + ' 轮 · 失败记录 ' + result.retry_of.record_id),
        h('p', null, '通过 ' + (result.completed_rounds || 0) + ' 轮' + (total ? ' / ' + total : '')
          + (result.in_flight ? ' · 正在观察第 ' + result.in_flight + ' 轮' : '')
          + (result.current_command ? ' · 命令 ' + result.current_command + ' / ' + result.total_commands : '')),
        task.cancel_requested && active() && h('p', null, result.current_command
          ? '等待当前命令的串口结果，随后停止。' : '等待本轮观察结束，随后停止。'),
        task.flash?.recovery_required && (task.kind === 'team-plan'
          ? h('p', null, '先在 TitanX 核对原计划及板端操作是否结束，再解除复测限制。')
          : result.service && h('p', null, '板卡仍保留给本任务。确认板端服务 ' + result.service + ' 已结束后释放。')),
        issue ? h('p', null, '第 ' + issue.round + ' 轮 · ' + roundStates[issue.status] + ' · ' + issue.reason)
          : task.error && h('p', null, task.error),
        result.report_artifact_id && h('a', {href:artifactURL(result.report_artifact_id), class:'log-download'}, '下载全部轮次与原始回读'),
        result.report_artifact_error && h('p', null, result.report_artifact_error)), box);
      if (selectedRun && selectedRun !== task.id) return;
      const rows = recentRounds(result);
      paintRounds(task.id, rows);
      if (!logRequest || !round) inspectRound(rows.find(row => row.round === round?.round) || round || rows[0]);
    }
    async function follow(id: string, byRequest=false) {
      window.clearTimeout(timer);
      const gen=sequence;
      const request = ++followSequence;
      try {
        const result=await client.request<TaskReply>('/api/task?'+(byRequest?'request_id=':'id=')+encodeURIComponent(id)+query());
        if (!current(gen) || request !== followSequence) return;
        if (task?.id !== result.task.id) { round = null; resetInspector(); }
        task=result.task;
        rememberRun(task);
        if (active()) runningId = task.id;
        else if (runningId === task.id) runningId = null;
        selectedRun = task.id;
        // Reading a different historical run cannot resolve an unknown submission.
        if (byRequest && requestId === id) trackRequest(null);
        localStatus = '';
        render();
        if(active()) timer=global.setTimeout(()=>follow(result.task.id),1000);
      } catch(error) {
        if (!current(gen) || request !== followSequence) return;
        const problem = failure(error);
        message(problem.message);
        if (!byRequest && selectedRun === id && task?.id !== id) resetInspector({note:problem.message});
        if (!byRequest && ![401,403,404].includes(problem.status)) timer=global.setTimeout(()=>follow(id),2000);
      }
    }
    async function open(existing?: {id: string}) {
      const board = getView();
      if (!board?.serial) return;
      selected = board;
      const gen=++sequence;
      visual.reset(board);
      const retry = existing ? null : linkedRetry(selected.serial);
      team.groups = null;
      selectSource(retry ? 'team' : 'local');
      window.clearTimeout(timer);
      task=null; pending=false; lookingUp=false; requestId=null; runningId=null; round=null;
      cases=[];allowedBuiltins=[];canCreate=false;
      localCaseId = selectedRun = '';
      definition.hide();
      resetInspector();
      try { requestId=global.sessionStorage.getItem('decklab-board-test:'+selected.serial); } catch (_) {}
      runHistory.clear();
      mount(null, $('board-tests-rounds'));
      if (!dialog.open) dialog.showModal();
      if (retry) showTeamCase(null, retry);
      message('正在读取用例…');
      render();
      try {
        const [hardware, history, definitions]=await Promise.all([
          client.request<HardwareReply>('/api/hardware?'+query().slice(1)+'&test_cases=1&connection_id='+encodeURIComponent(selected.connectionId || '')),
          client.request<{tasks: BoardTask[]}>('/api/tasks?limit=100&target_serial='+encodeURIComponent(selected.serial)),
          catalog.request<{cases: LocalCase[]}>('/api/board-test-cases')
        ]);
        if (!current(gen)) return;
        allowedBuiltins = hardware.test_cases || [];
        cases = definitions.cases;
        canCreate = true;
        populateCases();
        const runs=history.tasks.filter(t => t.kind === 'board-test' || t.kind === 'team-plan');
        const running = runs.find(run=>['queued','running'].includes(run.state));
        runningId = running?.id;
        for(const run of runs) rememberRun(run);
        selectedRun = (existing || running || runs[0])?.id || '';
        render();
        if (requestId) await lookupLocal();
        else if (existing || runs.length) await follow((existing || running || runs[0]).id);
        if (current(gen) && !allowedBuiltins.length) message(hardware.test_cases_reason || '当前板卡的测试连接暂不可用。');
        else if (current(gen) && !task && !requestId) {
          const link = hardware.test_case_connection;
          message(link ? '已核对 USB 调试连接 '+link.usb_port+' · 板端串口 '+link.uart : '');
        }
        if (current(gen)) render();
      } catch(error) { if(current(gen)) message(failure(error).message); }
    }
    $('b-board-tests').addEventListener('click',()=>open());
    dialog.addEventListener('close',()=>{
      if (!dialog.open) {
        sequence++;
        window.clearTimeout(timer);
        visual.close();
        resetInspector();
      }
    });
    async function jumpToRound(event: FormSubmit) {
      event.preventDefault();
      const number = Number(new FormData(event.currentTarget).get('round'));
      if (!Number.isSafeInteger(number) || number < 1 || !task) return;
      const recent = recentRounds(task.result || {}).find(row => row.round === number);
      if (recent) { inspectRound(recent); return; }
      const view: RoundInspection = {row:round || undefined, team:inspection?.team, note:'正在查找轮次…'};
      resetInspector(view);
      const request = logRequest = new AbortController(), gen = sequence;
      try {
        const row = await findRound(number, request.signal);
        if (!currentInspection(view, request, gen)) return;
        if (row) inspectRound(row);
        else {
          view.note = '没有找到这一轮。';
          paintInspector();
        }
      } catch(error) {
        if (!currentInspection(view, request, gen)) return;
        view.note = failure(error).message;
        paintInspector();
      }
    }
    async function launchLocal() {
      if (blocked() || !dialog.open) return;
      const amount=Number(runAmount);
      const minutes=runUnit==='minutes';
      if (!Number.isInteger(amount) || amount<1 || amount>10000) { message('请填写 1 到 10000 的整数。'); return; }
      const item=chosen();
      if (!item) return;
      const action=item.kind==='shell'?'以 root 执行 Shell 脚本。':item.id==='rtc-wake'?'挂起。':'重启。';
      if (!global.confirm('开始 '+item.name+'？板卡将'+action)) return;
      const gen=sequence, id=global.crypto.randomUUID?.() || Array.from(global.crypto.getRandomValues(new Uint8Array(16)),
        n=>n.toString(16).padStart(2,'0')).join('');
      trackRequest(id);
      pending=true;
      render();
      try {
        const response=await client.request<TaskReply>('/api/task-start',{...scope(),kind:'board-test',case:item.id,request_id:id,
          ...(item.kind==='shell'?{case_revision:item.revision}:{}),
          ...(minutes?{seconds:amount*60}:{rounds:amount})});
        if (!current(gen)) return;
        await acknowledgeRun(response.task);
      } catch(cause) {
        if (!current(gen)) return;
        const error = failure(cause);
        if (error.result && error.status < 500) trackRequest(null);
        message(requestId ? '未收到提交回执，请查询原任务。' : error.message);
      } finally {
        if(current(gen)) {pending=false;render();}
      }
    }
    async function acknowledgeRun(run: BoardTask) {
      rememberRun(run);
      selectedRun = run.id;
      if (['queued','running'].includes(run.state)) runningId = run.id;
      trackRequest(null);
      await follow(run.id);
    }
    async function lookupLocal() {
      if (!requestId || pending || lookingUp) return;
      const gen = sequence;
      lookingUp = true;
      renderLocalControls();
      try { await follow(requestId, true); }
      finally {
        if (current(gen)) { lookingUp = false; renderLocalControls(); }
      }
    }
    async function cancelLocal() {
      if (!task || !active() || pending) return;
      const gen=sequence, id=task.id;
      pending=true;render();
      try { await client.request('/api/task-cancel',{...scope(),id}); if(current(gen)) await follow(id); }
      catch(error) { if(current(gen)) message(failure(error).message); }
      finally { if(current(gen)) {pending=false;render();} }
    }
    async function releaseLocal() {
      if (!task?.flash?.recovery_required || pending) return;
      const reason = global.prompt(task.kind === 'team-plan'
        ? '核实 TitanX 原计划及板端操作已结束后，填写解除复测限制的依据。'
        : '核实原用例已结束后，填写释放板卡的依据。');
      if (!reason?.trim()) return;
      const gen=sequence, original=task;
      pending=true;
      renderLocalControls();
      try {
        const url = '/api/task?id=' + encodeURIComponent(original.id) + query();
        await window.DeckLabTaskRecovery.confirmAttempt(client.request, original,
          {key:selected.key, serial:selected.serial}, url, reason.trim());
        if(current(gen)) await follow(original.id);
      } catch(error) { if(current(gen)) message(failure(error).message); }
      finally { if(current(gen)) {pending=false;render();} }
    }
    paintInspector();
    return {open};
  }
  const registered = {create};
  Object.assign(global, {DeckLabBoardTests:registered});
  return registered;
})(window);
