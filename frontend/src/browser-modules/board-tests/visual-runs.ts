import {isPinyin, pinyinLabel} from './pinyin';
import {confirmedInitial,initialText, type InitialState, type InitialRun} from './initial-user';
import type {VisualInputPolicy} from './visual-input';
import type {VisualDefinition} from './team-catalogue';
import {Steps} from './case-components';
import {dragCoordinates, hasPlaybackPair, stepFrame, TraceRows, type PlaybackComparison, type ReplayInput, type ReplayStep} from '../device-agent/turn-trace';

const {h, Fragment, Component} = window.preact;
const verdicts: Record<string, string> = {PASS:'通过', FAIL:'失败', INCONCLUSIVE:'无结论'};

function verdictSummary(counts: Record<string, number>) {
  return Object.entries(verdicts).filter(([key]) => counts[key])
    .map(([key, label]) => label + ' ' + counts[key]);
}

function resultCounts(run: VisualRun) {
  const counts: Record<string, number> = {};
  for (const {verdict} of run.results) counts[verdict] = (counts[verdict] || 0) + 1;
  return counts;
}

interface TeamReceipt {
  initial_user?: InitialState;
  initial_user_run_id?: string;
  test_setup?: {run_id?:string};
  initial_user_desktop_exit?: {state:string; empty_confirmed:boolean};
  desktop_transport?: 'usb';
  desktop_connection?: import('./case-plan-model').DesktopConnection;
  case_id?: string | null;
  case_code?: string;
  visual_sha256?: string;
  preferred_app?: string;
  preferred_browser?: string;
  team_verdict?: string;
  team_stopped_at?: string;
  pinyin_input_confirmed?: boolean;
}

export function appDescription(run: TeamReceipt) {
  const name = run.preferred_app || run.preferred_browser;
  return name && '目标应用 ' + name;
}

function teamSummary(run: TeamReceipt, running: boolean, completed: number, total: number) {
  const stoppedAt = run.team_stopped_at;
  const prefix = run.case_id + '-';
  const stopped = stoppedAt && (stoppedAt.startsWith(prefix) ? '停止于第 ' + stoppedAt.slice(prefix.length) + ' 步' : '登录未通过');
  const verdict = run.team_verdict && verdicts[run.team_verdict];
  const outcome = verdict && (run.team_verdict !== 'PASS' || completed === total && total > 0) ? verdict : '无结论';
  return [run.test_setup ? '本地复测' : 'DeckLab 运行 TitanX #' + run.case_id?.slice(3),
    !run.test_setup && run.visual_sha256?.slice(0, 12),
    '步骤 ' + completed + ' / ' + total, !running && '用例' + outcome, stopped,
    !running && total > completed && (stoppedAt ? '未执行 ' : '未完成 ') + (total - completed) + ' 步'].filter(Boolean).join(' · ');
}

function teamCompleted(run: VisualRun) {
  return run.results.filter(row => row.id.startsWith(run.case_id + '-')).length;
}

// Keep the original verdict visible. Older runs carry neither marker.
// The dedicated sign-in precedes the ten business steps and has no marker.
function pinyinEvidence(run: VisualRun) {
  if (!isPinyin(run.case_id, run.team_case?.code, run.visual_sha256) ||
      run.pinyin_input_confirmed === undefined && !run.results.some(r => r.pinyin_input_confirmed !== undefined)) return;
  const first = run.stage === 'team-login-desktop' ? 1 : 0;
  return run.pinyin_input_confirmed === true && run.team_case?.steps.length === 10 &&
    (run.case_code === undefined || run.case_code === run.team_case.code) &&
    run.cases.length === 10 + first && run.results.length === run.cases.length &&
    run.cases.every((item, i) => {
      const row = run.results[i];
      if (row?.id !== item.id || row.verdict !== 'PASS') return false;
      if (i < first) return item.session === 'login' && item.login_action === 'sign-in';
      return item.id === run.case_id + '-' + (i - first + 1) && item.session === 'desktop' &&
        !row.input_unconfirmed && row.pinyin_input_confirmed === true;
    });
}

export function progress(run: VisualRun, running: boolean) {
  if (run.stage === 'initial-user') {
    const {board,boot_id}=run;
    return board?.key && board.connection_id && boot_id && confirmedInitial(run,
      {key:board.key,serial:board.serial,connection_id:board.connection_id},run.run_id,boot_id)
      ? '首用户已创建，已核实桌面退出' : initialText(run.initial_user, running);
  }
  if (run.team_case) {
    const summary = teamSummary(run, running, teamCompleted(run), run.team_case.steps.length);
    const evidence = !running ? pinyinEvidence(run) : undefined;
    return evidence === undefined ? summary : summary + ' · ' + pinyinLabel(evidence);
  }
  return [run.results.length + ' / ' + run.cases.length, !running && verdictSummary(resultCounts(run)).join(' · ')].filter(Boolean).join(' · ');
}

export interface VisualCase extends VisualInputPolicy {
  id: string;
  title: string;
  steps: string;
  assertion: string;
  step_pairs?: {command: string; expected: string}[];
  requirement?: string;
  custom?: boolean;
  team_only?: boolean;
  desktop_probe?: string;
  fixture_available?: boolean;
  version?: number;
  session?: string;
  login_action?: string;
  camera_test_card?: boolean;
  fixture?: string;
}

interface VisualResult {
  id: string;
  verdict: string;
  visual_verdict?: string;
  input_confirmed?: boolean;
  nonblack_ratio?: number;
  input_unconfirmed?: boolean;
  pinyin_input_confirmed?: boolean;
  answer?: string;
  turn_id?: string;
  screenshot?: {id?: string} | true;
  input_observations?: {frame?: {id?: string}; input_index?: number}[];
  desktop_connection?: {provider: string; transport?: string};
  video_comparison?: PlaybackComparison;
  music_comparison?: PlaybackComparison;
  volume_comparison?: {
    before_input:number; initial_x:number; lower_x:number; current_x:number; restored:boolean;
    restore_drag?: {requested:ReplayInput; actual:ReplayInput};
  };
}
export interface VisualRun extends TeamReceipt {
  run_id: string;
  title?: string;
  state: string;
  board?: {serial: string; key?: string; connection_id?: string};
  boot_id?: string;
  lease?: InitialRun['lease'];
  released_lease?: InitialRun['released_lease'];
  cases: VisualCase[];
  results: VisualResult[];
  desktop_steps?: VisualCase[];
  desktop_check?: {
    probe: string; primary?: VisualResult; second?: VisualResult; stop?: VisualResult;
    confirmed?: boolean; cleanup_confirmed?: boolean; error?: string;
    task_receipts?: {task_id?: string; step?: string; state?: string}[];
  };
  stage?: string;
  team_case?: VisualDefinition;
  desktop_cleanup_confirmed?: boolean;
  agent_runtime?: {model: string; engine: string};
  session_handoff?: import('./case-plan-model').SessionHandoff;
  session_handoff_confirmed?: boolean;
  plan_task_id?: string;
  plan_step?: number;
  login?: {resumed?:boolean; desktop_handoff?: {boot_id: string; session: string}};
  media?: {state?: string};
  error?: string;
  release_identity?: {error?: string};
  lease_released?: boolean;
  current_case?: string;
  stopped_at?: string;
}
export interface VisualHistory extends TeamReceipt {
  run_id: string;
  state: string;
  title: string;
  created: number;
  completed: number;
  total: number;
  team_total?: number;
  team_completed?: number;
  verdicts: Record<string, number>;
}

// A page and a polled receipt can cross in flight. Never roll a newer row
// back to queued, or let a late page undo a terminal result.
export function syncHistory(rows: VisualHistory[], run?: VisualRun) {
  if (!run) return;
  const row = rows.find(item => item.run_id === run.run_id);
  if (!row || !['queued', 'running'].includes(row.state) || row.completed > run.results.length ||
    row.state === 'running' && run.state === 'queued') return;
  row.state = run.state;
  row.completed = run.results.length;
  row.verdicts = resultCounts(run);
  if (run.stage==='initial-user') row.initial_user=run.initial_user;
  if (run.test_setup?.run_id) row.test_setup = {run_id:run.test_setup.run_id};
  if (run.team_case) {
    row.team_completed = teamCompleted(run);
    row.team_total = run.team_case.steps.length;
    row.team_verdict = run.team_verdict;
    row.team_stopped_at = run.team_stopped_at;
    row.pinyin_input_confirmed = pinyinEvidence(run);
  }
}

function playbackEvidence(runId: string, caseId: string, pair: PlaybackComparison, kind: 'video' | 'music') {
  const music = kind === 'music';
  const label = music ? '音乐播放对照' : '视频画面对照';
  if (!hasPlaybackPair(pair)) return h('p', null, h('strong', null, label), ' · ', '对照截图记录不完整');
  // GNOME Music shows elapsed m:ss. Never round a fractional reading to a
  // different second or substitute the time between captures.
  const reading = (ms?: number) => {
    if (typeof ms !== 'number' || !Number.isSafeInteger(ms) || ms < 0 ||
      music && (pair.reported !== true || ms % 1000 !== 0)) return '无计时读数';
    return music ? Math.floor(ms / 60000) + ':' + String(ms / 1000 % 60).padStart(2, '0') : (ms / 1000).toFixed(3) + ' s';
  };
  const frame = (ref: PlaybackComparison['current'], ms?: number) => {
    const params = new URLSearchParams({run_id:runId, case_id:caseId, frame_id:ref.replay_frame, format:'png'});
    return h('a', {class:'playback-frame', href:'/api/visual-case-replay?' + params, target:'_blank', rel:'noopener', title:ref.replay_frame},
      music && '原图 ', '#', ref.index, ' · ', reading(ms));
  };
  const player = pair.reported !== true ? '未收到播放状态报告'
    : pair.player === 'target-and-pause-in-both' ? '两张图均显示指定曲名和暂停按钮'
    : pair.player === 'other' ? '曲名或播放状态不符' : '无法确认曲名或播放状态';
  return h('p', null, h('strong', null, label), ' · ',
    frame(pair.previous, pair.previous_ms), ' → ', frame(pair.current, pair.current_ms),
    pair.same_image && h(Fragment, null, ' · ', '两张截图相同'),
    music && h(Fragment, null, h('br', null), player));
}

function caseScreenshots(runId: string, caseId: string, result?: VisualResult) {
  const images = (result?.input_observations || []).map((observation, index) => ({
    label:observation.input_index ? '第 ' + observation.input_index + ' 次输入前' : '输入前截图 ' + (index + 1),
    before:String(index + 1), frame:observation.frame?.id,
  }));
  const final = result?.screenshot;
  if (final) images.unshift({label:'最终截图', before:'', frame:final === true ? undefined : final.id});
  return images.length ? h('p', null, images.map(({label, before, frame}, index) => {
    const params = new URLSearchParams({run_id:runId, case_id:caseId, recorded:'1', format:'png'});
    if (frame) params.set('frame_id', frame);
    else if (before) params.set('before', before);
    return h(Fragment, {key:before}, index ? ' · ' : null,
      h('a', {href:'/api/visual-case-replay?' + params, target:'_blank', rel:'noopener'}, label));
  })) : null;
}

interface VisualResultsProps {
  run: VisualRun;
  serial: string;
  liveTrace?: {caseId: string; steps: ReplayStep[]};
  replayScope(runId: string): () => boolean;
  openReplay(runId: string, caseId: string, active: () => boolean, signal: AbortSignal): Promise<void>;
}
interface VisualReplayState {
  pendingCase: string;
  failedCase: string;
  problem: string;
}
export class VisualResults extends Component<VisualResultsProps & import('preact').ClassAttributes<VisualResults>, VisualReplayState> {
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
      await this.props.openReplay(runId, caseId, active, signal);
    } catch (error) {
      if (active()) problem = error instanceof Error ? error.message : String(error);
    } finally {
      if (this.request === request) {
        this.request = null;
        this.setState({pendingCase:'', failedCase:problem ? caseId : '', problem});
      }
    }
  }

  render({run, serial, liveTrace}: VisualResultsProps, {pendingCase, failedCase, problem}: VisualReplayState) {
    const running = run.state === 'running' || run.state === 'queued';
    const interrupted = run.state === 'interrupted' ? run.current_case || run.stopped_at : undefined;
    const interruptedReplay = run.board?.serial === serial ? interrupted : undefined;
    const check = run.desktop_check;
    const rows = new Map(run.results.map(row => [row.id, row]));
    for (const result of [check?.primary, check?.second, check?.stop]) {
      if (result && !rows.has(result.id)) rows.set(result.id, result);
    }
    // Keeping each case keyed preserves the user's opened evidence during polling.
    return h(Fragment, null, [...run.cases, ...run.desktop_steps || []].map(item => {
      const row = rows.get(item.id);
      const state = row ? verdicts[row.verdict] : interrupted === item.id || run.stopped_at === item.id ? '执行中断'
        : running ? run.current_case === item.id ? '运行中' : '等待执行' : '未执行';
      const {provider, transport} = row?.desktop_connection || {};
      const volume = row?.volume_comparison;
      const lowerInput = volume && (row?.input_observations?.[volume.before_input - 1]?.input_index ?? volume.before_input);
      const restore = volume?.restore_drag;
      const live = running && liveTrace?.caseId === item.id ? liveTrace : null;
      const canReplay = row?.turn_id || row?.screenshot || row?.input_observations?.length
        || interruptedReplay === item.id || live?.steps.some(stepFrame);
      const pending = pendingCase === item.id;
      const showExpected = run.team_case && item.session !== 'login';
      const requirement = item.session === 'login' && (run.test_setup || run.initial_user_run_id)
        ? '使用本板首次设置创建的测试用户。' : item.requirement;
      const explanation = row?.answer || requirement || (!showExpected && !item.step_pairs?.length && item.assertion);
      return h('li', {key:item.id}, h('details', null,
        h('summary', null, h('span', {'data-i18n-ignore':''}, item.title),
          h('span', {class:'case-verdict', 'data-verdict':row?.verdict || state},
            h('span', {hidden:true}, ' · '), state)),
        item.step_pairs?.length ? h(Steps, {items:item.step_pairs})
          : (showExpected || row?.answer && item.assertion) && h('p', null, h('strong', null, '预期结果 · '),
            h('span', {'data-i18n-ignore':''}, item.assertion)),
        explanation && h('p', null, row?.answer && h('strong', null, '判定依据 · '),
          h('span', {'data-i18n-ignore':''}, explanation)),
        row?.visual_verdict && h('p', null, '画面 · ', verdicts[row.visual_verdict] || '无结论',
          row.nonblack_ratio !== undefined && ' · 非黑像素 ' + (row.nonblack_ratio * 100).toFixed(1) + '%',
          item.desktop !== 'observe' && (row.input_confirmed ? ' · 输入已确认' : ' · 输入未确认')),
        item.desktop_probe && check && h('div', null,
          h('p', null, '系统读回 · ', check.confirmed ? '已确认' : running ? '待核对' : '未确认',
            ' · 清理 · ', check.cleanup_confirmed ? '已确认' : running ? '待核对' : '未确认'),
          check.error && check.error !== explanation && h('p', {class:'plan-warn'}, check.error),
          !!check.task_receipts?.length && h('details', null,
            h('summary', null, '系统任务回执 · ', check.task_receipts.length),
            check.task_receipts.map(task => h('p', null, task.step, ' · ', task.state, ' · ', h('code', null, task.task_id))))),
        item.session === 'desktop' && row?.pinyin_input_confirmed !== undefined &&
          h('p', null, pinyinLabel(!row.input_unconfirmed && row.pinyin_input_confirmed)),
        volume && h('p', null, '滑块右端 ',volume.initial_x,' → ',volume.lower_x,' → ',volume.current_x,' px · ',
          volume.restored ? '已恢复原位' : '未精确恢复', ' · ', '第 ' + lowerInput + ' 次输入前为调低画面'),
        restore && h('p', null, '请求拖动', ' ', dragCoordinates(restore.requested), h('br', null),
          '实际拖动', ' ', dragCoordinates(restore.actual)),
        row?.video_comparison && playbackEvidence(run.run_id, item.id, row.video_comparison, 'video'),
        row?.music_comparison && playbackEvidence(run.run_id, item.id, row.music_comparison, 'music'),
        provider && h('p', null, [provider.toUpperCase(),
          transport === 'usb' ? 'USB' : transport === 'network' ? '网络' : ''].filter(Boolean).join(' · ')),
        live && h('section', {'aria-label':'实时步骤'},
          live.steps.length ? h('ol', null, h(TraceRows, {steps:live.steps, turn:run, action:() => undefined}))
            : h('p', null, '正在等待本次运行的第一条执行步骤…')),
        canReplay && h(Fragment, null,
          h('button', {type:'button', 'aria-disabled':pending || undefined, onClick:() => this.replay(item.id)}, '查看执行回放'),
          h('span', {class:'log-note', role:'status'}, pending ? '正在读取图形回放…' : failedCase === item.id ? problem : '')),
        caseScreenshots(run.run_id, item.id, row)));
    }));
  }
}

interface HistoryProps {
  open: boolean;
  busy: boolean;
  rows: VisualHistory[];
  next: string;
  status: string;
  focusedId?: string;
  liveId?: string;
  taskStates: Record<string, string>;
  select(runId: string): void;
  loadMore(cursor: string): void;
}

const historyDate = new Intl.DateTimeFormat(undefined, {dateStyle:'short', timeStyle:'short'});

export function History({open, busy, rows, next, status, focusedId, liveId, taskStates, select, loadMore}: HistoryProps) {
  return h('section', {id:'board-tests-visual-history-panel', 'aria-label':'图形用例执行记录', hidden:!open,
    'aria-busy':busy},
    h('p', {id:'board-tests-visual-history-status', role:'status'}, status),
    liveId && focusedId !== liveId && h('button', {id:'board-tests-visual-history-live', type:'button',
      onClick:() => select(liveId)}, '查看本次运行'),
    h('ul', {id:'board-tests-visual-history-list', class:'board-tests-team-list'},
      rows.map(run => h('li', {key:run.run_id},
        h('button', {type:'button', 'aria-current':focusedId === run.run_id ? 'true' : undefined,
          onClick:() => select(run.run_id)}, run.title),
        h('p', {title:run.visual_sha256, 'data-state':run.state}, [historyDate.format(run.created * 1000),
          run.state==='completed' && run.test_setup && run.team_total !== undefined ? '' : taskStates[run.state], appDescription(run),
          run.pinyin_input_confirmed !== undefined && pinyinLabel(run.pinyin_input_confirmed),
          run.initial_user ? (run.state==='completed' && run.initial_user.login_ready ? '首用户已就绪' :
            run.initial_user.account_confirmed ? '账号已保存，请核对收尾' : run.initial_user.submission_started ? '已开始提交' : '尚未提交') :
          run.visual_sha256 && run.team_total !== undefined && run.team_completed !== undefined
            ? teamSummary(run, run.state === 'running' || run.state === 'queued', run.team_completed, run.team_total)
            : [run.completed + ' / ' + run.total, ...verdictSummary(run.verdicts)].join(' · ')].filter(Boolean).join(' · '))))),
    h('button', {id:'board-tests-visual-history-more', type:'button', value:next,
      hidden:!next, disabled:busy, onClick:() => loadMore(next)}, '更早的记录'));
}
