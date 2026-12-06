import type {boardTestsUI} from '../board-tests';

export function createUseCaseLibraryEntry(options: Parameters<typeof boardTestsUI.create>[0],
    notify: (message: string) => () => void) {
  type Controller = ReturnType<typeof boardTestsUI.create>;
  let controller: Controller | undefined;
  let loading: Promise<{boardTestsUI: typeof boardTestsUI}> | undefined;
  let loadFailures = 0;
  let latestOpen = 0;

  function load() {
    // Browsers cache a failed module import for the document's lifetime.
    const url = '/static/board-tests.js' + (loadFailures ? '?retry=' + loadFailures : '');
    loading ??= import(url).catch(error => {
      loadFailures++;
      loading = undefined;
      throw error;
    });
    return loading;
  }

  async function open(task?: {id: string}) {
    const board = options.getView();
    if (!board) return;
    const attempt = ++latestOpen;
    const current = () => {
      const view = options.getView();
      return attempt === latestOpen && view?.key === board.key && view.serial === board.serial &&
        view.connectionId === board.connectionId;
    };
    if (!controller) {
      const clear = notify('正在加载用例库…');
      try {
        const module = await load();
        if (current()) controller ??= module.boardTestsUI.create(options);
      } catch {
        clear();
        if (current()) notify('无法加载用例库，请重试。');
        return;
      }
      clear();
    }
    if (current()) void controller?.open(task);
  }

  options.byId('b-board-tests').addEventListener('click', () => { void open(); });
  return {open};
}
