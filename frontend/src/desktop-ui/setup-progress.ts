namespace DeckLabDesktopSetupProgress {
  interface StageReply {login_stage?: string}
  interface Session {
    key: string;
    serial: string;
    connection_id?: string;
    sid: string;
    client_id: string;
  }
  interface Options {
    request<T extends object>(url: string, payload?: object, init?: RequestInit): Promise<T>;
    visible(): boolean;
    interval: number;
    onFinishing(): void;
    onReady(): void;
  }

  export function isInitialSetup(stage: string) {
    return stage === 'initial' || stage === 'finishing';
  }

  export function create(options: Options) {
    let active: AbortController | undefined;
    let timer: number | undefined;

    function stop() {
      clearTimeout(timer);
      timer = undefined;
      active?.abort();
      active = undefined;
    }

    function watch(session: Session, current: () => boolean) {
      stop();
      const controller = new AbortController();
      active = controller;
      const stillWatching = () => active === controller && current();

      async function check() {
        if (!stillWatching()) return;
        if (options.visible()) {
          try {
            const reply = await options.request<StageReply>('/api/desktop/login-stage', session,
              {signal:controller.signal});
            if (!stillWatching()) return;
            if (reply.login_stage === 'login' && options.visible()) {
              stop();
              options.onReady();
              return;
            }
            if (reply.login_stage === 'finishing') options.onFinishing();
          } catch (_) {
            // USB can be unavailable while the desktop stream still works.
          }
        }
        if (stillWatching()) timer = setTimeout(check, options.interval);
      }
      timer = setTimeout(check, options.interval);
    }

    return {watch, stop};
  }
}
