export interface ReplayInput {x?: number; y?: number; end_x?: number; end_y?: number; steps?: number}
export interface ReplayFrame {id: string; width: number; height: number; image_digest?: string}
interface PlaybackFrame {index:number; step:number; at:number; replay_frame:string}
export interface PlaybackComparison {
  previous: PlaybackFrame;
  current: PlaybackFrame;
  same_image?: boolean;
  previous_ms?: number;
  current_ms?: number;
  reported?: boolean;
  player?: 'target-and-pause-in-both' | 'other' | 'unclear';
}
export interface ReplayStep {
  step?: string | number;
  tool: string;
  phase: string;
  ok?: boolean;
  outcome?: string;
  at?: number;
  replay_frame?: string;
  frame_id?: string;
  frame?: ReplayFrame;
  input?: ReplayInput;
  input_index?: number;
  requested_input?: ReplayInput;
  video_comparison?: PlaybackComparison;
  music_comparison?: PlaybackComparison;
  input_limits?: Record<string, number>;
  duration_ms?: number;
  shortcut?: string[];
  id?: string;
  request_id?: string;
  run_id?: string;
  channel?: string;
  attempts?: {channel: string}[];
  exit_code?: number;
  written?: number;
  sid?: string;
  connection_id?: string;
  terminal_access?: string;
  confirmation?: 'observed' | 'approved' | 'declined';
  case_id?: string | number;
  case_code?: string;
  revision?: number | string;
  version?: number;
  state?: string;
  task_id?: string;
  verify_id?: string;
  status?: string;
  terminal?: boolean;
  merge_status?: string;
  merge_commit?: string;
  script_sync?: string;
  submitted_sha256?: string;
  published_sha256?: string;
  effective?: boolean;
  pending?: boolean;
  preview?: boolean;
  script_sha256?: string;
  review_id?: string;
  cleanup_confirmed?: boolean;
  controller?: {actor: string; client?: string};
  error?: string;
  decision?: string;
}
export interface ReplayTurn {state: string; id?: string}

const labels: Record<string, string> = {call_model: '请求模型', list_devices: '读取设备列表', get_device_status: '读取设备状态',
  read_serial: '读取串口片段', capture_desktop: '桌面截图', click_desktop: '桌面点击',
  visual_input_limits: '图形输入限制',
  gnome_login: '本地登录检查', login_secret: '输入专用账号口令', login_submit: '提交系统认证',
  press_desktop_key: '桌面按键', drag_desktop: '桌面拖动', scroll_desktop: '桌面滚动',
  type_desktop_text: '桌面文字输入', list_visual_cases: '读取图形用例目录',
  list_local_test_cases: '查找本机用例', save_local_test_case: '保存本机用例', save_visual_case: '保存 AI 步骤',
  run_test_plan: '测试计划', get_task: '核对任务回执', get_team_test_case_authoring: '核对 TitanX 信息',
  create_team_test_case: '创建 TitanX 定义', submit_team_test_case_script: '提交 TitanX 脚本验证',
  submit_team_test_case_review: '发起 TitanX 评审',
  start_visual_case_run: '提交图形用例', get_visual_case_run: '查询图形运行',
  run_board_command: '执行板端命令', read_shared_terminal: '旁观共享终端', manage_terminal_input: '交接终端输入权'};

export function toolLabel(name: string) { return labels[name] || name; }

export function stepOutcome(event: ReplayStep, turn: ReplayTurn) {
  if (event.phase === 'tool-start') return turn.state === 'running' ? '正在执行' : '结果待核对';
  if (event.outcome === 'unknown' || event.state==='unknown') return '回执待核对';
  if (event.ok && event.channel === 'serial' && event.outcome === 'acknowledged' && event.written) return '已发送';
  if (event.ok && event.preview) return '已预检';
  if (event.ok && (event.pending || event.state==='pending')) return '等待结果';
  if (event.ok && event.state==='accepted') return '已受理';
  if (event.ok && (event.state==='running' || event.state==='queued')) return '进行中';
  if (event.ok && event.verify_id && !event.terminal) return '等待验证';
  if (event.ok && event.verify_id && event.status === 'passed') {
    if (event.merge_status !== 'merged') return event.merge_status === 'failed' ? '合入失败' : '合入待核对';
    return event.script_sync === 'ready' ? '脚本已同步' : '脚本同步待核对';
  }
  if (event.ok && event.verify_id && event.status === 'failed') return '验证失败';
  if (event.ok) return '完成';
  if (event.outcome === 'not-issued') return '未执行';
  return '未完成';
}

export function pixel(value: unknown): value is number {
  return typeof value === 'number' && Number.isInteger(value);
}

export function dragCoordinates(p: ReplayInput) {
  return '(' + p.x + ', ' + p.y + ') → (' + p.end_x + ', ' + p.end_y + ')';
}

export function hasPlaybackPair(pair: PlaybackComparison) {
  const {previous, current} = pair;
  return [previous, current].every(frame => Number.isSafeInteger(frame?.index) && frame.index > 0 &&
    typeof frame.replay_frame === 'string' && frame.replay_frame.length > 0) &&
    previous.index < current.index && previous.replay_frame !== current.replay_frame;
}

export function stepFacts(event: ReplayStep) {
  const facts = [], input = event.input;
  if (event.input_limits) {
    for (const [tool, count] of Object.entries(event.input_limits)) facts.push(toolLabel(tool) + ' × ' + count);
  }
  if (event.duration_ms !== undefined) facts.push(event.duration_ms < 1000 ?
    event.duration_ms + ' ms' : (event.duration_ms / 1000).toFixed(1) + ' 秒');
  const pair = event.music_comparison || event.video_comparison;
  if (pair && hasPlaybackPair(pair)) {
    const {previous, current} = pair;
    const label = event.music_comparison ? '音乐播放对照' : '视频画面对照';
    facts.push((window.DeckLabI18n?.translate(label) || label) + ' #' + previous.index + ' → #' + current.index);
    if (pair.same_image) {
      const same = '两张截图相同';
      facts.push(window.DeckLabI18n?.translate(same) || same);
    }
  }
  if (event.frame) facts.push(event.frame.width + ' × ' + event.frame.height);
  if (event.input_index) {
    const label = '第 ' + event.input_index + ' 次输入';
    facts.push(window.DeckLabI18n?.translate(label) || label);
  }
  if (input && pixel(input.x) && pixel(input.y)) {
    if (event.requested_input) {
      const label = '请求拖动';
      facts.push((window.DeckLabI18n?.translate(label) || label) + ' ' + dragCoordinates(event.requested_input));
    }
    const coordinates = pixel(input.end_x) && pixel(input.end_y) ? dragCoordinates(input) : '(' + input.x + ', ' + input.y + ')';
    const actual = '实际拖动';
    facts.push(event.requested_input ? (window.DeckLabI18n?.translate(actual) || actual) + ' ' + coordinates : coordinates);
    if (input.steps) facts.push((input.steps > 0 ? '向下滚动' : '向上滚动') + ' ' + Math.abs(input.steps));
  }
  if (event.shortcut?.length) facts.push(event.shortcut.join(' + '));
  if (event.run_id) facts.push('图形运行 ' + event.run_id);
  const channels: Record<string, string> = {ssh: 'SSH', adb: 'ADB', serial: '串口'};
  const channel = (name: string) => channels[name];
  if (event.attempts && event.attempts.length > 1) facts.push(event.attempts.map(attempt => channel(attempt.channel)).join(' → '));
  else if (event.channel) facts.push(channel(event.channel));
  if (event.channel === 'serial' && event.outcome === 'acknowledged' && event.written) {
    const label = '串口已写入，执行结果需核对输出';
    facts.push((window.DeckLabI18n?.translate(label) || label) + ' (' + event.written + ' B)');
  }
  if (Number.isInteger(event.exit_code)) facts.push('退出码 ' + event.exit_code);
  if (event.sid) facts.push('终端会话 ' + event.sid);
  if (event.terminal_access === 'observe') facts.push('旁观终端');
  if (event.terminal_access === 'write') facts.push('可在原会话输入');
  if (event.confirmation === 'observed') {
    const note = '已回读原会话确认';
    facts.push(window.DeckLabI18n?.translate(note) || note);
  }
  if (event.confirmation === 'approved') facts.push('已确认本次操作');
  if (event.confirmation === 'declined') facts.push('已取消本次操作');
  if (event.case_code || event.case_id) facts.push('用例 ' + (event.case_code || event.case_id));
  if (event.version || event.revision) facts.push('版本 ' + (event.version || event.revision));
  if (event.task_id) facts.push('任务 ' + event.task_id);
  if (event.verify_id) facts.push('脚本验证 ' + event.verify_id);
  if (event.review_id) facts.push('评审 ' + event.review_id);
  if (event.effective!=null) facts.push(event.effective?'定义已生效':'定义尚未生效');
  if (event.verify_id && event.status) facts.push('验证状态 ' + event.status);
  if (event.merge_status) facts.push('合入状态 ' + event.merge_status);
  if (event.merge_commit) facts.push('合入提交 ' + event.merge_commit);
  if (event.script_sync) facts.push('脚本同步 ' + event.script_sync);
  if (event.submitted_sha256) facts.push('送验 SHA-256 ' + event.submitted_sha256);
  if (event.published_sha256) facts.push('用例库 SHA-256 ' + event.published_sha256);
  if (event.script_sha256) facts.push('脚本 SHA-256 ' + event.script_sha256);
  if (event.state) facts.push('状态 ' + event.state);
  if (event.cleanup_confirmed === false) facts.push('清理未确认');
  if (event.controller?.actor) {
    const owner = event.controller.actor;
    facts.push(owner === 'web' ? '网页客户端' + (event.controller.client ? ' · ' + event.controller.client : '')
      : owner.startsWith('device-agent/') ? '设备助手 · ' + owner.slice(-6) : owner);
  }
  if (event.id || event.request_id) facts.push('回执 ' + (event.id || event.request_id));
  if (event.error) facts.push(event.error);
  return facts.join(' · ');
}

export function stepFrame(event: ReplayStep) { return event.replay_frame || event.frame?.id || event.frame_id || ''; }

interface TraceAction {label: string; description?: string; open: () => void}

export function TraceRows({steps, turn, action}: {
  steps: ReplayStep[]; turn: ReplayTurn; action: (step: ReplayStep) => TraceAction | undefined;
}) {
  const {h, Fragment} = window.preact;
  return h(Fragment, null, steps.map((event, index) => {
    const facts = stepFacts(event);
    const button = action(event);
    return h('li', {key: index},
      h('strong', null, toolLabel(event.tool)), h('span', {className:'log-note'}, stepOutcome(event, turn)),
      event.decision && h('p', {'data-i18n-ignore':''}, event.decision),
      facts && h('small', {'data-i18n-ignore':'', className:event.error ? 'device-agent-warning' : ''}, facts),
      button && h('button', {type:'button', className:'device-agent-replay-link',
        'aria-label':button.description, onClick:button.open}, button.label));
  }));
}
