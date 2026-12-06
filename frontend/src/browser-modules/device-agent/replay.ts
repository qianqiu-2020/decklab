import * as trace from './turn-trace';
import type {ReplayInput, ReplayFrame, ReplayStep, ReplayTurn} from './turn-trace';

export function createReplay(replay: HTMLDialogElement, fetch: typeof window.fetch, preact: typeof import('preact')) {
  const {h, render, Fragment, createRef} = preact;
  const replayCanvas = createRef<HTMLCanvasElement>();
  let playback: Playback | null = null;
  interface CaseRun {run_id: string; case_id: string}
  interface FrameGroup {id: string; at?: number; events: ReplayStep[]}
  interface CachedFrame {controller: AbortController; ready: Promise<HTMLImageElement | null>}
  interface Playback {
    chat: string;
    turn: ReplayTurn;
    groups: FrameGroup[];
    frames: Map<string, ReplayFrame>;
    index: number;
    selectedEvent: ReplayStep | null;
    caseRun: CaseRun | null;
    timer?: number;
    playing: boolean;
    images: Map<string, CachedFrame>;
    revision: number;
    displayed?: {group: FrameGroup; index: number; event: ReplayStep};
    picture?: {width: number; height: number; label: string};
    placeholder: string;
    eventsOpen: boolean;
  }

  function openReplay(chat: string, turn: ReplayTurn, steps: Map<string | number | undefined, ReplayStep>,
      frames: Map<string, ReplayFrame>, selectedEvent: ReplayStep | null = null, caseRun: CaseRun | null = null) {
    const {stepFrame} = trace;
    releaseReplay();
    const timeline = [...steps.values()];
    const firstCapture = timeline.find(event => frames.has(stepFrame(event)));
    if (!firstCapture) return false;
    const firstFrame = stepFrame(firstCapture);
    const frameKey = (id: string) => frames.get(id)?.image_digest || id;
    const groups: FrameGroup[] = [{id: firstFrame, at: firstCapture.at, events: []}];
    for (const event of timeline) {
      const id = stepFrame(event);
      if (frames.has(id) && frameKey(id) !== frameKey(groups[groups.length - 1].id)) {
        groups.push({id, at: event.at, events: []});
      }
      groups[groups.length - 1].events.push(event);
    }
    const index = selectedEvent ? Math.max(0, groups.findIndex(group => group.events.includes(selectedEvent))) : 0;
    playback = {chat, turn, groups, frames, index, selectedEvent, caseRun, playing:false,
      images:new Map(), revision:0, placeholder:'正在读取截图…', eventsOpen:false};
    paintReplay();
    if (!replay.open) replay.showModal();
    void showReplayStep();
    return true;
  }

  function eventForFrame(state: Playback, group: FrameGroup) {
    return state.selectedEvent || group.events.find(step => framesAvailableForMarker(step, state.frames))
      || group.events.find(step => step.input) || group.events.find(step => step.replay_frame || step.frame)
      || group.events[0];
  }

  function paintReplay() {
    const state = playback, picture = state?.picture, displayed = state?.displayed;
    const count = state?.groups.length || 0, index = state?.index || 0;
    const requested = state && eventForFrame(state, state.groups[index]);
    const title = requested && trace.toolLabel(requested.tool);
    const event = displayed?.event;
    const position = (frame: number) => (frame + 1) + ' / ' + count;
    render(h(Fragment, null,
      h('div', {className:'agent-share-head'}, h('strong', {id:'device-agent-replay-title'}, '图形执行回放'),
        h('form', {method:'dialog'}, h('button', {type:'submit'}, '关闭'))),
      h('div', {className:'device-agent-replay-screen'},
        h('canvas', {id:'device-agent-replay-image', role:'img', hidden:!picture, ref:replayCanvas,
          width:picture?.width || 0, height:picture?.height || 0, 'aria-label':picture?.label}),
        h('span', {id:'device-agent-replay-placeholder', className:'log-note', role:'status',
          hidden:!state?.placeholder}, state?.placeholder || '')),
      h('div', {className:'device-agent-replay-controls'},
        h('button', {id:'device-agent-replay-previous', type:'button', disabled:index === 0,
          onClick:() => scrubReplay(index - 1)}, '上一帧'),
        h('button', {id:'device-agent-replay-play', type:'button', className:'pri', disabled:count < 2,
          onClick:togglePlayback}, state?.playing ? '暂停' : '播放'),
        h('button', {id:'device-agent-replay-next', type:'button', disabled:index >= count - 1,
          onClick:() => scrubReplay(index + 1)}, '下一帧'),
        h('input', {id:'device-agent-replay-seek', type:'range', min:0, max:Math.max(0,count - 1),
          value:String(index), disabled:count < 2, 'aria-label':'回放画面',
          'aria-valuetext':title && position(index) + ' · ' + title,
          onInput:input => scrubReplay(Number(input.currentTarget.value))}),
        h('span', {id:'device-agent-replay-position', 'data-i18n-ignore':''}, displayed ? position(displayed.index) : '')),
      h('section', {className:'device-agent-replay-caption', 'aria-live':'polite'},
        h('strong', {id:'device-agent-replay-step'}, state && event
          ? trace.toolLabel(event.tool) + ' · ' + trace.stepOutcome(event, state.turn) : ''),
        h('p', {id:'device-agent-replay-decision', 'data-i18n-ignore':''}, event?.decision || ''),
        h('p', {id:'device-agent-replay-facts', className:'log-note', 'data-i18n-ignore':''},
          event ? trace.stepFacts(event) : '')),
      h('details', {id:'device-agent-replay-events', className:'device-agent-trace device-agent-replay-events',
        open:!!state?.eventsOpen, onToggle:(change: import('preact').TargetedEvent<HTMLDetailsElement>) => {
          const open = change.currentTarget.open;
          if (state && playback === state && state.eventsOpen !== open) {
            state.eventsOpen = open;
            paintReplay();
          }
        }},
        h('summary', {id:'device-agent-replay-event-count'}, displayed ? '此帧 ' + displayed.group.events.length + ' 个步骤' : ''),
        h('ol', {id:'device-agent-replay-event-list'},
          state && displayed && h(trace.TraceRows, {steps:displayed.group.events, turn:state.turn,
            action:step => framesAvailableForMarker(step, state.frames) ? {
              label:'标记位置', open:() => {
                if (playback !== state || state.groups[state.index] !== displayed.group) return;
                state.playing = false;
                state.selectedEvent = step;
                void showReplayStep();
              },
            } : undefined})))), replay);
  }

  function drawReplay(image: HTMLImageElement, input: ReplayInput | null | undefined, outcome?: string) {
    const ctx = replayCanvas.current?.getContext('2d');
    if (!ctx) return;
    ctx.clearRect(0, 0, image.naturalWidth, image.naturalHeight);
    ctx.drawImage(image, 0, 0);
    ctx.setLineDash([]);
    if (!input || !trace.pixel(input.x) || !trace.pixel(input.y)) return;
    const radius = Math.max(5, Math.round(Math.min(image.naturalWidth, image.naturalHeight) * .019));
    const {x, y, end_x, end_y} = input;
    if (x < 0 || y < 0 || x >= image.naturalWidth || y >= image.naturalHeight) return;
    ctx.beginPath();
    ctx.arc(x, y, radius, 0, 2 * Math.PI);
    if (trace.pixel(end_x) && trace.pixel(end_y)) {
      ctx.moveTo(x, y); ctx.lineTo(end_x, end_y);
      ctx.moveTo(end_x + radius, end_y); ctx.arc(end_x, end_y, radius, 0, 2 * Math.PI);
    }
    ctx.strokeStyle = '#17212b'; ctx.lineWidth = radius * .43; ctx.stroke();
    ctx.strokeStyle = outcome === 'acknowledged' ? '#ffb000' : '#fff';
    if (outcome !== 'acknowledged') ctx.setLineDash([radius * .45, radius * .3]);
    ctx.lineWidth = radius * .23; ctx.stroke();
    ctx.fillStyle = ctx.strokeStyle;
    ctx.fillRect(x - 1, y - 1, 3, 3);
  }

  function loadReplayImage(state: Playback, frameId: string) {
    const cached = state.images.get(frameId);
    if (cached) return cached.ready;
    const controller = new AbortController();
    const ready = (async () => {
      let url: string | undefined;
      try {
        const query = new URLSearchParams(state.caseRun
          ? {...state.caseRun, frame_id: frameId, format: 'png'}
          : {chat_id: state.chat, turn_id: state.turn.id || '', frame_id: frameId});
        const route = state.caseRun ? '/api/visual-case-replay?' : '/api/device-agent/frame?';
        const response = await fetch(route + query, {signal: controller.signal});
        if (!response.ok) return null;
        url = URL.createObjectURL(await response.blob());
        const image = new Image();
        image.src = url;
        await image.decode();
        const frame = state.frames.get(frameId);
        return frame && image.naturalWidth === frame.width && image.naturalHeight === frame.height ? image : null;
      } catch (_) {
        return null;
      } finally {
        if (url) URL.revokeObjectURL(url);
      }
    })();
    state.images.set(frameId, {controller, ready});
    return ready;
  }

  async function showReplayStep() {
    const state = playback;
    if (!state) return;
    const {groups, index} = state, group = groups[index];
    const event = eventForFrame(state, group);
    clearTimeout(state.timer);
    const revision = ++state.revision;
    const current = () => replay.open && playback === state && state.revision === revision;
    const frameId = group.id;
    const firstCachedIndex = Math.max(0, index - 1);
    const wanted = new Set(groups.slice(firstCachedIndex, firstCachedIndex + 4).map(({id}) => id));
    for (const [id, entry] of state.images) {
      if (wanted.has(id)) continue;
      entry.controller.abort();
      state.images.delete(id);
    }
    const pendingImage = loadReplayImage(state, frameId);
    for (const id of wanted) loadReplayImage(state, id);
    if (state.displayed?.group !== group) {
      state.placeholder = state.picture ? '正在读取下一帧…' : '正在读取截图…';
    }
    paintReplay();
    const image = await pendingImage;
    if (!current()) return;
    if (state.displayed?.group !== group) state.eventsOpen = false;
    state.displayed = {group, index, event};
    if (image) {
      state.picture = {width:image.naturalWidth, height:image.naturalHeight,
        label:trace.toolLabel(event.tool) + ' · 原始截图 · ' + trace.stepFacts(event)};
      state.placeholder = '';
    } else {
      state.images.delete(frameId);
      state.placeholder = state.picture ? '无法读取此帧截图 · 显示上一帧' : '无法读取此帧截图';
    }
    if (state.playing && index === groups.length - 1) state.playing = false;
    paintReplay();
    if (image) drawReplay(image, framesAvailableForMarker(event, state.frames) ? event.input : null, event.outcome);
    if (state.playing) {
      const elapsed = (groups[index + 1].at || 0) - (group.at || 0);
      state.timer = setTimeout(() => {
        if (current()) {
          state.index++;
          state.selectedEvent = null;
          void showReplayStep();
        }
      }, Math.max(800, Math.min(elapsed, 2400)));
    }
  }

  function framesAvailableForMarker(event: ReplayStep, frames: Map<string, ReplayFrame>) {
    const {pixel, stepFrame} = trace;
    return pixel(event.input?.x) && pixel(event.input?.y) && frames.has(stepFrame(event));
  }

  function scrubReplay(index: number) {
    if (!playback || !Number.isSafeInteger(index) || index < 0 || index >= playback.groups.length) return;
    playback.playing = false;
    playback.index = index;
    playback.selectedEvent = null;
    void showReplayStep();
  }

  function togglePlayback() {
    if (!playback) return;
    playback.playing = !playback.playing;
    if (playback.playing && playback.index === playback.groups.length - 1) {
      playback.index = 0;
      playback.selectedEvent = null;
    }
    void showReplayStep();
  }

  function releaseReplay() {
    clearTimeout(playback?.timer);
    for (const entry of playback?.images.values() || []) entry.controller.abort();
    playback = null;
    paintReplay();
  }
  replay.addEventListener('close', () => {
    if (!replay.open) releaseReplay();
  });
  paintReplay();
  return openReplay;
}
