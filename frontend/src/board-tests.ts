// Board test controls observe durable collector-side tasks.
const deckLabBoardTests = (function (browser: Window) {
  'use strict';

  interface BoardSelection {key: string; serial: string; label?: string; connectionId?: string}
  interface UIOptions {
    byId(id: string): HTMLElement;
    fetch: typeof fetch;
    getView(): BoardSelection | null;
    copyText?(value: string, silent?: boolean, parent?: HTMLElement): unknown;
    openAdbReceipt?(task: BoardTask): void;
  }
  interface RequestClient {request<T extends object>(endpoint: string, body?: object): Promise<T>}
  interface CaseCommand {command?: string; expected?: string}
  interface LocalCaseDraft {id?: string; revision?: number; name?: string; timeout?: number; script?: string; commands?: CaseCommand[]}
  interface LocalCase extends LocalCaseDraft {id: string; name: string; kind: string; description?: string; steps?: string[]; mechanisms?: string[]}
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
  interface RetryTarget {plan_id: string; job_id: string; record_id: string}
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
  interface BoardTask {
    id: string;
    kind: string;
    state: string;
    cancel_requested?: boolean;
    error?: string;
    created?: number;
    progress?: {total?: number};
    flash?: {recovery_required?: boolean; attempt_id?: string};
    result?: BoardResult;
  }
  interface TaskReply {task: BoardTask}
  interface HardwareReply {
    test_cases?: string[];
    test_cases_reason?: string;
    test_case_connection?: {usb_port: string; uart: string};
  }
  type ReceiptKind = 'serial-command' | 'ssh-command' | 'adb-command';
  interface TeamEntry {id: number; name: string; code?: string; automated?: boolean; review_status?: number | null; order?: number; times?: number}
  interface TeamReceipt {id: string; round?: number; exit_code?: number; state: string; command_id?: string}
  interface TeamDetails {
    case: TeamEntry & {runnable?: boolean; prerequisite?: string; steps: CaseCommand[]};
    mapped?: boolean;
    retry_of?: RetryTarget & {round: number};
    adb_receipts?: TeamReceipt[];
    ssh_receipts?: TeamReceipt[];
    serial_receipts?: TeamReceipt[];
  }
  interface TeamCases {configured?: boolean; page: number; total: number; page_size: number; cases: TeamEntry[]; members?: TeamEntry[]}
  interface TeamBrowserView {
    group: string; groups: TeamEntry[] | null; draft: string; query: string;
    page: number; pages: number; items: TeamEntry[]; picked: number | null; busy: boolean; status: string;
  }
  interface TeamCaseView {
    request: number; generation: number; retry?: RetryTarget; data?: TeamDetails; status: string;
  }
  interface TeamCommand extends TeamReceipt {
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
  interface VisualCase {
    id: string;
    title: string;
    steps: string;
    assertion: string;
    requirement?: string;
    custom?: boolean;
    version?: string;
    session?: string;
    camera_test_card?: boolean;
  }
  interface VisualCatalog {cases: VisualCase[]; revision: string}
  const visualDefinitionFields = ['title', 'steps', 'assertion'] as const;
  type VisualDefinition = Pick<VisualCase, typeof visualDefinitionFields[number]>;
  type VisualEditorAction = 'draft' | 'save';
  interface VisualEditor {
    original?: VisualCase;
    values: VisualDefinition & {description: string};
    pending: VisualEditorAction | null;
    status: string;
  }
  const visualStages = [
    ['desktop', '已登录桌面'],
    ['setup', '首次设置'],
    ['login', '登录与锁屏'],
    ['post-setup', '登录与桌面整组'],
  ] as const;
  type VisualStage = typeof visualStages[number][0];
  interface LoginAccount {username: string; password_saved: boolean; allow_mcp: boolean}
  interface VisualResult {
    id: string;
    verdict: string;
    answer?: string;
    turn_id?: string;
    screenshot?: object;
    input_observations?: object[];
    desktop_connection?: {provider: string; transport?: string};
  }
  interface VisualRun {
    run_id: string;
    state: string;
    board?: {serial: string};
    cases: VisualCase[];
    results: VisualResult[];
    stage?: string;
    login?: {desktop_handoff?: boolean};
    media?: {state?: string};
    error?: string;
    release_identity?: {error?: string};
    lease_released?: boolean;
    current_case?: string;
    stopped_at?: string;
  }
  interface VisualHistory {
    run_id: string;
    state: string;
    title: string;
    created: number;
    completed: number;
    total: number;
    verdicts: Record<string, number>;
  }
  interface VisualHistoryView {
    open: boolean; busy: boolean; rows: VisualHistory[]; next: string; status: string;
  }
  interface VisualObservation {
    id: string;
    busy: boolean;
    starting?: boolean;
    uncertain?: boolean;
    reading?: boolean;
    timer?: number;
    data?: VisualRun;
    problem?: string;
  }
  interface OptionEntry {id: string | number; title: string}
  const librarySources = [
    {id:'local', label:'本地用例'},
    {id:'team', label:'TitanX 团队用例'},
    {id:'visual', label:'图形用例'},
  ] as const;
  type LibrarySource = typeof librarySources[number]['id'];
  interface LibraryProps {
    source: LibrarySource;
    board: BoardSelection | undefined;
    panels: Record<LibrarySource, (host: HTMLElement | null) => void>;
    select(source: LibrarySource): void;
    openTitanX(): void;
    close(): void;
  }
  type ButtonClick = import('preact').TargetedMouseEvent<HTMLButtonElement>;
  type ControlEvent<T extends HTMLElement> = import('preact').TargetedEvent<T>;
  type FormSubmit = import('preact').TargetedSubmitEvent<HTMLFormElement>;
  const global = browser as Window & {
    DeckLabBoardTests: {create: typeof create};
    DeckLabTasks: {createClient(fetch: typeof browser.fetch): RequestClient};
    DeckLabTitanX: {openBoard(board: BoardSelection): void};
    DeckLabDeviceAgent?: {
      openCaseReplay(id: string, caseId: string, active: () => boolean, signal?: AbortSignal): Promise<void>;
      openArchive(id: string, live?: {serial: string; target: string}): void;
    };
  };
  const {h, render: mount, Fragment, Component, createRef} = global.preact;
  const names: Record<string, string> = {'reboot-aging':'软件重启老化（NOR → UFS → Debian）','rtc-wake':'深度挂起与 RTC 唤醒'};
  const states: Record<string, string> = {queued:'排队',running:'运行中',completed:'已完成',failed:'失败',cancelled:'已取消',interrupted:'已中断'};
  const roundStates: Record<string, string> = {passed:'通过',failed:'失败',uncertain:'无结果',cancelled:'已停止'};
  const verdicts: Record<string, string> = {PASS:'通过', FAIL:'失败', INCONCLUSIVE:'无结论'};

  function failure(cause: unknown) {
    if (!(cause instanceof Error)) return {message: String(cause), status: 0, result: false};
    const status = 'status' in cause && typeof cause.status === 'number' ? cause.status : 0;
    return {message: cause.message, status, result: 'result' in cause && Boolean(cause.result)};
  }
  function caseScreenshots(runId: string, caseId: string, result?: VisualResult) {
    const images = (result?.input_observations || []).map((_, index) =>
      ({label:'输入前截图 ' + (index + 1), before:String(index + 1)}));
    if (result?.screenshot) images.unshift({label:'最终截图', before:''});
    return images.length ? h('p', null, images.map(({label, before}, index) => {
      const params = new URLSearchParams({run_id:runId, case_id:caseId});
      if (before) params.set('before', before);
      return h(Fragment, {key:before}, index ? ' · ' : null,
        h('a', {href:'/api/visual-case-screenshot?' + params, target:'_blank', rel:'noopener'}, label));
    })) : null;
  }

  interface VisualResultsProps {
    run: VisualRun;
    serial: string;
    replayScope(runId: string): () => boolean;
  }
  interface VisualReplayState {
    pendingCase: string;
    failedCase: string;
    problem: string;
  }
  class VisualResults extends Component<VisualResultsProps & import('preact').ClassAttributes<VisualResults>, VisualReplayState> {
    state = {pendingCase:'', failedCase:'', problem:''};
    private request: {caseId: string; controller: AbortController} | null = null;

    private abortRequest() {
      const request = this.request;
      this.request = null;
      request?.controller.abort();
    }

    componentWillUnmount() { this.abortRequest(); }

    cancelReplay() {
      if (!this.request) return;
      this.abortRequest();
      this.setState({pendingCase:''});
    }

    private async replay(caseId: string) {
      const runId = this.props.run.run_id;
      const inScope = this.props.replayScope(runId);
      if (!inScope() || this.request?.caseId === caseId) return;
      this.abortRequest();
      const request = this.request = {caseId, controller:new AbortController()};
      const signal = request.controller.signal;
      const active = () => this.request === request && !signal.aborted && inScope();
      this.setState({pendingCase:caseId, failedCase:'', problem:''});
      let problem = '';
      try {
        const agent = global.DeckLabDeviceAgent;
        if (!agent) throw new Error('图形回放未加载。');
        await agent.openCaseReplay(runId, caseId, active, signal);
      } catch (error) {
        if (active()) problem = failure(error).message;
      } finally {
        if (this.request === request) {
          this.request = null;
          this.setState({pendingCase:'', failedCase:problem ? caseId : '', problem});
        }
      }
    }

    render({run, serial}: VisualResultsProps, {pendingCase, failedCase, problem}: VisualReplayState) {
      const running = run.state === 'running' || run.state === 'queued';
      const interrupted = run.state === 'interrupted' ? run.current_case || run.stopped_at : undefined;
      const interruptedReplay = run.board?.serial === serial ? interrupted : undefined;
      const rows = new Map(run.results.map(row => [row.id, row]));
      // Keeping each case keyed preserves the user's opened evidence during polling.
      return h(Fragment, null, run.cases.map(item => {
        const row = rows.get(item.id);
        const state = row ? verdicts[row.verdict] : interrupted === item.id || run.stopped_at === item.id ? '执行中断'
          : running ? run.current_case === item.id ? '运行中' : '等待执行' : '未执行';
        const {provider, transport} = row?.desktop_connection || {};
        const canReplay = row?.turn_id || row?.screenshot || row?.input_observations?.length || interruptedReplay === item.id;
        const pending = pendingCase === item.id;
        return h('li', {key:item.id}, h('details', null,
          h('summary', null, item.title + ' · ' + state),
          h('p', null, row?.answer || item.requirement || item.assertion),
          provider && h('p', null, [provider.toUpperCase(),
            transport === 'usb' ? 'USB' : transport === 'network' ? '网络' : ''].filter(Boolean).join(' · ')),
          canReplay && h(Fragment, null,
            h('button', {type:'button', 'aria-disabled':pending || undefined, onClick:() => this.replay(item.id)}, '查看执行回放'),
            h('span', {class:'log-note', role:'status'}, pending ? '正在读取图形回放…' : failedCase === item.id ? problem : '')),
          caseScreenshots(run.run_id, item.id, row)));
      }));
    }
  }

  function options(host: HTMLSelectElement, entries: OptionEntry[]) {
    // Keep the existing select and native change behavior while updating its options.
    mount(h(Fragment, null, entries.map(entry => h('option', {key: entry.id, value: entry.id}, entry.title))), host);
  }
  interface CommandDraft extends CaseCommand {key: number}
  interface CaseEditor {
    item: LocalCaseDraft;
    commands: CommandDraft[];
    changes: number;
    saving: boolean;
    status: string;
  }

  function DefinitionView({item}: {item: LocalCase}) {
    const shell = item.kind === 'shell';
    return h('div', {id:'board-tests-definition-view'},
      h('p', {id:'board-tests-case-rules', class:'log-note', hidden:!shell},
        shell && '以 root 依次执行，每轮超时 '+item.timeout+' 秒。退出码须为 0，并核对已配置的串口输出。'),
      h('ol', {id:'board-tests-case-steps', hidden:shell && !item.commands?.length},
        shell ? item.commands?.map((step, index) => h('li', {key:index},
          h('pre', {'data-i18n-ignore':''}, step.command || ''),
          step.expected && h('p', null, '预期串口输出 · ', h('span', {'data-i18n-ignore':''}, step.expected))))
          : item.steps?.map((step, index) => h('li', {key:index}, step))),
      h('h4', {id:'board-tests-trigger-title', hidden:!item.script}, shell ? 'Shell 脚本' : '主要触发命令'),
      h('pre', {id:'board-tests-case-script', hidden:!item.script, 'data-i18n-ignore':''}, item.script),
      h('details', {id:'board-tests-mechanisms', hidden:!item.mechanisms?.length},
        h('summary', null, '运行与通过判定'), h('ul', {id:'board-tests-case-mechanisms'},
          item.mechanisms?.map((detail, index) => h('li', {key:index}, detail)))));
  }

  interface CaseFormProps {
    editor: CaseEditor;
    add(): void;
    remove(command: CommandDraft): void;
    submit(form: HTMLFormElement): void;
  }
  function CaseForm({editor, add, remove, submit}: CaseFormProps) {
    const {item, commands} = editor;
    return h('form', {id:'board-tests-case-form', onInput:() => {editor.changes++;},
      onSubmit:(event: FormSubmit) => {event.preventDefault(); submit(event.currentTarget);}},
      h('div', {class:'board-tests-editor-fields'},
        h('label', {class:'ft-field'}, '名称',
          h('input', {id:'board-tests-case-name', name:'name', defaultValue:item.name || '', maxLength:80, required:true})),
        h('label', {class:'ft-field'}, '每轮超时（秒）',
          h('input', {id:'board-tests-case-timeout', name:'timeout', type:'number', min:1, max:180,
            defaultValue:String(item.timeout || 60), required:true}))),
      h('p', {class:'log-note'}, '命令在所选板卡上以 root 依次执行。预期输出按原文查找，可留空。需要共用变量或工作目录时，把命令放在同一条中。'),
      h('div', {id:'board-tests-commands'}, commands.map((step, index) => h('section', {key:step.key, class:'board-tests-command'},
        h('div', {class:'board-tests-log-head'}, h('strong', null, '命令 '+(index+1)),
          h('button', {type:'button', hidden:commands.length < 2, onClick:() => remove(step)}, '移除此命令')),
        h('label', {class:'ft-field'}, 'Shell 命令', h('textarea', {name:'command', rows:step.command?.includes('\n') ? 5 : 2,
          spellcheck:false, required:true, defaultValue:step.command || ''})),
        h('label', {class:'ft-field'}, '预期串口输出（可选）', h('input', {name:'expected', maxLength:256, spellcheck:false,
          defaultValue:step.expected || ''}))))),
      h('button', {id:'board-tests-add-command', type:'button', disabled:commands.length >= 16, onClick:add}, '添加命令'),
      h('button', {id:'board-tests-save-case', class:'pri', type:'submit', disabled:editor.saving}, '保存用例'),
      h('span', {id:'board-tests-edit-status', role:'status'}, editor.status));
  }

  function CaseLibrary({source, board, panels, select, openTitanX, close}: LibraryProps) {
    const icon = (name: string) => h('svg', {class:'icon', 'aria-hidden':'true'},
      h('use', {href:'/static/icons.svg#i-' + name}));
    return h(Fragment, null,
      h('header', {class:'board-tests-head'},
        h('div', null, h('h2', {id:'board-tests-title'}, '用例库'),
          h('small', {id:'board-tests-board', 'data-i18n-ignore':''}, board && (board.label || board.key) + ' · SN ' + board.serial)),
        h('button', {id:'board-tests-close', type:'button', class:'icon-button', 'aria-label':'关闭', title:'关闭',
          onClick:close}, icon('close'))),
      h('div', {class:'board-tests-body'},
        h('div', {class:'case-toolbar'},
          h('div', {class:'board-tests-sources is-tabs', role:'group', 'aria-label':'用例来源'},
            librarySources.map(({id, label}) => h('button', {key:id, id:'board-tests-' + id + '-tab',
              type:'button', 'aria-pressed':source === id, 'aria-controls':'board-tests-' + id,
              onClick:() => select(id)}, label))),
          h('button', {id:'titanx-setup-open', type:'button', hidden:source !== 'team', onClick:openTitanX},
            icon('settings'), '工位接入')),
        librarySources.map(({id}) => h(id === 'local' ? 'div' : 'section',
          {key:id, id:'board-tests-' + id, hidden:source !== id, ref:panels[id]}))));
  }

  interface Elements {
    (id: 'b-board-tests'): HTMLButtonElement;
    (id: 'board-tests-dialog'): HTMLDialogElement;
    (id: 'board-tests-case-name'): HTMLInputElement;
    (id: string): HTMLElement;
  }
  function create({byId,fetch,getView,copyText,openAdbReceipt}: UIOptions) {
    const $ = byId as Elements;
    const client = global.DeckLabTasks.createClient(fetch);
    // The owner-only catalogue accepts definition fields. The terminal client also adds its input-lease identity.
    const catalog = global.DeckLabTasks.createClient((url, options) => browser.fetch(url, options));
    const dialog = $('board-tests-dialog');
    // Selection is set before a dialog starts requests or accepts action events.
    let selected: BoardSelection;
    let source: LibrarySource = 'local', navigationRevision = 0;
    const teamView = () => source === 'team';
    const visualView = () => source === 'visual';
    // Move the original panel contents into stable hosts so their own Preact roots,
    // form input, and archived evidence survive navigation in current and installed pages.
    const panels = Object.fromEntries(librarySources.map(({id}) => {
      const content = Array.from($('board-tests-' + id).childNodes);
      return [id, (host: HTMLElement | null) => {
        if (host && !host.hasChildNodes()) host.append(...content);
      }];
    })) as LibraryProps['panels'];
    function renderLibrary() {
      mount(h(CaseLibrary, {source, board:selected, panels, select:selectSource,
        openTitanX:() => { if (dialog.open && teamView()) global.DeckLabTitanX.openBoard(selected); },
        close:() => dialog.close()}), dialog);
    }
    dialog.replaceChildren();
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
    const definitionHost = $('board-tests-definition');
    // Older installed HTML includes the former static editor inside this same section.
    definitionHost.replaceChildren();
    let canCreate = false, nextCommandKey = 0, definitionKey = 0;
    let viewedCase: LocalCase | null = null, draft: CaseEditor | null = null;
    const active = () => !!task && ['queued','running'].includes(task.state);
    let teamRequest = 0, detailRequest = 0;
    const team: TeamBrowserView = {
      group:'', groups:null, draft:'', query:'', page:1, pages:0, items:[], picked:null, busy:false, status:'',
    };
    let teamCase: TeamCaseView | null = null;
    const reviewStates = ['待评审', '评审中', '已评审', '评审未通过'];
    function linkedRetry(serial: string): RetryTarget | null {
      const params = new URLSearchParams((global.location?.hash || '').slice(1));
      const plan = params.get('plan'), job = params.get('job'), record = params.get('record');
      if (params.get('device') !== serial || !/^[1-9][0-9]{0,17}$/.test(plan || '')
          || !/^[A-Za-z0-9_-]{1,100}$/.test(job || '') || !/^[1-9][0-9]{0,17}$/.test(record || '')) return null;
      return plan && job && record ? {plan_id:plan, job_id:job, record_id:record} : null;
    }
    async function openOriginalReceipt(entry: TeamReceipt, kind: ReceiptKind, button: HTMLButtonElement,
        gen: number, request: number) {
      if (!openAdbReceipt) return;
      button.disabled = true;
      try {
        const result = await client.request<TaskReply>('/api/task?id=' + encodeURIComponent(entry.id) + query());
        if (!current(gen) || request !== detailRequest) return;
        if (result.task?.id !== entry.id || result.task?.kind !== kind) {
          throw new Error('回执与选择的任务不符');
        }
        dialog.close();
        openAdbReceipt(result.task);
      } catch (error) {
        if (current(gen) && request === detailRequest) message(failure(error).message);
      } finally {
        button.disabled = false;
      }
    }
    function originalReceipts(rows: TeamReceipt[] | undefined, gen: number, request: number, kind: ReceiptKind) {
      if (!openAdbReceipt || !Array.isArray(rows) || !rows.length) return null;
      const channel = {'serial-command':'串口','ssh-command':' SSH ','adb-command':' ADB '}[kind];
      return h('details', null, h('summary', null, '原作业的' + channel + '命令回执'),
        h('ul', null, rows.map(entry => {
          const title = entry.round ? '第 ' + entry.round + ' 轮' : '作业共用步骤';
          const status = Number.isInteger(entry.exit_code) ? '退出码 ' + entry.exit_code : states[entry.state] || entry.state;
          return h('li', {key:entry.id},
            h('button', {type:'button', onClick:(event: ButtonClick) => openOriginalReceipt(entry, kind, event.currentTarget, gen, request)},
              title + ' · ' + status + ' · ' + entry.command_id));
        })));
    }
    async function startTeamCase(item: TeamDetails['case'], form: HTMLFormElement, gen: number, retry?: RetryTarget) {
      if (!current(gen) || taskSubmissionBlocked()) return;
      const count = form.elements.namedItem('rounds') as HTMLInputElement;
      if (!count.reportValidity() || !Number.isInteger(count.valueAsNumber)) return;
      const rounds = count.valueAsNumber;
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
    function teamExecution(data: TeamDetails, gen: number, retry?: RetryTarget) {
      if (!data.mapped) {
        return h(Fragment, null, h('p', null, '此板尚未关联 TitanX 工位，可查看用例。'),
          h('button', {type:'button', onClick:() => global.DeckLabTitanX.openBoard(selected)}, '接入当前板卡'));
      }
      if (!data.case.runnable) {
        return h('p', null, !data.case.automated ? '此用例尚未自动化。'
          : data.case.review_status === 3 ? '此用例评审未通过。' : '无法确认用例的评审状态。');
      }
      return h('form', {class:'team-run-actions', onSubmit:(event: FormSubmit) => {
        event.preventDefault();
        startTeamCase(data.case, event.currentTarget, gen, retry);
      }},
      h('label', {class:'ft-field'}, '轮数',
        h('input', {name:'rounds', type:'number', defaultValue:'1', min:'1', max:'100'})),
      h('button', {class:'pri', type:'submit', disabled:taskSubmissionBlocked()},
        retry ? '在当前板上复测' : '在当前板上执行'));
    }
    function renderTeamCase() {
      const view = teamCase;
      const data = view?.data;
      const item = data?.case;
      mount(h(Fragment, null,
        h('p', {id:'team-detail-prompt', hidden:!!view}, '选择用例查看步骤和执行条件。'),
        h('section', {id:'board-tests-team-detail', hidden:!view, 'aria-busy':!!view && !view.data && !view.status},
          data && item && view ? h(Fragment, null,
            h('h3', {'data-i18n-ignore':''}, item.name),
            h('small', null, reviewStates[item.review_status ?? -1] || '评审状态未知'),
            data.retry_of && h('p', null, '原 TitanX 计划 ' + data.retry_of.plan_id + ' · 第 ' + data.retry_of.round + ' 轮失败'),
            item.prerequisite && h(Fragment, null, h('h4', null, '执行条件'),
              h('p', {'data-i18n-ignore':''}, item.prerequisite)),
            item.steps.length ? h('h4', null, '执行步骤') : null,
            h('ol', null, item.steps.map((step, index) => h('li', {key:index},
              h('span', {'data-i18n-ignore':''}, step.command || ''),
              step.expected && h('p', null, '预期结果 · ', h('span', {'data-i18n-ignore':''}, step.expected))))),
            !item.steps.length && h('p', null, '该用例尚未填写步骤。'),
            h('div', {class:'team-execution'}, h('small', null, '执行板卡'),
              h('strong', {'data-i18n-ignore':''}, selected.label || selected.key || selected.serial),
              teamExecution(data, view.generation, view.retry)),
            originalReceipts(data.adb_receipts, view.generation, view.request, 'adb-command'),
            originalReceipts(data.ssh_receipts, view.generation, view.request, 'ssh-command'),
            originalReceipts(data.serial_receipts, view.generation, view.request, 'serial-command'))
          : view && h('p', {role:'status'}, view.status || '正在读取用例…'))), teamCaseHost);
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
    let visualCatalog: VisualCatalog | null = null;
    let visualArchive: {id: string; live: boolean} | null = null;
    let visualFocus: VisualObservation | null = null, visualLatest: VisualObservation | null = null;
    const visualHistory: VisualHistoryView = {open:false, busy:false, rows:[], next:'', status:''};
    const visualRunBusy = () => !!(visualLatest?.busy || visualFocus?.busy || visualFocus?.reading);
    // Older shells already render these sections. Adopt their position without needing new asset routes.
    function viewMount(id: string, legacy: string, section = $('board-tests-visual')) {
      const existing = section.querySelector<HTMLElement>('#' + id);
      if (existing) return existing;
      const host = document.createElement('div');
      host.id = id;
      const replaced = section.querySelectorAll(legacy);
      replaced[0]?.before(host);
      replaced.forEach(node => node.remove());
      return host;
    }
    const launchHost = viewMount('board-tests-visual-launch', '.board-tests-visual-controls');
    const visualManagementHost = viewMount('board-tests-visual-management', '#board-tests-visual > .board-tests-sources');
    const visualEditorHost = viewMount('board-tests-visual-editor-host', '#board-tests-visual-editor');
    const visualDefinitionHost = viewMount('board-tests-visual-details', '#board-tests-visual-definition');
    const loginHost = viewMount('board-tests-visual-feedback',
      '#board-tests-visual-camera-field, #board-tests-visual-login, #board-tests-visual-status, #board-tests-visual-copy-run');
    const visualHistoryHost = viewMount('board-tests-visual-history-host', '#board-tests-visual-history-panel');
    const visualResults = $('board-tests-visual-results'), resultView = createRef<VisualResults>();
    const teamSection = $('board-tests-team');
    const teamControlsHost = viewMount('board-tests-team-controls', '#board-tests-team-search', teamSection);
    const teamResultsHost = viewMount('board-tests-team-results', '#board-tests-team-status, #board-tests-team-list, .team-pagination', teamSection);
    const teamCaseHost = viewMount('board-tests-team-case', '#team-detail-prompt, #board-tests-team-detail', teamSection);
    const localSection = $('board-tests-local'), localRuns = $('board-tests-runs');
    const localControlsHost = viewMount('board-tests-local-controls', ':scope > .board-tests-form, :scope > .board-tests-actions', localSection);
    const localHistoryHost = viewMount('board-tests-local-history', ':scope > label.ft-field', localRuns);
    const localJumpHost = viewMount('board-tests-local-jump', '#board-tests-jump', localRuns);
    const inspectorHost = $('board-tests-inspector');
    // Older installed pages include the former static inspector contents.
    inspectorHost.replaceChildren();
    let visualStage: VisualStage = 'desktop', visualCaseId = '', visualCamera = false;
    let visualStatus = '', visualCopyId = '', visualCopyLabel = '复制运行编号', definitionOpen = false;
    let loginUser = '', loginMcp = false, loginOpen = false, loginStatus = '';
    let loginPassword: HTMLInputElement | null = null;
    let visualEditor: VisualEditor | null = null, visualSavePending = false;
    let historyRequest = 0, catalogRequest = 0;
    let loginAccount: LoginAccount | undefined, loginPending = false, loginRequest = 0;

    function selectSource(next: LibrarySource) {
      if (source !== next) navigationRevision++;
      source = next;
      const visual = visualView();
      if (!visual) {
        stopVisualReads();
        historyRequest++;
        visualHistory.busy = false;
        clearLoginPassword();
        closeVisualEditor();
      }
      renderLibrary();
      detailRequest++;
      teamCase = null;
      if (teamView()) loadTeam(team.page);
      else teamRequest++;
      if (visual) {
        loadVisual();
        if (visualHistory.open) loadVisualHistory();
      }
    }

    const combinedVisual = () => visualStage === 'post-setup';
    const usesLogin = () => visualStage === 'login' || combinedVisual();
    function visualSelection() {
      const cases = visualCatalog?.cases || [];
      if (!combinedVisual()) return cases.filter(item => item.session === visualStage);
      const login = cases.filter(item => item.session === 'login');
      const desktop = cases.filter(item => item.session === 'desktop' && !item.custom);
      return login.length && desktop.length ? [...login, ...desktop] : [];
    }
    function visualOptions(cases: VisualCase[]) {
      const combined = combinedVisual();
      const entries = combined ? [] : cases.map(({id, title}) => ({id, title}));
      if (combined || cases.some(item => !item.custom) || !cases.length) {
        entries.unshift({id:'', title:combined ? '全部登录与桌面用例' : '本阶段全部内置用例'});
      }
      return entries;
    }
    function clearLoginPassword() {
      if (loginPassword) loginPassword.value = '';
    }
    function openVisualArchive() {
      if (!visualArchive || getView()?.serial !== selected.serial) return;
      const {id, live} = visualArchive;
      dialog.close();
      global.DeckLabDeviceAgent?.openArchive(id, live ? {serial:selected.serial, target:selected.label || selected.key} : undefined);
    }
    function copyVisualRun() {
      visualCopyLabel = copyText && copyText(visualCopyId, true, dialog) ? '已复制运行编号' : visualCopyId;
      renderVisualControls();
    }
    function changeVisualStage(stage: string) {
      const option = visualStages.find(([id]) => id === stage);
      if (!option) return;
      visualStage = option[0];
      populateVisual();
      if (usesLogin() && !loginPending) updateLoginAccount();
      else clearLoginPassword();
    }
    function canLaunchVisual() {
      const cases = visualSelection();
      return !!(!visualRunBusy() && selected?.connectionId &&
        (cases.some(entry => entry.id === visualCaseId) || cases.some(entry => !entry.custom)) &&
        (!usesLogin() || (loginAccount?.password_saved && !loginPending)));
    }
    function renderVisualControls() {
      const cases = visualSelection();
      const item = cases.find(entry => entry.id === visualCaseId);
      const usesCamera = cases.some(row => row.camera_test_card && (!visualCaseId || row.id === visualCaseId));
      if (!usesCamera) visualCamera = false;
      const login = usesLogin();
      const connected = Boolean(selected?.connectionId);
      const visualBusy = visualRunBusy();
      const loginLocked = loginPending || visualBusy || !connected;
      const savedPassword = Boolean(loginAccount?.password_saved);
      mount(h('div', {class:'board-tests-form board-tests-visual-controls'},
        h('label', {class:'ft-field'}, '阶段', h('select', {id:'board-tests-visual-stage', value:visualStage,
          disabled:visualBusy, onChange:(event: ControlEvent<HTMLSelectElement>) => changeVisualStage(event.currentTarget.value)},
          visualStages.map(([id, title]) => h('option', {key:id, value:id}, title)))),
        h('label', {class:'ft-field'}, '图形用例', h('select', {id:'board-tests-visual-case', value:visualCaseId,
          disabled:visualBusy || combinedVisual(), onChange:(event: ControlEvent<HTMLSelectElement>) => {
            visualCaseId = event.currentTarget.value;
            renderVisualControls();
          }}, visualOptions(cases).map(({id, title}) => h('option', {key:id, value:id}, title)))),
        h('button', {type:'button', id:'board-tests-visual-run', class:'pri', disabled:!canLaunchVisual(), onClick:launchVisual}, '运行图形用例'),
        h('button', {type:'button', id:'board-tests-visual-archive', hidden:!visualArchive, onClick:openVisualArchive},
          visualArchive?.live ? '查看实时步骤' : '查看会话归档')), launchHost);
      mount(h('div', {class:'board-tests-sources', role:'group', 'aria-label':'管理图形用例'},
        h('button', {type:'button', id:'board-tests-visual-create', disabled:visualSavePending,
          onClick:() => openVisualEditor()}, '新建用例'),
        h('button', {type:'button', id:'board-tests-visual-history', 'aria-expanded':visualHistory.open,
          'aria-controls':'board-tests-visual-history-panel', onClick:toggleVisualHistory}, '执行记录'),
        h('button', {type:'button', id:'board-tests-visual-reload', onClick:() => loadVisual(undefined, false)}, '刷新目录')),
      visualManagementHost);
      mount(h('details', {id:'board-tests-visual-definition', hidden:!item, open:definitionOpen,
        onToggle:(event: ControlEvent<HTMLDetailsElement>) => { definitionOpen = event.currentTarget.open; }},
        h('summary', null, '用例详情'),
        h('p', {id:'board-tests-visual-steps'}, item?.steps),
        h('p', {id:'board-tests-visual-assertion'}, item?.assertion),
        h('button', {type:'button', id:'board-tests-visual-edit', disabled:visualSavePending, onClick:() => openVisualEditor(item)},
          item?.custom ? '修改用例' : '复制为自定义用例')), visualDefinitionHost);
      mount(h(Fragment, null,
        h('label', {id:'board-tests-visual-camera-field', class:'ft-check', hidden:!usesCamera},
          h('input', {id:'board-tests-visual-camera', type:'checkbox', checked:visualCamera, disabled:visualBusy,
            onChange:event => { visualCamera = event.currentTarget.checked; }}), '相机已连接且只对准测试卡'),
        h('details', {id:'board-tests-visual-login', hidden:!login, open:loginOpen,
          onToggle:(event: ControlEvent<HTMLDetailsElement>) => { loginOpen = event.currentTarget.open; }},
          h('summary', {id:'board-tests-visual-login-summary'}, savedPassword ? '专用登录账号已保存' : '配置专用登录账号'),
          h('p', null, 'GNOME 登录页须只列出这个测试账号。运行前退出板上已有的图形用户会话。'),
          h('form', {id:'board-tests-visual-login-form', class:'board-tests-form', onSubmit:(event: FormSubmit) => {
            event.preventDefault();
            const fields = new FormData(event.currentTarget);
            updateLoginAccount('save', String(fields.get('username') ?? '').trim(),
              String(fields.get('password') ?? ''), fields.has('allow_mcp'));
          }},
          h('label', {class:'ft-field'}, '测试用户名', h('input', {id:'board-tests-visual-login-user', name:'username',
            value:loginUser, autoComplete:'off', maxLength:32, required:true, disabled:loginLocked,
            onInput:event => { loginUser = event.currentTarget.value; }})),
          h('label', {class:'ft-field'}, '板端口令', h('input', {id:'board-tests-visual-login-password', name:'password',
            ref:element => { loginPassword = element; }, type:'password', autoComplete:'new-password', maxLength:256,
            placeholder:savedPassword ? '已保存，留空沿用' : '', required:!savedPassword, disabled:loginLocked})),
          h('label', {class:'ft-check'}, h('input', {id:'board-tests-visual-login-mcp', name:'allow_mcp', type:'checkbox',
            checked:loginMcp, disabled:loginLocked, onChange:event => { loginMcp = event.currentTarget.checked; }}),
            '允许设备助手和已授权的 MCP 客户端运行此板的登录用例'),
          h('div', {class:'visual-login-actions'},
            h('button', {type:'submit', id:'board-tests-visual-login-save', disabled:loginLocked}, '保存账号'),
            h('button', {type:'button', id:'board-tests-visual-login-remove', hidden:!savedPassword,
              disabled:loginLocked, onClick:() => updateLoginAccount('remove')}, '移除账号'))),
          h('p', {id:'board-tests-visual-login-status', role:'status'}, loginStatus)),
        h('p', {id:'board-tests-visual-status', role:'status'}, visualStatus),
        h('button', {type:'button', id:'board-tests-visual-copy-run', value:visualCopyId,
          hidden:!visualCopyId, onClick:copyVisualRun}, visualCopyLabel)), loginHost);
    }
    function populateVisual(preferred = visualCaseId) {
      const cases = visualSelection();
      visualCaseId = !combinedVisual() && cases.some(item => item.id === preferred)
        ? preferred : visualOptions(cases)[0]?.id ?? '';
      renderVisualControls();
    }
    function paintLoginAccount(account: LoginAccount) {
      loginAccount = account;
      loginUser = account.username;
      loginMcp = account.allow_mcp;
      loginOpen = !account.password_saved;
      clearLoginPassword();
    }
    async function updateLoginAccount(action?: 'save' | 'remove', username = loginUser.trim(),
        password = '', allowMcp = loginMcp) {
      if (!usesLogin() || !selected?.connectionId || loginPending || action && visualRunBusy()) return;
      const gen = sequence, request = ++loginRequest;
      const path = '/api/visual-login-account';
      const isCurrent = () => current(gen) && request === loginRequest;
      clearLoginPassword();
      loginPending = true;
      loginStatus = '';
      renderVisualControls();
      try {
        const account = action ? await client.request<LoginAccount>(path, {
          ...scope(), action, username, password, allow_mcp:allowMcp,
        }) : await client.request<LoginAccount>(path + '?' + new URLSearchParams(scope()));
        if (isCurrent()) paintLoginAccount(account);
      } catch (error) {
        if (isCurrent()) {
          loginOpen = true;
          loginStatus = failure(error).message;
        }
      } finally {
        if (isCurrent()) {
          loginPending = false;
          renderVisualControls();
        }
      }
    }
    async function loadVisual(preferred?: string, refreshRun = true) {
      const gen = sequence, request = ++catalogRequest;
      try {
        const data = await client.request<VisualCatalog>('/api/visual-case-catalog');
        if (!current(gen) || !visualView() || request !== catalogRequest) return;
        visualCatalog = data;
        if (!visualFocus) visualStatus = data.cases.length ? '' : '工位尚未载入图形用例目录';
        populateVisual(preferred);
        if (usesLogin() && !loginPending) await updateLoginAccount();
        if (refreshRun) {
          if (visualFocus) void followVisual(visualFocus);
          if (visualLatest && visualLatest !== visualFocus && visualLatest.busy) void followVisual(visualLatest);
        }
      } catch (error) {
        if (current(gen) && visualView() && request === catalogRequest) {
          visualStatus = failure(error).message;
          renderVisualControls();
        }
      }
    }
    function renderVisualEditor(editor: VisualEditor, focus = false) {
      const disabled = Boolean(editor.pending);
      const field = (name: keyof VisualEditor['values'], label: string, maxLength: number, rows?: number) => {
        const props = {name, maxLength, disabled, required:name !== 'description', value:editor.values[name],
          onInput:(event: ControlEvent<HTMLInputElement | HTMLTextAreaElement>) => {
            editor.values[name] = event.currentTarget.value;
          },
        };
        return h('label', {class:'ft-field'}, label, rows ? h('textarea', {...props, rows,
          placeholder:name === 'description' ? '例如，打开浏览器到哔哩哔哩，播放《三国演义》，确认播放进度前进' : undefined,
        }) : h('input', props));
      };
      const submit = (event: FormSubmit) => {
        event.preventDefault();
        writeVisualCase(editor, 'save');
      };
      mount(h('form', {id:'board-tests-visual-editor', class:'visual-case-editor', onSubmit:submit,
        'aria-busy':disabled},
        field('description', '测试描述', 3000, 2),
        h('button', {type:'button', id:'board-tests-visual-draft', disabled,
          onClick:() => writeVisualCase(editor, 'draft')}, '生成或优化草稿'),
        field('title', '用例名称', 120),
        field('steps', '执行步骤', 2000, 4),
        field('assertion', '通过与失败判据', 2000, 3),
        h('div', {class:'visual-login-actions'},
          h('button', {type:'submit', class:'pri', disabled}, '保存用例'),
          h('button', {type:'button', id:'board-tests-visual-cancel', disabled:editor.pending === 'save',
            onClick:closeVisualEditor}, '取消')),
        h('p', {id:'board-tests-visual-editor-status', role:'status'}, editor.status)), visualEditorHost);
      if (focus) visualEditorHost.querySelector<HTMLTextAreaElement>('[name=description]')?.focus();
    }
    function closeVisualEditor() {
      visualEditor = null;
      mount(null, visualEditorHost);
    }
    function openVisualEditor(item?: VisualCase) {
      if (visualSavePending) return;
      closeVisualEditor();
      visualEditor = {
        original:item?.custom ? item : undefined,
        values:{description:'', title:item?.title || '', steps:item?.steps || '', assertion:item?.assertion || ''},
        pending:null, status:'',
      };
      renderVisualEditor(visualEditor, true);
    }
    async function writeVisualCase(editor: VisualEditor, action: VisualEditorAction) {
      if (editor !== visualEditor || editor.pending || visualSavePending) return;
      const gen = sequence, original = editor.original;
      const active = () => current(gen) && visualView() && editor === visualEditor;
      const fields = {
        title:editor.values.title.trim(), steps:editor.values.steps.trim(), assertion:editor.values.assertion.trim(),
      };
      const request = action === 'draft'
        ? {action, description:editor.values.description.trim(), current:fields}
        : {action, ...fields, ...(original && {case_id:original.id, version:original.version})};
      editor.pending = action;
      editor.status = action === 'draft' ? '正在生成草稿…' : '正在保存用例…';
      if (action === 'save') {
        visualSavePending = true;
        renderVisualControls();
      }
      renderVisualEditor(editor);
      try {
        const entry = await client.request<VisualCase>('/api/visual-case-definition', request);
        if (!active()) {
          // A submitted save can finish after changing views. Refresh the catalogue without changing selection.
          if (action === 'save' && dialog.open && visualView()) await loadVisual(undefined, false);
          return;
        }
        if (action === 'draft') {
          for (const name of visualDefinitionFields) editor.values[name] = entry[name];
          editor.status = '草稿已填入，请核对后保存。';
        } else {
          closeVisualEditor();
          if (!visualRunBusy()) visualStage = 'desktop';
          await loadVisual(visualRunBusy() ? undefined : entry.id, false);
          if (current(gen) && visualView() && !visualRunBusy() && visualCaseId === entry.id) {
            definitionOpen = true;
            renderVisualControls();
          }
        }
      } catch (error) {
        if (active()) editor.status = failure(error).message;
      } finally {
        editor.pending = null;
        if (action === 'save') {
          visualSavePending = false;
          renderVisualControls();
        }
        if (active()) renderVisualEditor(editor);
      }
    }
    function pickVisualRun(id: string) {
      if (visualFocus?.id === id) {
        void followVisual(visualFocus);
        return;
      }
      resultView.current?.cancelReplay();
      if (visualFocus && visualFocus !== visualLatest) window.clearTimeout(visualFocus.timer);
      visualFocus = visualLatest?.id === id ? visualLatest : {id, busy:false};
      paintVisual();
      void followVisual(visualFocus);
    }
    function paintVisualHistory() {
      const date = new Intl.DateTimeFormat(undefined, {dateStyle:'short', timeStyle:'short'});
      mount(h('section', {id:'board-tests-visual-history-panel', 'aria-label':'图形用例执行记录', hidden:!visualHistory.open,
        'aria-busy':visualHistory.busy},
        h('p', {id:'board-tests-visual-history-status', role:'status'}, visualHistory.status),
        visualLatest && visualFocus !== visualLatest && h('button', {id:'board-tests-visual-history-live', type:'button',
          onClick:() => { if (visualLatest) pickVisualRun(visualLatest.id); }}, '查看本次运行'),
        h('ul', {id:'board-tests-visual-history-list', class:'board-tests-team-list'},
          visualHistory.rows.map(run => h('li', {key:run.run_id},
            h('button', {type:'button', 'aria-current':visualFocus?.id === run.run_id ? 'true' : undefined,
              onClick:() => pickVisualRun(run.run_id)}, run.title),
            h('p', null, [date.format(run.created * 1000), states[run.state], run.completed + ' / ' + run.total,
              ...Object.entries(verdicts).filter(([key]) => run.verdicts[key])
                .map(([key, label]) => label + ' ' + run.verdicts[key])].filter(Boolean).join(' · '))))),
        h('button', {id:'board-tests-visual-history-more', type:'button', value:visualHistory.next,
          hidden:!visualHistory.next, disabled:visualHistory.busy, onClick:() => loadVisualHistory(visualHistory.next)}, '更早的记录')),
      visualHistoryHost);
    }
    async function loadVisualHistory(before = '') {
      const gen = sequence, request = ++historyRequest;
      if (!before) { visualHistory.rows = []; visualHistory.next = ''; }
      visualHistory.busy = true;
      visualHistory.status = '正在读取执行记录…';
      paintVisualHistory();
      const active = () => current(gen) && visualView() && visualHistory.open && request === historyRequest;
      try {
        const data = await client.request<{runs: VisualHistory[]; next: string}>('/api/visual-case-run?' +
          new URLSearchParams({serial:selected.serial, before}));
        if (!active()) return;
        const seen = new Map(visualHistory.rows.map(run => [run.run_id, run]));
        for (const run of data.runs) seen.set(run.run_id, run);
        visualHistory.rows = [...seen.values()];
        visualHistory.status = visualHistory.rows.length ? '' : '这块板还没有图形用例执行记录。';
        visualHistory.next = data.next === before ? '' : data.next;
      } catch (error) {
        if (active()) visualHistory.status = failure(error).message;
      } finally {
        if (active()) { visualHistory.busy = false; paintVisualHistory(); }
      }
    }
    function visualReplayScope(runId: string) {
      const gen = sequence, navigation = navigationRevision;
      return () => current(gen) && navigation === navigationRevision && visualView() && runId === visualFocus?.id
        && getView()?.serial === selected.serial;
    }

    function stopVisualReads() {
      resultView.current?.cancelReplay();
      window.clearTimeout(visualFocus?.timer);
      window.clearTimeout(visualLatest?.timer);
    }
    function paintVisual() {
      const run = visualFocus?.data;
      const running = run?.state === 'running' || run?.state === 'queued';
      const interruptedCase = run?.state === 'interrupted' ? run.current_case || run.stopped_at : undefined;
      const interruptedReplay = interruptedCase && run?.board?.serial === selected.serial ? interruptedCase : undefined;
      visualArchive = run && (running || interruptedReplay || run.results.some(row => row.turn_id))
        ? {id:run.run_id, live:running} : null;
      const runId = run?.run_id || '';
      if (visualCopyId !== runId) visualCopyLabel = '复制运行编号';
      visualCopyId = runId;
      if (visualFocus) {
        const stage = running && run.stage === 'post-setup' ? run.login?.desktop_handoff ? '桌面用例' : '登录与锁屏' : '';
        visualStatus = visualFocus.problem || (run ? [states[run.state], stage,
          running && run.media?.state === 'preparing' ? '正在准备媒体样例' : '', run.results.length + ' / ' + run.cases.length,
          run.error, run.release_identity?.error, run.lease_released === false ? '请核对原板卡占用' : '']
          .filter(Boolean).join(' · ') : '正在读取执行记录…');
      }
      renderVisualControls();
      paintVisualHistory();
      mount(run ? h(VisualResults, {key:run.run_id, ref:resultView, run, serial:selected.serial, replayScope:visualReplayScope}) : null,
        visualResults);
    }
    function watching(observation: VisualObservation, gen: number) {
      return current(gen) && visualView() && (observation === visualFocus || observation === visualLatest);
    }
    function updateVisualRun(observation: VisualObservation, run: VisualRun) {
      if (run.run_id !== observation.id) throw new Error('任务响应与请求不匹配');
      observation.data = run;
      observation.problem = '';
      observation.uncertain = false;
      observation.busy = run.state === 'running' || run.state === 'queued';
    }
    async function followVisual(observation: VisualObservation) {
      const gen = sequence;
      if (!watching(observation, gen) || observation.starting || observation.reading) return;
      window.clearTimeout(observation.timer);
      observation.reading = true;
      paintVisual();
      let delay = 1500;
      try {
        const run = await client.request<VisualRun>('/api/visual-case-run?' + new URLSearchParams({run_id:observation.id}));
        if (watching(observation, gen)) updateVisualRun(observation, run);
      } catch (error) {
        if (watching(observation, gen)) {
          const result = failure(error);
          observation.problem = result.message;
          if ([401,403,404].includes(result.status)) {
            if (!observation.uncertain && !observation.data) observation.busy = false;
            delay = 0;
          } else delay = 2000;
        }
      } finally {
        observation.reading = false;
        if (watching(observation, gen)) {
          paintVisual();
          if (observation.busy && delay) observation.timer = global.setTimeout(() => followVisual(observation), delay);
        }
      }
    }
    function toggleVisualHistory() {
      visualHistory.open = !visualHistory.open;
      if (visualHistory.open) loadVisualHistory();
      else {
        historyRequest++;
        visualHistory.busy = false;
        paintVisualHistory();
      }
      renderVisualControls();
    }
    async function launchVisual() {
      if (!canLaunchVisual() || !visualCatalog) return;
      const gen = sequence;
      const id = Array.from(global.crypto.getRandomValues(new Uint8Array(16)), n => n.toString(16).padStart(2, '0')).join('');
      const request = {...scope(), run_id:id, revision:visualCatalog.revision, stage:visualStage,
        case_id:visualCaseId || null, camera_test_card:visualCamera};
      stopVisualReads();
      const observation: VisualObservation = {id, busy:true, starting:true};
      visualLatest = visualFocus = observation;
      paintVisual();
      try { global.sessionStorage.setItem('decklab-visual-run:' + selected.serial, id); } catch (_) {}
      try {
        const run = await client.request<VisualRun>('/api/visual-case-run', request);
        if (current(gen) && visualLatest === observation) updateVisualRun(observation, run);
      } catch (cause) {
        if (!current(gen) || visualLatest !== observation) return;
        const error = failure(cause);
        observation.problem = error.message;
        if (error.status >= 400 && error.status < 500) {
          observation.busy = false;
          if (error.status === 409 && visualView()) loadVisual(undefined, false);
          return;
        }
        observation.uncertain = true;
      } finally {
        observation.starting = false;
        if (watching(observation, gen)) paintVisual();
      }
      if (observation.busy) await followVisual(observation);
    }
    function renderTeamBrowser() {
      mount(h('form', {id:'board-tests-team-search', class:'team-search', onSubmit:(event: FormSubmit) => {
        event.preventDefault();
        team.draft = String(new FormData(event.currentTarget).get('name') || '');
        team.query = team.draft.trim();
        loadTeam(1);
      }},
      h('label', {class:'ft-field'}, '用例组', h('select', {id:'board-tests-team-group', value:team.group,
        onChange:(event: ControlEvent<HTMLSelectElement>) => {
          team.group = event.currentTarget.value;
          loadTeam(1);
        }}, h('option', {value:''}, '全部用例'),
        (team.groups || []).map(group => h('option', {key:group.id, value:String(group.id)}, group.name)))),
      h('label', {class:'ft-field'}, '用例名称',
        h('input', {id:'board-tests-team-name', name:'name', type:'search', value:team.draft, maxLength:200, placeholder:'输入用例名称',
          onInput:event => { team.draft = event.currentTarget.value; }})),
      h('button', {type:'submit'}, '搜索')), teamControlsHost);
      mount(h(Fragment, null,
        h('p', {id:'board-tests-team-status', role:'status'}, team.status),
        h('ul', {id:'board-tests-team-list', class:'board-tests-team-list', 'aria-busy':team.busy}, team.items.map(item => {
          const subtitle = team.group ? item.code + ' · 顺序 ' + item.order + ' · ' + item.times + ' 次'
            : [item.code, item.automated ? '已自动化' : '待自动化',
              reviewStates[item.review_status ?? -1] || '评审状态未知'].filter(Boolean).join(' · ');
          return h('li', {key:item.id}, h('button', {type:'button', 'aria-current':team.picked === item.id ? 'true' : undefined,
            onClick:() => {
              team.picked = item.id;
              renderTeamBrowser();
              showTeamCase(item.id);
              if (global.matchMedia('(max-width: 700px)').matches)
                teamCaseHost.querySelector('#board-tests-team-detail')?.scrollIntoView({block:'nearest'});
            }}, h('strong', {'data-i18n-ignore':''}, item.name), h('small', null, subtitle)));
        })),
        h('div', {class:'team-pagination'},
          h('button', {id:'board-tests-team-prev', type:'button', disabled:team.busy || team.page <= 1 || !team.pages,
            onClick:() => loadTeam(team.page - 1)}, '上一页'),
          h('button', {id:'board-tests-team-next', type:'button', disabled:team.busy || team.page >= team.pages,
            onClick:() => loadTeam(team.page + 1)}, '下一页'))), teamResultsHost);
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
      return taskSubmissionBlocked() || !usable(chosen()) || !!draft;
    }
    function changeLocalCase(event: ControlEvent<HTMLSelectElement>) {
      localCaseId = event.currentTarget.value;
      if (!definitionHost.hidden && !draft) showDefinition(chosen());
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
          h('button', {id:'board-tests-view-case', type:'button', disabled:!item, onClick:() => showDefinition(item)}, '查看用例'),
          h('button', {id:'board-tests-new-case', type:'button', disabled:!canCreate, onClick:() => editDefinition()}, '新建 Shell 用例'),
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
    function editorBoardCurrent() {
      const view = getView();
      return dialog.open && view?.serial === selected.serial && view.key === selected.key
        && (view.connectionId || '') === (selected.connectionId || '');
    }
    function paintDefinition() {
      definitionHost.hidden = !viewedCase && !draft;
      if (definitionHost.hidden) { mount(null, definitionHost); return; }
      const editor = draft;
      mount(h(Fragment, null,
        h('div', {class:'board-tests-log-head'},
          h('strong', {id:'board-tests-definition-title'}, editor
            ? (editor.item.id ? '编辑 Shell 用例' : '新建 Shell 用例') : viewedCase?.name),
          h('div', {class:'board-tests-log-actions'},
            h('button', {id:'board-tests-edit-case', type:'button', hidden:!!editor || viewedCase?.kind !== 'shell',
              onClick:() => {if (viewedCase) editDefinition(viewedCase);}}, '编辑用例'),
            h('button', {id:'board-tests-hide-case', type:'button', onClick:hideDefinition}, '关闭内容'))),
        editor ? h(CaseForm, {key:definitionKey, editor,
          add:() => {
            if (editor !== draft || editor.commands.length >= 16) return;
            editor.commands.push({key:++nextCommandKey});
            editor.changes++;
            paintDefinition();
            definitionHost.querySelector<HTMLTextAreaElement>('.board-tests-command:last-child textarea')?.focus();
          },
          remove:command => {
            if (editor !== draft || editor.commands.length <= 1) return;
            editor.commands = editor.commands.filter(step => step !== command);
            editor.changes++;
            paintDefinition();
          },
          submit:form => saveDefinition(editor, form)})
          : viewedCase && h(DefinitionView, {key:definitionKey, item:viewedCase})), definitionHost);
    }
    function showDefinition(item?: LocalCase) {
      if (!item) return;
      draft = null;
      viewedCase = item;
      definitionKey++;
      paintDefinition();
      render();
    }
    function editDefinition(item: LocalCaseDraft = {}) {
      if (!canCreate || !editorBoardCurrent()) return;
      definitionKey++;
      viewedCase = null;
      const steps = item.commands?.length ? item.commands : [{command:item.script}];
      draft = {item, commands:steps.map(step => ({...step, key:++nextCommandKey})), changes:0, saving:false, status:''};
      paintDefinition();
      $('board-tests-case-name').focus();
      render();
    }
    function hideDefinition() {
      viewedCase = null;
      draft = null;
      paintDefinition();
      render();
    }
    async function saveDefinition(editor: CaseEditor, form: HTMLFormElement) {
      if (editor !== draft || editor.saving || !canCreate || !editorBoardCurrent() || !form.reportValidity()) return;
      const gen = sequence, changes = editor.changes;
      const data = new FormData(form);
      const expected = data.getAll('expected');
      const commands = data.getAll('command').map((command, index) => ({command:String(command), expected:String(expected[index] || '')}));
      const {id, revision} = editor.item;
      const payload = {name:String(data.get('name')), timeout:Number(data.get('timeout')), commands, ...(id && {id, revision})};
      editor.saving = true;
      editor.status = '正在保存用例…';
      paintDefinition();
      try {
        const result = await catalog.request<{case: LocalCase}>('/api/board-test-cases', payload);
        if (!current(gen) || !editorBoardCurrent()) return;
        const known = cases.find(item => item.id === result.case.id);
        if (!known || known.revision === revision) {
          cases = cases.filter(item => item.id !== result.case.id).concat(result.case);
          populateCases(editor === draft ? result.case.id : localCaseId);
        }
        if (editor !== draft) return;
        if (changes === editor.changes) { showDefinition(result.case); return; }
        // Edits typed during the save belong to the next revision, including a newly created case's ID.
        editor.item = {...editor.item, id:result.case.id, revision:result.case.revision};
        editor.status = '';
      } catch (cause) {
        editor.status = failure(cause).message;
      } finally {
        editor.saving = false;
        if (current(gen) && editor === draft && editorBoardCurrent()) paintDefinition();
      }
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
      stopVisualReads();
      visualFocus = visualLatest = null;
      visualArchive = null; visualCatalog = null;
      Object.assign(visualHistory, {open:false, busy:false, rows:[], next:'', status:''});
      paintVisualHistory();
      closeVisualEditor();
      visualCopyId = '';
      visualCopyLabel = '复制运行编号';
      visualStatus = loginStatus = '';
      loginPending = false;
      paintLoginAccount({username:'',password_saved:false,allow_mcp:false});
      visualCamera = false;
      renderVisualControls();
      mount(null, visualResults);
      try {
        const id = global.sessionStorage.getItem('decklab-visual-run:' + selected.serial);
        if (id) visualLatest = visualFocus = {id, busy:true};
      } catch (_) {}
      const retry = existing ? null : linkedRetry(selected.serial);
      team.groups = null;
      selectSource(retry ? 'team' : 'local');
      window.clearTimeout(timer);
      task=null; pending=false; lookingUp=false; requestId=null; runningId=null; round=null;
      cases=[];allowedBuiltins=[];canCreate=false;
      localCaseId = selectedRun = '';
      hideDefinition();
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
        stopVisualReads();
        clearLoginPassword();
        closeVisualEditor();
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
      const gen=sequence, id=task.id;
      pending=true;
      renderLocalControls();
      try {
        await client.request('/api/flash-recovery',{key:selected.key,serial:selected.serial,id,attempt_id:task.flash.attempt_id,
          confirm_stopped:true,reason:reason.trim()});
        if(current(gen)) await follow(id);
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
