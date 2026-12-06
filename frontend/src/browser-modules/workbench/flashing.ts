import type {flashing} from '../flashing';

// The directory and terminal load the flash workspace only when opened.
export function createWorkbenchFlashEntry(browser: Window, options: Parameters<typeof flashing.create>[0],
    notify: (message: string) => () => void) {
  type Controller = ReturnType<typeof flashing.create>;
  const station = browser as Window & {DeckLabFlashing?: typeof flashing; DeckLabFlashEvidence?: object};
  let controller: Controller | undefined;
  let loading: Promise<void> | undefined;
  let latestOpen = 0;

  function loadScript(path: string, registered: () => boolean) {
    if (registered()) return Promise.resolve();
    return new Promise<void>((resolve, reject) => {
      const script = browser.document.createElement('script');
      script.src = path;
      const unavailable = () => {
        script.remove();
        reject(new Error(path));
      };
      script.onerror = unavailable;
      script.onload = () => { if (registered()) resolve(); else unavailable(); };
      browser.document.head.appendChild(script);
    });
  }

  const hasEvidence = () => !!station.DeckLabFlashing?.includesEvidence || !!station.DeckLabFlashEvidence;

  function load() {
    loading ??= loadScript('/static/flashing.js', () => !!station.DeckLabFlashing)
      .then(() => loadScript('/static/flash-evidence.js', hasEvidence))
      .finally(() => { loading = undefined; });
    return loading;
  }

  function open(current: () => boolean, ...args: Parameters<Controller['open']>) {
    const attempt = ++latestOpen;
    if (station.DeckLabFlashing && hasEvidence()) {
      if (current()) {
        controller ??= station.DeckLabFlashing.create(options);
        void controller.open(...args);
      }
      return;
    }
    const clear = notify('正在加载刷机工作区…');
    void load().then(() => {
      clear();
      if (attempt === latestOpen && current()) open(current, ...args);
    }, () => {
      clear();
      if (attempt === latestOpen && current()) notify('无法加载刷机工作区，请重试。');
    });
  }

  return {open, refreshUSB:() => { void controller?.refreshUSB(); }, refreshWiring:() => controller?.refreshWiring()};
}
