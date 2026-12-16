import type {BoardCaption} from './library-view';
import {InputEditor, InputSummary, inputDraft, inputPolicy, type InputDraft} from './visual-input';
import * as visualLogin from './visual-login';
import * as visualRuns from './visual-runs';
import * as teamCatalogue from './team-catalogue';
import {taskError} from '../tasks/client';
import type {ReplayStep} from '../device-agent/turn-trace';


type ControlEvent<T extends HTMLElement> = import('preact').TargetedEvent<T>;
type FormSubmit = import('preact').TargetedSubmitEvent<HTMLFormElement>;
interface VisualBoard extends BoardCaption {connectionId?: string}
interface VisualPanelOptions {
  byId(id: string): HTMLElement;
  dialog: HTMLDialogElement;
  getView(): VisualBoard | null;
  requestJSON<T extends object>(path: string, body?: object, options?: RequestInit): Promise<T>;
  copyText?(value: string, silent?: boolean, parent?: HTMLElement): unknown;
  states: Record<string, string>;
  replayAgent?: ReplayAgent;
}
export interface ReplayAgent {
  openCaseReplay(id: string, caseId: string, active: () => boolean, signal: AbortSignal): Promise<void>;
  openArchive(id: string, live?: {serial: string; target: string}): void;
}

const {h, render:mount, Fragment, createRef} = window.preact;

type VisualCase = visualRuns.VisualCase;
interface VisualCatalog {cases: VisualCase[]; revision: string; can_edit?: boolean}
const visualDefinitionFields = ['title', 'steps', 'assertion'] as const;
type VisualDefinition = Pick<VisualCase, typeof visualDefinitionFields[number]>;
type VisualEditorAction = 'draft' | 'save';
interface VisualEditor {
  original?: VisualCase;
  values: VisualDefinition & {description: string};
  input: InputDraft;
  pending: VisualEditorAction | null;
  status: string;
}
const visualStages = [
  ['desktop', '桌面用例'],
  ['team', 'TitanX 团队用例'],
  ['setup', '首次设置'],
  ['login', '登录与锁屏'],
  ['post-setup', '登录与桌面整组'],
] as const;
type VisualStage = typeof visualStages[number][0];
type VisualRun = visualRuns.VisualRun;
type VisualHistory = visualRuns.VisualHistory;
interface VisualHistoryView {
  open: boolean; busy: boolean; rows: VisualHistory[]; next: string; status: string;
}
interface VisualObservation {
  id: string;
  team?: {stage: string; case_id: string; visual_sha256: string; preferred_browser?: string};
  busy: boolean;
  starting?: boolean;
  uncertain?: boolean;
  reading?: AbortController;
  timer?: number;
  data?: VisualRun;
  liveTrace?: {caseId: string; steps: ReplayStep[]};
  problem?: string;
}

export function createVisualPanel({byId: $, dialog, getView, requestJSON, copyText, states, replayAgent}: VisualPanelOptions) {
  let selected: VisualBoard;
  let sequence = 0, navigationRevision = 0, shown = false;
  const visualView = () => shown;
  const current = (gen: number) => dialog.open && gen === sequence;
  const scope = () => ({key:selected.key, serial:selected.serial, connection_id:selected.connectionId || ''});
  let visualCatalog: VisualCatalog | null = null;
  const scopedVisual = () => visualCatalog?.can_edit === false;
  let visualArchive: {id: string; live: boolean} | null = null;
  let visualFocus: VisualObservation | null = null, visualLatest: VisualObservation | null = null;
  const visualHistory: VisualHistoryView = {open:false, busy:false, rows:[], next:'', status:''};
  const visualRunBusy = () => !!(visualLatest?.busy || visualFocus?.busy || visualFocus?.reading);
  const launchHost = $('board-tests-visual-launch');
  const visualManagementHost = $('board-tests-visual-management');
  const visualEditorHost = $('board-tests-visual-editor-host');
  const visualDefinitionHost = $('board-tests-visual-details');
  const loginHost = $('board-tests-visual-feedback');
  const visualHistoryHost = $('board-tests-visual-history-host');
  const visualResults = $('board-tests-visual-results'), resultView = createRef<visualRuns.VisualResults>();
  let visualStage: VisualStage = 'desktop', visualCaseId = '', visualCamera = false;
  // Keep the reviewed team entry separate from the editable catalogue and group runs.
  let teamEntry: teamCatalogue.VisualDefinition | undefined;
  let preferredBrowser = '';
  const teamChoice = () => visualStage === 'team' ? teamEntry : undefined;
  let loginFirst: {revision?: string; status: string} | null = null;
  let visualStatus = '', visualCopyId = '', visualCopyLabel = '复制运行编号', definitionOpen = false;
  let managementAction = '';
  let visualEditor: VisualEditor | null = null, visualSavePending = false;
  let historyRequest = 0, catalogRequest = 0;
  const login = visualLogin.create({
    request:(path, body) => requestJSON(path, body),
    selectedScope() {
      if (!usesLogin() || !selected?.connectionId) return undefined;
      const generation = sequence;
      return {target:scope(), current:() => current(generation)};
    },
    changed:renderVisualControls,
  });


  const combinedVisual = () => visualStage === 'post-setup';
  const usesLogin = () => visualStage === 'login' || combinedVisual();
  function offersLogin(item?: VisualCase) {
    return (item?.session === 'desktop' || !!teamChoice()) && !scopedVisual() &&
      visualCatalog?.cases.filter(row => row.session === 'login' && row.login_action === 'sign-in').length === 1;
  }
  async function chooseLoginFirst(enabled: boolean) {
    const choice = loginFirst = enabled ? {status:'正在核对本板专用账号…'} : null;
    renderVisualControls();
    if (!choice) return;
    try {
      const account = await requestJSON<visualLogin.Account>('/api/visual-login-account?' + new URLSearchParams(scope()));
      if (choice !== loginFirst) return;
      if (account.password_saved && account.can_edit !== false && account.revision) {
        loginFirst.revision = account.revision;
        choice.status = '将登录 GNOME 或恢复该账号已锁定的远程桌面，再按所选用例的权限执行。';
      } else {
        choice.status = '请先在「登录与锁屏」保存本板的专用登录账号。';
      }
    } catch (error) {
      if (choice !== loginFirst) return;
      choice.status = taskError(error).message;
    }
    renderVisualControls();
  }
  function noticeManagement(error: ReturnType<typeof taskError>) {
    const code = error.result && 'code' in error.result ? error.result.code : undefined;
    managementAction = code === 'owner-password-required' ? '设置主访问密码' :
      code === 'owner-sign-in-required' ? '管理登录' : '';
    if (managementAction) visualCatalog = null;
  }
  function visualSelection() {
    const cases = visualCatalog?.cases || [];
    if (!combinedVisual()) return cases.filter(item => item.session === visualStage);
    const login = cases.filter(item => item.session === 'login');
    const desktop = cases.filter(item => item.session === 'desktop' && !item.custom);
    return login.length && desktop.length ? [...login, ...desktop] : [];
  }
  function visualOptions(cases: VisualCase[]) {
    const team = teamChoice();
    if (team) return [{id:'TX-' + team.id, title:team.name}];
    const combined = combinedVisual();
    const entries = combined ? [] : cases.map(({id, title}) => ({id, title}));
    if (combined || cases.some(item => !item.custom) || !cases.length) {
      entries.unshift({id:'', title:combined ? '全部登录与桌面用例' : '本阶段全部内置用例'});
    }
    return entries;
  }
  function openVisualArchive() {
    if (!visualArchive || getView()?.serial !== selected.serial) return;
    const {id, live} = visualArchive;
    dialog.close();
    replayAgent?.openArchive(id, live ? {serial:selected.serial, target:selected.label || selected.key} : undefined);
  }
  function copyVisualRun() {
    visualCopyLabel = copyText && copyText(visualCopyId, true, dialog) ? '已复制运行编号' : visualCopyId;
    renderVisualControls();
  }
  function changeVisualStage(stage: string) {
    const option = visualStages.find(([id]) => id === stage);
    if (!option || stage === 'team' && !teamEntry) return;
    visualStage = option[0];
    populateVisual();
    if (usesLogin()) void login.load();
    else login.clearPassword();
  }
  function canLaunchVisual() {
    const cases = visualSelection();
    const item = cases.find(entry => entry.id === visualCaseId);
    const board = getView();
    if (!dialog.open || board?.serial !== selected.serial || board.key !== selected.key || board.connectionId !== selected.connectionId) return false;
    if (loginFirst && (!offersLogin(item) || !loginFirst.revision || item?.camera_test_card && !visualCamera)) return false;
    const team = teamChoice();
    return !!(shown && !visualRunBusy() && selected?.connectionId && visualCatalog &&
      (team ? !scopedVisual() && visualCaseId === 'TX-' + team.id : visualCaseId ? item : cases.some(entry => !entry.custom)) &&
      (!usesLogin() || login.ready()));
  }
  function renderVisualControls() {
    const cases = visualSelection();
    const item = cases.find(entry => entry.id === visualCaseId);
    const usesCamera = cases.some(row => row.camera_test_card && (!visualCaseId || row.id === visualCaseId));
    if (!usesCamera) visualCamera = false;
    const connected = Boolean(selected?.connectionId);
    const visualBusy = visualRunBusy();
    const team = teamChoice();
    const previous = team && !visualFocus && visualLatest?.busy ? visualLatest : undefined;
    const runningLogin = visualLatest?.busy && (visualLatest.data?.stage === 'login-desktop' ||
      visualLatest.data?.stage === 'team-login-desktop') &&
      visualLatest.data.case_id === visualCaseId;
    mount(h('div', {class:'board-tests-form board-tests-visual-controls'},
      h('label', {class:'ft-field'}, '阶段', h('select', {id:'board-tests-visual-stage', value:visualStage,
        disabled:visualBusy, onChange:(event: ControlEvent<HTMLSelectElement>) => changeVisualStage(event.currentTarget.value)},
        visualStages.map(([id, title]) => (id !== 'team' || teamEntry) && h('option', {key:id, value:id}, title)))),
      h('label', {class:'ft-field'}, '图形用例', h('select', {id:'board-tests-visual-case', value:visualCaseId,
        disabled:visualBusy || combinedVisual() || !!team, onChange:(event: ControlEvent<HTMLSelectElement>) => {
          loginFirst = null;
          visualCaseId = event.currentTarget.value;
          renderVisualControls();
        }}, visualOptions(cases).map(({id, title}) => h('option', {key:id, value:id}, title)))),
      h('button', {type:'button', id:'board-tests-visual-run', class:'pri', disabled:!canLaunchVisual(), onClick:launchVisual},
        loginFirst || runningLogin ? '登录后运行' : team ? '用 DeckLab 运行' : '运行图形用例'),
      h('button', {type:'button', id:'board-tests-visual-archive', hidden:!visualArchive || scopedVisual(), onClick:openVisualArchive},
        visualArchive?.live ? '查看实时步骤' : '查看会话归档'),
      team && !scopedVisual() && /浏览器|\bbrowser\b/i.test([team.name, ...team.steps.map(step => step.command)].join(' ')) &&
        h('div', {class:'visual-login-first'},
          h('label', {for:'board-tests-visual-browser'}, '测试浏览器'),
          h('select', {id:'board-tests-visual-browser', value:preferredBrowser, disabled:visualBusy,
            onChange:(event: ControlEvent<HTMLSelectElement>) => { preferredBrowser = event.currentTarget.value; }},
            h('option', {value:''}, '按用例执行'),
            ['Firefox', 'Chromium', 'GNOME Web'].map(name => h('option', {key:name, value:name}, name))),
          h('span', {class:'log-note'}, '仅用于本次运行中未指定浏览器的步骤，不更改系统默认浏览器。')),
      team && h('p', {class:'visual-login-first log-note'}, scopedVisual()
        ? '仅主访问用户可以在本地运行团队图形用例。'
        : 'DeckLab 将按下方定义操作本板桌面，执行 1 轮，共 ' + team.steps.length + ' 步。结果保存在本机，不创建 TitanX 计划。'),
      offersLogin(item) && h('div', {class:'visual-login-first'},
        h('label', {class:'ft-check'}, h('input', {id:'board-tests-visual-login-first', type:'checkbox', checked:!!loginFirst || !!runningLogin,
          disabled:visualBusy || !connected, onChange:event => { void chooseLoginFirst(event.currentTarget.checked); }}),
          '先用本板专用账号登录'),
        !runningLogin && h('p', {role:'status'}, loginFirst?.status || '未勾选时，请先登录桌面。'))), launchHost);
    mount(h('div', {class:'board-tests-sources', role:'group', 'aria-label':'管理图形用例'},
      h('button', {type:'button', id:'board-tests-visual-create', hidden:scopedVisual(), disabled:visualSavePending,
        onClick:() => openVisualEditor()}, '新建用例'),
      h('button', {type:'button', id:'board-tests-visual-history', 'aria-expanded':visualHistory.open,
        'aria-controls':'board-tests-visual-history-panel', onClick:toggleVisualHistory}, '执行记录'),
      h('button', {type:'button', id:'board-tests-visual-reload', onClick:() => loadVisual()}, '刷新目录')),
    visualManagementHost);
    mount(h('details', {id:'board-tests-visual-definition', hidden:!item && !team, open:definitionOpen,
      onToggle:(event: ControlEvent<HTMLDetailsElement>) => { definitionOpen = event.currentTarget.open; }},
      h('summary', null, '用例详情', team && h(Fragment, null, ' · ', h(teamCatalogue.Version, {item:team}))),
      team && h('div', {class:'team-inspector'}, h(teamCatalogue.Definition, {item:team})),
      h('p', {id:'board-tests-visual-steps'}, item?.steps),
      h('p', {id:'board-tests-visual-assertion'}, item?.assertion),
      item && item.session !== 'login' && h(InputSummary, {entry:item}),
      h('button', {type:'button', id:'board-tests-visual-edit', hidden:!!team || scopedVisual(), disabled:visualSavePending, onClick:() => openVisualEditor(item)},
        item?.custom ? '修改用例' : '复制为自定义用例')), visualDefinitionHost);
    mount(h(Fragment, null,
      h('label', {id:'board-tests-visual-camera-field', class:'ft-check', hidden:!usesCamera},
        h('input', {id:'board-tests-visual-camera', type:'checkbox', checked:visualCamera, disabled:visualBusy,
          onChange:event => { visualCamera = event.currentTarget.checked; renderVisualControls(); }}), '相机已连接且只对准测试卡'),
      h(login.Form, {visible:usesLogin(), locked:visualBusy || !connected, readOnly:scopedVisual()}),
      h('p', {id:'board-tests-visual-status', role:'status', title:visualFocus?.data?.visual_sha256},
        previous ? previous.problem || (previous.data ? '本板另有图形用例在运行，请查看执行记录。' : '正在核对本板上次运行的状态…') : visualStatus),
      managementAction && h('a', {href:'/manage'}, managementAction),
      visualCopyId && h('code', {id:'board-tests-visual-run-id', 'data-i18n-ignore':''}, visualCopyId),
      h('button', {type:'button', id:'board-tests-visual-copy-run', value:visualCopyId,
        hidden:!visualCopyId, onClick:copyVisualRun}, visualCopyLabel)), loginHost);
  }
  function populateVisual(preferred = visualCaseId) {
    loginFirst = null;
    const cases = visualSelection();
    visualCaseId = !combinedVisual() && cases.some(item => item.id === preferred)
      ? preferred : visualOptions(cases)[0]?.id ?? '';
    renderVisualControls();
  }
  async function loadVisual(preferred?: string) {
    const gen = sequence, request = ++catalogRequest;
    try {
      const data = await requestJSON<VisualCatalog>('/api/visual-case-catalog');
      if (!current(gen) || !visualView() || request !== catalogRequest) return;
      visualCatalog = data;
      managementAction = '';
      if (!visualFocus) visualStatus = teamChoice() || data.cases.length ? '' : '工位尚未载入图形用例目录';
      populateVisual(preferred);
      if (usesLogin()) await login.load();
    } catch (error) {
      if (current(gen) && visualView() && request === catalogRequest) {
        const failure = taskError(error);
        visualStatus = failure.message;
        noticeManagement(failure);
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
      h(InputEditor, {draft:editor.input, disabled, changePolicy:policy => {
        editor.input.policy = policy;
        renderVisualEditor(editor);
      }}),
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
      input:inputDraft(item),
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
    let request: object;
    try {
      request = action === 'draft'
        ? {action, description:editor.values.description.trim(), current:fields}
        : {action, ...fields, ...inputPolicy(editor.input), ...(original && {case_id:original.id, version:original.version})};
    } catch (error) {
      editor.status = taskError(error).message;
      renderVisualEditor(editor);
      return;
    }
    editor.pending = action;
    editor.status = action === 'draft' ? '正在生成草稿…' : '正在保存用例…';
    if (action === 'save') {
      visualSavePending = true;
      renderVisualControls();
    }
    renderVisualEditor(editor);
    try {
      const entry = await requestJSON<VisualCase>('/api/visual-case-definition', request);
      if (!active()) {
        // A submitted save can finish after changing views. Refresh the catalogue without changing selection.
        if (action === 'save' && dialog.open && visualView()) await loadVisual();
        return;
      }
      if (action === 'draft') {
        for (const name of visualDefinitionFields) editor.values[name] = entry[name];
        editor.status = '草稿已填入，请核对后保存。';
      } else {
        closeVisualEditor();
        if (!visualRunBusy()) visualStage = 'desktop';
        await loadVisual(visualRunBusy() ? undefined : entry.id);
        if (current(gen) && visualView() && !visualRunBusy() && visualCaseId === entry.id) {
          definitionOpen = true;
          renderVisualControls();
        }
      }
    } catch (error) {
      if (active()) editor.status = taskError(error).message;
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
    if (visualFocus !== visualLatest) stopRunRead(visualFocus);
    visualFocus = visualLatest?.id === id ? visualLatest : {id, busy:false};
    paintVisual();
    void followVisual(visualFocus);
  }
  function paintVisualHistory() {
    mount(h(visualRuns.History, {
      ...visualHistory, focusedId:visualFocus?.id, liveId:visualLatest?.id,
      taskStates:states, select:pickVisualRun, loadMore:loadVisualHistory,
    }), visualHistoryHost);
  }
  async function loadVisualHistory(before = '') {
    const gen = sequence, request = ++historyRequest;
    if (!before) { visualHistory.rows = []; visualHistory.next = ''; }
    visualHistory.busy = true;
    visualHistory.status = '正在读取执行记录…';
    paintVisualHistory();
    const active = () => current(gen) && visualView() && visualHistory.open && request === historyRequest;
    try {
      const data = await requestJSON<{runs: VisualHistory[]; next: string}>('/api/visual-case-run?' +
        new URLSearchParams({serial:selected.serial, before}));
      if (!active()) return;
      const seen = new Map(visualHistory.rows.map(run => [run.run_id, run]));
      for (const run of data.runs) seen.set(run.run_id, run);
      visualHistory.rows = [...seen.values()];
      visualRuns.syncHistory(visualHistory.rows, visualLatest?.data);
      if (visualFocus !== visualLatest) visualRuns.syncHistory(visualHistory.rows, visualFocus?.data);
      visualHistory.status = visualHistory.rows.length ? '' : '这块板还没有图形用例执行记录。';
      visualHistory.next = data.next === before ? '' : data.next;
    } catch (error) {
      if (active()) visualHistory.status = taskError(error).message;
    } finally {
      if (active()) { visualHistory.busy = false; paintVisualHistory(); }
    }
  }
  function visualReplayScope(runId: string) {
    const gen = sequence, navigation = navigationRevision;
    return () => current(gen) && navigation === navigationRevision && visualView() && runId === visualFocus?.id
      && getView()?.serial === selected.serial;
  }

  function stopRunRead(observation: VisualObservation | null) {
    if (!observation) return;
    window.clearTimeout(observation.timer);
    observation.reading?.abort();
    observation.reading = undefined;
  }

  function stopVisualReads() {
    resultView.current?.cancelReplay();
    stopRunRead(visualFocus);
    if (visualLatest !== visualFocus) stopRunRead(visualLatest);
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
      let stage = '';
      if (running && (run.stage === 'post-setup' || run.stage === 'login-desktop' || run.stage === 'team-login-desktop')) {
        if (run.login?.desktop_handoff) stage = '桌面用例';
        else if (!run.agent_runtime && !run.current_case) stage = '正在检查视觉模型';
        else stage = run.stage === 'post-setup' ? '登录与锁屏' : '正在登录';
      }
      visualStatus = visualFocus.problem || (run ? [states[run.state], stage,
        running && run.media?.state === 'preparing' ? '正在准备媒体样例' : '',
        visualRuns.progress(run, running),
        run.desktop_cleanup_confirmed === false ? '请核对桌面会话是否已关闭' : '',
        run.error, run.release_identity?.error, run.lease_released === false ? '请核对原板卡占用' : '']
        .filter(Boolean).join(' · ') : '正在读取执行记录…');
    }
    renderVisualControls();
    paintVisualHistory();
    mount(run ? h(visualRuns.VisualResults, {
      key:run.run_id, ref:resultView, run, serial:selected.serial, replayScope:visualReplayScope,
      liveTrace:scopedVisual() ? visualFocus?.liveTrace : undefined,
      async openReplay(runId, caseId, active, signal) {
        if (!replayAgent) throw new Error('图形回放未加载。');
        await replayAgent.openCaseReplay(runId, caseId, active, signal);
      },
    }) : null, visualResults);
  }
  function watching(observation: VisualObservation, gen: number) {
    return current(gen) && visualView() && (observation === visualFocus || observation === visualLatest);
  }
  async function requestRun(path: string, id: string, payload?: object, options?: RequestInit) {
    try {
      return await requestJSON<VisualRun>(path, payload, options);
    } catch (error) {
      // A successful read of a failed execution includes its own error.
      // Other HTTP and application errors remain request failures.
      const failure = taskError(error);
      const run = failure.result as (VisualRun & {ok?: boolean}) | undefined;
      if ((failure.status === 200 || failure.status === 202) && run?.run_id === id && run.ok !== false &&
        (run.state === 'failed' || run.state === 'interrupted') && typeof run.error === 'string' &&
        Array.isArray(run.cases) && Array.isArray(run.results)) return run;
      throw error;
    }
  }
  function updateVisualRun(observation: VisualObservation, run: VisualRun) {
    const team = observation.team;
    if (run.run_id !== observation.id || (run.board && run.board.serial !== selected.serial) ||
      team && (run.stage !== team.stage || run.case_id !== team.case_id || run.visual_sha256 !== team.visual_sha256 ||
        run.preferred_browser !== team.preferred_browser || run.board?.key !== selected.key || run.board.connection_id !== selected.connectionId)) {
      throw new Error('任务响应与请求不匹配');
    }
    observation.data = run;
    visualRuns.syncHistory(visualHistory.rows, run);
    observation.problem = '';
    observation.uncertain = false;
    observation.busy = run.state === 'running' || run.state === 'queued';
  }
  async function followVisual(observation: VisualObservation) {
    const gen = sequence;
    if (!watching(observation, gen) || observation.starting || observation.reading) return;
    window.clearTimeout(observation.timer);
    const reading = observation.reading = new AbortController();
    const active = () => observation.reading === reading && watching(observation, gen);
    paintVisual();
    let delay = 1500;
    try {
      const query = new URLSearchParams({run_id:observation.id});
      const run = await requestRun('/api/visual-case-run?' + query, observation.id, undefined, {signal:reading.signal});
      if (!active()) return;
      updateVisualRun(observation, run);
      if (scopedVisual() && run.state === 'running' && run.current_case) {
        const caseId = run.current_case;
        if (observation.liveTrace?.caseId !== caseId) observation.liveTrace = {caseId, steps:[]};
        const replay = new URLSearchParams({run_id:run.run_id, case_id:caseId});
        try {
          const trace = await requestJSON<{steps: ReplayStep[]}>('/api/visual-case-replay?' + replay,
            undefined, {signal:reading.signal});
          if (active()) observation.liveTrace = {caseId, steps:trace.steps};
        } catch (cause) {
          if (active()) observation.problem = taskError(cause).message;
        }
      }
    } catch (error) {
      if (active()) {
        const result = taskError(error);
        observation.problem = result.message;
        if ([401,403,404].includes(result.status ?? 0)) {
          if (!observation.uncertain && !observation.data) observation.busy = false;
          delay = 0;
        } else delay = 2000;
      }
    } finally {
      if (active()) {
        observation.reading = undefined;
        paintVisual();
        if (observation.busy && delay) observation.timer = window.setTimeout(() => followVisual(observation), delay);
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
    const id = Array.from(window.crypto.getRandomValues(new Uint8Array(16)), n => n.toString(16).padStart(2, '0')).join('');
    const entry = teamChoice();
    const team = entry && {stage:loginFirst ? 'team-login-desktop' : 'team-desktop',
      case_id:'TX-' + entry.id, visual_sha256:entry.visual_sha256, ...(preferredBrowser && {preferred_browser:preferredBrowser})};
    const request = {...scope(), run_id:id, revision:visualCatalog.revision, camera_test_card:visualCamera,
      ...(team || {stage:loginFirst ? 'login-desktop' : visualStage, case_id:visualCaseId || null}),
      ...(loginFirst && {login_account_revision:loginFirst.revision})};
    if (team) definitionOpen = false;
    loginFirst = null;
    managementAction = '';
    stopVisualReads();
    const observation: VisualObservation = {id, team, busy:true, starting:true};
    visualLatest = visualFocus = observation;
    paintVisual();
    try { window.sessionStorage.setItem('decklab-visual-run:' + selected.serial, id); } catch (_) {}
    try {
      const run = await requestRun('/api/visual-case-run', id, request);
      if (current(gen) && visualLatest === observation) updateVisualRun(observation, run);
    } catch (cause) {
      if (!current(gen) || visualLatest !== observation) return;
      const error = taskError(cause);
      noticeManagement(error);
      observation.problem = error.message;
      const status = error.status ?? 0;
      if (status >= 400 && status < 500) {
        observation.busy = false;
        if (status === 409 && visualView()) loadVisual();
        return;
      }
      observation.uncertain = true;
    } finally {
      observation.starting = false;
      if (watching(observation, gen)) paintVisual();
    }
    if (observation.busy) await followVisual(observation);
  }

  function reset(board: VisualBoard) {
    sequence++;
    loginFirst = null;
    selected = board;
    teamEntry = undefined;
    preferredBrowser = '';
    if (visualStage === 'team') {
      visualStage = 'desktop';
      visualCaseId = '';
    }
    shown = false;
    stopVisualReads();
    visualFocus = visualLatest = null;
    visualArchive = null; visualCatalog = null;
    Object.assign(visualHistory, {open:false, busy:false, rows:[], next:'', status:''});
    paintVisualHistory();
    closeVisualEditor();
    visualCopyId = '';
    visualCopyLabel = '复制运行编号';
    visualStatus = '';
    managementAction = '';
    login.reset();
    visualCamera = false;
    renderVisualControls();
    mount(null, visualResults);
    try {
      const id = window.sessionStorage.getItem('decklab-visual-run:' + selected.serial);
      if (id) visualLatest = visualFocus = {id, busy:true};
    } catch (_) {}
  }

  function show(team?: teamCatalogue.VisualDefinition) {
    shown = true;
    if (team) {
      teamEntry = team;
      preferredBrowser = '';
      visualStage = 'team';
      visualCatalog = null;
      definitionOpen = true;
      // A session restored from this tab can still be loading. Keep tracking
      // it for admission, but never attach its results to a fresh selection.
      visualFocus = null;
      visualStatus = '正在读取本机图形用例配置…';
      populateVisual();
      paintVisual();
      dialog.querySelector('.board-tests-body')?.scrollTo({top:0});
      $('board-tests-visual-tab').focus({preventScroll:true});
    }
    void loadVisual();
    if (visualHistory.open) void loadVisualHistory();
    if (visualFocus) void followVisual(visualFocus);
    if (visualLatest && visualLatest !== visualFocus && visualLatest.busy) void followVisual(visualLatest);
  }

  function hide() {
    shown = false;
    loginFirst = null;
    navigationRevision++;
    stopVisualReads();
    historyRequest++;
    catalogRequest++;
    visualHistory.busy = false;
    login.clearPassword();
    closeVisualEditor();
  }

  function close() {
    sequence++;
    hide();
  }

  return {reset, show, hide, close, teamPending:() => !!(visualLatest?.team && visualLatest.busy)};
}
