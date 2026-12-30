import {hasPlaybackPair, stepFrame, toolLabel, TraceRows, type PlaybackComparison, type ReplayFrame, type ReplayStep, type ReplayTurn} from './turn-trace';

export type AgentSource = 'web' | 'diagnostics' | 'visual';
export interface ChatTurn extends ReplayTurn {
  id: string;
  message: string;
  allow_case_tools?: boolean;
  answer?: string;
  started?: number;
  completed?: number;
  events?: ReplayStep[];
  recorded_frames?: Record<string, ReplayFrame>;
  verdict?: 'PASS' | 'FAIL' | 'INCONCLUSIVE';
  desktop_cleanup_confirmed?: boolean;
}
export interface ChatNotice {text: string; warning: boolean}

export const states: Readonly<Record<string, string>> = {running:'运行中', failed:'失败', interrupted:'结果待核对'};
export const executors: Record<AgentSource, string> = {web:'设备助手', diagnostics:'外部诊断', visual:'图形用例执行器'};

export function timestamp(value?: number) {
  return value ? new Date(value).toLocaleString(document.documentElement.lang || undefined,
    {month:'numeric', day:'numeric', hour:'2-digit', minute:'2-digit'}) : '';
}

type Steps = Map<ReplayStep['step'], ReplayStep>;
type Frames = Map<string, ReplayFrame>;
interface TurnActions {
  resumeCase?(turn: ChatTurn):void;
  expanded: ReadonlyMap<string, boolean>;
  setExpanded(id: string, open: boolean): void;
  currentConnection?: string;
  reviewTerminal?(sid: string, connection: string): void;
  openReplay(turn: ChatTurn, steps: Steps, frames: Frames, event?: ReplayStep): void;
  renderMarkdown?(text: string): string;
}

const {h, Fragment} = window.preact;

function TurnTrace({turn, actions}: {turn: ChatTurn; actions: TurnActions}) {
  const steps: Steps = new Map();
  for (const event of turn.events || []) steps.set(event.step, event);
  if (!steps.size) return null;
  const frames: Frames = new Map(Object.entries(turn.recorded_frames || {}));
  for (const event of steps.values()) if (event.replay_frame && event.frame) frames.set(event.replay_frame, event.frame);
  const events = [...steps.values()];
  // The index includes model calls. The step belongs to the original tool
  // invocation. Both must still refer to this capture in the current turn.
  function matchesCapture(ref: PlaybackComparison['current']) {
    const capture = events[ref.index - 1];
    return capture?.tool === 'capture_desktop' && capture.ok === true && capture.phase === 'tool-end' &&
      capture.step === ref.step && capture.at === ref.at && stepFrame(capture) === ref.replay_frame &&
      frames.get(ref.replay_frame)?.id === ref.replay_frame;
  }
  function action(event: ReplayStep) {
    const pair = event.music_comparison || event.video_comparison;
    if (event.tool === 'call_model' && pair && hasPlaybackPair(pair) && pair.previous.at < pair.current.at &&
      matchesCapture(pair.previous) && matchesCapture(pair.current)) return {
      label:'查看对照画面', open:() => actions.openReplay(turn, steps, frames, events[pair.previous.index - 1]),
    };
    if (frames.has(stepFrame(event))) return {
      label:'看此步画面', description:'看此步画面 · ' + toolLabel(event.tool),
      open:() => actions.openReplay(turn, steps, frames, event),
    };
    const {sid, connection_id:connectionId} = event;
    if (!actions.reviewTerminal || !sid || !/^(adb|ssh)[0-9a-f]+$/.test(sid) ||
        !connectionId || connectionId !== actions.currentConnection) return;
    return {label:'查看共享终端', open:() => actions.reviewTerminal?.(sid, connectionId)};
  }
  return h('details', {className:'device-agent-trace', open:actions.expanded.get(turn.id) ?? turn.state === 'running',
    onToggle:(event: import('preact').TargetedEvent<HTMLDetailsElement>) =>
      actions.setExpanded(turn.id, event.currentTarget.open)},
  h('summary', null, steps.size + ' 个执行步骤'),
  h('div', {className:'device-agent-trace-block'},
    events.some(event => frames.has(stepFrame(event))) && h('button', {type:'button', className:'device-agent-replay-link',
      onClick:() => actions.openReplay(turn, steps, frames)}, '查看回放'),
    h('ol', null, h(TraceRows, {steps:events, turn, action}))));
}

function TurnAnswer({text, markdown}: {text: string; markdown?: TurnActions['renderMarkdown']}) {
  const attrs = {className:'device-agent-markdown', 'data-i18n-ignore':''};
  return markdown ? h('div', {...attrs, dangerouslySetInnerHTML:{__html:markdown(text)}})
    : h('div', attrs, text);
}

function TurnCard({turn, source, actions}: {turn: ChatTurn; source: AgentSource; actions: TurnActions}) {
  const executor = turn.events?.some(event => event.tool === 'gnome_login') ? 'DeckLab 登录检查' :
    executors[source] || executors.web;
  return h('div', {className:'device-agent-turn'},
    h('article', {className:'device-agent-user'}, h('p', {'data-i18n-ignore':''}, turn.message)),
    h('article', {className:'device-agent-answer'},
      h('header', null, h('strong', null, executor), h('time', null, timestamp(turn.completed || turn.started))),
      h(TurnTrace, {turn, actions}),
      turn.answer && (source === 'web' && turn.state === 'failed'
        ? h('p', {className:'device-agent-warning'}, turn.answer)
        : h(TurnAnswer, {text:turn.answer, markdown:actions.renderMarkdown})),
      turn.state === 'running' ? h('p', {className:'log-note'}, turn.answer ? '正在生成…' : '正在处理…') :
        states[turn.state] && (!turn.answer || turn.state === 'interrupted') &&
          h('p', {className:'device-agent-warning'}, states[turn.state]),
      turn.allow_case_tools && turn.state==='running' && actions.resumeCase &&
        h('button', {type:'button',onClick:()=>actions.resumeCase?.(turn)}, '继续核对原用例请求'),
      turn.verdict && h('p', null, ({PASS:'用例通过', FAIL:'用例失败', INCONCLUSIVE:'结果未确认'})[turn.verdict]),
      turn.desktop_cleanup_confirmed === false && h('p', {className:'device-agent-warning'}, '请在设备页核对桌面会话是否已关闭。')));
}

interface Timeline extends TurnActions {
  turns: ChatTurn[];
  source: AgentSource;
  cursor: string;
  notice: ChatNotice | null;
  warnings: string[];
  earlierPending: boolean;
  earlierError: string;
  loadEarlier(): void;
}

export function ChatTimeline(props: Timeline) {
  const {turns, source, cursor, notice, warnings, earlierPending, earlierError, loadEarlier} = props;
  const last = turns[turns.length - 1];
  return h(Fragment, null, notice ? h('p', {className:notice.warning ? 'device-agent-warning' : 'device-agent-empty'}, notice.text) : [
    cursor ? h('button', {key:'before:' + cursor, type:'button', className:'device-agent-earlier',
      disabled:earlierPending, onClick:loadEarlier}, earlierError || '更早的消息') : null,
    turns.length === 0 && h('p', {className:'device-agent-empty'}, '开始一段新会话，或从「会话」继续。'),
    ...turns.map(turn => h(TurnCard, {key:turn.id, turn, source, actions:props})),
    source === 'web' && last && (last.state === 'failed' || last.state === 'interrupted') &&
      h('p', {className:'log-note'}, '在本会话发送「继续」，助手会参考原问题和已记录的步骤。'),
  ], warnings.map((warning, index) => h('p', {key:index, className:'device-agent-warning'}, warning)));
}
