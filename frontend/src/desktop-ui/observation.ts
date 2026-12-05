namespace DeckLabDesktopObservation {
  export interface Target {key: string; serial?: string; connectionId?: string}
  export interface Transport {provider?: string; transport?: string}
  interface PreviewReply extends Transport {state: 'waiting' | 'busy' | 'watching'; png_base64?: string}
  interface Scope {key: string; serial: string; connection_id: string}
  interface Observation {target: Scope; controller: AbortController; timer?: number}
  interface Preview {src?: string; note: string; raw?: boolean}
  interface Options {
    request<T extends object>(url: string, payload?: object, init?: RequestInit): Promise<T>;
    getView(): Target | null;
    canPreview(): boolean;
    onUnavailable(): void;
    onFrame(serial: string, transport: Transport): void;
  }

  const waiting = '等待此设备的桌面会话…';

  function PreviewFrame({state, translate}: {state: Preview; translate(text: string): string}) {
    const {h, Fragment} = window.preact;
    return h(Fragment, null,
      h('img', {key:state.src ? 'frame' : 'empty', id:'desktop-preview-image',
        alt:translate('正在旁观的远程桌面画面'), ...(state.src ? {src:state.src} : {hidden:true})}),
      h('span', {id:'desktop-preview-status', role:'status', ...(state.raw ? {'data-i18n-ignore':''} : {})},
        state.raw ? state.note : translate(state.note)));
  }

  export function mount(root: HTMLElement, options: Options, translate: (text: string) => string) {
    const {h, render} = window.preact;
    let observation: Observation | null = null;
    let state: Preview = {note:waiting};
    const draw = () => render(h(PreviewFrame, {state, translate}), root);

    function matches(target: Target | null) {
      const scope = observation?.target;
      return !!scope && target?.key === scope.key && target.serial === scope.serial
        && target.connectionId === scope.connection_id;
    }

    function stop() {
      if (!observation) return false;
      const {controller, timer} = observation;
      observation = null;
      controller.abort();
      window.clearTimeout(timer);
      state = {note:waiting};
      draw();
      return true;
    }

    async function poll(active: Observation) {
      if (observation !== active) return;
      const stillCurrent = () => observation === active && matches(options.getView()) && options.canPreview();
      if (!stillCurrent()) {
        options.onUnavailable();
        return;
      }
      const started = window.performance.now();
      try {
        if (window.document.hidden) return;
        const query = new URLSearchParams({...active.target});
        const reply = await options.request<PreviewReply>('/api/desktop/preview?' + query,
          undefined, {signal:active.controller.signal});
        if (!stillCurrent()) return;
        if (reply.png_base64) {
          const src = 'data:image/png;base64,' + reply.png_base64;
          if (src !== state.src) {
            // Keep the previous frame visible until the new image is decoded.
            const incoming = new window.Image();
            incoming.src = src;
            await incoming.decode();
            if (!stillCurrent()) return;
          }
          state = {src, note:'旁观中 · 鼠标和键盘留在本机'};
          options.onFrame(active.target.serial, reply);
        } else if (reply.state === 'busy') {
          state = {src:state.src, note:state.src ? '正在获取下一帧 · 显示上一帧' : '正在获取桌面首帧…'};
        } else {
          state = {src:state.src, note:state.src ? '等待桌面会话恢复 · 显示上一帧' : waiting};
        }
        draw();
      } catch (error) {
        if (!stillCurrent()) return;
        const status = error instanceof Error && 'status' in error ? Number(error.status) : 0;
        state = {src:[401,403,404,409].includes(status) ? undefined : state.src,
          note:error instanceof Error ? error.message : String(error), raw:true};
        draw();
      } finally {
        if (observation === active) active.timer = window.setTimeout(() => poll(active),
          Math.max(0, 1000 - (window.performance.now() - started)));
      }
    }

    function start(target: Target) {
      if (!target.serial || !target.connectionId || !options.canPreview() || observation) return false;
      observation = {target:{key:target.key, serial:target.serial, connection_id:target.connectionId},
        controller:new AbortController()};
      draw();
      void poll(observation);
      return true;
    }

    return {start, stop, matches, draw, active: () => observation !== null};
  }
}
