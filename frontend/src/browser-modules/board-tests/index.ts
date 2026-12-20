import {personalLogs} from './personal-logs';
import {CaseLibrary, type BoardCaption, type LibrarySource, type RecordPage} from './library-view';
import {ChoiceList, icon, revealChoice} from './case-components';
import * as localDefinition from './local-definition';
import * as teamCatalogue from './team-catalogue';
import {createTeamAuthor} from './team-author';
import {hostWarning, type Script} from './team-author-model';
import {createStationRuns,localRunPayload,requestID,teamRunPayload,targets,type StationDevice, type Target, type Batch, type BoardRun} from './station-runs';
import {createPlans} from './case-plans';
import {localStep,teamStep} from './case-plan-model';
import {createRecords} from './case-records';
import {LocalRoute, ReceiptRoute} from './execution-route';
import {templates} from './team-case-template';
import {createStationResults} from './station-results';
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
    getBoards?(): readonly StationDevice[] | undefined;
    scopedMaintenance?(): boolean;
    canManageCases?(): boolean;
    canConfigureStation?(): boolean;
    replayAgent?: ReplayAgent;
    copyText?(value: string, silent?: boolean, parent?: HTMLElement): unknown;
    openCommandReceipt?(task: BoardTask): void;
    openFlashReceipt?(task: import('../tasks/model').Task): void;
    openTitanX?(board?: BoardSelection, onChanged?: () => void): void;
  }
  type CaseCommand = localDefinition.Command;
  type LocalCase = localDefinition.Case;
  interface TaskReply {task: BoardTask; plan_url?:string}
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
    hostPreview?: teamCatalogue.HostPreview;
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
  function create({byId,fetch,getView,getBoards,scopedMaintenance,canManageCases,canConfigureStation,copyText,openCommandReceipt,openFlashReceipt,openTitanX,replayAgent}: UIOptions) {
    const $ = byId as Elements;
    const client = createClient(fetch);
    // Catalogue writes don't carry a terminal client ID.
    const catalog = createClient((url, options) => browser.fetch(url, options));
    const dialog = $('board-tests-dialog');
    // Selection is set before a dialog starts requests or accepts action events.
    let selected: BoardSelection;
    let source: LibrarySource = 'local';
    let scoped = false;
    const manager = () => canManageCases?.() ?? (!scoped && !!getBoards?.());
    const configure = () => canConfigureStation?.() ?? (!scoped && !!getBoards?.());
    let station = false;
    let results:RecordPage = '';
    let archive:Batch | undefined;
    const stationActive = () => station && dialog.open && !scoped && !!getBoards?.();
    const teamView = () => source === 'team';
    const stopOnPlatform = () => !!task?.result?.personal && ['issued', 'observed'].includes(task.outcome || '');
    const setupTitanX = () => {
      if (!configure() || results || !editorBoardCurrent()) return;
      const gen = sequence;
      openTitanX?.(station ? undefined : selected, () => {
        if (!current(gen) || !editorBoardCurrent()) return;
        logs.reset();
        team.groups = null;
        team.group = '';
        if (teamView()) void loadTeam(1);
      });
    };

    function renderLibrary() {
      mount(h(CaseLibrary, {source, board:station && source !== 'visual' ? undefined : selected, scoped:!configure(), station, results, select:selectSource,
        openStation:!station && !scoped && !!getBoards?.() ? () => openStation(teamCase?.data?.case) : undefined,
        openPlan:manager() ? () => {
          if (!editorBoardCurrent() || runs.choices?.checking || !manager()) return;
          if (source==='visual') visual.hide();
          plans.show();
        } : undefined,
        openResults:showRecords, openCatalogue:backToCases,
        openTitanX:setupTitanX,
        close:() => dialog.close()}), dialog);
    }
    renderLibrary();
    const runs = createStationRuns({
      getBoards:() => getBoards?.(), request:client.request, visible:stationActive,
      change:() => teamView() ? renderTeamCase() : renderLocalControls(),
      show:showResults, update:() => { if (results === 'batch' && !archive) receipts.draw(runs.current); },
    });
    const receipts = createStationResults($,client.request,() => results === 'batch' && stationActive(),states,
      row => archive ? refreshArchive(row) : runs.refresh(row),fetch,copyText);
    const recordBoards = ():Target[] => station ? targets(getBoards?.() || []) : editorBoardCurrent() ?
      [{...scope(),label:selected.label}] : [];
    const plans = createPlans({
      byId:$,request:client.request,boards:recordBoards,scope:()=>station ? '*' : selected.serial,
      visible:page=>results===page && editorBoardCurrent() && manager(),
      page:name=>{
        if (name==='records') showRecords();
        else if (name==='cases') backToCases();
        else if (manager() && editorBoardCurrent()) setPage(name);
      },
      receipt:openReceipt,command:openCommandReceipt,flash:openFlashReceipt,replay:replayAgent,
    });
    const records = createRecords({
      byId:$, request:client.request, states, manager, boards:recordBoards, personal:()=>personal,
      scope:() => station ? undefined : {...scope(),label:selected.label},
      label:serial => {
        const b = !station && selected.serial===serial ? selected : getBoards?.()?.find(item => item.serial===serial);
        return b?.label || b?.key || serial;
      },
      visible:() => results==='index' && editorBoardCurrent(),
      latest:() => station ? runs.current : undefined, batch:showResults, receipt:openReceipt,
      visual:board => {
        if (!editorBoardCurrent() || !recordBoards().some(item => item.serial===board.serial && item.connection_id===board.connection_id)) return;
        if (station) {
          selected = {key:board.key,serial:board.serial,connectionId:board.connection_id,label:board.label};
          visual.reset(selected);
        }
        source = 'visual';
        setPage('visual');
        visual.showHistory();
      },
      openReceipt:openCommandReceipt && ((id,kind,button,board) =>
        openOriginalReceipt(id,kind,button,sequence,detailRequest,board)),
    });
    function setPage(page:RecordPage) {
      if ((results==='plan' || results==='report') && results!==page) plans.hide();
      if (results === 'index') records.hide();
      if (results === 'batch') {receipts.clear(); archive=undefined;}
      if (results === 'receipt') logs.reset();
      if (results === 'visual' && page !== 'visual') visual.leaveHistory();
      results=page;
      viewingRuns = page === 'receipt';
      renderLibrary();
      dialog.querySelector('.board-tests-body')?.scrollTo({top:0});
    }
    function showResults() {
      if (!stationActive() || !runs.current) return;
      if (source === 'visual') visual.hide();
      setPage('batch');
      receipts.draw(runs.current);
    }
    function showRecords() {
      if (!editorBoardCurrent() || runs.choices?.checking) return;
      if (source==='visual') visual.hide();
      setPage('index');
      void records.show();
    }
    function backToCases() {
      if (!results || !editorBoardCurrent()) return;
      setPage('');
      if (source==='visual') visual.show();
      else if (teamView()) renderTeamCase();
      else {renderLocalControls();void checkHardware();}
    }
    function showReceipt() {
      setPage('receipt');
      render();
    }
    async function refreshArchive(row:BoardRun) {
      if (!archive || archive.current!==row || row.checking || !row.task) return;
      const id = row.task.id, {serial,key} = row.board;
      row.checking=true;
      try {
        const query = new URLSearchParams({id,...(serial && {serial,key})});
        const reply = await client.request<TaskReply>('/api/task?' + query);
        if (archive?.current!==row || !stationActive()) return;
        if (reply.task?.id!==id || row.task.kind!==reply.task.kind) throw new Error('回执与选择的任务不符');
        row.task = {...reply.task,plan_url:reply.plan_url || row.task.plan_url};
        row.message = '';
      } catch (error) { row.message=failure(error).message; }
      finally {
        row.checking=false;
        if (archive?.current===row) receipts.draw(archive);
      }
    }
    function openReceipt(run:BoardTask) {
      if (!editorBoardCurrent()) return;
      if (run.kind==='case-plan') { if (manager()) plans.inspect(run); return; }
      if (!station) {
        if (pending || requestId) { showReceipt();return; }
        rememberRun(run);
        selectedRun = run.id;
        task = null;
        inspector.clear();
        localStatus = '';
        showReceipt();
        void follow(run.id);
        return;
      }
      const result=run.result, local=result?.serial_receipt?.local_case;
      const serial=run.board_targets?.[0] || run.targets?.[0]?.serial || '';
      const connection=run.targets?.[0]?.connection_id || '';
      const device = getBoards?.()?.find(d=>serial ? d.serial===serial : d.connection_id===connection);
      const row:BoardRun = {requestID:run.request_id || '',task:run,board:{
        key:device?.key || serial || connection,serial,label:device?.label,connection_id:device?.connection_id || connection,
        by_path:local ? device?.by_path : undefined}};
      setPage('batch');
      archive={rows:[row],current:row,name:result?.case_name || local?.name || names[result?.case || ''] || '板卡用例',
        rounds:result?.total_rounds || run.progress?.total || 1,
        ...(local ? {serialCase:local} : result?.source==='titanx' || run.kind==='team-plan' ?
          {code:result?.case_code || 'TitanX'} : {boardCase:{id:result?.case || ''}})};
      receipts.draw(archive);
      void refreshArchive(row);
    }
    let task: BoardTask | null = null;
    let timer: number | undefined;
    let followRead: AbortController | null = null;
    let sequence = 0, pending = false;
    let requestId: string | null = null;
    let blockingRun: BoardTask | undefined;
    let cases: LocalCase[] = [], allowedBuiltins: string[] = [];
    let localCaseId = '', runAmount = '1', runUnit = 'rounds', selectedRun = '', localStatus = '';
    let localFilter = '', viewingRuns = false, connectionStatus = '', hardwareChecked = false;
    let lookingUp = false;
    let canCreate = false;
    function editorBoardCurrent() {
      if (station) return stationActive();
      const view = getView();
      return dialog.open && view?.serial === selected.serial && view.key === selected.key
        && (view.connectionId || '') === (selected.connectionId || '');
    }
    const definition = localDefinition.create($('board-tests-definition'), {
      serialOnly:() => station && source === 'serial',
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
        gen: number, request: number, board?:Target) {
      const valid = () => current(gen) && request === detailRequest && editorBoardCurrent() &&
        (!board || results === 'index' && button.isConnected && recordBoards().some(b =>
          b.serial===board.serial && b.key===board.key && b.connection_id===board.connection_id));
      if (!openCommandReceipt || !valid()) return;
      button.disabled = true;
      try {
        const target = board ? '&' + new URLSearchParams({key:board.key,serial:board.serial}) : query();
        const result = await client.request<TaskReply>('/api/task?id=' + encodeURIComponent(id) + target);
        if (!valid()) return;
        if (result.task?.id !== id || result.task?.kind !== kind ||
            board && result.task.board_targets?.length && !result.task.board_targets.includes(board.serial)) {
          throw new Error('回执与选择的任务不符');
        }
        dialog.close();
        openCommandReceipt(result.task);
      } catch (error) {
        if (valid()) {
          if (board) records.error(failure(error).message);
          else message(failure(error).message);
        }
      } finally {
        button.disabled = false;
      }
    }
    async function loadHostScript(view:TeamCaseView) {
      const item = view.data?.case;
      const active = () => teamCase === view && current(view.generation) && editorBoardCurrent() && teamView() && manager();
      if (!active() || !item?.code || !item.script_sha256 || !item.personal ||
          item.target!=='board' && (item.target!=='pc' || teamCatalogue.hostIssue(item,manager(),station)) ||
          view.hostPreview && !('error' in view.hostPreview)) return;
      view.hostPreview = {pending:true};
      renderTeamCase();
      try {
        const script = await catalog.request<Script>('/api/team-test-cases?' +
          new URLSearchParams({view:'authoring',action:'script',case_code:item.code}));
        if (!active()) return;
        if (!script.found || script.case_code !== item.code || script.engine !== 'shell' || script.target !== item.target ||
            !script.content?.trim() || script.content_sha !== item.script_sha256) {
          view.hostPreview = {error:'主分支脚本与用例版本不符，请重新打开用例并核对。'};
        } else view.hostPreview = {content:script.content, digest:script.content_sha};
      } catch (error) {
        if (active()) view.hostPreview = {error:failure(error).message};
      }
      if (active()) renderTeamCase();
    }
    async function startTeamCase(item: TeamDetails['case'], rounds: number, gen: number, retry?: RetryTarget, project?: string) {
      if (!current(gen) || !editorBoardCurrent() || !teamView() || results) return;
      if (!station && (taskSubmissionBlocked() || visual.teamPending())) return;
      const action = retry ? '复测' : '执行';
      const nativeVisual = item.personal && item.execution_mode === 'ai_visual';
      const warning = nativeVisual ? 'TitanX 将操作桌面，可能完成首次启动并创建测试账户。\n' : '';
      const projectName = item.projects?.find(p => p.code === project)?.name || project;
      const host = item.personal && item.target === 'pc';
      if (host) {
        const preview = teamCase?.hostPreview;
        if (!manager() || teamCase?.data?.case !== item || !station && !teamCase.data.mapped || teamCatalogue.hostIssue(item,manager(),station) ||
            !preview || !('content' in preview) || preview.digest !== item.script_sha256) return;
      }
      if (station) return runs.run(item,rounds,project);
      if (host) {
        const en = browser.DeckLabI18n?.locale === 'en';
        if (!browser.confirm([
          en ? 'Run this script on the current DeckLab host?' : '在当前 DeckLab 工位执行此上位机脚本？',
          hostWarning(en),
          item.device_code, selected.key + ' · ' + selected.serial, item.code + ' · ' + item.name,
          (projectName ? projectName + ' · ' : '') + rounds + (en ? ' round(s)' : ' 轮'),
          'SHA-256 ' + item.script_sha256,
        ].join('\n'))) return;
      } else if (!browser.confirm(warning + (projectName ? '项目 ' + projectName + '\n' : '') +
          '在 ' + selected.key + ' 上' + action + ' ' + item.name + '，共 ' + rounds + ' 轮？')) return;
      const rid = requestID();
      pending = true;
      trackRequest(rid);
      showReceipt();
      try {
        const receipt = await client.request<TaskReply>('/api/task-start',{...scope(),...teamRunPayload(item,rounds,rid,project,retry)});
        if (current(gen)) await acknowledgeRun(receipt.task);
      } catch (cause) {
        if (!current(gen)) return;
        const error = failure(cause);
        if (error.result && error.status < 500 && error.status !== 408) trackRequest(null);
        message(requestId ? '未收到提交回执，请查询原任务。' : error.message);
      } finally {
        if (current(gen)) { pending = false; render(); }
      }
    }
    function renderTeamCase() {
      const view = teamCase;
      mount(h(teamCatalogue.Detail, {
        open:!!view, data:view?.data, status:view?.status, target:station ? '' : view?.data?.case.target === 'pc'
          ? selected.key + ' · ' + selected.serial : selected?.label || selected?.key || selected?.serial || '',
        retry:!!view?.retry, blocked:station ? !stationActive() : taskSubmissionBlocked(), taskStates:states,
        choices:station ? runs.choices : undefined,
        hostPreview:view?.hostPreview, loadHostScript:manager() && view ? () => loadHostScript(view) : undefined,
        bind:configure() ? setupTitanX : undefined,
        refreshScript:() => {
          if (!view?.data || view !== teamCase || !current(view.generation) || !editorBoardCurrent() ||
              !teamView() || runs.choices?.checking || view.data.case.target !== 'unverified') return;
          void showTeamCase(view.retry ? null : view.data.case.id,view.retry);
        },
        publish:manager() && !runs.choices?.checking && !view?.retry && view?.data?.case.personal ? code => {
          if (view === teamCase) author.open(code);
        } : undefined,
        add:manager() && !view?.retry ? (count,project)=>{
          if (view?.data && teamCase===view && teamView() && !results && manager() && editorBoardCurrent())
            plans.add(teamStep(view.data.case,count,project),view.data.case.name);
        } : undefined,
        run(rounds, project) {
          if (view?.data && teamCase === view) startTeamCase(view.data.case, rounds, view.generation, view.retry, project);
        },
        showLocalRun:!station && visual.teamPending() ? () => selectSource('visual') : undefined,
        prepareLocal:manager() && view && !view.retry ? item => {
          if (teamCase !== view || !manager() || !current(view.generation) || !editorBoardCurrent() || !teamView() ||
              view.data?.case !== item || !station && taskSubmissionBlocked()) return;
          if (station) void prepareStationVisual(view, item);
          else selectSource('visual', {teamCase:item});
        } : undefined,
        openReceipt: openCommandReceipt && view ? (id, kind, button) =>
          openOriginalReceipt(id, kind, button, view.generation, view.request) : undefined,
      }), teamCaseHost);
    }

    async function showTeamCase(id: number | null, retry?: RetryTarget) {
      const view: TeamCaseView = {generation:sequence, request:++detailRequest, retry, status:''};
      teamCase = view;
      runs.clearSelection();
      renderTeamCase();
      try {
        const code = !retry && team.items.find(item => item.id === id)?.code;
        const query = retry ? {...scope(), view:'retry', ...retry} : {...(!station && scope()), view:'detail',
          id:id === null ? '' : String(id), ...(code && {case_code:code})};
        const data = await client.request<TeamDetails>('/api/team-test-cases?' + new URLSearchParams(query));
        if (!current(view.generation) || view !== teamCase) return;
        if (!retry && (data.case?.id !== id || code && data.case.code !== code)) throw new Error('用例编号不匹配，请重新查询。');
        if (station) {
          if (!stationActive()) return;
          runs.select();
        }
        view.data = data;
      } catch (error) {
        if (current(view.generation) && view === teamCase) view.status = failure(error).message;
      }
      if (current(view.generation) && view === teamCase) renderTeamCase();
    }
    const logs = personalLogs($('board-tests-personal-logs'), {
      visible:() => !station && manager() && results==='receipt' && editorBoardCurrent(), states,
      read:(fields, signal) => client.request('/api/team-test-cases?' +
        new URLSearchParams({...scope(), view:'personal-logs', ...fields}), undefined, {signal}),
      openReceipt:openCommandReceipt && ((id, kind, button) => openOriginalReceipt(id, kind, button, sequence, detailRequest)),
    });
    const teamControlsHost = $('board-tests-team-controls');
    const teamResultsHost = $('board-tests-team-results');
    const teamCaseHost = $('board-tests-team-case');
    const canAuthor = () => manager() && !results && !runs.choices?.checking &&
      personal && editorBoardCurrent();
    const author = createTeamAuthor({
      dialog, host:$('team-author'), request:catalog.request, copyText,
      allowed:canAuthor, boardScope:() => scoped ? selected.serial : undefined,
      changed(name, code) {
        team.group = '';
        team.query = team.draft = name;
        if (!teamView()) { source = 'team'; visual.hide(); renderLibrary(); }
        void loadTeam(1,code);
      },
    });
    const localRuns = $('board-tests-runs');
    const localList = $('board-tests-local-list');
    const localDefinitionHost = $('board-tests-definition');
    const localControlsHost = $('board-tests-local-controls');
    const localHistoryHost = $('board-tests-local-history');
    const localJumpHost = $('board-tests-local-jump');
    const inspector = createRoundInspector({byId:$, fetch, scope, artifactURL, states, copyText,
      visible:() => !station && results==='receipt' && editorBoardCurrent(),
      copied:() => message('已复制串口日志')});
    // The station picker may target a different board from the open UART.
    // Keep that selection pinned through the local preview, run and replay.
    function visualBoard() {
      if (!station) return getView();
      if (!stationActive() || source !== 'visual' || !selected) return null;
      return targets(getBoards?.() || []).some(b => b.serial === selected.serial &&
        b.key === selected.key && b.connection_id === selected.connectionId) ? selected : null;
    }
    const visual = createVisualPanel({byId:$, dialog, getView:visualBoard, copyText, requestJSON:client.request, states, replayAgent,
      add:(step,title)=>{if (canAuthor() && editorBoardCurrent()) {visual.hide();plans.add(step,title);}},
      historyChange:open => setPage(open ? 'visual' : ''),
      promote:item => { if (canAuthor()) author.open('',false,templates([],[item])[0]); },
      canPromote:canAuthor});

    async function prepareStationVisual(view:TeamCaseView, item:teamCatalogue.VisualDefinition) {
      const choices = runs.choices;
      if (!choices || choices.checking || choices.selected.size !== 1 || results) return;
      const board = choices.boards.find(b => choices.selected.has(b.serial));
      if (!board) return;
      const valid = () => stationActive() && manager() && teamView() && !results && view === teamCase &&
        current(view.generation) && choices === runs.choices;
      choices.checking = true;
      choices.warning = '';
      renderTeamCase();
      try {
        const q = new URLSearchParams({key:board.key, serial:board.serial, connection_id:board.connection_id,
          view:'detail', id:String(item.id), ...(item.code && {case_code:item.code})});
        const detail = await client.request<TeamDetails>('/api/team-test-cases?' + q);
        if (!valid()) return;
        const live = targets(getBoards?.() || []).some(b => b.key === board.key &&
          b.serial === board.serial && b.connection_id === board.connection_id);
        if (!live || !detail.mapped || !teamCatalogue.reviewedVisual(detail.case) ||
            detail.case.id !== item.id || detail.case.visual_sha256 !== item.visual_sha256 ||
            detail.case.device_state && detail.case.device_state !== 'idle') {
          choices.warning = '请重新核对板卡连接、桌面权限和图形用例版本。';
          return;
        }
        selected = {key:board.key, serial:board.serial, connectionId:board.connection_id, label:board.label};
        choices.checking = false;
        visual.reset(selected);
        selectSource('visual', {teamCase:detail.case});
      } catch (error) {
        if (valid()) choices.warning = failure(error).message;
      } finally {
        choices.checking = false;
        if (valid()) renderTeamCase();
      }
    }

    function selectSource(next: LibrarySource, target?: {teamCase:teamCatalogue.VisualDefinition}) {
      if (station && (!stationActive() || runs.choices?.checking || next==='visual' && !target)) return;
      if (results) {
        if (source===next && !target) { backToCases();return; }
        setPage('');
      }
      if (station && !teamView() && definition.editing) {
        if (next === source || !window.confirm('离开会丢弃未保存的 Shell 用例，继续吗？')) return;
        definition.hide();
      }
      runs.clearSelection();
      logs.reset();
      source = next;
      if (next !== 'visual') visual.hide();
      renderLibrary();
      dialog.querySelector('.board-tests-body')?.scrollTo({top:0});
      detailRequest++;
      teamCase = null;
      if (teamView()) void loadTeam(team.page);
      else teamRequest++;
      if (station && (next === 'local' || next === 'serial')) void loadStationCases(next);
      else if (next === 'local') {renderLocalControls(); if (canCreate || scoped) void checkHardware();}
      if (next === 'visual') visual.show(target && 'teamCase' in target ? target.teamCase : undefined);
    }

    async function loadStationCases(mode:'local'|'serial') {
      const gen = sequence, token = detailRequest;
      const valid = () => current(gen) && token === detailRequest && stationActive() && source === mode;
      const ports = mode === 'serial';
      cases = [];
      canCreate = viewingRuns = false;
      task = null;
      localStatus = '正在读取用例…';
      localFilter = '';
      runAmount = '1';
      definition.hide();
      runs.select(ports ? 'port' : 'board');
      renderLocalControls();
      try {
        const data = await catalog.request<{cases:LocalCase[]}>('/api/board-test-cases');
        if (!valid()) return;
        personal = !!(data as HardwareReply).prefer_team || personal;
        cases = data.cases.filter(c => c.kind === 'shell' ? !!c.revision : c.kind === 'builtin' &&
          ['rtc-wake','reboot-aging'].includes(c.id));
        canCreate = true;
        localStatus = cases.length ? '' : '新建 Shell 用例，填写命令和预期串口输出。';
        populateCases(cases.find(c => c.id === localCaseId)?.id || cases.find(c => c.kind === 'shell')?.id);
      } catch (error) {
        if (valid()) message(failure(error).message);
      }
    }

    function renderTeamActions() {
      mount(personal && manager() ? h('div', {class:'team-add'},
        h('button', {type:'button', class:'pri', id:'team-new', onClick:() => author.open()}, '新建 TitanX 用例'),
        h('button', {type:'button', id:'team-lookup', onClick:() => author.open('', true)}, '查编号')) : null,
      $('board-tests-team-create'));
    }

    function renderTeamBrowser() {
      renderTeamActions();
      mount(h(teamCatalogue.Search, {
        group:team.group, groups:!manager() || personal ? undefined : team.groups || [], draft:team.draft,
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

    async function loadTeam(page: number, focusCode?: string) {
      const gen = sequence, request = ++teamRequest, query = team.query;
      const actual = () => current(gen) && teamView() && request === teamRequest;
      detailRequest++;
      teamCase = null;
      runs.clearSelection();
      team.picked = null;
      teamResultsHost.querySelector('ul')?.scrollTo({top:0});
      team.items = [];
      team.pages = 0;
      team.busy = true;
      team.status = '正在读取团队用例…';
      renderTeamBrowser();
      renderTeamCase();
      try {
        if (manager() && team.groups === null) {
          const groups = await client.request<{personal?: boolean; groups?: TeamEntry[]}>('/api/team-test-cases?view=groups');
          if (!actual()) return;
          personal = !!groups.personal;
          renderTeamBrowser();
          team.groups = groups.groups || [];
          if (team.group && !team.groups.some(group => String(group.id) === team.group)) team.group = '';
        }
        const group = team.group;
        const params: Record<string, string> = scoped && (!manager() || !group) ? {...scope(), view:'cases', page:String(page), name:query}
          : group ? {view:'members', id:group} : {page:String(page), name:query};
        const data = await client.request<TeamCases>('/api/team-test-cases?' + new URLSearchParams(params));
        if (!actual()) return;
        if (!data.configured) {
          personal = false;
          logs.reset();
          team.status = scoped ? '请联系工位管理员接入 TitanX。' : '请在系统设置中配置团队用例平台地址和令牌。';
          return;
        }
        personal = !!data.personal && manager();
        const members = group && (data.members || []).filter(item => item.name.toLowerCase().includes(query.toLowerCase()));
        const total = members ? members.length : data.total;
        team.page = members ? page : data.page;
        team.pages = Math.ceil(total / (members ? 20 : data.page_size));
        team.items = members ? members.slice((page - 1) * 20, page * 20) : data.cases;
        team.status = total ? '第 ' + team.page + ' / ' + team.pages + ' 页 · ' + total + ' 项用例' : '没有匹配的团队用例';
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
    function usable(item?: LocalCase) { return item && (station || (item.kind === 'shell' ? !!allowedBuiltins.length : allowedBuiltins.includes(item.id))); }
    function populateCases(selectedId?: string) {
      localCaseId = cases.find(item => item.id === selectedId)?.id || cases.find(usable)?.id || cases[0]?.id || '';
      if (selectedId) localFilter = '';
      if (manager() && !definition.editing && chosen()) definition.show(chosen());
      else render();
    }
    function taskSubmissionBlocked() {
      return !selected || pending || active() || !!requestId || !!blockingRun || !!task?.flash?.recovery_required;
    }
    function blocked() {
      return taskSubmissionBlocked() || !usable(chosen()) || definition.editing;
    }
    function chooseLocal(id: string) {
      if (definition.editing || station && runs.choices?.checking || !cases.some(item => item.id === id)) return;
      if (station && source==='serial' && cases.find(c => c.id===id)?.kind!=='shell') source='local';
      if (station) runs.select(source === 'serial' ? 'port' : 'board');
      localCaseId = id;
      viewingRuns = false;
      localControlsHost.parentElement?.scrollTo({top:0});
      if (manager()) definition.show(chosen());
      else render();
    }
    function changeRun(event: ControlEvent<HTMLSelectElement>) {
      logs.reset();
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
      const publish = item && canAuthor() && !editing && templates([item],[])[0];
      const lifecycle = item && h('div',{class:'case-lifecycle'},
        h('span',null,item.kind==='shell' ? '本地调试 · 仅保存在本工位' : 'DeckLab 内置用例'),
        item.revision && h('span',null,'版本 ',String(item.revision)),
        manager() && !editing && source!=='serial' && h('button',{type:'button',id:'case-local-add-step',disabled:runs.choices?.checking,
          onClick:()=>{if (chosen()===item && manager() && editorBoardCurrent()) plans.add(localStep(item),item.name);}},'加入计划'),
        publish && h('button',{type:'button',id:'case-to-titanx',
          onClick:()=>{if (chosen()===item) author.open('',false,publish);}},'带入 TitanX 新建用例'));
      const switchRoute = (ports:boolean) => {
        if (!station || !stationActive() || results || definition.editing || runs.choices?.checking || chosen()?.kind!=='shell') return;
        source=ports ? 'serial' : 'local';
        runs.select(ports ? 'port' : 'board');
        renderLibrary();
        if (definition.viewing) definition.show(chosen());
        else renderLocalControls();
      };
      mount(h(Fragment, null,
        h('div', {class:'case-side-actions'},
          manager() && h('button', {id:'board-tests-new-case', type:'button', disabled:!canCreate || definition.editing,
            onClick:() => {viewingRuns = false; definition.edit();}}, icon('command'), '新建 Shell 用例')),
        h('label', {class:'ft-field case-compact-choice'}, '选择本地用例', h('select', {id:'board-tests-case',
          value:localCaseId, disabled:definition.editing, onChange:(event: ControlEvent<HTMLSelectElement>) => chooseLocal(event.currentTarget.value)},
          cases.map(row => h('option', {key:row.id, value:row.id}, row.name)))),
        h(ChoiceList, {id:'board-tests-local-items', label:'本地用例', selected:viewingRuns || editing ? undefined : localCaseId,
          items:cases.map(row => ({id:row.id, title:row.name, kind:row.kind === 'shell' ? 'Shell' : '内置',
            note:!usable(row) ? '未配置连接' : row.kind === 'shell' ? '每轮 ' + row.timeout + ' 秒' :
              row.id === 'rtc-wake' ? '挂起与唤醒' : '重启检查'})),
          filter:localFilter, query:text => { localFilter = text; renderLocalControls(); if (!text) revealChoice(localList); },
          disabled:definition.editing, choose:chooseLocal})), localList);
      if (station) {
        const choices = runs.choices;
        localRuns.hidden = true;
        localDefinitionHost.hidden = !definition.viewing && !editing;
        mount(!editing && h(Fragment,null,
          item && choices && choices.type !== 'team' && h('section',{class:'case-run-settings','aria-label':'运行本地用例'},
            h('div',{class:'case-title'},h('h3',{'data-i18n-ignore':''},item.name),
              h('button',{id:choices.ports ? 'serial-case-run' : 'local-board-run',class:'pri',type:'button',
                disabled:choices.checking || !choices.selected.size,
                onClick:() => {
                  if (chosen() === item && !results && !definition.editing && runs.choices === choices)
                    void runs.runLocal(item,choices.ports ? 1 : Number(runAmount),choices.ports);
                }}, choices.ports ? '在所选接口运行' : '在所选板卡运行')),
            lifecycle,
            item.kind==='shell' && h('div',{class:'case-method',role:'group','aria-label':'下发方式'},
              h('span',null,'下发方式'),
              h('button',{type:'button',id:'board-tests-adb-route','aria-pressed':!choices.ports,
                disabled:choices.checking,onClick:()=>switchRoute(false)},'ADB · 已识别板卡'),
              h('button',{type:'button',id:'board-tests-serial-tab','aria-pressed':choices.ports,
                disabled:choices.checking,onClick:()=>switchRoute(true)},'串口 · 接口模式')),
            h(LocalRoute,{ports:choices.ports}),
            choices.ports && h('p',{class:'log-note'},'请先在各串口登录 Shell，每个接口执行一次，不核对板号。'),
            !choices.ports && h('label',{class:'ft-field case-batch-rounds'},'运行轮数',
              h('input',{id:'local-board-rounds',type:'number',min:1,max:10000,value:runAmount,disabled:choices.checking,
                onInput:event => { runAmount = event.currentTarget.value; }})),
            h(teamCatalogue.Targets,{choices}),
            !definition.viewing && h('button',{type:'button',onClick:()=>definition.show(item)},'查看步骤与预期')),
          (!item || !canCreate) && localStatus && h('p',{role:'status'},localStatus)),localControlsHost);
        return;
      }
      mount(h(Fragment, null,
        h('section', {class:'case-run-settings', 'aria-label':'运行本地用例', hidden:editing || viewingRuns || !item},
          h('div', {class:'case-title'}, h('h3', {'data-i18n-ignore':''}, item?.name),
            h('button', {id:'board-tests-run', class:'pri', type:'button', disabled:blocked(), onClick:launchLocal},
              item?.kind === 'shell' ? '运行 Shell 用例' : '开始本地测试')),
          lifecycle, h(LocalRoute,{ports:false}),
          h('p', {id:'board-tests-description'}, description),
          h('div', {class:'case-amount'},
          h('label', {class:'ft-field'}, '运行', h('input', {id:'board-tests-count', type:'number', min:1, max:10000, value:runAmount,
            'aria-label':runUnit === 'rounds' ? '运行轮数' : '运行时长（分钟）',
            onInput:event => { runAmount = event.currentTarget.value; }})),
          h('label', {class:'ft-field'}, h('select', {id:'board-tests-unit', value:runUnit, 'aria-label':'运行单位',
            onChange:(event: ControlEvent<HTMLSelectElement>) => { runUnit = event.currentTarget.value; renderLocalControls(); }},
            h('option', {value:'rounds'}, '轮'), h('option', {value:'minutes'}, '分钟'))))),
        h('div', {class:'board-tests-actions'},
          manager() && h('button', {id:'board-tests-view-case', type:'button', hidden:editing || viewingRuns || definition.viewing || !item,
            onClick:() => definition.show(item)}, '查看步骤与预期'),
          h('button', {id:'board-tests-retry-connection', type:'button', hidden:editing || viewingRuns || (!canCreate && !scoped) || !!allowedBuiltins.length,
            onClick:() => open()}, '重新检测测试连接'),
          (requestId || blockingRun) && h('button',{type:'button',onClick:showReceipt},'查看进行中的任务'),
          h('p', {id:'board-tests-connection', role:'status', hidden:editing}, connectionStatus || (!viewingRuns && localStatus)))), localControlsHost);
      mount(h('div',{class:'board-tests-actions'},
          h('button', {id:'board-tests-cancel', type:'button', hidden:!active() || stopOnPlatform(), disabled:pending || !!task?.cancel_requested,
            onClick:cancelLocal}, '停止用例'),
          h('button', {id:'board-tests-lookup', type:'button', hidden:!requestId, disabled:pending || lookingUp,
            onClick:lookupLocal}, '查询原任务'),
          h('button', {id:'board-tests-release', type:'button', hidden:!task?.flash?.recovery_required, disabled:pending,
            onClick:releaseLocal}, '确认结束并释放板卡'),
          h('p', {id:'board-tests-status', role:'status'}, localStatus)), $('board-tests-receipt-actions'));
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
      const total = result.total_rounds ?? task.progress?.total;
      const teamPlan = task.kind === 'team-plan' || result.source === 'titanx';
      const phase = teamPlan && phaseLabel(task.progress?.phase);
      const issue = result.first_issue;
      const link = result.personal && result.platform_task_id && manager()
        ? {planId:result.platform_task_id, taskId:task.id} : undefined;
      mount(h(Fragment, null,
        h('div', {class:'board-tests-summary'},
          h('strong', null, result.case_name || names[result.case || ''] || '板卡用例'),
          h('span', {'data-state':task.state}, states[task.state] || task.state)),
        h(ReceiptRoute,{task}),
        task.plan_url && h(teamCatalogue.PlanDetails,{plan:result.platform_task_id,url:task.plan_url}),
        result.source === 'titanx' && h('p', null, 'TitanX · ' + result.platform_device + ' · ' +
          (result.platform_task_id ? '计划 #' + result.platform_task_id : result.platform_plan)),
        link && h('button', {type:'button', id:'board-tests-plan-log', onClick:() => {
          if (editorBoardCurrent() && task?.id === link.taskId) logs.show(link.planId,link.taskId);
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
        issue && h('p', null, ['第 ' + issue.round + ' 轮', roundStates[issue.status] || issue.status,
          issue.reason].filter(Boolean).join(' · ')),
        task.error && (!issue || teamPlan) && h('p', null, task.error),
        result.report_artifact_id && h('a', {href:artifactURL(result.report_artifact_id), class:'log-download'}, '下载全部轮次与原始回读'),
        result.report_artifact_error && h('p', null, result.report_artifact_error)), box);
      if (selectedRun && selectedRun !== task.id) return;
      if (viewingRuns) inspector.render(task);
    }
    async function readRun(id: string, byRequest: boolean, signal: AbortSignal) {
      const {task: run,plan_url} = await client.request<TaskReply>(
        '/api/task?' + (byRequest ? 'request_id=' : 'id=') + encodeURIComponent(id) + query(), undefined, {signal});
      if (plan_url) run.plan_url=plan_url;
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
    function openStation(focus?:TeamEntry) {
      if (!getBoards?.() || scopedMaintenance?.()) return;
      sequence++;
      stopFollow();
      monitor.stop();
      visual.close();
      author.reset();
      logs.reset();
      station = true;
      scoped = viewingRuns = false;
      results = '';
      task = null;
      requestId = null;
      pending = lookingUp = false;
      blockingRun = undefined;
      runHistory.clear();
      selectedRun = localCaseId = '';
      inspector.clear();
      records.reset(); plans.hide();
      receipts.clear();
      archive = undefined;
      runs.clearSelection();
      definition.hide();
      source = 'team';
      team.groups = null;
      personal = false;
      if (!focus) {
        team.group = team.query = team.draft = '';
        team.page = 1;
      }
      if (!dialog.open) dialog.showModal();
      renderLibrary();
      void loadTeam(team.page,focus?.code);
      runs.watch();
      if (!focus && runs.current?.rows.some(row => row.sending || !row.task && !row.rejected || row.task && blocksStart(row.task))) showResults();
    }
    function revokeStation() {
      records.reset(); plans.hide();
      runs.reset();
      receipts.clear();
      if (station || dialog.open) {
        cases = [];
        canCreate = false;
        definition.hide();
        author.reset();
        logs.reset();
        personal = false;
        team.items = [];
        team.groups = null;
        team.query = team.draft = team.group = team.status = '';
        renderTeamBrowser();
        teamCase = null;
        renderTeamCase();
        if (dialog.open) dialog.close();
      }
    }
    async function open(existing?: {id: string}) {
      const board = getView();
      if (!board?.serial) return;
      station = false;
      results = '';
      records.reset(); plans.hide();
      archive=undefined;
      runs.pause();
      receipts.clear();
      selected = board;
      author.reset();
      scoped = scopedMaintenance?.() === true;
      const gen=++sequence;
      monitor.stop();
      visual.reset(board);
      const retry = existing || !manager() ? null : linkedRetry(selected.serial);
      team.groups = null;
      personal = false;
      if (scoped) team.group = '';
      stopFollow();
      task=null; pending=false; lookingUp=false; requestId=null; blockingRun=undefined;
      cases=[];allowedBuiltins=[];canCreate=false;
      localCaseId = selectedRun = '';
      localFilter = '';
      viewingRuns = hardwareChecked = false;
      connectionStatus = localStatus = '';
      definition.hide();
      inspector.clear();
      logs.reset();
      try { requestId=browser.sessionStorage.getItem('decklab-board-test:'+selected.serial); } catch (_) {}
      runHistory.clear();
      if (!dialog.open) dialog.showModal();
      selectSource(retry || scoped && !existing ? 'team' : 'local');
      const initialView = detailRequest;
      if (retry) void showTeamCase(null, retry);
      if (existing || requestId) showReceipt();
      // Read receipts independently of ADB and catalogue availability.
      // A missing test connection cannot invalidate an archived result.
      const history = client.request<{tasks:BoardTask[]}>('/api/tasks?limit=20&history=cases&summary=1&target_serial='+encodeURIComponent(selected.serial));
      // For board-only grants the scoped catalogue also checks the
      // test connection. Defer it until local debugging is requested.
      const catalogue = scoped ? undefined : loadDefinitions(gen,initialView,!!retry);
      try {
        const data = await history;
        if (!current(gen)) return;
        const recent=data.tasks.filter(t => t.kind === 'board-test' || t.kind === 'team-plan');
        for (const run of recent) rememberObservedRun(run);
        if (!selectedRun) selectedRun = (existing || blockingRun || recent[0])?.id || '';
        if (requestId || blockingRun && !results && !retry) showReceipt();
        render();
        if (requestId) await lookupLocal();
        else if (selectedRun && (viewingRuns || blockingRun)) await follow(selectedRun);
      } catch(error) {
        if (!current(gen)) return;
        message(failure(error).message);
        if (requestId) await lookupLocal();
        else if (existing) await follow(existing.id);
      }
      await catalogue;
    }
    async function loadDefinitions(gen:number, initial:number, retry:boolean) {
      try {
        const definitions = await catalog.request<{cases:LocalCase[]} & HardwareReply>('/api/board-test-cases');
        if (!current(gen)) return;
        cases = definitions.cases || [];
        canCreate = manager();
        personal ||= !!definitions.prefer_team;
        populateCases();
        if (!scoped && !retry && !results && definitions.prefer_team && initial === detailRequest &&
            source === 'local' && !localFilter && !dialog.querySelector('.case-split :focus')) {
          selectSource('team');
        }
      } catch (error) {
        if (current(gen)) message(failure(error).message);
      }
      if (current(gen) && !results && source==='local') await checkHardware();
    }
    async function checkHardware() {
      if (station || hardwareChecked || !editorBoardCurrent()) return;
      hardwareChecked = true;
      const gen = sequence;
      const params = new URLSearchParams(scope());
      try {
        const hardware = await client.request<HardwareReply & {cases?:LocalCase[]}>(scoped ?
          '/api/board-test-cases?' + params : '/api/hardware?' + params + '&test_cases=1');
        if (!current(gen) || !editorBoardCurrent()) return;
        if (scoped && hardware.cases) {
          cases = hardware.cases;
          canCreate = manager();
          personal ||= !!hardware.prefer_team;
        }
        allowedBuiltins = hardware.test_cases || [];
        const link = hardware.test_case_connection;
        connectionStatus = !allowedBuiltins.length ? hardware.test_cases_reason || '当前板卡的测试连接暂不可用。' :
          link ? '已核对 USB 调试连接 '+link.usb_port+' · 板端串口 '+link.uart : '';
        if (!definition.editing && !localFilter && !usable(chosen()) && source==='local') populateCases(localCaseId);
      } catch(error) {
        if (!current(gen)) return;
        connectionStatus = failure(error).message;
      }
      renderLocalControls();
    }
    dialog.addEventListener('close',()=>{
      if (!dialog.open) {
        sequence++;
        runs.pause();
        records.reset(); plans.hide();
        receipts.clear();
        if (teamCase?.hostPreview) { teamCase = null; renderTeamCase(); }
        author.reset();
        logs.reset();
        stopFollow();
        monitor.stop();
        visual.close();
        inspector.clear();
      }
    });
    async function launchLocal() {
      if (blocked() || results || !editorBoardCurrent()) return;
      const amount=Number(runAmount);
      const minutes=runUnit==='minutes';
      if (!Number.isInteger(amount) || amount<1 || amount>10000) { message('请填写 1 到 10000 的整数。'); return; }
      const item=chosen();
      if (!item) return;
      const action=item.kind==='shell'?'以 root 执行 Shell 脚本。':item.id==='rtc-wake'?'挂起。':'重启。';
      if (!browser.confirm('开始 '+item.name+'？板卡将'+action)) return;
      const gen=sequence, id=requestID();
      trackRequest(id);
      pending=true;
      showReceipt();
      try {
        const response=await client.request<TaskReply>('/api/task-start',{...scope(),...localRunPayload(item,amount,minutes),request_id:id});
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
    return {open,openStation:() => openStation(),revokeStation};
  }
  return {create};
})(window);
