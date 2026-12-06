import type {BoardTask} from './run-model';

interface RunMonitorOptions {
  read(id: string, signal: AbortSignal): Promise<BoardTask>;
  update(run: BoardTask): boolean;
}

export function createRunMonitor({read, update}: RunMonitorOptions) {
  let observation: {id: string; controller: AbortController; timer?: number} | null = null;

  function stop() {
    const previous = observation;
    observation = null;
    window.clearTimeout(previous?.timer);
    previous?.controller.abort();
  }

  function watch(id?: string) {
    if (observation?.id === id) return;
    stop();
    if (!id) return;
    const controller = new AbortController();
    const pending = observation = {id, controller};

    async function poll() {
      let delay = 1000;
      try {
        const run = await read(pending.id, controller.signal);
        if (observation !== pending) return;
        if (run.id !== pending.id) throw new Error('任务响应与请求不匹配');
        if (!update(run)) {
          if (observation === pending) stop();
          return;
        }
        if (run.flash?.recovery_required) delay = 4000;
      } catch (_) {
        // Keep the last confirmed state while a new receipt is unavailable.
        delay = 4000;
      }
      if (observation === pending) observation.timer = window.setTimeout(poll, delay);
    }

    observation.timer = window.setTimeout(poll, 0);
  }

  return {watch, stop};
}
