import type {flashing} from '../flashing';

// The directory and terminal load the flash workspace only when opened.
export function createWorkbenchFlashEntry(options: Parameters<typeof flashing.create>[0],
    notify: (message: string) => () => void) {
  type Controller = ReturnType<typeof flashing.create>;
  let controller: Controller | undefined;
  let loading: Promise<typeof import('../flashing')> | undefined;
  let loadFailures = 0;
  let latestOpen = 0, enabled = false;

  function load() {
    // A failed import stays cached by URL until the page is reloaded.
    const url = '/static/flashing.js' + (loadFailures ? '?retry=' + loadFailures : '');
    loading ??= (import(url) as Promise<typeof import('../flashing')>).then(module => {
      if (!module.flashing) throw new Error('Flash workspace export missing');
      return module;
    }).catch(error => {
      loadFailures++;
      loading = undefined;
      throw error;
    });
    return loading;
  }

  async function open(current: () => boolean, ...args: Parameters<Controller['open']>) {
    if (!enabled) return;
    const attempt = ++latestOpen;
    const stillCurrent = () => attempt === latestOpen && current();
    if (!controller) {
      const clear = notify('正在加载刷机工作区…');
      try {
        const module = await load();
        if (stillCurrent()) controller ??= module.flashing.create(options);
      } catch {
        clear();
        if (stillCurrent()) notify('无法加载刷机工作区，请重试。');
        return;
      }
      clear();
    }
    if (stillCurrent()) void controller?.open(...args);
  }

  function setEnabled(value: boolean) {
    if (enabled === value) return;
    enabled = value;
    if (!value) {
      latestOpen++;
      controller?.invalidateUSB?.();
    }
  }

  return {open, setEnabled, refreshUSB:() => { if (enabled) void controller?.refreshUSB(); },
    invalidateUSB:() => controller?.invalidateUSB?.(), refreshWiring:() => { if (enabled) controller?.refreshWiring(); }};
}
