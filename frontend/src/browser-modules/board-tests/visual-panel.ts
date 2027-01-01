import {confirmedInitial,selectInitial} from './initial-user';
import {Route} from './execution-route';
import {cleanupText,desktopEvidence,usbDesktopStage} from './case-plan-model';
import type {BoardCaption} from './library-view';
import {ChoiceList, Steps, icon, revealChoice} from './case-components';
import {InputEditor, InputSummary, inputDraft, inputPolicy, type InputDraft} from './visual-input';
import * as visualLogin from './visual-login';
import {isPinyin, pinyinReference, pinyinUnavailable} from './pinyin';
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
  add?(step:import('./case-plan-model').Step,title:string,debug?:boolean):void;
  newCase():void;
  canEdit():boolean;
  historyChange(open:boolean):void;
  canPromote():boolean;
  promote(item:VisualCase):void;
}
export interface ReplayAgent {
  openCaseReplay(id: string, caseId: string, active: () => boolean, signal: AbortSignal): Promise<void>;
  openArchive(id: string, live?: {serial: string; target: string}): void;
}

const {h, render:mount, Fragment, createRef} = window.preact;

type VisualCase = visualRuns.VisualCase;
interface VisualCatalog {desktop_checks_supported?:boolean; video_site_available?:boolean; test_user?:string; initial_user_supported?:boolean; desktop_available?: boolean; desktop_usb_supported?: boolean; pinyin_input_supported?: boolean; cases: VisualCase[]; revision: string; can_edit?: boolean}
const maxVisualPairs = 16;
interface EditorPair {key: number; command: string; expected: string}
type VisualEditorAction = 'draft' | 'save';
interface VisualEditor {
  original?: VisualCase;
  values: {title: string; description: string};
  pairs: EditorPair[];
  nextKey: number;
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
  team?: {stage: string; desktop_transport?: 'usb'; case_id: string; case_code?: string; visual_sha256: string};
  requestedApp?: string;
  busy: boolean;
  starting?: boolean;
  uncertain?: boolean;
  reading?: AbortController;
  timer?: number;
  data?: VisualRun;
  pickingUser?:boolean;
  userStatus?:string;
  liveTrace?: {caseId: string; steps: ReplayStep[]};
  problem?: string;
}

export function createVisualPanel({byId: $, dialog, getView, requestJSON, copyText, states, replayAgent, historyChange, canEdit, newCase, canPromote, promote, add}: VisualPanelOptions) {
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
  const listHost = $('board-tests-visual-list');
  const visualManagementHost = $('board-tests-visual-management');
  const visualEditorHost = $('board-tests-visual-editor-host');
  const visualDefinitionHost = $('board-tests-visual-details');
  const loginHost = $('board-tests-visual-feedback');
  const visualHistoryHost = $('board-tests-visual-history-host');
  const visualResults = $('board-tests-visual-results'), resultView = createRef<visualRuns.VisualResults>();
  let visualStage: VisualStage = 'desktop', visualCaseId = '', visualCamera = false;
  // Keep the reviewed team entry separate from the editable catalogue and group runs.
  let teamEntry: teamCatalogue.VisualDefinition | undefined;
  let preferredApp = '';
  let usbDesktop = false;
  const teamChoice = () => visualStage === 'team' ? teamEntry : undefined;
  let loginFirst: {revision?: string; status: string} | null = null;
  let visualStatus = '', visualCopyId = '', visualCopyLabel = '复制运行编号', definitionOpen = true;
  let visualFilter = '';
  let managementAction = '';
  let visualEditor: VisualEditor | null = null, visualSavePending = false;
  let historyRequest = 0, catalogRequest = 0;
  const login = visualLogin.create({
    request:(path, body) => requestJSON(path, body),
    testUser:() => visualCatalog?.test_user,
    selectedScope() {
      if (!usesLogin() || !selected?.connectionId) return undefined;
      const generation = sequence;
      return {target:scope(), current:() => current(generation)};
    },
    changed:renderVisualControls,
  });


  const combinedVisual = () => visualStage === 'post-setup';
  const profileId = () => /^DeckLab (GUI-\d+) · /.exec(teamChoice()?.prerequisite || '')?.[1];
  function teamProfile() {
    const id = profileId();
    return id && visualCatalog?.cases.find(c => !c.custom && c.id === id) || undefined;
  }
  function desktopProblem() {
    const profile = teamProfile();
    if (!profile?.team_only) return '';
    if (!visualCatalog?.desktop_checks_supported || !visualCatalog.test_user || !visualCatalog.desktop_usb_supported)
      return '此专项需要支持专用测试用户和 USB 桌面的工位。';
    if (profile.fixture && !profile.fixture_available) return '测试素材缺失或版本不符，请核对安装。';
    if (profile.desktop_probe === 'firefox' && !visualCatalog.video_site_available)
      return '请先由工位维护者配置测试视频地址。';
    return '';
  }
  function teamStage() {
    const session = teamProfile()?.session;
    if (session === 'login') return 'team-login';
    if (session === 'setup') return 'team-setup';
    return loginFirst || teamProfile()?.team_only ? 'team-login-desktop' : 'team-desktop';
  }
  const testLogin = () => !!visualCatalog?.test_user && (!!loginFirst || usesLogin());
  const usbOption = () => !!teamChoice() && !scopedVisual() && visualCatalog?.desktop_usb_supported && usbDesktopStage(teamStage());
  const desktopChoice = () => usbOption() && (usbDesktop || testLogin() || teamProfile()?.team_only) ? {desktop_transport:'usb' as const} : {};
  const usesLogin = () => visualStage === 'login' || combinedVisual() || teamProfile()?.session === 'login';
  function offersLogin(item?: VisualCase) {
    return (item?.session === 'desktop' || !!teamChoice() && teamStage().endsWith('desktop')) && !scopedVisual() &&
      visualCatalog?.cases.filter(row => row.session === 'login' && row.login_action === 'sign-in').length === 1;
  }
  async function chooseLoginFirst(enabled: boolean) {
    if (!enabled) usbDesktop = false;
    const choice = loginFirst = enabled ? {status:'正在核对本板测试用户…'} : null;
    renderVisualControls();
    if (!choice) return;
    try {
      const account = await requestJSON<visualLogin.Account>('/api/visual-login-account?' + new URLSearchParams(scope()));
      if (choice !== loginFirst) return;
      if (!visualLogin.matchesTestUser(account, visualCatalog?.test_user)) {
        choice.status = '测试账号已变化，请刷新目录后重试。';
      } else if (account.password_saved && account.can_edit !== false && account.revision) {
        loginFirst.revision = account.revision;
        choice.status = account.source === 'titanx'
          ? '通过 USB 登录 ' + account.username + '。仅在 Debian GNOME 首次设置中创建管理员。已手动安装的系统会停止。'
          : '将登录 GNOME 或恢复该账号已锁定的远程桌面，再按所选用例的权限执行。';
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
    const cases = visualCatalog?.cases.filter(item => !item.team_only) || [];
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
    if (!option || visualRunBusy() || stage === 'team' && !teamEntry) return;
    visualStage = option[0];
    visualFilter = '';
    populateVisual();
    previewSelection();
    if (selected.serial && usesLogin()) void login.load();
    else login.clearPassword();
  }
  function defaultLogin() {
    const item = visualSelection().find(row => row.id === visualCaseId);
    if (visualCatalog?.test_user && selected?.connectionId && !visualRunBusy() && offersLogin(item)) {
      void chooseLoginFirst(true);
    }
  }
  function previewSelection() {
    preferredApp = '';
    if (visualFocus !== visualLatest) stopRunRead(visualFocus);
    visualFocus = null;
    visualStatus = '';
    definitionOpen = true;
    usbDesktop = false;
    loginFirst = null;
    defaultLogin();
    launchHost.parentElement?.scrollTo({top:0});
    paintVisual();
    revealChoice(listHost);
  }
  function chooseVisual(id: string) {
    if (visualRunBusy() || visualEditor || !visualOptions(visualSelection()).some(item => item.id === id)) return;
    visualCaseId = id;
    previewSelection();
  }
  function missingPinyin() {
    const team = teamChoice();
    return !!team && pinyinReference('TX-' + team.id, team.visual_sha256) &&
      (!isPinyin('TX-' + team.id, team.code, team.visual_sha256) || visualCatalog?.pinyin_input_supported !== true);
  }
  function canLaunchVisual() {
    const cases = visualSelection();
    const item = cases.find(entry => entry.id === visualCaseId);
    const board = getView();
    if (!dialog.open || board?.serial !== selected.serial || board.key !== selected.key || board.connectionId !== selected.connectionId) return false;
    if (loginFirst && (!offersLogin(item) || !loginFirst.revision || item?.camera_test_card && !visualCamera)) return false;
    const team = teamChoice();
    if (team && (missingPinyin() || desktopProblem() || teamProfile()?.team_only && !loginFirst || profileId() && !teamProfile() || teamProfile()?.camera_test_card && !visualCamera ||
        teamStage() === 'team-login' && !login.revision())) return false;
    return !!(shown && !visualRunBusy() && selected?.connectionId && visualCatalog && visualCatalog.desktop_available !== false &&
      (team ? !scopedVisual() && visualCaseId === 'TX-' + team.id : visualCaseId ? item : cases.some(entry => !entry.custom)) &&
      (!usesLogin() || login.ready()));
  }
  function initialSelection(observation:VisualObservation) {
    const run=observation.data, boot=run?.boot_id;
    const board={key:selected.key,serial:selected.serial,connection_id:selected.connectionId || ''};
    if (!run || run.stage!=='initial-user' || !boot || run.state!=='completed') return null;
    if (!confirmedInitial(run,board,observation.id,boot)) {
      return h('p',{class:'log-note'},'请核对原板、连接和归还结果。此记录目前不能用于后续计划。');
    }
    if (visualCatalog?.initial_user_supported!==true) return null;
    const recover=async()=>{
      if (observation.pickingUser) return;
      const active=visualReplayScope(run.run_id);
      const valid=()=>{
        const v=getView();
        return active() && visualFocus===observation && v?.connectionId===board.connection_id && v?.key===board.key;
      };
      observation.pickingUser=true;
      observation.userStatus='正在核对原运行和本板专用账号…';
      renderVisualControls();
      let ok=false;
      try {ok=await selectInitial(requestJSON,board,run.run_id,boot,valid);}
      catch { /* No implicit downgrade to a different user. */ }
      observation.pickingUser=false;
      observation.userStatus='';
      if (valid()) {
        observation.userStatus=ok ? '已选用此用户。请在本板的测试计划中生成登录、桌面或拼音检查。' :
          '未能沿用。请核对账号、连接和浏览器会话存储。';
        renderVisualControls();
      }
    };
    return h('div',{class:'board-tests-actions'},
      h('button',{type:'button',class:'pri',disabled:observation.pickingUser||visualRunBusy(),
        onClick:()=>void recover()},'沿用此用户'),
      h('span',{role:'status'},observation.userStatus||'仅供本板后续计划使用，执行时会再次核对启动和身份。'));
  }
  function renderVisualControls() {
    const cases = visualSelection();
    const item = cases.find(entry => entry.id === visualCaseId);
    const usesCamera = teamProfile()?.camera_test_card || cases.some(row => row.camera_test_card && (!visualCaseId || row.id === visualCaseId));
    if (!usesCamera) visualCamera = false;
    const connected = Boolean(selected?.connectionId);
    const unassigned = !selected?.serial;
    const missingDesktop = visualCatalog?.desktop_available === false;
    const visualBusy = visualRunBusy();
    const team = teamChoice();
    const previous = visualFocus !== visualLatest && visualLatest?.busy ? visualLatest : undefined;
    const runningLogin = visualLatest?.busy && (visualLatest.data?.stage === 'login-desktop' ||
      visualLatest.data?.stage === 'team-login-desktop') &&
      visualLatest.data.case_id === visualCaseId;
    const entries = visualOptions(cases);
    const group = cases.filter(row => !row.custom);
    const editing = !!visualEditor;
    const reviewing = visualHistory.open;
    // Preserve the selected archive and its expanded steps for the next visit.
    // The catalogue only shows a receipt for the run started from this tab.
    const hideArchive = !reviewing && !!visualFocus && visualFocus !== visualLatest;
    const launchTitle = team?.name || item?.title || (combinedVisual() ? '登录与桌面整组' : '本阶段全部内置用例');
    const available = !!team || !!item || group.length > 0;
    const runLabel = loginFirst || runningLogin ? '登录后运行' : team ? '用 DeckLab 运行' : item
      ? '运行图形用例' : group.length ? '运行全部 ' + group.length + ' 项' : '运行图形用例';
    listHost.hidden = reviewing;
    visualDefinitionHost.hidden = reviewing || editing;
    launchHost.hidden = editing || reviewing;
    visualResults.hidden = editing || hideArchive;
    mount(h(Fragment, null,
      h('label', {class:'ft-field'}, '阶段', h('select', {id:'board-tests-visual-stage', value:visualStage,
        disabled:visualBusy || editing, onChange:(event: ControlEvent<HTMLSelectElement>) => changeVisualStage(event.currentTarget.value)},
        visualStages.map(([id, title]) => (id !== 'team' || teamEntry) && h('option', {key:id, value:id}, title)))),
      h('label', {class:'ft-field case-compact-choice'}, '图形用例', h('select', {id:'board-tests-visual-case', value:visualCaseId,
        disabled:visualBusy || combinedVisual() || !!team || editing,
        onChange:(event: ControlEvent<HTMLSelectElement>) => chooseVisual(event.currentTarget.value)},
        entries.map(({id, title}) => h('option', {key:id, value:id}, title)))),
      available && h(ChoiceList, {id:'board-tests-visual-items', label:'图形用例', selected:editing ? undefined : visualCaseId,
        count:team ? 1 : cases.length,
        disabled:visualBusy || editing, choose:chooseVisual, filter:visualFilter,
        query:text => { visualFilter = text; renderVisualControls(); if (!text) revealChoice(listHost); },
        items:entries.map(({id, title}) => {
          const row = cases.find(entry => entry.id === id);
          const kind = team ? 'TitanX' : !id ? '整组' : row?.custom ? '自定义' : '内置';
          const note = team ? team.steps.length + ' 步' : !id ? group.length + ' 项用例' :
            row?.session === 'login' ? '登录与锁屏' : row?.desktop === 'observe' ? '仅观察' : row?.input_limits ? '按类型限次' : '允许交互';
          return {id, title, kind, note};
        })})), listHost);
    mount(h('section', {class:'case-run-settings'},
      h('div', {class:'case-title'}, h('h3', {'data-i18n-ignore':item || team ? '' : undefined}, available ? launchTitle : '图形用例'),
        unassigned ? h('button',{type:'button',id:'case-visual-debug',class:'pri',
          disabled:!item || !visualCaseId || !!item.camera_test_card || !canEdit() || !visualCatalog || missingDesktop,
          onClick:()=>{
            if (!item || !visualCatalog || !visualCaseId || !canEdit() || item.camera_test_card) return;
            add?.({kind:'visual',case_id:visualCaseId,stage:visualStage,catalogue_revision:visualCatalog.revision},launchTitle,true);
          }},'选择板卡调试') :
        h('button', {type:'button', id:'board-tests-visual-run', class:'pri', disabled:!canLaunchVisual(), onClick:launchVisual},
          runLabel)),
      h(Route,{where:'上位机 · DeckLab 图形执行器',via:'远程桌面操作板卡'}),
      missingDesktop ? h('p',{role:'status'},'此工位尚未安装桌面组件') :
        unassigned && h('p',{class:'log-note'},usesCamera ? '相机用例需要从单板入口确认测试卡。' : '选择一条用例后，可在本机预检并选择执行板卡。'),
      add && visualCatalog && (team || item && visualCaseId) && canEdit() && !scopedVisual() &&
        h('button',{type:'button',id:'case-visual-add-step',disabled:visualBusy || visualCamera || !!preferredApp.trim() || missingPinyin() || !!desktopProblem(),
          title:visualCamera || preferredApp.trim() ? '计划使用已保存的用例参数，请取消临时覆盖' : '按当前桌面阶段加入计划',
          onClick:()=>{
            if (!visualCatalog || !canEdit() || scopedVisual() || missingPinyin() || desktopProblem()) return;
            const step=team ? {case_id:'TX-'+team.id,...(team.code && {case_code:team.code}),visual_sha256:team.visual_sha256,stage:teamStage(),...desktopChoice()} :
              {case_id:visualCaseId,stage:loginFirst ? 'login-desktop' : visualStage};
            add({kind:'visual',catalogue_revision:visualCatalog.revision,...step},launchTitle);
          }},'加入计划'),
      item && !team && !scopedVisual() && canPromote() &&
        h('button',{type:'button',class:'case-visual-promote',disabled:visualBusy,onClick:()=>promote(item)},'带入 TitanX 新建用例'),
      !unassigned && !teamProfile()?.team_only && (team && teamStage().endsWith('desktop') || item?.session === 'desktop') && !scopedVisual() &&
        h('div', {class:'visual-login-first case-app-option'},
          h('label', {for:'board-tests-visual-app'}, '目标应用（可选）'),
          h('input', {id:'board-tests-visual-app', value:preferredApp, disabled:visualBusy, maxLength:80,
            'aria-describedby':'board-tests-visual-app-note', placeholder:'按用例执行', autoComplete:'off',
            onInput:event => { preferredApp = event.currentTarget.value; }}),
          h('span', {id:'board-tests-visual-app-note',class:'log-note'}, '仅在用例未指定应用时使用。请填应用名称。')),
      team && h('p', {class:'visual-login-first log-note'}, scopedVisual()
        ? '需要主访问身份或板卡维护权限才能在本地运行团队图形用例。'
        : missingPinyin() && visualCatalog ? pinyinUnavailable
        : profileId() && visualCatalog && !teamProfile() ? '本机缺少用例所需的内置执行环境，请核对前置条件和工位版本。'
        : desktopProblem() || (teamProfile()?.team_only ? '本项固定使用专用账号和 USB 桌面。' +
          (teamProfile()?.desktop_probe ? '还将核对系统读回和清理结果。' : '')
        : teamStage() === 'team-login' ? '按本机登录步骤执行，结果保存在本机。'
        : 'DeckLab 将按下方定义执行 1 轮，共 ' + team.steps.length + ' 步。结果保存在本机，不创建 TitanX 计划。')),
      !testLogin() && usbOption() && h('div', {class:'visual-login-first'},
        h('label', {class:'ft-check'}, h('input', {id:'board-tests-visual-usb', type:'checkbox', checked:usbDesktop,
          disabled:visualBusy, onChange:event => {usbDesktop=event.currentTarget.checked;}}), '仅使用已核实的 USB 桌面'),
        h('p', {class:'log-note'}, '仅用于本次运行或加入计划的这一步。USB 不可用时停止，保留原连接设置。')),
      !unassigned && offersLogin(item) && h('div', {class:'visual-login-first'},
        h('label', {class:'ft-check'}, h('input', {id:'board-tests-visual-login-first', type:'checkbox', checked:!!loginFirst || !!runningLogin,
          disabled:visualBusy || !connected || !!teamProfile()?.team_only, onChange:event => { void chooseLoginFirst(event.currentTarget.checked); }}),
          visualCatalog?.test_user ? '自动准备并登录测试用户' : '先用本板专用账号登录'),
        !runningLogin && h('p', {role:'status'}, loginFirst?.status || '未勾选时，请先登录桌面。'))), launchHost);
    mount(h('div', {class:'case-side-actions', role:'group', 'aria-label':'管理图形用例'},
      h('button', {type:'button', id:'board-tests-visual-create', hidden:scopedVisual() || reviewing || !canEdit(), disabled:visualSavePending,
        onClick:() => editing ? visualEditorHost.querySelector<HTMLInputElement>('[name=title]')?.focus() : newCase()},
        icon('list-check'), editing ? '继续编辑' : '新建用例'),
      h('button', {type:'button', id:'board-tests-visual-history',hidden:unassigned, 'aria-expanded':visualHistory.open,
        disabled:editing, 'aria-controls':'board-tests-visual-history-panel', onClick:toggleVisualHistory},
        icon('log'), reviewing ? '返回图形用例' : '运行记录'),
      h('button', {type:'button', id:'board-tests-visual-reload', title:'刷新目录', 'aria-label':'刷新目录', hidden:reviewing,
        onClick:() => loadVisual()}, icon('refresh'))),
    visualManagementHost);
    mount(h('details', {id:'board-tests-visual-definition', hidden:!available, open:definitionOpen,
      onToggle:(event: ControlEvent<HTMLDetailsElement>) => { definitionOpen = event.currentTarget.open; }},
      h('summary', null, item || team ? '步骤与预期' : '本组用例', team && h(Fragment, null, ' · ', h(teamCatalogue.Version, {item:team}))),
      team && h('div', {class:'team-inspector'}, h(teamCatalogue.Definition, {item:team})),
      item && h(Steps, {visual:true, items:item.step_pairs || [{command:item.steps, expected:item.assertion}]}),
      !team && !item && h('ol', {class:'case-group-preview'}, group.map(row => h('li', {key:row.id},
        h('strong', {'data-i18n-ignore':''}, row.title), h('p', {'data-i18n-ignore':''}, row.assertion)))),
      item && item.session !== 'login' && h(InputSummary, {entry:item}),
      h('button', {type:'button', id:'board-tests-visual-edit', hidden:!item || scopedVisual(), disabled:visualSavePending || visualBusy, onClick:() => openVisualEditor(item)},
        item?.custom ? '编辑图形用例' : '复制为自定义用例')), visualDefinitionHost);
    loginHost.hidden = editing;
    const run = hideArchive ? undefined : visualFocus?.data;
    mount(h(Fragment, null,
      h('label', {id:'board-tests-visual-camera-field', class:'ft-check', hidden:unassigned || !usesCamera || reviewing},
        h('input', {id:'board-tests-visual-camera', type:'checkbox', checked:visualCamera, disabled:visualBusy,
          onChange:event => { visualCamera = event.currentTarget.checked; renderVisualControls(); }}), '相机已连接且只对准测试卡'),
      h(login.Form, {visible:!unassigned && usesLogin() && !reviewing, locked:visualBusy || !connected, readOnly:scopedVisual()}),
      reviewing && !run && !visualStatus && h('p', {class:'case-empty'}, '选择一条记录查看执行结果和回放。'),
      run && h('div', {class:'case-receipt-heading'}, h('strong', null, reviewing ? '运行记录' : '执行结果'),
        h('span', {'data-i18n-ignore':''}, run.title || run.team_case?.name || (run.cases.length === 1 && run.cases[0].title))),
      h('p', {id:'board-tests-visual-status', role:'status', title:run?.visual_sha256},
        previous && !reviewing ? previous.problem || (previous.data ? '本板另有图形用例在运行，请查看运行记录。' : '正在核对本板上次运行的状态…')
          : hideArchive ? '' : visualStatus),
      run?.stage==='initial-user' && visualFocus && initialSelection(visualFocus),
      run?.test_setup?.run_id && h('button',{type:'button',onClick:()=>pickVisualRun(run.test_setup!.run_id!)},'查看首用户记录'),
      managementAction && h('a', {href:'/manage'}, managementAction),
      h('div', {class:'case-receipt-actions', hidden:hideArchive},
      h('button', {type:'button', id:'board-tests-visual-archive', hidden:!visualArchive || scopedVisual(), onClick:openVisualArchive},
        visualArchive?.live ? '查看实时步骤' : '查看会话归档'),
      visualCopyId && (run?.stage==='initial-user' || run?.initial_user_run_id || run?.test_setup?.run_id
        ? h('details',null,h('summary',null,'核对运行编号'),
            h('p',null,'运行 ',h('code',{id:'board-tests-visual-run-id','data-i18n-ignore':''},visualCopyId)),
            run.plan_task_id && h('p',null,'计划 ',h('code',null,run.plan_task_id)),
            (run.initial_user_run_id || run.test_setup?.run_id) && h('p',null,'建号 ',h('code',null,run.initial_user_run_id || run.test_setup?.run_id)),
            run.test_setup && run.login?.desktop_handoff && h('p',null,'桌面会话 ',h('code',null,run.login.desktop_handoff.session)),
            run.test_setup && run.visual_sha256 && h('p',null,'用例摘要 ',h('code',null,run.visual_sha256)),
            run.desktop_connection?.boot_id && h('p',null,'启动 ',h('code',null,run.desktop_connection.boot_id)))
        : h('code', {id:'board-tests-visual-run-id', 'data-i18n-ignore':''}, visualCopyId)),
      h('button', {type:'button', id:'board-tests-visual-copy-run', value:visualCopyId,
        hidden:!visualCopyId, onClick:copyVisualRun}, visualCopyLabel))), loginHost);
  }
  function populateVisual(preferred = visualCaseId) {
    usbDesktop = false;
    loginFirst = null;
    const cases = visualSelection();
    visualCaseId = !combinedVisual() && cases.some(item => item.id === preferred)
      ? preferred : visualOptions(cases)[0]?.id ?? '';
    renderVisualControls();
    revealChoice(listHost);
  }
  async function loadVisual(preferred?: string,creating=false) {
    const gen = sequence, request = ++catalogRequest;
    try {
      const data = await requestJSON<VisualCatalog>('/api/visual-case-catalog');
      if (!current(gen) || !visualView() || request !== catalogRequest) return;
      visualCatalog = data;
      managementAction = '';
      if (!visualFocus) visualStatus = teamChoice() || data.cases.length ? '' : '工位尚未载入图形用例目录';
      populateVisual(preferred);
      if (creating && !visualEditor && newDesktop()) return;
      if (selected.serial && usesLogin()) await login.load();
      else if (!creating) defaultLogin();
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
    const pairs = editor.pairs;
    const multiple = pairs.length > 1;
    const field = (name: keyof VisualEditor['values'], label: string, maxLength: number, rows?: number) => {
      const props = {name, maxLength, disabled:disabled || multiple && name === 'description',
        required:name !== 'description', value:editor.values[name],
        onInput:(event: ControlEvent<HTMLInputElement | HTMLTextAreaElement>) => {
          editor.values[name] = event.currentTarget.value;
        },
      };
      return h('label', {class:'ft-field'}, label, rows ? h('textarea', {...props, rows,
        placeholder:name === 'description' ? '例如，打开计算器，输入 2 + 3，确认结果为 5。' : undefined,
      }) : h('input', props));
    };
    const submit = (event: FormSubmit) => {
      event.preventDefault();
      writeVisualCase(editor, 'save');
    };
    function changePair(action: 'add' | 'remove' | 'up' | 'down', index = pairs.length) {
      if (editor !== visualEditor || editor.pending) return;
      let target = index;
      if (action === 'add') {
        if (pairs.length >= maxVisualPairs) return;
        pairs.push({key:editor.nextKey++, command:'', expected:''});
      } else if (action === 'remove') {
        if (!multiple) return;
        pairs.splice(index, 1);
        target = Math.min(index, pairs.length - 1);
      } else {
        target += action === 'up' ? -1 : 1;
        if (target < 0 || target >= pairs.length) return;
        [pairs[index], pairs[target]] = [pairs[target], pairs[index]];
      }
      editor.status = '';
      renderVisualEditor(editor);
      visualEditorHost.querySelectorAll('.case-pair-row')[target]?.querySelector('textarea')?.focus();
    }
    const stepField = (pair: EditorPair, index: number, kind: 'command' | 'expected') => {
      const label = kind === 'command' ? '执行步骤' : '预期结果';
      const name = (kind === 'command' ? 'steps' : 'assertion') + (index ? '-' + (index + 1) : '');
      return h('label', {class:'ft-field'}, label, h('textarea', {name, rows:3, disabled, required:true,
        'aria-label':'第 ' + (index + 1) + ' 步' + label, value:pair[kind],
        onInput:(event: ControlEvent<HTMLTextAreaElement>) => { pair[kind] = event.currentTarget.value; }}));
    };
    mount(h('form', {id:'board-tests-visual-editor', class:'visual-case-editor', onSubmit:submit,
      'aria-busy':disabled},
      h('h3', null, editor.original ? '编辑用例' : '新建本地用例'),
      h('p',{class:'log-note'},'AI 按步骤执行 · 上位机通过远程桌面操作板卡。保存到本机后可调试，运行需要配置模型。'),
      field('title', '用例名称', 120),
      h('details', {class:'case-draft-tools', hidden:multiple},
        h('summary', null, '用 AI 起草单步用例'),
        field('description', '测试描述', 3000, 2),
        h('button', {type:'button', id:'board-tests-visual-draft', disabled:disabled || multiple,
          onClick:() => writeVisualCase(editor, 'draft')}, '生成或优化草稿')),
      h('ol', {class:'case-pair-editor', 'aria-label':'操作与预期结果'}, pairs.map((pair, index) => {
        const title = '第 ' + (index + 1) + ' 步';
        const action = (kind: 'up' | 'down' | 'remove', label: string, blocked: boolean) =>
          h('button', {type:'button', disabled:disabled || blocked, 'aria-label':label + title,
            onClick:() => changePair(kind, index)}, label);
        return h('li', {class:'case-pair-row', key:pair.key},
          h('div', {class:'case-pair-head'}, h('strong', null, title),
            h('div', {class:'case-pair-actions', hidden:!multiple},
              action('up', '上移', index === 0), action('down', '下移', index === pairs.length - 1),
              action('remove', '删除', !multiple))),
          h('div', {class:'case-pair-fields'}, stepField(pair, index, 'command'), stepField(pair, index, 'expected')));
      })),
      h('div', {class:'case-pair-footer'},
        h('button', {type:'button', id:'board-tests-visual-add-step', disabled:disabled || pairs.length >= maxVisualPairs,
          onClick:() => changePair('add')}, '添加步骤'),
        h('span', {class:'log-note'}, '最多 ' + maxVisualPairs + ' 步。所有步骤共用桌面输入次数，执行后统一判定整条用例。')),
      h(InputEditor, {draft:editor.input, disabled, changePolicy:policy => {
        editor.input.policy = policy;
        renderVisualEditor(editor);
      }}),
      h('div', {class:'case-save-actions'},
        h('button', {type:'submit', class:'pri', disabled}, '保存到本机'),
        h('button', {type:'button', id:'board-tests-visual-cancel', disabled:editor.pending === 'save',
          onClick:closeVisualEditor}, '取消编辑'),
        h('p', {id:'board-tests-visual-editor-status', role:'status'}, editor.status))), visualEditorHost);
    if (focus) visualEditorHost.querySelector<HTMLInputElement>('[name=title]')?.focus();
  }
  function closeVisualEditor() {
    visualEditor = null;
    mount(null, visualEditorHost);
    if (visualView()) {
      renderVisualControls();
      launchHost.parentElement?.scrollTo({top:0});
      revealChoice(listHost);
    }
  }
  function openVisualEditor(item?: VisualCase) {
    if (visualSavePending) return;
    closeVisualEditor();
    // A legacy definition may contain paragraphs or its own numbering. Keep both texts intact.
    const source = item?.step_pairs?.length ? item.step_pairs : [{command:item?.steps || '', expected:item?.assertion || ''}];
    visualEditor = {
      original:item?.custom ? item : undefined,
      values:{description:'', title:item?.title || ''},
      pairs:source.map(({command, expected}, key) => ({key, command, expected})), nextKey:source.length,
      input:inputDraft(item),
      pending:null, status:'',
    };
    renderVisualControls();
    renderVisualEditor(visualEditor, true);
    visualEditorHost.parentElement?.scrollTo({top:0});
  }
  async function writeVisualCase(editor: VisualEditor, action: VisualEditorAction) {
    if (editor !== visualEditor || editor.pending || visualSavePending || action === 'draft' && editor.pairs.length !== 1) return;
    const gen = sequence, original = editor.original;
    const active = () => current(gen) && visualView() && editor === visualEditor;
    const title = editor.values.title.trim();
    const pairs = editor.pairs.map(pair => ({command:pair.command.trim(), expected:pair.expected.trim()}));
    let request: object;
    try {
      if (action === 'save') {
        if (!title) throw new Error('请填写用例名称。');
        if (!pairs.length || pairs.length > maxVisualPairs) throw new Error('请保留 1 至 ' + maxVisualPairs + ' 个步骤。');
        const missing = pairs.findIndex(pair => !pair.command || !pair.expected);
        if (missing !== -1) throw new Error('请补全第 ' + (missing + 1) + ' 步的操作和预期结果。');
      }
      for (const key of ['command', 'expected'] as const) {
        const text = pairs.map((pair, index) => (pairs.length > 1 ? (index + 1) + '. ' : '') + pair[key]).join('\n');
        if (Array.from(text).length > 2000) {
          throw new Error((key === 'command' ? '执行步骤' : '预期结果') + '总长不能超过 2000 字，含编号和换行。');
        }
      }
      const fields = pairs.length === 1 ? {title, steps:pairs[0].command, assertion:pairs[0].expected} : {title, step_pairs:pairs};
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
        if (![entry.title, entry.steps, entry.assertion].every(value => typeof value === 'string' && value.trim())) {
          throw new Error('草稿缺少用例名称、执行步骤或预期结果，请重试或手动填写。');
        }
        editor.values.title = entry.title;
        editor.pairs[0].command = entry.steps;
        editor.pairs[0].expected = entry.assertion;
        editor.status = '草稿已填入，请核对后保存。';
      } else {
        closeVisualEditor();
        if (!visualRunBusy()) visualStage = 'desktop';
        await loadVisual(visualRunBusy() ? undefined : entry.id);
        if (current(gen) && visualView() && !visualRunBusy() && visualCaseId === entry.id) {
          visualFilter = '';
          previewSelection();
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
    launchHost.parentElement?.scrollTo({top:0});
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
      if (running && run.test_setup && !run.login) {
        stage = '正在准备测试用户';
      } else if (running && (run.stage === 'post-setup' || run.stage === 'login-desktop' || run.stage === 'team-login-desktop')) {
        if (run.login?.desktop_handoff) stage = '桌面用例';
        else if (!run.agent_runtime && !run.current_case) stage = '正在检查视觉模型';
        else stage = run.stage === 'post-setup' ? '登录与锁屏' : '正在登录';
      }
      visualStatus = visualFocus.problem || (run ? [
        run.state === 'completed' && run.team_case && run.test_setup ? '' : states[run.state], stage,
        visualRuns.appDescription(run),
        desktopEvidence(run.test_setup && run.desktop_connection?.transport ? undefined : run.desktop_transport,
          run.desktop_connection,run.stage!=='initial-user' && !run.initial_user_run_id && !run.test_setup),
        run.plan_task_id && (run.initial_user_run_id || run.test_setup?.run_id ? '计划第 ' : '计划 '+run.plan_task_id+' · 第 ')+run.plan_step+' 步',
        !run.test_setup && run.login?.desktop_handoff && (run.login.resumed ? '已恢复专用会话 ' : '专用会话 ')+run.login.desktop_handoff.session,
        run.plan_task_id && cleanupText(run),
        run.initial_user_run_id && '沿用本次首用户',
        !running && run.initial_user_desktop_exit && (run.initial_user_desktop_exit.empty_confirmed &&
          ['logged_out','already_empty'].includes(run.initial_user_desktop_exit.state) ?
          '已核实组末无用户桌面' : '桌面退出未确认，请核对原会话'),
        running && run.media?.state === 'preparing' ? '正在准备媒体样例' : '',
        visualRuns.progress(run, running),
        !run.plan_task_id && run.desktop_cleanup_confirmed === false ? '请核对桌面会话是否已关闭' : '',
        run.error, run.release_identity?.error, !run.plan_task_id && run.lease_released === false ? '请核对原板卡占用' : '']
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
      observation.requestedApp !== undefined && (run.preferred_app || '') !== observation.requestedApp ||
      team && (run.stage !== team.stage || run.desktop_transport !== team.desktop_transport || run.case_id !== team.case_id || run.visual_sha256 !== team.visual_sha256 ||
        team.case_code && team.case_code !== run.case_code ||
        run.board?.key !== selected.key || run.board.connection_id !== selected.connectionId)) {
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
    historyChange(visualHistory.open);
    resultView.current?.cancelReplay();
    launchHost.parentElement?.scrollTo({top:0});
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
    const requestedApp = !scopedVisual() && (entry && teamStage().endsWith('desktop') || visualStage === 'desktop' && visualCaseId) ? preferredApp.trim() : '';
    const team = entry && {stage:teamStage(), ...desktopChoice(),
      case_id:'TX-' + entry.id, ...(entry.code && {case_code:entry.code}), visual_sha256:entry.visual_sha256};
    const request = {...scope(), run_id:id, revision:visualCatalog.revision, camera_test_card:visualCamera,
      ...(team || {stage:loginFirst ? 'login-desktop' : visualStage, case_id:visualCaseId || null}),
      ...(requestedApp && {preferred_app:requestedApp}),
      ...(team?.stage === 'team-login' || visualCatalog.test_user && usesLogin()
        ? {login_account_revision:login.revision()} : loginFirst && {login_account_revision:loginFirst.revision})};
    definitionOpen = false;
    launchHost.parentElement?.scrollTo({top:0});
    usbDesktop = false;
    if (!visualCatalog.test_user) loginFirst = null;
    managementAction = '';
    stopVisualReads();
    const observation: VisualObservation = {id, team, requestedApp, busy:true, starting:true};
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
    usbDesktop = false;
    loginFirst = null;
    selected = board;
    teamEntry = undefined;
    visualFilter = '';
    definitionOpen = true;
    preferredApp = '';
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
      const id = selected.serial && window.sessionStorage.getItem('decklab-visual-run:' + selected.serial);
      if (id) visualLatest = visualFocus = {id, busy:true};
    } catch (_) {}
  }

  function newDesktop() {
    if (!shown || !canEdit() || !visualCatalog || scopedVisual() || visualSavePending || visualEditor || visualHistory.open) return false;
    teamEntry=undefined;
    visualStage='desktop';
    visualFilter='';
    populateVisual();
    openVisualEditor();
    return true;
  }
  function show(team?: teamCatalogue.VisualDefinition,creating=false) {
    shown = true;
    if (creating) {visualStage='desktop';teamEntry=undefined;visualFilter='';}
    if (team) {
      visualHistory.open = false;
      visualFilter = '';
      teamEntry = team;
      preferredApp = '';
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
    } else renderVisualControls();
    void loadVisual(undefined,creating);
    if (visualHistory.open) void loadVisualHistory();
    if (visualFocus) void followVisual(visualFocus);
    if (visualLatest && visualLatest !== visualFocus && visualLatest.busy) void followVisual(visualLatest);
  }

  function hide() {
    shown = false;
    usbDesktop = false;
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

  function showHistory() {
    visualHistory.open = true;
    show();
  }
  function leaveHistory() {
    visualHistory.open = false;
    historyRequest++;
    paintVisualHistory();
  }
  return {reset, show, hide, close, newDesktop, editing:()=>!!visualEditor, showHistory, leaveHistory, teamPending:() => !!(visualLatest?.team && visualLatest.busy)};
}
