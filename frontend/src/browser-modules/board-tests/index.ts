import {personalLogs} from './personal-logs';
import {CaseLibrary, type BoardCaption, type LibrarySource} from './library-view';
import {ChoiceList, icon, revealChoice} from './case-components';
import * as localDefinition from './local-definition';
import * as teamCatalogue from './team-catalogue';
import {createTeamAuthor} from './team-author';
import {createVisualPanel, type ReplayAgent} from './visual-panel';
import {active as isRunning, createClient} from '../tasks/client';
import {phaseLabel} from '../tasks/presentation';
import {confirmAttempt} from '../tasks/recovery';
import {createRoundInspector} from './round-inspector';
import {createRunMonitor} from './run-monitor';
import {roundStates, type BoardTask} from './run-model';


// Board test controls observe durable collector-side tasks.
export const boardTestsUI = (function (browser: Window) {
  'use strict';

  interface BoardSelection extends BoardCaption {connectionId?: string}
  interface UIOptions {
    byId(id: string): HTMLElement;
    fetch: typeof fetch;
    getView(): BoardSelection | null;
    scopedMaintenance?(): boolean;
    replayAgent?: ReplayAgent;
    copyText?(value: string, silent?: boolean, parent?: HTMLElement): unknown;
    openCommandReceipt?(task: BoardTask): void;
    openTitanX?(board: BoardSelection, onChanged?: () => void): void;
  }
  type CaseCommand = localDefinition.Command;
  type LocalCase = localDefinition.Case;
  interface TaskReply {task: BoardTask}
  interface HardwareReply {
    prefer_team?: boolean;
    test_cases?: string[];
    test_cases_reason?: string;
    test_case_connection?: {usb_port: string; uart: string};
  }
  type RetryTarget = teamCatalogue.RetryReference;
  type ReceiptKind = teamCatalogue.ReceiptKind;
  type TeamEntry = teamCatalogue.Entry;
  type TeamDetails = teamCatalogue.Details;
  interface TeamCases {personal?: boolean; configured?: boolean; page: number; total: number; page_size: number; cases: TeamEntry[]; members?: TeamEntry[]}
  interface TeamBrowserView {
    group: string; groups: TeamEntry[] | null; draft: string; query: string;
    page: number; pages: number; items: TeamEntry[]; picked: number | null; busy: boolean; status: string;
  }
  interface TeamCaseView {
    request: number; generation: number; retry?: RetryTarget; data?: TeamDetails; status: string;
  }
  type ButtonClick = import('preact').TargetedMouseEvent<HTMLButtonElement>;
  type ControlEvent<T extends HTMLElement> = import('preact').TargetedEvent<T>;
  type FormSubmit = import('preact').TargetedSubmitEvent<HTMLFormElement>;
  const {h, render: mount, Fragment} = browser.preact;
  const names: Record<string, string> = {'reboot-aging':'软件重启老化（NOR → UFS → Debian）','rtc-wake':'深度挂起与 RTC 唤醒'};
  const states: Record<string, string> = {queued:'排队',running:'运行中',completed:'已完成',failed:'失败',cancelled:'已取消',interrupted:'已中断'};

  function failure(cause: unknown) {
    if (!(cause instanceof Error)) return {message: String(cause), status: 0, result: false};
    const status = 'status' in cause && typeof cause.status === 'number' ? cause.status : 0;
    return {message: cause.message, status, result: 'result' in cause && Boolean(cause.result)};
  }
  interface Elements {
    (id: 'board-tests-dialog'): HTMLDialogElement;
    (id: string): HTMLElement;
  }
  function create({byId,fetch,getView,scopedMaintenance,copyText,openCommandReceipt,openTitanX,replayAgent}: UIOptions) {
    const $ = byId as Elements;
    const client = createClient(fetch);
    // Catalogue writes don't carry a terminal client ID.
    const catalog = createClient((url, options) => browser.fetch(url, options));
    const dialog = $('board-tests-dialog');
    // Selection is set before a dialog starts requests or accepts action events.
    let selected: BoardSelection;
    let source: LibrarySource = 'local';
    let scoped = false;
    const teamView = () => source === 'team';
    const stopOnPlatform = () => !!task?.result?.personal && ['issued', 'observed'].includes(task.outcome || '');
    const setupTitanX = () => {
      if (scoped || !teamView() || !editorBoardCurrent()) return;
      const gen = sequence;
      openTitanX?.(selected, () => {
        if (!current(gen) || !teamView() || !editorBoardCurrent()) return;
        logs.reset();
        team.groups = null;
        team.group = '';
        void loadTeam(1);
      });
    };

    function renderLibrary() {
      mount(h(CaseLibrary, {source, board:selected, scoped, select:selectSource,
        openTitanX:setupTitanX,
        close:() => dialog.close()}), dialog);
    }
    renderLibrary();
    let task: BoardTask | null = null;
    let timer: number | undefined;
    let followRead: AbortController | null = null;
    let sequence = 0, pending = false;
    let requestId: string | null = null;
    let blockingRun: BoardTask | undefined;
    let cases: LocalCase[] = [], allowedBuiltins: string[] = [];
    let localCaseId = '', runAmount = '1', runUnit = 'rounds', selectedRun = '', localStatus = '';
    let localFilter = '', viewingRuns = false;
    let lookingUp = false;
    let canCreate = false;
    function editorBoardCurrent() {
      const view = getView();
      return dialog.open && view?.serial === selected.serial && view.key === selected.key
        && (view.connectionId || '') === (selected.connectionId || '');
    }
    const definition = localDefinition.create($('board-tests-definition'), {
      selected:chosen,
      editScope: () => canCreate && editorBoardCurrent() ? sequence : null,
      save: async payload => (await catalog.request<{case: LocalCase}>('/api/board-test-cases', payload)).case,
      saved: (item, previousRevision, select) => {
        const known = cases.find(row => row.id === item.id);
        if (!known || known.revision === previousRevision) {
          cases = cases.filter(row => row.id !== item.id).concat(item);
          populateCases(select ? item.id : localCaseId);
        }
      },
      changed:() => {render(); revealChoice(localList);},
    });
    const active = () => !!task && isRunning(task);
    const blocksStart = (run: BoardTask) => isRunning(run) || !!run.flash?.recovery_required;
    const monitor = createRunMonitor({
      read:(id, signal) => readRun(id, false, signal),
      update(run) {
        if (!dialog.open) return false;
        rememberObservedRun(run);
        renderLocalControls();
        if (teamView() && teamCase) renderTeamCase();
        return blocksStart(run);
      },
    });
    let teamRequest = 0, detailRequest = 0, personal = false;
    const team: TeamBrowserView = {
      group:'', groups:null, draft:'', query:'', page:1, pages:0, items:[], picked:null, busy:false, status:'',
    };
    let teamCase: TeamCaseView | null = null;
    function linkedRetry(serial: string): RetryTarget | null {
      const params = new URLSearchParams((browser.location?.hash || '').slice(1));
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
    async function startTeamCase(item: TeamDetails['case'], rounds: number, gen: number, retry?: RetryTarget, project?: string) {
      if (!current(gen) || !editorBoardCurrent() || !teamView() || taskSubmissionBlocked() || visual.teamPending()) return;
      const action = retry ? '复测' : '执行';
      const nativeVisual = item.personal && item.execution_mode === 'ai_visual';
      const warning = nativeVisual ? 'TitanX 将操作桌面，可能完成首次启动并创建测试账户。\n' : '';
      const projectName = item.projects?.find(p => p.code === project)?.name || project;
      if (!browser.confirm(warning + (projectName ? '项目 ' + projectName + '\n' : '') +
          '在 ' + selected.key + ' 上' + action + ' ' + item.name + '，共 ' + rounds + ' 轮？')) return;
      const rid = browser.crypto.randomUUID?.() || Array.from(browser.crypto.getRandomValues(new Uint8Array(16)),
        n => n.toString(16).padStart(2,'0')).join('');
      pending = true;
      trackRequest(rid);
      viewingRuns = true;
      selectSource('local');
      render();
      try {
        const receipt = await client.request<TaskReply>('/api/task-start',
          {...scope(), kind:'board-test', source:'titanx', case:item.id, rounds, request_id:rid,
            ...(project && {project}), ...(nativeVisual && {visual_sha256:item.visual_sha256}), ...(retry && {retry})});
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
        bind:scoped ? undefined : setupTitanX,
        publish:!scoped && !view?.retry && view?.data?.case.personal ? code => {
          if (view === teamCase) author.open(code);
        } : undefined,
        run(rounds, project) {
          if (view?.data && teamCase === view) startTeamCase(view.data.case, rounds, view.generation, view.retry, project);
        },
        showLocalRun:visual.teamPending() ? () => selectSource('visual') : undefined,
        prepareLocal:!scoped && view && !view.retry ? item => {
          if (teamCase !== view || !current(view.generation) || !editorBoardCurrent() || !teamView() ||
            view.data?.case !== item || taskSubmissionBlocked()) return;
          selectSource('visual', {teamCase:item});
        } : undefined,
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
    const logs = personalLogs($('board-tests-personal-logs'), {
      visible:() => !scoped && teamView() && editorBoardCurrent(), states,
      read:(fields, signal) => client.request('/api/team-test-cases?' +
        new URLSearchParams({...scope(), view:'personal-logs', ...fields}), undefined, {signal}),
      openReceipt:openCommandReceipt && ((id, kind, button) => openOriginalReceipt(id, kind, button, sequence, detailRequest)),
    });
    const teamControlsHost = $('board-tests-team-controls');
    const teamResultsHost = $('board-tests-team-results');
    const teamCaseHost = $('board-tests-team-case');
    const author = createTeamAuthor({
      dialog, host:$('team-author'), request:catalog.request, copyText,
      allowed:() => !scoped && personal && teamView() && editorBoardCurrent(),
      changed(name, code) {
        team.group = '';
        team.query = team.draft = name;
        void loadTeam(1,undefined,code);
      },
    });
    const localRuns = $('board-tests-runs');
    const localList = $('board-tests-local-list');
    const localDefinitionHost = $('board-tests-definition');
    const localControlsHost = $('board-tests-local-controls');
    const localHistoryHost = $('board-tests-local-history');
    const localJumpHost = $('board-tests-local-jump');
    const inspector = createRoundInspector({byId:$, fetch, scope, artifactURL, states, copyText,
      visible:() => dialog.open && getView()?.key === selected?.key && getView()?.serial === selected?.serial,
      copied:() => message('已复制串口日志')});
    const visual = createVisualPanel({byId:$, dialog, getView, copyText, requestJSON:client.request, states, replayAgent});

    type PlanLink = {planId: number; taskId: string};
    function selectSource(next: LibrarySource, target?: PlanLink | {teamCase:teamCatalogue.VisualDefinition}) {
      const link = target && 'planId' in target ? target : undefined;
      logs.reset();
      source = next;
      if (next !== 'visual') visual.hide();
      renderLibrary();
      dialog.querySelector('.board-tests-body')?.scrollTo({top:0});
      detailRequest++;
      teamCase = null;
      if (link) team.group = '';
      if (teamView()) void loadTeam(link ? 1 : team.page, link);
      else teamRequest++;
      if (next === 'visual') visual.show(target && 'teamCase' in target ? target.teamCase : undefined);
    }

    function renderTeamBrowser() {
      mount(personal && !scoped ? h('div', {class:'team-add'},
        h('button', {type:'button', class:'pri', id:'team-new', onClick:() => author.open()}, '新建 TitanX 用例'),
        h('button', {type:'button', id:'team-lookup', onClick:() => author.open('', true)}, '查编号')) : null,
      $('board-tests-team-create'));
      mount(h(teamCatalogue.Search, {
        group:team.group, groups:scoped || personal ? undefined : team.groups || [], draft:team.draft,
        changeGroup(group) { team.group = group; loadTeam(1); },
        changeDraft(draft) { team.draft = draft; },
        search(draft) { team.draft = draft; team.query = draft.trim(); loadTeam(1); },
      }), teamControlsHost);
      mount(h(teamCatalogue.Results, {...team, loadPage:loadTeam, select(id) {
        team.picked = id;
        logs.collapse();
        teamCaseHost.parentElement?.scrollTo({top:0});
        renderTeamBrowser();
        showTeamCase(id);
        if (browser.matchMedia('(max-width: 700px)').matches)
          teamCaseHost.querySelector('#board-tests-team-detail')?.scrollIntoView({block:'nearest'});
      }}), teamResultsHost);
    }

    async function loadTeam(page: number, link?: PlanLink, focusCode?: string) {
      const gen = sequence, request = ++teamRequest, query = team.query;
      const actual = () => current(gen) && teamView() && request === teamRequest;
      detailRequest++;
      teamCase = null;
      team.picked = null;
      teamResultsHost.querySelector('ul')?.scrollTo({top:0});
      team.items = [];
      team.pages = 0;
      team.busy = true;
      team.status = '正在读取团队用例…';
      renderTeamBrowser();
      renderTeamCase();
      try {
        if (!scoped && team.groups === null) {
          const groups = await client.request<{personal?: boolean; groups?: TeamEntry[]}>('/api/team-test-cases?view=groups');
          if (!actual()) return;
          personal = !!groups.personal;
          renderTeamBrowser();
          team.groups = groups.groups || [];
          if (team.group && !team.groups.some(group => String(group.id) === team.group)) team.group = '';
        }
        // Personal mode is available locally, even if the separate MCP
        // catalogue request fails. A receipt must open its plan only once.
        const showLogs = () => link ? logs.show(link.planId, link.taskId) : logs.paint();
        const shown = personal;
        if (shown) showLogs();
        const group = team.group;
        const params: Record<string, string> = scoped ? {...scope(), view:'cases', page:String(page), name:query}
          : group ? {view:'members', id:group} : {page:String(page), name:query};
        const data = await client.request<TeamCases>('/api/team-test-cases?' + new URLSearchParams(params));
        if (!actual()) return;
        if (!data.configured) {
          personal = false;
          logs.reset();
          team.status = scoped ? '请联系工位管理员接入 TitanX。' : '请在系统设置中配置团队用例平台地址和令牌。';
          return;
        }
        personal = !!data.personal && !scoped;
        if (!personal) logs.reset();
        else if (!shown) showLogs();
        const members = group && (data.members || []).filter(item => item.name.toLowerCase().includes(query.toLowerCase()));
        const total = members ? members.length : data.total;
        team.page = members ? page : data.page;
        team.pages = Math.ceil(total / (members ? 20 : data.page_size));
        team.items = members ? members.slice((page - 1) * 20, page * 20) : data.cases;
        team.status = total ? '第 ' + team.page + ' / ' + team.pages + ' 页 · ' + total + ' 项用例' : '没有匹配的团队用例';
        if (link && !personal) team.status = '查看本次日志需要原 TitanX 个人接入。';
        const selectedCase = focusCode && team.items.find(item => item.code === focusCode);
        if (selectedCase) {
          team.picked = selectedCase.id;
          void showTeamCase(selectedCase.id);
        }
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
      if (selectedId) localFilter = '';
      if (!scoped && !definition.editing && chosen()) definition.show(chosen());
      else render();
    }
    function taskSubmissionBlocked() {
      return !selected || pending || active() || !!requestId || !!blockingRun || !!task?.flash?.recovery_required;
    }
    function blocked() {
      return taskSubmissionBlocked() || !usable(chosen()) || definition.editing;
    }
    function chooseLocal(id: string) {
      if (definition.editing || !cases.some(item => item.id === id)) return;
      localCaseId = id;
      viewingRuns = false;
      localControlsHost.parentElement?.scrollTo({top:0});
      if (!scoped) definition.show(chosen());
      else render();
    }
    function changeRun(event: ControlEvent<HTMLSelectElement>) {
      selectedRun = event.currentTarget.value;
      if (selectedRun !== task?.id) {
        task = null;
        localStatus = '';
        inspector.clear('正在读取选中的运行记录…');
        render();
      }
      void follow(selectedRun);
    }
    function renderLocalControls() {
      const item = chosen();
      const description = item ? (item.description || '在当前板卡依次运行 Shell 命令。')
        + (usable(item) ? '' : ' 当前板卡尚未配置此用例。') : '';
      const editing = definition.editing && !viewingRuns;
      const showRuns = (show: boolean) => {
        viewingRuns = show;
        renderLocalControls();
        localControlsHost.parentElement?.scrollTo({top:0});
      };
      mount(h(Fragment, null,
        h('div', {class:'case-side-actions'},
          !scoped && h('button', {id:'board-tests-new-case', type:'button', disabled:!canCreate || definition.editing,
            onClick:() => {viewingRuns = false; definition.edit();}}, icon('command'), '新建 Shell 用例'),
          h('button', {id:'board-tests-show-runs', type:'button', 'aria-pressed':viewingRuns, 'aria-controls':'board-tests-runs',
            disabled:!viewingRuns && !runHistory.size, onClick:() => showRuns(!viewingRuns)},
            icon('log'), viewingRuns ? definition.editing ? '继续编辑' : '返回用例' : '运行记录')),
        h('label', {class:'ft-field case-compact-choice'}, '选择本地用例', h('select', {id:'board-tests-case',
          value:localCaseId, disabled:definition.editing, onChange:(event: ControlEvent<HTMLSelectElement>) => chooseLocal(event.currentTarget.value)},
          cases.map(row => h('option', {key:row.id, value:row.id}, row.name)))),
        h(ChoiceList, {id:'board-tests-local-items', label:'本地用例', selected:viewingRuns || editing ? undefined : localCaseId,
          items:cases.map(row => ({id:row.id, title:row.name, kind:row.kind === 'shell' ? 'Shell' : '内置',
            note:!usable(row) ? '未配置连接' : row.kind === 'shell' ? '每轮 ' + row.timeout + ' 秒' :
              row.id === 'rtc-wake' ? '挂起与唤醒' : '重启检查'})),
          filter:localFilter, query:text => { localFilter = text; renderLocalControls(); if (!text) revealChoice(localList); },
          disabled:definition.editing, choose:chooseLocal})), localList);
      mount(h(Fragment, null,
        viewingRuns && h('div', {class:'case-title'}, h('h3', null, '运行记录')),
        h('section', {class:'case-run-settings', 'aria-label':'运行本地用例', hidden:editing || viewingRuns || !item},
          h('div', {class:'case-title'}, h('h3', {'data-i18n-ignore':''}, item?.name),
            h('button', {id:'board-tests-run', class:'pri', type:'button', disabled:blocked(), onClick:launchLocal},
              item?.kind === 'shell' ? '运行 Shell 用例' : '开始本地测试')),
          h('p', {id:'board-tests-description'}, description),
          h('div', {class:'case-amount'},
          h('label', {class:'ft-field'}, '运行', h('input', {id:'board-tests-count', type:'number', min:1, max:10000, value:runAmount,
            'aria-label':runUnit === 'rounds' ? '运行轮数' : '运行时长（分钟）',
            onInput:event => { runAmount = event.currentTarget.value; }})),
          h('label', {class:'ft-field'}, h('select', {id:'board-tests-unit', value:runUnit, 'aria-label':'运行单位',
            onChange:(event: ControlEvent<HTMLSelectElement>) => { runUnit = event.currentTarget.value; renderLocalControls(); }},
            h('option', {value:'rounds'}, '轮'), h('option', {value:'minutes'}, '分钟'))))),
        h('div', {class:'board-tests-actions'},
          !scoped && h('button', {id:'board-tests-view-case', type:'button', hidden:editing || viewingRuns || definition.viewing || !item,
            onClick:() => definition.show(item)}, '查看步骤与预期'),
          h('button', {id:'board-tests-retry-connection', type:'button', hidden:editing || viewingRuns || (!canCreate && !scoped) || !!allowedBuiltins.length,
            onClick:() => open()}, '重新检测测试连接'),
          h('button', {id:'board-tests-cancel', type:'button', hidden:!active() || stopOnPlatform(), disabled:pending || !!task?.cancel_requested,
            onClick:cancelLocal}, '停止用例'),
          h('button', {id:'board-tests-lookup', type:'button', hidden:!requestId, disabled:pending || lookingUp,
            onClick:lookupLocal}, '查询原任务'),
          h('button', {id:'board-tests-release', type:'button', hidden:!task?.flash?.recovery_required, disabled:pending,
            onClick:releaseLocal}, '确认结束并释放板卡'),
          h('p', {id:'board-tests-status', role:'status', hidden:editing && !taskSubmissionBlocked()}, localStatus))), localControlsHost);
      localRuns.hidden = !viewingRuns || !runHistory.size;
      localDefinitionHost.hidden = viewingRuns || !definition.viewing && !definition.editing;
      mount(h('label', {class:'ft-field'}, '运行记录', h('select', {id:'board-tests-history', value:selectedRun, onChange:changeRun},
        [...runHistory].map(([id, title]) => h('option', {key:id, value:id}, title)))), localHistoryHost);
      mount(h('form', {id:'board-tests-jump', hidden:!task?.result?.report_artifact_id || (task.result.completed_rounds || 0) <= 20,
        onSubmit:(event: FormSubmit) => {
          event.preventDefault();
          void inspector.jump(Number(new FormData(event.currentTarget).get('round')));
        }}, h('label', {class:'ft-field'}, '轮次',
        h('input', {id:'board-tests-round-number', name:'round', type:'number', min:1, required:true})),
        h('button', {type:'submit'}, '查看')), localJumpHost);
    }
    function trackRequest(id: string | null) {
      requestId=id;
      try {
        const key='decklab-board-test:'+selected.serial;
        if (id) browser.sessionStorage.setItem(key,id);
        else browser.sessionStorage.removeItem(key);
      } catch (_) { /* The task remains in controller history. */ }
    }
    function artifactURL(id: string) {
      return '/api/artifact-download?id=' + encodeURIComponent(id) + query();
    }
    const runHistory = new Map<string, string>();
    function rememberRun(run: BoardTask) {
      const time = run.created ? new Date(run.created * 1000).toLocaleString(document.documentElement.lang || undefined) + ' · ' : '';
      const state = run.flash?.recovery_required ? '待核实' : states[run.state] || run.state;
      runHistory.set(run.id, time + (run.result?.case_name || names[run.result?.case || ''] || '板卡用例') + ' · ' + state);
    }
    function rememberObservedRun(run: BoardTask) {
      rememberRun(run);
      if (blocksStart(run) && (!blockingRun || blockingRun.id === run.id)) blockingRun = run;
      else if (blockingRun?.id === run.id) blockingRun = undefined;
    }
    function followUnselectedRun(foreground = selectedRun) {
      const id = blockingRun?.id;
      monitor.watch(id === foreground ? undefined : id);
    }
    function render() {
      renderLocalControls();
      if (teamView() && teamCase) renderTeamCase();
      const box = $('board-tests-result');
      if (!task) { mount(null, box); return; }
      const result = task.result || {};
      const total = task.progress?.total;
      const teamPlan = task.kind === 'team-plan' || result.source === 'titanx';
      const phase = teamPlan && phaseLabel(task.progress?.phase);
      const issue = result.first_issue;
      const link = result.personal && result.platform_task_id && !scoped
        ? {planId:result.platform_task_id, taskId:task.id} : undefined;
      mount(h(Fragment, null,
        h('div', {class:'board-tests-summary'},
          h('strong', null, result.case_name || names[result.case || ''] || '板卡用例'),
          h('span', {'data-state':task.state}, states[task.state] || task.state)),
        result.source === 'titanx' && h('p', null, 'TitanX · ' + result.platform_device + ' · ' +
          (result.platform_task_id ? '任务 ' + result.platform_task_id : result.platform_plan)),
        link && h('button', {type:'button', id:'board-tests-plan-log', onClick:() => {
          if (editorBoardCurrent() && task?.id === link.taskId) selectSource('team', link);
        }}, '查看本次计划日志'),
        phase && (active() || !task.error) && h('p', null, phase),
        active() && stopOnPlatform() && task.outcome === 'issued' && h('p', null, '如需停止，请在 TitanX 停止原计划。这里会继续跟踪结果。'),
        result.retry_of && h('p', null, '复测 TitanX 原计划 ' + result.retry_of.plan_id +
          ' · 第 ' + result.retry_of.round + ' 轮 · 失败记录 ' + result.retry_of.record_id),
        (!teamPlan || result.completed_rounds !== undefined) && h('p', null, '通过 ' + (result.completed_rounds || 0) + ' 轮' + (total ? ' / ' + total : '')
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
      inspector.render(task);
    }
    async function readRun(id: string, byRequest: boolean, signal: AbortSignal) {
      const {task: run} = await client.request<TaskReply>(
        '/api/task?' + (byRequest ? 'request_id=' : 'id=') + encodeURIComponent(id) + query(), undefined, {signal});
      return run;
    }
    function stopFollow() {
      window.clearTimeout(timer);
      followRead?.abort();
      followRead = null;
    }
    async function follow(id: string, byRequest=false) {
      stopFollow();
      followUnselectedRun(byRequest ? '' : id);
      const gen=sequence;
      const reading = followRead = new AbortController();
      const readingCurrent = () => current(gen) && followRead === reading;
      try {
        const run = await readRun(id, byRequest, reading.signal);
        if (!readingCurrent()) return;
        if (byRequest ? run.request_id && run.request_id !== id : run.id !== id) {
          throw new Error('任务响应与请求不匹配');
        }
        task=run;
        rememberObservedRun(task);
        selectedRun = task.id;
        followUnselectedRun();
        // Reading a different historical run cannot resolve an unknown submission.
        if (byRequest && requestId === id) trackRequest(null);
        localStatus = '';
        render();
        if (blocksStart(run)) timer = browser.setTimeout(() => follow(run.id), isRunning(run) ? 1000 : 4000);
      } catch(error) {
        if (!readingCurrent()) return;
        const problem = failure(error);
        message(problem.message);
        if (!byRequest && selectedRun === id && task?.id !== id) inspector.clear(problem.message);
        const denied = [401,403,404].includes(problem.status);
        if (!byRequest && (!denied || blockingRun?.id === id)) timer = browser.setTimeout(() => follow(id), denied ? 4000 : 2000);
      } finally {
        if (followRead === reading) followRead = null;
      }
    }
    async function open(existing?: {id: string}) {
      const board = getView();
      if (!board?.serial) return;
      selected = board;
      author.reset();
      scoped = scopedMaintenance?.() === true;
      const gen=++sequence;
      monitor.stop();
      visual.reset(board);
      const retry = existing || scoped ? null : linkedRetry(selected.serial);
      team.groups = null;
      personal = false;
      if (scoped) team.group = '';
      stopFollow();
      task=null; pending=false; lookingUp=false; requestId=null; blockingRun=undefined;
      cases=[];allowedBuiltins=[];canCreate=false;
      localCaseId = selectedRun = '';
      localFilter = '';
      viewingRuns = !!existing;
      definition.hide();
      inspector.clear();
      try { requestId=browser.sessionStorage.getItem('decklab-board-test:'+selected.serial); } catch (_) {}
      runHistory.clear();
      if (!dialog.open) dialog.showModal();
      selectSource(retry || scoped && !existing ? 'team' : 'local');
      const initialView = detailRequest;
      if (retry) showTeamCase(null, retry);
      message(scoped ? '正在读取运行记录…' : '正在读取用例…');
      render();
      try {
        const connectionQuery = query().slice(1) + '&connection_id=' + encodeURIComponent(selected.connectionId || '');
        const [ownerHardware, history, definitions]=await Promise.all([
          scoped ? undefined : client.request<HardwareReply>('/api/hardware?' + connectionQuery + '&test_cases=1'),
          client.request<{tasks: BoardTask[]}>('/api/tasks?limit=100&target_serial='+encodeURIComponent(selected.serial)),
          scoped ? client.request<{cases: LocalCase[]} & HardwareReply>('/api/board-test-cases?' + connectionQuery)
            .catch((cause): {cases: LocalCase[]} & HardwareReply =>
              ({cases:[], test_cases:[], test_cases_reason:failure(cause).message}))
            : catalog.request<{cases: LocalCase[]} & HardwareReply>('/api/board-test-cases')
        ]);
        if (!current(gen)) return;
        const hardware = scoped ? definitions : ownerHardware;
        allowedBuiltins = hardware?.test_cases || [];
        cases = definitions?.cases || [];
        canCreate = !scoped && !!definitions;
        populateCases();
        const runs=history.tasks.filter(t => t.kind === 'board-test' || t.kind === 'team-plan');
        blockingRun = runs.find(blocksStart);
        for(const run of runs) rememberRun(run);
        selectedRun = (existing || blockingRun || runs[0])?.id || '';
        if (requestId || blockingRun) viewingRuns = true;
        if (!existing && !scoped && !retry && !viewingRuns && definitions.prefer_team &&
            initialView === detailRequest && source === 'local' && !localFilter && !dialog.querySelector('.case-split :focus')) {
          selectSource('team');
        }
        render();
        if (requestId) await lookupLocal();
        else if (selectedRun) await follow(selectedRun);
        if (current(gen) && hardware && !allowedBuiltins.length) message(hardware.test_cases_reason || '当前板卡的测试连接暂不可用。');
        else if (current(gen) && !task && !requestId) {
          const link = hardware?.test_case_connection;
          message(link ? '已核对 USB 调试连接 '+link.usb_port+' · 板端串口 '+link.uart : '');
        }
        if (current(gen)) render();
      } catch(error) { if(current(gen)) message(failure(error).message); }
    }
    dialog.addEventListener('close',()=>{
      if (!dialog.open) {
        sequence++;
        author.reset();
        logs.reset();
        stopFollow();
        monitor.stop();
        visual.close();
        inspector.clear();
      }
    });
    async function launchLocal() {
      if (blocked() || !dialog.open) return;
      const amount=Number(runAmount);
      const minutes=runUnit==='minutes';
      if (!Number.isInteger(amount) || amount<1 || amount>10000) { message('请填写 1 到 10000 的整数。'); return; }
      const item=chosen();
      if (!item) return;
      const action=item.kind==='shell'?'以 root 执行 Shell 脚本。':item.id==='rtc-wake'?'挂起。':'重启。';
      if (!browser.confirm('开始 '+item.name+'？板卡将'+action)) return;
      const gen=sequence, id=browser.crypto.randomUUID?.() || Array.from(browser.crypto.getRandomValues(new Uint8Array(16)),
        n=>n.toString(16).padStart(2,'0')).join('');
      trackRequest(id);
      pending=true;
      viewingRuns=true;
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
      rememberObservedRun(run);
      selectedRun = run.id;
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
      try {
        await client.request('/api/task-cancel',{...scope(),id});
        if (current(gen) && selectedRun === id) await follow(id);
      }
      catch(error) { if(current(gen)) message(failure(error).message); }
      finally { if(current(gen)) {pending=false;render();} }
    }
    async function releaseLocal() {
      if (!task?.flash?.recovery_required || pending) return;
      const reason = browser.prompt(task.kind === 'team-plan'
        ? '核实 TitanX 原计划及板端操作已结束后，填写解除复测限制的依据。'
        : '核实原用例已结束后，填写释放板卡的依据。');
      if (!reason?.trim()) return;
      const gen=sequence, original=task;
      pending=true;
      renderLocalControls();
      try {
        const url = '/api/task?id=' + encodeURIComponent(original.id) + query();
        await confirmAttempt(client.request, original,
          {key:selected.key, serial:selected.serial}, url, reason.trim());
        if (current(gen) && selectedRun === original.id) await follow(original.id);
      } catch(error) { if(current(gen)) message(failure(error).message); }
      finally { if(current(gen)) {pending=false;render();} }
    }
    return {open};
  }
  return {create};
})(window);
